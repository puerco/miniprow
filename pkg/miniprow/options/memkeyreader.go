// SPDX-FileCopyrightText: Copyright 2025 Carabiner Systems, Inc
// SPDX-License-Identifier: Apache-2.0

package options

import (
	"fmt"
	"os"
	"strings"
)

const keyEnvVar = "PRIVATE_KEY"

// MemKeyReader is a simple reader that reads a private key from a
// an environment variable
type MemKeyReader struct{}

// ReadKey reads a private key from the environment and returns it
func (m *MemKeyReader) ReadKey() ([]byte, error) {
	k := strings.TrimSpace(os.Getenv(envVarsPrefix + "_" + keyEnvVar))
	if k == "" {
		return nil, fmt.Errorf("unable to read key from env %s_%s", envVarsPrefix, keyEnvVar)
	}
	return []byte(k), nil
}
