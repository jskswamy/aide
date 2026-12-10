package main

import (
	"cmp"
	"fmt"
	"io"
	"os"
	"regexp"
	"slices"
	"strings"

	"charm.land/lipgloss/v2"
	"github.com/jskswamy/aide/internal/config"
	"github.com/jskswamy/aide/internal/harness"
	"github.com/jskswamy/aide/internal/launcher"
	"github.com/jskswamy/aide/internal/output"
	"github.com/jskswamy/aide/internal/provision"
	claudeprov "github.com/jskswamy/aide/internal/provision/agents/claude"
	"github.com/jskswamy/aide/internal/statedir"
	"github.com/jskswamy/aide/internal/tui"
	"github.com/spf13/cobra"
)

func statuslineCmd() *cobra.Command {
	var agent string
	var modules []string
	var install, remove bool
	var contextName string
	cmd := &cobra.Command{
		Use:          "statusline [agent]",
		Short:        "Render or install the aide statusline for a coding agent",
		Args:         cobra.MaximumNArgs(1),
		SilenceUsage: true,
		RunE: func(cmd *cobra.Command, args []string) error {
			effectiveAgent := agent
			if len(args) > 0 {
				effectiveAgent = args[0]
			}
			if install || remove {
				if effectiveAgent == "" {
					return fmt.Errorf(`--agent is required with --install/--remove (or use "aide statusline <agent> --install")`)
				}
				return runStatuslineInstallRemove(cmd, effectiveAgent, install, remove, contextName)
			}
			return runStatuslineRender(cmd, effectiveAgent, modules, contextName)
		},
	}
	cmd.Flags().StringVar(&agent, "agent", "", "Coding agent (default: auto-detected)")
	cmd.Flags().StringSliceVar(&modules, "module", nil, "Render only these modules (repeatable)")
	cmd.Flags().BoolVar(&install, "install", false, "Install aide statusline")
	cmd.Flags().BoolVar(&remove, "remove", false, "Remove aide statusline")
	cmd.Flags().StringVar(&contextName, "context", "", "Profile name (default: matched by CWD)")
	addProfileFlag(cmd, &contextName)
	cmd.AddCommand(statuslineAgentCmd("claude"))
	return cmd
}

func statuslineAgentCmd(agent string) *cobra.Command {
	var install, remove bool
	var contextName string
	var modules []string
	cmd := &cobra.Command{
		Use:          agent,
		Short:        fmt.Sprintf("Render or install aide statusline for %s", agent),
		SilenceUsage: true,
		RunE: func(cmd *cobra.Command, _ []string) error {
			if install || remove {
				return runStatuslineInstallRemove(cmd, agent, install, remove, contextName)
			}
			return runStatuslineRender(cmd, agent, modules, contextName)
		},
	}
	cmd.Flags().BoolVar(&install, "install", false, fmt.Sprintf("Install aide statusline for %s", agent))
	cmd.Flags().BoolVar(&remove, "remove", false, "Remove aide statusline")
	cmd.Flags().StringVar(&contextName, "context", "", "Profile name (default: matched by CWD)")
	addProfileFlag(cmd, &contextName)
	cmd.Flags().StringSliceVar(&modules, "module", nil, "Render only these modules (repeatable)")
	return cmd
}

// runStatuslineInstallRemove resolves the target agent's context and
// dispatches to installStatusline/removeStatusline. Shared by the bare
// `aide statusline --agent X --install` form and the explicit
// `aide statusline X --install` subcommand form.
func runStatuslineInstallRemove(cmd *cobra.Command, agent string, install, _ bool, contextName string) error {
	homeDir, err := os.UserHomeDir()
	if err != nil {
		return fmt.Errorf("home dir: %w", err)
	}
	cfg, name, cfgCtx, err := resolveContextForMutation(contextName)
	if err != nil {
		return err
	}
	cwd, _ := os.Getwd()
	pCtx, err := resolveProvisionContext(cfg, name, cfgCtx, homeDir, cwd)
	if err != nil {
		return err
	}
	if install {
		return installStatusline(cmd, pCtx, homeDir, agent)
	}
	return removeStatusline(cmd, pCtx, homeDir)
}

