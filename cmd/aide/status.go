// Package main provides the aide CLI commands.
package main

import (
	"bufio"
	"context"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"

	tea "charm.land/bubbletea/v2"
	"filippo.io/age/plugin"
	"github.com/jskswamy/aide/internal/config"
	"github.com/jskswamy/aide/internal/doctor"
	"github.com/jskswamy/aide/internal/fsutil"
	"github.com/jskswamy/aide/internal/launcher"
	"github.com/jskswamy/aide/internal/output"
	"github.com/jskswamy/aide/internal/secrets"
	"github.com/jskswamy/aide/internal/status"
	"github.com/jskswamy/aide/internal/tui"
	"github.com/jskswamy/aide/internal/tui/dashboard"
	"github.com/jskswamy/aide/internal/tui/statusview"
	"github.com/jskswamy/aide/internal/ui"
	"github.com/spf13/cobra"
	"golang.org/x/term"
)

func initCmd() *cobra.Command {
	var force bool
	var useUI bool

	cmd := &cobra.Command{
		Use:          "init",
		Short:        "Initialize aide configuration",
		SilenceUsage: true,
		RunE: func(cmd *cobra.Command, _ []string) error {
			if useUI {
				return runStandaloneDashboard(cmd, dashboard.RouteProfileOverview, true, force, "")
			}
			out := cmd.OutOrStdout()
			configPath := config.FilePath()
			configDir := config.Dir()
			if configPath == "" || configDir == "" {
				return fmt.Errorf("cannot resolve aide config/secrets directory: set HOME or XDG_CONFIG_HOME")
			}
			homeDir, _ := os.UserHomeDir()
			stateDir := fsutil.StateDir(homeDir)

			// Check existing config across all split files (not just config.yaml).
			hasExisting := config.HasConfigFiles(configDir)
			if hasExisting && !force {
				cwd, _ := os.Getwd()
				if loaded, loadErr := config.Load(configDir, cwd); loadErr == nil {
					if loaded.LegacyMonolithic {
						return fmt.Errorf("existing config uses legacy single-file layout in %s\nRun 'aide config migrate --write' to migrate, or use --force to back up and overwrite", configDir)
					}
					if loaded.NeedsGatewayMigration {
						return fmt.Errorf("existing config needs gateway migration in %s\nRun 'aide config migrate --write' to migrate, or use --force to back up and overwrite", configDir)
					}
				}
				return fmt.Errorf("config already exists in %s\nUse --force to overwrite (creates full backup in %s)", configDir, filepath.Join(stateDir, "backups"))
			}

			fmt.Fprintln(out, "Welcome to aide! Let's set up your configuration.")
			fmt.Fprintln(out)

			reader := bufio.NewReader(cmd.InOrStdin())

			// Detect agents on PATH
			result := launcher.ScanAgents(exec.LookPath)
			var agentName string

			if len(result.Found) > 0 {
				// Collect and sort found agent names
				var foundNames []string
				for name := range result.Found {
					foundNames = append(foundNames, name)
				}
				sort.Strings(foundNames)

				fmt.Fprintf(out, "Detected agents on PATH: %s\n", strings.Join(foundNames, ", "))

				// Pick default: prefer "claude" if found, otherwise first alphabetically
				defaultAgent := config.DefaultAgentCandidate(foundNames)

				fmt.Fprintf(out, "Primary agent (default: %s): ", defaultAgent)
				input, err := reader.ReadString('\n')
				if err != nil {
					return fmt.Errorf("reading agent name: %w", err)
				}
				agentName = strings.TrimSpace(input)
				if agentName == "" {
					agentName = defaultAgent
				}
			} else {
				fmt.Fprint(out, "Agent binary name: ")
				input, err := reader.ReadString('\n')
				if err != nil {
					return fmt.Errorf("reading agent name: %w", err)
				}
				agentName = strings.TrimSpace(input)
				if agentName == "" {
					return fmt.Errorf("agent name cannot be empty")
				}
				if !launcher.IsKnownAgent(agentName) {
					return fmt.Errorf(
						"unknown agent %q.\n\nSupported agents: %s",
						agentName, strings.Join(launcher.KnownAgents, ", "),
					)
				}
			}

			fmt.Fprintln(out)

			var secretsName string

			// Secrets setup (optional)
			fmt.Fprint(out, "Set up secrets? (y/N): ")
			answer, err := reader.ReadString('\n')
			if err != nil {
				return fmt.Errorf("reading response: %w", err)
			}
			answer = strings.TrimSpace(strings.ToLower(answer))

			if answer == "y" || answer == "yes" {
				fmt.Fprint(out, "Secrets file name (default: default): ")
				secretsInput, err := reader.ReadString('\n')
				if err != nil {
					return fmt.Errorf("reading secrets name: %w", err)
				}
				secretsName = strings.TrimSpace(secretsInput)
				if secretsName == "" {
					secretsName = "default"
				}

				ageKey, err := secrets.ResolveRecipient("", reader, out, isInputTTY(cmd), false)
				if err != nil {
					return err
				}

				// Create the secrets file
				secretsDir := config.SecretsDir()
				if err := createSecretStoreInteractive(cmd, secretsName, secretsDir, ageKey); err != nil {
					return fmt.Errorf("creating secrets: %w", err)
				}
				fmt.Fprintf(out, "Created secrets/%s.enc.yaml\n", secretsName)
			}

			// Ensure config directory exists
			if err := os.MkdirAll(configDir, 0o750); err != nil {
				return fmt.Errorf("creating config directory: %w", err)
			}

			// Defer full-directory backup until after all prompts succeed.
			if force && hasExisting {
				backupDir, backedUp, err := config.BackupConfigDir(configDir, stateDir, time.Now())
				if err != nil {
					return fmt.Errorf("backing up existing config: %w", err)
				}
				if len(backedUp) > 0 {
					fmt.Fprintf(out, "\nBacked up %d config file(s) to %s\n", len(backedUp), backupDir)
					rmCmd := doctor.ShellJoin([]string{
						"rm", "-f",
						filepath.Join(configDir, "config.yaml"),
						filepath.Join(configDir, "sandbox.yaml"),
						filepath.Join(configDir, "provisioning.yaml"),
						filepath.Join(configDir, "profiles", "default.yaml"),
					})
					cpCmd := doctor.ShellJoin([]string{"cp", "-R", backupDir + "/.", configDir + "/"})
					fmt.Fprintf(out, "To restore (preserves secrets/ and *.bak files): %s && %s\n", rmCmd, cpCmd)
				}
			}

			defaultCtx := config.Context{Agent: agentName}
			if secretsName != "" {
				defaultCtx.Secret = secretsName
			}
			agentsMap := make(map[string]config.AgentDef, len(result.Found))
			for name := range result.Found {
				agentsMap[name] = config.AgentDef{Binary: name}
			}
			if len(agentsMap) == 0 {
				agentsMap[agentName] = config.AgentDef{Binary: agentName}
			}
			cfg := &config.Config{
				ProfileSchema:  true,
				DefaultContext: "default",
				Agents:         agentsMap,
				Contexts: map[string]config.Context{
					"default": defaultCtx,
				},
			}
			if err := saveConfigWithMigrationPrompt(cmd, cfg); err != nil {
				return fmt.Errorf("writing config: %w", err)
			}

			// Show generated config
			profilePath := filepath.Join(filepath.Dir(configPath), "profiles", "default.yaml")
			fmt.Fprintln(out)
			fmt.Fprintf(out, "Created %s and %s\n", configPath, profilePath)

			// Next steps
			fmt.Fprintln(out)
			fmt.Fprintln(out, "Next steps:")
			fmt.Fprintf(out, "  aide                     Launch %s\n", agentName)
			fmt.Fprintln(out, "  aide profile bind <name> Attach this folder to an existing profile")
			fmt.Fprintln(out, "  aide secrets create      Set up encrypted secrets")
			fmt.Fprintln(out, "  aide agents add <name>   Register another agent")

			return nil
		},
	}

	cmd.Flags().BoolVar(&force, "force", false, "Overwrite existing config (creates full backup in state directory)")
	cmd.Flags().BoolVar(&useUI, "ui", false, "Launch the interactive onboarding wizard TUI")

	return cmd
}

