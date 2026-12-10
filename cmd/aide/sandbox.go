// Package main provides the aide CLI commands.
package main

import (
	"bufio"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"sort"
	"strconv"
	"strings"

	"github.com/jskswamy/aide/internal/config"
	aidectx "github.com/jskswamy/aide/internal/context"
	"github.com/jskswamy/aide/internal/display"
	"github.com/jskswamy/aide/internal/envscrub"
	"github.com/jskswamy/aide/internal/homepath"
	"github.com/jskswamy/aide/internal/launcher"
	"github.com/jskswamy/aide/internal/output"
	"github.com/jskswamy/aide/internal/sandbox"
	"github.com/jskswamy/aide/internal/session"
	"github.com/jskswamy/aide/internal/sliceutil"
	"github.com/jskswamy/aide/internal/trust"
	"github.com/jskswamy/aide/pkg/seatbelt/guards"
	"github.com/spf13/cobra"
)

func sandboxCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "sandbox",
		Short: "Manage sandbox profiles",
	}
	cmd.AddCommand(sandboxShowCmd())
	cmd.AddCommand(sandboxTestCmd())
	cmd.AddCommand(sandboxListCmd())
	cmd.AddCommand(sandboxCreateCmd())
	cmd.AddCommand(sandboxEditCmd())
	cmd.AddCommand(sandboxRemoveCmd())
	cmd.AddCommand(sandboxDenyCmd())
	cmd.AddCommand(sandboxAllowCmd())
	cmd.AddCommand(sandboxResetCmd())
	cmd.AddCommand(sandboxPortsCmd())
	cmd.AddCommand(sandboxNetworkCmd())
	cmd.AddCommand(sandboxGuardsCmd())
	cmd.AddCommand(sandboxGuardCmd())
	cmd.AddCommand(sandboxUnguardCmd())
	cmd.AddCommand(sandboxTypesCmd())
	return cmd
}

func sandboxNetworkCmd() *cobra.Command {
	var contextName string
	var global bool
	var restart, uiBridgeStdin bool
	var targetFlags sessionTargetFlags
	cmd := &cobra.Command{
		Use:          "network <mode>",
		Short:        "Set network mode for a context's sandbox (outbound|none|unrestricted) (project-level by default)",
		Args:         cobra.ExactArgs(1),
		SilenceUsage: true,
		RunE: func(cmd *cobra.Command, args []string) error {
			mode := args[0]
			if err := config.ValidateNetworkMode(mode); err != nil {
				return err
			}
			if err := targetFlags.validate(cmd); err != nil {
				return err
			}
			var prep *preparedRestart
			return runScopedMutation(cmd.OutOrStdout(), global, contextName, scopedMutation{
				contextMutate: func(ctx *config.Context) error {
					ensureInlineSandbox(ctx).Network = &config.NetworkPolicy{Mode: mode}
					return nil
				},
				projectMutate: func(po *config.ProjectOverride) error {
					ensureProjectSandbox(po).Network = &config.NetworkPolicy{Mode: mode}
					return nil
				},
				preSave: func() error {
					if !restart {
						return nil
					}
					var perr error
					prep, perr = prepareRestartProof(cmd, targetFlags, uiBridgeStdin,
						fmt.Sprintf("Changes: set sandbox network=%s", mode))
					return perr
				},
				postGlobalWrite: func() error {
					return executePreparedRestart(cmd, prep)
				},
				postProjectWrite: func(poPath string, existedBefore, wasTrusted bool) error {
					var cs *session.ChangeSet
					if prep != nil && (!existedBefore || !wasTrusted) {
						cs = mergeRestartChangeSet(prep, func(c *session.ChangeSet) {
							c.NetworkMode = mode
						})
					}
					if err := executePreparedRestartWithChangeSet(cmd, prep, cs); err != nil {
						return err
					}
					trustIfNewlyCreatedForRestart(poPath, existedBefore, prep)
					return nil
				},
				successGlobal: func(ctxName string) string {
					return fmt.Sprintf("Set network mode to %q for context %q (global)", mode, ctxName)
				},
				successProject: func(poPath string) string { return fmt.Sprintf("Set network mode to %q in project (%s)", mode, poPath) },
			})
		},
	}
	cmd.Flags().BoolVar(&global, "global", false, "Apply to user-level config instead of project")
	cmd.Flags().StringVar(&contextName, "context", "", "Target profile name (requires --global)")
	addProfileFlag(cmd, &contextName)
	cmd.Flags().BoolVar(&restart, "restart", false, "Hot-restart the matching active aide session after saving")
	cmd.Flags().BoolVar(&uiBridgeStdin, "ui-bridge-stdin", false, "Read ui-bridge.key confirmation proof from stdin (with --restart)")
	targetFlags.register(cmd)
	return cmd
}

type sandboxPathEntry struct {
	Path   string `json:"path"`
	Origin string `json:"origin,omitempty"`
}

type sandboxShowResult struct {
	Context       string             `json:"context"`
	Disabled      bool               `json:"disabled"`
	IsolationTier string             `json:"isolation_tier,omitempty"`
	Backend       string             `json:"backend,omitempty"`
	PortFiltering string             `json:"port_filtering,omitempty"`
	Reason        string             `json:"reason,omitempty"`
	Source        string             `json:"source,omitempty"`
	Guards        []string           `json:"guards,omitempty"`
	Writable      []sandboxPathEntry `json:"writable,omitempty"`
	Readable      []sandboxPathEntry `json:"readable,omitempty"`
	Denied        []sandboxPathEntry `json:"denied,omitempty"`
	EnvAllow      []string           `json:"env_allow,omitempty"`
	EnvDeny       []string           `json:"env_deny,omitempty"`
	Network       string             `json:"network,omitempty"`
}

