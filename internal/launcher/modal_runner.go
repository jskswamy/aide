package launcher

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"io"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"sync"
	"sync/atomic"

	"github.com/jskswamy/aide/internal/approvalstore"
	"github.com/jskswamy/aide/internal/capability"
	"github.com/jskswamy/aide/internal/config"
	"github.com/jskswamy/aide/internal/doctor"
	"github.com/jskswamy/aide/internal/envscrub"
	"github.com/jskswamy/aide/internal/homepath"
	"github.com/jskswamy/aide/internal/provision"
	"github.com/jskswamy/aide/internal/sandbox"
	"github.com/jskswamy/aide/internal/secrets"
	"github.com/jskswamy/aide/internal/session"
	"github.com/jskswamy/aide/internal/sessionctl"
	"github.com/jskswamy/aide/internal/sessionhost"
	"github.com/jskswamy/aide/internal/status"
	"github.com/jskswamy/aide/internal/trust"
	"github.com/jskswamy/aide/internal/tui"
	"github.com/jskswamy/aide/internal/tui/dashboard"
	"github.com/jskswamy/aide/internal/tui/modal"
)

type launcherModalRunner struct {
	launcher    *Launcher
	cwd         string
	homeDir     string
	projectRoot string
}

func (l *Launcher) newModalRunner(cwd, homeDir, projectRoot string) sessionhost.ModalRunner {
	return &launcherModalRunner{
		launcher:    l,
		cwd:         cwd,
		homeDir:     homeDir,
		projectRoot: projectRoot,
	}
}

func (r *launcherModalRunner) Run(ctx context.Context, req sessionhost.ModalRequest) (sessionhost.ModalResult, error) {
	return r.RunWithAction(ctx, req, sessionhost.HotkeyModal)
}

