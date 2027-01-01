// Package harness is the single table of coding-agent harnesses aide
// knows about. Launcher discovery, sandbox module selection, yolo
// flags, display icons and provisioning profile support are all
// derived from it, so adding a harness means adding one entry here.
//
// pkg/seatbelt is public and must not import internal/, so the sandbox
// module is carried as a factory into pkg/seatbelt/modules rather than
// the modules reading this table.
package harness

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"path/filepath"
	"runtime"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/jskswamy/aide/internal/fsutil"
	"github.com/jskswamy/aide/pkg/seatbelt"
	"github.com/jskswamy/aide/pkg/seatbelt/modules"
)

// Descriptor describes one harness.
type Descriptor struct {
	// Name is the canonical harness name: the binary aide discovers on
	// PATH and the value of a context's agent: field.
	Name string
	// Aliases are other names that resolve to this harness for
	// provisioning and display (e.g. the "cursor" provision driver for
	// "cursor-agent"). They are never used for PATH discovery or
	// sandbox selection.
	Aliases []string
	// Binary is the executable name looked up on PATH.
	Binary string
	// ProfileEnvKey is the env var aide sets to give a profile its own
	// config dir. Empty means profiles are not supported.
	ProfileEnvKey string
	// DefaultConfigDir is the home-relative, slash-separated config dir
	// the harness uses when ProfileEnvKey is unset. Empty when unknown.
	DefaultConfigDir string
	// ConfigEnvKeys are every env var that redirects the harness's
	// config or state location, including ProfileEnvKey.
	ConfigEnvKeys []string
	// Sandbox builds the harness's seatbelt module. Nil means aide has
	// no launcher or sandbox support for the harness.
	Sandbox func() seatbelt.Module
	// YoloSupported reports whether --yolo works for the harness.
	YoloSupported bool
	// YoloFlag is the skip-permissions flag. Empty with YoloSupported
	// means the harness never prompts, so nothing needs adding.
	YoloFlag string
	// Icon is the default display icon.
	Icon string
	// Reach is how many gateways one session of the harness can use.
	Reach Reach
	// ManagementArgs are the first arguments of invocations that never
	// start a session (login, help, version), so no gateway choice is
	// delivered to them.
	ManagementArgs []string
	// NonSessionArgs are the first arguments of one-shot non-interactive
	// invocations (e.g. codex exec, opencode run) that bypass sessionhost
	// and launch overlays while still receiving gateway choice.
	NonSessionArgs []string
	// ChoiceArgs returns the startup flags that select provider entry
	// for model ("" when the gateway has none). Nil means the harness
	// takes no startup flags.
	ChoiceArgs func(entry, model string) []string
	// ChoiceEnv returns the env vars that select provider entry for
	// model for an invocation with args, or nil when it takes none (no
	// model, a subcommand, or a server the launch does not own). Nil
	// means the harness takes no startup env.
	ChoiceEnv func(args []string, entry, model string) map[string]string
	// Resume defines session ID seeding, resume/continue args,
	// conflicting flag stripping, and session ID discovery.
	Resume ResumeSpec
	// HandoffArgs returns transient CLI args to deliver handoffPath (written
	// inside $AIDE_RUNTIME_DIR) when switching from srcHarness. Nil means the
	// harness has no verified interactive handoff flag (aide still writes
	// handoffPath and prints its path in the restart notice).
	HandoffArgs func(handoffPath, srcHarness string) []string
	// HandoffPassive is true when HandoffArgs attaches context silently
	// without firing an initial LLM turn on startup.
	HandoffPassive bool
}

func passiveHandoffPrompt(handoffPath, srcHarness string) string {
	src := srcHarness
	if src == "" {
		src = "previous"
	}
	return fmt.Sprintf(
		"Read the prior conversation handoff at %s to recover context from the %s session. Briefly summarize where we left off without running any tools, commands, or file edits, then wait for my next instruction.",
		handoffPath, src,
	)
}

// Reach is how a harness uses gateways.
type Reach string

const (
	// ReachNone harnesses take no gateway.
	ReachNone Reach = ""
	// ReachSlot harnesses use at most one gateway per session.
	ReachSlot Reach = "slot"
	// ReachMulti harnesses offer every marked gateway in one session
	// and may start on one of them.
	ReachMulti Reach = "multi"
)

