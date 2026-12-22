package launcher

import (
	"cmp"
	"context"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"

	"github.com/jskswamy/aide/internal/config"
	"github.com/jskswamy/aide/internal/handoff"
	"github.com/jskswamy/aide/internal/session"
	"github.com/jskswamy/aide/internal/sessionhost"
	"github.com/jskswamy/aide/pkg/conversation"
)

type prepareGenerationOpts struct {
	HandoffPath   string
	PriorBlock    string // scrubbed in-memory prior block for passive same-harness restart re-attachment
	SourceHarness string
}

// handoffMemory retains the scrubbed prior-conversation block in host memory
// across mid-session harness switches and passive same-harness restarts so
// neither multi-hop switches (e.g. Claude -> Codex -> Pi) nor permission
// restarts on passive harnesses (e.g. Claude --append-system-prompt-file)
// drop transferred context. Never persisted to disk.
type handoffMemory struct {
	mu            sync.Mutex
	priorBlock    string
	sourceHarness string
}

func (m *handoffMemory) get() (priorBlock, sourceHarness string) {
	if m == nil {
		return "", ""
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.priorBlock, m.sourceHarness
}

func (m *handoffMemory) set(priorBlock, sourceHarness string) {
	if m == nil {
		return
	}
	m.mu.Lock()
	m.priorBlock = priorBlock
	m.sourceHarness = sourceHarness
	m.mu.Unlock()
}

func (m *handoffMemory) clear() {
	m.set("", "")
}

// collectSecretValues extracts unique decrypted secret values (length >=
// handoff.MinExactSecretLen) from in-memory maps so handoff.Build can perform
// exact-substring redaction without persisting secrets to disk.
func collectSecretValues(sources ...map[string]string) []string {
	var out []string
	seen := make(map[string]bool)
	for _, m := range sources {
		for _, v := range m {
			if len(v) < handoff.MinExactSecretLen || seen[v] {
				continue
			}
			seen[v] = true
			out = append(out, v)
		}
	}
	return out
}

// isPathDenied reports whether targetPath (or its symlink-resolved path) is
// equal to or nested beneath any path in denied.
func isPathDenied(targetPath string, denied []string) bool {
	if targetPath == "" || len(denied) == 0 {
		return false
	}
	candidates := []string{filepath.Clean(targetPath)}
	if resolved, err := filepath.EvalSymlinks(targetPath); err == nil && resolved != "" {
		resolved = filepath.Clean(resolved)
		if resolved != candidates[0] {
			candidates = append(candidates, resolved)
		}
	}
	for _, d := range denied {
		if d == "" {
			continue
		}
		dCands := []string{filepath.Clean(d)}
		if resolved, err := filepath.EvalSymlinks(d); err == nil && resolved != "" {
			resolved = filepath.Clean(resolved)
			if resolved != dCands[0] {
				dCands = append(dCands, resolved)
			}
		}
		for _, c := range candidates {
			for _, dc := range dCands {
				if c == dc || strings.HasPrefix(c, dc+string(filepath.Separator)) {
					return true
				}
			}
		}
	}
	return false
}

// makePrepareSwitch constructs the post-exit sessionhost.PrepareSwitchFunc
// callback that owns in-memory multi-hop state, resolves preferences.harness_switch,
// builds the scrubbed handoff file, and rebuilds NextSpec with transient HandoffArgs.
func (l *Launcher) makePrepareSwitch(
	cwd, homeDir, projectRoot, rtDirPath, sbDirPath string,
	cleanEnv bool,
	origProfile, origAgentOverride, origHarness string,
	keptCLIArgs, ephemeralSecretArgs []string,
	mem *handoffMemory,
) sessionhost.PrepareSwitchFunc {
	return l.makePrepareSwitchWithCache(
		cwd, homeDir, projectRoot, rtDirPath, sbDirPath,
		cleanEnv, origProfile, origAgentOverride, origHarness,
		keptCLIArgs, ephemeralSecretArgs, mem, nil,
	)
}

func (l *Launcher) makePrepareSwitchWithCache(
	cwd, homeDir, projectRoot, rtDirPath, sbDirPath string,
	cleanEnv bool,
	origProfile, origAgentOverride, origHarness string,
	keptCLIArgs, ephemeralSecretArgs []string,
	mem *handoffMemory,
	secretCache *sessionSecretCache,
) sessionhost.PrepareSwitchFunc {
	secretArgs := slices.Clone(ephemeralSecretArgs)
	if mem == nil {
		mem = &handoffMemory{}
	}

	return func(ctx context.Context, req sessionhost.SwitchRequest) (*sessionhost.GenerationSpec, string, error) {
		if ctx != nil && ctx.Err() != nil {
			return nil, "", ctx.Err()
		}

		// Always unlink prior handoff-*.md files on every harness switch.
		_ = handoff.CleanDir(rtDirPath)

		isRT := req.ChangeSet != nil && req.ChangeSet.ResumeTarget != nil
		isHandoffRT := isRT && req.ChangeSet.ResumeTarget.Mode == session.ResumeModeCrossHarnessHandoff
		if isRT && !isHandoffRT {
			mem.clear()
			return nil, "", nil
		}

		mode := ""
		if req.ChangeSet != nil && !isHandoffRT {
			mode = req.ChangeSet.TransferMode
		}
		if !isHandoffRT {
			if mode == "" {
				mode = l.resolveDefaultHarnessSwitch(cwd)
			}
			if mode == config.HarnessSwitchFresh {
				mem.clear()
				return nil, "", nil
			}
		}

		var prevHarness string
		var srcHarness string
		var srcEnv map[string]string
		var srcArgs []string
		var prevSecrets []string
		var profileName string
		if req.PrevSpec != nil {
			prevHarness = req.PrevSpec.State.Harness
			srcHarness = prevHarness
			srcEnv = envSliceToMap(req.PrevSpec.Env)
			srcArgs = req.PrevSpec.Args
			prevSecrets = req.PrevSpec.SecretValues
			profileName = req.PrevSpec.State.Profile
		}
		if candProf := cmp.Or(req.Candidate.Profile, origProfile); candProf != "" {
			profileName = candProf
		}
		srcSessionID := req.SourceSessionID
		vtFallback := req.VTFallback
		prior, _ := mem.get()
		var envLookup func(string) string
		if len(srcEnv) > 0 {
			envLookup = func(k string) string { return srcEnv[k] }
		}

		if isHandoffRT {
			rt := req.ChangeSet.ResumeTarget
			samePrevHarness := strings.EqualFold(strings.TrimSpace(rt.SourceHarness), strings.TrimSpace(prevHarness))
			isActiveConv := samePrevHarness && rt.HarnessSessionID != "" && rt.HarnessSessionID == req.SourceSessionID
			srcHarness = rt.SourceHarness
			srcSessionID = rt.HarnessSessionID
			if !isActiveConv {
				prior = ""
				vtFallback = ""
				srcArgs = nil
			}
			if !samePrevHarness {
				envLookup = nil
			}
		}
		srcStore := l.sourceStoreForHandoff(cwd, homeDir, projectRoot, profileName, srcHarness, srcArgs, envLookup)
		var dstHarness string
		var nextSecrets []string
		var nextRuntimeDenied bool
		if req.NextSpec != nil {
			dstHarness = req.NextSpec.State.Harness
			nextSecrets = req.NextSpec.SecretValues
			nextRuntimeDenied = req.NextSpec.RuntimeDirDenied
		}

		res, err := handoff.Build(ctx, handoff.Request{
			SourceHarness:   srcHarness,
			TargetHarness:   dstHarness,
			SourceSessionID: srcSessionID,
			RuntimeDir:      rtDirPath,
			ProjectRoot:     projectRoot,
			SourceStore:     srcStore,
			PrevStarted:     req.PrevStarted,
			VTFallback:      vtFallback,
			PriorBlock:      prior,
			SecretValues:    slices.Concat(prevSecrets, nextSecrets),
		})
		if err != nil {
			return nil, "", err
		}
		if res.Empty {
			return nil, "", nil
		}

		// Notice-only target harness (no verified interactive handoff CLI flag).
		if req.NextSpec == nil || !req.NextSpec.HasHarnessDesc || req.NextSpec.HarnessDesc.HandoffArgs == nil {
			if nextRuntimeDenied {
				_ = os.Remove(res.HandoffFile)
				return nil, "", fmt.Errorf("sandbox denies access to runtime dir %s", rtDirPath)
			}
			mem.set(res.PriorBlock, srcHarness)
			notice := fmt.Sprintf("aide: conversation handoff written to %s", res.HandoffFile)
			return nil, notice, nil
		}

		rebuilt, rerr := l.prepareGenerationWithOpts(
			ctx, cwd, homeDir, projectRoot, rtDirPath, sbDirPath,
			cleanEnv, origProfile, origAgentOverride, origHarness,
			keptCLIArgs, secretArgs, req.Candidate, req.ChangeSet, req.GenNum,
			prepareGenerationOpts{
				HandoffPath:   res.HandoffFile,
				SourceHarness: srcHarness,
			},
			secretCache,
		)
		if rerr != nil {
			_ = os.Remove(res.HandoffFile)
			return nil, "", rerr
		}

		// Retain the scrubbed prior block across both passive and interactive
		// targets so subsequent switches (e.g. Claude -> Codex -> Pi) do not
		// lose earlier turns whose tool-read output was omitted on extraction.
		mem.set(res.PriorBlock, srcHarness)

		var notice string
		if req.NextSpec.HarnessDesc.HandoffPassive {
			notice = fmt.Sprintf("aide: transferred conversation to %s (attached silently)", dstHarness)
		} else {
			notice = fmt.Sprintf("aide: transferred conversation to %s (handoff prompt ready)", dstHarness)
		}
		return rebuilt, notice, nil
	}
}

func (l *Launcher) sourceStoreForHandoff(cwd, homeDir, projectRoot, profileName, sourceHarness string, sourceArgs []string, envLookup func(string) string) conversation.Store {
	loaded, err := config.Load(l.configDir(), cwd)
	if err != nil || loaded == nil {
		return conversation.Store{}
	}
	l2 := *l
	l2.Interactive = false
	l2.promptProjectTrust = false
	l2.Prompter = nil
	if l2.IgnoreProjectConfig {
		loaded.DropProjectConfig()
	} else if _, gerr := l2.applyTrustGate(loaded); gerr != nil {
		loaded.DropProjectConfig()
	}
	var profileCtx config.Context
	if ctxCfg, ok := loaded.Contexts[profileName]; ok {
		profileCtx = ctxCfg
	} else if loaded.DefaultContext != "" {
		if ctxCfg, ok := loaded.Contexts[loaded.DefaultContext]; ok {
			profileCtx = ctxCfg
		}
	}
	return ProfileStoreForHarness(loaded, l.configDir(), profileName, profileCtx, sourceHarness, projectRoot, homeDir, sourceArgs, envLookup)
}

func (l *Launcher) resolveDefaultHarnessSwitch(cwd string) string {
	cfg, err := config.Load(l.configDir(), cwd)
	if err != nil {
		return config.HarnessSwitchTransfer
	}
	l2 := *l
	l2.Interactive = false
	l2.promptProjectTrust = false
	l2.Prompter = nil
	if l2.IgnoreProjectConfig {
		cfg.DropProjectConfig()
	} else if _, gerr := l2.applyTrustGate(cfg); gerr != nil {
		cfg.DropProjectConfig()
	}
	var projPrefs *config.Preferences
	if cfg.ProjectOverride != nil {
		projPrefs = cfg.ProjectOverride.Preferences
	}
	prefs := config.ResolvePreferences(cfg.Preferences, projPrefs)
	return cmp.Or(prefs.HarnessSwitch, config.HarnessSwitchTransfer)
}
