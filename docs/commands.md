# Slash Commands

miniprow responds to slash commands typed as comments on pull requests.
Multiple commands can appear in a single comment, each on its own line.
Lines starting with `>` (quoted replies) are ignored to prevent
re-execution of quoted commands.

| Command | Description |
|---|---|
| `/lgtm` | Adds the `lgtm` label (Looks Good To Me) |
| `/lgtm cancel` | Removes the `lgtm` label |
| `/approve` | Adds the `approved` label (requires OWNERS approver for all changed files) |
| `/approve cancel` | Removes the `approved` label |
| `/hold` | Adds the `do-not-merge/hold` label, preventing merge |
| `/hold cancel` | Removes the `do-not-merge/hold` label |
| `/assign @user1 @user2` | Assigns users to the PR (must be in OWNERS) |
| `/assign` | Assigns yourself |
| `/unassign @user1` | Removes users from the PR |
| `/unassign` | Removes yourself |
| `/override` | Bypasses failing check runs (authorized users only) |
| `/override cancel` | Removes the check override |
| `/help` | Lists all available commands and enabled plugins |
| `/help <plugin>` | Shows detailed help for a specific plugin |
| `/help repo-setup` | Checks if the repository is configured correctly for miniprow |

## Who can use commands

- `/lgtm` — repository collaborators, org members, or anyone listed as
  a reviewer or approver in OWNERS.
- `/approve` — only users listed as approvers in OWNERS for all files
  changed by the PR.
- `/hold` — the PR author, or any OWNERS reviewer/approver for the
  changed files.
- `/assign` — anyone (but assignees must be OWNERS reviewers/approvers).
- `/unassign` — anyone.
- `/override` — only users listed in `override.allow` in `.miniprow.yaml`.
- `/help` — anyone.

## Notes

- PR authors cannot `/lgtm` their own PRs by default (configurable via
  `lgtm.allow_author` in `.miniprow.yaml`).
- PR authors cannot `/approve` their own PRs.
- The `lgtm` label is automatically removed when new commits are pushed
  to the PR (stale-lgtm behaviour).