// Test seams for interactive TTY detection and TUI dispatch.
var (
	isReaderFileTTY = func(r io.Reader) bool {
		f, ok := r.(*os.File)
		return ok && isInteractiveTerminal(f)
	}
	isWriterFileTTY = func(w io.Writer) bool {
		f, ok := w.(*os.File)
		return ok && isInteractiveTerminal(f)
	}
	runStatusTUI = defaultRunStatusTUI
)

// shouldRunInteractiveTUI reports whether a command should launch its
// interactive TUI given explicit --ui / --no-ui flags, output format, TTY
// availability, and environment suppressors (AIDE_SANDBOX, CI, TERM=dumb).
func shouldRunInteractiveTUI(cmd *cobra.Command, forceUI, noUI bool, format output.Format) (bool, error) {
	if forceUI && noUI {
		return false, fmt.Errorf("--ui and --no-ui are mutually exclusive")
	}
	if format != output.Human {
		if forceUI {
			return false, fmt.Errorf("--ui cannot be combined with --format %s", format)
		}
		return false, nil
	}
	ttyOK := isReaderFileTTY(cmd.InOrStdin()) && isWriterFileTTY(cmd.OutOrStdout())
	if forceUI {
		if !ttyOK {
			return false, fmt.Errorf("%s --ui requires an interactive terminal (TTY)", cmd.CommandPath())
		}
		return true, nil
	}
	if noUI || !ttyOK || os.Getenv("AIDE_SANDBOX") == "on" || os.Getenv("CI") != "" || os.Getenv("TERM") == "dumb" {
		return false, nil
	}
	return true, nil
}

