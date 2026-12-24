package launcher

import (
	"bufio"
	"cmp"
	"context"
	"errors"
	"fmt"
	"io"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"syscall"
	"time"

	"github.com/google/uuid"
	"golang.org/x/term"

	"github.com/jskswamy/aide/internal/capability"
	"github.com/jskswamy/aide/internal/config"
	"github.com/jskswamy/aide/internal/consent"
	aidectx "github.com/jskswamy/aide/internal/context"
	"github.com/jskswamy/aide/internal/diag"
	"github.com/jskswamy/aide/internal/envscrub"
	"github.com/jskswamy/aide/internal/fsutil"
	"github.com/jskswamy/aide/internal/handoff"
	"github.com/jskswamy/aide/internal/harness"
	"github.com/jskswamy/aide/internal/prefs"
	"github.com/jskswamy/aide/internal/sandbox"
	"github.com/jskswamy/aide/internal/secrets"
	"github.com/jskswamy/aide/internal/session"
	"github.com/jskswamy/aide/internal/sessionctl"
	"github.com/jskswamy/aide/internal/sessionhost"
	"github.com/jskswamy/aide/internal/trust"
	"github.com/jskswamy/aide/internal/tui"
	"github.com/jskswamy/aide/internal/tui/dashboard"
	"github.com/jskswamy/aide/internal/tui/launchhud"
	"github.com/jskswamy/aide/internal/tui/statusview"
	"github.com/jskswamy/aide/internal/tui/yubikey"
	"github.com/jskswamy/aide/internal/ui"
	"github.com/jskswamy/aide/internal/usage"
	"github.com/jskswamy/aide/pkg/seatbelt"
)

//go:generate mockgen -destination=mocks/mock_execer.go -package=mocks github.com/jskswamy/aide/internal/launcher Execer

// Execer abstracts process execution for testability.
type Execer interface {
	Exec(binary string, args []string, env []string) error
}

// SyscallExecer replaces the current process with the given binary via syscall.Exec.
type SyscallExecer struct{}

// Exec calls syscall.Exec, replacing the current process.
func (s *SyscallExecer) Exec(binary string, args []string, env []string) error {
	return syscall.Exec(binary, args, env)
}

func xdgConfigDir(homeDir string) string {
	cfgBase := fsutil.XDG(os.Getenv("XDG_CONFIG_HOME"), homeDir, ".config")
	if cfgBase == "" {
		return ""
	}
	return filepath.Join(cfgBase, "aide")
}

// ApplyNeverAllowToPolicy resolves neverAllow template paths and adds them to
// policy.ExtraDenied and policy.NeverAllow while filtering matching entries out
// of policy.ExtraReadable and policy.ExtraWritable.
func ApplyNeverAllowToPolicy(policy *sandbox.Policy, neverAllow []string, homeDir, projectRoot, rtDirPath string) {
	if policy == nil || len(neverAllow) == 0 {
		return
	}
	templateVars := sandbox.PathTemplateVars(homeDir, projectRoot, rtDirPath)
	resolvedNever := make([]string, 0, len(neverAllow))
	for _, na := range neverAllow {
		r, rerr := sandbox.ResolvePaths([]string{na}, templateVars)
		if rerr != nil {
			continue
		}
		resolvedNever = append(resolvedNever, r...)
	}
	for _, na := range resolvedNever {
		if strings.TrimSpace(na) == "" {
			continue
		}
		expanded := filepath.Clean(fsutil.ExpandHome(na, homeDir))
		if !slices.Contains(policy.ExtraDenied, expanded) {
			policy.ExtraDenied = append(policy.ExtraDenied, expanded)
		}
		if !slices.Contains(policy.NeverAllow, expanded) {
			policy.NeverAllow = append(policy.NeverAllow, expanded)
		}
	}
	policy.ExtraReadable = session.FilterNeverAllowPaths(policy.ExtraReadable, resolvedNever, homeDir)
	policy.ExtraWritable = session.FilterNeverAllowPaths(policy.ExtraWritable, resolvedNever, homeDir)
}

func stripMatchingEnvPatterns(values, denyPatterns []string) []string {
	if len(values) == 0 || len(denyPatterns) == 0 {
		return slices.Clone(values)
	}
	var out []string
	for _, v := range values {
		if !envscrub.MatchAnyEnvPattern(denyPatterns, v) {
			out = append(out, v)
		}
	}
	return out
}

// filterNeverAllowEnv removes any entry from env whose key matches any blocked
// exact name or PREFIX_* pattern.
func filterNeverAllowEnv(env []string, blocked []string) []string {
	if len(blocked) == 0 {
		return env
	}
	result := env[:0:0] // avoid aliasing
	for _, e := range env {
		k, _, _ := strings.Cut(e, "=")
		if !envscrub.MatchAnyEnvPattern(blocked, k) {
			result = append(result, e)
		}
	}
	return result
}

type launchEnvSpec struct {
	Stderr           io.Writer
	Context          config.Context
	SandboxCfg       *config.SandboxPolicy
	ResolvedCapSet   *capability.Set
	CapOverrides     config.SandboxOverrides
	CredPlan         CredentialPlan
	CleanEnv         bool
	ScrubNames       []string
	NeverAllowEnv    []string
	ResolvedEnv      map[string]string
	CredEnv          map[string]string
	SessionSecretEnv map[string]string
	ChoiceEnv        map[string]string
	GatewayExplicit  bool
	ProfileName      string
	HarnessName      string
	HomeDir          string
}

type launchEnvResult struct {
	Env          []string
	ExplicitKeys []string
	BlockedVars  []string
	EnvAllow     []string
	EnvDeny      []string
}

// assembleLaunchEnv builds the agent process environment for both direct launch
// and sessionhost restarts, enforcing Tier 1 (never_allow_env, envscrub pinned,
// scrub_env) -> Tier 2 (sandbox env_deny, clean_env, env_allow) -> Tier 3
// (capability env_allow), while preserving explicit Context.Env and
// CredentialBinding entries against EnvDeny and CleanEnv.
func assembleLaunchEnv(in launchEnvSpec) (launchEnvResult, error) {
	var blockedVars []string
	if len(in.NeverAllowEnv) > 0 {
		blockedVars = append(blockedVars, in.NeverAllowEnv...)
	}
	if in.ResolvedCapSet != nil && len(in.ResolvedCapSet.NeverAllowEnv) > 0 {
		blockedVars = append(blockedVars, in.ResolvedCapSet.NeverAllowEnv...)
	}
	// A stripped keyless placeholder would let Claude Code send its
	// saved login to the gateway.
	for _, b := range in.CredPlan.Bindings {
		for k, v := range b.Set {
			if v == config.KeylessPlaceholder && envscrub.MatchAnyEnvPattern(blockedVars, k) {
				return launchEnvResult{}, fmt.Errorf("never_allow_env strips %s, which keyless gateway %q needs so %s does not send its login; "+
					"remove it from never_allow_env or use a gateway with a token", k, b.Name, in.HarnessName)
			}
		}
	}

	var envDeny, sbAllow []string
	if in.SandboxCfg != nil {
		envDeny = slices.Clone(in.SandboxCfg.EnvDeny)
		sbAllow = slices.Clone(in.SandboxCfg.EnvAllow)
	}
	filteredCapAllow := stripMatchingEnvPatterns(in.CapOverrides.EnvAllow, envDeny)
	effectiveSbAllow := stripMatchingEnvPatterns(sbAllow, envDeny)
	mergedEnvAllow := fsutil.Dedup(append(effectiveSbAllow, filteredCapAllow...))

	permitted := slices.Clone(mergedEnvAllow)
	for _, b := range in.CredPlan.Bindings {
		permitted = append(permitted, b.Permit...)
	}

	baseEnv := os.Environ()
	if len(envDeny) > 0 {
		baseEnv = filterNeverAllowEnv(baseEnv, envDeny)
	}
	if len(blockedVars) > 0 {
		baseEnv = filterNeverAllowEnv(baseEnv, blockedVars)
	}
	if in.CleanEnv || (in.SandboxCfg != nil && in.SandboxCfg.CleanEnv != nil && *in.SandboxCfg.CleanEnv) {
		baseEnv = sandbox.FilterEnv(baseEnv, sandbox.Policy{
			CleanEnv: true,
			EnvAllow: mergedEnvAllow,
			EnvDeny:  envDeny,
		})
	}
	baseEnv = envscrub.ScrubCredentials(baseEnv, launchScrubRegistry(in.Context, permitted), in.ScrubNames)

	var explicitKeys []string
	addExplicit := func(m map[string]string) {
		for k := range m {
			if !envscrub.MatchAnyEnvPattern(blockedVars, k) && !envscrub.IsProtocolSecretName(k) && !envscrub.IsInternalTrackingName(k) && !slices.Contains(explicitKeys, k) {
				explicitKeys = append(explicitKeys, k)
			}
		}
	}

	env := mergeEnv(baseEnv, in.ResolvedEnv)
	addExplicit(in.ResolvedEnv)
	env = mergeEnv(env, in.CredEnv)
	addExplicit(in.CredEnv)
	if len(in.SessionSecretEnv) > 0 {
		env = mergeEnv(env, in.SessionSecretEnv)
		addExplicit(in.SessionSecretEnv)
	}

	rtkDir, rtkEnv, rtkErr := rtkSessionEnv(in.ResolvedCapSet, in.ProfileName, in.Context.Env, blockedVars, in.HomeDir, runtime.GOOS)
	if rtkErr == nil && rtkDir != "" {
		rtkErr = os.MkdirAll(filepath.Join(rtkDir, "tee"), 0o700)
	}
	if rtkErr != nil {
		fmt.Fprintf(in.Stderr, "aide: warning: rtk tracking is off for this session: %v\n", rtkErr)
	} else if rtkDir != "" {
		env = mergeEnv(env, rtkEnv)
		addExplicit(rtkEnv)
	}
	if len(blockedVars) > 0 {
		env = filterNeverAllowEnv(env, blockedVars)
	}
	env = mergeChoiceEnvWithWriter(in.Stderr, env, in.ChoiceEnv, in.GatewayExplicit, blockedVars)
	addExplicit(in.ChoiceEnv)
	env = slices.DeleteFunc(env, func(e string) bool {
		k, _, _ := strings.Cut(e, "=")
		return envscrub.IsProtocolSecretName(k) || envscrub.IsInternalTrackingName(k)
	})

	return launchEnvResult{
		Env:          env,
		ExplicitKeys: explicitKeys,
		BlockedVars:  blockedVars,
		EnvAllow:     mergedEnvAllow,
		EnvDeny:      envDeny,
	}, nil
}

// injectAideSessionEnv appends AIDE_* environment variables reflecting the
// active aide session state. Inherited by the agent and all child processes
// (including aide statusline claude invoked by the agent's TUI).
func injectAideSessionEnv(
	env []string,
	sbDisabled bool,
	sandboxCfg *config.SandboxPolicy,
	autoApprove bool,
	caps *capability.Set,
	contextName string,
	agentName string,
	trustInfo *ui.TrustInfo,
	gateway string,
) []string {
	add := make(map[string]string, 10)

	if sbDisabled {
		add["AIDE_SANDBOX"] = "off"
	} else {
		add["AIDE_SANDBOX"] = "on"
	}

	networkMode := "outbound"
	if sandboxCfg != nil && sandboxCfg.Network != nil && sandboxCfg.Network.Mode == "unrestricted" {
		networkMode = "unrestricted"
	}
	add["AIDE_NETWORK_MODE"] = networkMode

	capList := ""
	if caps != nil {
		names := make([]string, 0, len(caps.Capabilities))
		for _, c := range caps.Capabilities {
			names = append(names, c.Name)
		}
		capList = strings.Join(names, ",")
	}
	add["AIDE_CAPS"] = capList

	if trustInfo == nil || trustInfo.Status == "" {
		add["AIDE_TRUST"] = "trusted"
	} else {
		add["AIDE_TRUST"] = "untrusted"
	}

	if autoApprove {
		add["AIDE_AUTO_APPROVE"] = "1"
	}

	// AIDE_PROFILE is the current name; AIDE_CONTEXT stays for scripts
	// and statuslines written against older releases. Same value.
	if contextName != "" {
		add["AIDE_PROFILE"] = contextName
		add["AIDE_CONTEXT"] = contextName
	}

	if agentName != "" {
		add["AIDE_AGENT"] = agentName
	}

	add["AIDE_GATEWAY"] = gateway

	return mergeEnv(env, add)
}

