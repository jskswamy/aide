// Nix toolchain guard for macOS Seatbelt profiles.
//
// Read-only host-tool support for Nix-installed binaries (~/.nix-profile) plus
// an explicit macOS deny on the nix-daemon Unix socket unless the opt-in "nix"
// guard is active.

package guards

import (
	"fmt"
	"path/filepath"
	"strings"

	"github.com/jskswamy/aide/pkg/seatbelt"
)

// nixStoreDir is the expected location of the Nix store. Overridable in tests.
var nixStoreDir = "/nix/store"

// nixDaemonSocket is the standard multi-user Nix daemon Unix socket path.
const nixDaemonSocket = "/nix/var/nix/daemon-socket/socket"

type nixToolchainGuard struct{}

// NixToolchainGuard returns a Guard with baseline read-only Nix host-tool rules.
func NixToolchainGuard() seatbelt.Guard { return &nixToolchainGuard{} }

func (g *nixToolchainGuard) Name() string        { return "nix-toolchain" }
func (g *nixToolchainGuard) Type() string        { return "always" }
func (g *nixToolchainGuard) Description() string { return "Nix store and profile access (read-only)" }

func (g *nixToolchainGuard) Rules(ctx *seatbelt.Context) seatbelt.GuardResult {
	if ctx == nil {
		return seatbelt.GuardResult{}
	}
	if !dirExists(nixStoreDir) {
		return seatbelt.GuardResult{
			Skipped: []string{nixStoreDir + " not found — nix not installed"},
		}
	}

	var result seatbelt.GuardResult

	if ctx.HomeDir != "" {
		result.Rules = append(result.Rules,
			seatbelt.SectionAllow("Nix user profile (read-only)"),
			seatbelt.AllowRule(fmt.Sprintf("(allow file-read*\n    %s\n)",
				seatbelt.HomeSubpath(ctx.HomeDir, ".nix-profile"))),
		)
		result.Readable = []string{
			filepath.Join(ctx.HomeDir, ".nix-profile"),
		}
	}

	// Under default network: outbound, guard_network emits an unfiltered
	// (allow network-outbound) which permits AF_UNIX connect(). Explicitly deny
	// nix-daemon unless the opt-in "nix" guard is active, and populate Protected
	// for Linux Landlock/bwrap deny-wins parity.
	if !ctx.AllowNixDaemon {
		if expr := unixSocketPathLiterals(nixDaemonSocket); expr != "" {
			result.Rules = append(result.Rules,
				seatbelt.SectionDeny("Nix daemon socket (opt-in via nix capability)"),
				seatbelt.DenyRule(fmt.Sprintf("(deny network-outbound\n%s\n)", expr)),
			)
		}
		result.Protected = append(result.Protected, pathVariants(nixDaemonSocket)...)
	}

	return result
}

func unixSocketPathLiterals(sockPath string) string {
	var lines []string
	for _, v := range pathVariants(sockPath) {
		if q, ok := seatbelt.QuoteSBPL(v); ok {
			lines = append(lines, fmt.Sprintf("    (remote unix-socket (path-literal %s))", q))
		}
	}
	return strings.Join(lines, "\n")
}
