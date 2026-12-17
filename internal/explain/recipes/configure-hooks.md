# Configure hooks

Hooks run shell commands at agent lifecycle events. Supported events:
`pre_tool`, `post_tool`, `session_start`, `session_end`, `stop`.

Top-level hooks in `~/.config/aide/provisioning.yaml` apply to every profile.
Per-profile overrides in `~/.config/aide/profiles/<name>.yaml` can add extras
or exclude inherited events.

## Add a hook to all profiles (`~/.config/aide/provisioning.yaml`)

    hooks:
      pre_tool:
        - command: my-guard-script
          matcher: shell

## Add a hook to one profile only (`~/.config/aide/profiles/work.yaml`)

    hooks:
      extra:
        pre_tool:
          - command: work-audit-hook
            matcher: shell

## Exclude a top-level hook in one profile

In `~/.config/aide/provisioning.yaml`:

    hooks:
      pre_tool:
        - command: global-guard

In `~/.config/aide/profiles/personal.yaml`:

    hooks:
      exclude: [pre_tool]

## Exclude a specific hook by name

Add a `name:` field to individual hooks in `~/.config/aide/provisioning.yaml`,
then use `exclude_hooks:` in `~/.config/aide/profiles/<name>.yaml` to suppress
only those hooks by name. Unnamed hooks are never affected by `exclude_hooks`.

In `~/.config/aide/provisioning.yaml`:

    hooks:
      pre_tool:
        - command: global-guard
          name: guard
          matcher: shell
        - command: audit-log
          name: audit

In `~/.config/aide/profiles/personal.yaml`:

    hooks:
      exclude_hooks:
        pre_tool: [guard]

The `personal` profile inherits `audit-log` but not `global-guard`.
The existing `exclude: [event]` form still drops an entire event type.