// HandoffSource describes a standalone source conversation to transfer into
// the target harness via handoff.Build on initial launch.
type HandoffSource struct {
	Harness   string
	SessionID string
	Workspace string
}

// Launcher orchestrates the full agent launch flow.
type Launcher struct {
	Execer              Execer
	ConfigDir           string       // override for testing (default: config.Dir())
	LookPath            LookPathFunc // override for testing (default: exec.LookPath)
	Yolo                bool         // inject agent-specific skip-permissions flag
	NoYolo              bool         // override: disable auto-approve (overrides config and --auto-approve)
	Stderr              io.Writer    // override for testing (default: os.Stderr)
	Stdin               io.Reader    // override for testing (default: os.Stdin)
	Stdout              io.Writer    // override for testing (default: os.Stdout)
	StdinIsTTY          func() bool  // override for testing (default: checks os.Stdin)
	ForceNonTTYSecrets  bool         // fail fast without YubiKey TUI (e.g. --format json)
	IgnoreProjectConfig bool         // skip .aide.yaml entirely
	UnrestrictedNetwork bool         // force unrestricted network, clear port rules (-N flag)
	// PolicyHook, when set, receives the final sandbox policy just
	// before it is applied. Tests use it to see what launch builds.
	PolicyHook func(sandbox.Policy)
	TrustStore *trust.Store // override for testing (default: trust.DefaultStore())
	// Profile is --profile: select this profile instead of matching.
	Profile string
	// Credentials is --credential; CredentialsSet reports the flag was
	// given, so an empty selection is explicit. It replaces the saved
	// and profile-default selection for this launch only.
	Credentials    []string
	CredentialsSet bool
	// PrefsPath overrides the repository preferences file (default:
	// prefs.DefaultPath under HOME). Launches only read it.
	PrefsPath string

	// Variant selection inputs (optional; zero value disables variant flow).
	VariantOverrides   map[string][]string
	ConsentStore       *consent.Store
	Prompter           capability.Prompter
	AutoYes            bool
	Interactive        bool
	inReader           *bufio.Reader
	promptProjectTrust bool

	// Diagnose enables post-mortem report generation (forks instead of execve).
	Diagnose bool
	// DiagnoseTrace implies Diagnose; additionally captures macOS sandbox denials.
	DiagnoseTrace bool

	// Version, Commit, BuildDate carry the goreleaser-injected build
	// metadata. They are populated in cmd/aide/main.go and surfaced in
	// the --diagnose report's Environment section. Empty values are
	// rendered verbatim ("dev", "none", "unknown" by default).
	Version   string
	Commit    string
	BuildDate string

	// Session resume & state tracking (--resume). When SessionStore is nil,
	// non-interactive non-resume launches skip session file creation to keep
	// unit tests isolated.
	Resume        string
	ResumeSet     bool
	HandoffSource *HandoffSource
	SessionStore  *session.Store

	// Session host supervision (--no-session-host disables interactive PTY supervisor).
	NoSessionHost            bool
	SessionHostRunner        func(sessionhost.Config) error
	ModalRunner              sessionhost.ModalRunner
	DashboardRunner          func(ctx context.Context, req sessionhost.ModalRequest) error
	LaunchHUDRunner          func(context.Context, launchhud.Request) (launchhud.Result, error)
	PreLaunchDashboardRunner func(context.Context, dashboard.Config) error
	skipLaunchHUD            bool

	// SecretCache optionally hands an externally unlocked, profile-scoped
	// *SecretCache (e.g. from Launchpad) into Launch. Launch adopts it when
	// SecretCache.Profile() matches the launched profile, or closes it and
	// allocates a fresh SecretCache on mismatch.
	SecretCache *SecretCache
}

// stderr returns the effective stderr writer.
func (l *Launcher) stderr() io.Writer {
	if l.Stderr != nil {
		return l.Stderr
	}
	return os.Stderr
}

func (l *Launcher) stdinReaderOrFile() io.Reader {
	if l.Stdin != nil {
		return l.Stdin
	}
	return os.Stdin
}

func (l *Launcher) stdoutWriterOrFile() io.Writer {
	if l.Stdout != nil {
		return l.Stdout
	}
	return os.Stdout
}

// stdinReader returns the shared buffered stdin reader for interactive prompts.
func (l *Launcher) stdinReader() *bufio.Reader {
	if l.inReader == nil {
		if l.Stdin != nil {
			l.inReader = bufio.NewReader(l.Stdin)
		} else {
			l.inReader = bufio.NewReader(os.Stdin)
		}
	}
	return l.inReader
}

// prefsPath returns the effective repository preferences file.
func (l *Launcher) prefsPath(homeDir string) string {
	if l.PrefsPath != "" {
		return l.PrefsPath
	}
	return prefs.DefaultPath(homeDir)
}

// configDir returns the effective config directory.
func (l *Launcher) configDir() string {
	if l.ConfigDir != "" {
		return l.ConfigDir
	}
	return config.Dir()
}

// Launch resolves context, decrypts secrets, resolves templates, creates
// a runtime directory, applies sandbox policy, and execs the agent binary.
type launchLoopState struct {
	secretCache   *sessionSecretCache
	secretProfile string
}

// Launch resolves configuration, sandbox policy, and credentials for cwd,
// launches the selected agent (or sessionhost), and iteratively re-anchors
// when sessionhost returns a cross-directory *RelaunchTargetError.
func (l *Launcher) Launch(cwd string, agentOverride string, extraArgs []string, cleanEnv bool, resolve bool, withCaps []string, withoutCaps []string) error {
	origProfile := l.Profile
	origVariants := l.VariantOverrides
	origResume := l.Resume
	origResumeSet := l.ResumeSet
	origHandoffSource := l.HandoffSource
	origCreds := l.Credentials
	origCredsSet := l.CredentialsSet
	origYolo := l.Yolo
	origNoYolo := l.NoYolo
	origUnrestricted := l.UnrestrictedNetwork
	origAutoYes := l.AutoYes
	origSkipHUD := l.skipLaunchHUD
	origConfigDir := l.ConfigDir
	origPrefsPath := l.PrefsPath
	defer func() {
		l.Profile = origProfile
		l.VariantOverrides = origVariants
		l.Resume = origResume
		l.ResumeSet = origResumeSet
		l.HandoffSource = origHandoffSource
		l.Credentials = origCreds
		l.CredentialsSet = origCredsSet
		l.Yolo = origYolo
		l.NoYolo = origNoYolo
		l.UnrestrictedNetwork = origUnrestricted
		l.AutoYes = origAutoYes
		l.skipLaunchHUD = origSkipHUD
		l.ConfigDir = origConfigDir
		l.PrefsPath = origPrefsPath
	}()

	var ls launchLoopState
	defer func() {
		if ls.secretCache != nil {
			ls.secretCache.Close()
		}
	}()

	curCWD := cwd
	curAgent := agentOverride
	curExtraArgs := extraArgs
	curWithCaps := withCaps
	curWithoutCaps := withoutCaps

	for {
		err := l.launchOnce(curCWD, curAgent, curExtraArgs, cleanEnv, resolve, curWithCaps, curWithoutCaps, &ls)
		var relErr *sessionhost.RelaunchTargetError
		if !errors.As(err, &relErr) {
			return err
		}
		rel := relErr.Target
		if verr := rel.Validate(); verr != nil {
			return fmt.Errorf("relaunch target validation: %w", verr)
		}
		if l.ConfigDir != "" {
			if abs, aerr := filepath.Abs(l.ConfigDir); aerr == nil {
				l.ConfigDir = abs
			}
		}
		if l.PrefsPath != "" {
			if abs, aerr := filepath.Abs(l.PrefsPath); aerr == nil {
				l.PrefsPath = abs
			}
		}
		relHome, _ := os.UserHomeDir()
		relCfg, cerr := config.LoadQuiet(l.configDir(), "")
		if cerr != nil {
			return fmt.Errorf("relaunch config load: %w", cerr)
		}
		resolvedTargetCWD, verr := ValidateContinuationWorkspace(relCfg, l.configDir(), rel.Profile, rel.TargetCWD, relHome)
		if verr != nil {
			return fmt.Errorf("relaunch target workspace: %w", verr)
		}
		rel.TargetCWD = resolvedTargetCWD
		if rel.Profile != ls.secretProfile && ls.secretCache != nil {
			ls.secretCache.Close()
			ls.secretCache = nil
			ls.secretProfile = ""
		}
		if cherr := os.Chdir(rel.TargetCWD); cherr != nil {
			return fmt.Errorf("relaunch target directory %q: %w", rel.TargetCWD, cherr)
		}
		fmt.Fprintf(l.stderr(), "aide: switching to %s (%s); your shell will return to %s when this session exits\n", rel.TargetCWD, rel.Harness, cwd)
		curCWD = rel.TargetCWD
		curAgent = rel.Harness
		curExtraArgs = nil
		curWithCaps = nil
		curWithoutCaps = nil
		l.VariantOverrides = nil
		l.Credentials = nil
		l.CredentialsSet = false
		l.Yolo = false
		l.NoYolo = origNoYolo
		l.UnrestrictedNetwork = false
		l.AutoYes = false
		l.Profile = rel.Profile
		var relHandoff *HandoffSource
		if rel.HandoffSource != nil {
			relHandoff = &HandoffSource{
				Harness:   rel.HandoffSource.Harness,
				SessionID: rel.HandoffSource.SessionID,
				Workspace: rel.HandoffSource.Workspace,
			}
		}
		l.applyRelaunchHandoff(relHandoff, rel.FreshSession, rel.HarnessSessionID)
		l.skipLaunchHUD = true
	}
}

