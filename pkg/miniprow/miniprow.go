// SPDX-FileCopyrightText: Copyright 2025 Carabiner Systems, Inc
// SPDX-License-Identifier: Apache-2.0

// Package miniprow is the main package of the GitHub app
package miniprow

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"log"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/golang-jwt/jwt/v5"
	"github.com/google/go-github/v73/github"
	"github.com/gorilla/mux"

	"github.com/carabiner-dev/miniprow/pkg/miniprow/options"
	"github.com/carabiner-dev/miniprow/pkg/pullrequest"
)

// App represents the GitHub application
type App struct {
	config *options.Config
	client *http.Client
}

// New creates a new GitHub app instance
func New() (*App, error) {
	conf := options.NewConfig()
	if err := conf.Load(); err != nil {
		return nil, fmt.Errorf("loading configuration: %w", err)
	}

	return &App{
		config: conf,
		client: &http.Client{Timeout: 30 * time.Second},
	}, nil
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

	a.Log(context.Background(), "Starting GitHub App on port %s", a.config.Port)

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
	if r.Method != http.MethodPost {
		http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
		return
	}

	// Read the request body
	body, err := io.ReadAll(r.Body)
	if err != nil {
		log.Printf("Error reading request body: %v", err)
		http.Error(w, "Bad request", http.StatusBadRequest)
		return
	}

	// Verify webhook signature
	signature := r.Header.Get("X-Hub-Signature-256")
	if !a.verifySignature(body, signature) {
		a.Log(r.Context(), "Invalid webhook signature")
		http.Error(w, "Unauthorized", http.StatusUnauthorized)
		return
	}

	// Route to appropriate handler from the event header
	switch r.Header.Get("X-Github-Event") {
	case "pull_request":
		a.handlePullRequestEvent(body, w, r)
	case "issue_comment":
		a.handleCommentEvent(body, w, r)
	case "check_suite":
		a.handleCheckSuiteEvent(body, w, r)
	case "check_run":
		a.handleCheckRunEvent(body, w, r)
	case "installation":
		a.handleInstallationEvent(body, w, r)
	case "installation_repositories":
		a.handleInstallationRepositoriesEvent(body, w, r)
	default:
		log.Printf("Unhandled event type: %s", r.Header.Get("X-Github-Event"))
		w.WriteHeader(http.StatusOK)
		w.Write([]byte("Event received but not handled")) //nolint:gosec,errcheck
	}
}

// Log calls the log package with sprintf parameters. It takes a context and at
// some point will extract data from it.
func (a *App) Log(_ context.Context, message string, params ...any) {
	log.Printf(message+"\n", params...)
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

	manager, err := pullrequest.NewManager(pullrequest.WithClient(client))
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
