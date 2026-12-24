package sandbox

import (
	"fmt"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"runtime"
	"slices"
	"sort"
	"strconv"
	"strings"

	"github.com/jskswamy/aide/internal/envscrub"
	"github.com/jskswamy/aide/pkg/seatbelt"
	"github.com/jskswamy/aide/pkg/seatbelt/guards"
)

//go:generate mockgen -destination=mocks/mock_sandbox.go -package=mocks github.com/jskswamy/aide/internal/sandbox Sandbox

// ApplyResult holds OS resources (such as Linux memfd handles) allocated by
// Sandbox.Apply that must stay open until the child inherits them, and can
// then be closed via Close().
type ApplyResult struct {
	ExtraFiles []*os.File
}

// Close closes every file handle in ExtraFiles. Safe to call on a nil or
// zero-value ApplyResult, or multiple times.
func (r *ApplyResult) Close() error {
	if r == nil {
		return nil
	}
	var firstErr error
	for i, f := range r.ExtraFiles {
		if f == nil {
			continue
		}
		if err := f.Close(); err != nil && firstErr == nil {
			firstErr = err
		}
		r.ExtraFiles[i] = nil
	}
	r.ExtraFiles = nil
	return firstErr
}

// RemapArgvFDs rewrites parent-side memfd numbers embedded in argv before "--"
// to the child-side numbers that exec.Cmd.Start assigns via ExtraFiles
// (extraFiles[i] becomes child fd 3+i). Two argv formats are matched:
//
//   - "--policy-fd=N" (joined; Landlock policy via aide __sandbox-apply)
//   - "--seccomp N"   (split; bwrap seccomp BPF)
//
// Scanning stops at "--" so user arguments passed to the agent are never
// modified. Returns a defensive copy when extraFiles is non-empty.
func RemapArgvFDs(args []string, extraFiles []*os.File) []string {
	if len(extraFiles) == 0 {
		return args
	}
	out := append([]string(nil), args...)
	limit := len(out)
	if dash := slices.Index(out, "--"); dash >= 0 {
		limit = dash
	}
	parentToChild := make(map[string]string, len(extraFiles))
	for i, f := range extraFiles {
		if f == nil {
			continue
		}
		parent := strconv.Itoa(int(f.Fd())) // #nosec G115 -- file descriptors are small non-negative integers
		parentToChild[parent] = strconv.Itoa(3 + i)
	}
	for j := 0; j < limit; j++ {
		if after, ok := strings.CutPrefix(out[j], "--policy-fd="); ok {
			if child, found := parentToChild[after]; found {
				out[j] = "--policy-fd=" + child
			}
			continue
		}
		if out[j] == "--seccomp" && j+1 < limit {
			if child, found := parentToChild[out[j+1]]; found {
				out[j+1] = child
			}
			j++
		}
	}
	return out
}

// Sandbox applies a security policy to a command before execution.
// OS-specific implementations live in darwin.go and linux.go.
type Sandbox interface {
	// Apply modifies cmd in-place so that when cmd.Run() is called the
	// process executes inside the sandbox. It may:
	//   - Rewrite cmd.Path and cmd.Args (e.g. prefix with sandbox-exec or bwrap)
	//   - Write temporary policy files to runtimeDir
	//   - Modify cmd.Env (for clean_env support)
	//
	// runtimeDir is the per-PID directory cleaned on exit where policy
	// files are written (e.g. $XDG_STATE_HOME/aide/runtime/aide-<pid>/
	// for secret-free macOS Seatbelt profiles, or $XDG_RUNTIME_DIR/aide-<pid>/).
	//
	// Returns an ApplyResult holding any extra file handles (e.g. Linux memfds)
	// that the caller should keep alive until exec and Close() afterwards, or
	// an error if the policy cannot be enforced on this OS/kernel.
	Apply(cmd *exec.Cmd, policy Policy, runtimeDir string) (ApplyResult, error)

	// GenerateProfile returns the platform-specific sandbox profile that
	// would be applied for the given policy. On macOS this is the Seatbelt
	// .sb profile, on Linux a description of Landlock/bwrap rules.
	// This is used by "aide sandbox test" for debugging sandbox configuration.
	GenerateProfile(policy Policy) (string, error)
}

