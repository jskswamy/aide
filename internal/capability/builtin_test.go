package capability

import (
	"encoding/json"
	"maps"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"testing/fstest"

	"github.com/jskswamy/aide/schemas"
)

func TestBuiltins_AllPresent(t *testing.T) {
	expected := []string{
		"aws", "gcp", "azure", "digitalocean", "oci",
		"docker", "k8s", "helm",
		"terraform", "vault",
		"ssh", "npm",
		"rex", "herdr", "tmux", "wezterm", "zellij", "kitty",
	}
	for _, name := range expected {
		if _, ok := Builtins()[name]; !ok {
			t.Errorf("missing built-in capability %q", name)
		}
	}
}

func TestBuiltins_Count(t *testing.T) {
	if len(Builtins()) != 38 {
		t.Errorf("expected 38 built-in capabilities, got %d", len(Builtins()))
	}
}

func TestBuiltins_MultiplexerOptInOnly(t *testing.T) {
	bs := Builtins()
	cases := []struct {
		name     string
		wantEnvs []string
	}{
		{"rex", []string{"REX_SERVER", "REX_BLOCK", "REX_BIN_DIR"}},
		{"herdr", []string{"HERDR_ENV", "HERDR_PANE", "HERDR_PANE_ID", "HERDR_SOCKET_PATH", "HERDR_CONFIG_PATH"}},
		{"tmux", []string{"TMUX", "TMUX_PANE", "TMUX_TMPDIR"}},
		{"wezterm", []string{"WEZTERM_UNIX_SOCKET", "WEZTERM_PANE"}},
		{"zellij", []string{"ZELLIJ", "ZELLIJ_SESSION_NAME", "ZELLIJ_PANE_ID", "ZELLIJ_SOCKET_DIR"}},
		{"kitty", []string{"KITTY_LISTEN_ON", "KITTY_WINDOW_ID"}},
	}
	for _, tc := range cases {
		c, ok := bs[tc.name]
		if !ok {
			t.Fatalf("missing multiplexer capability %q", tc.name)
		}
		if len(c.Markers) != 0 {
			t.Errorf("%s should be explicit opt-in (Markers == nil), got %v", tc.name, c.Markers)
		}
		for _, env := range tc.wantEnvs {
			if !slices.Contains(c.EnvAllow, env) {
				t.Errorf("%s.EnvAllow = %v, missing %q", tc.name, c.EnvAllow, env)
			}
		}
	}
}

func TestBuiltins_EachResolvable(t *testing.T) {
	registry := Builtins()
	for name := range registry {
		_, err := ResolveOne(name, registry)
		if err != nil {
			t.Errorf("built-in %q failed to resolve: %v", name, err)
		}
	}
}

func TestBuiltins_NoUnguardRefs(t *testing.T) {
	for name, cap := range Builtins() {
		if len(cap.Unguard) != 0 {
			t.Errorf("capability %q has Unguard %v "+
				"(all guards removed, Unguard should be empty)", name, cap.Unguard)
		}
	}
}

func TestBuiltins_LanguageRuntimes(t *testing.T) {
	bs := Builtins()
	cases := []struct {
		name     string
		writable []string
	}{
		{"go", []string{"~/go"}},
		{"rust", []string{"~/.cargo", "~/.rustup"}},
		{"python", nil},
		{"ruby", []string{"~/.rbenv"}},
		{"java", []string{"~/.sdkman", "~/.gradle", "~/.m2"}},
		{"github", []string{"~/.config/gh"}},
		{"gpg", []string{"~/.gnupg"}},
	}
	for _, tc := range cases {
		c, ok := bs[tc.name]
		if !ok {
			t.Errorf("missing capability %q", tc.name)
			continue
		}
		if !reflect.DeepEqual(c.Writable, tc.writable) {
			t.Errorf("%s writable: got %v, want %v",
				tc.name, c.Writable, tc.writable)
		}
	}
}

func TestBuiltin_K8s_NoUnguard(t *testing.T) {
	k8s := Builtins()["k8s"]
	if len(k8s.Unguard) != 0 {
		t.Errorf("k8s should have no Unguard, got %v", k8s.Unguard)
	}
}

func TestBuiltin_Helm_NoUnguard(t *testing.T) {
	helm := Builtins()["helm"]
	if len(helm.Unguard) != 0 {
		t.Errorf("helm should have no Unguard, got %v", helm.Unguard)
	}
}

