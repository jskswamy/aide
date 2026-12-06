package provision

import (
	"fmt"
	"os"
	"path/filepath"
	"time"

	"filippo.io/age/plugin"
	"github.com/jskswamy/aide/internal/config"
	"github.com/jskswamy/aide/internal/secrets"
)

// ReadInstalled queries the provisioner for installed hooks, plugins,
// marketplaces, and MCP servers for pCtx. When strict is true, any driver
// query error is returned immediately; when strict is false, best-effort
// partial results are returned.
func ReadInstalled(prov Provisioner, pCtx Context, desired Desired, managed ContextState, strict bool) (Installed, error) {
	installed := Installed{
		MCPServers:   map[string]MCPServer{},
		Marketplaces: map[string]Marketplace{},
	}
	if hi, ok := prov.(HookInstaller); ok {
		hooks, err := hi.ReadHooks(pCtx)
		if err != nil {
			if strict {
				return installed, fmt.Errorf("listing installed hooks: %w", err)
			}
		} else {
			installed.Hooks = hooks
		}
	}
	if prov.SupportsPlugins() {
		got, err := prov.InstalledPlugins(pCtx)
		if err != nil {
			if strict {
				return installed, fmt.Errorf("listing installed plugins: %w", err)
			}
		} else {
			installed.Plugins = InstalledPluginKeys(got, desired.Plugins, managed.Plugins)
		}
		mks, err := prov.InstalledMarketplaces(pCtx)
		if err != nil {
			if strict {
				return installed, fmt.Errorf("listing installed marketplaces: %w", err)
			}
		} else {
			for _, m := range mks {
				installed.Marketplaces[m.Key] = m
			}
		}
	}
	if prov.SupportsMCP() {
		names := MCPQueryNames(desired.MCPServers, managed.MCPServers)
		got, err := ReadInstalledMCP(prov, pCtx, names)
		if err != nil {
			if strict {
				return installed, err
			}
		} else {
			installed.MCPServers = got
		}
	}
	return installed, nil
}

// ResolveMCPSecretsForSync resolves {{ .secrets.X }} placeholders in desired's
// MCP server env maps using a fail-fast non-TTY ClientUI. Interactive callers
// should call ResolveMCPSecretsForSyncWithUI instead.
func ResolveMCPSecretsForSync(
	configPath, projectRoot, contextName string,
	ctxCfg config.Context,
	desired *Desired,
	installed Installed,
	cs ContextState,
	force bool,
) error {
	return ResolveMCPSecretsForSyncWithUI(
		configPath,
		projectRoot,
		contextName,
		ctxCfg,
		desired,
		installed,
		cs,
		force,
		secrets.NonTTYClientUI(),
	)
}

// ResolveMCPSecretsForSyncWithUI resolves {{ .secrets.X }} placeholders in
// desired's MCP server env maps, skipping SOPS decryption when force is false
// and configPath + ctxCfg.Secret hashes match cs and installed values satisfy
// templates, and routing any hardware-key decryption prompts through ui.
func ResolveMCPSecretsForSyncWithUI(
	configPath, projectRoot, contextName string,
	ctxCfg config.Context,
	desired *Desired,
	installed Installed,
	cs ContextState,
	force bool,
	ui *plugin.ClientUI,
) error {
	if !force {
		cHash, err := ConfigHash(configPath)
		if err != nil {
			return err
		}
		sHash, err := ContextSecretsHash(ctxCfg)
		if err != nil {
			return err
		}
		if ConfigUnchanged(cHash, cs.ConfigHash) && sHash == cs.SecretsHash &&
			MCPTemplatesSatisfiedByInstalled(desired, installed) {
			SubstituteFromInstalled(desired, installed)
			return nil
		}
	}

	var td *config.TemplateData
	if ctxCfg.Secret != "" {
		secretsPath := config.ResolveSecretPath(ctxCfg.Secret)
		secretsMap, err := secrets.LoadSecretsMapWithUI(secretsPath, ui)
		if err != nil {
			if contextName != "" {
				return fmt.Errorf("resolving secrets for context %q: %w", contextName, err)
			}
			return err
		}
		td = &config.TemplateData{
			Secrets:     secretsMap,
			ProjectRoot: projectRoot,
		}
	}
	return ResolveSecretsInMCPEnv(desired, td)
}