// validStatuslineModules are the module names renderStatuslineModules
// understands. Kept in cfg.Order's canonical rendering order for use in
// error messages.
var validStatuslineModules = []string{"sandbox", "network", "caps", "trust", "context", "gateway", "auto_approve", "issues"}

var statuslineANSIRE = regexp.MustCompile(`\x1b\[[0-9;]*(?:[A-Za-z]|z)`)

func isSupportedStatuslineRenderAgent(cfg *config.Config, agent string) bool {
	if _, ok := harness.Lookup(agent); ok {
		return true
	}
	if cfg != nil {
		if _, ok := cfg.Agents[agent]; ok {
			return true
		}
	}
	return false
}

func hasCustomStatuslineOverrides(global, project *config.StatuslineConfig) bool {
	for _, s := range []*config.StatuslineConfig{global, project} {
		if s == nil {
			continue
		}
		if s.Order != nil ||
			s.Sandbox != nil ||
			s.Network != nil ||
			s.Caps != nil ||
			s.Trust != nil ||
			s.Context != nil ||
			s.AutoApprove != nil ||
			s.Agent != nil ||
			s.Gateway != nil {
			return true
		}
	}
	return false
}

// validateStatuslineModules returns an error naming the first unrecognized
// module in modules, so a typo'd --module value (the primary use case is a
// human hand-editing a third-party statusline composer's config) fails loud
// instead of silently rendering nothing.
func validateStatuslineModules(modules []string) error {
	valid := make(map[string]bool, len(validStatuslineModules))
	for _, m := range validStatuslineModules {
		valid[m] = true
	}
	for _, m := range modules {
		if !valid[m] {
			return fmt.Errorf("unknown module %q (valid modules: %s)", m, strings.Join(validStatuslineModules, ", "))
		}
	}
	return nil
}

// runStatuslineRender determines whether stdin is a TTY or a pipe and
// delegates to runStatuslineRenderWithStdin. Split out so tests can drive
// the TTY branch directly without needing real terminal I/O.
func runStatuslineRender(cmd *cobra.Command, explicitAgent string, modules []string, contextName string) error {
	fi, statErr := os.Stdin.Stat()
	isTTY := statErr != nil || (fi.Mode()&os.ModeCharDevice) != 0
	return runStatuslineRenderWithStdin(cmd, explicitAgent, modules, isTTY, os.Stdin, contextName)
}

