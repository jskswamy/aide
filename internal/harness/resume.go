package harness

import (
	"bufio"
	"cmp"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/jskswamy/aide/pkg/conversation"
)

// CaptureMode documents how aide discovers or tracks a harness's native session ID.
type CaptureMode string

const (
	// CaptureNone indicates the harness is not launchable.
	CaptureNone CaptureMode = ""
	// CaptureSeededHook seeds the ID via CLI flags and updates via hook.
	CaptureSeededHook CaptureMode = "seeded+hook"
	// CaptureSeededTap seeds the ID via CLI flags and observes OSC 7577 / session files.
	CaptureSeededTap CaptureMode = "seeded+tap"
	// CaptureHookScan discovers the ID via hook output or session directory scan.
	CaptureHookScan CaptureMode = "hook+scan"
	// CaptureDirScan discovers the ID via post-launch session directory scan.
	CaptureDirScan CaptureMode = "dir-scan"
	// CaptureTap observes child OSC 7577 reports when emitted.
	CaptureTap CaptureMode = "tap"
	// CaptureFallback relies on continue flags unless a session ID is given on CLI.
	CaptureFallback CaptureMode = "fallback"
)

// ResumeSpec describes how a harness seeds, resumes, cleans args for,
// and discovers its native session ID.
type ResumeSpec struct {
	CaptureMode CaptureMode
	// PreserveShortC keeps -c as a value-taking flag (e.g. codex -c/--config)
	// rather than stripping -c as shorthand for --continue.
	PreserveShortC bool

	overrideBoolFlags       map[string]bool
	extraValueFlags         map[string]bool
	extraConflictValueFlags map[string]bool

	launchSeedArgs func(sessionID string) []string
	resumeIDArgs   func(id string) []string
	continueArgs   func() []string
	discover       func(ctx context.Context, env map[string]string, since time.Time) (string, error)
	snapshot       func(ctx context.Context, env map[string]string) []string
	trackProcess   func(ctx context.Context, env map[string]string, pid int, since time.Time) string
}

// LaunchSeedArgs returns CLI arguments to seed a fresh session with sessionID,
// or nil if the harness does not support seeding or sessionID is empty.
func (r ResumeSpec) LaunchSeedArgs(sessionID string) []string {
	if sessionID == "" || r.launchSeedArgs == nil {
		return nil
	}
	return r.launchSeedArgs(sessionID)
}

// ResumeIDArgs returns CLI arguments to resume a specific native session ID,
// or nil if the harness does not support exact-ID resume or id is empty.
func (r ResumeSpec) ResumeIDArgs(id string) []string {
	if id == "" || r.resumeIDArgs == nil {
		return nil
	}
	return r.resumeIDArgs(id)
}

// ContinueArgs returns CLI arguments to continue the most recent conversation
// in the current working directory.
func (r ResumeSpec) ContinueArgs() []string {
	if r.continueArgs == nil {
		return nil
	}
	return r.continueArgs()
}

// DiscoverSessionID attempts to discover a harness-native session ID created
// or updated at or after since.
func (r ResumeSpec) DiscoverSessionID(ctx context.Context, env map[string]string, since time.Time) (string, error) {
	if ctx != nil && ctx.Err() != nil {
		return "", ctx.Err()
	}
	if r.discover == nil {
		return "", nil
	}
	return r.discover(ctx, env, since)
}

// SnapshotSessionIDs lists harness-native session IDs already present on disk
// prior to launching a fresh generation so directory-based discovery cannot
// later claim an older concurrent run's conversation.
func (r ResumeSpec) SnapshotSessionIDs(ctx context.Context, env map[string]string) []string {
	if (ctx != nil && ctx.Err() != nil) || r.snapshot == nil {
		return nil
	}
	return r.snapshot(ctx, env)
}

// HasDirDiscovery reports whether this harness relies on directory scanning to
// discover its native session ID. When true and no unambiguous session ID was
// captured, restart/resume must not fall back to generic ContinueArgs (such as
// --last or --resume latest) that could attach to another concurrent session.
func (r ResumeSpec) HasDirDiscovery() bool {
	return r.snapshot != nil
}

// HasProcessTracking reports whether this harness supports live PID-bound
// session ID tracking (safe to update an already-populated HarnessSessionID
// when the user switches conversations via /resume inside the running process).
func (r ResumeSpec) HasProcessTracking() bool {
	return r.trackProcess != nil
}

// TrackProcessSessionID returns the active harness-native session ID owned by
// the specific child process pid started at since, or "" if unavailable.
func (r ResumeSpec) TrackProcessSessionID(ctx context.Context, env map[string]string, pid int, since time.Time) string {
	if (ctx != nil && ctx.Err() != nil) || r.trackProcess == nil || pid <= 0 {
		return ""
	}
	return r.trackProcess(ctx, env, pid, since)
}

var preserveValueFlags = map[string]bool{
	"--model":                              true,
	"-m":                                   true,
	"--effort":                             true,
	"--provider":                           true,
	"--config":                             true,
	"--agent":                              true,
	"--agents":                             true,
	"--permission-mode":                    true,
	"--permission-prompts":                 true,
	"--system-prompt":                      true,
	"--system-prompt-file":                 true,
	"--system-prompt-snapshot":             true,
	"--append-system-prompt":               true,
	"--append-system-prompt-file":          true,
	"--allowedTools":                       true,
	"--allowed-tools":                      true,
	"--allowed-mcp-server-names":           true,
	"--disallowedTools":                    true,
	"--disallowed-tools":                   true,
	"--tools":                              true,
	"-t":                                   true,
	"--exclude-tools":                      true,
	"-xt":                                  true,
	"--allow-tool":                         true,
	"--deny-tool":                          true,
	"--max-turns":                          true,
	"--max-budget-usd":                     true,
	"--add-dir":                            true,
	"--mcp-config":                         true,
	"--settings":                           true,
	"--settings-file":                      true,
	"--setting-sources":                    true,
	"--output-format":                      true,
	"--input-format":                       true,
	"--fallback-model":                     true,
	"--server":                             true,
	"--variant":                            true,
	"--profile":                            true,
	"--context":                            true,
	"--gateway":                            true,
	"--credential":                         true,
	"--ask-for-approval":                   true,
	"--approval-mode":                      true,
	"--sandbox":                            true,
	"--cd":                                 true,
	"--image":                              true,
	"--enable":                             true,
	"--disable":                            true,
	"--remote":                             true,
	"--remote-auth-token-env":              true,
	"--remote-control-session-name-prefix": true,
	"--local-provider":                     true,
	"--name":                               true,
	"-n":                                   true,
	"--autocompact":                        true,
	"--betas":                              true,
	"--debug-file":                         true,
	"--environment":                        true,
	"--file":                               true,
	"--read":                               true,
	"--editor-model":                       true,
	"--weak-model":                         true,
	"--edit-format":                        true,
	"--chat-mode":                          true,
	"--reasoning-effort":                   true,
	"--thinking-tokens":                    true,
	"--model-settings-file":                true,
	"--model-metadata-file":                true,
	"--env-file":                           true,
	"--openai-api-base":                    true,
	"--chat-history-file":                  true,
	"--input-history-file":                 true,
	"--llm-history-file":                   true,
	"--map-tokens":                         true,
	"--max-chat-history-tokens":            true,
	"--encoding":                           true,
	"--voice-format":                       true,
	"--voice-language":                     true,
	"--voice-input-device":                 true,
	"--lint-cmd":                           true,
	"--test-cmd":                           true,
	"--json-schema":                        true,
	"--plugin-dir":                         true,
	"--plugin-url":                         true,
	"--mode":                               true,
	"--session-dir":                        true,
	"--models":                             true,
	"--thinking":                           true,
	"--extension":                          true,
	"--extensions":                         true,
	"-e":                                   true,
	"--skill":                              true,
	"--prompt-template":                    true,
	"--theme":                              true,
	"--use-theme":                          true,
	"--tui-mode":                           true,
	"--log-level":                          true,
	"--log-file":                           true,
	"--log-dir":                            true,
	"--config-dir":                         true,
	"--stream":                             true,
	"--completions":                        true,
	"--endpoint":                           true,
	"--workspace":                          true,
	"--worktree-base":                      true,
	"--print-timeout":                      true,
	"--project":                            true,
	"--include-directories":                true,
	"--policy":                             true,
	"--system":                             true,
	"--instructions":                       true,
	"--with-builtin":                       true,
	"--with-extension":                     true,
	"--with-remote-extension":              true,
	"--with-streamable-http-extension":     true,
	"--visibility":                         true,
}

