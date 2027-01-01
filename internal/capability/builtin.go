package capability

import (
	"runtime"

	"github.com/jskswamy/aide/internal/fsutil"
	"github.com/jskswamy/aide/pkg/seatbelt/modules"
)

// builtins holds all built-in capability definitions.
var builtins map[string]Capability

func init() {
	builtins = map[string]Capability{
		// Cloud providers
		"aws": {
			Name:        "aws",
			Description: "AWS CLI and credentials",
			Markers: []Marker{
				{Contains: ContainsSpec{File: "go.mod", Pattern: "aws-sdk-go"}},
				{Contains: ContainsSpec{File: "requirements.txt", Pattern: "boto3"}},
				{Contains: ContainsSpec{File: "package.json", Pattern: "aws-sdk"}},
			},
			Writable: []string{"~/.aws"},
			EnvAllow: []string{
				"AWS_PROFILE", "AWS_REGION", "AWS_DEFAULT_REGION",
				"AWS_ACCESS_KEY_ID", "AWS_SECRET_ACCESS_KEY", "AWS_SESSION_TOKEN",
				"AWS_CONFIG_FILE", "AWS_SHARED_CREDENTIALS_FILE",
				"AWS_WEB_IDENTITY_TOKEN_FILE",
			},
		},
		"gcp": {
			Name:        "gcp",
			Description: "Google Cloud CLI and credentials",
			Markers: []Marker{
				{Contains: ContainsSpec{File: "go.mod", Pattern: "cloud.google.com"}},
				{Contains: ContainsSpec{File: "requirements.txt", Pattern: "google-cloud"}},
				{Contains: ContainsSpec{File: "package.json", Pattern: "@google-cloud"}},
			},
			Writable: []string{"~/.config/gcloud"},
			EnvAllow: []string{"CLOUDSDK_CONFIG", "GOOGLE_APPLICATION_CREDENTIALS", "GCLOUD_PROJECT", "GOOGLE_CLOUD_PROJECT"},
		},
		"azure": {
			Name:        "azure",
			Description: "Azure CLI and credentials",
			Writable:    []string{"~/.azure"},
			EnvAllow: []string{
				"AZURE_CONFIG_DIR", "AZURE_SUBSCRIPTION_ID",
				// Azure default credential chain (service principal,
				// workload identity, user/password).
				"AZURE_CLIENT_ID", "AZURE_TENANT_ID", "AZURE_CLIENT_SECRET",
				"AZURE_CLIENT_CERTIFICATE_PATH", "AZURE_CLIENT_CERTIFICATE_PASSWORD",
				"AZURE_FEDERATED_TOKEN_FILE", "AZURE_USERNAME", "AZURE_PASSWORD",
			},
		},
		"digitalocean": {
			Name:        "digitalocean",
			Description: "DigitalOcean CLI credentials",
			Writable:    modules.CapabilityCredentialTildePaths("digitalocean"),
			EnvAllow:    []string{"DIGITALOCEAN_ACCESS_TOKEN"},
		},
		"oci": {
			Name:        "oci",
			Description: "Oracle Cloud CLI credentials",
			Writable:    modules.CapabilityCredentialTildePaths("oci"),
			EnvAllow:    []string{"OCI_CLI_CONFIG_FILE"},
		},

		// Containers
		"docker": {
			Name:        "docker",
			Description: "Docker daemon and registry credentials",
			Markers: []Marker{
				{File: "Dockerfile"},
				{File: "docker-compose.yaml"},
				{File: "docker-compose.yml"},
			},
			Writable: []string{"~/.docker"},
			EnvAllow: []string{"DOCKER_CONFIG", "DOCKER_HOST"},
		},

		// Orchestration
		"k8s": {
			Name:        "k8s",
			Description: "Kubernetes cluster access",
			Markers: []Marker{
				{DirExists: "k8s"},
				{DirExists: "kubernetes"},
				{DirExists: "manifests"},
				{GlobContains: GlobContainsSpec{Glob: "*.yaml", Pattern: "apiVersion:"}},
				{GlobContains: GlobContainsSpec{Glob: "*.yml", Pattern: "apiVersion:"}},
				{GlobContains: GlobContainsSpec{Glob: "*/*.yaml", Pattern: "apiVersion:"}},
				{GlobContains: GlobContainsSpec{Glob: "*/*.yml", Pattern: "apiVersion:"}},
			},
			Writable: []string{"~/.kube"},
			EnvAllow: []string{"KUBECONFIG"},
		},
		"helm": {
			Name:        "helm",
			Description: "Helm charts and releases",
			Markers: []Marker{
				{File: "Chart.yaml"},
				{File: "helmfile.yaml"},
			},
			Writable: []string{"~/.kube", "~/.config/helm", "~/.cache/helm"},
			EnvAllow: []string{"HELM_HOME", "KUBECONFIG"},
		},

		// Infrastructure as Code
		"terraform": {
			Name:        "terraform",
			Description: "Terraform state and providers",
			Markers: []Marker{
				{GlobPath: "*.tf"},
				{GlobPath: "*/*.tf"},
			},
			Writable: []string{"~/.terraform.d"},
			EnvAllow: []string{"TF_CLI_CONFIG_FILE"},
		},
		"vault": {
			Name:        "vault",
			Description: "HashiCorp Vault access",
			Markers:     []Marker{{File: ".vault-token"}},
			Writable:    modules.CapabilityCredentialTildePaths("vault"),
			EnvAllow:    []string{"VAULT_ADDR", "VAULT_TOKEN", "VAULT_TOKEN_FILE"},
		},

		// SSH — explicit opt-in. Required for git over SSH, ssh login, scp/rsync.
		"ssh": {
			Name:        "ssh",
			Description: "SSH keys, agent, and outbound SSH transport (port 22 + custom). Required for: git over SSH, ssh login, scp/rsync.",
			Readable:    []string{"~/.ssh"},
			EnableGuard: []string{"ssh"},
			EnvAllow:    []string{"SSH_AUTH_SOCK"},
		},

		// Package registries
		"npm": {
			Name:        "npm",
			Description: "npm and yarn registry credentials",
			Markers:     []Marker{{File: "package.json"}},
			Writable:    modules.CapabilityCredentialTildePaths("npm"),
			EnvAllow:    []string{"NPM_TOKEN", "NODE_AUTH_TOKEN"},
		},

		// Language runtimes
		"go": {
			Name:        "go",
			Description: "Go toolchain",
			Markers: []Marker{
				{File: "go.mod"},
				{File: "go.sum"},
			},
			Writable: []string{"~/go"},
			EnvAllow: []string{"GOPATH", "GOROOT", "GOBIN"},
		},
		"rust": {
			Name:        "rust",
			Description: "Rust toolchain",
			Markers:     []Marker{{File: "Cargo.toml"}},
			Writable:    []string{"~/.cargo", "~/.rustup"},
			EnvAllow:    []string{"CARGO_HOME", "RUSTUP_HOME"},
		},
		"python": {
			Name:        "python",
			Description: "Python toolchain",
			Markers: []Marker{
				{File: "pyproject.toml"},
				{File: "requirements.txt"},
				{File: "Pipfile"},
				{File: "setup.py"},
			},
			Variants: []Variant{
				{
					Name:        "uv",
					Description: "uv — fast Python package/project manager",
					Markers: []Marker{
						{File: "uv.lock"},
					},
					Writable: []string{
						"~/.local/share/uv",
						"~/.cache/uv",
					},
					EnvAllow: []string{"UV_CACHE_DIR", "UV_PYTHON_INSTALL_DIR", "VIRTUAL_ENV"},
				},
				{
					Name:        "pyenv",
					Description: "pyenv — Simple Python version management",
					Markers: []Marker{
						{File: ".python-version"},
					},
					Writable: []string{"~/.pyenv"},
					EnvAllow: []string{"PYENV_ROOT", "VIRTUAL_ENV"},
				},
				{
					Name:        "conda",
					Description: "Conda / Mamba — scientific Python",
					Markers: []Marker{
						{File: "environment.yml"},
					},
					Writable: []string{"~/.conda", "~/miniconda3", "~/anaconda3"},
					EnvAllow: []string{"CONDA_PREFIX", "CONDA_DEFAULT_ENV"},
				},
				{
					Name:        "poetry",
					Description: "Poetry — dependency management and packaging",
					Markers: []Marker{
						{File: "poetry.lock"},
					},
					Writable: []string{"~/.cache/pypoetry", "~/Library/Caches/pypoetry"},
					EnvAllow: []string{"POETRY_HOME"},
				},
				{
					Name:        "venv",
					Description: "Standard library venv — no managed interpreter",
					// No markers → never auto-selected; used as safe default.
					EnvAllow: []string{"VIRTUAL_ENV"},
				},
			},
			DefaultVariants: []string{"venv"},
		},
		"ruby": {
			Name:        "ruby",
			Description: "Ruby toolchain",
			Markers: []Marker{
				{File: "Gemfile"},
				{GlobPath: "*.gemspec"},
			},
			Writable: []string{"~/.rbenv"},
			EnvAllow: []string{"RBENV_ROOT", "GEM_HOME"},
		},
		"java": {
			Name:        "java",
			Description: "Java/JVM toolchain",
			Markers: []Marker{
				{File: "pom.xml"},
				{File: "build.gradle"},
				{File: "build.gradle.kts"},
			},
			Writable: []string{"~/.sdkman", "~/.gradle", "~/.m2"},
			EnvAllow: []string{"JAVA_HOME", "SDKMAN_DIR"},
		},
		"nix": nixCapability(runtime.GOOS),

		// Dev tools
		"github": {
			Name:        "github",
			Description: "GitHub CLI and credentials",
			Markers:     []Marker{{DirExists: ".github/workflows"}},
			Writable:    []string{"~/.config/gh"},
			EnvAllow:    []string{"GITHUB_TOKEN", "GH_TOKEN"},
		},
		"tangled": {
			Name:        "tangled",
			Description: "Tangled CLI and credentials",
			Markers: []Marker{
				{DirExists: ".tangled/workflows"},
				{Contains: ContainsSpec{File: ".git/config", Pattern: "tangled.org"}},
				{Contains: ContainsSpec{File: ".git/config", Pattern: "tangled.sh"}},
			},
			Readable: []string{"~/.config/tangled/"},
			Writable: []string{"~/.local/state/tangled/", "~/.cache/tangled/"},
			EnvAllow: []string{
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
			},
		},
		// Retired: it only re-allowed outbound HTTPS, which the network
		// rules already decide, so it never gated git remotes. Kept as a
		// no-op so configs that list it still load.
		"git-remote": {
			Name:        "git-remote",
			Description: "Retired: grants nothing. Git remotes follow the sandbox's network rules; remove this from your config.",
		},
		"gpg": {
			Name:        "gpg",
			Description: "GPG keys and signing",
			Writable:    []string{"~/.gnupg"},
			EnvAllow:    []string{"GNUPGHOME"},
		},

		// Clipboard (macOS only — Allow rules are inert on Linux)
		"clipboard": {
			Name:        "clipboard",
			Description: "Read/write access to the system clipboard (pasteboard)",
			Allow: []string{
				`mach-lookup (global-name "com.apple.pasteboard.1")`,
				`mach-lookup (global-name "com.apple.lsd.mapdb")`,
				// com.apple.lsd.modifydb is kept even though plain-text
				// pbcopy/pbpaste round-trips work without it: this
				// capability's original motivating case (osascript-based
				// image clipboard reads) was never verified against its
				// removal, and removing an unverified-safe rule risks
				// reintroducing the image-paste regression this capability
				// exists to fix.
				`mach-lookup (global-name "com.apple.lsd.modifydb")`,
			},
		},

		// GPU: never auto-detected (no Markers). See gpuCapability.
		"gpu": gpuCapability(runtime.GOOS),

		// Local services (macOS only — Allow rules are inert on Linux where
		// Landlock does not restrict SysV/POSIX IPC or temp Unix socket binds).
		// Explicit opt-in only: SysV/POSIX shared memory is UID-scoped on macOS.
		"local-services": {
			Name:        "local-services",
			Description: "SysV/POSIX shared memory, semaphores, and temp Unix-socket bind for local services (PostgreSQL, devbox, Redis) on macOS (explicit opt-in)",
			Markers: []Marker{
				{Contains: ContainsSpec{File: "devbox.json", Pattern: "postgresql"}},
			},
			Allow: []string{
				"ipc-sysv-shm",
				"ipc-sysv-sem",
				"ipc-posix-shm*",
				"ipc-posix-sem*",
				`network-bind (local unix-socket (subpath "/private/tmp"))`,
				`network-bind (local unix-socket (subpath "/private/var/folders"))`,
			},
		},

		// CLI Tools
		"ccstatusline": {
			Name:        "ccstatusline",
			Description: "Beautiful highly customizable statusline for Claude Code CLI with powerline support, themes, and more.",
			Readable:    []string{"~/.config/ccstatusline/settings.json"},
		},
		// Default XDG locations only; bivouac's lock file sits beside its
		// state dir, not inside it. The config dir is read-only on purpose:
		// base.pkl there is evaluated by pkl on the host.
		"bivouac": {
			Name:        "bivouac",
			Description: "bivouac's config (read), its state and herdr's saved machines (read/write) so `bivouac list`, `status` and `session merge` run in the sandbox (auto-included when ~/.config/bivouac exists). ssh stays behind --with ssh.",
			Readable:    []string{"~/.config/bivouac"},
			Writable: []string{
				"~/.local/state/bivouac",
				"~/.local/state/.bivouac-state.json.lock",
				// herdr keeps its saved machines here; session merge and
				// down add, enable and remove them (atomic rewrite, so
				// the directory must be writable).
				"~/.local/state/herdr/client",
			},
			// herdr --machine binds a unix socket in the per-user temp
			// dir for its ssh connection; ssh itself needs --with ssh.
			Allow: []string{
				`network-bind (local unix-socket (subpath "/private/var/folders"))`,
			},
		},
		// ponytail's band keeps its per-project task ledger and board.html
		// here (default XDG location only, as with bivouac).
		"ponytail": {
			Name:        "ponytail",
			Description: "ponytail's task ledger (read/write) so the band can record each task under the sandbox (auto-included when ponytail is set up).",
			Writable:    []string{"~/.config/ponytail/band"},
		},
		"rtk": rtkCapability(),
		// Readable paths depend on XDG dirs and Skillshare's config, so
		// sandbox.AddDynamicPaths adds them at launch.
		"skillshare": {
			Name:        "skillshare",
			Description: "Read-only access to Skillshare's skills, agents, plugins and configured sources (auto-included when Skillshare is set up).",
		},
		// Explicit opt-in only (not auto-included): on macOS it grants
		// signal (target others) for host-instance kill(pid, 0) liveness
		// checks and localhost:* TCP for Chromium's ephemeral CDP WebSocket
		// port. Dynamic paths are filled in by sandbox.AddDynamicPaths.
		"terminal-browser": {
			Name:        "terminal-browser",
			Description: "terminal-browser CLI data, state/runtime sockets, config (read-only), interop paths, host-process signal, and localhost CDP TCP (explicit opt-in).",
			EnvAllow: []string{
				"TERMINAL_BROWSER_CONFIG_DIR",
				"TERMINAL_BROWSER_INTEROP_DIR",
				"TERMINAL_BROWSER_INTEROP_TARGET",
				"XDG_DATA_HOME",
				"XDG_STATE_HOME",
			},
			Allow: []string{
				`signal (target others)`,
				`network-outbound (remote tcp "localhost:*")`,
			},
		},

		// Multiplexers — explicit opt-in only (not auto-detected). Dynamic
		// socket and state paths are resolved at launch by sandbox.AddDynamicPathsWithEnv.
		"rex": {
			Name:        "rex",
			Description: "Rex multiplexer socket and control environment (explicit opt-in; permits out-of-sandbox command execution)",
			EnvAllow: []string{
				"REX_SERVER",
				"REX_BLOCK",
				"REX_BIN_DIR",
				"REX_PANE",
				"REX_SESSION",
				"REX_TAB",
			},
		},
		"herdr": {
			Name:        "herdr",
			Description: "Herdr multiplexer socket, state dir, and control environment (explicit opt-in; permits out-of-sandbox command execution)",
			EnvAllow: []string{
				"HERDR_ENV",
				"HERDR_PANE",
				"HERDR_PANE_ID",
				"HERDR_SOCKET_PATH",
				"HERDR_CONFIG_PATH",
				"HERDR_WORKSPACE_ID",
				"HERDR_TAB_ID",
			},
		},
		"tmux": {
			Name:        "tmux",
			Description: "tmux multiplexer socket and control environment (explicit opt-in; permits out-of-sandbox command execution)",
			EnvAllow: []string{
				"TMUX",
				"TMUX_PANE",
				"TMUX_TMPDIR",
			},
		},
		"wezterm": {
			Name:        "wezterm",
			Description: "WezTerm multiplexer socket and control environment (explicit opt-in; permits out-of-sandbox command execution)",
			EnvAllow: []string{
				"WEZTERM_UNIX_SOCKET",
				"WEZTERM_PANE",
				"WEZTERM_EXECUTABLE",
				"WEZTERM_CONFIG_FILE",
				"WEZTERM_CONFIG_DIR",
			},
		},
		"zellij": {
			Name:        "zellij",
			Description: "Zellij multiplexer socket and control environment (explicit opt-in; permits out-of-sandbox command execution)",
			EnvAllow: []string{
				"ZELLIJ",
				"ZELLIJ_SESSION_NAME",
				"ZELLIJ_PANE_ID",
				"ZELLIJ_SOCKET_DIR",
			},
		},
		"kitty": {
			Name:        "kitty",
			Description: "Kitty remote-control socket and control environment (explicit opt-in; permits out-of-sandbox command execution)",
			EnvAllow: []string{
				"KITTY_LISTEN_ON",
				"KITTY_WINDOW_ID",
				"KITTY_PUBLIC_KEY",
				"KITTY_PID",
			},
		},

		// Network
		"network": {
			Name:        "network",
			Description: "Unrestricted network access (inbound and outbound)",
			NetworkMode: "unrestricted",
		},
	}
}

