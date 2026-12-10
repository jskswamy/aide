package dashboard

import (
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"

	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"
	"github.com/jskswamy/aide/internal/config"
	"github.com/jskswamy/aide/internal/envscrub"
	"github.com/jskswamy/aide/internal/homepath"
	"github.com/jskswamy/aide/internal/session"
	"github.com/jskswamy/aide/internal/tui"
	"github.com/jskswamy/aide/pkg/seatbelt"
	zone "github.com/lrstanley/bubblezone/v2"
)

// pathExistenceBadge inspects rawPath on disk and returns an unbracketed
// status label ("✓ exists", "✓ file", "✓ base exists", "! not found",
// "template") along with whether the target is missing.
func pathExistenceBadge(rawPath, homeDir, cwd string) (label string, missing bool) {
	trimmed := strings.TrimSpace(rawPath)
	if trimmed == "" {
		return "", false
	}
	if strings.Contains(trimmed, "{{") {
		return "template", false
	}

	home := homeDir
	if home == "" {
		home, _ = os.UserHomeDir()
	}

	expanded := expandHomeVar(trimmed, home)
	expanded = homepath.Expand(expanded, home)
	if expanded != "" && !filepath.IsAbs(expanded) && cwd != "" {
		expanded = filepath.Join(cwd, expanded)
	}

	isGlob := strings.ContainsAny(trimmed, "*?")
	if isGlob {
		base := expanded
		if subBase, ok := seatbelt.SplitSubtreePath(base); ok {
			base = subBase
		}
		base = stripFromGlobSegment(base)
		info, err := os.Stat(base)
		if err != nil || !info.IsDir() {
			return "! not found", true
		}
		return "✓ base exists", false
	}

	expectDir := false
	target := expanded
	if subBase, ok := seatbelt.SplitSubtreePath(target); ok {
		target = subBase
		expectDir = true
	}

	info, err := os.Stat(target)
	if err != nil {
		return "! not found", true
	}
	if info.IsDir() {
		return "✓ exists", false
	}
	if expectDir {
		return "! not found", true
	}
	return "✓ file", false
}

func expandHomeVar(path, home string) string {
	if home == "" {
		return path
	}
	switch {
	case path == "$HOME" || path == "${HOME}":
		return home
	case strings.HasPrefix(path, "$HOME/"):
		return home + "/" + strings.TrimPrefix(path, "$HOME/")
	case strings.HasPrefix(path, "${HOME}/"):
		return home + "/" + strings.TrimPrefix(path, "${HOME}/")
	default:
		return path
	}
}

func stripFromGlobSegment(path string) string {
	slash := filepath.ToSlash(path)
	parts := strings.Split(slash, "/")
	cut := len(parts)
	for i, seg := range parts {
		if strings.ContainsAny(seg, "*?") {
			cut = i
			break
		}
	}
	if cut == 0 {
		if strings.HasPrefix(slash, "/") {
			return "/"
		}
		return "."
	}
	base := strings.Join(parts[:cut], "/")
	if base == "" && strings.HasPrefix(slash, "/") {
		return "/"
	}
	return filepath.FromSlash(base)
}

// snapshotHostEnvKeySet captures only sanitized environment variable key names
// from environFn (defaulting to os.Environ), discarding all values.
func snapshotHostEnvKeySet(environFn func() []string) map[string]bool {
	keys := extractSanitizedEnvKeys(environFn)
	set := make(map[string]bool, len(keys))
	for _, k := range keys {
		set[k] = true
	}
	return set
}

// envKeyPresenceBadge returns an unbracketed status badge indicating whether
// pattern matches one or more keys in hostKeys without exposing values.
func envKeyPresenceBadge(pattern string, hostKeys map[string]bool) string {
	pat := strings.TrimSpace(pattern)
	if pat == "" {
		return ""
	}
	if strings.Contains(pat, "*") {
		matches := 0
		for k := range hostKeys {
			if envscrub.MatchEnvPattern(pat, k) {
				matches++
			}
		}
		if matches > 0 {
			return fmt.Sprintf("pattern · %d set", matches)
		}
		return "pattern"
	}
	if hostKeys[pat] {
		return "✓ set"
	}
	return "unset in shell"
}

type folderRulePerm int

const (
	permReadOnly folderRulePerm = iota
	permReadWrite
	permBlocked
)

