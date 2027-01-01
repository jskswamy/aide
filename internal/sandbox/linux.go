//go:build linux

// Package sandbox implements OS-native sandboxing for agent processes.
package sandbox

import (
	"encoding/json"
	"fmt"
	"io"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"slices"
	"sort"
	"strconv"
	"strings"
	"syscall"

	"github.com/jskswamy/aide/pkg/seatbelt/guards"
	"github.com/landlock-lsm/go-landlock/landlock"
	llsyscall "github.com/landlock-lsm/go-landlock/landlock/syscall"
	"golang.org/x/sys/unix"
)

// LinuxSandbox implements Sandbox using Landlock (preferred) or bubblewrap (fallback).
type LinuxSandbox struct {
	lastTier *IsolationTier
}

// NewSandbox returns a Sandbox backed by Landlock (preferred) or bubblewrap.
func NewSandbox() Sandbox {
	return &LinuxSandbox{}
}

// Apply configures cmd to run under the best available OS-level sandbox.
// Landlock is preferred; bubblewrap is used as a fallback when Landlock is
// absent. Returns an error when the policy requires enforcement that the
// available backend cannot honour.
func (l *LinuxSandbox) Apply(cmd *exec.Cmd, policy Policy, runtimeDir string) (ApplyResult, error) {
	caps := DetectKernelCapabilities()
	tier := ComputeIsolationTier(caps, policy)
	l.lastTier = &tier

	if tier.Tier == TierUnavailable {
		if policy.ReadOnlyWorkspace {
			return ApplyResult{}, fmt.Errorf("sandbox: refusing read-only query without OS isolation: %s", tier.Reason)
		}
		fmt.Fprintf(os.Stderr, "aide: warning: OS-level sandboxing unavailable: %s\n", tier.Reason)
		return ApplyResult{}, nil
	}

	// Dispatch on the backend ComputeIsolationTier selected, not on raw
	// capability flags. The tier resolver may pick bwrap over a
	// kernel-present-but-degraded Landlock when the requested policy is
	// something bwrap can actually enforce (e.g. network=none on ABI < 4).
	switch tier.Backend {
	case BackendLandlock:
		if tier.Tier == TierDegraded {
			hasPortRules := len(policy.AllowPorts) > 0 || len(policy.DenyPorts) > 0
			remedy := "upgrade to kernel ≥ 6.7 (Landlock ABI 4), install bubblewrap, or set network to unrestricted"
			if hasPortRules {
				remedy = "upgrade to kernel ≥ 6.7 (Landlock ABI 4) or remove port rules"
			}
			return ApplyResult{}, fmt.Errorf("sandbox: %s; %s", tier.Reason, remedy)
		}
		return l.applyLandlock(cmd, policy, runtimeDir)
	case BackendBwrap:
		bwrapPath, err := exec.LookPath("bwrap")
		if err != nil {
			return ApplyResult{}, fmt.Errorf("sandbox: tier selected bubblewrap but `bwrap` not found on PATH: %w", err)
		}
		if tier.Tier == TierDegraded {
			fmt.Fprintf(os.Stderr, "aide: warning: sandbox degraded: %s\n", tier.Reason)
		}
		return l.applyBwrap(cmd, policy, bwrapPath)
	default:
		// Reaching this means ComputeIsolationTier returned a Backend value
		// other than BackendLandlock or BackendBwrap with Tier != Unavailable
		// — a bug in the tier resolver, an uninitialised IsolationTier, or a
		// new Backend constant that was added without a matching case here.
		// Fail closed: refuse to run the agent rather than silently launching
		// it unsandboxed with a misleading "no Landlock and no bwrap" message.
		return ApplyResult{}, fmt.Errorf("sandbox: unsupported backend %q for tier %q", tier.Backend, tier.Tier)
	}
}

// linuxSystemReadable is the minimal Landlock allow-list needed for any
// process to exec binaries and load shared libraries. Landlock denies by
// default; bwrap handles these separately via --ro-bind.
var linuxSystemReadable = []string{
	"/usr",
	"/bin",
	"/sbin",
	"/lib",
	"/lib64",
	"/lib32",
	"/libx32",
	"/proc",
	"/sys/fs/cgroup", // Bun/Node runtime queries cgroup membership; scoped to avoid exposing
	// /sys/class/net, /sys/bus/usb, /sys/kernel/security, and debugfs.
	"/etc/ld.so.cache",
	"/etc/resolv.conf",
	"/etc/ssl",
	"/etc/ca-certificates",
	"/etc/nsswitch.conf",
	"/etc/hosts",
	"/etc/host.conf",
	"/etc/gai.conf",
	"/etc/passwd",
	"/etc/group",
	"/etc/localtime",
	"/etc/timezone",
	// systemd-resolved DNS stub target (/etc/resolv.conf often symlinks here);
	// narrowed from blanket /run so /run/user/<uid>/ multiplexer sockets stay hidden.
	"/run/systemd/resolve",
	// /nix/store and Linuxbrew's prefix hold the real binaries that /usr/bin
	// symlinks resolve to on Nix(OS) and Linuxbrew hosts. Stat-probed at use
	// time, so non-Nix / non-Linuxbrew hosts pay nothing.
	"/nix/store",
	"/home/linuxbrew/.linuxbrew",
}

// /dev/pts and /dev/shm are listed even though /dev is present because
// Landlock evaluates rules per mount point and these are typically separate
// devpts/tmpfs mounts. Blanket /run is intentionally excluded so /run/user/<uid>/
// multiplexer and session sockets are never exposed by default.
var linuxSystemWritable = []string{
	"/dev",
	"/dev/pts",
	"/dev/shm",
}

func linuxGrantedPaths(policy Policy) GrantedPathSet {
	return DeriveGrantedPathSet(policy)
}