var conflictBoolFlags = map[string]bool{
	"--continue":             true,
	"--fork":                 true,
	"--fork-session":         true,
	"--restore-chat-history": true,
	"--last":                 true,
}

var conflictValueFlags = map[string]bool{
	"--session-id":   true,
	"--resume":       true,
	"--session":      true,
	"--conversation": true,
	"--prompt":       true,
}

var secretExactFlags = map[string]bool{
	"-H":                  true,
	"--header":            true,
	"--api-key":           true,
	"--apikey":            true,
	"--openai-api-key":    true,
	"--anthropic-api-key": true,
	"--token":             true,
	"--auth-token":        true,
	"--access-token":      true,
	"--bearer-token":      true,
	"--password":          true,
	"--passwd":            true,
	"--secret":            true,
	"--secret-key":        true,
	"--client-secret":     true,
}

var nonSecretFlagAllowlist = map[string]bool{
	"--remote-auth-token-env":   true,
	"--max-chat-history-tokens": true,
	"--map-tokens":              true,
	"--thinking-tokens":         true,
}

// IsSecretArgFlag reports whether flag name (without =value) carries secret
// material such as API keys, auth headers, bearer tokens, or passwords and
// must never be persisted to session state on disk.
func IsSecretArgFlag(name string) bool {
	if name == "" || !strings.HasPrefix(name, "-") {
		return false
	}
	if secretExactFlags[name] {
		return true
	}
	lower := strings.ToLower(name)
	if nonSecretFlagAllowlist[lower] {
		return false
	}
	if secretExactFlags[lower] {
		return true
	}
	if !strings.HasPrefix(lower, "--") {
		return false
	}
	key := strings.TrimPrefix(lower, "--")
	if strings.HasSuffix(key, "-env") {
		return false
	}
	for _, suffix := range []string{
		"-api-key",
		"_api_key",
		"-apikey",
		"-token",
		"_token",
		"-secret",
		"_secret",
		"-secret-key",
		"-password",
		"-passwd",
		"-authorization",
		"-auth-header",
	} {
		if strings.HasSuffix(key, suffix) {
			return true
		}
	}
	return false
}

// IsSecretConfigPair reports whether a key=value config override (such as
// codex -c key=value) appears to assign secret material.
func IsSecretConfigPair(val string) bool {
	if strings.Contains(val, "AGE-SECRET-KEY-") {
		return true
	}
	k, _, hasEq := strings.Cut(val, "=")
	if !hasEq {
		return false
	}
	norm := strings.ToLower(strings.TrimSpace(k))
	norm = strings.ReplaceAll(norm, ".", "_")
	norm = strings.ReplaceAll(norm, "-", "_")
	if strings.HasSuffix(norm, "_env") || strings.HasSuffix(norm, "_env_var") {
		return false
	}
	for _, pat := range []string{
		"api_key",
		"apikey",
		"secret",
		"password",
		"passwd",
		"token",
		"authorization",
		"bearer",
	} {
		if norm == pat || strings.HasSuffix(norm, "_"+pat) {
			return true
		}
	}
	return false
}

// StripSecretArgs removes secret-bearing CLI flags and their values from args
// without mutating the input slice.
func StripSecretArgs(args []string) []string {
	if len(args) == 0 {
		return nil
	}
	out := make([]string, 0, len(args))
	for i := 0; i < len(args); i++ {
		arg := args[i]
		if arg == "--" {
			out = append(out, args[i:]...)
			break
		}
		if strings.Contains(arg, "AGE-SECRET-KEY-") {
			continue
		}
		if strings.HasPrefix(arg, "-") && arg != "-" {
			name, val, hasEq := strings.Cut(arg, "=")
			if IsSecretArgFlag(name) {
				if !hasEq && i+1 < len(args) && !strings.HasPrefix(args[i+1], "--") {
					i++
				}
				continue
			}
			if name == "-c" || name == "--config" {
				if hasEq && IsSecretConfigPair(val) {
					continue
				}
				if !hasEq && i+1 < len(args) && IsSecretConfigPair(args[i+1]) {
					i++
					continue
				}
			}
		}
		out = append(out, arg)
	}
	return out
}

// ExtractSecretArgs returns only secret-bearing CLI flags (and their values)
// from args so a resumed launch can forward user-supplied secrets in memory
// without persisting them to disk.
func ExtractSecretArgs(args []string) []string {
	if len(args) == 0 {
		return nil
	}
	var out []string
	for i := 0; i < len(args); i++ {
		arg := args[i]
		if arg == "--" {
			break
		}
		if !strings.HasPrefix(arg, "-") || arg == "-" {
			continue
		}
		name, val, hasEq := strings.Cut(arg, "=")
		if IsSecretArgFlag(name) {
			out = append(out, arg)
			if !hasEq && i+1 < len(args) && !strings.HasPrefix(args[i+1], "--") {
				out = append(out, args[i+1])
				i++
			}
			continue
		}
		if name == "-c" || name == "--config" {
			if hasEq && IsSecretConfigPair(val) {
				out = append(out, arg)
				continue
			}
			if !hasEq && i+1 < len(args) && IsSecretConfigPair(args[i+1]) {
				out = append(out, arg, args[i+1])
				i++
				continue
			}
		}
	}
	return out
}

