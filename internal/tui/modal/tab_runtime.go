package modal

import (
	"context"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"time"

	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"
	"github.com/jskswamy/aide/internal/config"
	"github.com/jskswamy/aide/internal/harness"
	"github.com/jskswamy/aide/internal/homepath"
	"github.com/jskswamy/aide/internal/secrets"
	"github.com/jskswamy/aide/internal/session"
	"github.com/jskswamy/aide/internal/sessionctl"
	"github.com/jskswamy/aide/internal/trust"
	"github.com/jskswamy/aide/internal/tui"
	zone "github.com/lrstanley/bubblezone/v2"
	"gopkg.in/yaml.v3"
)

var rtZoneSeq uint64

type runtimeSection int

const (
	rtSecOverview runtimeSection = iota
	rtSecGateways
	rtSecHarnesses
	rtSecTrust
	rtSecEnv
	rtSecCount
)

type rtInputKind int

const (
	rtInputNone rtInputKind = iota
	rtInputEnv
	rtInputSecretRef
)

type trustLoadedMsg struct {
	reviews []TrustFileReview
	err     error
}

type discoveredSecret struct {
	store string
	key   string
}

type secretStoresLoadedMsg struct {
	stores  []string
	secrets []discoveredSecret
	err     error
}

type envItemMeta struct {
	name             string
	isRef            bool
	staged           bool
	isDiscoveredSOPS bool
	store            string
	key              string
	envName          string
}

// RuntimeModel is the BubbleTea sub-model for Tab 2 (Agent & Provider).
type RuntimeModel struct {
	draft           *DraftState
	deps            RuntimeDeps
	theme           tui.Theme
	section         runtimeSection
	overviewCursor  int
	overviewOffset  int
	trustCardOffset int
	lastBodySize    *atomic.Uint64

	gwList      wrappedList
	harnessList wrappedList
	trustList   wrappedList
	envList     wrappedList

	trustReviews      []TrustFileReview
	secretStores      []string
	discoveredSecrets []discoveredSecret

	input      tui.KeyValueInput
	inputKind  rtInputKind
	errMsg     string
	infoMsg    string
	zonePrefix string
}

// NewRuntimeModel creates Tab 2's sub-model backed by draft and deps.
func NewRuntimeModel(draft *DraftState, deps RuntimeDeps, theme tui.Theme) RuntimeModel {
	tui.EnsureZoneManager()
	if deps.ListSecretKeys == nil {
		deps.ListSecretKeys = defaultListSecretKeys
	}
	m := RuntimeModel{
		draft:        draft,
		deps:         deps,
		theme:        theme,
		lastBodySize: &atomic.Uint64{},
		gwList:       newWrappedList(theme, nil),
		harnessList:  newWrappedList(theme, nil),
		trustList:    newWrappedList(theme, nil),
		envList:      newWrappedList(theme, nil),
		input:        tui.NewKeyValueInput(theme),
		zonePrefix:   fmt.Sprintf("rt-%d-", atomic.AddUint64(&rtZoneSeq, 1)),
	}
	m.gwList.EmptyText = "(no gateways configured)"
	m.gwList.HideDescription = true
	m.gwList.AlignBadgesAcrossAll = true
	m.harnessList.EmptyText = "(no harnesses)"
	m.harnessList.HideDescription = true
	m.harnessList.AlignBadgesAcrossAll = true
	m.trustList.EmptyText = "(no .aide.yaml layers)"
	m.trustList.HideDescription = true
	m.envList.EmptyText = "(no session env or secret refs)"
	m.envList.HideDescription = true

	if draft != nil && draft.Inspect != nil {
		for _, tf := range draft.Inspect.Effective.TrustFiles {
			rev := TrustFileReview{
				Path:   tf.Path,
				Status: tf.Status,
			}
			enrichTrustReview(&rev, draft.HomeDir)
			m.trustReviews = append(m.trustReviews, rev)
		}
	}
	m.Refresh()
	return m
}

// ReloadTrustReviews invalidates cached trust reviews and reloads them from
// RuntimeDeps.ListTrustReviews (or from Draft.Inspect.Effective.TrustFiles).
func (m *RuntimeModel) ReloadTrustReviews() {
	m.trustReviews = nil
	if m.draft == nil {
		return
	}
	if m.deps.ListTrustReviews != nil {
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		reviews, err := m.deps.ListTrustReviews(ctx)
		cancel()
		if err == nil {
			for i := range reviews {
				enrichTrustReview(&reviews[i], m.draft.HomeDir)
			}
			m.trustReviews = reviews
			for _, rev := range m.trustReviews {
				if rev.Status == "trusted" {
					m.draft.UnstageTrustApproval(rev.Path)
				}
			}
			return
		}
	}
	if m.draft.Inspect != nil {
		for _, tf := range m.draft.Inspect.Effective.TrustFiles {
			rev := TrustFileReview{
				Path:   tf.Path,
				Status: tf.Status,
			}
			enrichTrustReview(&rev, m.draft.HomeDir)
			m.trustReviews = append(m.trustReviews, rev)
		}
		for _, rev := range m.trustReviews {
			if rev.Status == "trusted" {
				m.draft.UnstageTrustApproval(rev.Path)
			}
		}
	}
}

func enrichTrustReview(rev *TrustFileReview, homeDir string) {
	if rev == nil || rev.Path == "" {
		return
	}
	readPath := rev.Path
	if homeDir != "" {
		readPath = homepath.Expand(rev.Path, homeDir)
	}
	if len(rev.RawBytes) == 0 {
		if raw, err := os.ReadFile(readPath); err == nil { // #nosec G304 -- user's .aide.yaml reviewed in modal
			rev.RawBytes = raw
		}
	}
	if len(rev.RawBytes) > 0 {
		if rev.SHA256 == "" {
			hashPath := rev.Path
			if c, err := trust.CanonicalPath(readPath); err == nil {
				hashPath = c
			}
			rev.SHA256 = trust.FileHash(hashPath, rev.RawBytes)
		}
		if rev.Summary == "" {
			rev.Summary = summarizeTrustBytes(rev.RawBytes)
		}
		if len(rev.DiffLines) == 0 {
			rev.DiffLines = nonEmptyTrustLines(string(rev.RawBytes))
		}
	}
	if len(rev.DiffLines) > 0 {
		cleaned := make([]string, len(rev.DiffLines))
		for i, line := range rev.DiffLines {
			cleaned[i] = tui.SanitizeText(line)
		}
		rev.DiffLines = cleaned
	}
	if homeDir != "" && rev.Summary != "" {
		cleanHome := strings.TrimRight(homeDir, "/")
		if cleanHome != "" {
			rev.Summary = strings.ReplaceAll(rev.Summary, cleanHome+"/", "~/")
			rev.Summary = strings.ReplaceAll(rev.Summary, cleanHome, "~")
		}
	}
	if rev.Summary != "" {
		rev.Summary = tui.SanitizeText(rev.Summary)
	}
}

func summarizeTrustBytes(raw []byte) string {
	var top map[string]any
	if err := yaml.Unmarshal(raw, &top); err != nil || len(top) == 0 {
		return ""
	}
	keys := slices.Sorted(maps.Keys(top))
	return tui.SanitizeText("Requests: " + strings.Join(keys, ", "))
}

func nonEmptyTrustLines(s string) []string {
	norm := strings.ReplaceAll(s, "\r\n", "\n")
	var out []string
	for _, line := range strings.Split(norm, "\n") {
		clean := tui.SanitizeText(line)
		tr := strings.TrimSpace(clean)
		if tr != "" && !strings.HasPrefix(tr, "#") {
			out = append(out, clean)
		}
	}
	return out
}

func defaultListSecretKeys(store string) ([]string, error) {
	home, _ := os.UserHomeDir()
	cfgDir := homepath.XDG(os.Getenv("XDG_CONFIG_HOME"), home, ".config")
	path := filepath.Join(cfgDir, "aide", "secrets", store+".enc.yaml")
	names, ok := secrets.KeyNames(path)
	if !ok {
		return nil, fmt.Errorf("secret store %q unreadable", store)
	}
	return names, nil
}

// Init asynchronously loads .aide.yaml trust reviews and secret store names.
func (m RuntimeModel) Init() tea.Cmd {
	var cmds []tea.Cmd
	if m.deps.ListTrustReviews != nil {
		fn := m.deps.ListTrustReviews
		cmds = append(cmds, func() tea.Msg {
			ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
			defer cancel()
			reviews, err := fn(ctx)
			return trustLoadedMsg{reviews: reviews, err: err}
		})
	}
	if m.deps.ListSecretStores != nil {
		fn := m.deps.ListSecretStores
		listKeys := m.deps.ListSecretKeys
		cmds = append(cmds, func() tea.Msg {
			stores, err := fn()
			var discovered []discoveredSecret
			if err == nil && listKeys != nil {
				for _, st := range stores {
					keys, kerr := listKeys(st)
					if kerr == nil {
						for _, k := range keys {
							discovered = append(discovered, discoveredSecret{store: st, key: k})
						}
					}
				}
			}
			return secretStoresLoadedMsg{stores: stores, secrets: discovered, err: err}
		})
	}
	if len(cmds) == 0 {
		return nil
	}
	return tea.Batch(cmds...)
}

// SetTheme updates the theme on the model and all child widgets.
func (m *RuntimeModel) SetTheme(theme tui.Theme) {
	m.theme = theme
	m.gwList.SetTheme(theme)
	m.harnessList.SetTheme(theme)
	m.trustList.SetTheme(theme)
	m.envList.SetTheme(theme)
	m.input.SetTheme(theme)
}

// ScopeZoneID returns the bubblezone ID used for the clickable scope selector.
func (m RuntimeModel) ScopeZoneID() string {
	return m.zonePrefix + "scope-sel"
}