// runStatuslineRenderWithStdin resolves the agent and env, then renders the
// requested modules (or the full combined output when modules is empty) to
// stdout. isTTY and stdin are parameters (rather than reading os.Stdin
// directly) so tests can exercise the TTY branch in-process.
//
// Three paths, depending on contextName and isTTY:
//   - contextName set: simulate that context's session (agent, sandbox,
//     network, caps, trust) via launcher.PreviewSessionEnv, regardless of
//     TTY/piped — an explicit preview request wins over whatever real env
//     happens to be present. Errors loudly if the context doesn't exist.
//   - TTY, no contextName: simulate the CWD-matched context so a human
//     sees what a real launch would show, not just the (mostly absent)
//     real process env. Falls back to envForRender() on any resolution
//     failure — same graceful-degradation contract as
//     resolveStatuslineAgent's CWD-context fallback.
//   - piped, no contextName: unchanged v1 behavior — reads the real
//     process env, since this is Claude Code invoking it inside an
//     already-launched session.
func runStatuslineRenderWithStdin(cmd *cobra.Command, explicitAgent string, modules []string, isTTY bool, stdin io.Reader, contextName string) error {
	if err := validateStatuslineModules(modules); err != nil {
		return err
	}

	cwd, _ := os.Getwd()
	cfg, cfgErr := config.Load(config.Dir(), cwd)
	if cfgErr == nil {
		// An untrusted .aide.yaml must not restyle (or hide) the
		// statusline, including its own untrusted indicator. A gate
		// error drops project config; the statusline stays quiet.
		_, _ = launcher.GateProjectConfig(cfg)
	}

	var agent string
	var env map[string]string
	var stdinData []byte

	switch {
	case contextName != "":
		if cfgErr != nil {
			return fmt.Errorf("loading config: %w", cfgErr)
		}
		homeDir, err := os.UserHomeDir()
		if err != nil {
			return fmt.Errorf("home dir: %w", err)
		}
		previewEnv, err := launcher.PreviewSessionEnv(cfg, cwd, contextName, homeDir, explicitAgent)
		if err != nil {
			return err
		}
		env = previewEnv
		agent = explicitAgent
		if agent == "" {
			agent = env["AIDE_AGENT"]
		}

	case isTTY:
		agent = resolveStatuslineAgent(explicitAgent, isTTY, nil)
		if homeDir, err := os.UserHomeDir(); err == nil && cfgErr == nil {
			if previewEnv, err := launcher.PreviewSessionEnv(cfg, cwd, "", homeDir, explicitAgent); err == nil {
				env = previewEnv
			}
		}
		if env == nil {
			env = envForRender()
		}

	default:
		data, err := io.ReadAll(stdin)
		if err != nil {
			return fmt.Errorf("reading stdin: %w", err)
		}
		stdinData = data
		agent = resolveStatuslineAgent(explicitAgent, isTTY, data)
		env = envForRender()
	}

	effectiveCWD := cwd
	if !isTTY && contextName == "" {
		if fb := statuslineInputCWD(stdinData, ""); fb != "" && fb != cwd {
			if info, err := os.Stat(fb); err == nil && info.IsDir() {
				effectiveCWD = fb
				if pipedCfg, perr := config.Load(config.Dir(), effectiveCWD); perr == nil {
					_, _ = launcher.GateProjectConfig(pipedCfg)
					cfg = pipedCfg
					cfgErr = nil
				}
			}
		}
	}

	if !isSupportedStatuslineRenderAgent(cfg, agent) {
		return fmt.Errorf("statusline rendering not supported for unknown agent %q", agent)
	}

	var global, project *config.StatuslineConfig
	if cfg != nil {
		global = cfg.Statusline
		if cfg.ProjectOverride != nil {
			project = cfg.ProjectOverride.Statusline
		}
	}
	resolved := config.ResolveStatusline(global, project)

	format, ferr := output.FromCmd(cmd)
	if ferr != nil {
		return ferr
	}

	if resolved.Enabled != nil && !*resolved.Enabled {
		result := statuslineResult{Line: ""}
		return output.Emit(cmd.OutOrStdout(), format, result, func(_ io.Writer) error {
			return nil
		})
	}

	useDefaultTUI := len(modules) == 0 && !hasCustomStatuslineOverrides(global, project)

	// In piped mode, when AIDE_GATEWAY is absent from the process environment
	// (e.g. a session started outside aide or by an older binary) and the
	// gateway module is active, passively resolve the gateway choice from
	// config and repository preferences without decrypting or writing files.
	if !isTTY && contextName == "" && cfgErr == nil {
		needGW := useDefaultTUI || !isModuleDisabled(resolved.Gateway) || slices.Contains(modules, "gateway")
		if _, hasGW := env["AIDE_GATEWAY"]; !hasGW && needGW {
			homeDir, _ := os.UserHomeDir()
			profile := cmp.Or(env["AIDE_PROFILE"], env["AIDE_CONTEXT"])
			res, err := (&launcher.Launcher{Profile: profile}).ResolveSelection(cfg, effectiveCWD, homeDir, launcher.SelectionInputs{Agent: agent})
			if err == nil && res.RC != nil {
				env["AIDE_GATEWAY"] = res.PassiveChoice().Segment()
			}
		}
	}

	issueCount := 0
	if cfgErr == nil && (useDefaultTUI || slices.Contains(modules, "issues") || slices.Contains(resolved.Order, "issues")) {
		profileHint := cmp.Or(contextName, env["AIDE_PROFILE"], env["AIDE_CONTEXT"])
		issueCount = evaluateStatuslineIssues(cfg, effectiveCWD, profileHint, agent)
	}

	var line string
	if useDefaultTUI {
		var theme tui.Theme
		if format == output.JSON {
			noColor := true
			theme = tui.NewTheme(tui.ThemeOptions{NoColor: &noColor})
		} else {
			theme = tui.DefaultTheme()
		}
		line = renderDefaultStatusline(env, issueCount, launcher.StatuslineHotkeyLabel(cfg), theme)
		if theme.NoColor {
			line = statuslineANSIRE.ReplaceAllString(line, "")
		}
	} else {
		line = renderStatuslineModulesWithIssues(resolved, env, modules, issueCount)
	}

	result := statuslineResult{Line: line}
	return output.Emit(cmd.OutOrStdout(), format, result, func(w io.Writer) error {
		if result.Line != "" {
			fmt.Fprintln(w, result.Line)
		}
		return nil
	})
}

