package harness_test

import (
	"fmt"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"

	"github.com/jskswamy/aide/internal/harness"
	"github.com/jskswamy/aide/pkg/seatbelt"
)

func TestAllIsSortedAndNamesAreUnique(t *testing.T) {
	all := harness.All()
	if len(all) == 0 {
		t.Fatal("no descriptors")
	}
	seen := map[string]string{}
	for i, d := range all {
		if i > 0 && all[i-1].Name >= d.Name {
			t.Errorf("All() not sorted: %q before %q", all[i-1].Name, d.Name)
		}
		for _, n := range d.Names() {
			if owner, dup := seen[n]; dup {
				t.Errorf("name %q claimed by both %q and %q", n, owner, d.Name)
			}
			seen[n] = d.Name
		}
	}
}

func TestLookupResolvesNamesAndAliases(t *testing.T) {
	tests := []struct{ in, want string }{
		{"claude", "claude"},
		{"cursor-agent", "cursor-agent"},
		{"cursor", "cursor-agent"},
		{"hermes", "hermes"},
		{"antigravity", "agy"},
		{"agy", "agy"},
	}
	for _, tc := range tests {
		d, ok := harness.Lookup(tc.in)
		if !ok || d.Name != tc.want {
			t.Errorf("Lookup(%q) = %q, %v; want %q", tc.in, d.Name, ok, tc.want)
		}
	}
	if _, ok := harness.Lookup("vim"); ok {
		t.Error("Lookup(vim) found a descriptor")
	}
}

func TestProfileSupport(t *testing.T) {
	tests := []struct {
		name   string
		envKey string
	}{
		{"claude", "CLAUDE_CONFIG_DIR"},
		{"codex", "CODEX_HOME"},
		{"pi", "PI_CODING_AGENT_DIR"},
		{"omp", "PI_CODING_AGENT_DIR"},
		{"copilot", "COPILOT_HOME"},
		{"gemini", "GEMINI_HOME"},
		{"opencode", "OPENCODE_CONFIG_DIR"},
		{"cursor-agent", ""},
		{"aider", ""},
		{"amp", ""},
		{"agy", ""},
		{"goose", ""},
		{"hermes", ""},
	}
	for _, tc := range tests {
		d, ok := harness.Lookup(tc.name)
		if !ok {
			t.Fatalf("no descriptor for %q", tc.name)
		}
		if d.ProfileEnvKey != tc.envKey {
			t.Errorf("%s: ProfileEnvKey = %q, want %q", tc.name, d.ProfileEnvKey, tc.envKey)
		}
		if d.SupportsProfiles() != (tc.envKey != "") {
			t.Errorf("%s: SupportsProfiles() = %v", tc.name, d.SupportsProfiles())
		}
	}
}

// The profile key is one of the harness's config-dir redirects, so a
// scrub list derived from ConfigEnvKeys always covers it.
func TestProfileEnvKeyIsAConfigEnvKey(t *testing.T) {
	for _, d := range harness.All() {
		if d.ProfileEnvKey != "" && !slices.Contains(d.ConfigEnvKeys, d.ProfileEnvKey) {
			t.Errorf("%s: ProfileEnvKey %q missing from ConfigEnvKeys %v", d.Name, d.ProfileEnvKey, d.ConfigEnvKeys)
		}
		if d.ProfileEnvKey != "" && d.DefaultConfigDir == "" {
			t.Errorf("%s: profile-capable harness has no DefaultConfigDir", d.Name)
		}
	}
}

func TestYoloArgs(t *testing.T) {
	tests := []struct {
		name string
		args []string
		ok   bool
	}{
		{"claude", []string{"--dangerously-skip-permissions"}, true},
		{"agy", []string{"--dangerously-skip-permissions"}, true},
		{"pi", nil, true},
		{"omp", []string{"--auto-approve"}, true},
		{"aider", nil, false},
	}
	for _, tc := range tests {
		d, _ := harness.Lookup(tc.name)
		args, ok := d.YoloArgs()
		if ok != tc.ok || !slices.Equal(args, tc.args) {
			t.Errorf("%s: YoloArgs() = %v, %v; want %v, %v", tc.name, args, ok, tc.args, tc.ok)
		}
	}
}

