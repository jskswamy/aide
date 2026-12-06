package launcher

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"slices"

	"github.com/jskswamy/aide/internal/capability"
	"github.com/jskswamy/aide/internal/config"
	"github.com/jskswamy/aide/internal/consent"
	aidectx "github.com/jskswamy/aide/internal/context"
	"github.com/jskswamy/aide/internal/doctor"
	"github.com/jskswamy/aide/internal/homepath"
	"github.com/jskswamy/aide/internal/sandbox"
	"github.com/jskswamy/aide/internal/secrets"
	"github.com/jskswamy/aide/internal/sessionhost"
	"github.com/jskswamy/aide/internal/tui/dashboard"
)

func (r *launcherModalRunner) runDefaultDashboard(ctx context.Context, req sessionhost.ModalRequest) error {
	home := req.HomeDir
	if home == "" {
		home = r.homeDir
	}
	if home == "" {
		home, _ = os.UserHomeDir()
	}

	return dashboard.Run(ctx, dashboard.Config{
		ConfigDir:    r.launcher.configDir(),
		StateDir:     req.StateDir,
		CWD:          r.cwd,
		ProjectRoot:  r.projectRoot,
		HomeDir:      home,
		Version:      r.launcher.Version,
		Cols:           req.Cols,
		Rows:           req.Rows,
		InitialRoute:   dashboard.RouteProfileOverview,
		OpenSetupModal: false,
		Embedded:       true,
		UseAltScreen:   false,
		Input:        req.Input,
		Output:       req.Output,
		ResizeCh:     req.ResizeCh,
		ProfileHint:  req.SessionState.Profile,
		Deps: dashboard.Deps{
			LoadDoctor: r.loadDoctorForDashboard,
		},
	})
}