// StripConflictingArgs removes one-shot or conflicting startup/resume flags
// and positional prompts from userArgs while preserving session-shaping flags
// such as --model, --effort, --standalone, yolo flags, and (when PreserveShortC
// is true) codex's -c <val>. The input slice is never mutated.
func (r ResumeSpec) StripConflictingArgs(userArgs []string) []string {
	if len(userArgs) == 0 {
		return nil
	}

	var hasSessionSubcmd, hasResumeFlag bool
	for _, arg := range userArgs {
		if arg == "--" {
			break
		}
		if arg == "session" {
			hasSessionSubcmd = true
			continue
		}
		name, _, _ := strings.Cut(arg, "=")
		if name == "--resume" || (name == "-r" && !r.PreserveShortC) {
			hasResumeFlag = true
		}
	}
	isSessionResume := hasSessionSubcmd && hasResumeFlag

	out := make([]string, 0, len(userArgs))

	for i := 0; i < len(userArgs); i++ {
		arg := userArgs[i]
		if arg == "--" {
			// Strip "--" and any trailing positional prompt arguments.
			break
		}

		// Positional (non-flag) argument: initial prompts and resume subcommands
		// ("codex resume <id>", "amp threads continue <id>", "goose session ...",
		// "opencode run ...") are all stripped.
		if !strings.HasPrefix(arg, "-") || arg == "-" {
			continue
		}

		name, val, hasEq := strings.Cut(arg, "=")

		// Never preserve secret-bearing flags or age secret keys in saved args.
		if strings.Contains(arg, "AGE-SECRET-KEY-") || IsSecretArgFlag(name) {
			if IsSecretArgFlag(name) && !hasEq && i+1 < len(userArgs) && !strings.HasPrefix(userArgs[i+1], "--") {
				i++
			}
			continue
		}

		// Handle -c specially based on PreserveShortC.
		if name == "-c" {
			if r.PreserveShortC {
				switch {
				case hasEq:
					if !IsSecretConfigPair(val) {
						out = append(out, arg)
					}
				case i+1 < len(userArgs):
					if !IsSecretConfigPair(userArgs[i+1]) {
						out = append(out, arg, userArgs[i+1])
					}
					i++
				default:
					out = append(out, arg)
				}
			}
			continue
		}

		if name == "--config" {
			if hasEq {
				if IsSecretConfigPair(val) {
					continue
				}
			} else if i+1 < len(userArgs) && IsSecretConfigPair(userArgs[i+1]) {
				i++
				continue
			}
		}

		// Handle -r (short resume flag on non-codex harnesses).
		if name == "-r" && !r.PreserveShortC {
			if !hasEq && i+1 < len(userArgs) && (r.extraConflictValueFlags[name] || !strings.HasPrefix(userArgs[i+1], "-")) {
				i++
			}
			continue
		}

		// Strip --name / -n when paired with `goose session --resume` (in any order).
		if (name == "--name" || name == "-n") && isSessionResume {
			if !hasEq && i+1 < len(userArgs) && !strings.HasPrefix(userArgs[i+1], "-") {
				i++
			}
			continue
		}

		if conflictBoolFlags[name] {
			continue
		}

		if conflictValueFlags[name] || r.extraConflictValueFlags[name] {
			mandatory := name != "--resume" || r.extraConflictValueFlags[name]
			if !hasEq && i+1 < len(userArgs) && (mandatory || !strings.HasPrefix(userArgs[i+1], "-")) {
				i++
			}
			continue
		}

		if !r.overrideBoolFlags[name] && (preserveValueFlags[name] || r.extraValueFlags[name]) {
			out = append(out, arg)
			if !hasEq && i+1 < len(userArgs) && !strings.HasPrefix(userArgs[i+1], "-") {
				out = append(out, userArgs[i+1])
				i++
			}
			continue
		}

		// Preserve all other flags (--standalone, yolo flags, --verbose, etc.).
		out = append(out, arg)
	}
	return out
}

func lookupEnv(env map[string]string, key string) string {
	if env != nil {
		return env[key]
	}
	return os.Getenv(key)
}

func resolveHome(env map[string]string) string {
	if h := lookupEnv(env, "HOME"); h != "" {
		return h
	}
	h, _ := os.UserHomeDir()
	return h
}

func readRuntimeSessionID(env map[string]string) (string, error) {
	rtDir := lookupEnv(env, "AIDE_RUNTIME_DIR")
	if rtDir == "" {
		return "", nil
	}
	data, err := os.ReadFile(filepath.Join(rtDir, "session_id"))
	if err != nil {
		if os.IsNotExist(err) {
			return "", nil
		}
		return "", err
	}
	id := strings.TrimSpace(string(data))
	if !isValidSessionToken(id) {
		return "", nil
	}
	return id, nil
}

// IsValidSessionToken reports whether id is a safe single path-segment native
// session token, delegating to conversation.IsValidSessionID.
func IsValidSessionToken(id string) bool {
	return conversation.IsValidSessionID(id)
}

func isValidSessionToken(id string) bool { return IsValidSessionToken(id) }

// ClaudeConfigDir returns Claude Code's config directory from env or $HOME/.claude.
func ClaudeConfigDir(env map[string]string) string {
	if dir := lookupEnv(env, "CLAUDE_CONFIG_DIR"); dir != "" {
		return dir
	}
	home := resolveHome(env)
	if home == "" {
		return ""
	}
	return filepath.Join(home, ".claude")
}

// ClaudeProjectsDirForRoot returns Claude Code's projects directory under root.
func ClaudeProjectsDirForRoot(root string) string {
	if root == "" {
		return ""
	}
	return filepath.Join(root, "projects")
}

// PiSessionsDir returns Pi's sessions directory from env or $HOME/.pi/agent/sessions.
func PiSessionsDir(env map[string]string) string { return piSessionsDir(env) }

// PiSessionsDirForRoot returns Pi's or OMP's sessions directory under root.
func PiSessionsDirForRoot(root string) string {
	if root == "" {
		return ""
	}
	return filepath.Join(root, "sessions")
}

// OMPSessionsDir returns OMP's sessions directory from env or $HOME/.omp/agent/sessions.
func OMPSessionsDir(env map[string]string) string { return ompSessionsDir(env) }

// CodexSessionsDir returns Codex's sessions directory from env or $HOME/.codex/sessions.
func CodexSessionsDir(env map[string]string) string { return codexSessionsDir(env) }

// CodexSessionsDirForRoot returns Codex's sessions directory under root.
func CodexSessionsDirForRoot(root string) string {
	if root == "" {
		return ""
	}
	return filepath.Join(root, "sessions")
}

// GeminiTmpDir returns Gemini's tmp directory from env or $HOME/.gemini/tmp.
func GeminiTmpDir(env map[string]string) string { return geminiTmpDir(env) }

// AgyDataDir returns Antigravity's data directory under home ($HOME/.gemini/antigravity-cli).
func AgyDataDir(home string) string {
	if home == "" {
		return ""
	}
	return filepath.Join(home, ".gemini", "antigravity-cli")
}

// AgyBrainDir returns Antigravity's brain directory from env ($HOME/.gemini/antigravity-cli/brain).
func AgyBrainDir(env map[string]string) string {
	home := resolveHome(env)
	if home == "" {
		return ""
	}
	return filepath.Join(home, ".gemini", "antigravity-cli", "brain")
}

// AgyLogDir returns Antigravity's CLI log directory from env ($HOME/.gemini/antigravity-cli/log).
func AgyLogDir(env map[string]string) string {
	home := resolveHome(env)
	if home == "" {
		return ""
	}
	return filepath.Join(home, ".gemini", "antigravity-cli", "log")
}

var uuidFindRE = regexp.MustCompile(`[0-9a-fA-F]{8}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{12}`)

type discoveryScope struct {
	cwd          string
	projectRoot  string
	excludeIDs   map[string]bool
	encodedDirs  map[string]bool
	projectHashs map[string]bool
}

func newDiscoveryScope(env map[string]string) discoveryScope {
	cwd := canonicalDiscoveryDir(cmp.Or(lookupEnv(env, "AIDE_SESSION_CWD"), lookupEnv(env, "PWD")))
	proj := canonicalDiscoveryDir(lookupEnv(env, "AIDE_PROJECT_ROOT"))
	sc := discoveryScope{
		cwd:         cwd,
		projectRoot: proj,
	}
	if raw := strings.TrimSpace(lookupEnv(env, "AIDE_EXCLUDE_SESSION_IDS")); raw != "" {
		sc.excludeIDs = make(map[string]bool)
		for part := range strings.SplitSeq(raw, ",") {
			if id := strings.TrimSpace(part); id != "" {
				sc.excludeIDs[id] = true
			}
		}
	}
	for _, dir := range []string{cwd, proj} {
		if dir == "" {
			continue
		}
		if sc.encodedDirs == nil {
			sc.encodedDirs = make(map[string]bool)
			sc.projectHashs = make(map[string]bool)
		}
		sc.encodedDirs[encodePiSessionDir(dir)] = true
		sum := sha256.Sum256([]byte(dir))
		sc.projectHashs[hex.EncodeToString(sum[:])] = true
	}
	return sc
}

