// SPDX-FileCopyrightText: Copyright 2025 Carabiner Systems, Inc
// SPDX-License-Identifier: Apache-2.0

// Package miniprow is the main package of the GitHub app
package miniprow

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/chainguard-dev/clog"
	"github.com/go-chi/chi/v5"
	"github.com/golang-jwt/jwt/v5"
	"github.com/google/go-github/v84/github"

	"github.com/carabiner-dev/miniprow/pkg/config"
	"github.com/carabiner-dev/miniprow/pkg/miniprow/options"
	"github.com/carabiner-dev/miniprow/pkg/owners"
	"github.com/carabiner-dev/miniprow/pkg/plugins"
	"github.com/carabiner-dev/miniprow/pkg/policyeval"
	"github.com/carabiner-dev/miniprow/pkg/pullrequest"
	"github.com/carabiner-dev/miniprow/plugins/approve"
	"github.com/carabiner-dev/miniprow/plugins/assign"
	"github.com/carabiner-dev/miniprow/plugins/help"
	"github.com/carabiner-dev/miniprow/plugins/hold"
	"github.com/carabiner-dev/miniprow/plugins/lgtm"
	"github.com/carabiner-dev/miniprow/plugins/mergestatus"
	"github.com/carabiner-dev/miniprow/plugins/override"
	"github.com/carabiner-dev/miniprow/plugins/policy"
	"github.com/carabiner-dev/miniprow/plugins/review"
	"github.com/carabiner-dev/miniprow/plugins/stalelgtm"
	"github.com/carabiner-dev/miniprow/plugins/verify"
)

// cacheTTL is the fallback expiry for per-repo config and OWNERS
// caches. Push-on-main events take precedence when they arrive.
const cacheTTL = 10 * time.Minute

// App represents the GitHub application
type App struct {
	config   *options.Config
	client   *http.Client
	registry *plugins.Registry
	cfgs     *config.Fetcher
	owners   *owners.Fetcher
}

// New creates a new GitHub app instance
func New() (*App, error) {
	conf := options.NewConfig()
	if err := conf.Load(); err != nil {
		return nil, fmt.Errorf("loading configuration: %w", err)
	}

	a := &App{
		config:   conf,
		client:   &http.Client{Timeout: 30 * time.Second},
		registry: plugins.NewRegistry(),
	}
	a.cfgs = config.NewFetcher(a, cacheTTL)
	a.owners = owners.NewFetcher(a, cacheTTL)

	// Register the v1 plugins. The set is intentionally fixed — the
	// per-repo config decides which of these actually run for a given
	// event (see Registry.Dispatch).
	//
	// merge-status is constructed first so the verify plugin can delegate
	// readiness/merge decisions to it. verify is registered before policy
	// so that a bare /verify evaluates against the PR's current check state
	// before the policy plugin re-runs (and momentarily re-pends) its
	// checks in the same dispatch.
	ms := mergestatus.New(a, a.registry)
	for _, p := range []plugins.Plugin{
		lgtm.New(a, a.owners),
		approve.New(a, a.owners),
		stalelgtm.New(a),
		ms,
		review.New(a, a.owners),
		hold.New(a, a.owners),
		override.New(a),
		assign.New(a, a.owners),
		help.New(a, a.registry, a.config.AppID),
		verify.New(a, a.owners, ms),
		policy.New(a, policyeval.New(cacheTTL)),
	} {
		if err := a.registry.Register(p); err != nil {
			return nil, fmt.Errorf("registering plugin %q: %w", p.Name(), err)
		}
	}

	return a, nil
}

// RegisterPlugin adds a plugin to the app's dispatch registry.
func (a *App) RegisterPlugin(p plugins.Plugin) error {
	return a.registry.Register(p)
}

// baseLogger returns a process-wide logger. Uses JSON on stdout with
// the "severity" key so that Cloud Run's log agent maps log levels
// correctly (DEBUG, INFO, WARNING, ERROR).
func baseLogger() *slog.Logger {
	return slog.New(slog.NewJSONHandler(os.Stdout, &slog.HandlerOptions{
		Level: slog.LevelDebug,
		ReplaceAttr: func(_ []string, a slog.Attr) slog.Attr {
			if a.Key == slog.LevelKey {
				a.Key = "severity"
			}
			return a
		},
	}))
}