func staticThemeForWriter(w io.Writer) tui.Theme {
	if os.Getenv("NO_COLOR") != "" || (!isWriterFileTTY(w) && os.Getenv("CLICOLOR_FORCE") == "") {
		noColor := true
		return tui.NewTheme(tui.ThemeOptions{NoColor: &noColor})
	}
	return tui.DefaultTheme()
}

func terminalWidth(w io.Writer) int {
	if f, ok := w.(*os.File); ok {
		if width, _, err := term.GetSize(int(f.Fd())); err == nil && width > 0 {
			return width
		}
	}
	return 80
}

func buildStatusSnapshotForCmd(cmd *cobra.Command, sf *selectionFlags, resolveSecrets bool) (*status.Snapshot, error) {
	return buildStatusSnapshot(cmd, sf, resolveSecrets, nil, true)
}

func buildStatusSnapshotWithUI(cmd *cobra.Command, sf *selectionFlags, clientUI *plugin.ClientUI) (*status.Snapshot, error) {
	return buildStatusSnapshot(cmd, sf, true, clientUI, false)
}

func buildStatusSnapshot(cmd *cobra.Command, sf *selectionFlags, resolveSecrets bool, clientUI *plugin.ClientUI, wrapLoadErr bool) (*status.Snapshot, error) {
	env, loadErr := cmdEnv(cmd)
	inputs, err := sf.inputs(cmd)
	if err != nil {
		return nil, err
	}
	homeDir, _ := os.UserHomeDir()
	opts := launcher.SnapshotOptions{
		ConfigErr: loadErr,
		CWD:       env.CWD(),
		HomeDir:   homeDir,
		ConfigDir: config.Dir(),
		StateDir:  fsutil.StateDir(homeDir),
		Profile:   sf.profile,
		Inputs:    inputs,
	}
	if loadErr == nil {
		opts.Config = env.Config()
	}

	snap, err := launcher.BuildStatusSnapshot(opts)
	if err != nil {
		if wrapLoadErr && loadErr != nil {
			return nil, fmt.Errorf("loading config: %w", loadErr)
		}
		return nil, err
	}
	if !resolveSecrets || snap.SecretStore == "" || snap.DegradedFromEnv {
		return snap, nil
	}

	filePath := config.ResolveSecretPath(snap.SecretStore)
	var raw map[string][]byte
	var decErr error
	if clientUI != nil {
		raw, decErr = secrets.DecryptSecretsWithUI(filePath, clientUI)
	} else {
		decErr = runSecretActionWithCmd(cmd, "Unlocking Secrets", func(ui *plugin.ClientUI) error {
			var lerr error
			raw, lerr = secrets.DecryptSecretsWithUI(filePath, ui)
			return lerr
		})
	}
	if decErr != nil {
		if clientUI != nil {
			return nil, decErr
		}
		return snap, nil
	}
	defer secrets.ClearMapValues(raw)
	if len(raw) == 0 {
		return snap, nil
	}

	tmp := make(map[string]string, len(raw))
	defer clear(tmp)
	for k, v := range raw {
		tmp[k] = string(v)
	}
	opts.ResolvedSecrets = tmp
	resolvedSnap, rerr := launcher.BuildStatusSnapshot(opts)
	if rerr != nil {
		if clientUI != nil {
			return nil, rerr
		}
		return snap, nil
	}
	return resolvedSnap, nil
}