func (l *Launcher) launchOnce(cwd string, agentOverride string, extraArgs []string, cleanEnv bool, resolve bool, withCaps []string, withoutCaps []string, ls *launchLoopState) error {
	// Capture outer OSC7577_TOKEN and multiplexer pane identifiers into host memory
	// before env scrubbing strips them.
	outerToken := os.Getenv("OSC7577_TOKEN")
	panes := sessionctl.CapturePanesFromEnv(os.Getenv)
	origExtraArgs := slices.Clone(extraArgs)

	// 1. Load config
	cfg, err := config.Load(l.configDir(), cwd)
	if err != nil {
		return fmt.Errorf("loading config: %w", err)
	}
	if err := l.ensureDefaultProfileOnDisk(cfg, agentOverride); err != nil {
		return err
	}

	// Resolve the user's home directory once. Every downstream caller
	// (tilde expansion, sandbox policy, agent-env injection) reads this
	// value rather than calling os.UserHomeDir() independently. A missing
	// HOME is a hard configuration error — silently passing "" would cause
	// sandbox rules and CLAUDE_CONFIG_DIR to resolve to wrong paths.
	homeDir, err := os.UserHomeDir()
	if err != nil {
		return fmt.Errorf("resolving home directory: %w", err)
	}

	// Preserve Launcher struct fields across calls when --resume supplies defaults.
	origProfile := l.Profile
	origVariants := l.VariantOverrides
	origAgentOverride := agentOverride
	origWithCaps := slices.Clone(withCaps)
	origWithoutCaps := slices.Clone(withoutCaps)
	defer func() {
		l.Profile = origProfile
		l.VariantOverrides = origVariants
	}()

	store := l.resolveSessionStore(homeDir)
	var rr session.ResumeResolution
	var resumedState *session.State
	if l.ResumeSet && !hasNonSessionFlag(origExtraArgs) {
		if store == nil {
			return errors.New("cannot resume session: state directory is unset or relative (set HOME or XDG_STATE_HOME)")
		}
		var rerr error
		rr, rerr = session.ResolveResumeForHarness(store, l.Resume, cwd, cfg.HarnessOf(agentOverride))
		if rerr != nil {
			return rerr
		}
		if rr.Mode == session.ResumeModeSession && rr.State != nil &&
			!isCandidateNonSessionLaunch(cfg, l.Profile, agentOverride, rr.State, origExtraArgs) {
			resumedState = rr.State
			if l.Profile == "" && resumedState.Profile != "" {
				l.Profile = resumedState.Profile
			}
			if agentOverride == "" {
				agentOverride = cmp.Or(resumedState.Agent, resumedState.Harness)
			}
			withCaps, withoutCaps = mergeResumeCaps(resumedState.WithCaps, resumedState.WithoutCaps, withCaps, withoutCaps)
			l.VariantOverrides = mergeResumeVariants(resumedState.Variants, origVariants)
		}
	}

	// 2. Select: trust gate, profile, saved repository preference, final
	// harness and its profile env, as every preview does.
	l.promptProjectTrust = l.Interactive && !l.IgnoreProjectConfig
	res, err := l.ResolveSelection(cfg, cwd, homeDir, SelectionInputs{
		Agent:          agentOverride,
		Credentials:    l.Credentials,
		CredentialsSet: l.CredentialsSet,
	})
	for _, w := range res.Gate.Warnings {
		fmt.Fprintf(l.stderr(), "aide: warning: %s\n", w)
	}
	for _, n := range res.Notices {
		fmt.Fprintf(l.stderr(), "aide: note: %s\n", n)
	}
	if err != nil {
		return err
	}
	if res.Refused != nil {
		return res.Refused
	}
	cfg, gate, rc, inputs, sel := res.Config, res.Gate, res.RC, res.Inputs, res.Sel
	projectRoot := aidectx.ProjectRoot(cwd)

	agentName := rc.Context.Agent
	harnessName := cfg.HarnessOf(agentName)
	harnessDesc, hasHarnessDesc := launchableHarness(harnessName)
	useSessionHost := ShouldUseSessionHost(l.Interactive, l.NoSessionHost, harnessDesc, hasHarnessDesc, origExtraArgs) &&
		(l.SessionHostRunner != nil || (isTerminalFile(os.Stdin) && isTerminalFile(os.Stdout)))
	sessionActive := store != nil && !isNonSessionLaunch(harnessDesc, hasHarnessDesc, origExtraArgs) &&
		(useSessionHost || l.ResumeSet || l.SessionStore != nil)
	persistSession := sessionActive && (!l.NoSessionHost || resumedState != nil)

	var activeState *session.State
	switchedHarness := false
	if sessionActive {
		if resumedState != nil {
			st := resumedState.Clone()
			if st.Harness != "" && cfg.HarnessOf(st.Harness) != harnessName {
				st.HarnessSessionID = ""
				switchedHarness = true
			}
			activeState = &st
		} else {
			st, serr := session.NewState(time.Now())
			if serr != nil {
				return serr
			}
			activeState = &st
		}
	}

	if notice := nativeAuthNotice(harnessName, rc.Context, homeDir); notice != "" {
		fmt.Fprintf(l.stderr(), "aide: note: %s\n", notice)
	}
	// Credential binding and Codex custom provider names, scrubbed from
	// the inherited env below.
	scrubNames := ScrubNames(cfg, homeDir)
	if notice := codexConfigNoticeFor(harnessName, rc.Context, homeDir, os.Getenv); notice != "" {
		fmt.Fprintf(l.stderr(), "aide: note: %s\n", notice)
	}

	// 5. Look up agent binary
	binary, err := ResolveAgentBinary(cfg, agentName)
	if err != nil {
		return err
	}

	// 5a. Credentials: check the
	// selection against the final harness, and decrypt only the selected
	// bindings' stores, all before any side effect: a missing binding,
	// store or key stops the launch here.
	sel.prompt = l.choicePrompter(cwd, homeDir)
	credInputs := inputs
	if sessionActive && resumedState != nil && !l.CredentialsSet && resumedState.Gateway != "" {
		if resumedState.Gateway != gatewayNone || len(rc.Context.GatewayCandidates(cfg.HarnessOf(rc.Context.Agent))) > 0 {
			credInputs.GatewayOverride = resumedState.Gateway
			credInputs.GatewaySet = true
		}
	}
	profileCtx, credPlan, err := PlanProfileCredentials(cfg, rc, credInputs, &sel)
	for _, n := range sel.ChoiceNotices {
		fmt.Fprintf(l.stderr(), "aide: note: %s\n", n)
	}
	if err != nil {
		return err
	}
	rc.Context = profileCtx
	for _, b := range credPlan.Bindings {
		if gw, ok := profileCtx.Gateways[b.Name]; ok {
			if err := config.ValidateGatewayTarget(b.Name, gw); err != nil {
				return err
			}
		}
	}
	if len(credPlan.Bindings) == 0 && len(credPlan.Skipped) > 0 {
		fmt.Fprintf(l.stderr(), "aide: note: %s has no credential for %s (%s: other harnesses only); %s uses its own login\n",
			profileLabel(rc.Name), cfg.HarnessOf(agentName), strings.Join(credPlan.Skipped, ", "), cfg.HarnessOf(agentName))
	}
	var secretCache *SecretCache
	switch {
	case ls != nil && ls.secretCache != nil && ls.secretProfile == rc.Name:
		secretCache = ls.secretCache
	case l.SecretCache != nil && (ls == nil || ls.secretCache == nil):
		if l.SecretCache.Profile() == rc.Name {
			secretCache = l.SecretCache
		} else {
			l.SecretCache.Close()
			secretCache = NewSecretCache(rc.Name)
		}
		l.SecretCache = nil
		if ls != nil {
			ls.secretCache = secretCache
			ls.secretProfile = rc.Name
		} else {
			defer secretCache.Close()
		}
	default:
		if ls != nil && ls.secretCache != nil {
			ls.secretCache.Close()
		}
		if l.SecretCache != nil && l.SecretCache != secretCache {
			l.SecretCache.Close()
			l.SecretCache = nil
		}
		secretCache = NewSecretCache(rc.Name)
		if ls != nil {
			ls.secretCache = secretCache
			ls.secretProfile = rc.Name
		} else {
			defer secretCache.Close()
		}
	}
	interactiveSecrets := l.Interactive && !l.ForceNonTTYSecrets &&
		(l.StdinIsTTY == nil || l.StdinIsTTY()) &&
		yubikey.IsInteractiveTerminal(l.stdinReaderOrFile(), l.stdoutWriterOrFile())
	loadStore := CachingStoreLoader(loadStoreFromWith(
		filepath.Join(l.configDir(), "secrets"),
		secretCache.Loader(context.Background(), interactiveSecrets, l.stdinReaderOrFile(), l.stdoutWriterOrFile()),
	))
	var withheldNotes []string
	credEnv, withheld, err := resolveCredentialEnv(credPlan, loadStore)
	if err != nil {
		return err
	}
	for _, name := range slices.Sorted(maps.Keys(withheld)) {
		fmt.Fprintf(l.stderr(), "aide: warning: gateway %q is withheld for this launch: %v\n", name, withheld[name])
		withheldNotes = append(withheldNotes, fmt.Sprintf("gateway %q is withheld for this launch: %v", name, withheld[name]))
	}
	credPlan.Bindings = slices.DeleteFunc(credPlan.Bindings, func(b PlannedCredential) bool { return withheld[b.Name] != nil })
	l.ensureGatewaySynced(rc, cfg.HarnessOf(agentName), homeDir, credPlan, credEnv)

	// 5b. Resolve effective auto-approve from config layers + CLI flags.
	// Priority: --no-auto-approve (highest) > --auto-approve flag > session override > context > preferences
	var prefYolo *bool
	if cfg.Preferences != nil {
		prefYolo = cfg.Preferences.Yolo
	}
	var sessionYolo *bool
	if sessionActive && activeState != nil {
		sessionYolo = activeState.AutoApprove
	}
	effectiveYolo := l.resolveEffectiveYolo(prefYolo, rc.Context.Yolo, sessionYolo)

	var userArgsToSave []string
	var needsSiblingCheck bool
	if sessionActive && activeState != nil {
		needsSiblingCheck = rr.Mode == session.ResumeModeSession && !switchedHarness && hasHarnessDesc &&
			!harnessDesc.Resume.HasDirDiscovery() &&
			len(harnessDesc.Resume.ResumeIDArgs(activeState.HarnessSessionID)) == 0
		var rerr error
		extraArgs, userArgsToSave, rerr = applySessionResumeArgs(harnessDesc, hasHarnessDesc, rr, switchedHarness, activeState, extraArgs)
		if rerr != nil {
			return rerr
		}
	}

	extraArgs, choiceEnv := l.applyGatewayChoice(rc.Name, harnessName, rc.Context, sel.Gateway, homeDir, extraArgs)
	extraArgs = ApplyLaunchArgs(harnessName, extraArgs)
	if effectiveYolo {
		var err error
		extraArgs, err = ApplyYoloArgs(agentName, extraArgs)
		if err != nil {
			return err
		}
		// No separate warning here — auto-approve is shown in the banner
		// as the last line via renderAutoApprove().
	}

	// 6. Create runtime dir and aide-owned sandbox profile dir, register signal handlers
	rtDir, err := NewRuntimeDir()
	if err != nil {
		return fmt.Errorf("creating runtime dir: %w", err)
	}
	sbDir, err := NewSandboxProfileDir(homeDir)
	if err != nil {
		_ = rtDir.Cleanup()
		return fmt.Errorf("creating sandbox profile dir: %w", err)
	}
	cancelSignals := rtDir.RegisterSignalHandlers(sbDir)
	defer cancelSignals()

	// Helper to clean up on error or supervised session exit
	cleanup := func() {
		_ = rtDir.Cleanup()
		_ = sbDir.Cleanup()
	}

	// 7. Clean stale dirs (best-effort)
	_ = CleanStale()

	// 8. Decrypt secrets if context has Secret
	var secretsMap map[string]string
	if rc.Context.Secret != "" {
		secretsPath := config.ResolveSecretPath(rc.Context.Secret)
		var err error
		secretsMap, err = loadStore(secretsPath)
		if err != nil {
			cleanup()
			return err
		}
	}

	// 9. Build TemplateData, resolve templates
	templateData := &config.TemplateData{
		Secrets:     secretsMap,
		ProjectRoot: projectRoot,
		RuntimeDir:  rtDir.Path(),
	}

	resolvedEnv, err := config.ResolveTemplates(rc.Context.Env, templateData)
	if err != nil {
		cleanup()
		return wrapTemplateError(err, rc.Name, rc.Context.Secret)
	}

	// Tilde-expand leading "~/" in values so the child agent receives
	// absolute paths. Agents (e.g. claude reading CLAUDE_CONFIG_DIR) don't
	// expand "~" themselves, so an unexpanded value reads the wrong dir.
	for k, v := range resolvedEnv {
		if envscrub.IsProtocolSecretName(k) || envscrub.IsInternalTrackingName(k) {
			delete(resolvedEnv, k)
			continue
		}
		resolvedEnv[k] = fsutil.ExpandHome(v, homeDir)
	}

	var sessionSecretEnv map[string]string
	if sessionActive && activeState != nil {
		for k, v := range activeState.SessionEnv {
			if envscrub.IsProtocolSecretName(k) || envscrub.IsInternalTrackingName(k) || envscrub.IsSecretMaterialName(k) ||
				envscrub.IsProviderSecretName(k) || envscrub.IsProviderEndpointName(k) ||
				strings.HasPrefix(k, "AIDE_") {
				continue
			}
			resolvedEnv[k] = fsutil.ExpandHome(v, homeDir)
		}
		if len(activeState.SessionSecretRefs) > 0 {
			sessionSecretEnv = make(map[string]string, len(activeState.SessionSecretRefs))
			for _, k := range slices.Sorted(maps.Keys(activeState.SessionSecretRefs)) {
				ref := activeState.SessionSecretRefs[k]
				val, serr := ResolveStoreKey(loadStore, fmt.Sprintf("session secret %q", k), ref.Store, ref.Key)
				if serr != nil {
					cleanup()
					return serr
				}
				sessionSecretEnv[k] = val
			}
		}
	}

	warnLegacyCredentialEnv(l.stderr(), profileLabel(rc.Name), rc.Context.Env, cfg.CredentialScrubNames())

	// 11. Resolve binary to absolute path (syscall.Exec requires it).
	// Must happen before sandbox wrapping since sandbox rewrites cmd.Path.
	if !filepath.IsAbs(binary) {
		lookPath := l.lookPath()
		resolved, err := lookPath(binary)
		if err != nil {
			cleanup()
			return fmt.Errorf("agent %q not found on PATH: %w", binary, err)
		}
		binary = resolved
	}
	// The banner names the agent; binary may be rewritten to the sandbox
	// wrapper below.
	agentBinary := binary

	sessionGetenv := func(k string) string {
		if v, ok := resolvedEnv[k]; ok {
			return v
		}
		return os.Getenv(k)
	}

	// 12-13. Resolve capabilities and merge them into the sandbox config
	// (DD-18: the sandbox always applies unless explicitly disabled).
	if l.Prompter == nil && l.Interactive {
		l.Prompter = ui.NewTTYPrompter(l.stdinReader(), l.stderr())
	}
	sbRes, err := ResolveSandbox(cfg, rc, SandboxInputs{
		ProjectRoot: projectRoot, HomeDir: homeDir, Getenv: sessionGetenv,
		WithCaps: withCaps, WithoutCaps: withoutCaps,
		UnrestrictedNetwork: l.UnrestrictedNetwork,
		Variants: sandbox.VariantSelectionOptions{
			CLIOverrides: l.VariantOverrides,
			Consent:      l.ConsentStore,
			Prompter:     l.Prompter,
			Interactive:  l.Interactive,
			AutoYes:      l.AutoYes,
			EnvLookup:    sessionGetenv,
		},
	})
	if err != nil {
		cleanup()
		return err
	}
	sandboxCfg, sbDisabled := sbRes.Config, sbRes.Disabled
	if sessionActive && activeState != nil && !sbDisabled {
		sandboxCfg = applySessionSandboxOverridesWithEnv(sandboxCfg, activeState, l.UnrestrictedNetwork, cfg.NeverAllow, cfg.NeverAllowEnv, session.PathVars{
			Home:        homeDir,
			ConfigDir:   xdgConfigDir(homeDir),
			ProjectRoot: projectRoot,
			RuntimeDir:  rtDir.Path(),
		})
	}
	resolvedCapSet, capOverrides, capProvenance := sbRes.Caps, sbRes.Overrides, sbRes.Provenance
	contextCapSet := sbRes.ContextCaps
	configWritableExtra, configReadableExtra, configDeniedExtra := sbRes.ConfigWritable, sbRes.ConfigReadable, sbRes.ConfigDenied

	envRes, err := assembleLaunchEnv(launchEnvSpec{
		Stderr:           l.stderr(),
		Context:          rc.Context,
		SandboxCfg:       sandboxCfg,
		ResolvedCapSet:   resolvedCapSet,
		CapOverrides:     capOverrides,
		CredPlan:         credPlan,
		CleanEnv:         cleanEnv,
		ScrubNames:       scrubNames,
		NeverAllowEnv:    cfg.NeverAllowEnv,
		ResolvedEnv:      resolvedEnv,
		CredEnv:          credEnv,
		SessionSecretEnv: sessionSecretEnv,
		ChoiceEnv:        choiceEnv,
		GatewayExplicit:  sel.Gateway.Source == SourceFlag,
		ProfileName:      rc.Name,
		HarnessName:      cfg.HarnessOf(agentName),
		HomeDir:          homeDir,
	})
	if err != nil {
		cleanup()
		return err
	}
	env, blockedVars := envRes.Env, envRes.BlockedVars
	if len(credPlan.Bindings) == 0 && !l.CredentialsSet {
		var effectivePermitted []string
		for _, p := range envRes.EnvAllow {
			if !envscrub.MatchAnyEnvPattern(blockedVars, p) && !envscrub.MatchAnyEnvPattern(scrubNames, p) {
				effectivePermitted = append(effectivePermitted, p)
			}
		}
		l.noteAmbientProviderKeys(cfg, rc, effectivePermitted)
	}

	// An OpenCode profile with a config dir keeps its accounts in its own
	// database there. The path is read from OPENCODE_CONFIG_DIR before the
	// sandbox and set after it.
	var openCodeDB string
	if cfg.HarnessOf(agentName) == "opencode" && rc.Context.SelectsConfigDir() && opensOpenCodeProfileDB(extraArgs) {
		if openCodeDB, err = openCodeProfileDB(env, blockedVars); err != nil {
			cleanup()
			return err
		}
	}
	var ompConfigRoot string
	if cfg.HarnessOf(agentName) == "omp" && rc.Context.SelectsConfigDir() {
		if ompConfigRoot, err = ompProfileConfigRoot(env, homeDir, blockedVars); err != nil {
			cleanup()
			return err
		}
	}

	var pathWarnings []string
	var diagSandbox diag.SandboxInfo
	// sandboxExtraFiles parks fds the sandbox layer needs the child to
	// inherit (Landlock policy memfd, bwrap seccomp memfd). SyscallExecer
	// ignores it (syscall.Exec preserves all non-CLOEXEC fds), but
	// runDiagnose uses cmd.Start which closes everything outside
	// stdin/stdout/stderr + ExtraFiles.
	var sandboxExtraFiles []*os.File
	harnessArgs := extraArgs
	var applyRes sandbox.ApplyResult
	var runtimeDirDenied bool
	secretValues := collectSecretValues(credEnv, sessionSecretEnv, secretsMap)
	var standaloneHandoffFile string
	var standalonePriorBlock string
	var standaloneSrcHarness string
	defer func() { _ = applyRes.Close() }()
	var trackedLogFile string
	var trackedLogFileManaged bool
	var trackedLogDisabled bool
	var policy *sandbox.Policy
	if sbDisabled {
		diagSandbox.Disabled = true
		if l.HandoffSource != nil {
			var herr error
			standaloneHandoffFile, standalonePriorBlock, standaloneSrcHarness, extraArgs, herr = l.buildStandaloneHandoff(
				rc.Context, harnessName, harnessDesc, hasHarnessDesc, projectRoot, rtDir.Path(), homeDir,
				nil, false, secretValues, extraArgs,
			)
			if herr != nil {
				cleanup()
				return herr
			}
		}
		if useSessionHost && harnessName == "agy" {
			var aideSID string
			if activeState != nil {
				aideSID = activeState.AideSessionID
			}
			extraArgs, trackedLogFile, trackedLogFileManaged, trackedLogDisabled = prepareAgyLogFile(homeDir, cwd, projectRoot, rtDir.Path(), aideSID, 1, extraArgs, cfg.NeverAllow, sandboxCfg, nil, false)
		}
	}
	if !sbDisabled {
		tempDir := os.TempDir()
		mainWorktree := aidectx.MainWorktree(cwd)
		var pw []string
		policy, pw, err = sandbox.PolicyFromConfig(sandboxCfg, sandbox.Paths{ProjectRoot: projectRoot, MainWorktree: mainWorktree, RuntimeDir: rtDir.Path(), HomeDir: homeDir, TempDir: tempDir})
		pathWarnings = pw
		if err != nil {
			cleanup()
			return fmt.Errorf("building sandbox policy: %w", err)
		}
		if policy != nil {
			ApplyNeverAllowToPolicy(policy, cfg.NeverAllow, homeDir, projectRoot, rtDir.Path())
			runtimeDirDenied = isPathDenied(rtDir.Path(), policy.ExtraDenied)
			if l.HandoffSource != nil {
				var herr error
				standaloneHandoffFile, standalonePriorBlock, standaloneSrcHarness, extraArgs, herr = l.buildStandaloneHandoff(
					rc.Context, harnessName, harnessDesc, hasHarnessDesc, projectRoot, rtDir.Path(), homeDir,
					policy, runtimeDirDenied, secretValues, extraArgs,
				)
				if herr != nil {
					cleanup()
					return herr
				}
			}
			// 12b. Propagate merged env, capability/sandbox EnvAllow, EnvDeny, and
			// explicit keys so modules and FilterEnv preserve configured grants.
			policy.Env = env
			policy.EnvAllow = envRes.EnvAllow
			policy.EnvDeny = envRes.EnvDeny
			policy.ExplicitEnv = envRes.ExplicitKeys
			if slices.Contains(policy.Guards, "multiplexer") {
				policy.MuxDenied = sandbox.CollectPreScrubMuxDenied(sessionGetenv, policy.AllowedMultiplexers)
			}
			// 12c. Set agent module for sandbox profile
			policy.AgentModule = ResolveAgentModule(cfg.HarnessOf(agentName))
			// 12d. Apply agent-module env overrides (e.g. claude's
			// CLAUDE_CONFIG_DIR redirect to a sandbox-friendly location).
			// AgentEnv observes the un-injected env via ctx.EnvLookup, so a
			// user-set value is respected — module returns nil for that key
			// and aide leaves it alone.
			env = applyAgentEnv(env, policy)
			// 12e. Sync policy.Env with the post-injection env so the
			// re-exec child receives injected keys (e.g. CLAUDE_CONFIG_DIR)
			// in its serialised policy. Without this, capability guards in
			// the child evaluate env-var-dependent paths from the stale
			// pre-injection snapshot and may grant the wrong Landlock path.
			policy.Env = env
			if err := PrepareAgentSandbox(policy, cfg, cfg.HarnessOf(agentName), binary); err != nil {
				cleanup()
				return err
			}
			if useSessionHost && harnessName == "agy" {
				var aideSID string
				if activeState != nil {
					aideSID = activeState.AideSessionID
				}
				extraArgs, trackedLogFile, trackedLogFileManaged, trackedLogDisabled = prepareAgyLogFile(homeDir, cwd, projectRoot, rtDir.Path(), aideSID, 1, extraArgs, cfg.NeverAllow, sandboxCfg, policy, false)
			}

			cmd := &exec.Cmd{
				Path: binary,
				Args: append([]string{binary}, extraArgs...),
				Env:  env,
			}
			if l.PolicyHook != nil {
				l.PolicyHook(*policy)
			}
			sb := sandbox.NewSandbox()
			var applyErr error
			applyRes, applyErr = sb.Apply(cmd, *policy, sbDir.Path())
			if applyErr != nil {
				cleanup()
				return fmt.Errorf("applying sandbox: %w", applyErr)
			}
			binary = cmd.Path
			extraArgs = cmd.Args[1:]
			env = cmd.Env
			sandboxExtraFiles = applyRes.ExtraFiles

			// Capture sandbox info for --diagnose. Best-effort: profile
			// generation is allowed to fail silently — the report still
			// gets variants/guard names without it.
			diagSandbox.GuardNames = append([]string(nil), policy.Guards...)
			if rendered, gerr := sb.GenerateProfile(*policy); gerr == nil {
				diagSandbox.RenderedSB = rendered
			}
		}
	}
	if openCodeDB != "" {
		env = mergeEnv(env, map[string]string{"OPENCODE_DB": openCodeDB})
	}
	conversationStore := resolveConversationStore(harnessName, homeDir, env, harnessArgs)
	if needsSiblingCheck && hasLiveSiblingSession(sessionctl.DefaultStateDir(homeDir), os.Getpid(), harnessName, cwd, projectRoot, conversationStore) {
		if standaloneHandoffFile != "" {
			_ = os.Remove(standaloneHandoffFile)
		}
		cleanup()
		return fmt.Errorf("cannot resume saved %s session %s without a verified conversation ID while another %s session is active in this directory (close the other session or pass the native session ID directly with `aide --resume <native-session-id>`)", harnessDesc.Name, activeState.AideSessionID, harnessDesc.Name)
	}
	if ompConfigRoot != "" {
		env = mergeEnv(env, map[string]string{"PI_CONFIG_DIR": ompConfigRoot})
	}
	if resolvedCapSet != nil {
		seen := make(map[string]bool)
		for _, rc := range resolvedCapSet.Capabilities {
			prov := capProvenance[rc.Name]
			for _, v := range prov.Variants {
				key := rc.Name + "=" + v
				if seen[key] {
					continue
				}
				seen[key] = true
				diagSandbox.Variants = append(diagSandbox.Variants, key)
			}
		}
	}

	// 13. Render static startup status (!useSessionHost) or run inline Launch HUD (useSessionHost).
	yubikeyPrompted := secretCache != nil && secretCache.InteractivePrompted()
	prefs := rc.Preferences
	if resolve {
		prefs.ShowInfo = config.ShowInfoModePtr(config.ShowInfoAlways)
		prefs.InfoDetail = "detailed"
	}
	extraNotices := slices.Concat(res.Gate.Warnings, res.Notices, sel.ChoiceNotices)
	snap := l.buildLaunchSnapshot(launchSnapshotInput{
		Config:              cfg,
		RC:                  rc,
		AgentName:           agentName,
		AgentBinary:         agentBinary,
		CredPlan:            credPlan,
		Selection:           sel,
		ResolvedEnv:         resolvedEnv,
		IncludeResolvedEnv:  resolve && !useSessionHost,
		PathWarnings:        pathWarnings,
		WithheldNotes:       withheldNotes,
		ExtraNotices:        extraNotices,
		IncludeAllNotices:   useSessionHost,
		SandboxDisabled:     sbDisabled,
		SandboxCfg:          sandboxCfg,
		Policy:              policy,
		ProjectRoot:         projectRoot,
		RuntimeDirPath:      rtDir.Path(),
		HomeDir:             homeDir,
		CWD:                 cwd,
		ResolvedCapSet:      resolvedCapSet,
		CapOverrides:        capOverrides,
		CapProvenance:       capProvenance,
		ContextCapSet:       contextCapSet,
		WithoutCaps:         withoutCaps,
		ConfigWritableExtra: configWritableExtra,
		ConfigReadableExtra: configReadableExtra,
		ConfigDeniedExtra:   configDeniedExtra,
		Gate:                gate,
		EffectiveYolo:       effectiveYolo,
	})

	var hudTypeAhead []byte
	mode := prefs.ShowInfo.EffectiveMode()
	if !useSessionHost {
		if mode == config.ShowInfoAlways || (mode == config.ShowInfoWarnings && launchhud.ShouldShow(mode, snap, false)) {
			cols, _ := terminalDimensions(l.stderr())
			var renderErr error
			if prefs.InfoDetail == "detailed" || resolve {
				renderErr = statusview.RenderStatic(l.stderr(), snap, tui.DefaultTheme(), cols)
			} else {
				renderErr = statusview.RenderCompact(l.stderr(), snap, tui.DefaultTheme(), cols)
			}
			if renderErr != nil {
				fmt.Fprintf(l.stderr(), "warning: status render failed: %v\n", renderErr)
			}
			fmt.Fprintln(l.stderr())
		}
	} else {
		bufferedStdin := l.drainBufferedStdin()
		tuiKey, _ := resolveSessionKeys(prefs)
		positional := hasPositionalArgs(harnessDesc, hasHarnessDesc, origExtraArgs)
		skipHUD := l.skipLaunchHUD || ((l.ResumeSet || yubikeyPrompted) && !resolve)
		if !skipHUD &&
			(l.LaunchHUDRunner != nil || (isTerminalFile(os.Stdin) && isTerminalFile(os.Stdout))) &&
			launchhud.ShouldShow(mode, snap, positional) {
			outW := l.hudOutputWriter()
			cols, rows := terminalDimensions(outW)
			hudReq := launchhud.Request{
				Snapshot:        snap,
				Mode:            mode,
				TUIKey:          tuiKey,
				HotkeyLabel:     formatTUIKeyLabel(tuiKey, prefs.TUIKey),
				Cols:            cols,
				Rows:            rows,
				Timeout:         resolveLaunchHUDTimeout(),
				Input:           l.stdinReaderOrFile(),
				InitialBuffered: bufferedStdin,
				Output:          outW,
				OnCycleMode: func(next config.ShowInfoMode) error {
					return saveGlobalShowInfo(l.configDir(), next)
				},
			}
			runHUD := l.LaunchHUDRunner
			if runHUD == nil {
				runHUD = launchhud.Run
			}
			hudRes, hudErr := runHUD(context.Background(), hudReq)
			if hudErr != nil {
				cleanup()
				return hudErr
			}
			if hudRes.Outcome == launchhud.OutcomeOpenConfig {
				cols, rows = terminalDimensions(outW)
				dashCfg := l.buildPreLaunchDashboardConfig(cwd, projectRoot, homeDir, rc.Name, snap.Harness, cols, rows)
				if derr := l.runPreLaunchDashboard(context.Background(), dashCfg); derr != nil {
					cleanup()
					return derr
				}
				_ = applyRes.Close()
				applyRes = sandbox.ApplyResult{}
				secretCache.Close()
				cancelSignals()
				cleanup()
				prevSkip := l.skipLaunchHUD
				l.skipLaunchHUD = true
				defer func() { l.skipLaunchHUD = prevSkip }()
				return l.Launch(cwd, origAgentOverride, origExtraArgs, cleanEnv, resolve, origWithCaps, origWithoutCaps)
			}
			hudTypeAhead = hudRes.TypeAhead
		} else {
			hudTypeAhead = bufferedStdin
		}
	}

	// Inject AIDE_* session vars for statusline and subprocesses.
	env = injectAideSessionEnv(env, sbDisabled, sandboxCfg, effectiveYolo, resolvedCapSet, rc.Name, agentName, gate.Primary(), sel.Gateway.Segment())

	env = slices.DeleteFunc(env, func(e string) bool { return strings.HasPrefix(e, "AIDE_SESSION_ID=") })
	extraAideEnv := map[string]string{
		"AIDE_RUNTIME_DIR": rtDir.Path(),
	}
	if sessionActive && activeState != nil {
		activeState.CWD = cwd
		activeState.ProjectRoot = projectRoot
		activeState.Profile = rc.Name
		activeState.Agent = agentName
		activeState.Harness = harnessName
		activeState.WithCaps = slices.Clone(withCaps)
		activeState.WithoutCaps = slices.Clone(withoutCaps)
		activeState.Variants = cloneVariantsMap(l.VariantOverrides)
		if sel.Gateway.Source != SourceNoCandidates {
			activeState.Gateway = sel.Gateway.Value
		} else {
			activeState.Gateway = ""
		}
		activeState.UserArgs = slices.Clone(userArgsToSave)
		activeState.UpdatedAt = time.Now().UTC()
		if l.UnrestrictedNetwork {
			activeState.UnrestrictedNetwork = true
			activeState.NetworkMode = "unrestricted"
		}
		if l.Yolo || l.NoYolo {
			b := effectiveYolo
			activeState.AutoApprove = &b
		}
		if persistSession {
			if err := store.Save(*activeState); err != nil {
				if l.SessionStore == nil && activeState.Validate() == nil {
					fmt.Fprintf(l.stderr(), "aide: warning: saving session state: %v\n", err)
				} else {
					cleanup()
					return err
				}
			} else {
				_, _ = store.Prune(time.Now(), activeState.AideSessionID)
				extraAideEnv["AIDE_SESSION_ID"] = activeState.AideSessionID
			}
		}
	}
	env = mergeEnv(env, extraAideEnv)

	// 14. Exec the agent binary (or supervise via sessionhost for interactive TTY launches).
	args := append([]string{binary}, extraArgs...)
	if useSessionHost {
		cancelSignals()
		defer cleanup()
		dc := l.buildDiagContext(cfg, rc, credPlan, diagSandbox)
		tuiKey, reloadKey := resolveSessionKeys(prefs)
		prefixCfg := resolvePrefixConfig(cfg, prefs)
		var initialState session.State
		if activeState != nil {
			initialState = activeState.Clone()
		}
		keptCLIArgs := l.buildKeptCLIArgs(origAgentOverride, origWithCaps, origWithoutCaps, cleanEnv)
		ephemeralSecretArgs := harness.ExtractSecretArgs(origExtraArgs)
		initialSpec := &sessionhost.GenerationSpec{
			Binary:           binary,
			Args:             args,
			Env:              env,
			ApplyRes:         applyRes,
			State:            initialState,
			HarnessDesc:      harnessDesc,
			HasHarnessDesc:   hasHarnessDesc,
			TUIKey:           tuiKey,
			ReloadKey:        reloadKey,
			Prefix:           prefixCfg,
			KeptCLIArgs:      keptCLIArgs,
			DiagPre:          l.buildDiagPreInput(binary, args, env, dc),
			SecretValues:     secretValues,
			RuntimeDirDenied:      runtimeDirDenied,
			HandoffFile:           standaloneHandoffFile,
			InitialInput:          hudTypeAhead,
			TrackedLogFile:        trackedLogFile,
			TrackedLogFileManaged: trackedLogFileManaged,
			TrackedLogDisabled:    trackedLogDisabled,
			ConversationStore:     conversationStore,
		}
		// Transfer ApplyRes ownership to sessionhost so Launch's defer does not close it early.
		applyRes = sandbox.ApplyResult{}

		modalRunner := l.ModalRunner
		if modalRunner == nil {
			boundCtx := overlayContextGateway(rc.Context, harnessName, initialState.Gateway)
			modalRunner = l.newModalRunnerWithBoundCache(cwd, homeDir, projectRoot, rc.Name, boundCtx, harnessName, initialSpec.SecretValues, initialSpec.Env, true)
		}

		handoffMem := &handoffMemory{}
		if standalonePriorBlock != "" {
			handoffMem.set(standalonePriorBlock, standaloneSrcHarness)
		}
		stateDir := sessionctl.DefaultStateDir(homeDir)
		shCfg := sessionhost.Config{
			OuterToken:    outerToken,
			OuterStdin:    os.Stdin,
			OuterStdout:   os.Stdout,
			Stderr:        l.stderr(),
			Initial:       initialSpec,
			SessionStore:  store,
			RuntimeDir:    rtDir.Path(),
			HomeDir:       homeDir,
			StateDir:      stateDir,
			Panes:         panes,
			Diagnose:      l.Diagnose,
			DiagnoseTrace: l.DiagnoseTrace,
			ModalRunner:   modalRunner,
			PrepareGeneration: l.makePrepareGenerationWithCache(
				cwd, homeDir, projectRoot, rtDir.Path(), sbDir.Path(),
				cleanEnv, origProfile, origAgentOverride, harnessName, keptCLIArgs, ephemeralSecretArgs,
				handoffMem, secretCache,
			),
			PrepareSwitch: l.makePrepareSwitchWithCache(
				cwd, homeDir, projectRoot, rtDir.Path(), sbDir.Path(),
				cleanEnv, origProfile, origAgentOverride, harnessName, keptCLIArgs, ephemeralSecretArgs,
				handoffMem, secretCache,
			),
			BuildInspect:      l.makeBuildInspect(cwd, homeDir, projectRoot, rtDir.Path()),
			ValidateChangeSet: l.makeValidateChangeSet(cwd, homeDir, projectRoot, rtDir.Path()),
			PersistScope:      l.makePersistScope(cwd),
		}
		if stateDir != "" {
			cfgDir := l.configDir()
			activeProf := rc.Name
			shCfg.BackgroundTask = func(bgCtx context.Context) {
				usage.RunBackgroundRefreshLoop(bgCtx, usage.BackgroundLoopOptions{
					StateDir:      stateDir,
					ConfigDir:     cfgDir,
					HomeDir:       homeDir,
					ActiveProfile: activeProf,
				})
			}
		}
		if mr, ok := modalRunner.(*launcherModalRunner); ok {
			shCfg.ModalRunnerWithAction = mr.RunWithAction
			basePrepGen := shCfg.PrepareGeneration
			shCfg.PrepareGeneration = func(pctx context.Context, candidate session.State, cs *session.ChangeSet, gen int) (*sessionhost.GenerationSpec, error) {
				spec, perr := basePrepGen(pctx, candidate, cs, gen)
				if perr == nil && spec != nil && !sessionhost.IsDryRun(pctx) {
					mr.refreshFromGenerationSpec(spec)
				}
				return spec, perr
			}
			basePrepSwitch := shCfg.PrepareSwitch
			shCfg.PrepareSwitch = func(pctx context.Context, req sessionhost.SwitchRequest) (*sessionhost.GenerationSpec, string, error) {
				spec, notice, serr := basePrepSwitch(pctx, req)
				if serr == nil && spec != nil {
					mr.refreshFromGenerationSpec(spec)
				}
				return spec, notice, serr
			}
		}
		runner := l.SessionHostRunner
		if runner == nil {
			runner = sessionhost.Run
		}
		return runner(shCfg)
	}
	if l.Diagnose {
		dc := l.buildDiagContext(cfg, rc, credPlan, diagSandbox)
		return l.runDiagnose(binary, args, env, sandboxExtraFiles, dc)
	}
	execErr := l.Execer.Exec(binary, args, env)
	runtime.KeepAlive(applyRes)
	return execErr
}