// Start kickstarts the server to start serving requests
func (a *App) Start() error {
	if err := a.config.Validate(); err != nil {
		return fmt.Errorf("validating options: %w", err)
	}

	// Create the router to handle the calls.
	router := chi.NewRouter()
	router.Post("/webhook", a.webhookHandler)
	router.Get("/healthz", a.healthHandler)

	ctx := clog.WithLogger(context.Background(), clog.New(baseLogger().Handler()))
	log := clog.FromContext(ctx)
	log.InfoContext(ctx, "starting GitHub App", "port", a.config.Port)

	// Validate the private key and generate a test JWT at startup so
	// misconfigurations are visible immediately.
	if _, err := jwt.ParseRSAPrivateKeyFromPEM(a.config.PrivateKey); err != nil {
		keyLen := len(a.config.PrivateKey)
		preview := string(a.config.PrivateKey[:min(keyLen, 30)])
		log.ErrorContext(ctx, "private key is not valid PEM",
			"err", err,
			"key_length", keyLen,
			"starts_with", preview,
		)
	} else {
		log.InfoContext(ctx, "private key parsed successfully", "key_length", len(a.config.PrivateKey))
		// Try generating a JWT and calling GitHub's /app endpoint to
		// verify the full auth flow works at startup.
		testJWT, err := a.generateJWT()
		if err != nil {
			log.ErrorContext(ctx, "test JWT generation failed", "err", err)
		} else {
			log.InfoContext(ctx, "test JWT generated successfully",
				"app_id", a.config.AppID,
				"jwt_length", len(testJWT),
				"jwt_prefix", testJWT[:min(len(testJWT), 50)],
			)
			// Verify JWT against GitHub API
			req, err := http.NewRequestWithContext(ctx, http.MethodGet, "https://api.github.com/app", nil)
			if err != nil {
				log.ErrorContext(ctx, "building JWT verification request", "err", err)
			} else {
				req.Header.Set("Authorization", "Bearer "+testJWT)
				req.Header.Set("Accept", "application/vnd.github.v3+json")
				resp, err := a.client.Do(req)
				if err != nil {
					log.ErrorContext(ctx, "JWT verification request failed", "err", err)
				} else {
					body, readErr := io.ReadAll(resp.Body)
					if closeErr := resp.Body.Close(); closeErr != nil {
						log.WarnContext(ctx, "closing JWT verification response body", "err", closeErr)
					}
					switch {
					case readErr != nil:
						log.ErrorContext(ctx, "reading JWT verification response body", "err", readErr)
					case resp.StatusCode == http.StatusOK:
						log.InfoContext(ctx, "JWT verified against GitHub API", "status", resp.StatusCode)
					default:
						log.ErrorContext(ctx, "JWT rejected by GitHub API",
							"status", resp.StatusCode,
							"response", string(body[:min(len(body), 200)]),
						)
					}
				}
			}
		}
	}

	// Launch the server
	server := &http.Server{
		Addr:              ":" + a.config.Port,
		Handler:           router,
		ReadHeaderTimeout: 3 * time.Second,
	}
	return server.ListenAndServe()
}

// healthHandler respods to the /healthz check
func (a *App) healthHandler(w http.ResponseWriter, _ *http.Request) {
	w.WriteHeader(http.StatusOK)
	w.Write([]byte("OK")) //nolint:errcheck,gosec
}

// generateJWT creates a JWT token for GitHub App authentication
func (a *App) generateJWT() (string, error) {
	appID, err := strconv.Atoi(a.config.AppID)
	if err != nil {
		return "", fmt.Errorf("invalid app ID: %w", err)
	}

	now := time.Now()
	claims := jwt.MapClaims{
		"iat": now.Unix(),
		"exp": now.Add(10 * time.Minute).Unix(),
		"iss": appID,
	}

	token := jwt.NewWithClaims(jwt.SigningMethodRS256, claims)

	key, err := jwt.ParseRSAPrivateKeyFromPEM(a.config.PrivateKey)
	if err != nil {
		return "", fmt.Errorf("failed to parse private key: %w", err)
	}

	return token.SignedString(key)
}

