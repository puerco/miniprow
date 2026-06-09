// SPDX-FileCopyrightText: Copyright 2025 Carabiner Systems, Inc
// SPDX-License-Identifier: Apache-2.0

// Package help implements the /help slash command. It lists available
// commands, shows per-plugin help, and provides a repo-setup diagnostic
// that checks whether a repository is configured correctly for miniprow.
package help

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"strings"

	"github.com/chainguard-dev/clog"
	"github.com/google/go-github/v84/github"

	"github.com/carabiner-dev/miniprow/pkg/commands"
	"github.com/carabiner-dev/miniprow/pkg/config"
	"github.com/carabiner-dev/miniprow/pkg/plugins"
)

// Name is the plugin's registry identifier.
const Name = "help"

// Plugin implements plugins.Plugin.
type Plugin struct {
	factory  plugins.ClientFactory
	registry *plugins.Registry
	appID    string
}

// New returns a help plugin. appID is the numeric ID of the running
// GitHub App; the repo-setup diagnostic uses it to pin the `miniprow`
// required status check to this app so branch protection matches the
// check runs this app actually posts.
func New(factory plugins.ClientFactory, registry *plugins.Registry, appID string) *Plugin {
	return &Plugin{factory: factory, registry: registry, appID: appID}
}

// Name implements plugins.Plugin.
func (*Plugin) Name() string { return Name }

// Help implements plugins.HelpProvider.
func (*Plugin) Help() string {
	return `**help** — Shows help information

**Commands:**
- ` + "`/help`" + ` — lists all available commands
- ` + "`/help <plugin>`" + ` — shows help for a specific plugin
- ` + "`/<command> help`" + ` — same as ` + "`/help <command>`" + `
- ` + "`/help repo-setup`" + ` — checks if the repo is configured correctly for miniprow`
}

// Handles implements plugins.Plugin.
func (*Plugin) Handles(t plugins.EventType) bool {
	return t == plugins.EventIssueComment
}

// Handle implements plugins.Plugin.
func (p *Plugin) Handle(ctx context.Context, ev *plugins.Event, cfg *config.Config) error {
	ic := ev.IssueComment
	if ic == nil {
		return errors.New("issue comment payload missing")
	}
	if !ic.GetIssue().IsPullRequest() {
		return nil
	}
	if ic.GetAction() != "created" {
		return nil
	}

	cmds := commands.Parse(ic.GetComment().GetBody())
	var cmd *commands.Command
	for i := range cmds {
		if cmds[i].Name == Name {
			cmd = &cmds[i]
			break
		}
	}
	if cmd == nil {
		return nil
	}

	owner := ic.GetRepo().GetOwner().GetLogin()
	repo := ic.GetRepo().GetName()
	number := ic.GetIssue().GetNumber()

	client, err := p.factory.InstallationClient(ctx, ev.Installation)
	if err != nil {
		return fmt.Errorf("creating installation client: %w", err)
	}

	var body string
	if len(cmd.Args) == 0 {
		body = p.generalHelp(cfg)
	} else {
		topic := strings.ToLower(cmd.Args[0])
		if topic == "repo-setup" {
			body = p.repoSetup(ctx, client, owner, repo, cfg)
		} else {
			body = p.pluginHelp(topic)
		}
	}

	return postComment(ctx, client, owner, repo, number, body)
}

