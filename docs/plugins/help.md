# help

The help plugin provides information about miniprow commands, plugin
details, and repository configuration diagnostics.

## Commands

- `/help` — lists all available commands, enabled plugins, and the
  required labels for merge.
- `/help <plugin>` — shows detailed help for a specific plugin (e.g.
  `/help lgtm`, `/help approve`).
- `/help repo-setup` — runs a diagnostic check on the repository and
  reports:
  - Whether an `OWNERS` file exists in the repo root.
  - Whether `.miniprow.yaml` exists (repo-level, org `.github` fallback,
    or defaults).
  - Whether the required labels exist on the repo.
  - Whether branch protection on `main` requires the `miniprow` status
    check (best-effort — may fail without admin permissions).
  - Whether enforce-admins is enabled.

## Configuration

The plugin is enabled by default. No additional configuration is needed.