// applyRelaunchHandoff clears any prior standalone HandoffSource and configures
// resume/fresh/handoff fields for a cross-directory relaunch iteration.
func (l *Launcher) applyRelaunchHandoff(src *HandoffSource, fresh bool, harnessSessionID string) {
	l.HandoffSource = nil
	if fresh {
		l.Resume = ""
		l.ResumeSet = false
		return
	}
	if src != nil {
		cp := *src
		l.HandoffSource = &cp
		l.Resume = ""
		l.ResumeSet = false
		return
	}
	l.Resume = harnessSessionID
	l.ResumeSet = true
}

func (l *Launcher) buildStandaloneHandoff(
	profileCtx config.Context,
	targetHarness string,
	targetDesc harness.Descriptor,
	hasTargetDesc bool,
	projectRoot, rtDirPath, homeDir string,
	policy *sandbox.Policy,
	runtimeDirDenied bool,
	secretValues []string,
	extraArgs []string,
) (handoffFile, priorBlock, srcHarness string, outArgs []string, err error) {
	src := l.HandoffSource
	if src == nil {
		return "", "", "", extraArgs, nil
	}
	srcHarness = strings.TrimSpace(src.Harness)
	if src.SessionID != "" && !harness.IsValidSessionToken(src.SessionID) {
		return "", "", "", extraArgs, fmt.Errorf("invalid handoff session ID %q", src.SessionID)
	}
	if runtimeDirDenied {
		return "", "", "", extraArgs, fmt.Errorf("sandbox denies access to runtime dir %s", rtDirPath)
	}
	srcRoot := cmp.Or(src.Workspace, projectRoot)
	srcStore := ProfileStoreForHarness(nil, l.configDir(), "", profileCtx, srcHarness, srcRoot, homeDir, nil, nil)
	hres, herr := handoff.Build(context.Background(), handoff.Request{
		SourceHarness:   srcHarness,
		TargetHarness:   targetHarness,
		SourceSessionID: src.SessionID,
		RuntimeDir:      rtDirPath,
		ProjectRoot:     srcRoot,
		SourceStore:     srcStore,
		SecretValues:    secretValues,
	})
	if herr != nil {
		return "", "", "", extraArgs, herr
	}
	if hres.Empty {
		return "", "", "", extraArgs, nil
	}
	if policy != nil && isPathDenied(hres.HandoffFile, policy.ExtraDenied) {
		_ = os.Remove(hres.HandoffFile)
		return "", "", "", extraArgs, fmt.Errorf("sandbox denies access to handoff file %s", hres.HandoffFile)
	}
	handoffFile = hres.HandoffFile
	priorBlock = hres.PriorBlock
	outArgs = extraArgs
	if hasTargetDesc && targetDesc.HandoffArgs != nil {
		outArgs = append(outArgs, targetDesc.HandoffArgs(handoffFile, srcHarness)...)
	} else {
		fmt.Fprintf(l.stderr(), "aide: conversation handoff written to %s\n", handoffFile)
	}
	if hres.Truncated && hres.TurnCount > 0 {
		fmt.Fprintf(l.stderr(), "aide: note: handoff trimmed to fit context budget (%d turns included)\n", hres.TurnCount)
	}
	return handoffFile, priorBlock, srcHarness, outArgs, nil
}

