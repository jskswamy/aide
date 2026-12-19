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

	"github.com/jskswamy/aide/internal/agentquery"
	"github.com/jskswamy/aide/internal/capability"
	"github.com/jskswamy/aide/internal/config"
	"github.com/jskswamy/aide/internal/doctor"
	"github.com/jskswamy/aide/internal/envscrub"
	"github.com/jskswamy/aide/internal/fsutil"
	"github.com/jskswamy/aide/internal/harness"
	"github.com/jskswamy/aide/internal/provision"
	"github.com/jskswamy/aide/internal/sandbox"
	"github.com/jskswamy/aide/internal/secrets"
	"github.com/jskswamy/aide/internal/session"
	"github.com/jskswamy/aide/internal/sessionctl"
	"github.com/jskswamy/aide/internal/sessionhost"
	"github.com/jskswamy/aide/internal/status"
	"github.com/jskswamy/aide/internal/transcript"
	"github.com/jskswamy/aide/internal/trust"
	"github.com/jskswamy/aide/internal/tui"
	"github.com/jskswamy/aide/internal/tui/convsearch"
	"github.com/jskswamy/aide/internal/tui/dashboard"
	"github.com/jskswamy/aide/internal/tui/modal"
)

type launcherModalRunner struct {
	launcher             *Launcher
	cwd                  string
	homeDir              string
	projectRoot          string
	cacheMu              sync.RWMutex
	secretValues         []string
	resolvedEnv          map[string]string
	boundProfile         string
	boundSecret          string
	boundSecretTemplates map[string]string
	boundGatewayName     string
	boundGateway         config.GatewayConfig
	boundHasGateway      bool
	boundChecked         bool
}

func (l *Launcher) newModalRunner(cwd, homeDir, projectRoot string) sessionhost.ModalRunner {
	return l.newModalRunnerWithCache(cwd, homeDir, projectRoot, nil, nil)
}

func (l *Launcher) newModalRunnerWithCache(cwd, homeDir, projectRoot string, secretValues []string, envSlice []string) sessionhost.ModalRunner {
	return l.newModalRunnerWithBoundCache(cwd, homeDir, projectRoot, "", config.Context{}, "", secretValues, envSlice, false)
}

func (l *Launcher) newModalRunnerWithBoundCache(
	cwd, homeDir, projectRoot string,
	boundProfile string,
	boundCtx config.Context,
	boundHarness string,
	secretValues []string,
	envSlice []string,
	boundChecked bool,
) sessionhost.ModalRunner {
	mr := &launcherModalRunner{
		launcher:    l,
		cwd:         cwd,
		homeDir:     homeDir,
		projectRoot: projectRoot,
	}
	mr.setBoundCache(boundProfile, boundCtx, boundHarness, secretValues, envSlice, boundChecked)
	return mr
}

func (r *launcherModalRunner) setBoundCache(
	boundProfile string,
	boundCtx config.Context,
	boundHarness string,
	secretValues []string,
	envSlice []string,
	boundChecked bool,
) {
	var resolved map[string]string
	if len(envSlice) > 0 {
		resolved = make(map[string]string, len(envSlice))
		for _, kv := range envSlice {
			if k, v, ok := strings.Cut(kv, "="); ok && k != "" {
				resolved[k] = v
			}
		}
	}
	gwName, gw, hasGW := selectedHelperGateway(boundCtx, boundHarness)
	r.cacheMu.Lock()
	defer r.cacheMu.Unlock()
	r.secretValues = slices.Clone(secretValues)
	r.resolvedEnv = resolved
	r.boundProfile = boundProfile
	r.boundSecret = boundCtx.Secret
	r.boundSecretTemplates = extractSecretTemplates(boundCtx.Env)
	r.boundGatewayName = gwName
	r.boundGateway = gw
	r.boundHasGateway = hasGW
	r.boundChecked = boundChecked
}

func (r *launcherModalRunner) refreshFromGenerationSpec(spec *sessionhost.GenerationSpec) {
	if r == nil || spec == nil {
		return
	}
	var boundCtx config.Context
	checked := false
	if cfg, err := config.LoadQuiet(r.launcher.configDir(), r.cwd); err == nil && cfg != nil {
		if ctx, ok := cfg.Contexts[spec.State.Profile]; ok {
			boundCtx = overlayContextGateway(ctx, spec.State.Harness, spec.State.Gateway)
			checked = true
		}
	}
	r.setBoundCache(spec.State.Profile, boundCtx, spec.State.Harness, spec.SecretValues, spec.Env, checked)
}

