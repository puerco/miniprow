// SPDX-FileCopyrightText: Copyright 2025 Carabiner Systems, Inc
// SPDX-License-Identifier: Apache-2.0

// Package options houses the server configuration and utilities to handle
// and load them.
package options

import (
	"errors"
	"fmt"
	"os"
	"strings"
)

const envVarsPrefix = "MINIPROW"

// NewConfig creates a new server config with some defaults loaded.
func NewConfig() *Config {
	return &Config{
		Port:      "8000",
		ApiHost:   "api.github.com", // Hostname is configurable for GH enteprise
		AppSlug:   "miniprow",
		KeyReader: &MemKeyReader{},
	}
}

// Config holds the server configuration
type Config struct {
	KeyReader      KeyReader
	Port           string
	PrivateKeyPath string

	ApiHost string //nolint:revive

	WebhookSecret string
	AppID         string
	// AppSlug is the GitHub App's slug (the value GitHub uses to build
	// the bot account `<slug>[bot]`). Combined with AppID it forms the
	// bot's signoff identity for merge commits.
	AppSlug    string
	PrivateKey []byte
}

// KeyReader abstracts a mechanism to read the app private key. It is separate
// from other settings as in the future we may want to pull this from a secret
// manager system.
type KeyReader interface {
	ReadKey() ([]byte, error)
}

// Validate checks the configuration and returns an error if something is missing
func (c *Config) Validate() error {
	errs := []error{}

	// Validate required environment variables
	if c.WebhookSecret == "" {
		return fmt.Errorf(envVarsPrefix + "_WEBHOOK_SECRET is required")
	}
	if c.AppID == "" {
		return fmt.Errorf(envVarsPrefix + "_APP_ID is required")
	}
	if len(c.PrivateKey) == 0 {
		return fmt.Errorf(envVarsPrefix + "_PRIVATE_KEY is required")
	}

	return errors.Join(errs...)
}

// Load loads the server configuration from the environment
func (c *Config) Load() error {
	if p := os.Getenv(envVarsPrefix + "_PORT"); p != "" {
		c.Port = p
	}
	c.WebhookSecret = strings.TrimSpace(os.Getenv(envVarsPrefix + "_WEBHOOK_SECRET"))
	c.AppID = strings.TrimSpace(os.Getenv(envVarsPrefix + "_APP_ID"))
	if s := strings.TrimSpace(os.Getenv(envVarsPrefix + "_APP_SLUG")); s != "" {
		c.AppSlug = s
	}

	if c.KeyReader == nil {
		return errors.New("no key reader defined, unable to read private key")
	}

	privateKey, err := c.KeyReader.ReadKey()
	if err != nil {
		return fmt.Errorf("reading provate key: %w", err)
	}

	c.PrivateKey = privateKey
	return nil
}