// CanConsumeEnter reports whether pressing Enter in the current section
// performs an action/selection rather than opening the confirmation gate.
func (m RuntimeModel) CanConsumeEnter() bool {
	if m.draft == nil {
		return false
	}
	switch m.section {
	case rtSecOverview:
		return m.overviewCursor != 0 || !m.draft.HasPendingChanges()
	case rtSecGateways:
		sel, ok := m.gwList.SelectedItem()
		return ok && !sel.Selected
	case rtSecHarnesses:
		sel, ok := m.harnessList.SelectedItem()
		return ok && !sel.Selected
	case rtSecTrust:
		sel, ok := m.trustList.SelectedItem()
		return ok && sel.Checkable && !sel.Selected
	case rtSecEnv:
		sel, ok := m.envList.SelectedItem()
		if !ok {
			return false
		}
		meta, mok := sel.Meta.(envItemMeta)
		return mok && meta.isDiscoveredSOPS && !sel.Selected
	default:
		return false
	}
}

// SelectSection activates a Runtime sub-section by name.
func (m *RuntimeModel) SelectSection(name string) bool {
	switch strings.ToLower(strings.TrimSpace(name)) {
	case "overview":
		m.section = rtSecOverview
	case "gateways", "gateway":
		m.section = rtSecGateways
	case "harnesses", "harness":
		m.section = rtSecHarnesses
	case "trust":
		m.section = rtSecTrust
	case "env", "sops":
		m.section = rtSecEnv
	default:
		return false
	}
	m.errMsg = ""
	m.infoMsg = ""
	return true
}

// IsCapturingInput reports whether a textinput or list filter is focused.
func (m RuntimeModel) IsCapturingInput() bool {
	if m.input.IsCapturing() {
		return true
	}
	switch m.section {
	case rtSecGateways:
		return m.gwList.IsFiltering()
	case rtSecHarnesses:
		return m.harnessList.IsFiltering()
	case rtSecTrust:
		return m.trustList.IsFiltering()
	case rtSecEnv:
		return m.envList.IsFiltering()
	case rtSecOverview:
		return false
	default:
		return false
	}
}

// ClearActiveFilter clears any active filter text in the current section's list.
func (m *RuntimeModel) ClearActiveFilter() bool {
	var fl *wrappedList
	switch m.section {
	case rtSecGateways:
		fl = &m.gwList
	case rtSecHarnesses:
		fl = &m.harnessList
	case rtSecTrust:
		fl = &m.trustList
	case rtSecEnv:
		fl = &m.envList
	default:
		return false
	}
	if fl.FilterValue() == "" {
		return false
	}
	fl.ClearFilter()
	return true
}

// Refresh synchronizes list items from DraftState.
func (m *RuntimeModel) Refresh() {
	if m.draft == nil {
		return
	}
	m.gwList.SetItems(m.buildGatewayItems())
	m.harnessList.SetItems(m.buildHarnessItems())
	m.trustList.SetItems(m.buildTrustItems())
	m.envList.SetItems(m.buildEnvItems())
}

// UpdateTab implements TabModel for polymorphic modal hosting.
func (m RuntimeModel) UpdateTab(msg tea.Msg) (TabModel, tea.Cmd) {
	next, cmd := m.Update(msg)
	return next, cmd
}

// Update handles messages and keyboard events for Tab 2.
func (m RuntimeModel) Update(msg tea.Msg) (RuntimeModel, tea.Cmd) {
	switch msg := msg.(type) {
	case tea.WindowSizeMsg:
		maxW := max(msg.Width, 20)
		maxH := max(msg.Height, 4)
		listH := max(maxH-6, 2)
		if m.input.IsCapturing() || m.errMsg != "" {
			listH = max(listH-2, 1)
		}
		m.gwList.SetSize(maxW, listH)
		m.harnessList.SetSize(maxW, listH)
		m.trustList.SetSize(maxW, max(listH-2, 1))
		m.envList.SetSize(maxW, listH)
		m.input.SetWidth(maxW)
		return m, nil
	case trustLoadedMsg:
		if msg.err != nil {
			m.errMsg = tui.SanitizeText(msg.err.Error())
		} else if len(msg.reviews) > 0 {
			homeDir := ""
			if m.draft != nil {
				homeDir = m.draft.HomeDir
			}
			reviews := slices.Clone(msg.reviews)
			for i := range reviews {
				enrichTrustReview(&reviews[i], homeDir)
			}
			m.trustReviews = reviews
			m.Refresh()
		}
		return m, nil
	case secretStoresLoadedMsg:
		if msg.err == nil {
			m.secretStores = slices.Clone(msg.stores)
			m.discoveredSecrets = slices.Clone(msg.secrets)
			m.Refresh()
		}
		return m, nil
	}

	if m.input.IsCapturing() {
		var sub tui.KeyValueSubmit
		var cmd tea.Cmd
		m.input, sub, cmd = m.input.Update(msg)
		if sub.Submitted {
			m.handleInputSubmit(sub.Key, sub.Value)
		} else if sub.Cancelled {
			m.inputKind = rtInputNone
		}
		return m, cmd
	}

	if mm, isMouse := msg.(tea.MouseMsg); isMouse {
		return m.updateMouse(mm)
	}

	if pm, isPaste := msg.(tea.PasteMsg); isPaste {
		return m.updateActiveFilterPaste(pm)
	}

	km, ok := msg.(tea.KeyPressMsg)
	if !ok {
		return m, nil
	}

	if !m.IsCapturingInput() {
		switch km.String() {
		case "left", "[", "h":
			m.section = (m.section - 1 + rtSecCount) % rtSecCount
			m.trustCardOffset = 0
			m.errMsg = ""
			m.infoMsg = ""
			return m, nil
		case "right", "]", "l":
			m.section = (m.section + 1) % rtSecCount
			m.trustCardOffset = 0
			m.errMsg = ""
			m.infoMsg = ""
			return m, nil
		case "s":
			m.cycleScope()
			return m, nil
		case "a":
			return m.startEnvInput()
		}
	}

	switch m.section {
	case rtSecGateways:
		return m.updateGateways(km)
	case rtSecHarnesses:
		return m.updateHarnesses(km)
	case rtSecTrust:
		return m.updateTrust(km)
	case rtSecEnv:
		return m.updateEnv(km)
	case rtSecOverview:
		return m.updateOverview(km)
	default:
		return m, nil
	}
}

func (m RuntimeModel) updateActiveFilterPaste(pm tea.PasteMsg) (RuntimeModel, tea.Cmd) {
	var cmd tea.Cmd
	switch m.section {
	case rtSecGateways:
		if m.gwList.IsFiltering() {
			m.gwList, _, cmd = m.gwList.Update(pm)
		}
	case rtSecHarnesses:
		if m.harnessList.IsFiltering() {
			m.harnessList, _, cmd = m.harnessList.Update(pm)
		}
	case rtSecTrust:
		if m.trustList.IsFiltering() {
			m.trustList, _, cmd = m.trustList.Update(pm)
		}
	case rtSecEnv:
		if m.envList.IsFiltering() {
			m.envList, _, cmd = m.envList.Update(pm)
		}
	default:
	}
	return m, cmd
}

func (m RuntimeModel) updateOverview(km tea.KeyPressMsg) (RuntimeModel, tea.Cmd) {
	const overviewRows = 5
	switch km.String() {
	case "up", "k":
		if m.overviewCursor > 0 {
			m.overviewCursor--
			m.ensureOverviewVisible()
		}
		return m, nil
	case "down", "j":
		if m.overviewCursor < overviewRows-1 {
			m.overviewCursor++
			m.ensureOverviewVisible()
		}
		return m, nil
	case "pgup", "ctrl+u":
		if m.overviewOffset > 0 {
			m.overviewOffset = max(m.overviewOffset-3, 0)
		}
		return m, nil
	case "pgdown", "ctrl+d":
		m.overviewOffset += 3
		m.ensureOverviewOffsetBounded()
		return m, nil
	case "space", " ", "enter":
		m.activateOverviewRow(m.overviewCursor)
		return m, nil
	case "y":
		m.overviewCursor = 0
		m.ensureOverviewVisible()
		m.cycleAutoApprove()
		return m, nil
	case "g":
		m.overviewCursor = 1
		m.section = rtSecGateways
		m.errMsg = ""
		m.infoMsg = ""
		return m, nil
	case "H":
		m.overviewCursor = 2
		m.section = rtSecHarnesses
		m.errMsg = ""
		m.infoMsg = ""
		return m, nil
	case "t":
		m.overviewCursor = 3
		m.section = rtSecTrust
		m.trustCardOffset = 0
		m.errMsg = ""
		m.infoMsg = ""
		return m, nil
	case "e":
		m.overviewCursor = 4
		m.section = rtSecEnv
		m.errMsg = ""
		m.infoMsg = ""
		return m, nil
	}
	return m, nil
}

func (m *RuntimeModel) activateOverviewRow(idx int) {
	switch idx {
	case 0:
		m.cycleAutoApprove()
	case 1:
		m.section = rtSecGateways
		m.errMsg = ""
		m.infoMsg = ""
	case 2:
		m.section = rtSecHarnesses
		m.errMsg = ""
		m.infoMsg = ""
	case 3:
		m.section = rtSecTrust
		m.errMsg = ""
		m.infoMsg = ""
	case 4:
		m.section = rtSecEnv
		m.errMsg = ""
		m.infoMsg = ""
	}
}

