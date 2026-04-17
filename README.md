<p align="center">
  <img src="docs/miniprow-legend.png" alt="miniprow" width="400">
</p>

# miniprow

miniprow is a GitHub App that implements a subset of the
[Kubernetes Prow](https://prow.k8s.io/command-help) chatops interface
and multi-stakeholder review process. It is designed for teams that want
Prow-style `/lgtm` and `/approve` workflows without running a full Prow
deployment.

## How it works

Pull requests merge when a set of conditions are met. By default,
miniprow requires:

- The **`lgtm`** label (added via `/lgtm` or a GitHub UI approval from
  a reviewer).
- The **`approved`** label (added via `/approve` or a GitHub UI approval
  from an OWNERS approver).
- All **CI checks** passing.
- No **`do-not-merge/hold`** label present.

Everything is driven by two files in the repository:

- **OWNERS** (and optional **OWNERS_ALIASES**) — defines who can approve
  and review, following the
  [Kubernetes OWNERS spec](https://www.kubernetes.dev/docs/guide/owners/).
- **.miniprow.yaml** — optional per-repo configuration. Falls back to an
  org-wide config in the `.github` repository, then to built-in defaults.

miniprow is stateless: every decision is recomputed from the current PR
state on each webhook event.

## Slash Commands

| Command | Description |
|---|---|
| `/lgtm` | Add the `lgtm` label |
| `/lgtm cancel` | Remove the `lgtm` label |
| `/approve` | Add the `approved` label (requires OWNERS approver) |
| `/approve cancel` | Remove the `approved` label |
| `/hold` | Block merge with the `do-not-merge/hold` label |
| `/hold cancel` | Remove the hold |
| `/assign @user` | Assign OWNERS reviewers/approvers to the PR |
| `/assign` | Assign yourself |
| `/unassign @user` | Remove assignees |
| `/override` | Bypass failing check runs (authorized users only) |
| `/override cancel` | Remove the override |
| `/help` | Show available commands |
| `/help <plugin>` | Show help for a specific plugin |
| `/help repo-setup` | Check if the repo is configured correctly |

Multiple commands can appear in a single comment. See
[docs/commands.md](docs/commands.md) for full details.

## Plugins

miniprow uses a plugin architecture. Each plugin handles specific events
and declares its required labels. The following plugins are enabled by
default:

| Plugin | Description |
|---|---|
| [lgtm](docs/plugins/lgtm.md) | Manages the `lgtm` label via `/lgtm` commands |
| [approve](docs/plugins/approve.md) | Manages the `approved` label via `/approve` commands and OWNERS |
| [stale-lgtm](docs/plugins/stale-lgtm.md) | Removes `lgtm` when new commits are pushed |
| [review](docs/plugins/review.md) | Maps GitHub UI approvals to labels based on OWNERS roles |
| [merge-status](docs/plugins/merge-status.md) | Posts a `miniprow` check run reflecting merge readiness |
| [hold](docs/plugins/hold.md) | Blocks merge via `/hold` (negative label) |
| [assign](docs/plugins/assign.md) | Manages PR assignees via `/assign` and `/unassign` |
| [override](docs/plugins/override.md) | Bypasses failing checks via `/override` |
| [help](docs/plugins/help.md) | Responds to `/help` commands |

## Configuration

Create a `.miniprow.yaml` in the repo root (or in the org's `.github`
repo for org-wide defaults):

```yaml
# All fields are optional — these are the defaults.
plugins: [lgtm, approve, merge, stale-lgtm, merge-status, review, hold, override, assign, help]
required_labels: [lgtm, approved]
admins_are_approvers: true  # treat repo admins as OWNERS approvers

lgtm:
  allow_author: false        # let any OWNERS reviewer/approver self-lgtm
  self_allow: []             # restrict self-lgtm to these users (implies allow_author)
  auto_apply: false          # auto-apply lgtm for users who can self-lgtm

approve:
  allow_author: false        # let any OWNERS approver self-approve
  self_allow: []             # restrict self-approve to these users (implies allow_author)
  auto_apply: false          # auto-apply approved for users who can self-approve

review:
  approver_labels: [lgtm, approved]  # labels for GitHub UI approval by OWNERS approver
  reviewer_labels: [lgtm]            # labels for GitHub UI approval by OWNERS reviewer

override:
  allow: []  # users who may /override (empty = disabled)

merge:
  method: merge  # merge | squash | rebase
```

## OWNERS files

miniprow reads OWNERS files from the repository's **main branch** (never
from the PR). The format follows the
[Kubernetes OWNERS spec](https://www.kubernetes.dev/docs/guide/owners/):

```yaml
approvers:
  - alice
  - team-leads  # resolved via OWNERS_ALIASES

reviewers:
  - bob
  - carol

options:
  no_parent_owners: true  # stop inheriting from parent directories
```

Aliases are defined in `OWNERS_ALIASES` at the repo root:

```yaml
aliases:
  team-leads:
    - alice
    - dave
```

## Repository Setup

1. **Install the GitHub App** on your organization or repository.

2. **Create an OWNERS file** in the repo root listing your approvers and
   reviewers.

3. **Configure branch protection** to require the `miniprow` status
   check (prevents manual merges):

   ```bash
   gh api repos/{owner}/{repo}/branches/main/protection \
     --method PUT --input - <<'EOF'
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

4. Optionally create a `.miniprow.yaml` to customize behavior.

5. Use `/help repo-setup` on any PR to verify the configuration.

## GitHub App Permissions

See [docs/permissions.md](docs/permissions.md) for the full list of
required permissions and event subscriptions.

## Deployment

miniprow runs as a single container image, published to
`ghcr.io/carabiner-dev/miniprow` on each release. It requires the
following environment variables:

| Variable | Required | Default | Description |
|---|---|---|---|
| `MINIPROW_APP_ID` | Yes | — | GitHub App numeric ID |
| `MINIPROW_WEBHOOK_SECRET` | Yes | — | Webhook secret from the GitHub App settings |
| `MINIPROW_PRIVATE_KEY` | Yes | — | PEM-encoded private key (literal `\n` escape sequences are converted automatically) |
| `MINIPROW_PORT` | No | `8000` | HTTP port |

The webhook callback endpoint is `POST /webhook`. The health check
endpoint is `GET /healthz`.

## License

Miniprow is &copy; Copyright 2026 by Carabiner Systems, Inc. It is
released under the [Apache-2.0 License](LICENSE). Feel free to
open issues or send patches!
