package e2e_test

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"filippo.io/age"
	"github.com/creack/pty"
)

// allLaunchableHarnesses lists the 12 launchable harnesses in aide.
var allLaunchableHarnesses = []string{
	"agy",
	"aider",
	"amp",
	"claude",
	"codex",
	"copilot",
	"cursor-agent",
	"gemini",
	"goose",
	"omp",
	"opencode",
	"pi",
}

// shortTempDir allocates a short symlink-resolved temporary directory so
// Unix domain sockets (api.sock, rex/herdr/tmux sockets) remain well below
// macOS's 104-byte sun_path limit.
func shortTempDir(t *testing.T) string {
	t.Helper()
	base := ""
	tmp := os.TempDir()
	resolvedTmp, rerr := filepath.EvalSymlinks(tmp)
	if len(tmp) > 45 || rerr != nil || len(resolvedTmp) > 53 {
		base = "/tmp"
	}
	raw, err := os.MkdirTemp(base, "ae-*")
	if err != nil {
		t.Fatalf("shortTempDir: os.MkdirTemp: %v", err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(raw) })

	resolved, err := filepath.EvalSymlinks(raw)
	if err != nil {
		t.Fatalf("shortTempDir: EvalSymlinks(%q): %v", raw, err)
	}
	return resolved
}

// e2eEnv holds an isolated filesystem and environment configuration for aide subprocesses.
type e2eEnv struct {
	Root       string
	Home       string
	ConfigHome string
	StateHome  string
	DataHome   string
	CacheHome  string
	RuntimeDir string
	TmpDir     string
	BinDir     string
	ExtraEnv   map[string]string
	StripVars  map[string]bool
	PrependBin bool
}

func newE2EEnv(t *testing.T) *e2eEnv {
	t.Helper()
	root := shortTempDir(t)
	e := &e2eEnv{
		Root:       root,
		Home:       filepath.Join(root, "h"),
		ConfigHome: filepath.Join(root, "c"),
		StateHome:  filepath.Join(root, "s"),
		DataHome:   filepath.Join(root, "d"),
		CacheHome:  filepath.Join(root, "k"),
		RuntimeDir: filepath.Join(root, "r"),
		TmpDir:     filepath.Join(root, "t"),
		BinDir:     filepath.Join(root, "b"),
		ExtraEnv:   map[string]string{"AIDE_LAUNCH_HUD_TIMEOUT": "1ms"},
		StripVars:  make(map[string]bool),
		PrependBin: true,
	}
	for _, dir := range []string{
		e.Home, e.ConfigHome, e.StateHome, e.DataHome,
		e.CacheHome, e.RuntimeDir, e.TmpDir, e.BinDir,
	} {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatalf("mkdir %q: %v", dir, err)
		}
	}
	return e
}

var strippedEnvPrefixes = []string{
	"HERDR_",
	"REX_",
	"WEZTERM_",
	"ZELLIJ",
	"KITTY_",
	"AIDE_GW_",
	"SOPS_AGE_KEY",
}

var strippedEnvExact = map[string]bool{
	"TMUX":                        true,
	"TMUX_PANE":                   true,
	"TMUX_TMPDIR":                 true,
	"OSC7577_TOKEN":               true,
	"ANTHROPIC_API_KEY":           true,
	"OPENAI_API_KEY":              true,
	"CLAUDE_CONFIG_DIR":           true,
	"CODEX_HOME":                  true,
	"COPILOT_HOME":                true,
	"GEMINI_HOME":                 true,
	"GEMINI_CLI_HOME":             true,
	"OPENCODE_CONFIG_DIR":         true,
	"OPENCODE_CONFIG":             true,
	"OPENCODE_CONFIG_CONTENT":     true,
	"OPENCODE_DB":                 true,
	"PI_CODING_AGENT_DIR":         true,
	"PI_CODING_AGENT_SESSION_DIR": true,
	"PI_CONFIG_DIR":               true,
	"OMP_PROFILE":                 true,
	"PI_PROFILE":                  true,
	"PI_CONFIG_FILES":             true,
	"CURSOR_CONFIG_DIR":           true,
	"AMP_HOME":                    true,
	"GOOSE_PATH_ROOT":             true,
	"AIDE_FORMAT":                 true,
	"AIDE_INFO_STYLE":             true,
	"AIDE_LAUNCH_HUD_TIMEOUT":     true,
	"AIDE_PROFILE":                true,
	"AIDE_SANDBOX":                true,
	"AIDE_RUNTIME_DIR":            true,
	"GIT_DIR":                     true,
	"GIT_WORK_TREE":               true,
	"GIT_COMMON_DIR":              true,
	"GIT_INDEX_FILE":              true,
	"HOME":                        true,
	"XDG_CONFIG_HOME":             true,
	"XDG_STATE_HOME":              true,
	"XDG_DATA_HOME":               true,
	"XDG_CACHE_HOME":              true,
	"XDG_RUNTIME_DIR":             true,
	"TMPDIR":                      true,
	"GIT_CONFIG_GLOBAL":           true,
	"GIT_CONFIG_NOSYSTEM":         true,
}

func shouldStripInheritedEnv(key string) bool {
	if strippedEnvExact[key] {
		return true
	}
	for _, p := range strippedEnvPrefixes {
		if strings.HasPrefix(key, p) {
			return true
		}
	}
	return false
}

func (e *e2eEnv) envSlice() []string {
	envMap := make(map[string]string)
	var order []string
	set := func(k, v string) {
		if _, ok := envMap[k]; !ok {
			order = append(order, k)
		}
		envMap[k] = v
	}

	for _, kv := range os.Environ() {
		k, v, ok := strings.Cut(kv, "=")
		if !ok || shouldStripInheritedEnv(k) || e.StripVars[k] {
			continue
		}
		set(k, v)
	}

	if envMap["TERM"] == "" {
		set("TERM", "xterm-256color")
	}
	if envMap["LANG"] == "" {
		set("LANG", "C.UTF-8")
	}
	if e.PrependBin {
		curPath := envMap["PATH"]
		if curPath != "" {
			set("PATH", e.BinDir+string(os.PathListSeparator)+curPath)
		} else {
			set("PATH", e.BinDir)
		}
	}

	set("HOME", e.Home)
	set("XDG_CONFIG_HOME", e.ConfigHome)
	set("XDG_STATE_HOME", e.StateHome)
	set("XDG_DATA_HOME", e.DataHome)
	set("XDG_CACHE_HOME", e.CacheHome)
	set("XDG_RUNTIME_DIR", e.RuntimeDir)
	set("TMPDIR", e.TmpDir)
	set("GIT_CONFIG_GLOBAL", "/dev/null")
	set("GIT_CONFIG_NOSYSTEM", "1")
	set("GIT_AUTHOR_NAME", "e2e-test")
	set("GIT_AUTHOR_EMAIL", "e2e@example.com")
	set("GIT_COMMITTER_NAME", "e2e-test")
	set("GIT_COMMITTER_EMAIL", "e2e@example.com")

	for k, v := range e.ExtraEnv {
		set(k, v)
	}

	out := make([]string, 0, len(order))
	for _, k := range order {
		out = append(out, k+"="+envMap[k])
	}
	return out
}