func (m RuntimeModel) updateMouse(mm tea.MouseMsg) (RuntimeModel, tea.Cmd) {
	mc, isClick := mm.(tea.MouseClickMsg)
	if isClick && !m.IsCapturingInput() && mc.Button == tea.MouseLeft &&
		zone.DefaultManager != nil && m.zonePrefix != "" {
		if zone.Get(m.ScopeZoneID()).InBounds(mc) {
			m.cycleScope()
			return m, nil
		}
		for i := range int(rtSecCount) {
			if zone.Get(m.zonePrefix + "sec-" + strconv.Itoa(i)).InBounds(mc) {
				m.section = runtimeSection(i)
				m.errMsg = ""
				m.infoMsg = ""
				return m, nil
			}
		}
	}
	switch m.section {
	case rtSecGateways:
		var toggled *tui.ListItem
		var cmd tea.Cmd
		m.gwList, toggled, cmd = m.gwList.Update(mm)
		if toggled != nil && m.draft != nil {
			if err := m.draft.SetGateway(toggled.ID); err != nil {
				m.errMsg = err.Error()
			} else {
				m.errMsg = m.gatewayCompatibilityNote(toggled.ID)
				if m.draft.ChangeSet.Gateway == "" {
					m.infoMsg = "Gateway reset to baseline (resumes conversation)"
				} else {
					m.infoMsg = "Gateway switched (resumes conversation)"
				}
			}
			m.Refresh()
		}
		return m, cmd
	case rtSecHarnesses:
		if isClick && mc.Button == tea.MouseLeft &&
			zone.DefaultManager != nil && m.zonePrefix != "" &&
			zone.Get(m.zonePrefix+"transfer-toggle").InBounds(mc) {
			if m.isHarnessSwitchStaged() {
				m.draft.ToggleTransferMode()
				m.infoMsg = m.harnessSwitchInfoMsg()
				m.Refresh()
			}
			return m, nil
		}
		var toggled *tui.ListItem
		var cmd tea.Cmd
		m.harnessList, toggled, cmd = m.harnessList.Update(mm)
		if toggled != nil && m.draft != nil {
			if err := m.draft.SetHarness(toggled.ID); err != nil {
				m.errMsg = err.Error()
			} else {
				m.errMsg = ""
				m.infoMsg = m.harnessSwitchInfoMsg()
			}
			m.Refresh()
		}
		return m, cmd
	case rtSecTrust:
		if mw, isWheel := mm.(tea.MouseWheelMsg); isWheel && len(m.trustReviews) <= 1 {
			switch mw.Button {
			case tea.MouseWheelUp:
				m.scrollTrustCard(-1)
			case tea.MouseWheelDown:
				m.scrollTrustCard(1)
			default:
			}
			return m, nil
		}
		if isClick && mc.Button == tea.MouseLeft &&
			zone.DefaultManager != nil && m.zonePrefix != "" &&
			zone.Get(m.zonePrefix+"trust-approve").InBounds(mc) {
			if sel, ok := m.trustList.SelectedItem(); ok {
				m.toggleTrustByPath(sel.ID)
			}
			return m, nil
		}
		prevCur := m.trustList.Cursor()
		var toggled *tui.ListItem
		var cmd tea.Cmd
		m.trustList, toggled, cmd = m.trustList.Update(mm)
		if m.trustList.Cursor() != prevCur {
			m.trustCardOffset = 0
		}
		if toggled != nil {
			m.toggleTrustByPath(toggled.ID)
		}
		return m, cmd
	case rtSecEnv:
		var toggled *tui.ListItem
		var cmd tea.Cmd
		m.envList, toggled, cmd = m.envList.Update(mm)
		if toggled != nil {
			if meta, ok := toggled.Meta.(envItemMeta); ok && meta.isDiscoveredSOPS {
				m.toggleDiscoveredSOPS(meta)
			}
		}
		return m, cmd
	case rtSecOverview:
		if mw, isWheel := mm.(tea.MouseWheelMsg); isWheel {
			switch mw.Button {
			case tea.MouseWheelUp:
				if m.overviewCursor > 0 {
					m.overviewCursor--
					m.ensureOverviewVisible()
				}
			case tea.MouseWheelDown:
				if m.overviewCursor < 4 {
					m.overviewCursor++
					m.ensureOverviewVisible()
				}
			default:
			}
			return m, nil
		}
		if isClick && mc.Button == tea.MouseLeft &&
			zone.DefaultManager != nil && m.zonePrefix != "" {
			for i := range 5 {
				if zone.Get(m.zonePrefix + "ov-" + strconv.Itoa(i)).InBounds(mc) {
					m.overviewCursor = i
					m.ensureOverviewVisible()
					m.activateOverviewRow(i)
					return m, nil
				}
			}
		}
	case rtSecCount:
	}
	return m, nil
}

func (m *RuntimeModel) cycleScope() {
	if m.draft == nil {
		return
	}
	next, info, skipped := cycleDraftScope(m.draft)
	m.errMsg = ""
	if skipped {
		m.infoMsg = info
	} else {
		m.infoMsg = "Scope set to " + confirmScopeLabel(next)
	}
	m.Refresh()
}

func (m *RuntimeModel) cycleAutoApprove() {
	if m.draft == nil {
		return
	}
	effHarness := m.draft.EffectiveHarness()
	if d, ok := harness.Lookup(effHarness); ok && !d.YoloSupported {
		m.errMsg = fmt.Sprintf("harness %q does not support auto-approve", d.Name)
		return
	}
	cur := m.draft.ChangeSet.AutoApprove
	switch {
	case cur == nil:
		v := true
		m.draft.SetAutoApprove(&v)
	case *cur:
		v := false
		m.draft.SetAutoApprove(&v)
	default:
		m.draft.SetAutoApprove(nil)
	}
	m.errMsg = ""
	m.Refresh()
}

func (m RuntimeModel) updateGateways(km tea.KeyPressMsg) (RuntimeModel, tea.Cmd) {
	var toggled *tui.ListItem
	var cmd tea.Cmd
	m.gwList, toggled, cmd = m.gwList.Update(km)
	if toggled != nil && m.draft != nil {
		if err := m.draft.SetGateway(toggled.ID); err != nil {
			m.errMsg = err.Error()
		} else {
			m.errMsg = m.gatewayCompatibilityNote(toggled.ID)
			if m.draft.ChangeSet.Gateway == "" {
				m.infoMsg = "Gateway reset to baseline (resumes conversation)"
			} else {
				m.infoMsg = "Gateway switched (resumes conversation)"
			}
		}
		m.Refresh()
	}
	return m, cmd
}

func (m RuntimeModel) gatewayCompatibilityNote(gwName string) string {
	if m.draft == nil || m.draft.Inspect == nil || gwName == "" || gwName == "none" {
		return ""
	}
	effHarness := m.draft.EffectiveHarness()
	for _, gw := range m.draft.Inspect.Available.Gateways {
		if gw.Name == gwName && len(gw.Harnesses) > 0 && !slices.Contains(gw.Harnesses, effHarness) {
			return fmt.Sprintf("warning: gateway %q targets %s, not %s", gwName, strings.Join(gw.Harnesses, ","), effHarness)
		}
	}
	return ""
}

func (m RuntimeModel) updateHarnesses(km tea.KeyPressMsg) (RuntimeModel, tea.Cmd) {
	if !m.harnessList.IsFiltering() && km.String() == "t" && m.isHarnessSwitchStaged() {
		m.draft.ToggleTransferMode()
		m.infoMsg = m.harnessSwitchInfoMsg()
		m.Refresh()
		return m, nil
	}
	var toggled *tui.ListItem
	var cmd tea.Cmd
	m.harnessList, toggled, cmd = m.harnessList.Update(km)
	if toggled != nil && m.draft != nil {
		if err := m.draft.SetHarness(toggled.ID); err != nil {
			m.errMsg = err.Error()
		} else {
			m.errMsg = ""
			m.infoMsg = m.harnessSwitchInfoMsg()
		}
		m.Refresh()
	}
	return m, cmd
}

func (m RuntimeModel) isHarnessSwitchStaged() bool {
	return m.draft != nil && m.draft.ChangeSet.Harness != "" && m.draft.ChangeSet.Harness != m.draft.Baseline.Harness
}

func (m RuntimeModel) harnessSwitchInfoMsg() string {
	if !m.isHarnessSwitchStaged() {
		return ""
	}
	if m.draft.EffectiveTransferMode() == config.HarnessSwitchFresh {
		return "Starts fresh conversation on restart"
	}
	detail := transferDetailForHarness(m.draft.ChangeSet.Harness)
	if detail == "" {
		return "Transfers conversation on restart"
	}
	return strings.ToUpper(detail[:1]) + detail[1:]
}

func (m RuntimeModel) updateTrust(km tea.KeyPressMsg) (RuntimeModel, tea.Cmd) {
	if !m.trustList.IsFiltering() {
		switch km.String() {
		case "t":
			if sel, ok := m.trustList.SelectedItem(); ok {
				m.toggleTrustByPath(sel.ID)
				return m, nil
			}
		case "pgup", "ctrl+u":
			m.scrollTrustCard(-m.trustCardPageStep())
			return m, nil
		case "pgdown", "ctrl+d":
			m.scrollTrustCard(m.trustCardPageStep())
			return m, nil
		}
	}
	prevCur := m.trustList.Cursor()
	var toggled *tui.ListItem
	var cmd tea.Cmd
	m.trustList, toggled, cmd = m.trustList.Update(km)
	if m.trustList.Cursor() != prevCur {
		m.trustCardOffset = 0
	}
	if toggled != nil {
		m.toggleTrustByPath(toggled.ID)
	}
	return m, cmd
}

func (m *RuntimeModel) toggleTrustByPath(path string) {
	if m.draft == nil {
		return
	}
	if m.draft.UnstageTrustApproval(path) {
		m.errMsg = ""
		m.infoMsg = "Unstaged trust approval for " + tui.SanitizeText(path)
		m.Refresh()
		return
	}
	for i := range m.trustReviews {
		if m.trustReviews[i].Path == path {
			if m.trustReviews[i].Status == "trusted" {
				m.errMsg = fmt.Sprintf("%s is already trusted", tui.SanitizeText(path))
				return
			}
			enrichTrustReview(&m.trustReviews[i], m.draft.HomeDir)
			if err := m.draft.StageTrustApproval(m.trustReviews[i]); err != nil {
				m.errMsg = tui.SanitizeText(err.Error())
				return
			}
			m.errMsg = ""
			m.infoMsg = "Staged trust approval (applied only on confirm)"
			m.Refresh()
			return
		}
	}
}

func (m RuntimeModel) updateEnv(km tea.KeyPressMsg) (RuntimeModel, tea.Cmd) {
	if !m.envList.IsFiltering() {
		switch km.String() {
		case "k":
			return m.startSecretRefInput()
		case "backspace", "delete", "x", "d":
			m.removeSelectedEnv()
			return m, nil
		}
	}
	var toggled *tui.ListItem
	var cmd tea.Cmd
	m.envList, toggled, cmd = m.envList.Update(km)
	if toggled != nil {
		if meta, ok := toggled.Meta.(envItemMeta); ok && meta.isDiscoveredSOPS {
			m.toggleDiscoveredSOPS(meta)
		}
	}
	return m, cmd
}