func whichCmd() *cobra.Command {
	var sf selectionFlags
	var verbose bool
	cmd := &cobra.Command{
		Use:          "which",
		Short:        "Show which profile matches the current directory",
		SilenceUsage: true,
		RunE: func(cmd *cobra.Command, _ []string) error {
			resolve, _ := cmd.Flags().GetBool("resolve")
			out := cmd.OutOrStdout()
			format, ferr := output.FromCmd(cmd)
			if ferr != nil {
				return ferr
			}

			snap, err := buildStatusSnapshotForCmd(cmd, &sf, resolve)
			if err != nil {
				return err
			}

			return output.Emit(out, format, snap.ToBannerData(), func(w io.Writer) error {
				theme := staticThemeForWriter(w)
				width := terminalWidth(w)
				if resolve || verbose {
					return statusview.RenderStatic(w, snap, theme, width)
				}
				return statusview.RenderCompact(w, snap, theme, width)
			})
		},
	}
	sf.register(cmd, agentFlagUsage)
	cmd.Flags().BoolVarP(&verbose, "verbose", "v", false, "Show detailed status breakdown")
	return cmd
}

const agentFlagUsage = "Report as if launched with --agent (agent and profile directory)"

func useCmd() *cobra.Command {
	var matchPattern string
	var contextName string
	var secretFlag string
	var sandboxProfile string

	cmd := &cobra.Command{
		Use:    "use [agent-name]",
		Short:  "Bind current directory to an agent or profile",
		Hidden: true,
		Long: `Bind current directory (or a glob pattern) to an agent or profile in global config.

Examples:
  aide use claude                       # Bind CWD to claude
  aide use claude --match "~/work/*"    # Bind a glob pattern
  aide use claude --secret personal     # Also set secret
  aide use claude --sandbox strict      # Use a named sandbox profile`,
		SilenceUsage: true,
		Args:         cobra.MaximumNArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			fmt.Fprintln(cmd.ErrOrStderr(), "aide use is deprecated; use 'aide profile bind' to attach a folder to a profile, or 'aide project set --agent <name>' to set this repository's agent")
			agentName := ""
			if len(args) > 0 {
				agentName = args[0]
			}

			if agentName == "" && contextName == "" {
				return fmt.Errorf("either an agent name or --profile is required")
			}

			env, _ := cmdEnv(cmd)
			cwd := env.CWD()
			if cwd == "" {
				return fmt.Errorf("getting working directory")
			}

			matchPath := cwd
			if matchPattern != "" {
				matchPath = matchPattern
			}

			cfg := env.Config()
			if cfg.Agents == nil {
				cfg.Agents = make(map[string]config.AgentDef)
			}
			if cfg.Contexts == nil {
				cfg.Contexts = make(map[string]config.Context)
			}

			out := cmd.OutOrStdout()
			newRule := config.MatchRule{Path: matchPath}

			if contextName != "" {
				ctx, ok := cfg.Contexts[contextName]
				if !ok {
					return fmt.Errorf("profile %q not found in config", contextName)
				}
				ctx.Match = append(ctx.Match, newRule)
				if secretFlag != "" {
					ctx.Secret = secretFlag
					resolvedPath := config.ResolveSecretPath(ctx.Secret)
					if _, err := os.Stat(resolvedPath); os.IsNotExist(err) {
						fmt.Fprintf(out, "Warning: secret %q does not exist yet.\n", ctx.Secret)
						fmt.Fprintf(out, "Create it with: aide secrets create %s --age-key <key>\n\n", secretFlag)
					}
				}
				cfg.Contexts[contextName] = ctx

				if err := saveConfigWithMigrationPrompt(cmd, cfg); err != nil {
					return fmt.Errorf("writing config: %w", err)
				}

				fmt.Fprintf(out, "Added match rule to profile %q:\n", contextName)
				fmt.Fprintf(out, "  path: %s\n", matchPath)
				if secretFlag != "" {
					fmt.Fprintf(out, "  secret: %s\n", secretFlag)
				}
				return nil
			}

			// Accept agent if: known, already in config, or resolvable on PATH
			_, inConfig := cfg.Agents[agentName]
			if !launcher.IsKnownAgent(agentName) && !inConfig {
				if _, lookErr := exec.LookPath(agentName); lookErr != nil {
					return fmt.Errorf(
						"unknown agent %q (not in known agents, config, or PATH).\n\n"+
							"Register it first: aide agents add %s --binary /path/to/binary\n"+
							"Known agents: %s",
						agentName, agentName, strings.Join(launcher.KnownAgents, ", "),
					)
				}
			}

			ctxName := filepath.Base(cwd)
			ctx, exists := cfg.Contexts[ctxName]
			if !exists {
				ctx = config.Context{
					Agent: agentName,
					Match: []config.MatchRule{newRule},
				}
			} else {
				ctx.Agent = agentName
				found := false
				for _, r := range ctx.Match {
					if r.Path == matchPath {
						found = true
						break
					}
				}
				if !found {
					ctx.Match = append(ctx.Match, newRule)
				}
			}

			if secretFlag != "" {
				ctx.Secret = secretFlag
				// Validate secrets file exists
				resolvedPath := config.ResolveSecretPath(ctx.Secret)
				if _, err := os.Stat(resolvedPath); os.IsNotExist(err) {
					fmt.Fprintf(out, "Warning: secret %q does not exist yet.\n", ctx.Secret)
					fmt.Fprintf(out, "Create it with: aide secrets create %s --age-key <key>\n\n", secretFlag)
				}
			}
			if sandboxProfile != "" {
				if sandboxProfile == "false" || sandboxProfile == "none" {
					ctx.Sandbox = &config.SandboxRef{Disabled: sandboxProfile == "false", ProfileName: ""}
					if sandboxProfile == "none" {
						ctx.Sandbox = &config.SandboxRef{ProfileName: "none"}
					}
				} else {
					ctx.Sandbox = &config.SandboxRef{ProfileName: sandboxProfile}
				}
			}
			cfg.Contexts[ctxName] = ctx

			if _, ok := cfg.Agents[agentName]; !ok {
				cfg.Agents[agentName] = config.AgentDef{Binary: agentName}
			}

			if cfg.DefaultContext == "" {
				cfg.DefaultContext = config.DefaultProfileName
			}

			if err := saveConfigWithMigrationPrompt(cmd, cfg); err != nil {
				return fmt.Errorf("writing config: %w", err)
			}

			if exists {
				fmt.Fprintf(out, "Updated profile %q:\n", ctxName)
			} else {
				fmt.Fprintf(out, "Created profile %q:\n", ctxName)
			}
			fmt.Fprintf(out, "  agent: %s\n", agentName)
			fmt.Fprintf(out, "  match: %s\n", matchPath)
			if secretFlag != "" {
				fmt.Fprintf(out, "  secret: %s\n", secretFlag)
			}
			return nil
		},
	}

	cmd.Flags().StringVar(&matchPattern, "match", "", "Glob pattern to match instead of CWD")
	cmd.Flags().StringVar(&contextName, "context", "", "Add match rule to an existing profile")
	addProfileFlag(cmd, &contextName)
	cmd.Flags().StringVar(&secretFlag, "secret", "", "Secret name (e.g. work)")
	cmd.Flags().StringVar(&sandboxProfile, "sandbox", "", "Sandbox profile name (e.g. strict, none, default)")
	return cmd
}