// linuxLandlockGrantedPaths augments the guard-derived GrantedPathSet with
// the system directories Landlock needs to allow before any process can exec
// or do interactive I/O. bwrap handles its own set, so this is Landlock-only.
func linuxLandlockGrantedPaths(policy Policy) GrantedPathSet {
	gps := DeriveGrantedPathSet(policy)

	if gps.OriginGuard == nil {
		gps.OriginGuard = make(map[string]string)
	}

	deniedSet := make(map[string]bool, len(gps.Denied))
	for _, d := range gps.Denied {
		deniedSet[d] = true
	}

	for _, p := range linuxSystemReadable {
		if _, err := os.Stat(p); err == nil {
			// Use resolveSymlink so the resolved path matches the symlink-resolved
			// entries in deniedSet. On merged-usr Linux (Ubuntu 22.04+, Fedora 36+)
			// /bin, /lib, /lib64, /sbin are symlinks to /usr/{bin,lib,…}. Using
			// filepath.Clean would produce "/bin" while deniedSet holds "/usr/bin",
			// letting a Landlock RODirs("/bin") rule grant access to the denied
			// /usr subtree at enforcement time (kernel follows the symlink).
			resolved := resolveSymlink(p)
			// Honour deny-wins: a guard or config that explicitly denied this
			// path (or any ancestor directory it lives under) must not be
			// overridden by the system-path bootstrap list.
			if isUnderDeniedTree(resolved, deniedSet) {
				continue
			}
			if !pathCoveredBy(resolved, gps.Writable, gps.Readable) {
				gps.Readable = append(gps.Readable, resolved)
				gps.OriginGuard[resolved] = "linux:system"
			}
		}
	}

	for _, p := range linuxSystemWritable {
		if _, err := os.Stat(p); err == nil {
			resolved := resolveSymlink(p)
			if isUnderDeniedTree(resolved, deniedSet) {
				continue
			}
			if !pathCoveredBy(resolved, gps.Writable, nil) {
				gps.Writable = append(gps.Writable, resolved)
				gps.OriginGuard[resolved] = "linux:system-writable"
			}
		}
	}

	// Preserve verified ScratchDir readable grants across splitAroundDenied so
	// aide-control's ~/.local/run/aide parent deny does not drop them while
	// non-runDir denies (never_allow, ExtraDenied) still take effect.
	scratchResolved, runDirVariants := verifiedScratchExemption(policy)
	if scratchResolved == "" {
		gps.Readable, gps.ListableDirs = splitAroundDenied(gps.Readable, gps.Denied, gps.OriginGuard)
	} else {
		var scratchReadable, otherReadable []string
		for _, r := range gps.Readable {
			if isSameOrDescendant(r, scratchResolved) {
				scratchReadable = append(scratchReadable, r)
			} else {
				otherReadable = append(otherReadable, r)
			}
		}
		var nonRunDenied []string
		for _, d := range gps.Denied {
			if !runDirVariants[d] {
				nonRunDenied = append(nonRunDenied, d)
			}
		}
		splitOther, listOther := splitAroundDenied(otherReadable, gps.Denied, gps.OriginGuard)
		splitScratch, listScratch := splitAroundDenied(scratchReadable, nonRunDenied, gps.OriginGuard)
		gps.Readable = slices.Concat(splitOther, splitScratch)
		gps.ListableDirs = slices.Concat(listOther, listScratch)
	}
	return gps
}

func isStrictDescendant(p, ancestor string) bool {
	return p != ancestor && isSameOrDescendant(p, ancestor)
}

// landlockUnenforcedDenies returns the denied and write-denied paths that sit
// inside or equal a writable grant. Landlock cannot block them, and splitting a
// writable directory would stop the agent creating files in it.
func landlockUnenforcedDenies(gps GrantedPathSet) map[string]string {
	out := map[string]string{}
	for _, d := range gps.Denied {
		for _, w := range gps.Writable {
			if isSameOrDescendant(d, w) {
				out[d] = w
				break
			}
		}
	}
	for _, d := range gps.WriteDenied {
		for _, w := range gps.Writable {
			if isSameOrDescendant(d, w) {
				out[d] = w
				break
			}
		}
	}
	return out
}

// landlockPolicyJSON is the serializable Policy projection passed to the
// __sandbox-apply re-exec. AgentModule is dropped (interface; not JSON-able);
// AgentReadable/Writable carry its resolved per-platform path output.
// Env must be included so that capability guards in the re-exec child can
// evaluate env-var-dependent paths (e.g. KUBECONFIG, AWS_CONFIG_FILE,
// DOCKER_CERT_PATH) identically to the parent — omitting it causes those
// guards to fall back to HOME-based defaults and their actual paths are
// absent from the Landlock allow-list, silently denying agent reads.
type landlockPolicyJSON struct {
	Guards              []string                            `json:"Guards,omitempty"`
	CustomGuards        map[string]guards.CustomGuardConfig `json:"CustomGuards,omitempty"`
	HomeDir             string                              `json:"HomeDir,omitempty"`
	Env                 []string                            `json:"Env,omitempty"`
	ProjectRoot         string                              `json:"ProjectRoot,omitempty"`
	MainWorktree        string                              `json:"MainWorktree,omitempty"`
	RuntimeDir          string                              `json:"RuntimeDir,omitempty"`
	TempDir             string                              `json:"TempDir,omitempty"`
	Network             NetworkMode                         `json:"Network,omitempty"`
	AllowPorts          []int                               `json:"AllowPorts,omitempty"`
	DenyPorts           []int                               `json:"DenyPorts,omitempty"`
	SSHPorts            []int                               `json:"SSHPorts,omitempty"`
	ExtraDenied         []string                            `json:"ExtraDenied,omitempty"`
	NeverAllow          []string                            `json:"NeverAllow,omitempty"`
	ExtraWritable       []string                            `json:"ExtraWritable,omitempty"`
	ExtraReadable       []string                            `json:"ExtraReadable,omitempty"`
	ExtraAllow          []string                            `json:"ExtraAllow,omitempty"`
	AllowedMultiplexers []string                            `json:"AllowedMultiplexers,omitempty"`
	MuxDenied           []string                            `json:"MuxDenied,omitempty"`
	ReadOnlyWorkspace   bool                                `json:"ReadOnlyWorkspace,omitempty"`
	ScratchDir          string                              `json:"ScratchDir,omitempty"`
	AllowUnixSockets    []string                            `json:"AllowUnixSockets,omitempty"`
	AllowSubprocess     bool                                `json:"AllowSubprocess"`
	CleanEnv            bool                                `json:"CleanEnv"`
	EnvAllow            []string                            `json:"EnvAllow,omitempty"`
	EnvDeny             []string                            `json:"EnvDeny,omitempty"`
	AgentReadable       []string                            `json:"AgentReadable,omitempty"`
	AgentWritable       []string                            `json:"AgentWritable,omitempty"`
}

