// SPDX-FileCopyrightText: Copyright 2025 Carabiner Systems, Inc
// SPDX-License-Identifier: Apache-2.0

package help

import (
	"context"
	"strings"
	"testing"

	"github.com/carabiner-dev/miniprow/pkg/config"
	"github.com/carabiner-dev/miniprow/pkg/plugins"
)

const (
	stubAssign     = "assign"
	stubAssignHelp = "assign plugin help"
)

// stubPlugin is a minimal Plugin + HelpProvider for registry tests.
type stubPlugin struct {
	name string
	help string
}

func (s *stubPlugin) Name() string { return s.name }

func (*stubPlugin) Handles(plugins.EventType) bool { return false }

func (s *stubPlugin) Help() string { return s.help }

func (*stubPlugin) Handle(context.Context, *plugins.Event, *config.Config) error {
	return nil
}

func TestPluginHelpResolvesCommandAliases(t *testing.T) {
	t.Parallel()

	reg := plugins.NewRegistry()
	for _, s := range []*stubPlugin{
		{name: stubAssign, help: stubAssignHelp},
		{name: "policy", help: "policy plugin help"},
	} {
		if err := reg.Register(s); err != nil {
			t.Fatalf("register %s: %v", s.name, err)
		}
	}
	p := New(nil, reg, "")

	for topic, want := range map[string]string{
		stubAssign: stubAssignHelp,
		"unassign": stubAssignHelp,
		"retest":   "policy plugin help",
	} {
		if got := p.pluginHelp(topic); got != want {
			t.Errorf("pluginHelp(%q) = %q, want %q", topic, got, want)
		}
	}
	if got := p.pluginHelp("nope"); !strings.Contains(got, "Unknown plugin") {
		t.Errorf("pluginHelp(nope) should report unknown plugin, got %q", got)
	}
}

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
