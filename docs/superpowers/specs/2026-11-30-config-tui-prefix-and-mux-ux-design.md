# `aide config` Interactive TUI, Prefix Keybindings, and Multiplexer UX Redesign

- **Date:** 2026-11-30
- **Branch:** `feat/runtime-tui-session-control`
- **Base Design:** [2026-11-28-runtime-tui-and-session-control-design.md](2026-11-28-runtime-tui-and-session-control-design.md)
- **Status:** Approved (2026-11-30) *(Note: Charm v1 / `bubblezone` v1 module paths below were subsequently migrated to `charm.land/{bubbletea,bubbles,lipgloss,huh}/v2`, `github.com/charmbracelet/colorprofile`, and `github.com/lrstanley/bubblezone/v2`.)*

---

## 1. Problem Statement & Goals

Live end-to-end testing and a 4-agent UX study of the initial TUI and session-control implementation identified four areas requiring refinement before release:

1. **CLI Entry Point Duplication (`aide ui` vs `aide config`):**
   - Having both `aide config` and an unreleased `aide ui` splits configuration discovery across two commands.
   - **Goal:** Drop `aide ui` (`cmd/aide/ui.go`) completely. Running `aide config` interactively launches the standalone Config UI (or `aide config <section>` to jump straight to `profiles`, `capabilities`, `sandbox`, `gateways`, `secrets`, `doctor`, `keys`), while preserving existing non-TUI subcommands (`aide config show`, `aide config edit`, `aide config migrate`, `aide config schema`).
2. **Rigid Hotkeys (`tui_key` / `reload_key`) vs. Prefix-Leader Keybindings:**
   - Separate `preferences.tui_key` and `preferences.reload_key` fields do not scale to jumping directly into specific mid-session screens (`Capabilities`, `Sandbox`, `Gateway`, `Diagnostics`, `Reload`, `Config`).
   - **Goal:** Replace `tui_key` and `reload_key` with `preferences.prefix` (default `"ctrl+b"`, supporting double-press passthrough `ctrl+b ctrl+b` to the child process) and `preferences.bindings` (`menu: "m"`, `capabilities: "c"`, `sandbox: "s"`, `gateway: "g"`, `diagnostics: "d"`, `reload: "r"`, `config: "u"`), while also allowing full single-key modifier chords (e.g. `"ctrl+p"`, `"alt+c"`) for power users.
3. **Multiplexer Keybinding Collisions (`ctrl+a>r`, `ctrl+a>c`, etc.):**
   - Hardcoding default `ctrl+a><key>` bindings during `aide mux <name> install` collides with the multiplexer's own built-in keytable (e.g., Rex and tmux use `ctrl+a`/`ctrl+b` for tab creation, splits, reload, detach).
   - **Goal:** Add a dedicated top-level `mux:` section in `config.yaml` (`mux.<name>.enabled`, `resume`, `actions`, `prefix`, `keys`). By default, `aide mux <name> install` installs **only** the `OSC 7577` auto-resume rule and Command Palette actions (`keys` empty = zero keybindings written). Users can optionally define a mux `prefix:` (including a 2-level sub-table like `"ctrl+a>a"`) and short action keys (`capabilities: "c"`, `sandbox: "s"`, `gateway: "g"`, `diagnostics: "d"`, `reload: "r"`) without repeating the prefix on every key, or set `enabled: false` to skip a multiplexer entirely.
4. **First-Time User TUI / Mid-Session Modal Usability:**
   - The initial TUI hand-rolled a 1-line `FilterList` and `KeyValueInput` in `internal/tui/components.go` without `charmbracelet/huh`, `bubbles/list`, or `lrstanley/bubblezone`. This caused 3-axis focus traps (`1-5` tabs × `[/]:section` × `f:focus`), truncated 1-line Doctor errors, raw 62-char Bech32 `age1yubikey...` strings clipping human labels, missing profile-to-capability assignment checklists, missing Gateway management, and silent data loss on `q`/`Esc`.
   - **Goal:** Rebuild the Standalone `aide config` UI and Mid-Session Modal on **`github.com/charmbracelet/huh` + `github.com/charmbracelet/bubbles` (`list`, `textinput`, `help`) + `github.com/lrstanley/bubblezone`** with:
     - Self-explanatory Home Screen + 6 guided `huh.Form` / `huh.MultiSelect` / `huh.Select` screens (`Profiles`, `Capabilities`, `Sandbox & Folders`, `Gateways & Model Routing`, `Secrets & YubiKey Wizard`, `Health Check / Doctor`, and `Keybindings & Multiplexers`).
     - Standard `/` fuzzy filtering and vim navigation (`j`/`k`, `g`/`G`, `Ctrl+d`/`Ctrl+u`) across all lists and selectors.
     - Live filesystem directory autosuggest and `Tab`-completion when adding sandbox directories.
     - Mid-session modal changes defaulting to **`This Session Only`** (`ScopeSession`), with explicit selector options for **`Save to Project (.aide.yaml)`** (`ScopeProject`) or **`Save to Global Config`** (`ScopeGlobal`).

