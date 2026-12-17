package launcher

import (
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"gopkg.in/yaml.v3"

	"github.com/jskswamy/aide/internal/capability"
	"github.com/jskswamy/aide/internal/config"
	"github.com/jskswamy/aide/internal/consent"
	aidectx "github.com/jskswamy/aide/internal/context"
	"github.com/jskswamy/aide/internal/doctor"
	"github.com/jskswamy/aide/internal/fsutil"
	"github.com/jskswamy/aide/internal/harness"
	"github.com/jskswamy/aide/internal/provision"
	"github.com/jskswamy/aide/internal/provision/skillshare"
	"github.com/jskswamy/aide/internal/sandbox"
	"github.com/jskswamy/aide/internal/secrets"
	"github.com/jskswamy/aide/internal/session"
	"github.com/jskswamy/aide/internal/trust"
	"github.com/jskswamy/aide/pkg/seatbelt/guards"
)

// DoctorOptions configures EvaluateDoctor.
type DoctorOptions struct {
	Version    string
	CWD        string
	HomeDir    string
	ConfigDir  string
	StateDir   string
	Profile    string
	Config     *config.Config
	ConfigErr  error
	Inputs     SelectionInputs
	LookPath   func(string) (string, error)
	TrustStore *trust.Store
	LiveState  *session.State
	Staged     *session.ChangeSet
}

var (
	doctorTemplateAction = regexp.MustCompile(`\{\{[^}]*\}\}`)
	doctorSecretRef      = regexp.MustCompile(`\.secrets\.([A-Za-z0-9_]+)`)
	editorFileRegexp     = regexp.MustCompile(`(?:parsing|loading (?:global|project) config)\s+([^:\n]+\.ya?ml):`)
	editorLineRegexp     = regexp.MustCompile(`(?:\byaml:\s*line\s+|\(line\s+|\bline\s+)(\d+)`)
)

// EvaluateDoctor is the single unified diagnostic engine shared by `aide doctor`,
// the dashboard Health tab, and the mid-session modal. It never prompts or
// decrypts secrets.
func EvaluateDoctor(opts DoctorOptions) doctor.Report {
	inside := os.Getenv("AIDE_SANDBOX") == "on"
	cwd := opts.CWD
	if cwd == "" {
		cwd, _ = os.Getwd()
	}
	home := opts.HomeDir
	if home == "" {
		home, _ = os.UserHomeDir()
	}
	configDir := opts.ConfigDir
	if configDir == "" {
		configDir = config.Dir()
	}
	lookPath := opts.LookPath
	if lookPath == nil {
		lookPath = exec.LookPath
	}

	cfg := opts.Config
	loadErr := opts.ConfigErr
	if cfg == nil && loadErr == nil {
		cfg, loadErr = config.LoadQuiet(configDir, cwd)
	}
	if loadErr != nil {
		dir := &doctor.Directory{
			CWD:           cwd,
			Capabilities:  []doctor.DirCapability{},
			Guards:        []string{},
			ProjectConfig: []doctor.ProjectFile{},
			Detected:      append([]string{}, capability.DetectProject(os.DirFS(aidectx.ProjectRoot(cwd)))...),
		}
		r := doctor.NewReport(opts.Version, dir, []doctor.Finding{doctorLoadFailure(loadErr, inside, configDir, cwd)})
		r.InsideSandbox = inside
		return r
	}
	if cfg == nil {
		dir := &doctor.Directory{CWD: cwd, Capabilities: []doctor.DirCapability{}, Guards: []string{}, ProjectConfig: []doctor.ProjectFile{}}
		r := doctor.NewReport(opts.Version, dir, []doctor.Finding{{
			ID:       "config.load-failed",
			Severity: doctor.SeverityError,
			Message:  "the config does not load: nil config",
			Fix:      doctor.Fix{Steps: []string{"Run aide validate or initialize configuration"}},
		}})
		r.InsideSandbox = inside
		return r
	}

	// Keep an un-mutated clone for redundant-allow inspection before
	// ResolveSelection merges project and capability paths into cfg.
	pristine := cfg.Clone()
	cfg = cfg.Clone()

	configFindings := doctor.ConfigChecks(cfg, lookPath)
	if home != "" {
		if f, ok := checkSkillshareDrift(cfg, home); ok {
			configFindings = append(configFindings, f)
		}
	}
	if f, ok := checkRexStaleFlags(cfg, home); ok {
		configFindings = append(configFindings, f)
	}

	dir, here, selErr := evaluateDoctorDirectory(opts, cfg, pristine, cwd, home, configDir, inside, lookPath)
	findings := append(ownedByHere(configFindings, dir, here), here...)
	if selErr != nil {
		findings = append(findings, doctor.Finding{
			ID:       "selection.failed",
			Severity: doctor.SeverityError,
			Message:  fmt.Sprintf("no profile can be selected here: %v", selErr),
			Fix:      doctor.Fix{Steps: []string{"Run aide which to see how profiles match this directory"}},
		})
	}
	r := doctor.NewReport(opts.Version, dir, findings)
	r.InsideSandbox = inside
	return r
}

func doctorLoadFailure(err error, inside bool, configDir, cwd string) doctor.Finding {
	if inside && errors.Is(err, fs.ErrPermission) {
		return doctor.Finding{
			ID:       "doctor.config-unreadable",
			Severity: doctor.SeverityWarning,
			Message:  fmt.Sprintf("the sandbox does not let aide doctor read the config: %v", err),
			Fix:      doctor.Fix{Steps: []string{"Run aide doctor in a separate terminal, outside the agent session"}},
		}
	}
	fallbackFile := filepath.Join(configDir, "config.yaml")
	projectRoot := aidectx.ProjectRoot(cwd)
	mainWT := aidectx.MainWorktree(cwd)
	edFile, edLine := extractEditorLocation(err, fallbackFile)
	edFile, edLine = sanitizeDoctorEditorTarget(edFile, edLine, []string{configDir, projectRoot, mainWT}, false)
	return doctor.Finding{
		ID:         "config.load-failed",
		Severity:   doctor.SeverityError,
		EditorFile: edFile,
		EditorLine: edLine,
		Message:    fmt.Sprintf("the config does not load: %v", err),
		Fix:        doctor.Fix{Steps: []string{"Fix the file and line named above, then run aide validate"}},
	}
}