func (e *e2eEnv) configDir() string {
	return filepath.Join(e.ConfigHome, "aide")
}

func (e *e2eEnv) stateDir() string {
	return filepath.Join(e.StateHome, "aide")
}

func (e *e2eEnv) dataDir() string {
	return filepath.Join(e.DataHome, "aide")
}

func (e *e2eEnv) cacheDir() string {
	return filepath.Join(e.CacheHome, "aide")
}

func (e *e2eEnv) writeGlobalConfig(t *testing.T, content string) string {
	t.Helper()
	dir := e.configDir()
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatalf("mkdir %q: %v", dir, err)
	}
	p := filepath.Join(dir, "config.yaml")
	if err := os.WriteFile(p, []byte(content), 0o600); err != nil {
		t.Fatalf("write %q: %v", p, err)
	}
	return p
}

func (e *e2eEnv) writeProfile(t *testing.T, name, content string) string {
	t.Helper()
	dir := filepath.Join(e.configDir(), "profiles")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatalf("mkdir %q: %v", dir, err)
	}
	p := filepath.Join(dir, name+".yaml")
	if err := os.WriteFile(p, []byte(content), 0o600); err != nil {
		t.Fatalf("write %q: %v", p, err)
	}
	return p
}

func (e *e2eEnv) writeSandboxConfig(t *testing.T, content string) string {
	t.Helper()
	dir := e.configDir()
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatalf("mkdir %q: %v", dir, err)
	}
	p := filepath.Join(dir, "sandbox.yaml")
	if err := os.WriteFile(p, []byte(content), 0o600); err != nil {
		t.Fatalf("write %q: %v", p, err)
	}
	return p
}

func (e *e2eEnv) writeProjectConfig(t *testing.T, dir, content string) string {
	t.Helper()
	p := filepath.Join(dir, ".aide.yaml")
	if err := os.WriteFile(p, []byte(content), 0o600); err != nil {
		t.Fatalf("write %q: %v", p, err)
	}
	return p
}

func (e *e2eEnv) cmd(t *testing.T, dir string, args ...string) *exec.Cmd {
	t.Helper()
	c := exec.Command(aideBin, args...)
	c.Dir = dir
	c.Env = e.envSlice()
	return c
}

func (e *e2eEnv) runAide(t *testing.T, dir string, args ...string) (string, string, int) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()

	c := exec.CommandContext(ctx, aideBin, args...)
	c.Dir = dir
	c.Env = e.envSlice()
	var stdout, stderr bytes.Buffer
	c.Stdout = &stdout
	c.Stderr = &stderr
	err := c.Run()
	return stdout.String(), stderr.String(), exitCodeFromErr(err)
}

func (e *e2eEnv) runAideStdin(t *testing.T, dir, stdinData string, args ...string) (string, string, int) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()

	c := exec.CommandContext(ctx, aideBin, args...)
	c.Dir = dir
	c.Env = e.envSlice()
	c.Stdin = strings.NewReader(stdinData)
	var stdout, stderr bytes.Buffer
	c.Stdout = &stdout
	c.Stderr = &stderr
	err := c.Run()
	return stdout.String(), stderr.String(), exitCodeFromErr(err)
}

func (e *e2eEnv) trustProject(t *testing.T, dir string, target ...string) {
	t.Helper()
	args := append([]string{"trust"}, target...)
	stdout, stderr, code := e.runAide(t, dir, args...)
	if code != 0 {
		t.Fatalf("aide trust failed (code %d): stdout=%q stderr=%q", code, stdout, stderr)
	}
}

func exitCodeFromErr(err error) int {
	if err == nil {
		return 0
	}
	var exitErr *exec.ExitError
	if errors.As(err, &exitErr) {
		return exitErr.ExitCode()
	}
	return -1
}

// initGitRepo creates an isolated git repository with an initial empty commit.
func (e *e2eEnv) initGitRepo(t *testing.T, dir string) string {
	t.Helper()
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatalf("mkdir git repo %q: %v", dir, err)
	}
	e.runGit(t, dir, "init", "-q")
	e.runGit(t, dir, "commit", "-q", "--allow-empty", "-m", "init")
	resolved, err := filepath.EvalSymlinks(dir)
	if err != nil {
		return dir
	}
	return resolved
}

func (e *e2eEnv) addGitWorktree(t *testing.T, mainDir, wtDir, branch string) string {
	t.Helper()
	e.runGit(t, mainDir, "worktree", "add", "-q", "-b", branch, wtDir)
	resolved, err := filepath.EvalSymlinks(wtDir)
	if err != nil {
		return wtDir
	}
	return resolved
}

func (e *e2eEnv) runGit(t *testing.T, dir string, args ...string) string {
	t.Helper()
	c := exec.Command("git", append([]string{"-C", dir}, args...)...)
	c.Env = e.envSlice()
	out, err := c.CombinedOutput()
	if err != nil {
		t.Fatalf("git %v in %q failed: %v\n%s", args, dir, err, string(out))
	}
	return string(out)
}

// stubSpec configures a generated stub harness script.
type stubSpec struct {
	Name            string
	BinDir          string // defaults to e.BinDir
	LogFile         string // path to write invocation log
	EmitStdout      string
	EmitStderr      string
	EmitOSC7577Body string // if non-empty, emits raw OSC 7577 sequence
	UseEnvToken7577 string // if non-empty, signs a child OSC 7577 with $OSC7577_TOKEN and this session ID
	IgnoreSIGTERM   bool
	KeepAlive       bool
	EchoStdin       bool
	ReportWinsize   bool
	CheckFD3        bool
	ProbeReadPaths  []string
	ProbeWritePaths []string
	ProbeDeniedDirs []string
	ProbeSockets    []string
	ExitCode        int
}