// Policy describes the security boundary for an agent process.
type Policy struct {
	// Guards lists the active guard names (resolved from registry).
	Guards []string

	// CustomGuards holds the custom guard definitions Guards may name, so
	// the Linux re-exec child (which loads no config) can rebuild them.
	CustomGuards map[string]guards.CustomGuardConfig

	// AgentModule is the agent-specific seatbelt module (e.g. ClaudeAgent).
	AgentModule seatbelt.Module

	// ProjectRoot is the git root (or cwd if not a repo).
	ProjectRoot string

	// MainWorktree is the main checkout root when running inside a linked git worktree.
	MainWorktree string `json:"MainWorktree,omitempty"`

	// RuntimeDir is the ephemeral $XDG_RUNTIME_DIR/aide-<pid>/ directory.
	RuntimeDir string

	// TempDir is the os.TempDir() result.
	TempDir string

	// Env is the environment variables passed to the agent.
	Env []string

	// Network mode: "outbound", "none", "unrestricted".
	Network NetworkMode

	// AllowPorts restricts outbound connections to these ports only (whitelist).
	AllowPorts []int

	// DenyPorts blocks outbound connections to these ports (blacklist).
	DenyPorts []int

	// SSHPorts is the list of ports allowed by the ssh guard (from
	// capabilities.ssh.ports), unioned with the guard's auto-detected set.
	SSHPorts []int

	// ExtraDenied holds user-configured denied paths from config.
	ExtraDenied []string

	// NeverAllow holds resolved never_allow paths from config so Linux
	// Landlock can reject writable grants that enclose them.
	NeverAllow []string `json:"NeverAllow,omitempty"`

	// ExtraWritable holds user-configured extra writable paths from config.
	ExtraWritable []string

	// ExtraReadable holds user-configured extra readable paths from config.
	ExtraReadable []string

	// ExtraAllow holds non-filesystem Seatbelt operations to allow
	// (e.g. "mach-lookup", "iokit-open", "signal").
	ExtraAllow []string

	// HomeDir is the user's home directory, resolved once by the caller and
	// stored here so sandbox internals never call os.UserHomeDir() independently.
	// Every ToSeatbeltContext call and guard evaluation reads from this field.
	HomeDir string

	// Whether the agent may spawn child processes.
	AllowSubprocess bool

	// When true the agent starts with only aide-injected env vars
	// (DD-17). When false the agent inherits the full shell env.
	CleanEnv bool

	// EnvAllow holds capability- and sandbox-declared environment variable names
	// or PREFIX_* patterns that should survive CleanEnv filtering (still subject
	// to credential scrubbing).
	EnvAllow []string

	// EnvDeny holds environment variable names or PREFIX_* patterns stripped
	// from inherited ambient env and capability EnvAllow (never stripping
	// ExplicitEnv or AgentModule env keys).
	EnvDeny []string `json:"EnvDeny,omitempty"`

	// ExplicitEnv holds keys injected explicitly by aide (Context.Env,
	// CredentialBinding, SessionEnv, AgentEnv) that must never be stripped by
	// CleanEnv or EnvDeny. Not serialized to Landlock JSON because env
	// filtering runs in the parent process prior to memfd serialization.
	ExplicitEnv []string `json:"-"`

	// AllowedMultiplexers lists multiplexer names opted-in via capabilities.
	AllowedMultiplexers []string `json:"AllowedMultiplexers,omitempty"`

	// MuxDenied lists pre-scrub custom multiplexer socket paths to deny.
	MuxDenied []string `json:"MuxDenied,omitempty"`

	// ReadOnlyWorkspace downgrades ProjectRoot, MainWorktree, caches, node
	// toolchain, keychain, and git signing to read-only for headless queries.
	ReadOnlyWorkspace bool `json:"ReadOnlyWorkspace,omitempty"`

	// ScratchDir is the private per-query scratch dir under ~/.local/run/aide
	// exempted from aide-control's ~/.local/run/aide deny.
	ScratchDir string `json:"ScratchDir,omitempty"`

	// AllowUnixSockets lists unix socket paths allowed for outbound connect
	// (e.g. <scratch>/s) under NetworkNone and NetworkOutbound.
	AllowUnixSockets []string `json:"AllowUnixSockets,omitempty"`

	// agentWritable preserves AgentModule-vouched writable paths across
	// Linux policyToJSON -> policyFromJSON without conflating them with
	// user ExtraWritable (which WriteDenied strips).
	agentWritable []string
}

// NetworkMode describes the network access policy for a sandboxed agent.
type NetworkMode string

const (
	// NetworkOutbound allows outbound network connections only.
	NetworkOutbound NetworkMode = "outbound"
	// NetworkNone blocks all network access.
	NetworkNone NetworkMode = "none"
	// NetworkUnrestricted allows all network access (inbound and outbound).
	NetworkUnrestricted NetworkMode = "unrestricted"
)

// Paths bundles the filesystem locations a sandbox policy needs. Passing
// the four paths as a struct (instead of a positional string list) makes
// it impossible to swap HomeDir and TempDir at a call site.
type Paths struct {
	// ProjectRoot is the git root (or cwd if not a repo).
	ProjectRoot string
	// MainWorktree is the main checkout root when inside a linked git worktree.
	MainWorktree string
	// RuntimeDir is the $XDG_RUNTIME_DIR/aide-<pid>/ directory.
	RuntimeDir string
	// HomeDir is the user's home directory. Copied into Policy.HomeDir by
	// both DefaultPolicy and PolicyFromConfig; consumed by guard evaluation,
	// agent-module Rules(), and the macOS Seatbelt profile generator. Omit
	// it and Seatbelt profile generation silently produces a profile with
	// no $HOME expansion.
	HomeDir string
	// TempDir is the os.TempDir() result.
	TempDir string
	// Env is the environment variables used during guard evaluation (optional).
	Env []string
}

// DefaultPolicy returns the sandbox policy applied when no sandbox: block
// exists in the context config.
func DefaultPolicy(p Paths, env []string) Policy {
	if env == nil {
		env = p.Env
	}
	return Policy{
		Guards:          guards.DefaultGuardNames(),
		CustomGuards:    guards.CustomGuardConfigs(),
		ProjectRoot:     p.ProjectRoot,
		MainWorktree:    p.MainWorktree,
		RuntimeDir:      p.RuntimeDir,
		TempDir:         p.TempDir,
		HomeDir:         p.HomeDir,
		Env:             env,
		Network:         NetworkOutbound,
		AllowSubprocess: true,
		CleanEnv:        false,
	}
}

// NewSandbox is provided per platform in darwin.go, linux.go, sandbox_other.go.

type noopSandbox struct{}

func (n *noopSandbox) Apply(_ *exec.Cmd, _ Policy, _ string) (ApplyResult, error) {
	return ApplyResult{}, nil
}

