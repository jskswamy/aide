# Secrets

## How Secrets Work

aide stores API keys and other credentials as YAML files encrypted with [sops](https://github.com/getsops/sops) using [age](https://age-encryption.org/) encryption. Each secret file lives at `~/.config/aide/secrets/<name>.enc.yaml`.

When aide launches, it decrypts the required secret file in-process using the sops Go library. aide does not require the sops CLI at runtime.

Reference a secret from a profile config using the `secret` field:

```yaml
secret: personal
```

aide appends `.enc.yaml` automatically and resolves the full path under the secrets directory.

## Setting Up Age

Without an age identity aide cannot decrypt anything, so this is the first
step on a new machine. A YubiKey-bound identity works too - see [Age Key
Discovery](#age-key-discovery) - but a software identity is the simplest
path to a working setup.

**1. Install age.**

```sh
# macOS
brew install age

# Linux (Debian/Ubuntu)
sudo apt install age

# Nix
nix-env -iA nixpkgs.age
```

**2. Generate a key and append it to your sops keys file.**

`age-keygen` prints a fresh identity to stdout. Append it to the sops
keys file at the OS-canonical location aide expects:

```sh
# macOS
KEYS_FILE="$HOME/Library/Application Support/sops/age/keys.txt"

# Linux
KEYS_FILE="${XDG_CONFIG_HOME:-$HOME/.config}/sops/age/keys.txt"

mkdir -p "$(dirname "$KEYS_FILE")"
age-keygen >> "$KEYS_FILE"
chmod 600 "$KEYS_FILE"
```

A keys file may hold any number of identities (software keys and YubiKey
plugin entries) - appending is safe.

**3. Read back your public key.** This is the recipient you encrypt to:

```sh
grep '^# public key:' "$KEYS_FILE" | tail -n1
# → # public key: age1abc...
```

Copy the `age1...` value - you will pass it to `aide secrets create`.

**4. Verify aide can find the key.** Once you have created a secret (see [Creating Secrets](#creating-secrets)), run:

```sh
aide which --resolve
```

`aide which --resolve` (or `aide status --resolve`, or pressing `r` in the interactive `aide status` TUI) decrypts the matched profile's secret and lists its key names and redacted env values, which proves aide found a working age key. Bare `aide status` (and `aide status --format json`) does not prove this: it counts key names without decrypting. aide does not print which source (env var, key file, YubiKey) it used or the file path. If decryption fails, see [Finding Your Existing Age
Key](#finding-your-existing-age-key).

## Quick Start: LLM API Keys and Profile Secrets

Use `aide gateway` for LLM API keys (`ANTHROPIC_API_KEY`, `OPENAI_API_KEY`, and
so on) and `aide env set` for non-provider secrets such as `GITHUB_TOKEN` or
`AWS_PROFILE`. `aide env set` and `env:` reject LLM provider keys, endpoints,
and switches so provider authentication requires an explicit opt-in (a gateway
choice, a profile `credentials:` binding, the agent's own login, or an exact
variable name in user `sandbox.env_allow` or capability `env_allow`).

### LLM API Keys (via Gateways)

**1. Create an API key.** Sign in at <https://console.anthropic.com/>,
go to *API keys*, create a new key, and copy the `sk-ant-...` value.

**2. Register and choose the gateway.** `aide gateway add` prompts for the key
(or reads `--from-env` / `--key-stdin`), creates a default age identity on a
terminal if needed, and encrypts the token into the profile's secret store.
`aide gateway use` selects it for the agent:

```sh
aide gateway add anthropic --profile personal
aide gateway use anthropic --agent claude --profile personal
```

Alternatively, `aide gateway add anthropic --profile personal --key-stdin --default-for claude` writes the key into the store, registers the gateway, and routes `claude` through it in one step. It names the key `anthropic_token` unless you pass `--key`. Without `--default-for claude`, `claude` keeps its own login.

See [Gateway keys](#gateway-keys) and [Gateways](configuration.md#gateways)
for presets, custom endpoints, and key rotation.

### Non-Provider Secrets (via `aide env set`)

**1. Create an encrypted secret store.** If `--age-key` is omitted,
`aide secrets create` discovers your recipient automatically from your keys
file, environment, or YubiKey (pass `--age-key age1...` when specifying one
explicitly):

```sh
aide secrets create personal
```

aide opens your editor (`$EDITOR`, then `$VISUAL`, then `vi`) with a YAML template (see [Creating Secrets](#creating-secrets)). Add non-provider secrets such as:

```yaml
github_token: ghp_XXXXXXXX
```

Save and close. aide encrypts the file to
`~/.config/aide/secrets/personal.enc.yaml`.

**2. Wire it into a profile.** Create a profile bound to this directory and attach a non-provider env variable that pulls from the store:

```sh
aide profile create personal --agent claude --secret-store personal --here
aide env set GITHUB_TOKEN --secret-key github_token --global
```

This creates a profile that runs `claude`, decrypts `personal.enc.yaml` at
launch, and matches the current directory. To attach this directory to an
existing profile instead, run `aide profile bind <name>`.

If you forget which fields exist in your secret, run `aide env set
GITHUB_TOKEN --pick --global` and aide presents an interactive picker.

**Advanced: edit the profile file directly.** The gateway and env commands
above write into `~/.config/aide/profiles/personal.yaml`. If you prefer
hand-editing, the resulting file looks like this:

```yaml
# ~/.config/aide/profiles/personal.yaml
agent: claude
secret: personal
match:
  - path: ~/projects/*
gateways:
  anthropic: {preset: anthropic, store: personal, key: anthropic_token}
gateway_choice:
  claude: anthropic
env:
  GITHUB_TOKEN: "{{ .secrets.github_token }}"
```

The `{{ .secrets.<key> }}` Go-template syntax injects the decrypted
value into `GITHUB_TOKEN` for the agent process only.

**3. Verify and launch.**

```sh
aide secrets keys personal     # confirm 'anthropic_token' / 'github_token' are listed
aide which --resolve           # decrypts the secret and lists its keys
aide                           # decrypts in-process and runs claude
```

The plaintext API key never lands on disk: aide decrypts in-memory and
exposes it only to the agent process's environment for the lifetime of
that launch.

### Other secrets in env

Keys that are not provider credentials, such as a `GITHUB_TOKEN`, reach the agent through `env:`. Store the value in the profile's secret store, then reference it:

```sh
aide env set GITHUB_TOKEN --secret-key github_token --global
```

Secret references require `--global`: they write to the user-level profile file
(`~/.config/aide/profiles/<name>.yaml`), never to the project's `.aide.yaml`. Run `aide env set GITHUB_TOKEN --pick --global` to choose from the store's keys interactively. The resulting profile entry is:

```yaml
env:
  GITHUB_TOKEN: "{{ .secrets.github_token }}"
```

The `{{ .secrets.<key> }}` Go-template syntax injects the decrypted
value into `GITHUB_TOKEN` for the agent process only.

> **Tip - multiple accounts.** To keep separate Claude Code states for
> personal and work API keys (separate auth, MCP servers, history),
> pair this Quick Start with a per-profile `CLAUDE_CONFIG_DIR`. See
> [Multi-Account Setups](profiles.md#multi-account-setups) in the
> profiles doc for the worked example.

## Gateway keys

`aide gateway add` stores a gateway's key in the profile's secret store
(`<name>_token` by default) and creates a default age identity first when
none exists and you are on a terminal (`--generate-age-key` elsewhere).
The key reaches a harness as `AIDE_GW_<NAME>_KEY`, never in a harness
config file. Bare `aide status` (and `aide status --format json`) counts keys by reading key names from the
store without decrypting, so it does not need your age key; pass `--resolve` (or press `r` in the interactive `aide status` TUI) to decrypt and list key names / redacted env values. See
[Gateways](configuration.md#gateways).

## Age Key Discovery

aide tries the following sources in order and uses the first one it finds:

1. **YubiKey** via `age-plugin-yubikey` (hardware-bound key, requires the plugin binary on `$PATH`). On interactive non-JSON terminal runs (CLI `create`/`edit`/`keys`/`rotate`, launches, `aide config` saves, and mid-session Quick Menu restarts), `aide` keeps PIN, confirmation, and touch prompts inline inside the terminal UI instead of dropping to `/dev/tty`. Non-TTY and `--format json` runs fail fast without ANSI.
2. **`$SOPS_AGE_KEY`**: inline key material, useful for CI environments
3. **`$SOPS_AGE_KEY_FILE`**: path to a key file at a custom location
4. **Default key file**, in OS-canonical location (matches sops):
   - macOS: `~/Library/Application Support/sops/age/keys.txt`
   - Linux: `$XDG_CONFIG_HOME/sops/age/keys.txt` (typically `~/.config/sops/age/keys.txt`)
   - On macOS, aide also falls back to `~/.config/sops/age/keys.txt` for users with cross-platform setups.

## Finding Your Existing Age Key

If you've used sops before and aren't sure where your key file lives:

```sh
# macOS (most common)
ls -l ~/Library/Application\ Support/sops/age/keys.txt

# Linux / cross-platform
ls -l "${XDG_CONFIG_HOME:-$HOME/.config}/sops/age/keys.txt"
```

If your key is somewhere else, point aide at it explicitly:

```sh
export SOPS_AGE_KEY_FILE=/path/to/keys.txt
aide secrets keys personal
```

To confirm aide can decrypt with whichever key it picked up, run:

```sh
aide which --resolve
```

This lists the secret's keys if decryption succeeded - it does not report which source was used. Bare `aide status` (and `aide status --format json`) shows a key count without decrypting, so it cannot confirm this; pass `aide status --resolve` (or press `r` in the interactive `aide status` TUI) to decrypt and list key names and redacted env values.

## Creating Secrets

```sh
aide secrets create personal [--age-key age1abc...]
```

aide opens your editor (`$EDITOR`, then `$VISUAL`, then `vi`) with a YAML template. The content must be flat YAML: top-level keys with string values, no nesting. After you save and close the editor, aide encrypts the file and writes it to the secrets directory. aide holds the plaintext in a temp file during the editing session and removes it immediately after re-encryption.

The optional `--age-key` flag overrides the recipient for encryption (otherwise aide auto-discovers your recipient from your keys file, environment, or YubiKey). To encrypt for multiple recipients, create with one key and then add more via `aide secrets rotate personal --add-key age1...`.

## Editing Secrets

```sh
aide secrets edit personal
```

aide decrypts the store once into a private temporary file, leaves the alternate screen cleanly while your editor (`$EDITOR`, then `$VISUAL`, then `vi`) is open, and re-encrypts when you close the editor if normalized keys/values changed (verifying the store wasn't modified externally; the edited content must stay flat YAML). On interactive terminals with a YubiKey recipient, both decrypt and re-encrypt PIN/touch prompts render inside the terminal UI; afterwards, aide displays added and removed key names.

## Listing and Inspecting

List all secrets with their recipients and the profiles that reference each one:

```sh
aide secrets list
```

Show the key names in a secret without revealing values:

```sh
aide secrets keys personal
```

## Rotating Recipients

Add a recipient (for example, when onboarding a new team member or registering a new machine):

```sh
aide secrets rotate personal --add-key age1newkey...
```

Remove a recipient (for example, when revoking access):

```sh
aide secrets rotate personal --remove-key age1oldkey...
```

Rotation updates the SOPS recipient list (supporting both native `age1...` and plugin recipients such as `age1yubikey1...`) without decrypting or re-entering secret values, using the in-TUI YubiKey modal on interactive TTY runs when a plugin prompt is needed.

## Security Guarantees

**At launch** (secrets injected into the agent's environment): decrypted values exist only in the process's memory and environment. They are not written to disk and do not persist after the process exits. Signal handlers clean up the runtime directory on normal and abnormal exit, and aide removes stale runtime directories left by previous crashed sessions on the next launch.

**During `create`/`edit`**: plaintext is staged in a `0700` directory under `$XDG_RUNTIME_DIR/aide-<pid>/` (falling back to the OS temp directory when `XDG_RUNTIME_DIR` is unset) with `0600` file permissions for the duration of the `$EDITOR` session and removed immediately after re-encryption. Signal handlers clean up the staging directory on `SIGINT`, `SIGTERM`, `SIGQUIT`, and `SIGHUP`, and stale directories left by an uncatchable `SIGKILL` are cleaned up on the next launch.

## CI and Docker

Set `SOPS_AGE_KEY` to the inline age key. No key file or YubiKey is required.

Never bake the key into an image: an `ARG` or `ENV` value stays readable in the image layers and history. Build the image without the key, and pass the key when the container starts:

```dockerfile
FROM ubuntu:24.04

COPY . /app
WORKDIR /app
```

Mount the key file read-only and point `SOPS_AGE_KEY_FILE` at it. Do not pass the key itself with `-e SOPS_AGE_KEY=...`: it would show up in `ps` and `docker inspect`.

```sh
# Linux key file; on macOS use "$HOME/Library/Application Support/sops/age/keys.txt"
docker run -v "$HOME/.config/sops/age/keys.txt:/run/secrets/age-keys.txt:ro" \
  -e SOPS_AGE_KEY_FILE=/run/secrets/age-keys.txt myimage aide --agent claude -- -p "run tests"
```

In GitHub Actions or similar CI systems, store the key in a repository secret and expose it as an environment variable:

```yaml
- name: Run aide task
  env:
    SOPS_AGE_KEY: ${{ secrets.SOPS_AGE_KEY }}
  run: aide --agent claude -- -p "run tests"
```