func policyToJSON(p Policy) (landlockPolicyJSON, error) {
	j := landlockPolicyJSON{
		Guards:              p.Guards,
		CustomGuards:        p.CustomGuards,
		HomeDir:             p.HomeDir,
		Env:                 p.Env,
		ProjectRoot:         p.ProjectRoot,
		MainWorktree:        p.MainWorktree,
		RuntimeDir:          p.RuntimeDir,
		TempDir:             p.TempDir,
		Network:             p.Network,
		AllowPorts:          p.AllowPorts,
		DenyPorts:           p.DenyPorts,
		SSHPorts:            p.SSHPorts,
		ExtraDenied:         p.ExtraDenied,
		NeverAllow:          p.NeverAllow,
		ExtraWritable:       p.ExtraWritable,
		ExtraReadable:       p.ExtraReadable,
		ExtraAllow:          p.ExtraAllow,
		AllowedMultiplexers: p.AllowedMultiplexers,
		MuxDenied:           p.MuxDenied,
		ReadOnlyWorkspace:   p.ReadOnlyWorkspace,
		ScratchDir:          p.ScratchDir,
		AllowUnixSockets:    p.AllowUnixSockets,
		AllowSubprocess:     p.AllowSubprocess,
		CleanEnv:            p.CleanEnv,
		EnvAllow:            p.EnvAllow,
		EnvDeny:             p.EnvDeny,
	}
	if p.AgentModule != nil {
		// Re-evaluate the module so we can serialise its per-platform path
		// grants for the re-exec child (which receives AgentModule=nil after
		// policyFromJSON). The macOS Rules slice is intentionally discarded
		// — the child enforces via Landlock, not Seatbelt.
		//
		// HomeDir is required: every Linux agent module derives its
		// writable/readable paths from $HOME (e.g. Claude's CLAUDE_CONFIG_DIR
		// under ~/.config/aide/claude). Silently swallowing the error here
		// would yield j.AgentWritable == nil, which means the re-exec child
		// enforces a Landlock allow-list with no agent-config dir at all —
		// every subsequent agent write is then dropped by the kernel with no
		// user-visible diagnostic. Fail fast instead.
		if p.HomeDir == "" {
			return landlockPolicyJSON{}, fmt.Errorf("resolve $HOME for agent module %q: HomeDir not set on policy", p.AgentModule.Name())
		}
		moduleResult := p.AgentModule.Rules(p.ToSeatbeltContext())
		// Both the deny-exception (Allowed) and first-class read-only
		// (Readable) channels become readable grants under Landlock.
		j.AgentReadable = append(append([]string{}, moduleResult.Allowed...), moduleResult.Readable...)
		j.AgentWritable = moduleResult.Writable
	}
	return j, nil
}

// policyFromJSON inverts policyToJSON. AgentModule stays nil (unused for
// enforcement); AgentReadable / AgentWritable are folded into the policy's
// extra-readable / extra-writable lists.
func policyFromJSON(j landlockPolicyJSON) Policy {
	extraReadable := append([]string{}, j.ExtraReadable...)
	extraReadable = append(extraReadable, j.AgentReadable...)
	return Policy{
		Guards:              j.Guards,
		CustomGuards:        j.CustomGuards,
		HomeDir:             j.HomeDir,
		Env:                 j.Env,
		ProjectRoot:         j.ProjectRoot,
		MainWorktree:        j.MainWorktree,
		RuntimeDir:          j.RuntimeDir,
		TempDir:             j.TempDir,
		Network:             j.Network,
		AllowPorts:          j.AllowPorts,
		DenyPorts:           j.DenyPorts,
		SSHPorts:            j.SSHPorts,
		ExtraDenied:         j.ExtraDenied,
		NeverAllow:          j.NeverAllow,
		ExtraWritable:       append([]string{}, j.ExtraWritable...),
		ExtraReadable:       extraReadable,
		ExtraAllow:          j.ExtraAllow,
		AllowedMultiplexers: j.AllowedMultiplexers,
		MuxDenied:           j.MuxDenied,
		ReadOnlyWorkspace:   j.ReadOnlyWorkspace,
		ScratchDir:          j.ScratchDir,
		AllowUnixSockets:    j.AllowUnixSockets,
		AllowSubprocess:     j.AllowSubprocess,
		CleanEnv:            j.CleanEnv,
		EnvAllow:            j.EnvAllow,
		EnvDeny:             j.EnvDeny,
		agentWritable:       append([]string{}, j.AgentWritable...),
	}
}

// applyLandlock re-execs aide with __sandbox-apply (Landlock can only restrict
// the calling process; the re-exec target self-applies the filter then execs
// the agent).
func (l *LinuxSandbox) applyLandlock(cmd *exec.Cmd, policy Policy, _ string) (ApplyResult, error) {
	policyJSON, err := policyToJSON(policy)
	if err != nil {
		return ApplyResult{}, fmt.Errorf("build sandbox policy: %w", err)
	}
	policyBytes, err := json.Marshal(policyJSON)
	if err != nil {
		return ApplyResult{}, fmt.Errorf("marshal sandbox policy: %w", err)
	}

	resolvedPolicy := policyFromJSON(policyJSON)
	gps := linuxLandlockGrantedPaths(resolvedPolicy)
	if err := checkWritableNeverAllowOverlap(resolvedPolicy, gps); err != nil {
		return ApplyResult{}, err
	}
	_, missing := buildLandlockFSRulesWithWarnings(gps, nil)
	emitLandlockWarnings(os.Stderr, gps, missing)

	policyFD, err := writePolicyToMemfd(policyBytes)
	if err != nil {
		return ApplyResult{}, err
	}

	aideBin, err := os.Executable()
	if err != nil {
		_ = policyFD.Close()
		return ApplyResult{}, fmt.Errorf("resolve aide binary: %w", err)
	}

	// Pass the kernel-allocated fd number explicitly in argv and return policyFD
	// in ApplyResult so callers keep it alive until exec and can Close() it after
	// cmd.Start() or on hot restarts.
	policyFDNum := int(policyFD.Fd())
	cmd.ExtraFiles = []*os.File{policyFD}

	originalArgs := cmd.Args
	innerArgs := append(
		[]string{"aide", "__sandbox-apply", fmt.Sprintf("--policy-fd=%d", policyFDNum), "--"},
		originalArgs...,
	)
	cmd.Path = aideBin
	cmd.Args = innerArgs

	if policy.CleanEnv || len(policy.EnvDeny) > 0 {
		cmd.Env = FilterEnv(cmd.Env, policy)
	}

	return ApplyResult{ExtraFiles: []*os.File{policyFD}}, nil
}

func emitLandlockWarnings(w io.Writer, gps GrantedPathSet, missing []string) {
	if len(missing) > 0 {
		fmt.Fprintf(w, "aide: warning: sandbox.paths-missing: Landlock skipped uncreated paths: %s\n", strings.Join(missing, ", "))
	}
	unenforced := landlockUnenforcedDenies(gps)
	if len(unenforced) > 0 {
		denies := make([]string, 0, len(unenforced))
		for d := range unenforced {
			denies = append(denies, d)
		}
		sort.Strings(denies)
		for _, d := range denies {
			fmt.Fprintf(w, "aide: warning: sandbox: Landlock cannot enforce deny %q inside writable %q\n", d, unenforced[d])
		}
	}
}