func sandboxShowCmd() *cobra.Command {
	var contextName string
	var withCaps, withoutCaps []string

	cmd := &cobra.Command{
		Use:          "show",
		Short:        "Show effective sandbox policy for current/named context",
		SilenceUsage: true,
		RunE: func(cmd *cobra.Command, _ []string) error {
			out := cmd.OutOrStdout()
			env, err := cmdEnv(cmd)
			if err != nil {
				return fmt.Errorf("loading config: %w", err)
			}
			cwd := env.CWD()
			cfg := env.Config()
			homeDir, _ := os.UserHomeDir()
			rc, err := sandboxSelection(cmd, cfg, cwd, homeDir, contextName)
			if err != nil {
				return err
			}

			// Resolve sandbox ref
			sandboxCfg, disabled, sbErr := sandbox.ResolveSandboxRef(rc.Context.Sandbox, cfg.Sandboxes)
			if sbErr != nil {
				return fmt.Errorf("resolving sandbox: %w", sbErr)
			}

			format, ferr := output.FromCmd(cmd)
			if ferr != nil {
				return ferr
			}
			if disabled {
				result := sandboxShowResult{Context: rc.Name, Disabled: true}
				return output.Emit(out, format, result, func(w io.Writer) error {
					fmt.Fprintf(w, "Sandbox: disabled (context %q)\n", result.Context)
					return nil
				})
			}

			// Resolve capabilities and merge into sandbox config
			capNames := sandbox.MergeCapNames(rc.Context.Capabilities, withCaps, withoutCaps)
			capSet, capOverrides, err := sandbox.ResolveCapabilities(capNames, cfg)
			if err != nil {
				return fmt.Errorf("resolving capabilities: %w", err)
			}
			sandbox.ApplyOverrides(&sandboxCfg, capOverrides)

			tempDir := os.TempDir()
			projectRoot := aidectx.ProjectRoot(cwd)

			policy, _, err := sandbox.PolicyFromConfig(sandboxCfg, sandbox.Paths{ProjectRoot: projectRoot, MainWorktree: aidectx.MainWorktree(cwd), RuntimeDir: "/tmp/aide-preview", HomeDir: homeDir, TempDir: tempDir, Env: previewPolicyEnv(rc.Context.Env, homeDir)})
			if err != nil {
				return fmt.Errorf("building sandbox policy: %w", err)
			}
			if policy == nil {
				result := sandboxShowResult{Context: rc.Name, Disabled: true}
				return output.Emit(out, format, result, func(w io.Writer) error {
					fmt.Fprintf(w, "Sandbox: disabled (context %q)\n", result.Context)
					return nil
				})
			}

			source := "default"
			if rc.Context.Sandbox != nil {
				if rc.Context.Sandbox.ProfileName != "" {
					source = fmt.Sprintf("profile %q", rc.Context.Sandbox.ProfileName)
				} else if rc.Context.Sandbox.Inline != nil {
					source = "inline"
				}
			}

			if err := preparePiSandboxPreview(policy, cfg, rc); err != nil {
				return err
			}
			tier := sandbox.PlatformIsolationTier(*policy)
			gps := sandbox.PlatformGrantedPaths(*policy)

			toPathEntries := func(paths []string) []sandboxPathEntry {
				entries := make([]sandboxPathEntry, 0, len(paths))
				for _, p := range paths {
					entries = append(entries, sandboxPathEntry{Path: p, Origin: gps.OriginGuard[p]})
				}
				return entries
			}

			var blockedEnv []string
			if capSet != nil {
				blockedEnv = append(blockedEnv, capSet.NeverAllowEnv...)
			} else {
				blockedEnv = append(blockedEnv, cfg.NeverAllowEnv...)
			}
			blockedEnv = append(blockedEnv, launcher.ScrubNames(cfg, homeDir)...)
			blockedEnv = append(blockedEnv, policy.EnvDeny...)
			var effectiveEnvAllow []string
			for _, pat := range sliceutil.Dedup(append(slices.Clone(policy.EnvAllow), capOverrides.EnvAllow...)) {
				if !envscrub.IsValidEnvPattern(pat) || envscrub.MatchesPinnedPattern(pat) {
					continue
				}
				if !envscrub.MatchAnyEnvPattern(blockedEnv, pat) {
					effectiveEnvAllow = append(effectiveEnvAllow, pat)
				}
			}

			result := sandboxShowResult{
				Context:       rc.Name,
				IsolationTier: tier.Tier,
				Backend:       tier.Backend,
				PortFiltering: tier.PortFiltering,
				Reason:        tier.Reason,
				Source:        source,
				Guards:        policy.Guards,
				Writable:      toPathEntries(gps.Writable),
				Readable:      toPathEntries(gps.Readable),
				Denied:        toPathEntries(gps.Denied),
				EnvAllow:      effectiveEnvAllow,
				EnvDeny:       policy.EnvDeny,
				Network:       string(policy.Network),
			}

			return output.Emit(out, format, result, func(w io.Writer) error {
				fmt.Fprintf(w, "Isolation tier:  %s\n", result.IsolationTier)
				fmt.Fprintf(w, "Backend:         %s\n", result.Backend)
				fmt.Fprintf(w, "Port filtering:  %s\n", result.PortFiltering)
				if result.Reason != "" {
					fmt.Fprintf(w, "Reason:          %s\n", result.Reason)
				}
				fmt.Fprintln(w)
				fmt.Fprintf(w, "Effective sandbox policy (%s):\n", result.Source)
				fmt.Fprintf(w, "  Guards:     %s\n", strings.Join(policy.Guards, ", "))
				printPathEntries := func(label string, entries []sandboxPathEntry) {
					if len(entries) == 0 {
						return
					}
					fmt.Fprintf(w, "  %s:\n", label)
					for _, e := range entries {
						if e.Origin != "" {
							fmt.Fprintf(w, "    %s  [%s]\n", e.Path, e.Origin)
						} else {
							fmt.Fprintf(w, "    %s\n", e.Path)
						}
					}
				}
				printPathEntries("Writable", result.Writable)
				printPathEntries("Readable", result.Readable)
				printPathEntries("Denied", result.Denied)
				if len(result.EnvAllow) > 0 {
					fmt.Fprintf(w, "  EnvAllow:   %s\n", strings.Join(result.EnvAllow, ", "))
				}
				if len(result.EnvDeny) > 0 {
					fmt.Fprintf(w, "  EnvDeny:    %s\n", strings.Join(result.EnvDeny, ", "))
				}
				fmt.Fprintf(w, "  Network:    %s\n", result.Network)
				return nil
			})
		},
	}
	cmd.Flags().StringVar(&contextName, "context", "", "show policy for a specific profile")
	addProfileFlag(cmd, &contextName)
	cmd.Flags().StringSliceVar(&withCaps, "with", nil, "additional capabilities to enable")
	cmd.Flags().StringSliceVar(&withoutCaps, "without", nil, "capabilities to disable")
	return cmd
}

func sandboxTestCmd() *cobra.Command {
	var contextName string
	var withCaps, withoutCaps []string

	cmd := &cobra.Command{
		Use:          "test",
		Short:        "Generate and print the platform-specific sandbox profile without launching the agent",
		SilenceUsage: true,
		RunE: func(cmd *cobra.Command, _ []string) error {
			out := cmd.OutOrStdout()
			env, err := cmdEnv(cmd)
			if err != nil {
				return fmt.Errorf("loading config: %w", err)
			}
			cwd := env.CWD()
			cfg := env.Config()
			homeDir, _ := os.UserHomeDir()
			rc, err := sandboxSelection(cmd, cfg, cwd, homeDir, contextName)
			if err != nil {
				return err
			}

			// Resolve sandbox ref
			sandboxCfg, disabled, sbErr := sandbox.ResolveSandboxRef(rc.Context.Sandbox, cfg.Sandboxes)
			if sbErr != nil {
				return fmt.Errorf("resolving sandbox: %w", sbErr)
			}

			if disabled {
				fmt.Fprintf(out, "Sandbox: disabled (context %q)\n", rc.Name)
				return nil
			}

			// Resolve capabilities and merge into sandbox config
			capNames := sandbox.MergeCapNames(rc.Context.Capabilities, withCaps, withoutCaps)
			_, capOverrides, err := sandbox.ResolveCapabilities(capNames, cfg)
			if err != nil {
				return fmt.Errorf("resolving capabilities: %w", err)
			}
			sandbox.ApplyOverrides(&sandboxCfg, capOverrides)

			tempDir := os.TempDir()
			projectRoot := aidectx.ProjectRoot(cwd)

			policy, _, err := sandbox.PolicyFromConfig(sandboxCfg, sandbox.Paths{ProjectRoot: projectRoot, MainWorktree: aidectx.MainWorktree(cwd), RuntimeDir: "/tmp/aide-preview", HomeDir: homeDir, TempDir: tempDir, Env: previewPolicyEnv(rc.Context.Env, homeDir)})
			if err != nil {
				return fmt.Errorf("building sandbox policy: %w", err)
			}
			if policy == nil {
				fmt.Fprintf(out, "Sandbox: disabled (context %q)\n", rc.Name)
				return nil
			}

			// Wire the agent-specific seatbelt module so the printed
			// profile reflects what the launched agent will actually
			// see. Without this, `aide sandbox test` shows the base
			// profile only and the diagnostic misleads when debugging
			// agent-specific path issues (e.g. claude's
			// CLAUDE_CONFIG_DIR override).
			if rc.Context.Agent != "" {
				if m := launcher.ResolveAgentModule(cfg.HarnessOf(rc.Context.Agent)); m != nil {
					policy.AgentModule = m
				}
			}

			if err := preparePiSandboxPreview(policy, cfg, rc); err != nil {
				return err
			}
			sb := sandbox.NewSandbox()
			profile, err := sb.GenerateProfile(*policy)
			if err != nil {
				return fmt.Errorf("generating sandbox profile: %w", err)
			}

			fmt.Fprint(out, profile)
			return nil
		},
	}
	cmd.Flags().StringVar(&contextName, "context", "", "generate the sandbox profile for a specific profile")
	addProfileFlag(cmd, &contextName)
	cmd.Flags().StringSliceVar(&withCaps, "with", nil, "additional capabilities to enable")
	cmd.Flags().StringSliceVar(&withoutCaps, "without", nil, "capabilities to disable")
	return cmd
}