func (e *e2eEnv) installStub(t *testing.T, spec stubSpec) string {
	t.Helper()
	dir := spec.BinDir
	if dir == "" {
		dir = e.BinDir
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatalf("mkdir stub dir %q: %v", dir, err)
	}
	p := filepath.Join(dir, spec.Name)
	var localProbe string
	if (spec.CheckFD3 || len(spec.ProbeSockets) > 0) && probeBin != "" {
		localProbe = filepath.Join(dir, "e2eprobe")
		if _, statErr := os.Stat(localProbe); os.IsNotExist(statErr) {
			if linkErr := os.Link(probeBin, localProbe); linkErr != nil {
				data, rerr := os.ReadFile(probeBin)
				if rerr != nil {
					t.Fatalf("read e2eprobe: %v", rerr)
				}
				if werr := os.WriteFile(localProbe, data, 0o755); werr != nil {
					t.Fatalf("write e2eprobe: %v", werr)
				}
			}
		}
	}

	var sb strings.Builder
	sb.WriteString("#!/bin/sh\n")
	if spec.IgnoreSIGTERM {
		sb.WriteString("trap '' TERM\n")
	} else {
		sb.WriteString("trap 'exit 0' TERM INT HUP\n")
	}
	if spec.LogFile != "" {
		fmt.Fprintf(&sb, "LOG=%s\n", shellQuote(spec.LogFile))
		sb.WriteString("{\n")
		sb.WriteString("  printf 'PID=%s\\n' \"$$\"\n")
		sb.WriteString("  printf 'PWD=%s\\n' \"$(pwd)\"\n")
		sb.WriteString("  printf 'ARGC=%s\\n' \"$#\"\n")
		sb.WriteString("  i=0\n")
		sb.WriteString("  for a in \"$@\"; do\n")
		sb.WriteString("    printf 'ARG_%d=%s\\n' \"$i\" \"$a\"\n")
		sb.WriteString("    i=$((i + 1))\n")
		sb.WriteString("  done\n")
		sb.WriteString("  env | sort | sed 's/^/ENV:/'\n")
		if spec.CheckFD3 && localProbe == "" {
			sb.WriteString("  for fd in 3 4 5 6 7 8 9 10 11 12; do\n")
			sb.WriteString("    tfd=9\n")
			sb.WriteString("    [ \"$fd\" = \"9\" ] && tfd=8\n")
			sb.WriteString("    if (eval \"exec $tfd<&$fd\") 2>/dev/null; then\n")
			sb.WriteString("      printf 'FD_OPEN=%d\\n' \"$fd\"\n")
			sb.WriteString("    fi\n")
			sb.WriteString("  done\n")
		}
		sb.WriteString("} >> \"$LOG\"\n")
		if spec.CheckFD3 && localProbe != "" {
			// Run FD probe outside the compound `{ ... } >> "$LOG"` block so
			// macOS /bin/sh (bash 3.2) does not open internal saved redirect FDs
			// (e.g. FDs 9/10/11) during the check, and after `PID=$$` so
			// parseStubLogGenerations attaches FD_OPEN lines to this generation.
			fmt.Fprintf(&sb, "%s fds >> \"$LOG\"\n", shellQuote(localProbe))
		}
	}
	if spec.ReportWinsize {
		sb.WriteString("stty size 2>/dev/null || true\n")
	}
	for _, rp := range spec.ProbeReadPaths {
		fmt.Fprintf(&sb, "if cat %s >/dev/null 2>&1; then printf 'READ_OK:%s\\n'; else printf 'READ_ERR:%s\\n'; fi\n",
			shellQuote(rp), rp, rp)
	}
	for _, wp := range spec.ProbeWritePaths {
		fmt.Fprintf(&sb, "if (printf 'x' >> %s) 2>/dev/null; then printf 'WRITE_OK:%s\\n'; else printf 'WRITE_ERR:%s\\n'; fi\n",
			shellQuote(wp), wp, wp)
	}
	for _, dp := range spec.ProbeDeniedDirs {
		fmt.Fprintf(&sb, "if ls -A %s >/dev/null 2>&1; then printf 'DIR_OK:%s\\n'; else printf 'DIR_ERR:%s\\n'; fi\n",
			shellQuote(dp), dp, dp)
	}
	for _, sp := range spec.ProbeSockets {
		qsp := shellQuote(sp)
		if localProbe != "" {
			fmt.Fprintf(&sb,
				"if %s sock %s >/dev/null 2>&1; then printf 'SOCK_OK:%s\\n'; else printf 'SOCK_ERR:%s\\n'; fi\n",
				shellQuote(localProbe), qsp, sp, sp)
			continue
		}
		fmt.Fprintf(&sb,
			"if (if command -v python3 >/dev/null 2>&1; then python3 -c 'import socket,sys; s=socket.socket(socket.AF_UNIX,socket.SOCK_STREAM); s.settimeout(2); s.connect(sys.argv[1]); s.close()' %s; "+
				"elif command -v nc >/dev/null 2>&1; then nc -U -z %s; "+
				"else exit 1; fi) >/dev/null 2>&1; then printf 'SOCK_OK:%s\\n'; else printf 'SOCK_ERR:%s\\n'; fi\n",
			qsp, qsp, sp, sp)
	}
	if spec.EmitStdout != "" {
		fmt.Fprintf(&sb, "printf '%%s\\n' %s\n", shellQuote(spec.EmitStdout))
	}
	if spec.EmitStderr != "" {
		fmt.Fprintf(&sb, "printf '%%s\\n' %s >&2\n", shellQuote(spec.EmitStderr))
	}
	if spec.EmitOSC7577Body != "" {
		fmt.Fprintf(&sb, "printf '\\033]7577;%s\\033\\\\'\n", spec.EmitOSC7577Body)
	}
	if spec.UseEnvToken7577 != "" {
		b0 := base64.StdEncoding.EncodeToString([]byte(spec.Name))
		b1 := base64.StdEncoding.EncodeToString([]byte("--session"))
		b2 := base64.StdEncoding.EncodeToString([]byte(spec.UseEnvToken7577))
		argvEnc := b0 + "," + b1 + "," + b2
		sb.WriteString("if [ -n \"${OSC7577_TOKEN:-}\" ]; then\n")
		sb.WriteString("  ts=$(date +%s)\n")
		fmt.Fprintf(&sb, "  body=\"pid=$$:time=$ts:argv=%s\"\n", argvEnc)
		sb.WriteString("  mac=''\n")
		sb.WriteString("  if command -v openssl >/dev/null 2>&1; then\n")
		sb.WriteString("    mac=$(printf '%s:%s' \"$body\" \"$OSC7577_TOKEN\" | openssl dgst -sha256 -r | awk '{print $1}')\n")
		sb.WriteString("  elif command -v shasum >/dev/null 2>&1; then\n")
		sb.WriteString("    mac=$(printf '%s:%s' \"$body\" \"$OSC7577_TOKEN\" | shasum -a 256 | awk '{print $1}')\n")
		sb.WriteString("  elif command -v sha256sum >/dev/null 2>&1; then\n")
		sb.WriteString("    mac=$(printf '%s:%s' \"$body\" \"$OSC7577_TOKEN\" | sha256sum | awk '{print $1}')\n")
		sb.WriteString("  fi\n")
		sb.WriteString("  if [ -n \"$mac\" ]; then\n")
		sb.WriteString("    printf '\\033]7577;%s:mac=%s\\033\\\\' \"$body\" \"$mac\"\n")
		sb.WriteString("  fi\n")
		sb.WriteString("fi\n")
	}
	if spec.KeepAlive {
		if spec.EchoStdin {
			sb.WriteString("while IFS= read -r line; do\n")
			if spec.LogFile != "" {
				sb.WriteString("  printf 'STDIN:%s\\n' \"$line\" >> \"$LOG\"\n")
			}
			if spec.ReportWinsize {
				sb.WriteString("  if [ \"$line\" = \"WINSIZE\" ]; then\n")
				sb.WriteString("    ws=$(stty size 2>/dev/null || true)\n")
				sb.WriteString("    printf 'WINSIZE:%s\\n' \"$ws\"\n")
				if spec.LogFile != "" {
					sb.WriteString("    printf 'WINSIZE:%s\\n' \"$ws\" >> \"$LOG\"\n")
				}
				sb.WriteString("  fi\n")
			}
			sb.WriteString("  printf 'ECHO:%s\\n' \"$line\"\n")
			sb.WriteString("  [ \"$line\" = \"QUIT\" ] && break\n")
			sb.WriteString("done\n")
		} else {
			sb.WriteString("while :; do sleep 1 & wait $!; done\n")
		}
	}
	fmt.Fprintf(&sb, "exit %d\n", spec.ExitCode)

	content := sb.String()
	if len(content) > 64*1024 {
		t.Fatalf("stub %q exceeds 64KiB limit (%d bytes)", spec.Name, len(content))
	}
	if err := os.WriteFile(p, []byte(content), 0o755); err != nil {
		t.Fatalf("write stub %q: %v", p, err)
	}
	return p
}

