// cmd/aide/config.go
package main

import (
	"context"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"

	"github.com/spf13/cobra"

	"github.com/jskswamy/aide/internal/config"
	"github.com/jskswamy/aide/internal/display"
	"github.com/jskswamy/aide/internal/doctor"
	"github.com/jskswamy/aide/internal/output"
	"github.com/jskswamy/aide/internal/sessionctl"
	"github.com/jskswamy/aide/internal/tui/dashboard"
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
			area, err := resolveDashboardAreaFlags(positional, sectionFlag, tabFlag, areaFlag)
			if err != nil {
				return err
			}
			return runStandaloneDashboard(cmd, area, false, profileFlag)
		},
	}

	cmd.Flags().StringVar(&sectionFlag, "section", "", "Initial section (home, onboarding, profiles, capabilities, provision, usage)")
	cmd.Flags().StringVar(&tabFlag, "tab", "", "Alias for --section")
	cmd.Flags().StringVar(&areaFlag, "area", "", "Alias for --section")
	cmd.Flags().StringVar(&profileFlag, "profile", "", "Initial profile to focus")

	cmd.AddCommand(configShowCmd())
	cmd.AddCommand(configEditCmd())
	cmd.AddCommand(configMigrateCmd())
	cmd.AddCommand(configSchemaCmd())
	return cmd
}

func resolveDashboardAreaFlags(positional, sectionFlag, tabFlag, areaFlag string) (dashboard.Area, error) {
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
			return dashboard.AreaAuto, fmt.Errorf("%s (%s) and %s (%s) conflict", chosenLabel, raw, s.label, v)
		}
	}

	switch strings.ToLower(raw) {
	case "", "auto", "home":
		return dashboard.AreaAuto, nil
	case "1", "onboard", "onboarding", "init", "secrets", "vault":
		return dashboard.AreaOnboarding, nil
	case "2", "profile", "profiles", "agents", "gateways", "gateway":
		return dashboard.AreaProfiles, nil
	case "3", "cap", "caps", "capabilities", "sandbox":
		return dashboard.AreaCapabilities, nil
	case "4", "provision", "provisioning", "sync", "doctor", "health", "keys", "mux", "preferences":
		return dashboard.AreaProvision, nil
	case "5", "usage", "spend":
		return dashboard.AreaUsage, nil
	default:
		return dashboard.AreaAuto, fmt.Errorf("unknown dashboard area %q (valid: home, onboarding, profiles, capabilities, provision, usage)", raw)
	}
}

func runStandaloneDashboard(cmd *cobra.Command, initialArea dashboard.Area, forceInit bool, profileHint string) error {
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

	return runDashboard(ctx, dashboard.Config{
		ConfigDir:    config.Dir(),
		StateDir:     sessionctl.DefaultStateDir(homeDir),
		CWD:          cwd,
		HomeDir:      homeDir,
		Version:      version,
		InitialArea:  initialArea,
		ForceInit:    forceInit,
		Embedded:     false,
		UseAltScreen: true,
		Input:        inFile,
		Output:       outFile,
		ProfileHint:  profileHint,
		Deps:         cmdDashboardDeps(cmd, profileHint),
	})
}

func cmdDashboardDeps(cmd *cobra.Command, profileHint string) dashboard.Deps {
	return dashboard.Deps{
		LoadDoctor: func(_ context.Context, _, _, _ string) (doctor.Report, error) {
			sf := &selectionFlags{profile: profileHint}
			return runDoctor(cmd, sf), nil
		},
		RunDoctorFix: doctor.RunFixCommand,
	}
}

func configShowCmd() *cobra.Command {
	return &cobra.Command{
		Use:          "show",
		Short:        "Print the config file contents",
		SilenceUsage: true,
		RunE: func(cmd *cobra.Command, _ []string) error {
			configPath := config.FilePath()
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
				tty := isTerminalWriter(w)
				if len(order) > 0 {
					var sb strings.Builder
					for i, rel := range order {
						if i > 0 {
							sb.WriteString("\n")
						}
						fmt.Fprintf(&sb, "# === %s ===\n%s\n", rel, strings.TrimRight(result.Files[rel], "\n"))
					}
					fmt.Fprintln(w, display.HighlightYAML(strings.TrimRight(sb.String(), "\n"), tty))
					return nil
				}
				body := fmt.Sprintf("# %s\n%s", result.Path, strings.TrimRight(result.Raw, "\n"))
				fmt.Fprintln(w, display.HighlightYAML(body, tty))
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
			configPath := config.FilePath()
			if _, err := os.Stat(configPath); os.IsNotExist(err) {
				return fmt.Errorf("no config file found. Run `aide init` to create one")
			}

			editor := os.Getenv("EDITOR")
			if editor == "" {
				editor = os.Getenv("VISUAL")
			}
			if editor == "" {
				editor = "vi"
			}

			editorCmd := exec.Command(editor, configPath)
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