func (m *RuntimeModel) toggleDiscoveredSOPS(meta envItemMeta) {
	if m.draft == nil {
		return
	}
	envName := meta.envName
	if envName == "" {
		envName = defaultSecretEnvName(meta.key)
	}
	ref, staged := m.draft.ChangeSet.SessionSecretRefs[envName]
	isStagedSame := staged && ref.Store == meta.store && ref.Key == meta.key
	var err error
	if isStagedSame || meta.staged {
		err = m.draft.UnsetSessionSecretRef(envName)
	} else {
		err = m.draft.SetSessionSecretRef(envName, meta.store, meta.key)
	}
	if err != nil {
		m.errMsg = err.Error()
		return
	}
	m.errMsg = ""
	m.Refresh()
}

func (m RuntimeModel) startEnvInput() (RuntimeModel, tea.Cmd) {
	m.inputKind = rtInputEnv
	m.errMsg = ""
	m.input.Validate = func(key, val string) error {
		if m.draft == nil {
			return fmt.Errorf("draft unavailable")
		}
		probe := m.draft.ChangeSet
		_ = probe
		if strings.TrimSpace(key) == "" {
			return fmt.Errorf("env variable name cannot be empty")
		}
		dProbe := NewDraftState(m.draft.Baseline, m.draft.Inspect, nil, m.draft.HomeDir)
		return dProbe.SetSessionEnv(key, val)
	}
	cmd := m.input.FocusPair("Env var: ", "RUST_BACKTRACE", "Value: ", "1")
	return m, cmd
}

func (m RuntimeModel) startSecretRefInput() (RuntimeModel, tea.Cmd) {
	m.inputKind = rtInputSecretRef
	m.errMsg = ""
	hint := "store:key"
	if len(m.secretStores) > 0 {
		store := m.secretStores[0]
		if m.deps.ListSecretKeys != nil {
			if keys, err := m.deps.ListSecretKeys(store); err == nil && len(keys) > 0 {
				hint = store + ":" + keys[0]
			} else {
				hint = store + ":key"
			}
		} else {
			hint = store + ":key"
		}
	}
	m.input.Validate = func(key, val string) error {
		if strings.TrimSpace(key) == "" {
			return fmt.Errorf("env variable name cannot be empty")
		}
		store, skey, ok := strings.Cut(strings.TrimSpace(val), ":")
		if !ok || store == "" || skey == "" {
			return fmt.Errorf("secret ref must use store:key format")
		}
		if m.draft == nil {
			return nil
		}
		dProbe := NewDraftState(m.draft.Baseline, m.draft.Inspect, nil, m.draft.HomeDir)
		return dProbe.SetSessionSecretRef(key, store, skey)
	}
	cmd := m.input.FocusPair("Env var: ", "API_TOKEN", "SOPS ref: ", hint)
	return m, cmd
}

func (m *RuntimeModel) handleInputSubmit(key, val string) {
	defer func() {
		m.inputKind = rtInputNone
	}()
	if m.draft == nil {
		return
	}
	var err error
	switch m.inputKind {
	case rtInputEnv:
		err = m.draft.SetSessionEnv(key, val)
	case rtInputSecretRef:
		store, skey, ok := strings.Cut(strings.TrimSpace(val), ":")
		if !ok {
			err = fmt.Errorf("secret ref must use store:key format")
		} else {
			err = m.draft.SetSessionSecretRef(key, strings.TrimSpace(store), strings.TrimSpace(skey))
		}
	case rtInputNone:
	}
	if err != nil {
		m.errMsg = err.Error()
		return
	}
	m.errMsg = ""
	m.Refresh()
}

func (m *RuntimeModel) removeSelectedEnv() {
	if m.draft == nil {
		return
	}
	sel, ok := m.envList.SelectedItem()
	if !ok {
		return
	}
	meta, ok := sel.Meta.(envItemMeta)
	if !ok {
		return
	}
	var err error
	if meta.isRef {
		err = m.draft.UnsetSessionSecretRef(meta.name)
	} else {
		err = m.draft.UnsetSessionEnv(meta.name)
	}
	if err != nil {
		m.errMsg = err.Error()
		return
	}
	m.errMsg = ""
	m.Refresh()
}

// View renders Tab 2 safely within width x height.
func (m RuntimeModel) View(width, height int) string {
	maxW := max(width, 20)
	maxH := max(height, 4)

	var inputView string
	if m.input.IsCapturing() {
		in := m.input
		in.SetWidth(maxW)
		inputView = in.View(maxW)
	}
	var errView, infoView string
	if m.errMsg != "" {
		errView = tui.Banner{Level: tui.BannerError, Prefix: "!", Message: m.errMsg}.Render(m.theme, maxW)
	} else if m.infoMsg != "" && maxH >= 10 {
		wrappedInfo := wrapStringClean(tui.SanitizeText(m.infoMsg), maxW)
		styledInfo := make([]string, 0, len(wrappedInfo))
		for _, il := range wrappedInfo {
			styledInfo = append(styledInfo, m.theme.StatusInfo.Render(il))
		}
		infoView = strings.Join(styledInfo, "\n")
	}

	var footerLines []string
	if inputView == "" {
		footerLines = m.sectionFooterLines(maxW)
	}

	var bottomLines []string
	bottomLines = append(bottomLines, footerLines...)
	if inputView != "" {
		bottomLines = append(bottomLines, strings.Split(inputView, "\n")...)
	}
	if errView != "" {
		bottomLines = append(bottomLines, strings.Split(errView, "\n")...)
	} else if infoView != "" {
		bottomLines = append(bottomLines, strings.Split(infoView, "\n")...)
	}

	scope := session.ScopeSession
	if m.draft != nil {
		scope = m.draft.EffectiveScope()
	}
	scopeZone := ""
	if m.zonePrefix != "" && width >= 24 {
		scopeZone = m.ScopeZoneID()
	}
	scopeBarLines := splitAllLines([]string{renderScopeBar(m.theme, "Scope", scope, scopeZone, maxW)})
	headTitle := m.sectionHeadingTitle(maxW)
	subHeadPlainLines := splitAllLines([]string{renderSubheadingBar(m.theme, headTitle, "", maxW)})

	includeTabs := inputView == "" || maxH >= 10
	includeScope := inputView == ""
	headerChromeRows := len(subHeadPlainLines)
	if includeTabs {
		headerChromeRows++
	}
	if !includeScope && 1+headerChromeRows+len(scopeBarLines)+len(bottomLines) <= maxH {
		includeScope = true
	}
	if includeScope {
		headerChromeRows += len(scopeBarLines)
	}

	bodyBudget := max(maxH-headerChromeRows-len(bottomLines), 1)
	if m.lastBodySize != nil {
		m.lastBodySize.Store(packRenderSize(maxW, bodyBudget))
	}

	var subRight string
	var bodyLines []string

	switch m.section {
	case rtSecOverview:
		ovLines, ovInd := m.buildOverviewBodyLines(maxW, bodyBudget)
		bodyLines = ovLines
		subRight = ovInd

	case rtSecGateways:
		var detail []string
		if inputView == "" && maxH >= 10 {
			detail = m.renderSelectedGatewayDesc(maxW)
		}
		bodyLines = append(bodyLines, renderListWithDetail(m.theme, m.gwList, bodyBudget, maxW, true, detail, 3)...)

	case rtSecHarnesses:
		toggleLines := m.renderHarnessToggleLines(maxW, width)
		bodyLines = append(bodyLines, toggleLines...)
		remBudget := max(bodyBudget-len(toggleLines), 1)
		var detail []string
		if inputView == "" && maxH >= 10 {
			detail = m.renderSelectedHarnessDesc(maxW)
		}
		bodyLines = append(bodyLines, renderListWithDetail(m.theme, m.harnessList, remBudget, maxW, true, detail, 3)...)

	case rtSecTrust:
		listRows := m.trustListRows(maxW, bodyBudget)
		fl := m.trustList
		fl.SetSize(maxW, listRows)
		bodyLines = append(bodyLines, strings.Split(fl.View(), "\n")...)
		cardH := max(bodyBudget-listRows, 1)
		if bodyBudget >= 6 {
			bodyLines = append(bodyLines, tui.RenderDivider(m.theme, maxW))
			cardH = max(cardH-1, 1)
		}
		cardLines, trustInd := m.renderSelectedTrustCardWithScroll(maxW, cardH)
		bodyLines = append(bodyLines, cardLines...)
		subRight = trustInd

	case rtSecEnv:
		var detail []string
		if inputView == "" && maxH >= 10 {
			detail = m.renderSelectedEnvDesc(maxW)
		}
		bodyLines = append(bodyLines, renderListWithDetail(m.theme, m.envList, bodyBudget, maxW, true, detail, 3)...)
	default:
	}

	if subRight != "" {
		// Ensure right-aligned scroll indicator fits on the same single subheading line.
		if 2+lipgloss.Width(headTitle)+2+lipgloss.Width(subRight) > maxW {
			subRight = ""
		}
	}

	var headerLines []string
	if includeTabs {
		headerLines = append(headerLines, m.renderSectionTabs(maxW))
	}
	headerLines = append(headerLines, splitAllLines([]string{renderSubheadingBar(m.theme, headTitle, subRight, maxW)})...)
	if includeScope {
		headerLines = append(headerLines, scopeBarLines...)
		if inputView == "" && maxH >= 16 {
			headerLines = append(headerLines, "")
		}
	}

	outLines := assembleModalLines(headerLines, bodyLines, bottomLines, maxH)
	return strings.Join(outLines, "\n")
}

func (m RuntimeModel) sectionHeadingTitle(maxW int) string {
	switch m.section {
	case rtSecOverview:
		if maxW >= 36 {
			return "Runtime Overview"
		}
		return "Overview"
	case rtSecGateways:
		if maxW >= 48 {
			return "Gateways & Providers"
		}
		return "Gateways"
	case rtSecHarnesses:
		if maxW >= 44 {
			return "Agent Harness"
		}
		return "Harness"
	case rtSecTrust:
		if maxW >= 52 {
			return "Project Trust (.aide.yaml)"
		}
		return "Trust"
	case rtSecEnv:
		if maxW >= 56 {
			return "Runtime Environment & Secrets"
		}
		if maxW >= 36 {
			return "Runtime Environment"
		}
		return "Env/SOPS"
	default:
		return "Agent & Provider"
	}
}

