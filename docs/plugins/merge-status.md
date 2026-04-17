# merge-status

The merge-status plugin posts a GitHub check run named `miniprow` on
each pull request reflecting whether it is ready to merge. This check
can be required in branch protection rules to prevent manual merges.

## Behavior

The plugin reacts to `pull_request`, `issue_comment`, `check_suite`, and
`check_run` events — anything that can change a PR's merge readiness.
For each affected PR it evaluates:

1. **Required labels** — all labels listed in `required_labels` (default:
   `lgtm`, `approved`) must be present.
2. **Check runs** — all other check runs on the PR's head commit must be
   completed with `success` or `neutral` (the plugin's own check is
   excluded to avoid self-referential loops).
3. **Audit** — calls the `Audit` method on all plugins that implement
   the `Auditor` interface. If any plugin reports a label that should be
   present but isn't, or a label that should be absent but is present,
   the check fails.

The check run conclusion is `success` (Ready to merge) when all three
conditions are met, or `failure` (Not ready to merge) with a summary of
what's wrong.

## Commands

None. This plugin operates automatically.

## Branch Protection

To prevent manual merges, add `miniprow` as a required status check:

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

## Audit integration

The merge-status plugin is the consumer of audit results. It does not
implement `Auditor` itself. Instead, it calls `Registry.CollectAudit`
to gather assertions from all plugins and uses `EvaluateAudit` to
compare them against the actual labels on the PR. Mismatches are
reported as problems in the check run summary.

This design supports both required labels (must be present) and
forbidden labels (must be absent), enabling future plugins to assert
negative conditions (e.g. "do not merge while `hold` label is present").
