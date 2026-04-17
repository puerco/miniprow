# hold

The hold plugin allows anyone with repository access to block a PR from
merging by adding the `do-not-merge/hold` label.

## Commands

- `/hold` — adds the `do-not-merge/hold` label.
- `/hold cancel` — removes the label.

## Authorization

The following users may `/hold` or `/hold cancel`:

- The PR author.
- Anyone listed as a reviewer or approver in OWNERS for any of the
  changed files.

Unauthorized users receive a comment explaining the restriction.

## Behavior

When the `do-not-merge/hold` label is present on a PR, the merge-status
check will fail with a message indicating a hold is active. This
prevents the PR from merging regardless of whether all other conditions
(lgtm, approved, checks) are satisfied.

## Label

The plugin auto-creates the `do-not-merge/hold` label with color
`e11d21` (red, matching the Kubernetes convention).

## Audit

The hold plugin implements the audit interface. When the
`do-not-merge/hold` label is present, it asserts it as **forbidden**,
causing the merge-status check to fail. This is miniprow's first
negative label — it blocks merge by its presence rather than requiring
its presence.