func (m RuntimeModel) sectionFooterLines(maxW int) []string {
	switch m.section {
	case rtSecOverview:
		return renderWrappedKeyHints(m.theme, "↑/↓  Enter:go  y:yolo  g:gw  H:harn  t:trust  e:env  s:scope  ←/→:sec", maxW)
	case rtSecGateways:
		return renderWrappedKeyHints(m.theme, "space:select gateway (resumes conversation)  /:filter  s:scope  ←/→:sec", maxW)
	case rtSecHarnesses:
		return renderWrappedKeyHints(m.theme, "space:switch harness  t:transfer/fresh  /:filter  s:scope  ←/→:sec", maxW)
	case rtSecTrust:
		return renderWrappedKeyHints(m.theme, "space/t:approve & trust  pgup/dn:scroll  s:scope  ←/→:sec", maxW)
	case rtSecEnv:
		return renderWrappedKeyHints(m.theme, "space:toggle SOPS  a:add env  k:SOPS ref  x:unset  s:scope  ←/→:sec", maxW)
	default:
		return nil
	}
}

func (m RuntimeModel) renderHarnessToggleLines(maxW, origWidth int) []string {
	if m.isHarnessSwitchStaged() {
		fresh := m.draft.EffectiveTransferMode() == config.HarnessSwitchFresh
		plain := "Conversation: [● Transfer] [○ Fresh]  (t:toggle)"
		if fresh {
			plain = "Conversation: [○ Transfer] [● Fresh]  (t:toggle)"
		}
		if m.theme.NoColor {
			wrapped := wrapStringClean(plain, maxW)
			out := make([]string, len(wrapped))
			for i, wl := range wrapped {
				out[i] = m.theme.Title.Render(wl)
			}
			if m.zonePrefix != "" && origWidth >= 24 && len(out) > 0 {
				out[0] = zone.Mark(m.zonePrefix+"transfer-toggle", out[0])
			}
			return out
		}
		if lipgloss.Width(plain) <= maxW {
			transferPill := m.theme.StatusOK.Render("[● Transfer]")
			freshPill := m.theme.Muted.Render("[○ Fresh]")
			if fresh {
				transferPill = m.theme.Muted.Render("[○ Transfer]")
				freshPill = m.theme.StatusWarn.Render("[● Fresh]")
			}
			line := m.theme.Title.Render("Conversation: ") +
				transferPill + " " + freshPill + "  " +
				m.theme.Muted.Render("(t:toggle)")
			if m.zonePrefix != "" && origWidth >= 24 {
				line = zone.Mark(m.zonePrefix+"transfer-toggle", line)
			}
			return []string{line}
		}
		wrapped := wrapStringClean(plain, maxW)
		out := make([]string, len(wrapped))
		for i, wl := range wrapped {
			out[i] = m.theme.Text.Render(wl)
		}
		if m.zonePrefix != "" && origWidth >= 24 && len(out) > 0 {
			out[0] = zone.Mark(m.zonePrefix+"transfer-toggle", out[0])
		}
		return out
	}

	defLabel := "Transfer"
	if m.draft != nil && m.draft.DefaultTransferMode() == config.HarnessSwitchFresh {
		defLabel = "Fresh"
	}
	raw := "Default on switch: " + defLabel + " (select another harness to override)"
	wrapped := wrapStringClean(raw, maxW)
	if len(wrapped) == 0 {
		wrapped = []string{""}
	}
	out := make([]string, len(wrapped))
	for i, wl := range wrapped {
		out[i] = m.theme.Muted.Render(wl)
	}
	if m.zonePrefix != "" && origWidth >= 24 {
		out[0] = zone.Mark(m.zonePrefix+"transfer-toggle", out[0])
	}
	return out
}

func (m RuntimeModel) renderSectionTabs(maxW int) string {
	return renderSectionPills(
		m.theme,
		m.zonePrefix,
		[]string{"Overview", "Gateways", "Harness", "Trust", "Env/SOPS"},
		[]string{"Over", "GW", "Harn", "Trust", "Env"},
		[]string{"Ov", "Gw", "Ha", "Tr", "En"},
		int(m.section),
		maxW,
	)
}

const overviewDetailReservedH = 3

func fitOverviewRowsAndDetail(bodyBudget, totalRows, detailLen int) (ovBudget int, showDetail bool) {
	slotH := detailLen
	if detailLen > 0 {
		slotH = overviewDetailReservedH
	}
	return fitListAndDetail(bodyBudget, slotH, totalRows, true)
}

func clampOrPadDetailLines(lines []string, height int) []string {
	out := slices.Clone(lines)
	if len(out) > height {
		out = out[:height]
	}
	for len(out) < height {
		out = append(out, "")
	}
	return out
}

func (m RuntimeModel) buildOverviewBodyLines(maxW, bodyBudget int) ([]string, string) {
	allRows, spans := m.renderOverviewRowSpans(maxW)
	if len(allRows) == 0 {
		return nil, ""
	}
	detail := m.renderOverviewDetail(maxW)
	ovBudget, showDetail := fitOverviewRowsAndDetail(bodyBudget, len(allRows), len(detail))

	if len(allRows) <= ovBudget {
		out := append([]string(nil), allRows...)
		if showDetail {
			for len(out) < ovBudget {
				out = append(out, "")
			}
			out = append(out, tui.RenderDivider(m.theme, maxW))
			out = append(out, clampOrPadDetailLines(detail, overviewDetailReservedH)...)
		}
		return out, ""
	}

	offset := m.computeOverviewOffset(len(allRows), spans, ovBudget)
	end := min(offset+ovBudget, len(allRows))
	ind := tui.FormatScrollBadge(offset, end-offset, len(allRows))
	out := append([]string(nil), allRows[offset:end]...)
	if showDetail {
		for len(out) < ovBudget {
			out = append(out, "")
		}
		out = append(out, tui.RenderDivider(m.theme, maxW))
		out = append(out, clampOrPadDetailLines(detail, overviewDetailReservedH)...)
	}
	return out, ind
}

type lineSpan struct {
	start int
	end   int
}

func (m RuntimeModel) computeOverviewOffset(totalLines int, spans []lineSpan, visH int) int {
	if totalLines <= visH || visH <= 0 || len(spans) == 0 {
		return 0
	}
	curIdx := min(max(m.overviewCursor, 0), len(spans)-1)
	cur := spans[curIdx]
	offset := m.overviewOffset
	if cur.start < offset {
		offset = cur.start
	}
	if cur.end > offset+visH {
		offset = cur.end - visH
	}
	if cur.end-cur.start > visH && offset > cur.start {
		offset = cur.start
	}
	maxOff := max(totalLines-visH, 0)
	return min(max(offset, 0), maxOff)
}

func (m *RuntimeModel) ensureOverviewVisible() {
	if m.draft == nil {
		return
	}
	w, h := resolveRenderDimensions(m.lastBodySize, true, 76, 15)
	allRows, spans := m.renderOverviewRowSpans(w)
	detail := m.renderOverviewDetail(w)
	ovBudget, _ := fitOverviewRowsAndDetail(h, len(allRows), len(detail))
	m.overviewOffset = m.computeOverviewOffset(len(allRows), spans, ovBudget)
}

func (m *RuntimeModel) ensureOverviewOffsetBounded() {
	if m.draft == nil {
		return
	}
	w, h := resolveRenderDimensions(m.lastBodySize, true, 76, 15)
	allRows, _ := m.renderOverviewRowSpans(w)
	detail := m.renderOverviewDetail(w)
	ovBudget, _ := fitOverviewRowsAndDetail(h, len(allRows), len(detail))
	maxOff := max(len(allRows)-ovBudget, 0)
	m.overviewOffset = min(max(m.overviewOffset, 0), maxOff)
}