// previewPolicyEnv merges os.Environ() with tilde-expanded context env
// overrides so preview commands (`sandbox show`, `sandbox test`, `which`,
// `status`, `doctor`) observe host XDG_* / multiplexer / tool env vars as well
// as profile env overrides.
func previewPolicyEnv(ctxEnv map[string]string, homeDir string) []string {
	envMap := make(map[string]string)
	var order []string
	for _, entry := range os.Environ() {
		if k, v, ok := strings.Cut(entry, "="); ok {
			if _, seen := envMap[k]; !seen {
				order = append(order, k)
			}
			envMap[k] = v
		}
	}
	ctxKeys := make([]string, 0, len(ctxEnv))
	for k := range ctxEnv {
		ctxKeys = append(ctxKeys, k)
	}
	sort.Strings(ctxKeys)
	for _, k := range ctxKeys {
		if _, seen := envMap[k]; !seen {
			order = append(order, k)
		}
		envMap[k] = homepath.Expand(ctxEnv[k], homeDir)
	}
	out := make([]string, 0, len(order))
	for _, k := range order {
		out = append(out, k+"="+envMap[k])
	}
	return out
}

// preparePiSandboxPreview uses launch's selected binary and bootstrap env,
// without decrypting credentials or executing the selected agent.
func preparePiSandboxPreview(policy *sandbox.Policy, cfg *config.Config, rc *aidectx.ResolvedContext) error {
	if cfg.HarnessOf(rc.Context.Agent) != "pi" {
		return nil
	}
	binary, err := launcher.ResolveAgentBinary(cfg, rc.Context.Agent)
	if err != nil {
		return err
	}
	if !filepath.IsAbs(binary) {
		binary, err = exec.LookPath(binary)
		if err != nil {
			return err
		}
	}
	bootstrap := make(map[string]string)
	for _, key := range []string{"HOME", "XDG_DATA_HOME", "PATH"} {
		if value, ok := os.LookupEnv(key); ok {
			bootstrap[key] = value
		}
		if value, ok := rc.Context.Env[key]; ok {
			bootstrap[key] = value
		}
	}
	if value, ok := rc.Context.Env["PI_CODING_AGENT_DIR"]; ok {
		bootstrap["PI_CODING_AGENT_DIR"] = value
	}
	resolved, err := config.ResolveTemplates(bootstrap, &config.TemplateData{ProjectRoot: policy.ProjectRoot, RuntimeDir: policy.RuntimeDir})
	if err != nil {
		return err
	}
	previewEnv := make(map[string]string)
	for _, entry := range policy.Env {
		if key, value, ok := strings.Cut(entry, "="); ok {
			previewEnv[key] = value
		}
	}
	for key, value := range rc.Context.Env {
		previewEnv[key] = homepath.Expand(value, policy.HomeDir)
	}
	for key, value := range resolved {
		previewEnv[key] = homepath.Expand(value, policy.HomeDir)
	}
	policy.Env = nil
	for key, value := range previewEnv {
		policy.Env = append(policy.Env, key+"="+value)
	}
	policy.AgentModule = launcher.ResolveAgentModule("pi")
	return launcher.PrepareAgentSandbox(policy, cfg, "pi", binary)
}

// sandboxSelection resolves the profile and harness a launch from cwd
// would use, with that harness's profile env injected
// (previewSelection), and prints the notices a launch would print.
func sandboxSelection(cmd *cobra.Command, cfg *config.Config, cwd, homeDir, profile string) (*aidectx.ResolvedContext, error) {
	p, err := previewSelection(cmd, cfg, cwd, homeDir, &selectionFlags{profile: profile})
	if err != nil {
		return nil, err
	}
	for _, n := range p.Notices {
		fmt.Fprintf(cmd.ErrOrStderr(), "aide: note: %s\n", n)
	}
	// The gateway choice can open a capability (a provider switch opens
	// aws or gcp), so show and test plan it as a launch does.
	if ctx, _, err := launcher.PlanProfileCredentials(cfg, p.RC, p.Inputs, &p.Sel); err == nil {
		p.RC.Context = ctx
	}
	return p.RC, nil
}

type sandboxProfileEntry struct {
	Name    string `json:"name"`
	Source  string `json:"source"`
	Details string `json:"details,omitempty"`
}

func sandboxListCmd() *cobra.Command {
	return &cobra.Command{
		Use:          "list",
		Short:        "List named sandbox profiles",
		SilenceUsage: true,
		RunE: func(cmd *cobra.Command, _ []string) error {
			out := cmd.OutOrStdout()
			env, err := cmdEnv(cmd)
			if err != nil {
				return fmt.Errorf("loading config: %w", err)
			}
			cfg := env.Config()

			entries := []sandboxProfileEntry{{Name: "default", Source: "(built-in)", Details: "network=outbound"}}
			if cfg.Sandboxes != nil {
				names := make([]string, 0, len(cfg.Sandboxes))
				for name := range cfg.Sandboxes {
					names = append(names, name)
				}
				sort.Strings(names)
				for _, name := range names {
					sp := cfg.Sandboxes[name]
					details := ""
					if sp.Network != nil && sp.Network.Mode != "" {
						details = fmt.Sprintf("network=%s", sp.Network.Mode)
					}
					if len(sp.DeniedExtra) > 0 {
						if details != "" {
							details += "  "
						}
						details += fmt.Sprintf("denied_extra: %s", strings.Join(sp.DeniedExtra, ", "))
					}
					entries = append(entries, sandboxProfileEntry{Name: name, Source: "(config)", Details: details})
				}
			}

			format, ferr := output.FromCmd(cmd)
			if ferr != nil {
				return ferr
			}
			return output.Emit(out, format, entries, func(w io.Writer) error {
				fmt.Fprintf(w, "%-16s %-12s %s\n", "NAME", "SOURCE", "DETAILS")
				for _, e := range entries {
					fmt.Fprintf(w, "%-16s %-12s %s\n", e.Name, e.Source, e.Details)
				}
				return nil
			})
		},
	}
}