func (s discoveryScope) hasTargetDir() bool {
	return s.cwd != "" || s.projectRoot != ""
}

func (s discoveryScope) isExcluded(id string) bool {
	return id != "" && s.excludeIDs[id]
}

// dirMatch classifies how candidateDir compares to this discoveryScope:
// +1 = explicit match, 0 = candidateDir unknown/empty, -1 = explicit mismatch.
func (s discoveryScope) dirMatch(candidateDir string) int {
	if !s.hasTargetDir() {
		return 0
	}
	cand := canonicalDiscoveryDir(candidateDir)
	if cand == "" {
		return 0
	}
	if (s.cwd != "" && cand == s.cwd) || (s.projectRoot != "" && cand == s.projectRoot) {
		return 1
	}
	return -1
}

// encodedParentMatch checks whether any ancestor directory name matches the
// pi/omp encoded CWD directory convention (e.g. "--Users-alice-repo--").
func (s discoveryScope) encodedParentMatch(path, root string) int {
	if !s.hasTargetDir() {
		return 0
	}
	rel, err := filepath.Rel(root, filepath.Dir(path))
	if err != nil || rel == "." || strings.HasPrefix(rel, "..") {
		return 0
	}
	for seg := range strings.SplitSeq(filepath.ToSlash(rel), "/") {
		if strings.HasPrefix(seg, "--") && strings.HasSuffix(seg, "--") && len(seg) > 4 {
			if s.encodedDirs[seg] {
				return 1
			}
			return -1
		}
	}
	return 0
}

func canonicalDiscoveryDir(dir string) string {
	dir = strings.TrimSpace(dir)
	if dir == "" {
		return ""
	}
	cleaned := filepath.Clean(dir)
	if resolved, err := filepath.EvalSymlinks(cleaned); err == nil && resolved != "" {
		return filepath.Clean(resolved)
	}
	return cleaned
}

func encodePiSessionDir(dir string) string {
	trimmed := strings.TrimPrefix(filepath.ToSlash(dir), "/")
	replacer := strings.NewReplacer("/", "-", "\\", "-", ":", "-")
	return "--" + replacer.Replace(trimmed) + "--"
}

func parseDiscoveryTime(raw string) time.Time {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return time.Time{}
	}
	for _, layout := range []string{time.RFC3339Nano, time.RFC3339} {
		if t, err := time.Parse(layout, raw); err == nil {
			return t
		}
	}
	return time.Time{}
}

func discoverPiSessionID(ctx context.Context, env map[string]string, since time.Time) (string, error) {
	if id, err := readRuntimeSessionID(env); err != nil || id != "" {
		return id, err
	}
	return scanNewestJSONLSession(ctx, piSessionsDir(env), since, newDiscoveryScope(env))
}

func snapshotPiSessionIDs(ctx context.Context, env map[string]string) []string {
	return snapshotJSONLSessionIDs(ctx, piSessionsDir(env))
}

func piSessionsDir(env map[string]string) string {
	if sessDir := lookupEnv(env, "PI_CODING_AGENT_SESSION_DIR"); sessDir != "" {
		return sessDir
	}
	agentDir := lookupEnv(env, "PI_CODING_AGENT_DIR")
	if agentDir == "" {
		home := resolveHome(env)
		if home == "" {
			return ""
		}
		agentDir = filepath.Join(home, ".pi", "agent")
	}
	return filepath.Join(agentDir, "sessions")
}

func discoverOMPSessionID(ctx context.Context, env map[string]string, since time.Time) (string, error) {
	if id, err := readRuntimeSessionID(env); err != nil || id != "" {
		return id, err
	}
	return scanNewestJSONLSession(ctx, ompSessionsDir(env), since, newDiscoveryScope(env))
}

func snapshotOMPSessionIDs(ctx context.Context, env map[string]string) []string {
	return snapshotJSONLSessionIDs(ctx, ompSessionsDir(env))
}

func ompSessionsDir(env map[string]string) string {
	if sessDir := lookupEnv(env, "PI_CODING_AGENT_SESSION_DIR"); sessDir != "" {
		return sessDir
	}
	agentDir := lookupEnv(env, "OMP_CONFIG_DIR")
	if agentDir == "" {
		agentDir = lookupEnv(env, "PI_CODING_AGENT_DIR")
	}
	if agentDir == "" {
		home := resolveHome(env)
		if home == "" {
			return ""
		}
		agentDir = filepath.Join(home, ".omp", "agent")
	}
	return filepath.Join(agentDir, "sessions")
}

func discoverCodexSessionID(ctx context.Context, env map[string]string, since time.Time) (string, error) {
	return scanNewestJSONLSession(ctx, codexSessionsDir(env), since, newDiscoveryScope(env))
}

func snapshotCodexSessionIDs(ctx context.Context, env map[string]string) []string {
	return snapshotJSONLSessionIDs(ctx, codexSessionsDir(env))
}

func codexSessionsDir(env map[string]string) string {
	base := lookupEnv(env, "CODEX_HOME")
	if base == "" {
		home := resolveHome(env)
		if home == "" {
			return ""
		}
		base = filepath.Join(home, ".codex")
	}
	return filepath.Join(base, "sessions")
}

func geminiTmpDir(env map[string]string) string {
	base := lookupEnv(env, "GEMINI_HOME")
	if base == "" {
		home := resolveHome(env)
		if home == "" {
			return ""
		}
		base = filepath.Join(home, ".gemini")
	}
	return filepath.Join(base, "tmp")
}

func snapshotGeminiSessionIDs(ctx context.Context, env map[string]string) []string {
	root := geminiTmpDir(env)
	if root == "" {
		return nil
	}
	var ids []string
	seen := make(map[string]bool)
	_ = filepath.WalkDir(root, func(path string, d fs.DirEntry, walkErr error) error {
		if ctx != nil && ctx.Err() != nil {
			return ctx.Err()
		}
		if walkErr != nil || d.IsDir() || !strings.HasSuffix(d.Name(), ".json") {
			return nil
		}
		id, _, _ := extractGeminiSessionMeta(path)
		if id == "" {
			if m := uuidFindRE.FindString(filepath.Base(path)); m != "" {
				id = strings.ToLower(m)
			}
		}
		if id != "" && !seen[id] {
			seen[id] = true
			ids = append(ids, id)
		}
		return nil
	})
	return ids
}

func discoverGeminiSessionID(ctx context.Context, env map[string]string, since time.Time) (string, error) {
	root := geminiTmpDir(env)
	if root == "" {
		return "", nil
	}
	scope := newDiscoveryScope(env)
	if !scope.hasTargetDir() {
		return "", nil
	}
	cutoff := since.Add(-time.Second)
	createCutoff := since.Add(-2 * time.Second)

	var matchedID string
	matchedIDs := make(map[string]bool)

	err := filepath.WalkDir(root, func(path string, d fs.DirEntry, walkErr error) error {
		if ctx != nil && ctx.Err() != nil {
			return ctx.Err()
		}
		if walkErr != nil {
			return nil
		}
		if d.IsDir() || !strings.HasSuffix(d.Name(), ".json") {
			return nil
		}
		info, err := d.Info()
		if err != nil {
			return nil
		}
		if !since.IsZero() && info.ModTime().Before(cutoff) {
			return nil
		}

		id, cwd, createdAt := extractGeminiSessionMeta(path)
		if id == "" {
			if m := uuidFindRE.FindString(filepath.Base(path)); m != "" {
				id = strings.ToLower(m)
			}
		}
		if id == "" || scope.isExcluded(id) {
			return nil
		}
		if !since.IsZero() && !createdAt.IsZero() && createdAt.Before(createCutoff) {
			return nil
		}

		match := scope.dirMatch(cwd)
		if match == 0 {
			match = geminiProjectDirMatch(path, root, scope)
		}
		if match <= 0 {
			return nil
		}
		matchedIDs[id] = true
		matchedID = id
		return nil
	})
	if err != nil {
		return "", err
	}
	if len(matchedIDs) != 1 {
		return "", nil
	}
	return matchedID, nil
}

