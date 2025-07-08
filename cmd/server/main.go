// SPDX-FileCopyrightText: Copyright 2025 Carabiner Systems, Inc
// SPDX-License-Identifier: Apache-2.0

// Package main is the main server of the GitHub app.
package main

import (
	"log"

	"github.com/carabiner-dev/miniprow/pkg/miniprow"
)

func main() {
	server, err := miniprow.New()
	if err != nil {
		log.Fatalf("Failed to create app: %v", err)
	}

	if err := server.Start(); err != nil {
		log.Fatalf("Failed to start server: %v", err)
	}
}