func (e *e2eEnv) installAllHarnessStubs(t *testing.T, logDir string) {
	t.Helper()
	if err := os.MkdirAll(logDir, 0o755); err != nil {
		t.Fatalf("mkdir logDir %q: %v", logDir, err)
	}
	for _, h := range allLaunchableHarnesses {
		e.installStub(t, stubSpec{
			Name:    h,
			LogFile: filepath.Join(logDir, h+".log"),
		})
	}
}

func shellQuote(s string) string {
	return "'" + strings.ReplaceAll(s, "'", "'\"'\"'") + "'"
}

// ptySession drives an aide process attached to a real PTY.
type ptySession struct {
	t    *testing.T
	ptmx *os.File
	cmd  *exec.Cmd

	mu      sync.Mutex
	cond    *sync.Cond
	buf     bytes.Buffer
	done    chan struct{}
	waitErr error
}

func startPTY(t *testing.T, bin string, env []string, dir string, rows, cols uint16, args ...string) *ptySession {
	t.Helper()
	cmd := exec.Command(bin, args...)
	cmd.Dir = dir
	cmd.Env = env

	ptmx, err := pty.StartWithSize(cmd, &pty.Winsize{Rows: rows, Cols: cols})
	if err != nil {
		t.Fatalf("pty.StartWithSize(%s %v): %v", bin, args, err)
	}

	s := &ptySession{
		t:    t,
		ptmx: ptmx,
		cmd:  cmd,
		done: make(chan struct{}),
	}
	s.cond = sync.NewCond(&s.mu)
	readDone := make(chan struct{})

	go func() {
		defer close(readDone)
		tmp := make([]byte, 4096)
		for {
			n, rerr := ptmx.Read(tmp)
			if n > 0 {
				s.mu.Lock()
				s.buf.Write(tmp[:n])
				s.cond.Broadcast()
				s.mu.Unlock()
			}
			if rerr != nil {
				if !errors.Is(rerr, io.EOF) {
					s.mu.Lock()
					s.cond.Broadcast()
					s.mu.Unlock()
				}
				return
			}
		}
	}()

	go func() {
		err := cmd.Wait()
		select {
		case <-readDone:
		case <-time.After(250 * time.Millisecond):
		}
		s.mu.Lock()
		s.waitErr = err
		s.mu.Unlock()
		close(s.done)
	}()

	t.Cleanup(func() {
		if cmd.Process != nil {
			_ = cmd.Process.Signal(syscall.SIGKILL)
		}
		_ = ptmx.Close()
		select {
		case <-s.done:
		case <-time.After(2 * time.Second):
		}
	})

	return s
}

func (s *ptySession) Resize(rows, cols uint16) error {
	return pty.Setsize(s.ptmx, &pty.Winsize{Rows: rows, Cols: cols})
}

func (s *ptySession) WriteBytes(b []byte) error {
	_, err := s.ptmx.Write(b)
	return err
}

func (s *ptySession) SendBracketedPaste(payload []byte) error {
	var msg bytes.Buffer
	msg.WriteString("\x1b[200~")
	msg.Write(payload)
	msg.WriteString("\x1b[201~")
	return s.WriteBytes(msg.Bytes())
}

func (s *ptySession) Snapshot() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.buf.String()
}

func (s *ptySession) SnapshotLen() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.buf.Len()
}

func (s *ptySession) WaitForOutputAfter(substr string, startOffset int, timeout time.Duration) (string, bool) {
	deadline := time.Now().Add(timeout)
	s.mu.Lock()
	defer s.mu.Unlock()
	for {
		snap := s.buf.String()
		off := startOffset
		if off < 0 {
			off = 0
		}
		if off > len(snap) {
			off = len(snap)
		}
		if strings.Contains(snap[off:], substr) {
			return snap, true
		}
		rem := time.Until(deadline)
		if rem <= 0 {
			return snap, false
		}
		timer := time.AfterFunc(rem, func() {
			s.mu.Lock()
			s.cond.Broadcast()
			s.mu.Unlock()
		})
		s.cond.Wait()
		timer.Stop()
	}
}

func (s *ptySession) WaitForRestartMarker(restartOff int, marker string, timeout time.Duration) (string, bool) {
	deadline := time.Now().Add(timeout)
	// Matches both same-harness ("↻ Restarting ...") and harness-switch ("↻ Switching ...") banners.
	const bannerPrefix = "↻ "
	snap, ok := s.WaitForOutputAfter(bannerPrefix, restartOff, timeout)
	if !ok {
		return snap, false
	}
	clamped := restartOff
	if clamped < 0 {
		clamped = 0
	}
	if clamped > len(snap) {
		clamped = len(snap)
	}
	relIdx := strings.Index(snap[clamped:], bannerPrefix)
	if relIdx < 0 {
		return snap, false
	}
	afterBannerOff := clamped + relIdx + len(bannerPrefix)
	rem := time.Until(deadline)
	if rem < 0 {
		rem = 0
	}
	return s.WaitForOutputAfter(marker, afterBannerOff, rem)
}

func (s *ptySession) WaitForOutput(substr string, timeout time.Duration) (string, bool) {
	deadline := time.Now().Add(timeout)
	s.mu.Lock()
	defer s.mu.Unlock()
	for !strings.Contains(s.buf.String(), substr) {
		rem := time.Until(deadline)
		if rem <= 0 {
			return s.buf.String(), false
		}
		timer := time.AfterFunc(rem, func() {
			s.mu.Lock()
			s.cond.Broadcast()
			s.mu.Unlock()
		})
		s.cond.Wait()
		timer.Stop()
	}
	return s.buf.String(), true
}

func (s *ptySession) WaitForOutputCount(substr string, want int, timeout time.Duration) (string, bool) {
	deadline := time.Now().Add(timeout)
	s.mu.Lock()
	defer s.mu.Unlock()
	for strings.Count(s.buf.String(), substr) < want {
		rem := time.Until(deadline)
		if rem <= 0 {
			return s.buf.String(), false
		}
		timer := time.AfterFunc(rem, func() {
			s.mu.Lock()
			s.cond.Broadcast()
			s.mu.Unlock()
		})
		s.cond.Wait()
		timer.Stop()
	}
	return s.buf.String(), true
}

func (s *ptySession) WaitExit(timeout time.Duration) (int, error) {
	select {
	case <-s.done:
		s.mu.Lock()
		err := s.waitErr
		s.mu.Unlock()
		return exitCodeFromErr(err), err
	case <-time.After(timeout):
		return -1, fmt.Errorf("timed out waiting for process exit after %v", timeout)
	}
}

var (
	liveSandboxOnce sync.Once
	liveSandboxOK   bool
)

