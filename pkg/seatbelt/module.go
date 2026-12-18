package seatbelt

import (
	"fmt"
	"path/filepath"
	"strings"
)

//go:generate mockgen -destination=mocks/mock_module.go -package=mocks github.com/jskswamy/aide/pkg/seatbelt Module,Guard

// Module contributes Seatbelt rules to a profile.
type Module interface {
	// Name returns a human-readable name for section comments.
	Name() string
	// Rules returns the Seatbelt rules this module contributes.
	Rules(ctx *Context) GuardResult
}

// Guard is a Module with metadata for the guard system.
type Guard interface {
	Module
	// Type returns the guard type: "always", "default", or "opt-in".
	Type() string
	// Description returns a human-readable description shown in CLI output.
	Description() string
}

// EnvProvider lets a module inject environment variables into the agent's
// process. The launcher applies these after merging the user's configured
// env, so module-supplied values override the user — this is intentional
// for sandboxing concerns (e.g. redirecting an agent's config dir to a
// sandbox-controlled location so the agent can't escape to $HOME). A
// module that wants to defer to the user's existing env var should return
// nil for that key by checking ctx.EnvLookup first.
//
// Contract: AgentEnv MUST be safe to call with ctx.Env == nil. The
// sandbox key-discovery probe (agentEnvKeys) calls AgentEnv with a
// synthetic context whose Env is nil but whose HomeDir is the real home
// directory. An implementation that guards side effects only with
// ctx.HomeDir == "" will still execute filesystem operations (e.g.
// os.MkdirAll) during the probe. To avoid this, either:
//   - implement EnvKeyProvider as well (preferred: side-effect-free key
//     listing; the probe never calls AgentEnv for such modules), or
//   - guard side effects with both ctx.HomeDir == "" AND ctx.Env == nil.
type EnvProvider interface {
	AgentEnv(ctx *Context) map[string]string
}

// EnvKeyProvider is an optional extension to EnvProvider that returns the
// set of environment variable keys a module may inject, without performing
// any side effects (no filesystem operations). filterEnv/agentEnvKeys
// checks for this interface first so that key discovery never triggers
// MkdirAll or other side-effect-bearing calls inside AgentEnv.
type EnvKeyProvider interface {
	AgentEnvKeys(ctx *Context) []string
}

// GuardResult holds rules and diagnostics from a guard evaluation.
//
// The Linux Landlock backend enforces from the structured path fields below
// (the macOS Seatbelt backend renders from Rules instead). Readable and
// Writable are first-class grants for paths the agent must read (e.g.
// ~/.gitconfig) or read+write. Readable is NOT the same as Allowed: Allowed
// merely exempts a path from this guard's own deny, whereas Readable
// positively grants read access. A guard that grants read-only access via a
// Seatbelt file-read* rule MUST also list those paths in Readable, or they
// are silently dropped under Landlock (Seatbelt s-expressions are not parsed
// by the Linux backend).
type GuardResult struct {
	Name           string // guard name, set by the profile builder from Module.Name()
	Rules          []Rule
	Protected      []string   // paths being denied (read+write)
	WriteProtected []string   // paths being write-denied (still readable)
	Allowed        []string   // paths exempted from this guard's deny (opt-outs)
	Writable       []string   // paths the agent may read and write
	Readable       []string   // paths the agent may read (but not write)
	Skipped        []string   // "~/.config/op not found" etc.
	Overrides      []Override // env var overrides detected
	Hints          []string   // user-facing suggestions (e.g. "enable 'ssh' capability for SSH push")
}

// Override records when an env var changed a guard's default path.
type Override struct {
	EnvVar      string // e.g. "KUBECONFIG"
	Value       string // e.g. "/custom/kubeconfig"
	DefaultPath string // e.g. "~/.kube/config"
}

