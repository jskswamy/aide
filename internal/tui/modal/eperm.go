package modal

import (
	"cmp"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"

	"charm.land/lipgloss/v2"
	"github.com/jskswamy/aide/internal/capability"
	"github.com/jskswamy/aide/internal/homepath"
	"github.com/jskswamy/aide/internal/session"
	"github.com/jskswamy/aide/internal/sessionctl"
	"github.com/jskswamy/aide/internal/tui"
	zone "github.com/lrstanley/bubblezone/v2"
)

// DefaultEPERMScanLines is the maximum number of trailing VT plain-text
// lines inspected for permission-denied errors.
const DefaultEPERMScanLines = 60

// EPERMKind classifies whether a detected permission error maps to a built-in
// capability or requires a direct path grant.
type EPERMKind string

const (
	// EPERMKindCapability indicates at least one capability matches the denied path.
	EPERMKindCapability EPERMKind = "capability"
	// EPERMKindPath indicates no capability matched and a direct path grant is suggested.
	EPERMKindPath EPERMKind = "path"
)

// EPERMSuggestion describes one permission-denied path extracted from VT output.
type EPERMSuggestion struct {
	Kind         EPERMKind
	RawLine      string
	Path         string
	GrantPath    string
	Write        bool
	Capabilities []string
	PrimaryCap   string
	BlockedBy    string
}

// EPERMScanResult holds all suggestions found in the trailing VT window and
// the top actionable suggestion (excluding never_allow-blocked paths).
type EPERMScanResult struct {
	Suggestions []EPERMSuggestion
	Primary     *EPERMSuggestion
}

// ObservedEPERM carries a generation-wide permission denial recorded by sessionhost.
type ObservedEPERM struct {
	Path  string
	Write bool
	Line  string
}

var (
	epermLineRE = regexp.MustCompile(`(?i)\b(eperm|eacces|erofs)\b|operation not permitted|permission denied|read-only file system|access denied|sandbox:.*deny`)
	quotedRE    = regexp.MustCompile(`['"](~?/[^'"]+)['"]`)
	verbPathRE  = regexp.MustCompile(`(?i)\b(?:open|write|stat|read|mkdir|unlink|chmod|access)\s+(~?/[^\s:'",;)]+)`)
	colonPathRE = regexp.MustCompile(`:\s*(~?/[^\s:'",;)]+)`)
	spacePathRE = regexp.MustCompile(`\s+(~?/[^\s:'",;)]+)`)
)

// ScanEPERM scans at most maxLines (default 60) trailing lines of plainVT for
// permission-denied errors, extracts paths, maps them via capability.SuggestForPath
// semantics, and falls back to direct path grants while honoring neverAllow.
func ScanEPERM(
	plainVT string,
	maxLines int,
	registry map[string]capability.Capability,
	activeCaps map[string]bool,
	neverAllow []string,
	homeDir string,
) EPERMScanResult {
	return ScanEPERMWithVars(plainVT, maxLines, registry, activeCaps, neverAllow, session.PathVars{Home: homeDir})
}

// ScanEPERMWithVars scans trailing lines of plainVT like ScanEPERM while
// expanding template variables in vars when matching neverAllow.
func ScanEPERMWithVars(
	plainVT string,
	maxLines int,
	registry map[string]capability.Capability,
	activeCaps map[string]bool,
	neverAllow []string,
	vars session.PathVars,
) EPERMScanResult {
	if strings.TrimSpace(plainVT) == "" {
		return EPERMScanResult{}
	}
	if maxLines <= 0 {
		maxLines = DefaultEPERMScanLines
	}
	if vars.Home == "" {
		vars.Home, _ = os.UserHomeDir()
	}
	homeDir := vars.Home
	if len(registry) == 0 {
		registry = capability.Builtins()
	}

	norm := strings.ReplaceAll(plainVT, "\r\n", "\n")
	lines := strings.Split(norm, "\n")
	for len(lines) > 0 && strings.TrimSpace(lines[len(lines)-1]) == "" {
		lines = lines[:len(lines)-1]
	}
	if len(lines) > maxLines {
		lines = lines[len(lines)-maxLines:]
	}

	var out EPERMScanResult
	seen := make(map[string]bool)

	// Scan bottom-up so the most recent error becomes Primary.
	for i := len(lines) - 1; i >= 0; i-- {
		line := strings.TrimSpace(lines[i])
		if line == "" || !epermLineRE.MatchString(line) {
			continue
		}
		rawPath := extractEPERMPath(line)
		if rawPath == "" {
			continue
		}
		cleanPath := normalizeEPERMPath(rawPath, homeDir)
		if cleanPath == "" || seen[cleanPath] {
			continue
		}
		seen[cleanPath] = true

		sugg := buildEPERMSuggestion(cleanPath, isWriteDeniedLine(line), line, registry, activeCaps, neverAllow, vars)
		out.Suggestions = append(out.Suggestions, sugg)
		if out.Primary == nil && sugg.BlockedBy == "" {
			cp := sugg
			out.Primary = &cp
		}
	}

	return out
}

