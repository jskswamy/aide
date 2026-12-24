package launcher

import (
	"bytes"
	"cmp"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"time"

	"github.com/jskswamy/aide/internal/agentquery"
	"github.com/jskswamy/aide/internal/config"
	"github.com/jskswamy/aide/internal/envscrub"
	"github.com/jskswamy/aide/internal/fsutil"
	"github.com/jskswamy/aide/internal/gateway"
	"github.com/jskswamy/aide/internal/harness"
	"github.com/jskswamy/aide/internal/sandbox"
	"github.com/jskswamy/aide/internal/secrets"
	"github.com/jskswamy/aide/internal/session"
	"github.com/jskswamy/aide/pkg/seatbelt/guards"
	"github.com/jskswamy/aide/pkg/seatbelt/modules"
)

// ReadOnlySpawnerOptions configures NewReadOnlySpawner for headless Ask() queries.
type ReadOnlySpawnerOptions struct {
	Config             *config.Config
	ConfigDir          string
	ProfileName        string
	Context            config.Context
	HomeDir            string
	ProjectRoot        string
	SandboxConfig      *config.SandboxPolicy
	NoSandbox          bool
	Sandbox            sandbox.Sandbox
	LookPath           func(string) (string, error)
	GatewayHost        string
	GatewayPort        int
	ResolvedProfileEnv map[string]string
	ExactSecrets       []string
	BaseEnv            []string
	// SecretCache is an optional profile-scoped cache reused by Prepare for
	// gateway and Context.Secret resolution.
	SecretCache *SecretCache
	// OnExactSecrets, when set, receives decrypted secret values resolved
	// during Prepare so callers (such as RankerPool) can redact output.
	OnExactSecrets func([]string)
}

// StoreLockedError reports that decrypting a secret store requires interactive
// hardware-key unlock (PIN/touch) or retrying after a recoverable PC/SC or
// unplugged-token error. Permanent errors (corrupt file, wrong recipient,
// missing file, symlink rejection, missing key) are returned directly instead.
type StoreLockedError struct {
	ProfileName string
	StoreName   string
	StorePath   string
	Unplugged   bool
	Err         error
}

// Error implements error with actionable guidance.
func (e *StoreLockedError) Error() string {
	if e == nil {
		return ""
	}
	store := cmp.Or(strings.TrimSpace(e.StoreName), filepath.Base(e.StorePath))
	if e.Unplugged {
		return fmt.Sprintf("secret store %q requires a hardware key (insert key and retry): %v", store, e.Err)
	}
	return fmt.Sprintf("secret store %q is locked (hardware key touch/PIN required): %v", store, e.Err)
}

// Unwrap returns the underlying decryption error.
func (e *StoreLockedError) Unwrap() error {
	if e == nil {
		return nil
	}
	return e.Err
}

type readOnlySpawner struct {
	opts ReadOnlySpawnerOptions
}

// NewReadOnlySpawner returns an agentquery.ReadOnlySpawner that materializes
// isolated per-Ask() <scratch> configs and applies a clean ReadOnlyQuery OS
// sandbox policy.
func NewReadOnlySpawner(opts ReadOnlySpawnerOptions) agentquery.ReadOnlySpawner {
	return &readOnlySpawner{opts: opts}
}

