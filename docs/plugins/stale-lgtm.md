# stale-lgtm

The stale-lgtm plugin removes the `lgtm` label whenever new commits are
pushed to a pull request's head branch. This ensures reviewers re-examine
the updated code before the PR can merge.

## Behavior

When a `pull_request` event with action `synchronize` is received (i.e.
new commits pushed), the plugin removes the `lgtm` label. If the label
is already absent, the removal is a no-op.

## Commands

None. This plugin operates automatically.

## Configuration

The plugin is enabled by default. To disable it, remove `stale-lgtm`
from the `plugins` list in `.miniprow.yaml`:

```yaml
plugins: [lgtm, approve, merge, merge-status, review, help]
```