func (n *noopSandbox) GenerateProfile(_ Policy) (string, error) {
	return "Sandbox not available on this platform (no-op sandbox)", nil
}

func expandGlobs(patterns []string) []string {
	return seatbelt.ExpandGlobs(patterns)
}

// splitAroundDenied replaces each read-only grant that contains a denied
// path with grants for its entries minus the denied ones, recursing toward
// the denied path. Landlock has no deny rule, so leaving such a path out of
// the allow-list is the only way to block it. Entries created after launch
// in a split directory are not readable until the next launch.
// It also returns the directories that were split so Landlock can grant
// directory listing (AccessFSReadDir) on them without granting file reads
// to their denied children.
func splitAroundDenied(readable, denied []string, origin map[string]string) (grants, splitDirs []string) {
	deniedSet := make(map[string]bool, len(denied))
	for _, d := range denied {
		deniedSet[d] = true
	}
	seen := make(map[string]bool)
	visited := make(map[string]bool)
	emit := func(p string) {
		if !seen[p] {
			seen[p] = true
			grants = append(grants, p)
		}
	}
	var split func(rootGrant, grant string)
	split = func(rootGrant, grant string) {
		if isUnderDeniedTree(grant, deniedSet) {
			return
		}
		if !slices.ContainsFunc(denied, func(d string) bool { return isSameOrDescendant(d, grant) }) {
			emit(grant)
			return
		}
		if visited[grant] {
			return
		}
		visited[grant] = true
		entries, err := os.ReadDir(grant)
		if err != nil {
			// shortcut: unreadable dir keeps the whole grant (pre-split behaviour); the deny is then unenforced.
			emit(grant)
			return
		}
		splitDirs = append(splitDirs, grant)
		for _, e := range entries {
			child := filepath.Join(grant, e.Name())
			resolved := resolveSymlink(child)
			// Skip symlinks that resolve outside the original grant unless
			// covered by another readable grant; Landlock follows symlinks
			// when opening rule targets, so granting the link would widen
			// access to the out-of-tree target.
			if resolved != child && !isSameOrDescendant(resolved, rootGrant) && !pathCoveredBy(resolved, nil, readable) {
				continue
			}
			if isUnderDeniedTree(child, deniedSet) || isUnderDeniedTree(resolved, deniedSet) {
				continue
			}
			if _, ok := origin[resolved]; !ok {
				origin[resolved] = origin[grant]
			}
			split(rootGrant, resolved)
		}
	}
	for _, r := range readable {
		split(r, r)
	}
	return grants, splitDirs
}

func pathCoveredBy(p string, writable, readable []string) bool {
	for _, w := range writable {
		if isSameOrDescendant(p, w) {
			return true
		}
	}
	for _, r := range readable {
		if isSameOrDescendant(p, r) {
			return true
		}
	}
	return false
}

// ToSeatbeltContext projects the Policy onto a seatbelt.Context. It is the
// single owner of the Policy → Context mapping; both EvaluateGuards and the
// darwin profile generator route through it so that adding a Policy field
// is a one-line change in this method instead of a shotgun edit across
// sandbox.go and darwin.go.
func (p *Policy) ToSeatbeltContext() *seatbelt.Context {
	return &seatbelt.Context{
		HomeDir:             p.HomeDir,
		ProjectRoot:         p.ProjectRoot,
		MainWorktree:        p.MainWorktree,
		TempDir:             p.TempDir,
		RuntimeDir:          p.RuntimeDir,
		Env:                 p.Env,
		GOOS:                runtime.GOOS,
		Network:             string(p.Network),
		AllowPorts:          p.AllowPorts,
		DenyPorts:           p.DenyPorts,
		SSHPorts:            p.SSHPorts,
		ExtraDenied:         p.ExtraDenied,
		ExtraWritable:       p.ExtraWritable,
		ExtraReadable:       p.ExtraReadable,
		AllowSubprocess:     p.AllowSubprocess,
		ExtraAllow:          p.ExtraAllow,
		AllowedMultiplexers: p.AllowedMultiplexers,
		MuxDenied:           p.MuxDenied,
		AllowNixDaemon:      slices.Contains(p.Guards, "nix"),
		ReadOnlyWorkspace:   p.ReadOnlyWorkspace,
		ScratchDir:          p.ScratchDir,
		AllowUnixSockets:    p.AllowUnixSockets,
	}
}

// GrantedPathSet is the projection of a sandbox policy onto concrete filesystem paths.
// The deny-wins invariant is enforced: paths in Denied are always absent from
// Writable and Readable before paths reach the backend enforcer.
type GrantedPathSet struct {
	// Writable is the set of absolute paths the agent may read and write.
	Writable []string

	// Readable is the set of absolute paths the agent may read (but not write).
	Readable []string

	// ListableDirs holds read-only directories that were split around a nested
	// deny on Linux; Landlock grants directory-listing (AccessFSReadDir) on
	// them without granting file-read access to their denied children.
	ListableDirs []string

	// Denied is the set of absolute paths that are explicitly inaccessible,
	// regardless of any allow rule in Writable or Readable.
	Denied []string

	// WriteDenied is the set of absolute paths that are write-denied while
	// remaining readable (e.g., .aide.yaml, ~/.config/aide, ~/.local/share/aide).
	WriteDenied []string

	// OriginGuard maps each path to the guard name that produced the rule.
	// Used by aide sandbox show for annotated output.
	OriginGuard map[string]string
}