func (s *readOnlySpawner) Prepare(ctx context.Context, req agentquery.SpawnRequest) (*agentquery.SpawnSpec, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	opts := s.opts
	profileName := cmp.Or(req.ProfileName, opts.ProfileName)
	d, ok := harness.Lookup(req.Harness)
	if !ok || !d.EligibleForProfile(profileName) {
		return nil, fmt.Errorf("readonly spawner: harness %q is not eligible for profile %q", req.Harness, profileName)
	}

	lookPath := opts.LookPath
	if lookPath == nil {
		lookPath = exec.LookPath
	}
	agentBin, err := lookPath(cmp.Or(d.Binary, d.Name))
	if err != nil {
		return nil, fmt.Errorf("readonly spawner: locate %s: %w", d.Name, err)
	}
	aideBin := req.AideBinary
	if aideBin == "" {
		aideBin, _ = os.Executable()
	}
	if aideBin == "" {
		aideBin = "aide"
	}

	effectiveNet := effectiveSandboxNetwork(opts.SandboxConfig)
	gwPort := opts.GatewayPort
	if gwPort <= 0 {
		gwPort = 443
	}
	gwHost := cmp.Or(strings.TrimSpace(opts.GatewayHost), "upstream-api")
	loopbackDarwin := runtime.GOOS == "darwin" && isLoopbackHost(opts.GatewayHost) && opts.GatewayPort > 0

	if effectiveNet == "none" && !loopbackDarwin && !req.AirGapConsented {
		return &agentquery.SpawnSpec{
			Harness:            d.Name,
			BinaryPath:         agentBin,
			NeedsAirGapConsent: true,
			AirGapTarget:       fmt.Sprintf("%s:%d", gwHost, gwPort),
		}, nil
	}

	tmpDir := filepath.Join(req.ScratchDir, "tmp")
	if err := os.MkdirAll(tmpDir, 0o700); err != nil {
		return nil, err
	}

	// Build base environment: scrub ambient credentials, never_allow_env, and
	// session/multiplexer tokens before injecting headless scratch redirects.
	baseEnv := opts.BaseEnv
	if len(baseEnv) == 0 {
		baseEnv = os.Environ()
	}
	scrubReg := envscrub.Credentials().Pin(envscrub.ConfigDirRedirects()...).With(envscrub.MultiplexerNames()...)
	scrubbedBase := envscrub.ScrubCredentials(baseEnv, scrubReg, nil)
	if opts.Config != nil && len(opts.Config.NeverAllowEnv) > 0 {
		var kept []string
		for _, kv := range scrubbedBase {
			if k, _, ok := strings.Cut(kv, "="); ok && !envscrub.MatchAnyEnvPattern(opts.Config.NeverAllowEnv, k) {
				kept = append(kept, kv)
			}
		}
		scrubbedBase = kept
	}
	envMap := map[string]string{}
	for _, kv := range scrubbedBase {
		if k, v, ok := strings.Cut(kv, "="); ok && k != "" {
			switch k {
			case "AIDE_RUNTIME_DIR", "AIDE_SESSION_ID", "OSC7577_TOKEN", "OPENCODE_DB":
				continue
			}
			envMap[k] = v
		}
	}
	envMap["TMPDIR"] = tmpDir
	envMap["AIDE_HEADLESS_QUERY"] = "1"
	if opts.HomeDir != "" {
		envMap["HOME"] = opts.HomeDir
	}

	explicitEnv := []string{"TMPDIR", "AIDE_HEADLESS_QUERY", "HOME"}
	var extraReadable []string
	var extraDenied []string
	var cleanupPaths []string

	// Inject active-profile Context.Env and resolved gateway/provider env AFTER
	// envscrub and BEFORE per-harness <scratch> redirects so <scratch> isolation
	// always wins and CleanEnv: true retains injected profile keys via ExplicitEnv.
	injectProfileEnv := func(k, v string) {
		k = strings.TrimSpace(k)
		if k == "" || envscrub.IsProtocolSecretName(k) || envscrub.IsSecretMaterialName(k) ||
			k == "HOME" || k == "TMPDIR" ||
			(strings.HasPrefix(k, "AIDE_") && !strings.HasPrefix(k, "AIDE_GW_")) ||
			isDangerousLoaderEnv(k) {
			return
		}
		if opts.Config != nil && len(opts.Config.NeverAllowEnv) > 0 && envscrub.MatchAnyEnvPattern(opts.Config.NeverAllowEnv, k) {
			return
		}
		if config.IsTemplate(v) {
			return
		}
		envMap[k] = fsutil.ExpandHome(v, opts.HomeDir)
		explicitEnv = append(explicitEnv, k)
	}
	for k, v := range opts.Context.Env {
		injectProfileEnv(k, v)
	}
	secretsDir := ""
	if opts.ConfigDir != "" {
		secretsDir = filepath.Join(opts.ConfigDir, "secrets")
	}
	var baseLoader StoreLoader
	if opts.SecretCache != nil {
		baseLoader = opts.SecretCache.Loader(ctx, false, nil, nil)
	} else {
		baseLoader = func(path string) (map[string]string, error) {
			if ui, ok := secrets.ClientUIFromContext(ctx); ok {
				return secrets.LoadSecretsMapWithUI(path, ui)
			}
			return secrets.LoadSecretsMapWithUI(path, secrets.NonTTYClientUI())
		}
	}
	loadStore := CachingStoreLoader(loadStoreFromWith(secretsDir, baseLoader))
	preResolved := scopedPreResolvedEnv(profileName, opts.ResolvedProfileEnv)
	gwEnv, gwSecrets, gwErr := resolveHelperGatewayEnv(profileName, opts.Context, d.Name, preResolved, secretsDir, loadStore)
	if gwErr != nil {
		return nil, gwErr
	}
	if opts.Config != nil && len(opts.Config.NeverAllowEnv) > 0 {
		for k := range gwEnv {
			if envscrub.MatchAnyEnvPattern(opts.Config.NeverAllowEnv, k) {
				return nil, fmt.Errorf("readonly spawner: never_allow_env blocks gateway variable %s required for %s", k, d.Name)
			}
		}
	}
	exactSecrets := slices.Clone(opts.ExactSecrets)
	for _, s := range gwSecrets {
		exactSecrets = appendUniquePath(exactSecrets, s)
	}
	var pendingSecretTpls map[string]string
	for k, rawV := range opts.Context.Env {
		if !isSecretTemplate(rawV) {
			continue
		}
		if resolvedV, ok := preResolved[k]; ok && strings.TrimSpace(resolvedV) != "" {
			injectProfileEnv(k, resolvedV)
			exactSecrets = appendUniquePath(exactSecrets, resolvedV)
			continue
		}
		if opts.Context.Secret != "" {
			if pendingSecretTpls == nil {
				pendingSecretTpls = make(map[string]string)
			}
			pendingSecretTpls[k] = rawV
		}
	}
	if len(pendingSecretTpls) > 0 && opts.Context.Secret != "" {
		storePath := resolveStoreAbsPath(secretsDir, opts.Context.Secret)
		secretsMap, serr := loadStore(config.ResolveSecretPath(opts.Context.Secret))
		if serr != nil {
			if locked := classifyStoreLockedError(profileName, opts.Context.Secret, storePath, serr); locked != nil {
				return nil, fmt.Errorf("profile %q requires secret store %q (hardware key touch/PIN cannot prompt while TUI is active): %w", profileName, opts.Context.Secret, locked)
			}
			return nil, fmt.Errorf("profile %q secret store %q: %w", profileName, opts.Context.Secret, serr)
		}
		for _, sv := range secretsMap {
			if strings.TrimSpace(sv) != "" {
				exactSecrets = appendUniquePath(exactSecrets, sv)
			}
		}
		tplResolved, terr := config.ResolveTemplates(pendingSecretTpls, &config.TemplateData{
			Secrets:     secretsMap,
			ProjectRoot: cmp.Or(req.ProjectRoot, opts.ProjectRoot),
		})
		if terr != nil {
			return nil, fmt.Errorf("profile %q resolving secret templates: %w", profileName, terr)
		}
		for k, v := range tplResolved {
			injectProfileEnv(k, v)
			if strings.TrimSpace(v) != "" {
				exactSecrets = appendUniquePath(exactSecrets, v)
			}
		}
	}
	if opts.OnExactSecrets != nil && len(exactSecrets) > 0 {
		opts.OnExactSecrets(slices.Clone(exactSecrets))
	}
	for k, v := range gwEnv {
		injectProfileEnv(k, v)
	}

	// Add file-only binary paths (never broad parent dirs).
	for _, bin := range []string{agentBin, aideBin} {
		if filepath.IsAbs(bin) {
			extraReadable = appendUniquePath(extraReadable, bin)
			if resolved, rerr := filepath.EvalSymlinks(bin); rerr == nil && resolved != "" {
				extraReadable = appendUniquePath(extraReadable, resolved)
			}
		}
	}

	launchCfgDir := opts.Context.LaunchConfigDir(d.Name, opts.HomeDir, nil)
	args := agentquery.BuildCLIArgs(req.Role, d.Name, req.ScratchDir, req.Prompt, opts.NoSandbox)
	actualProjectRoot := ""
	if pr := cmp.Or(req.ProjectRoot, opts.ProjectRoot); pr != "" {
		actualProjectRoot = filepath.Clean(pr)
		if IsNeutralDir(actualProjectRoot, opts.HomeDir) {
			actualProjectRoot = ""
		}
	}
	cmdDir := req.ScratchDir
	if req.Role == agentquery.RolePermissionAdvisor && actualProjectRoot != "" {
		cmdDir = actualProjectRoot
	}
	useACP := false

	polGuards := guards.DefaultGuardNames()
	polCustomGuards := guards.CustomGuardConfigs()
	if opts.Config != nil {
		customDefs, cgErr := config.CustomGuardDefs(opts.Config)
		if cgErr != nil {
			return nil, fmt.Errorf("readonly spawner: custom guards: %w", cgErr)
		}
		polGuards = sandbox.DefaultGuardsWithCustom(customDefs)
		polCustomGuards = customDefs
	}

	pol := sandbox.Policy{
		Guards:            polGuards,
		CustomGuards:      polCustomGuards,
		HomeDir:           opts.HomeDir,
		ProjectRoot:       actualProjectRoot,
		TempDir:           tmpDir,
		ScratchDir:        req.ScratchDir,
		ExtraWritable:     []string{req.ScratchDir},
		AllowUnixSockets:  []string{req.SocketPath},
		ReadOnlyWorkspace: true,
		AllowSubprocess:   true,
	}

	// Precompute resolved sandbox denies, never_allow, and aide-control checks so
	// unsandboxed host-side scratch auth seeding never follows symlinks or copies
	// policy-denied / control-plane files.
	templateVars := sandbox.PathTemplateVars(opts.HomeDir, pol.ProjectRoot, "")
	if opts.ConfigDir != "" {
		templateVars["config_dir"] = opts.ConfigDir
	}
	var resolvedConfigDenied []string
	if opts.SandboxConfig != nil {
		rawDenied := append(slices.Clone(opts.SandboxConfig.Denied), opts.SandboxConfig.DeniedExtra...)
		for _, entry := range rawDenied {
			if r, rerr := sandbox.ResolvePaths([]string{entry}, templateVars); rerr == nil {
				resolvedConfigDenied = append(resolvedConfigDenied, r...)
			}
		}
	}
	pathVars := session.PathVars{
		Home:        opts.HomeDir,
		ConfigDir:   cmp.Or(opts.ConfigDir, xdgConfigDir(opts.HomeDir)),
		ProjectRoot: pol.ProjectRoot,
	}
	cpChecker := session.NewControlPlaneChecker(pathVars)
	canReadHostAuth := func(src string) bool {
		lfi, lerr := os.Lstat(src)
		if lerr != nil || !lfi.Mode().IsRegular() {
			return false
		}
		if cpChecker.Check(src, false) != nil {
			return false
		}
		if opts.Config != nil && len(opts.Config.NeverAllow) > 0 && session.MatchesNeverAllowWithVars(src, opts.Config.NeverAllow, pathVars) {
			return false
		}
		if isPathDenied(src, resolvedConfigDenied) {
			return false
		}
		return true
	}
	copyHostAuth0600 := func(src, dst string, maxBytes int64) (bool, error) {
		if !canReadHostAuth(src) {
			return false, nil
		}
		if err := copyFileBounded0600(src, dst, maxBytes); err != nil {
			return false, err
		}
		return true, nil
	}

	// Materialize per-harness <scratch> config, MCP registration, and read-only auth.
	switch d.Name {
	case "claude":
		if err := writeJSONFlatMCP(filepath.Join(req.ScratchDir, "mcp.json"), aideBin, req.SocketPath, req.BridgeToken, false); err != nil {
			return nil, err
		}
		credPath := filepath.Join(launchCfgDir, ".credentials.json")
		if canReadHostAuth(credPath) {
			scratchClaude := filepath.Join(req.ScratchDir, "claude")
			if err := os.MkdirAll(scratchClaude, 0o700); err != nil {
				return nil, err
			}
			if _, err := copyHostAuth0600(credPath, filepath.Join(scratchClaude, ".credentials.json"), maxScratchAuthFileBytes); err != nil {
				return nil, err
			}
			envMap["CLAUDE_CONFIG_DIR"] = scratchClaude
			explicitEnv = append(explicitEnv, "CLAUDE_CONFIG_DIR")
		} else {
			if opts.Context.SelectsConfigDir() && launchCfgDir != "" {
				envMap["CLAUDE_CONFIG_DIR"] = launchCfgDir
				explicitEnv = append(explicitEnv, "CLAUDE_CONFIG_DIR")
			} else {
				delete(envMap, "CLAUDE_CONFIG_DIR")
			}
			if launchCfgDir != "" {
				extraReadable = appendUniquePath(extraReadable, launchCfgDir)
				for _, sub := range []string{"projects", "skills", "plugins"} {
					extraDenied = append(extraDenied, filepath.Join(launchCfgDir, sub))
				}
			}
		}
		if opts.HomeDir != "" {
			extraReadable = appendUniquePath(extraReadable, filepath.Join(opts.HomeDir, ".local", "share", "claude"))
			defaultClaudeDir := d.DefaultDir(opts.HomeDir)
			isolatedClaude := launchCfgDir != "" && defaultClaudeDir != "" && filepath.Clean(launchCfgDir) != filepath.Clean(defaultClaudeDir)
			if isolatedClaude {
				profClaudeJSON := filepath.Join(launchCfgDir, ".claude.json")
				if canReadHostAuth(profClaudeJSON) {
					extraReadable = appendUniquePath(extraReadable, profClaudeJSON)
				}
			} else {
				claudeJSON := filepath.Join(opts.HomeDir, ".claude.json")
				if canReadHostAuth(claudeJSON) {
					extraReadable = appendUniquePath(extraReadable, claudeJSON)
				}
			}
		}

	case "codex":
		sqliteDir := filepath.Join(req.ScratchDir, "codex-sqlite")
		if err := os.MkdirAll(sqliteDir, 0o700); err != nil {
			return nil, err
		}
		envMap["CODEX_SQLITE_HOME"] = sqliteDir
		explicitEnv = append(explicitEnv, "CODEX_SQLITE_HOME")

		authPath := filepath.Join(launchCfgDir, "auth.json")
		if canReadHostAuth(authPath) {
			scratchCodex := filepath.Join(req.ScratchDir, "codex")
			if err := os.MkdirAll(scratchCodex, 0o700); err != nil {
				return nil, err
			}
			if _, err := copyHostAuth0600(authPath, filepath.Join(scratchCodex, "auth.json"), maxScratchAuthFileBytes); err != nil {
				return nil, err
			}
			if err := writeCodexMCPConfig(filepath.Join(scratchCodex, "config.toml"), aideBin, req.SocketPath, req.BridgeToken); err != nil {
				return nil, err
			}
			envMap["CODEX_HOME"] = scratchCodex
			explicitEnv = append(explicitEnv, "CODEX_HOME")
		} else {
			if launchCfgDir != "" {
				envMap["CODEX_HOME"] = launchCfgDir
				explicitEnv = append(explicitEnv, "CODEX_HOME")
				extraReadable = appendUniquePath(extraReadable, launchCfgDir)
				extraDenied = append(extraDenied,
					filepath.Join(launchCfgDir, "sessions"),
					filepath.Join(launchCfgDir, "archived_sessions"),
				)
			}
			// Pass AIDE_MCP_BRIDGE_TOKEN via env_vars (never in argv/ps).
			envMap[agentquery.BridgeTokenEnvKey] = req.BridgeToken
			explicitEnv = append(explicitEnv, agentquery.BridgeTokenEnvKey)
			inlineMCP := fmt.Sprintf(`mcp_servers={aide={command=%q,args=["__mcp-bridge","--socket",%q],env_vars=[%q]}}`,
				aideBin, req.SocketPath, agentquery.BridgeTokenEnvKey)
			// Insert inline -c flags before the trailing prompt argument.
			promptArg := args[len(args)-1]
			args = append(args[:len(args)-1], "-c", inlineMCP, "-c", `cli_auth_credentials_store="auto"`, promptArg)
		}

	case "omp":
		ompRoot := filepath.Join(req.ScratchDir, "omp")
		ompAgent := filepath.Join(ompRoot, "agent")
		if err := os.MkdirAll(ompAgent, 0o700); err != nil {
			return nil, err
		}
		if err := writeJSONFlatMCP(filepath.Join(ompAgent, "mcp.json"), aideBin, req.SocketPath, req.BridgeToken, false); err != nil {
			return nil, err
		}
		ompSrcDir := launchCfgDir
		if canReadHostAuth(filepath.Join(launchCfgDir, "agent", "agent.db")) || canReadHostAuth(filepath.Join(launchCfgDir, "agent", "config.yml")) {
			ompSrcDir = filepath.Join(launchCfgDir, "agent")
		}
		copySQLiteDBWithSidecars0600(filepath.Join(ompSrcDir, "agent.db"), filepath.Join(ompAgent, "agent.db"), copyHostAuth0600)
		for _, fname := range []string{"config.yml", "models.yml", ".env", "auth-broker.token"} {
			_, _ = copyHostAuth0600(filepath.Join(ompSrcDir, fname), filepath.Join(ompAgent, fname), maxScratchAuthFileBytes)
		}
		envMap["PI_CODING_AGENT_DIR"] = ompAgent
		explicitEnv = append(explicitEnv, "PI_CODING_AGENT_DIR")
		if rel, rerr := filepath.Rel(opts.HomeDir, ompRoot); rerr == nil && !strings.HasPrefix(rel, "..") {
			envMap["PI_CONFIG_DIR"] = rel
			explicitEnv = append(explicitEnv, "PI_CONFIG_DIR")
		}
		if opts.HomeDir != "" {
			extraReadable = appendUniquePath(extraReadable, filepath.Join(opts.HomeDir, ".omp", "natives"))
		}

	case "opencode":
		ocCfg := filepath.Join(req.ScratchDir, "opencode")
		xdgData := filepath.Join(req.ScratchDir, "xdg-data")
		xdgState := filepath.Join(req.ScratchDir, "xdg-state")
		xdgCache := filepath.Join(req.ScratchDir, "xdg-cache")
		for _, dir := range []string{ocCfg, filepath.Join(xdgData, "opencode"), xdgState, filepath.Join(xdgCache, "opencode")} {
			if err := os.MkdirAll(dir, 0o700); err != nil {
				return nil, err
			}
		}
		// Symlink read-only OpenCode cache entries so Bun skips cold npm installs.
		if opts.HomeDir != "" {
			hostCache := filepath.Join(opts.HomeDir, ".cache", "opencode")
			extraReadable = appendUniquePath(extraReadable, hostCache)
			for _, name := range []string{"node_modules", "package.json", "bun.lock", "bun.lockb"} {
				src := filepath.Join(hostCache, name)
				if _, serr := os.Lstat(src); serr == nil {
					_ = os.Symlink(src, filepath.Join(xdgCache, "opencode", name))
				}
			}
		}
		scratchOCDB := filepath.Join(req.ScratchDir, "opencode.db")
		if len(gwEnv) == 0 {
			seedOpenCodeScratchAuth(ctx, agentBin, opts, envMap, launchCfgDir, tmpDir, scratchOCDB, xdgData, xdgState, xdgCache, canReadHostAuth, copyHostAuth0600)
		}
		ocCfgPath := filepath.Join(ocCfg, "opencode.jsonc")
		if err := writeOpenCodeMCPConfig(ocCfgPath, req.Role, aideBin, req.SocketPath, req.BridgeToken); err != nil {
			return nil, err
		}
		if gwName, gw, hasGW := selectedHelperGateway(opts.Context, d.Name); hasGW && gw.SwitchSpec() == nil {
			srcOCPath := ""
			if launchCfgDir != "" {
				cand := filepath.Join(launchCfgDir, "opencode.jsonc")
				if canReadHostAuth(cand) {
					srcOCPath = cand
				}
			}
			if err := gateway.WriteOpenCodeGatewayConfig(ocCfgPath, srcOCPath, gwName, gw); err != nil {
				return nil, fmt.Errorf("readonly spawner: opencode gateway config: %w", err)
			}
		}
		envMap["OPENCODE_CONFIG_DIR"] = ocCfg
		envMap["OPENCODE_DB"] = scratchOCDB
		envMap["XDG_DATA_HOME"] = xdgData
		envMap["XDG_STATE_HOME"] = xdgState
		envMap["XDG_CACHE_HOME"] = xdgCache
		explicitEnv = append(explicitEnv, "OPENCODE_CONFIG_DIR", "OPENCODE_DB", "XDG_DATA_HOME", "XDG_STATE_HOME", "XDG_CACHE_HOME")
		cmdDir = req.ScratchDir
		pol.AgentModule = modules.OpenCodeProbedOnlyModule(req.ScratchDir)

	case "pi":
		piAgent := filepath.Join(req.ScratchDir, "pi-agent")
		if err := os.MkdirAll(piAgent, 0o700); err != nil {
			return nil, err
		}
		// Pi 1.10+ defaults MCP servers to codemode; exposure:"direct" exposes tools directly.
		if err := writeJSONFlatMCP(filepath.Join(piAgent, "mcp.json"), aideBin, req.SocketPath, req.BridgeToken, true); err != nil {
			return nil, err
		}
		piSettings := []byte("{}\n")
		if hostSettings := filepath.Join(launchCfgDir, "settings.json"); canReadHostAuth(hostSettings) {
			piSettings = buildMinimalPiSettings(hostSettings)
		}
		if err := os.WriteFile(filepath.Join(piAgent, "settings.json"), piSettings, 0o600); err != nil {
			return nil, err
		}
		for _, fname := range []string{"auth.json", "models.json"} {
			_, _ = copyHostAuth0600(filepath.Join(launchCfgDir, fname), filepath.Join(piAgent, fname), maxScratchAuthFileBytes)
		}
		envMap["PI_CODING_AGENT_DIR"] = piAgent
		explicitEnv = append(explicitEnv, "PI_CODING_AGENT_DIR")

	case "agy":
		useACP = true
		pol.AgentModule = modules.AntigravityACPReadOnlyModule()
		agyScratch := filepath.Join(req.ScratchDir, "gemini", "antigravity-cli")
		if err := os.MkdirAll(agyScratch, 0o700); err != nil {
			return nil, err
		}
		hostAgy := harness.AgyDataDir(opts.HomeDir)
		for _, fname := range []string{"settings.json", "jetski_state.pbtxt", "installation_id", "oauth_creds.json", "google_accounts.json"} {
			_, _ = copyHostAuth0600(filepath.Join(hostAgy, fname), filepath.Join(agyScratch, fname), maxScratchAuthFileBytes)
		}
		if hostAgy != "" {
			extraDenied = append(extraDenied,
				filepath.Join(hostAgy, "brain"),
				filepath.Join(hostAgy, "history.jsonl"),
			)
		}
	}

	// Network policy & air-gap / Landlock ABI port-filtering gating.
	if effectiveNet == "none" && loopbackDarwin {
		pol.Network = sandbox.NetworkNone
		pol.ExtraAllow = append(pol.ExtraAllow, fmt.Sprintf(`network-outbound (remote tcp "localhost:%d")`, opts.GatewayPort))
	} else {
		pol.Network = sandbox.NetworkOutbound
		probe := sandbox.Policy{Network: sandbox.NetworkOutbound, AllowPorts: []int{gwPort, 53}}
		if sandbox.PlatformIsolationTier(probe).PortFiltering == sandbox.PortFilteringStrict {
			pol.AllowPorts = []int{gwPort, 53}
		}
	}

	// Preserve effective Denied/DeniedExtra (resolved per-entry with PathTemplateVars)
	// and DD-30 never_allow against pol.ProjectRoot.
	extraDenied = append(extraDenied, resolvedConfigDenied...)
	if opts.SandboxConfig != nil {
		if opts.SandboxConfig.CleanEnv != nil {
			pol.CleanEnv = *opts.SandboxConfig.CleanEnv
		}
		pol.EnvDeny = slices.Clone(opts.SandboxConfig.EnvDeny)
	}
	if opts.Config != nil && len(opts.Config.NeverAllowEnv) > 0 {
		pol.EnvDeny = append(pol.EnvDeny, opts.Config.NeverAllowEnv...)
	}
	pol.ExtraReadable = extraReadable
	pol.ExtraDenied = extraDenied
	if opts.Config != nil && len(opts.Config.NeverAllow) > 0 {
		ApplyNeverAllowToPolicy(&pol, opts.Config.NeverAllow, opts.HomeDir, pol.ProjectRoot, "")
	}
	pol.ExplicitEnv = explicitEnv

	// Flatten envMap into sorted []string and apply FilterEnv so CleanEnv /
	// EnvDeny / never_allow_env are enforced even when NoSandbox is true.
	envSlice := make([]string, 0, len(envMap))
	for k, v := range envMap {
		envSlice = append(envSlice, k+"="+v)
	}
	slices.Sort(envSlice)
	if pol.CleanEnv || len(pol.EnvDeny) > 0 {
		envSlice = sandbox.FilterEnv(envSlice, pol)
	}
	pol.Env = envSlice

	// #nosec G204 -- agentBin is resolved from harness descriptor; args are fixed role flags.
	cmd := exec.Command(agentBin, args...)
	cmd.Dir = cmdDir
	cmd.Env = envSlice

	var applyRes sandbox.ApplyResult
	if !opts.NoSandbox {
		sb := opts.Sandbox
		if sb == nil {
			sb = sandbox.NewSandbox()
		}
		// Write macOS .sb profiles under SandboxProfileBaseDir(homeDir) outside <scratch>.
		sbDir, sbErr := createHeadlessSBDir(opts.HomeDir)
		if sbErr != nil {
			return nil, sbErr
		}
		cleanupPaths = append(cleanupPaths, sbDir)
		var aerr error
		applyRes, aerr = sb.Apply(cmd, pol, sbDir)
		if aerr != nil {
			_ = os.RemoveAll(sbDir)
			return nil, fmt.Errorf("readonly spawner: sandbox apply: %w", aerr)
		}
	}

	return &agentquery.SpawnSpec{
		Harness:      d.Name,
		BinaryPath:   agentBin,
		Cmd:          cmd,
		ApplyRes:     applyRes,
		CleanupPaths: cleanupPaths,
		UseACP:       useACP,
		ExactSecrets: exactSecrets,
	}, nil
}