func TestBuiltin_Network_Exists(t *testing.T) {
	netCap, ok := Builtins()["network"]
	if !ok {
		t.Fatal("missing built-in capability 'network'")
	}
	if netCap.NetworkMode != "unrestricted" {
		t.Errorf("expected NetworkMode unrestricted, got %q", netCap.NetworkMode)
	}
	if netCap.Description == "" {
		t.Error("expected non-empty description")
	}
}

func TestBuiltins_PythonHasVariantCatalog(t *testing.T) {
	b := Builtins()
	py, ok := b["python"]
	if !ok {
		t.Fatal("builtin 'python' missing")
	}
	wantNames := map[string]bool{"uv": true, "pyenv": true, "conda": true, "poetry": true, "venv": true}
	if len(py.Variants) != len(wantNames) {
		t.Fatalf("variant count = %d, want %d (got %v)", len(py.Variants), len(wantNames), py.Variants)
	}
	for _, v := range py.Variants {
		if !wantNames[v.Name] {
			t.Errorf("unexpected variant: %s", v.Name)
		}
	}
	if len(py.DefaultVariants) != 1 || py.DefaultVariants[0] != "venv" {
		t.Errorf("DefaultVariants = %v, want [venv]", py.DefaultVariants)
	}
}

func TestBuiltins_PythonVariantMarkers(t *testing.T) {
	b := Builtins()
	py := b["python"]

	findVariant := func(name string) Variant {
		for _, v := range py.Variants {
			if v.Name == name {
				return v
			}
		}
		t.Fatalf("variant %q missing", name)
		return Variant{}
	}

	// uv detected by uv.lock
	uv := findVariant("uv")
	if len(uv.Markers) == 0 {
		t.Error("uv variant has no markers")
	}
	found := false
	for _, m := range uv.Markers {
		if m.File == "uv.lock" {
			found = true
			break
		}
	}
	if !found {
		t.Error("uv variant missing uv.lock marker")
	}

	// pyenv detected by .python-version
	pyenv := findVariant("pyenv")
	found = false
	for _, m := range pyenv.Markers {
		if m.File == ".python-version" {
			found = true
			break
		}
	}
	if !found {
		t.Error("pyenv variant missing .python-version marker")
	}

	// conda detected by environment.yml
	conda := findVariant("conda")
	found = false
	for _, m := range conda.Markers {
		if m.File == "environment.yml" {
			found = true
			break
		}
	}
	if !found {
		t.Error("conda variant missing environment.yml marker")
	}

	// poetry detected by poetry.lock
	poetry := findVariant("poetry")
	found = false
	for _, m := range poetry.Markers {
		if m.File == "poetry.lock" {
			found = true
			break
		}
	}
	if !found {
		t.Error("poetry variant missing poetry.lock marker")
	}

	// venv has no markers (never auto-selected, used as default fallback)
	venv := findVariant("venv")
	if len(venv.Markers) != 0 {
		t.Errorf("venv should have no markers; got %v", venv.Markers)
	}
}

func TestBuiltin_SSH_EnablesSSHGuard(t *testing.T) {
	ssh := Builtins()["ssh"]
	if len(ssh.EnableGuard) != 1 || ssh.EnableGuard[0] != "ssh" {
		t.Errorf("expected ssh capability EnableGuard=[ssh], got %v", ssh.EnableGuard)
	}
}

func TestBuiltin_SSH_HasNoMarker(t *testing.T) {
	ssh := Builtins()["ssh"]
	if len(ssh.Markers) != 0 {
		t.Errorf("ssh capability must remain explicit-only (no markers), got %v", ssh.Markers)
	}
}

func TestBuiltin_SSH_DescriptionMentionsGitOverSSH(t *testing.T) {
	ssh := Builtins()["ssh"]
	want := "git over SSH"
	if !strings.Contains(ssh.Description, want) {
		t.Errorf("ssh capability description should mention %q for discoverability; got %q",
			want, ssh.Description)
	}
}

func TestBuiltin_GitRemote_DropsSSHAuthSock(t *testing.T) {
	gr := Builtins()["git-remote"]
	for _, env := range gr.EnvAllow {
		if env == "SSH_AUTH_SOCK" {
			t.Error("git-remote must NOT include SSH_AUTH_SOCK in EnvAllow — moved to ssh capability")
		}
	}
}