func (r *launcherModalRunner) RunWithAction(ctx context.Context, req sessionhost.ModalRequest, action sessionhost.HotkeyAction) (sessionhost.ModalResult, error) {
	home := req.HomeDir
	if home == "" {
		home = r.homeDir
	}
	baselineSnap := snapshotModalDiskConfig(r.launcher.configDir(), r.cwd, home, r.launcher.trustStore())
	var configChanged atomic.Bool

	var sharedBridge *tui.PipeInputBridge
	if action == sessionhost.HotkeyConfig && req.Input != nil {
		if _, isFile := req.Input.(*os.File); !isFile {
			sharedBridge = tui.NewPipeInputBridge(req.Input)
			defer sharedBridge.Close()
		}
	}

	var (
		sizeMu      sync.Mutex
		curCols     = req.Cols
		curRows     = req.Rows
		muxResizeCh chan [2]int
	)
	getLatestSize := func() (int, int) {
		sizeMu.Lock()
		defer sizeMu.Unlock()
		return curCols, curRows
	}
	if req.ResizeCh != nil {
		muxResizeCh = make(chan [2]int, 1)
		pumpDone := make(chan struct{})
		pumpCtx, pumpCancel := context.WithCancel(ctx)
		defer func() {
			pumpCancel()
			<-pumpDone
		}()
		go func() {
			defer close(pumpDone)
			defer close(muxResizeCh)
			for {
				select {
				case <-pumpCtx.Done():
					return
				case sz, ok := <-req.ResizeCh:
					if !ok {
						return
					}
					if sz[0] > 0 && sz[1] > 0 {
						sizeMu.Lock()
						curCols, curRows = sz[0], sz[1]
						sizeMu.Unlock()
					}
					pushLatestResize(muxResizeCh, sz)
				}
			}
		}()
	}

	openDashboard := func(dctx context.Context) error {
		dashReq := req
		dashReq.Cols, dashReq.Rows = getLatestSize()
		if muxResizeCh != nil {
			dashReq.ResizeCh = muxResizeCh
		}
		if bridged := tui.BridgedInputFromContext(dctx); bridged != nil {
			dashReq.Input = bridged
		}
		var err error
		if r.launcher.DashboardRunner != nil {
			err = r.launcher.DashboardRunner(dctx, dashReq)
		} else {
			err = r.runDefaultDashboard(dctx, dashReq)
		}
		if err == nil {
			afterSnap := snapshotModalDiskConfig(r.launcher.configDir(), r.cwd, home, r.launcher.trustStore())
			configChanged.Store(!maps.Equal(baselineSnap, afterSnap))
		}
		return err
	}

	if action == sessionhost.HotkeyConfig {
		dashCtx := ctx
		cleanDashInput := func() {}
		if sharedBridge != nil {
			pr, clean, berr := sharedBridge.NextPipe(dashCtx)
			if berr != nil {
				return sessionhost.ModalResult{Outcome: sessionhost.ModalOutcomeClose}, berr
			}
			dashCtx = tui.WithBridgedInput(dashCtx, pr)
			cleanDashInput = clean
		}
		err := openDashboard(dashCtx)
		cleanDashInput()
		if err != nil {
			return sessionhost.ModalResult{Outcome: sessionhost.ModalOutcomeClose}, err
		}
		if !configChanged.Load() {
			return sessionhost.ModalResult{Outcome: sessionhost.ModalOutcomeClose}, nil
		}
		if req.Output != nil {
			_, _ = io.WriteString(req.Output, "\x1b[0m\x1b[r\x1b[H\x1b[2J")
		}
	}

	reg := capability.Builtins()
	initialShowInfo := config.ShowInfoAlways
	if cfg, err := config.Load(r.launcher.configDir(), r.cwd); err == nil && cfg != nil {
		reg = capability.MergedRegistry(capability.FromConfigDefs(cfg.Capabilities))
		var projPrefs *config.Preferences
		if cfg.ProjectOverride != nil {
			projPrefs = cfg.ProjectOverride.Preferences
		}
		initialShowInfo = config.ResolvePreferences(cfg.Preferences, projPrefs).ShowInfo.EffectiveMode()
	}

	deps := modal.Deps{
		Inspect:    req.Inspect,
		StateDir:   req.StateDir,
		HomeDir:    home,
		RuntimeDir: req.RuntimeDir,
		ConfigDir:  r.launcher.configDir(),
		HostPID:    req.HostPID,
		Runtime: modal.RuntimeDeps{
			ListTrustReviews: r.listTrustReviews,
			ListSecretStores: r.listSecretStores,
			ListSecretKeys:   r.listSecretKeys,
		},
		Usage: modal.UsageDeps{
			StateDir:    req.StateDir,
			ConfigDir:   r.launcher.configDir(),
			LoadUsage:   modal.DefaultUsageLoader(req.StateDir, r.launcher.configDir(), home),
			RunDiagnose: modal.DefaultDiagnoseWriter(diagCacheDirFor(home), req.BuildDiagnose),
		},
		Sessions: modal.SessionsDeps{
			SelfPID:  req.HostPID,
			StateDir: req.StateDir,
			Discover: sessionctl.Discover,
			InspectPeer: func(pctx context.Context, sockPath string) (sessionctl.InspectResponse, error) {
				return sessionctl.NewClient(sockPath).Inspect(pctx)
			},
		},
		Status: modal.StatusDeps{
			ShowInfoMode: initialShowInfo,
			BuildSnapshot: func(_ context.Context, draft *modal.DraftState) *status.Snapshot {
				live := req.SessionState
				if draft != nil {
					live = draft.Baseline
					if cs := draft.ChangeSetPtr(); cs != nil {
						if next, aerr := cs.Apply(live); aerr == nil {
							live = next
						}
					}
				}
				snap, berr := BuildStatusSnapshot(SnapshotOptions{
					CWD:          r.cwd,
					HomeDir:      home,
					ConfigDir:    r.launcher.configDir(),
					StateDir:     req.StateDir,
					Profile:      live.Profile,
					LiveSession:  &live,
					LookPath:     r.launcher.LookPath,
					TrustStore:   r.launcher.trustStore(),
					ConsentStore: r.launcher.ConsentStore,
				})
				if berr != nil {
					return nil
				}
				return snap
			},
			LoadDoctor: func(_ context.Context, draft *modal.DraftState) (doctor.Report, error) {
				live := req.SessionState
				var staged *session.ChangeSet
				if draft != nil {
					live = draft.Baseline
					staged = draft.ChangeSetPtr()
				}
				return EvaluateDoctor(DoctorOptions{
					CWD:        r.cwd,
					HomeDir:    home,
					ConfigDir:  r.launcher.configDir(),
					StateDir:   req.StateDir,
					Profile:    live.Profile,
					LookPath:   r.launcher.LookPath,
					TrustStore: r.launcher.trustStore(),
					LiveState:  &live,
					Staged:     staged,
				}), nil
			},
			CycleShowInfo: func(_ context.Context) (config.ShowInfoMode, error) {
				globalCfg, cerr := config.LoadQuiet(r.launcher.configDir(), "")
				if cerr != nil {
					return "", cerr
				}
				cur := config.ShowInfoAlways
				if globalCfg.Preferences != nil {
					cur = globalCfg.Preferences.ShowInfo.EffectiveMode()
				}
				var next config.ShowInfoMode
				switch cur {
				case config.ShowInfoAlways:
					next = config.ShowInfoWarnings
				case config.ShowInfoWarnings:
					next = config.ShowInfoOff
				default:
					next = config.ShowInfoAlways
				}
				if serr := saveGlobalShowInfo(r.launcher.configDir(), next); serr != nil {
					return "", serr
				}
				return next, nil
			},
			RunDiagnose: func(dctx context.Context) (string, error) {
				dr, derr := modal.DefaultDiagnoseWriter(diagCacheDirFor(home), req.BuildDiagnose)(dctx)
				if derr != nil {
					return "", derr
				}
				return dr.Path, dr.Err
			},
		},
		ApproveTrust: func(_ context.Context, approvals []modal.TrustApproval) error {
			_, err := r.approveTrustWithRollback(approvals)
			return err
		},
		ApplyDirectoryGrants: func(actx context.Context, grants []modal.DirectoryGrantIntent) error {
			return r.applyDirectoryGrants(actx, req.SessionState.Profile, req.Staged, grants)
		},
		CreateCustomCapability: func(_ context.Context, spec modal.CustomCapabilitySpec) (capability.Capability, error) {
			return r.createCustomCapability(home, req.RuntimeDir, spec)
		},
		ValidateRestart: req.ValidateRestart,
		OpenDashboard:   openDashboard,
		ReloadState: func(_ context.Context) (map[string]capability.Capability, *sessionctl.InspectResponse) {
			return r.reloadState(req)
		},
	}

	var observedEPERMs []modal.ObservedEPERM
	if len(req.ObservedEPERMs) > 0 {
		observedEPERMs = make([]modal.ObservedEPERM, len(req.ObservedEPERMs))
		for i, rec := range req.ObservedEPERMs {
			observedEPERMs[i] = modal.ObservedEPERM{
				Path:  rec.Path,
				Write: rec.Write,
				Line:  rec.Line,
			}
		}
	}

	initialTab, initialSection := modalTargetForAction(action)
	if req.InitialTab != "" {
		initialTab = req.InitialTab
		initialSection = req.InitialSection
	} else if req.InitialSection != "" {
		initialSection = req.InitialSection
	}
	curW, curH := getLatestSize()
	var modalResizeCh <-chan [2]int
	if muxResizeCh != nil {
		modalResizeCh = muxResizeCh
	}
	mReq := modal.Request{
		PlainBackdrop:      req.PlainBackdrop,
		ObservedEPERMs:     observedEPERMs,
		Cols:               curW,
		Rows:               curH,
		Hotkey:             req.Hotkey,
		InitialTab:         initialTab,
		InitialSection:     initialSection,
		SessionState:       req.SessionState,
		Staged:             req.Staged,
		Input:              req.Input,
		InputBridge:        sharedBridge,
		Output:             req.Output,
		ResizeCh:           modalResizeCh,
		CurrentSize:        getLatestSize,
		CapabilityRegistry: reg,
		ConfigUpdated:      configChanged.Load(),
		ConfigChanged:      configChanged.Load,
		Deps:               deps,
		ValidateApply: func(vctx context.Context, draft *modal.DraftState) error {
			if draft == nil {
				return errors.New("modal: draft state unavailable")
			}
			cs := draft.ChangeSetPtr()
			if cs != nil {
				if err := cs.Validate(); err != nil {
					return err
				}
			}
			approvals := sortedTrustApprovals(draft.TrustApprovals)
			rollback, err := r.approveTrustWithRollback(approvals)
			if err != nil {
				return err
			}
			defer rollback()
			if req.ValidateRestart != nil {
				return req.ValidateRestart(vctx, cs)
			}
			return nil
		},
	}

	res, err := modal.Run(ctx, mReq)
	if err != nil {
		return sessionhost.ModalResult{Outcome: sessionhost.ModalOutcomeClose}, err
	}

	out := sessionhost.ModalResult{
		ChangeSet:     res.ChangeSet,
		ForwardBytes:  res.ForwardBytes,
		TargetSection: res.TargetRoute,
	}
	switch res.Outcome {
	case modal.OutcomeForwardHotkey:
		out.Outcome = sessionhost.ModalOutcomeForwardHotkey
	case modal.OutcomeOpenDashboard:
		out.Outcome = sessionhost.ModalOutcomeOpenDashboard
	case modal.OutcomeRestart:
		out.Outcome = sessionhost.ModalOutcomeRestart
		if len(res.TrustApprovals) > 0 {
			approvals := slices.Clone(res.TrustApprovals)
			out.BeforeRestart = func(_ context.Context) (func(), error) {
				return r.approveTrustWithRollback(approvals)
			}
		}
		if res.ChangeSet != nil && res.ChangeSet.Scope != "" && res.ChangeSet.Scope != session.ScopeSession && len(res.DirectoryGrants) > 0 {
			csCopy := *res.ChangeSet
			grants := slices.Clone(res.DirectoryGrants)
			baseProfile := req.SessionState.Profile
			out.AfterRestart = func(actx context.Context) error {
				return r.applyDirectoryGrants(actx, baseProfile, &csCopy, grants)
			}
		}
	default:
		out.Outcome = sessionhost.ModalOutcomeClose
	}
	return out, nil
}

