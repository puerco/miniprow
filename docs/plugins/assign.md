# assign

The assign plugin manages PR assignees via slash commands.

## Commands

- `/assign @user1 @user2` — assigns users to the PR.
- `/assign` — assigns yourself.
- `/unassign @user1` — removes users from the PR.
- `/unassign` — removes yourself.

The `@` prefix on usernames is optional.

## Authorization

**Assigning:** Only OWNERS reviewers/approvers for the changed files can
be assigned. Repo admins can also be assigned when
`admins_are_approvers` is true (the default). If a user is not in
OWNERS, the plugin posts a comment explaining the rejection. Valid users
from the same command are still assigned.

**Unassigning:** Users can always unassign themselves. To unassign
others, the commenter must be an OWNERS reviewer/approver for the
changed files (or a repo admin). Unauthorized attempts to unassign
others are rejected with a comment.

## Configuration

The plugin is enabled by default. No additional configuration is needed.
To disable it, remove `assign` from the `plugins` list in
`.miniprow.yaml`.
