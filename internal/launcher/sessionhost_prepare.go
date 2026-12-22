package launcher

import (
	"cmp"
	"context"
	"fmt"
	"maps"
	"math"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"golang.org/x/term"

	"github.com/google/uuid"
	"github.com/jskswamy/aide/internal/capability"
	"github.com/jskswamy/aide/internal/config"
	aidectx "github.com/jskswamy/aide/internal/context"
	"github.com/jskswamy/aide/internal/diag"
	"github.com/jskswamy/aide/internal/envscrub"
	"github.com/jskswamy/aide/internal/fsutil"
	"github.com/jskswamy/aide/internal/gateway"
	"github.com/jskswamy/aide/internal/handoff"
	"github.com/jskswamy/aide/internal/harness"
	"github.com/jskswamy/aide/internal/provision"
	"github.com/jskswamy/aide/internal/sandbox"
	"github.com/jskswamy/aide/internal/session"
	"github.com/jskswamy/aide/internal/sessionctl"
	"github.com/jskswamy/aide/internal/sessionhost"
	"github.com/jskswamy/aide/internal/trust"
	"github.com/jskswamy/aide/pkg/seatbelt/guards"
)

// ShouldUseSessionHost reports whether Launch should supervise the child in
// sessionhost rather than replacing the process via direct exec.
func ShouldUseSessionHost(interactive, noSessionHost bool, desc harness.Descriptor, hasDesc bool, extraArgs []string) bool {
	return interactive && !noSessionHost && !isNonSessionLaunch(desc, hasDesc, extraArgs)
}

func isTerminalFile(f *os.File) bool {
	if f == nil {
		return false
	}
	fd := f.Fd()
	if fd > math.MaxInt {
		return false
	}
	return term.IsTerminal(int(fd))
}

func (l *Launcher) buildKeptCLIArgs(agentOverride string, withCaps, withoutCaps []string, cleanEnv bool) []string {
	var args []string
	if l.Profile != "" {
		args = append(args, "--profile", l.Profile)
	}
	if agentOverride != "" {
		args = append(args, "--agent", agentOverride)
	}
	for _, c := range withCaps {
		if c != "" {
			args = append(args, "--with", c)
		}
	}
	for _, c := range withoutCaps {
		if c != "" {
			args = append(args, "--without", c)
		}
	}
	for _, k := range slices.Sorted(maps.Keys(l.VariantOverrides)) {
		for _, v := range l.VariantOverrides[k] {
			args = append(args, "--variant", k+"="+v)
		}
	}
	if len(l.Credentials) > 0 {
		for _, c := range l.Credentials {
			if c != "" {
				args = append(args, "--gateway", c)
			}
		}
	} else if l.CredentialsSet {
		args = append(args, "--gateway", "")
	}
	if l.Yolo {
		args = append(args, "--auto-approve")
	}
	if l.NoYolo {
		args = append(args, "--no-auto-approve")
	}
	if cleanEnv {
		args = append(args, "--clean-env")
	}
	if l.UnrestrictedNetwork {
		args = append(args, "-N")
	}
	if l.IgnoreProjectConfig {
		args = append(args, "--ignore-project-config")
	}
	return args
}

func (l *Launcher) makePrepareGeneration(
	cwd, homeDir, projectRoot, rtDirPath, sbDirPath string,
	cleanEnv bool,
	origProfile, origAgentOverride, origHarness string,
	keptCLIArgs, ephemeralSecretArgs []string,
	mem *handoffMemory,
) sessionhost.PrepareGenerationFunc {
	return l.makePrepareGenerationWithCache(
		cwd, homeDir, projectRoot, rtDirPath, sbDirPath,
		cleanEnv, origProfile, origAgentOverride, origHarness,
		keptCLIArgs, ephemeralSecretArgs, mem, nil,
	)
}

func (l *Launcher) makePrepareGenerationWithCache(
	cwd, homeDir, projectRoot, rtDirPath, sbDirPath string,
	cleanEnv bool,
	origProfile, origAgentOverride, origHarness string,
	keptCLIArgs, ephemeralSecretArgs []string,
	mem *handoffMemory,
	secretCache *sessionSecretCache,
) sessionhost.PrepareGenerationFunc {
	secretArgs := slices.Clone(ephemeralSecretArgs)
	return func(ctx context.Context, candidate session.State, cs *session.ChangeSet, genNum int) (*sessionhost.GenerationSpec, error) {
		if ctx != nil && ctx.Err() != nil {
			return nil, ctx.Err()
		}
		var opts prepareGenerationOpts
		if cs != nil && cs.ResumeTarget != nil {
			if cs.ResumeTarget.Mode != session.ResumeModeCrossHarnessHandoff {
				mem.clear()
			}
		} else if (cs == nil || cs.Harness == "") && mem != nil {
			if prior, src := mem.get(); prior != "" {
				opts.PriorBlock = prior
				opts.SourceHarness = src
			}
		}
		return l.prepareGenerationWithOpts(ctx, cwd, homeDir, projectRoot, rtDirPath, sbDirPath, cleanEnv, origProfile, origAgentOverride, origHarness, keptCLIArgs, secretArgs, candidate, cs, genNum, opts, secretCache)
	}
}