func (r *launcherModalRunner) reloadState(req sessionhost.ModalRequest) (map[string]capability.Capability, *sessionctl.InspectResponse) {
	cfg, err := config.Load(r.launcher.configDir(), r.cwd)
	if err != nil || cfg == nil {
		return nil, nil
	}
	reg := capability.MergedRegistry(capability.FromConfigDefs(cfg.Capabilities))
	if req.Inspect == nil {
		return reg, nil
	}
	inspCopy := *req.Inspect
	inspCopy.Available.Capabilities = buildCapabilitySummaries(reg)
	profileName := req.SessionState.Profile
	if profileName == "" {
		profileName = cfg.DefaultContext
	}
	if ctxCfg, ok := cfg.Contexts[profileName]; ok {
		inspCopy.Available.Gateways = buildGatewaySummaries(ctxCfg, req.SessionState.Gateway)
	} else {
		inspCopy.Available.Gateways = nil
	}

	home := req.HomeDir
	if home == "" {
		home = r.homeDir
	}
	var projPrefs *config.Preferences
	if cfg.ProjectOverride != nil {
		projPrefs = cfg.ProjectOverride.Preferences
	}
	showInfo := string(config.ResolvePreferences(cfg.Preferences, projPrefs).ShowInfo.EffectiveMode())
	inspCopy.Effective.ShowInfo = showInfo

	buildFn := r.launcher.makeBuildInspect(r.cwd, home, r.projectRoot, req.RuntimeDir)
	if fresh, berr := buildFn(context.Background(), req.SessionState, req.Staged, req.Inspect.Generation, req.Inspect.ChildPID, req.Inspect.HostState, req.Inspect.Meta); berr == nil && fresh != nil && !fresh.Effective.ConfigDrift {
		gen := inspCopy.Effective.Generation
		start := inspCopy.Effective.StartTime
		inspCopy.Effective = fresh.Effective
		if inspCopy.Effective.Generation == 0 {
			inspCopy.Effective.Generation = gen
		}
		if inspCopy.Effective.StartTime.IsZero() {
			inspCopy.Effective.StartTime = start
		}
		if inspCopy.Effective.ShowInfo == "" {
			inspCopy.Effective.ShowInfo = showInfo
		}
		if len(fresh.Available.Harnesses) > 0 {
			inspCopy.Available.Harnesses = fresh.Available.Harnesses
		}
		if len(fresh.Available.Guards) > 0 {
			inspCopy.Available.Guards = fresh.Available.Guards
		}
		if len(fresh.Available.NetworkModes) > 0 {
			inspCopy.Available.NetworkModes = fresh.Available.NetworkModes
		}
	} else {
		r.launcher.ensureProjectLayers(cfg)
		ts := r.launcher.trustStore()
		var trustFiles []sessionctl.TrustSummary
		for _, layer := range cfg.ProjectLayers {
			status := "trusted"
			if layer.Rejected {
				status = "untrusted"
				if ts != nil && ts.Check(layer.Path, layer.Contents) == trust.Denied {
					status = "denied"
				}
			}
			trustFiles = append(trustFiles, sessionctl.TrustSummary{
				Status: status,
				Path:   layer.Path,
			})
		}
		inspCopy.Effective.TrustFiles = trustFiles
		inspCopy.Effective.ConfigDrift = true
	}
	return reg, &inspCopy
}