func (r *launcherModalRunner) snapshotSecretValues() []string {
	r.cacheMu.RLock()
	defer r.cacheMu.RUnlock()
	return slices.Clone(r.secretValues)
}

func (r *launcherModalRunner) resolvedEnvFor(cfg *config.Config, profileName, harnessName string) map[string]string {
	r.cacheMu.RLock()
	resolvedEnv := r.resolvedEnv
	boundProfile := r.boundProfile
	boundSecret := r.boundSecret
	boundSecretTemplates := r.boundSecretTemplates
	boundGatewayName := r.boundGatewayName
	boundGateway := r.boundGateway
	boundHasGateway := r.boundHasGateway
	boundChecked := r.boundChecked
	r.cacheMu.RUnlock()

	env := scopedPreResolvedEnv(profileName, resolvedEnv)
	if len(env) == 0 {
		return nil
	}
	if boundProfile != "" && profileName != boundProfile {
		return nil
	}
	if boundChecked && cfg != nil {
		ctx, ok := cfg.Contexts[profileName]
		if !ok {
			return nil
		}
		if ctx.Secret != boundSecret || !maps.Equal(extractSecretTemplates(ctx.Env), boundSecretTemplates) {
			return nil
		}
		gwName, gw, hasGW := selectedHelperGateway(ctx, harnessName)
		if hasGW != boundHasGateway || gwName != boundGatewayName {
			return nil
		}
		if hasGW && !sameGatewayCredentialBinding(gw, boundGateway) {
			return nil
		}
	}
	return env
}

func extractSecretTemplates(env map[string]string) map[string]string {
	if len(env) == 0 {
		return nil
	}
	var out map[string]string
	for k, v := range env {
		if isSecretTemplate(v) {
			if out == nil {
				out = make(map[string]string)
			}
			out[k] = v
		}
	}
	return out
}

func overlayContextGateway(ctx config.Context, harnessName, gatewayName string) config.Context {
	gw := strings.TrimSpace(gatewayName)
	if gw == "" || harnessName == "" {
		return ctx
	}
	choices := maps.Clone(ctx.GatewayChoice)
	if choices == nil {
		choices = make(map[string]string, 1)
	}
	choices[harnessName] = gw
	ctx.GatewayChoice = choices
	return ctx
}