// canRunLiveSandbox probes whether an OS-sandboxed child can run in the current
// environment (always true on Linux; checks nested sandbox-exec support on macOS).
func canRunLiveSandbox() bool {
	liveSandboxOnce.Do(func() {
		if runtime.GOOS != "darwin" {
			liveSandboxOK = true
			return
		}
		cmd := exec.Command("sandbox-exec", "-p", "(version 1)(allow default)", "/usr/bin/true")
		liveSandboxOK = cmd.Run() == nil
	})
	return liveSandboxOK
}

// requireLiveSandbox skips tests that spawn an OS-sandboxed child when the
// test runner itself executes inside a nested Seatbelt sandbox on macOS.
func requireLiveSandbox(t *testing.T) {
	t.Helper()
	if !canRunLiveSandbox() {
		t.Skip("OS sandbox-exec cannot nest inside an already-sandboxed test runner")
	}
}

// oscFrame represents a parsed OSC 7577 or OSC 7501 frame.
type oscFrame struct {
	Code   string
	Raw    string
	Fields map[string]string
}

var oscSeqRe = regexp.MustCompile(`\x1b\](7577|7501);([^\x07\x1b]*)(?:\x07|\x1b\\)`)

func parseOSCFrames(data []byte) []oscFrame {
	matches := oscSeqRe.FindAllSubmatch(data, -1)
	out := make([]oscFrame, 0, len(matches))
	for _, m := range matches {
		code := string(m[1])
		body := string(m[2])
		fields := make(map[string]string)
		for _, part := range strings.Split(body, ":") {
			k, v, ok := strings.Cut(part, "=")
			if ok {
				fields[k] = v
			}
		}
		out = append(out, oscFrame{
			Code:   code,
			Raw:    string(m[0]),
			Fields: fields,
		})
	}
	return out
}

func decodeBase64Field(val string) (string, error) {
	encodings := []*base64.Encoding{
		base64.StdEncoding,
		base64.RawStdEncoding,
		base64.URLEncoding,
		base64.RawURLEncoding,
	}
	for _, enc := range encodings {
		if b, err := enc.DecodeString(val); err == nil {
			return string(b), nil
		}
	}
	return "", fmt.Errorf("invalid base64 value %q", val)
}

// syntheticToken creates a random URL-safe token at runtime so no static
// key/token literals appear in source files.
func syntheticToken(nBytes int) string {
	buf := make([]byte, nBytes)
	if _, err := rand.Read(buf); err != nil {
		return "tok-" + strconv.FormatInt(time.Now().UnixNano(), 36)
	}
	return base64.RawURLEncoding.EncodeToString(buf)
}

func syntheticSecret(label string) string {
	return label + "-val-" + syntheticToken(12)
}

func assertFileMode(t *testing.T, path string, want os.FileMode) {
	t.Helper()
	info, err := os.Stat(path)
	if err != nil {
		t.Fatalf("stat %q: %v", path, err)
	}
	if got := info.Mode().Perm(); got != want {
		t.Fatalf("%q permissions = %04o, want %04o", path, got, want)
	}
}

func mustReadFile(t *testing.T, path string) string {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read %q: %v", path, err)
	}
	return string(b)
}

type stubLog struct {
	PID     int
	PWD     string
	Args    []string
	Env     map[string]string
	OpenFDs []int
	Stdin   []string
}

func parseStubLog(t *testing.T, path string) stubLog {
	t.Helper()
	gens := parseStubLogGenerations(t, path)
	if len(gens) == 0 {
		return stubLog{Env: make(map[string]string)}
	}
	return gens[len(gens)-1]
}

func parseStubLogGenerations(t *testing.T, path string) []stubLog {
	t.Helper()
	raw := mustReadFile(t, path)
	var gens []stubLog
	var cur *stubLog
	for _, line := range strings.Split(raw, "\n") {
		if strings.HasPrefix(line, "PID=") {
			gens = append(gens, stubLog{Env: make(map[string]string)})
			cur = &gens[len(gens)-1]
			cur.PID, _ = strconv.Atoi(strings.TrimPrefix(line, "PID="))
			continue
		}
		if cur == nil {
			continue
		}
		switch {
		case strings.HasPrefix(line, "PWD="):
			cur.PWD = strings.TrimPrefix(line, "PWD=")
		case strings.HasPrefix(line, "ARG_"):
			_, val, ok := strings.Cut(line, "=")
			if ok {
				cur.Args = append(cur.Args, val)
			}
		case strings.HasPrefix(line, "ENV:"):
			kv := strings.TrimPrefix(line, "ENV:")
			k, v, ok := strings.Cut(kv, "=")
			if ok {
				cur.Env[k] = v
			}
		case strings.HasPrefix(line, "FD_OPEN="):
			fd, err := strconv.Atoi(strings.TrimPrefix(line, "FD_OPEN="))
			if err == nil {
				cur.OpenFDs = append(cur.OpenFDs, fd)
			}
		case strings.HasPrefix(line, "STDIN:"):
			cur.Stdin = append(cur.Stdin, strings.TrimPrefix(line, "STDIN:"))
		}
	}
	return gens
}

func listSessionFiles(t *testing.T, env *e2eEnv) []string {
	t.Helper()
	dir := filepath.Join(env.stateDir(), "sessions")
	entries, err := os.ReadDir(dir)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		t.Fatalf("readdir %q: %v", dir, err)
	}
	var out []string
	for _, ent := range entries {
		if !ent.IsDir() && strings.HasSuffix(ent.Name(), ".json") {
			out = append(out, filepath.Join(dir, ent.Name()))
		}
	}
	return out
}

func findDiagnoseReports(t *testing.T, env *e2eEnv) []string {
	t.Helper()
	dir := filepath.Join(env.cacheDir(), "diagnose")
	entries, err := os.ReadDir(dir)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		t.Fatalf("readdir %q: %v", dir, err)
	}
	var out []string
	for _, ent := range entries {
		if !ent.IsDir() && strings.HasSuffix(ent.Name(), ".md") {
			out = append(out, filepath.Join(dir, ent.Name()))
		}
	}
	return out
}

func muxIsolationPaths(t *testing.T, env *e2eEnv) (tmuxDir, herdrSock, rexSock string) {
	t.Helper()
	sockRoot := shortTempDir(t)
	tmuxDir = filepath.Join(sockRoot, "tm")
	if err := os.MkdirAll(tmuxDir, 0o700); err != nil {
		t.Fatalf("mkdir tmuxDir: %v", err)
	}
	herdrSock = filepath.Join(sockRoot, "h.sock")
	rexSock = filepath.Join(sockRoot, "r.sock")
	env.ExtraEnv["TMUX_TMPDIR"] = tmuxDir
	env.ExtraEnv["HERDR_SOCKET_PATH"] = herdrSock
	env.ExtraEnv["HERDR_CONFIG_PATH"] = filepath.Join(sockRoot, "h.toml")
	env.ExtraEnv["REX_SERVER"] = "unix://" + rexSock
	env.ExtraEnv["REX_AUTOSTART"] = "0"
	env.ExtraEnv["REX_CONFIG"] = filepath.Join(sockRoot, "r.lua")
	return tmuxDir, herdrSock, rexSock
}