func sanitizeDoctorEditorTarget(edFile string, edLine int, allowedRoots []string, projectOnly bool) (string, int) {
	edFile = strings.TrimSpace(edFile)
	if edFile == "" {
		return "", 0
	}
	absFile, err := filepath.Abs(edFile)
	if err != nil {
		return "", 0
	}
	isProjectFile := filepath.Base(absFile) == config.ProjectConfigFileName
	if projectOnly && !isProjectFile {
		return "", 0
	}
	if projectOnly || isProjectFile {
		fi, lerr := os.Lstat(absFile)
		if lerr != nil || fi.Mode()&os.ModeSymlink != 0 || !fi.Mode().IsRegular() {
			return "", 0
		}
	}
	realFile, err := filepath.EvalSymlinks(absFile)
	if err != nil {
		if projectOnly || isProjectFile || !os.IsNotExist(err) {
			return "", 0
		}
		if _, lerr := os.Lstat(absFile); !os.IsNotExist(lerr) {
			return "", 0
		}
		parentReal, perr := filepath.EvalSymlinks(filepath.Dir(absFile))
		if perr != nil {
			return "", 0
		}
		realFile = filepath.Join(parentReal, filepath.Base(absFile))
	}
	for _, root := range allowedRoots {
		root = strings.TrimSpace(root)
		if root == "" {
			continue
		}
		absRoot, rerr := filepath.Abs(root)
		if rerr != nil {
			continue
		}
		realRoot := absRoot
		if rr, rerr := filepath.EvalSymlinks(absRoot); rerr == nil {
			realRoot = rr
		}
		realRoot = filepath.Clean(realRoot)
		if realFile == realRoot ||
			(realRoot == string(filepath.Separator) && strings.HasPrefix(realFile, realRoot)) ||
			strings.HasPrefix(realFile, realRoot+string(filepath.Separator)) {
			return realFile, edLine
		}
	}
	return "", 0
}

func extractEditorLocation(err error, fallbackFile string) (string, int) {
	if err == nil {
		return fallbackFile, 0
	}
	msg := err.Error()
	file := ""
	if m := editorFileRegexp.FindStringSubmatch(msg); len(m) > 1 {
		file = strings.TrimSpace(m[1])
	}
	if file == "" {
		file = fallbackFile
	}
	line := 0
	if m := editorLineRegexp.FindStringSubmatch(msg); len(m) > 1 {
		if n, perr := strconv.Atoi(m[1]); perr == nil && n > 0 {
			line = n
		}
	}
	return file, line
}

func checkSkillshareDrift(cfg *config.Config, home string) (doctor.Finding, bool) {
	ssPath := skillshare.ConfigPath(home, os.Getenv)
	data, err := os.ReadFile(ssPath) // #nosec G304 -- reading user's own Skillshare config
	if err != nil {
		return doctor.Finding{}, false
	}
	plan := skillshare.PlanTargets(cfg, home)
	res, merr := skillshare.Merge(data, plan, home)
	if merr != nil || !res.Changed {
		return doctor.Finding{}, false
	}
	disp := fsutil.Tilde(ssPath, home)
	return doctor.Finding{
		ID:       "skillshare.targets-drifted",
		Subject:  disp,
		Severity: doctor.SeverityWarning,
		Message:  fmt.Sprintf("Skillshare targets in %s are out of date with aide profiles", disp),
		Fix: doctor.Fix{
			Argv:        []string{"aide", "skillshare", "targets", "--write"},
			SideEffects: []string{"updates aide-* targets in " + disp},
			Steps:       []string{"Run: aide skillshare targets --write"},
		},
	}, true
}

var retiredRexResumeFlags = []string{"--context", "--auth", "--yolo", "--no-yolo"}

const maxRexLuaBytes = 256 << 10

func checkRexStaleFlags(cfg *config.Config, home string) (doctor.Finding, bool) {
	cfgHome := fsutil.ConfigHome()
	if home != "" {
		cfgHome = fsutil.XDG(os.Getenv("XDG_CONFIG_HOME"), home, ".config")
	}
	if cfgHome == "" {
		return doctor.Finding{}, false
	}
	luaPath := filepath.Join(cfgHome, "rex", "aide.lua")
	// Ignore missing, symlinked, non-regular, oversized, or sandbox-unreadable files.
	linfo, err := os.Lstat(luaPath)
	if err != nil || linfo.Mode()&os.ModeSymlink != 0 || !linfo.Mode().IsRegular() || linfo.Size() > maxRexLuaBytes {
		return doctor.Finding{}, false
	}
	f, err := os.Open(luaPath) // #nosec G304 -- reading user's own Rex integration file
	if err != nil {
		return doctor.Finding{}, false
	}
	defer func() { _ = f.Close() }()
	finfo, err := f.Stat()
	if err != nil || !finfo.Mode().IsRegular() || finfo.Size() > maxRexLuaBytes {
		return doctor.Finding{}, false
	}
	data, err := io.ReadAll(io.LimitReader(f, maxRexLuaBytes+1))
	if err != nil || len(data) > maxRexLuaBytes {
		return doctor.Finding{}, false
	}
	content := string(data)
	var found []string
	for _, flag := range retiredRexResumeFlags {
		if strings.Contains(content, flag) {
			found = append(found, flag)
		}
	}
	if len(found) == 0 {
		return doctor.Finding{}, false
	}
	disp := fsutil.Tilde(luaPath, home)
	fixArgv := []string{"aide", "mux", "rex", "install"}
	fixEffects := []string{"rewrites " + disp}
	fixSteps := []string{"Run: aide mux rex install"}
	if cfg != nil && cfg.Mux != nil {
		if rexCfg, ok := cfg.Mux["rex"]; ok && rexCfg.Enabled != nil && !*rexCfg.Enabled {
			fixArgv = []string{"aide", "mux", "rex", "remove"}
			fixEffects = []string{"removes " + disp}
			fixSteps = []string{"Run: aide mux rex remove"}
		}
	}
	return doctor.Finding{
		ID:           "mux.rex.stale_flags",
		Subject:      disp,
		Severity:     doctor.SeverityWarning,
		WidensAccess: false,
		Message:      fmt.Sprintf("Rex integration %s references retired aide CLI flags (%s)", disp, strings.Join(found, ", ")),
		Fix: doctor.Fix{
			Argv:        fixArgv,
			SideEffects: fixEffects,
			Steps:       fixSteps,
		},
	}, true
}