func resolvePrefixConfig(cfg *config.Config, prefs config.Preferences) sessionhost.PrefixConfig {
	tuiKey, reloadKey := resolveSessionKeys(prefs)
	// Fall back to legacy pasteFilter path when tui_key is Esc (0x1b) or a 2-byte reload_key is configured without explicit prefix/bindings.
	if tuiKey == 0x1b {
		return sessionhost.PrefixConfig{}
	}
	prefixKey, enabled, err := config.ParsePrefixKey(prefs.Prefix)
	if err != nil {
		return sessionhost.PrefixConfig{}
	}
	explicitPrefix := (cfg != nil && cfg.Preferences != nil && strings.TrimSpace(cfg.Preferences.Prefix) != "") ||
		(cfg != nil && cfg.ProjectOverride != nil && cfg.ProjectOverride.Preferences != nil && strings.TrimSpace(cfg.ProjectOverride.Preferences.Prefix) != "")
	if os.Getenv("TMUX") != "" && !explicitPrefix && prefixKey == 0x02 {
		// Never hijack tmux's implicit Ctrl+B prefix unless the user explicitly configured preferences.prefix.
		enabled = false
	}
	if enabled && tuiKey == prefixKey {
		enabled = false
	}
	var bindings []sessionhost.ActionBindingSpec
	if prefs.Bindings != nil {
		defaults := config.DefaultKeyBindings()
		entries := []struct {
			raw    string
			def    string
			action sessionhost.HotkeyAction
		}{
			{prefs.Bindings.Menu, defaults.Menu, sessionhost.HotkeyModal},
			{prefs.Bindings.Capabilities, defaults.Capabilities, sessionhost.HotkeyCapabilities},
			{prefs.Bindings.Sandbox, defaults.Sandbox, sessionhost.HotkeySandbox},
			{prefs.Bindings.Gateway, defaults.Gateway, sessionhost.HotkeyGateway},
			{prefs.Bindings.Harness, defaults.Harness, sessionhost.HotkeyHarness},
			{prefs.Bindings.Diagnostics, defaults.Diagnostics, sessionhost.HotkeyDiagnostics},
			{prefs.Bindings.Info, defaults.Info, sessionhost.HotkeyStatus},
			{prefs.Bindings.Reload, defaults.Reload, sessionhost.HotkeyReload},
			{prefs.Bindings.Config, defaults.Config, sessionhost.HotkeyConfig},
			{prefs.Bindings.Ask, defaults.Ask, sessionhost.HotkeyAsk},
		}
		type parsedEntry struct {
			binding   config.ActionBinding
			action    sessionhost.HotkeyAction
			isDefault bool
		}
		var parsed []parsedEntry
		for _, e := range entries {
			if e.raw == "" {
				continue
			}
			b, berr := config.ParseActionBinding(e.raw, "preferences.bindings")
			if berr != nil {
				continue
			}
			db, derr := config.ParseActionBinding(e.def, "preferences.bindings")
			parsed = append(parsed, parsedEntry{
				binding:   b,
				action:    e.action,
				isDefault: derr == nil && b == db,
			})
		}
		// Give customized bindings priority over defaults in both directions
		// so e.g. both sandbox:"a" (over default ask:"a") and ask:"c" (over
		// default capabilities:"c") win their configured key.
		seen := make(map[config.ActionBinding]bool, len(parsed))
		for _, wantDefault := range []bool{false, true} {
			for _, p := range parsed {
				if p.isDefault != wantDefault || seen[p.binding] {
					continue
				}
				seen[p.binding] = true
				bindings = append(bindings, sessionhost.ActionBindingSpec{
					Action:        p.action,
					Key:           p.binding.Key,
					IsDirectChord: p.binding.IsDirectChord,
				})
			}
		}
	}
	if tuiKey != 0 && (!enabled || tuiKey != prefixKey) {
		bindings = append(bindings, sessionhost.ActionBindingSpec{
			Action:        sessionhost.HotkeyModal,
			Key:           tuiKey,
			IsDirectChord: true,
		})
	}
	if len(reloadKey) == 1 && reloadKey[0] != tuiKey && (!enabled || reloadKey[0] != prefixKey) {
		bindings = append(bindings, sessionhost.ActionBindingSpec{
			Action:        sessionhost.HotkeyReload,
			Key:           reloadKey[0],
			IsDirectChord: true,
		})
	}
	return sessionhost.PrefixConfig{
		Enabled:   enabled,
		PrefixKey: prefixKey,
		Bindings:  bindings,
	}
}