type ruleComposerSpec struct {
	ZonePrefix           string
	Domain               ruleDomain
	AllowedFolderPerms   []folderRulePerm
	InitialFolderPerm    folderRulePerm
	AllowedEnvPolarities []RulePolarity
	InitialEnvPolarity   RulePolarity
	IsEdit               bool
	InitialValue         string
	ExcludeSelf          string
}

type ruleComposerResult struct {
	Submitted     bool
	Closed        bool
	Value         string
	Domain        ruleDomain
	FolderPerm    folderRulePerm
	EnvPolarity   RulePolarity
	IsEdit        bool
	MissingOnDisk bool
}

// inlineRuleComposer is a value-semantic inline drawer for rapid-adding or
// editing folder and environment variable rules with live autocomplete.
type inlineRuleComposer struct {
	theme             tui.Theme
	active            bool
	spec              ruleComposerSpec
	folderPerm        folderRulePerm
	envPolarity       RulePolarity
	input             tui.DirInput
	folderSrc         PathSegmentSource
	hostKeys          map[string]bool
	cachedStatusBadge string
	homeDir           string
	cwd               string
	configDir         string
	projectRoot       string
}

func newInlineRuleComposer(theme tui.Theme) inlineRuleComposer {
	return inlineRuleComposer{
		theme: theme,
		input: tui.NewDirInput(theme, "", "."),
	}
}

func (c *inlineRuleComposer) Open(state *dashboardState, spec ruleComposerSpec) {
	c.active = true
	c.spec = spec
	c.captureStateContext(state)
	if spec.Domain == ruleDomainEnv {
		c.hostKeys = snapshotHostEnvKeySet(nil)
		allowed := c.allowedEnvPolarities()
		c.envPolarity = spec.InitialEnvPolarity
		if !slices.Contains(allowed, c.envPolarity) {
			c.envPolarity = allowed[0]
		}
	} else {
		c.hostKeys = nil
		allowed := c.allowedFolderPerms()
		c.folderPerm = spec.InitialFolderPerm
		if !slices.Contains(allowed, c.folderPerm) {
			c.folderPerm = allowed[0]
		}
	}

	c.input = tui.NewDirInput(c.theme, c.homeDir, c.cwd)
	c.input.HideHints = true
	c.applySourceAndValidator(state)
	prompt, placeholder := c.promptAndPlaceholder()
	_ = c.input.Focus(prompt, placeholder)
	if strings.TrimSpace(spec.InitialValue) != "" {
		c.input.SetValue(spec.InitialValue)
	}
	c.refreshStatusBadge()
}

func (c *inlineRuleComposer) Close() {
	c.active = false
	c.cachedStatusBadge = ""
	c.input.Blur()
	c.input.Validate = nil
	c.input.SetStatusBadgeFunc(nil)
}

func (c inlineRuleComposer) Active() bool {
	return c.active
}

func (c *inlineRuleComposer) HandleEsc() bool {
	if !c.active {
		return false
	}
	var sub tui.KeyValueSubmit
	c.input, sub, _ = c.input.Update(tea.KeyPressMsg{Code: tea.KeyEsc})
	if sub.Cancelled {
		c.Close()
	}
	return true
}