// DeriveGrantedPathSet computes the concrete path set for Linux enforcement
// by evaluating active guards and merging explicit policy fields.
//
// Design:
//   - Guard Protected paths → Denied (deny wins over any allow).
//   - Explicit policy.ExtraDenied → also Denied.
//   - policy.ProjectRoot, RuntimeDir, TempDir, ExtraWritable → Writable.
//   - Guard Writable paths (incl. the agent module's Linux grants routed
//     through EvaluateGuards) → Writable.
//   - policy.ExtraReadable → Readable.
//   - Guard Readable paths (first-class read-only grants) and guard Allowed
//     paths (deny-exceptions) → Readable.
//   - All paths are resolved via filepath.EvalSymlinks before use.
func DeriveGrantedPathSet(policy Policy) GrantedPathSet {
	origin := make(map[string]string)

	// Collect guard-protected (denied) paths. Use resolveSymlinkForDeny so
	// that resolution errors never silently drop a protected path — dropping
	// a deny entry could allow a later writable grant to bypass deny-wins.
	deniedSet := make(map[string]bool)
	writeDeniedSet := make(map[string]bool)
	optOutWriteDeniedSet := make(map[string]bool)
	guardResults := EvaluateGuards(&policy)
	for _, gr := range guardResults {
		for _, p := range gr.Protected {
			for _, candidate := range denyPathVariants(p) {
				deniedSet[candidate] = true
				if origin[candidate] == "" {
					origin[candidate] = gr.Name
				}
			}
		}
		for _, p := range gr.WriteProtected {
			for _, candidate := range denyPathVariants(p) {
				writeDeniedSet[candidate] = true
				if gr.Name != "aide-control" {
					optOutWriteDeniedSet[candidate] = true
				}
				if origin[candidate] == "" {
					origin[candidate] = gr.Name + ":write-denied"
				}
			}
		}
	}

	// Add explicit extra-denied paths from policy.
	for _, p := range policy.ExtraDenied {
		for _, expanded := range expandGlobs([]string{p}) {
			norm := normalizeGrantedPath(expanded)
			for _, candidate := range denyPathVariants(norm) {
				deniedSet[candidate] = true
				if origin[candidate] == "" {
					origin[candidate] = "config:extra_denied"
				}
			}
		}
	}

	// Collect readable paths from guards. Two structured sources feed the
	// read-only set:
	//   - Readable: first-class read-only grants (e.g. git-integration's
	//     ~/.gitconfig). These are dropped on Linux unless surfaced here,
	//     because the Seatbelt `file-read*` Rules they also emit are macOS-only.
	//   - Allowed: deny-exceptions (a path a guard would otherwise Protect but
	//     the user opted back in) — also readable under Landlock.
	readableExtra := make(map[string]bool)
	for _, gr := range guardResults {
		for _, p := range gr.Readable {
			resolved := resolveSymlink(p)
			readableExtra[resolved] = true
			if origin[resolved] == "" {
				origin[resolved] = gr.Name + ":readable"
			}
		}
		for _, p := range gr.Allowed {
			resolved := resolveSymlink(p)
			readableExtra[resolved] = true
			if origin[resolved] == "" {
				origin[resolved] = gr.Name + ":readable"
			}
		}
	}

	// Collect writable paths from guard Writable lists. The agent module's
	// Linux path grants flow through EvaluateGuards as a synthetic guard
	// result, so they land here via the same pipeline as any other
	// path-vouching evaluator — origin tracking, deny-wins, and conflict
	// detection all apply uniformly.
	writableExtra := make(map[string]bool)
	agentVouchedWritable := make(map[string]bool)
	agentName := ""
	if policy.AgentModule != nil {
		agentName = policy.AgentModule.Name()
	}
	for _, gr := range guardResults {
		for _, p := range gr.Writable {
			resolved := resolveSymlink(p)
			writableExtra[resolved] = true
			if agentName != "" && gr.Name == agentName {
				agentVouchedWritable[resolved] = true
			}
			if origin[resolved] == "" {
				origin[resolved] = gr.Name + ":writable"
			}
		}
	}
	for _, p := range policy.agentWritable {
		resolved := resolveSymlink(p)
		writableExtra[resolved] = true
		agentVouchedWritable[resolved] = true
		if origin[resolved] == "" {
			origin[resolved] = "agent:writable"
		}
	}

	// Build writable set: policy runtime paths + user config.
	writableSet := make(map[string]bool)
	readableSet := make(map[string]bool)
	runtimeWritable := []string{policy.RuntimeDir, policy.TempDir}
	if policy.ReadOnlyWorkspace {
		for _, p := range []string{policy.ProjectRoot, policy.MainWorktree} {
			if p == "" {
				continue
			}
			resolved := resolveSymlink(p)
			readableSet[resolved] = true
			if origin[resolved] == "" {
				origin[resolved] = "policy:readonly_workspace"
			}
		}
		if policy.HomeDir != "" {
			cacheDir := resolveSymlink(filepath.Join(policy.HomeDir, ".cache"))
			readableSet[cacheDir] = true
			if origin[cacheDir] == "" {
				origin[cacheDir] = "policy:readonly_cache"
			}
		}
	} else {
		runtimeWritable = append([]string{policy.ProjectRoot}, runtimeWritable...)
	}
	for _, p := range runtimeWritable {
		if p == "" {
			continue
		}
		resolved := resolveSymlink(p)
		writableSet[resolved] = true
		if origin[resolved] == "" {
			origin[resolved] = "policy:runtime"
		}
	}
	for _, expanded := range expandGlobs(policy.ExtraWritable) {
		resolved := resolveSymlink(normalizeGrantedPath(expanded))
		writableSet[resolved] = true
		if origin[resolved] == "" {
			origin[resolved] = "config:extra_writable"
		}
	}
	for p := range writableExtra {
		writableSet[p] = true
	}

	// Aide's own state dirs (~/.config/aide, ~/.local/share/aide,
	// ~/.cache/aide) are intentionally NOT added to the readable set.
	// Granting subtree read on ~/.config/aide would also expose
	// ~/.config/aide/secrets/*.enc.yaml — Landlock has no deny rules and
	// the exact-match deny-wins below cannot withdraw access from inside
	// a parent allow. Agent modules that need specific subdirs (e.g.
	// Claude's ~/.config/aide/claude redirect) declare them through
	// GuardResult.Writable / Readable so each grant is auditable in
	// OriginGuard and bounded to the dir the agent actually needs.
	for _, expanded := range expandGlobs(policy.ExtraReadable) {
		resolved := resolveSymlink(normalizeGrantedPath(expanded))
		readableSet[resolved] = true
		if origin[resolved] == "" {
			origin[resolved] = "config:extra_readable"
		}
	}
	for p := range readableExtra {
		readableSet[p] = true
	}

	// Build scratch-exempted deny set: when policy.ScratchDir is a strict
	// descendant of ~/.local/run/aide, exempt policy.ScratchDir (and subpaths
	// like <scratch>/tmp) ONLY from aide-control's ~/.local/run/aide parent
	// deny — never from never_allow or ExtraDenied.
	scratchResolved, runDirVariants := verifiedScratchExemption(policy)
	isDeniedFor := func(p string) bool {
		if !isUnderDeniedTree(p, deniedSet) {
			return false
		}
		if scratchResolved == "" || !isSameOrDescendant(p, scratchResolved) {
			return true
		}
		// Check whether any non-runDir denied entry covers p.
		for d := range deniedSet {
			if runDirVariants[d] {
				continue
			}
			if isSameOrDescendant(p, d) {
				return true
			}
		}
		return false
	}

	// Apply deny-wins: remove any path that is exactly denied or resides
	// inside a denied directory subtree (prefix match with separator boundary).
	for w := range writableSet {
		if isDeniedFor(w) {
			delete(writableSet, w)
			continue
		}
		// aide-control's WriteProtected dirs (~/.config/aide, ~/.local/share/aide)
		// allow agent-vouched writable subdirs (such as ~/.config/aide/claude).
		// Read-only opt-outs from other guards must stay read-only even for
		// agent-vouched children so bubblewrap matches macOS Seatbelt.
		if writeDeniedSet[w] || isUnderDeniedTree(w, optOutWriteDeniedSet) || (isUnderDeniedTree(w, writeDeniedSet) && !agentVouchedWritable[w]) {
			delete(writableSet, w)
		}
	}
	for r := range readableSet {
		if isDeniedFor(r) || writableSet[r] {
			delete(readableSet, r)
		}
	}

	return GrantedPathSet{
		Writable:    sortedKeys(writableSet),
		Readable:    sortedKeys(readableSet),
		Denied:      sortedKeys(deniedSet),
		WriteDenied: sortedKeys(writeDeniedSet),
		OriginGuard: origin,
	}
}