func (l *Launcher) prepareGenerationWithOpts(
	ctx context.Context,
	cwd, homeDir, projectRoot, rtDirPath, sbDirPath string,
	cleanEnv bool,
	origProfile, origAgentOverride, origHarness string,
	keptCLIArgs, ephemeralSecretArgs []string,
	candidate session.State,
	cs *session.ChangeSet,
	genNum int,
	opts prepareGenerationOpts,
	secretCache *sessionSecretCache,
) (*sessionhost.GenerationSpec, error) {
	if err := EnsureRuntimeDir(rtDirPath); err != nil {
		return nil, fmt.Errorf("ensuring runtime dir: %w", err)
	}
	if sbDirPath == "" {
		sbDirPath = rtDirPath
	}
	if err := EnsureRuntimeDir(sbDirPath); err != nil {
		return nil, fmt.Errorf("ensuring sandbox profile dir: %w", err)
	}
	cfg, err := config.Load(l.configDir(), cwd)
	if err != nil {
		return nil, fmt.Errorf("loading config: %w", err)
	}
	if cs != nil && !cs.IsEmpty() {
		if err := cs.ValidateWithConfigVars(cfg, candidate.Profile, session.PathVars{
			Home:        homeDir,
			ConfigDir:   xdgConfigDir(homeDir),
			ProjectRoot: projectRoot,
			RuntimeDir:  rtDirPath,
		}); err != nil {
			return nil, err
		}
		if cs.Scope == session.ScopeProfile && len(cs.Variants) > 0 {
			return nil, fmt.Errorf("profile scope does not support capability_variants; use session or project scope")
		}
	}

	// Copy Launcher so restarts never mutate parent state or prompt on TTY.
	l2 := *l
	l2.Interactive = false
	l2.promptProjectTrust = false
	l2.Prompter = nil
	if candidate.Profile != "" {
		l2.Profile = candidate.Profile
	} else {
		l2.Profile = origProfile
	}
	l2.VariantOverrides = cloneVariantsMap(candidate.Variants)
	l2.UnrestrictedNetwork = candidate.UnrestrictedNetwork || candidate.NetworkMode == "unrestricted"

	leftOrigHarness := origHarness != "" && candidate.Harness != "" && candidate.Harness != origHarness
	var agentForGen string
	switch {
	case cs != nil && cs.ResumeTarget != nil:
		agentForGen = cs.ResumeTarget.Harness
	case cs != nil && cs.Harness != "":
		agentForGen = cs.Harness
	case leftOrigHarness:
		agentForGen = cmp.Or(candidate.Agent, candidate.Harness)
	case origAgentOverride != "":
		agentForGen = origAgentOverride
	}
	resumeSameHarness := cs != nil && cs.ResumeTarget != nil && (origHarness == "" || cfg.HarnessOf(cs.ResumeTarget.Harness) == origHarness)
	if ((cs != nil && (cs.Harness != "" || (cs.ResumeTarget != nil && !resumeSameHarness))) || leftOrigHarness) && (cs == nil || cs.Gateway == "") {
		// Clear inherited CLI --gateway flags after leaving the original harness
		// so a single-harness launch gateway never breaks later restarts.
		l2.Credentials = nil
		l2.CredentialsSet = false
	}

	res, err := l2.ResolveSelection(cfg, cwd, homeDir, SelectionInputs{
		Agent:          agentForGen,
		Credentials:    l2.Credentials,
		CredentialsSet: l2.CredentialsSet,
	})
	if err != nil {
		return nil, err
	}
	if res.Refused != nil {
		return nil, res.Refused
	}
	cfg, rc, inputs, sel := res.Config, res.RC, res.Inputs, res.Sel

	agentName := rc.Context.Agent
	harnessName := cfg.HarnessOf(agentName)
	harnessDesc, hasHarnessDesc := launchableHarness(harnessName)
	scrubNames := ScrubNames(cfg, homeDir)

	binary, err := ResolveAgentBinary(cfg, agentName)
	if err != nil {
		return nil, err
	}

	sel.prompt = nil
	switchingHarness := (cs == nil || cs.ResumeTarget == nil) &&
		((cs != nil && cs.Harness != "") || (candidate.Harness != "" && harnessName != cfg.HarnessOf(candidate.Harness)))
	if (switchingHarness || (origHarness != "" && harnessName != origHarness)) && (cs == nil || cs.Gateway == "") {
		inputs.Credentials = nil
		inputs.CredentialsSet = false
	}
	credInputs := inputs
	if !switchingHarness {
		switch candidate.Gateway {
		case gatewayNone:
			if len(rc.Context.GatewayCandidates(harnessName)) > 0 {
				credInputs.GatewayOverride = gatewayNone
				credInputs.GatewaySet = true
			}
		case "":
			// Preserve CLI/profile default gateway selection.
		default:
			credInputs.GatewayOverride = candidate.Gateway
			credInputs.GatewaySet = true
		}
	} else if cs != nil && cs.Gateway != "" {
		credInputs.GatewayOverride = cs.Gateway
		credInputs.GatewaySet = true
	}

	profileCtx, credPlan, err := PlanProfileCredentials(cfg, rc, credInputs, &sel)
	if err != nil {
		return nil, err
	}
	rc.Context = profileCtx
	for _, b := range credPlan.Bindings {
		if gw, ok := profileCtx.Gateways[b.Name]; ok {
			if err := config.ValidateGatewayTarget(b.Name, gw); err != nil {
				return nil, err
			}
		}
	}

	loadStore := CachingStoreLoader(loadStoreFromWith(
		filepath.Join(l2.configDir(), "secrets"),
		secretCache.Loader(ctx, false, nil, nil),
	))
	credEnv, withheld, err := resolveCredentialEnv(credPlan, loadStore)
	if err != nil {
		return nil, err
	}
	credPlan.Bindings = slices.DeleteFunc(credPlan.Bindings, func(b PlannedCredential) bool { return withheld[b.Name] != nil })

	var prefYolo *bool
	if cfg.Preferences != nil {
		prefYolo = cfg.Preferences.Yolo
	}
	effectiveYolo := l2.resolveEffectiveYolo(prefYolo, rc.Context.Yolo, candidate.AutoApprove)
	if candidate.AutoApprove != nil {
		effectiveYolo = *candidate.AutoApprove
	}

	sameHarness := !switchingHarness && (origHarness == "" || harnessName == origHarness)
	userArgsBase := candidate.UserArgs
	if switchingHarness && (cs == nil || cs.Harness == "") {
		// Mirror cs.Apply harness-switch semantics when the harness changed via disk config.
		userArgsBase = nil
		candidate.UserArgs = nil
		candidate.HarnessSessionID = ""
	}
	var extraArgs []string
	freshStart := switchingHarness ||
		(cs != nil && cs.ResumeTarget != nil &&
			(cs.ResumeTarget.Mode == session.ResumeModeFresh || cs.ResumeTarget.Mode == session.ResumeModeCrossHarnessHandoff))
	if hasHarnessDesc {
		userArgs := harnessDesc.Resume.StripConflictingArgs(userArgsBase)
		if freshStart {
			// Mid-session harness switch, fresh conversation, or cross-harness handoff
			// starts a fresh conversation on the target harness.
			seedID := uuid.NewString()
			if seedArgs := harnessDesc.Resume.LaunchSeedArgs(seedID); len(seedArgs) > 0 {
				extraArgs = slices.Concat(seedArgs, userArgs)
				candidate.HarnessSessionID = seedID
			} else {
				extraArgs = userArgs
				candidate.HarnessSessionID = ""
			}
		} else {
			var resumeArgs []string
			if candidate.HarnessSessionID != "" {
				resumeArgs = harnessDesc.Resume.ResumeIDArgs(candidate.HarnessSessionID)
			}
			if len(resumeArgs) == 0 {
				if harnessDesc.Resume.HasDirDiscovery() {
					return nil, fmt.Errorf("cannot restart %s without a verified conversation ID (send a message first, close concurrent %s sessions in this directory, or switch harness)", harnessName, harnessName)
				}
				targetStore := resolveConversationStore(harnessName, rc.Context, homeDir, nil, userArgs)
				if hasLiveSiblingSession(sessionctl.DefaultStateDir(homeDir), os.Getpid(), harnessName, cwd, projectRoot, targetStore) {
					return nil, fmt.Errorf("cannot restart %s without a verified conversation ID while another %s session is active in this directory (send a message first, close the other session, or switch harness)", harnessName, harnessName)
				}
				resumeArgs = harnessDesc.Resume.ContinueArgs()
			}
			if sameHarness && len(ephemeralSecretArgs) > 0 {
				extraArgs = slices.Concat(userArgs, ephemeralSecretArgs, resumeArgs)
			} else {
				extraArgs = slices.Concat(userArgs, resumeArgs)
			}
		}
	} else {
		if sameHarness && len(ephemeralSecretArgs) > 0 {
			extraArgs = slices.Concat(userArgsBase, ephemeralSecretArgs)
		} else {
			extraArgs = slices.Clone(userArgsBase)
		}
	}

	extraArgs, choiceEnv := l2.applyGatewayChoice(rc.Name, harnessName, rc.Context, sel.Gateway, homeDir, extraArgs)
	extraArgs = ApplyLaunchArgs(harnessName, extraArgs)
	if effectiveYolo {
		extraArgs, err = ApplyYoloArgs(agentName, extraArgs)
		if err != nil {
			return nil, err
		}
	}
	handoffFile := opts.HandoffPath
	var ownedHandoffFile string
	defer func() {
		if ownedHandoffFile != "" {
			_ = os.Remove(ownedHandoffFile)
		}
	}()
	if handoffFile == "" && opts.PriorBlock != "" && !switchingHarness &&
		hasHarnessDesc && harnessDesc.HandoffPassive && harnessDesc.HandoffArgs != nil {
		if hres, werr := handoff.Build(context.Background(), handoff.Request{
			SourceHarness: opts.SourceHarness,
			TargetHarness: harnessName,
			RuntimeDir:    rtDirPath,
			PriorBlock:    opts.PriorBlock,
		}); werr == nil && !hres.Empty {
			handoffFile = hres.HandoffFile
			ownedHandoffFile = hres.HandoffFile
		}
	}
	if handoffFile != "" && hasHarnessDesc && harnessDesc.HandoffArgs != nil {
		extraArgs = append(extraArgs, harnessDesc.HandoffArgs(handoffFile, opts.SourceHarness)...)
	}

	var secretsMap map[string]string
	if rc.Context.Secret != "" {
		secretsPath := config.ResolveSecretPath(rc.Context.Secret)
		secretsMap, err = loadStore(secretsPath)
		if err != nil {
			return nil, err
		}
	}

	templateData := &config.TemplateData{
		Secrets:     secretsMap,
		ProjectRoot: projectRoot,
		RuntimeDir:  rtDirPath,
	}
	resolvedEnv, err := config.ResolveTemplates(rc.Context.Env, templateData)
	if err != nil {
		return nil, wrapTemplateError(err, rc.Name, rc.Context.Secret)
	}
	for k, v := range resolvedEnv {
		if envscrub.IsProtocolSecretName(k) || envscrub.IsInternalTrackingName(k) {
			delete(resolvedEnv, k)
			continue
		}
		resolvedEnv[k] = fsutil.ExpandHome(v, homeDir)
	}

	for k, v := range candidate.SessionEnv {
		if envscrub.IsProtocolSecretName(k) || envscrub.IsInternalTrackingName(k) || envscrub.IsSecretMaterialName(k) ||
			envscrub.IsProviderSecretName(k) || envscrub.IsProviderEndpointName(k) ||
			strings.HasPrefix(k, "AIDE_") {
			continue
		}
		resolvedEnv[k] = fsutil.ExpandHome(v, homeDir)
	}

	var sessionSecretEnv map[string]string
	if len(candidate.SessionSecretRefs) > 0 {
		sessionSecretEnv = make(map[string]string, len(candidate.SessionSecretRefs))
		for _, k := range slices.Sorted(maps.Keys(candidate.SessionSecretRefs)) {
			ref := candidate.SessionSecretRefs[k]
			val, serr := ResolveStoreKey(loadStore, fmt.Sprintf("session secret %q", k), ref.Store, ref.Key)
			if serr != nil {
				return nil, serr
			}
			sessionSecretEnv[k] = val
		}
	}

	if !filepath.IsAbs(binary) {
		resolved, lookErr := l2.lookPath()(binary)
		if lookErr != nil {
			return nil, fmt.Errorf("agent %q not found on PATH: %w", binary, lookErr)
		}
		binary = resolved
	}

	sessionGetenv := func(k string) string {
		if v, ok := resolvedEnv[k]; ok {
			return v
		}
		return os.Getenv(k)
	}

	sbRes, err := ResolveSandbox(cfg, rc, SandboxInputs{
		ProjectRoot:         projectRoot,
		HomeDir:             homeDir,
		Getenv:              sessionGetenv,
		WithCaps:            candidate.WithCaps,
		WithoutCaps:         candidate.WithoutCaps,
		UnrestrictedNetwork: l2.UnrestrictedNetwork,
		Variants: sandbox.VariantSelectionOptions{
			CLIOverrides: candidate.Variants,
			Consent:      l2.ConsentStore,
			Interactive:  false,
			AutoYes:      l2.AutoYes,
			EnvLookup:    sessionGetenv,
		},
	})
	if err != nil {
		return nil, err
	}
	sandboxCfg, sbDisabled := sbRes.Config, sbRes.Disabled
	if !sbDisabled {
		sandboxCfg = applySessionSandboxOverridesWithEnv(sandboxCfg, &candidate, false, cfg.NeverAllow, cfg.NeverAllowEnv, session.PathVars{
			Home:        homeDir,
			ConfigDir:   xdgConfigDir(homeDir),
			ProjectRoot: projectRoot,
			RuntimeDir:  rtDirPath,
		})
	}
	resolvedCapSet, capOverrides, capProvenance := sbRes.Caps, sbRes.Overrides, sbRes.Provenance

	envRes, err := assembleLaunchEnv(launchEnvSpec{
		Stderr:           l2.stderr(),
		Context:          rc.Context,
		SandboxCfg:       sandboxCfg,
		ResolvedCapSet:   resolvedCapSet,
		CapOverrides:     capOverrides,
		CredPlan:         credPlan,
		CleanEnv:         cleanEnv,
		ScrubNames:       scrubNames,
		NeverAllowEnv:    cfg.NeverAllowEnv,
		ResolvedEnv:      resolvedEnv,
		CredEnv:          credEnv,
		SessionSecretEnv: sessionSecretEnv,
		ChoiceEnv:        choiceEnv,
		GatewayExplicit:  sel.Gateway.Source == SourceFlag,
		ProfileName:      rc.Name,
		HarnessName:      harnessName,
		HomeDir:          homeDir,
	})
	if err != nil {
		return nil, err
	}
	env, blockedVars := envRes.Env, envRes.BlockedVars

	var openCodeDB string
	if harnessName == "opencode" && rc.Context.SelectsConfigDir() && opensOpenCodeProfileDB(extraArgs) {
		if openCodeDB, err = openCodeProfileDB(env, blockedVars); err != nil {
			return nil, err
		}
	}
	var ompConfigRoot string
	if harnessName == "omp" && rc.Context.SelectsConfigDir() {
		if ompConfigRoot, err = ompProfileConfigRoot(env, homeDir, blockedVars); err != nil {
			return nil, err
		}
	}

	var trackedLogFile string
	var trackedLogFileManaged bool
	var trackedLogDisabled bool
	var diagSandbox diag.SandboxInfo
	var applyRes sandbox.ApplyResult
	var runtimeDirDenied bool
	dryRun := sessionhost.IsDryRun(ctx)
	if sbDisabled {
		diagSandbox.Disabled = true
		if harnessName == "agy" {
			extraArgs, trackedLogFile, trackedLogFileManaged, trackedLogDisabled = prepareAgyLogFile(homeDir, cwd, projectRoot, rtDirPath, candidate.AideSessionID, genNum, extraArgs, cfg.NeverAllow, sandboxCfg, nil, dryRun)
		}
	} else {
		tempDir := os.TempDir()
		mainWorktree := aidectx.MainWorktree(cwd)
		policy, _, perr := sandbox.PolicyFromConfig(sandboxCfg, sandbox.Paths{
			ProjectRoot:  projectRoot,
			MainWorktree: mainWorktree,
			RuntimeDir:   rtDirPath,
			HomeDir:      homeDir,
			TempDir:      tempDir,
		})
		if perr != nil {
			return nil, fmt.Errorf("building sandbox policy: %w", perr)
		}
		if policy != nil {
			applyNeverAllowToPolicy(policy, cfg.NeverAllow, homeDir, projectRoot, rtDirPath)
			runtimeDirDenied = isPathDenied(rtDirPath, policy.ExtraDenied)
			if handoffFile != "" && (runtimeDirDenied || isPathDenied(handoffFile, policy.ExtraDenied)) {
				_ = os.Remove(handoffFile)
				if opts.HandoffPath != "" {
					return nil, fmt.Errorf("sandbox denies access to handoff file %s", handoffFile)
				}
				// Passive re-attachment on a same-harness restart is best-effort:
				// strip the re-attached args and continue so permission edits succeed.
				if hasHarnessDesc && harnessDesc.HandoffArgs != nil {
					dropLen := len(harnessDesc.HandoffArgs(handoffFile, opts.SourceHarness))
					if dropLen > 0 && len(extraArgs) >= dropLen {
						extraArgs = extraArgs[:len(extraArgs)-dropLen]
					}
				}
				handoffFile = ""
				ownedHandoffFile = ""
			}
			policy.Env = env
			policy.EnvAllow = envRes.EnvAllow
			policy.EnvDeny = envRes.EnvDeny
			policy.ExplicitEnv = envRes.ExplicitKeys
			if slices.Contains(policy.Guards, "multiplexer") {
				policy.MuxDenied = sandbox.CollectPreScrubMuxDenied(sessionGetenv, policy.AllowedMultiplexers)
			}
			policy.AgentModule = ResolveAgentModule(harnessName)
			env = applyAgentEnv(env, policy)
			policy.Env = env
			if err := PrepareAgentSandbox(policy, cfg, harnessName, binary); err != nil {
				return nil, err
			}
			if harnessName == "agy" {
				extraArgs, trackedLogFile, trackedLogFileManaged, trackedLogDisabled = prepareAgyLogFile(homeDir, cwd, projectRoot, rtDirPath, candidate.AideSessionID, genNum, extraArgs, cfg.NeverAllow, sandboxCfg, policy, dryRun)
			}

			cmd := &exec.Cmd{
				Path: binary,
				Args: append([]string{binary}, extraArgs...),
				Env:  env,
			}
			if l2.PolicyHook != nil {
				l2.PolicyHook(*policy)
			}
			sb := sandbox.NewSandbox()
			applyRes, err = sb.Apply(cmd, *policy, sbDirPath)
			if err != nil {
				return nil, fmt.Errorf("applying sandbox: %w", err)
			}
			binary = cmd.Path
			extraArgs = cmd.Args[1:]
			env = cmd.Env

			diagSandbox.GuardNames = append([]string(nil), policy.Guards...)
			if rendered, gerr := sb.GenerateProfile(*policy); gerr == nil {
				diagSandbox.RenderedSB = rendered
			}
		}
	}

	if openCodeDB != "" {
		env = mergeEnv(env, map[string]string{"OPENCODE_DB": openCodeDB})
	}
	if ompConfigRoot != "" {
		env = mergeEnv(env, map[string]string{"PI_CONFIG_DIR": ompConfigRoot})
	}
	if resolvedCapSet != nil {
		seen := make(map[string]bool)
		for _, rcap := range resolvedCapSet.Capabilities {
			prov := capProvenance[rcap.Name]
			for _, v := range prov.Variants {
				key := rcap.Name + "=" + v
				if seen[key] {
					continue
				}
				seen[key] = true
				diagSandbox.Variants = append(diagSandbox.Variants, key)
			}
		}
	}

	env = injectAideSessionEnv(env, sbDisabled, sandboxCfg, effectiveYolo, resolvedCapSet, rc.Name, agentName, res.Gate.Primary(), sel.Gateway.Segment())
	extraAideEnv := map[string]string{
		"AIDE_RUNTIME_DIR": rtDirPath,
	}
	if candidate.AideSessionID != "" {
		extraAideEnv["AIDE_SESSION_ID"] = candidate.AideSessionID
	}
	env = mergeEnv(env, extraAideEnv)

	tuiKey, reloadKey := resolveSessionKeys(rc.Preferences)

	nextState := candidate.Clone()
	nextState.CWD = cwd
	nextState.ProjectRoot = projectRoot
	nextState.Profile = rc.Name
	nextState.Agent = agentName
	nextState.Harness = harnessName
	if sel.Gateway.Source != SourceNoCandidates {
		nextState.Gateway = sel.Gateway.Value
	} else {
		nextState.Gateway = ""
	}

	args := append([]string{binary}, extraArgs...)
	dc := l2.buildDiagContext(cfg, rc, credPlan, diagSandbox)
	// Transfer ownership of any newly created passive handoff file to the returned spec.
	ownedHandoffFile = ""
	return &sessionhost.GenerationSpec{
		Binary:           binary,
		Args:             args,
		Env:              env,
		ApplyRes:         applyRes,
		State:            nextState,
		HarnessDesc:      harnessDesc,
		HasHarnessDesc:   hasHarnessDesc,
		TUIKey:           tuiKey,
		ReloadKey:        reloadKey,
		Prefix:           resolvePrefixConfig(cfg, rc.Preferences),
		KeptCLIArgs:      keptCLIArgs,
		DiagPre:          l2.buildDiagPreInput(binary, args, env, dc),
		SecretValues:     collectSecretValues(credEnv, sessionSecretEnv, secretsMap),
		RuntimeDirDenied:      runtimeDirDenied,
		HandoffFile:           handoffFile,
		TrackedLogFile:        trackedLogFile,
		TrackedLogFileManaged: trackedLogFileManaged,
		TrackedLogDisabled:    trackedLogDisabled,
		ConversationStore:     resolveConversationStore(harnessName, rc.Context, homeDir, env, extraArgs),
	}, nil
}