// MergeObservedEPERMs merges generation-wide EPERM records captured by
// sessionhost into an existing VT backdrop scan result, deduplicating paths so
// denials that scrolled past the last 60 VT lines remain actionable.
func MergeObservedEPERMs(
	base EPERMScanResult,
	observed []ObservedEPERM,
	registry map[string]capability.Capability,
	activeCaps map[string]bool,
	neverAllow []string,
	vars session.PathVars,
) EPERMScanResult {
	if len(observed) == 0 {
		return base
	}
	if vars.Home == "" {
		vars.Home, _ = os.UserHomeDir()
	}
	if len(registry) == 0 {
		registry = capability.Builtins()
	}

	seen := make(map[string]bool, len(base.Suggestions)+len(observed))
	for _, s := range base.Suggestions {
		if s.Path != "" {
			seen[s.Path] = true
		}
	}

	// Iterate newest-first so the most recent observed denial becomes Primary
	// when no actionable denial remained in the visible VT tail.
	for i := len(observed) - 1; i >= 0; i-- {
		rec := observed[i]
		cleanPath := normalizeEPERMPath(rec.Path, vars.Home)
		if cleanPath == "" || seen[cleanPath] {
			continue
		}
		seen[cleanPath] = true
		line := rec.Line
		if line == "" {
			line = cleanPath
		}
		sugg := buildEPERMSuggestion(cleanPath, rec.Write || isWriteDeniedLine(line), line, registry, activeCaps, neverAllow, vars)
		base.Suggestions = append(base.Suggestions, sugg)
		if base.Primary == nil && sugg.BlockedBy == "" {
			cp := sugg
			base.Primary = &cp
		}
	}
	return base
}

func buildEPERMSuggestion(
	cleanPath string,
	write bool,
	line string,
	registry map[string]capability.Capability,
	activeCaps map[string]bool,
	neverAllow []string,
	vars session.PathVars,
) EPERMSuggestion {
	sugg := EPERMSuggestion{
		RawLine:   line,
		Path:      cleanPath,
		GrantPath: inferGrantPath(cleanPath),
		Write:     write,
	}

	matchedCaps := matchCapabilitiesForPath(cleanPath, registry, activeCaps, vars.Home)
	if len(matchedCaps) > 0 {
		sugg.Kind = EPERMKindCapability
		sugg.Capabilities = matchedCaps
		sugg.PrimaryCap = matchedCaps[0]
	} else {
		sugg.Kind = EPERMKindPath
	}

	checkPath := cleanPath
	if sugg.GrantPath != "" {
		checkPath = sugg.GrantPath
	}
	if session.MatchesNeverAllowWithVars(cleanPath, neverAllow, vars) ||
		session.MatchesNeverAllowWithVars(checkPath, neverAllow, vars) {
		sugg.BlockedBy = "never_allow"
	} else if session.CheckControlPlanePath(cleanPath, true, vars) != nil ||
		session.CheckControlPlanePath(checkPath, true, vars) != nil {
		// Check with write=true: control-plane paths that are read-allowed by
		// default (e.g. ~/.config/aide/config.yaml) still fail EPERM on write
		// even when the log line ("open ...: operation not permitted") lacks
		// an explicit write keyword.
		sugg.BlockedBy = "aide-control (immutable guard)"
	}
	return sugg
}