---

## 2. Architecture & Seam Evidence

### 2.1 Analyzed Scope & Provenance
- **Repository:** `github.com/jskswamy/aide`
- **Branch & Revision:** `feat/runtime-tui-session-control` @ `5abbde5` (`51` commits ahead of `e50b0e7`; `main` @ `9cecec7`)
- **Uncommitted Changes:** None (clean working tree)
- **Analyzed Seams & Files:**
  - `cmd/aide/config.go` (`configCmd()`, lines 26–36) & `cmd/aide/ui.go` (`uiCmd()`, `runDashboard()`, lines 17–86)
  - `cmd/aide/commands.go` (`buildRootCommand()`, line 89) & `cmd/aide/main.go` (`knownSubcommands`, line 172)
  - `cmd/aide/mux.go` (`muxCmd()`, lines 11–49) & `internal/mux/{rex,herdr,tmux,wezterm,zellij,kitty,install}.go`
  - `internal/config/schema.go` (`Config`, `Preferences`, `ResolvePreferences`, `ValidatePreferences`, lines 12–28, 860–1070)
  - `internal/config/gateway.go` (`GatewayConfig`, lines 19–120) & `internal/gatewaypreset/preset.go` (`All()`, `Preset`, lines 1–120)
  - `internal/sessionhost/host.go` (`Host`, `Config`, `pumpInput`, `openModal`, `triggerQuietReload`, lines 37–510)
  - `internal/sessionhost/paste.go` (`hotkeyScanner`, `parseCSIKeySeq`, lines 112–340)
  - `internal/session/registry.go` (`ChangeSet`, `Scope`, `ApplyChangeSet`)
  - `internal/tui/{components,dashboard,modal,area_onboarding,area_profiles,area_capabilities,area_provision,area_session,theme}.go`

### 2.2 Dependency Direction & Seam Boundaries
```
cmd/aide/config.go ──► internal/tui (RunDashboard, RunDashboardSection)
                         ├──► internal/config (Config, GatewayConfig, Preferences, MuxConfig, WriteConfigTo)
                         ├──► internal/gatewaypreset (All, Lookup)
                         ├──► internal/doctor (RunAll, FixFinding)
                         └──► internal/secret (ListIdentities, SetSecret)

internal/sessionhost/host.go ──► internal/sessionhost/paste.go (PrefixHotkeyScanner)
                             ──► internal/tui (RunModalWithScreen)
                             ──► internal/session (ApplyChangeSet, ScopeSession default)

cmd/aide/mux.go ──► internal/mux (Install/Remove/Status reading config.MuxConfig)
```
- **Contract invariant:** `internal/config` remains a leaf schema/loader package (depends only on `internal/gatewaypreset` and `gopkg.in/yaml.v3`). `internal/tui` consumes `internal/config`, `internal/gatewaypreset`, `internal/doctor`, and `internal/session`; `internal/config` never imports `internal/tui`.

---

## 3. Detailed Design

### 3.1 CLI Unification: `aide config` Absorbs `aide ui`

1. **Delete `cmd/aide/ui.go` and remove `uiCmd()` from `cmd/aide/commands.go` and `"ui"` from `cmd/aide/main.go` (`knownSubcommands`).**
   - Move `runStandaloneDashboard`, `runDashboard`, `resolveDashboardAreaFlags`, and `cmdDashboardDeps` into `cmd/aide/config.go` so `aide config`, `aide setup`, and `aide init --ui` (`cmd/aide/status.go`) share the same entry point.
   - Update `internal/mux/integrations.go` fallback commands and `internal/tui/modal/{modal,runner}.go` hints from `aide ui` to `aide config`.
