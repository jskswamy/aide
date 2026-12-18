package modules

import (
	"os"
	"path/filepath"
	"slices"

	"github.com/jskswamy/aide/pkg/seatbelt"
)

// OpenCodeAgent returns a module with OpenCode CLI agent sandbox
// rules. OPENCODE_CONFIG_DIR overrides only OpenCode's config
// directory (default ~/.config/opencode); its data, state and cache
// dirs stay at their XDG defaults and remain granted for the log,
// state and cache, independently of the override. When a launch with a
// selected config dir sets OPENCODE_DB, the database (opencode.db and
// its SQLite sidecars) lives in that config dir, which is already
// granted. The data dir stays writable, so this isolates which file a
// launch opens, not whether another profile's file is readable.
func OpenCodeAgent() seatbelt.Module {
	return openCodeModule{
		config: NewSimpleAgent(AgentSpec{
			DisplayName:     "OpenCode Agent",
			SectionName:     "OpenCode",
			EnvKey:          "OPENCODE_CONFIG_DIR",
			HomeRelDefaults: []string{".config/opencode"},
		}),
		state: NewSimpleAgent(AgentSpec{
			DisplayName: "OpenCode Agent",
			SectionName: "OpenCode data",
			HomeRelDefaults: []string{
				".local/share/opencode",
				".local/state/opencode",
				".cache/opencode",
			},
		}),
	}
}

// openCodeProbedNames are the names OpenCode's server resolves in the
// home dir and in every ancestor of the project at startup (after
// resolving each ancestor itself). Opening an existing one that is denied makes the server answer 500, so the TUI
// never starts; a missing one is fine.
var openCodeProbedNames = []string{".claude", ".agents", ".opencode", "opencode.json", "opencode.jsonc"}

// openCodeProbedPaths returns the paths the server must be able to open:
// each root and its ancestors themselves, plus the existing probed names inside each.
func openCodeProbedPaths(roots ...string) []string {
	var dirs []string
	for _, d := range roots {
		for ; d != "" && d != "." && !slices.Contains(dirs, d); d = filepath.Dir(d) {
			dirs = append(dirs, d)
			if d == filepath.Dir(d) {
				break
			}
		}
	}
	out := slices.Clone(dirs)
	for _, d := range dirs {
		for _, name := range openCodeProbedNames {
			p := filepath.Join(d, name)
			if _, err := os.Lstat(p); err == nil {
				out = append(out, p)
			}
		}
	}
	return out
}

// OpenCodeProbedOnlyModule returns a read-only seatbelt.Module for headless
// ReadOnlyQuery OpenCode invocations. Its Rules emit only AllowLiteral
// file-read-data grants over openCodeProbedPaths (with Writable: nil,
// Readable: nil) so OpenCode's startup probe succeeds without mounting
// writable ~/.config/opencode or ~/.local/share/opencode trees.
func OpenCodeProbedOnlyModule(extraRoots ...string) seatbelt.Module {
	return openCodeProbedOnlyModule{extraRoots: slices.Clone(extraRoots)}
}

type openCodeProbedOnlyModule struct {
	extraRoots []string
}

func (m openCodeProbedOnlyModule) Name() string { return "OpenCode Probed-Only" }

func (m openCodeProbedOnlyModule) Rules(ctx *seatbelt.Context) seatbelt.GuardResult {
	if ctx == nil {
		return seatbelt.GuardResult{}
	}
	roots := make([]string, 0, 2+len(m.extraRoots))
	roots = append(roots, ctx.HomeDir, ctx.ProjectRoot)
	roots = append(roots, m.extraRoots...)
	r := seatbelt.GuardResult{
		Rules: []seatbelt.Rule{seatbelt.SectionAllow("OpenCode skill discovery (read-only)")},
	}
	for _, p := range openCodeProbedPaths(roots...) {
		r.Rules = append(r.Rules, seatbelt.AllowLiteral(p, "file-read-data"))
	}
	// OpenCode's standalone server binds an ephemeral loopback TCP port (127.0.0.1:0).
	r.Rules = append(r.Rules,
		seatbelt.AllowRule(`(allow network-bind (local tcp "localhost:*"))`),
		seatbelt.AllowRule(`(allow network-inbound (local tcp "localhost:*"))`),
		seatbelt.AllowRule(`(allow network-outbound (remote tcp "localhost:*"))`),
	)
	return r
}

type openCodeModule struct{ config, state seatbelt.Module }

func (m openCodeModule) Name() string { return m.config.Name() }

func (m openCodeModule) AgentEnvKeys(ctx *seatbelt.Context) []string {
	if kp, ok := m.config.(seatbelt.EnvKeyProvider); ok {
		return kp.AgentEnvKeys(ctx)
	}
	return nil
}

func (m openCodeModule) Rules(ctx *seatbelt.Context) seatbelt.GuardResult {
	r, s := m.config.Rules(ctx), m.state.Rules(ctx)
	r.Rules = append(r.Rules, s.Rules...)
	r.Writable = append(r.Writable, s.Writable...)
	r.Readable = append(r.Readable, s.Readable...)
	r.Skipped = append(r.Skipped, s.Skipped...)
	r.Hints = append(r.Hints, s.Hints...)
	r.Rules = append(r.Rules, seatbelt.SectionAllow("OpenCode skill discovery"))
	// Literal grants only: names become visible, contents stay unreadable.
	for _, p := range openCodeProbedPaths(ctx.HomeDir, ctx.ProjectRoot) {
		r.Rules = append(r.Rules, seatbelt.AllowLiteral(p, "file-read-data"))
	}
	return r
}
