package config

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"maps"
	"os"
	"path/filepath"
	"strings"

	"github.com/jskswamy/aide/internal/fsutil"
	"github.com/jskswamy/aide/internal/yamlnode"
	"github.com/jskswamy/aide/schemas"
	"gopkg.in/yaml.v3"
)

// ErrNeedsGatewayMigration reports a write of a config whose gateways
// are still in the legacy form; gatewaymigrate.Apply upgrades it with
// backups.
var ErrNeedsGatewayMigration = errors.New("refusing to write config: its gateways must be migrated first (run 'aide config migrate --write')")

// ErrConfigNotLoaded reports a write attempted with the placeholder
// Config that stands in for a config that failed to load. Writing it
// would replace the user's file with an empty config.
var ErrConfigNotLoaded = errors.New("refusing to write config: it failed to load")

// FailedLoad returns the empty placeholder Config that best-effort
// callers use when Load fails. Reading it is safe; WriteConfig and
// WriteConfigTo refuse it, reporting loadErr.
func FailedLoad(loadErr error) *Config {
	if loadErr == nil {
		loadErr = errors.New("unknown error")
	}
	return &Config{loadErr: loadErr}
}

// WriteConfig writes the given Config to the global config directory atomically.
func WriteConfig(cfg *Config) error {
	return WriteConfigTo(cfg, FilePath())
}

// WriteConfigTo writes the given Config using the modular split layout rooted
// at filepath.Dir(path), with path as the core config.yaml file.
// Unchanged files on disk are not rewritten (preserving mtime), and stale
// profile or emptied section files are removed.
func WriteConfigTo(cfg *Config, path string) error {
	home, _ := userHome()
	_, err := WriteConfigWithRollback(cfg, path, home)
	return err
}

type splitMarshal struct {
	core         []byte
	sandbox      []byte
	provisioning []byte
	profiles     map[string][]byte
}

func marshalSplit(target *Config, skipSynthesizedDefault bool) (splitMarshal, error) {
	coreData, err := yamlnode.Marshal(target.extractCoreConfig())
	if err != nil {
		return splitMarshal{}, fmt.Errorf("marshaling core config: %w", err)
	}

	sbx := target.extractSandboxFile()
	var sbxData []byte
	if !sbx.IsEmpty() {
		sbxData, err = yamlnode.Marshal(sbx)
		if err != nil {
			return splitMarshal{}, fmt.Errorf("marshaling sandbox.yaml: %w", err)
		}
	}

	prov := target.extractProvisioningFile()
	var provData []byte
	if !prov.IsEmpty() {
		provData, err = yamlnode.Marshal(prov)
		if err != nil {
			return splitMarshal{}, fmt.Errorf("marshaling provisioning.yaml: %w", err)
		}
	}

	profileBytes := make(map[string][]byte, len(target.Contexts))
	for _, name := range sortedKeys(target.Contexts) {
		if skipSynthesizedDefault && IsDefaultProfile(name) {
			continue
		}
		ctx := target.Contexts[name]
		// EncodeProfileYAML strips default config-dir env vars via delete(ctx.Env, k);
		// clone Env so caller's map is never mutated.
		if IsDefaultProfile(name) && len(ctx.Env) > 0 {
			ctx.Env = maps.Clone(ctx.Env)
		}
		b, err := EncodeProfileYAML(name, ctx)
		if err != nil {
			return splitMarshal{}, fmt.Errorf("marshaling profiles/%s.yaml: %w", name, err)
		}
		profileBytes[name] = b
	}

	return splitMarshal{
		core:         coreData,
		sandbox:      sbxData,
		provisioning: provData,
		profiles:     profileBytes,
	}, nil
}

