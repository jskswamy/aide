package doctor

import (
	"fmt"
	"os"
	"os/exec"
	"slices"

	"github.com/jskswamy/aide/internal/capability"
	"github.com/jskswamy/aide/internal/config"
	aidectx "github.com/jskswamy/aide/internal/context"
	"github.com/jskswamy/aide/internal/homepath"
	"github.com/jskswamy/aide/internal/sandbox"
	"github.com/jskswamy/aide/internal/trust"
)

// EvaluateBasicReport runs ConfigChecks plus baseline directory, trust-store,
// sandbox policy, and project capability detection checks for cwd and configDir.
func EvaluateBasicReport(version, cwd, configDir, homeDir string, lookPath func(string) (string, error)) (Report, error) {
	if lookPath == nil {
		lookPath = exec.LookPath
	}
	inside := os.Getenv("AIDE_SANDBOX") == "on"
	cfg, err := config.Load(configDir, cwd)
	if err != nil {
		dir := &Directory{CWD: cwd, Capabilities: []DirCapability{}, Guards: []string{}, ProjectConfig: []ProjectFile{}}
		r := NewReport(version, dir, []Finding{{
			ID:       "config.load-failed",
			Severity: SeverityError,
			Message:  fmt.Sprintf("the config does not load: %v", err),
			Fix:      Fix{Steps: []string{"Run aide validate or open Onboarding (1) to initialize"}},
		}})
		r.InsideSandbox = inside
		return r, nil
	}

	findings := ConfigChecks(cfg, lookPath)
	projectRoot := aidectx.ProjectRoot(cwd)
	rc, rerr := aidectx.Resolve(cfg, cwd, aidectx.GitRemotes(cwd))
	var dir *Directory
	if rerr != nil {
		findings = append(findings, Finding{
			ID:       "selection.failed",
			Severity: SeverityError,
			Message:  fmt.Sprintf("no profile matches here: %v", rerr),
		})
	} else {
		dir = &Directory{
			CWD:          cwd,
			Profile:      rc.Name,
			MatchReason:  rc.MatchReason,
			Agent:        rc.Context.Agent,
			SecretStore:  rc.Context.Secret,
			Capabilities: []DirCapability{},
			Guards:       []string{},
			Detected:     []string{},
		}
		store := trust.DefaultStore()
		var local *ProjectFile
		for _, l := range cfg.ProjectLayers {
			st := store.CheckContents(l.Path, l.Contents).Status.String()
			pf := ProjectFile{
				Layer: l.Source,
				Path:  homepath.Tilde(l.Path, homeDir),
				State: st,
			}
			dir.ProjectConfig = append(dir.ProjectConfig, pf)
			if pf.Layer == "local" {
				cp := pf
				local = &cp
			}
			if st != "trusted" {
				findings = append(findings, Finding{
					ID:       "project." + st,
					Subject:  l.Path,
					Profile:  rc.Name,
					Severity: SeverityWarning,
					Message:  fmt.Sprintf("%s is %s", l.Path, st),
					Fix:      Fix{Steps: []string{"Run: aide trust " + ShellQuote(l.Path)}},
				})
			}
		}
		sp, disabled, sbErr := sandbox.ResolveSandboxRef(rc.Context.Sandbox, cfg.Sandboxes)
		if sbErr != nil {
			findings = append(findings, Finding{
				ID:       "sandbox.resolve-failed",
				Subject:  rc.Name,
				Profile:  rc.Name,
				Severity: SeverityError,
				Message:  sbErr.Error(),
			})
		} else if disabled {
			dir.Network = "sandbox disabled"
		} else if pol, _, perr := sandbox.PolicyFromConfig(sp, sandbox.Paths{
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
				findings = append(findings, SuggestedCapability(
					capName,
					capability.WhyDetected(os.DirFS(projectRoot), capName),
					append(slices.Clone(c.Readable), c.Writable...),
					rc.Name,
					local,
				))
			}
		}
	}

	r := NewReport(version, dir, findings)
	r.InsideSandbox = inside
	r.LegacyLayout = cfg.LegacyMonolithic
	r.GatewayMigration = cfg.NeedsGatewayMigration
	return r, nil
}