func effectiveSandboxNetwork(sb *config.SandboxPolicy) string {
	if sb == nil || sb.Network == nil {
		return "outbound"
	}
	if sb.Network.Mode == "" {
		return "outbound"
	}
	return sb.Network.Mode
}

func isLoopbackHost(host string) bool {
	h := strings.ToLower(strings.TrimSpace(host))
	return h == "127.0.0.1" || h == "::1" || h == "localhost"
}

// IsNeutralDir reports whether dir resolves to a neutral directory that must
// never be granted as a read-only helper ProjectRoot. It delegates to
// fsutil.IsNeutralProjectDir.
func IsNeutralDir(dir, homeDir string) bool {
	return fsutil.IsNeutralProjectDir(dir, homeDir)
}

func createHeadlessSBDir(homeDir string) (string, error) {
	base := SandboxProfileBaseDir(homeDir)
	if err := os.MkdirAll(base, 0o700); err != nil {
		return "", err
	}
	var rnd [4]byte
	if _, err := rand.Read(rnd[:]); err != nil {
		return "", err
	}
	dir := filepath.Join(base, fmt.Sprintf("hq-sb-%d-%s", os.Getpid(), hex.EncodeToString(rnd[:])))
	if err := os.Mkdir(dir, 0o700); err != nil {
		return "", err
	}
	return dir, nil
}