func ownedByHere(configFindings []doctor.Finding, dir *doctor.Directory, here []doctor.Finding) []doctor.Finding {
	if dir == nil {
		return configFindings
	}
	owned := map[string]bool{}
	for _, f := range here {
		if f.ScopeTag == "" {
			owned[f.ID] = true
		}
	}
	return slices.DeleteFunc(configFindings, func(f doctor.Finding) bool {
		return f.ID == "config.agent-not-on-path" && f.Subject == dir.Agent && owned["agent.not-found"] ||
			f.ID == "config.sandbox-ref-invalid" && f.Subject == dir.Profile && owned["sandbox.resolve-failed"]
	})
}

func evaluateDoctorDirectory(
	opts DoctorOptions,
	cfg, pristine *config.Config,
	cwd, home, configDir string,
	inside bool,
	lookPath func(string) (string, error),
) (*doctor.Directory, []doctor.Finding, error) {
	projConfigErr := cfg.ProjectConfigErr
	projConfigPath := cfg.ProjectConfigPath
	if projConfigErr != nil {
		// Drop broken project config before ResolveSelection so the global
		// profile still resolves and project.parse-failed is reported.
		cfg.DropProjectConfig()
	}
	l := &Launcher{
		Profile:    opts.Profile,
		ConfigDir:  configDir,
		LookPath:   lookPath,
		TrustStore: opts.TrustStore,
	}
	res, err := l.ResolveSelection(cfg, cwd, home, opts.Inputs)
	if err != nil {
		return nil, nil, err
	}
	rc := res.RC
	var here []doctor.Finding
	add := func(id, subject string, sev doctor.Severity, msg string, steps ...string) {
		here = append(here, doctor.Finding{
			ID:       id,
			Subject:  subject,
			Profile:  rc.Name,
			Severity: sev,
			Message:  msg,
			Fix:      doctor.Fix{Steps: steps},
		})
	}

	if opts.Profile == "" {
		if tied := aidectx.TiedMatches(cfg, cwd, aidectx.GitRemotes(cwd)); rc.Source == aidectx.SourceMatch && len(tied) > 1 {
			add("profile.match-tie", strings.Join(tied, ","), doctor.SeverityWarning,
				fmt.Sprintf("profiles %s match this directory equally well; %s wins only because its name sorts first", strings.Join(tied, ", "), tied[0]),
				"Make one profile's match rule more specific: aide profile bind <profile> --scope repo binds it to this repository", "See the rules with: aide profile list")
		}
	}
	if rc.Context.Sandbox == nil && (cfg.ProjectOverride == nil || cfg.ProjectOverride.Sandbox == nil) {
		add("sandbox.default-policy", rc.Name, doctor.SeverityTip,
			"the profile uses aide's default sandbox; that may be what you want",
			"Review it with: aide sandbox show", "Tune it with: aide sandbox allow, aide sandbox deny or aide sandbox guard")
	}

	notices := append(slices.Clone(res.Gate.Warnings), res.Notices...)
	if res.Refused != nil {
		notices = append(notices, "launch would fail: "+res.Refused.Error())
	}
	for _, n := range notices {
		add("selection.notice", rc.Name, doctor.SeverityWarning, n)
	}
	projectRoot := aidectx.ProjectRoot(cwd)
	if projConfigErr != nil {
		fallbackProj := projConfigPath
		if fallbackProj == "" {
			fallbackProj = filepath.Join(projectRoot, config.ProjectConfigFileName)
		}
		edFile, edLine := extractEditorLocation(projConfigErr, fallbackProj)
		edFile, edLine = sanitizeDoctorEditorTarget(edFile, edLine, []string{projectRoot, aidectx.MainWorktree(cwd)}, true)
		here = append(here, doctor.Finding{
			ID:         "project.parse-failed",
			Subject:    ".aide.yaml",
			Profile:    rc.Name,
			Severity:   doctor.SeverityError,
			EditorFile: edFile,
			EditorLine: edLine,
			Message:    fmt.Sprintf("the project config does not load: %v", projConfigErr),
			Fix:        doctor.Fix{Steps: []string{"Fix .aide.yaml at the line named above"}},
		})
	}
	for _, f := range res.Gate.Files {
		if f.Status == "denied" {
			add("project.denied", f.Path, doctor.SeverityTip, fmt.Sprintf("%s is denied, so it does not apply", f.Path), "To be asked again, run: aide untrust "+f.Path)
		} else {
			here = append(here, doctor.Finding{
				ID:           "project.untrusted",
				Subject:      f.Path,
				Profile:      rc.Name,
				Severity:     doctor.SeverityWarning,
				WidensAccess: true,
				Message:      fmt.Sprintf("%s is not trusted, so it does not apply", f.Path),
				Fix:          doctor.Fix{Steps: []string{"Review " + f.Path, "Run: aide trust " + doctor.ShellQuote(doctorLayerPath(cfg, f.Source, f.Path))}},
			})
		}
	}

	credCtx, credPlan, credErr := PlanProfileCredentials(cfg, rc, res.Inputs, &res.Sel)
	rc.Context = credCtx
	if credErr != nil {
		add("credential.plan-failed", rc.Name, doctor.SeverityError, fmt.Sprintf("credentials cannot be planned: %v; launch would fail", credErr))
	}
	for _, b := range credPlan.Bindings {
		if gw, ok := rc.Context.Gateways[b.Name]; ok {
			if err := config.ValidateGatewayTarget(b.Name, gw); err != nil {
				add("gateway.target-refused", b.Name, doctor.SeverityError, fmt.Sprintf("%v; launch would fail", err))
			}
		}
		if inside || b.Store == "" || b.Optional {
			continue
		}
		secPath := config.ResolveSecretPath(b.Store)
		if _, err := os.Stat(secPath); err != nil {
			add("credential.store-missing", b.Name, doctor.SeverityError,
				fmt.Sprintf("credential %q reads secret store %q, which does not exist; launch would fail", b.Name, b.Store),
				fmt.Sprintf("Create it with: aide secrets create %s", b.Store))
		} else if keys, known := secrets.KeyNames(secPath); known && !slices.Contains(keys, b.Key) {
			add("credential.key-missing", b.Name, doctor.SeverityError,
				fmt.Sprintf("credential %q needs key %q, which store %q does not have; launch would fail", b.Name, b.Key, b.Store),
				fmt.Sprintf("Add %s to the store with: aide secrets edit %s", b.Key, b.Store))
		}
	}
	harnessName := cfg.HarnessOf(rc.Context.Agent)
	if d, ok := harness.Lookup(harnessName); ok && d.Reach != harness.ReachMulti && res.Sel.Gateway.Source == SourceUnset {
		add("credential.choice-pending", rc.Name, doctor.SeverityWarning,
			fmt.Sprintf("%s has gateways marked but none chosen; a launch without a terminal fails", harnessName),
			fmt.Sprintf("Run: aide gateway use <name|none> --agent %s", harnessName))
	}

	agent := rc.Context.Agent
	if binary, err := ResolveAgentBinary(cfg, agent); err == nil {
		if _, err := lookPath(binary); err != nil {
			add("agent.not-found", agent, doctor.SeverityError, fmt.Sprintf("agent %q binary %q not found on PATH; launch would fail", agent, binary),
				fmt.Sprintf("Install %s, or set agents.%s.binary", binary, agent))
		}
	}

	if !inside {
		if store := rc.Context.Secret; store != "" {
			if keys, err := secrets.ListRecipients(config.ResolveSecretPath(store)); err == nil && len(keys) == 1 {
				add("secret.single-recipient", store, doctor.SeverityTip,
					fmt.Sprintf("secret store %q is encrypted for one key only; losing it loses the secrets", store),
					fmt.Sprintf("Add a second key, such as a teammate's or a backup: aide secrets rotate %s --add-key <age-public-key>", store))
			}
			if keys, known := secrets.KeyNames(config.ResolveSecretPath(store)); known {
				for name, val := range rc.Context.Env {
					for _, m := range doctorSecretRef.FindAllStringSubmatch(strings.Join(doctorTemplateAction.FindAllString(val, -1), " "), -1) {
						if !slices.Contains(keys, m[1]) {
							add("secret.key-missing", rc.Name+"."+name, doctor.SeverityError,
								fmt.Sprintf("env var %s uses secret key %q, which store %q does not have; launch would fail", name, m[1], store),
								fmt.Sprintf("Add %s to the store with: aide secrets edit %s", m[1], store))
						}
					}
				}
			}
		}
	}

	dir := &doctor.Directory{
		CWD:           cwd,
		Profile:       rc.Name,
		MatchReason:   rc.MatchReason,
		Agent:         rc.Context.Agent,
		SecretStore:   rc.Context.Secret,
		ProjectConfig: doctorProjectFiles(cfg, res.Gate, home),
		Capabilities:  []doctor.DirCapability{},
		Guards:        []string{},
		Detected:      []string{},
	}

	sb, sbErr := ResolveSandbox(cfg, rc, SandboxInputs{
		ProjectRoot: projectRoot,
		HomeDir:     home,
		Getenv:      PreviewGetenv(rc.Context.Env, home),
		Variants:    sandbox.VariantSelectionOptions{Consent: consent.DefaultStore(), EnvLookup: PreviewGetenv(rc.Context.Env, home)},
	})
	if slices.Contains(rc.Context.Capabilities, guards.RetiredGuardGitRemote) {
		add("capability.retired", "capability:git-remote", doctor.SeverityTip,
			"the git-remote capability is retired and grants nothing; git remotes follow the sandbox's network rules",
			"Remove it: aide cap disable git-remote (add --global --profile "+rc.Name+" if the profile lists it)")
	}
	if sb.Config != nil && (slices.Contains(sb.Config.Guards, guards.RetiredGuardGitRemote) || slices.Contains(sb.Config.GuardsExtra, guards.RetiredGuardGitRemote)) {
		step := "Remove it: aide sandbox unguard git-remote (add --global --profile " + rc.Name + " if the profile lists it)"
		if ref := rc.Context.Sandbox; ref != nil && ref.ProfileName != "" {
			step = "Remove git-remote from guards or guards_extra in the named sandbox " + ref.ProfileName + " (sandboxes: in your aide config)"
		}
		add("capability.retired", "guard:git-remote", doctor.SeverityTip, "the git-remote guard is retired and grants nothing", step)
	}
	if sbErr != nil {
		add("sandbox.resolve-failed", rc.Name, doctor.SeverityError, fmt.Sprintf("%v; launch would fail", sbErr))
	}

	var active []string
	if sb.Caps != nil {
		var envAllow []string
		for _, c := range sb.Caps.Capabilities {
			prov := sb.Provenance[c.Name]
			dir.Capabilities = append(dir.Capabilities, doctor.DirCapability{Name: c.Name, Variants: append([]string{}, prov.Variants...)})
			active = append(active, c.Name)
			envAllow = append(envAllow, c.EnvAllow...)
			if prov.Reason == "default:non-interactive" {
				add("capability.consent-pending", c.Name, doctor.SeverityTip,
					fmt.Sprintf("%s found %s but uses its default variant until you choose", c.Name, prov.EvidenceSummary),
					"Run aide here once to choose, or see: aide cap variants")
			}
		}
		for _, w := range capability.CredentialWarnings(envAllow) {
			add("credential.warning", w, doctor.SeverityWarning, w)
		}
		for _, w := range capability.CompositionWarnings(sb.Caps.Capabilities) {
			add("capability.composition", w, doctor.SeverityWarning, w)
		}
	}

	var pol *sandbox.Policy
	dir.Network = "sandbox disabled"
	if sbErr != nil {
		dir.Network = "unknown: the sandbox does not resolve"
	} else if !sb.Disabled {
		paths := sandbox.Paths{
			ProjectRoot:  projectRoot,
			MainWorktree: aidectx.MainWorktree(cwd),
			RuntimeDir:   "/tmp/aide-preview",
			HomeDir:      home,
			TempDir:      os.TempDir(),
			Env:          previewPolicyEnvSlice(rc.Context.Env, home),
		}
		var pathWarnings []string
		var polErr error
		pol, pathWarnings, polErr = sandbox.PolicyFromConfig(sb.Config, paths)
		switch {
		case polErr != nil:
			add("sandbox.policy-failed", rc.Name, doctor.SeverityError, fmt.Sprintf("building the sandbox policy fails: %v; launch would fail", polErr))
		case pol != nil:
			dir.Guards, dir.Network = pol.Guards, string(pol.Network)
			here = append(here, doctorSandboxTips(rc.Name, pol)...)
			if sb.Caps != nil {
				here = append(here, doctorDeniedCapabilityPaths(rc.Name, sb.Caps.Capabilities, pol.ExtraDenied, home, "")...)
			}
		}
		var missing int
		for _, w := range pathWarnings {
			if strings.HasPrefix(w, "skipped: ") {
				missing++
				continue
			}
			add("sandbox.path-warning", w, doctor.SeverityTip, w)
		}
		if missing > 0 {
			add("sandbox.paths-missing", rc.Name, doctor.SeverityTip,
				fmt.Sprintf("%d granted sandbox paths do not exist and are skipped", missing),
				"See which with: aide sandbox show")
		}
	}

	if pristine != nil {
		here = append(here, doctorRedundantAllows(pristine, cfg, rc.Name, home)...)
	}

	var disabled []string
	if cfg.ProjectOverride != nil {
		disabled = cfg.ProjectOverride.DisabledCapabilities
	}
	var local *doctor.ProjectFile
	for i := range dir.ProjectConfig {
		if dir.ProjectConfig[i].Layer == config.LayerLocal {
			local = &dir.ProjectConfig[i]
		}
	}
	for _, match := range detectSuggestedCapabilities(projectRoot, cfg.Capabilities, active, disabled) {
		dir.Detected = append(dir.Detected, match.Name)
		here = append(here, doctor.SuggestedCapability(match.Name, match.Hint, append(slices.Clone(match.Cap.Readable), match.Cap.Writable...), rc.Name, local))
	}

	// Provisioning drift & unsupported capability checks.
	here = append(here, evaluateDoctorProvision(cfg, rc, configDir, opts.StateDir, home)...)

	// Live-session and staged override checks.
	diskAudit := collectOverrideAudit(here)
	var liveAudit *overrideAudit
	if opts.LiveState != nil {
		var liveFindings []doctor.Finding
		liveFindings, liveAudit = evaluateLiveStateFindings(cfg, rc, cwd, projectRoot, home, configDir, &diskAudit, opts.LiveState)
		here = append(here, liveFindings...)
	}
	if opts.Staged != nil && !opts.Staged.IsEmpty() {
		here = append(here, evaluateStagedFindings(cfg, rc, cwd, projectRoot, home, configDir, &diskAudit, liveAudit, opts.LiveState, opts.Staged)...)
	}

	return dir, here, nil
}