func sandboxCreateCmd() *cobra.Command {
	var fromProfile string

	cmd := &cobra.Command{
		Use:          "create <name>",
		Short:        "Create a new sandbox profile",
		Args:         cobra.ExactArgs(1),
		SilenceUsage: true,
		RunE: func(cmd *cobra.Command, args []string) error {
			out := cmd.OutOrStdout()
			reader := bufio.NewReader(os.Stdin)
			name := args[0]

			if name == "default" || name == "none" {
				return fmt.Errorf("cannot use reserved profile name %q", name)
			}

			env, _ := cmdEnv(cmd)
			cfg := env.Config()
			if cfg.Sandboxes == nil {
				cfg.Sandboxes = make(map[string]config.SandboxPolicy)
			}

			if _, exists := cfg.Sandboxes[name]; exists {
				return fmt.Errorf("sandbox profile %q already exists (use 'aide sandbox edit' to modify)", name)
			}

			var sp config.SandboxPolicy

			if fromProfile != "" && fromProfile != "default" {
				base, ok := cfg.Sandboxes[fromProfile]
				if !ok {
					return fmt.Errorf("base profile %q not found", fromProfile)
				}
				sp = base
			}

			// Ask for writable paths
			fmt.Fprint(out, "Additional writable paths (comma-separated, empty to skip):\n> ")
			wrInput, _ := reader.ReadString('\n')
			wrInput = strings.TrimSpace(wrInput)
			if wrInput != "" {
				for _, p := range strings.Split(wrInput, ",") {
					p = strings.TrimSpace(p)
					if p == "" {
						continue
					}
					expanded := homepath.Expand(p, "")
					if _, err := os.Stat(expanded); err != nil {
						fmt.Fprintf(out, "  ⚠ %s does not exist (added anyway)\n", p)
					} else {
						fmt.Fprintf(out, "  ✓ %s exists\n", p)
					}
					sp.WritableExtra = append(sp.WritableExtra, p)
				}
			}

			// Ask for denied paths
			fmt.Fprint(out, "Additional denied paths (comma-separated, empty to skip):\n> ")
			dnInput, _ := reader.ReadString('\n')
			dnInput = strings.TrimSpace(dnInput)
			if dnInput != "" {
				for _, p := range strings.Split(dnInput, ",") {
					p = strings.TrimSpace(p)
					if p == "" {
						continue
					}
					expanded := homepath.Expand(p, "")
					if _, err := os.Stat(expanded); err != nil {
						fmt.Fprintf(out, "  ⚠ %s does not exist (added anyway)\n", p)
					} else {
						fmt.Fprintf(out, "  ✓ %s exists\n", p)
					}
					sp.DeniedExtra = append(sp.DeniedExtra, p)
				}
			}

			// Ask for network mode
			fmt.Fprint(out, "Network mode [outbound/none/unrestricted] (default: outbound): ")
			netInput, _ := reader.ReadString('\n')
			netInput = strings.TrimSpace(netInput)
			if netInput == "" {
				netInput = "outbound"
			}
			if err := config.ValidateNetworkMode(netInput); err != nil {
				return err
			}
			sp.Network = &config.NetworkPolicy{Mode: netInput}

			cfg.Sandboxes[name] = sp

			if err := saveConfigWithMigrationPrompt(cmd, cfg); err != nil {
				return fmt.Errorf("writing config: %w", err)
			}

			fmt.Fprintf(out, "\nCreated sandbox profile %q\n", name)
			return nil
		},
	}
	cmd.Flags().StringVar(&fromProfile, "from", "", "base profile to inherit from")
	return cmd
}

func validateSandboxEnvAllowArg(pattern string, global bool, cfg *config.Config) error {
	if err := envscrub.ValidateEnvAllowPattern(pattern, !global); err != nil {
		return err
	}
	if cfg != nil {
		for _, blocked := range cfg.NeverAllowEnv {
			if envscrub.PatternsOverlap(pattern, blocked) {
				return fmt.Errorf("env_allow %q conflicts with never_allow_env %q", pattern, blocked)
			}
		}
		for _, scrubbed := range cfg.ScrubEnv {
			if envscrub.PatternsOverlap(pattern, scrubbed) {
				return fmt.Errorf("env_allow %q conflicts with scrub_env %q", pattern, scrubbed)
			}
		}
	}
	return nil
}

func validateSandboxEnvDenyArg(pattern string) error {
	if !envscrub.IsValidEnvPattern(pattern) {
		return fmt.Errorf("invalid env pattern %q (expected NAME or PREFIX_*)", pattern)
	}
	return nil
}

func sandboxEditCmd() *cobra.Command {
	var addDenied, addWritable, addReadable, removeDenied, removeWritable, removeReadable []string
	var addEnvAllow, removeEnvAllow, addEnvDeny, removeEnvDeny []string
	var network string

	cmd := &cobra.Command{
		Use:          "edit <name>",
		Short:        "Edit an existing sandbox profile",
		Args:         cobra.ExactArgs(1),
		SilenceUsage: true,
		RunE: func(cmd *cobra.Command, args []string) error {
			out := cmd.OutOrStdout()
			name := args[0]

			if name == "default" || name == "none" {
				return fmt.Errorf("cannot edit built-in profile %q", name)
			}

			env, err := cmdEnv(cmd)
			if err != nil {
				return fmt.Errorf("loading config: %w", err)
			}
			cfg := env.Config()
			for _, pat := range addEnvAllow {
				if err := validateSandboxEnvAllowArg(pat, true, cfg); err != nil {
					return err
				}
			}
			for _, pat := range addEnvDeny {
				if err := validateSandboxEnvDenyArg(pat); err != nil {
					return err
				}
			}
			if cfg.Sandboxes == nil {
				return fmt.Errorf("sandbox profile %q not found", name)
			}

			sp, ok := cfg.Sandboxes[name]
			if !ok {
				return fmt.Errorf("sandbox profile %q not found", name)
			}

			for _, p := range addWritable {
				expanded := homepath.Expand(p, "")
				if _, err := os.Stat(expanded); err != nil {
					fmt.Fprintf(out, "  ⚠ %s does not exist (added anyway)\n", p)
				}
				sp.WritableExtra = append(sp.WritableExtra, p)
			}

			for _, p := range addDenied {
				expanded := homepath.Expand(p, "")
				if _, err := os.Stat(expanded); err != nil {
					fmt.Fprintf(out, "  ⚠ %s does not exist (added anyway)\n", p)
				}
				sp.DeniedExtra = append(sp.DeniedExtra, p)
			}

			for _, p := range removeWritable {
				sp.WritableExtra = display.RemoveFromSlice(sp.WritableExtra, p)
			}

			for _, p := range removeDenied {
				sp.DeniedExtra = display.RemoveFromSlice(sp.DeniedExtra, p)
			}

			for _, p := range addReadable {
				expanded := homepath.Expand(p, "")
				if _, err := os.Stat(expanded); err != nil {
					fmt.Fprintf(out, "  ⚠ %s does not exist (added anyway)\n", p)
				}
				sp.ReadableExtra = append(sp.ReadableExtra, p)
			}

			for _, p := range removeReadable {
				sp.ReadableExtra = display.RemoveFromSlice(sp.ReadableExtra, p)
			}

			if len(addEnvAllow) > 0 {
				sp.EnvAllow = sliceutil.Dedup(append(sp.EnvAllow, addEnvAllow...))
			}
			for _, p := range removeEnvAllow {
				sp.EnvAllow = display.RemoveFromSlice(sp.EnvAllow, p)
			}
			if len(addEnvDeny) > 0 {
				sp.EnvDeny = sliceutil.Dedup(append(sp.EnvDeny, addEnvDeny...))
			}
			for _, p := range removeEnvDeny {
				sp.EnvDeny = display.RemoveFromSlice(sp.EnvDeny, p)
			}

			if network != "" {
				if err := config.ValidateNetworkMode(network); err != nil {
					return err
				}
				sp.Network = &config.NetworkPolicy{Mode: network}
			}

			cfg.Sandboxes[name] = sp

			if err := saveConfigWithMigrationPrompt(cmd, cfg); err != nil {
				return fmt.Errorf("writing config: %w", err)
			}

			fmt.Fprintf(out, "Updated sandbox profile %q\n", name)
			return nil
		},
	}
	cmd.Flags().StringSliceVar(&addDenied, "add-denied", nil, "add denied paths")
	cmd.Flags().StringSliceVar(&addWritable, "add-writable", nil, "add writable paths")
	cmd.Flags().StringSliceVar(&addReadable, "add-readable", nil, "add readable paths")
	cmd.Flags().StringSliceVar(&removeDenied, "remove-denied", nil, "remove denied paths")
	cmd.Flags().StringSliceVar(&removeWritable, "remove-writable", nil, "remove writable paths")
	cmd.Flags().StringSliceVar(&removeReadable, "remove-readable", nil, "remove readable paths")
	cmd.Flags().StringSliceVar(&addEnvAllow, "add-env-allow", nil, "add allowed environment variable patterns (NAME or PREFIX_*)")
	cmd.Flags().StringSliceVar(&removeEnvAllow, "remove-env-allow", nil, "remove allowed environment variable patterns")
	cmd.Flags().StringSliceVar(&addEnvDeny, "add-env-deny", nil, "add denied environment variable patterns (NAME or PREFIX_*)")
	cmd.Flags().StringSliceVar(&removeEnvDeny, "remove-env-deny", nil, "remove denied environment variable patterns")
	cmd.Flags().StringVar(&network, "network", "", "set network mode")
	return cmd
}