func writeJSONFlatMCP(path, aideBin, sockPath, token string, directExposure bool) error {
	server := map[string]any{
		"command": aideBin,
		"args":    []string{"__mcp-bridge", "--socket", sockPath},
		"env":     map[string]string{agentquery.BridgeTokenEnvKey: token},
	}
	if directExposure {
		server["exposure"] = "direct"
	}
	doc := map[string]any{
		"mcpServers": map[string]any{"aide": server},
	}
	raw, err := json.MarshalIndent(doc, "", "  ")
	if err != nil {
		return err
	}
	return os.WriteFile(path, append(raw, '\n'), 0o600)
}

func writeCodexMCPConfig(path, aideBin, sockPath, token string) error {
	content := fmt.Sprintf("[mcp_servers.aide]\ncommand = %q\nargs = [\"__mcp-bridge\", \"--socket\", %q]\n\n[mcp_servers.aide.env]\n%s = %q\n",
		aideBin, sockPath, agentquery.BridgeTokenEnvKey, token)
	return os.WriteFile(path, []byte(content), 0o600)
}

func writeOpenCodeMCPConfig(path string, role agentquery.Role, aideBin, sockPath, token string) error {
	tools := map[string]bool{
		"bash":     false,
		"write":    false,
		"edit":     false,
		"patch":    false,
		"webfetch": false,
	}
	if role == agentquery.RoleConversationRanker {
		tools["read"] = false
		tools["glob"] = false
		tools["grep"] = false
		tools["list"] = false
	}
	doc := map[string]any{
		"mcp": map[string]any{
			"aide": map[string]any{
				"type":    "local",
				"command": []string{aideBin, "__mcp-bridge", "--socket", sockPath},
				"environment": map[string]string{
					agentquery.BridgeTokenEnvKey: token,
				},
			},
		},
		"tools": tools,
	}
	raw, err := json.MarshalIndent(doc, "", "  ")
	if err != nil {
		return err
	}
	return os.WriteFile(path, append(raw, '\n'), 0o600)
}