func evaluateDoctorProvision(cfg *config.Config, rc *aidectx.ResolvedContext, configDir, stateDir, home string) []doctor.Finding {
	var out []doctor.Finding
	add := func(id, subject string, sev doctor.Severity, msg string, steps ...string) {
		out = append(out, doctor.Finding{
			ID:       id,
			Subject:  subject,
			Profile:  rc.Name,
			Severity: sev,
			Message:  msg,
			Fix:      doctor.Fix{Steps: steps},
		})
	}

	prov, hasProv := provision.ProvisionerFor(rc.Context.Agent)
	agentDir := ""
	if hasProv && home != "" {
		pCtx := provision.Context{HomeDir: home, Env: rc.Context.Env}
		agentDir = provision.ResolveAgentDir(prov, pCtx)
	}
	if hasProv {
		if desired, derr := provision.ResolveDesired(cfg, rc.Name, agentDir, home); derr == nil {
			if !prov.SupportsPlugins() && len(desired.Plugins) > 0 {
				add("provision.unsupported-capability", rc.Name+".plugins", doctor.SeverityWarning,
					fmt.Sprintf("agent %q does not support plugins (%d declared) — sync will skip them", prov.Name(), len(desired.Plugins)),
					"Remove plugins from profile or switch to a plugin-capable agent")
			}
			if !prov.SupportsMCP() && len(desired.MCPServers) > 0 {
				add("provision.unsupported-capability", rc.Name+".mcp_servers", doctor.SeverityWarning,
					fmt.Sprintf("agent %q does not support MCP servers (%d declared) — sync will skip them", prov.Name(), len(desired.MCPServers)),
					"Remove mcp_servers from profile or switch to an MCP-capable agent")
			}
			if !prov.SupportsHooks() && len(desired.Hooks) > 0 {
				add("provision.unsupported-capability", rc.Name+".hooks", doctor.SeverityWarning,
					fmt.Sprintf("agent %q does not support hooks (%d declared) — sync will skip them", prov.Name(), len(desired.Hooks)),
					"Remove hooks from profile or switch to a hook-capable agent")
			}
		}
	}

	if d, _, derr := resolveProvisionDrift(cfg, configDir, stateDir, home, rc.Name, rc.Context.Agent, rc.Context.Env, agentDir); derr == nil {
		switch d {
		case provision.DriftNeverSynced:
			add("provision.never-synced", rc.Name, doctor.SeverityWarning,
				fmt.Sprintf("profile %q has declared plugins/MCP servers/hooks that have never been synced", rc.Name),
				"Run: aide sync --profile "+rc.Name)
		case provision.DriftConfigChanged:
			add("provision.drifted", rc.Name, doctor.SeverityWarning,
				fmt.Sprintf("profile %q provisioning config changed since last sync", rc.Name),
				"Run: aide sync --profile "+rc.Name)
		case provision.DriftNone:
		}
	}
	return out
}

