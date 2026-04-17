# GitHub App Permissions

This document lists the permissions and event subscriptions required by
the miniprow GitHub App.

## Repository Permissions

| Permission | Access | Used by |
|---|---|---|
| **Contents** | Read & Write | `Repositories.GetContents` — fetching OWNERS, OWNERS_ALIASES, and .miniprow.yaml from the main branch; `PullRequests.Merge` — merging PRs requires write access to create the merge commit |
| **Pull requests** | Write | `PullRequests.Get`, `PullRequests.ListFiles`, `PullRequests.Merge` |
| **Checks** | Read & Write | `Checks.ListCheckRunsForRef` — verifying all checks pass before merge; `Checks.CreateCheckRun` — posting the `miniprow` merge-readiness check on PRs |
| **Issues** | Write | `Issues.AddLabelsToIssue`, `Issues.RemoveLabelForIssue`, `Issues.ListLabelsByIssue`, `Issues.CreateComment` (labels and comments use the Issues API even for PRs) |
| **Members** | Read | `Repositories.IsCollaborator` — checking if a commenter is a repo collaborator or org member; `Repositories.GetPermissionLevel` — checking if a user is a repo admin (for `admins_are_approvers`) |

## Event Subscriptions

The app must be subscribed to the following webhook events:

| Event | Purpose |
|---|---|
| `pull_request` | Triggers merge checks on open/synchronize/reopen/labeled/unlabeled; stale-lgtm plugin removes the `lgtm` label on new commits; merge-status plugin updates the check run |
| `issue_comment` | Dispatches `/lgtm` and `/approve` slash commands from PR comments |
| `check_suite` | Triggers merge evaluation when a check suite completes |
| `pull_request_review` | Maps GitHub UI approvals to miniprow labels based on OWNERS roles |
| `check_run` | Triggers merge evaluation when individual check runs complete |
| `push` | Invalidates the OWNERS and .miniprow.yaml caches when changes land on the main branch |

## Branch Protection Setup

To prevent manual merges, configure branch protection on `main` to
require the `miniprow` status check. This can be done via the GitHub
UI or with the `gh` CLI:

```bash
gh api repos/{owner}/{repo}/branches/main/protection \
  --method PUT \
  --input - <<'EOF'
{
  "required_status_checks": {
    "strict": true,
    "contexts": ["miniprow"]
  },
  "enforce_admins": true,
  "required_pull_request_reviews": null,
  "restrictions": null
}
EOF
```

- **`required_status_checks.contexts`**: `["miniprow"]` — the check run
  posted by the `merge-status` plugin must pass before merging.
- **`strict`**: the branch must be up to date with `main`.
- **`enforce_admins`**: even org/repo admins cannot bypass the check.