func (c inlineRuleComposer) Update(msg tea.Msg, state *dashboardState) (inlineRuleComposer, ruleComposerResult, tea.Cmd) {
	if !c.active {
		return c, ruleComposerResult{}, nil
	}

	if mm, ok := msg.(tea.MouseMsg); ok {
		if mc, isClick := mm.(tea.MouseClickMsg); isClick && mc.Button == tea.MouseLeft && zone.DefaultManager != nil && c.spec.ZonePrefix != "" {
			for i := range c.modeCount() {
				if zone.Get(c.spec.ZonePrefix + "mode-" + strconv.Itoa(i)).InBounds(mc) {
					cmd := c.setModeIndex(i, state)
					return c, c.baseResult(), cmd
				}
			}
		}
		return c, ruleComposerResult{}, nil
	}

	if km, ok := msg.(tea.KeyPressMsg); ok {
		switch km.String() {
		case "ctrl+t", "f2", "alt+m":
			cmd := c.cycleMode(state)
			return c, c.baseResult(), cmd
		case "enter":
			if strings.TrimSpace(c.input.Value()) == "" && !c.spec.IsEdit {
				c.Close()
				res := c.baseResult()
				res.Closed = true
				return c, res, nil
			}
		}
	}

	prevVal := c.input.Value()
	var sub tui.KeyValueSubmit
	var cmd tea.Cmd
	c.input, sub, cmd = c.input.Update(msg)
	if sub.Cancelled {
		c.Close()
		res := c.baseResult()
		res.Closed = true
		return c, res, cmd
	}
	if sub.Submitted {
		res := c.baseResult()
		res.Submitted = true
		res.Value = sub.Value
		if c.spec.Domain == ruleDomainFolder {
			_, res.MissingOnDisk = pathExistenceBadge(sub.Value, c.homeDir, c.cwd)
		}
		if c.spec.IsEdit {
			c.Close()
			res.Closed = true
			return c, res, cmd
		}
		c.applySourceAndValidator(state)
		prompt, placeholder := c.promptAndPlaceholder()
		focusCmd := c.input.Focus(prompt, placeholder)
		c.refreshStatusBadge()
		return c, res, batchCmds(cmd, focusCmd)
	}
	if c.input.Value() != prevVal {
		c.refreshStatusBadge()
	}
	return c, c.baseResult(), cmd
}

func (c inlineRuleComposer) RenderBlocks(theme tui.Theme, width, maxSuggestRows int) []bodyBlock {
	if !c.active {
		return nil
	}
	maxW := max(width, 20)
	var blocks []bodyBlock

	blocks = append(blocks, c.renderHeaderAndModeBlocks(theme, maxW)...)

	inCopy := c.input
	inCopy.SetTheme(theme)
	inCopy.SetWidth(maxW)
	inLines := strings.Split(inCopy.View(maxW), "\n")
	if len(inLines) > 0 && inLines[0] != "" {
		blocks = append(blocks, bodyBlock{lines: []string{inLines[0]}})
	}

	if statusBlock := c.renderStatusHintBlock(theme, maxW); len(statusBlock.lines) > 0 {
		blocks = append(blocks, statusBlock)
	}

	if maxSuggestRows > 0 && c.input.SuggestionsVisible() {
		items := c.input.SuggestionItems()
		sel := c.input.SelectedIndex()
		start, end := windowRangeForCursor(sel, len(items), maxSuggestRows)
		for i := start; i < end; i++ {
			blocks = append(blocks, bodyBlock{
				lines: []string{c.renderSuggestionLine(theme, items[i], i == sel, maxW)},
			})
		}
	}

	if errMsg := c.input.Error(); errMsg != "" {
		b := tui.Banner{Level: tui.BannerError, Prefix: "!", Message: errMsg}.Render(theme, maxW)
		blocks = append(blocks, bodyBlock{lines: strings.Split(b, "\n")})
	} else if c.input.SuggestionsVisible() {
		items := c.input.SuggestionItems()
		sel := c.input.SelectedIndex()
		if sel >= 0 && sel < len(items) && items[sel].Blocked && items[sel].BlockReason != "" {
			b := tui.Banner{Level: tui.BannerWarn, Prefix: "!", Message: tui.SanitizeText(items[sel].BlockReason)}.Render(theme, maxW)
			blocks = append(blocks, bodyBlock{lines: strings.Split(b, "\n")})
		}
	}

	return blocks
}

func (c *inlineRuleComposer) captureStateContext(state *dashboardState) {
	if state == nil {
		if c.cwd == "" {
			c.cwd = "."
		}
		return
	}
	c.homeDir = state.homeDir
	c.cwd = state.cwd
	if c.cwd == "" {
		c.cwd = "."
	}
	c.configDir = state.configDir
	c.projectRoot = state.projectRoot
}

func (c inlineRuleComposer) baseResult() ruleComposerResult {
	return ruleComposerResult{
		Domain:      c.spec.Domain,
		FolderPerm:  c.folderPerm,
		EnvPolarity: c.envPolarity,
		IsEdit:      c.spec.IsEdit,
	}
}

func (c inlineRuleComposer) allowedFolderPerms() []folderRulePerm {
	if len(c.spec.AllowedFolderPerms) > 0 {
		return c.spec.AllowedFolderPerms
	}
	return []folderRulePerm{permReadOnly, permReadWrite, permBlocked}
}