// verifySignature verifies the webhook signature
func (a *App) verifySignature(payload []byte, signature string) bool {
	if !strings.HasPrefix(signature, "sha256=") {
		return false
	}

	signature = strings.TrimPrefix(signature, "sha256=")
	expected, err := hex.DecodeString(signature)
	if err != nil {
		return false
	}

	mac := hmac.New(sha256.New, []byte(a.config.WebhookSecret))
	mac.Write(payload)
	computed := mac.Sum(nil)

	return hmac.Equal(expected, computed)
}

// webhookHandler handles incoming GitHub webhooks
func (a *App) webhookHandler(w http.ResponseWriter, r *http.Request) {
	eventType := r.Header.Get("X-Github-Event")
	deliveryID := r.Header.Get("X-Github-Delivery")
	log := clog.New(baseLogger().Handler()).With("event", eventType, "delivery", deliveryID)
	ctx := clog.WithLogger(r.Context(), log)

	log.InfoContext(ctx, "webhook received")

	body, err := io.ReadAll(r.Body)
	if err != nil {
		log.ErrorContext(ctx, "reading request body", "err", err)
		http.Error(w, "Bad request", http.StatusBadRequest)
		return
	}

	signature := r.Header.Get("X-Hub-Signature-256")
	if !a.verifySignature(body, signature) {
		log.WarnContext(ctx, "invalid webhook signature")
		http.Error(w, "Unauthorized", http.StatusUnauthorized)
		return
	}

	r = r.WithContext(ctx)

	// Legacy per-type handlers still run; plugins additionally receive
	// the event via the registry. The legacy handlers will be removed
	// as plugins absorb their responsibilities.
	switch eventType {
	case "pull_request":
		a.handlePullRequestEvent(body, w, r)
	case "issue_comment":
		a.handleCommentEvent(body, w, r)
	case "pull_request_review":
		a.dispatch(ctx, plugins.EventPullRequestReview, body)
		w.WriteHeader(http.StatusOK)
	case "check_suite":
		a.handleCheckSuiteEvent(body, w, r)
	case "check_run":
		a.handleCheckRunEvent(body, w, r)
	case "push":
		a.handlePushEvent(body, w, r)
	case "installation":
		a.handleInstallationEvent(body, w, r)
	case "installation_repositories":
		a.handleInstallationRepositoriesEvent(body, w, r)
	default:
		log.InfoContext(ctx, "unhandled event type")
		w.WriteHeader(http.StatusOK)
		w.Write([]byte("Event received but not handled")) //nolint:gosec,errcheck
	}
}

// Log is a compatibility shim for legacy handlers. Prefer using
// clog.FromContext(ctx) directly in new code.
func (a *App) Log(ctx context.Context, message string, params ...any) {
	clog.FromContext(ctx).InfoContext(ctx, fmt.Sprintf(message, params...))
}

// SignoffIdentity returns the (name, email) pair used to add a
// `Signed-off-by:` trailer to merge commits. The name is the app slug
// ("miniprow" by default) and the email is the GitHub bot account
// `<id>+<slug>[bot]@users.noreply.github.com`. Both values are empty
// when AppID or AppSlug is unset, in which case the trailer is
// omitted. Implements plugins.SignoffProvider.
func (a *App) SignoffIdentity() (name, email string) {
	if a.config.AppID == "" || a.config.AppSlug == "" {
		return "", ""
	}
	name = a.config.AppSlug
	email = fmt.Sprintf("%s+%s[bot]@users.noreply.github.com", a.config.AppID, a.config.AppSlug)
	return name, email
}