const (
	maxScratchAuthFileBytes = 4 << 20   // 4 MiB for auth/config JSON/YAML files
	maxScratchSQLiteBytes   = 256 << 20 // 256 MiB for SQLite DB + WAL sidecars
	opencodeAuthTimeout     = 3 * time.Second
)

func copySQLiteDBWithSidecars0600(srcDB, dstDB string, copyFn func(src, dst string, maxBytes int64) (bool, error)) {
	if copied, err := copyFn(srcDB, dstDB, maxScratchSQLiteBytes); err != nil || !copied {
		return
	}
	for _, suffix := range []string{"-wal", "-shm"} {
		_, _ = copyFn(srcDB+suffix, dstDB+suffix, maxScratchSQLiteBytes)
	}
}

func copyFileBounded0600(src, dst string, maxBytes int64) error {
	lfi, err := os.Lstat(src)
	if err != nil {
		return err
	}
	if !lfi.Mode().IsRegular() {
		return fmt.Errorf("refusing non-regular file %q", src)
	}
	in, err := os.Open(src) // #nosec G304 -- caller passes policy-validated profile auth/DB file
	if err != nil {
		return err
	}
	defer func() { _ = in.Close() }()
	fi, err := in.Stat()
	if err != nil {
		return err
	}
	if !fi.Mode().IsRegular() || !os.SameFile(lfi, fi) {
		return fmt.Errorf("refusing non-regular or replaced file %q", src)
	}
	if fi.Size() > maxBytes {
		return fmt.Errorf("file %q exceeds %d bytes", src, maxBytes)
	}
	out, err := os.OpenFile(dst, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o600) // #nosec G304 -- caller passes scratch dir file
	if err != nil {
		return err
	}
	if _, err := io.Copy(out, io.LimitReader(in, maxBytes)); err != nil {
		_ = out.Close()
		return err
	}
	return out.Close()
}