func (c inlineRuleComposer) allowedEnvPolarities() []RulePolarity {
	if len(c.spec.AllowedEnvPolarities) > 0 {
		return c.spec.AllowedEnvPolarities
	}
	return []RulePolarity{PolarityAllow, PolarityBlock}
}

func (c inlineRuleComposer) modeCount() int {
	if c.spec.Domain == ruleDomainEnv {
		return len(c.allowedEnvPolarities())
	}
	return len(c.allowedFolderPerms())
}

func (c *inlineRuleComposer) cycleMode(state *dashboardState) tea.Cmd {
	n := c.modeCount()
	if n <= 1 {
		return nil
	}
	cur := 0
	if c.spec.Domain == ruleDomainEnv {
		if idx := slices.Index(c.allowedEnvPolarities(), c.envPolarity); idx >= 0 {
			cur = idx
		}
	} else {
		if idx := slices.Index(c.allowedFolderPerms(), c.folderPerm); idx >= 0 {
			cur = idx
		}
	}
	return c.setModeIndex((cur+1)%n, state)
}

func (c *inlineRuleComposer) setModeIndex(idx int, state *dashboardState) tea.Cmd {
	if c.spec.Domain == ruleDomainEnv {
		allowed := c.allowedEnvPolarities()
		if idx < 0 || idx >= len(allowed) {
			return nil
		}
		c.envPolarity = allowed[idx]
	} else {
		allowed := c.allowedFolderPerms()
		if idx < 0 || idx >= len(allowed) {
			return nil
		}
		c.folderPerm = allowed[idx]
	}
	val := c.input.Value()
	c.applySourceAndValidator(state)
	prompt, placeholder := c.promptAndPlaceholder()
	cmd := c.input.Focus(prompt, placeholder)
	if val != "" {
		c.input.SetValue(val)
	}
	c.refreshStatusBadge()
	return cmd
}

func (c inlineRuleComposer) effectiveFolderPolarityAndWrite() (RulePolarity, bool) {
	switch c.folderPerm {
	case permReadWrite:
		return PolarityAllow, true
	case permBlocked:
		return PolarityBlock, false
	case permReadOnly:
		return PolarityAllow, false
	default:
		return PolarityAllow, false
	}
}

func (c inlineRuleComposer) promptAndPlaceholder() (string, string) {
	switch c.spec.Domain {
	case ruleDomainEnv:
		if c.envPolarity == PolarityBlock {
			return "Block Env Key: ", "SECRET_KEY or CORP_*"
		}
		return "Allow Env Key: ", "HTTPS_PROXY or AWS_*"
	case ruleDomainFolder:
		if c.folderPerm == permBlocked {
			return "Block Folder: ", "~/.aws or ~/private/"
		}
		return "Allow Folder: ", "~/work/certs or ~/scratch/**"
	default:
		return "Rule: ", ""
	}
}

func (c *inlineRuleComposer) applySourceAndValidator(state *dashboardState) {
	c.captureStateContext(state)
	var cfg *config.Config
	if state != nil {
		cfg = state.draftConfig()
	}
	var neverAllow, neverAllowEnv, scrubEnv []string
	if cfg != nil {
		neverAllow = slices.Clone(cfg.NeverAllow)
		neverAllowEnv = slices.Clone(cfg.NeverAllowEnv)
		scrubEnv = cfg.ScrubEnv
	}
	if c.spec.IsEdit && c.spec.ExcludeSelf != "" {
		if c.spec.Domain == ruleDomainFolder {
			neverAllow = slices.DeleteFunc(neverAllow, func(s string) bool { return s == c.spec.ExcludeSelf })
		} else {
			neverAllowEnv = slices.DeleteFunc(neverAllowEnv, func(s string) bool { return s == c.spec.ExcludeSelf })
		}
	}

	if c.spec.Domain == ruleDomainEnv {
		pol := c.envPolarity
		src := HostEnvKeySource{
			Polarity:      pol,
			NeverAllowEnv: neverAllowEnv,
			ScrubEnv:      scrubEnv,
		}
		c.input.IncludeFiles = false
		c.input.SetSuggestionSource(src)
		c.input.SetStatusBadgeFunc(nil)
		c.input.Validate = func(raw string) error {
			return validateComposerEnvRule(raw, pol, neverAllowEnv, scrubEnv)
		}
		return
	}

	pol, write := c.effectiveFolderPolarityAndWrite()
	src := PathSegmentSource{
		Polarity:     pol,
		Write:        write,
		HomeDir:      c.homeDir,
		CWD:          c.cwd,
		ConfigDir:    c.configDir,
		ProjectRoot:  c.projectRoot,
		NeverAllow:   neverAllow,
		IncludeFiles: true,
	}
	c.folderSrc = src
	c.input.IncludeFiles = true
	c.input.SetSuggestionSource(src)
	// inlineRuleComposer renders its own memoized status badge in renderStatusHintBlock;
	// keep DirInput's badge hook nil so RenderBlocks never triggers os.Stat during View().
	c.input.SetStatusBadgeFunc(nil)
	homeDir := c.homeDir
	cwd := c.cwd
	vars := session.PathVars{
		Home:        c.homeDir,
		ConfigDir:   c.configDir,
		ProjectRoot: c.projectRoot,
	}
	c.input.Validate = func(raw string) error {
		return validateComposerFolderRule(src, raw, pol, homeDir, cwd, vars)
	}
}

