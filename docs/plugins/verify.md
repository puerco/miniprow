# verify

The verify plugin provides `/verify`, an on-demand re-evaluation of a
PR's merge requirements. The normal flow communicates only through the
`miniprow` check run; `/verify` instead posts a comment summarising what
is still missing, and force-merges the PR when every condition is met.

It is meant for the case where miniprow appears **stuck** — for example a
PR whose requirements are all satisfied but which was never merged
because the triggering event was a comment, or a transient merge failure
was cached.

## Commands

- `/verify` — re-evaluates every merge requirement. If the PR is ready it
  is merged immediately; otherwise a comment lists the unmet
  requirements. A bare `/verify` also re-runs the [policy](policy.md)
  evaluation.
- `/verify labels` — audits the label conditions (required labels plus
  every plugin's label assertions) and reports them. Read-only: it never
  adds or removes labels.
- `/verify policy` — re-evaluates the AMPEL policies (equivalent to
  `/retest`; handled by the policy plugin).

## Authorization

`/verify` and `/verify labels` may be used by:

- The PR author.
- Anyone listed as a reviewer or approver in OWNERS for any of the
  changed files.
- Repository admins (when `admins_are_approvers` is enabled).

Unauthorized users receive a comment explaining the restriction.
`/verify policy` is unauthenticated, matching `/retest`.

## Behavior

`/verify` delegates the readiness computation and the merge to the
[merge-status](merge-status.md) plugin, so it applies exactly the same
conditions as the `miniprow` check (required labels, external checks, and
the plugin audit). Unlike the event-driven path it:

- bypasses the guard that suppresses merges on comment events, and
- clears any cached merge failure,

so a ready-but-stuck PR is retried. It still honours `merge.require_ci`
(it will not merge a PR with no CI checks). It ignores `merge.auto_merge`,
because `/verify` is an explicit request to merge now.