func resolveProvisionStatePath(stateDir, homeDir string) string {
	var statePath string
	if homeDir != "" {
		statePath = provision.DefaultStatePath(homeDir)
	}
	if stateDir != "" && (homeDir == "" || filepath.Clean(stateDir) != filepath.Clean(fsutil.StateDir(homeDir))) {
		statePath = filepath.Join(stateDir, "managed.json")
	}
	return statePath
}

func resolveProvisionDrift(
	cfg *config.Config,
	configDir, stateDir, homeDir, profileName, agentName string,
	env map[string]string,
	agentDir string,
) (provision.DriftKind, string, error) {
	if os.Getenv("AIDE_SANDBOX") == "on" {
		return provision.DriftNone, "", nil
	}
	if homeDir == "" && stateDir == "" {
		return provision.DriftNone, "", nil
	}
	statePath := resolveProvisionStatePath(stateDir, homeDir)
	if statePath == "" {
		return provision.DriftNone, "", nil
	}
	if agentDir == "" && homeDir != "" {
		if prov, ok := provision.ProvisionerFor(agentName); ok {
			pCtx := provision.Context{HomeDir: homeDir, Env: env}
			agentDir = provision.ResolveAgentDir(prov, pCtx)
		}
	}
	cfgPath := filepath.Join(configDir, "config.yaml")
	d, err := provision.DriftStatus(cfg, cfgPath, statePath, profileName, agentDir, homeDir)
	if err != nil {
		return provision.DriftNone, "", err
	}
	return d, provision.DriftMessage(d, profileName), nil
}