func validateComposerEnvRule(raw string, pol RulePolarity, neverAllowEnv, scrubEnv []string) error {
	trimmed := strings.TrimSpace(raw)
	if !envscrub.IsValidEnvPattern(trimmed) {
		return fmt.Errorf("invalid variable pattern %q (expected NAME or PREFIX_*)", trimmed)
	}
	if pol != PolarityAllow {
		return nil
	}
	if envscrub.MatchesPinnedPattern(trimmed) {
		return fmt.Errorf("%q is a protected aide/provider credential key (configure via AI Providers & Keys)", trimmed)
	}
	for _, np := range neverAllowEnv {
		if envscrub.PatternsOverlap(trimmed, np) {
			return fmt.Errorf("%q conflicts with Always Blocked variable %q", trimmed, np)
		}
	}
	if envscrub.MatchAnyEnvPattern(scrubEnv, trimmed) {
		return fmt.Errorf("%q is always scrubbed by policy", trimmed)
	}
	return nil
}

func validateComposerFolderRule(src PathSegmentSource, raw string, pol RulePolarity, homeDir, cwd string, vars session.PathVars) error {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return fmt.Errorf("folder or file path cannot be empty")
	}
	if hasUnsupportedMidGlob(trimmed) {
		return fmt.Errorf("unsupported mid-path '**'; use trailing '/**' for subtrees")
	}
	expandedCheck := expandHomeVar(trimmed, homeDir)
	item := src.classifyPath(expandedCheck)
	if pol == PolarityAllow && item.Blocked {
		return fmt.Errorf("%s", item.BlockReason)
	}
	if pol == PolarityBlock {
		checkTarget := expandedCheck
		if base, ok := seatbelt.SplitSubtreePath(checkTarget); ok {
			checkTarget = base
		}
		exp := homepath.Expand(checkTarget, homeDir)
		if exp != "" && !filepath.IsAbs(exp) {
			exp = filepath.Join(cwd, exp)
		}
		res := seatbelt.ResolveNearest(exp)
		if session.CheckControlPlanePath(checkTarget, false, vars) != nil ||
			session.CheckControlPlanePath(checkTarget, true, vars) != nil ||
			(res != "" && (session.CheckControlPlanePath(res, false, vars) != nil || session.CheckControlPlanePath(res, true, vars) != nil)) {
			return fmt.Errorf("already always blocked by aide settings & vault protection")
		}
	}
	return nil
}

func folderStatusBadgeForSource(src PathSegmentSource, raw, homeDir, cwd string) string {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return ""
	}
	item := src.classifyPath(expandHomeVar(trimmed, homeDir))
	if item.Blocked {
		if item.Badge == "aide-control" {
			return "[aide-control: blocked]"
		}
		return "[" + item.Badge + "]"
	}
	if item.Badge != "" {
		return "[" + item.Badge + "]"
	}
	lbl, _ := pathExistenceBadge(trimmed, homeDir, cwd)
	if lbl == "" {
		return ""
	}
	return "[" + lbl + "]"
}

func (c inlineRuleComposer) folderStatusBadge(raw string) string {
	return folderStatusBadgeForSource(c.folderSrc, raw, c.homeDir, c.cwd)
}