func setupCmd() *cobra.Command {
	return &cobra.Command{
		Use:          "setup",
		Short:        "Deprecated: use 'aide profile bind' or 'aide profile create'",
		Hidden:       true,
		SilenceUsage: true,
		RunE: func(cmd *cobra.Command, _ []string) error {
			if inFile, inOK := cmd.InOrStdin().(*os.File); inOK {
				if outFile, outOK := cmd.OutOrStdout().(*os.File); outOK && isInteractiveTerminal(inFile) && isInteractiveTerminal(outFile) {
					return runStandaloneDashboard(cmd, dashboard.RouteProfileOverview, true, false, "")
				}
			}
			fmt.Fprintln(cmd.ErrOrStderr(), "aide setup is deprecated; use 'aide profile bind' to attach a folder to an existing profile or 'aide profile create' to create a new one")
			env, err := cmdEnv(cmd)
			if err != nil {
				return err
			}
			cfg := env.Config()
			hasConfiguredProfiles := len(cfg.Contexts) > 0 && (len(cfg.Contexts) != 1 || !cfg.SynthesizedDefault)
			var target *cobra.Command
			if hasConfiguredProfiles {
				target = contextBindCmd()
			} else {
				target = contextCreateCmd()
			}
			target.SetIn(cmd.InOrStdin())
			target.SetOut(cmd.OutOrStdout())
			target.SetErr(cmd.ErrOrStderr())
			target.SetArgs([]string{})
			return target.Execute()
		},
	}
}