// statuslineResult is the JSON shape for `aide statusline --format json`.
type statuslineResult struct {
	Line string `json:"line"`
}

func installStatusline(cmd *cobra.Command, ctx provision.Context, homeDir, agent string) error {
	existing, err := claudeprov.ReadStatusLine(ctx)
	if err != nil {
		return err
	}
	target := fmt.Sprintf("aide statusline %s", agent)
	switch existing {
	case "":
		if err := claudeprov.WriteStatusLine(ctx, target); err != nil {
			return err
		}
		fmt.Fprintf(cmd.OutOrStdout(), "Installed: statusLine.command = %q\n", target)
	case target:
		fmt.Fprintln(cmd.OutOrStdout(), "Already installed.")
	default:
		if err := claudeprov.EnsureStatusLine(ctx, homeDir, target); err != nil {
			return err
		}
		wrapperPath := claudeprov.AgentWrapperScriptPath(ctx)
		fmt.Fprintf(cmd.OutOrStdout(), "Generated wrapper at %s\nstatusLine.command → %s\n", wrapperPath, wrapperPath)
	}
	return nil
}

func removeStatusline(cmd *cobra.Command, ctx provision.Context, homeDir string) error {
	prev, err := claudeprov.RemoveStatusLine(ctx)
	if err != nil {
		return err
	}
	if prev == "" {
		fmt.Fprintln(cmd.OutOrStdout(), "statusLine was not configured.")
		return nil
	}
	fmt.Fprintln(cmd.OutOrStdout(), "Removed statusLine.")
	if prev == claudeprov.WrapperScriptPath(homeDir) {
		fmt.Fprintf(cmd.OutOrStdout(), "Wrapper at %s — delete manually if no longer needed.\n", prev)
	}
	return nil
}

// renderStatusline renders active aide modules joined by " | ".
// auto_approve is always prepended first when active, regardless of order.
func renderStatusline(cfg config.StatuslineConfig, env map[string]string) string {
	var parts []string
	if env["AIDE_AUTO_APPROVE"] == "1" && cfg.AutoApprove != nil {
		v := cfg.AutoApprove.Value
		if v == "" {
			v = "🚨"
		}
		parts = append(parts, v)
	}
	for _, mod := range cfg.Order {
		if s := renderModule(mod, cfg, env); s != "" {
			parts = append(parts, s)
		}
	}
	return strings.Join(parts, " | ")
}

// renderStatuslineModules renders only the requested modules, in cfg.Order
// (not the order modules were requested in), joined by " | ". Empty
// modules renders the full combined output, identical to renderStatusline.
func renderStatuslineModules(cfg config.StatuslineConfig, env map[string]string, modules []string) string {
	return renderStatuslineModulesWithIssues(cfg, env, modules, 0)
}

func renderStatuslineModulesWithIssues(cfg config.StatuslineConfig, env map[string]string, modules []string, issueCount int) string {
	if len(modules) == 0 {
		return renderStatuslineWithIssues(cfg, env, issueCount)
	}
	want := make(map[string]bool, len(modules))
	for _, m := range modules {
		want[m] = true
	}
	if want["gateway"] {
		f := false
		if cfg.Gateway == nil {
			cfg.Gateway = &config.ModuleConfig{Disabled: &f, Icon: "⇄"}
		} else {
			cfgCp := *cfg.Gateway
			cfgCp.Disabled = &f
			cfg.Gateway = &cfgCp
		}
		if !slices.Contains(cfg.Order, "gateway") {
			cfg.Order = append(slices.Clone(cfg.Order), "gateway")
		}
	}
	if want["issues"] && !slices.Contains(cfg.Order, "issues") {
		cfg.Order = append(slices.Clone(cfg.Order), "issues")
	}
	var parts []string
	if want["auto_approve"] && env["AIDE_AUTO_APPROVE"] == "1" && cfg.AutoApprove != nil {
		v := cfg.AutoApprove.Value
		if v == "" {
			v = "🚨"
		}
		parts = append(parts, v)
	}
	for _, mod := range cfg.Order {
		if !want[mod] {
			continue
		}
		if s := renderModuleWithIssues(mod, cfg, env, issueCount); s != "" {
			parts = append(parts, s)
		}
	}
	return strings.Join(parts, " | ")
}