type boundedAuthBuffer struct {
	buf bytes.Buffer
	max int
}

func (b *boundedAuthBuffer) Write(p []byte) (int, error) {
	if b.buf.Len()+len(p) > b.max {
		return 0, io.ErrShortBuffer
	}
	return b.buf.Write(p)
}

func seedOpenCodeScratchAuth(
	ctx context.Context,
	agentBin string,
	opts ReadOnlySpawnerOptions,
	envMap map[string]string,
	launchCfgDir, tmpDir, scratchOCDB, xdgData, xdgState, xdgCache string,
	canReadHostAuth func(string) bool,
	copyHostAuth0600 func(string, string, int64) (bool, error),
) {
	selectsCfg := opts.Context.SelectsConfigDir()
	var srcDB, fallbackAuth string
	if selectsCfg {
		if launchCfgDir != "" {
			srcDB = filepath.Join(launchCfgDir, "opencode.db")
			fallbackAuth = filepath.Join(launchCfgDir, "auth.json")
		}
	} else if dbPath := ResolveOpenCodeDBPath(opts.Context, opts.HomeDir, envMap["XDG_DATA_HOME"]); dbPath != "" {
		srcDB = dbPath
		fallbackAuth = filepath.Join(filepath.Dir(dbPath), "auth.json")
	}

	if srcDB != "" && canReadHostAuth(srcDB) {
		cleanDir, cleanUp, dirErr := prepareIsolatedOpenCodeHostDir()
		if dirErr == nil {
			defer cleanUp()
			srcEnv := map[string]string{
				"HOME":   opts.HomeDir,
				"TMPDIR": tmpDir,
			}
			for _, k := range []string{"PATH", "XDG_DATA_HOME"} {
				if v := envMap[k]; v != "" {
					srcEnv[k] = v
				}
			}
			if selectsCfg {
				srcEnv["OPENCODE_DB"] = srcDB
			}

			exportCtx, cancelExport := context.WithTimeout(ctx, opencodeAuthTimeout)
			// #nosec G204 -- agentBin is resolved opencode executable; fixed read-only auth export flags.
			expCmd := exec.CommandContext(exportCtx, agentBin, "auth", "export", "--standalone")
			expCmd.Dir = cleanDir
			expCmd.Env = buildIsolatedOpenCodeHostEnv(srcEnv, selectsCfg, cleanDir)
			var out boundedAuthBuffer
			out.max = maxScratchAuthFileBytes
			expCmd.Stdout = &out
			expErr := runInProcessGroup(expCmd)
			cancelExport()

			if expErr == nil {
				payload := bytes.TrimSpace(out.buf.Bytes())
				if len(payload) > 0 && string(payload) != "[]" && string(payload) != "{}" && json.Valid(payload) {
					importCtx, cancelImport := context.WithTimeout(ctx, opencodeAuthTimeout)
					// #nosec G204 -- agentBin is resolved opencode executable; imports into isolated scratchOCDB only.
					impCmd := exec.CommandContext(importCtx, agentBin, "auth", "import", "--standalone")
					impCmd.Dir = cleanDir
					impCmd.Env = []string{
						"HOME=" + opts.HomeDir,
						"PATH=" + envMap["PATH"],
						"TMPDIR=" + tmpDir,
						"OPENCODE_CONFIG_DIR=" + cleanDir,
						"XDG_CONFIG_HOME=" + cleanDir,
						"OPENCODE_DB=" + scratchOCDB,
						"XDG_DATA_HOME=" + xdgData,
						"XDG_STATE_HOME=" + xdgState,
						"XDG_CACHE_HOME=" + xdgCache,
					}
					impCmd.Stdin = bytes.NewReader(payload)
					impErr := runInProcessGroup(impCmd)
					cancelImport()
					if impErr == nil {
						_ = os.Chmod(scratchOCDB, 0o600)
						return
					}
				}
			}
		}
	}

	if fallbackAuth != "" {
		_, _ = copyHostAuth0600(fallbackAuth, filepath.Join(xdgData, "opencode", "auth.json"), maxScratchAuthFileBytes)
	}
}

