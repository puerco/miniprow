# override

The override plugin allows authorized users to bypass failing check runs
so that a PR can merge despite broken or flaky CI.

## Commands

- `/override` — adds the `override/checks` label, causing the
  merge-status check to ignore failing check runs.
- `/override cancel` — removes the label, restoring normal check
  enforcement.

## Authorization

Only users listed in `override.allow` in `.miniprow.yaml` may use this
command. When the allow list is empty (the default), `/override` is
disabled for everyone.

## Behavior

When the `override/checks` label is present on a PR:

- The merge-status plugin skips check-run failures when evaluating merge
  readiness (the `miniprow` check itself is always excluded).
- The merge flow in `pkg/pullrequest` also respects the override when
  deciding whether to merge.
- All other conditions (required labels, audit) still apply — the
  override only affects check runs.

**Important:** GitHub's merge API rejects merges when `enforce_admins`
is enabled in branch protection and any check (even non-required) is
failing. In this case, `/override` will be rejected with a message
explaining the limitation. To use `/override`, disable `enforce_admins`
in branch protection.

## Label

The plugin auto-creates the `override/checks` label with color `f9d0c4`
(light pink).

## Configuration

```yaml
override:
  allow:
    - oncall-user
    - release-manager
```

When `allow` is empty or omitted, no one can use `/override`.