func prepareAgyLogFile(homeDir, cwd, projectRoot, rtDirPath, aideSID string, genNum int, extraArgs []string, neverAllow []string, sandboxCfg *config.SandboxPolicy, policy *sandbox.Policy, dryRun bool) (updatedArgs []string, logPath string, managed bool, disabled bool) {
	updatedArgs, logPath, managed = harness.PrepareAgyLogFile(homeDir, cwd, aideSID, os.Getpid(), genNum, time.Now(), extraArgs)
	if logPath == "" {
		return extraArgs, "", false, false
	}
	pathVars := session.PathVars{
		Home:        homeDir,
		ConfigDir:   xdgConfigDir(homeDir),
		ProjectRoot: projectRoot,
		RuntimeDir:  rtDirPath,
	}
	cpChecker := session.NewControlPlaneChecker(pathVars)
	var combinedDenied []string
	if sandboxCfg != nil {
		combinedDenied = append(combinedDenied, sandboxCfg.Denied...)
		combinedDenied = append(combinedDenied, sandboxCfg.DeniedExtra...)
	}
	if policy != nil {
		combinedDenied = append(combinedDenied, policy.ExtraDenied...)
	}
	isBlocked := func(p string) bool {
		return session.MatchesNeverAllowWithVars(p, neverAllow, pathVars) ||
			session.MatchesPathContainedWithVars(p, combinedDenied, pathVars) ||
			cpChecker.Check(p, true) != nil
	}
	if isBlocked(logPath) {
		return extraArgs, "", false, true
	}
	if managed {
		if dryRun {
			if harness.CheckSafeAgyLogDir(homeDir) != nil {
				return extraArgs, "", false, true
			}
		} else {
			if _, err := harness.EnsureSafeAgyLogDir(homeDir); err != nil {
				return extraArgs, "", false, true
			}
		}
		return updatedArgs, logPath, true, false
	}
	resolvedDir := fsutil.ResolveNearest(filepath.Dir(logPath))
	trackedPath := filepath.Join(resolvedDir, filepath.Base(logPath))
	if isBlocked(trackedPath) {
		return extraArgs, "", false, true
	}
	return extraArgs, trackedPath, false, false
}