func (c *inlineRuleComposer) refreshStatusBadge() {
	if !c.active {
		c.cachedStatusBadge = ""
		return
	}
	val := strings.TrimSpace(c.input.Value())
	if val == "" {
		c.cachedStatusBadge = ""
		return
	}
	if c.spec.Domain == ruleDomainEnv {
		if lbl := envKeyPresenceBadge(val, c.hostKeys); lbl != "" {
			c.cachedStatusBadge = "[" + lbl + "]"
			return
		}
		c.cachedStatusBadge = ""
		return
	}
	c.cachedStatusBadge = c.folderStatusBadge(val)
}

func (c inlineRuleComposer) renderStatusBadge(theme tui.Theme) string {
	badge := c.cachedStatusBadge
	if badge == "" {
		return ""
	}
	if theme.NoColor {
		return badge
	}
	return tui.BadgeStyle(theme, badge, false).Render(badge)
}

func (c inlineRuleComposer) renderHeaderAndModeBlocks(theme tui.Theme, maxW int) []bodyBlock {
	title, pills := c.headerTitleAndModePills(theme)
	modeCount := c.modeCount()
	hint := ""
	if modeCount > 1 {
		hint = theme.Muted.Render("(Ctrl+T)")
	} else if c.spec.Domain == ruleDomainEnv {
		hint = theme.Muted.Render("Key names only")
	}

	pillParts := slices.Clone(pills)
	if hint != "" {
		pillParts = append(pillParts, hint)
	}
	pillLine := strings.Join(pillParts, "  ")
	subLead := "▎ " + title
	if lipgloss.Width(subLead)+2+lipgloss.Width(pillLine) <= maxW {
		leadStyled := theme.SubheadingBar.Render(subLead)
		return []bodyBlock{{lines: []string{leadStyled + "  " + pillLine}}}
	}

	var blocks []bodyBlock
	blocks = append(blocks, bodyBlock{lines: tui.RenderSubheading(theme, title, maxW)})
	for _, pl := range wrapButtons(pillParts, "  ", maxW) {
		blocks = append(blocks, bodyBlock{lines: []string{pl}})
	}
	return blocks
}

func (c inlineRuleComposer) headerTitleAndModePills(theme tui.Theme) (string, []string) {
	var title string
	var labels []string
	activeIdx := 0

	if c.spec.Domain == ruleDomainEnv {
		allowed := c.allowedEnvPolarities()
		switch {
		case c.spec.IsEdit:
			title = "Edit Variable"
		case len(allowed) == 1 && allowed[0] == PolarityBlock:
			title = "+ Block Variable"
		case len(allowed) == 1 && allowed[0] == PolarityAllow:
			title = "+ Allow Variable"
		default:
			title = "+ Add Variable"
		}
		labels = make([]string, len(allowed))
		for i, pol := range allowed {
			if pol == PolarityBlock {
				labels[i] = "Block"
			} else {
				labels[i] = "Allow"
			}
			if pol == c.envPolarity {
				activeIdx = i
			}
		}
	} else {
		allowed := c.allowedFolderPerms()
		switch {
		case c.spec.IsEdit:
			title = "Edit Folder"
		case len(allowed) == 1 && allowed[0] == permBlocked:
			title = "+ Block Folder"
		default:
			title = "+ Add Folder"
		}
		labels = make([]string, len(allowed))
		for i, perm := range allowed {
			switch perm {
			case permReadWrite:
				labels[i] = "Read & Write"
			case permBlocked:
				labels[i] = "Blocked"
			case permReadOnly:
				labels[i] = "Read-Only"
			}
			if perm == c.folderPerm {
				activeIdx = i
			}
		}
	}

	actStyle := theme.TabActive.Padding(0, 0)
	inactStyle := theme.TabInactive.Padding(0, 0)
	pills := make([]string, len(labels))
	for i, lbl := range labels {
		var rendered string
		switch {
		case theme.NoColor && i == activeIdx:
			rendered = "[" + lbl + "]"
		case theme.NoColor:
			rendered = lbl
		case i == activeIdx:
			rendered = actStyle.Render("[" + lbl + "]")
		default:
			rendered = inactStyle.Render(lbl)
		}
		if zone.DefaultManager != nil && c.spec.ZonePrefix != "" {
			rendered = zone.Mark(c.spec.ZonePrefix+"mode-"+strconv.Itoa(i), rendered)
		}
		pills[i] = rendered
	}
	return title, pills
}