type statusCapEntry struct {
	Name     string   `json:"name"`
	Extends  []string `json:"extends,omitempty"`
	Readable []string `json:"readable,omitempty"`
	Writable []string `json:"writable,omitempty"`
	Deny     []string `json:"deny,omitempty"`
	EnvAllow []string `json:"env_allow,omitempty"`
}

type statusResult struct {
	Context             string           `json:"context"`
	Agent               string           `json:"agent"`
	AgentPath           string           `json:"agent_path,omitempty"`
	Matched             string           `json:"matched,omitempty"`
	Secret              string           `json:"secret,omitempty"`
	SecretKeyCount      int              `json:"secret_key_count,omitempty"`
	Capabilities        []statusCapEntry `json:"capabilities,omitempty"`
	NeverAllow          []string         `json:"never_allow,omitempty"`
	CredentialWarnings  []string         `json:"credential_warnings,omitempty"`
	CompositionWarnings []string         `json:"composition_warnings,omitempty"`
	Network             string           `json:"network"`
	SandboxTier         string           `json:"sandbox_tier"`
	SandboxGuardCount   int              `json:"sandbox_guard_count"`
	AutoApprove         bool             `json:"auto_approve"`
	// Credentials names the bindings a launch injects (never values).
	Credentials     []ui.CredentialInfo `json:"credentials,omitempty"`
	GatewayChoices  []ui.CredentialInfo `json:"gateway_choices,omitempty"`
	AuthMode        string              `json:"auth_mode,omitempty"`
	CredentialError string              `json:"credential_error,omitempty"`
	// Selection sources and the selected credential names (never
	// values); see ui.BannerData.
	ProfileSource       string   `json:"profile_source,omitempty"`
	HarnessSource       string   `json:"agent_source,omitempty"`
	CredentialSource    string   `json:"credential_source,omitempty"`
	CredentialSelection []string `json:"credential_selection,omitempty"`
	Notices             []string `json:"notices,omitempty"`
	// ProjectTrust lists each untrusted or denied .aide.yaml (it
	// contributes nothing); InheritedGrants the security-sensitive
	// grants a linked worktree takes from its main checkout's file.
	ProjectTrust    []ui.TrustInfo      `json:"project_trust,omitempty"`
	InheritedGrants []ui.InheritedGrant `json:"inherited_grants,omitempty"`
}