func sandboxRemoveCmd() *cobra.Command {
	return &cobra.Command{
		Use:          "remove <name>",
		Short:        "Remove a sandbox profile",
		Args:         cobra.ExactArgs(1),
		SilenceUsage: true,
		RunE: func(cmd *cobra.Command, args []string) error {
			out := cmd.OutOrStdout()
			name := args[0]

			if name == "default" || name == "none" {
				return fmt.Errorf("cannot remove built-in profile %q", name)
			}

			env, err := cmdEnv(cmd)
			if err != nil {
				return fmt.Errorf("loading config: %w", err)
			}
			cfg := env.Config()

			if cfg.Sandboxes == nil {
				return fmt.Errorf("sandbox profile %q not found", name)
			}
			if _, ok := cfg.Sandboxes[name]; !ok {
				return fmt.Errorf("sandbox profile %q not found", name)
			}

			// Warn if any contexts reference this profile
			for ctxName, ctx := range cfg.Contexts {
				if ctx.Sandbox != nil && ctx.Sandbox.ProfileName == name {
					fmt.Fprintf(out, "  Warning: context %q references profile %q\n", ctxName, name)
				}
			}

			delete(cfg.Sandboxes, name)

			if err := saveConfigWithMigrationPrompt(cmd, cfg); err != nil {
				return fmt.Errorf("writing config: %w", err)
			}

			fmt.Fprintf(out, "Removed sandbox profile %q\n", name)
			return nil
		},
	}
}

// ensureInlineSandbox ensures the context has an inline SandboxRef with a SandboxPolicy.
func ensureInlineSandbox(ctx *config.Context) *config.SandboxPolicy {
	if ctx.Sandbox == nil {
		ctx.Sandbox = &config.SandboxRef{Inline: &config.SandboxPolicy{}}
	}
	// Clear disabled flag — user is actively configuring the sandbox
	ctx.Sandbox.Disabled = false
	// Clear profile name — switching to inline config
	ctx.Sandbox.ProfileName = ""
	if ctx.Sandbox.Inline == nil {
		ctx.Sandbox.Inline = &config.SandboxPolicy{}
	}
	return ctx.Sandbox.Inline
}

// ensureProjectSandbox ensures the project override has a non-nil SandboxPolicy.
func ensureProjectSandbox(po *config.ProjectOverride) *config.SandboxPolicy {
	if po.Sandbox == nil {
		po.Sandbox = &config.SandboxPolicy{}
	}
	return po.Sandbox
}

func sandboxAddEditFlag(listName string) string {
	switch listName {
	case "writable_extra":
		return "--add-writable"
	case "denied_extra":
		return "--add-denied"
	case "env_allow":
		return "--add-env-allow"
	case "env_deny":
		return "--add-env-deny"
	default:
		return "--add-readable"
	}
}

func isCustomNamedSandbox(ref *config.SandboxRef) bool {
	return ref != nil && !ref.Disabled && ref.Inline == nil &&
		ref.ProfileName != "" && ref.ProfileName != "default" && ref.ProfileName != "none"
}

func runSandboxAddEntry(
	cmd *cobra.Command,
	global bool,
	contextName, target, listName string,
	envMode, restart, uiBridgeStdin bool,
	targetFlags sessionTargetFlags,
	apply func(*config.SandboxPolicy),
	changeSetMutate func(*session.ChangeSet),
) error {
	var prep *preparedRestart
	return runScopedMutation(cmd.OutOrStdout(), global, contextName, scopedMutation{
		contextMutate: func(ctx *config.Context) error {
			if isCustomNamedSandbox(ctx.Sandbox) {
				return fmt.Errorf("the profile uses the named sandbox %q; add it with: aide sandbox edit %s %s %s",
					ctx.Sandbox.ProfileName, ctx.Sandbox.ProfileName, sandboxAddEditFlag(listName), target)
			}
			apply(ensureInlineSandbox(ctx))
			return nil
		},
		projectMutate: func(po *config.ProjectOverride) error {
			apply(ensureProjectSandbox(po))
			return nil
		},
		preSave: func() error {
			if !restart {
				return nil
			}
			var perr error
			prep, perr = prepareRestartProof(cmd, targetFlags, uiBridgeStdin,
				fmt.Sprintf("Changes: add %s to %s", target, listName))
			return perr
		},
		postGlobalWrite: func() error {
			return executePreparedRestart(cmd, prep)
		},
		postProjectWrite: func(poPath string, existedBefore, wasTrusted bool) error {
			if envMode && prep != nil {
				if existedBefore && !wasTrusted {
					return fmt.Errorf("project config %s is untrusted; run 'aide trust' before using --env --restart", poPath)
				}
				var newlyTrustedPath string
				var newlyTrustedData []byte
				if !existedBefore {
					store := trust.DefaultStore()
					if after, err := store.CheckFile(poPath); err == nil {
						if err := store.Trust(after.Path, after.Contents); err != nil {
							return fmt.Errorf("trusting new project config %s: %w", poPath, err)
						}
						newlyTrustedPath = after.Path
						newlyTrustedData = after.Contents
					}
				}
				if err := executePreparedRestartWithChangeSet(cmd, prep, nil); err != nil {
					if newlyTrustedPath != "" {
						_ = trust.DefaultStore().Untrust(newlyTrustedPath, newlyTrustedData)
					}
					return err
				}
				return nil
			}
			var cs *session.ChangeSet
			if !envMode && prep != nil && (!existedBefore || !wasTrusted) && changeSetMutate != nil {
				cs = mergeRestartChangeSet(prep, changeSetMutate)
			}
			if err := executePreparedRestartWithChangeSet(cmd, prep, cs); err != nil {
				return err
			}
			trustIfNewlyCreatedForRestart(poPath, existedBefore, prep)
			return nil
		},
		successGlobal: func(ctxName string) string {
			return fmt.Sprintf("Added %s to %s for context %q (global)", target, listName, ctxName)
		},
		successProject: func(poPath string) string {
			return fmt.Sprintf("Added %s to %s in project (%s)", target, listName, poPath)
		},
	})
}