2. **Update `configCmd()` in `cmd/aide/config.go`:**
   - `Use: "config [section]"`
   - Flags on `aide config`: `--section` / `--tab` / `--area` (initial screen) and `--profile` (initial profile focus).
   - When invoked with no subcommand (`aide config` or `aide config <section>`):
     - Reject `--non-interactive` or non-TTY `stdin`/`stdout` with a clear non-zero error (`"aide config requires an interactive terminal (TTY)"`). (`aide config --help` prints help and exits 0 as usual.)
     - On an interactive TTY, launch `runStandaloneDashboard`.
   - Direct section shortcuts (both positional `aide config <section>` and flag `aide config --section/--tab/--area <section>`):
     - `home` (or empty) → Screen 0: Home Menu (auto-selects Secrets/Onboarding when no `config.yaml` exists yet)
     - `profiles` (alias `profile`, `agents`, `2`) → Screen 1: Default Agent & Profiles
     - `capabilities` (alias `cap`, `caps`, `3`) → Screen 2: Capabilities & Tool Packs
     - `sandbox` → Screen 3: Sandbox, Folders & Network
     - `gateways` (alias `gateway`) → Screen 4: Gateways & Model Routing
     - `secrets` (alias `onboard`, `onboarding`, `init`, `vault`, `1`) → Screen 5: Secrets, Age Key & YubiKey Setup
     - `doctor` (alias `health`, `provision`, `provisioning`, `sync`, `4`) → Screen 6: Health Check, Provisioning & Auto-Fix
     - `keys` (alias `mux`, `preferences`) → Screen 7: Keybindings & Multiplexers
     - `usage` (alias `spend`, `5`) → Screen 8: Spend & Usage (`ccusage` view)
   - Existing subcommands remain unchanged:
     - `aide config show`
     - `aide config edit`
     - `aide config migrate`
     - `aide config schema`

---

### 3.2 Native Prefix Key & Action Bindings (`preferences.prefix` + `preferences.bindings`)

#### 3.2.1 Config Schema (`internal/config/schema.go`)
Replace `TUIKey` and `ReloadKey` on `Preferences` with `Prefix` and `Bindings`:

```yaml
preferences:
  show_info: true
  info_style: compact
  info_detail: normal
  prefix: "ctrl+b"          # Leader key ("" or "none" disables prefix leader)
  bindings:
    menu: "m"               # Opens Mid-Session Control Menu
    capabilities: "c"       # Opens Capabilities checklist directly
    sandbox: "s"            # Opens Sandbox & EPERM repair screen directly
    gateway: "g"            # Opens Gateway / Harness / Approval Mode switcher directly
    diagnostics: "d"        # Opens Session Diagnostics directly
    reload: "r"             # Triggers silent hot-reload from disk (ChangeSet{Quiet: true})
    config: "u"             # Opens full `aide config` overlay
```

```go
const DefaultPrefixKey = "ctrl+b"

type KeyBindings struct {
	Menu         string `yaml:"menu,omitempty" json:"menu,omitempty"`
	Capabilities string `yaml:"capabilities,omitempty" json:"capabilities,omitempty"`
	Sandbox      string `yaml:"sandbox,omitempty" json:"sandbox,omitempty"`
	Gateway      string `yaml:"gateway,omitempty" json:"gateway,omitempty"`
	Diagnostics  string `yaml:"diagnostics,omitempty" json:"diagnostics,omitempty"`
	Reload       string `yaml:"reload,omitempty" json:"reload,omitempty"`
	Config       string `yaml:"config,omitempty" json:"config,omitempty"`
}

func DefaultKeyBindings() KeyBindings {
	return KeyBindings{
		Menu:         "m",
		Capabilities: "c",
		Sandbox:      "s",
		Gateway:      "g",
		Diagnostics:  "d",
		Reload:       "r",
		Config:       "u",
	}
}
```

