# Add an MCP server

Top-level `mcp_servers:` in `~/.config/aide/provisioning.yaml` are included in
**every** profile by default. To restrict a server to one profile, define it
inside that profile's `~/.config/aide/profiles/<name>.yaml` `extra` block
instead. `env:` values support `{{ .secrets.<name> }}` templating; prefer that
over inline literal tokens.

## Add to all profiles (`~/.config/aide/provisioning.yaml`)

    mcp_servers:
      github:
        command: npx
        args: ["-y", "@modelcontextprotocol/server-github"]
        env:
          GITHUB_PERSONAL_ACCESS_TOKEN: "{{ .secrets.github_token }}"

## Add to one profile only (`~/.config/aide/profiles/work.yaml`)

    mcp_servers:
      extra:
        github:
          command: npx
          args: ["-y", "@modelcontextprotocol/server-github"]
          env:
            GITHUB_PERSONAL_ACCESS_TOKEN: "{{ .secrets.github_token }}"

## Add top-level but exclude from some profiles

In `~/.config/aide/provisioning.yaml`:

    mcp_servers:
      github:
        command: npx
        args: ["-y", "@modelcontextprotocol/server-github"]
        env:
          GITHUB_PERSONAL_ACCESS_TOKEN: "{{ .secrets.github_token }}"

In `~/.config/aide/profiles/personal.yaml`:

    mcp_servers:
      exclude: [github]