// CanonicalSplit serializes cfg into its modular split YAML files purely in
// memory, keyed by logical filename ("config.yaml", "sandbox.yaml",
// "provisioning.yaml", "profiles/<name>.yaml").
//
// It performs zero filesystem I/O, does not run ValidateForWrite or
// discoverPathHarnesses, and never mutates cfg.
func CanonicalSplit(cfg *Config) (map[string][]byte, error) {
	if cfg == nil {
		return map[string][]byte{}, nil
	}
	local := *cfg
	skipSynthesizedDefault := false
	if local.SynthesizedDefault {
		if isBareSynthesizedDefault(&local) {
			skipSynthesizedDefault = true
		} else {
			local.SynthesizedDefault = false
			local.SynthesizedDefaultContext = false
		}
	}
	m, err := marshalSplit(&local, skipSynthesizedDefault)
	if err != nil {
		return nil, err
	}
	out := make(map[string][]byte, 3+len(m.profiles))
	out["config.yaml"] = m.core
	if len(m.sandbox) > 0 {
		out["sandbox.yaml"] = m.sandbox
	}
	if len(m.provisioning) > 0 {
		out["provisioning.yaml"] = m.provisioning
	}
	for name, data := range m.profiles {
		out["profiles/"+name+".yaml"] = data
	}
	return out, nil
}

// WriteConfigWithRollback writes cfg using the modular split layout rooted at
// filepath.Dir(configPath), preserving YAML comments, $schema modelines, and
// unchanged file mtimes, and removing emptied section files and stale profiles.
//
// Caller cfg is never mutated. On any mid-write error, all files modified,
// created, or removed so far are rolled back in LIFO order before returning
// the error. On success, restore undoes all changes made by this call in LIFO
// order (restoring pre-existing bytes and permissions, and removing newly
// created files).
func WriteConfigWithRollback(cfg *Config, configPath string, homeDir string) (restore func() error, err error) {
	if cfg == nil {
		return nil, fmt.Errorf("%w: nil config", ErrConfigNotLoaded)
	}
	if cfg.LegacyMonolithic {
		return nil, ErrLegacyMonolithicConfig
	}
	if cfg.NeedsGatewayMigration {
		return nil, ErrNeedsGatewayMigration
	}

	if err := ValidateForWrite(cfg, homeDir); err != nil {
		return nil, err
	}

	local := *cfg
	configDir := filepath.Dir(configPath)

	skipSynthesizedDefault := false
	if local.SynthesizedDefault {
		if isBareSynthesizedDefault(&local) {
			skipSynthesizedDefault = true
		} else {
			agents := maps.Clone(local.Agents)
			for _, h := range discoverPathHarnesses() {
				if agents == nil {
					agents = make(map[string]AgentDef)
				}
				if _, exists := agents[h]; !exists {
					agents[h] = AgentDef{Binary: h}
				}
			}
			local.Agents = agents
			local.SynthesizedDefault = false
			local.SynthesizedDefaultContext = false
		}
	}

	// 1. Marshal all files in memory first before touching disk.
	m, err := marshalSplit(&local, skipSynthesizedDefault)
	if err != nil {
		return nil, err
	}

	var undo []func() error
	rollback := func() error {
		var errs []error
		for i := len(undo) - 1; i >= 0; i-- {
			if rErr := undo[i](); rErr != nil {
				errs = append(errs, rErr)
			}
		}
		return errors.Join(errs...)
	}
	fail := func(wErr error) (func() error, error) {
		if rbErr := rollback(); rbErr != nil {
			return nil, errors.Join(wErr, fmt.Errorf("rollback: %w", rbErr))
		}
		return nil, wErr
	}
	pushUndo := func(fn func() error) {
		if fn != nil {
			undo = append(undo, fn)
		}
	}

	// 2. Write core config.yaml first (validates directory permissions before side effects).
	fn, err := writeIfChangedWithUndo(configPath, schemas.KindConfig, m.core, sameStructYAML[CoreConfig](m.core))
	if err != nil {
		return fail(err)
	}
	pushUndo(fn)

	// 3. Write or remove sandbox.yaml.
	sbxPath := filepath.Join(configDir, "sandbox.yaml")
	if len(m.sandbox) > 0 {
		fn, err = writeIfChangedWithUndo(sbxPath, schemas.KindSandbox, m.sandbox, sameStructYAML[SandboxFile](m.sandbox))
	} else {
		fn, err = removeIfExistsWithUndo(sbxPath)
	}
	if err != nil {
		return fail(err)
	}
	pushUndo(fn)

	// 4. Write or remove provisioning.yaml.
	provPath := filepath.Join(configDir, "provisioning.yaml")
	if len(m.provisioning) > 0 {
		fn, err = writeIfChangedWithUndo(provPath, schemas.KindProvisioning, m.provisioning, sameStructYAML[ProvisioningFile](m.provisioning))
	} else {
		fn, err = removeIfExistsWithUndo(provPath)
	}
	if err != nil {
		return fail(err)
	}
	pushUndo(fn)

	// 5. Write active profiles/<name>.yaml and remove deleted ones.
	for _, name := range sortedKeys(local.Contexts) {
		data, ok := m.profiles[name]
		if !ok {
			continue
		}
		pPath := ProfileFilePath(configDir, name)
		fn, err = writeIfChangedWithUndo(pPath, schemas.KindProfile, data, sameProfileYAML(name, data))
		if err != nil {
			return fail(err)
		}
		pushUndo(fn)
	}
	for _, existing := range listProfileFiles(configDir) {
		name := strings.TrimSuffix(filepath.Base(existing), ".yaml")
		if _, active := m.profiles[name]; !active {
			fn, err = removeIfExistsWithUndo(existing)
			if err != nil {
				return fail(err)
			}
			pushUndo(fn)
		}
	}

	return rollback, nil
}