func createUnixListener(t *testing.T, sockPath string) net.Listener {
	t.Helper()
	if len(sockPath) >= 100 {
		t.Fatalf("socket path %q too long (%d bytes)", sockPath, len(sockPath))
	}
	if err := os.MkdirAll(filepath.Dir(sockPath), 0o700); err != nil {
		t.Fatalf("mkdir socket dir: %v", err)
	}
	ln, err := net.Listen("unix", sockPath)
	if err != nil {
		t.Fatalf("net.Listen(unix, %q): %v", sockPath, err)
	}
	done := make(chan struct{})
	go func() {
		defer close(done)
		for {
			conn, aerr := ln.Accept()
			if aerr != nil {
				return
			}
			_ = conn.Close()
		}
	}()
	t.Cleanup(func() {
		_ = ln.Close()
		<-done
	})
	return ln
}

func seedSopsStore(t *testing.T, env *e2eEnv, storeName, keyName, secretVal string) {
	t.Helper()
	idKey, err := age.GenerateX25519Identity()
	if err != nil {
		t.Fatalf("GenerateX25519Identity: %v", err)
	}
	keyFile := filepath.Join(env.Root, "age-keys.txt")
	if werr := os.WriteFile(keyFile, []byte(idKey.String()+"\n"), 0o600); werr != nil {
		t.Fatalf("write age key: %v", werr)
	}
	env.ExtraEnv["SOPS_AGE_KEY_FILE"] = keyFile

	editorScript := filepath.Join(env.BinDir, "e2e-editor-"+storeName)
	editorBody := fmt.Sprintf("#!/bin/sh\nprintf '%s: %%s\\n' %s > \"$1\"\n", keyName, shellQuote(secretVal))
	if werr := os.WriteFile(editorScript, []byte(editorBody), 0o755); werr != nil {
		t.Fatalf("write editor: %v", werr)
	}
	prevEditor, hadEditor := env.ExtraEnv["EDITOR"]
	env.ExtraEnv["EDITOR"] = editorScript
	_, cerr, ccode := env.runAide(t, env.Root, "secrets", "create", storeName, "--age-key", idKey.Recipient().String())
	if hadEditor {
		env.ExtraEnv["EDITOR"] = prevEditor
	} else {
		delete(env.ExtraEnv, "EDITOR")
	}
	if ccode != 0 {
		t.Fatalf("aide secrets create %s failed (%d): %s", storeName, ccode, cerr)
	}
}

// ============================================================================
// E2E-M2 Helpers: ctl/<pid>/meta.json, api.sock + HMAC, ccusage, 6-mux, ANSI
// ============================================================================

type ctlPanes struct {
	RexBlock    string `json:"rex_block"`
	HerdrPane   string `json:"herdr_pane"`
	TmuxPane    string `json:"tmux_pane"`
	WeztermPane string `json:"wezterm_pane"`
	ZellijPane  string `json:"zellij_pane"`
	KittyWindow string `json:"kitty_window"`
}

type ctlMeta struct {
	SchemaVersion    int      `json:"schema_version"`
	PID              int      `json:"pid"`
	StartTime        int64    `json:"start_time"`
	AideSessionID    string   `json:"aide_session_id"`
	Socket           string   `json:"socket"`
	CWD              string   `json:"cwd"`
	ProjectRoot      string   `json:"project_root"`
	Profile          string   `json:"profile"`
	Harness          string   `json:"harness"`
	HarnessSessionID string   `json:"harness_session_id"`
	TTY              string   `json:"tty"`
	Panes            ctlPanes `json:"panes"`
}

func ctlMetaPath(env *e2eEnv, pid int) string {
	return filepath.Join(env.stateDir(), "ctl", strconv.Itoa(pid), "meta.json")
}

func readCtlMeta(t *testing.T, path string) ctlMeta {
	t.Helper()
	raw := mustReadFile(t, path)
	var m ctlMeta
	if err := json.Unmarshal([]byte(raw), &m); err != nil {
		t.Fatalf("unmarshal ctl meta %q: %v\nraw=%s", path, err, raw)
	}
	return m
}

func waitForCtlMeta(t *testing.T, env *e2eEnv, pid int, timeout time.Duration) (ctlMeta, string) {
	t.Helper()
	metaPath := ctlMetaPath(env, pid)
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		raw, err := os.ReadFile(metaPath)
		if err == nil {
			var m ctlMeta
			if jerr := json.Unmarshal(raw, &m); jerr == nil && m.PID == pid {
				if m.Socket != "" {
					if _, serr := os.Stat(m.Socket); serr == nil {
						return m, metaPath
					}
				} else {
					return m, metaPath
				}
			}
		}
		time.Sleep(25 * time.Millisecond)
	}
	t.Fatalf("timed out after %v waiting for %q", timeout, metaPath)
	return ctlMeta{}, ""
}

func listCtlPIDs(t *testing.T, env *e2eEnv) []int {
	t.Helper()
	dir := filepath.Join(env.stateDir(), "ctl")
	entries, err := os.ReadDir(dir)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		t.Fatalf("readdir %q: %v", dir, err)
	}
	var pids []int
	for _, ent := range entries {
		if !ent.IsDir() {
			continue
		}
		if pid, perr := strconv.Atoi(ent.Name()); perr == nil {
			pids = append(pids, pid)
		}
	}
	return pids
}

func waitForCondition(timeout time.Duration, cond func() bool) bool {
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		if cond() {
			return true
		}
		time.Sleep(25 * time.Millisecond)
	}
	return cond()
}

func newUnixHTTPClient(sockPath string) *http.Client {
	return &http.Client{
		Timeout: 10 * time.Second,
		Transport: &http.Transport{
			DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
				return (&net.Dialer{Timeout: 5 * time.Second}).DialContext(ctx, "unix", sockPath)
			},
		},
	}
}

