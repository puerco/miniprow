// SPDX-FileCopyrightText: Copyright 2025 Carabiner Systems, Inc
// SPDX-License-Identifier: Apache-2.0

package plugins

import (
	"context"
	"errors"
	"reflect"
	"slices"
	"testing"

	"github.com/carabiner-dev/miniprow/pkg/config"
)

const pluginLGTM = "lgtm"

type testPlugin struct {
	name    string
	types   []EventType
	err     error
	handled int
}

func (p *testPlugin) Name() string { return p.name }
func (p *testPlugin) Handles(t EventType) bool {
	return slices.Contains(p.types, t)
}

func (p *testPlugin) Handle(_ context.Context, _ *Event, _ *config.Config) error {
	p.handled++
	return p.err
}

func TestRegisterAndNames(t *testing.T) {
	t.Parallel()
	r := NewRegistry()

	if err := r.Register(&testPlugin{name: pluginLGTM}); err != nil {
		t.Fatal(err)
	}
	if err := r.Register(&testPlugin{name: "approve"}); err != nil {
		t.Fatal(err)
	}
	if err := r.Register(&testPlugin{name: pluginLGTM}); err == nil {
		t.Fatal("expected duplicate error")
	}
	if err := r.Register(nil); err == nil {
		t.Fatal("expected nil plugin error")
	}
	if err := r.Register(&testPlugin{name: ""}); err == nil {
		t.Fatal("expected empty-name error")
	}

	got := r.Names()
	want := []string{pluginLGTM, "approve"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("got=%v want=%v", got, want)
	}
}

func TestDispatchRespectsHandlesAndConfig(t *testing.T) {
	t.Parallel()
	r := NewRegistry()

	a := &testPlugin{name: "a", types: []EventType{EventIssueComment}}
	b := &testPlugin{name: "b", types: []EventType{EventIssueComment}}
	c := &testPlugin{name: "c", types: []EventType{EventPullRequest}}
	for _, p := range []Plugin{a, b, c} {
		if err := r.Register(p); err != nil {
			t.Fatal(err)
		}
	}

	cfg := &config.Config{Plugins: []string{"a", "c"}}
	cfg.Merge.Method = config.MergeMethodMerge

	r.Dispatch(context.Background(), &Event{Type: EventIssueComment}, cfg)

	if a.handled != 1 {
		t.Errorf("a.handled=%d want 1", a.handled)
	}
	if b.handled != 0 {
		t.Errorf("b.handled=%d want 0 (disabled in config)", b.handled)
	}
	if c.handled != 0 {
		t.Errorf("c.handled=%d want 0 (wrong event type)", c.handled)
	}
}

func TestDispatchContinuesOnPluginError(t *testing.T) {
	t.Parallel()
	r := NewRegistry()

	bad := &testPlugin{name: "bad", types: []EventType{EventPullRequest}, err: errors.New("boom")}
	good := &testPlugin{name: "good", types: []EventType{EventPullRequest}}
	for _, p := range []Plugin{bad, good} {
		if err := r.Register(p); err != nil {
			t.Fatal(err)
		}
	}

	cfg := &config.Config{Plugins: []string{"bad", "good"}, Merge: config.MergeConfig{Method: config.MergeMethodMerge}}
	r.Dispatch(context.Background(), &Event{Type: EventPullRequest}, cfg)

	if bad.handled != 1 || good.handled != 1 {
		t.Fatalf("handled: bad=%d good=%d", bad.handled, good.handled)
	}
}

func TestDispatchNilsAreNoOps(t *testing.T) {
	t.Parallel()
	r := NewRegistry()
	p := &testPlugin{name: "a", types: []EventType{EventPullRequest}}
	if err := r.Register(p); err != nil {
		t.Fatal(err)
	}

	r.Dispatch(context.Background(), nil, &config.Config{})
	r.Dispatch(context.Background(), &Event{Type: EventPullRequest}, nil)
	if p.handled != 0 {
		t.Fatalf("should not have been called: %d", p.handled)
	}
}