func isOpenCodeRemoteArg(a string) bool {
	name, _, _ := strings.Cut(a, "=")
	return name == "--server" || name == "--attach" || a == "attach"
}

// resolveConversationStore returns the canonical effective conversation store
// path for harnessName so hasLiveSiblingSession can distinguish isolated
// profile stores while still blocking profiles that share a store.
// When childEnv is non-nil it must be the final assembled child environment
// (after envscrub and OPENCODE_DB injection); when nil, the store is derived
// from profileCtx, homeDir, and args prior to env assembly.
// Returns "" when the store cannot be determined safely (callers fail closed).
func resolveConversationStore(harnessName string, profileCtx config.Context, homeDir string, childEnv []string, args []string) string {
	normAbs := func(p string) string {
		p = strings.TrimSpace(p)
		if p == "" || !filepath.IsAbs(p) {
			return ""
		}
		return fsutil.ResolveNearest(filepath.Clean(p))
	}
	envVal := func(key string) (string, bool) {
		prefix := key + "="
		var val string
		var found bool
		for _, kv := range childEnv {
			if v, ok := strings.CutPrefix(kv, prefix); ok {
				val = v
				found = true
			}
		}
		return val, found
	}

	if harnessName == "opencode" {
		if childEnv != nil {
			if v, ok := envVal("OPENCODE_DB"); ok && strings.TrimSpace(v) != "" {
				return normAbs(v)
			}
			if !opensOpenCodeProfileDB(args) && slices.ContainsFunc(args, isOpenCodeRemoteArg) {
				return ""
			}
			if homeDir == "" || homeDir == string(filepath.Separator) {
				return ""
			}
			xdgData, _ := envVal("XDG_DATA_HOME")
			return normAbs(filepath.Join(fsutil.XDG(xdgData, homeDir, ".local/share"), "opencode", "opencode.db"))
		}
		launchArgs := ApplyLaunchArgs(harnessName, args)
		xdgData := cmp.Or(strings.TrimSpace(profileCtx.Env["XDG_DATA_HOME"]), os.Getenv("XDG_DATA_HOME"))
		if opensOpenCodeProfileDB(launchArgs) && profileCtx.SelectsConfigDir() {
			return normAbs(ResolveOpenCodeDBPath(profileCtx, homeDir, xdgData))
		}
		if !opensOpenCodeProfileDB(launchArgs) && slices.ContainsFunc(launchArgs, isOpenCodeRemoteArg) {
			return ""
		}
		if v := strings.TrimSpace(profileCtx.Env["OPENCODE_DB"]); v != "" {
			return normAbs(fsutil.ExpandHome(v, homeDir))
		}
		if homeDir == "" || homeDir == string(filepath.Separator) {
			return ""
		}
		return normAbs(filepath.Join(fsutil.XDG(xdgData, homeDir, ".local/share"), "opencode", "opencode.db"))
	}

	d, ok := harness.Lookup(harnessName)
	if !ok {
		return ""
	}
	if harnessName == "pi" || harnessName == "omp" {
		if childEnv != nil {
			if v, ok := envVal("PI_CODING_AGENT_SESSION_DIR"); ok && strings.TrimSpace(v) != "" {
				return normAbs(v)
			}
		} else if v := strings.TrimSpace(profileCtx.Env["PI_CODING_AGENT_SESSION_DIR"]); v != "" {
			return normAbs(fsutil.ExpandHome(v, homeDir))
		}
	}
	key := d.ProfileEnvKey
	if key == "" && len(d.ConfigEnvKeys) > 0 {
		key = d.ConfigEnvKeys[0]
	}
	if childEnv != nil && key != "" {
		if v, ok := envVal(key); ok && strings.TrimSpace(v) != "" {
			return normAbs(v)
		}
	}
	if dir := profileCtx.LaunchConfigDir(harnessName, homeDir, nil); dir != "" {
		return normAbs(dir)
	}
	if key != "" {
		if v := strings.TrimSpace(profileCtx.Env[key]); v != "" {
			return normAbs(fsutil.ExpandHome(v, homeDir))
		}
	}
	return ""
}