func isSecretTemplate(v string) bool {
	return config.IsTemplate(v) && strings.Contains(v, ".secrets")
}

func appendUniquePath(dst []string, p string) []string {
	if p == "" || slices.Contains(dst, p) {
		return dst
	}
	return append(dst, p)
}

// buildMinimalPiSettings extracts only defaultProvider and defaultModel from
// the host's Pi settings.json so the scratch Pi session uses the user's
// configured model without loading user extensions or packages.
func buildMinimalPiSettings(hostSettingsPath string) []byte {
	raw, err := os.ReadFile(hostSettingsPath) // #nosec G304 -- resolved profile config path
	if err != nil {
		return []byte("{}\n")
	}
	var src map[string]any
	if err := json.Unmarshal(raw, &src); err != nil {
		return []byte("{}\n")
	}
	minimal := map[string]any{}
	for _, k := range []string{"defaultProvider", "defaultModel"} {
		if v, ok := src[k]; ok {
			minimal[k] = v
		}
	}
	out, err := json.MarshalIndent(minimal, "", "  ")
	if err != nil {
		return []byte("{}\n")
	}
	return append(out, '\n')
}

func isDangerousLoaderEnv(k string) bool {
	if strings.HasPrefix(k, "LD_") || strings.HasPrefix(k, "DYLD_") {
		return true
	}
	switch k {
	case "NODE_OPTIONS", "PYTHONPATH", "RUBYOPT", "PERL5OPT", "BASH_ENV", "ENV", "ZDOTDIR":
		return true
	}
	return false
}

func selectedHelperGateway(ctx config.Context, harnessName string) (string, config.GatewayConfig, bool) {
	if len(ctx.Gateways) == 0 || harnessName == "" {
		return "", config.GatewayConfig{}, false
	}
	gwName := ctx.GatewayChoice[harnessName]
	if gwName == "" || gwName == "none" {
		return "", config.GatewayConfig{}, false
	}
	if !slices.Contains(ctx.GatewayCandidates(harnessName), gwName) {
		return "", config.GatewayConfig{}, false
	}
	gw, ok := ctx.Gateways[gwName]
	if !ok {
		return "", config.GatewayConfig{}, false
	}
	return gwName, gw, true
}