// git-remote is retired: no markers, no guard, nothing granted, and its
// description says so rather than claiming to gate git remotes.
func TestBuiltin_GitRemote_IsRetired(t *testing.T) {
	gr := Builtins()["git-remote"]
	if len(gr.Markers) != 0 || len(gr.EnableGuard) != 0 || len(gr.Readable)+len(gr.Writable)+len(gr.EnvAllow) != 0 || gr.NetworkMode != "" {
		t.Errorf("retired git-remote must grant and detect nothing: %+v", gr)
	}
	if !strings.Contains(gr.Description, "Retired") {
		t.Errorf("description = %q, want it to say the capability is retired", gr.Description)
	}
}

func TestMergedRegistry_UserDefMergesIntoBuiltin(t *testing.T) {
	// User adds ports to ssh without redefining the whole capability.
	user := map[string]Capability{
		"ssh": {Name: "ssh", Ports: []int{2222}},
	}
	merged := MergedRegistry(user)
	ssh := merged["ssh"]

	// Builtin fields preserved
	if len(ssh.EnableGuard) != 1 || ssh.EnableGuard[0] != "ssh" {
		t.Errorf("expected builtin EnableGuard=[ssh] preserved, got %v", ssh.EnableGuard)
	}
	if len(ssh.EnvAllow) == 0 {
		t.Error("expected builtin EnvAllow preserved (SSH_AUTH_SOCK)")
	}
	if ssh.Description == "" {
		t.Error("expected builtin Description preserved")
	}
	// User-supplied field added
	if len(ssh.Ports) != 1 || ssh.Ports[0] != 2222 {
		t.Errorf("expected user Ports=[2222] applied, got %v", ssh.Ports)
	}
}

func TestMergedRegistry_NewUserCapStillAdded(t *testing.T) {
	user := map[string]Capability{
		"my-cap": {Name: "my-cap", Description: "custom"},
	}
	merged := MergedRegistry(user)
	if _, ok := merged["my-cap"]; !ok {
		t.Error("user-defined cap with new name should be added")
	}
}

func TestSet_ToSandboxOverrides_SSHPorts(t *testing.T) {
	set := &Set{
		Capabilities: []ResolvedCapability{
			{Name: "ssh", Ports: []int{22, 2222}},
		},
	}
	o := set.ToSandboxOverrides()
	if len(o.SSHPorts) != 2 || o.SSHPorts[0] != 22 || o.SSHPorts[1] != 2222 {
		t.Errorf("expected SSHPorts [22 2222], got %v", o.SSHPorts)
	}
}

func TestBuiltins_AllCapabilitiesDetectableByDetectProject_HaveMarkers(t *testing.T) {
	// Every capability that DetectProject currently detects must
	// declare Markers, so the Task 6 rewrite can loop the registry.
	detectable := map[string]bool{
		"docker": true, "terraform": true, "go": true, "rust": true,
		"python": true, "ruby": true, "java": true, "k8s": true,
		"github": true, "tangled": true, "helm": true, "aws": true,
		"gcp": true, "npm": true, "vault": true,
	}
	b := Builtins()
	for name := range detectable {
		c, ok := b[name]
		if !ok {
			t.Errorf("builtin %q missing from registry", name)
			continue
		}
		if len(c.Markers) == 0 {
			t.Errorf("builtin %q has no Markers; DetectProject cannot detect it",
				name)
		}
	}
}

func TestBuiltin_Clipboard_Exists(t *testing.T) {
	clip, ok := Builtins()["clipboard"]
	if !ok {
		t.Fatal("missing built-in capability 'clipboard'")
	}
	if clip.Description == "" {
		t.Error("expected non-empty description")
	}
}

func TestBuiltin_Clipboard_AllowsAllThreeGlobalNames(t *testing.T) {
	clip := Builtins()["clipboard"]
	want := []string{
		`mach-lookup (global-name "com.apple.pasteboard.1")`,
		`mach-lookup (global-name "com.apple.lsd.mapdb")`,
		`mach-lookup (global-name "com.apple.lsd.modifydb")`,
	}
	for _, w := range want {
		if !slices.Contains(clip.Allow, w) {
			t.Errorf("expected Allow to contain %q, got %v", w, clip.Allow)
		}
	}
}

