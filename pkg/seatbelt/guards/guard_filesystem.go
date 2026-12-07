// Filesystem guard for macOS Seatbelt profiles.
//
// Controls file system access with writable project paths, scoped $HOME
// reads for development directories, and denied paths with glob expansion.

package guards

import (
	"fmt"
	"strings"

	"github.com/jskswamy/aide/pkg/seatbelt"
)

// filesystemGuard reads paths from ctx fields.
type filesystemGuard struct{}

// FilesystemGuard returns a Guard that reads ctx.ProjectRoot, ctx.HomeDir,
// ctx.RuntimeDir, ctx.TempDir, and ctx.ExtraDenied for filesystem rules.
func FilesystemGuard() seatbelt.Guard { return &filesystemGuard{} }

func (g *filesystemGuard) Name() string { return "filesystem" }
func (g *filesystemGuard) Type() string { return "always" }
func (g *filesystemGuard) Description() string {
	return "Project directory (read-write) and scoped home directory (read-only) access"
}

func (g *filesystemGuard) Rules(ctx *seatbelt.Context) seatbelt.GuardResult {
	if ctx == nil {
		return seatbelt.GuardResult{}
	}

	home := ctx.HomeDir
	var writable []string

	if ctx.ProjectRoot != "" {
		writable = append(writable, ctx.ProjectRoot)
	}
	if ctx.RuntimeDir != "" {
		writable = append(writable, ctx.RuntimeDir)
	}
	if ctx.TempDir != "" {
		writable = append(writable, ctx.TempDir)
	}
	writable = append(writable, ctx.ExtraWritable...)
	// Mirror the read-side contract for writes: macOS seatbelt fires
	// file-write* policy on the kernel-resolved target, so for each
	// declared symlink we also include its resolved path (when safely
	// under $HOME) in the require-any block.
	for _, p := range ctx.ExtraWritable {
		if resolved, ok := safeResolvedWidening(p, home); ok {
			writable = append(writable, resolved)
		}
	}

	var rules []seatbelt.Rule

	// Writable paths
	if expr := buildRequireAny(writable, home); expr != "" {
		rules = append(rules, seatbelt.AllowRule(
			fmt.Sprintf("(allow file-read* file-write*\n    %s)", expr)))
	}

	// Scoped $HOME reads — narrow baseline only
	if _, ok := seatbelt.QuoteSBPL(home); home != "" && ok {
		rules = append(rules,
			// aide's own paths
			seatbelt.SectionAllow("aide configuration (read-only)"),
			seatbelt.AllowRule(`(allow file-read*
    `+seatbelt.HomeSubpath(home, ".config/aide")+`
)`),

			// Build caches (read-write)
			seatbelt.SectionAllow("Build caches (read-write)"),
			seatbelt.AllowRule(`(allow file-read* file-write*
    `+seatbelt.HomeSubpath(home, ".cache")+`
    `+seatbelt.HomeSubpath(home, "Library/Caches")+`
)`),

			// Home directory listing and broad metadata traversal
			seatbelt.SectionAllow("Home directory traversal"),
			seatbelt.AllowRule(`(allow file-read-data
    `+seatbelt.HomeLiteral(home, "")+`
)`),
			seatbelt.AllowRule(`(allow file-read-metadata
    `+seatbelt.HomeSubpath(home, "")+`
)`),
		)

		// ExtraReadable — adds allow rules AND serves as deny opt-out.
		//
		// macOS seatbelt matches file-read* policy on the kernel-resolved
		// path, not the literal syscall argument. When the user's path is
		// a symlink (the home-manager / nix-darwin / stow / chezmoi
		// pattern), a literal-only rule never fires because the kernel
		// asks the policy about the resolved target. For each declared
		// path we emit the literal rule and, if EvalSymlinks resolves to
		// a different path under $HOME, an additional rule for the target.
		// Resolved targets outside $HOME are NOT widened here — they need
		// upstream validation (AIDE-mu8 escape hatch) and surfacing in
		// aide cap show so the user can see what's being granted.
		if len(ctx.ExtraReadable) > 0 {
			for _, p := range ctx.ExtraReadable {
				if expr := allowPathExpr(p, home); expr != "" {
					rules = append(rules,
						seatbelt.AllowRule(fmt.Sprintf(`(allow file-read* %s)`, expr)))
				}
				if resolved, ok := safeResolvedWidening(p, home); ok {
					if expr := allowPathExpr(resolved, home); expr != "" {
						rules = append(rules,
							seatbelt.AllowRule(fmt.Sprintf(`(allow file-read* %s)`, expr)))
					}
				}
			}
		}
	}

	// Non-filesystem operations (from capability Allow field)
	if len(ctx.ExtraAllow) > 0 {
		var allowRules []seatbelt.Rule
		for _, op := range ctx.ExtraAllow {
			if isValidExtraAllowOp(op) {
				allowRules = append(allowRules, seatbelt.AllowRule(fmt.Sprintf("(allow %s)", op)))
			}
		}
		if len(allowRules) > 0 {
			rules = append(rules, seatbelt.SectionAllow("Non-filesystem operations (via capability)"))
			rules = append(rules, allowRules...)
		}
	}

	// Denied paths.
	//
	// Resolution is asymmetric to the allow side. For allows we gate
	// under-$HOME widening to avoid silently broadening the sandbox;
	// for denies we widen to the EvalSymlinks-resolved target REGARDLESS
	// of where it lives, because (a) the kernel matches deny rules on
	// the resolved path so without it a symlink-fronted secret stays
	// writable through the link, and (b) over-denying has no security
	// downside — the user's intent is protection.
	if len(ctx.ExtraDenied) > 0 {
		expanded := seatbelt.ExpandGlobs(ctx.ExtraDenied)
		denyTargets := make([]string, 0, len(expanded)*2)
		seen := make(map[string]bool, len(expanded)*2)
		for _, p := range expanded {
			if base, ok := seatbelt.SplitSubtreePath(p); ok {
				for _, cand := range []string{base, seatbelt.ResolveNearest(base)} {
					sub := cand + "/"
					if !seen[sub] {
						seen[sub] = true
						denyTargets = append(denyTargets, sub)
					}
				}
				continue
			}
			if !seen[p] {
				seen[p] = true
				denyTargets = append(denyTargets, p)
			}
			if resolved := seatbelt.ResolveOrSelf(p); resolved != p && !seen[resolved] {
				seen[resolved] = true
				denyTargets = append(denyTargets, resolved)
			}
		}
		for _, p := range denyTargets {
			expr := seatbelt.Path(p)
			if expr == "" {
				continue
			}
			rules = append(rules,
				seatbelt.DenyRule(fmt.Sprintf("(deny file-read-data %s)", expr)),
				seatbelt.DenyRule(fmt.Sprintf("(deny file-write* %s)", expr)),
			)
		}
	}

	return seatbelt.GuardResult{Rules: rules}
}