func modalTargetForAction(action sessionhost.HotkeyAction) (tab, section string) {
	switch action {
	case sessionhost.HotkeyCapabilities:
		return "permissions", "capabilities"
	case sessionhost.HotkeySandbox:
		return "permissions", "paths"
	case sessionhost.HotkeyGateway:
		return "runtime", ""
	case sessionhost.HotkeyHarness:
		return "runtime", "harness"
	case sessionhost.HotkeyStatus:
		return "status", "posture"
	case sessionhost.HotkeyDiagnostics:
		return "status", "health"
	case sessionhost.HotkeyModal, sessionhost.HotkeyNone, sessionhost.HotkeyReload, sessionhost.HotkeyConfig:
		return "permissions", ""
	default:
		return "permissions", ""
	}
}

func (r *launcherModalRunner) listTrustReviews(_ context.Context) ([]modal.TrustFileReview, error) {
	cfg, err := config.Load(r.launcher.configDir(), r.cwd)
	if err != nil {
		return nil, err
	}
	r.launcher.ensureProjectLayers(cfg)
	if len(cfg.ProjectLayers) == 0 {
		return nil, nil
	}
	store := r.launcher.trustStore()
	reviews := make([]modal.TrustFileReview, 0, len(cfg.ProjectLayers))
	for _, layer := range cfg.ProjectLayers {
		fc := store.CheckContents(layer.Path, layer.Contents)
		display := homepath.Collapse(fc.Path, r.homeDir)
		ti := buildTrustInfo(display, layer.Source, layer.Override)
		target := ""
		if fc.Target != "" {
			target = homepath.Collapse(fc.Target, r.homeDir)
		}
		reviews = append(reviews, modal.TrustFileReview{
			Path:      fc.Path,
			Source:    layer.Source,
			Status:    fc.Status.String(),
			Target:    target,
			SHA256:    trust.FileHash(fc.Path, fc.Contents),
			Summary:   formatTrustWants(ti.Wants),
			DiffLines: nonEmptyContentLines(string(fc.Contents)),
			RawBytes:  slices.Clone(fc.Contents),
		})
	}
	return reviews, nil
}

