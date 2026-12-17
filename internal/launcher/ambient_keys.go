package launcher

import (
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/jskswamy/aide/internal/config"
	aidectx "github.com/jskswamy/aide/internal/context"
	"github.com/jskswamy/aide/internal/envscrub"
)

// detectAmbientProviderKeys inspects environ for non-empty provider secret
// variables that are not already configured in ctx.Env, permitted by
// capabilities, or covered by ctx.Credentials / ctx.Gateways. When
// requireHarnessMatch is true, built-in provider credentials that do not
// target activeHarness by default are skipped.
func detectAmbientProviderKeys(
	environ []string,
	ctx config.Context,
	permitted []string,
	activeHarness string,
	requireHarnessMatch bool,
) []string {
	excluded := make(map[string]bool)
	for k := range ctx.Env {
		excluded[k] = true
	}
	for _, p := range permitted {
		excluded[p] = true
	}
	for name, b := range ctx.Credentials {
		for _, e := range b.EnvNames(name) {
			excluded[e] = true
		}
	}
	for name, gw := range ctx.Gateways {
		excluded[gw.EnvVarName()] = true
		if p, ok := gw.ResolvedPreset(); ok {
			for _, v := range p.ShellVars {
				excluded[v] = true
			}
		}
		for _, h := range gw.EffectiveHarnesses() {
			excluded[gw.TokenEnv(name, h)] = true
		}
	}

	var keys []string
	for _, entry := range environ {
		k, v, ok := strings.Cut(entry, "=")
		if !ok || v == "" {
			continue
		}
		if !envscrub.IsProviderSecretName(k) || isExcludedAmbientKey(k, excluded) {
			continue
		}
		if requireHarnessMatch && activeHarness != "" && !ambientKeyMatchesHarness(k, activeHarness) {
			continue
		}
		keys = append(keys, k)
	}
	slices.Sort(keys)
	return slices.Compact(keys)
}

func ambientKeyMatchesHarness(envKey, activeHarness string) bool {
	bindingName := config.LegacyBindingName(envKey)
	if config.IsBuiltinCredential(bindingName) {
		return (config.CredentialBinding{}).DefaultAllowsHarness(bindingName, activeHarness)
	}
	hasPreset := false
	for _, p := range config.AllGatewayPresets() {
		if slices.Contains(p.ShellVars, envKey) {
			hasPreset = true
			if slices.Contains(p.Harnesses, activeHarness) {
				return true
			}
		}
	}
	return !hasPreset
}

func isExcludedAmbientKey(k string, excluded map[string]bool) bool {
	return excluded[k]
}

func loadStoreFromWith(secretsDir string, load StoreLoader) StoreLoader {
	return func(path string) (map[string]string, error) {
		target := config.ResolveSecretPath(path)
		if secretsDir != "" {
			base := filepath.Base(path)
			if !strings.HasSuffix(base, ".enc.yaml") {
				base += ".enc.yaml"
			}
			candidate := filepath.Join(secretsDir, base)
			if _, err := os.Stat(candidate); err == nil {
				target = candidate
			}
		}
		if loadSecretStore != nil {
			return loadSecretStore(target)
		}
		return load(target)
	}
}

// noteAmbientProviderKeys tells the user about ambient provider API keys
// the launch scrubs from the environment when the profile has no active
// credential binding, and how to configure a gateway instead. It never asks.
func (l *Launcher) noteAmbientProviderKeys(cfg *config.Config, rc *aidectx.ResolvedContext, permitted []string) {
	keys := detectAmbientProviderKeys(os.Environ(), rc.Context, permitted, cfg.HarnessOf(rc.Context.Agent), true)
	if len(keys) == 0 {
		return
	}
	fmt.Fprintf(l.stderr(), "aide: note: scrubbed ambient %s from the environment (%s has no credential binding); "+
		"configure a gateway with aide gateway add <name> --url ... or pass --gateway none to silence\n",
		strings.Join(keys, ", "), profileLabel(cfg, rc.Name))
}
