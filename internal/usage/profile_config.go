package usage

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

// PrepareIsolatedPiConfig inspects the applicable ccusage.json files for
// scopeEnv and, if pi.stores is present, writes a stripped temporary copy in
// tempDir (falling back to os.TempDir() when tempDir is empty) and returns its
// path plus a cleanup function.
//
// It is a no-op (returns "", noop, nil) when PI_AGENT_DIR is absent from
// scopeEnv (e.g., ScopeAll) or when no pi.stores key is present. When skipCWD
// is true, <workDir>/.ccusage/ccusage.json is not consulted so cached and
// background refreshes remain CWD-independent.
func PrepareIsolatedPiConfig(scopeEnv []string, workDir string, skipCWD bool, tempDir string) (string, func(), error) {
	noop := func() {}
	if !hasEnvVar(scopeEnv, "PI_AGENT_DIR") {
		return "", noop, nil
	}
	var paths []string
	if !skipCWD {
		dir := workDir
		if dir == "" {
			var err error
			dir, err = os.Getwd()
			if err != nil {
				return "", noop, err
			}
		}
		paths = append(paths, filepath.Join(dir, ".ccusage", "ccusage.json"))
	}
	for _, e := range scopeEnv {
		if strings.HasPrefix(e, "CLAUDE_CONFIG_DIR=") {
			for _, dir := range strings.Split(strings.TrimPrefix(e, "CLAUDE_CONFIG_DIR="), ",") {
				if dir = strings.TrimSpace(dir); dir != "" {
					paths = append(paths, filepath.Join(dir, "ccusage.json"))
				}
			}
		}
	}
	return stripPiStoresFromPaths(paths, tempDir)
}

func stripPiStoresFromPaths(paths []string, tempDir string) (string, func(), error) {
	noop := func() {}
	root := map[string]json.RawMessage{}
	for _, path := range paths {
		data, err := os.ReadFile(path) // #nosec G304 -- user-configured ccusage.json
		if err != nil {
			if errors.Is(err, os.ErrNotExist) {
				continue
			}
			return "", noop, fmt.Errorf("reading ccusage config %s: %w", path, err)
		}
		if jsonObject(data) && json.Unmarshal(data, &root) == nil {
			break
		}
		root = map[string]json.RawMessage{}
	}
	stripped := false
	if raw, ok := root["pi"]; ok {
		var pi map[string]json.RawMessage
		if jsonObject(raw) && json.Unmarshal(raw, &pi) == nil {
			if _, ok := pi["stores"]; ok {
				delete(pi, "stores")
				updated, err := json.Marshal(pi)
				if err != nil {
					return "", noop, err
				}
				root["pi"] = updated
				stripped = true
			}
		}
	}
	if !stripped {
		return "", noop, nil
	}
	data, err := json.Marshal(root)
	if err != nil {
		return "", noop, err
	}
	f, err := os.CreateTemp(tempDir, "aide-ccusage-*.json")
	if err != nil {
		return "", noop, err
	}
	cleanup := func() { _ = os.Remove(f.Name()) }
	if _, err = f.Write(data); err != nil {
		_ = f.Close()
		cleanup()
		return "", noop, err
	}
	if err = f.Close(); err != nil {
		cleanup()
		return "", noop, err
	}
	return f.Name(), cleanup, nil
}

// IsolatePiStores passes ccusage a private copy of its selected config without
// additive named pi stores. The default pi store remains selected by PI_AGENT_DIR.
func IsolatePiStores(args, scopeEnv []string) ([]string, func(), error) {
	var explicitPaths []string
	index := -1
	inline := false
	for i, arg := range args {
		if arg == "--config" && i+1 < len(args) {
			index = i + 1
			explicitPaths = []string{args[index]}
			break
		}
		if strings.HasPrefix(arg, "--config=") && len(arg) > len("--config=") {
			index, inline = i, true
			explicitPaths = []string{strings.TrimPrefix(arg, "--config=")}
			break
		}
	}

	var (
		cfgPath string
		cleanup func()
		err     error
	)
	if index >= 0 {
		cfgPath, cleanup, err = stripPiStoresFromPaths(explicitPaths, "")
	} else {
		cfgPath, cleanup, err = PrepareIsolatedPiConfig(scopeEnv, "", false, "")
	}
	if err != nil {
		return nil, nil, err
	}
	if cfgPath == "" {
		return args, func() {}, nil
	}
	out := append([]string(nil), args...)
	switch {
	case index < 0:
		out = append(out, "--config", cfgPath)
	case inline:
		out[index] = "--config=" + cfgPath
	default:
		out[index] = cfgPath
	}
	return out, cleanup, nil
}
