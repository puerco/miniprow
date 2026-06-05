// SPDX-FileCopyrightText: Copyright 2025 Carabiner Systems, Inc
// SPDX-License-Identifier: Apache-2.0

package help

import (
	"strings"
	"testing"
)

func TestProtectionSetupCmdPinsAppID(t *testing.T) {
	t.Parallel()

	p := New(nil, nil, "3418766")
	cmd := p.protectionSetupCmd("carabiner-dev", "unpack")

	if !strings.Contains(cmd, `"checks":[{"context":"miniprow","app_id":3418766}]`) {
		t.Fatalf("command should pin miniprow to the running app id:\n%s", cmd)
	}
	if strings.Contains(cmd, `"contexts"`) {
		t.Fatalf("command should not use the unpinned contexts form:\n%s", cmd)
	}
	if !strings.Contains(cmd, "repos/carabiner-dev/unpack/branches/main/protection") {
		t.Fatalf("command should target the repo's main protection:\n%s", cmd)
	}
}

func TestProtectionSetupCmdFallsBackWhenAppIDUnknown(t *testing.T) {
	t.Parallel()

	for _, id := range []string{"", "not-a-number"} {
		p := New(nil, nil, id)
		cmd := p.protectionSetupCmd("org", "repo")
		if !strings.Contains(cmd, `"contexts":["miniprow"]`) {
			t.Fatalf("appID %q: should fall back to contexts form:\n%s", id, cmd)
		}
		if strings.Contains(cmd, "app_id") {
			t.Fatalf("appID %q: should not emit an app_id pin:\n%s", id, cmd)
		}
	}
}
