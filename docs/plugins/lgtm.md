# lgtm

The lgtm plugin manages the `lgtm` (Looks Good To Me) label on pull
requests. It indicates that a reviewer has examined the code and
considers it ready for merge.

## Commands

- `/lgtm` — adds the `lgtm` label.
- `/lgtm cancel` — removes the `lgtm` label.

## Authorization

The following users may `/lgtm` a PR:

1. Repository collaborators and org members with access to the repo.
2. Anyone listed as a reviewer or approver in OWNERS for any of the
   changed files.

PR authors cannot `/lgtm` their own PRs unless `lgtm.allow_author` is
set to `true` in `.miniprow.yaml`.

## Auto-lgtm

When `lgtm.auto_lgtm_reviewers` is enabled, the `lgtm` label is
automatically applied when a PR is opened (or updated) by a user listed
as a reviewer or approver in OWNERS for any of the changed files.

The `lgtm.allow` list can restrict auto-lgtm to specific users (e.g.
bots). When the list is empty or absent, any qualifying OWNERS
reviewer/approver triggers auto-lgtm.

## Stale lgtm

The `stale-lgtm` plugin automatically removes the `lgtm` label when new
commits are pushed to the PR head. Reviewers must re-review and `/lgtm`
again.

## Configuration

```yaml
lgtm:
  allow_author: false        # let authors /lgtm their own PRs
  auto_lgtm_reviewers: false # auto-apply lgtm for OWNERS reviewers
  allow:                     # restrict auto-lgtm to these users
    - dependabot[bot]
```

## Audit

The lgtm plugin implements the audit interface. It verifies that the
`lgtm` label should be present by checking for a valid `/lgtm` comment,
a GitHub UI approval, or auto-lgtm eligibility.
