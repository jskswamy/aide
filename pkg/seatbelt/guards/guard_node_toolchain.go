// Node toolchain guard for macOS Seatbelt profiles.
//
// Rules ported from agent-safehouse by Eugene Goldin:
// https://github.com/eugene1g/agent-safehouse
// Source: profiles/30-toolchains/node.sb

package guards

import (
	"path/filepath"

	"github.com/jskswamy/aide/pkg/seatbelt"
)

type nodeToolchainGuard struct{}

// NodeToolchainGuard returns a Guard with Node.js ecosystem sandbox rules.
func NodeToolchainGuard() seatbelt.Guard { return &nodeToolchainGuard{} }

func (g *nodeToolchainGuard) Name() string { return "node-toolchain" }
func (g *nodeToolchainGuard) Type() string { return "always" }
func (g *nodeToolchainGuard) Description() string {
	return "Node.js package managers and build tool access"
}

func (g *nodeToolchainGuard) Rules(ctx *seatbelt.Context) seatbelt.GuardResult {
	if ctx == nil || ctx.HomeDir == "" {
		return seatbelt.GuardResult{}
	}
	home := ctx.HomeDir

	var result seatbelt.GuardResult
	op := "file-read* file-write*"
	if ctx.ReadOnlyWorkspace {
		op = "file-read*"
	}

	npmBlock := "(allow " + op + "\n" +
		"    " + seatbelt.HomeSubpath(home, ".npm") + "\n" +
		"    " + seatbelt.HomeSubpath(home, ".config/npm") + "\n" +
		"    " + seatbelt.HomeSubpath(home, ".cache/npm") + "\n" +
		"    " + seatbelt.HomeSubpath(home, ".cache/node") + "\n" +
		"    " + seatbelt.HomeSubpath(home, "Library/Caches/npm") + "\n"
	if !ctx.ReadOnlyWorkspace {
		npmBlock += "    " + seatbelt.HomeLiteral(home, ".npmrc") + "\n"
	}
	npmBlock += "    " + seatbelt.HomeSubpath(home, ".config/configstore") + "\n" +
		"    " + seatbelt.HomeSubpath(home, ".node-gyp") + "\n" +
		"    " + seatbelt.HomeSubpath(home, ".cache/node-gyp") + "\n)"

	yarnBlock := "(allow " + op + "\n" +
		"    " + seatbelt.HomeSubpath(home, ".yarn") + "\n"
	if !ctx.ReadOnlyWorkspace {
		yarnBlock += "    " + seatbelt.HomeLiteral(home, ".yarnrc") + "\n" +
			"    " + seatbelt.HomeLiteral(home, ".yarnrc.yml") + "\n"
	}
	yarnBlock += "    " + seatbelt.HomeSubpath(home, ".config/yarn") + "\n" +
		"    " + seatbelt.HomeSubpath(home, ".cache/yarn") + "\n" +
		"    " + seatbelt.HomeSubpath(home, "Library/Caches/Yarn") + "\n)"

	result.Rules = []seatbelt.Rule{
		// Node version managers
		seatbelt.SectionAllow("Node version managers"),
		seatbelt.AllowRule(`(allow ` + op + `
    ` + seatbelt.HomeSubpath(home, ".nvm") + `
    ` + seatbelt.HomeSubpath(home, ".fnm") + `
)`),

		// npm
		seatbelt.SectionAllow("npm"),
		seatbelt.AllowRule(npmBlock),

		// pnpm
		seatbelt.SectionAllow("pnpm"),
		seatbelt.AllowRule(`(allow ` + op + `
    ` + seatbelt.HomeSubpath(home, ".config/pnpm") + `
    ` + seatbelt.HomeSubpath(home, ".pnpm-state") + `
    ` + seatbelt.HomeSubpath(home, ".pnpm-store") + `
    ` + seatbelt.HomeSubpath(home, ".local/share/pnpm") + `
    ` + seatbelt.HomeSubpath(home, ".local/state/pnpm") + `
    ` + seatbelt.HomeSubpath(home, "Library/pnpm") + `
    ` + seatbelt.HomeSubpath(home, "Library/Caches/pnpm") + `
    ` + seatbelt.HomeSubpath(home, "Library/Preferences/pnpm") + `
)`),

		// yarn
		seatbelt.SectionAllow("yarn"),
		seatbelt.AllowRule(yarnBlock),

		// corepack
		seatbelt.SectionAllow("corepack"),
		seatbelt.AllowRule(`(allow ` + op + `
    ` + seatbelt.HomeSubpath(home, ".cache/node/corepack") + `
    ` + seatbelt.HomeSubpath(home, "Library/Caches/node/corepack") + `
)`),

		// Browser testing and tools
		seatbelt.SectionAllow("Browser testing and tools"),
		seatbelt.AllowRule(`(allow ` + op + `
    ` + seatbelt.HomeSubpath(home, "Library/Caches/ms-playwright") + `
    ` + seatbelt.HomeSubpath(home, "Library/Caches/Cypress") + `
    ` + seatbelt.HomeSubpath(home, ".cache/puppeteer") + `
    ` + seatbelt.HomeSubpath(home, "Library/Caches/typescript") + `
)`),

		// Prisma
		seatbelt.SectionAllow("Prisma"),
		seatbelt.AllowRule(`(allow ` + op + `
    ` + seatbelt.HomeSubpath(home, ".cache/prisma") + `
    ` + seatbelt.HomeSubpath(home, "Library/Caches/prisma-nodejs") + `
    ` + seatbelt.HomeSubpath(home, "Library/Caches/checkpoint-nodejs") + `
    ` + seatbelt.HomeSubpath(home, "Library/Caches/claude-cli-nodejs") + `
)`),

		// Turborepo
		seatbelt.SectionAllow("Turborepo"),
		seatbelt.AllowRule(`(allow ` + op + `
    ` + seatbelt.HomeSubpath(home, ".cache/turbo") + `
    ` + seatbelt.HomeSubpath(home, "Library/Caches/turbo") + `
    ` + seatbelt.HomeSubpath(home, "Library/Application Support/turborepo") + `
)`),
	}

	// Linux Landlock equivalents: XDG/dotfile paths only — Library/... paths
	// are macOS-specific and belong only in Rules above.
	linuxPaths := []string{
		// version managers
		filepath.Join(home, ".nvm"),
		filepath.Join(home, ".fnm"),
		// npm
		filepath.Join(home, ".npm"),
		filepath.Join(home, ".config", "npm"),
		filepath.Join(home, ".cache", "npm"),
		filepath.Join(home, ".cache", "node"),
		filepath.Join(home, ".config", "configstore"),
		filepath.Join(home, ".node-gyp"),
		filepath.Join(home, ".cache", "node-gyp"),
		// pnpm
		filepath.Join(home, ".config", "pnpm"),
		filepath.Join(home, ".pnpm-state"),
		filepath.Join(home, ".pnpm-store"),
		filepath.Join(home, ".local", "share", "pnpm"),
		filepath.Join(home, ".local", "state", "pnpm"),
		// yarn
		filepath.Join(home, ".yarn"),
		filepath.Join(home, ".config", "yarn"),
		filepath.Join(home, ".cache", "yarn"),
		// corepack
		filepath.Join(home, ".cache", "node", "corepack"),
		// browser testing
		filepath.Join(home, ".cache", "puppeteer"),
		// Prisma
		filepath.Join(home, ".cache", "prisma"),
		// Turborepo
		filepath.Join(home, ".cache", "turbo"),
	}
	if ctx.ReadOnlyWorkspace {
		result.Readable = linuxPaths
	} else {
		linuxPaths = append(linuxPaths,
			filepath.Join(home, ".npmrc"),
			filepath.Join(home, ".yarnrc"),
			filepath.Join(home, ".yarnrc.yml"),
		)
		result.Writable = linuxPaths
	}

	return result
}