func extractEPERMPath(line string) string {
	for _, re := range []*regexp.Regexp{quotedRE, verbPathRE, colonPathRE, spacePathRE} {
		if m := re.FindStringSubmatch(line); len(m) > 1 {
			p := strings.TrimRight(m[1], ":,.'\")")
			if p != "" {
				return p
			}
		}
	}
	return ""
}

func normalizeEPERMPath(raw, homeDir string) string {
	expanded := homepath.Expand(raw, homeDir)
	if expanded == "" {
		return ""
	}
	return filepath.Clean(expanded)
}

func isWriteDeniedLine(line string) bool {
	low := strings.ToLower(line)
	for _, kw := range []string{
		"write ",
		"read-only file system",
		"erofs",
		"mkdir",
		"unlink",
		"create",
		"chmod",
		"o_wronly",
		"o_rdwr",
	} {
		if strings.Contains(low, kw) {
			return true
		}
	}
	return false
}

func inferGrantPath(cleanPath string) string {
	if info, err := os.Stat(cleanPath); err == nil {
		if !info.IsDir() {
			return filepath.Dir(cleanPath)
		}
		return cleanPath
	}
	base := filepath.Base(cleanPath)
	if filepath.Ext(base) != "" {
		return filepath.Dir(cleanPath)
	}
	return cleanPath
}

type capMatch struct {
	name      string
	prefixLen int
}

func matchCapabilitiesForPath(
	cleanPath string,
	registry map[string]capability.Capability,
	activeCaps map[string]bool,
	homeDir string,
) []string {
	var matches []capMatch
	for name, capDef := range registry {
		if activeCaps[name] {
			continue
		}
		bestLen := longestMatchingPrefixLen(cleanPath, capDef.Readable, homeDir)
		if wLen := longestMatchingPrefixLen(cleanPath, capDef.Writable, homeDir); wLen > bestLen {
			bestLen = wLen
		}
		if bestLen > 0 {
			matches = append(matches, capMatch{name: name, prefixLen: bestLen})
		}
	}

	if len(matches) == 0 {
		return nil
	}

	slices.SortFunc(matches, func(a, b capMatch) int {
		if c := cmp.Compare(b.prefixLen, a.prefixLen); c != 0 {
			return c
		}
		return cmp.Compare(a.name, b.name)
	})
	out := make([]string, len(matches))
	for i, m := range matches {
		out[i] = m.name
	}
	return out
}

func longestMatchingPrefixLen(cleanPath string, paths []string, homeDir string) int {
	best := 0
	sep := string(filepath.Separator)
	for _, p := range paths {
		rawExp := homepath.Expand(p, homeDir)
		if rawExp == "" {
			continue
		}
		expanded := filepath.Clean(rawExp)
		matched := false
		if expanded == sep {
			matched = strings.HasPrefix(cleanPath, sep)
		} else {
			matched = cleanPath == expanded || strings.HasPrefix(cleanPath, expanded+sep)
		}
		if matched && len(expanded) > best {
			best = len(expanded)
		}
	}
	return best
}

// SuggestCapabilityName derives a clean capability slug from filepath.Base(grantPath),
// stripping leading dots, lowercasing, and avoiding collisions in registry.
func SuggestCapabilityName(grantPath string, registry map[string]capability.Capability) string {
	trimmed := strings.TrimSpace(grantPath)
	base := filepath.Base(trimmed)
	var slug string
	if trimmed == "" || base == "" || base == "." || base == string(filepath.Separator) || base == "/" {
		slug = "custom-path"
	} else {
		base = strings.TrimLeft(base, ".")
		var b strings.Builder
		b.Grow(len(base))
		prevDash := false
		for _, r := range strings.ToLower(base) {
			if (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9') {
				b.WriteRune(r)
				prevDash = false
			} else if !prevDash {
				b.WriteByte('-')
				prevDash = true
			}
		}
		slug = strings.Trim(b.String(), "-")
		if slug == "" {
			slug = "custom-path"
		}
	}

	if _, exists := registry[slug]; !exists {
		return slug
	}
	cand := slug + "-custom"
	for n := 2; ; n++ {
		if _, taken := registry[cand]; !taken {
			return cand
		}
		cand = fmt.Sprintf("%s-custom-%d", slug, n)
	}
}

