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

## Self-lgtm

By default, PR authors cannot `/lgtm` their own PRs. This can be
enabled in two ways:

- `lgtm.allow_author: true` — any OWNERS reviewer/approver can
  self-lgtm.
- `lgtm.self_allow: [users]` — only listed users can self-lgtm
  (implies `allow_author` for those users).

In all cases the user must still be verified against OWNERS (or be a
repo admin when `admins_are_approvers` is true).

## Auto-apply

When `lgtm.auto_apply` is enabled, the `lgtm` label is automatically
applied when a PR is opened or updated, for any user who would be
allowed to self-lgtm. This is "self-lgtm without needing a comment."

## Stale lgtm

The `stale-lgtm` plugin automatically removes the `lgtm` label when new
commits are pushed to the PR head. Reviewers must re-review and `/lgtm`
again.

## Configuration

```yaml
lgtm:
  allow_author: false        # let any OWNERS reviewer/approver self-lgtm
  self_allow:                # restrict self-lgtm to these users (implies allow_author)
    - dependabot[bot]
  auto_apply: false          # auto-apply lgtm for users who can self-lgtm
```

## Audit

The lgtm plugin implements the audit interface. It verifies that the
`lgtm` label should be present by checking for a valid `/lgtm` comment,
a GitHub UI approval, or self/auto-lgtm eligibility.