#### 3.2.2 State Machine (`internal/sessionhost/paste.go` & `host.go`)
Each binding in `preferences.bindings` is parsed into one of two forms:
1. **Prefix-Relative Action Key (single printable character without modifier, e.g. `"c"`, `"s"`, `"r"`):**
   - Only fires when `prefixScanner` is in `PrefixPending` state (entered by pressing `preferences.prefix`, e.g., `ctrl+b`, in either legacy control byte `0x02` or Kitty `CSI u` `\x1b[98;5u` / `\x1b[98;5:1u`).
   - **Double-Prefix Passthrough (`ctrl+b` → `ctrl+b`):** When in `PrefixPending` state, pressing `preferences.prefix` a second time emits a single literal `prefix` byte (`0x02`) to the child PTY and returns to `Normal` state.
   - **Cancel / Timeout:** Pressing `Esc`, an unbound key, or waiting >1500ms cancels `PrefixPending` and returns to `Normal` state.
   - **Kitty Key-Release Tolerance:** While `PrefixPending` is active, Kitty key-release events (`...;5:3u`) for the prefix key are ignored without cancelling `PrefixPending`.
2. **Direct Single-Key Modifier Chord (e.g. `"ctrl+p"`, `"ctrl+shift+c"`):**
   - If a user configures a modifier chord in `bindings` (starts with `ctrl+`), it triggers immediately in `Normal` state without requiring `prefix` first.
   - Validation rejects duplicate action keys or a direct chord that equals `preferences.prefix`.

---

### 3.3 Dedicated Multiplexer Configuration (`mux:` Section in `config.yaml`)

#### 3.3.1 Schema (`internal/config/schema.go`)
Add top-level `Mux map[string]MuxIntegrationConfig` (`yaml:"mux,omitempty"`) to `Config`:

```yaml
mux:
  rex:
    enabled: true           # false = skip rex integration completely
    resume: true            # Register OSC 7577 auto-resume trust rule (default true)
    actions: true           # Register Command Palette actions (default true)
    prefix: "ctrl+a>a"      # Optional mux prefix or 2-level sub-table (empty by default = no keys bound!)
    keys:                   # Action keys combined with `prefix` above (or standalone if full chord)
      capabilities: "c"     # With prefix "ctrl+a>a" -> binds "ctrl+a>a>c"
      sandbox: "s"          # With prefix "ctrl+a>a" -> binds "ctrl+a>a>s"
      gateway: "g"          # With prefix "ctrl+a>a" -> binds "ctrl+a>a>g"
      diagnostics: "d"      # With prefix "ctrl+a>a" -> binds "ctrl+a>a>d"
      reload: "r"           # With prefix "ctrl+a>a" -> binds "ctrl+a>a>r"
```

```go
type MuxIntegrationConfig struct {
	Enabled *bool       `yaml:"enabled,omitempty" json:"enabled,omitempty"`
	Resume  *bool       `yaml:"resume,omitempty" json:"resume,omitempty"`
	Actions *bool       `yaml:"actions,omitempty" json:"actions,omitempty"`
	Prefix  string      `yaml:"prefix,omitempty" json:"prefix,omitempty"`
	Keys    KeyBindings `yaml:"keys,omitempty" json:"keys,omitempty"`
}
```

#### 3.3.2 Conflict-Free Multiplexer Generation (`internal/mux/*.go`)
1. **Zero Keybindings by Default:**
   - When `mux.<name>.prefix` is empty and `mux.<name>.keys` has no explicit bindings, `aide mux <name> install` generates the integration file (`~/.config/rex/aide.lua`, etc.) with **only**:
     - `OSC 7577` resume trust registration (when `resume` is true / default)
     - Command Palette / menu actions (`aide_capabilities`, `aide_sandbox`, `aide_gateway`, `aide_diagnostics`, `aide_reload`)
     - **Zero keybindings (`rex.bind`, `tmux bind-key`, etc.)** — completely eliminating default key collisions with Rex, Herdr, tmux, WezTerm, Zellij, and Kitty.
2. **Prefix + Short Action Key Combination (Including 2nd Sub-Table):**
   - When `mux.<name>.prefix` is set (e.g. `prefix: "ctrl+a>a"` in Rex, or `prefix: "a"` for a tmux key-table `bind-key a switch-client -T aide`), each short key in `mux.<name>.keys` (`capabilities: "c"`, `sandbox: "s"`, `gateway: "g"`, `diagnostics: "d"`, `reload: "r"`) is automatically joined with `prefix` (`"ctrl+a>a>c"`, `"ctrl+a>a>s"`, etc.) so the user never repeats the prefix per key.
   - If a key value in `mux.<name>.keys` already contains a modifier (`ctrl+`, `alt+`, `cmd+`, `super+`) or `>`, it is bound directly as a standalone chord (e.g., `"alt+cmd+c"`).