func (m RuntimeModel) renderOverviewRowSpans(maxW int) ([]string, []lineSpan) {
	if m.draft == nil {
		return []string{m.theme.Muted.Render("(no session state)")}, []lineSpan{{0, 1}}
	}

	renderRow := func(idx int, text string, warn bool) []string {
		selected := idx == m.overviewCursor
		prefixPlain := "  "
		prefixStyled := "  "
		if selected {
			prefixPlain = tui.CursorGlyph
			prefixStyled = m.theme.Cursor.Render(tui.CursorGlyph)
		}

		label, rest, hasColon := strings.Cut(text, ": ")
		valPart, actPart, hasAct := strings.Cut(rest, "  [")
		labelPrefix := ""
		if hasColon {
			labelPrefix = label + ": "
		}
		actBadgePlain := ""
		if hasAct {
			actBadgePlain = "[" + actPart
		}

		wrapped := wrapIndentedClean("", "  ", text, max(maxW-2, 8))
		if len(wrapped) == 0 {
			wrapped = []string{""}
		}

		labelStyle := m.theme.Title
		if selected {
			labelStyle = m.theme.Cursor
		} else if warn {
			labelStyle = m.theme.StatusWarn
		}
		valStyle := m.theme.Text
		if warn {
			valStyle = m.theme.StatusWarn
		} else if hasColon && (strings.HasPrefix(valPart, "on") || strings.HasPrefix(valPart, "all trusted")) {
			valStyle = m.theme.StatusOK
		}

		out := make([]string, 0, len(wrapped))
		for i, seg := range wrapped {
			if m.theme.NoColor {
				var styled string
				switch {
				case selected:
					styled = m.theme.Cursor.Render(prefixPlain + seg)
				case warn:
					styled = m.theme.StatusWarn.Render(prefixPlain + seg)
				default:
					styled = m.theme.Text.Render(prefixPlain + seg)
				}
				if i > 0 {
					switch {
					case selected:
						styled = m.theme.Cursor.Render("  " + seg)
					case warn:
						styled = m.theme.StatusWarn.Render("  " + seg)
					default:
						styled = m.theme.Text.Render("  " + seg)
					}
				}
				out = append(out, styled)
				continue
			}

			lead := "  "
			if i == 0 {
				lead = prefixStyled
			}
			lineStyled := ""
			rem := seg
			if i == 0 && labelPrefix != "" && strings.HasPrefix(rem, labelPrefix) {
				lineStyled += labelStyle.Render(labelPrefix)
				rem = strings.TrimPrefix(rem, labelPrefix)
			}
			if actBadgePlain != "" && strings.HasSuffix(rem, actBadgePlain) {
				bodyPart := strings.TrimSuffix(rem, actBadgePlain)
				if strings.HasSuffix(bodyPart, "  ") {
					bodyPart = strings.TrimSuffix(bodyPart, "  ")
					lineStyled += valStyle.Render(bodyPart) + m.theme.KeyBadge.Render("  "+actBadgePlain)
				} else {
					lineStyled += valStyle.Render(bodyPart) + m.theme.KeyBadge.Render(actBadgePlain)
				}
			} else if rem != "" {
				lineStyled += valStyle.Render(rem)
			}
			out = append(out, lead+lineStyled)
		}

		if zone.DefaultManager != nil && m.zonePrefix != "" && maxW >= 24 && len(out) > 0 {
			out[0] = zone.Mark(m.zonePrefix+"ov-"+strconv.Itoa(idx), out[0])
		}
		return out
	}

	var lines []string
	var spans []lineSpan
	appendRow := func(idx int, text string, warn bool) {
		start := len(lines)
		lines = append(lines, renderRow(idx, text, warn)...)
		spans = append(spans, lineSpan{start: start, end: len(lines)})
	}

	// 1. Auto-approve
	effHarness := m.draft.EffectiveHarness()
	yoloStr, yoloDetail := m.overviewAutoApproveState(effHarness)
	appendRow(0, "Auto-approve (--yolo): "+yoloStr+yoloDetail+"  [Enter/y: toggle]", strings.HasPrefix(yoloStr, "on"))

	// 2. Gateway + all available gateways
	effGW := nonEmptyStr(m.draft.EffectiveGateway(), "default")
	gwNames := m.overviewGatewayNames(effGW)
	gwAvail := ""
	if len(gwNames) > 0 {
		gwAvail = " [" + strings.Join(gwNames, ", ") + "]"
	}
	gwState := effGW + " (resumes conversation)"
	if m.draft.ChangeSet.Gateway != "" {
		gwState = effGW + " (staged · " + grantScopeLabel(m.draft.EffectiveScope(), "gateway") + ", resumes conversation)"
	}
	appendRow(1, "Gateway: "+gwState+gwAvail+"  [Enter/g: choose]", false)

	// 3. Harness
	hLine := "Harness: " + nonEmptyStr(effHarness, "unknown")
	if m.draft.ChangeSet.Harness != "" && m.draft.ChangeSet.Harness != m.draft.Baseline.Harness {
		hScope := grantScopeLabel(m.draft.EffectiveScope(), "harness")
		if m.draft.EffectiveTransferMode() == config.HarnessSwitchFresh {
			hLine += " (! starts fresh conversation, staged · " + hScope + ")"
		} else {
			hLine += " (transfers conversation, staged · " + hScope + ")"
		}
	} else {
		hLine += " (resumes conversation)"
	}
	appendRow(2, hLine+"  [Enter/H: switch]", false)

	// 4. .aide.yaml trust status
	untrustedNames, firstSummary := m.overviewUntrustedSummary()
	switch {
	case len(untrustedNames) > 0:
		msg := fmt.Sprintf("Project Trust (.aide.yaml): untrusted (%s)", strings.Join(untrustedNames, ", "))
		if firstSummary != "" {
			msg += " — " + firstSummary
		}
		appendRow(3, msg+"  [Enter/t: review & trust]", true)
	case len(m.draft.TrustApprovals) > 0:
		msg := fmt.Sprintf("Project Trust (.aide.yaml): %d approved (staged · .aide.yaml)  [Enter/t: review]", len(m.draft.TrustApprovals))
		appendRow(3, msg, false)
	default:
		appendRow(3, "Project Trust (.aide.yaml): all trusted / none  [Enter/t: review]", false)
	}

	// 5. Session Env & SOPS Secret Refs (names + store:key only, zero plaintext values)
	envNames := m.overviewEffectiveEnvNames()
	refNames := m.overviewEffectiveSecretRefNames()
	refSummary := "none"
	if len(refNames) > 0 {
		refSummary = strings.Join(refNames, ", ")
	}
	storeDetail := ""
	if len(m.secretStores) > 0 {
		storeDetail = " (" + strings.Join(m.secretStores, ", ") + ")"
	}
	appendRow(4,
		fmt.Sprintf("Session Env (%d) & SOPS (%d stores%s): %s  [Enter/e: manage]", len(envNames), len(m.secretStores), storeDetail, refSummary),
		false,
	)

	return lines, spans
}

func (m RuntimeModel) renderOverviewDetail(maxW int) []string {
	if m.draft == nil {
		return nil
	}

	effHarness := m.draft.EffectiveHarness()
	var line1, line2 string
	switch m.overviewCursor {
	case 0:
		yoloStr, yoloDetail := m.overviewAutoApproveState(effHarness)
		flagInfo := strings.TrimSpace(yoloDetail)
		if flagInfo == "" {
			flagInfo = "(no bypass flag configured)"
		}
		line1 = fmt.Sprintf("Auto-approve: %s %s", yoloStr, flagInfo)
		line2 = "Toggles harness auto-approve flag on restart (y or Enter)."
	case 1:
		effGW := nonEmptyStr(m.draft.EffectiveGateway(), "default")
		gwNames := m.overviewGatewayNames(effGW)
		avail := "default, none"
		if len(gwNames) > 0 {
			avail = strings.Join(gwNames, ", ")
		}
		line1 = fmt.Sprintf("Active gateway: %s  (available: %s)", effGW, avail)
		line2 = "Gateway switches preserve conversation continuity on restart."
	case 2:
		availHarnesses := m.overviewAvailableHarnesses()
		avail := "none"
		if len(availHarnesses) > 0 {
			avail = strings.Join(availHarnesses, ", ")
		}
		line1 = fmt.Sprintf("Active harness: %s  (available: %s)", nonEmptyStr(effHarness, "unknown"), avail)
		if m.draft.EffectiveTransferMode() == config.HarnessSwitchFresh {
			line2 = "Switching harness starts a fresh conversation (toggle Transfer/Fresh in Harness)."
		} else {
			line2 = "Switching harness transfers conversation via handoff (toggle Transfer/Fresh in Harness)."
		}
	case 3:
		untrustedNames, firstSummary := m.overviewUntrustedSummary()
		if len(untrustedNames) > 0 {
			line1 = fmt.Sprintf("Untrusted .aide.yaml: %s", strings.Join(untrustedNames, ", "))
			line2 = nonEmptyStr(firstSummary, "Press t or Enter to review and approve overrides.")
		} else {
			line1 = "Project trust: all .aide.yaml files trusted (or none present)."
			line2 = "Press t or Enter to inspect project .aide.yaml layers."
		}
	case 4:
		stores := "none"
		if len(m.secretStores) > 0 {
			stores = strings.Join(m.secretStores, ", ")
		}
		envNames := m.overviewEffectiveEnvNames()
		refNames := m.overviewEffectiveSecretRefNames()
		refSummary := "none"
		if len(refNames) > 0 {
			refSummary = strings.Join(refNames, ", ")
		}
		envSummary := "none"
		if len(envNames) > 0 {
			envSummary = strings.Join(envNames, ", ")
		}
		line1 = fmt.Sprintf("SOPS stores: %s  |  Refs: %s", stores, refSummary)
		line2 = fmt.Sprintf("Exposed env (%d): %s", len(envNames), envSummary)
	}

	return renderWrappedDetailBox(m.theme, "", line1, line2, maxW)
}

func (m RuntimeModel) overviewAutoApproveState(effHarness string) (state, detail string) {
	state = "off"
	if m.draft.ChangeSet.AutoApprove != nil {
		scope := grantScopeLabel(m.draft.EffectiveScope(), "auto-approve")
		if *m.draft.ChangeSet.AutoApprove {
			state = "on (staged · " + scope + ")"
		} else {
			state = "off (staged · " + scope + ")"
		}
	} else if m.draft.Inspect != nil && m.draft.Inspect.Effective.AutoApprove {
		state = "on"
	}
	if d, ok := harness.Lookup(effHarness); ok {
		if !d.YoloSupported {
			detail = " (unsupported by " + d.Name + ")"
		} else if d.YoloFlag != "" {
			detail = " (" + d.YoloFlag + ")"
		}
	}
	return state, detail
}

func (m RuntimeModel) overviewGatewayNames(effGW string) []string {
	var gwNames []string
	if m.draft.Inspect != nil {
		for _, gw := range m.draft.Inspect.Available.Gateways {
			tag := gw.Name
			if gw.Name == effGW {
				tag += "*"
			}
			gwNames = append(gwNames, tag)
		}
	}
	return gwNames
}

func (m RuntimeModel) overviewAvailableHarnesses() []string {
	var names []string
	if m.draft.Inspect != nil && len(m.draft.Inspect.Available.Harnesses) > 0 {
		names = slices.Clone(m.draft.Inspect.Available.Harnesses)
	} else {
		for _, d := range harness.All() {
			if d.Launchable() {
				names = append(names, d.Name)
			}
		}
	}
	slices.Sort(names)
	return names
}

func (m RuntimeModel) overviewUntrustedSummary() (names []string, firstSummary string) {
	for _, rev := range m.trustReviews {
		if rev.Status != "trusted" {
			if !isTrustApprovalStaged(m.draft.TrustApprovals, rev.Path, m.draft.HomeDir) {
				names = append(names, tui.SanitizeText(homepath.Tilde(rev.Path, m.draft.HomeDir)))
				if firstSummary == "" && rev.Summary != "" {
					firstSummary = tui.SanitizeText(rev.Summary)
				}
			}
		}
	}
	return names, firstSummary
}