func TestApplyYolo(t *testing.T) {
	tests := []struct {
		name     string
		input    []string
		expected []string
	}{
		// Claude: top-level flag prepended
		{"claude", []string{"--model", "opus"}, []string{"--dangerously-skip-permissions", "--model", "opus"}},
		{"claude", []string{"--dangerously-skip-permissions", "--model", "opus"}, []string{"--dangerously-skip-permissions", "--model", "opus"}},
		{"claude", nil, []string{"--dangerously-skip-permissions"}},

		// Pi: yolo needs no flag
		{"pi", []string{"--model", "opus"}, []string{"--model", "opus"}},

		// OMP: --auto-approve prepended; omitted when --auto-approve or --yolo already present
		{"omp", nil, []string{"--auto-approve"}},
		{"omp", []string{"--model", "opus"}, []string{"--auto-approve", "--model", "opus"}},
		{"omp", []string{"--auto-approve", "--model", "opus"}, []string{"--auto-approve", "--model", "opus"}},
		{"omp", []string{"--yolo", "--model", "opus"}, []string{"--yolo", "--model", "opus"}},
		// Aider: yolo unsupported
		{"aider", []string{"--model", "opus"}, []string{"--model", "opus"}},

		// OpenCode: root invocation (no args, flags, or directory) gets --auto prepended
		{"opencode", nil, []string{"--auto"}},
		{"opencode", []string{"-c"}, []string{"--auto", "-c"}},
		{"opencode", []string{"/path/to/project"}, []string{"--auto", "/path/to/project"}},

		// OpenCode: 'run' subcommand gets --auto inserted after 'run'
		{"opencode", []string{"run", "hello"}, []string{"run", "--auto", "hello"}},
		{"opencode", []string{"run", "-m", "model", "hello"}, []string{"run", "--auto", "-m", "model", "hello"}},
		{"opencode", []string{"run", "--auto", "hello"}, []string{"run", "--auto", "hello"}},

		// OpenCode: subcommands that reject --auto leave args unchanged
		{"opencode", []string{"models"}, []string{"models"}},
		{"opencode", []string{"auth", "list"}, []string{"auth", "list"}},
		{"opencode", []string{"mcp", "list"}, []string{"mcp", "list"}},
		{"opencode", []string{"stats"}, []string{"stats"}},
		{"opencode", []string{"upgrade"}, []string{"upgrade"}},
	}

	for _, tc := range tests {
		d, ok := harness.Lookup(tc.name)
		if !ok {
			t.Fatalf("harness %q not found", tc.name)
		}
		got := d.ApplyYolo(tc.input)
		if !slices.Equal(got, tc.expected) {
			t.Errorf("%s with %v: ApplyYolo() = %v, want %v", tc.name, tc.input, got, tc.expected)
		}
	}
}