// verifiedScratchExemption returns the resolved ScratchDir and ~/.local/run/aide
// deny-path variants only when ScratchDir is a strict descendant of
// ~/.local/run/aide AND no explicit ExtraDenied or NeverAllow entry covers
// ScratchDir (so never_allow and user denies always remain the final ceiling).
func verifiedScratchExemption(policy Policy) (string, map[string]bool) {
	if policy.ScratchDir == "" || policy.HomeDir == "" {
		return "", nil
	}
	runDirVariants := make(map[string]bool)
	for _, v := range denyPathVariants(filepath.Join(policy.HomeDir, ".local", "run", "aide")) {
		runDirVariants[v] = true
	}
	scratchResolved := resolveSymlink(policy.ScratchDir)
	isDescendant := false
	for rv := range runDirVariants {
		if scratchResolved != rv && isSameOrDescendant(scratchResolved, rv) {
			isDescendant = true
			break
		}
	}
	if !isDescendant {
		return "", nil
	}
	// Never exempt ScratchDir if an explicit ExtraDenied or NeverAllow rule covers it.
	for _, raw := range append(append([]string(nil), policy.ExtraDenied...), policy.NeverAllow...) {
		for _, v := range denyPathVariants(raw) {
			if isSameOrDescendant(scratchResolved, v) {
				return "", nil
			}
		}
	}
	return scratchResolved, runDirVariants
}

// resolveSymlink wraps filepath.EvalSymlinks and never drops the path on
// error: on any EvalSymlinks failure (ENOENT, EACCES on a parent component,
// ELOOP on a circular chain) the cleaned input is returned. Silently dropping
// would remove a guard-vouched grant from the Landlock allow-list and surface
// later as a bare EACCES at runtime with no diagnostic. The kernel resolves
// symlinks at access time anyway, so passing the unresolved form when
// resolution fails is no less safe than the resolved form when it succeeds.
//
// resolveSymlinkForDeny exists as a separate alias for protected paths: both
// helpers now share the same fallback semantics, but the deny-side name
// documents intent at the call site (a silent drop on the deny side would
// also remove a security constraint).
func resolveSymlink(p string) string {
	resolved, err := filepath.EvalSymlinks(p)
	if err != nil {
		return filepath.Clean(p)
	}
	return resolved
}

// resolveSymlinkForDeny is an intent-named alias of resolveSymlink for
// inclusion in the denied (Protected) set. Dropping a deny entry could let a
// subsequently-added writable rule grant access to a protected location, so
// the conservative "always return a cleaned path" behaviour is mandatory
// here — but it is also what resolveSymlink does, so the two functions share
// a body.
func resolveSymlinkForDeny(p string) string {
	return resolveSymlink(p)
}