// dispatch decodes a webhook payload into a plugin event, loads the
// repo's `.miniprow.yaml` (falling back to defaults on any fetch
// error), invalidates caches on push-to-main, and routes the event to
// every registered plugin that subscribes to it.
func (a *App) dispatch(ctx context.Context, eventType plugins.EventType, body []byte) {
	log := clog.FromContext(ctx)

	ev := &Event{Type: eventType}
	if err := ev.decode(body); err != nil {
		log.ErrorContext(ctx, "decoding event", "err", err)
		return
	}
	pev := ev.toPluginEvent()

	owner, repo, ok := eventRepo(pev)
	if !ok {
		a.registry.Dispatch(ctx, pev, config.Default())
		return
	}

	// Skip events targeting a PR that's already closed or merged —
	// miniprow has no business reacting to comments, reviews, or label
	// changes on a finished PR.
	if number, closed := closedPRNumber(pev); closed {
		log.InfoContext(ctx, "skipping event on closed/merged PR",
			"repo", owner+"/"+repo, "pr", number)
		return
	}

	// Push events on the repo's main branch bust the caches before
	// plugins see the event. A push to the .github repo invalidates
	// all cached configs since it serves as the org-wide fallback.
	if pev.Type == plugins.EventPush && isMainBranchPush(pev.Push) {
		a.cfgs.Invalidate(owner, repo)
		a.owners.Invalidate(owner, repo)
		a.registry.InvalidateLabels(owner, repo)
		if repo == config.OrgConfigRepo {
			a.cfgs.InvalidateAll()
		}
		log.InfoContext(ctx, "invalidated caches on push to main", "repo", owner+"/"+repo)
	}

	cfg, err := a.cfgs.Config(ctx, pev.Installation, owner, repo)
	if err != nil {
		log.WarnContext(ctx, "loading .miniprow.yaml, falling back to defaults", "err", err)
		cfg = config.Default()
	}

	// Ensure required labels exist on the repo (once per repo, cached).
	a.registry.EnsureLabels(ctx, a, pev.Installation, owner, repo, cfg)

	a.registry.Dispatch(ctx, pev, cfg)
}

// eventRepo returns the (owner, repo) pair the event targets. False is
// returned when the event has no repository (e.g. installation events).
func eventRepo(ev *plugins.Event) (owner, repo string, ok bool) {
	switch ev.Type {
	case plugins.EventPullRequest:
		r := ev.PullRequest.GetRepo()
		return r.GetOwner().GetLogin(), r.GetName(), r.GetName() != ""
	case plugins.EventPullRequestReview:
		r := ev.PullRequestReview.GetRepo()
		return r.GetOwner().GetLogin(), r.GetName(), r.GetName() != ""
	case plugins.EventIssueComment:
		r := ev.IssueComment.GetRepo()
		return r.GetOwner().GetLogin(), r.GetName(), r.GetName() != ""
	case plugins.EventCheckSuite:
		r := ev.CheckSuite.GetRepo()
		return r.GetOwner().GetLogin(), r.GetName(), r.GetName() != ""
	case plugins.EventCheckRun:
		r := ev.CheckRun.GetRepo()
		return r.GetOwner().GetLogin(), r.GetName(), r.GetName() != ""
	case plugins.EventPush:
		r := ev.Push.GetRepo()
		return r.GetOwner().GetName(), r.GetName(), r.GetName() != ""
	}
	return "", "", false
}

// stateClosed is the GitHub PR/issue state value for closed (and
// merged) PRs.
const stateClosed = "closed"

// closedPRNumber reports whether the event targets a PR known to be
// closed (covers merged PRs, since GitHub sets state to "closed" on
// merge). Returns the PR number for logging. Events without PR state
// in their payload (check_suite, check_run, push) return false.
func closedPRNumber(ev *plugins.Event) (int, bool) {
	switch ev.Type {
	case plugins.EventPullRequest:
		if ev.PullRequest == nil {
			return 0, false
		}
		pr := ev.PullRequest.GetPullRequest()
		return ev.PullRequest.GetNumber(), pr.GetState() == stateClosed
	case plugins.EventPullRequestReview:
		if ev.PullRequestReview == nil {
			return 0, false
		}
		pr := ev.PullRequestReview.GetPullRequest()
		return pr.GetNumber(), pr.GetState() == stateClosed
	case plugins.EventIssueComment:
		if ev.IssueComment == nil {
			return 0, false
		}
		issue := ev.IssueComment.GetIssue()
		if !issue.IsPullRequest() {
			return 0, false
		}
		return issue.GetNumber(), issue.GetState() == stateClosed
	case plugins.EventCheckSuite, plugins.EventCheckRun, plugins.EventPush:
		// These events don't carry PR state in the webhook payload, so
		// we can't tell here whether the PR is closed.
		return 0, false
	}
	return 0, false
}

// isMainBranchPush reports whether a push event targets the
// repository's default (main) branch.
func isMainBranchPush(p *github.PushEvent) bool {
	if p == nil {
		return false
	}
	ref := p.GetRef()
	def := p.GetRepo().GetDefaultBranch()
	if def == "" {
		return false
	}
	return ref == "refs/heads/"+def
}