3. **Skip Support (`enabled: false`):**
   - If `mux.<name>.enabled` is `false`, `aide mux <name> install` prints that `<name>` is disabled in `config.yaml` (`mux.<name>.enabled: false`) and skips writing files unless `--force` is passed.
4. **Aligned Rex Custom UI Actions (`internal/mux/rex.go`):**
   - `aide_capabilities` (`Aide: Manage Capabilities...`): `rex.ui.pick` (`multiple = true`) with active capabilities pre-selected, suggested capabilities starred, and scope selector defaulting to **`This Session Only` (`session`)** first, followed by `Project (.aide.yaml)` and `Global`.
   - `aide_sandbox` (`Aide: Sandbox & Directories...`): Action picker to **(1) Approve recent blocked EPERM paths**, **(2) Allow a directory (`read-only` or `read-write`)**, or **(3) Switch network policy (`outbound`, `unrestricted`, `none`)**, with scope defaulting to `session`.
   - `aide_gateway` (`Aide: Switch Gateway / Agent / Mode...`): Picker to switch active Gateway (or Direct Provider), switch AI Harness/Profile, or toggle Auto-Approve (Standard vs Autonomous/YOLO), with scope defaulting to `session`.
   - `aide_diagnostics` (`Aide: Session Diagnostics...`): Displays active session sandbox, capabilities, gateway route, and recent denials via `rex.ui.pick`.
   - `aide_reload` (`Aide: Reload Config & Restart`): Runs `aide session apply --quiet` immediately without extra confirmation dialog spam.

---

### 3.4 Standalone `aide config` & Mid-Session Modal UX (`charmbracelet/huh` + `bubbles` + `bubblezone`)

#### 3.4.1 Shared Foundation (`internal/tui/`)
- **Dependencies added to `go.mod`:**
  - `github.com/charmbracelet/huh`
  - `github.com/lrstanley/bubblezone`
  - `github.com/charmbracelet/bubbles/list`, `textinput`, `help`, `key`
- **Unified Navigation & Filter Contract (`AideKeyMap`):**
  - Every list, `huh.Select`, and `huh.MultiSelect` enables **`/` fuzzy filtering** and **vim bindings (`j`/`k` up/down, `g`/`G` top/bottom, `Space` toggle, `Enter` confirm, `Esc` back/cancel)** alongside arrow keys and mouse clicks (`bubblezone`).
- **Live Directory Autosuggest Component (`internal/tui/dirinput.go`):**
  - Used whenever adding a writable/readable/denied directory in **Sandbox & Folders** (both standalone `aide config sandbox` and mid-session `ctrl+b s`).
  - Expands `~` and queries `os.ReadDir` on the parent path segment as the user types, rendering up to 6 matching directory suggestions below the input.
  - Pressing **`Tab`** or **`Right Arrow`** autocompletes the highlighted directory segment and immediately lists its subdirectories; displays a live badge (`✓ Directory exists` or `⚠ Will be created / does not exist`).
- **No Silent Data Loss:**
  - Every `huh.Form` writes directly to disk upon `[ Save Changes ]` (`Enter`).
  - Pressing `Esc` on a dirty form prompts `"Discard unsaved edits? [Keep Editing / Discard]"` rather than silently losing work.

#### 3.4.2 Standalone `aide config` Screens
1. **Home Screen (`aide config`):**
   - Top status header: `Default Profile & Agent`, `Active Vault / YubiKey`, `Configured Gateways`, `Doctor Health Summary`, and config path.
   - 2-line rich `bubbles/list` cards (with `/` filter, `1-7` quick jump, `j`/`k`/arrows, `Enter`, mouse click):
     1. **Default Agent & Profiles** (`aide config profiles`)
     2. **Capabilities & Tool Packs** (`aide config capabilities`)
     3. **Sandbox, Folders & Network** (`aide config sandbox`)
     4. **Gateways & Model Routing** (`aide config gateways`)
     5. **Secrets, Age Key & YubiKey Setup** (`aide config secrets`)
     6. **Health Check & Auto-Fix (Doctor)** (`aide config doctor`)
     7. **Keybindings & Multiplexers** (`aide config keys`)