func unixHTTPDo(sockPath, method, urlPath string, body []byte, headers map[string]string) (int, []byte, error) {
	client := newUnixHTTPClient(sockPath)
	var bodyReader io.Reader
	if body != nil {
		bodyReader = bytes.NewReader(body)
	}
	req, err := http.NewRequestWithContext(context.Background(), method, "http://aide.local"+urlPath, bodyReader)
	if err != nil {
		return 0, nil, err
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	resp, err := client.Do(req)
	if err != nil {
		return 0, nil, err
	}
	defer func() { _ = resp.Body.Close() }()
	respBody, rerr := io.ReadAll(resp.Body)
	if rerr != nil {
		return resp.StatusCode, nil, rerr
	}
	return resp.StatusCode, respBody, nil
}

func mustReadBridgeKey(t *testing.T, env *e2eEnv) string {
	t.Helper()
	keyPath := filepath.Join(env.stateDir(), "ui-bridge.key")
	b, err := os.ReadFile(keyPath)
	if err != nil {
		t.Fatalf("read ui-bridge.key at %q: %v", keyPath, err)
	}
	return strings.TrimSpace(string(b))
}

func computeBridgeHMAC(key string, aidePID int, changeSetHash string) string {
	mac := hmac.New(sha256.New, []byte(key))
	_, _ = fmt.Fprintf(mac, "%d:%s", aidePID, changeSetHash)
	return hex.EncodeToString(mac.Sum(nil))
}

func sha256Hex(data []byte) string {
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}

type ccusageStubSpec struct {
	LogFile      string
	DailyCost    float64
	InputTokens  int
	OutputTokens int
	Model        string
	ExitCode     int
}

func installCCUsageStub(t *testing.T, env *e2eEnv, spec ccusageStubSpec) string {
	t.Helper()
	if spec.Model == "" {
		spec.Model = "claude-sonnet-4-20250514"
	}
	if spec.DailyCost == 0 {
		spec.DailyCost = 1.23
	}
	if spec.InputTokens == 0 {
		spec.InputTokens = 1200
	}
	if spec.OutputTokens == 0 {
		spec.OutputTokens = 300
	}
	totalTokens := spec.InputTokens + spec.OutputTokens

	var sb strings.Builder
	sb.WriteString("#!/bin/sh\n")
	if spec.LogFile != "" {
		fmt.Fprintf(&sb, "LOG=%s\n", shellQuote(spec.LogFile))
		sb.WriteString("{\n")
		sb.WriteString("  printf 'ARGS=%s\\n' \"$*\"\n")
		sb.WriteString("  env | grep -E '^(CLAUDE_CONFIG_DIR|CODEX_HOME|COPILOT_HOME|PI_AGENT_DIR|OPENCODE_DATA_DIR|GEMINI_DATA_DIR)=' | sort || true\n")
		sb.WriteString("} >> \"$LOG\"\n")
	}
	if spec.ExitCode != 0 {
		fmt.Fprintf(&sb, "printf 'ccusage stub error\\n' >&2\nexit %d\n", spec.ExitCode)
	} else {
		dailyJSON := fmt.Sprintf(
			`{"daily":[{"date":"2026-11-28","models":[%q],"inputTokens":%d,"outputTokens":%d,"cacheCreationTokens":0,"cacheReadTokens":0,"totalTokens":%d,"totalCost":%.2f}],"totals":{"inputTokens":%d,"outputTokens":%d,"cacheCreationTokens":0,"cacheReadTokens":0,"totalTokens":%d,"totalCost":%.2f}}`,
			spec.Model, spec.InputTokens, spec.OutputTokens, totalTokens, spec.DailyCost,
			spec.InputTokens, spec.OutputTokens, totalTokens, spec.DailyCost,
		)
		sb.WriteString("case \"$*\" in\n")
		sb.WriteString("  *--json*)\n")
		fmt.Fprintf(&sb, "    printf '%%s\\n' %s\n", shellQuote(dailyJSON))
		sb.WriteString("    ;;\n")
		sb.WriteString("  *)\n")
		fmt.Fprintf(&sb, "    printf 'Date: 2026-11-28  Model: %s  Tokens: %d  Cost: $%.2f\\n'\n", spec.Model, totalTokens, spec.DailyCost)
		sb.WriteString("    ;;\n")
		sb.WriteString("esac\nexit 0\n")
	}

	p := filepath.Join(env.BinDir, "ccusage")
	if err := os.WriteFile(p, []byte(sb.String()), 0o755); err != nil {
		t.Fatalf("write ccusage stub %q: %v", p, err)
	}
	return p
}

func requireTool(t *testing.T, name string) string {
	t.Helper()
	p, err := exec.LookPath(name)
	if err != nil {
		t.Skipf("%s not found on PATH: %v", name, err)
	}
	return p
}

func startIsolatedTmux(t *testing.T, env *e2eEnv, cwd, shellCmd string) (sockPath, paneID string) {
	t.Helper()
	tmuxBin := requireTool(t, "tmux")
	sockDir := shortTempDir(t)
	sockPath = filepath.Join(sockDir, "tm.sock")
	if len(sockPath) >= 100 {
		t.Fatalf("tmux socket path too long (%d): %q", len(sockPath), sockPath)
	}

	args := []string{
		"-S", sockPath,
		"-f", "/dev/null",
		"new-session", "-d",
		"-P", "-F", "#{pane_id}",
		"-c", cwd,
	}
	if shellCmd != "" {
		args = append(args, shellCmd)
	}
	cmd := exec.Command(tmuxBin, args...)
	cmd.Env = env.envSlice()
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("tmux new-session failed: %v\n%s", err, string(out))
	}
	t.Cleanup(func() {
		k := exec.Command(tmuxBin, "-S", sockPath, "kill-server")
		k.Env = env.envSlice()
		_ = k.Run()
	})
	return sockPath, strings.TrimSpace(string(out))
}

func checkRexConfigJSON(t *testing.T, env *e2eEnv, luaPath string) (map[string]any, string, int) {
	t.Helper()
	rexBin := requireTool(t, "rex")
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()

	args := []string{"config", "check", "--autostart=false", "--json"}
	if luaPath != "" {
		args = append(args, luaPath)
	}
	cmd := exec.CommandContext(ctx, rexBin, args...)
	cmd.Env = env.envSlice()
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	err := cmd.Run()
	code := exitCodeFromErr(err)

	var parsed map[string]any
	if stdout.Len() > 0 {
		_ = json.Unmarshal(stdout.Bytes(), &parsed)
	}
	return parsed, stdout.String() + stderr.String(), code
}

type lockedBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (l *lockedBuffer) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.buf.Write(p)
}

func (l *lockedBuffer) String() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.buf.String()
}

func startIsolatedRexServer(t *testing.T, env *e2eEnv, initLuaPath string) (string, func() string) {
	t.Helper()
	rexBin := requireTool(t, "rex")
	sockDir := shortTempDir(t)
	sockPath := filepath.Join(sockDir, "rx.sock")
	stateDir := filepath.Join(sockDir, "rs")
	if err := os.MkdirAll(stateDir, 0o700); err != nil {
		t.Fatalf("mkdir rex state dir: %v", err)
	}
	env.ExtraEnv["REX_SERVER"] = "unix://" + sockPath
	env.ExtraEnv["REX_AUTOSTART"] = "0"
	if initLuaPath != "" {
		env.ExtraEnv["REX_CONFIG"] = initLuaPath
	}

	args := []string{
		"server", "run",
		"--listen", "unix://" + sockPath,
		"--state-dir", stateDir,
		"--restore=false",
		"--exit-empty",
	}
	if initLuaPath != "" {
		args = append(args, "--config", initLuaPath)
	}
	cmd := exec.Command(rexBin, args...)
	cmd.Env = env.envSlice()
	var buf lockedBuffer
	cmd.Stdout = &buf
	cmd.Stderr = &buf
	if err := cmd.Start(); err != nil {
		t.Fatalf("start isolated rex server: %v", err)
	}
	done := make(chan struct{})
	go func() {
		_ = cmd.Wait()
		close(done)
	}()
	t.Cleanup(func() {
		if cmd.Process != nil {
			_ = cmd.Process.Signal(syscall.SIGTERM)
		}
		select {
		case <-done:
		case <-time.After(2 * time.Second):
			if cmd.Process != nil {
				_ = cmd.Process.Kill()
			}
			<-done
		}
	})
	if !waitForCondition(5*time.Second, func() bool {
		_, err := os.Stat(sockPath)
		return err == nil
	}) {
		t.Fatalf("isolated rex server socket %q did not appear; log:\n%s", sockPath, buf.String())
	}
	return sockPath, buf.String
}