func (c inlineRuleComposer) renderStatusHintBlock(theme tui.Theme, maxW int) bodyBlock {
	badge := c.renderStatusBadge(theme)
	rawHints := "Tab:complete  ↑/↓:suggest  Enter:add  Esc:done"
	if c.spec.IsEdit {
		rawHints = "Tab:complete  ↑/↓:suggest  Enter:save  Esc:cancel"
	}
	if badge == "" {
		return bodyBlock{lines: []string{renderSingleLineHintsFit(theme, rawHints, maxW)}}
	}
	badgeW := lipgloss.Width(badge)
	if badgeW >= maxW-4 {
		return bodyBlock{lines: []string{tui.Truncate(badge, maxW)}}
	}
	hintStr := renderSingleLineHintsFit(theme, rawHints, maxW-badgeW-2)
	if hintStr == "" {
		return bodyBlock{lines: []string{badge}}
	}
	return bodyBlock{lines: []string{badge + "  " + hintStr}}
}

func (c inlineRuleComposer) renderSuggestionLine(theme tui.Theme, item tui.SuggestionItem, selected bool, maxW int) string {
	prefix := "  "
	if selected {
		prefix = tui.CursorGlyph
	}
	text := tui.SanitizeText(item.Text)
	rawBadge := strings.TrimSpace(tui.SanitizeText(item.Badge))
	badgeStr := ""
	if rawBadge != "" {
		badgeStr = "[" + rawBadge + "]"
	}
	if item.Blocked && !strings.Contains(strings.ToLower(rawBadge), "blocked") {
		if badgeStr != "" {
			badgeStr += " [blocked]"
		} else {
			badgeStr = "[blocked]"
		}
	}

	prefixW := lipgloss.Width(prefix)
	badgeW := lipgloss.Width(badgeStr)
	availTextW := maxW - prefixW
	if badgeW > 0 {
		availTextW -= badgeW + 2
	}
	if availTextW < 4 {
		badgeStr = ""
		availTextW = max(maxW-prefixW, 4)
	}
	if lipgloss.Width(text) > availTextW {
		if c.spec.Domain == ruleDomainFolder {
			text = tui.MiddleEllipsizePath(text, availTextW)
		} else {
			text = tui.Truncate(text, availTextW)
		}
	}

	var textStyle lipgloss.Style
	switch {
	case item.Blocked && selected:
		textStyle = theme.StatusErr
	case item.Blocked:
		textStyle = theme.Muted
	case selected:
		textStyle = theme.Cursor
	default:
		textStyle = theme.Text
	}

	left := textStyle.Render(prefix + text)
	if badgeStr == "" {
		return left
	}
	var styledBadge string
	switch {
	case theme.NoColor:
		styledBadge = badgeStr
	case item.Blocked:
		styledBadge = theme.StatusErr.Render(badgeStr)
	default:
		styledBadge = tui.BadgeStyle(theme, badgeStr, false).Render(badgeStr)
	}
	return left + "  " + styledBadge
}

func hasUnsupportedMidGlob(raw string) bool {
	s := strings.TrimSpace(raw)
	if base, ok := seatbelt.SplitSubtreePath(s); ok {
		return strings.Contains(base, "**")
	}
	return strings.Contains(s, "**")
}

func dedupKeepOrder(in []string) []string {
	var out []string
	for _, s := range in {
		if !slices.Contains(out, s) {
			out = append(out, s)
		}
	}
	return out
}

func composerMaxSuggestRows(composer inlineRuleComposer, theme tui.Theme, maxW, maxH, topLineCount, footerH, minBodyRows int) int {
	if !composer.Active() {
		return 0
	}
	baseComposer := composer.RenderBlocks(theme, maxW, 0)
	baseCompLines := 0
	for _, cb := range baseComposer {
		baseCompLines += len(cb.lines)
	}
	remForSuggest := maxH - topLineCount - footerH - baseCompLines - minBodyRows
	maxSuggest := min(5, max(remForSuggest, 0))
	if maxH < 26 {
		maxSuggest = min(3, max(remForSuggest, 0))
	}
	return maxSuggest
}
