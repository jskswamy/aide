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
	"github.com/jskswamy/aide/internal/sessionhost"
)

type prepareGenerationOpts struct {
	HandoffPath   string
	SourceHarness string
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
) sessionhost.PrepareSwitchFunc {
	secretArgs := slices.Clone(ephemeralSecretArgs)
	var mu sync.Mutex
	var lastPriorBlock string

	return func(ctx context.Context, req sessionhost.SwitchRequest) (*sessionhost.GenerationSpec, string, error) {
		if ctx != nil && ctx.Err() != nil {
			return nil, "", ctx.Err()
		}

		// Always unlink prior handoff-*.md files on every harness switch.
		_ = handoff.CleanDir(rtDirPath)

		mode := ""
		if req.ChangeSet != nil {
			mode = req.ChangeSet.TransferMode
		}
		if mode == "" {
			mode = l.resolveDefaultHarnessSwitch(cwd)
		}
		if mode == config.HarnessSwitchFresh {
			mu.Lock()
			lastPriorBlock = ""
			mu.Unlock()
			return nil, "", nil
		}

		var srcHarness string
		var srcEnv map[string]string
		var srcArgs []string
		var prevSecrets []string
		if req.PrevSpec != nil {
			srcHarness = req.PrevSpec.State.Harness
			srcEnv = envSliceToMap(req.PrevSpec.Env)
			srcArgs = req.PrevSpec.Args
			prevSecrets = req.PrevSpec.SecretValues
		}
		var dstHarness string
		var nextSecrets []string
		var nextRuntimeDenied bool
		if req.NextSpec != nil {
			dstHarness = req.NextSpec.State.Harness
			nextSecrets = req.NextSpec.SecretValues
			nextRuntimeDenied = req.NextSpec.RuntimeDirDenied
		}

		mu.Lock()
		prior := lastPriorBlock
		mu.Unlock()

		res, err := handoff.Build(ctx, handoff.Request{
			SourceHarness:   srcHarness,
			TargetHarness:   dstHarness,
			SourceSessionID: req.SourceSessionID,
			RuntimeDir:      rtDirPath,
			ProjectRoot:     projectRoot,
			SourceEnv:       srcEnv,
			SourceArgs:      srcArgs,
			PrevStarted:     req.PrevStarted,
			VTFallback:      req.VTFallback,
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
			mu.Lock()
			lastPriorBlock = res.PriorBlock
			mu.Unlock()
			notice := fmt.Sprintf("aide: conversation handoff written to %s", res.HandoffFile)
			return nil, notice, nil
		}

		rebuilt, rerr := l.prepareGenerationWithOpts(
			cwd, homeDir, projectRoot, rtDirPath, sbDirPath,
			cleanEnv, origProfile, origAgentOverride, origHarness,
			keptCLIArgs, secretArgs, req.Candidate, req.ChangeSet,
			prepareGenerationOpts{
				HandoffPath:   res.HandoffFile,
				SourceHarness: srcHarness,
			},
		)
		if rerr != nil {
			_ = os.Remove(res.HandoffFile)
			return nil, "", rerr
		}

		mu.Lock()
		if req.NextSpec.HarnessDesc.HandoffPassive {
			lastPriorBlock = res.PriorBlock
		} else {
			lastPriorBlock = ""
		}
		mu.Unlock()

		var notice string
		if req.NextSpec.HarnessDesc.HandoffPassive {
			notice = fmt.Sprintf("aide: transferred conversation to %s (attached silently)", dstHarness)
		} else {
			notice = fmt.Sprintf("aide: transferred conversation to %s (handoff prompt ready)", dstHarness)
		}
		return rebuilt, notice, nil
	}
}

func (l *Launcher) resolveDefaultHarnessSwitch(cwd string) string {
	cfg, err := config.Load(l.configDir(), cwd)
	if err != nil {
		return config.HarnessSwitchTransfer
	}
	var projPrefs *config.Preferences
	if cfg.ProjectOverride != nil {
		projPrefs = cfg.ProjectOverride.Preferences
	}
	prefs := config.ResolvePreferences(cfg.Preferences, projPrefs)
	return cmp.Or(prefs.HarnessSwitch, config.HarnessSwitchTransfer)
}
