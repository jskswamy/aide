// cmd/aide/config.go
package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/spf13/cobra"

	"github.com/jskswamy/aide/internal/config"
	"github.com/jskswamy/aide/internal/doctor"
	"github.com/jskswamy/aide/internal/fsutil"
	"github.com/jskswamy/aide/internal/launcher"
	"github.com/jskswamy/aide/internal/output"
	"github.com/jskswamy/aide/internal/status"
	"github.com/jskswamy/aide/internal/tui"
	"github.com/jskswamy/aide/internal/tui/dashboard"
	"github.com/jskswamy/aide/internal/tui/permchat"
)

// runDashboard is a test seam for verifying CLI dashboard dispatch without
// starting a full BubbleTea program.
var runDashboard = dashboard.Run

type configShowResult struct {
	Path   string            `json:"path"`
	Exists bool              `json:"exists"`
	Raw    string            `json:"raw,omitempty"`
	Files  map[string]string `json:"files,omitempty"`
}

func configCmd() *cobra.Command {
	var sectionFlag string
	var tabFlag string
	var areaFlag string
	var profileFlag string
	var agentFlag string
	var manualFlag bool

	cmd := &cobra.Command{
		Use:          "config [section]",
		Short:        "Open the interactive configuration dashboard or manage aide config",
		Args:         cobra.MaximumNArgs(1),
		SilenceUsage: true,
		RunE: func(cmd *cobra.Command, args []string) error {
			var positional string
			if len(args) > 0 {
				positional = args[0]
			}
			if manualFlag && isChatSectionArg(positional, sectionFlag, tabFlag, areaFlag) {
				return fmt.Errorf("--manual conflicts with chat section")
			}
			route, openSetup, err := resolveDashboardSectionFlags(positional, sectionFlag, tabFlag, areaFlag)
			if err != nil {
				return err
			}
			return runStandaloneDashboardWithOptions(cmd, route, openSetup, false, manualFlag, profileFlag, agentFlag)
		},
	}

	cmd.Flags().StringVar(&sectionFlag, "section", "", "Initial section (overview, chat, general, tools, providers, access, blocked, presets, health, usage, setup)")
	cmd.Flags().StringVar(&tabFlag, "tab", "", "Alias for --section")
	cmd.Flags().StringVar(&areaFlag, "area", "", "Alias for --section")
	cmd.Flags().StringVar(&profileFlag, "profile", "", "Initial profile to focus")
	cmd.Flags().StringVar(&agentFlag, "agent", "", "Override agent/harness used by Ask Agent chat")
	cmd.Flags().BoolVar(&manualFlag, "manual", false, "Open manual settings dashboard directly (skip chat-first mode)")

	cmd.AddCommand(configShowCmd())
	cmd.AddCommand(configEditCmd())
	cmd.AddCommand(configSchemaCmd())
	return cmd
}

func isChatSectionArg(vals ...string) bool {
	for _, v := range vals {
		switch strings.ToLower(strings.TrimSpace(v)) {
		case "chat", "ask", "assistant", "profile/chat":
			return true
		}
	}
	return false
}

func resolveDashboardSectionFlags(positional, sectionFlag, tabFlag, areaFlag string) (dashboard.Route, bool, error) {
	sources := []struct {
		label string
		val   string
	}{
		{"section argument", positional},
		{"--section", sectionFlag},
		{"--tab", tabFlag},
		{"--area", areaFlag},
	}
	var chosenLabel, raw string
	for _, s := range sources {
		v := strings.TrimSpace(s.val)
		if v == "" {
			continue
		}
		if raw == "" {
			chosenLabel, raw = s.label, v
			continue
		}
		if !strings.EqualFold(raw, v) {
			return "", false, fmt.Errorf("%s (%s) and %s (%s) conflict", chosenLabel, raw, s.label, v)
		}
	}

	switch strings.ToLower(raw) {
	case "":
		return "", false, nil
	case "auto", "home", "overview", "profile/overview":
		return dashboard.RouteProfileOverview, false, nil
	case "chat", "ask", "assistant", "profile/chat":
		return "", false, nil
	case "1", "onboard", "onboarding", "init", "setup":
		return dashboard.RouteProfileOverview, true, nil
	case "2", "profile", "profiles", "agents", "general", "profile/general":
		return dashboard.RouteProfileGeneral, false, nil
	case "gateways", "gateway", "secrets", "vault", "providers", "profile/providers":
		return dashboard.RouteProfileProviders, false, nil
	case "3", "cap", "caps", "capabilities", "tools", "profile/tools":
		return dashboard.RouteProfileTools, false, nil
	case "sandbox", "access", "isolation", "profile/access":
		return dashboard.RouteProfileAccess, false, nil
	case "blocked", "never-allow", "shared/blocked":
		return dashboard.RouteSharedBlocked, false, nil
	case "presets", "sandboxes", "shared/presets":
		return dashboard.RouteSharedPresets, false, nil
	case "4", "provision", "provisioning", "sync", "doctor", "health", "keys", "mux", "preferences", "system/health":
		return dashboard.RouteSystemHealth, false, nil
	case "5", "usage", "spend", "cost", "system/usage":
		return dashboard.RouteSystemUsage, false, nil
	default:
		return "", false, fmt.Errorf("unknown dashboard section %q (valid: overview, chat, general, tools, providers, access, blocked, presets, health, usage, setup)", raw)
	}
}