func TestApplyLaunchArgs(t *testing.T) {
	tests := []struct {
		name     string
		input    []string
		expected []string
	}{
		{"opencode", nil, []string{"--standalone"}},
		{"opencode", []string{"-c"}, []string{"--standalone", "-c"}},
		{"opencode", []string{"/path/to/project"}, []string{"--standalone", "/path/to/project"}},
		{"opencode", []string{"run", "hello"}, []string{"run", "--standalone", "hello"}},
		{"opencode", []string{"mini"}, []string{"mini", "--standalone"}},
		{"opencode", []string{"--standalone"}, []string{"--standalone"}},
		{"opencode", []string{"--server", "http://x"}, []string{"--server", "http://x"}},
		{"opencode", []string{"api"}, []string{"api", "--standalone"}},
		{"opencode", []string{"models", "openai"}, []string{"models", "--standalone", "openai"}},
		{"opencode", []string{"stats"}, []string{"stats", "--standalone"}},
		{"opencode", []string{"reload"}, []string{"reload", "--standalone"}},
		{"opencode", []string{"auth", "list"}, []string{"auth", "list", "--standalone"}},
		{"opencode", []string{"auth", "login", "anthropic"}, []string{"auth", "login", "--standalone", "anthropic"}},
		{"opencode", []string{"auth", "logout"}, []string{"auth", "logout", "--standalone"}},
		{"opencode", []string{"auth", "export"}, []string{"auth", "export", "--standalone"}},
		{"opencode", []string{"auth", "import"}, []string{"auth", "import", "--standalone"}},
		{"opencode", []string{"auth", "switch"}, []string{"auth", "switch", "--standalone"}},
		{"opencode", []string{"session", "list"}, []string{"session", "list", "--standalone"}},
		{"opencode", []string{"session", "delete", "s1"}, []string{"session", "delete", "--standalone", "s1"}},
		{"opencode", []string{"session", "export"}, []string{"session", "export", "--standalone"}},
		{"opencode", []string{"session", "import"}, []string{"session", "import", "--standalone"}},
		{"opencode", []string{"auth"}, []string{"auth"}},
		{"opencode", []string{"auth", "--help"}, []string{"auth", "--help"}},
		{"opencode", []string{"session", "prune"}, []string{"session", "prune"}},
		{"opencode", []string{"auth", "list", "--standalone"}, []string{"auth", "list", "--standalone"}},
		{"opencode", []string{"auth", "list", "--server", "http://x"}, []string{"auth", "list", "--server", "http://x"}},
		{"opencode", []string{"--", "--server"}, []string{"--standalone", "--", "--server"}},
		{"opencode", []string{"--prompt", "--server"}, []string{"--standalone", "--prompt", "--server"}},
		{"opencode", []string{"-s", "--server"}, []string{"--standalone", "-s", "--server"}},
		{"opencode", []string{"-s", "--standalone"}, []string{"--standalone", "-s", "--standalone"}},
		{"opencode", []string{"mcp", "list"}, []string{"mcp", "list"}},
		{"opencode", []string{"plugin", "list"}, []string{"plugin", "list"}},
		{"opencode", []string{"debug", "agents"}, []string{"debug", "agents"}},
		{"opencode", []string{"debug", "paths"}, []string{"debug", "paths"}},
		{"opencode", []string{"service", "stop"}, []string{"service", "stop"}},
		{"opencode", []string{"serve"}, []string{"serve"}},
		{"opencode", []string{"pair"}, []string{"pair"}},
		{"opencode", []string{"acp"}, []string{"acp"}},
		{"opencode", []string{"upgrade"}, []string{"upgrade"}},
		{"opencode", []string{"update"}, []string{"update"}},
		{"opencode", []string{"uninstall"}, []string{"uninstall"}},
		{"opencode", []string{"attach", "http://x"}, []string{"attach", "http://x"}},
		{"opencode", []string{"db"}, []string{"db"}},
		{"opencode", []string{"export"}, []string{"export"}},
		{"opencode", []string{"import"}, []string{"import"}},
		{"opencode", []string{"web"}, []string{"web"}},
		{"agy", nil, []string{"--no-server"}},
		{"agy", []string{"--model", "gemini"}, []string{"--no-server", "--model", "gemini"}},
		{"agy", []string{"--no-server", "--remote-control"}, []string{"--no-server", "--remote-control"}},
		{"agy", []string{"--server"}, []string{"--server"}},
		{"agy", []string{"--", "--server"}, []string{"--no-server", "--", "--server"}},
		{"agy", []string{"--", "--no-server"}, []string{"--no-server", "--", "--no-server"}},
		{"agy", []string{"-i", "--server"}, []string{"--no-server", "-i", "--server"}},
		{"agy", []string{"--prompt", "--no-server"}, []string{"--no-server", "--prompt", "--no-server"}},
		{"agy", []string{"--log-file", "--no-server"}, []string{"--no-server", "--log-file", "--no-server"}},
		{"agy", []string{"--server", "agentview"}, []string{"--server", "agentview"}},
		{"agy", []string{"--sandbox", "server", "run"}, []string{"--sandbox", "server", "run"}},
		{"agy", []string{"--hub-port", "4400", "usage"}, []string{"--hub-port", "4400", "usage"}},
		{"agy", []string{"server", "run"}, []string{"server", "run"}},
		{"agy", []string{"agentview"}, []string{"agentview"}},
		{"agy", []string{"usage"}, []string{"usage"}},
		{"agy", []string{"--help"}, []string{"--help"}},
		{"agy", []string{"--version"}, []string{"--version"}},
		{"claude", []string{"--model", "opus"}, []string{"--model", "opus"}},
	}
	for _, tc := range tests {
		d, ok := harness.Lookup(tc.name)
		if !ok {
			t.Fatalf("harness %q not found", tc.name)
		}
		if got := d.ApplyLaunchArgs(tc.input); !slices.Equal(got, tc.expected) {
			t.Errorf("%s with %v: ApplyLaunchArgs() = %v, want %v", tc.name, tc.input, got, tc.expected)
		}
	}
}