func TestBuiltin_Clipboard_NoMarkers(t *testing.T) {
	clip := Builtins()["clipboard"]
	if len(clip.Markers) != 0 {
		t.Errorf("clipboard must be opt-in only (no markers), got %v", clip.Markers)
	}
}

func TestBuiltin_Ccstatusline_Exists(t *testing.T) {
	c, ok := Builtins()["ccstatusline"]
	if !ok {
		t.Fatal("missing built-in capability 'ccstatusline'")
	}
	if c.Description == "" {
		t.Error("expected non-empty description")
	}
	wantReadable := []string{"~/.config/ccstatusline/settings.json"}
	if !reflect.DeepEqual(c.Readable, wantReadable) {
		t.Errorf("Readable = %v, want %v", c.Readable, wantReadable)
	}
}

// skillshare's paths depend on the environment and Skillshare's config,
// so the sandbox layer fills them in at resolution; the built-in grants
// nothing writable and declares no markers.
func TestBuiltin_Skillshare_Exists(t *testing.T) {
	c, ok := Builtins()["skillshare"]
	if !ok {
		t.Fatal("missing built-in capability 'skillshare'")
	}
	if c.Description == "" {
		t.Error("expected non-empty description")
	}
	if len(c.Writable) != 0 || len(c.Markers) != 0 {
		t.Errorf("skillshare must be read-only and auto-included only: %+v", c)
	}
}

// bivouac's config stays read-only (base.pkl is evaluated on the host);
// only its state dir and the lock file beside it are writable.
func TestBuiltin_Bivouac_Paths(t *testing.T) {
	c, ok := Builtins()["bivouac"]
	if !ok {
		t.Fatal("missing built-in capability 'bivouac'")
	}
	if want := []string{"~/.config/bivouac"}; !reflect.DeepEqual(c.Readable, want) {
		t.Errorf("Readable = %v, want %v", c.Readable, want)
	}
	want := []string{
		"~/.local/state/bivouac",
		"~/.local/state/.bivouac-state.json.lock",
		"~/.local/state/herdr/client",
	}
	if !reflect.DeepEqual(c.Writable, want) {
		t.Errorf("Writable = %v, want %v", c.Writable, want)
	}
	if len(c.Allow) != 1 || !strings.Contains(c.Allow[0], "network-bind") {
		t.Errorf("Allow = %v, want one network-bind rule for herdr's ssh socket", c.Allow)
	}
	if len(c.Markers) != 0 {
		t.Errorf("bivouac is auto-included, not marker-detected: %v", c.Markers)
	}
}

func TestBuiltin_Ponytail_Paths(t *testing.T) {
	c, ok := Builtins()["ponytail"]
	if !ok {
		t.Fatal("missing built-in capability 'ponytail'")
	}
	if want := []string{"~/.config/ponytail/band"}; !reflect.DeepEqual(c.Writable, want) {
		t.Errorf("Writable = %v, want %v", c.Writable, want)
	}
	if len(c.Readable) != 0 || len(c.Markers) != 0 {
		t.Errorf("ponytail is write-only and auto-included: %+v", c)
	}
}

func TestBuiltin_Rtk_NoStaticPaths(t *testing.T) {
	c, ok := Builtins()["rtk"]
	if !ok {
		t.Fatal("missing built-in capability 'rtk'")
	}
	if len(c.Readable) != 0 || len(c.Writable) != 0 {
		t.Errorf("rtk grants its per-profile dir at launch only; got Readable %v Writable %v", c.Readable, c.Writable)
	}
}

func TestBuiltin_TerminalBrowser_Exists(t *testing.T) {
	c, ok := Builtins()["terminal-browser"]
	if !ok {
		t.Fatal("missing built-in capability 'terminal-browser'")
	}
	if c.Description == "" {
		t.Error("expected non-empty description")
	}
	wantEnv := []string{
		"TERMINAL_BROWSER_CONFIG_DIR",
		"TERMINAL_BROWSER_INTEROP_DIR",
		"TERMINAL_BROWSER_INTEROP_TARGET",
		"XDG_DATA_HOME",
		"XDG_STATE_HOME",
	}
	if !reflect.DeepEqual(c.EnvAllow, wantEnv) {
		t.Errorf("EnvAllow = %v, want %v", c.EnvAllow, wantEnv)
	}
	wantAllow := []string{
		`signal (target others)`,
		`network-outbound (remote tcp "localhost:*")`,
	}
	if !reflect.DeepEqual(c.Allow, wantAllow) {
		t.Errorf("Allow = %v, want %v", c.Allow, wantAllow)
	}
	if len(c.Readable) != 0 || len(c.Writable) != 0 || len(c.Markers) != 0 {
		t.Errorf("terminal-browser paths are dynamic and auto-included only: %+v", c)
	}
}

