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

Repo admins are treated as approvers when `admins_are_approvers` is
true (the default).

## Self-approve

By default, PR authors cannot `/approve` their own PRs. This can be
enabled in two ways:

- `approve.allow_author: true` — any OWNERS approver can self-approve.
- `approve.self_allow: [users]` — only listed users can self-approve
  (implies `allow_author` for those users).

In all cases the user must still be verified against OWNERS (or be a
repo admin when `admins_are_approvers` is true).

## Auto-apply

When `approve.auto_apply` is enabled, the `approved` label is
automatically applied when a PR is opened or updated, for any user who
would be allowed to self-approve. This is "self-approve without needing
a comment."

## Configuration

```yaml
approve:
  allow_author: false        # let any OWNERS approver self-approve
  self_allow:                # restrict self-approve to these users (implies allow_author)
    - dependabot[bot]
  auto_apply: false          # auto-apply approved for users who can self-approve
```

## Audit

The approve plugin implements the audit interface. It verifies that the
`approved` label should be present by checking for a valid `/approve`
comment from an OWNERS approver, a GitHub UI approval from an OWNERS
approver, or self/auto-approve eligibility.