// denyPathVariants returns the cleaned path, the parent-resolved path (without
// following a leaf symlink), and the symlink-resolved target so deny rules cover
// both a symlink itself (e.g. <projectRoot>/.aide.yaml) and its target.
func denyPathVariants(p string) []string {
	if p == "" {
		return nil
	}
	clean := filepath.Clean(p)
	variants := []string{clean}
	if clean != string(filepath.Separator) {
		parentResolved := filepath.Join(seatbelt.ResolveNearest(filepath.Dir(clean)), filepath.Base(clean))
		if !slices.Contains(variants, parentResolved) {
			variants = append(variants, parentResolved)
		}
	}
	resolved := resolveSymlinkForDeny(clean)
	if !slices.Contains(variants, resolved) {
		variants = append(variants, resolved)
	}
	return variants
}

func isSameOrDescendant(p, ancestor string) bool {
	if p == ancestor {
		return true
	}
	if ancestor == "/" {
		return strings.HasPrefix(p, "/")
	}
	return strings.HasPrefix(p, strings.TrimSuffix(ancestor, "/")+"/")
}

// checkWritableNeverAllowOverlap rejects Landlock policies where a writable
// grant (ProjectRoot, RuntimeDir, ExtraWritable, or guard/agent Writable) is
// an ancestor of (or equal to) a never_allow, ExtraDenied, or aide control/
// secrets protected path. Landlock has no deny rules, so granting RW access
// on an enclosing directory would expose protected paths inside it. Legitimate
// ProjectRoot grants containing project-secrets (.env, .git/hooks) or
// WriteDenied (.aide.yaml) are unaffected unless ProjectRoot itself encloses
// a never_allow or denied path.
func checkWritableNeverAllowOverlap(policy Policy, gps GrantedPathSet) error {
	gpsWritable := make(map[string]bool, len(gps.Writable))
	for _, w := range gps.Writable {
		gpsWritable[w] = true
	}

	var writableGrants []string
	seenW := make(map[string]bool)
	addWritable := func(raw string) {
		if raw == "" {
			return
		}
		norm := normalizeGrantedPath(raw)
		if strings.HasPrefix(norm, "~") {
			norm = seatbelt.ExpandHome(norm, policy.HomeDir)
		}
		resolved := resolveSymlink(norm)
		if !gpsWritable[resolved] {
			return
		}
		for _, w := range []string{resolved, seatbelt.ResolveNearest(norm)} {
			if w != "" && !seenW[w] {
				seenW[w] = true
				writableGrants = append(writableGrants, w)
			}
		}
	}
	addWritable(policy.ProjectRoot)
	addWritable(policy.RuntimeDir)
	// Include Policy.TempDir unless HomeDir itself lives inside TempDir (e.g.
	// Go tests using t.TempDir() on Linux where os.TempDir() is "/tmp" and
	// HomeDir is "/tmp/Test.../001"). On real hosts (HomeDir=/home/user,
	// TempDir=/tmp or TMPDIR=~/tmp), TempDir does not enclose HomeDir so any
	// never_allow/denied path inside TempDir still fails closed.
	if policy.TempDir != "" {
		normHome := resolveSymlink(normalizeGrantedPath(policy.HomeDir))
		normTmp := resolveSymlink(normalizeGrantedPath(policy.TempDir))
		if normHome == "" || normTmp == "" || !isSameOrDescendant(normHome, normTmp) {
			addWritable(policy.TempDir)
		}
	}
	for _, expanded := range expandGlobs(policy.ExtraWritable) {
		addWritable(expanded)
	}
	for _, w := range gps.Writable {
		if strings.HasSuffix(gps.OriginGuard[w], ":writable") && !seenW[w] {
			seenW[w] = true
			writableGrants = append(writableGrants, w)
		}
	}
	if len(writableGrants) == 0 {
		return nil
	}

	var deniedTargets []string
	seenD := make(map[string]bool)
	addDeniedPath := func(raw string) {
		if raw == "" {
			return
		}
		if strings.HasPrefix(raw, "~") {
			raw = seatbelt.ExpandHome(raw, policy.HomeDir)
		}
		if isGlobPattern(raw) {
			for _, m := range expandGlobs([]string{raw}) {
				norm := normalizeGrantedPath(m)
				for _, v := range denyPathVariants(norm) {
					if v != "" && !seenD[v] {
						seenD[v] = true
						deniedTargets = append(deniedTargets, v)
					}
				}
			}
			prefix := raw[:strings.IndexAny(raw, "*?[{")]
			if base := filepath.Dir(prefix + "_"); base != "" && base != "." {
				for _, v := range denyPathVariants(base) {
					if v != "" && !seenD[v] {
						seenD[v] = true
						deniedTargets = append(deniedTargets, v)
					}
				}
			}
			return
		}
		norm := normalizeGrantedPath(raw)
		for _, v := range denyPathVariants(norm) {
			if v != "" && !seenD[v] {
				seenD[v] = true
				deniedTargets = append(deniedTargets, v)
			}
		}
	}
	for _, p := range policy.NeverAllow {
		addDeniedPath(p)
	}
	for _, p := range policy.ExtraDenied {
		addDeniedPath(p)
	}
	for _, d := range gps.Denied {
		origin := gps.OriginGuard[d]
		if origin == "config:extra_denied" || origin == "aide-control" || origin == "aide-secrets" {
			if !seenD[d] {
				seenD[d] = true
				deniedTargets = append(deniedTargets, d)
			}
		}
	}

	sort.Strings(writableGrants)
	sort.Strings(deniedTargets)
	for _, w := range writableGrants {
		for _, d := range deniedTargets {
			if isSameOrDescendant(d, w) {
				return fmt.Errorf("sandbox: Landlock cannot enforce never_allow/denied path %q inside writable grant %q; narrow the writable path or ProjectRoot", d, w)
			}
		}
	}
	return nil
}