func TestAgyManagementArgs(t *testing.T) {
	agy, ok := harness.Lookup("agy")
	if !ok {
		t.Fatal("agy descriptor missing")
	}
	for _, args := range [][]string{
		{"acp"},
		{"agentview"},
		{"changelog"},
		{"conversations", "list"},
		{"login"},
		{"logout"},
		{"models"},
		{"plugin", "list"},
		{"remote-control", "status"},
		{"server", "status"},
		{"usage"},
		{"--help"},
		{"--version"},
	} {
		if !agy.IsManagementInvocation(args) {
			t.Errorf("agy.IsManagementInvocation(%v) = false, want true", args)
		}
	}
	for _, args := range [][]string{
		nil,
		{"--model", "gemini"},
		{"--remote-control"},
	} {
		if agy.IsManagementInvocation(args) {
			t.Errorf("agy.IsManagementInvocation(%v) = true, want false", args)
		}
	}
}

func TestAllReturnsACopy(t *testing.T) {
	all := harness.All()
	all[0].Name = "mutated"
	all[0].Aliases = append(all[0].Aliases, "x")
	if harness.All()[0].Name == "mutated" {
		t.Error("All() exposes the registry for mutation")
	}
}

func TestProfileConfigDir(t *testing.T) {
	home := "/home/u"
	if got := harness.ProfileConfigDir("claude", "work", "", home); got != "/home/u/.claude-work" {
		t.Errorf("derived dir = %q", got)
	}
	if got := harness.ProfileConfigDir("claude", "work", "~/x/y", home); got != "/home/u/x/y" {
		t.Errorf("override dir = %q", got)
	}
}

// pkg/seatbelt modules hard-code their config-dir variable because they
// cannot import internal/. This keeps them agreeing with the table: a
// module must grant the dir its harness's ProfileEnvKey points at.
func TestSandboxModulesHonorProfileEnvKey(t *testing.T) {
	for _, d := range harness.All() {
		if !d.SupportsProfiles() || !d.Launchable() {
			continue
		}
		home := t.TempDir()
		dir := filepath.Join(home, "sentinel-"+d.Name)
		ctx := &seatbelt.Context{
			HomeDir: home,
			GOOS:    runtime.GOOS,
			Env:     []string{d.ProfileEnvKey + "=" + dir},
		}
		if got := fmt.Sprint(d.Sandbox().Rules(ctx)); !strings.Contains(got, dir) {
			t.Errorf("%s module ignores %s=%s", d.Name, d.ProfileEnvKey, dir)
		}
	}
}

func TestDefaultDir(t *testing.T) {
	pi, _ := harness.Lookup("pi")
	if got, want := pi.DefaultDir("/home/u"), filepath.Join("/home/u", ".pi", "agent"); got != want {
		t.Errorf("pi DefaultDir = %q, want %q", got, want)
	}
	omp, _ := harness.Lookup("omp")
	if got, want := omp.DefaultDir("/home/u"), filepath.Join("/home/u", ".omp", "agent"); got != want {
		t.Errorf("omp DefaultDir = %q, want %q", got, want)
	}
	aider, _ := harness.Lookup("aider")
	if got := aider.DefaultDir("/home/u"); got != "" {
		t.Errorf("aider DefaultDir = %q, want empty (no known dir)", got)
	}
}

type fakeEnvModule struct {
	env map[string]string
}

func (f fakeEnvModule) Name() string                                 { return "fake" }
func (f fakeEnvModule) Rules(*seatbelt.Context) seatbelt.GuardResult { return seatbelt.GuardResult{} }
func (f fakeEnvModule) AgentEnv(ctx *seatbelt.Context) map[string]string {
	if ctx == nil || ctx.HomeDir == "" {
		return nil
	}
	return f.env
}

func TestSandboxEnv(t *testing.T) {
	d := harness.Descriptor{
		Name:          "test",
		ProfileEnvKey: "TEST_HOME",
		Sandbox: func() seatbelt.Module {
			return fakeEnvModule{env: map[string]string{"TEST_HOME": "/tmp/redirect"}}
		},
	}
	if got := d.SandboxEnv("/home/u", nil)["TEST_HOME"]; got != "/tmp/redirect" {
		t.Errorf("SandboxEnv = %q, want /tmp/redirect", got)
	}
	if got := (harness.Descriptor{}).SandboxEnv("/home/u", nil); got != nil {
		t.Errorf("nil Sandbox SandboxEnv = %v, want nil", got)
	}
}