// shouldGateNetwork decides whether to enable Landlock network gating.
// landlock.V5.Restrict denies all TCP traffic without explicit rules, so the
// gate is on whenever the user expressed restriction intent — network=none,
// or outbound with any non-unrestricted port policy. Gating on
// portPolicy.Mode (not len(AllowSet)) is intentional: when DenyPorts covers
// every port, DerivePortPolicy returns Mode="deny_complement" with an empty
// AllowSet, and the user's deny-all-ports intent must still produce
// "no outbound TCP" rather than silently passing all traffic through.
//
// Limitation: in "outbound, no port rules" we cannot mirror macOS's
// inbound-bind block — Landlock has no wildcard form for ConnectTCP/BindTCP.
func shouldGateNetwork(mode NetworkMode, portPolicy PortPolicyEffective) bool {
	if mode == NetworkNone {
		return true
	}
	if mode == NetworkUnrestricted {
		return false
	}
	return portPolicy.Mode != "unrestricted"
}

// writePolicyToMemfd writes policyBytes to an anonymous in-memory file
// (memfd_create) and returns an *os.File whose fd is suitable for inheritance
// across syscall.Exec.
//
// MFD_CLOEXEC is intentionally NOT set. The production launcher invokes
// SyscallExecer.Exec → raw syscall.Exec, which does NOT honour cmd.ExtraFiles
// (that is a *exec.Cmd.Start-only abstraction). The only way to deliver the
// memfd to the re-exec child is via fd inheritance, which requires
// FD_CLOEXEC to be clear at exec time. The caller is expected to encode the
// kernel-allocated fd number in argv (e.g. --policy-fd=N) so the child can
// locate it without assuming a fixed fd.
//
// Confidentiality is preserved by the kernel-backed memfd never touching disk
// and being reclaimed once both ends close.
//
// Note we deliberately do NOT dup the fd onto a fixed low number such as 3.
// In Go test processes, fd 3 is occupied by the test framework's testlogfile;
// dup2'ing onto it silently breaks subsequent tests. Letting the kernel pick
// the fd avoids that collision and is sufficient because the fd number is
// passed explicitly in argv.
//
// The caller receives the *os.File in ApplyResult.ExtraFiles and MUST keep it
// reachable across syscall.Exec (e.g. via runtime.KeepAlive / defer Close) so
// os.NewFile's runtime finalizer does not close the fd prematurely, and close
// it after child start on supervisor/diagnose paths.
func writePolicyToMemfd(policyBytes []byte) (*os.File, error) {
	fd, err := unix.MemfdCreate("landlock-policy", 0)
	if err != nil {
		return nil, fmt.Errorf("memfd_create for sandbox policy: %w", err)
	}
	f := os.NewFile(uintptr(fd), "landlock-policy")
	if _, err := f.Write(policyBytes); err != nil {
		_ = f.Close()
		return nil, fmt.Errorf("write sandbox policy to memfd: %w", err)
	}
	if _, err := f.Seek(0, io.SeekStart); err != nil {
		_ = f.Close()
		return nil, fmt.Errorf("seek sandbox policy memfd: %w", err)
	}
	return f, nil
}

// RunSandboxApply is the __sandbox-apply re-exec handler. Runs in the child
// process so Landlock restricts only this process and the agent it execs.
func RunSandboxApply(policyFDStr string, agentCmd []string) error {
	fdNum, err := strconv.Atoi(policyFDStr)
	if err != nil {
		return fmt.Errorf("invalid --policy-fd value %q: %w", policyFDStr, err)
	}
	policyFile := os.NewFile(uintptr(fdNum), "landlock-policy")
	policyBytes, err := io.ReadAll(policyFile)
	_ = policyFile.Close()
	if err != nil {
		return fmt.Errorf("read sandbox policy from fd %d: %w", fdNum, err)
	}

	var pj landlockPolicyJSON
	if err := json.Unmarshal(policyBytes, &pj); err != nil {
		return fmt.Errorf("unmarshal sandbox policy: %w", err)
	}
	policy := policyFromJSON(pj)
	if err := guards.SetCustomGuards(policy.CustomGuards); err != nil {
		return fmt.Errorf("custom guards in sandbox policy: %w", err)
	}

	// Resolve agent path before Landlock takes effect; LookPath needs FS access.
	agentPath, err := exec.LookPath(agentCmd[0])
	if err != nil {
		return fmt.Errorf("agent not found: %w", err)
	}
	agentPath = filepath.Clean(agentPath)

	gps := linuxLandlockGrantedPaths(policy)
	if err := checkWritableNeverAllowOverlap(policy, gps); err != nil {
		return err
	}

	// Both the agent symlink and its resolved target must be readable for execve.
	// Unconditionally include the aide binary as well so both AllowSubprocess=false
	// PID-namespace re-execs and AllowSubprocess=true headless `aide __mcp-bridge`
	// invocations succeed for non-/usr installs (e.g. ~/go/bin/aide).
	execPaths := collectAgentExecPaths(agentPath)
	aideBin, aerr := os.Executable()
	if aerr != nil {
		return fmt.Errorf("resolve aide executable path for Landlock allow-list: %w", aerr)
	}
	execPaths = append(execPaths, collectAgentExecPaths(filepath.Clean(aideBin))...)
	rules := buildLandlockFSRules(gps, execPaths)

	// Validate raw ports — DerivePortPolicy silently drops out-of-range values.
	if err := ValidatePortRange(policy.AllowPorts); err != nil {
		return fmt.Errorf("port policy: %w", err)
	}
	if err := ValidatePortRange(policy.DenyPorts); err != nil {
		return fmt.Errorf("port policy: %w", err)
	}
	caps := DetectKernelCapabilities()
	portPolicy := DerivePortPolicy(policy, caps.LandlockABI >= 4)

	cfg := landlock.V5.BestEffort()

	// Filesystem restriction — its own ruleset (~50 rules, well under the
	// per-ruleset kernel limit of 65536).
	if err := cfg.RestrictPaths(rules...); err != nil {
		return fmt.Errorf("landlock restrict-paths: %w", err)
	}

	// Network restriction — separate ruleset so filesystem rules and network
	// rules never share a ruleset. deny_complement generates up to 65534
	// ConnectTCP rules; combined with ~50 filesystem rules in a single ruleset
	// that would exceed the kernel's 65536-rule-per-ruleset ceiling (EMFILE).
	// Calling RestrictNet separately keeps each ruleset well within the limit.
	// RestrictNet with zero rules (NetworkNone) blocks all TCP connections.
	if shouldGateNetwork(policy.Network, portPolicy) {
		var portRules []landlock.Rule
		for _, port := range portPolicy.AllowSet {
			portRules = append(portRules, landlock.ConnectTCP(port))
		}
		if err := cfg.RestrictNet(portRules...); err != nil {
			return fmt.Errorf("landlock restrict-net: %w", err)
		}
	}

	if !policy.AllowSubprocess {
		// Fork into a new PID namespace so the agent and all its descendants
		// are isolated from host processes. The child (__sandbox-exec) installs
		// the seccomp filter before exec-ing the agent; seccomp must be
		// installed INSIDE the new namespace so this process (the parent,
		// which still needs to fork) is not itself restricted. Landlock is
		// inherited across fork and execve so the child is already restricted.
		return forkExecInPIDNamespace(agentPath, agentCmd)
	}

	return syscall.Exec(agentPath, agentCmd, os.Environ())
}