// rtk's shared dirs hold its trust store and config, which rtk also uses
// outside the sandbox, so only <data dir>/profiles/<profile> is granted
// (sandbox.AddDynamicPathsWithEnv).
func rtkCapability() Capability {
	return Capability{
		Name:        "rtk",
		Description: "rtk's per-profile tracking dir, granted at launch so its command-rewrite hook records savings under the sandbox; rtk's shared data and config dirs are not granted (auto-included when rtk's data dir exists).",
	}
}

// nixCapability builds the nix builtin for goos so tests can check OS-specific
// cache paths (macOS ~/Library/Caches/devbox/ is omitted on Linux to avoid
// spurious Landlock paths-missing warnings).
func nixCapability(goos string) Capability {
	devboxWritable := []string{
		"~/.cache/devbox/",
		"~/.local/share/devbox/",
	}
	if goos == "darwin" {
		devboxWritable = append(devboxWritable, "~/Library/Caches/devbox/")
	}
	return Capability{
		Name:        "nix",
		Description: "Nix, devenv, and devbox development environments (talks to nix-daemon)",
		Markers: []Marker{
			{File: "flake.nix"},
			{File: "shell.nix"},
			{File: "default.nix"},
			{File: "devenv.nix"},
			{File: "devenv.yaml"},
			{File: "devbox.json"},
		},
		EnableGuard: []string{"nix"},
		Writable: []string{
			"~/.cache/nix/",
			"~/.local/state/nix/",
		},
		EnvAllow: []string{
			"NIX_PATH",
			"NIX_PROFILES",
			"NIX_SSL_CERT_FILE",
			"NIX_CONF_DIR",
			"NIX_USER_CONF_FILES",
		},
		Variants: []Variant{
			{
				Name:        "devenv",
				Description: "devenv — Nix-powered developer environments",
				Markers: []Marker{
					{File: "devenv.nix"},
				},
				Readable: []string{
					"~/.config/devenv/",
				},
				Writable: []string{
					"~/.cache/devenv/",
					"~/.local/share/devenv/",
				},
				EnvAllow: []string{
					"DEVENV_ROOT",
					"DEVENV_STATE",
					"DEVENV_DOTFILE",
				},
			},
			{
				Name:        "devbox",
				Description: "Devbox — portable isolated shells powered by Nix",
				Markers: []Marker{
					{File: "devbox.json"},
				},
				Writable: devboxWritable,
				EnvAllow: []string{
					"DEVBOX_PROJECT_ROOT",
				},
			},
			{
				Name:        "nix",
				Description: "Core Nix flakes and shells (default)",
				// No markers → never auto-selected; used as safe default.
			},
		},
		DefaultVariants: []string{"nix"},
	}
}