// ComputeSyncPlan computes the reconciliation plan between desired and
// installed, resetting managed MCP server trust when the agent config dir changed.
func ComputeSyncPlan(pCtx Context, agentDir string, desired Desired, installed Installed, managed ContextState) Plan {
	planState := managed
	if managed.AgentDir != agentDir {
		planState.MCPServers = nil
	}
	return ComputePlan(pCtx, desired, installed, planState)
}

// UpdateStateAfterSync updates and persists st to statePath after a successful
// sync (or no-op sync), recording ConfigHash, SecretsHash, Hooks, Plugins
// (including @version), MCPServers, Marketplaces, SyncedAt, and AgentDir.
func UpdateStateAfterSync(
	statePath, configPath, contextName, agentDir string,
	ctxCfg config.Context,
	st *ManagedState,
	desired Desired,
	plan Plan,
) error {
	hash, err := ConfigHash(configPath)
	if err != nil {
		return err
	}
	secretsHash, err := ContextSecretsHash(ctxCfg)
	if err != nil {
		return err
	}
	if st == nil {
		st = &ManagedState{Version: StateVersion, Contexts: map[string]*ContextState{}}
	}
	if st.Contexts == nil {
		st.Contexts = map[string]*ContextState{}
	}
	cs := st.Contexts[contextName]
	if cs == nil {
		cs = &ContextState{}
		st.Contexts[contextName] = cs
	}
	if cs.Plugins == nil {
		cs.Plugins = map[string]ManagedItem{}
	}
	if cs.MCPServers == nil {
		cs.MCPServers = map[string]ManagedItem{}
	}
	if cs.Marketplaces == nil {
		cs.Marketplaces = map[string]ManagedItem{}
	}
	for _, op := range plan.Ops {
		if op.OpKind == OpUninstall {
			switch op.Kind {
			case KindPlugin:
				delete(cs.Plugins, op.Name)
			case KindMCP:
				delete(cs.MCPServers, op.Name)
			case KindMarketplace:
				delete(cs.Marketplaces, op.Name)
			case KindHook:
			}
		}
	}
	now := time.Now().UTC()
	for k, p := range desired.Plugins {
		mi := cs.Plugins[k]
		if mi.InstalledAt.IsZero() {
			mi.InstalledAt = now
		}
		mi.Version = PluginVersionFromName(p.Name)
		if p.Direct {
			mi.Source = p.Name
		}
		cs.Plugins[k] = mi
	}
	for k := range desired.MCPServers {
		mi := cs.MCPServers[k]
		if mi.InstalledAt.IsZero() {
			mi.InstalledAt = now
		}
		cs.MCPServers[k] = mi
	}
	for k, m := range desired.Marketplaces {
		mi := cs.Marketplaces[k]
		if mi.InstalledAt.IsZero() {
			mi.InstalledAt = now
		}
		mi.Source = m.Source
		cs.Marketplaces[k] = mi
	}
	cs.Hooks = nil
	for _, h := range desired.Hooks {
		cs.Hooks = append(cs.Hooks, ManagedHook{
			Event:   h.Event,
			Matcher: h.Matcher,
			Command: h.Command,
		})
	}
	cs.ConfigHash = hash
	cs.SecretsHash = secretsHash
	cs.SyncedAt = now
	cs.AgentDir = agentDir
	if err := os.MkdirAll(filepath.Dir(statePath), 0o750); err != nil {
		return err
	}
	return SaveState(statePath, st)
}

// PluginVersionFromName extracts the @version suffix from a plugin reference.
func PluginVersionFromName(name string) string {
	for i := len(name) - 1; i >= 0; i-- {
		if name[i] == '@' {
			return name[i+1:]
		}
	}
	return ""
}