func extractGeminiSessionMeta(path string) (id, cwd string, createdAt time.Time) {
	data, err := os.ReadFile(path)
	if err != nil {
		return "", "", time.Time{}
	}
	var meta struct {
		SessionID   string `json:"sessionId"`
		ID          string `json:"id"`
		CWD         string `json:"cwd"`
		ProjectRoot string `json:"projectRoot"`
		Workspace   string `json:"workspace"`
		StartTime   string `json:"startTime"`
		CreatedAt   string `json:"createdAt"`
	}
	if json.Unmarshal(data, &meta) != nil {
		return "", "", time.Time{}
	}
	candID := cmp.Or(strings.TrimSpace(meta.SessionID), strings.TrimSpace(meta.ID))
	if isValidSessionToken(candID) {
		id = candID
	}
	cwd = cmp.Or(strings.TrimSpace(meta.CWD), strings.TrimSpace(meta.ProjectRoot), strings.TrimSpace(meta.Workspace))
	createdAt = parseDiscoveryTime(cmp.Or(meta.StartTime, meta.CreatedAt))
	return id, cwd, createdAt
}

func geminiProjectDirMatch(path, root string, scope discoveryScope) int {
	if !scope.hasTargetDir() {
		return 0
	}
	rel, err := filepath.Rel(root, path)
	if err != nil || strings.HasPrefix(rel, "..") {
		return 0
	}
	parts := strings.Split(filepath.ToSlash(rel), "/")
	if len(parts) < 2 {
		return 0
	}
	projDirName := parts[0]
	projDirPath := filepath.Join(root, projDirName)
	if data, err := os.ReadFile(filepath.Join(projDirPath, ".project_root")); err == nil {
		if m := scope.dirMatch(string(data)); m != 0 {
			return m
		}
	}
	if isHex64(projDirName) {
		if scope.projectHashs[strings.ToLower(projDirName)] {
			return 1
		}
		return -1
	}
	return 0
}

func isHex64(s string) bool {
	if len(s) != 64 {
		return false
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		if (c < '0' || c > '9') && (c < 'a' || c > 'f') && (c < 'A' || c > 'F') {
			return false
		}
	}
	return true
}

func snapshotAgySessionIDs(ctx context.Context, env map[string]string) []string {
	home := strings.TrimSpace(resolveHome(env))
	if home == "" || !filepath.IsAbs(home) {
		return nil
	}
	brainRoot, err := openNoSymlinkDirRoot(filepath.Clean(home), []string{".gemini", "antigravity-cli", "brain"})
	if err != nil {
		return nil
	}
	defer func() { _ = brainRoot.Close() }()
	entries, err := fs.ReadDir(brainRoot.FS(), ".")
	if err != nil {
		return nil
	}
	var ids []string
	for _, entry := range entries {
		if ctx != nil && ctx.Err() != nil {
			return ids
		}
		if entry.Type() != 0 && !entry.Type().IsDir() {
			continue
		}
		name := entry.Name()
		if uuidFindRE.FindString(name) != name {
			continue
		}
		if info, lerr := brainRoot.Lstat(name); lerr != nil || !info.IsDir() {
			continue
		}
		ids = append(ids, name)
	}
	return ids
}

const (
	// AgyTrackedLogFileEnv is a host-side env map key specifying the exact
	// per-generation agy --log-file path for PID-bound process tracking.
	// It is never injected into the child process environment.
	AgyTrackedLogFileEnv = "AIDE_AGY_LOG_FILE"

	agyPIDLogMarker       = "Starting language server process with pid "
	agyLaunchCLIMarker    = "Launching CLI mode"
	agyStartProgramMarker = "Starting CLI program"
	agyResumingConvMarker = "Resuming conversation "
	agyStreamingLogMarker = "Streaming conversation "
	agyMaxLogReadBytes    = 64 << 20 // 64 MiB safety cap when scanning a CLI log
	agyMaxHistReadBytes   = 32 << 20 // 32 MiB safety cap when scanning history.jsonl
)

var agySubcommands = map[string]bool{
	"acp":            true,
	"agent":          true,
	"agents":         true,
	"agentview":      true,
	"changelog":      true,
	"conversations":  true,
	"help":           true,
	"install":        true,
	"login":          true,
	"logout":         true,
	"mcp":            true,
	"mic-serve":      true,
	"models":         true,
	"plugin":         true,
	"plugins":        true,
	"remote-control": true,
	"server":         true,
	"update":         true,
	"usage":          true,
}

// agyBoolFlags are flags that are boolean in agy even though they take a value
// in other harnesses (listed in the shared preserveValueFlags table).
var agyBoolFlags = map[string]bool{
	"--server":  true,
	"--sandbox": true,
}

func agyFlagTakesValue(name string) bool {
	if agyBoolFlags[name] {
		return false
	}
	return preserveValueFlags[name] || conflictValueFlags[name] || agyLeadingValueFlags[name]
}

// ExtractLogFileArg scans args up to "--" for --log-file <val> or
// --log-file=<val>. When repeated, the last occurrence wins (Go flag semantics).
func ExtractLogFileArg(args []string) (path string, found bool) {
	for i := 0; i < len(args); i++ {
		arg := args[i]
		if arg == "--" {
			break
		}
		if arg == "--log-file" {
			found = true
			if i+1 < len(args) {
				path = args[i+1]
				i++
			} else {
				path = ""
			}
			continue
		}
		if val, ok := strings.CutPrefix(arg, "--log-file="); ok {
			found = true
			path = val
			continue
		}
		if strings.HasPrefix(arg, "-") && arg != "-" {
			name, _, hasEq := strings.Cut(arg, "=")
			if !hasEq && agyFlagTakesValue(name) {
				if i+1 < len(args) {
					i++
				}
			}
		}
	}
	return path, found
}

var agyLeadingValueFlags = map[string]bool{
	"-i":          true,
	"-r":          true,
	"-p":          true,
	"--prompt":    true,
	"--log-file":  true,
	"--log-level": true,
	"--model":     true,
	"--hub-port":  true,
}

func hasAgySubcommand(args []string) bool {
	for i := 0; i < len(args); i++ {
		arg := args[i]
		if arg == "--" {
			return false
		}
		if strings.HasPrefix(arg, "-") && arg != "-" {
			name, _, hasEq := strings.Cut(arg, "=")
			if !hasEq && agyFlagTakesValue(name) {
				if i+1 < len(args) {
					i++
				}
			}
			continue
		}
		return agySubcommands[arg]
	}
	return false
}