// isValidExtraAllowOp validates a non-filesystem Seatbelt allow rule body
// before interpolating it into "(allow %s)". It rejects control bytes
// (NUL, CR, LF), quotes outside parenthesized filter clauses, unclosed quotes,
// outside-string line comments, and unbalanced parentheses so untrusted syntax
// cannot inject arbitrary rules.
func isValidExtraAllowOp(op string) bool {
	trimmed := strings.TrimSpace(op)
	if trimmed == "" || strings.ContainsAny(op, "\x00\r\n") {
		return false
	}
	first := trimmed[0]
	if first == '(' || first == '"' || first == ';' || first == ')' {
		return false
	}
	inQuotes := false
	escaped := false
	parenDepth := 0
	for i := 0; i < len(op); i++ {
		c := op[i]
		if escaped {
			escaped = false
			continue
		}
		if inQuotes {
			switch c {
			case '\\':
				escaped = true
			case '"':
				inQuotes = false
			}
			continue
		}
		switch c {
		case '(':
			parenDepth++
		case ')':
			parenDepth--
			if parenDepth < 0 {
				return false
			}
		case '"':
			if parenDepth == 0 {
				return false
			}
			inQuotes = true
		case ';', '\\':
			return false
		}
	}
	return !inQuotes && !escaped && parenDepth == 0
}

// safeResolvedWidening returns (resolved, true) when path is a symlink
// whose target differs from path AND lives under home. Returns ("", false)
// for non-symlinks, missing paths, and targets that escape $HOME.
//
// This is the guard's drop-if-unsafe wrapper around seatbelt.ResolveWidening.
// Outside-$HOME widening is intentionally suppressed at rule-emission time;
// surfacing it (for audit) and opt-in widening (for the AIDE-mu8 escape
// hatch) belong in higher layers (aide cap show, config load).
func safeResolvedWidening(path, home string) (string, bool) {
	resolved, changed, underHome := seatbelt.ResolveWidening(path, home)
	if !changed || !underHome {
		return "", false
	}
	return resolved, true
}

// allowPathExpr converts an allow path into a Seatbelt expression. For explicit
// subtree patterns (trailing "/" or "/**") it resolves the nearest existing
// ancestor via seatbelt.ResolveNearest, while suppressing outside-$HOME symlink
// widening when the literal path is nested under home.
func allowPathExpr(p, home string) string {
	if _, ok := seatbelt.QuoteSBPL(p); !ok {
		return ""
	}
	base, ok := seatbelt.SplitSubtreePath(p)
	if !ok {
		return seatbelt.Path(p)
	}
	resolved := seatbelt.ResolveNearest(base)
	if home != "" && seatbelt.IsUnderDir(base, home) &&
		!seatbelt.IsUnderDir(resolved, home) &&
		!seatbelt.IsUnderDir(resolved, seatbelt.ResolveNearest(home)) {
		if q, ok := seatbelt.QuoteSBPL(base); ok {
			return fmt.Sprintf(`(subpath %s)`, q)
		}
		return ""
	}
	if q, ok := seatbelt.QuoteSBPL(resolved); ok {
		return fmt.Sprintf(`(subpath %s)`, q)
	}
	return ""
}

func buildRequireAny(paths []string, home string) string {
	var exprs []string
	for _, p := range paths {
		if expr := allowPathExpr(p, home); expr != "" {
			exprs = append(exprs, expr)
		}
	}
	if len(exprs) == 0 {
		return ""
	}
	if len(exprs) == 1 {
		return exprs[0]
	}
	for i := range exprs {
		exprs[i] = "    " + exprs[i]
	}
	return fmt.Sprintf("(require-any\n%s)", strings.Join(exprs, "\n"))
}