// IsAlreadyStaged reports whether the Primary suggestion is already reflected
// in draft (matching QuickStage idempotency).
func (r EPERMScanResult) IsAlreadyStaged(draft *DraftState) bool {
	return r.IsAlreadyStagedWithRegistry(draft, nil)
}

// StagedActionWithRegistry reports the actual staged action (e.g. "+cap:ssh"
// or "+read:~/.ssh/id_ed25519") that currently satisfies the Primary EPERM
// suggestion in draft, or ("", false) when not staged.
func (r EPERMScanResult) StagedActionWithRegistry(draft *DraftState, registry map[string]capability.Capability) (string, bool) {
	if draft == nil || r.Primary == nil || r.Primary.BlockedBy != "" {
		return "", false
	}
	p := r.Primary
	if p.Kind == EPERMKindCapability && p.PrimaryCap != "" && draft.IsCapabilityEffective(p.PrimaryCap) {
		return "+cap:" + p.PrimaryCap, true
	}

	homeDir := draft.HomeDir
	targets := nonEmptyTargets(p.GrantPath, p.Path)
	if len(targets) == 0 {
		return "", false
	}
	tilde := func(path string) string {
		if path == "" {
			return ""
		}
		return homepath.Tilde(path, homeDir)
	}
	grantPath := p.GrantPath
	if grantPath == "" {
		grantPath = p.Path
	}
	if p.Write {
		if anyTargetCovered(targets, draft.ChangeSet.ExtraWritable, homeDir) {
			return "+write:" + tilde(grantPath), true
		}
	} else {
		if anyTargetCovered(targets, draft.ChangeSet.ExtraWritable, homeDir) {
			return "+write:" + tilde(grantPath), true
		}
		if anyTargetCovered(targets, draft.ChangeSet.ExtraReadable, homeDir) {
			return "+read:" + tilde(grantPath), true
		}
	}

	for _, capName := range draft.ChangeSet.WithCaps {
		readable, writable, ok := lookupCapPaths(capName, registry, draft.Inspect)
		if !ok {
			continue
		}
		if p.Write {
			if anyTargetCovered(targets, writable, homeDir) {
				return "+cap:" + capName, true
			}
		} else {
			if anyTargetCovered(targets, readable, homeDir) ||
				anyTargetCovered(targets, writable, homeDir) {
				return "+cap:" + capName, true
			}
		}
	}
	return "", false
}

// IsAlreadyStagedWithRegistry reports whether the Primary suggestion is already
// satisfied by draft's staged capabilities (evaluated against registry) or
// staged extra paths.
func (r EPERMScanResult) IsAlreadyStagedWithRegistry(draft *DraftState, registry map[string]capability.Capability) bool {
	_, ok := r.StagedActionWithRegistry(draft, registry)
	return ok
}

func nonEmptyTargets(a, b string) []string {
	var out []string
	if a != "" {
		out = append(out, filepath.Clean(a))
	}
	if b != "" {
		cb := filepath.Clean(b)
		if !slices.Contains(out, cb) {
			out = append(out, cb)
		}
	}
	return out
}

func anyTargetCovered(targets, paths []string, homeDir string) bool {
	if len(paths) == 0 {
		return false
	}
	for _, t := range targets {
		if longestMatchingPrefixLen(t, paths, homeDir) > 0 {
			return true
		}
	}
	return false
}

func lookupCapPaths(capName string, registry map[string]capability.Capability, inspect *sessionctl.InspectResponse) (readable, writable []string, ok bool) {
	if c, found := registry[capName]; found {
		return c.Readable, c.Writable, true
	}
	if inspect != nil {
		for _, c := range inspect.Available.Capabilities {
			if c.Name == capName {
				return c.ReadablePaths, c.WritablePaths, true
			}
		}
		for _, c := range inspect.Effective.ActiveCaps {
			if c.Name == capName {
				return c.ReadablePaths, c.WritablePaths, true
			}
		}
	}
	if c, found := capability.LookupBuiltin(capName); found {
		return c.Readable, c.Writable, true
	}
	return nil, nil, false
}