var gpuAllow = []string{
	`iokit-open (iokit-user-client-class "AGXDeviceUserClient" "IOSurfaceRootUserClient")`,
	`mach-lookup (global-name "com.apple.MTLCompilerService")`,
}

func TestBuiltin_GPU_AllowRulesAndNoMarkers(t *testing.T) {
	gpu, ok := Builtins()["gpu"]
	if !ok {
		t.Fatal("missing built-in capability 'gpu'")
	}
	if !reflect.DeepEqual(gpu.Allow, gpuAllow) {
		t.Errorf("Allow = %v, want %v", gpu.Allow, gpuAllow)
	}
	if len(gpu.Markers) != 0 {
		t.Errorf("gpu must be opt-in only (no markers), got %v", gpu.Markers)
	}
}

func TestBuiltin_GPU_NotAutoDetected(t *testing.T) {
	fsys := fstest.MapFS{
		"pyproject.toml":   {Data: []byte("[project]\ndependencies = [\"torch\", \"moderngl\"]\n")},
		"requirements.txt": {Data: []byte("torch\nmoderngl\njax\n")},
	}
	if got := DetectProject(fsys); slices.Contains(got, "gpu") {
		t.Errorf("DetectProject must never suggest gpu, got %v", got)
	}
}

func TestBuiltin_GPU_OverrideAndExtendsKeepAllow(t *testing.T) {
	reg := MergedRegistry(map[string]Capability{
		"gpu":   {Name: "gpu", EnvAllow: []string{"HF_HOME"}},
		"my-ml": {Name: "my-ml", Extends: "gpu"},
	})
	for _, name := range []string{"gpu", "my-ml"} {
		set, err := ResolveAll([]string{name}, reg, nil, nil)
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if got := set.ToSandboxOverrides().Allow; !reflect.DeepEqual(got, gpuAllow) {
			t.Errorf("%s: Allow = %v, want %v", name, got, gpuAllow)
		}
	}
}

func TestGPUCapability_LinuxOnlyPathsAndEnv(t *testing.T) {
	linux := gpuCapability("linux")
	wantReadable := []string{
		"/sys/class/drm", "/sys/dev/char",
		"/sys/bus/pci/devices", "/sys/devices/pci*",
		"/sys/class/kfd", "/sys/devices/virtual/kfd",
		"/etc/OpenCL/vendors", "/etc/vulkan/icd.d", "/etc/glvnd/egl_vendor.d",
		"/opt/rocm*",
	}
	wantEnv := []string{
		"CUDA_VISIBLE_DEVICES", "NVIDIA_VISIBLE_DEVICES",
		"HIP_VISIBLE_DEVICES", "ROCR_VISIBLE_DEVICES",
	}
	if !reflect.DeepEqual(linux.Readable, wantReadable) {
		t.Errorf("linux Readable = %v, want %v", linux.Readable, wantReadable)
	}
	if !reflect.DeepEqual(linux.EnvAllow, wantEnv) {
		t.Errorf("linux EnvAllow = %v, want %v", linux.EnvAllow, wantEnv)
	}
	darwin := gpuCapability("darwin")
	if len(darwin.Readable) != 0 || len(darwin.EnvAllow) != 0 {
		t.Errorf("darwin must get no Readable/EnvAllow, got %v / %v", darwin.Readable, darwin.EnvAllow)
	}
	for _, c := range []Capability{linux, darwin} {
		if !reflect.DeepEqual(c.Allow, gpuAllow) || len(c.Markers) != 0 {
			t.Errorf("Allow = %v, Markers = %v; want both rules and no markers", c.Allow, c.Markers)
		}
	}
}