func buildLandlockFSRules(gps GrantedPathSet, execPaths []string) []landlock.Rule {
	rules, _ := buildLandlockFSRulesWithWarnings(gps, execPaths)
	return rules
}

func buildLandlockFSRulesWithWarnings(gps GrantedPathSet, execPaths []string) ([]landlock.Rule, []string) {
	var rules []landlock.Rule
	var missing []string
	recordMissing := func(p string) {
		origin := gps.OriginGuard[p]
		if origin == "" || origin == "config:extra_writable" || origin == "config:extra_readable" || origin == "agent:writable" {
			missing = append(missing, p)
		}
	}
	for _, p := range gps.Writable {
		info, err := os.Stat(p)
		if err != nil {
			recordMissing(p)
			continue
		}
		var rule landlock.FSRule
		if info.IsDir() {
			// WithRefer adds LANDLOCK_ACCESS_FS_REFER, which is required for any
			// rename or hard-link operation whose source dirfd differs from the
			// destination dirfd — even within the same writable subtree on the
			// same filesystem. Without it, the kernel returns synthetic EXDEV.
			// This breaks ordinary tooling that relies on cross-directory
			// renames (cargo/rustc rmeta staging, npm/pnpm pack, git temp-rename
			// commits, atomic-write-via-tempfile patterns), so we grant REFER on
			// every writable directory rule. REFER is safe to grant: the kernel
			// still verifies that the destination's parent has at least the same
			// access rights as the source's parent, so it cannot be used to
			// escape the sandbox.
			rule = landlock.RWDirs(p).WithRefer()
		} else {
			// Non-directory paths (such as multiplexer Unix sockets) cannot
			// receive directory access rights under Landlock (EINVAL).
			rule = landlock.RWFiles(p)
		}
		// /dev needs ioctl for TIOCGWINSZ/TCGETS on tty devices; RWDirs/RWFiles omit it.
		if p == "/dev" || strings.HasPrefix(p, "/dev/") {
			rule = rule.WithIoctlDev()
		}
		rules = append(rules, rule)
	}

	allReadable := appendMissingPaths(gps.Readable, gps.Writable, execPaths)
	for _, p := range allReadable {
		info, err := os.Stat(p)
		if err != nil {
			recordMissing(p)
			continue
		}
		if info.IsDir() {
			rules = append(rules, landlock.RODirs(p))
		} else {
			rules = append(rules, landlock.ROFiles(p))
		}
	}
	for _, p := range gps.ListableDirs {
		if pathExists(p) {
			rules = append(rules, landlock.PathAccess(llsyscall.AccessFSReadDir, p))
		}
	}
	return rules, missing
}

// forkExecInPIDNamespace forks into a new PID namespace, runs
// __sandbox-exec (which installs seccomp and execs the agent), waits for
// it, and exits with the same code/signal. Seccomp is NOT installed on
// this (parent) process so that the fork itself succeeds; the child installs
// it before replacing itself with the agent.
//
// Architectural note — why syscall.ForkExec here does not violate the
// single-exec-point rule enforced by internal/launcher:
//
// The parent aide process reaches the launcher's Execer.Exec call exactly
// once. That call does syscall.Exec (replacing the process image) with
// aide __sandbox-apply as the target, which lands in RunSandboxApply.
// forkExecInPIDNamespace is called from RunSandboxApply — i.e. it runs
// inside the already-exec'd __sandbox-apply child, not inside the original
// launcher. The parent aide process no longer exists at this point.
//
// Consequence for future pre-exec hooks: any hook registered in
// internal/launcher fires before Execer.Exec and therefore runs before
// __sandbox-apply is ever invoked. It will NOT fire again for the
// grandchild (agent) spawned here. That is intentional: sandbox setup,
// seccomp, and Landlock are all in-process operations that must happen
// inside the re-exec child; they are not subject to launcher-level hooks.
func forkExecInPIDNamespace(agentPath string, agentCmd []string) error {
	aideBin, err := os.Executable()
	if err != nil {
		return fmt.Errorf("resolve aide binary for PID namespace fork: %w", err)
	}

	// Phase 2 of __sandbox-apply: args[0] == "--" signals the seccomp+exec
	// path. The resolved agent path is passed separately so the child doesn't
	// need LookPath (which may fail under Landlock restriction), and the
	// original agentCmd is preserved intact so argv[0] in the exec'd agent
	// matches what the AllowSubprocess=true branch produces.
	execArgs := buildPhase2ExecArgs(agentPath, agentCmd)

	pid, err := syscall.ForkExec(aideBin, execArgs, &syscall.ProcAttr{
		Env:   os.Environ(),
		Files: []uintptr{0, 1, 2}, // inherit stdin/stdout/stderr
		Sys:   &syscall.SysProcAttr{Cloneflags: syscall.CLONE_NEWPID},
	})
	if err != nil {
		if err == syscall.EPERM {
			// CLONE_NEWPID without a user namespace requires CAP_SYS_ADMIN,
			// which unprivileged users don't have. Fall back to seccomp-only
			// enforcement: the child installs the no-subprocess filter and
			// execs the agent without PID namespace isolation. Subprocess
			// creation is still blocked by seccomp; only namespace containment
			// is lost.
			fmt.Fprintf(os.Stderr, "aide: sandbox: CLONE_NEWPID unavailable (EPERM), using seccomp-only subprocess enforcement\n")
			return syscall.Exec(aideBin, execArgs, os.Environ())
		}
		return fmt.Errorf("fork into PID namespace: %w", err)
	}

	// Forward signals from this process to the child. Subscribe only to
	// forwarding-relevant signals; subscribing to all signals with an
	// unbuffered-per-signal channel can cause drops under high signal load
	// (e.g. a burst of SIGCHLD from other goroutines before Wait drains the
	// channel). SIGCHLD is intentionally excluded — it is not meaningful for
	// the child process and is handled by Wait4.
	sigCh := make(chan os.Signal, 32)
	signal.Notify(sigCh,
		syscall.SIGTERM, syscall.SIGINT, syscall.SIGHUP,
		syscall.SIGUSR1, syscall.SIGUSR2,
		syscall.SIGWINCH, syscall.SIGCONT, syscall.SIGTSTP,
	)
	go func() {
		for sig := range sigCh {
			if s, ok := sig.(syscall.Signal); ok {
				// ESRCH: child already exited before Wait4 drained the channel — harmless.
				// EPERM: unexpected; would mean the PID namespace boundary blocked the signal,
				// but forkExecInPIDNamespace is the init process of the new namespace so Kill
				// should always succeed while the child lives. Both cases are non-actionable
				// here: the signal loop is best-effort forwarding and Wait4 will surface the
				// true exit status regardless.
				_ = syscall.Kill(pid, s)
			}
		}
	}()

	var wstatus syscall.WaitStatus
	for {
		_, werr := syscall.Wait4(pid, &wstatus, 0, nil)
		if werr == nil {
			break
		}
		if werr == syscall.EINTR {
			continue
		}
		signal.Stop(sigCh)
		close(sigCh)
		return fmt.Errorf("wait for sandboxed agent: %w", werr)
	}

	signal.Stop(sigCh)
	close(sigCh)

	if wstatus.Exited() {
		os.Exit(wstatus.ExitStatus())
	}
	if wstatus.Signaled() {
		// Reset disposition to SIG_DFL first so the kernel terminates this
		// process synchronously, then block to avoid os.Exit racing with
		// the still-async delivery. Without this, the parent sometimes
		// sees WIFEXITED(1) instead of WIFSIGNALED(sig), which shells
		// and supervisors use to distinguish crashes from clean exits.
		sig := wstatus.Signal()
		signal.Reset(sig)
		_ = syscall.Kill(os.Getpid(), sig)
		select {}
	}
	os.Exit(1)
	return nil // unreachable; satisfies the error return signature
}

