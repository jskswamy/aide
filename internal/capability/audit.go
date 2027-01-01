// Package capability defines task-oriented permission bundles and their resolution logic.
package capability

import (
	"fmt"
	"slices"
)

// credentialEnvVars lists env vars known to contain credentials.
var credentialEnvVars = map[string]bool{
	"AWS_SECRET_ACCESS_KEY":          true,
	"AWS_SESSION_TOKEN":              true,
	"VAULT_TOKEN":                    true,
	"DIGITALOCEAN_ACCESS_TOKEN":      true,
	"NPM_TOKEN":                      true,
	"NODE_AUTH_TOKEN":                true,
	"GOOGLE_APPLICATION_CREDENTIALS": true,
	"TANGLED_PASSWORD":               true,
}

// networkUnguards lists unguard values that imply network/egress access.
// With redundant guards removed, the built-in capabilities no longer use
// Unguard fields. This map is kept for user-defined capabilities that may
// still reference custom guards.
var networkUnguards = map[string]bool{}

// CredentialWarnings returns env var names from envAllow that are known credential bearers.
func CredentialWarnings(envAllow []string) []string {
	var warnings []string
	for _, env := range envAllow {
		if credentialEnvVars[env] {
			warnings = append(warnings, env)
		}
	}
	return warnings
}

var multiplexerCapabilities = []string{"rex", "herdr", "tmux", "wezterm", "zellij", "kitty"}

// CompositionWarnings checks if capabilities combine credential + network access,
// enable terminal multiplexer control, or interact with multiplexer guards (such
// as bivouac's ~/.local/state/herdr/client access).
func CompositionWarnings(caps []ResolvedCapability) []string {
	var allEnvAllow []string
	var allUnguard []string
	for _, cap := range caps {
		allEnvAllow = append(allEnvAllow, cap.EnvAllow...)
		allUnguard = append(allUnguard, cap.Unguard...)
	}

	hasCredential := len(CredentialWarnings(allEnvAllow)) > 0
	hasNetwork := false
	for _, u := range allUnguard {
		if networkUnguards[u] {
			hasNetwork = true
			break
		}
	}

	var warnings []string
	if hasCredential && hasNetwork {
		credVars := CredentialWarnings(allEnvAllow)
		warnings = append(warnings,
			fmt.Sprintf("credential env vars %v combined with network-capable unguards — credentials could be exfiltrated", credVars))
	}

	activeMux := make(map[string]bool)
	hasBivouac := false
	hasLocalServices := false
	hasUnrestrictedNet := false
	for _, cap := range caps {
		for _, mux := range multiplexerCapabilities {
			if slices.Contains(cap.Sources, mux) && !activeMux[mux] {
				activeMux[mux] = true
				warnings = append(warnings,
					fmt.Sprintf("capability %q grants %s multiplexer socket access — sandboxed processes can inject keystrokes or execute commands outside the sandbox", cap.Name, mux))
			}
		}
		if slices.Contains(cap.Sources, "bivouac") {
			hasBivouac = true
		}
		if slices.Contains(cap.Sources, "local-services") {
			hasLocalServices = true
		}
		if cap.NetworkMode == "unrestricted" || slices.Contains(cap.Sources, "network") {
			hasUnrestrictedNet = true
		}
	}

	if hasLocalServices {
		if hasUnrestrictedNet {
			warnings = append(warnings,
				"local-services grants macOS same-UID SysV/POSIX shared memory, semaphores, and temp Unix-socket bind alongside unrestricted network access — sandboxed processes can reach same-UID host IPC objects and bind arbitrary TCP ports")
		} else {
			warnings = append(warnings,
				"local-services grants macOS same-UID SysV/POSIX shared memory, semaphores, and temp Unix-socket bind — sandboxed processes can reach shared memory and semaphores owned by other processes running under your user")
		}
	}

	if hasBivouac {
		if activeMux["herdr"] {
			warnings = append(warnings,
				"bivouac grants ~/.local/state/herdr/client (saved-machine metadata) alongside active herdr multiplexer access")
		} else {
			warnings = append(warnings,
				"bivouac grants ~/.local/state/herdr/client (saved-machine metadata) while herdr multiplexer control stays blocked by the multiplexer guard unless --with herdr is active")
		}
	}
	return warnings
}