func TestApplyChoice(t *testing.T) {
	tests := []struct {
		name       string
		harness    string
		args       []string
		entry      string
		model      string
		want       []string
		wantNotice bool
	}{
		{"codex with model", "codex", []string{"exec"}, "aide-corp", "gpt-5", []string{"-c", "model_provider=aide-corp", "-c", "model=gpt-5", "exec"}, false},
		{"codex without model", "codex", nil, "aide-corp", "", []string{"-c", "model_provider=aide-corp"}, false},
		{"pi with model", "pi", []string{"-p", "hi"}, "aide-corp", "m1", []string{"--provider", "aide-corp", "--model", "m1", "-p", "hi"}, false},
		{"pi without model", "pi", []string{"-p"}, "aide-corp", "", []string{"-p"}, false},
		{"omp with model", "omp", nil, "aide-corp", "m1", []string{"--model", "aide-corp/m1"}, false},
		{"claude takes no flags", "claude", []string{"-p"}, "aide-corp", "m1", []string{"-p"}, false},
		{"no entry", "codex", []string{"exec"}, "", "", []string{"exec"}, false},
		{"management subcommand", "codex", []string{"login"}, "aide-corp", "m1", []string{"login"}, false},
		{"user --model", "pi", []string{"--model", "x"}, "aide-corp", "m1", []string{"--model", "x"}, true},
		{"user --model=", "omp", []string{"--model=x"}, "aide-corp", "m1", []string{"--model=x"}, true},
		{"user -m", "codex", []string{"-m", "x"}, "aide-corp", "m1", []string{"-m", "x"}, true},
		{"user -c model_provider", "codex", []string{"-c", "model_provider=other"}, "aide-corp", "", []string{"-c", "model_provider=other"}, true},
		{"user --config model", "codex", []string{"--config=model=x"}, "aide-corp", "", []string{"--config=model=x"}, true},
		{"user --config model spaced", "codex", []string{"--config", "model=x"}, "aide-corp", "", []string{"--config", "model=x"}, true},
		{"unrelated -c", "codex", []string{"-c", "sandbox=none"}, "aide-corp", "", []string{"-c", "model_provider=aide-corp", "-c", "sandbox=none"}, false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			d, _ := harness.Lookup(tt.harness)
			got, env, notice := d.ApplyChoice(tt.args, tt.entry, tt.model)
			if !slices.Equal(got, tt.want) {
				t.Errorf("args = %v, want %v", got, tt.want)
			}
			if env != nil {
				t.Errorf("env = %v, want nil", env)
			}
			if (notice != "") != tt.wantNotice {
				t.Errorf("notice = %q, wantNotice %v", notice, tt.wantNotice)
			}
		})
	}
}

func TestApplyChoice_OpenCodeEnv(t *testing.T) {
	const want = `{"model":"aide-corp/m1"}`
	tests := []struct {
		name  string
		args  []string
		model string
		env   bool
		note  bool
	}{
		{"root launch", nil, "m1", true, false},
		{"root launch with flags", []string{"--port", "1"}, "m1", true, false},
		{"run", []string{"run", "hi"}, "m1", true, false},
		{"no model", nil, "", false, false},
		{"other subcommand", []string{"serve"}, "m1", false, false},
		{"management subcommand", []string{"auth", "login"}, "m1", false, false},
		{"attach", []string{"attach", "http://x"}, "m1", false, false},
		{"--server", []string{"--server", "http://x"}, "m1", false, false},
		{"--server=", []string{"--server=http://x"}, "m1", false, false},
		{"user -m", []string{"run", "-m", "x"}, "m1", false, true},
		{"user --model=", []string{"--model=x"}, "m1", false, true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			d, _ := harness.Lookup("opencode")
			args, env, notice := d.ApplyChoice(tt.args, "aide-corp", tt.model)
			if !slices.Equal(args, tt.args) {
				t.Errorf("args = %v, want unchanged %v", args, tt.args)
			}
			if got := env["OPENCODE_CONFIG_CONTENT"]; tt.env != (got == want) || (!tt.env && env != nil) {
				t.Errorf("env = %v, want content %q: %v", env, want, tt.env)
			}
			if (notice != "") != tt.note {
				t.Errorf("notice = %q, want notice %v", notice, tt.note)
			}
		})
	}
}

func TestReach(t *testing.T) {
	for name, want := range map[string]harness.Reach{"claude": harness.ReachSlot, "codex": harness.ReachSlot, "pi": harness.ReachMulti, "omp": harness.ReachMulti, "opencode": harness.ReachMulti, "gemini": harness.ReachNone} {
		if d, _ := harness.Lookup(name); d.Reach != want {
			t.Errorf("%s reach = %q, want %q", name, d.Reach, want)
		}
	}
}