// commonManagementArgs are the invocations every gateway harness
// treats as management.
var commonManagementArgs = []string{"login", "logout", "auth", "mcp", "completion", "help", "--help", "--version"}

// agyManagementArgs derives agy's non-session invocations from agySubcommands
// (single source of truth) plus --help and --version.
var agyManagementArgs = append(slices.Sorted(maps.Keys(agySubcommands)), "--help", "--version")

// claudeManagementArgs are the Claude Code invocations that do not start
// an interactive or print session and should not receive gateway flags.
var claudeManagementArgs = append(slices.Clone(commonManagementArgs),
	"auto-mode", "doctor", "gateway", "import", "install", "kill",
	"logs", "plugin", "plugins", "purge", "respawn", "rm",
	"setup-token", "stop", "ultrareview", "update", "upgrade",
)

// userChoiceFlags are the flags with which a user picks a model or
// provider; a launch that carries one keeps it over aide's choice.
var userChoiceFlags = []string{"--model", "-m", "--provider"}

// IsManagementInvocation reports whether args[0] is a management or
// non-interactive one-shot subcommand that never starts an interactive session.
func (d Descriptor) IsManagementInvocation(args []string) bool {
	if len(args) == 0 {
		return false
	}
	return slices.Contains(d.ManagementArgs, args[0]) || slices.Contains(d.NonSessionArgs, args[0])
}

// ApplyChoice returns args with the startup flags that select entry
// (and model) prepended, the env to add to the launch, and a one-line
// notice when it delivered nothing because the user's own flags win.
// Management invocations get nothing. It runs before ApplyLaunchArgs.
func (d Descriptor) ApplyChoice(args []string, entry, model string) ([]string, map[string]string, string) {
	if entry == "" || (d.ChoiceArgs == nil && d.ChoiceEnv == nil) {
		return args, nil, ""
	}
	if len(args) > 0 && slices.Contains(d.ManagementArgs, args[0]) {
		return args, nil, ""
	}
	if f := userChoiceFlag(args); f != "" {
		return args, nil, fmt.Sprintf("%s sets %s, so the gateway choice %q is not applied", d.Name, f, entry)
	}
	var env map[string]string
	if d.ChoiceEnv != nil {
		env = d.ChoiceEnv(args, entry, model)
	}
	if d.ChoiceArgs != nil {
		args = append(d.ChoiceArgs(entry, model), args...)
	}
	return args, env, ""
}

// opencodeChoiceEnv starts OpenCode on entry/model through its
// per-launch config, on a root launch or `run`. It sets nothing for
// other subcommands or when the launch joins a server aide did not
// start (--server, attach), whose config this env cannot reach.
func opencodeChoiceEnv(args []string, entry, model string) map[string]string {
	if model == "" || (len(args) > 0 && args[0] != "run" && opencodeSubcommands[args[0]]) {
		return nil
	}
	if hasServerFlag(args) {
		return nil
	}
	b, _ := json.Marshal(map[string]string{"model": entry + "/" + model})
	return map[string]string{"OPENCODE_CONFIG_CONTENT": string(b)}
}

// hasServerFlag reports --server or --server=URL in args.
func hasServerFlag(args []string) bool {
	return hasActiveFlag(args, opencodeFlagTakesValue, "--server")
}

var opencodeExtraConflictValueFlags = map[string]bool{"-s": true}

func opencodeFlagTakesValue(name string) bool {
	return opencodeExtraConflictValueFlags[name] || preserveValueFlags[name] || conflictValueFlags[name]
}

// hasActiveFlag reports whether any flag in names appears before "--" outside
// the value position of a known value-taking flag.
func hasActiveFlag(args []string, takesValue func(string) bool, names ...string) bool {
	for i := 0; i < len(args); i++ {
		arg := args[i]
		if arg == "--" {
			return false
		}
		if !strings.HasPrefix(arg, "-") || arg == "-" {
			continue
		}
		name, _, hasEq := strings.Cut(arg, "=")
		if slices.Contains(names, name) {
			return true
		}
		if !hasEq && takesValue != nil && takesValue(name) && i+1 < len(args) {
			i++
		}
	}
	return false
}