func hasLiveSiblingSession(stateDir string, selfPID int, harnessName, cwd, projectRoot, targetStore string) bool {
	if stateDir == "" {
		return false
	}
	peers, err := sessionctl.Discover(stateDir)
	if err != nil {
		return true
	}
	norm := func(p string) string {
		p = strings.TrimSpace(p)
		if p == "" {
			return ""
		}
		return fsutil.ResolveOrSelf(filepath.Clean(p))
	}
	targetCWD := norm(cwd)
	targetRoot := norm(projectRoot)
	normStore := func(p string) string {
		p = strings.TrimSpace(p)
		if p == "" || !filepath.IsAbs(p) {
			return ""
		}
		return fsutil.ResolveNearest(filepath.Clean(p))
	}
	targetStoreNorm := normStore(targetStore)
	for _, m := range peers {
		if m.PID == selfPID {
			continue
		}
		if m.Harness != harnessName {
			continue
		}
		peerCWD := norm(m.CWD)
		peerRoot := norm(m.ProjectRoot)
		sameProject := (targetCWD != "" && (peerCWD == targetCWD || peerRoot == targetCWD)) ||
			(targetRoot != "" && (peerCWD == targetRoot || peerRoot == targetRoot))
		if !sameProject {
			continue
		}
		peerStoreNorm := normStore(m.ConversationStore)
		if targetStoreNorm != "" && peerStoreNorm != "" && targetStoreNorm != peerStoreNorm {
			continue
		}
		return true
	}
	return false
}

func resolveSessionKeys(prefs config.Preferences) (byte, []byte) {
	tuiKey := byte(0x1D)
	if prefs.TUIKey != "" {
		if k, kerr := config.ParseTUIKey(prefs.TUIKey); kerr == nil {
			tuiKey = k
		}
	}
	var reloadKey []byte
	if prefs.ReloadKey != "" {
		if rk, rerr := config.ParseReloadKey(prefs.ReloadKey); rerr == nil {
			if len(rk) != 1 || rk[0] != tuiKey {
				reloadKey = rk
			}
		}
	}
	return tuiKey, reloadKey
}

func (l *Launcher) makeValidateChangeSet(cwd, homeDir, projectRoot, rtDirPath string) func(ctx context.Context, profile string, cs session.ChangeSet) error {
	return func(ctx context.Context, profile string, cs session.ChangeSet) error {
		if ctx != nil && ctx.Err() != nil {
			return ctx.Err()
		}
		if err := cs.Validate(); err != nil {
			return &sessionctl.APIError{
				StatusCode: http.StatusBadRequest,
				Code:       "invalid_changeset",
				Message:    err.Error(),
			}
		}
		cfg, err := config.Load(l.configDir(), cwd)
		if err != nil {
			return &sessionctl.APIError{
				StatusCode: http.StatusUnprocessableEntity,
				Code:       "invalid_config",
				Message:    fmt.Sprintf("loading config: %v", err),
			}
		}
		if err := cs.ValidateWithConfigVars(cfg, profile, session.PathVars{
			Home:        homeDir,
			ConfigDir:   xdgConfigDir(homeDir),
			ProjectRoot: projectRoot,
			RuntimeDir:  rtDirPath,
		}); err != nil {
			return &sessionctl.APIError{
				StatusCode: http.StatusUnprocessableEntity,
				Code:       "validation_failed",
				Message:    err.Error(),
			}
		}
		if cs.Scope == session.ScopeProfile && len(cs.Variants) > 0 {
			return &sessionctl.APIError{
				StatusCode: http.StatusUnprocessableEntity,
				Code:       "validation_failed",
				Message:    "profile scope does not support capability_variants; use session or project scope",
			}
		}
		return nil
	}
}