func TestBuiltin_LocalServices(t *testing.T) {
	ls, ok := Builtins()["local-services"]
	if !ok {
		t.Fatal("missing built-in capability 'local-services'")
	}
	wantAllow := []string{
		"ipc-sysv-shm",
		"ipc-sysv-sem",
		"ipc-posix-shm*",
		"ipc-posix-sem*",
		`network-bind (local unix-socket (subpath "/private/tmp"))`,
		`network-bind (local unix-socket (subpath "/private/var/folders"))`,
	}
	if !reflect.DeepEqual(ls.Allow, wantAllow) {
		t.Errorf("local-services Allow = %v, want %v", ls.Allow, wantAllow)
	}
	if ls.Description == "" {
		t.Error("expected non-empty description")
	}
	if len(ls.Readable) != 0 || len(ls.Writable) != 0 || len(ls.EnvAllow) != 0 {
		t.Errorf("local-services should not grant paths or env vars, got R=%v W=%v E=%v", ls.Readable, ls.Writable, ls.EnvAllow)
	}

	if !IsHighAccess(ls, false) {
		t.Error("local-services must be classified as high-access")
	}
	if !IsHighAccess(Capability{Name: "local-services", EnvAllow: []string{"PGHOST"}}, true) {
		t.Error("augmented local-services in sandbox.yaml must remain high-access")
	}

	set, err := ResolveAll([]string{"local-services"}, Builtins(), nil, nil)
	if err != nil {
		t.Fatalf("ResolveAll(local-services): %v", err)
	}
	if got := set.ToSandboxOverrides().Allow; !reflect.DeepEqual(got, wantAllow) {
		t.Errorf("ToSandboxOverrides().Allow = %v, want %v", got, wantAllow)
	}

	warnings := CompositionWarnings(set.Capabilities)
	if len(warnings) == 0 || !strings.Contains(warnings[0], "local-services") {
		t.Errorf("CompositionWarnings(local-services) = %v, want host-IPC warning", warnings)
	}

	netSet, err := ResolveAll([]string{"local-services", "network"}, Builtins(), nil, nil)
	if err != nil {
		t.Fatalf("ResolveAll(local-services, network): %v", err)
	}
	netWarnings := CompositionWarnings(netSet.Capabilities)
	if len(netWarnings) == 0 || !strings.Contains(netWarnings[0], "unrestricted network") {
		t.Errorf("CompositionWarnings(local-services+network) = %v, want combined network warning", netWarnings)
	}

	reg := MergedRegistry(map[string]Capability{
		"local-services": {Name: "local-services", EnvAllow: []string{"PGHOST"}},
		"my-pg":          {Name: "my-pg", Extends: "local-services"},
	})
	for _, name := range []string{"local-services", "my-pg"} {
		s, err := ResolveAll([]string{name}, reg, nil, nil)
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if got := s.ToSandboxOverrides().Allow; !reflect.DeepEqual(got, wantAllow) {
			t.Errorf("%s: Allow = %v, want %v", name, got, wantAllow)
		}
	}

	if got := AutoInclude(nil, nil, t.TempDir(), noEnv); slices.Contains(got, "local-services") {
		t.Errorf("AutoInclude must never auto-include local-services, got %v", got)
	}
}

func TestBuiltins_SchemaCapabilityNameParity(t *testing.T) {
	want := slices.Sorted(maps.Keys(Builtins()))
	for _, kind := range []schemas.Kind{schemas.KindProfile, schemas.KindProject} {
		data, err := schemas.Bytes(kind)
		if err != nil {
			t.Fatalf("schemas.Bytes(%q): %v", kind, err)
		}
		var doc struct {
			Defs struct {
				CapabilityName struct {
					AnyOf []struct {
						Enum []string `json:"enum"`
					} `json:"anyOf"`
				} `json:"CapabilityName"`
			} `json:"$defs"`
		}
		if err := json.Unmarshal(data, &doc); err != nil {
			t.Fatalf("unmarshal %s schema: %v", kind, err)
		}
		var got []string
		for _, branch := range doc.Defs.CapabilityName.AnyOf {
			if len(branch.Enum) > 0 {
				got = slices.Clone(branch.Enum)
				break
			}
		}
		slices.Sort(got)
		if !reflect.DeepEqual(got, want) {
			t.Errorf("%s schema $defs.CapabilityName.enum = %v, want %v", kind, got, want)
		}
	}
}