func (m RuntimeModel) overviewEffectiveEnvNames() []string {
	envSet := make(map[string]bool)
	if m.draft.Inspect != nil {
		for _, k := range m.draft.Inspect.Effective.EnvNames {
			envSet[k] = true
		}
	} else {
		for k := range m.draft.Baseline.SessionEnv {
			envSet[k] = true
		}
	}
	for _, k := range m.draft.ChangeSet.UnsetSessionEnv {
		delete(envSet, k)
	}
	for k := range m.draft.ChangeSet.SessionEnv {
		envSet[k] = true
	}
	return slices.Sorted(maps.Keys(envSet))
}

func (m RuntimeModel) overviewEffectiveSecretRefNames() []string {
	refSet := make(map[string]bool)
	if m.draft.Inspect != nil {
		for _, k := range m.draft.Inspect.Effective.SecretRefNames {
			refSet[k] = true
		}
	} else {
		for k := range m.draft.Baseline.SessionSecretRefs {
			refSet[k] = true
		}
	}
	for _, k := range m.draft.ChangeSet.UnsetSecretRefs {
		delete(refSet, k)
	}
	for k := range m.draft.ChangeSet.SessionSecretRefs {
		refSet[k] = true
	}
	return slices.Sorted(maps.Keys(refSet))
}

func (m RuntimeModel) trustListRows(maxW, bodyBudget int) int {
	if len(m.trustReviews) == 0 {
		return 1
	}
	contentRows := m.trustList.renderedLineCount(maxW)
	maxRows := max(min(bodyBudget/3, 5), 1)
	if bodyBudget >= 7 {
		maxRows = max(maxRows, 3)
	}
	if bodyBudget > 4 {
		maxRows = min(maxRows, bodyBudget-4)
	}
	return min(max(contentRows, 1), maxRows)
}

func (m RuntimeModel) trustCardViewportStats() (vis, maxOff int) {
	w, h := resolveRenderDimensions(m.lastBodySize, true, 76, 15)
	listRows := m.trustListRows(w, h)
	cardH := max(h-listRows, 1)
	if h >= 6 {
		cardH = max(cardH-1, 1)
	}
	headLines, _, contentLines, actionLines := m.buildSelectedTrustCardParts(w)
	if len(contentLines) == 0 {
		return 1, 0
	}
	vis = max(cardH-len(headLines)-len(actionLines)-1, 1)
	return vis, max(len(contentLines)-vis, 0)
}

func (m RuntimeModel) trustCardPageStep() int {
	vis, _ := m.trustCardViewportStats()
	if vis <= 1 {
		return 1
	}
	return min(max(vis-1, 1), 3)
}

func (m *RuntimeModel) scrollTrustCard(delta int) {
	_, maxOff := m.trustCardViewportStats()
	m.trustCardOffset = min(max(m.trustCardOffset+delta, 0), maxOff)
}

func (m RuntimeModel) renderSelectedTrustCardWithScroll(maxW, availH int) ([]string, string) {
	if availH <= 0 {
		return nil, ""
	}
	headLines, titleLine, contentLines, actionLines := m.buildSelectedTrustCardParts(maxW)
	if len(headLines) == 0 && len(contentLines) == 0 {
		var out []string
		for _, ml := range wrapStringClean("No .aide.yaml files found in this project.", maxW) {
			out = append(out, m.theme.Muted.Render(ml))
		}
		return out, ""
	}

	var out []string
	out = append(out, headLines...)
	if len(contentLines) > 0 {
		rem := availH - len(out) - len(actionLines) - 1
		if rem >= 1 {
			ind := ""
			if len(contentLines) > rem {
				off := min(max(m.trustCardOffset, 0), len(contentLines)-rem)
				end := min(off+rem, len(contentLines))
				ind = tui.FormatScrollBadge(off, end-off, len(contentLines))
				out = append(out, titleLine)
				out = append(out, contentLines[off:end]...)
				if len(actionLines) > 0 {
					out = append(out, actionLines...)
				}
				return out, ind
			}
			out = append(out, titleLine)
			out = append(out, contentLines...)
		}
	}
	out = append(out, actionLines...)
	if len(out) > availH {
		out = out[:availH]
	}
	return out, ""
}

func (m RuntimeModel) buildSelectedTrustCardParts(maxW int) (headLines []string, titleLine string, contentLines []string, actionLines []string) {
	sel, ok := m.trustList.SelectedItem()
	if !ok {
		return nil, "", nil, nil
	}
	for _, rev := range m.trustReviews {
		if rev.Path != sel.ID {
			continue
		}
		approved := false
		if m.draft != nil {
			approved = isTrustApprovalStaged(m.draft.TrustApprovals, rev.Path, m.draft.HomeDir)
		}

		gutter := ""
		textW := maxW
		if !m.theme.NoColor && maxW >= 6 {
			gutter = m.theme.StatusInfo.Render("▎ ")
			textW = max(maxW-2, 1)
		}

		var statusText string
		statusStyle := m.theme.StatusWarn
		switch {
		case approved:
			statusText = "Status: Approved (staged — will trust on Apply & Restart)."
			statusStyle = m.theme.StatusOK
		case rev.Status == "trusted":
			statusText = "Status: Trusted — overrides in this .aide.yaml are active."
			statusStyle = m.theme.StatusOK
		case rev.Status == "denied":
			statusText = "Why untrusted: Explicitly denied — ignored until approved."
			statusStyle = m.theme.StatusErr
		default:
			statusText = "Why untrusted: Not approved yet or modified — ignored until approved."
		}
		for _, wl := range wrapStringClean(statusText, textW) {
			headLines = append(headLines, gutter+statusStyle.Render(wl))
		}

		if rev.Summary != "" {
			summaryText := tui.SanitizeText(rev.Summary)
			low := strings.ToLower(summaryText)
			if !strings.HasPrefix(low, "requests:") && !strings.HasPrefix(low, "wants:") {
				summaryText = "Requests: " + summaryText
			}
			for _, wl := range wrapStringClean(summaryText, textW) {
				headLines = append(headLines, gutter+m.theme.Text.Render(wl))
			}
		}

		if rev.Status != "trusted" {
			prompt := "[ Space / Enter / t: Approve & Trust .aide.yaml ]"
			if approved {
				prompt = "[ Space / Enter / t: Unstage Trust Approval ]"
			}
			for i, pl := range wrapStringClean(prompt, maxW) {
				line := m.theme.KeyBadge.Render(pl)
				if i == 0 && zone.DefaultManager != nil && m.zonePrefix != "" && maxW >= 24 {
					line = zone.Mark(m.zonePrefix+"trust-approve", line)
				}
				actionLines = append(actionLines, line)
			}
		}

		rawContent := rev.DiffLines
		if len(rawContent) == 0 && len(rev.RawBytes) > 0 {
			rawContent = nonEmptyTrustLines(string(rev.RawBytes))
		}
		if len(rawContent) > 0 {
			titleLine = m.theme.Title.Render("File contents:")
			for _, raw := range rawContent {
				for _, cl := range tui.WrapPreservingIndent("  "+raw, maxW) {
					contentLines = append(contentLines, m.theme.Muted.Render(cl))
				}
			}
		}
		return headLines, titleLine, contentLines, actionLines
	}
	return nil, "", nil, nil
}

func (m RuntimeModel) buildGatewayItems() []tui.ListItem {
	if m.draft == nil {
		return nil
	}
	eff := m.draft.EffectiveGateway()
	var items []tui.ListItem
	hasDefaultNamed := false
	if m.draft.Inspect != nil {
		for _, gw := range m.draft.Inspect.Available.Gateways {
			if gw.Name == "default" {
				hasDefaultNamed = true
				break
			}
		}
	}
	if !hasDefaultNamed {
		items = append(items, tui.ListItem{
			ID:          "",
			Title:       "default",
			Badge:       "profile",
			Description: "direct / profile default (resumes conversation)",
			Selected:    eff == "" || eff == "default",
			Checkable:   true,
		})
	}
	gwScope := grantScopeLabel(m.draft.EffectiveScope(), "gateway")
	noneBadge := ""
	if m.draft.ChangeSet.Gateway == "none" {
		noneBadge = "staged] [" + gwScope
	}
	items = append(items, tui.ListItem{
		ID:          "none",
		Title:       "none",
		Badge:       noneBadge,
		Description: "native login (no gateway)",
		Selected:    eff == "none",
		Checkable:   true,
	})
	if m.draft.Inspect != nil {
		for _, gw := range m.draft.Inspect.Available.Gateways {
			badge := gw.Kind
			if gw.Store != "" && gw.Key != "" {
				badge = joinBadge(badge, gw.Store+":"+gw.Key)
			}
			if gw.Name == m.draft.ChangeSet.Gateway {
				stagedStr := "staged] [" + gwScope
				if badge != "" {
					badge += "] [" + stagedStr
				} else {
					badge = stagedStr
				}
			}
			desc := gw.URL
			if len(gw.Harnesses) > 0 {
				desc = joinBadge(desc, "["+strings.Join(gw.Harnesses, ",")+"]")
			}
			items = append(items, tui.ListItem{
				ID:          gw.Name,
				Title:       gw.Name,
				Description: desc,
				Badge:       badge,
				Selected:    eff == gw.Name,
				Checkable:   true,
			})
		}
	}
	return items
}

func (m RuntimeModel) buildHarnessItems() []tui.ListItem {
	if m.draft == nil {
		return nil
	}
	eff := m.draft.EffectiveHarness()
	var names []string
	if m.draft.Inspect != nil && len(m.draft.Inspect.Available.Harnesses) > 0 {
		names = slices.Clone(m.draft.Inspect.Available.Harnesses)
	} else {
		for _, d := range harness.All() {
			if d.Launchable() {
				names = append(names, d.Name)
			}
		}
	}
	slices.Sort(names)

	hScope := grantScopeLabel(m.draft.EffectiveScope(), "harness")
	items := make([]tui.ListItem, 0, len(names))
	for _, name := range names {
		badge := ""
		switch name {
		case m.draft.Baseline.Harness:
			badge = "current"
		case eff:
			if m.draft.EffectiveTransferMode() == config.HarnessSwitchFresh {
				badge = "staged (fresh)] [" + hScope
			} else {
				badge = "staged (transfer)] [" + hScope
			}
		}
		desc := ""
		if d, ok := harness.Lookup(name); ok {
			var parts []string
			reach := string(d.Reach)
			if reach == "" {
				reach = "none"
			}
			parts = append(parts, "reach: "+reach)
			if d.YoloSupported && d.YoloFlag != "" {
				parts = append(parts, "yolo: "+d.YoloFlag)
			}
			desc = strings.Join(parts, " • ")
		}
		items = append(items, tui.ListItem{
			ID:          name,
			Title:       name,
			Description: desc,
			Badge:       badge,
			Selected:    name == eff,
			Checkable:   true,
		})
	}
	return items
}

