//go:build darwin

// Package sandbox provides OS-native sandboxing for agent processes.
package sandbox

import (
	"fmt"
	"os"
	"os/exec"

	"github.com/jskswamy/aide/pkg/seatbelt"
	"github.com/jskswamy/aide/pkg/seatbelt/guards"
)

// NewSandbox returns a darwinSandbox on macOS.
func NewSandbox() Sandbox {
	return &darwinSandbox{}
}

// darwinSandbox implements the Sandbox interface for macOS using Apple's
// Seatbelt framework via sandbox-exec.
type darwinSandbox struct{}

// Apply generates a Seatbelt .sb profile from the policy, writes it to
// runtimeDir, and rewrites cmd to invoke the original command through
// sandbox-exec -f <profile-path>.
func (d *darwinSandbox) Apply(cmd *exec.Cmd, policy Policy, runtimeDir string) (ApplyResult, error) {
	// 1. Generate Seatbelt profile string from policy
	profile, err := generateSeatbeltProfile(policy)
	if err != nil {
		return ApplyResult{}, fmt.Errorf("generating seatbelt profile: %w", err)
	}

	// 2. Ensure profile directory exists safely (never a symlink) and write atomically.
	info, statErr := os.Lstat(runtimeDir)
	switch {
	case statErr == nil:
		if info.Mode()&os.ModeSymlink != 0 || !info.IsDir() {
			return ApplyResult{}, fmt.Errorf("writing seatbelt profile: %s is not a real directory", runtimeDir)
		}
	case os.IsNotExist(statErr):
		if mkErr := os.MkdirAll(runtimeDir, 0o700); mkErr != nil {
			return ApplyResult{}, fmt.Errorf("creating seatbelt profile dir: %w", mkErr)
		}
		// #nosec G302 -- 0700 required for owner-only seatbelt profile dir
		if chErr := os.Chmod(runtimeDir, 0o700); chErr != nil {
			return ApplyResult{}, fmt.Errorf("setting seatbelt profile dir permissions: %w", chErr)
		}
	default:
		return ApplyResult{}, fmt.Errorf("checking seatbelt profile dir: %w", statErr)
	}

	// Write each prepared launch to its own unique 0600 Seatbelt profile file
	// inside runtimeDir so concurrent PrepareGeneration / ValidateRestart calls
	// can never overwrite another launch's sandbox policy before sandbox-exec
	// reads it. runtimeDir is owner-only and cleaned up on host exit.
	f, err := os.CreateTemp(runtimeDir, "sandbox-*.sb")
	if err != nil {
		return ApplyResult{}, fmt.Errorf("creating seatbelt profile: %w", err)
	}
	profilePath := f.Name()
	if _, err := f.WriteString(profile); err != nil {
		_ = f.Close()
		_ = os.Remove(profilePath)
		return ApplyResult{}, fmt.Errorf("writing seatbelt profile: %w", err)
	}
	if err := f.Close(); err != nil {
		_ = os.Remove(profilePath)
		return ApplyResult{}, fmt.Errorf("closing seatbelt profile: %w", err)
	}

	// 3. Rewrite cmd to wrap with sandbox-exec
	originalArgs := cmd.Args // Args[0] is the program name

	cmd.Path = "/usr/bin/sandbox-exec"
	cmd.Args = append(
		[]string{"sandbox-exec", "-f", profilePath},
		originalArgs...,
	)

	// 4. Handle clean_env (DD-17) and env_deny
	if policy.CleanEnv || len(policy.EnvDeny) > 0 {
		cmd.Env = FilterEnv(cmd.Env, policy)
	}

	return ApplyResult{}, nil
}

// GenerateProfile returns the Seatbelt .sb profile string for the given policy.
func (d *darwinSandbox) GenerateProfile(policy Policy) (string, error) {
	return generateSeatbeltProfile(policy)
}

// generateSeatbeltProfile builds a Seatbelt .sb profile string from a Policy
// by composing modules from the guard registry.
func generateSeatbeltProfile(policy Policy) (string, error) {
	// Safety: ensure base guard is present
	hasBase := false
	for _, name := range policy.Guards {
		if name == "base" {
			hasBase = true
			break
		}
	}
	if !hasBase {
		return "", fmt.Errorf("guard 'base' is required but not in Guards list")
	}

	activeGuards := guards.ResolveActiveGuards(policy.Guards)

	p := seatbelt.New(policy.HomeDir).
		WithContext(func(c *seatbelt.Context) {
			*c = *policy.ToSeatbeltContext()
		})

	for _, g := range activeGuards {
		p.Use(g)
	}

	if policy.AgentModule != nil {
		p.Use(policy.AgentModule)
	}

	result, err := p.Render()
	if err != nil {
		return "", err
	}
	return result.Profile, nil
}

// PlatformGrantedPaths falls back to DeriveGrantedPathSet on macOS; the
// Seatbelt backend does not augment the set with OS bootstrap entries at the
// GrantedPathSet level (they are embedded directly in the .sb profile).
func PlatformGrantedPaths(policy Policy) GrantedPathSet {
	return DeriveGrantedPathSet(policy)
}