func TestBuiltin_LocalServices_DetectProject(t *testing.T) {
	withPG := fstest.MapFS{
		"devbox.json": {Data: []byte(`{"packages":{"postgresql":"18.6"}}`)},
	}
	if got := DetectProject(withPG); !slices.Contains(got, "local-services") {
		t.Errorf("DetectProject(devbox+postgresql) = %v, want local-services", got)
	}

	withoutPG := fstest.MapFS{
		"devbox.json": {Data: []byte(`{"packages":{"go":"1.27.0"}}`)},
	}
	if got := DetectProject(withoutPG); slices.Contains(got, "local-services") {
		t.Errorf("DetectProject(devbox without postgresql) = %v, should not include local-services", got)
	}
}

func TestBuiltin_Nix_DefinitionAndHighAccess(t *testing.T) {
	c, ok := LookupBuiltin("nix")
	if !ok {
		t.Fatal("missing built-in capability 'nix'")
	}
	if !IsHighAccess(c, false) {
		t.Error("expected nix to be classified as high-access")
	}
	if !reflect.DeepEqual(c.EnableGuard, []string{"nix"}) {
		t.Errorf("EnableGuard = %v, want [nix]", c.EnableGuard)
	}
	if len(c.Readable) != 0 {
		t.Errorf("nix Readable should be empty (owned by guards), got %v", c.Readable)
	}
	for _, w := range c.Writable {
		if !strings.HasSuffix(w, "/") {
			t.Errorf("nix Writable dir %q must end with '/' for first-run creation", w)
		}
	}
	if !reflect.DeepEqual(c.DefaultVariants, []string{"nix"}) {
		t.Errorf("DefaultVariants = %v, want [nix]", c.DefaultVariants)
	}

	// OS-gated ~/Library/Caches/devbox/ check
	darwinDevbox := variantByNameForTest(t, nixCapability("darwin"), "devbox")
	if !slices.Contains(darwinDevbox.Writable, "~/Library/Caches/devbox/") {
		t.Errorf("darwin devbox missing ~/Library/Caches/devbox/: %v", darwinDevbox.Writable)
	}
	linuxDevbox := variantByNameForTest(t, nixCapability("linux"), "devbox")
	if slices.Contains(linuxDevbox.Writable, "~/Library/Caches/devbox/") {
		t.Errorf("linux devbox must not include ~/Library/Caches/devbox/: %v", linuxDevbox.Writable)
	}
	for _, v := range nixCapability("darwin").Variants {
		for _, p := range append(slices.Clone(v.Readable), v.Writable...) {
			if !strings.HasSuffix(p, "/") {
				t.Errorf("variant %q path %q must end with '/'", v.Name, p)
			}
		}
	}
}

func variantByNameForTest(t *testing.T, c Capability, name string) Variant {
	t.Helper()
	for _, v := range c.Variants {
		if v.Name == name {
			return v
		}
	}
	t.Fatalf("variant %q not found in capability %q", name, c.Name)
	return Variant{}
}

func TestBuiltin_Nix_DetectionAndVariants(t *testing.T) {
	// All 6 top-level markers trigger nix capability (OR semantics).
	for _, marker := range []string{"flake.nix", "shell.nix", "default.nix", "devenv.nix", "devenv.yaml", "devbox.json"} {
		fsys := fstest.MapFS{marker: {Data: []byte("{}")}}
		if got := DetectProject(fsys); !slices.Contains(got, "nix") {
			t.Errorf("DetectProject(%s) = %v, want nix", marker, got)
		}
	}

	c, _ := LookupBuiltin("nix")
	cases := []struct {
		name         string
		files        fstest.MapFS
		wantEvidence []string
		wantDefault  bool
	}{
		{
			name:         "devenv.nix selects devenv",
			files:        fstest.MapFS{"devenv.nix": {Data: []byte("{}")}},
			wantEvidence: []string{"devenv"},
		},
		{
			name:         "devbox.json selects devbox",
			files:        fstest.MapFS{"devbox.json": {Data: []byte("{}")}},
			wantEvidence: []string{"devbox"},
		},
		{
			name:         "flake.nix only falls back to default nix variant",
			files:        fstest.MapFS{"flake.nix": {Data: []byte("{}")}},
			wantEvidence: nil,
			wantDefault:  true,
		},
		{
			name:         "devenv.yaml only falls back to default nix variant",
			files:        fstest.MapFS{"devenv.yaml": {Data: []byte("")}},
			wantEvidence: nil,
			wantDefault:  true,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			ev := DetectEvidence(tc.files, c)
			if len(tc.wantEvidence) == 0 {
				if len(ev.Variants) != 0 {
					t.Errorf("DetectEvidence = %v, want empty", ev.Variants)
				}
			} else if !reflect.DeepEqual(ev.Variants, tc.wantEvidence) {
				t.Errorf("DetectEvidence = %v, want %v", ev.Variants, tc.wantEvidence)
			}
			if tc.wantDefault {
				sel, prov, err := SelectVariants(SelectInput{Capability: c, FS: tc.files})
				if err != nil {
					t.Fatalf("SelectVariants: %v", err)
				}
				if len(sel) != 1 || sel[0].Name != "nix" || prov.Reason != "default:no-evidence" {
					t.Errorf("SelectVariants = (%v, %+v), want default nix", sel, prov)
				}
			}
		})
	}
}