type overrideAudit struct {
	credWarnings map[string]bool
	compWarnings map[string]bool
	deniedPaths  map[string]bool
}

func (a overrideAudit) clone() overrideAudit {
	out := overrideAudit{
		credWarnings: make(map[string]bool, len(a.credWarnings)),
		compWarnings: make(map[string]bool, len(a.compWarnings)),
		deniedPaths:  make(map[string]bool, len(a.deniedPaths)),
	}
	for k, v := range a.credWarnings {
		out.credWarnings[k] = v
	}
	for k, v := range a.compWarnings {
		out.compWarnings[k] = v
	}
	for k, v := range a.deniedPaths {
		out.deniedPaths[k] = v
	}
	return out
}

func collectOverrideAudit(findings []doctor.Finding) overrideAudit {
	a := overrideAudit{
		credWarnings: make(map[string]bool),
		compWarnings: make(map[string]bool),
		deniedPaths:  make(map[string]bool),
	}
	for _, f := range findings {
		switch f.ID {
		case "credential.warning":
			a.credWarnings[f.Subject] = true
		case "capability.composition":
			a.compWarnings[f.Subject] = true
		case "capability.path-denied":
			a.deniedPaths[f.Subject] = true
		}
	}
	return a
}

func evaluateLiveStateFindings(
	cfg *config.Config,
	rc *aidectx.ResolvedContext,
	cwd, projectRoot, home, configDir string,
	suppressed *overrideAudit,
	st *session.State,
) ([]doctor.Finding, *overrideAudit) {
	var out []doctor.Finding
	add := func(id, subject string, sev doctor.Severity, msg string, steps ...string) {
		out = append(out, doctor.Finding{
			ID:       id,
			Subject:  subject,
			Profile:  rc.Name,
			ScopeTag: "live",
			Severity: sev,
			Message:  msg,
			Fix:      doctor.Fix{Steps: steps},
		})
	}

	if st.UnrestrictedNetwork || st.NetworkMode == "unrestricted" {
		add("sandbox.network-unrestricted", rc.Name, doctor.SeverityWarning,
			"live session network is unrestricted (inbound and outbound)",
			"Reset network mode in the session modal or restart without -N")
	}
	if st.AutoApprove != nil && *st.AutoApprove {
		add("session.auto-approve", rc.Name, doctor.SeverityWarning,
			"auto-approve is enabled for the live session",
			"Toggle auto-approve off in the session modal or restart without --auto-approve")
	}

	out = append(out, evaluateStateOverrides(cfg, rc, cwd, projectRoot, home, configDir, suppressed, st, nil, "live")...)
	audit := collectOverrideAudit(out)
	return out, &audit
}

func evaluateStagedFindings(
	cfg *config.Config,
	rc *aidectx.ResolvedContext,
	cwd, projectRoot, home, configDir string,
	diskAudit, liveAudit *overrideAudit,
	liveState *session.State,
	cs *session.ChangeSet,
) []doctor.Finding {
	var out []doctor.Finding
	add := func(id, subject string, sev doctor.Severity, msg string, steps ...string) {
		out = append(out, doctor.Finding{
			ID:       id,
			Subject:  subject,
			Profile:  rc.Name,
			ScopeTag: "staged",
			Severity: sev,
			Message:  msg,
			Fix:      doctor.Fix{Steps: steps},
		})
	}

	vars := session.PathVars{
		Home:        home,
		ConfigDir:   configDir,
		ProjectRoot: projectRoot,
		RuntimeDir:  "/tmp/aide-preview",
	}
	if err := cs.ValidateWithConfigVars(cfg, rc.Name, vars); err != nil {
		add("staged.invalid", rc.Name, doctor.SeverityError,
			fmt.Sprintf("staged changes are invalid: %v", err))
	}
	if (cs.UnrestrictedNetwork != nil && *cs.UnrestrictedNetwork) || cs.NetworkMode == "unrestricted" {
		add("sandbox.network-unrestricted", rc.Name, doctor.SeverityWarning,
			"staged change sets network to unrestricted (inbound and outbound)")
	}
	if cs.AutoApprove != nil && *cs.AutoApprove {
		add("session.auto-approve", rc.Name, doctor.SeverityWarning,
			"staged change enables auto-approve")
	}

	if !hasCapOrSandboxChange(cs) {
		return out
	}

	baseState := session.State{}
	if liveState != nil {
		baseState = liveState.Clone()
	}
	stagedState, err := cs.Apply(baseState)
	if err != nil {
		// If merging onto liveState failed, evaluate cs against a fresh State
		// so valid sandbox/capability portions still surface diagnostics.
		stagedState = session.State{
			WithCaps:            slices.Clone(cs.WithCaps),
			WithoutCaps:         slices.Clone(cs.WithoutCaps),
			Variants:            cloneVariantsMap(cs.Variants),
			ExtraReadable:       slices.Clone(cs.ExtraReadable),
			ExtraWritable:       slices.Clone(cs.ExtraWritable),
			ExtraDenied:         slices.Clone(cs.ExtraDenied),
			NetworkMode:         cs.NetworkMode,
			UnrestrictedNetwork: cs.UnrestrictedNetwork != nil && *cs.UnrestrictedNetwork,
			AllowPorts:          slices.Clone(cs.AllowPorts),
			Unguard:             slices.Clone(cs.Unguard),
		}
	}

	suppressed := diskAudit.clone()
	if liveAudit != nil {
		csCreds := stagedCredWarnings(cfg, rc, projectRoot, home, cs)
		for k := range liveAudit.credWarnings {
			if !csCreds[k] {
				suppressed.credWarnings[k] = true
			}
		}
		for k := range liveAudit.compWarnings {
			suppressed.compWarnings[k] = true
		}
		if len(cs.ExtraDenied) == 0 && len(cs.WithCaps) == 0 {
			for k := range liveAudit.deniedPaths {
				suppressed.deniedPaths[k] = true
			}
		}
	}

	out = append(out, evaluateStateOverrides(cfg, rc, cwd, projectRoot, home, configDir, &suppressed, &stagedState, cs.Reguard, "staged")...)
	return out
}