// buildPhase2ExecArgs constructs the args slice for the second re-exec of
// aide __sandbox-apply (Phase 2: seccomp install + exec inside the PID
// namespace). The slot layout is:
//
//	[0] "aide"                  — argv[0] of the aide re-exec
//	[1] "__sandbox-apply"
//	[2] "--"                    — Phase 2 sentinel
//	[3] agentPath               — absolute binary path for syscall.Exec
//	[4:] agentCmd               — the agent's full argv, including the
//	                              original argv[0] (the name as the user
//	                              invoked it) so the agent sees the same
//	                              argv[0] as it does under
//	                              AllowSubprocess=true.
//
// Passing agentPath and agentCmd[0] independently avoids the previous bug
// where the resolved absolute path overwrote the agent's argv[0], silently
// diverging the two AllowSubprocess paths for any tool that gates on argv[0]
// (busybox multi-call binaries, Node.js process.argv[0], etc.).
func buildPhase2ExecArgs(agentPath string, agentCmd []string) []string {
	out := make([]string, 0, 4+len(agentCmd))
	out = append(out, "aide", "__sandbox-apply", "--", agentPath)
	out = append(out, agentCmd...)
	return out
}

// RunSandboxExec is the __sandbox-exec re-exec handler. It runs inside the
// PID namespace created by forkExecInPIDNamespace, installs the no-subprocess
// seccomp filter, and then execs the agent. The filter must be installed here
// (inside the fork) rather than in the parent so the parent's fork() call is
// not itself blocked by seccomp.
//
// agentPath is the absolute binary to exec; agentCmd is the agent's full
// argv (agentCmd[0] is the name to show in argv[0]). They are independent so
// the kernel loads the right ELF while the program sees its original name.
//
// agentPath is stat'd before seccomp installs so a missing binary returns a
// clean error instead of leaving the process in a seccomp-restricted state
// that cannot exec anything else.
func RunSandboxExec(agentPath string, agentCmd []string) error {
	if agentPath == "" {
		return fmt.Errorf("no agent path")
	}
	if len(agentCmd) == 0 {
		return fmt.Errorf("no agent command")
	}

	if _, err := os.Stat(agentPath); err != nil {
		return fmt.Errorf("agent not found: %w", err)
	}

	if err := installNoSubprocessSeccomp(); err != nil {
		return fmt.Errorf("install seccomp: %w", err)
	}

	return syscall.Exec(agentPath, agentCmd, os.Environ())
}

// GenerateProfile returns a human-readable text describing the sandbox profile
// that would be applied for the given policy (tier, paths, port policy).
func (l *LinuxSandbox) GenerateProfile(policy Policy) (string, error) {
	var b strings.Builder

	tier := PlatformIsolationTier(policy)

	fmt.Fprintf(&b, "# Tier: %s\n", tier.Tier)
	fmt.Fprintf(&b, "# Backend: %s\n", tier.Backend)
	if tier.Reason != "" {
		fmt.Fprintf(&b, "# Reason: %s\n", tier.Reason)
	}
	fmt.Fprintf(&b, "# Port filtering: %s\n\n", tier.PortFiltering)

	// Use linuxLandlockGrantedPaths so the profile includes the system-path
	// bootstrap entries (/usr, /lib, /proc, /dev, etc.) that Landlock must
	// allow before any process can exec or do I/O. linuxGrantedPaths only
	// returns the guard-derived set and was giving aide sandbox show an
	// incomplete picture of what the Landlock backend actually enforces.
	gps := linuxLandlockGrantedPaths(policy)
	writable := gps.Writable
	readable := gps.Readable
	denied := gps.Denied

	b.WriteString("# Linux Sandbox Profile\n\n")

	b.WriteString("## Writable paths\n")
	for _, p := range writable {
		fmt.Fprintf(&b, "  %s\n", p)
	}

	b.WriteString("\n## Readable paths\n")
	for _, p := range readable {
		fmt.Fprintf(&b, "  %s\n", p)
	}

	var unenforced map[string]string
	if tier.Backend == BackendLandlock {
		unenforced = landlockUnenforcedDenies(gps)
	}
	if len(denied) > 0 {
		b.WriteString("\n## Denied paths\n")
		for _, p := range denied {
			if w, ok := unenforced[p]; ok {
				fmt.Fprintf(&b, "  %s  # not enforced: Landlock cannot block inside writable %s\n", p, w)
				continue
			}
			fmt.Fprintf(&b, "  %s\n", p)
		}
	}
	if len(gps.WriteDenied) > 0 {
		b.WriteString("\n## Write-denied paths\n")
		for _, p := range gps.WriteDenied {
			if w, ok := unenforced[p]; ok {
				fmt.Fprintf(&b, "  %s  # not enforced: Landlock cannot block inside writable %s\n", p, w)
				continue
			}
			fmt.Fprintf(&b, "  %s\n", p)
		}
	}

	caps := DetectKernelCapabilities()
	portPolicy := DerivePortPolicy(policy, caps.LandlockABI >= 4)
	fmt.Fprintf(&b, "\n## Network: %s\n", policy.Network)
	fmt.Fprintf(&b, "## Port policy mode: %s\n", portPolicy.Mode)
	if len(portPolicy.AllowSet) > 0 {
		if portPolicy.Mode == "deny_complement" {
			// AllowSet spans the full port range (1-65535 minus denied) — printing
			// every entry would be unreadably verbose. Show only the denied list.
			b.WriteString("## Deny ports:")
			for _, p := range policy.DenyPorts {
				fmt.Fprintf(&b, " %d", p)
			}
			b.WriteString("\n")
		} else {
			b.WriteString("## Allow ports:")
			for _, port := range portPolicy.AllowSet {
				fmt.Fprintf(&b, " %d", port)
			}
			b.WriteString("\n")
		}
	}
	if !portPolicy.Enforceable {
		b.WriteString("## Warning: port filtering not enforceable with current backend\n")
	}

	fmt.Fprintf(&b, "\n## Allow subprocess: %v\n", policy.AllowSubprocess)
	fmt.Fprintf(&b, "## Clean env: %v\n", policy.CleanEnv)

	return b.String(), nil
}