func renderStatuslineWithIssues(cfg config.StatuslineConfig, env map[string]string, issueCount int) string {
	var parts []string
	if env["AIDE_AUTO_APPROVE"] == "1" && cfg.AutoApprove != nil {
		v := cfg.AutoApprove.Value
		if v == "" {
			v = "🚨"
		}
		parts = append(parts, v)
	}
	for _, mod := range cfg.Order {
		if s := renderModuleWithIssues(mod, cfg, env, issueCount); s != "" {
			parts = append(parts, s)
		}
	}
	return strings.Join(parts, " | ")
}

func isModuleDisabled(m *config.ModuleConfig) bool {
	return m != nil && m.Disabled != nil && *m.Disabled
}

func renderModule(name string, cfg config.StatuslineConfig, env map[string]string) string {
	return renderModuleWithIssues(name, cfg, env, 0)
}

func renderModuleWithIssues(name string, cfg config.StatuslineConfig, env map[string]string, issueCount int) string {
	switch name {
	case "sandbox":
		if isModuleDisabled(cfg.Sandbox) || cfg.Sandbox == nil {
			return ""
		}
		v, ok := env["AIDE_SANDBOX"]
		switch {
		case !ok:
			return cfg.Sandbox.Unmanaged
		case v == "off":
			return cfg.Sandbox.Off
		default:
			return cfg.Sandbox.On
		}

	case "network":
		if isModuleDisabled(cfg.Network) || cfg.Network == nil {
			return ""
		}
		v, ok := env["AIDE_NETWORK_MODE"]
		switch {
		case !ok:
			return cfg.Network.Unmanaged
		case v == "unrestricted":
			return cfg.Network.Unrestricted
		default:
			return cfg.Network.Outbound
		}

	case "caps":
		if isModuleDisabled(cfg.Caps) || cfg.Caps == nil {
			return ""
		}
		caps := env["AIDE_CAPS"]
		if caps == "" {
			return ""
		}
		icon := cfg.Caps.Icon
		if icon == "" {
			icon = "⚡"
		}
		return icon + " " + caps

	case "trust":
		if isModuleDisabled(cfg.Trust) || cfg.Trust == nil {
			return ""
		}
		if env["AIDE_TRUST"] != "untrusted" {
			return ""
		}
		return cfg.Trust.Untrusted

	case "context":
		if isModuleDisabled(cfg.Context) || cfg.Context == nil {
			return ""
		}
		// AIDE_CONTEXT covers sessions launched by releases that
		// predate AIDE_PROFILE.
		ctx := env["AIDE_PROFILE"]
		if ctx == "" {
			ctx = env["AIDE_CONTEXT"]
		}
		if ctx == "" {
			return ""
		}
		icon := cfg.Context.Icon
		if icon == "" {
			icon = "📁"
		}
		return icon + " " + ctx

	case "gateway":
		if isModuleDisabled(cfg.Gateway) || cfg.Gateway == nil {
			return ""
		}
		gw := env["AIDE_GATEWAY"]
		switch gw {
		case "":
			return ""
		case "none":
			gw = "login"
		case "unset":
			gw = "?"
		}
		icon := cfg.Gateway.Icon
		if icon == "" {
			icon = "⇄"
		}
		return icon + gw

	case "auto_approve":
		return "" // always prepended separately; ignored in order loop

	case "issues":
		if issueCount <= 0 {
			return ""
		}
		return fmt.Sprintf("! %d issues", issueCount)
	}
	return ""
}

func evaluateStatuslineIssues(cfg *config.Config, cwd, profile, agent string) int {
	if cfg == nil {
		return 0
	}
	homeDir, _ := os.UserHomeDir()
	rep := launcher.EvaluateDoctor(launcher.DoctorOptions{
		Version:   version,
		CWD:       cwd,
		HomeDir:   homeDir,
		ConfigDir: config.Dir(),
		StateDir:  statedir.Dir(homeDir),
		Profile:   profile,
		Config:    cfg.Clone(),
		Inputs:    launcher.SelectionInputs{Agent: agent},
	})
	return rep.Counts.Errors + rep.Counts.Warnings
}