// Event is an intermediate holder while we decode the webhook body.
type Event struct {
	Type plugins.EventType
	pr   *github.PullRequestEvent
	prr  *github.PullRequestReviewEvent
	ic   *github.IssueCommentEvent
	cs   *github.CheckSuiteEvent
	cr   *github.CheckRunEvent
	push *github.PushEvent
	inst int64
}

func (e *Event) decode(body []byte) error {
	switch e.Type {
	case plugins.EventPullRequest:
		e.pr = &github.PullRequestEvent{}
		if err := json.Unmarshal(body, e.pr); err != nil {
			return err
		}
		e.inst = e.pr.GetInstallation().GetID()
	case plugins.EventPullRequestReview:
		e.prr = &github.PullRequestReviewEvent{}
		if err := json.Unmarshal(body, e.prr); err != nil {
			return err
		}
		e.inst = e.prr.GetInstallation().GetID()
	case plugins.EventIssueComment:
		e.ic = &github.IssueCommentEvent{}
		if err := json.Unmarshal(body, e.ic); err != nil {
			return err
		}
		e.inst = e.ic.GetInstallation().GetID()
	case plugins.EventCheckSuite:
		e.cs = &github.CheckSuiteEvent{}
		if err := json.Unmarshal(body, e.cs); err != nil {
			return err
		}
		e.inst = e.cs.GetInstallation().GetID()
	case plugins.EventCheckRun:
		e.cr = &github.CheckRunEvent{}
		if err := json.Unmarshal(body, e.cr); err != nil {
			return err
		}
		e.inst = e.cr.GetInstallation().GetID()
	case plugins.EventPush:
		e.push = &github.PushEvent{}
		if err := json.Unmarshal(body, e.push); err != nil {
			return err
		}
		e.inst = e.push.GetInstallation().GetID()
	default:
		return fmt.Errorf("unsupported event type %q", e.Type)
	}
	return nil
}

func (e *Event) toPluginEvent() *plugins.Event {
	return &plugins.Event{
		Type:              e.Type,
		Installation:      e.inst,
		PullRequest:       e.pr,
		PullRequestReview: e.prr,
		IssueComment:      e.ic,
		CheckSuite:        e.cs,
		CheckRun:          e.cr,
		Push:              e.push,
	}
}

// CheckPullRequest builds a PR manager and uses it to merge it if it's conditions
// are ready. This function is intended to be called after any event that may
// set or alter the merge conditions.
func (a *App) CheckPullRequest(ctx context.Context, installID int64, repo *github.Repository, pr *github.PullRequest) error {
	// For some reason, some of objects returned from the go-github
	// module sometimes are missing fields, this is why we separate the
	// repo and pr into two arguments. These checks are here to ensure
	// the repo and pr have the mininimal fields required.
	if pr.GetNumber() == 0 {
		return fmt.Errorf("pull request missing number")
	}
	if repo.GetName() == "" {
		return fmt.Errorf("pull request missing name")
	}
	if repo.GetOwner().GetLogin() == "" {
		return fmt.Errorf("pull request missing owner login")
	}

	// Build a client to talk to the app installation
	client, err := a.InstallationClient(ctx, installID)
	if err != nil {
		return fmt.Errorf("creating installation client: %w", err)
	}

	cfg, err := a.cfgs.Config(ctx, installID, repo.GetOwner().GetLogin(), repo.GetName())
	if err != nil {
		clog.FromContext(ctx).WarnContext(ctx, "loading .miniprow.yaml, falling back to defaults", "err", err)
		cfg = config.Default()
	}
	signoffName, signoffEmail := a.SignoffIdentity()
	manager, err := pullrequest.NewManager(
		pullrequest.WithClient(client),
		pullrequest.WithMergeMethod(cfg.Merge.Method),
		pullrequest.WithRequiredLabels(cfg.RequiredLabels),
		pullrequest.WithRequireCI(cfg.IsRequireCI()),
		pullrequest.WithSignoff(signoffName, signoffEmail),
	)
	if err != nil {
		return fmt.Errorf("building PR manager: %w", err)
	}

	return manager.MergeIfReady(ctx, &pullrequest.PullRequest{
		Number:        pr.GetNumber(),
		Author:        pr.GetUser().GetLogin(),
		Owner:         repo.GetOwner().GetLogin(),
		Repo:          repo.GetName(),
		HeadCommitSHA: pr.GetHead().GetSHA(),
	})
}