func sameGatewayCredentialBinding(a, b config.GatewayConfig) bool {
	return a.Preset == b.Preset &&
		a.URL == b.URL &&
		a.API == b.API &&
		a.Store == b.Store &&
		a.Key == b.Key &&
		a.NoAuth == b.NoAuth &&
		a.Region == b.Region &&
		a.Project == b.Project
}

func scopedPreResolvedEnv(profileName string, preResolved map[string]string) map[string]string {
	if len(preResolved) == 0 {
		return nil
	}
	boundProf := cmp.Or(strings.TrimSpace(preResolved["AIDE_PROFILE"]), strings.TrimSpace(preResolved["AIDE_CONTEXT"]))
	if boundProf != "" && profileName != "" && boundProf != profileName {
		return nil
	}
	return preResolved
}

func resolveStoreAbsPath(secretsDir, store string) string {
	target := config.ResolveSecretPath(store)
	if secretsDir != "" {
		base := filepath.Base(store)
		if !strings.HasSuffix(base, ".enc.yaml") {
			base += ".enc.yaml"
		}
		candidate := filepath.Join(secretsDir, base)
		if _, err := os.Stat(candidate); err == nil {
			target = candidate
		}
	}
	return target
}

func classifyStoreLockedError(profileName, storeName, storePath string, err error) *StoreLockedError {
	if err == nil {
		return nil
	}
	var existing *StoreLockedError
	if errors.As(err, &existing) {
		return existing
	}
	if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) ||
		errors.Is(err, os.ErrNotExist) || errors.Is(err, ErrCredentialKeyMissing) {
		return nil
	}
	if errors.Is(err, secrets.ErrNoTTYPrompt) {
		return &StoreLockedError{
			ProfileName: profileName,
			StoreName:   storeName,
			StorePath:   storePath,
			Unplugged:   secrets.IsUnpluggedTokenError(err),
			Err:         err,
		}
	}
	if secrets.IsPermanentStoreError(err) {
		return nil
	}
	if secrets.IsUnpluggedTokenError(err) {
		return &StoreLockedError{
			ProfileName: profileName,
			StoreName:   storeName,
			StorePath:   storePath,
			Unplugged:   true,
			Err:         err,
		}
	}
	return nil
}

// resolveHelperGatewayEnv resolves gateway environment variables for the active
// profile's chosen gateway. When the gateway requires a secret store, it reuses
// already-unlocked credentials from preResolved when available, and otherwise
// decrypts through load (bound to the caller's context ClientUI and SecretCache).
// Recoverable hardware-key/PC/SC failures wrap *StoreLockedError.
func resolveHelperGatewayEnv(
	profileName string,
	ctx config.Context,
	harnessName string,
	preResolved map[string]string,
	secretsDir string,
	load StoreLoader,
) (map[string]string, []string, error) {
	gwName, gw, ok := selectedHelperGateway(ctx, harnessName)
	if !ok {
		return nil, nil, nil
	}
	if !gw.NoAuth && gw.Store != "" && gw.Key == "" {
		return nil, nil, fmt.Errorf("gateway %q requires secret store %q (open chat from an active aide session or unlock store first)", gwName, gw.Store)
	}
	if err := config.ValidateGatewayTarget(gwName, gw); err != nil {
		return nil, nil, err
	}
	ep := gateway.Endpoint(gw)
	out := map[string]string{}
	if ep.Switch != nil {
		maps.Copy(out, ep.Switch.Env)
		return out, nil, nil
	}
	binding := config.GatewayBinding(gwName, gw)
	route, hasRoute := binding.Route(gwName, harnessName)
	if !hasRoute {
		return nil, nil, fmt.Errorf("gateway %q does not support harness %q", gwName, harnessName)
	}
	maps.Copy(out, route.Set)
	var resolvedSecrets []string
	if !ep.Keyless && gw.Store != "" {
		if hasPreResolvedGatewayTokens(route.Env, out, preResolved) {
			for _, envKey := range route.Env {
				v := preResolved[envKey]
				out[envKey] = v
				if strings.TrimSpace(v) != "" {
					resolvedSecrets = appendUniquePath(resolvedSecrets, v)
				}
			}
			return out, resolvedSecrets, nil
		}
		if gw.Key == "" {
			return nil, nil, fmt.Errorf("gateway %q requires secret store %q (open chat from an active aide session or unlock store first)", gwName, gw.Store)
		}
		val, err := ResolveStoreKey(load, fmt.Sprintf("gateway %q", gwName), gw.Store, gw.Key)
		if err != nil {
			storePath := resolveStoreAbsPath(secretsDir, gw.Store)
			if locked := classifyStoreLockedError(profileName, gw.Store, storePath, err); locked != nil {
				return nil, nil, fmt.Errorf("gateway %q requires secret store %q (hardware key touch/PIN cannot prompt while TUI is active — use / to filter locally, or open from an active aide session): %w", gwName, gw.Store, locked)
			}
			return nil, nil, fmt.Errorf("gateway %q requires secret store %q (open chat from an active aide session or unlock store first): %w", gwName, gw.Store, err)
		}
		if strings.TrimSpace(val) != "" {
			resolvedSecrets = appendUniquePath(resolvedSecrets, val)
		}
		for _, envKey := range route.Env {
			out[envKey] = val
		}
	}
	return out, resolvedSecrets, nil
}

func hasPreResolvedGatewayTokens(tokenEnvs []string, expectedSet, preResolved map[string]string) bool {
	if len(preResolved) == 0 {
		return false
	}
	for k, want := range expectedSet {
		if got, exists := preResolved[k]; exists && strings.TrimSpace(got) != "" && got != want {
			return false
		}
	}
	if len(tokenEnvs) == 0 {
		return true
	}
	for _, k := range tokenEnvs {
		if strings.TrimSpace(preResolved[k]) == "" {
			return false
		}
	}
	return true
}