func renderDefaultStatusline(env map[string]string, issueCount int, hotkeyLabel string, theme tui.Theme) string {
	var segs []string

	if env["AIDE_AUTO_APPROVE"] == "1" {
		segs = append(segs, renderSLStyle(theme, theme.StatusErr, "AUTO-APPROVE"))
	}

	profile := cmp.Or(env["AIDE_PROFILE"], env["AIDE_CONTEXT"])
	headerText := "aide"
	if profile != "" {
		headerText = "aide " + profile
	}
	segs = append(segs, renderSLStyle(theme, theme.Header, headerText))

	if sbSeg := renderDefaultSandboxSegment(env, theme); sbSeg != "" {
		segs = append(segs, sbSeg)
	}

	if gw := env["AIDE_GATEWAY"]; gw != "" {
		gwText := gw
		gwStyle := theme.Text
		switch gw {
		case "none":
			gwText = "login"
		case "unset", "?":
			gwText = "?"
			gwStyle = theme.StatusWarn
		}
		segs = append(segs, renderSLStyle(theme, gwStyle, gwText))
	}

	if caps := strings.TrimSpace(env["AIDE_CAPS"]); caps != "" {
		segs = append(segs, renderSLStyle(theme, theme.StatusInfo, caps))
	}

	if issueCount > 0 {
		hint := hotkeyLabel
		if hint == "" {
			hint = "Ctrl+]"
		}
		issueText := fmt.Sprintf("! %d issues (%s)", issueCount, hint)
		segs = append(segs, renderSLStyle(theme, theme.StatusWarn, issueText))
	}

	sep := " │ "
	if !theme.NoColor {
		sep = " " + theme.Muted.Render("│") + " "
	}
	return strings.Join(segs, sep)
}

func renderDefaultSandboxSegment(env map[string]string, theme tui.Theme) string {
	sbVal, hasSB := env["AIDE_SANDBOX"]
	netVal, hasNet := env["AIDE_NETWORK_MODE"]
	trust := env["AIDE_TRUST"]

	var parts []string
	switch {
	case !hasSB && !hasNet:
		parts = append(parts, renderSLStyle(theme, theme.StatusWarn, "unmanaged"))
	default:
		switch {
		case !hasSB:
			parts = append(parts, renderSLStyle(theme, theme.StatusWarn, "unmanaged"))
		case sbVal == "off":
			parts = append(parts, renderSLStyle(theme, theme.StatusErr, "unsandboxed"))
		default:
			parts = append(parts, renderSLStyle(theme, theme.StatusOK, "sandboxed"))
		}
		if hasNet {
			switch netVal {
			case "unrestricted":
				parts = append(parts, renderSLStyle(theme, theme.StatusWarn, "unrestricted"))
			case "":
				// omit empty network
			default:
				parts = append(parts, renderSLStyle(theme, theme.Text, netVal))
			}
		}
	}
	if trust == "untrusted" {
		parts = append(parts, renderSLStyle(theme, theme.StatusWarn, "untrusted"))
	}
	return strings.Join(parts, " · ")
}

func renderSLStyle(theme tui.Theme, style lipgloss.Style, text string) string {
	if theme.NoColor {
		return text
	}
	return style.Render(text)
}

// envForRender extracts AIDE_* vars from the process environment for the
// render path. Keys are omitted entirely when the underlying env var is
// unset, distinguishing "absent" (aide didn't launch this session) from
// "present but empty" — renderModule relies on this distinction for the
// sandbox/network unmanaged state.
func envForRender() map[string]string {
	env := map[string]string{}
	for _, k := range []string{
		"AIDE_SANDBOX", "AIDE_NETWORK_MODE", "AIDE_CAPS",
		"AIDE_TRUST", "AIDE_AUTO_APPROVE", "AIDE_CONTEXT", "AIDE_PROFILE",
		"AIDE_GATEWAY",
	} {
		if v, ok := os.LookupEnv(k); ok {
			env[k] = v
		}
	}
	return env
}