// gpuCapability builds the gpu builtin for goos, so tests can check every
// OS. See docs/superpowers/specs/2026-11-23-gpu-capability-design.md.
func gpuCapability(goos string) Capability {
	c := Capability{
		Name:        "gpu",
		Description: "GPU compute and offscreen rendering (Metal, OpenGL, CUDA, ROCm, Vulkan)",
		// macOS: minimal set for Metal compute and offscreen OpenGL on Apple
		// Silicon. Allow rules are inert on Linux.
		Allow: []string{
			`iokit-open (iokit-user-client-class "AGXDeviceUserClient" "IOSurfaceRootUserClient")`,
			`mach-lookup (global-name "com.apple.MTLCompilerService")`,
		},
	}
	if goos == "linux" {
		// Device nodes are already reachable under Landlock; GPU libraries
		// also need sysfs (DRM, PCI, KFD) and the driver registries.
		c.Readable = []string{
			"/sys/class/drm", "/sys/dev/char",
			"/sys/bus/pci/devices", "/sys/devices/pci*",
			"/sys/class/kfd", "/sys/devices/virtual/kfd",
			"/etc/OpenCL/vendors", "/etc/vulkan/icd.d", "/etc/glvnd/egl_vendor.d",
			"/opt/rocm*",
		}
		c.EnvAllow = []string{
			"CUDA_VISIBLE_DEVICES", "NVIDIA_VISIBLE_DEVICES",
			"HIP_VISIBLE_DEVICES", "ROCR_VISIBLE_DEVICES",
		}
	}
	return c
}