// PrepareAgyLogFile resolves or synthesizes an isolated per-generation
// --log-file path for agy. Subcommands and user-supplied --log-file flags are
// left untouched (returning managed=false). The input args slice is never mutated.
func PrepareAgyLogFile(homeDir, cwd, aideSessionID string, hostPID, genNum int, now time.Time, args []string) (updatedArgs []string, logPath string, managed bool) {
	if hasAgySubcommand(args) {
		return args, "", false
	}
	if raw, found := ExtractLogFileArg(args); found {
		raw = strings.TrimSpace(raw)
		if raw == "" {
			return args, "", false
		}
		resolved := raw
		if strings.HasPrefix(resolved, "~/") {
			if homeDir == "" {
				return args, "", false
			}
			resolved = filepath.Join(homeDir, resolved[2:])
		}
		if !filepath.IsAbs(resolved) && cwd != "" {
			resolved = filepath.Join(cwd, resolved)
		}
		return args, filepath.Clean(resolved), false
	}
	homeDir = strings.TrimSpace(homeDir)
	if homeDir == "" || !filepath.IsAbs(homeDir) {
		return args, "", false
	}
	logDir := filepath.Join(AgyDataDir(homeDir), "log")
	token := safeAgyLogToken(aideSessionID)
	if now.IsZero() {
		now = time.Now()
	}
	if hostPID <= 0 {
		hostPID = os.Getpid()
	}
	if genNum <= 0 {
		genNum = 1
	}
	filename := fmt.Sprintf("cli-%s-%s-p%d-g%d.log", now.Format("20060102_150405"), token, hostPID, genNum)
	logPath = filepath.Join(logDir, filename)
	return slices.Concat([]string{"--log-file", logPath}, args), logPath, true
}

func safeAgyLogToken(aideSessionID string) string {
	var b strings.Builder
	for _, r := range strings.ToLower(aideSessionID) {
		if (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9') {
			b.WriteRune(r)
			if b.Len() == 8 {
				break
			}
		}
	}
	if b.Len() > 0 {
		return b.String()
	}
	var raw [4]byte
	if _, err := rand.Read(raw[:]); err != nil {
		return "00000000"
	}
	return hex.EncodeToString(raw[:])
}

func walkSafeAgyLogDir(homeDir string, create bool) (string, error) {
	homeDir = strings.TrimSpace(homeDir)
	if homeDir == "" || !filepath.IsAbs(homeDir) {
		return "", fmt.Errorf("agy log dir requires absolute home dir, got %q", homeDir)
	}
	cur, err := os.OpenRoot(homeDir)
	if err != nil {
		return "", err
	}
	defer func() { _ = cur.Close() }()

	// Step one segment at a time and pin each directory fd via OpenRoot so a
	// concurrent intra-$HOME symlink swap can never redirect Mkdir/Lstat.
	for _, seg := range []string{".gemini", "antigravity-cli", "log"} {
		info, serr := cur.Lstat(seg)
		if errors.Is(serr, os.ErrNotExist) {
			if !create {
				return "", nil
			}
			if mkErr := cur.Mkdir(seg, 0o700); mkErr != nil && !errors.Is(mkErr, os.ErrExist) {
				return "", mkErr
			}
			info, serr = cur.Lstat(seg)
		}
		if serr != nil {
			return "", serr
		}
		if !info.IsDir() {
			return "", fmt.Errorf("agy log path component %q is not a real directory", seg)
		}
		next, oerr := cur.OpenRoot(seg)
		if oerr != nil {
			return "", oerr
		}
		_ = cur.Close()
		cur = next
	}
	return filepath.Join(homeDir, ".gemini", "antigravity-cli", "log"), nil
}

// CheckSafeAgyLogDir validates existing components of
// $homeDir/.gemini/antigravity-cli/log using os.OpenRoot and Lstat without
// creating any directories. Missing components are ignored; any existing
// symlink or non-directory fails closed.
func CheckSafeAgyLogDir(homeDir string) error {
	_, err := walkSafeAgyLogDir(homeDir, false)
	return err
}

// EnsureSafeAgyLogDir creates $homeDir/.gemini/antigravity-cli/log with 0o700
// permissions using os.OpenRoot and Lstat at every path component, failing
// closed if any component is a symlink or non-directory.
func EnsureSafeAgyLogDir(homeDir string) (string, error) {
	return walkSafeAgyLogDir(homeDir, true)
}

func openNoSymlinkDirRoot(baseDir string, relSegments []string) (*os.Root, error) {
	base, err := os.OpenRoot(baseDir)
	if err != nil {
		return nil, err
	}
	sub, err := openNoSymlinkSubRoot(base, relSegments)
	if err != nil || sub != base {
		_ = base.Close()
	}
	return sub, err
}

func openNoSymlinkSubRoot(base *os.Root, relSegments []string) (*os.Root, error) {
	cur := base
	owned := false
	for _, seg := range relSegments {
		if seg == "" || seg == "." {
			continue
		}
		info, serr := cur.Lstat(seg)
		if serr != nil || !info.IsDir() {
			if owned {
				_ = cur.Close()
			}
			if serr != nil {
				return nil, serr
			}
			return nil, fmt.Errorf("path component %q is not a real directory", seg)
		}
		next, oerr := cur.OpenRoot(seg)
		if owned {
			_ = cur.Close()
		}
		if oerr != nil {
			return nil, oerr
		}
		cur = next
		owned = true
	}
	return cur, nil
}

// trackAgyProcessSessionID finds the native ~/.gemini/antigravity-cli/log/cli-*.log
// file owned by child process pid (verified via the PID header on its initial lines)
// and returns the latest top-level conversation UUID from "Streaming conversation <uuid>".
// Subagent streams ("Starting conversation update stream for <uuid>") are ignored.
func trackAgyProcessSessionID(ctx context.Context, env map[string]string, pid int, since time.Time) string {
	if (ctx != nil && ctx.Err() != nil) || pid <= 0 {
		return ""
	}
	if explicitLog := strings.TrimSpace(lookupEnv(env, AgyTrackedLogFileEnv)); explicitLog != "" {
		clean := filepath.Clean(explicitLog)
		if !filepath.IsAbs(clean) {
			return ""
		}
		dir := filepath.Dir(clean)
		base := filepath.Base(clean)
		var root *os.Root
		var err error
		if home := strings.TrimSpace(resolveHome(env)); home != "" && filepath.IsAbs(home) {
			cleanHome := filepath.Clean(home)
			if dir == filepath.Join(cleanHome, ".gemini", "antigravity-cli", "log") {
				root, err = openNoSymlinkDirRoot(cleanHome, []string{".gemini", "antigravity-cli", "log"})
				if err != nil {
					return ""
				}
			}
		}
		if root == nil {
			rootPrefix := filepath.VolumeName(dir) + string(filepath.Separator)
			rest := strings.TrimPrefix(dir, rootPrefix)
			rawSegs := strings.Split(rest, string(filepath.Separator))
			segs := make([]string, 0, len(rawSegs))
			for _, s := range rawSegs {
				if s != "" && s != "." {
					segs = append(segs, s)
				}
			}
			root, err = openNoSymlinkDirRoot(rootPrefix, segs)
			if err != nil {
				return ""
			}
		}
		defer func() { _ = root.Close() }()
		if fi, lerr := root.Lstat(base); lerr != nil || !fi.Mode().IsRegular() {
			return ""
		}
		id, _ := scanAgyLogForPID(ctx, root, base, strconv.Itoa(pid))
		return id
	}
	home := strings.TrimSpace(resolveHome(env))
	if home == "" || !filepath.IsAbs(home) {
		return ""
	}
	root, err := openNoSymlinkDirRoot(filepath.Clean(home), []string{".gemini", "antigravity-cli", "log"})
	if err != nil {
		return ""
	}
	defer func() { _ = root.Close() }()
	entries, err := fs.ReadDir(root.FS(), ".")
	if err != nil {
		return ""
	}
	cutoff := since.Add(-5 * time.Second)
	type logCand struct {
		name    string
		modTime time.Time
	}
	var cands []logCand
	for _, entry := range entries {
		if ctx != nil && ctx.Err() != nil {
			return ""
		}
		name := entry.Name()
		if !strings.HasPrefix(name, "cli-") || !strings.HasSuffix(name, ".log") {
			continue
		}
		// Skip non-regular files (directories, symlinks, FIFOs) without following links.
		if entry.Type() != 0 && !entry.Type().IsRegular() {
			continue
		}
		info, ierr := entry.Info()
		if ierr != nil || !info.Mode().IsRegular() {
			continue
		}
		if !since.IsZero() && info.ModTime().Before(cutoff) {
			continue
		}
		cands = append(cands, logCand{name: name, modTime: info.ModTime()})
	}
	if len(cands) == 0 {
		return ""
	}
	slices.SortFunc(cands, func(a, b logCand) int {
		if b.modTime.After(a.modTime) {
			return 1
		}
		if a.modTime.After(b.modTime) {
			return -1
		}
		return strings.Compare(b.name, a.name)
	})

	pidToken := strconv.Itoa(pid)
	for _, c := range cands {
		if ctx != nil && ctx.Err() != nil {
			return ""
		}
		id, matched := scanAgyLogForPID(ctx, root, c.name, pidToken)
		if matched {
			return id
		}
	}
	return ""
}