func (p *Plugin) generalHelp(cfg *config.Config) string {
	var b strings.Builder
	b.WriteString("### miniprow help\n\n")
	b.WriteString("**Available commands:**\n\n")
	b.WriteString("| Command | Description |\n")
	b.WriteString("|---|---|\n")
	b.WriteString("| `/lgtm` | Add the `lgtm` label (looks good to me) |\n")
	b.WriteString("| `/lgtm cancel` | Remove the `lgtm` label |\n")
	b.WriteString("| `/approve` | Add the `approved` label (requires OWNERS approver) |\n")
	b.WriteString("| `/approve cancel` | Remove the `approved` label |\n")
	b.WriteString("| `/hold` | Add the `do-not-merge/hold` label, blocking merge |\n")
	b.WriteString("| `/hold cancel` | Remove the `do-not-merge/hold` label |\n")
	b.WriteString("| `/override` | Bypass failing check runs (authorized users only) |\n")
	b.WriteString("| `/override cancel` | Remove the check override |\n")
	b.WriteString("| `/verify` | Re-check all merge requirements; merge if ready, else report what's missing |\n")
	b.WriteString("| `/verify labels` | Audit and report the label conditions |\n")
	b.WriteString("| `/verify policy` | Re-evaluate the AMPEL policies |\n")
	b.WriteString("| `/assign @user` | Assign OWNERS reviewers/approvers to the PR |\n")
	b.WriteString("| `/assign` | Assign yourself |\n")
	b.WriteString("| `/unassign @user` | Remove assignees |\n")
	b.WriteString("| `/help` | Show this help |\n")
	b.WriteString("| `/help <plugin>` | Show help for a specific plugin |\n")
	b.WriteString("| `/<command> help` | Same: `/lgtm help` shows the lgtm help |\n")
	b.WriteString("| `/help repo-setup` | Check repository configuration |\n")
	b.WriteString("\n**Enabled plugins:** ")
	b.WriteString(strings.Join(cfg.Plugins, ", "))
	b.WriteString("\n\n**Required labels for merge:** ")
	b.WriteString(strings.Join(cfg.RequiredLabels, ", "))
	b.WriteString("\n")
	return b.String()
}

// commandAliases maps command names to the plugin that implements them
// when the two differ, so "/unassign help" and "/help unassign" find
// the right plugin.
var commandAliases = map[string]string{
	"unassign": "assign",
	"retest":   "policy",
}

func (p *Plugin) pluginHelp(topic string) string {
	if alias, ok := commandAliases[topic]; ok {
		topic = alias
	}
	plugin := p.registry.Get(topic)
	if plugin == nil {
		return fmt.Sprintf("Unknown plugin %q. Use `/help` to see available plugins.", topic)
	}
	hp, ok := plugin.(plugins.HelpProvider)
	if !ok {
		return fmt.Sprintf("Plugin %q does not provide help text.", topic)
	}
	return hp.Help()
}