// LoadDoctorReport evaluates config-wide and directory-scoped doctor checks
// for cwd, configDir, and homeDir without prompting or decrypting secrets.
func (l *Launcher) LoadDoctorReport(cwd, configDir, homeDir string) (doctor.Report, error) {
	inside := os.Getenv("AIDE_SANDBOX") == "on"
	cfg, err := config.Load(configDir, cwd)
	if err != nil {
		dir := &doctor.Directory{CWD: cwd, Capabilities: []doctor.DirCapability{}, Guards: []string{}, ProjectConfig: []doctor.ProjectFile{}}
		rep := doctor.NewReport(l.Version, dir, []doctor.Finding{{
			ID:       "config.load-failed",
			Severity: doctor.SeverityError,
			Message:  fmt.Sprintf("the config does not load: %v", err),
			Fix:      doctor.Fix{Steps: []string{"Run aide validate or open Onboarding (1) to initialize"}},
		}})
		rep.InsideSandbox = inside
		return rep, nil
	}

	lookPath := l.LookPath
	if lookPath == nil {
		lookPath = exec.LookPath
	}
	findings := doctor.ConfigChecks(cfg, lookPath)

	l.ensureProjectLayers(cfg)
	gate, _ := GateProjectConfig(cfg)
	rc, rerr := aidectx.Resolve(cfg, cwd, aidectx.GitRemotes(cwd))
	var dir *doctor.Directory
	if rerr != nil {
		findings = append(findings, doctor.Finding{
			ID:       "selection.failed",
			Severity: doctor.SeverityError,
			Message:  fmt.Sprintf("no profile matches here: %v", rerr),
		})
	} else {
		inputs := SelectionInputs{
			Credentials:    l.Credentials,
			CredentialsSet: l.CredentialsSet,
			Auth:           l.Auth,
		}
		sel, _, _ := SelectHarness(cfg, rc, inputs, lookPath)
		credCtx, credPlan, credErr := PlanProfileCredentials(cfg, rc, inputs, &sel)
		rc.Context = credCtx
		if credErr != nil {
			findings = append(findings, doctor.Finding{
				ID:       "credential.plan-failed",
				Subject:  rc.Name,
				Profile:  rc.Name,
				Severity: doctor.SeverityError,
				Message:  fmt.Sprintf("credentials cannot be planned: %v", credErr),
			})
		}
		for _, b := range credPlan.Bindings {
			if b.Store != "" && !b.Optional {
				secPath := config.ResolveSecretPath(b.Store)
				if _, statErr := os.Stat(secPath); statErr != nil {
					findings = append(findings, doctor.Finding{
						ID:       "credential.store-missing",
						Subject:  b.Name,
						Profile:  rc.Name,
						Severity: doctor.SeverityError,
						Message:  fmt.Sprintf("credential %q reads missing secret store %q", b.Name, b.Store),
					})
				} else if keys, known := secrets.KeyNames(secPath); known && !slices.Contains(keys, b.Key) {
					findings = append(findings, doctor.Finding{
						ID:       "credential.key-missing",
						Subject:  b.Name,
						Profile:  rc.Name,
						Severity: doctor.SeverityError,
						Message:  fmt.Sprintf("credential %q needs key %q missing from store %q", b.Name, b.Key, b.Store),
					})
				}
			}
		}

		for _, f := range gate.Files {
			if f.Status != "trusted" {
				findings = append(findings, doctor.Finding{
					ID:       "project." + f.Status,
					Subject:  f.Path,
					Profile:  rc.Name,
					Severity: doctor.SeverityWarning,
					Message:  fmt.Sprintf("%s is %s", f.Path, f.Status),
					Fix:      doctor.Fix{Steps: []string{"Run: aide trust " + doctor.ShellQuote(f.Path)}},
				})
			}
		}

		projectRoot := aidectx.ProjectRoot(cwd)
		dir = &doctor.Directory{
			CWD:          cwd,
			Profile:      rc.Name,
			MatchReason:  rc.MatchReason,
			Agent:        rc.Context.Agent,
			SecretStore:  rc.Context.Secret,
			Capabilities: []doctor.DirCapability{},
			Guards:       []string{},
			Detected:     []string{},
		}
		var local *doctor.ProjectFile
		for _, l := range cfg.ProjectLayers {
			state := "trusted"
			if l.Rejected {
				state = "untrusted"
			}
			pf := doctor.ProjectFile{
				Layer: l.Source,
				Path:  homepath.Tilde(l.Path, homeDir),
				State: state,
			}
			dir.ProjectConfig = append(dir.ProjectConfig, pf)
			if pf.Layer == "local" {
				cp := pf
				local = &cp
			}
		}

		sb, sbErr := ResolveSandbox(cfg, rc, SandboxInputs{
			ProjectRoot: projectRoot,
			HomeDir:     homeDir,
			Getenv:      PreviewGetenv(rc.Context.Env, homeDir),
			Variants:    sandbox.VariantSelectionOptions{Consent: consent.DefaultStore(), EnvLookup: PreviewGetenv(rc.Context.Env, homeDir)},
		})
		if sbErr != nil {
			findings = append(findings, doctor.Finding{
				ID:       "sandbox.resolve-failed",
				Subject:  rc.Name,
				Profile:  rc.Name,
				Severity: doctor.SeverityError,
				Message:  sbErr.Error(),
			})
		} else if sb.Disabled {
			dir.Network = "sandbox disabled"
		} else if pol, _, perr := sandbox.PolicyFromConfig(sb.Config, sandbox.Paths{
			ProjectRoot:  projectRoot,
			MainWorktree: aidectx.MainWorktree(cwd),
			RuntimeDir:   "/tmp/aide-preview",
			HomeDir:      homeDir,
			TempDir:      os.TempDir(),
		}); perr == nil && pol != nil {
			dir.Guards = pol.Guards
			dir.Network = string(pol.Network)
		}

		for _, capName := range capability.DetectProject(os.DirFS(projectRoot)) {
			if !slices.Contains(rc.Context.Capabilities, capName) {
				dir.Detected = append(dir.Detected, capName)
				c := capability.Builtins()[capName]
				findings = append(findings, doctor.SuggestedCapability(
					capName,
					capability.WhyDetected(os.DirFS(projectRoot), capName),
					append(slices.Clone(c.Readable), c.Writable...),
					rc.Name,
					local,
				))
			}
		}
	}

	rep := doctor.NewReport(l.Version, dir, findings)
	rep.InsideSandbox = inside
	rep.LegacyLayout = cfg.LegacyMonolithic
	rep.GatewayMigration = cfg.NeedsGatewayMigration
	return rep, nil
}

func (r *launcherModalRunner) loadDoctorForDashboard(_ context.Context, cwd, configDir, homeDir string) (doctor.Report, error) {
	return r.launcher.LoadDoctorReport(cwd, configDir, homeDir)
}