func sandboxDenyCmd() *cobra.Command {
	var contextName string
	var global bool
	var envMode, remove bool
	var noAgentGrant bool
	var restart, uiBridgeStdin bool
	var targetFlags sessionTargetFlags
	cmd := &cobra.Command{
		Use:          "deny <path|pattern>",
		Short:        "Add a path to denied_extra (or an env pattern to env_deny with --env), or --remove one (project-level by default)",
		Args:         cobra.ExactArgs(1),
		SilenceUsage: true,
		RunE: func(cmd *cobra.Command, args []string) error {
			target := args[0]
			if err := targetFlags.validate(cmd); err != nil {
				return err
			}
			listName := "denied_extra"
			if envMode {
				listName = "env_deny"
				if !remove {
					if err := validateSandboxEnvDenyArg(target); err != nil {
						return err
					}
				}
			}
			if remove {
				return removeSandboxEntry(cmd, global, contextName, target, listName, envMode, restart, uiBridgeStdin, targetFlags)
			}
			apply := func(sp *config.SandboxPolicy) {
				if envMode {
					sp.EnvDeny = sliceutil.Dedup(append(sp.EnvDeny, target))
				} else {
					sp.DeniedExtra = append(sp.DeniedExtra, target)
				}
			}
			if err := runSandboxAddEntry(cmd, global, contextName, target, listName, envMode, restart, uiBridgeStdin, targetFlags, apply, func(c *session.ChangeSet) {
				c.ExtraDenied = sliceutil.Dedup(append(c.ExtraDenied, target))
			}); err != nil {
				return err
			}
			if !envMode && !noAgentGrant {
				revokeAgentDirectory(cmd.OutOrStdout(), cmd.ErrOrStderr(), global, contextName, target)
			}
			return nil
		},
	}
	cmd.Flags().BoolVar(&global, "global", false, "Apply to user-level config instead of project")
	cmd.Flags().StringVar(&contextName, "context", "", "Target profile name (requires --global)")
	addProfileFlag(cmd, &contextName)
	cmd.Flags().BoolVar(&envMode, "env", false, "deny an environment variable pattern (NAME or PREFIX_*) in env_deny instead of a path")
	cmd.Flags().BoolVar(&remove, "remove", false, "remove the entry from denied_extra (or env_deny with --env) instead of adding it")
	cmd.Flags().BoolVar(&noAgentGrant, "no-agent-grant", false, "skip revoking this path in the agent's own permission store")
	cmd.Flags().BoolVar(&restart, "restart", false, "Hot-restart the matching active aide session after saving")
	cmd.Flags().BoolVar(&uiBridgeStdin, "ui-bridge-stdin", false, "Read ui-bridge.key confirmation proof from stdin (with --restart)")
	targetFlags.register(cmd)
	return cmd
}

func sandboxAllowCmd() *cobra.Command {
	var contextName string
	var global bool
	var write, envMode bool
	var noAgentGrant, remove bool
	var restart, uiBridgeStdin bool
	var targetFlags sessionTargetFlags
	cmd := &cobra.Command{
		Use:          "allow <path|pattern>",
		Short:        "Add a path to readable_extra/writable_extra (or an env pattern to env_allow with --env), or --remove one (project-level by default)",
		Args:         cobra.ExactArgs(1),
		SilenceUsage: true,
		RunE: func(cmd *cobra.Command, args []string) error {
			target := args[0]
			if err := targetFlags.validate(cmd); err != nil {
				return err
			}
			if envMode && write {
				return fmt.Errorf("--write applies to paths and cannot be combined with --env")
			}
			listName := "readable_extra"
			if envMode {
				listName = "env_allow"
				if !remove {
					var cfg *config.Config
					if env, err := cmdEnv(cmd); err == nil {
						cfg = env.Config()
					}
					if err := validateSandboxEnvAllowArg(target, global, cfg); err != nil {
						return err
					}
				}
			} else if write {
				listName = "writable_extra"
			}
			if remove {
				return removeSandboxEntry(cmd, global, contextName, target, listName, envMode, restart, uiBridgeStdin, targetFlags)
			}
			apply := func(sp *config.SandboxPolicy) {
				switch listName {
				case "env_allow":
					sp.EnvAllow = sliceutil.Dedup(append(sp.EnvAllow, target))
				case "writable_extra":
					sp.WritableExtra = append(sp.WritableExtra, target)
				default:
					sp.ReadableExtra = append(sp.ReadableExtra, target)
				}
			}
			if err := runSandboxAddEntry(cmd, global, contextName, target, listName, envMode, restart, uiBridgeStdin, targetFlags, apply, func(c *session.ChangeSet) {
				if write {
					c.ExtraWritable = sliceutil.Dedup(append(c.ExtraWritable, target))
				} else {
					c.ExtraReadable = sliceutil.Dedup(append(c.ExtraReadable, target))
				}
			}); err != nil {
				return err
			}
			if !envMode && !noAgentGrant {
				grantAgentDirectory(cmd.OutOrStdout(), cmd.ErrOrStderr(), global, contextName, target, write)
			}
			return nil
		},
	}
	cmd.Flags().BoolVar(&global, "global", false, "Apply to user-level config instead of project")
	cmd.Flags().StringVar(&contextName, "context", "", "Target profile name (requires --global)")
	addProfileFlag(cmd, &contextName)
	cmd.Flags().BoolVar(&write, "write", false, "add to writable_extra instead of readable_extra")
	cmd.Flags().BoolVar(&envMode, "env", false, "allow an environment variable pattern (NAME or PREFIX_*) in env_allow instead of a path")
	cmd.Flags().BoolVar(&noAgentGrant, "no-agent-grant", false, "skip granting this path in the agent's own permission store")
	cmd.Flags().BoolVar(&remove, "remove", false, "remove the entry from readable_extra (writable_extra with --write, env_allow with --env) instead of adding it")
	cmd.Flags().BoolVar(&restart, "restart", false, "Hot-restart the matching active aide session after saving")
	cmd.Flags().BoolVar(&uiBridgeStdin, "ui-bridge-stdin", false, "Read ui-bridge.key confirmation proof from stdin (with --restart)")
	targetFlags.register(cmd)
	return cmd
}