// QuickStage stages the Primary suggestion onto draft idempotently without
// triggering a restart. Returns true and a short action description if staged.
func (r EPERMScanResult) QuickStage(draft *DraftState) (bool, string) {
	if draft == nil || r.Primary == nil || r.Primary.BlockedBy != "" {
		return false, ""
	}
	p := r.Primary
	if p.Kind == EPERMKindCapability && p.PrimaryCap != "" {
		if draft.IsCapabilityEffective(p.PrimaryCap) {
			return false, ""
		}
		if err := draft.AddCapability(p.PrimaryCap); err != nil {
			return false, ""
		}
		return true, "+cap:" + p.PrimaryCap
	}
	if p.Kind == EPERMKindPath && p.GrantPath != "" {
		return r.QuickStagePath(draft)
	}
	return false, ""
}

// QuickStagePath stages the Primary suggestion's GrantPath directly as a read
// or write path rule idempotently, even when a capability also matched.
func (r EPERMScanResult) QuickStagePath(draft *DraftState) (bool, string) {
	if draft == nil || r.Primary == nil || r.Primary.BlockedBy != "" || r.Primary.GrantPath == "" {
		return false, ""
	}
	p := r.Primary
	kind := PathKindRead
	tag := "+read:"
	if p.Write {
		kind = PathKindWrite
		tag = "+write:"
		if slices.Contains(draft.ChangeSet.ExtraWritable, p.GrantPath) {
			return false, ""
		}
	} else if slices.Contains(draft.ChangeSet.ExtraReadable, p.GrantPath) ||
		slices.Contains(draft.ChangeSet.ExtraWritable, p.GrantPath) {
		return false, ""
	}
	if err := draft.AddPath(kind, p.GrantPath); err != nil {
		return false, ""
	}
	return true, tag + p.GrantPath
}

// RenderCompactWarning renders a compact single-headline EPERM notice without
// multi-line card chrome for tight modal heights during inline text entry.
func (r EPERMScanResult) RenderCompactWarning(theme tui.Theme, width int, homeDir string) string {
	if r.Primary == nil {
		return ""
	}
	mode := "read"
	if r.Primary.Write {
		mode = "write"
	}
	p := tui.SanitizeText(homepath.Tilde(r.Primary.Path, homeDir))
	wrapped := wrapStringClean(fmt.Sprintf("! EPERM (%s): %s", mode, p), max(width, 20))
	for i, wl := range wrapped {
		wrapped[i] = theme.StatusWarn.Render(wl)
	}
	return strings.Join(wrapped, "\n")
}

// RenderBanner renders the smart EPERM quick-stage banner (or never_allow warning)
// cleanly within width columns. Returns "" when no EPERM suggestions exist.
func (r EPERMScanResult) RenderBanner(theme tui.Theme, width int, alreadyStaged bool) string {
	return r.RenderBannerWithZones(theme, width, alreadyStaged, "", "")
}