func (l *Launcher) makeBuildInspect(cwd, homeDir, projectRoot, rtDirPath string) func(ctx context.Context, st session.State, staged *session.ChangeSet, gen, childPID int, hostState string, meta sessionctl.Meta) (*sessionctl.InspectResponse, error) {
	return func(_ context.Context, st session.State, staged *session.ChangeSet, gen, childPID int, hostState string, meta sessionctl.Meta) (*sessionctl.InspectResponse, error) {
		var stagedHash string
		if staged != nil {
			stagedHash = staged.Hash()
		}

		cfg, err := config.Load(l.configDir(), cwd)
		if err != nil {
			return buildFallbackInspect(st, staged, stagedHash, gen, childPID, hostState, meta, true), nil
		}

		l2 := *l
		l2.Interactive = false
		l2.promptProjectTrust = false
		l2.Prompter = nil
		if st.Profile != "" {
			l2.Profile = st.Profile
		}
		l2.VariantOverrides = cloneVariantsMap(st.Variants)
		l2.UnrestrictedNetwork = st.UnrestrictedNetwork || st.NetworkMode == "unrestricted"

		res, selErr := l2.ResolveSelection(cfg, cwd, homeDir, SelectionInputs{
			Agent:          st.Harness,
			Credentials:    l2.Credentials,
			CredentialsSet: l2.CredentialsSet,
		})
		if selErr != nil || res.Refused != nil {
			return buildFallbackInspect(st, staged, stagedHash, gen, childPID, hostState, meta, true), nil
		}

		cfg, rc := res.Config, res.RC
		registry := capability.MergedRegistry(capability.FromConfigDefs(cfg.Capabilities))
		getenv := PreviewGetenv(rc.Context.Env, homeDir)
		sbRes, sbErr := ResolveSandbox(cfg, rc, SandboxInputs{
			ProjectRoot:         projectRoot,
			HomeDir:             homeDir,
			Getenv:              getenv,
			WithCaps:            st.WithCaps,
			WithoutCaps:         st.WithoutCaps,
			UnrestrictedNetwork: l2.UnrestrictedNetwork,
			Variants: sandbox.VariantSelectionOptions{
				CLIOverrides: st.Variants,
				Consent:      l2.ConsentStore,
				Interactive:  false,
				AutoYes:      l2.AutoYes,
				EnvLookup:    getenv,
			},
		})
		if sbErr != nil {
			return buildFallbackInspect(st, staged, stagedHash, gen, childPID, hostState, meta, true), nil
		}

		sandboxCfg, sbDisabled := sbRes.Config, sbRes.Disabled
		if !sbDisabled {
			sandboxCfg = applySessionSandboxOverridesWithEnv(sandboxCfg, &st, false, cfg.NeverAllow, cfg.NeverAllowEnv, session.PathVars{
				Home:        homeDir,
				ConfigDir:   xdgConfigDir(homeDir),
				ProjectRoot: projectRoot,
				RuntimeDir:  rtDirPath,
			})
		}

		var prefYolo *bool
		if cfg.Preferences != nil {
			prefYolo = cfg.Preferences.Yolo
		}
		effectiveYolo := l2.resolveEffectiveYolo(prefYolo, rc.Context.Yolo, st.AutoApprove)
		if st.AutoApprove != nil {
			effectiveYolo = *st.AutoApprove
		}

		var policy *sandbox.Policy
		if !sbDisabled {
			policy, _, _ = sandbox.PolicyFromConfig(sandboxCfg, sandbox.Paths{
				ProjectRoot:  projectRoot,
				MainWorktree: aidectx.MainWorktree(cwd),
				RuntimeDir:   rtDirPath,
				HomeDir:      homeDir,
				TempDir:      os.TempDir(),
				Env:          previewPolicyEnvSlice(rc.Context.Env, homeDir),
			})
		}

		var activeNames []string
		var activeCaps []sessionctl.CapabilitySummary
		var allEnvAllow []string
		if sandboxCfg != nil {
			allEnvAllow = append(allEnvAllow, sandboxCfg.EnvAllow...)
		}
		if sbRes.Caps != nil {
			for _, rcap := range sbRes.Caps.Capabilities {
				activeNames = append(activeNames, rcap.Name)
				source := "--with"
				if sbRes.ContextCaps[rcap.Name] {
					source = "context config"
				}
				prov := sbRes.Provenance[rcap.Name]
				def := registry[rcap.Name]
				activeCaps = append(activeCaps, sessionctl.CapabilitySummary{
					Name:          rcap.Name,
					Description:   def.Description,
					Source:        source,
					Variants:      slices.Clone(prov.Variants),
					ReadablePaths: slices.Clone(rcap.Readable),
					WritablePaths: slices.Clone(rcap.Writable),
				})
				allEnvAllow = append(allEnvAllow, rcap.EnvAllow...)
			}
		}

		disabledNames := slices.Clone(st.WithoutCaps)
		if cfg != nil && cfg.ProjectOverride != nil {
			disabledNames = append(disabledNames, cfg.ProjectOverride.DisabledCapabilities...)
		}

		var suggestedCaps []sessionctl.CapabilitySummary
		for _, match := range detectSuggestedCapabilities(projectRoot, cfg.Capabilities, activeNames, disabledNames) {
			suggestedCaps = append(suggestedCaps, sessionctl.CapabilitySummary{
				Name:          match.Name,
				Description:   match.Cap.Description,
				Source:        "detected",
				ReadablePaths: slices.Clone(match.Cap.Readable),
				WritablePaths: slices.Clone(match.Cap.Writable),
				DetectionHint: match.Hint,
			})
		}

		netMode := "outbound"
		var allowPorts []int
		var activeGuards, skippedGuards, guardOverrides, availGuardNames, readable, writable, denied []string
		var isolationTier *sandbox.IsolationTier
		if policy != nil {
			if policy.Network != "" {
				netMode = string(policy.Network)
			}
			tier := sandbox.PlatformIsolationTier(*policy)
			isolationTier = &tier
			allowPorts = slices.Clone(policy.AllowPorts)
			activeGuards = slices.Clone(policy.Guards)
			availGuardNames = sandbox.AvailableGuardNames(policy.Guards)
			for _, gr := range sandbox.EvaluateGuards(policy) {
				if len(gr.Rules) == 0 && len(gr.Skipped) > 0 {
					skippedGuards = append(skippedGuards, gr.Name+": "+strings.Join(gr.Skipped, "; "))
				}
				for _, o := range gr.Overrides {
					guardOverrides = append(guardOverrides, fmt.Sprintf("%s=%s (overrides %s)", o.EnvVar, o.Value, o.DefaultPath))
				}
			}
			readable = slices.Clone(policy.ExtraReadable)
			writable = slices.Clone(policy.ExtraWritable)
			denied = slices.Clone(policy.ExtraDenied)
		} else if sbDisabled {
			if st.NetworkMode != "" {
				netMode = st.NetworkMode
			} else if st.UnrestrictedNetwork {
				netMode = "unrestricted"
			}
			allowPorts = slices.Clone(st.AllowPorts)
			readable = slices.Clone(st.ExtraReadable)
			writable = slices.Clone(st.ExtraWritable)
			denied = slices.Clone(st.ExtraDenied)
		}

		envNamesMap := make(map[string]bool)
		for k := range rc.Context.Env {
			envNamesMap[k] = true
		}
		for k := range st.SessionEnv {
			envNamesMap[k] = true
		}
		envNames := slices.Sorted(maps.Keys(envNamesMap))
		secretRefNames := slices.Sorted(maps.Keys(st.SessionSecretRefs))

		var trustFiles []sessionctl.TrustSummary
		ts := l2.trustStore()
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

		var unguarded []string
		if sandboxCfg != nil {
			unguarded = slices.Clone(sandboxCfg.Unguard)
		} else {
			unguarded = slices.Clone(st.Unguard)
		}

		availCaps := buildCapabilitySummaries(registry)
		availGateways := buildGatewaySummaries(rc.Context, st.Gateway)

		var availHarnesses []string
		for _, d := range harness.All() {
			if d.Launchable() {
				availHarnesses = append(availHarnesses, d.Name)
			}
		}
		slices.Sort(availHarnesses)

		allGuards := guards.AllGuards()
		availGuards := make([]sessionctl.GuardSummary, 0, len(allGuards))
		for _, g := range allGuards {
			availGuards = append(availGuards, sessionctl.GuardSummary{
				Name:   g.Name(),
				Type:   g.Type(),
				Active: slices.Contains(activeGuards, g.Name()),
			})
		}

		harnessName := cfg.HarnessOf(rc.Context.Agent)
		if harnessName == "" {
			harnessName = st.Harness
		}
		harnessConfigDir := ""
		if dir := launchConfigDir(harnessName, rc.Context, homeDir, os.Getenv); dir != "" {
			harnessConfigDir = fsutil.Tilde(dir, homeDir)
		}

		var inheritedGrants []string
		for _, ig := range res.Gate.InheritedGrants {
			inheritedGrants = append(inheritedGrants, fmt.Sprintf("%s: %s (%s)", ig.Kind, ig.Value, ig.Source))
		}

		neverAllowEnvSet := make(map[string]bool)
		for _, k := range cfg.NeverAllowEnv {
			neverAllowEnvSet[k] = true
		}
		if sbRes.Caps != nil {
			for _, k := range sbRes.Caps.NeverAllowEnv {
				neverAllowEnvSet[k] = true
			}
		}
		var blockedEnvVars []string
		for _, k := range envNames {
			if neverAllowEnvSet[k] {
				blockedEnvVars = append(blockedEnvVars, k)
			}
		}

		var provDrift, provDriftMsg string
		if d, dmsg, derr := resolveProvisionDrift(cfg, l2.configDir(), sessionctl.DefaultStateDir(homeDir), homeDir, rc.Name, rc.Context.Agent, rc.Context.Env, ""); derr == nil && d != provision.DriftNone {
			switch d {
			case provision.DriftNone:
				// handled by outer condition
			case provision.DriftConfigChanged:
				provDrift = "config_changed"
			case provision.DriftNeverSynced:
				provDrift = "never_synced"
			}
			provDriftMsg = dmsg
		}

		startTime := sessionctl.TimeFromStartTimestamp(meta.StartTime)

		return &sessionctl.InspectResponse{
			SchemaVersion: sessionctl.SchemaVersion,
			Meta:          meta,
			Generation:    gen,
			ChildPID:      childPID,
			HostState:     hostState,
			State:         st,
			Staged:        staged,
			StagedHash:    stagedHash,
			Effective: sessionctl.InspectPolicy{
				Profile:           st.Profile,
				MatchReason:       rc.MatchReason,
				Harness:           st.Harness,
				HarnessConfigDir:  harnessConfigDir,
				Gateway:           st.Gateway,
				AutoApprove:       effectiveYolo,
				SandboxDisabled:   sbDisabled,
				IsolationTier:     isolationTier,
				NetworkMode:       netMode,
				AllowPorts:        allowPorts,
				ActiveCaps:        activeCaps,
				DisabledCaps:      slices.Clone(st.WithoutCaps),
				SuggestedCaps:     suggestedCaps,
				ActiveGuards:      activeGuards,
				SkippedGuards:     skippedGuards,
				GuardOverrides:    guardOverrides,
				Unguarded:         unguarded,
				AvailableGuards:   availGuardNames,
				InheritedGrants:   inheritedGrants,
				ReadablePaths:     readable,
				WritablePaths:     writable,
				DeniedPaths:       denied,
				NeverAllow:        slices.Clone(cfg.NeverAllow),
				EnvNames:          envNames,
				BlockedEnvVars:    blockedEnvVars,
				CredWarnings:      capability.CredentialWarnings(allEnvAllow),
				SecretRefNames:    secretRefNames,
				TrustFiles:        trustFiles,
				ProvisionDrift:    provDrift,
				ProvisionDriftMsg: provDriftMsg,
				Generation:        gen,
				StartTime:         startTime,
				ShowInfo:          string(rc.Preferences.ShowInfo.EffectiveMode()),
			},
			Available: sessionctl.InspectAvailable{
				Capabilities:         availCaps,
				Gateways:             availGateways,
				Harnesses:            availHarnesses,
				Guards:               availGuards,
				NetworkModes:         []string{"outbound", "unrestricted", "none"},
				DefaultHarnessSwitch: cmp.Or(rc.Preferences.HarnessSwitch, config.HarnessSwitchTransfer),
			},
		}, nil
	}
}