// applyBwrap wraps the command with bubblewrap for filesystem isolation.
func (l *LinuxSandbox) applyBwrap(cmd *exec.Cmd, policy Policy, bwrapPath string) (ApplyResult, error) {
	var bwrapArgs []string

	gps := linuxGrantedPaths(policy)
	if err := checkWritableNeverAllowOverlap(policy, gps); err != nil {
		return ApplyResult{}, err
	}
	writable := gps.Writable
	readable := gps.Readable
	denied := gps.Denied

	// System essentials first so baseline mounts (notably --tmpfs /tmp)
	// establish the root layout before policy writable/readable submounts
	// under /tmp (such as RuntimeDir or temp project roots) are bound on top.
	// Mirror linuxSystemReadable so the bwrap fallback grants the same
	// baseline the Landlock backend grants — TLS bundle, NSS resolution,
	// passwd/group lookup, ld.so cache, /run/systemd/resolve, /nix/store and
	// Linuxbrew on those hosts.
	for _, p := range linuxSystemReadable {
		if p == "/proc" {
			continue // bwrap mounts a fresh procfs via --proc below
		}
		bwrapArgs = append(bwrapArgs, "--ro-bind-try", p, p)
	}
	// Mirror linuxSystemWritable without blanket /run (so /run/user/<uid>/
	// multiplexer sockets are never exposed by default).
	bwrapArgs = append(bwrapArgs,
		"--proc", "/proc",
		"--dev", "/dev",
		"--perms", "01777", "--tmpfs", "/dev/shm",
		"--tmpfs", "/tmp",
	)

	// Writable paths: --bind-try src src
	writableSet := make(map[string]bool, len(writable))
	for _, p := range writable {
		writableSet[p] = true
		bwrapArgs = append(bwrapArgs, "--bind-try", p, p)
	}

	// Readable paths: --ro-bind-try src src (skip paths already bound writable).
	for _, p := range readable {
		if writableSet[p] {
			continue
		}
		bwrapArgs = append(bwrapArgs, "--ro-bind-try", p, p)
	}

	// Managed Pi's launcher uses lexical PATH/current links even though the
	// grant set is canonical. Recreate links, never their private parent trees.
	mounted := append(append(append([]string{}, writable...), readable...), linuxSystemReadable...)
	mounted = append(mounted, linuxSystemWritable...)
	linkArgs, err := piManagedSymlinkArgs(policy, mounted)
	if err != nil {
		return ApplyResult{}, err
	}
	bwrapArgs = append(bwrapArgs, linkArgs...)

	// Write-denied paths (e.g. <projectRoot>/.aide.yaml, ~/.config/aide,
	// ~/.local/share/aide):
	//   - Existing regular files get --ro-bind-try <p> <p>.
	//   - Symlinks get --ro-bind-try on their resolved target when it exists,
	//     without creating untracked files in projectRoot; warn when the symlink
	//     itself lives inside a writable bind (bwrap cannot block unlinking it).
	//   - Existing directories covered by any writable ancestor (e.g. ExtraWritable
	//     ~/.config or ~) get --ro-bind-try <p> <p> so the writable parent cannot
	//     leave aide state writable.
	// Absent files are NOT created on the host (keeping git status clean; SHA-256
	// trust verification catches new files).
	seenWriteDenied := make(map[string]bool, len(gps.WriteDenied))
	var overlaidWriteDeniedDirs []string
	coveringWritableAncestor := func(p string) (string, bool) {
		for _, w := range writable {
			if isSameOrDescendant(p, w) {
				return w, true
			}
		}
		return "", false
	}
	for _, p := range gps.WriteDenied {
		linfo, err := os.Lstat(p)
		if err != nil {
			continue
		}
		if linfo.Mode()&os.ModeSymlink != 0 {
			if anc, ok := coveringWritableAncestor(p); ok {
				fmt.Fprintf(os.Stderr, "aide: warning: write-denied symlink %s lives inside writable %s; bubblewrap cannot prevent unlink of the symlink\n", p, anc)
			}
			target, rerr := filepath.EvalSymlinks(p)
			if rerr != nil {
				continue
			}
			tinfo, serr := os.Stat(target)
			if serr != nil {
				continue
			}
			if tinfo.IsDir() {
				if _, ok := coveringWritableAncestor(target); ok && !seenWriteDenied[target] {
					seenWriteDenied[target] = true
					bwrapArgs = append(bwrapArgs, "--ro-bind-try", target, target)
					overlaidWriteDeniedDirs = append(overlaidWriteDeniedDirs, target)
				}
				continue
			}
			if !seenWriteDenied[target] {
				seenWriteDenied[target] = true
				bwrapArgs = append(bwrapArgs, "--ro-bind-try", target, target)
			}
			continue
		}
		if linfo.IsDir() {
			if _, ok := coveringWritableAncestor(p); ok && !seenWriteDenied[p] {
				seenWriteDenied[p] = true
				bwrapArgs = append(bwrapArgs, "--ro-bind-try", p, p)
				overlaidWriteDeniedDirs = append(overlaidWriteDeniedDirs, p)
			}
			continue
		}
		if !seenWriteDenied[p] {
			seenWriteDenied[p] = true
			bwrapArgs = append(bwrapArgs, "--ro-bind-try", p, p)
		}
	}

	// Re-bind any writable strict descendant of an overlaid WriteDenied
	// directory (e.g. agent-vouched ~/.config/aide/claude inside ~/.config/aide)
	// AFTER WriteDenied overlays and BEFORE Denied overlays and --remount-ro /.
	for _, w := range writable {
		for _, wd := range overlaidWriteDeniedDirs {
			if isStrictDescendant(w, wd) {
				bwrapArgs = append(bwrapArgs, "--bind-try", w, w)
				break
			}
		}
	}

	// Denied paths: directories get a fresh empty tmpfs; files get a
	// /dev/null overlay. The earlier "parent dir restriction handles it"
	// comment was wrong — when only a specific file is denied (e.g.
	// extra_denied: /etc/secret.conf), its parent directory is typically
	// in the readable bind set, so the file would otherwise remain visible
	// through that parent's --ro-bind-try. Overlaying /dev/null on the
	// exact path shadows the parent bind for that one inode. /dev/null
	// is the host's /dev/null (bwrap resolves --ro-bind sources against
	// the host fs), available regardless of the sandbox's fresh --dev /dev.
	//
	// Asymmetry note: Landlock has no point-deny. A deny inside a read-only
	// grant is enforced by splitting the grant (splitAroundDenied); one
	// inside a writable grant stays accessible under Landlock. bwrap closes
	// both.
	//
	// Denied dirs get a read-only (0555) tmpfs, not just an empty one: a
	// default-mode tmpfs is owner-writable, so a sandboxed process could
	// still CREATE files inside a denied directory.
	scratchResolved, runDirVariants := verifiedScratchExemption(policy)
	var overlaidScratchParents []string
	var remainingDenied []string
	for _, p := range denied {
		info, err := os.Stat(p)
		if err != nil {
			continue
		}
		if info.IsDir() && scratchResolved != "" && runDirVariants[p] && isStrictDescendant(scratchResolved, p) {
			// Pass 1: mount writable tmpfs on ~/.local/run/aide so we can re-bind
			// ScratchDir descendants underneath it, then remount the parent read-only.
			bwrapArgs = append(bwrapArgs, "--tmpfs", p)
			overlaidScratchParents = append(overlaidScratchParents, p)
			continue
		}
		remainingDenied = append(remainingDenied, p)
	}
	if len(overlaidScratchParents) > 0 {
		for _, w := range writable {
			if isSameOrDescendant(w, scratchResolved) {
				bwrapArgs = append(bwrapArgs, "--bind-try", w, w)
			}
		}
		for _, r := range readable {
			if isSameOrDescendant(r, scratchResolved) {
				bwrapArgs = append(bwrapArgs, "--ro-bind-try", r, r)
			}
		}
		for _, p := range overlaidScratchParents {
			bwrapArgs = append(bwrapArgs, "--remount-ro", p)
		}
	}
	// Pass 2: apply all remaining denies (including any nested denies inside
	// ScratchDir) AFTER re-binding so nested denies stay on top.
	for _, p := range remainingDenied {
		info, err := os.Stat(p)
		if err != nil {
			continue
		}
		if info.IsDir() {
			bwrapArgs = append(bwrapArgs, "--perms", "0555", "--tmpfs", p)
		} else {
			bwrapArgs = append(bwrapArgs, "--ro-bind", "/dev/null", p)
		}
	}

	// bwrap auto-creates missing destination parents for every bind as
	// owner-writable (0755) directories in the tmpfs root. Unmounted
	// private state is read-denied by absence, but those auto-created
	// parents are writable, letting a sandboxed process CREATE files next
	// to a granted bind (e.g. ~/.pi/agent/auth.json beside the launcher's
	// ro-bind). A non-recursive read-only remount of the sandbox root
	// closes the whole class: every submount keeps its own permissions,
	// so writable/readable binds, /tmp, /dev/shm and denied overlays are
	// unaffected — only the auto-created parent directories go
	// read-only. Must come after every mount op.
	bwrapArgs = append(bwrapArgs, "--remount-ro", "/")

	// Network isolation
	if policy.Network == NetworkNone {
		bwrapArgs = append(bwrapArgs, "--unshare-net")
	}

	// Port-level filtering is not supported by bwrap -- log a warning
	if len(policy.AllowPorts) > 0 || len(policy.DenyPorts) > 0 {
		fmt.Fprintln(os.Stderr, "aide: warning: Port-level filtering not supported by bwrap; using mode-only network policy")
	}

	// Subprocess gate. A seccomp BPF filter blocks clone/fork/vfork at the
	// syscall level — the agent cannot create child processes at all. No
	// --unshare-pid needed: seccomp is the hard enforcement layer, not a
	// namespace-scoped containment.
	if !policy.AllowSubprocess {
		memFile, err := noSubprocessSeccompMemfd()
		if err != nil {
			return ApplyResult{}, fmt.Errorf("seccomp setup: %w", err)
		}
		// Same exec-boundary problem as the Landlock policy fd: cmd.ExtraFiles
		// is honoured only by *exec.Cmd.Start(); the launcher uses raw
		// syscall.Exec to spawn bwrap. The seccomp memfd is created without
		// MFD_CLOEXEC (see noSubprocessSeccompMemfd) so the kernel-allocated
		// fd survives exec; pass that fd number explicitly to bwrap and
		// return it in ApplyResult so callers control its lifetime.
		seccompFDNum := int(memFile.Fd())
		cmd.ExtraFiles = []*os.File{memFile}
		bwrapArgs = append(bwrapArgs, "--seccomp", strconv.Itoa(seccompFDNum))
	}

	// Append -- and the original command
	bwrapArgs = append(bwrapArgs, "--")
	bwrapArgs = append(bwrapArgs, cmd.Args...)

	// Rewrite the command
	cmd.Path = bwrapPath
	cmd.Args = append([]string{"bwrap"}, bwrapArgs...)

	if policy.CleanEnv || len(policy.EnvDeny) > 0 {
		cmd.Env = FilterEnv(cmd.Env, policy)
	}

	return ApplyResult{ExtraFiles: cmd.ExtraFiles}, nil
}