// ValidateForWrite checks that cfg is loadable and passes all post-load
// invariants that WriteConfigTo enforces before touching disk. It never
// mutates cfg.
func ValidateForWrite(cfg *Config, home string) error {
	if cfg == nil {
		return fmt.Errorf("%w: nil config", ErrConfigNotLoaded)
	}
	if cfg.loadErr != nil {
		return fmt.Errorf("%w (fix it first): %w", ErrConfigNotLoaded, cfg.loadErr)
	}
	if err := validateConfigStruct(cfg, home, "refusing to write config: it"); err != nil {
		return err
	}
	for _, name := range sortedKeys(cfg.Contexts) {
		if !gatewayIdentRE.MatchString(name) {
			return fmt.Errorf("%w: %q must match %s", ErrInvalidProfileFilename, name, gatewayIdentRE.String())
		}
		ctx := cfg.Contexts[name]
		if err := ValidateConfigDirName(ctx.Profile); err != nil {
			return fmt.Errorf("profiles.%s: %w", name, err)
		}
		if ctx.Secret != "" && !isValidSecretStoreRef(ctx.Secret) {
			return fmt.Errorf("profiles.%s: secret: %q must be a secret store name (letters, digits, '-' or '_') or absolute path", name, ctx.Secret)
		}
	}
	return nil
}

func validateConfigStruct(cfg *Config, home, what string) error {
	// Operate on a shallow copy with a local Contexts map (and cloned Env for
	// the default profile) so applyDefaultProfileDirs never mutates caller cfg.
	local := *cfg
	if len(cfg.Contexts) > 0 {
		local.Contexts = make(map[string]Context, len(cfg.Contexts))
		for name, ctx := range cfg.Contexts {
			if IsDefaultProfile(name) && len(ctx.Env) > 0 {
				ctx.Env = maps.Clone(ctx.Env)
			}
			local.Contexts[name] = ctx
		}
	}
	local.applyDefaultProfileDirs()
	checks := []func() error{
		local.validateCredentials,
		local.ValidatePlugins,
		local.ValidateHooks,
		local.ValidatePreferences,
		local.ValidateMux,
		local.ValidateUsage,
	}
	if home != "" {
		checks = append(checks,
			func() error { return local.validateConfigDirs(home) },
			func() error { return local.validateProfileDirs(home) },
		)
	}
	for _, check := range checks {
		if err := check(); err != nil {
			return fmt.Errorf("%s would not load: %w", what, err)
		}
	}
	return nil
}

func writeIfChanged(path string, kind schemas.Kind, data []byte, same func(existing []byte) bool) error {
	_, err := writeIfChangedWithUndo(path, kind, data, same)
	return err
}