func statusCmd() *cobra.Command {
	var sf selectionFlags
	var noUI bool
	var forceUI bool
	var compact bool
	cmd := &cobra.Command{
		Use:          "status",
		Short:        "Show detailed view of current profile and capabilities",
		SilenceUsage: true,
		RunE: func(cmd *cobra.Command, _ []string) error {
			resolve, _ := cmd.Flags().GetBool("resolve")
			out := cmd.OutOrStdout()
			format, ferr := output.FromCmd(cmd)
			if ferr != nil {
				return ferr
			}
			if forceUI && compact {
				return fmt.Errorf("--ui cannot be combined with --compact")
			}
			interactive, err := shouldRunInteractiveTUI(cmd, forceUI, noUI || compact, format)
			if err != nil {
				return err
			}

			if format == output.JSON {
				snap, err := buildStatusSnapshotForCmd(cmd, &sf, false)
				if err != nil {
					return err
				}
				return output.Emit(out, format, statusResultFromSnapshot(snap), nil)
			}

			snap, err := buildStatusSnapshotForCmd(cmd, &sf, resolve)
			if err != nil {
				return err
			}

			if interactive {
				return runStatusTUI(cmd, &sf, snap, resolve)
			}

			theme := staticThemeForWriter(out)
			width := terminalWidth(out)
			if compact {
				return statusview.RenderCompact(out, snap, theme, width)
			}
			return statusview.RenderStatic(out, snap, theme, width)
		},
	}
	sf.register(cmd, agentFlagUsage)
	cmd.Flags().BoolVar(&noUI, "no-ui", false, "Print static status without launching interactive TUI")
	cmd.Flags().BoolVarP(&forceUI, "ui", "i", false, "Force interactive status TUI (requires TTY)")
	cmd.Flags().BoolVar(&compact, "compact", false, "Render compact single-card summary in static output")
	return cmd
}

func defaultRunStatusTUI(cmd *cobra.Command, sf *selectionFlags, snap *status.Snapshot, resolve bool) error {
	ctx := cmd.Context()
	if ctx == nil {
		ctx = context.Background()
	}
	wantResolve := resolve
	for {
		var (
			pendingAction  int // 0=quit, 1=section, 2=doctor
			pendingSection statusview.TargetSection
		)
		cfg := statusview.RunConfig{
			Input:  cmd.InOrStdin(),
			Output: cmd.OutOrStdout(),
			Config: statusview.Config{
				Mode:     statusview.ModeStandalone,
				Theme:    tui.DefaultTheme(),
				Snapshot: snap,
				OnOpenSection: func(sec statusview.TargetSection) tea.Cmd {
					pendingAction = 1
					pendingSection = sec
					return tea.Quit
				},
				OnOpenDoctor: func() tea.Cmd {
					pendingAction = 2
					return tea.Quit
				},
				OnResolveSecrets: func(_ context.Context, clientUI *plugin.ClientUI) (*status.Snapshot, error) {
					resolved, err := buildStatusSnapshotWithUI(cmd, sf, clientUI)
					if err == nil && resolved != nil {
						wantResolve = true
					}
					return resolved, err
				},
			},
		}
		if err := statusview.Run(ctx, cfg); err != nil {
			return err
		}
		switch pendingAction {
		case 1:
			route := dashboard.RouteForStatusSection(pendingSection)
			if err := runStandaloneDashboard(cmd, route, false, false, snap.Profile); err != nil {
				return err
			}
		case 2:
			rep := runDoctor(cmd, sf)
			if _, err := runDoctorTUI(cmd, sf, rep); err != nil {
				return err
			}
		default:
			return nil
		}
		refreshed, err := buildStatusSnapshotForCmd(cmd, sf, wantResolve)
		if err == nil && refreshed != nil {
			snap = refreshed
		}
	}
}