func buildFallbackInspect(
	st session.State,
	staged *session.ChangeSet,
	stagedHash string,
	gen, childPID int,
	hostState string,
	meta sessionctl.Meta,
	drift bool,
) *sessionctl.InspectResponse {
	resp := sessionctl.BuildFallbackInspect(st, staged, stagedHash, gen, childPID, hostState, meta, drift)
	return &resp
}

func (l *Launcher) makePersistScope(cwd string) func(ctx context.Context, prev, next session.State, cs *session.ChangeSet) error {
	return func(ctx context.Context, prev, next session.State, cs *session.ChangeSet) error {
		if ctx != nil && ctx.Err() != nil {
			return ctx.Err()
		}
		if cs == nil || cs.IsEmpty() {
			return nil
		}
		switch cs.Scope {
		case "", session.ScopeSession:
			return nil

		case session.ScopeProject:
			poPath, err := config.ProjectConfigWriteTarget(cwd, false)
			if err != nil {
				return err
			}
			po, err := config.LoadProjectOverrideFile(poPath)
			if err != nil {
				return fmt.Errorf("loading project config %s: %w", poPath, err)
			}
			applyChangeSetToProjectOverride(po, cs)
			return config.WriteProjectOverrideWithTrust(poPath, po, l.trustStore())

		case session.ScopeProfile:
			fresh, err := config.Load(l.configDir(), "")
			if err != nil {
				return fmt.Errorf("loading config for profile persistence: %w", err)
			}
			profileName := next.Profile
			if profileName == "" {
				profileName = prev.Profile
			}
			if profileName == "" {
				profileName = fresh.DefaultContext
			}
			pctx, ok := fresh.Contexts[profileName]
			if !ok {
				return fmt.Errorf("profile %q not found in %s", profileName, l.configDir())
			}
			if err := applyChangeSetToContext(&pctx, cs, profileName, next.Harness); err != nil {
				return err
			}
			fresh.Contexts[profileName] = pctx
			return config.WriteConfigTo(fresh, filepath.Join(l.configDir(), "config.yaml"))

		default:
			return fmt.Errorf("unsupported change set scope %q", cs.Scope)
		}
	}
}

func applyChangeSetToProjectOverride(po *config.ProjectOverride, cs *session.ChangeSet) {
	if len(cs.WithCaps) > 0 {
		po.Capabilities = fsutil.Dedup(append(po.Capabilities, cs.WithCaps...))
		po.DisabledCapabilities = removeStrings(po.DisabledCapabilities, cs.WithCaps)
	}
	if len(cs.WithoutCaps) > 0 {
		po.Capabilities = removeStrings(po.Capabilities, cs.WithoutCaps)
		po.DisabledCapabilities = fsutil.Dedup(append(po.DisabledCapabilities, cs.WithoutCaps...))
	}
	if len(cs.Variants) > 0 {
		if po.CapabilityVariants == nil {
			po.CapabilityVariants = make(map[string][]string, len(cs.Variants))
		}
		for k, v := range cs.Variants {
			if len(v) == 0 {
				delete(po.CapabilityVariants, k)
			} else {
				po.CapabilityVariants[k] = fsutil.Dedup(v)
			}
		}
	}
	if hasSandboxMutations(cs) {
		if po.Sandbox == nil {
			po.Sandbox = &config.SandboxPolicy{}
		}
		applyChangeSetToSandboxPolicy(po.Sandbox, cs)
	}
	if cs.AutoApprove != nil {
		v := *cs.AutoApprove
		po.Yolo = &v
	}
	if cs.Harness != "" {
		po.Agent = cs.Harness
	}
	for _, k := range cs.UnsetSessionEnv {
		delete(po.Env, k)
	}
	if len(cs.SessionEnv) > 0 {
		if po.Env == nil {
			po.Env = make(map[string]string, len(cs.SessionEnv))
		}
		maps.Copy(po.Env, cs.SessionEnv)
	}
}