// Context provides runtime information to modules.
type Context struct {
	HomeDir      string
	ProjectRoot  string
	MainWorktree string // main worktree root when running inside a linked git worktree
	TempDir      string
	RuntimeDir   string
	Env          []string // for env var overrides (AWS_CONFIG_FILE, KUBECONFIG, etc.)
	GOOS         string   // for OS-specific paths ("darwin", "linux")

	// Fields consumed by specific always-guards
	Network             string   // consumed by network guard: "outbound", "none", "unrestricted", or ""
	AllowPorts          []int    // consumed by network guard
	DenyPorts           []int    // consumed by network guard
	SSHPorts            []int    // consumed by ssh guard (from capabilities.ssh.ports)
	ExtraDenied         []string // consumed by filesystem guard (user-configured denied: paths)
	ExtraWritable       []string // consumed by filesystem guard (user-configured writable paths)
	ExtraReadable       []string // consumed by filesystem guard (user-configured readable paths)
	AllowSubprocess     bool     // consumed by system-runtime guard
	ExtraAllow          []string // non-filesystem operations to allow (e.g. "mach-lookup", "iokit-open")
	AllowedMultiplexers []string // multiplexer names opted-in via capabilities (e.g. "rex", "tmux")
	MuxDenied           []string // pre-scrub custom multiplexer socket paths denied by multiplexer guard
	AllowNixDaemon      bool     // consumed by nix-toolchain guard (true when opt-in "nix" guard is active)
	ReadOnlyWorkspace   bool     // when true, workspace/caches/node/keychain/git-signing are downgraded to read-only
	ScratchDir          string   // private per-query scratch dir under ~/.local/run/aide exempted from aide-control deny
	AllowUnixSockets    []string // unix socket paths allowed for outbound connect (e.g. <scratch>/s)
}

// HomePath returns homeDir joined with a relative path.
func (c *Context) HomePath(rel string) string {
	return filepath.Join(c.HomeDir, rel)
}

// EnvLookup searches ctx.Env for a KEY=VALUE entry and returns the value.
// Returns ("", false) if not found. Guards use this instead of os.Getenv().
func (c *Context) EnvLookup(key string) (string, bool) {
	prefix := key + "="
	for _, e := range c.Env {
		if strings.HasPrefix(e, prefix) {
			return e[len(prefix):], true
		}
	}
	return "", false
}

// Validate checks that required Context fields are set.
// Returns a ValidationResult with errors for missing required fields.
func (c *Context) Validate() *ValidationResult {
	r := &ValidationResult{}
	if c.HomeDir == "" {
		r.AddError("context: HomeDir is required for guard path resolution")
	}
	if c.GOOS == "" {
		r.AddError("context: GOOS is required for OS-aware guards")
	}
	return r
}

// RuleIntent determines a rule's position in the rendered profile.
// The renderer stable-sorts rules by intent: allows first, then denies.
// Seatbelt uses deny-wins-over-allow semantics — deny rules always
// take precedence regardless of position. The sort order is for
// readability only.
type RuleIntent int

// RuleIntent values determine rendering order.
const (
	// Allow is for broad infrastructure + directory allows.
	Allow RuleIntent = 100
	// Deny is for narrow specific-file/path denials.
	Deny RuleIntent = 200
)

// Rule represents a Seatbelt rule or comment block.
type Rule struct {
	intent  RuleIntent
	comment string
	lines   string
}

// AllowRule creates a rule with Allow intent.
func AllowRule(text string) Rule { return Rule{intent: Allow, lines: text} }

// DenyRule creates a rule with Deny intent.
func DenyRule(text string) Rule { return Rule{intent: Deny, lines: text} }

var commentSanitizer = strings.NewReplacer("\r\n", " ", "\r", " ", "\n", " ", "\x00", "")

func sanitizeComment(s string) string {
	return commentSanitizer.Replace(s)
}

// SectionAllow creates a section header comment with Allow intent.
func SectionAllow(name string) Rule {
	return Rule{intent: Allow, comment: "--- " + sanitizeComment(name) + " ---"}
}

// SectionDeny creates a section header comment with Deny intent.
func SectionDeny(name string) Rule {
	return Rule{intent: Deny, comment: "--- " + sanitizeComment(name) + " ---"}
}

// Intent returns the rule's intent, which determines sort order in the rendered profile.
func (r Rule) Intent() RuleIntent {
	return r.intent
}

// String returns the rendered text of a single rule.
func (r Rule) String() string {
	var b strings.Builder
	if r.comment != "" {
		fmt.Fprintf(&b, ";; %s\n", sanitizeComment(r.comment))
	}
	if r.lines != "" {
		b.WriteString(r.lines)
	}
	return b.String()
}