2. **Screen 1 — Default Agent & Profiles:**
   - Lists profiles with their harness badge, approval mode (`Standard` vs `Autonomous/YOLO`), active capabilities count, and `[DEFAULT]` badge.
   - `Enter` (Edit) or `n` (New Profile) opens a guided `huh.Form`:
     - **AI Agent Harness:** `huh.Select` across all 12 launchable harnesses with human descriptions.
     - **Approval Mode:** `huh.Select` (`Standard — Ask before risky actions` vs `Autonomous (YOLO) — Auto-approve inside sandbox`).
     - **Enabled Capabilities:** `huh.MultiSelect` with `/` filter, `Space` toggle, and plain-English description per capability (`git`, `github`, `aws`, `gcp`, `k8s`, etc.).
     - **Gateway Route:** `huh.Select` (`Direct / Native Login` or any configured gateway).
     - **Set as Default Profile:** `huh.Confirm`.
3. **Screen 2 — Capabilities & Tool Packs:**
   - Lists all built-in and custom capabilities with descriptions and which profiles enable them.
   - `Enter` on a capability opens a `huh.Form` to toggle which profiles use it (`huh.MultiSelect`) or edit custom capability paths (`readable`, `writable`, `env_allow`) using the live directory autosuggest widget.
   - `n` opens a guided "Create Custom Capability" `huh.Form`.
4. **Screen 3 — Sandbox, Folders & Network:**
   - Visualizes effective sandbox rules for the selected profile or project (`.aide.yaml`): **Writable Folders**, **Read-Only Folders**, **Protected/Blocked Paths**, and **Network Mode** (`outbound`, `unrestricted`, `none`).
   - `a` (Add Directory) opens the live **Directory Autosuggest** form (`Path` with Tab-completion + `Access Mode: Read-Write / Read-Only / Denied` + `Scope: Project (.aide.yaml) / Global Profile`).
5. **Screen 4 — Gateways & Model Routing:**
   - Lists configured gateways and their target harnesses/presets.
   - `n` (New Gateway) or `Enter` (Edit) opens a guided `huh.Form`:
     - **Gateway Type / Preset:** `huh.Select` covering all 10 built-in presets from `internal/gatewaypreset` (`anthropic`, `openai`, `codex`, `openrouter`, `openrouter-anthropic`, `opencode-go`, `zai`, `ollama` keyless loopback, `bedrock` AWS provider switch, `vertex` GCP provider switch) plus **Custom Enterprise Gateway URL** (LiteLLM / Cloudflare / Portkey / Envoy).
     - **Contextual Fields:**
       - For `bedrock`: prompts for `AWS_REGION` and offers to auto-enable the `aws` capability.
       - For `vertex`: prompts for `CLOUD_ML_REGION` and `ANTHROPIC_VERTEX_PROJECT_ID` and offers to auto-enable the `gcp` capability.
       - For `ollama`: auto-configures `http://127.0.0.1:11434/v1` with keyless auth.
       - For static-key presets or Custom URL: prompts for Base URL, Wire API (`anthropic-messages`, `openai-chat`, `openai-responses`), Secret Key name in vault, optional Default Model, and compatible harnesses (`huh.MultiSelect`).
6. **Screen 5 — Secrets, Age Key & YubiKey Setup:**
   - 3-step guided `huh.Form` wizard:
     - **Step 1 (Vault Type):** `Hardware YubiKey (PIV)` vs `Local Age Key File (~/.config/aide/keys.txt)`.
     - **Step 2 (Identity Selection / Enrollment):** Displays human labels first (`YubiKey #26843235 (Slot 1 — Touch Required)` with truncated Bech32 suffix `[age1yubikey1...5ca9]`).
     - **Step 3 (Store Encrypted Secret):** Pick common secret name (`ANTHROPIC_API_KEY`, `OPENAI_API_KEY`, `GEMINI_API_KEY`, `OPENROUTER_API_KEY`, `GH_TOKEN`, or Custom) + masked password input (`huh.EchoModePassword`).
7. **Screen 6 — Health Check & Auto-Fix (Doctor):**
   - Full-width list of Doctor checks (`✓ Passed`, `⚠ Warning`, `✗ Error`) with `/` filter.
   - Selecting any finding shows a full-width multi-line wrapped explanation card below the list (never truncated at 40 cols) with an interactive `[ Fix Automatically ]` button when a remediation exists.