// isUnderDeniedTree reports whether p is exactly in the denied set, or is a
// descendant of a denied directory (prefix match terminated by a separator).
// This ensures deny-wins applies to the entire subtree of a denied path, not
// just the exact path, preventing a subtree allow from bypassing a point deny.
func isUnderDeniedTree(p string, denied map[string]bool) bool {
	if denied[p] {
		return true
	}
	for d := range denied {
		if isSameOrDescendant(p, d) {
			return true
		}
	}
	return false
}

func sortedKeys(m map[string]bool) []string {
	if len(m) == 0 {
		return nil
	}
	result := make([]string, 0, len(m))
	for k := range m {
		result = append(result, k)
	}
	sort.Strings(result)
	return result
}

type guardCatalog struct {
	all    []seatbelt.Guard
	byName map[string]seatbelt.Guard
}

func newGuardCatalog(useGlobal bool, customDefs map[string]guards.CustomGuardConfig) guardCatalog {
	var all []seatbelt.Guard
	if useGlobal {
		all = guards.AllGuards()
	} else {
		all = builtinGuardsSnapshot()
		for _, name := range slices.Sorted(maps.Keys(customDefs)) {
			all = append(all, guards.NewCustomGuard(name, customDefs[name]))
		}
	}
	byName := make(map[string]seatbelt.Guard, len(all))
	for _, g := range all {
		byName[g.Name()] = g
	}
	return guardCatalog{all: all, byName: byName}
}

var customGuardType = reflect.TypeOf(guards.NewCustomGuard("", guards.CustomGuardConfig{}))

// builtinGuardsSnapshot returns only the built-in seatbelt guards, excluding
// any custom guards registered in the process-global registry.
func builtinGuardsSnapshot() []seatbelt.Guard {
	all := guards.AllGuards()
	out := make([]seatbelt.Guard, 0, len(all))
	for _, g := range all {
		if reflect.TypeOf(g) == customGuardType {
			continue
		}
		out = append(out, g)
	}
	return out
}

func (c guardCatalog) lookup(name string) (seatbelt.Guard, bool) {
	g, ok := c.byName[name]
	return g, ok
}

func (c guardCatalog) alwaysNames() []string {
	var names []string
	for _, g := range c.all {
		if g.Type() == "always" {
			names = append(names, g.Name())
		}
	}
	return names
}

func (c guardCatalog) defaultNames() []string {
	var names []string
	for _, g := range c.all {
		if g.Type() == "always" || g.Type() == "default" {
			names = append(names, g.Name())
		}
	}
	return names
}

func (c guardCatalog) expandName(name string) []string {
	switch name {
	case guards.RetiredGuardGitRemote:
		return nil
	case "all-default":
		var names []string
		for _, g := range c.all {
			if g.Type() == "default" {
				names = append(names, g.Name())
			}
		}
		return names
	default:
		return []string{name}
	}
}

func (c guardCatalog) resolveActive(names []string) []seatbelt.Guard {
	buckets := make([][]seatbelt.Guard, 4)
	seen := make(map[string]bool, len(names))
	for _, name := range names {
		if seen[name] {
			continue
		}
		g, ok := c.byName[name]
		if !ok {
			continue
		}
		seen[name] = true
		idx := 3
		switch g.Type() {
		case "always":
			idx = 0
		case "default":
			idx = 1
		case "opt-in":
			idx = 2
		}
		buckets[idx] = append(buckets[idx], g)
	}
	var out []seatbelt.Guard
	for _, bucket := range buckets {
		out = append(out, bucket...)
	}
	return out
}

// EvaluateGuards runs all guards from the policy and returns their diagnostics
// without rendering a full profile. Used by the banner layer to show guard status.
func EvaluateGuards(policy *Policy) []seatbelt.GuardResult {
	if policy != nil && len(policy.CustomGuards) > 0 {
		return evaluateGuards(policy, newGuardCatalog(false, policy.CustomGuards))
	}
	return evaluateGuards(policy, newGuardCatalog(true, nil))
}

// DefaultGuardsWithCustom returns the built-in always/default guard names plus
// any custom guards in customDefs with type "always" or "default", without
// reading or mutating the process-global guard registry.
func DefaultGuardsWithCustom(customDefs map[string]guards.CustomGuardConfig) []string {
	return newGuardCatalog(false, customDefs).defaultNames()
}

// EvaluateGuardsWithCustomGuards runs all guards from policy against built-in
// guards plus customDefs without reading from or mutating the process-global
// custom guard registry.
func EvaluateGuardsWithCustomGuards(policy *Policy, customDefs map[string]guards.CustomGuardConfig) []seatbelt.GuardResult {
	return evaluateGuards(policy, newGuardCatalog(false, customDefs))
}

func evaluateGuards(policy *Policy, catalog guardCatalog) []seatbelt.GuardResult {
	if policy == nil {
		return nil
	}
	activeGuards := catalog.resolveActive(policy.Guards)

	ctx := policy.ToSeatbeltContext()

	var results []seatbelt.GuardResult
	for _, g := range activeGuards {
		result := g.Rules(ctx)
		result.Name = g.Name()
		results = append(results, result)
	}
	if policy.AgentModule != nil {
		result := policy.AgentModule.Rules(ctx)
		result.Name = policy.AgentModule.Name()
		results = append(results, result)
	}
	return results
}