// buildDiagContext bundles inputs needed by --diagnose into a single
// struct. Reuses state already gathered by Launch (sandbox info, secret
// reference, resolved config path) rather than re-deriving anything.
//
// Best-effort: AgeKeySource is discovered fresh here because the
// secrets path in Launch only runs when a context references a secret.
// If discovery fails we leave the field empty rather than failing the
// whole launch — diagnose is supposed to be observational.
func (l *Launcher) buildDiagContext(cfg *config.Config, rc *aidectx.ResolvedContext, plan CredentialPlan, sb diag.SandboxInfo) diagContext {
	dc := diagContext{
		Version:   l.Version,
		Commit:    l.Commit,
		BuildDate: l.BuildDate,
		Sandbox:   sb,
	}
	var applied []string
	if cfg != nil {
		for _, layer := range cfg.ProjectLayers {
			if !layer.Rejected {
				applied = append(applied, layer.Path)
			}
		}
	}
	switch {
	case len(applied) > 0:
		dc.ResolvedConfig = strings.Join(applied, " + ")
	case cfg != nil && len(cfg.ProjectLayers) == 0 && cfg.ProjectConfigPath != "":
		dc.ResolvedConfig = cfg.ProjectConfigPath
	default:
		dc.ResolvedConfig = l.configDir() + " (no project config)"
	}
	if rc != nil && rc.Context.Secret != "" {
		dc.SecretSourcePaths = []string{config.ResolveSecretPath(rc.Context.Secret)}
	}
	for _, p := range plan.storePaths() {
		if !slices.Contains(dc.SecretSourcePaths, p) {
			dc.SecretSourcePaths = append(dc.SecretSourcePaths, p)
		}
	}
	if id, err := secrets.DiscoverAgeKey(); err == nil && id != nil {
		dc.AgeKeySource = ageKeySourceLabel(id)
	}
	return dc
}

