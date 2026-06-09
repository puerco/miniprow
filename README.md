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
| `/verify` | Re-check all merge requirements; merge if ready, else report what's missing |
| `/verify labels` | Audit and report the label conditions |
| `/verify policy` | Re-evaluate the AMPEL policies |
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
| [verify](docs/plugins/verify.md) | On-demand merge verification via `/verify` |
| [help](docs/plugins/help.md) | Responds to `/help` commands |

## Configuration

Create a `.miniprow.yaml` in the repo root (or in the org's `.github`
repo for org-wide defaults):

```yaml
# All fields are optional — these are the defaults.
plugins: [lgtm, approve, merge, stale-lgtm, merge-status, review, hold, override, assign, help, policy]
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

policy:
  enforce: true              # when false, a failing policy does not block merge
  repositories:              # AMPEL collector sources for attestations
    - github+release://my-org/my-repo
    - jsonl:attestations.jsonl
  policies:                  # one check run per entry, named miniprow/policy/<id>
    - id: slsa-provenance
      location:
        uri: git+https://github.com/my-org/policies@main#slsa.json
    - id: sbom-present
      version: 2
      location:
        uri: https://example.com/policies/sbom.json
```

## AMPEL policies

When the `policy` plugin is enabled and `.miniprow.yaml` lists policies,
miniprow evaluates each policy against the PR's **head commit** using the
embedded [AMPEL](https://github.com/carabiner-dev/ampel) verifier and
posts a `miniprow/policy/<id>` check run per policy:

- **PASS** → the check succeeds.
- **FAIL** → the check fails, blocking the merge (add the check to branch
  protection, or rely on the `miniprow` merge-status check which already
  treats failing checks as blocking). When `policy.enforce: false`, the
  failure is reported as a non-blocking *neutral* result instead.
- **Evaluation error** (unreachable source, bad policy) → fails closed
  when enforcing, neutral otherwise.

Each entry under `policies` is an AMPEL
[`PolicyRef`](https://github.com/carabiner-dev/policy/blob/main/proto/carabiner/policy/v1/policy.proto):
an `id` (used to name the check), an optional `version` and `identity`,
and a `location` whose `uri` points at the policy source (file, URL, or
VCS locator). Attestations are read from the `repositories` collector
sources.

Policies are re-evaluated when the PR is opened, when new commits are
pushed (the head SHA changes), when reopened, when a policy check is
re-run from the GitHub UI, and when someone comments `/retest` (useful
after publishing new attestations for an unchanged commit).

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
| `MINIPROW_APP_SLUG` | No | `miniprow` | GitHub App slug; used as the `Signed-off-by:` name on merge commits, and combined with `MINIPROW_APP_ID` to build the bot email `<id>+<slug>[bot]@users.noreply.github.com` |

The webhook callback endpoint is `POST /webhook`. The health check
endpoint is `GET /healthz`.

## License

Miniprow is &copy; Copyright 2026 by Carabiner Systems, Inc. It is
released under the [Apache-2.0 License](LICENSE). Feel free to
open issues or send patches!