// userChoiceFlag returns the first model or provider flag in args,
// as --flag val or --flag=val, or a codex -c model=/model_provider=
// override.
func userChoiceFlag(args []string) string {
	for i, a := range args {
		name, val, hasVal := strings.Cut(a, "=")
		if slices.Contains(userChoiceFlags, name) {
			return name
		}
		if name == "--config" && hasVal {
			a = "-c " + val
		} else if (a == "-c" || a == "--config") && i+1 < len(args) {
			a = "-c " + args[i+1]
		}
		if strings.HasPrefix(a, "-c model=") || strings.HasPrefix(a, "-c model_provider=") {
			return "-c"
		}
	}
	return ""
}

// Names returns the canonical name followed by the aliases.
func (d Descriptor) Names() []string { return append([]string{d.Name}, d.Aliases...) }

// SupportsProfiles reports whether the harness can run under a profile.
func (d Descriptor) SupportsProfiles() bool { return d.ProfileEnvKey != "" }

// DefaultDir is the harness's default config dir under home, or ""
// when it is not known.
func (d Descriptor) DefaultDir(home string) string {
	if d.DefaultConfigDir == "" {
		return ""
	}
	return filepath.Join(home, filepath.FromSlash(d.DefaultConfigDir))
}

// Launchable reports whether aide can discover, sandbox and launch the
// harness.
func (d Descriptor) Launchable() bool { return d.Sandbox != nil }

// SandboxEnv returns the environment overrides the harness's sandbox
// module injects for home and env on the current GOOS, or nil when the
// harness has no sandbox module or EnvProvider.
func (d Descriptor) SandboxEnv(home string, env []string) map[string]string {
	if d.Sandbox == nil {
		return nil
	}
	ep, ok := d.Sandbox().(seatbelt.EnvProvider)
	if !ok {
		return nil
	}
	return ep.AgentEnv(&seatbelt.Context{HomeDir: home, Env: env, GOOS: runtime.GOOS})
}

// YoloArgs returns the args that skip permission prompts, and false
// when the harness has no yolo mode.
func (d Descriptor) YoloArgs() ([]string, bool) {
	if !d.YoloSupported {
		return nil, false
	}
	if d.YoloFlag == "" {
		return nil, true
	}
	return []string{d.YoloFlag}, true
}

// opencodeSubcommands is the set of OpenCode v2 subcommands.
// Only "run" supports the --auto flag.
var opencodeSubcommands = map[string]bool{
	"acp": true, "api": true, "attach": true, "auth": true,
	"completion": true, "db": true, "debug": true, "export": true,
	"github": true, "import": true, "mcp": true, "mini": true,
	"models": true, "pair": true, "plugin": true, "pr": true,
	"reload": true, "run": true, "serve": true, "service": true,
	"session": true, "stats": true, "uninstall": true, "update": true,
	"upgrade": true, "web": true,
}

// ApplyYolo returns args with the harness's yolo flag applied.
// When yolo is unsupported or needs no flag (e.g. Pi), args is returned unchanged.
// If args already contains the yolo flag, args is returned unchanged.
// For OpenCode, subcommands are respected: '--auto' is placed after 'run',
// omitted for subcommands that do not accept it, and prepended for root invocations.
func (d Descriptor) ApplyYolo(args []string) []string {
	if !d.YoloSupported || d.YoloFlag == "" {
		return args
	}
	if slices.Contains(args, d.YoloFlag) {
		return args
	}
	if d.Name == "omp" && slices.Contains(args, "--yolo") {
		return args
	}

	if d.Name == "opencode" {
		if len(args) == 0 {
			return []string{d.YoloFlag}
		}
		if args[0] == "run" {
			out := make([]string, 0, len(args)+1)
			out = append(out, "run", d.YoloFlag)
			out = append(out, args[1:]...)
			return out
		}
		if opencodeSubcommands[args[0]] {
			// Subcommand does not accept --auto; do not inject it.
			return args
		}
	}

	out := make([]string, 0, len(args)+1)
	out = append(out, d.YoloFlag)
	out = append(out, args...)
	return out
}

