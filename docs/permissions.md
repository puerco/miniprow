# GitHub App Permissions

This document lists the permissions and event subscriptions required by
the miniprow GitHub App.

## Repository Permissions

| Permission | Access | Used by |
|---|---|---|
| **Contents** | Read | `Repositories.GetContents` — fetching OWNERS, OWNERS_ALIASES, and .miniprow.yaml from the main branch |
| **Pull requests** | Write | `PullRequests.Get`, `PullRequests.ListFiles`, `PullRequests.Merge` |
| **Checks** | Read | `Checks.ListCheckRunsForRef` — verifying all checks pass before merge |
| **Issues** | Write | `Issues.AddLabelsToIssue`, `Issues.RemoveLabelForIssue`, `Issues.ListLabelsByIssue`, `Issues.CreateComment` (labels and comments use the Issues API even for PRs) |
| **Members** | Read | `Repositories.IsCollaborator` — checking if a commenter is a repo collaborator or org member |

## Event Subscriptions

The app must be subscribed to the following webhook events:

| Event | Purpose |
|---|---|
| `pull_request` | Triggers merge checks on open/synchronize/reopen; stale-lgtm plugin removes the `lgtm` label on new commits |
| `issue_comment` | Dispatches `/lgtm` and `/approve` slash commands from PR comments |
| `check_suite` | Triggers merge evaluation when a check suite completes |
| `check_run` | Triggers merge evaluation when individual check runs complete |
| `push` | Invalidates the OWNERS and .miniprow.yaml caches when changes land on the main branch |