// ageKeySourceLabel returns a short human-readable label for an age
// identity source. Mirrors the labels used by `aide secrets status` so
// the diagnose report stays consistent with the rest of the CLI.
func ageKeySourceLabel(id *secrets.AgeIdentity) string {
	switch id.Source {
	case secrets.SourceYubiKey:
		return "yubikey"
	case secrets.SourceEnvKey:
		return "env:SOPS_AGE_KEY"
	case secrets.SourceEnvKeyFile:
		return "env:SOPS_AGE_KEY_FILE=" + id.KeyData
	case secrets.SourceDefaultFile:
		return "file:" + id.KeyData
	default:
		return ""
	}
}

// ResolveAgentBinary selects the configured binary before PATH resolution.
func ResolveAgentBinary(cfg *config.Config, agentName string) (string, error) {
	if agentName == "" {
		return "", fmt.Errorf("no agent specified in profile")
	}

	// Look up in agents map
	if agent, ok := cfg.Agents[agentName]; ok {
		return agent.Binary, nil
	}

	if d, ok := harness.Lookup(agentName); ok {
		return d.Binary, nil
	}

	// If there are agents defined but this one isn't found, that's an error
	if len(cfg.Agents) > 0 {
		return "", fmt.Errorf("agent %q not found in agents map", agentName)
	}

	// No agents map at all (minimal config without normalization) - use agent name as binary
	return agentName, nil
}

// ApplyYoloArgs returns extraArgs with the yolo flag applied for the
// given agent. Returns an error if the agent does not support yolo mode.
// For OpenCode, subcommands are respected: '--auto' is placed after 'run',
// omitted on subcommands that reject it, or placed at the front for
// interactive/root invocations.
func ApplyYoloArgs(agentName string, extraArgs []string) ([]string, error) {
	if d, ok := launchableHarness(agentName); ok {
		if _, ok := d.YoloArgs(); ok {
			return d.ApplyYolo(extraArgs), nil
		}
	}
	var supported []string
	for _, d := range harness.All() {
		if _, ok := d.YoloArgs(); ok && d.Launchable() {
			supported = append(supported, d.Name)
		}
	}
	return nil, fmt.Errorf(
		"--auto-approve not supported for agent %q. Supported agents: %s",
		agentName, strings.Join(supported, ", "),
	)
}

// wrapTemplateError converts raw Go template errors into actionable messages.
func wrapTemplateError(err error, contextName string, secret string) error {
	msg := err.Error()

	if strings.Contains(msg, "map has no entry for key") {
		if secret == "" {
			return fmt.Errorf(
				"profile %q references secrets in env vars but has no secret configured.\n\n"+
					"Fix with: aide profile set-secret <name> --profile %s",
				contextName, contextName,
			)
		}
		return fmt.Errorf(
			"profile %q: secret key not found in %s.\n\n"+
				"Available keys: aide secrets keys %s\n"+
				"Re-wire:        aide env set <KEY> --secret-key <KEY_NAME> --global",
			contextName, secret, secret,
		)
	}

	if strings.Contains(msg, "nil pointer") || strings.Contains(msg, "can't evaluate field") {
		return fmt.Errorf(
			"profile %q references secrets but has no secret configured.\n\n"+
				"Fix with: aide profile set-secret <name> --profile %s",
			contextName, contextName,
		)
	}

	return fmt.Errorf("profile %q: %w", contextName, err)
}

// launchScrubRegistry is the credential registry for a configured
// launch. permitted (capability env_allow) re-admits ambient cloud
// variables only. Harness config-dir redirects are always scrubbed so
// custom profiles use their isolated directory and "default" uses the
// native harness directory without ambient shell interference.
func launchScrubRegistry(_ config.Context, permitted []string) envscrub.Registry {
	return envscrub.Credentials().Pin(envscrub.ConfigDirRedirects()...).With(envscrub.MultiplexerNames()...).Permit(permitted...)
}

// warnLegacyCredentialEnv flags context env: entries whose names are
// scrubbed credentials (cloud and scrub_env: names; provider secrets
// were already translated or refused, and provider selectors are
// ordinary config). They still reach the agent; only names are
// printed, never values.
func warnLegacyCredentialEnv(w io.Writer, label string, env map[string]string, custom []string) {
	names := slices.DeleteFunc(envscrub.Credentials().With(custom...).MatchingNames(env), envscrub.IsProviderSelectorName)
	if len(names) == 0 {
		return
	}
	fmt.Fprintf(w, "warning: %s passes credential variables through env: (%s); "+
		"credentials in env: are deprecated and will move to credentials: bindings\n",
		label, strings.Join(names, ", "))
}

// profileLabel names a resolved profile for messages: `profile "x"`.
func profileLabel(name string) string {
	return fmt.Sprintf("profile %q", name)
}

// mergeEnv adds resolved env vars on top of base env, replacing any
// existing entries with the same key.
func mergeEnv(base []string, resolved map[string]string) []string {
	// Build a map of resolved keys for quick lookup
	resolvedKeys := make(map[string]bool, len(resolved))
	for k := range resolved {
		resolvedKeys[k] = true
	}

	// Filter out base entries that will be overridden
	var result []string
	for _, e := range base {
		k, _, _ := strings.Cut(e, "=")
		if !resolvedKeys[k] {
			result = append(result, e)
		}
	}

	// Append resolved entries
	for k, v := range resolved {
		result = append(result, k+"="+v)
	}

	return result
}

// applyAgentEnv merges env-var overrides declared by the policy's
// AgentModule (via the optional seatbelt.EnvProvider interface). Modules
// use this to inject sandbox-friendly values (e.g. CLAUDE_CONFIG_DIR
// pointing at an aide-managed dir) while respecting user-set values —
// each implementation checks ctx.EnvLookup first and returns nil for
// keys the user already set.
func applyAgentEnv(env []string, policy *sandbox.Policy) []string {
	if policy == nil || policy.AgentModule == nil {
		return env
	}
	provider, ok := policy.AgentModule.(seatbelt.EnvProvider)
	if !ok {
		return env
	}
	overrides := provider.AgentEnv(policy.ToSeatbeltContext())
	if len(overrides) == 0 {
		return env
	}
	for k := range overrides {
		if !slices.Contains(policy.ExplicitEnv, k) {
			policy.ExplicitEnv = append(policy.ExplicitEnv, k)
		}
	}
	return mergeEnv(env, overrides)
}

// resolveEffectiveYolo computes the effective yolo state considering CLI flags
// and config layers. --no-auto-approve always wins. --auto-approve flag sets a floor.
// Config layers are resolved via config.ResolveYolo (preferences < context < project).
func (l *Launcher) resolveEffectiveYolo(preferences, context, project *bool) bool {
	if l.NoYolo {
		return false
	}
	if l.Yolo {
		return true
	}
	return config.ResolveYolo(preferences, context, project)
}

// stringSetDiff returns elements in a that are not in b.
func stringSetDiff(a, b []string) []string {
	if len(a) == 0 {
		return nil
	}
	bSet := make(map[string]bool, len(b))
	for _, s := range b {
		bSet[s] = true
	}
	var diff []string
	for _, s := range a {
		if !bSet[s] {
			diff = append(diff, s)
		}
	}
	return diff
}

// trustStore returns the effective trust store.
func (l *Launcher) trustStore() *trust.Store {
	if l.TrustStore != nil {
		return l.TrustStore
	}
	return trust.DefaultStore()
}

// ensureDefaultProfileOnDisk materializes config.yaml and profiles/default.yaml
// when "default" is missing on disk (SynthesizedDefault or absent).
func (l *Launcher) ensureDefaultProfileOnDisk(cfg *config.Config, agentOverride string) error {
	if _, hasDefault := cfg.Contexts[config.DefaultProfileName]; hasDefault && !cfg.SynthesizedDefault {
		return nil
	}

	lookPath := l.lookPath()
	scan := ScanAgents(lookPath)
	foundNames := slices.Sorted(maps.Keys(scan.Found))
	if len(foundNames) > 0 && cfg.Agents == nil {
		cfg.Agents = make(map[string]config.AgentDef, len(foundNames))
	}
	for _, name := range foundNames {
		if _, exists := cfg.Agents[name]; !exists {
			cfg.Agents[name] = config.AgentDef{Binary: name}
		}
	}

	var defaultAgent string
	switch len(foundNames) {
	case 0:
		if agentOverride != "" {
			if err := ValidateAgentOverride(cfg, agentOverride, lookPath); err != nil {
				return err
			}
			defaultAgent = agentOverride
			if cfg.Agents == nil {
				cfg.Agents = make(map[string]config.AgentDef)
			}
			if _, exists := cfg.Agents[defaultAgent]; !exists {
				cfg.Agents[defaultAgent] = config.AgentDef{Binary: defaultAgent}
			}
		} else if existing, ok := cfg.Contexts[config.DefaultProfileName]; ok && existing.Agent != "" {
			defaultAgent = existing.Agent
		} else if len(cfg.Agents) > 0 {
			defaultAgent = config.DefaultAgentCandidate(slices.Collect(maps.Keys(cfg.Agents)))
		} else {
			return fmt.Errorf(
				"no known agents found on PATH (supported: %s)",
				strings.Join(KnownAgents, ", "),
			)
		}
	case 1:
		defaultAgent = foundNames[0]
	default:
		candidate := config.DefaultAgentCandidate(foundNames)
		isTTY := isStdinTTY
		if l.StdinIsTTY != nil {
			isTTY = l.StdinIsTTY
		}
		if l.Interactive && isTTY() && agentOverride == "" {
			fmt.Fprintf(l.stderr(), "Detected agents on PATH: %s\n", strings.Join(foundNames, ", "))
			fmt.Fprintf(l.stderr(), "Default agent for profile %q [%s]: ", config.DefaultProfileName, candidate)
			raw, _ := l.stdinReader().ReadString('\n')
			picked := strings.TrimSpace(raw)
			if picked == "" {
				picked = candidate
			} else if err := ValidateAgentOverride(cfg, picked, lookPath); err != nil {
				return err
			}
			defaultAgent = picked
		} else {
			defaultAgent = candidate
		}
	}

	if cfg.Contexts == nil {
		cfg.Contexts = make(map[string]config.Context)
	}
	defCtx := cfg.Contexts[config.DefaultProfileName]
	defCtx.Agent = defaultAgent
	cfg.Contexts[config.DefaultProfileName] = defCtx
	if cfg.DefaultContext == "" {
		cfg.DefaultContext = config.DefaultProfileName
	}
	cfg.SynthesizedDefault = false
	cfg.SynthesizedDefaultContext = false

	cfgPath := filepath.Join(l.configDir(), "config.yaml")
	if err := config.WriteConfigTo(cfg, cfgPath); err != nil {
		return fmt.Errorf("writing default profile: %w", err)
	}
	return nil
}