func runStandaloneDashboard(cmd *cobra.Command, initialRoute dashboard.Route, openSetupModal, forceOverwrite bool, profileHint string) error {
	return runStandaloneDashboardWithAgent(cmd, initialRoute, openSetupModal, forceOverwrite, profileHint, "")
}

func runStandaloneDashboardWithAgent(cmd *cobra.Command, initialRoute dashboard.Route, openSetupModal, forceOverwrite bool, profileHint, agentOverride string) error {
	return runStandaloneDashboardWithOptions(cmd, initialRoute, openSetupModal, forceOverwrite, false, profileHint, agentOverride)
}

func runStandaloneDashboardWithOptions(cmd *cobra.Command, initialRoute dashboard.Route, openSetupModal, forceOverwrite, manual bool, profileHint, agentOverride string) error {
	inFile, inOK := cmd.InOrStdin().(*os.File)
	outFile, outOK := cmd.OutOrStdout().(*os.File)
	if !inOK || !outOK || !isInteractiveTerminal(inFile) || !isInteractiveTerminal(outFile) {
		return fmt.Errorf("%s requires an interactive terminal (TTY)", cmd.CommandPath())
	}

	cwd, err := os.Getwd()
	if err != nil {
		cwd = "."
	}
	homeDir, _ := os.UserHomeDir()
	ctx := cmd.Context()
	if ctx == nil {
		ctx = context.Background()
	}

	secretCache := launcher.NewSecretCache(profileHint)
	defer secretCache.Close()

	return runDashboard(ctx, dashboard.Config{
		ConfigDir:      config.Dir(),
		StateDir:       fsutil.StateDir(homeDir),
		CWD:            cwd,
		HomeDir:        homeDir,
		Version:        version,
		InitialRoute:   initialRoute,
		OpenSetupModal: openSetupModal,
		ForceOverwrite: forceOverwrite,
		ForceInit:      forceOverwrite,
		Manual:         manual,
		Embedded:       false,
		UseAltScreen:   true,
		Input:          inFile,
		Output:         outFile,
		ProfileHint:    profileHint,
		AgentOverride:  strings.TrimSpace(agentOverride),
		Deps:           cmdDashboardDepsWithCache(profileHint, secretCache),
	})
}

func cmdDashboardDepsWithCache(profileHint string, secretCache *launcher.SecretCache) dashboard.Deps {
	homeDir, _ := os.UserHomeDir()
	agentQueryFn, postureFn := launcher.DashboardQueryDeps(config.Dir(), homeDir, nil, nil, secretCache)
	deps := dashboard.Deps{
		LoadDoctor: func(_ context.Context, cwd, configDir, homeDir string) (doctor.Report, error) {
			if configDir == "" {
				configDir = config.Dir()
			}
			if homeDir == "" {
				homeDir, _ = os.UserHomeDir()
			}
			return launcher.EvaluateDoctor(launcher.DoctorOptions{
				Version:   version,
				CWD:       cwd,
				HomeDir:   homeDir,
				ConfigDir: configDir,
				StateDir:  fsutil.StateDir(homeDir),
				Profile:   profileHint,
			}), nil
		},
		RunDoctorFix: doctor.RunFixCommand,
		LoadRecentDiagnose: func(_, _ string) *status.DiagnoseSummary {
			home, _ := os.UserHomeDir()
			return launcher.ScanRecentDiagnose(fsutil.CacheRoot(home), time.Now())
		},
		AgentQuery:     agentQueryFn,
		PostureBuilder: postureFn,
	}
	if secretCache != nil {
		deps.OnProfileSwitch = func(profile string) {
			secretCache.ResetForProfile(profile)
		}
		deps.ExtractLockedStore = func(err error) (permchat.LockedStoreInfo, bool) {
			var locked *launcher.StoreLockedError
			if !errors.As(err, &locked) || locked == nil {
				return permchat.LockedStoreInfo{}, false
			}
			return permchat.LockedStoreInfo{
				StoreName: locked.StoreName,
				StorePath: locked.StorePath,
				Unplugged: locked.Unplugged,
				Err:       locked.Err,
			}, true
		}
		deps.UnlockStore = func(ctx context.Context, storePath string) error {
			_, err := secretCache.Loader(ctx, false, nil, nil)(storePath)
			return err
		}
	}
	return deps
}