// opencodeStandaloneLeaves maps each OpenCode v2 subcommand whose
// leaf accepts --standalone to that leaf's child subcommands. A nil
// value means the subcommand is itself the leaf. Parents such as auth
// and session reject the flag, so it must follow the child.
var opencodeStandaloneLeaves = map[string][]string{
	"run": nil, "mini": nil, "api": nil, "models": nil, "stats": nil, "reload": nil,
	"auth":    {"list", "login", "logout", "export", "import", "switch"},
	"session": {"list", "delete", "export", "import"},
}

// ApplyLaunchArgs returns args with the flags every launch of the
// harness needs, independent of yolo. OpenCode v2 otherwise attaches
// to a per-user background service that keeps the env of whichever
// launch started it, so the profile's env and sandbox are ignored;
// '--standalone' gives the session a private server. It goes after the
// leaf whose own help lists it ('auth list --standalone'), is omitted
// for other subcommands, and is prepended for root invocations. An
// explicit --standalone or --server wins.
//
// Antigravity (agy 1.6+) similarly supports a shared local CLI server
// (Shared Server: attach|auto-start in settings.json). Root launches
// prepend '--no-server' so aide's per-session sandbox, env, and
// --log-file PID tracking cannot be bypassed by attaching to a shared
// server. Explicit --server, --no-server, and subcommands are left alone.
func (d Descriptor) ApplyLaunchArgs(args []string) []string {
	switch d.Name {
	case "agy":
		if hasActiveFlag(args, agyFlagTakesValue, "--no-server", "--server") || hasAgySubcommand(args) || d.IsManagementInvocation(args) {
			return args
		}
		return append([]string{"--no-server"}, args...)
	case "opencode":
		if hasActiveFlag(args, opencodeFlagTakesValue, "--standalone", "--server") {
			return args
		}
		if len(args) == 0 || !opencodeSubcommands[args[0]] {
			return append([]string{"--standalone"}, args...)
		}
		children, ok := opencodeStandaloneLeaves[args[0]]
		if !ok {
			return args
		}
		leaf := 1
		if children != nil {
			if len(args) < 2 || !slices.Contains(children, args[1]) {
				return args
			}
			leaf = 2
		}
		out := make([]string, 0, len(args)+1)
		out = append(out, args[:leaf]...)
		out = append(out, "--standalone")
		return append(out, args[leaf:]...)
	default:
		return args
	}
}