func scanAgyLogForPID(ctx context.Context, root *os.Root, name, pidToken string) (convID string, pidMatched bool) {
	f, err := openRootRegularNonBlocking(root, name)
	if err != nil {
		return "", false
	}
	defer func() { _ = f.Close() }()

	reader := bufio.NewReaderSize(io.LimitReader(f, agyMaxLogReadBytes), 32*1024)
	var lastID string
	var pidHeaders, launchCLIs, startPrograms, resumingConvs int
	for lineNum := 0; ; lineNum++ {
		if ctx != nil && ctx.Err() != nil {
			return "", false
		}
		line, rerr := reader.ReadString('\n')
		if len(line) > 0 {
			pidHeaders += strings.Count(line, agyPIDLogMarker)
			launchCLIs += strings.Count(line, agyLaunchCLIMarker)
			startPrograms += strings.Count(line, agyStartProgramMarker)
			resumingConvs += strings.Count(line, agyResumingConvMarker)
			if !pidMatched {
				if lineNum >= 16 {
					// PID header is always on line 1 (allow small margin); not our process.
					return "", false
				}
				if agyLogMatchesPID(line, pidToken) {
					pidMatched = true
				}
			}
			if pidMatched {
				if pidHeaders > 1 || launchCLIs > 1 || startPrograms > 1 || resumingConvs > 1 {
					// Multi-process / same-second collided log: fail closed.
					return "", true
				}
				if id := extractAgyStreamingUUID(line); id != "" {
					lastID = id
				}
			}
		}
		if rerr != nil {
			if errors.Is(rerr, io.EOF) {
				break
			}
			break
		}
	}
	if !pidMatched {
		return "", false
	}
	return lastID, true
}

func agyLogMatchesPID(line, pidToken string) bool {
	idx := strings.Index(line, agyPIDLogMarker)
	if idx < 0 {
		return false
	}
	rest := line[idx+len(agyPIDLogMarker):]
	if !strings.HasPrefix(rest, pidToken) {
		return false
	}
	if len(rest) == len(pidToken) {
		return true
	}
	next := rest[len(pidToken)]
	return next < '0' || next > '9'
}

func extractAgyStreamingUUID(line string) string {
	idx := strings.Index(line, agyStreamingLogMarker)
	if idx < 0 {
		return ""
	}
	rest := strings.TrimSpace(line[idx+len(agyStreamingLogMarker):])
	if len(rest) < 36 {
		return ""
	}
	cand := rest[:36]
	if uuidFindRE.FindString(cand) != cand {
		return ""
	}
	if len(rest) > 36 {
		next := rest[36]
		if (next >= 'a' && next <= 'z') || (next >= 'A' && next <= 'Z') || (next >= '0' && next <= '9') || next == '-' {
			return ""
		}
	}
	return cand
}

func discoverAgySessionIDFromHistory(ctx context.Context, home string, since time.Time, scope discoveryScope) string {
	home = strings.TrimSpace(home)
	if home == "" || !filepath.IsAbs(home) {
		return ""
	}
	root, err := openNoSymlinkDirRoot(filepath.Clean(home), []string{".gemini", "antigravity-cli"})
	if err != nil {
		return ""
	}
	defer func() { _ = root.Close() }()

	f, err := openRootRegularNonBlocking(root, "history.jsonl")
	if err != nil {
		return ""
	}
	defer func() { _ = f.Close() }()

	var cutoffMS int64
	if !since.IsZero() {
		cutoffMS = since.Add(-2 * time.Second).UnixMilli()
	}

	reader := bufio.NewReaderSize(io.LimitReader(f, agyMaxHistReadBytes), 32*1024)
	matchedIDs := make(map[string]bool)
	var matchedID string
	for {
		if ctx != nil && ctx.Err() != nil {
			return ""
		}
		line, rerr := reader.ReadString('\n')
		if trimmed := strings.TrimSpace(line); trimmed != "" {
			var entry struct {
				Timestamp      int64  `json:"timestamp"`
				Workspace      string `json:"workspace"`
				ConversationID string `json:"conversationId"`
			}
			if json.Unmarshal([]byte(trimmed), &entry) == nil {
				id := strings.TrimSpace(entry.ConversationID)
				if id != "" && uuidFindRE.FindString(id) == id && !scope.isExcluded(id) {
					if cutoffMS == 0 || entry.Timestamp >= cutoffMS {
						if scope.dirMatch(entry.Workspace) > 0 {
							matchedIDs[id] = true
							matchedID = id
						}
					}
				}
			}
		}
		if rerr != nil {
			break
		}
	}
	if len(matchedIDs) != 1 {
		return ""
	}
	return matchedID
}

func discoverAgySessionID(ctx context.Context, env map[string]string, since time.Time) (string, error) {
	home := resolveHome(env)
	if home == "" {
		return "", nil
	}
	if rawPID := strings.TrimSpace(lookupEnv(env, "AIDE_CHILD_PID")); rawPID != "" {
		if pid, perr := strconv.Atoi(rawPID); perr == nil && pid > 0 {
			if id := trackAgyProcessSessionID(ctx, env, pid, since); id != "" {
				return id, nil
			}
		}
	}
	scope := newDiscoveryScope(env)
	if !scope.hasTargetDir() {
		return "", nil
	}
	if id := discoverAgySessionIDFromHistory(ctx, home, since, scope); id != "" {
		return id, nil
	}
	home = strings.TrimSpace(home)
	if !filepath.IsAbs(home) {
		return "", nil
	}
	brainRoot, err := openNoSymlinkDirRoot(filepath.Clean(home), []string{".gemini", "antigravity-cli", "brain"})
	if err != nil {
		return "", nil
	}
	defer func() { _ = brainRoot.Close() }()
	entries, err := fs.ReadDir(brainRoot.FS(), ".")
	if err != nil {
		if os.IsNotExist(err) {
			return "", nil
		}
		return "", err
	}
	cutoff := since.Add(-time.Second)
	createCutoff := since.Add(-2 * time.Second)
	var matchedID string
	matchedIDs := make(map[string]bool)
	for _, entry := range entries {
		if ctx != nil && ctx.Err() != nil {
			return "", ctx.Err()
		}
		if entry.Type() != 0 && !entry.Type().IsDir() {
			continue
		}
		name := entry.Name()
		if uuidFindRE.FindString(name) != name || scope.isExcluded(name) {
			continue
		}
		dirInfo, lerr := brainRoot.Lstat(name)
		if lerr != nil || !dirInfo.IsDir() {
			continue
		}
		tf, terr := openAgyBrainTranscript(brainRoot, name)
		if terr != nil {
			continue
		}
		modTime := dirInfo.ModTime()
		if tInfo, serr := tf.Stat(); serr == nil {
			modTime = tInfo.ModTime()
		}
		if !since.IsZero() && modTime.Before(cutoff) {
			_ = tf.Close()
			continue
		}
		cwd, createdAt := extractAgySessionMetaFromReader(tf)
		_ = tf.Close()
		if !since.IsZero() && !createdAt.IsZero() && createdAt.Before(createCutoff) {
			continue
		}
		if scope.dirMatch(cwd) <= 0 {
			continue
		}
		matchedIDs[name] = true
		matchedID = name
	}
	if len(matchedIDs) != 1 {
		return "", nil
	}
	return matchedID, nil
}