func applyChangeSetToContext(pctx *config.Context, cs *session.ChangeSet, profileName, harnessName string) error {
	if len(cs.Variants) > 0 {
		return fmt.Errorf("profile scope does not support capability_variants; use session or project scope")
	}
	if len(cs.WithCaps) > 0 {
		pctx.Capabilities = fsutil.Dedup(append(pctx.Capabilities, cs.WithCaps...))
	}
	if len(cs.WithoutCaps) > 0 {
		pctx.Capabilities = removeStrings(pctx.Capabilities, cs.WithoutCaps)
	}
	if hasSandboxMutations(cs) {
		if pctx.Sandbox != nil && !pctx.Sandbox.Disabled && pctx.Sandbox.Inline == nil && pctx.Sandbox.ProfileName != "" {
			return fmt.Errorf("profile %q uses named sandbox %q; edit that sandbox profile directly", profileName, pctx.Sandbox.ProfileName)
		}
		if pctx.Sandbox == nil {
			pctx.Sandbox = &config.SandboxRef{Inline: &config.SandboxPolicy{}}
		}
		if pctx.Sandbox.Disabled {
			pctx.Sandbox.Disabled = false
		}
		if pctx.Sandbox.Inline == nil {
			pctx.Sandbox.Inline = &config.SandboxPolicy{}
		}
		applyChangeSetToSandboxPolicy(pctx.Sandbox.Inline, cs)
	}
	if cs.AutoApprove != nil {
		v := *cs.AutoApprove
		pctx.Yolo = &v
	}
	if cs.Harness != "" {
		pctx.Agent = cs.Harness
		harnessName = cs.Harness
	}
	if cs.Gateway != "" && harnessName != "" {
		pctx.GatewayChoice = maps.Clone(pctx.GatewayChoice)
		if pctx.GatewayChoice == nil {
			pctx.GatewayChoice = make(map[string]string)
		}
		pctx.GatewayChoice[harnessName] = cs.Gateway
	}
	for _, k := range cs.UnsetSessionEnv {
		delete(pctx.Env, k)
	}
	if len(cs.SessionEnv) > 0 {
		if pctx.Env == nil {
			pctx.Env = make(map[string]string, len(cs.SessionEnv))
		}
		maps.Copy(pctx.Env, cs.SessionEnv)
	}
	return nil
}

func hasSandboxMutations(cs *session.ChangeSet) bool {
	return len(cs.ExtraReadable) > 0 ||
		len(cs.ExtraWritable) > 0 ||
		len(cs.ExtraDenied) > 0 ||
		len(cs.EnvAllow) > 0 ||
		len(cs.UnsetEnvAllow) > 0 ||
		len(cs.Unguard) > 0 ||
		len(cs.Reguard) > 0 ||
		cs.NetworkMode != "" ||
		cs.UnrestrictedNetwork != nil ||
		len(cs.AllowPorts) > 0
}

func applyChangeSetToSandboxPolicy(sp *config.SandboxPolicy, cs *session.ChangeSet) {
	if len(cs.ExtraReadable) > 0 {
		sp.ReadableExtra = fsutil.Dedup(append(sp.ReadableExtra, cs.ExtraReadable...))
	}
	if len(cs.ExtraWritable) > 0 {
		sp.WritableExtra = fsutil.Dedup(append(sp.WritableExtra, cs.ExtraWritable...))
	}
	if len(cs.ExtraDenied) > 0 {
		sp.DeniedExtra = fsutil.Dedup(append(sp.DeniedExtra, cs.ExtraDenied...))
	}
	if len(cs.UnsetEnvAllow) > 0 {
		sp.EnvAllow = removeStrings(sp.EnvAllow, cs.UnsetEnvAllow)
	}
	if len(cs.EnvAllow) > 0 {
		sp.EnvAllow = fsutil.Dedup(append(sp.EnvAllow, cs.EnvAllow...))
	}
	if len(cs.Unguard) > 0 {
		sp.Unguard = fsutil.Dedup(append(sp.Unguard, cs.Unguard...))
	}
	if len(cs.Reguard) > 0 {
		sp.Unguard = removeStrings(sp.Unguard, cs.Reguard)
	}
	if cs.NetworkMode != "" || cs.UnrestrictedNetwork != nil || len(cs.AllowPorts) > 0 {
		if sp.Network == nil {
			sp.Network = &config.NetworkPolicy{}
		}
		if cs.NetworkMode != "" {
			sp.Network.Mode = cs.NetworkMode
		}
		if cs.UnrestrictedNetwork != nil {
			if *cs.UnrestrictedNetwork {
				sp.Network.Mode = "unrestricted"
			} else if cs.NetworkMode == "" && sp.Network.Mode == "unrestricted" {
				sp.Network.Mode = "outbound"
			}
		}
		for _, port := range cs.AllowPorts {
			if !slices.Contains(sp.Network.AllowPorts, port) {
				sp.Network.AllowPorts = append(sp.Network.AllowPorts, port)
			}
		}
	}
}

func removeStrings(base, drop []string) []string {
	if len(base) == 0 || len(drop) == 0 {
		return base
	}
	dropSet := make(map[string]bool, len(drop))
	for _, d := range drop {
		dropSet[d] = true
	}
	var out []string
	for _, s := range base {
		if !dropSet[s] {
			out = append(out, s)
		}
	}
	return out
}

func buildCapabilitySummaries(registry map[string]capability.Capability) []sessionctl.CapabilitySummary {
	availCaps := make([]sessionctl.CapabilitySummary, 0, len(registry))
	for _, name := range slices.Sorted(maps.Keys(registry)) {
		def := registry[name]
		var varNames []string
		for _, v := range def.Variants {
			varNames = append(varNames, v.Name)
		}
		availCaps = append(availCaps, sessionctl.CapabilitySummary{
			Name:            name,
			Description:     def.Description,
			Variants:        varNames,
			DefaultVariants: slices.Clone(def.DefaultVariants),
			ReadablePaths:   slices.Clone(def.Readable),
			WritablePaths:   slices.Clone(def.Writable),
		})
	}
	return availCaps
}

func buildGatewaySummaries(ctx config.Context, activeGateway string) []sessionctl.GatewaySummary {
	gws := ctx.Gateways
	availGateways := make([]sessionctl.GatewaySummary, 0, len(gws))
	for _, name := range slices.Sorted(maps.Keys(gws)) {
		gw := gws[name]
		kind := "gateway"
		url := gateway.Endpoint(gw).BaseURL
		if gw.SwitchSpec() != nil {
			kind = "switch"
			url = ""
		} else if !gw.RequiresToken() {
			kind = "keyless"
		}
		availGateways = append(availGateways, sessionctl.GatewaySummary{
			Name:      name,
			Kind:      kind,
			URL:       url,
			Store:     gw.Store,
			Key:       gw.Key,
			Harnesses: slices.Clone(gw.EffectiveHarnesses()),
			Active:    name == activeGateway,
		})
	}
	return availGateways
}