func (p *Plugin) repoSetup(ctx context.Context, client *github.Client, owner, repo string, cfg *config.Config) string {
	log := clog.FromContext(ctx)
	var issues []string
	var ok []string

	// Check OWNERS file exists.
	if fileExists(ctx, client, owner, repo, "OWNERS") {
		ok = append(ok, "OWNERS file exists")
	} else {
		issues = append(issues, "No `OWNERS` file found in the repository root. Create one to define approvers and reviewers.")
	}

	// Check .miniprow.yaml exists (in repo or org).
	switch {
	case fileExists(ctx, client, owner, repo, config.ConfigFile):
		ok = append(ok, ".miniprow.yaml found in repo")
	case fileExists(ctx, client, owner, config.OrgConfigRepo, config.ConfigFile):
		ok = append(ok, ".miniprow.yaml found in org .github repo (no repo-level override)")
	default:
		ok = append(ok, "No .miniprow.yaml found (using built-in defaults)")
	}

	// Check required labels exist.
	existing := labelSet(ctx, client, owner, repo)
	for _, l := range cfg.RequiredLabels {
		if _, found := existing[strings.ToLower(l)]; found {
			ok = append(ok, fmt.Sprintf("Label `%s` exists", l))
		} else {
			issues = append(issues, fmt.Sprintf("Label `%s` does not exist. It will be auto-created on the first event.", l))
		}
	}

	// Check branch protection (best-effort — may fail without admin perms).
	branchProtectionOK := false
	protection, resp, err := client.Repositories.GetBranchProtection(ctx, owner, repo, "main")
	if err != nil {
		if resp != nil && (resp.StatusCode == http.StatusNotFound || resp.StatusCode == http.StatusForbidden) {
			issues = append(issues, "Branch protection is not configured on `main` (or the app lacks permission to read it). "+
				"To prevent manual merges, add `miniprow` as a required status check:\n"+
				p.protectionSetupCmd(owner, repo))
		} else {
			log.WarnContext(ctx, "checking branch protection", "err", err)
			issues = append(issues, "Could not check branch protection: "+err.Error())
		}
	} else {
		checks := protection.GetRequiredStatusChecks()
		if checks != nil && checks.Contexts != nil {
			for _, c := range *checks.Contexts {
				if c == "miniprow" {
					branchProtectionOK = true
					break
				}
			}
		}
		if branchProtectionOK {
			ok = append(ok, "Branch protection requires `miniprow` check")
			if protection.GetEnforceAdmins().Enabled {
				ok = append(ok, "Enforce admins is enabled")
			} else {
				issues = append(issues, "Enforce admins is **disabled** — admins can bypass the miniprow check. Consider enabling it.")
			}
		} else {
			issues = append(issues, "Branch protection exists but `miniprow` is not a required status check. Add it to prevent manual merges.")
		}
	}

	// Build report.
	var b strings.Builder
	b.WriteString("### miniprow repo-setup check\n\n")
	if len(ok) > 0 {
		for _, s := range ok {
			fmt.Fprintf(&b, "- :white_check_mark: %s\n", s)
		}
	}
	if len(issues) > 0 {
		b.WriteString("\n**Issues found:**\n\n")
		for _, s := range issues {
			fmt.Fprintf(&b, "- :warning: %s\n", s)
		}
	} else {
		b.WriteString("\nNo issues found! The repository is fully configured.\n")
	}
	return b.String()
}

func fileExists(ctx context.Context, client *github.Client, owner, repo, path string) bool {
	_, _, resp, err := client.Repositories.GetContents(ctx, owner, repo, path, nil)
	if err != nil {
		return false
	}
	return resp.StatusCode == http.StatusOK
}

func labelSet(ctx context.Context, client *github.Client, owner, repo string) map[string]struct{} {
	out := map[string]struct{}{}
	opt := &github.ListOptions{PerPage: 100}
	for {
		labels, resp, err := client.Issues.ListLabels(ctx, owner, repo, opt)
		if err != nil {
			break
		}
		for _, l := range labels {
			out[strings.ToLower(l.GetName())] = struct{}{}
		}
		if resp == nil || resp.NextPage == 0 {
			break
		}
		opt.Page = resp.NextPage
	}
	return out
}

// protectionSetupCmd returns a copy-pasteable `gh` command that configures
// branch protection on main with `miniprow` as a required status check.
// When the running app's ID is known it pins the check to that app via the
// `checks` field, because GitHub matches a required check by context *and*
// app ID — an unpinned context can be satisfied (or blocked) by a check run
// from a different app of the same name. When the ID is unknown or
// non-numeric it falls back to the app-agnostic `contexts` form.
func (p *Plugin) protectionSetupCmd(owner, repo string) string {
	required := `{"strict":true,"contexts":["miniprow"]}`
	if _, err := strconv.Atoi(p.appID); err == nil {
		required = `{"strict":true,"checks":[{"context":"miniprow","app_id":` + p.appID + `}]}`
	}
	body := `{"required_status_checks":` + required + `,"enforce_admins":true,"required_pull_request_reviews":null,"restrictions":null}`
	return "```\ngh api repos/" + owner + "/" + repo + "/branches/main/protection \\\n" +
		"  --method PUT --input - <<'EOF'\n" + body + "\nEOF\n```"
}

func postComment(ctx context.Context, client *github.Client, owner, repo string, number int, body string) error {
	_, _, err := client.Issues.CreateComment(ctx, owner, repo, number, &github.IssueComment{
		Body: github.Ptr(body),
	})
	if err != nil {
		return fmt.Errorf("posting comment: %w", err)
	}
	return nil
}
