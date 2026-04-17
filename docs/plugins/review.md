# review

The review plugin maps GitHub UI pull request approvals (the "Approve"
button in the review dialog) to miniprow labels based on the reviewer's
role in OWNERS.

## Behavior

When someone submits a GitHub review with state "approved":

- **OWNERS approver** (for all changed files) — applies the approver
  label set (default: `lgtm` + `approved`).
- **OWNERS reviewer** (for any changed file, but not approver for all)
  — applies the reviewer label set (default: `lgtm`).
- **Non-OWNERS user** — no labels added.

This allows teams to use the standard GitHub review UI alongside
miniprow's label-based merge flow.

## Commands

None. This plugin operates automatically on `pull_request_review` events.

## Configuration

```yaml
review:
  approver_labels: [lgtm, approved]  # labels for OWNERS approvers
  reviewer_labels: [lgtm]            # labels for OWNERS reviewers
```

## Audit

The review plugin implements the audit interface. It checks GitHub UI
reviews and asserts the expected labels based on the reviewer's OWNERS
role.
