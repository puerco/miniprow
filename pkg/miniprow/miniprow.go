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
	"github.com/golang-jwt/jwt/v5"
	"github.com/google/go-github/v73/github"
	"github.com/gorilla/mux"

	"github.com/carabiner-dev/miniprow/pkg/config"
	"github.com/carabiner-dev/miniprow/pkg/miniprow/options"
	"github.com/carabiner-dev/miniprow/pkg/plugins"
	"github.com/carabiner-dev/miniprow/pkg/pullrequest"
)

// App represents the GitHub application
type App struct {
	config   *options.Config
	client   *http.Client
	registry *plugins.Registry
}

// New creates a new GitHub app instance
func New() (*App, error) {
	conf := options.NewConfig()
	if err := conf.Load(); err != nil {
		return nil, fmt.Errorf("loading configuration: %w", err)
	}

	return &App{
		config:   conf,
		client:   &http.Client{Timeout: 30 * time.Second},
		registry: plugins.NewRegistry(),
	}, nil
}

// RegisterPlugin adds a plugin to the app's dispatch registry.
func (a *App) RegisterPlugin(p plugins.Plugin) error {
	return a.registry.Register(p)
}

// baseLogger returns a process-wide logger. Keeps log lines structured
// and sends everything to stderr.
func baseLogger() *slog.Logger {
	return slog.New(slog.NewTextHandler(os.Stderr, nil))
}

// Start kickstarts the server to start serving requests
func (a *App) Start() error {
	if err := a.config.Validate(); err != nil {
		return fmt.Errorf("validating options: %w", err)
	}

	// Create the ruter to handle the calls
	router := mux.NewRouter()
	router.HandleFunc("/webhook", a.webhookHandler).Methods("POST")
	router.HandleFunc("/healthz", a.healthHandler).Methods("GET")

	ctx := clog.WithLogger(context.Background(), clog.New(baseLogger().Handler()))
	clog.FromContext(ctx).InfoContext(ctx, "starting GitHub App", "port", a.config.Port)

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

	if r.Method != http.MethodPost {
		http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
		return
	}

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

// dispatch decodes a webhook payload into a plugin event and routes it
// through the registry. Per-repo `.miniprow.yaml` loading is not yet
// wired; for now every repo gets the default config.
func (a *App) dispatch(ctx context.Context, eventType plugins.EventType, body []byte) {
	ev := &Event{Type: eventType}
	if err := ev.decode(body); err != nil {
		clog.FromContext(ctx).ErrorContext(ctx, "decoding event", "err", err)
		return
	}
	a.registry.Dispatch(ctx, ev.toPluginEvent(), config.Default())
}

// Event is an intermediate holder while we decode the webhook body.
type Event struct {
	Type plugins.EventType
	pr   *github.PullRequestEvent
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
		Type:         e.Type,
		Installation: e.inst,
		PullRequest:  e.pr,
		IssueComment: e.ic,
		CheckSuite:   e.cs,
		CheckRun:     e.cr,
		Push:         e.push,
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

	// Per-repo config loading is not yet wired; use defaults until
	// the config fetcher lands.
	cfg := config.Default()
	manager, err := pullrequest.NewManager(
		pullrequest.WithClient(client),
		pullrequest.WithMergeMethod(cfg.Merge.Method),
		pullrequest.WithRequiredLabels(cfg.RequiredLabels),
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