func TestIsManagementInvocation(t *testing.T) {
	cases := []struct {
		harness string
		args    []string
		want    bool
	}{
		{"opencode", []string{"run", "fix"}, true},
		{"opencode", []string{"models"}, true},
		{"opencode", []string{"stats"}, true},
		{"opencode", []string{"session", "list"}, true},
		{"opencode", []string{"db"}, true},
		{"opencode", []string{"export"}, true},
		{"opencode", []string{"debug", "paths"}, true},
		{"opencode", []string{"pr"}, true},
		{"opencode", nil, false},
		{"opencode", []string{"/tmp/project"}, false},
		{"codex", []string{"exec", "fix"}, true},
		{"codex", nil, false},
		{"codex", []string{"fix something"}, false},
	}
	for _, tc := range cases {
		d, ok := harness.Lookup(tc.harness)
		if !ok {
			t.Fatalf("Lookup(%q) failed", tc.harness)
		}
		if got := d.IsManagementInvocation(tc.args); got != tc.want {
			t.Errorf("%s.IsManagementInvocation(%v) = %v, want %v", tc.harness, tc.args, got, tc.want)
		}
	}
}

func TestEligibleForProfile(t *testing.T) {
	allProfiles := map[string]bool{
		"claude":   true,
		"codex":    true,
		"omp":      true,
		"opencode": true,
		"pi":       true,
	}
	for _, d := range harness.All() {
		wantDefault := allProfiles[d.Name] || d.Name == "agy"
		wantNamed := allProfiles[d.Name]
		for _, prof := range []string{"", "default"} {
			if got := d.EligibleForProfile(prof); got != wantDefault {
				t.Errorf("%s.EligibleForProfile(%q) = %v, want %v", d.Name, prof, got, wantDefault)
			}
		}
		for _, prof := range []string{"work", "personal"} {
			if got := d.EligibleForProfile(prof); got != wantNamed {
				t.Errorf("%s.EligibleForProfile(%q) = %v, want %v", d.Name, prof, got, wantNamed)
			}
		}
	}
}

func TestIsValidSessionToken(t *testing.T) {
	valid := []string{
		"550e8400-e29b-41d4-a716-446655440000",
		"ses_01JABC123456",
		"2026-12-17T10-00-00Z_abc123",
	}
	for _, id := range valid {
		if !harness.IsValidSessionToken(id) {
			t.Errorf("IsValidSessionToken(%q) = false, want true", id)
		}
	}
	invalid := []string{
		"",
		".",
		"..",
		"-flag",
		"../escape",
		"a/b",
		`a\b`,
		"bad\nid",
		"bad\x00id",
		"bad\x7fid",
		strings.Repeat("a", 257),
	}
	for _, id := range invalid {
		if harness.IsValidSessionToken(id) {
			t.Errorf("IsValidSessionToken(%q) = true, want false", id)
		}
	}
}

func TestSessionDirForRootHelpers(t *testing.T) {
	if got := harness.ClaudeProjectsDirForRoot("/tmp/claude-work"); got != filepath.Join("/tmp/claude-work", "projects") {
		t.Errorf("ClaudeProjectsDirForRoot = %q", got)
	}
	if got := harness.ClaudeProjectsDirForRoot(""); got != "" {
		t.Errorf("ClaudeProjectsDirForRoot empty = %q", got)
	}
	if got := harness.CodexSessionsDirForRoot("/tmp/codex-work"); got != filepath.Join("/tmp/codex-work", "sessions") {
		t.Errorf("CodexSessionsDirForRoot = %q", got)
	}
	if got := harness.CodexSessionsDirForRoot(""); got != "" {
		t.Errorf("CodexSessionsDirForRoot empty = %q", got)
	}
	if got := harness.PiSessionsDirForRoot("/tmp/pi-work"); got != filepath.Join("/tmp/pi-work", "sessions") {
		t.Errorf("PiSessionsDirForRoot = %q", got)
	}
	if got := harness.PiSessionsDirForRoot(""); got != "" {
		t.Errorf("PiSessionsDirForRoot empty = %q", got)
	}
	if got := harness.AgyDataDir("/home/alice"); got != filepath.Join("/home/alice", ".gemini", "antigravity-cli") {
		t.Errorf("AgyDataDir = %q", got)
	}
	if got := harness.AgyDataDir(""); got != "" {
		t.Errorf("AgyDataDir empty = %q", got)
	}
}