// RenderBannerWithZones renders the guided EPERM permission suggestion card with
// optional tilde path collapsing and clickable bubblezone markers for actions.
func (r EPERMScanResult) RenderBannerWithZones(theme tui.Theme, width int, alreadyStaged bool, homeDir, zonePrefix string, stagedActionOverride ...string) string {
	if len(r.Suggestions) == 0 {
		return ""
	}
	tilde := func(p string) string {
		if p == "" {
			return ""
		}
		return tui.SanitizeText(homepath.Tilde(p, homeDir))
	}
	if r.Primary == nil {
		blocked := r.Suggestions[0]
		return tui.Banner{
			Level:   tui.BannerWarn,
			Prefix:  "!",
			Message: fmt.Sprintf("Blocked by %s: %s (cannot be granted inside sandbox; edit on host)", tui.SanitizeText(blocked.BlockedBy), tilde(blocked.Path)),
		}.Render(theme, width)
	}

	p := r.Primary
	tildePath := tilde(p.Path)
	grantPath := p.GrantPath
	if grantPath == "" {
		grantPath = p.Path
	}
	tildeGrantPath := tilde(grantPath)
	primaryCap := tui.SanitizeText(p.PrimaryCap)

	if alreadyStaged {
		var action string
		switch {
		case len(stagedActionOverride) > 0 && stagedActionOverride[0] != "":
			action = tui.SanitizeText(stagedActionOverride[0])
		case p.Kind == EPERMKindCapability:
			action = "+cap:" + primaryCap
		default:
			mode := "+read:"
			if p.Write {
				mode = "+write:"
			}
			action = mode + tildeGrantPath
		}
		maxW := max(width, 20)
		msg := fmt.Sprintf("* EPERM (%s): staged %s — press Enter/A to apply & restart", tildePath, action)
		wrapped := wrapStringClean(msg, maxW)
		out := make([]string, 0, len(wrapped))
		for _, line := range wrapped {
			out = append(out, theme.StatusOK.Render(line))
		}
		return strings.Join(out, "\n")
	}

	maxW := max(width, 20)
	modeLabel := "read"
	if p.Write {
		modeLabel = "write"
	}
	alertStyle := theme.StatusWarn
	if p.Write {
		alertStyle = theme.StatusErr
	}
	msgText := fmt.Sprintf("! Permission denied (%s): %s", modeLabel, tildePath)
	if p.Kind == EPERMKindCapability && len(p.Capabilities) > 1 {
		sanitizedCaps := make([]string, len(p.Capabilities))
		for i, c := range p.Capabilities {
			sanitizedCaps[i] = tui.SanitizeText(c)
		}
		msgText += fmt.Sprintf(" (caps: %s)", strings.Join(sanitizedCaps, ", "))
	}

	if maxW >= 54 {
		gutter := "▎ "
		if !theme.NoColor {
			gutter = alertStyle.Render("▎ ")
		}
		contentW := max(maxW-2, 1)

		headline := fmt.Sprintf("⚠ Sandbox Permission Denied (%s)", modeLabel)
		if len(r.Suggestions) > 1 {
			headline += fmt.Sprintf(" · %d total", len(r.Suggestions))
		}
		var outLines []string
		for _, hl := range wrapStringClean(headline, contentW) {
			outLines = append(outLines, gutter+alertStyle.Render(hl))
		}

		for _, line := range wrapIndentedClean("", "  ", msgText, contentW) {
			outLines = append(outLines, gutter+alertStyle.Render(line))
		}
		if len(r.Suggestions) > 1 {
			var extras []string
			for _, extra := range r.Suggestions[1:] {
				if extra.Path != "" {
					extras = append(extras, tilde(extra.Path))
				}
			}
			if len(extras) > 0 {
				extraText := strings.Join(extras, ", ")
				extraLines := wrapIndentedClean("Also denied: ", "  ", extraText, contentW)
				if len(extraLines) > 1 && len(extras) > 1 {
					compact := fmt.Sprintf("%s (+%d more)", extras[0], len(extras)-1)
					extraLines = wrapIndentedClean("Also denied: ", "  ", compact, contentW)
					if len(extraLines) > 1 {
						extraLines = extraLines[:1]
					}
				}
				for _, el := range extraLines {
					outLines = append(outLines, gutter+theme.Muted.Render(el))
				}
			}
		}

		markBadgeLines := func(suffix, label string, primary bool) []string {
			mark := func(s string) string {
				if zone.DefaultManager != nil && zonePrefix != "" {
					return zone.Mark(zonePrefix+suffix, s)
				}
				return s
			}
			style := theme.KeyBadge
			if !theme.NoColor {
				if primary {
					style = theme.PillWarn
				} else {
					style = theme.PillAccent
				}
			}
			if lipgloss.Width(label) <= contentW {
				return []string{mark(style.Render(label))}
			}
			wrapped := wrapStringClean(label, max(contentW, 8))
			out := make([]string, 0, len(wrapped))
			for i, wl := range wrapped {
				rendered := style.Render(wl)
				if i == 0 {
					rendered = mark(rendered)
				}
				out = append(out, rendered)
			}
			return out
		}

		type badgeItem struct {
			suffix  string
			label   string
			primary bool
		}
		var badgeSpecs []badgeItem
		if p.Kind == EPERMKindCapability {
			badgeSpecs = []badgeItem{
				{"eperm-tab", fmt.Sprintf("[Tab] Enable '%s' cap", primaryCap), true},
				{"eperm-path", fmt.Sprintf("[P] Allow %s %s", modeLabel, tildeGrantPath), false},
				{"eperm-cap", "[C] New custom cap", false},
			}
		} else {
			badgeSpecs = []badgeItem{
				{"eperm-tab", fmt.Sprintf("[Tab] Allow %s %s", modeLabel, tildeGrantPath), true},
				{"eperm-cap", "[C] Save as custom capability", false},
			}
		}

		cur := ""
		flushCur := func() {
			if cur != "" {
				outLines = append(outLines, gutter+cur)
				cur = ""
			}
		}
		for _, spec := range badgeSpecs {
			bLines := markBadgeLines(spec.suffix, spec.label, spec.primary)
			if len(bLines) > 1 {
				flushCur()
				for _, bl := range bLines {
					outLines = append(outLines, gutter+bl)
				}
				continue
			}
			b := bLines[0]
			bw := lipgloss.Width(b)
			switch {
			case cur == "":
				cur = b
			case lipgloss.Width(cur)+2+bw <= contentW:
				cur += "  " + b
			default:
				flushCur()
				cur = b
			}
		}
		flushCur()
		return strings.Join(outLines, "\n")
	}

	msgWrapped := wrapIndentedClean("", "  ", msgText, maxW)
	lines := make([]string, 0, len(msgWrapped)+3)
	for _, line := range msgWrapped {
		lines = append(lines, alertStyle.Render(line))
	}

	markCompactBadge := func(suffix, label string) []string {
		mark := func(s string) string {
			if zone.DefaultManager != nil && zonePrefix != "" && maxW >= 24 {
				return zone.Mark(zonePrefix+suffix, s)
			}
			return s
		}
		if lipgloss.Width(label) <= maxW {
			return []string{mark(theme.KeyBadge.Render(label))}
		}
		wrapped := wrapStringClean(label, maxW)
		out := make([]string, 0, len(wrapped))
		for i, wl := range wrapped {
			r := theme.KeyBadge.Render(wl)
			if i == 0 {
				r = mark(r)
			}
			out = append(out, r)
		}
		return out
	}

	type compactBadge struct {
		suffix string
		label  string
	}
	var compactSpecs []compactBadge
	if p.Kind == EPERMKindCapability {
		compactSpecs = []compactBadge{
			{"eperm-tab", fmt.Sprintf("[Tab] Enable '%s' cap", primaryCap)},
			{"eperm-path", fmt.Sprintf("[P] Allow %s %s", modeLabel, tildeGrantPath)},
			{"eperm-cap", "[C] New custom cap"},
		}
	} else {
		compactSpecs = []compactBadge{
			{"eperm-tab", fmt.Sprintf("[Tab] Allow %s %s", modeLabel, tildeGrantPath)},
			{"eperm-cap", "[C] Save as custom capability"},
		}
	}

	cur := ""
	flushCompact := func() {
		if cur != "" {
			lines = append(lines, cur)
			cur = ""
		}
	}
	for _, spec := range compactSpecs {
		bLines := markCompactBadge(spec.suffix, spec.label)
		if len(bLines) > 1 {
			flushCompact()
			lines = append(lines, bLines...)
			continue
		}
		b := bLines[0]
		bw := lipgloss.Width(b)
		switch {
		case cur == "":
			cur = b
		case lipgloss.Width(cur)+2+bw <= maxW:
			cur += "  " + b
		default:
			flushCompact()
			cur = b
		}
	}
	flushCompact()
	return strings.Join(lines, "\n")
}