// descriptors is the harness table, kept in name order.
var descriptors = []Descriptor{
	{
		Name:           "agy",
		Aliases:        []string{"antigravity"},
		Binary:         "agy",
		Sandbox:        modules.AntigravityAgent,
		YoloSupported:  true,
		YoloFlag:       "--dangerously-skip-permissions",
		Icon:           "🛸",
		ManagementArgs: agyManagementArgs,
		Resume: ResumeSpec{
			CaptureMode:             CaptureDirScan,
			overrideBoolFlags:       agyBoolFlags,
			extraValueFlags:         map[string]bool{"--log-file": true, "--hub-port": true},
			extraConflictValueFlags: map[string]bool{"-i": true, "-r": true},
			resumeIDArgs:            func(id string) []string { return []string{"--conversation", id} },
			continueArgs:            func() []string { return []string{"--continue"} },
			discover:                discoverAgySessionID,
			snapshot:                snapshotAgySessionIDs,
			trackProcess:            trackAgyProcessSessionID,
		},
		HandoffArgs: func(handoffPath, srcHarness string) []string {
			return []string{"-i", passiveHandoffPrompt(handoffPath, srcHarness)}
		},
	},
	{
		Name:    "aider",
		Binary:  "aider",
		Sandbox: modules.AiderAgent,
		Resume: ResumeSpec{
			CaptureMode:     CaptureFallback,
			extraValueFlags: map[string]bool{"-f": true},
			continueArgs:    func() []string { return []string{"--restore-chat-history"} },
		},
		HandoffArgs: func(handoffPath, _ string) []string {
			return []string{"--read", handoffPath}
		},
		HandoffPassive: true,
	},
	{
		Name:          "amp",
		Binary:        "amp",
		ConfigEnvKeys: []string{"AMP_HOME"},
		Sandbox:       modules.AmpAgent,
		Resume: ResumeSpec{
			CaptureMode:  CaptureFallback,
			resumeIDArgs: func(id string) []string { return []string{"threads", "continue", id} },
			continueArgs: func() []string { return []string{"threads", "continue", "--last"} },
		},
	},
	{
		Name:             "claude",
		Binary:           "claude",
		ProfileEnvKey:    "CLAUDE_CONFIG_DIR",
		DefaultConfigDir: ".claude",
		ConfigEnvKeys:    []string{"CLAUDE_CONFIG_DIR"},
		Sandbox:          modules.ClaudeAgent,
		YoloSupported:    true,
		YoloFlag:         "--dangerously-skip-permissions",
		Icon:             "🤖",
		Reach:            ReachSlot,
		ManagementArgs:   claudeManagementArgs,
		Resume: ResumeSpec{
			CaptureMode:    CaptureSeededHook,
			launchSeedArgs: func(id string) []string { return []string{"--session-id", id} },
			resumeIDArgs:   func(id string) []string { return []string{"--resume", id} },
			continueArgs:   func() []string { return []string{"--continue"} },
			discover: func(_ context.Context, env map[string]string, _ time.Time) (string, error) {
				return readRuntimeSessionID(env)
			},
		},
		HandoffArgs: func(handoffPath, _ string) []string {
			return []string{"--append-system-prompt-file", handoffPath}
		},
		HandoffPassive: true,
	},
	{
		Name:             "codex",
		Binary:           "codex",
		ProfileEnvKey:    "CODEX_HOME",
		DefaultConfigDir: ".codex",
		ConfigEnvKeys:    []string{"CODEX_HOME"},
		Sandbox:          modules.CodexAgent,
		YoloSupported:    true,
		YoloFlag:         "--approve-for-me",
		Icon:             "📝",
		Reach:            ReachSlot,
		ManagementArgs:   commonManagementArgs,
		NonSessionArgs:   []string{"exec"},
		ChoiceArgs: func(entry, model string) []string {
			args := []string{"-c", "model_provider=" + entry}
			if model != "" {
				args = append(args, "-c", "model="+model)
			}
			return args
		},
		Resume: ResumeSpec{
			CaptureMode:     CaptureDirScan,
			PreserveShortC:  true,
			extraValueFlags: map[string]bool{"-a": true, "-s": true, "-C": true, "-i": true, "-p": true},
			resumeIDArgs:    func(id string) []string { return []string{"resume", id} },
			continueArgs:    func() []string { return []string{"resume", "--last"} },
			discover:        discoverCodexSessionID,
			snapshot:        snapshotCodexSessionIDs,
		},
		HandoffArgs: func(handoffPath, srcHarness string) []string {
			return []string{passiveHandoffPrompt(handoffPath, srcHarness)}
		},
	},
	{
		Name:             "copilot",
		Binary:           "copilot",
		ProfileEnvKey:    "COPILOT_HOME",
		DefaultConfigDir: ".copilot",
		ConfigEnvKeys:    []string{"COPILOT_HOME"},
		Sandbox:          modules.CopilotAgent,
		YoloSupported:    true,
		YoloFlag:         "--yolo",
		Icon:             "✈️",
		Resume: ResumeSpec{
			CaptureMode:             CaptureTap,
			extraConflictValueFlags: map[string]bool{"-i": true},
			resumeIDArgs:            func(id string) []string { return []string{"--resume", id} },
			continueArgs:            func() []string { return []string{"--continue"} },
		},
		HandoffArgs: func(handoffPath, srcHarness string) []string {
			return []string{"-i", passiveHandoffPrompt(handoffPath, srcHarness)}
		},
	},
	{
		Name:          "cursor-agent",
		Aliases:       []string{"cursor"},
		Binary:        "cursor-agent",
		ConfigEnvKeys: []string{"CURSOR_CONFIG_DIR"},
		Sandbox:       modules.CursorAgent,
		Icon:          "🖱",
		Resume: ResumeSpec{
			CaptureMode:  CaptureFallback,
			resumeIDArgs: func(id string) []string { return []string{"--resume", id} },
			continueArgs: func() []string { return []string{"--continue"} },
		},
	},
	{
		// GEMINI_HOME is what aide has always used; upstream Gemini CLI
		// reads GEMINI_CLI_HOME. Left as is: Gemini is out of scope.
		Name:             "gemini",
		Binary:           "gemini",
		ProfileEnvKey:    "GEMINI_HOME",
		DefaultConfigDir: ".gemini",
		ConfigEnvKeys:    []string{"GEMINI_HOME"},
		Sandbox:          modules.GeminiAgent,
		YoloSupported:    true,
		YoloFlag:         "--yolo",
		Icon:             "✨",
		Resume: ResumeSpec{
			CaptureMode:             CaptureDirScan,
			extraConflictValueFlags: map[string]bool{"-i": true},
			resumeIDArgs:            func(id string) []string { return []string{"--resume", id} },
			continueArgs:            func() []string { return []string{"--resume", "latest"} },
			discover:                discoverGeminiSessionID,
			snapshot:                snapshotGeminiSessionIDs,
		},
		HandoffArgs: func(handoffPath, srcHarness string) []string {
			return []string{"-i", passiveHandoffPrompt(handoffPath, srcHarness)}
		},
	},
	{
		Name:          "goose",
		Binary:        "goose",
		ConfigEnvKeys: []string{"GOOSE_PATH_ROOT"},
		Sandbox:       modules.GooseAgent,
		Resume: ResumeSpec{
			CaptureMode:  CaptureFallback,
			resumeIDArgs: func(id string) []string { return []string{"session", "--resume", "--name", id} },
			continueArgs: func() []string { return []string{"session", "--resume"} },
		},
	},
	{
		// Hermes has a hook provisioning driver but no sandbox module, so
		// it is not launchable and not discovered on PATH.
		Name:   "hermes",
		Binary: "hermes",
		Resume: ResumeSpec{
			CaptureMode: CaptureNone,
		},
	},
	{
		// OMP (Oh My Pi) keeps default agent state in ~/.omp/agent,
		// overridden by PI_CODING_AGENT_DIR. Scrubbing PI_CONFIG_DIR,
		// OMP_PROFILE, PI_PROFILE, PI_CODING_AGENT_SESSION_DIR and
		// PI_CONFIG_FILES prevents inherited shell selectors from routing
		// state or overlays outside the selected profile directory.
		Name:             "omp",
		Binary:           "omp",
		ProfileEnvKey:    "PI_CODING_AGENT_DIR",
		DefaultConfigDir: ".omp/agent",
		ConfigEnvKeys: []string{
			"PI_CODING_AGENT_DIR",
			"PI_CODING_AGENT_SESSION_DIR",
			"PI_CONFIG_DIR",
			"OMP_PROFILE",
			"PI_PROFILE",
			"PI_CONFIG_FILES",
		},
		Sandbox:        modules.OmpAgent,
		YoloSupported:  true,
		YoloFlag:       "--auto-approve",
		Icon:           "🧭",
		Reach:          ReachMulti,
		ManagementArgs: commonManagementArgs,
		ChoiceArgs: func(entry, model string) []string {
			if model == "" {
				return nil
			}
			return []string{"--model", entry + "/" + model}
		},
		Resume: ResumeSpec{
			CaptureMode:  CaptureHookScan,
			resumeIDArgs: func(id string) []string { return []string{"--resume=" + id} },
			continueArgs: func() []string { return []string{"--continue"} },
			discover:     discoverOMPSessionID,
			snapshot:     snapshotOMPSessionIDs,
		},
		HandoffArgs: func(handoffPath, _ string) []string {
			return []string{"--append-system-prompt", handoffPath}
		},
		HandoffPassive: true,
	},
	{
		Name:             "opencode",
		Binary:           "opencode",
		ProfileEnvKey:    "OPENCODE_CONFIG_DIR",
		DefaultConfigDir: ".config/opencode",
		ConfigEnvKeys:    []string{"OPENCODE_CONFIG_DIR", "OPENCODE_CONFIG"},
		Sandbox:          modules.OpenCodeAgent,
		YoloSupported:    true,
		YoloFlag:         "--auto",
		Icon:             "🔷",
		Reach:            ReachMulti,
		ManagementArgs: append(slices.Clone(commonManagementArgs),
			"models", "stats", "session", "db", "export", "debug", "pr",
		),
		NonSessionArgs: []string{"run"},
		ChoiceEnv:      opencodeChoiceEnv,
		Resume: ResumeSpec{
			CaptureMode:             CaptureHookScan,
			extraConflictValueFlags: opencodeExtraConflictValueFlags,
			resumeIDArgs:            func(id string) []string { return []string{"--session", id} },
			continueArgs:            func() []string { return []string{"--continue"} },
			discover: func(_ context.Context, env map[string]string, _ time.Time) (string, error) {
				return readRuntimeSessionID(env)
			},
		},
		HandoffArgs: func(handoffPath, srcHarness string) []string {
			return []string{"--prompt", passiveHandoffPrompt(handoffPath, srcHarness)}
		},
	},
	{
		// Pi's --approve trusts project-local files, a separate decision
		// aide leaves to the user; it is not a permissions bypass.
		// PI_CODING_AGENT_SESSION_DIR moves sessions out of the config
		// dir (`pi --help`), so a shell export would share them across
		// profiles.
		Name:             "pi",
		Binary:           "pi",
		ProfileEnvKey:    "PI_CODING_AGENT_DIR",
		DefaultConfigDir: ".pi/agent",
		ConfigEnvKeys:    []string{"PI_CODING_AGENT_DIR", "PI_CODING_AGENT_SESSION_DIR"},
		Sandbox:          modules.PiAgent,
		YoloSupported:    true,
		Icon:             "🥧",
		Reach:            ReachMulti,
		ManagementArgs:   commonManagementArgs,
		ChoiceArgs: func(entry, model string) []string {
			if model == "" {
				return nil
			}
			return []string{"--provider", entry, "--model", model}
		},
		Resume: ResumeSpec{
			CaptureMode:    CaptureSeededTap,
			launchSeedArgs: func(id string) []string { return []string{"--session-id", id} },
			resumeIDArgs:   func(id string) []string { return []string{"--session", id} },
			continueArgs:   func() []string { return []string{"--continue"} },
			discover:       discoverPiSessionID,
			snapshot:       snapshotPiSessionIDs,
		},
		HandoffArgs: func(handoffPath, _ string) []string {
			return []string{"--append-system-prompt", handoffPath}
		},
		HandoffPassive: true,
	},
}