func hasCapOrSandboxChange(cs *session.ChangeSet) bool {
	return len(cs.WithCaps) > 0 ||
		len(cs.WithoutCaps) > 0 ||
		len(cs.Variants) > 0 ||
		len(cs.ExtraReadable) > 0 ||
		len(cs.ExtraWritable) > 0 ||
		len(cs.ExtraDenied) > 0 ||
		len(cs.Unguard) > 0 ||
		len(cs.Reguard) > 0 ||
		cs.NetworkMode != "" ||
		cs.UnrestrictedNetwork != nil ||
		len(cs.AllowPorts) > 0
}

func stagedCredWarnings(cfg *config.Config, rc *aidectx.ResolvedContext, projectRoot, home string, cs *session.ChangeSet) map[string]bool {
	out := make(map[string]bool)
	if len(cs.WithCaps) == 0 {
		return out
	}
	capSet, _, _, err := sandbox.ResolveCapabilitiesWithVariants(cs.WithCaps, cfg, sandbox.VariantSelectionOptions{
		CLIOverrides: cs.Variants,
		ProjectRoot:  projectRoot,
		FS:           os.DirFS(projectRoot),
		Consent:      consent.DefaultStore(),
		EnvLookup:    PreviewGetenv(rc.Context.Env, home),
	})
	if err != nil || capSet == nil {
		return out
	}
	var envAllow []string
	for _, c := range capSet.Capabilities {
		envAllow = append(envAllow, c.EnvAllow...)
	}
	for _, w := range capability.CredentialWarnings(envAllow) {
		out[w] = true
	}
	return out
}

func evaluateStateOverrides(
	cfg *config.Config,
	rc *aidectx.ResolvedContext,
	cwd, projectRoot, home, configDir string,
	suppressed *overrideAudit,
	st *session.State,
	reguard []string,
	scopeTag string,
) []doctor.Finding {
	hasOverrides := len(st.WithCaps) > 0 || len(st.WithoutCaps) > 0 || len(st.Variants) > 0 ||
		len(st.ExtraReadable) > 0 || len(st.ExtraWritable) > 0 || len(st.ExtraDenied) > 0 ||
		len(st.Unguard) > 0 || len(reguard) > 0 || st.NetworkMode != "" ||
		st.UnrestrictedNetwork || len(st.AllowPorts) > 0
	if !hasOverrides {
		return nil
	}

	var out []doctor.Finding
	ovRes, err := ResolveSandbox(cfg, rc, SandboxInputs{
		ProjectRoot:         projectRoot,
		HomeDir:             home,
		Getenv:              PreviewGetenv(rc.Context.Env, home),
		WithCaps:            st.WithCaps,
		WithoutCaps:         st.WithoutCaps,
		UnrestrictedNetwork: st.UnrestrictedNetwork,
		Variants: sandbox.VariantSelectionOptions{
			CLIOverrides: st.Variants,
			Consent:      consent.DefaultStore(),
			EnvLookup:    PreviewGetenv(rc.Context.Env, home),
		},
	})
	if err != nil {
		out = append(out, doctor.Finding{
			ID:       "sandbox.resolve-failed",
			Subject:  rc.Name,
			Profile:  rc.Name,
			ScopeTag: scopeTag,
			Severity: doctor.SeverityError,
			Message:  fmt.Sprintf("%s capabilities or sandbox fail to resolve: %v", scopeTag, err),
		})
		return out
	}

	if ovRes.Caps != nil {
		var envAllow []string
		for _, c := range ovRes.Caps.Capabilities {
			envAllow = append(envAllow, c.EnvAllow...)
		}
		for _, w := range capability.CredentialWarnings(envAllow) {
			if suppressed != nil && suppressed.credWarnings[w] {
				continue
			}
			out = append(out, doctor.Finding{
				ID:       "credential.warning",
				Subject:  w,
				Profile:  rc.Name,
				ScopeTag: scopeTag,
				Severity: doctor.SeverityWarning,
				Message:  w,
			})
		}
		for _, w := range capability.CompositionWarnings(ovRes.Caps.Capabilities) {
			if suppressed != nil && suppressed.compWarnings[w] {
				continue
			}
			out = append(out, doctor.Finding{
				ID:       "capability.composition",
				Subject:  w,
				Profile:  rc.Name,
				ScopeTag: scopeTag,
				Severity: doctor.SeverityWarning,
				Message:  w,
			})
		}
	}

	if !ovRes.Disabled {
		vars := session.PathVars{
			Home:        home,
			ConfigDir:   configDir,
			ProjectRoot: projectRoot,
			RuntimeDir:  "/tmp/aide-preview",
		}
		sbCfg := applySessionSandboxOverrides(ovRes.Config, st, false, cfg.NeverAllow, vars)
		if len(reguard) > 0 && sbCfg != nil && len(sbCfg.Unguard) > 0 {
			reguardSet := make(map[string]bool)
			for _, r := range reguard {
				for _, exp := range guards.ExpandGuardName(r) {
					reguardSet[exp] = true
				}
			}
			sbCfg.Unguard = slices.DeleteFunc(slices.Clone(sbCfg.Unguard), func(g string) bool {
				return reguardSet[g]
			})
		}
		pol, _, perr := sandbox.PolicyFromConfig(sbCfg, sandbox.Paths{
			ProjectRoot:  projectRoot,
			MainWorktree: aidectx.MainWorktree(cwd),
			RuntimeDir:   "/tmp/aide-preview",
			HomeDir:      home,
			TempDir:      os.TempDir(),
			Env:          previewPolicyEnvSlice(rc.Context.Env, home),
		})
		if perr != nil {
			out = append(out, doctor.Finding{
				ID:       "sandbox.policy-failed",
				Subject:  rc.Name,
				Profile:  rc.Name,
				ScopeTag: scopeTag,
				Severity: doctor.SeverityError,
				Message:  fmt.Sprintf("%s sandbox overrides fail policy evaluation: %v", scopeTag, perr),
			})
		} else if pol != nil && ovRes.Caps != nil {
			for _, f := range doctorDeniedCapabilityPaths(rc.Name, ovRes.Caps.Capabilities, pol.ExtraDenied, home, scopeTag) {
				if suppressed != nil && suppressed.deniedPaths[f.Subject] {
					continue
				}
				out = append(out, f)
			}
		}
	}

	return out
}