8. **Screen 7 — Keybindings & Multiplexers:**
   - Guided `huh.Form` for:
     - **In-Pane `aide` Prefix Key** (`preferences.prefix`, default `ctrl+b`) and action keys (`c`, `s`, `g`, `d`, `r`, `u`, `m`), with live conflict warnings if `ctrl+a` is chosen inside Rex.
     - **Multiplexer Integration (`mux.<name>`):** Select mode (`Auto-Resume & Command Palette Only (Zero Key Conflicts)`, `Sub-Table Prefix (e.g. ctrl+a>a + c/s/g/d/r)`, or `Disabled / Skip`), and optionally run `aide mux <name> install` directly from the UI.

#### 3.4.3 Mid-Session Overlay Modal (`<prefix> + m / c / s / g / d`)
- Triggered inside a running session via `ctrl+b c` (Capabilities), `ctrl+b s` (Sandbox), `ctrl+b g` (Gateway/Runtime), `ctrl+b d` (Diagnostics), or `ctrl+b m` (Menu with tab switcher `1-4` or `Left`/`Right`).
- **Fixes previous modal bugs:**
  - `Enter` is delegated to the active `huh` form / selector instead of prematurely closing the modal on an empty changeset.
  - `Tab` / `Shift+Tab` navigates form fields naturally.
- **Default Scope = `This Session Only` (`session.ScopeSession`):**
  - Every mid-session action form (`Capabilities`, `Sandbox`, `Gateway`) includes an explicit **Apply Scope** selector at the bottom, defaulted to:
    1. **`● This Session Only (Default)`** — Applies in-memory to the running session and hot-restarts the agent immediately without touching disk files.
    2. **`○ Save to Project (.aide.yaml)`** — Persists to the repository's `.aide.yaml` and hot-restarts.
    3. **`○ Save to Global Config`** — Persists to `~/.config/aide/` and hot-restarts.

---

### 3.5 Commit History Cleanup (`/review-commits` Plan)

Once the implementation stories above pass all tests and verification gates, fold the branch's granular milestone/fixup commits (`e50b0e7..HEAD`) into **7 clean, logical commits** on `feat/runtime-tui-session-control` (0 tracker leaks, 0 AI attribution, classic commit style):

1. `Add ghostty-vt terminal emulator wrapper and Nix static build`
2. `Add session control socket, token auth, and hot-restart lifecycle`
3. `Add PTY session host, OSC 7577/7501 emitter, and prefix key scanner`
4. `Add universal harness resume flags and session ID capture`
5. `Add native terminal multiplexer adapters and mux config schema`
6. `Add interactive aide config TUI and mid-session control modal`
7. `Wire CLI session commands, launcher host handoff, and docs`

---

## 4. Verification & Acceptance Criteria

1. **CLI Contract:**
   - `aide ui` no longer exists (`aide ui` returns unknown command or treats as profile lookup per root command rules; removed from `knownSubcommands`).
   - `aide config` launches the Home Screen in a TTY; `aide config <profiles|capabilities|sandbox|gateways|secrets|doctor|keys>` jumps directly to that screen; `aide config show|edit|migrate|schema` work non-interactively as before.
2. **Prefix & Direct Chord State Machine:**
   - Unit tests in `internal/sessionhost/paste_test.go` and `host_test.go` verify:
     - `ctrl+b` followed by `c`, `s`, `g`, `d`, `r`, `u`, `m` triggers the corresponding screen or silent reload (`r`), across both raw control bytes (`0x02`) and Kitty `CSI u` (`\x1b[98;5u`, `\x1b[98;5:1u` + `:3u` release).
     - `ctrl+b` followed by `ctrl+b` forwards a single literal `0x02` byte to the child PTY.
     - Single characters (`c`, `s`, `r`) typed normally without `ctrl+b` pass straight through to the child PTY untouched.
     - Direct modifier chords (e.g., `menu: "ctrl+p"`) fire in one keypress when configured.