// AvailableGuardNames returns opt-in guard names not included in the active list.
func AvailableGuardNames(activeNames []string) []string {
	active := make(map[string]bool)
	for _, n := range activeNames {
		active[n] = true
	}
	var available []string
	for _, g := range guards.AllGuards() {
		if g.Type() == "opt-in" && !active[g.Name()] {
			available = append(available, g.Name())
		}
	}
	return available
}

// normalizeGrantedPath strips any trailing /** subtree suffix so path
// comparisons operate on the underlying base directory.
func normalizeGrantedPath(p string) string {
	if base, ok := seatbelt.SplitSubtreePath(p); ok {
		return base
	}
	return p
}

// filterEnv applies CleanEnv filtering (POSIX essentials, non-denied EnvAllow,
// non-credential AgentModule keys, and ExplicitEnv) regardless of policy.CleanEnv.
// Callers honoring policy.CleanEnv should call FilterEnv.
func filterEnv(env []string, policy Policy) []string {
	policy.CleanEnv = true
	return FilterEnv(env, policy)
}

// FilterEnv applies CleanEnv and EnvDeny filtering to env.
//   - Keys in Policy.ExplicitEnv survive both CleanEnv and EnvDeny (except
//     protocol secrets like OSC7577_TOKEN).
//   - AgentModule env keys survive CleanEnv and EnvDeny unless matched by
//     envscrub.Credentials().
//   - Under CleanEnv=true, inherited vars survive only if essential (and not
//     matched by envscrub.Credentials()) or matched by Policy.EnvAllow
//     (supporting PREFIX_*), provided they are not matched by Policy.EnvDeny
//     or envscrub.Credentials().Permit(Policy.EnvAllow...). Within the same
//     tier, EnvDeny beats EnvAllow.
//   - Under CleanEnv=false, inherited vars matching Policy.EnvDeny are still
//     stripped while other vars remain untouched.
func FilterEnv(env []string, policy Policy) []string {
	essential := map[string]bool{
		"PATH": true, "HOME": true, "USER": true,
		"SHELL": true, "TERM": true, "LANG": true,
		"TMPDIR": true, "XDG_RUNTIME_DIR": true, "XDG_CONFIG_HOME": true,
	}
	agentSet := make(map[string]bool)
	for _, k := range agentEnvKeys(policy) {
		agentSet[k] = true
	}
	explicitSet := make(map[string]bool, len(policy.ExplicitEnv))
	for _, k := range policy.ExplicitEnv {
		if k != "" {
			explicitSet[k] = true
		}
	}
	credentials := envscrub.Credentials()
	permittedCredentials := credentials.Pin(envscrub.ConfigDirRedirects()...).Permit(policy.EnvAllow...)
	filtered := make([]string, 0, len(env))
	for _, e := range env {
		k := strings.SplitN(e, "=", 2)[0]
		if explicitSet[k] {
			if !envscrub.IsProtocolSecretName(k) {
				filtered = append(filtered, e)
			}
			continue
		}
		if envscrub.MatchAnyEnvPattern(policy.EnvDeny, k) && !agentSet[k] {
			continue
		}
		if !policy.CleanEnv {
			filtered = append(filtered, e)
			continue
		}
		if agentSet[k] {
			if !credentials.Matches(k) {
				filtered = append(filtered, e)
			}
			continue
		}
		if (essential[k] && !credentials.Matches(k)) ||
			(envscrub.MatchAnyEnvPattern(policy.EnvAllow, k) && !permittedCredentials.Matches(k)) {
			filtered = append(filtered, e)
		}
	}
	return filtered
}

// agentEnvKeys returns the env keys the policy's AgentModule wants present
// in the agent process. Returns nil when the module implements neither
// seatbelt.EnvKeyProvider nor seatbelt.EnvProvider (e.g. agents with no
// env-redirect needs).
//
// Key discovery prefers seatbelt.EnvKeyProvider (side-effect-free) over
// probing AgentEnv with a nil-env context. Probing AgentEnv bypasses the
// "user already set this key" guard and may trigger filesystem side effects
// (e.g. os.MkdirAll in claude_linux.go). If that fails, AgentEnv returns nil,
// making the key invisible to filterEnv — a user-set CLAUDE_CONFIG_DIR would
// then be silently stripped in CleanEnv mode.
func agentEnvKeys(policy Policy) []string {
	if policy.AgentModule == nil {
		return nil
	}

	ctx := policy.ToSeatbeltContext()

	// Prefer the side-effect-free EnvKeyProvider when available.
	if keyProvider, ok := policy.AgentModule.(seatbelt.EnvKeyProvider); ok {
		keys := keyProvider.AgentEnvKeys(ctx)
		sort.Strings(keys)
		return keys
	}

	// Fallback: probe AgentEnv with Env=nil to force the module to reveal its
	// keys regardless of any user-set override. This path exists for modules
	// that have not yet implemented EnvKeyProvider; it may have side effects.
	provider, ok := policy.AgentModule.(seatbelt.EnvProvider)
	if !ok {
		return nil
	}
	probe := policy.ToSeatbeltContext()
	probe.Env = nil
	envMap := provider.AgentEnv(probe)
	if len(envMap) == 0 {
		return nil
	}
	keys := make([]string, 0, len(envMap))
	for k := range envMap {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}
