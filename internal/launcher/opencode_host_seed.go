package launcher

import (
	"os"
	"path/filepath"
)

var opencodeBaseAllowlistEnvKeys = []string{
	"PATH",
	"HOME",
	"TMPDIR",
	"XDG_DATA_HOME",
	"XDG_CONFIG_HOME",
	"OPENCODE_CONFIG_DIR",
}

// prepareIsolatedOpenCodeHostDir creates a clean 0700 temp directory outside
// ProjectRoot and $HOME populated with a minimal 0600 opencode.jsonc disabling
// plugins and MCP servers so unsandboxed host `opencode ... --standalone`
// commands never execute untrusted repo or agent-writable config hooks.
func prepareIsolatedOpenCodeHostDir() (string, func(), error) {
	dir, err := os.MkdirTemp("", "aide-oc-host-*")
	if err != nil {
		return "", nil, err
	}
	if realDir, rerr := filepath.EvalSymlinks(dir); rerr == nil && realDir != "" {
		dir = filepath.Clean(realDir)
	}
	cleanup := func() { _ = os.RemoveAll(dir) }
	xdgOC := filepath.Join(dir, "opencode")
	if err := os.MkdirAll(xdgOC, 0o700); err != nil {
		cleanup()
		return "", nil, err
	}
	const inertCfg = "{\"plugin\":[],\"mcp\":{}}\n"
	for _, p := range []string{filepath.Join(dir, "opencode.jsonc"), filepath.Join(xdgOC, "opencode.jsonc")} {
		if err := os.WriteFile(p, []byte(inertCfg), 0o600); err != nil {
			cleanup()
			return "", nil, err
		}
	}
	return dir, cleanup, nil
}

// buildIsolatedOpenCodeHostEnv builds the allowlisted host environment for
// unsandboxed `opencode ... --standalone` commands with OPENCODE_CONFIG_DIR and
// XDG_CONFIG_HOME pinned to cleanDir.
func buildIsolatedOpenCodeHostEnv(srcEnv map[string]string, includeDB bool, cleanDir string) []string {
	isolated := make(map[string]string, len(srcEnv)+2)
	for k, v := range srcEnv {
		isolated[k] = v
	}
	if cleanDir != "" {
		isolated["OPENCODE_CONFIG_DIR"] = cleanDir
		isolated["XDG_CONFIG_HOME"] = cleanDir
	}
	out := make([]string, 0, len(opencodeBaseAllowlistEnvKeys)+1)
	for _, k := range opencodeBaseAllowlistEnvKeys {
		if v, ok := isolated[k]; ok && v != "" {
			out = append(out, k+"="+v)
		}
	}
	if includeDB {
		if v, ok := isolated["OPENCODE_DB"]; ok && v != "" {
			out = append(out, "OPENCODE_DB="+v)
		}
	}
	return out
}