// Builtins returns a copy of the built-in capability registry.
func Builtins() map[string]Capability {
	out := make(map[string]Capability, len(builtins))
	for k, v := range builtins {
		out[k] = v
	}
	return out
}

// IsBuiltin reports whether name is a built-in capability without allocating a
// copy of the full built-in registry.
func IsBuiltin(name string) bool {
	_, ok := builtins[name]
	return ok
}

// LookupBuiltin returns the built-in capability definition for name without
// copying the full built-in registry. Callers must treat slice fields on the
// returned value as read-only.
func LookupBuiltin(name string) (Capability, bool) {
	c, ok := builtins[name]
	return c, ok
}

// MergedRegistry returns a registry combining built-ins with user-defined
// capabilities. When a user-defined capability has the same name as a
// built-in, its non-empty fields are layered on top of the built-in (slice
// fields concatenate-and-dedup, scalar fields are taken from the user-def
// only when non-zero). New user-defined names are added as-is. This lets a
// user add (e.g.) capabilities.ssh.ports without losing the built-in's
// description, EnableGuard, or EnvAllow.
func MergedRegistry(userDefined map[string]Capability) map[string]Capability {
	merged := Builtins()
	for name, user := range userDefined {
		if base, ok := merged[name]; ok {
			merged[name] = mergeCapability(base, user)
		} else {
			merged[name] = user
		}
	}
	return merged
}

func mergeCapability(base, user Capability) Capability {
	out := base
	if user.Description != "" {
		out.Description = user.Description
	}
	if user.Extends != "" {
		out.Extends = user.Extends
	}
	if user.NetworkMode != "" {
		out.NetworkMode = user.NetworkMode
	}
	out.Combines = fsutil.Dedup(append(base.Combines, user.Combines...))
	out.Unguard = fsutil.Dedup(append(base.Unguard, user.Unguard...))
	out.Readable = fsutil.Dedup(append(base.Readable, user.Readable...))
	out.Writable = fsutil.Dedup(append(base.Writable, user.Writable...))
	out.Deny = fsutil.Dedup(append(base.Deny, user.Deny...))
	out.EnvAllow = fsutil.Dedup(append(base.EnvAllow, user.EnvAllow...))
	out.EnableGuard = fsutil.Dedup(append(base.EnableGuard, user.EnableGuard...))
	out.Allow = fsutil.Dedup(append(base.Allow, user.Allow...))
	out.Ports = fsutil.Dedup(append(base.Ports, user.Ports...))
	return out
}