const agyMaxTranscriptMetaReadBytes = 8 << 20 // 8 MiB safety cap when scanning transcript header

func openAgyBrainTranscript(brainRoot *os.Root, convID string) (*os.File, error) {
	logsRoot, err := openNoSymlinkSubRoot(brainRoot, []string{convID, ".system_generated", "logs"})
	if err != nil {
		return nil, err
	}
	defer func() { _ = logsRoot.Close() }()
	return openRootRegularNonBlocking(logsRoot, "transcript.jsonl")
}

func extractAgySessionMetaFromReader(r io.Reader) (cwd string, createdAt time.Time) {
	scanner := bufio.NewScanner(io.LimitReader(r, agyMaxTranscriptMetaReadBytes))
	scanner.Buffer(make([]byte, 0, 16*1024), 1024*1024)
	for i := 0; i < 8 && scanner.Scan(); i++ {
		var line struct {
			CreatedAt   string   `json:"created_at"`
			Timestamp   string   `json:"timestamp"`
			CWD         string   `json:"cwd"`
			Workspace   string   `json:"workspace"`
			Workspaces  []string `json:"workspaces"`
			ProjectRoot string   `json:"project_root"`
			Content     string   `json:"content"`
		}
		if json.Unmarshal(scanner.Bytes(), &line) != nil {
			continue
		}
		if createdAt.IsZero() {
			createdAt = parseDiscoveryTime(cmp.Or(line.CreatedAt, line.Timestamp))
		}
		if cwd == "" {
			cwd = cmp.Or(strings.TrimSpace(line.CWD), strings.TrimSpace(line.Workspace), strings.TrimSpace(line.ProjectRoot))
			if cwd == "" && len(line.Workspaces) > 0 {
				cwd = strings.TrimSpace(line.Workspaces[0])
			}
			if cwd == "" && line.Content != "" {
				cwd = extractWorkspaceFromText(line.Content)
			}
		}
		if cwd != "" && !createdAt.IsZero() {
			break
		}
	}
	return cwd, createdAt
}

func extractWorkspaceFromText(content string) string {
	for _, marker := range []string{"Command Working Directory:", "Active Workspaces:"} {
		idx := strings.Index(content, marker)
		if idx < 0 {
			continue
		}
		rest := content[idx+len(marker):]
		for line := range strings.SplitSeq(rest, "\n") {
			trimmed := strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(line), "-"))
			if trimmed == "" {
				continue
			}
			if filepath.IsAbs(trimmed) {
				return trimmed
			}
			break
		}
	}
	return ""
}

type jsonlSessionMeta struct {
	id        string
	cwd       string
	createdAt time.Time
}

func snapshotJSONLSessionIDs(ctx context.Context, root string) []string {
	if root == "" {
		return nil
	}
	var ids []string
	seen := make(map[string]bool)
	_ = filepath.WalkDir(root, func(path string, d fs.DirEntry, walkErr error) error {
		if ctx != nil && ctx.Err() != nil {
			return ctx.Err()
		}
		if walkErr != nil || d.IsDir() || !strings.HasSuffix(d.Name(), ".jsonl") {
			return nil
		}
		meta := extractSessionMetaFromJSONL(path)
		id := meta.id
		if id == "" {
			if m := uuidFindRE.FindString(filepath.Base(path)); m != "" {
				id = strings.ToLower(m)
			}
		}
		if id != "" && !seen[id] {
			seen[id] = true
			ids = append(ids, id)
		}
		return nil
	})
	return ids
}

func scanNewestJSONLSession(ctx context.Context, root string, since time.Time, scope discoveryScope) (string, error) {
	if root == "" || !scope.hasTargetDir() {
		return "", nil
	}
	cutoff := since.Add(-time.Second)
	createCutoff := since.Add(-2 * time.Second)
	var matchedID string
	matchedIDs := make(map[string]bool)

	err := filepath.WalkDir(root, func(path string, d fs.DirEntry, walkErr error) error {
		if ctx != nil && ctx.Err() != nil {
			return ctx.Err()
		}
		if walkErr != nil {
			return nil
		}
		if d.IsDir() || !strings.HasSuffix(d.Name(), ".jsonl") {
			return nil
		}
		info, err := d.Info()
		if err != nil {
			return nil
		}
		if !since.IsZero() && info.ModTime().Before(cutoff) {
			return nil
		}

		meta := extractSessionMetaFromJSONL(path)
		id := meta.id
		if id == "" {
			if m := uuidFindRE.FindString(filepath.Base(path)); m != "" {
				id = strings.ToLower(m)
			}
		}
		if id == "" || scope.isExcluded(id) {
			return nil
		}
		if !since.IsZero() && !meta.createdAt.IsZero() && meta.createdAt.Before(createCutoff) {
			return nil
		}

		match := scope.dirMatch(meta.cwd)
		if match == 0 {
			match = scope.encodedParentMatch(path, root)
		}
		if match <= 0 {
			return nil
		}
		matchedIDs[id] = true
		matchedID = id
		return nil
	})
	if err != nil {
		return "", err
	}
	if len(matchedIDs) != 1 {
		return "", nil
	}
	return matchedID, nil
}

func extractSessionMetaFromJSONL(path string) jsonlSessionMeta {
	f, err := os.Open(path)
	if err != nil {
		return jsonlSessionMeta{}
	}
	defer func() { _ = f.Close() }()

	scanner := bufio.NewScanner(f)
	scanner.Buffer(make([]byte, 0, 16*1024), 1024*1024)
	var out jsonlSessionMeta
	for i := 0; i < 8 && scanner.Scan(); i++ {
		var line struct {
			ID          string `json:"id"`
			SessionID   string `json:"sessionId"`
			CWD         string `json:"cwd"`
			ProjectRoot string `json:"projectRoot"`
			Workspace   string `json:"workspace"`
			Timestamp   string `json:"timestamp"`
			CreatedAt   string `json:"createdAt"`
			Payload     struct {
				ID          string `json:"id"`
				CWD         string `json:"cwd"`
				ProjectRoot string `json:"projectRoot"`
				Timestamp   string `json:"timestamp"`
			} `json:"payload"`
		}
		if json.Unmarshal(scanner.Bytes(), &line) != nil {
			continue
		}
		if out.id == "" {
			cand := cmp.Or(strings.TrimSpace(line.Payload.ID), strings.TrimSpace(line.SessionID), strings.TrimSpace(line.ID))
			if isValidSessionToken(cand) {
				out.id = cand
			}
		}
		if out.cwd == "" {
			out.cwd = cmp.Or(
				strings.TrimSpace(line.Payload.CWD),
				strings.TrimSpace(line.Payload.ProjectRoot),
				strings.TrimSpace(line.CWD),
				strings.TrimSpace(line.ProjectRoot),
				strings.TrimSpace(line.Workspace),
			)
		}
		if out.createdAt.IsZero() {
			out.createdAt = parseDiscoveryTime(cmp.Or(line.Payload.Timestamp, line.Timestamp, line.CreatedAt))
		}
		if out.id != "" && out.cwd != "" && !out.createdAt.IsZero() {
			break
		}
	}
	return out
}