// removeSandboxEntry removes one exact entry from a profile's own sandbox
// block or the project's (readable_extra, writable_extra, denied_extra,
// env_allow, or env_deny). It changes config only: the agent's permission
// store keeps any granted path, since a broader rule may still grant it.
// A profile using a named sandbox is left alone.
func removeSandboxEntry(cmd *cobra.Command, global bool, contextName, target, listName string, envMode, restart, uiBridgeStdin bool, targetFlags sessionTargetFlags) error {
	editFlag := "--remove-readable"
	switch listName {
	case "writable_extra":
		editFlag = "--remove-writable"
	case "denied_extra":
		editFlag = "--remove-denied"
	case "env_allow":
		editFlag = "--remove-env-allow"
	case "env_deny":
		editFlag = "--remove-env-deny"
	}
	drop := func(sp *config.SandboxPolicy, where string) error {
		var list *[]string
		switch listName {
		case "writable_extra":
			list = &sp.WritableExtra
		case "denied_extra":
			list = &sp.DeniedExtra
		case "env_allow":
			list = &sp.EnvAllow
		case "env_deny":
			list = &sp.EnvDeny
		default:
			list = &sp.ReadableExtra
		}
		if !slices.Contains(*list, target) {
			return fmt.Errorf("%s is not in %s %s", target, where, listName)
		}
		*list = display.RemoveFromSlice(*list, target)
		return nil
	}
	var prep *preparedRestart
	return runScopedMutation(cmd.OutOrStdout(), global, contextName, scopedMutation{
		contextMutate: func(ctx *config.Context) error {
			if isCustomNamedSandbox(ctx.Sandbox) {
				return fmt.Errorf("the profile uses the named sandbox %q; remove it with: aide sandbox edit %s %s %s",
					ctx.Sandbox.ProfileName, ctx.Sandbox.ProfileName, editFlag, target)
			}
			if ctx.Sandbox == nil || ctx.Sandbox.Inline == nil {
				return fmt.Errorf("%s is not in the profile's %s", target, listName)
			}
			return drop(ctx.Sandbox.Inline, "the profile's")
		},
		projectMutate: func(po *config.ProjectOverride) error {
			if po.Sandbox == nil {
				return fmt.Errorf("%s is not in the project's %s", target, listName)
			}
			return drop(po.Sandbox, "the project's")
		},
		preSave: func() error {
			if !restart {
				return nil
			}
			var perr error
			prep, perr = prepareRestartProof(cmd, targetFlags, uiBridgeStdin,
				fmt.Sprintf("Changes: remove %s from %s", target, listName))
			return perr
		},
		postGlobalWrite: func() error {
			return executePreparedRestart(cmd, prep)
		},
		postProjectWrite: func(poPath string, existedBefore, wasTrusted bool) error {
			if envMode && prep != nil && existedBefore && !wasTrusted {
				return fmt.Errorf("project config %s is untrusted; run 'aide trust' before using --env --restart", poPath)
			}
			return executePreparedRestart(cmd, prep)
		},
		successGlobal: func(ctxName string) string {
			return fmt.Sprintf("Removed %s from %s for context %q (global)", target, listName, ctxName)
		},
		successProject: func(poPath string) string {
			return fmt.Sprintf("Removed %s from %s in project (%s)", target, listName, poPath)
		},
	})
}

func sandboxResetCmd() *cobra.Command {
	var contextName string
	var global bool
	cmd := &cobra.Command{
		Use:          "reset",
		Short:        "Reset sandbox to defaults (project-level by default)",
		SilenceUsage: true,
		RunE: func(cmd *cobra.Command, _ []string) error {
			return runScopedMutation(cmd.OutOrStdout(), global, contextName, scopedMutation{
				contextMutate: func(ctx *config.Context) error { ctx.Sandbox = nil; return nil },
				projectMutate: func(po *config.ProjectOverride) error { po.Sandbox = nil; return nil },
				successGlobal: func(ctxName string) string {
					return fmt.Sprintf("Reset sandbox to defaults for context %q (global)", ctxName)
				},
				successProject: func(poPath string) string {
					return fmt.Sprintf("Reset sandbox to defaults in project (%s)", poPath)
				},
			})
		},
	}
	cmd.Flags().BoolVar(&global, "global", false, "Apply to user-level config instead of project")
	cmd.Flags().StringVar(&contextName, "context", "", "Target profile name (requires --global)")
	addProfileFlag(cmd, &contextName)
	return cmd
}

func sandboxPortsCmd() *cobra.Command {
	var contextName string
	var global bool
	cmd := &cobra.Command{
		Use:          "ports <port1> [port2] ...",
		Short:        "Set allowed network ports for a sandbox (project-level by default)",
		Args:         cobra.MinimumNArgs(1),
		SilenceUsage: true,
		RunE: func(cmd *cobra.Command, args []string) error {
			var ports []int
			for _, arg := range args {
				p, err := strconv.Atoi(arg)
				if err != nil {
					return fmt.Errorf("invalid port %q: %w", arg, err)
				}
				if p < 1 || p > 65535 {
					return fmt.Errorf("port %d out of range (must be 1-65535)", p)
				}
				ports = append(ports, p)
			}
			return runScopedMutation(cmd.OutOrStdout(), global, contextName, scopedMutation{
				contextMutate: func(ctx *config.Context) error {
					ensureInlineSandbox(ctx).Network = &config.NetworkPolicy{Mode: "outbound", AllowPorts: ports}
					return nil
				},
				projectMutate: func(po *config.ProjectOverride) error {
					sp := ensureProjectSandbox(po)
					if sp.Network == nil {
						sp.Network = &config.NetworkPolicy{Mode: "outbound"}
					}
					sp.Network.AllowPorts = ports
					return nil
				},
				successGlobal: func(ctxName string) string {
					return fmt.Sprintf("Set allowed ports to %v for context %q (global)", ports, ctxName)
				},
				successProject: func(poPath string) string {
					return fmt.Sprintf("Set allowed ports to %v in project (%s)", ports, poPath)
				},
			})
		},
	}
	cmd.Flags().BoolVar(&global, "global", false, "Apply to user-level config instead of project")
	cmd.Flags().StringVar(&contextName, "context", "", "Target profile name (requires --global)")
	addProfileFlag(cmd, &contextName)
	return cmd
}

type sandboxGuardEntry struct {
	Name        string `json:"name"`
	Type        string `json:"type"`
	Active      bool   `json:"active"`
	Description string `json:"description"`
}

func sandboxGuardsCmd() *cobra.Command {
	var contextName string
	var withCaps, withoutCaps []string
	cmd := &cobra.Command{
		Use:          "guards",
		Short:        "List all guards with type, status, and description",
		SilenceUsage: true,
		RunE: func(cmd *cobra.Command, _ []string) error {
			out := cmd.OutOrStdout()

			// Resolve the active set from the current context config
			var activeNames []string
			cfg, ctxName, ctx, err := resolveContextForMutation(contextName)
			if err == nil {
				_ = ctxName
				var sandboxCfg *config.SandboxPolicy
				if ctx.Sandbox != nil && !ctx.Sandbox.Disabled {
					if ctx.Sandbox.Inline != nil {
						sandboxCfg = ctx.Sandbox.Inline
					} else if ctx.Sandbox.ProfileName != "" {
						if sp, ok := cfg.Sandboxes[ctx.Sandbox.ProfileName]; ok {
							sandboxCfg = &sp
						}
					}
				}

				// Resolve capabilities and merge into sandbox config
				capNames := sandbox.MergeCapNames(ctx.Capabilities, withCaps, withoutCaps)
				_, capOverrides, capErr := sandbox.ResolveCapabilities(capNames, cfg)
				if capErr == nil {
					sandbox.ApplyOverrides(&sandboxCfg, capOverrides)
				}

				activeNames = sandbox.EffectiveGuards(sandboxCfg)
			} else {
				// Fall back to defaults if config cannot be loaded
				activeNames = guards.DefaultGuardNames()
			}

			activeSet := make(map[string]bool, len(activeNames))
			for _, n := range activeNames {
				activeSet[n] = true
			}

			allGuards := guards.AllGuards() // after loading config, which registers custom guards
			entries := make([]sandboxGuardEntry, 0, len(allGuards))
			for _, g := range allGuards {
				entries = append(entries, sandboxGuardEntry{
					Name:        g.Name(),
					Type:        g.Type(),
					Active:      activeSet[g.Name()],
					Description: g.Description(),
				})
			}

			format, ferr := output.FromCmd(cmd)
			if ferr != nil {
				return ferr
			}
			return output.Emit(out, format, entries, func(w io.Writer) error {
				fmt.Fprintf(w, "%-20s %-12s %-10s %s\n", "GUARD", "TYPE", "STATUS", "DESCRIPTION")
				for _, e := range entries {
					status := "inactive"
					if e.Active {
						status = "active"
					}
					fmt.Fprintf(w, "%-20s %-12s %-10s %s\n", e.Name, e.Type, status, e.Description)
				}
				return nil
			})
		},
	}
	cmd.Flags().StringVar(&contextName, "context", "", "target profile name")
	addProfileFlag(cmd, &contextName)
	cmd.Flags().StringSliceVar(&withCaps, "with", nil, "additional capabilities to enable")
	cmd.Flags().StringSliceVar(&withoutCaps, "without", nil, "capabilities to disable")
	return cmd
}