3. **Multiplexer Config & Zero-Conflict Default:**
   - Unit tests in `internal/mux/mux_test.go` verify:
     - By default (when `mux.rex.prefix` and `mux.rex.keys` are unset), `RexAideLuaWithConfig` emits `rex.resume.allow` and `rex.action(...)` registrations with **zero `rex.bind(...)` calls**.
     - When `mux.rex.prefix: "ctrl+a>a"` and `keys: { capabilities: "c", reload: "r" }` are set, `RexAideLuaWithConfig` binds `"ctrl+a>a>c"` and `"ctrl+a>a>r"` without the user repeating `"ctrl+a>a"` on each key.
     - When `mux.<name>.enabled: false`, `aide mux <name> install` skips installation cleanly.
4. **TUI & Mid-Session Modal UX:**
   - Unit and Golden/Tea model tests in `internal/tui/` verify:
     - All 7 `aide config` screens render and navigate with `/`, `j`/`k`, `Enter`, `Esc`, and `Space`.
     - Live directory autosuggest (`internal/tui/dirinput_test.go`) suggests matching directories from disk and autocompletes on `Tab`.
     - Mid-session modal defaults to `session.ScopeSession` (`This Session Only`) and supports selecting `ScopeProject` or `ScopeGlobal`.
5. **Quality Gates:**
   - `make all`, `make lint`, `make security/gosec`, and doc-sync (`docs/cli-reference.md`, `docs/configuration.md`, `DESIGN.md`) pass with zero warnings.

---

## 5. Review Records

- **Review Mode:** Full (`/egm-review` 4-agent UX & architecture swarm + `/ponytail-review` caller & seam audit)
- **Evidence Provenance:** `feat/runtime-tui-session-control` @ `5abbde5`, verified against `cmd/aide/{config,ui,status,commands,main,mux}.go`, `internal/config/{schema,jsonschema,project_layers,gateway}.go`, `internal/gatewaypreset/preset.go`, `internal/sessionhost/{host,paste}.go`, `internal/mux/{rex,integrations}.go`, `internal/tui/{dashboard,modal}/*.go`.
- **Completed Review Outcomes & Finding Dispositions:**
  1. **EGM 4-Agent Review (`ed34048d` `egm-design`, `a377e66e` `egm-zoom-out`, `d5d66085` `egm-comprehension`, `f5da1680` `egm-inventive-catalyst`):**
     - *Blocker 1 (Hand-rolled 1-line components & 3-axis focus maze):* **Fixed in Spec §3.4** by adopting `charmbracelet/huh` + `bubbles/list` + `lrstanley/bubblezone` with single-focus guided forms, `/` filter, and vim `j`/`k` navigation.
     - *Blocker 2 (Missing profile-to-capability assignment & missing Gateway screen):* **Fixed in Spec §3.4.2** via `huh.MultiSelect` capability checklists and dedicated `Gateways & Model Routing` screen backed by `internal/gatewaypreset`.
     - *Blocker 3 (Mid-session modal scope & premature `Enter` interception):* **Fixed in Spec §3.4.3** by delegating `Enter` to active `huh` forms and defaulting scope to `This Session Only` (`ScopeSession`).
  2. **Ponytail Review (`/ponytail-review` against codebase callers):**
     - *Finding 1 (Blocker — `cmd/aide/status.go` calls `runStandaloneDashboard`):* **Fixed in Spec §3.1** — move `runStandaloneDashboard`, `runDashboard`, `resolveDashboardAreaFlags`, and `cmdDashboardDeps` into `cmd/aide/config.go` when deleting `cmd/aide/ui.go`.
     - *Finding 2 (Blocker — Non-TTY `aide config` exit code & `internal/mux/integrations.go` fallback):* **Fixed in Spec §3.1** — return non-zero TTY error when `aide config` is invoked non-interactively without a subcommand, support `--section`/`--tab`/`--area`/`--profile`, and update `integrations.go` (`|| aide config`).
     - *Finding 3 (Blocker — `internal/config/jsonschema.go` and `internal/config/project_layers.go` drift):* **Fixed in Spec §3.2 & §3.3** — update `jsonschema.go` and `project_layers.go` alongside `schema.go` so `TestJSONSchemaDrift` and `.aide.yaml` layer merging pass.
     - *Finding 4 (Major — Modal `Ctrl+O` & `<prefix> + u` handoff strings):* **Fixed in Spec §3.1 & §3.4.3** — update modal handoff hints to `aide config` and wire `<prefix> + u` (`bindings.config`).
- **Review Status:** Approved by user (2026-11-30) — Slicing into `.beads/` stories
