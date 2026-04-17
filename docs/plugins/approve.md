# approve

The approve plugin manages the `approved` label on pull requests. It
enforces OWNERS-based approval: only users listed as approvers in OWNERS
for all files changed by the PR can grant approval.

## Commands

- `/approve` — adds the `approved` label.
- `/approve cancel` — removes the `approved` label.

## Authorization

Only users listed as **approvers** in OWNERS for all files changed by
the PR may `/approve`. The OWNERS tree is walked from each file's
directory up to the repo root, honoring `no_parent_owners` boundaries.

PR authors cannot `/approve` their own PRs.

## Auto-approve

When `approve.auto_approve_owners` is enabled, the `approved` label is
automatically applied when a PR is opened (or updated) by a user listed
as an approver in OWNERS for all changed files.

The `approve.allow` list can restrict auto-approve to specific users.
When empty or absent, any qualifying OWNERS approver triggers
auto-approve.

## Configuration

```yaml
approve:
  auto_approve_owners: false  # auto-apply approved for OWNERS approvers
  allow:                      # restrict auto-approve to these users
    - dependabot[bot]
```

## Audit

The approve plugin implements the audit interface. It verifies that the
`approved` label should be present by checking for a valid `/approve`
comment from an OWNERS approver, a GitHub UI approval from an OWNERS
approver, or auto-approve eligibility.