func statusResultFromSnapshot(snap *status.Snapshot) statusResult {
	if snap == nil {
		return statusResult{}
	}
	agentPath := "(not found)"
	if snap.AgentFound {
		agentPath = snap.AgentBinaryPath
	}

	var capEntries []statusCapEntry
	if len(snap.Capabilities) > 0 {
		capEntries = make([]statusCapEntry, 0, len(snap.Capabilities))
		for _, c := range snap.Capabilities {
			capEntries = append(capEntries, statusCapEntry{
				Name:     c.Name,
				Extends:  slices.Clone(c.Extends),
				Readable: slices.Clone(c.ReadablePaths),
				Writable: slices.Clone(c.WritablePaths),
				Deny:     slices.Clone(c.DeniedPaths),
				EnvAllow: slices.Clone(c.EnvVars),
			})
		}
	}

	var networkMode string
	switch snap.NetworkMode {
	case "none":
		networkMode = "none"
	case "unrestricted":
		networkMode = "unrestricted"
	default:
		networkMode = "outbound only"
	}
	if len(snap.AllowPorts) > 0 {
		ports := make([]string, len(snap.AllowPorts))
		for i, p := range snap.AllowPorts {
			ports[i] = strconv.Itoa(p)
		}
		networkMode += " (ports " + strings.Join(ports, ", ") + ")"
	} else if snap.NetworkMode == "" || snap.NetworkMode == "outbound" {
		networkMode += " (all ports)"
	}

	var sandboxTierLine string
	switch {
	case snap.PolicyLoadErr != "":
		sandboxTierLine = fmt.Sprintf("policy load failed: %s", snap.PolicyLoadErr)
	case snap.SandboxResolveErr != "":
		sandboxTierLine = fmt.Sprintf("does not resolve: %s", snap.SandboxResolveErr)
	case snap.SandboxDisabled:
		sandboxTierLine = "disabled"
	case snap.IsolationTier == nil:
		sandboxTierLine = "policy unavailable"
	default:
		sandboxTierLine = statusview.FormatIsolationTier(*snap.IsolationTier)
	}

	return statusResult{
		Context:             snap.Profile,
		Agent:               snap.Agent,
		AgentPath:           agentPath,
		Matched:             snap.MatchReason,
		Secret:              snap.SecretStore,
		SecretKeyCount:      snap.SecretKeyCount,
		Capabilities:        capEntries,
		NeverAllow:          slices.Clone(snap.NeverAllowPaths),
		CredentialWarnings:  slices.Clone(snap.CredentialWarnings),
		CompositionWarnings: slices.Clone(snap.CompositionWarnings),
		Network:             networkMode,
		SandboxTier:         sandboxTierLine,
		SandboxGuardCount:   len(snap.ActiveGuards) + len(snap.SkippedGuards),
		AutoApprove:         snap.AutoApprove,
		Credentials:         slices.Clone(snap.Credentials),
		GatewayChoices:      slices.Clone(snap.GatewayChoices),
		AuthMode:            snap.AuthMode,
		CredentialError:     snap.CredentialError,
		ProfileSource:       snap.ProfileSource,
		HarnessSource:       snap.HarnessSource,
		CredentialSource:    snap.CredentialSource,
		CredentialSelection: slices.Clone(snap.CredentialSelection),
		Notices:             slices.Clone(snap.PreLaunchNotices),
		ProjectTrust:        slices.Clone(snap.ProjectLayers),
		InheritedGrants:     slices.Clone(snap.InheritedGrants),
	}
}