func overlayConfigGateway(cfg *config.Config, profileName, harnessName, gatewayName string) *config.Config {
	if cfg == nil || strings.TrimSpace(gatewayName) == "" || profileName == "" || harnessName == "" {
		return cfg
	}
	ctx, ok := cfg.Contexts[profileName]
	if !ok {
		return cfg
	}
	cp := *cfg
	cloned := maps.Clone(cfg.Contexts)
	cloned[profileName] = overlayContextGateway(ctx, harnessName, gatewayName)
	cp.Contexts = cloned
	return &cp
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
		cfg.GateProjectOverride(r.launcher.trustStore())
		reg = capability.MergedRegistry(capability.FromConfigDefs(cfg.Capabilities))
		var projPrefs *config.Preferences
		if cfg.ProjectOverride != nil {
			projPrefs = cfg.ProjectOverride.Preferences
		}
		initialShowInfo = config.ResolvePreferences(cfg.Preferences, projPrefs).ShowInfo.EffectiveMode()
	}

	rankerPool := NewRankerPool(RankerPoolOptions{
		ResolveHarness: func(targetHarness string) string {
			cfg, cerr := config.LoadQuiet(r.launcher.configDir(), "")
			if cerr != nil || cfg == nil {
				return strings.TrimSpace(targetHarness)
			}
			return ResolveProfileHarness(cfg, req.SessionState.Profile, targetHarness)
		},
		Build: func(targetHarness string) (*agentquery.Session, error) {
			cfg, cerr := config.LoadQuiet(r.launcher.configDir(), "")
			if cerr != nil || cfg == nil {
				return nil, errors.New("config not loaded")
			}
			prof := req.SessionState.Profile
			h := ResolveProfileHarness(cfg, prof, targetHarness)
			rankerCfg := cfg
			if req.SessionState.Harness == "" || cfg.HarnessOf(req.SessionState.Harness) == h {
				rankerCfg = overlayConfigGateway(cfg, prof, h, req.SessionState.Gateway)
			}
			created := NewConversationRankerSessionWithEnv(
				rankerCfg,
				r.launcher.configDir(),
				prof,
				home,
				r.cwd,
				r.launcher.LookPath,
				r.snapshotSecretValues(),
				r.resolvedEnvFor(rankerCfg, prof, h),
				h,
			)
			if created == nil {
				return nil, fmt.Errorf("assistant search unavailable for %s", h)
			}
			return created, nil
		},
	})
	defer rankerPool.Close()

	var currentSess *convsearch.CurrentSessionEntry
	if req.SessionState.HarnessSessionID != "" {
		ws := r.cwd
		if req.Inspect != nil && req.Inspect.Meta.CWD != "" {
			ws = req.Inspect.Meta.CWD
		}
		currentSess = &convsearch.CurrentSessionEntry{
			Harness:   req.SessionState.Harness,
			SessionID: req.SessionState.HarnessSessionID,
			Workspace: ws,
			Title:     "Current conversation",
		}
	}
	var availHarnesses []string
	var defaultHarness string
	if cfg, cerr := config.LoadQuiet(r.launcher.configDir(), ""); cerr == nil && cfg != nil {
		prof := req.SessionState.Profile
		availHarnesses = modalAvailableHarnesses(prof, req.Inspect, r.launcher.lookPath())
		defaultHarness = req.SessionState.Harness
		if defaultHarness == "" {
			defaultHarness = ResolveProfileHarness(cfg, prof, "")
		}
	}

	selfPID := req.HostPID
	if selfPID <= 0 {
		selfPID = os.Getpid()
	}

	deps := modal.Deps{
		Inspect:    req.Inspect,
		StateDir:   req.StateDir,
		HomeDir:    home,
		RuntimeDir: req.RuntimeDir,
		ConfigDir:  r.launcher.configDir(),
		HostPID:    selfPID,
		Runtime: modal.RuntimeDeps{
			ListTrustReviews: r.listTrustReviews,
			ListSecretStores: r.listSecretStores,
			ListSecretKeys:   r.listSecretKeys,
		},
		Usage: modal.UsageDeps{
			StateDir:    req.StateDir,
			ConfigDir:   r.launcher.configDir(),
			LoadUsage:   modal.DefaultUsageLoader(req.StateDir, r.launcher.configDir(), home),
			RunDiagnose: modal.DefaultDiagnoseWriter(fsutil.DiagnoseDir(home), req.BuildDiagnose),
		},
		Sessions: modal.SessionsDeps{
			SelfPID:            selfPID,
			StateDir:           req.StateDir,
			AvailableHarnesses: availHarnesses,
			DefaultHarness:     defaultHarness,
			CurrentSession:     currentSess,
			Discover:           sessionctl.Discover,
			InspectPeer: func(pctx context.Context, sockPath string) (sessionctl.InspectResponse, error) {
				return sessionctl.NewClient(sockPath).Inspect(pctx)
			},
			LoadLocalHistory: func(hctx context.Context) transcript.ListResult {
				cfg, cerr := config.LoadQuiet(r.launcher.configDir(), "")
				if cerr != nil || cfg == nil {
					return transcript.ListResult{}
				}
				prof := req.SessionState.Profile
				return transcript.ListProfileSessions(hctx, transcript.ListOptions{
					Config:       cfg,
					ProfileName:  prof,
					Context:      cfg.Contexts[prof],
					HomeDir:      home,
					ExactSecrets: r.snapshotSecretValues(),
				})
			},
			LoadOpenCode: func(hctx context.Context) ([]transcript.SessionEntry, error) {
				cfg, cerr := config.LoadQuiet(r.launcher.configDir(), "")
				if cerr != nil || cfg == nil {
					return nil, nil
				}
				prof := req.SessionState.Profile
				opts := ProfileOpenCodeListOptions(cfg.Contexts[prof], home, r.snapshotSecretValues())
				entries, lerr := transcript.ListOpenCodeSessions(hctx, opts)
				if lerr != nil {
					return nil, lerr
				}
				return transcript.FilterProfileSessions(cfg, prof, home, entries), nil
			},
			ValidateWorkspace: func(targetCWD string) (string, error) {
				cfg, cerr := config.LoadQuiet(r.launcher.configDir(), "")
				if cerr != nil || cfg == nil {
					return "", fmt.Errorf("loading config for workspace validation: %w", cerr)
				}
				return ValidateContinuationWorkspace(cfg, r.launcher.configDir(), req.SessionState.Profile, targetCWD, home)
			},
			AskFunc:     rankerPool.Ask,
			WarmFunc:    rankerPool.Warm,
			LiveFunc:    rankerPool.Live,
			CloseRanker: rankerPool.Close,
		},
		AgentQuery: func() modal.AgentQueryDeps {
			cfg, _ := config.LoadQuiet(r.launcher.configDir(), "")
			agentQueryFn, postureFn := r.dashboardQueryDeps(home)
			prof := req.SessionState.Profile
			boundHarness := ResolveProfileHarness(cfg, prof, req.SessionState.Harness)
			cfg = overlayConfigGateway(cfg, prof, boundHarness, req.SessionState.Gateway)
			return modal.AgentQueryDeps{
				Config:  cfg,
				Harness: boundHarness,
				Session: func(scope session.Scope) (*agentquery.Session, agentquery.PostureSnapshot, error) {
					if cfg == nil {
						return nil, agentquery.PostureSnapshot{}, fmt.Errorf("config not loaded")
					}
					posture := postureFn(cfg, prof, r.projectRoot, home)
					if boundHarness != "" {
						posture.Harness = boundHarness
					}
					for _, ep := range req.ObservedEPERMs {
						if ep.Path != "" {
							posture.ObservedEPERMs = append(posture.ObservedEPERMs, ep.Path)
						}
					}
					sess, serr := agentQueryFn(cfg, prof, r.projectRoot, home, posture)
					if serr != nil {
						return nil, posture, serr
					}
					// In Ctrl+], MatchRules and DefaultAgent remain aide-config-only.
					sess.UpdateLiveContext(cfg, scope, posture, session.ValidateOptions{
						AllowPresetFork:      false,
						AllowProfileSettings: false,
						ActiveGuards:         posture.ActiveGuards,
					})
					return sess, posture, nil
				},
			}
		}(),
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
				dr, derr := modal.DefaultDiagnoseWriter(fsutil.DiagnoseDir(home), req.BuildDiagnose)(dctx)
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
			capRollback, err := r.persistStagedCapabilitiesWithRollback(draft.StagedCapabilities)
			if err != nil {
				return err
			}
			defer capRollback()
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
	case modal.OutcomeRelaunchTarget:
		out.Outcome = sessionhost.ModalOutcomeRelaunchTarget
		if res.RelaunchTarget != nil {
			var hs *sessionhost.HandoffSource
			if res.RelaunchTarget.HandoffSource != nil {
				hs = &sessionhost.HandoffSource{
					Harness:   res.RelaunchTarget.HandoffSource.Harness,
					SessionID: res.RelaunchTarget.HandoffSource.SessionID,
					Workspace: res.RelaunchTarget.HandoffSource.Workspace,
				}
			}
			out.RelaunchTarget = &sessionhost.RelaunchTarget{
				Profile:          res.RelaunchTarget.Profile,
				Harness:          res.RelaunchTarget.Harness,
				HarnessSessionID: res.RelaunchTarget.HarnessSessionID,
				TargetCWD:        res.RelaunchTarget.TargetCWD,
				FreshSession:     res.RelaunchTarget.FreshSession,
				HandoffSource:    hs,
			}
		}
	case modal.OutcomeRestart:
		out.Outcome = sessionhost.ModalOutcomeRestart
		if len(res.StagedCapabilities) > 0 || len(res.TrustApprovals) > 0 {
			stagedCaps := maps.Clone(res.StagedCapabilities)
			approvals := slices.Clone(res.TrustApprovals)
			out.BeforeRestart = func(_ context.Context) (func(), error) {
				capRollback, cerr := r.persistStagedCapabilitiesWithRollback(stagedCaps)
				if cerr != nil {
					return func() {}, cerr
				}
				trustRollback, terr := r.approveTrustWithRollback(approvals)
				if terr != nil {
					capRollback()
					return func() {}, terr
				}
				return func() {
					trustRollback()
					capRollback()
				}, nil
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
	cfg.GateProjectOverride(r.launcher.trustStore())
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

func modalAvailableHarnesses(profileName string, insp *sessionctl.InspectResponse, lookPath LookPathFunc) []string {
	var candidates []string
	if insp != nil && len(insp.Available.Harnesses) > 0 {
		candidates = insp.Available.Harnesses
	} else {
		for _, d := range harness.All() {
			if d.Launchable() && d.EligibleForProfile(profileName) {
				candidates = append(candidates, d.Name)
			}
		}
	}
	var out []string
	for _, name := range candidates {
		d, ok := harness.Lookup(name)
		if !ok || !d.Launchable() || !d.EligibleForProfile(profileName) {
			continue
		}
		if lookPath != nil {
			bin := d.Binary
			if bin == "" {
				bin = d.Name
			}
			if _, err := lookPath(bin); err != nil {
				continue
			}
		}
		if !slices.Contains(out, d.Name) {
			out = append(out, d.Name)
		}
	}
	return out
}

func modalTargetForAction(action sessionhost.HotkeyAction) (tab, section string) {
	switch action {
	case sessionhost.HotkeyCapabilities:
		return "permissions", "capabilities"
	case sessionhost.HotkeySandbox:
		return "permissions", "paths"
	case sessionhost.HotkeyGateway:
		return "runtime", "gateways"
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
		display := fsutil.CollapseHome(fc.Path, r.homeDir)
		ti := buildTrustInfo(display, layer.Source, layer.Override)
		target := ""
		if fc.Target != "" {
			target = fsutil.CollapseHome(fc.Target, r.homeDir)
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
	cfg, err := config.Load(r.launcher.configDir(), "")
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
			envMap[k] = fsutil.ExpandHome(v, homeDir)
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

	cfg, err := config.Load(r.launcher.configDir(), "")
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
		storedPath = fsutil.Tilde(fsutil.ExpandHome(rawPath, home), home)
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
	if err := config.WriteConfigTo(cfg, filepath.Join(r.launcher.configDir(), "config.yaml")); err != nil {
		return capability.Capability{}, err
	}
	return capability.FromConfigDefs(cfg.Capabilities)[name], nil
}

// persistStagedCapabilitiesWithRollback writes staged chat-proposed custom
// capabilities via config.WriteConfigWithRollback (handling modular split
// config files atomically) and returns a rollback closure restoring the exact
// prior on-disk state if dry-run ValidateRestart or session restart fails.
func (r *launcherModalRunner) persistStagedCapabilitiesWithRollback(staged map[string]session.NewCapabilitySpec) (func(), error) {
	if len(staged) == 0 {
		return func() {}, nil
	}
	cfgDir := r.launcher.configDir()
	cfgPath := filepath.Join(cfgDir, "config.yaml")

	cfg, err := config.Load(cfgDir, "")
	if err != nil {
		return func() {}, fmt.Errorf("loading config for staged capabilities: %w", err)
	}
	if cfg.Capabilities == nil {
		cfg.Capabilities = make(map[string]config.CapabilityDef)
	}
	builtins := capability.Builtins()
	for _, name := range slices.Sorted(maps.Keys(staged)) {
		spec := staged[name]
		if _, isBuiltin := builtins[name]; isBuiltin {
			return func() {}, fmt.Errorf("capability %q is a built-in and cannot be overridden", name)
		}
		if _, exists := cfg.Capabilities[name]; exists {
			return func() {}, fmt.Errorf("custom capability %q already exists", name)
		}
		cfg.Capabilities[name] = config.CapabilityDef{
			Description: spec.Description,
			Readable:    slices.Clone(spec.Readable),
			Writable:    slices.Clone(spec.Writable),
			Deny:        slices.Clone(spec.Deny),
			EnvAllow:    slices.Clone(spec.EnvAllow),
		}
	}
	home := r.homeDir
	if home == "" {
		home, _ = os.UserHomeDir()
	}
	rb, err := config.WriteConfigWithRollback(cfg, cfgPath, home)
	if err != nil {
		return func() {}, err
	}
	return func() { _ = rb() }, nil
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

	managedPath := resolveProvisionStatePath("", homeDir)
	if managedPath != "" {
		if data, rerr := os.ReadFile(managedPath); rerr == nil { // #nosec G304 -- bounded provisioning state path
			out["provision:"+managedPath] = sha256.Sum256(data)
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