func writeIfChangedWithUndo(path string, kind schemas.Kind, data []byte, same func(existing []byte) bool) (func() error, error) {
	existing, err := os.ReadFile(path)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return nil, err
	}
	if err == nil {
		if bytes.Equal(existing, data) || (same != nil && same(existing)) {
			return nil, nil
		}
		var prevMode os.FileMode
		if info, statErr := os.Stat(path); statErr == nil {
			prevMode = info.Mode().Perm()
		}
		prevBytes := existing

		existingModeline, hadModeline := schemas.ExtractModeline(existing)
		if same != nil {
			mergedSrc := bytes.ReplaceAll(existing, []byte("harnesses:"), []byte("agents:"))
			data = yamlnode.Merge(mergedSrc, data)
		}
		if hadModeline {
			data = schemas.EnsureModelineLine(data, existingModeline)
		} else {
			data = schemas.EnsureModeline(data, schemas.DefaultURL(kind))
		}
		if err := fsutil.AtomicWrite(path, data); err != nil {
			return nil, err
		}
		return restoreFileFunc(path, prevBytes, prevMode), nil
	}

	data = schemas.EnsureModeline(data, schemas.DefaultURL(kind))
	if err := fsutil.AtomicWrite(path, data); err != nil {
		return nil, err
	}
	return func() error { return removeIfExists(path) }, nil
}

func removeIfExistsWithUndo(path string) (func() error, error) {
	existing, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var prevMode os.FileMode
	if info, statErr := os.Stat(path); statErr == nil {
		prevMode = info.Mode().Perm()
	}
	if err := os.Remove(path); err != nil && !errors.Is(err, os.ErrNotExist) {
		return nil, err
	}
	return restoreFileFunc(path, existing, prevMode), nil
}

func restoreFileFunc(path string, prevBytes []byte, prevMode os.FileMode) func() error {
	return func() error {
		if err := fsutil.AtomicWrite(path, prevBytes); err != nil {
			return err
		}
		if prevMode != 0 && prevMode != 0o600 {
			return os.Chmod(path, prevMode)
		}
		return nil
	}
}

func sameStructYAML[T any](want []byte) func([]byte) bool {
	return func(existing []byte) bool {
		var v T
		dec := yaml.NewDecoder(bytes.NewReader(existing))
		dec.KnownFields(true)
		if dec.Decode(&v) != nil {
			return false
		}
		var extra yaml.Node
		if !errors.Is(dec.Decode(&extra), io.EOF) {
			return false
		}
		got, err := yamlnode.Marshal(v)
		return err == nil && bytes.Equal(got, want)
	}
}

func sameProfileYAML(name string, want []byte) func([]byte) bool {
	return func(existing []byte) bool {
		if bytes.Contains(existing, []byte("harnesses:")) {
			return false
		}
		dec := yaml.NewDecoder(bytes.NewReader(existing))
		var node yaml.Node
		if dec.Decode(&node) != nil {
			return false
		}
		var extra yaml.Node
		if !errors.Is(dec.Decode(&extra), io.EOF) {
			return false
		}
		ctx, err := DecodeProfileYAML(name, &node)
		if err != nil {
			return false
		}
		got, err := EncodeProfileYAML(name, ctx)
		return err == nil && bytes.Equal(got, want)
	}
}

func removeIfExists(path string) error {
	if err := os.Remove(path); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	return nil
}

func isBareSynthesizedDefault(cfg *Config) bool {
	if !cfg.SynthesizedDefault {
		return false
	}
	ctx, ok := cfg.Contexts[DefaultProfileName]
	if !ok {
		return true
	}
	if cfg.SynthesizedDefaultAgent != "" && ctx.Agent != cfg.SynthesizedDefaultAgent {
		return false
	}
	return len(ctx.Match) == 0 &&
		ctx.Icon == "" &&
		ctx.Secret == "" &&
		len(ctx.Env) == 0 &&
		ctx.Profile == "" &&
		ctx.ProfileDir == "" &&
		len(ctx.ConfigDirs) == 0 &&
		len(ctx.Credentials) == 0 &&
		len(ctx.Gateways) == 0 &&
		len(ctx.MCPServers) == 0 &&
		ctx.MCPServersOverride == nil &&
		ctx.Sandbox == nil &&
		ctx.Yolo == nil &&
		len(ctx.Capabilities) == 0 &&
		ctx.Plugins == nil &&
		ctx.Hooks == nil
}