func doctorProjectFiles(cfg *config.Config, gate ProjectGate, home string) []doctor.ProjectFile {
	statuses := buildProjectLayerStatuses(cfg, gate, home)
	files := make([]doctor.ProjectFile, 0, len(statuses))
	for _, s := range statuses {
		files = append(files, doctor.ProjectFile{Layer: s.Layer, Path: s.Path, State: s.State})
	}
	return files
}

func doctorRedundantAllows(cfg, applied *config.Config, profile, home string) []doctor.Finding {
	var out []doctor.Finding
	if ref := cfg.Contexts[profile].Sandbox; ref != nil {
		if ref.ProfileName != "" {
			if sp, ok := cfg.Sandboxes[ref.ProfileName]; ok {
				out = append(out, doctor.RedundantAllows(&sp, home, doctor.Scope{Profile: profile, Named: ref.ProfileName})...)
			}
		} else {
			out = append(out, doctor.RedundantAllows(ref.Inline, home, doctor.Scope{Profile: profile, Global: true})...)
		}
	}
	for _, l := range cfg.ProjectLayers {
		if !slices.ContainsFunc(applied.ProjectLayers, func(a config.ProjectLayer) bool { return a.Path == l.Path && !a.Rejected }) {
			continue
		}
		var raw config.ProjectOverride
		if err := yaml.Unmarshal(l.Contents, &raw); err != nil {
			continue
		}
		base, _ := config.CheckoutRoot(filepath.Dir(l.Path))
		s := doctor.Scope{Profile: profile, Inherited: l.Source == config.LayerInherited, Source: fsutil.Tilde(l.Path, home), Base: base}
		out = append(out, doctor.RedundantAllows(raw.Sandbox, home, s)...)
	}
	return out
}

func doctorSandboxTips(profile string, pol *sandbox.Policy) []doctor.Finding {
	var out []doctor.Finding
	if pol.Network == "unrestricted" {
		out = append(out, doctor.Finding{
			ID: "sandbox.network-unrestricted", Subject: profile, Profile: profile, Severity: doctor.SeverityTip,
			Message: "the agent's network is unrestricted, inbound and outbound",
			Fix: doctor.Fix{Steps: []string{
				"If it only needs web access: aide sandbox network outbound, then aide sandbox ports 443",
				"If the network capability opened it, disable that instead: aide cap disable network",
			}},
		})
	}
	var off []string
	for _, g := range guards.AllGuards() {
		if g.Type() == "opt-in" && !slices.Contains(pol.Guards, g.Name()) {
			off = append(off, g.Name())
		}
	}
	if len(off) > 0 {
		out = append(out, doctor.Finding{
			ID: "sandbox.opt-in-guards", Subject: profile, Profile: profile, Severity: doctor.SeverityTip,
			Message: "opt-in guards available but off: " + strings.Join(off, ", "),
			Fix:     doctor.Fix{Steps: []string{"See what each protects with: aide sandbox guards", "Turn one on with: aide sandbox guard <name>"}},
		})
	}
	return out
}

var doctorGPULibraryMarkers = func() []capability.Marker {
	var ms []capability.Marker
	for _, lib := range []string{"torch", "jax", "tensorflow", "moderngl", "cupy"} {
		ms = append(ms,
			capability.Marker{Contains: capability.ContainsSpec{File: "requirements.txt", Pattern: lib}},
			capability.Marker{Contains: capability.ContainsSpec{File: "pyproject.toml", Pattern: lib}},
			capability.Marker{GlobContains: capability.GlobContainsSpec{Glob: "*.py", Pattern: "import " + lib}},
		)
	}
	return ms
}()

func doctorDeniedCapabilityPaths(profile string, caps []capability.ResolvedCapability, denied []string, home, scopeTag string) []doctor.Finding {
	var out []doctor.Finding
	for _, c := range caps {
		for _, p := range append(slices.Clone(c.Readable), c.Writable...) {
			path := fsutil.ExpandHome(p, home)
			for _, d := range denied {
				if fsutil.IsUnderDir(path, fsutil.ExpandHome(d, home)) {
					out = append(out, doctor.Finding{
						ID:       "capability.path-denied",
						Subject:  c.Name + ":" + p,
						Profile:  profile,
						ScopeTag: scopeTag,
						Severity: doctor.SeverityWarning,
						Message:  fmt.Sprintf("the %s capability grants %s, but denied_extra %s blocks it", c.Name, p, d),
						Fix:      doctor.Fix{Steps: []string{fmt.Sprintf("Drop %s from denied_extra, or disable %s: aide cap disable %s", d, c.Name, c.Name)}},
					})
				}
			}
		}
	}
	return out
}

func doctorLayerPath(cfg *config.Config, source, display string) string {
	for _, l := range cfg.ProjectLayers {
		if l.Source == source {
			return l.Path
		}
	}
	return display
}