func init() {
	if !sort.SliceIsSorted(descriptors, func(i, j int) bool {
		return descriptors[i].Name < descriptors[j].Name
	}) {
		panic("harness: descriptors must be sorted by name")
	}
}

// All returns every descriptor in name order. The result is a copy.
func All() []Descriptor {
	out := make([]Descriptor, len(descriptors))
	for i, d := range descriptors {
		out[i] = d.clone()
	}
	return out
}

// clone returns d with its slices copied, so callers cannot mutate the
// table.
func (d Descriptor) clone() Descriptor {
	d.Aliases = slices.Clone(d.Aliases)
	d.ConfigEnvKeys = slices.Clone(d.ConfigEnvKeys)
	d.ManagementArgs = slices.Clone(d.ManagementArgs)
	d.NonSessionArgs = slices.Clone(d.NonSessionArgs)
	return d
}

// Lookup returns the descriptor whose name or alias is name.
func Lookup(name string) (Descriptor, bool) {
	for _, d := range descriptors {
		if slices.Contains(d.Names(), name) {
			return d.clone(), true
		}
	}
	return Descriptor{}, false
}

// ProfileConfigDir is the native config dir harness uses under profile
// name: override tilde-expanded against home when set, otherwise
// ~/.<harness>-<name>.
func ProfileConfigDir(harness, name, override, home string) string {
	if override != "" {
		return fsutil.ExpandHome(override, home)
	}
	return filepath.Join(home, fmt.Sprintf(".%s-%s", harness, name))
}

// EligibleForProfile reports whether this harness participates in
// profile-scoped headless queries and conversation discovery for profileName.
// Profile-isolated v1 harnesses (claude, codex, omp, opencode, pi) are eligible
// on every profile; agy is eligible only on the built-in default profile.
func (d Descriptor) EligibleForProfile(profileName string) bool {
	switch d.Name {
	case "claude", "codex", "omp", "opencode", "pi":
		return true
	case "agy":
		return profileName == "" || profileName == "default"
	default:
		return false
	}
}