func configShowCmd() *cobra.Command {
	return &cobra.Command{
		Use:          "show",
		Short:        "Print the config file contents",
		SilenceUsage: true,
		RunE: func(cmd *cobra.Command, _ []string) error {
			configPath := config.FilePath()
			if configPath == "" {
				return fmt.Errorf("cannot resolve aide config/secrets directory: set HOME or XDG_CONFIG_HOME")
			}
			configDir := filepath.Dir(configPath)
			data, err := os.ReadFile(configPath)
			splitRels := config.SplitRelativePaths(configDir)
			out := cmd.OutOrStdout()
			format, ferr := output.FromCmd(cmd)
			if ferr != nil {
				return ferr
			}
			if err != nil && !os.IsNotExist(err) {
				return fmt.Errorf("reading config file: %w", err)
			}
			if os.IsNotExist(err) && len(splitRels) == 0 {
				result := configShowResult{Path: configPath, Exists: false}
				return output.Emit(out, format, result, func(w io.Writer) error {
					fmt.Fprintln(w, "No config file found. Run `aide init` to create one.")
					return nil
				})
			}

			result := configShowResult{Path: configPath, Exists: true, Raw: string(data)}
			var order []string
			if len(splitRels) > 0 {
				result.Files = make(map[string]string, 1+len(splitRels))
				if err == nil {
					result.Files["config.yaml"] = string(data)
					order = append(order, "config.yaml")
				}
				for _, rel := range splitRels {
					sb, rerr := os.ReadFile(filepath.Join(configDir, filepath.FromSlash(rel)))
					if rerr != nil {
						return fmt.Errorf("reading %s: %w", rel, rerr)
					}
					result.Files[rel] = string(sb)
					order = append(order, rel)
				}
			}

			return output.Emit(out, format, result, func(w io.Writer) error {
				if len(order) > 0 {
					var sb strings.Builder
					for i, rel := range order {
						if i > 0 {
							sb.WriteString("\n")
						}
						fmt.Fprintf(&sb, "# === %s ===\n%s\n", rel, strings.TrimRight(result.Files[rel], "\n"))
					}
					fmt.Fprintln(w, strings.TrimRight(sb.String(), "\n"))
					return nil
				}
				body := fmt.Sprintf("# %s\n%s", result.Path, strings.TrimRight(result.Raw, "\n"))
				fmt.Fprintln(w, body)
				return nil
			})
		},
	}
}

func configEditCmd() *cobra.Command {
	return &cobra.Command{
		Use:          "edit",
		Short:        "Open the config file in your editor",
		SilenceUsage: true,
		RunE: func(cmd *cobra.Command, _ []string) error {
			if os.Getenv("AIDE_SANDBOX") == "on" {
				return fmt.Errorf("cannot launch editor inside an aide sandbox (AIDE_SANDBOX=on); run 'aide config edit' in a separate terminal")
			}
			configPath := config.FilePath()
			if configPath == "" {
				return fmt.Errorf("cannot resolve aide config/secrets directory: set HOME or XDG_CONFIG_HOME")
			}
			if _, err := os.Stat(configPath); os.IsNotExist(err) {
				return fmt.Errorf("no config file found. Run `aide init` to create one")
			}

			editorCmd := tui.BuildEditorCommand(configPath, 0)
			if editorCmd == nil {
				return fmt.Errorf("cannot launch editor for %q", configPath)
			}
			editorCmd.Stdin = os.Stdin
			editorCmd.Stdout = os.Stdout
			editorCmd.Stderr = os.Stderr
			if err := editorCmd.Run(); err != nil {
				return fmt.Errorf("editor exited with error: %w", err)
			}

			out := cmd.OutOrStdout()
			if _, err := cmdEnv(cmd); err != nil {
				fmt.Fprintf(out, "Saved. Validation failed: %s\n", err)
			} else {
				fmt.Fprintln(out, "Saved. Validation: OK")
			}
			return nil
		},
	}
}