func setupIsolatedHerdrEnv(t *testing.T, env *e2eEnv, paneID string) (sockPath, configPath string) {
	t.Helper()
	sockDir := shortTempDir(t)
	sockPath = filepath.Join(sockDir, "hr.sock")
	configPath = filepath.Join(sockDir, "herdr.toml")
	env.ExtraEnv["HERDR_SOCKET_PATH"] = sockPath
	env.ExtraEnv["HERDR_CONFIG_PATH"] = configPath
	env.ExtraEnv["HERDR_ENV"] = "1"
	if paneID != "" {
		env.ExtraEnv["HERDR_PANE_ID"] = paneID
	}
	return sockPath, configPath
}

func dropKeysContaining(v any, substr string) any {
	switch tv := v.(type) {
	case map[string]any:
		out := make(map[string]any, len(tv))
		for k, val := range tv {
			if strings.Contains(strings.ToLower(k), substr) {
				continue
			}
			out[k] = dropKeysContaining(val, substr)
		}
		return out
	case []any:
		out := make([]any, len(tv))
		for i, item := range tv {
			out[i] = dropKeysContaining(item, substr)
		}
		return out
	default:
		return v
	}
}

func stripAvailableJSON(raw []byte) string {
	var doc any
	if err := json.Unmarshal(raw, &doc); err != nil {
		return ""
	}
	cleaned := dropKeysContaining(doc, "available")
	b, err := json.Marshal(cleaned)
	if err != nil {
		return ""
	}
	return string(b)
}

func findMuxAideMarkers(t *testing.T, env *e2eEnv, muxName string) []string {
	t.Helper()
	var roots []string
	roots = append(roots, filepath.Join(env.ConfigHome, muxName))
	switch muxName {
	case "rex":
		if p := env.ExtraEnv["REX_CONFIG"]; p != "" {
			roots = append(roots, p)
		}
	case "herdr":
		if p := env.ExtraEnv["HERDR_CONFIG_PATH"]; p != "" {
			roots = append(roots, p, filepath.Dir(p))
		}
	case "tmux":
		roots = append(roots, filepath.Join(env.Home, ".tmux.conf"))
	case "wezterm":
		if p := env.ExtraEnv["WEZTERM_CONFIG_DIR"]; p != "" {
			roots = append(roots, p)
		}
		roots = append(roots, filepath.Join(env.Home, ".wezterm.lua"))
	case "zellij":
		if p := env.ExtraEnv["ZELLIJ_CONFIG_DIR"]; p != "" {
			roots = append(roots, p)
		}
	case "kitty":
		if p := env.ExtraEnv["KITTY_CONFIG_DIRECTORY"]; p != "" {
			roots = append(roots, p)
		}
	}

	seen := make(map[string]bool)
	var found []string
	for _, root := range roots {
		if root == "" {
			continue
		}
		info, err := os.Stat(root)
		if err != nil {
			continue
		}
		if !info.IsDir() {
			if !seen[root] {
				seen[root] = true
				raw, rerr := os.ReadFile(root)
				if rerr == nil && (strings.Contains(strings.ToLower(string(raw)), "aide") || strings.HasPrefix(strings.ToLower(filepath.Base(root)), "aide")) {
					found = append(found, root)
				}
			}
			continue
		}
		_ = filepath.WalkDir(root, func(p string, d fs.DirEntry, werr error) error {
			if werr != nil || d.IsDir() || seen[p] {
				return nil
			}
			seen[p] = true
			raw, rerr := os.ReadFile(p)
			if rerr != nil {
				return nil
			}
			if strings.Contains(strings.ToLower(string(raw)), "aide") || strings.HasPrefix(strings.ToLower(d.Name()), "aide") {
				found = append(found, p)
			}
			return nil
		})
	}
	return found
}

var (
	oscStripRe = regexp.MustCompile(`\x1b\][^\x07\x1b]*(?:\x07|\x1b\\)`)
	csiStripRe = regexp.MustCompile(`\x1b\[[0-9;?]*[ -/]*[@-~]`)
	escStripRe = regexp.MustCompile(`\x1b[@-Z\\-_]`)
	sgrColorRe = regexp.MustCompile(`\x1b\[[0-9;]*(?:3[0-7]|4[0-7]|9[0-7]|10[0-7]|(?:38|48);[0-9;]+)m`)
)

func stripANSI(s string) string {
	s = oscStripRe.ReplaceAllString(s, "")
	s = csiStripRe.ReplaceAllString(s, "")
	s = escStripRe.ReplaceAllString(s, "")
	return s
}

func hasANSISGRColor(s string) bool {
	return sgrColorRe.MatchString(s)
}

// ============================================================================
// E2E-M3 Helpers: Session state reader & OSC 7577 MAC verifier
// ============================================================================

type sessionSecretRefJSON struct {
	Store string `json:"store"`
	Key   string `json:"key"`
}

type sessionStateJSON struct {
	Version             int                             `json:"version"`
	AideSessionID       string                          `json:"aide_session_id"`
	CreatedAt           string                          `json:"created_at"`
	UpdatedAt           string                          `json:"updated_at"`
	CWD                 string                          `json:"cwd"`
	ProjectRoot         string                          `json:"project_root"`
	Profile             string                          `json:"profile"`
	Harness             string                          `json:"harness"`
	HarnessSessionID    string                          `json:"harness_session_id"`
	WithCaps            []string                        `json:"with_caps"`
	WithoutCaps         []string                        `json:"without_caps"`
	Variants            map[string][]string             `json:"variants"`
	ExtraReadable       []string                        `json:"extra_readable"`
	ExtraWritable       []string                        `json:"extra_writable"`
	ExtraDenied         []string                        `json:"extra_denied"`
	UnrestrictedNetwork bool                            `json:"unrestricted_network"`
	NetworkMode         string                          `json:"network_mode"`
	AllowPorts          []int                           `json:"allow_ports"`
	Unguard             []string                        `json:"unguard"`
	AutoApprove         *bool                           `json:"auto_approve"`
	Gateway             string                          `json:"gateway"`
	SessionEnv          map[string]string               `json:"session_env"`
	SessionSecretRefs   map[string]sessionSecretRefJSON `json:"session_secret_refs"` // #nosec G117 -- test JSON mirror of session.State
	UserArgs            []string                        `json:"user_args"`
}

func readSessionState(t *testing.T, path string) sessionStateJSON {
	t.Helper()
	raw := mustReadFile(t, path)
	var st sessionStateJSON
	if err := json.Unmarshal([]byte(raw), &st); err != nil {
		t.Fatalf("unmarshal session state %q: %v\nraw=%s", path, err, raw)
	}
	return st
}

func verifyOSC7577FrameMAC(frame oscFrame, token string) bool {
	if frame.Code != "7577" || token == "" {
		return false
	}
	macHex := frame.Fields["mac"]
	if len(macHex) != sha256.Size*2 {
		return false
	}
	got, err := hex.DecodeString(macHex)
	if err != nil || len(got) != sha256.Size {
		return false
	}
	payload := strings.TrimPrefix(frame.Raw, "\x1b]7577;")
	payload = strings.TrimSuffix(payload, "\x1b\\")
	payload = strings.TrimSuffix(payload, "\x07")
	idx := strings.LastIndex(payload, ":mac=")
	if idx <= 0 {
		return false
	}
	body := payload[:idx]
	want := sha256.Sum256([]byte(body + ":" + token))
	return hmac.Equal(got, want[:])
}