func TestBuiltin_Tangled_Definition(t *testing.T) {
	c, ok := Builtins()["tangled"]
	if !ok {
		t.Fatal("missing built-in capability 'tangled'")
	}
	if want := []string{"~/.config/tangled/"}; !reflect.DeepEqual(c.Readable, want) {
		t.Errorf("Readable = %v, want %v", c.Readable, want)
	}
	wantWritable := []string{"~/.local/state/tangled/", "~/.cache/tangled/"}
	if !reflect.DeepEqual(c.Writable, wantWritable) {
		t.Errorf("Writable = %v, want %v", c.Writable, wantWritable)
	}
	if IsHighAccess(c, false) {
		t.Error("tangled must not be classified as high-access")
	}
	populatedHome := t.TempDir()
	for _, d := range []string{
		filepath.Join(populatedHome, ".config", "tangled"),
		filepath.Join(populatedHome, ".local", "state", "tangled"),
		filepath.Join(populatedHome, ".cache", "tangled"),
	} {
		if err := os.MkdirAll(d, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(populatedHome, ".local", "state", "tangled", "secrets.json"), []byte("{}"), 0o600); err != nil {
		t.Fatal(err)
	}
	if got := AutoInclude(nil, nil, populatedHome, noEnv); slices.Contains(got, "tangled") {
		t.Errorf("AutoInclude must never auto-include tangled, got %v", got)
	}

	home, err := os.UserHomeDir()
	if err != nil {
		t.Fatalf("os.UserHomeDir: %v", err)
	}
	for _, target := range []string{
		filepath.Join(home, ".config/tangled"),
		filepath.Join(home, ".local/state/tangled"),
		filepath.Join(home, ".local/state/tangled/secrets.json"),
	} {
		suggestions := SuggestForPath(target, Builtins())
		if !slices.Contains(suggestions, "tangled") {
			t.Errorf("SuggestForPath(%q) = %v, want tangled", target, suggestions)
		}
	}

	wantEnv := []string{
		"TANGLED_REPO",
		"TANGLED_USER",
		"TANGLED_APPVIEW",
		"TANGLED_WEB",
		"TANGLED_HOSTS",
		"TANGLED_CONFIG",
		"TANGLED_CONFIG_DIR",
		"TANGLED_STATE_DIR",
		"TANGLED_CACHE_DIR",
		"TANGLED_INTERACTIVE",
		"TANGLED_PAGER",
		"TANGLED_DIFF_PAGER",
		"TANGLED_TEMPLATE",
		"TANGLED_QUIET",
		"TANGLED_LOG",
		"TANGLED_PASSWORD",
		"XDG_STATE_HOME",
		"XDG_CACHE_HOME",
	}
	for _, env := range wantEnv {
		if !slices.Contains(c.EnvAllow, env) {
			t.Errorf("EnvAllow = %v, missing %q", c.EnvAllow, env)
		}
	}
	if len(c.EnvAllow) != len(wantEnv) {
		t.Errorf("len(EnvAllow) = %d, want %d (%v)", len(c.EnvAllow), len(wantEnv), c.EnvAllow)
	}
}