func (r *launcherModalRunner) listSecretStores() ([]string, error) {
	pattern := filepath.Join(r.launcher.configDir(), "secrets", "*.enc.yaml")
	matches, err := filepath.Glob(pattern)
	if err != nil {
		return nil, err
	}
	stores := make([]string, 0, len(matches))
	for _, m := range matches {
		base := filepath.Base(m)
		name := strings.TrimSuffix(base, ".enc.yaml")
		if name != "" {
			stores = append(stores, name)
		}
	}
	sort.Strings(stores)
	return stores, nil
}

func (r *launcherModalRunner) listSecretKeys(store string) ([]string, error) {
	if store == "" || strings.ContainsAny(store, `/\`) || store == "." || store == ".." {
		return nil, fmt.Errorf("invalid secret store name %q", store)
	}
	path := filepath.Join(r.launcher.configDir(), "secrets", store+".enc.yaml")
	names, ok := secrets.KeyNames(path)
	if !ok {
		return nil, fmt.Errorf("secret store %q unreadable", store)
	}
	return names, nil
}

func (r *launcherModalRunner) approveTrustWithRollback(approvals []modal.TrustApproval) (func(), error) {
	if len(approvals) == 0 {
		return func() {}, nil
	}
	ts := r.launcher.trustStore()
	var undos []func()
	rollback := func() {
		for i := len(undos) - 1; i >= 0; i-- {
			undos[i]()
		}
	}

	for _, a := range approvals {
		canonical, cerr := trust.CanonicalPath(a.Path)
		if cerr != nil {
			rollback()
			return nil, fmt.Errorf("resolving %s: %w", a.Path, cerr)
		}
		diskBytes, rerr := os.ReadFile(canonical) // #nosec G304 -- user's .aide.yaml reviewed in modal
		if rerr != nil {
			rollback()
			return nil, fmt.Errorf("reading %s: %w", canonical, rerr)
		}
		if a.SHA256 != "" && trust.FileHash(canonical, diskBytes) != a.SHA256 {
			rollback()
			return nil, fmt.Errorf("file %s changed on disk since review; re-open modal to review", canonical)
		}
		prevStatus := ts.Check(canonical, diskBytes)
		if err := ts.Trust(canonical, diskBytes); err != nil {
			rollback()
			return nil, err
		}
		switch prevStatus {
		case trust.Denied:
			undos = append(undos, func() {
				_ = ts.Untrust(canonical, diskBytes)
				_ = ts.Deny(canonical)
			})
		case trust.Untrusted:
			undos = append(undos, func() {
				_ = ts.Untrust(canonical, diskBytes)
			})
		case trust.Trusted:
			// Already trusted; nothing to undo.
		}
	}
	return rollback, nil
}

func (r *launcherModalRunner) applyDirectoryGrants(
	_ context.Context,
	baseProfile string,
	cs *session.ChangeSet,
	grants []modal.DirectoryGrantIntent,
) error {
	if len(grants) == 0 || cs == nil || cs.Scope == "" || cs.Scope == session.ScopeSession {
		return nil
	}
	cfg, err := config.Load(r.launcher.configDir(), r.cwd)
	if err != nil {
		return fmt.Errorf("loading config for directory grants: %w", err)
	}
	profileName := baseProfile
	if profileName == "" {
		profileName = cfg.DefaultContext
	}
	ctxCfg, ok := cfg.Contexts[profileName]
	if !ok {
		return fmt.Errorf("profile %q not found", profileName)
	}
	harnessName := cfg.HarnessOf(ctxCfg.Agent)
	if cs.Harness != "" {
		harnessName = cs.Harness
	}
	prov, found := provision.ProvisionerFor(harnessName)
	if !found && ctxCfg.Agent != "" && ctxCfg.Agent != harnessName {
		prov, found = provision.ProvisionerFor(ctxCfg.Agent)
	}
	if !found {
		return nil
	}
	granter, ok := prov.(provision.DirectoryGranter)
	if !ok {
		return nil
	}

	pRoot := r.projectRoot
	if cs.Scope == session.ScopeProfile {
		pRoot = ""
	}
	pCtx, err := r.buildProvisionContext(cfg, profileName, harnessName, ctxCfg, pRoot)
	if err != nil {
		return err
	}

	var errs []error
	for _, g := range grants {
		if g.Revoke {
			if rerr := granter.RevokeDirectory(pCtx, g.Path); rerr != nil {
				errs = append(errs, rerr)
			}
			continue
		}
		if gerr := granter.GrantDirectory(pCtx, g.Path, g.Write); gerr != nil {
			errs = append(errs, gerr)
		}
	}
	return errors.Join(errs...)
}

// ResolveProvisionContext wraps provision.ResolveContext and, when the context
// launches sandboxed, layers in the agent module's launch-time env overrides
// (e.g. Claude's CLAUDE_CONFIG_DIR redirect on Linux) and ScrubNames.
func ResolveProvisionContext(
	cfg *config.Config,
	profileName string,
	ctxCfg config.Context,
	homeDir, projectRoot string,
) (provision.Context, error) {
	var envMap map[string]string
	if len(ctxCfg.Env) > 0 {
		envMap = make(map[string]string, len(ctxCfg.Env))
		for k, v := range ctxCfg.Env {
			if strings.Contains(v, "{{") {
				continue
			}
			envMap[k] = homepath.Expand(v, homeDir)
		}
	}
	harnessName := cfg.HarnessOf(ctxCfg.Agent)
	pCtx, err := provision.ResolveContext(profileName, harnessName, ctxCfg, homeDir, projectRoot, envMap)
	if err != nil {
		return pCtx, err
	}
	scrubNames := ScrubNames(cfg, homeDir)
	pCtx.ScrubEnv = scrubNames
	if _, disabled, sbErr := sandbox.ResolveSandboxRef(ctxCfg.Sandbox, cfg.Sandboxes); sbErr != nil || disabled {
		return pCtx, nil
	}

	env := make([]string, 0, len(pCtx.Env))
	for k, v := range pCtx.Env {
		env = append(env, k+"="+v)
	}
	env = append(env, envscrub.ScrubCredentials(os.Environ(), envscrub.Credentials(), scrubNames)...)
	overrides := SandboxAgentEnv(harnessName, homeDir, env)
	if len(overrides) == 0 {
		return pCtx, nil
	}
	merged := maps.Clone(pCtx.Env)
	if merged == nil {
		merged = map[string]string{}
	}
	for k, v := range overrides {
		if _, set := merged[k]; !set {
			merged[k] = v
		}
	}
	pCtx.Env = merged
	return pCtx, nil
}

func (r *launcherModalRunner) buildProvisionContext(
	cfg *config.Config,
	profileName, _ string,
	ctxCfg config.Context,
	projectRoot string,
) (provision.Context, error) {
	return ResolveProvisionContext(cfg, profileName, ctxCfg, r.homeDir, projectRoot)
}

func sortedTrustApprovals(m map[string]modal.TrustApproval) []modal.TrustApproval {
	if len(m) == 0 {
		return nil
	}
	out := make([]modal.TrustApproval, 0, len(m))
	for _, k := range slices.Sorted(maps.Keys(m)) {
		out = append(out, m[k])
	}
	return out
}

func nonEmptyContentLines(s string) []string {
	norm := strings.ReplaceAll(s, "\r\n", "\n")
	var out []string
	for _, line := range strings.Split(norm, "\n") {
		if strings.TrimSpace(line) != "" {
			out = append(out, line)
		}
	}
	return out
}

func (r *launcherModalRunner) createCustomCapability(home, runtimeDir string, spec modal.CustomCapabilitySpec) (capability.Capability, error) {
	name := strings.TrimSpace(spec.Name)
	if name == "" {
		return capability.Capability{}, errors.New("capability name cannot be empty")
	}
	if !config.IsGatewayName(name) {
		return capability.Capability{}, fmt.Errorf("capability name %q must start with letter/digit and use [a-zA-Z0-9_-]", name)
	}
	if _, isBuiltin := capability.Builtins()[name]; isBuiltin {
		return capability.Capability{}, fmt.Errorf("capability %q is a built-in and cannot be overridden", name)
	}

	rawPath := strings.TrimSpace(spec.Path)
	if rawPath == "" || strings.ContainsAny(rawPath, "\x00\r\n") {
		return capability.Capability{}, fmt.Errorf("invalid path %q", spec.Path)
	}

	cfg, err := config.Load(r.launcher.configDir(), r.cwd)
	if err != nil {
		return capability.Capability{}, fmt.Errorf("loading config for custom capability: %w", err)
	}
	if _, exists := cfg.Capabilities[name]; exists {
		return capability.Capability{}, fmt.Errorf("custom capability %q already exists", name)
	}

	vars := session.PathVars{
		Home:        home,
		ConfigDir:   r.launcher.configDir(),
		ProjectRoot: r.projectRoot,
		RuntimeDir:  runtimeDir,
	}
	if err := session.CheckControlPlanePath(rawPath, spec.Write, vars); err != nil {
		return capability.Capability{}, err
	}
	if session.MatchesNeverAllowWithVars(rawPath, cfg.NeverAllow, vars) {
		return capability.Capability{}, fmt.Errorf("path %q is blocked by never_allow", spec.Path)
	}

	storedPath := rawPath
	if home != "" {
		storedPath = homepath.Tilde(homepath.Expand(rawPath, home), home)
	}
	desc := strings.TrimSpace(spec.Description)
	if desc == "" {
		desc = fmt.Sprintf("Custom capability for %s", storedPath)
	}

	def := config.CapabilityDef{
		Description: desc,
	}
	if spec.Write {
		def.Writable = []string{storedPath}
	} else {
		def.Readable = []string{storedPath}
	}

	if cfg.Capabilities == nil {
		cfg.Capabilities = make(map[string]config.CapabilityDef)
	}
	cfg.Capabilities[name] = def
	cfg.ProfileSchema = true
	if err := config.WriteConfigTo(cfg, filepath.Join(r.launcher.configDir(), "config.yaml")); err != nil {
		return capability.Capability{}, err
	}
	return capability.FromConfigDefs(cfg.Capabilities)[name], nil
}

func snapshotModalDiskConfig(configDir, cwd, homeDir string, ts *trust.Store) map[string][32]byte {
	out := dashboard.SnapshotConfigFingerprints(configDir)
	if out == nil {
		out = make(map[string][32]byte)
	}
	if configDir != "" {
		if matches, err := filepath.Glob(filepath.Join(configDir, "secrets", "*.enc.yaml")); err == nil {
			for _, p := range matches {
				data, rerr := os.ReadFile(p) // #nosec G304 -- configDir is trusted aide config root
				if rerr != nil {
					continue
				}
				if rel, rerr := filepath.Rel(configDir, p); rerr == nil {
					out[filepath.ToSlash(rel)] = sha256.Sum256(data)
				}
			}
		}
	}

	if cwd != "" {
		disc := config.DiscoverProject(cwd)
		for _, p := range []string{disc.MainPath, disc.LocalPath} {
			if p == "" {
				continue
			}
			data, rerr := os.ReadFile(p) // #nosec G304 -- discovered .aide.yaml project config path
			if rerr != nil {
				continue
			}
			out["project:"+p] = sha256.Sum256(data)
			if ts != nil {
				fc := ts.CheckContents(p, data)
				out["trust:"+p] = sha256.Sum256([]byte(fc.Status.String() + ":" + fc.Path))
			}
		}
	}

	trustCandidates := []string{
		filepath.Join(approvalstore.DefaultRoot(), "trust.json"),
	}
	if configDir != "" {
		trustCandidates = append(trustCandidates, filepath.Join(configDir, "trust.json"))
	}
	if homeDir != "" {
		trustCandidates = append(trustCandidates,
			filepath.Join(homepath.XDG(os.Getenv("XDG_DATA_HOME"), homeDir, ".local/share"), "aide", "trust.json"),
			filepath.Join(homepath.XDG(os.Getenv("XDG_CONFIG_HOME"), homeDir, ".config"), "aide", "trust.json"),
		)
	}
	for _, p := range trustCandidates {
		if data, rerr := os.ReadFile(p); rerr == nil { // #nosec G304 -- bounded trust store metadata path
			out["trustfile:"+p] = sha256.Sum256(data)
		}
	}

	var provCandidates []string
	if homeDir != "" {
		provCandidates = append(provCandidates,
			provision.DefaultStatePath(homeDir),
			filepath.Join(homepath.XDG(os.Getenv("XDG_STATE_HOME"), homeDir, ".local/state"), "aide", "provision", "state.json"),
		)
		if stateDir := sessionctl.DefaultStateDir(homeDir); stateDir != "" {
			provCandidates = append(provCandidates, filepath.Join(stateDir, "managed.json"))
		}
	} else if xdgState := os.Getenv("XDG_STATE_HOME"); xdgState != "" {
		provCandidates = append(provCandidates, filepath.Join(xdgState, "aide", "provision", "state.json"))
	}
	for _, p := range provCandidates {
		if p == "" {
			continue
		}
		if data, rerr := os.ReadFile(p); rerr == nil { // #nosec G304 -- bounded provisioning state path
			out["provision:"+p] = sha256.Sum256(data)
		}
	}
	return out
}

func pushLatestResize(ch chan [2]int, sz [2]int) {
	for range 2 {
		select {
		case ch <- sz:
			return
		default:
			select {
			case <-ch:
			default:
			}
		}
	}
}

func diagCacheDirFor(homeDir string) string {
	if homeDir == "" {
		homeDir, _ = os.UserHomeDir()
	}
	return filepath.Join(homepath.XDG(os.Getenv("XDG_CACHE_HOME"), homeDir, ".cache"), "aide", "diagnose")
}