func sandboxGuardCmd() *cobra.Command {
	var contextName string
	var global bool
	cmd := &cobra.Command{
		Use:          "guard <name>",
		Short:        "Enable an additional guard for a sandbox (project-level by default)",
		Args:         cobra.ExactArgs(1),
		SilenceUsage: true,
		RunE: func(cmd *cobra.Command, args []string) error {
			name := args[0]
			if err := validateContextScope(global, contextName); err != nil {
				return err
			}
			if global {
				cfg, ctxName, ctx, err := resolveContextForMutation(contextName)
				if err != nil {
					return err
				}
				// Reject named profile references — user must edit the profile directly
				if ctx.Sandbox != nil && !ctx.Sandbox.Disabled && ctx.Sandbox.Inline == nil && ctx.Sandbox.ProfileName != "" {
					return fmt.Errorf("context %q uses a named sandbox profile %q; modify the profile directly", ctxName, ctx.Sandbox.ProfileName)
				}
				sp := ensureInlineSandbox(&ctx)
				r := sandbox.EnableGuard(sp, name)
				for _, w := range r.Warnings {
					fmt.Fprintf(cmd.ErrOrStderr(), "warning: %s\n", w)
				}
				if !r.OK() {
					return fmt.Errorf("%s", r.Errors[0])
				}
				cfg.Contexts[ctxName] = ctx
				if err := saveConfigWithMigrationPrompt(cmd, cfg); err != nil {
					return fmt.Errorf("writing config: %w", err)
				}
				if len(r.Warnings) > 0 {
					return nil
				}
				fmt.Fprintf(cmd.OutOrStdout(), "Guard %q enabled for context %q (global)\n", name, ctxName)
				return nil
			}
			_, po, poPath, err := resolveProjectOverrideForMutation(false)
			if err != nil {
				return err
			}
			sp := ensureProjectSandbox(po)
			r := sandbox.EnableGuard(sp, name)
			for _, w := range r.Warnings {
				fmt.Fprintf(cmd.ErrOrStderr(), "warning: %s\n", w)
			}
			if !r.OK() {
				return fmt.Errorf("%s", r.Errors[0])
			}
			if err := config.WriteProjectOverrideWithTrust(poPath, po, trust.DefaultStore()); err != nil {
				return fmt.Errorf("writing project config: %w", err)
			}
			if len(r.Warnings) > 0 {
				return nil
			}
			fmt.Fprintf(cmd.OutOrStdout(), "Guard %q enabled in project (%s)\n", name, poPath)
			return nil
		},
	}
	cmd.Flags().BoolVar(&global, "global", false, "Apply to user-level config instead of project")
	cmd.Flags().StringVar(&contextName, "context", "", "Target profile name (requires --global)")
	addProfileFlag(cmd, &contextName)
	return cmd
}

func sandboxUnguardCmd() *cobra.Command {
	var contextName string
	var global bool
	cmd := &cobra.Command{
		Use:          "unguard <name>",
		Short:        "Disable a guard for a sandbox (project-level by default)",
		Args:         cobra.ExactArgs(1),
		SilenceUsage: true,
		RunE: func(cmd *cobra.Command, args []string) error {
			name := args[0]
			if err := validateContextScope(global, contextName); err != nil {
				return err
			}
			if global {
				cfg, ctxName, ctx, err := resolveContextForMutation(contextName)
				if err != nil {
					return err
				}
				// Reject named profile references — user must edit the profile directly
				if ctx.Sandbox != nil && !ctx.Sandbox.Disabled && ctx.Sandbox.Inline == nil && ctx.Sandbox.ProfileName != "" {
					return fmt.Errorf("context %q uses a named sandbox profile %q; modify the profile directly", ctxName, ctx.Sandbox.ProfileName)
				}
				sp := ensureInlineSandbox(&ctx)
				r := sandbox.DisableGuard(sp, name)
				for _, w := range r.Warnings {
					fmt.Fprintf(cmd.ErrOrStderr(), "warning: %s\n", w)
				}
				if !r.OK() {
					return fmt.Errorf("%s", r.Errors[0])
				}
				cfg.Contexts[ctxName] = ctx
				if err := saveConfigWithMigrationPrompt(cmd, cfg); err != nil {
					return fmt.Errorf("writing config: %w", err)
				}
				if len(r.Warnings) > 0 {
					return nil
				}
				fmt.Fprintf(cmd.OutOrStdout(), "Guard %q disabled for context %q (global)\n", name, ctxName)
				return nil
			}
			_, po, poPath, err := resolveProjectOverrideForMutation(false)
			if err != nil {
				return err
			}
			sp := ensureProjectSandbox(po)
			r := sandbox.DisableGuard(sp, name)
			for _, w := range r.Warnings {
				fmt.Fprintf(cmd.ErrOrStderr(), "warning: %s\n", w)
			}
			if !r.OK() {
				return fmt.Errorf("%s", r.Errors[0])
			}
			if err := config.WriteProjectOverrideWithTrust(poPath, po, trust.DefaultStore()); err != nil {
				return fmt.Errorf("writing project config: %w", err)
			}
			if len(r.Warnings) > 0 {
				return nil
			}
			fmt.Fprintf(cmd.OutOrStdout(), "Guard %q disabled in project (%s)\n", name, poPath)
			return nil
		},
	}
	cmd.Flags().BoolVar(&global, "global", false, "Apply to user-level config instead of project")
	cmd.Flags().StringVar(&contextName, "context", "", "Target profile name (requires --global)")
	addProfileFlag(cmd, &contextName)
	return cmd
}

type sandboxTypeEntry struct {
	Type        string `json:"type"`
	DefaultOn   bool   `json:"default_on"`
	Description string `json:"description"`
}

func sandboxTypesCmd() *cobra.Command {
	return &cobra.Command{
		Use:          "types",
		Short:        "List built-in guard types with their default state and description",
		SilenceUsage: true,
		RunE: func(cmd *cobra.Command, _ []string) error {
			out := cmd.OutOrStdout()
			entries := []sandboxTypeEntry{
				{Type: "always", DefaultOn: true, Description: "Always active; cannot be disabled"},
				{Type: "default", DefaultOn: true, Description: "Active by default; can be disabled with unguard"},
				{Type: "opt-in", DefaultOn: false, Description: "Inactive by default; enable with guard"},
			}
			format, ferr := output.FromCmd(cmd)
			if ferr != nil {
				return ferr
			}
			return output.Emit(out, format, entries, func(w io.Writer) error {
				fmt.Fprintf(w, "%-12s %-10s %s\n", "TYPE", "STATE", "DESCRIPTION")
				for _, e := range entries {
					state := "off"
					if e.DefaultOn {
						state = "on"
					}
					fmt.Fprintf(w, "%-12s %-10s %s\n", e.Type, state, e.Description)
				}
				return nil
			})
		},
	}
}
