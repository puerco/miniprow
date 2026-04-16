// SPDX-FileCopyrightText: Copyright 2025 Carabiner Systems, Inc
// SPDX-License-Identifier: Apache-2.0

package miniprow

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"

	"github.com/google/go-github/v84/github"
	"github.com/jferrl/go-githubauth"
	"golang.org/x/oauth2"
)

// getInstallationAccessToken gets an access token for a specific installation
func (a *App) getInstallationAccessToken(ctx context.Context, installationID int64) (string, error) {
	// Generate JWT for app authentication
	jwt, err := a.generateJWT()
	if err != nil {
		return "", fmt.Errorf("failed to generate JWT: %w", err)
	}

	// Create request to get installation access token
	url := fmt.Sprintf("https://api.github.com/app/installations/%d/access_tokens", installationID)
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, url, nil)
	if err != nil {
		return "", fmt.Errorf("failed to create request: %w", err)
	}

	// Set headers
	req.Header.Set("Authorization", "Bearer "+jwt)
	req.Header.Set("Accept", "application/vnd.github.v3+json")
	req.Header.Set("User-Agent", "GitHub-App")

	// Make request
	resp, err := a.client.Do(req)
	if err != nil {
		return "", fmt.Errorf("failed to make request: %w", err)
	}
	defer resp.Body.Close() //nolint:errcheck

	if resp.StatusCode != http.StatusCreated {
		body, err := io.ReadAll(resp.Body)
		if err != nil {
			return "", fmt.Errorf("reading access token from response body: %w", err)
		}
		return "", fmt.Errorf("failed to get access token: %s - %s", resp.Status, string(body))
	}

	// Parse response
	var result struct {
		Token string `json:"token"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&result); err != nil {
		return "", fmt.Errorf("failed to decode response: %w", err)
	}

	return result.Token, nil
}

type (
	// InstallationContextKey is the key to look for the installation in the context
	InstallationContextKey struct{}

	// InstallationConext is a struct to store data about the installation in the context
	InstallationConext struct {
		ID int64
	}
)

// InstallationClient returns a GitHub client configured with an installation's
// credentials and a token source to renew it
func (a *App) InstallationClient(ctx context.Context, installID int64) (*github.Client, error) {
	appid, err := strconv.Atoi(a.config.AppID)
	if err != nil {
		return nil, err
	}
	appTokenSource, err := githubauth.NewApplicationTokenSource(int64(appid), a.config.PrivateKey)
	if err != nil {
		return nil, fmt.Errorf("creating application token source: %w", err)
	}

	installationTokenSource := githubauth.NewInstallationTokenSource(installID, appTokenSource)

	httpClient := oauth2.NewClient(ctx, installationTokenSource)

	return github.NewClient(httpClient), nil
}

// InstallationCall calls the github api using the installation access token
func (a *App) InstallationCall(ctx context.Context, method, endpoint string, body io.Reader) (*http.Response, error) {
	// Read the installation data from the context
	installation, ok := ctx.Value(InstallationContextKey{}).(InstallationConext)
	if !ok {
		return nil, errors.New("unable to read installation from context")
	}

	// Get installation access token
	accessToken, err := a.getInstallationAccessToken(ctx, installation.ID)
	if err != nil {
		return nil, fmt.Errorf("getting installation access token: %w", err)
	}

	urlString := fmt.Sprintf("https://%s/%s", a.config.ApiHost, strings.TrimPrefix(endpoint, "/"))
	req, err := http.NewRequestWithContext(ctx, method, urlString, body)
	if err != nil {
		return nil, fmt.Errorf("creating request: %w", err)
	}

	req.Header.Set("Authorization", "token "+accessToken)
	req.Header.Set("Accept", "application/vnd.github.v3+json")
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("User-Agent", "GitHub-App")

	return http.DefaultClient.Do(req)
}