// pathExists is a stat-only existence probe. Landlock fails at restrict time
// for non-existent paths, so callers skip those.
func pathExists(p string) bool {
	_, err := os.Stat(p)
	return err == nil
}

// collectAgentExecPaths returns the symlink directory, the symlink itself, and
// the resolved target with its directory — all needed for execve under Landlock.
func collectAgentExecPaths(agentPath string) []string {
	candidates := []string{
		filepath.Dir(agentPath),
		agentPath,
	}
	if resolved, err := filepath.EvalSymlinks(agentPath); err == nil && resolved != agentPath {
		candidates = append(candidates, resolved, filepath.Dir(resolved))
	}
	return candidates
}

// appendMissingPaths returns readable with every candidate that is not
// already covered by writable or readable appended onto it. The returned
// slice owns its own backing array — appending to it will never extend or
// mutate the caller's `readable`. Today every caller passes a cap==len
// slice from sortedKeys, so the alias would never be observed, but a future
// caller with spare capacity would otherwise corrupt the original.
func appendMissingPaths(readable, writable, candidates []string) []string {
	covered := func(p string) bool {
		return pathCoveredBy(p, writable, readable)
	}
	result := append([]string(nil), readable...)
	for _, c := range candidates {
		if c != "" && !covered(c) {
			result = append(result, c)
		}
	}
	return result
}

// PlatformGrantedPaths returns the complete GrantedPathSet that the Linux
// backend will enforce, including the Landlock system-path bootstrap entries
// (/usr, /lib, /proc, /dev, /tmp, etc.) that are required for any process to
// exec or do I/O. Callers that only need the guard-derived set should use
// DeriveGrantedPathSet instead.
func PlatformGrantedPaths(policy Policy) GrantedPathSet {
	return linuxLandlockGrantedPaths(policy)
}

// filterEnv and expandGlobs are in sandbox.go (shared across platforms).