// isStdinTTY reports whether os.Stdin is connected to a terminal.
func isStdinTTY() bool {
	return term.IsTerminal(int(os.Stdin.Fd())) // #nosec G115 -- stdin fd is always 0/1/2, never overflows int
}

// yamlVariantPins extracts capability_variants from a ProjectOverride
// into the shape VariantSelectionOptions expects. Returns nil when the
// override is nil or has no pins.
func yamlVariantPins(po *config.ProjectOverride) map[string][]string {
	if po == nil || len(po.CapabilityVariants) == 0 {
		return nil
	}
	out := make(map[string][]string, len(po.CapabilityVariants))
	for k, v := range po.CapabilityVariants {
		out[k] = append([]string(nil), v...)
	}
	return out
}

func (l *Launcher) resolveSessionStore(homeDir string) *session.Store {
	if l.SessionStore != nil {
		return l.SessionStore
	}
	if (l.Interactive && !l.NoSessionHost) || l.ResumeSet {
		dir := session.DefaultSessionsDir(homeDir)
		if dir == "" {
			return nil
		}
		return session.NewStore(dir)
	}
	return nil
}

func hasNonSessionFlag(extraArgs []string) bool {
	for _, arg := range extraArgs {
		if arg == "--" {
			break
		}
		switch arg {
		case "-p", "--print", "--help", "-h", "--version", "-v":
			return true
		}
	}
	return false
}

func isCandidateNonSessionLaunch(cfg *config.Config, profile, agentOverride string, resumed *session.State, extraArgs []string) bool {
	if hasNonSessionFlag(extraArgs) {
		return true
	}
	if len(extraArgs) == 0 {
		return false
	}
	candAgent := agentOverride
	if candAgent == "" && resumed != nil && resumed.Harness != "" {
		candAgent = resumed.Harness
	}
	if candAgent == "" && cfg != nil {
		candProfile := profile
		if candProfile == "" && resumed != nil {
			candProfile = resumed.Profile
		}
		if candProfile == "" {
			candProfile = cfg.DefaultContext
		}
		if ctx, ok := cfg.Contexts[candProfile]; ok {
			candAgent = ctx.Agent
		}
	}
	if candAgent == "" {
		return false
	}
	harnessName := candAgent
	if cfg != nil {
		harnessName = cfg.HarnessOf(candAgent)
	}
	desc, ok := launchableHarness(harnessName)
	return isNonSessionLaunch(desc, ok, extraArgs)
}

func isNonSessionLaunch(d harness.Descriptor, hasDesc bool, extraArgs []string) bool {
	if hasDesc && d.IsManagementInvocation(extraArgs) {
		return true
	}
	return hasNonSessionFlag(extraArgs)
}

func hasConflictingSessionFlag(args []string, preserveShortC bool) bool {
	for _, arg := range args {
		if arg == "--" {
			break
		}
		name, _, _ := strings.Cut(arg, "=")
		switch name {
		case "--session-id", "--resume", "--session", "--continue", "--conversation", "--restore-chat-history":
			return true
		case "-c":
			if !preserveShortC {
				return true
			}
		case "-r":
			if !preserveShortC {
				return true
			}
		}
	}
	return false
}

func mergeResumeCaps(resumedWith, resumedWithout, cliWith, cliWithout []string) ([]string, []string) {
	cliWithSet := make(map[string]bool, len(cliWith))
	for _, c := range cliWith {
		cliWithSet[c] = true
	}
	cliWithoutSet := make(map[string]bool, len(cliWithout))
	for _, c := range cliWithout {
		cliWithoutSet[c] = true
	}

	var mergedWith []string
	for _, c := range resumedWith {
		if !cliWithoutSet[c] {
			mergedWith = append(mergedWith, c)
		}
	}
	mergedWith = fsutil.Dedup(append(mergedWith, cliWith...))

	var mergedWithout []string
	for _, c := range resumedWithout {
		if !cliWithSet[c] {
			mergedWithout = append(mergedWithout, c)
		}
	}
	mergedWithout = fsutil.Dedup(append(mergedWithout, cliWithout...))
	return mergedWith, mergedWithout
}

func mergeResumeVariants(resumed, cli map[string][]string) map[string][]string {
	if len(resumed) == 0 {
		return cli
	}
	out := make(map[string][]string, len(resumed)+len(cli))
	for k, v := range resumed {
		out[k] = slices.Clone(v)
	}
	for k, v := range cli {
		out[k] = slices.Clone(v)
	}
	return out
}

func cloneVariantsMap(in map[string][]string) map[string][]string {
	if len(in) == 0 {
		return nil
	}
	out := make(map[string][]string, len(in))
	for k, v := range in {
		out[k] = slices.Clone(v)
	}
	return out
}

func applySessionResumeArgs(desc harness.Descriptor, hasDesc bool, rr session.ResumeResolution, switchedHarness bool, activeState *session.State, extraArgs []string) (launchArgs []string, userArgsToSave []string, err error) {
	if !hasDesc {
		if rr.Mode == session.ResumeModeSession {
			userArgsToSave = harness.StripSecretArgs(slices.Concat(activeState.UserArgs, extraArgs))
			return slices.Concat(activeState.UserArgs, extraArgs), userArgsToSave, nil
		}
		userArgsToSave = harness.StripSecretArgs(extraArgs)
		return extraArgs, userArgsToSave, nil
	}

	ephemeralSecrets := harness.ExtractSecretArgs(extraArgs)

	switch rr.Mode {
	case session.ResumeModeSession:
		keptSaved := desc.Resume.StripConflictingArgs(activeState.UserArgs)
		keptCLI := desc.Resume.StripConflictingArgs(extraArgs)
		userArgsToSave = slices.Concat(keptSaved, keptCLI)
		if switchedHarness {
			seedID := uuid.NewString()
			if seedArgs := desc.Resume.LaunchSeedArgs(seedID); len(seedArgs) > 0 {
				activeState.HarnessSessionID = seedID
				return slices.Concat(seedArgs, userArgsToSave, ephemeralSecrets), userArgsToSave, nil
			}
			return slices.Concat(userArgsToSave, ephemeralSecrets), userArgsToSave, nil
		}
		resumeArgs := desc.Resume.ResumeIDArgs(activeState.HarnessSessionID)
		if len(resumeArgs) == 0 {
			if desc.Resume.HasDirDiscovery() {
				return nil, nil, fmt.Errorf("cannot resume saved %s session %s: no native conversation ID was captured (pass the native session ID directly with `aide --resume <native-session-id>`)", desc.Name, activeState.AideSessionID)
			}
			resumeArgs = desc.Resume.ContinueArgs()
		}
		launchArgs = slices.Concat(userArgsToSave, ephemeralSecrets, resumeArgs)
		return launchArgs, userArgsToSave, nil

	case session.ResumeModeHarnessID:
		userArgsToSave = desc.Resume.StripConflictingArgs(extraArgs)
		activeState.HarnessSessionID = rr.HarnessSessionID
		resumeArgs := desc.Resume.ResumeIDArgs(rr.HarnessSessionID)
		if len(resumeArgs) == 0 {
			resumeArgs = desc.Resume.ContinueArgs()
		}
		launchArgs = slices.Concat(userArgsToSave, ephemeralSecrets, resumeArgs)
		return launchArgs, userArgsToSave, nil

	case session.ResumeModeContinue:
		userArgsToSave = desc.Resume.StripConflictingArgs(extraArgs)
		launchArgs = slices.Concat(userArgsToSave, ephemeralSecrets, desc.Resume.ContinueArgs())
		return launchArgs, userArgsToSave, nil

	default:
		userArgsToSave = desc.Resume.StripConflictingArgs(extraArgs)
		if !hasConflictingSessionFlag(extraArgs, desc.Resume.PreserveShortC) {
			seedID := uuid.NewString()
			if seedArgs := desc.Resume.LaunchSeedArgs(seedID); len(seedArgs) > 0 {
				launchArgs = slices.Concat(seedArgs, extraArgs)
				activeState.HarnessSessionID = seedID
				return launchArgs, userArgsToSave, nil
			}
		}
		return extraArgs, userArgsToSave, nil
	}
}

func applySessionSandboxOverrides(cfg *config.SandboxPolicy, st *session.State, unrestrictedFlag bool, neverAllow []string, vars session.PathVars) *config.SandboxPolicy {
	return applySessionSandboxOverridesWithEnv(cfg, st, unrestrictedFlag, neverAllow, nil, vars)
}

func applySessionSandboxOverridesWithEnv(cfg *config.SandboxPolicy, st *session.State, unrestrictedFlag bool, neverAllow, neverAllowEnv []string, vars session.PathVars) *config.SandboxPolicy {
	extraReadable := session.FilterNeverAllowPathsWithVars(st.ExtraReadable, neverAllow, vars)
	extraWritable := session.FilterNeverAllowPathsWithVars(st.ExtraWritable, neverAllow, vars)
	var extraEnvAllow []string
	for _, pat := range st.ExtraEnvAllow {
		blocked := false
		for _, deny := range neverAllowEnv {
			if envscrub.PatternsOverlap(pat, deny) {
				blocked = true
				break
			}
		}
		if !blocked {
			extraEnvAllow = append(extraEnvAllow, pat)
		}
	}
	hasOverrides := len(extraReadable) > 0 || len(extraWritable) > 0 ||
		len(st.ExtraDenied) > 0 || len(st.Unguard) > 0 || len(extraEnvAllow) > 0 ||
		st.NetworkMode != "" || st.UnrestrictedNetwork || len(st.AllowPorts) > 0
	if !hasOverrides {
		return cfg
	}
	if cfg == nil {
		cfg = &config.SandboxPolicy{}
	}
	cfg.ReadableExtra = fsutil.Dedup(append(cfg.ReadableExtra, extraReadable...))
	cfg.WritableExtra = fsutil.Dedup(append(cfg.WritableExtra, extraWritable...))
	cfg.DeniedExtra = fsutil.Dedup(append(cfg.DeniedExtra, st.ExtraDenied...))
	cfg.Unguard = fsutil.Dedup(append(cfg.Unguard, st.Unguard...))
	cfg.EnvAllow = fsutil.Dedup(append(cfg.EnvAllow, extraEnvAllow...))

	if st.NetworkMode != "" || st.UnrestrictedNetwork || len(st.AllowPorts) > 0 {
		if cfg.Network == nil {
			cfg.Network = &config.NetworkPolicy{}
		}
		if !unrestrictedFlag {
			if st.UnrestrictedNetwork {
				cfg.Network.Mode = "unrestricted"
			} else if st.NetworkMode != "" {
				cfg.Network.Mode = st.NetworkMode
			}
			if len(st.AllowPorts) > 0 {
				cfg.Network.AllowPorts = append(cfg.Network.AllowPorts, st.AllowPorts...)
			}
		}
	}
	return cfg
}