func (m RuntimeModel) renderInspectorLines(title, line1, line2 string, maxW int) []string {
	return renderWrappedDetailBox(m.theme, title, line1, line2, maxW)
}

func (m RuntimeModel) renderSelectedGatewayDesc(maxW int) []string {
	sel, ok := m.gwList.SelectedItem()
	if !ok {
		return nil
	}
	switch sel.ID {
	case "":
		return m.renderInspectorLines(
			"default [profile]",
			"Uses the active profile's configured default gateway route",
			"Conversation continuity is preserved on restart (Space or Enter to select).",
			maxW,
		)
	case "none":
		return m.renderInspectorLines(
			"none",
			"Direct native login (bypasses proxy/gateway routing)",
			"Conversation continuity is preserved on restart (Space or Enter to select).",
			maxW,
		)
	default:
		if m.draft != nil && m.draft.Inspect != nil {
			for _, gw := range m.draft.Inspect.Available.Gateways {
				if gw.Name == sel.ID {
					harnesses := "all harnesses"
					if len(gw.Harnesses) > 0 {
						harnesses = strings.Join(gw.Harnesses, ", ")
					}
					auth := nonEmptyStr(gw.Kind, "custom")
					if gw.Store != "" && gw.Key != "" {
						auth += " (" + gw.Store + ":" + gw.Key + ")"
					}
					return m.renderInspectorLines(
						gw.Name,
						fmt.Sprintf("%s  •  auth: %s", nonEmptyStr(gw.URL, "(default URL)"), auth),
						fmt.Sprintf("Compatible harnesses: %s  (resumes conversation on restart)", harnesses),
						maxW,
					)
				}
			}
		}
		return m.renderInspectorLines(sel.Title, sel.Description, "Gateway switch preserves conversation continuity on restart.", maxW)
	}
}

func (m RuntimeModel) renderSelectedHarnessDesc(maxW int) []string {
	sel, ok := m.harnessList.SelectedItem()
	if !ok {
		return nil
	}
	line1 := sel.Description
	if line1 == "" {
		line1 = "AI coding harness"
	}
	detail := transferDetailForHarness(sel.ID)
	line2 := "Transfers conversation on restart — press t to toggle Fresh."
	if detail != "" {
		line2 = strings.ToUpper(detail[:1]) + detail[1:] + " — press t to toggle Fresh."
	}
	if m.draft != nil {
		if sel.ID == m.draft.Baseline.Harness {
			line2 = "Currently running harness — conversation continuity is preserved."
		} else if m.draft.EffectiveTransferMode() == config.HarnessSwitchFresh {
			line2 = "Starts a fresh conversation on restart — press t to toggle Transfer."
		}
	}
	return m.renderInspectorLines(sel.Title, line1, line2, maxW)
}

func (m RuntimeModel) renderSelectedEnvDesc(maxW int) []string {
	sel, ok := m.envList.SelectedItem()
	if !ok {
		return nil
	}
	line1 := "Session environment variable or SOPS secret reference"
	line2 := "Keys: a:add KEY=VAL  •  k:SOPS ref  •  x:unset"
	if meta, mok := sel.Meta.(envItemMeta); mok {
		switch {
		case meta.isDiscoveredSOPS:
			line1 = fmt.Sprintf("SOPS secret %s:%s -> injects $%s into session", meta.store, meta.key, meta.envName)
			line2 = "Keys: Space:toggle SOPS  •  a:add KEY=VAL  •  k:SOPS ref  •  x:unset"
		case meta.isRef:
			line1 = fmt.Sprintf("SOPS secret reference injecting $%s into session", meta.name)
		case meta.staged:
			line1 = fmt.Sprintf("Staged session environment variable override ($%s)", meta.name)
		default:
			line1 = fmt.Sprintf("Exposed baseline environment variable ($%s)", meta.name)
		}
	}
	return m.renderInspectorLines(sel.Title, line1, line2, maxW)
}

func (m RuntimeModel) buildTrustItems() []tui.ListItem {
	homeDir := ""
	if m.draft != nil {
		homeDir = m.draft.HomeDir
	}
	items := make([]tui.ListItem, 0, len(m.trustReviews))
	for _, rev := range m.trustReviews {
		approved := false
		if m.draft != nil {
			approved = isTrustApprovalStaged(m.draft.TrustApprovals, rev.Path, m.draft.HomeDir)
		}
		badge := "UNTRUSTED"
		switch {
		case approved:
			badge = "APPROVED (staged)] [.aide.yaml"
		case rev.Status == "trusted":
			badge = "TRUSTED"
		case rev.Status == "denied":
			badge = "DENIED"
		}
		items = append(items, tui.ListItem{
			ID:          rev.Path,
			Title:       tui.SanitizeText(homepath.Tilde(rev.Path, homeDir)),
			Description: tui.SanitizeText(rev.Summary),
			Badge:       badge,
			Selected:    approved || rev.Status == "trusted",
			Checkable:   rev.Status != "trusted",
		})
	}
	return items
}

func (m RuntimeModel) buildEnvItems() []tui.ListItem {
	if m.draft == nil {
		return nil
	}
	var items []tui.ListItem
	var baseEnv []string
	var baseRefs []string
	if m.draft.Inspect != nil {
		baseEnv = m.draft.Inspect.Effective.EnvNames
		baseRefs = m.draft.Inspect.Effective.SecretRefNames
	} else {
		baseEnv = slices.Sorted(maps.Keys(m.draft.Baseline.SessionEnv))
		baseRefs = slices.Sorted(maps.Keys(m.draft.Baseline.SessionSecretRefs))
	}
	for _, k := range baseEnv {
		if slices.Contains(m.draft.ChangeSet.UnsetSessionEnv, k) {
			continue
		}
		if _, overridden := m.draft.ChangeSet.SessionEnv[k]; overridden {
			continue
		}
		items = append(items, tui.ListItem{
			ID:    "env:" + k,
			Title: k,
			Badge: "exposed",
			Meta:  envItemMeta{name: k},
		})
	}
	envScope := grantScopeLabel(m.draft.EffectiveScope(), "env")
	secScope := grantScopeLabel(m.draft.EffectiveScope(), "secret")
	for _, k := range slices.Sorted(maps.Keys(m.draft.ChangeSet.SessionEnv)) {
		items = append(items, tui.ListItem{
			ID:    "env:" + k,
			Title: fmt.Sprintf("%s=%s", k, m.draft.ChangeSet.SessionEnv[k]),
			Badge: "staged] [" + envScope,
			Meta:  envItemMeta{name: k, staged: true},
		})
	}

	// Track which env vars are handled in place by discovered SOPS entries.
	discoveredByEnv := make(map[string]discoveredSecret, len(m.discoveredSecrets))
	for _, ds := range m.discoveredSecrets {
		envName := defaultSecretEnvName(ds.key)
		if _, exists := discoveredByEnv[envName]; !exists {
			discoveredByEnv[envName] = ds
		}
	}

	for _, k := range baseRefs {
		if slices.Contains(m.draft.ChangeSet.UnsetSecretRefs, k) {
			continue
		}
		if _, overridden := m.draft.ChangeSet.SessionSecretRefs[k]; overridden {
			continue
		}
		items = append(items, tui.ListItem{
			ID:    "ref:" + k,
			Title: k,
			Badge: "SOPS ref",
			Meta:  envItemMeta{name: k, isRef: true},
		})
	}
	for _, k := range slices.Sorted(maps.Keys(m.draft.ChangeSet.SessionSecretRefs)) {
		ref := m.draft.ChangeSet.SessionSecretRefs[k]
		if ds, ok := discoveredByEnv[k]; ok && ds.store == ref.Store && ds.key == ref.Key {
			// Rendered in place inside the checkable discovered SOPS list below.
			continue
		}
		items = append(items, tui.ListItem{
			ID:    "ref:" + k,
			Title: fmt.Sprintf("%s -> %s:%s", k, ref.Store, ref.Key),
			Badge: "SOPS ref staged] [" + secScope,
			Meta:  envItemMeta{name: k, isRef: true, staged: true},
		})
	}
	for _, ds := range m.discoveredSecrets {
		envName := defaultSecretEnvName(ds.key)
		ref, staged := m.draft.ChangeSet.SessionSecretRefs[envName]
		isStaged := staged && ref.Store == ds.store && ref.Key == ds.key
		isBase := slices.Contains(baseRefs, envName) && !slices.Contains(m.draft.ChangeSet.UnsetSecretRefs, envName)
		badge := "SOPS"
		if isStaged {
			badge = "SOPS staged] [" + secScope
		} else if isBase {
			badge = "SOPS active"
		}
		items = append(items, tui.ListItem{
			ID:        fmt.Sprintf("sops:%s:%s", ds.store, ds.key),
			Title:     fmt.Sprintf("%s:%s -> %s", ds.store, ds.key, envName),
			Badge:     badge,
			Selected:  isStaged || isBase,
			Checkable: true,
			Meta: envItemMeta{
				name:             envName,
				isRef:            true,
				staged:           isStaged,
				isDiscoveredSOPS: true,
				store:            ds.store,
				key:              ds.key,
				envName:          envName,
			},
		})
	}
	return items
}

func defaultSecretEnvName(key string) string {
	return strings.ToUpper(strings.ReplaceAll(key, "-", "_"))
}

// Verify that config.ValidNetworkModes is referenced cleanly when needed.
var _ = config.ValidNetworkModes
var _ = sessionctl.SchemaVersion
