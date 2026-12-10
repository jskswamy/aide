package dashboard

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"time"

	"charm.land/bubbles/v2/textinput"
	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"
	"filippo.io/age/plugin"
	"github.com/jskswamy/aide/internal/config"
	"github.com/jskswamy/aide/internal/fsutil"
	"github.com/jskswamy/aide/internal/gatewaypreset"
	"github.com/jskswamy/aide/internal/harness"
	"github.com/jskswamy/aide/internal/homepath"
	"github.com/jskswamy/aide/internal/secrets"
	"github.com/jskswamy/aide/internal/tui"
	"github.com/jskswamy/aide/internal/tui/yubikey"
	zone "github.com/lrstanley/bubblezone/v2"
)

type onboardApplyRun struct {
	sess    *yubikey.Session
	summary string
}

type setupStep int

const (
	setupStepAgent setupStep = iota
	setupStepKeys
	setupStepReview
	setupStepDone
)

type setupInputKind int

const (
	setupInputNone setupInputKind = iota
	setupInputRecipient
	setupInputProviderPicker
	setupInputSwitch
	setupInputCustomGW
	setupInputSecret
)

// setupModal implements the 3-step First-Run Setup floating modal:
//  1. Choose AI Agent
//  2. Protect API Keys (+ optional AI Provider & Key)
//  3. Review & Confirm (enforcing overwrite guard unless ForceOverwrite is enabled)
type setupModal struct {
	state *dashboardState
	deps  Deps
	theme tui.Theme

	step            setupStep
	ageLoaded       bool
	ageIdentity     *secrets.AgeIdentity
	recipients      []secrets.AgeRecipient
	selectedRecip   string
	ageList         tui.FilterList
	detectedAgents  []string
	selectedHarness string
	harnessList     tui.FilterList

	gwList        tui.FilterList
	gwName        string
	gwPreset      string
	gwURL         string
	gwRegion      string
	gwProject     string
	gwStore       string
	gwKey         string
	gwSecretValue []byte
	gwConfigured  bool

	forceOverwrite bool
	applying       bool
	ykVisible      bool
	ykModal        yubikey.Modal
	applyResult    string
	errMsg         string
	infoMsg        string

	inputKind   setupInputKind
	kvInput     tui.KeyValueInput
	secretInput textinput.Model
	diffView    tui.DiffView

	zonePrefix string
	width      int
	height     int
}

func newSetupModal(state *dashboardState, deps Deps, theme tui.Theme, forceOverwrite bool) setupModal {
	if deps.DiscoverAgeKey == nil {
		deps.DiscoverAgeKey = secrets.DiscoverAgeKey
	}
	if deps.DiscoverRecipients == nil {
		deps.DiscoverRecipients = secrets.DiscoverRecipients
	}
	if deps.DiscoverYubiKey == nil {
		deps.DiscoverYubiKey = secrets.DiscoverYubiKeyRecipients
	}
	if deps.GenerateAgeKey == nil {
		deps.GenerateAgeKey = secrets.GenerateDefaultAgeKey
	}
	if deps.ScanAgents == nil {
		deps.ScanAgents = defaultScanAgents
	}
	if deps.PrepareSecretKeys == nil {
		deps.PrepareSecretKeys = secrets.PrepareKeysWithUI
	}

	si := textinput.New()
	si.EchoMode = textinput.EchoPassword
	si.EchoCharacter = '*'
	si.Prompt = "API Key: "
	si.Placeholder = "sk-..."
	theme.ApplyTextInputStyles(&si)

	m := setupModal{
		state:          state,
		deps:           deps,
		theme:          theme,
		ageList:        tui.NewFilterList(theme, nil),
		harnessList:    tui.NewFilterList(theme, nil),
		gwList:         tui.NewFilterList(theme, nil),
		kvInput:        tui.NewKeyValueInput(theme),
		secretInput:    si,
		diffView:       tui.NewDiffView(theme, nil),
		ykModal:        yubikey.NewModal(theme, "Applying First-Run Setup", "Encrypting secrets & writing configuration..."),
		forceOverwrite: forceOverwrite,
		gwStore:        "default",
		zonePrefix:     "setup-",
		width:          76,
		height:         22,
	}
	m.kvInput.HideHints = true
	m.ageList.EmptyText = "(no vault keys found yet; press g to generate or e to enter age1...)"
	m.harnessList.EmptyText = "(no launchable agents)"
	m.gwList.EmptyText = "(no provider presets)"
	m.populateHarnesses()
	m.populateGateways()
	m.refreshDiff()
	return m
}

func defaultScanAgents() []string {
	var found []string
	for _, d := range harness.All() {
		if !d.Launchable() {
			continue
		}
		bin := d.Binary
		if bin == "" {
			bin = d.Name
		}
		if _, err := exec.LookPath(bin); err == nil {
			found = append(found, d.Name)
		}
	}
	sort.Strings(found)
	return found
}

// Init asynchronously discovers vault keys, recipients, and YubiKeys.
func (m setupModal) Init() tea.Cmd {
	discoverID := m.deps.DiscoverAgeKey
	discoverRecips := m.deps.DiscoverRecipients
	discoverYK := m.deps.DiscoverYubiKey
	return func() tea.Msg {
		id, _ := discoverID()
		recips, err := combineRecipients(discoverRecips, discoverYK)
		return onboardAgeLoadedMsg{
			identity:   id,
			recipients: recips,
			err:        err,
		}
	}
}

func (m *setupModal) SetSize(w, h int) {
	m.width = max(w, 16)
	m.height = max(h, 8)
	_, _, innerW, innerH, _, _ := setupModalFrameDims(m.width, m.height)
	listH := max(innerH-8, 3)
	m.harnessList.SetSize(innerW, listH)
	m.ageList.SetSize(innerW, max(min(listH-3, 6), 2))
	m.gwList.SetSize(innerW, listH)
	m.diffView.SetSize(innerW, listH)
	m.kvInput.SetWidth(innerW)
	m.secretInput.SetWidth(max(innerW-12, 12))
	m.ykModal.SetSize(m.width, m.height)
}

func (m setupModal) IsCapturingInput() bool {
	if m.inputKind != setupInputNone || m.kvInput.IsCapturing() {
		return true
	}
	switch m.step {
	case setupStepAgent:
		return m.harnessList.IsFiltering()
	case setupStepKeys:
		return m.ageList.IsFiltering()
	case setupStepReview, setupStepDone:
		return false
	default:
		return false
	}
}

func (m *setupModal) clearSecretValue() {
	clear(m.gwSecretValue)
	m.gwSecretValue = nil
}

func (m *setupModal) cancelInput() {
	if m.inputKind == setupInputSecret {
		m.clearSecretValue()
	}
	m.inputKind = setupInputNone
	m.kvInput.Blur()
	m.kvInput.Validate = nil
	m.secretInput.Blur()
	m.secretInput.SetValue("")
}

func (m *setupModal) resetForOpen(forceOverwrite bool) {
	m.step = setupStepAgent
	m.errMsg = ""
	m.infoMsg = ""
	m.applyResult = ""
	m.cancelInput()
	m.forceOverwrite = forceOverwrite
	m.refreshDiff()
}

// HandleEsc clears sub-inputs or filters first; returns (closed, handled).
func (m *setupModal) HandleEsc() bool {
	if m.inputKind == setupInputProviderPicker && m.gwList.IsFiltering() {
		m.gwList.ClearFilter()
		return true
	}
	if m.inputKind != setupInputNone {
		m.cancelInput()
		return true
	}
	if m.step == setupStepAgent && (m.harnessList.IsFiltering() || m.harnessList.FilterValue() != "") {
		m.harnessList.ClearFilter()
		return true
	}
	if m.step == setupStepKeys && (m.ageList.IsFiltering() || m.ageList.FilterValue() != "") {
		m.ageList.ClearFilter()
		return true
	}
	return false
}

// Update processes setup messages and returns (updated, shouldCloseModal, cmd).
func (m setupModal) Update(msg tea.Msg) (setupModal, bool, tea.Cmd) {
	switch msg := msg.(type) {
	case onboardAgeLoadedMsg:
		m.ageLoaded = true
		m.ageIdentity = msg.identity
		m.recipients = msg.recipients
		if msg.err != nil {
			m.errMsg = msg.err.Error()
		}
		m.populateRecipients()
		return m, false, nil

	case yubikey.PromptMsg:
		if m.state == nil || m.state.onboardRun == nil || msg.Session != m.state.onboardRun.sess {
			return m, false, nil
		}
		m.ykVisible = true
		cmd := m.ykModal.HandlePrompt(msg.Prompt)
		return m, false, tea.Batch(cmd, msg.Session.WaitCmd())

	case yubikey.EventMsg:
		if m.state == nil || m.state.onboardRun == nil || msg.Session != m.state.onboardRun.sess {
			return m, false, nil
		}
		m.ykVisible = true
		m.ykModal.HandleEvent(msg.Event)
		return m, false, msg.Session.WaitCmd()

	case yubikey.DoneMsg:
		if m.state == nil || m.state.onboardRun == nil || msg.Session != m.state.onboardRun.sess {
			return m, false, nil
		}
		summary := m.state.onboardRun.summary
		m.state.onboardRun = nil
		m.ykVisible = false
		m.ykModal.Reset()
		err := msg.Err
		if errors.Is(err, yubikey.ErrCancelled) {
			err = errors.New("setup cancelled by user")
		}
		return m, false, func() tea.Msg {
			return onboardAppliedMsg{summary: summary, err: err}
		}

	case onboardAppliedMsg:
		m.applying = false
		m.ykVisible = false
		m.ykModal.Reset()
		m.clearSecretValue()
		if msg.err != nil {
			m.errMsg = msg.err.Error()
			return m, false, nil
		}
		m.errMsg = ""
		m.applyResult = msg.summary
		m.step = setupStepDone
		return m, false, nil
	}

	if m.inputKind == setupInputSecret {
		next, cmd := m.updateSecretInput(msg)
		return next, false, cmd
	}
	if m.inputKind == setupInputProviderPicker {
		return m.updateProviderPicker(msg)
	}
	if m.inputKind != setupInputNone {
		next, cmd := m.updateKVInput(msg)
		return next, false, cmd
	}

	if m.applying {
		if m.ykVisible && m.state != nil && m.state.onboardRun != nil {
			var cmd tea.Cmd
			m.ykModal, cmd = m.ykModal.Update(msg, m.state.onboardRun.sess)
			return m, false, cmd
		}
		return m, false, nil
	}

	if mm, isMouse := msg.(tea.MouseMsg); isMouse {
		return m.updateMouse(mm)
	}

	km, ok := msg.(tea.KeyPressMsg)
	if !ok {
		switch m.step {
		case setupStepAgent:
			if m.harnessList.IsFiltering() {
				var cmd tea.Cmd
				m.harnessList, _, cmd = m.harnessList.Update(msg)
				return m, false, cmd
			}
		case setupStepKeys:
			if m.ageList.IsFiltering() {
				var cmd tea.Cmd
				m.ageList, _, cmd = m.ageList.Update(msg)
				return m, false, cmd
			}
		case setupStepReview, setupStepDone:
		}
		return m, false, nil
	}

	if km.String() == "esc" {
		if m.HandleEsc() {
			return m, false, nil
		}
		m.cancelInput()
		m.clearSecretValue()
		return m, true, nil
	}

	switch m.step {
	case setupStepAgent:
		return m.updateStepAgent(km)
	case setupStepKeys:
		return m.updateStepKeys(km)
	case setupStepReview:
		return m.updateStepReview(km)
	case setupStepDone:
		switch km.String() {
		case "enter", "q":
			return m, true, nil
		case "r":
			m.resetForOpen(m.forceOverwrite)
			return m, false, nil
		}
		return m, false, nil
	default:
		return m, false, nil
	}
}

func (m setupModal) updateMouse(mm tea.MouseMsg) (setupModal, bool, tea.Cmd) {
	if mc, ok := mm.(tea.MouseClickMsg); ok && mc.Button == tea.MouseLeft && zone.DefaultManager != nil {
		if zone.Get(m.zonePrefix + "skip").InBounds(mm) {
			m.cancelInput()
			m.clearSecretValue()
			return m, true, nil
		}
	}
	switch m.step {
	case setupStepAgent:
		var toggled *tui.ListItem
		var cmd tea.Cmd
		m.harnessList, toggled, cmd = m.harnessList.Update(mm)
		if toggled != nil && toggled.ID != "" {
			m.selectedHarness = toggled.ID
			m.step = setupStepKeys
			m.refreshDiff()
		}
		return m, false, cmd
	case setupStepKeys:
		var toggled *tui.ListItem
		var cmd tea.Cmd
		m.ageList, toggled, cmd = m.ageList.Update(mm)
		if toggled != nil && toggled.ID != "" {
			m.selectedRecip = toggled.ID
			m.populateRecipients()
		}
		return m, false, cmd
	case setupStepReview:
		var cmd tea.Cmd
		m.diffView, cmd = m.diffView.Update(mm)
		return m, false, cmd
	case setupStepDone:
	}
	return m, false, nil
}

func (m setupModal) updateStepAgent(km tea.KeyPressMsg) (setupModal, bool, tea.Cmd) {
	if !m.harnessList.IsFiltering() {
		switch km.String() {
		case "enter", "n":
			if it, ok := m.harnessList.SelectedItem(); ok && it.ID != "" {
				m.selectedHarness = it.ID
			}
			m.errMsg = ""
			m.step = setupStepKeys
			m.refreshDiff()
			return m, false, nil
		case "S":
			m.cancelInput()
			m.clearSecretValue()
			return m, true, nil
		}
	}
	var toggled *tui.ListItem
	var cmd tea.Cmd
	m.harnessList, toggled, cmd = m.harnessList.Update(km)
	if toggled != nil && toggled.ID != "" {
		m.selectedHarness = toggled.ID
		m.step = setupStepKeys
		m.refreshDiff()
	}
	return m, false, cmd
}

func (m setupModal) updateStepKeys(km tea.KeyPressMsg) (setupModal, bool, tea.Cmd) {
	if !m.ageList.IsFiltering() {
		switch km.String() {
		case "b":
			m.errMsg = ""
			m.step = setupStepAgent
			return m, false, nil
		case "S":
			m.cancelInput()
			m.clearSecretValue()
			return m, true, nil
		case "g":
			rec, err := m.deps.GenerateAgeKey("")
			if err != nil {
				m.errMsg = err.Error()
				return m, false, nil
			}
			m.recipients = append([]secrets.AgeRecipient{rec}, m.recipients...)
			m.selectedRecip = rec.PublicKey
			m.populateRecipients()
			m.errMsg = ""
			m.infoMsg = "Generated Local Vault Key: " + abbreviateRecipient(rec.PublicKey)
			return m, false, nil
		case "e", "K":
			m.inputKind = setupInputRecipient
			m.kvInput.Validate = func(_, v string) error {
				return secrets.ValidateRecipient(v)
			}
			return m, false, m.kvInput.FocusSingle("Vault Public Key: ", "age1...")
		case "p":
			m.inputKind = setupInputProviderPicker
			m.errMsg = ""
			return m, false, nil
		case "enter", "n":
			if it, ok := m.ageList.SelectedItem(); ok && it.ID != "" && m.selectedRecip == "" {
				m.selectedRecip = it.ID
			}
			m.errMsg = ""
			m.step = setupStepReview
			m.refreshDiff()
			return m, false, nil
		}
	}
	var toggled *tui.ListItem
	var cmd tea.Cmd
	m.ageList, toggled, cmd = m.ageList.Update(km)
	if toggled != nil && toggled.ID != "" {
		m.selectedRecip = toggled.ID
		m.populateRecipients()
	}
	return m, false, cmd
}

func (m setupModal) updateProviderPicker(msg tea.Msg) (setupModal, bool, tea.Cmd) {
	if mm, ok := msg.(tea.MouseMsg); ok {
		var toggled *tui.ListItem
		var cmd tea.Cmd
		m.gwList, toggled, cmd = m.gwList.Update(mm)
		if toggled != nil {
			next, c := m.activateSelectedGateway()
			return next, false, c
		}
		return m, false, cmd
	}
	km, ok := msg.(tea.KeyPressMsg)
	if !ok {
		if m.gwList.IsFiltering() {
			var cmd tea.Cmd
			m.gwList, _, cmd = m.gwList.Update(msg)
			return m, false, cmd
		}
		return m, false, nil
	}
	if !m.gwList.IsFiltering() {
		switch km.String() {
		case "esc":
			m.inputKind = setupInputNone
			return m, false, nil
		case "enter":
			next, c := m.activateSelectedGateway()
			return next, false, c
		}
	}
	var toggled *tui.ListItem
	var cmd tea.Cmd
	m.gwList, toggled, cmd = m.gwList.Update(km)
	if toggled != nil {
		next, c := m.activateSelectedGateway()
		return next, false, c
	}
	return m, false, cmd
}

func (m setupModal) updateStepReview(km tea.KeyPressMsg) (setupModal, bool, tea.Cmd) {
	switch km.String() {
	case "enter", "a":
		if m.state != nil && m.state.stage != nil && m.state.stage.Dirty() {
			return m, false, func() tea.Msg { return onboardApplyRequestedMsg{} }
		}
		next, cmd := m.applyOnboarding()
		return next, false, cmd
	case "b":
		m.step = setupStepKeys
		return m, false, nil
	case "f":
		m.forceOverwrite = !m.forceOverwrite
		m.errMsg = ""
		m.refreshDiff()
		return m, false, nil
	case "S":
		m.cancelInput()
		m.clearSecretValue()
		return m, true, nil
	}
	var cmd tea.Cmd
	m.diffView, cmd = m.diffView.Update(km)
	return m, false, cmd
}

func (m setupModal) updateSecretInput(msg tea.Msg) (setupModal, tea.Cmd) {
	km, ok := msg.(tea.KeyPressMsg)
	if !ok {
		var cmd tea.Cmd
		m.secretInput, cmd = m.secretInput.Update(msg)
		return m, cmd
	}
	switch km.String() {
	case "esc":
		m.cancelInput()
		return m, nil
	case "enter":
		val := strings.TrimSpace(m.secretInput.Value())
		if val == "" && m.gwPreset != "" {
			m.errMsg = "API key cannot be empty (press Esc to cancel)"
			return m, nil
		}
		if val != "" && m.selectedRecip == "" {
			m.errMsg = "Select or generate a vault key first (press Esc then g or e)"
			return m, nil
		}
		m.clearSecretValue()
		if val != "" {
			m.gwSecretValue = []byte(val)
		}
		if len(m.gwSecretValue) == 0 {
			m.gwStore = ""
			m.gwKey = ""
		} else {
			if m.gwStore == "" {
				m.gwStore = "default"
			}
			if m.gwKey == "" {
				m.gwKey = strings.ReplaceAll(m.gwName, "-", "_") + "_token"
			}
		}
		if err := m.validateSelectedGateway(); err != nil {
			m.clearSecretValue()
			m.errMsg = err.Error()
			return m, nil
		}
		m.gwConfigured = true
		m.errMsg = ""
		m.infoMsg = fmt.Sprintf("Added provider %q (encrypted key staged)", m.gwName)
		m.inputKind = setupInputNone
		m.kvInput.Blur()
		m.kvInput.Validate = nil
		m.secretInput.Blur()
		m.secretInput.SetValue("")
		m.step = setupStepReview
		m.refreshDiff()
		return m, nil
	}
	var cmd tea.Cmd
	m.secretInput, cmd = m.secretInput.Update(km)
	return m, cmd
}

func (m setupModal) updateKVInput(msg tea.Msg) (setupModal, tea.Cmd) {
	var sub tui.KeyValueSubmit
	var cmd tea.Cmd
	m.kvInput, sub, cmd = m.kvInput.Update(msg)
	if sub.Cancelled {
		m.cancelInput()
		return m, cmd
	}
	if !sub.Submitted {
		return m, cmd
	}

	switch m.inputKind {
	case setupInputRecipient:
		m.selectedRecip = sub.Value
		m.recipients = append([]secrets.AgeRecipient{{
			PublicKey: sub.Value,
			Source:    "manual",
			Label:     "entered",
		}}, m.recipients...)
		m.populateRecipients()
		m.errMsg = ""
		m.infoMsg = "Selected vault key: " + abbreviateRecipient(sub.Value)
		m.cancelInput()
	case setupInputSwitch:
		if p, ok := gatewaypreset.Lookup(m.gwPreset); ok && p.Switch != nil {
			if p.Switch.RequireProject {
				m.gwRegion = sub.Key
				m.gwProject = sub.Value
			} else {
				m.gwRegion = sub.Value
				m.gwProject = ""
			}
		}
		if err := m.validateSelectedGateway(); err != nil {
			m.errMsg = err.Error()
			return m, nil
		}
		m.gwConfigured = true
		m.errMsg = ""
		m.infoMsg = fmt.Sprintf("Configured provider %q", m.gwName)
		m.cancelInput()
		m.step = setupStepReview
		m.refreshDiff()
	case setupInputCustomGW:
		m.gwName = sub.Key
		m.gwPreset = ""
		m.gwURL = sub.Value
		m.gwRegion = ""
		m.gwProject = ""
		m.gwStore = "default"
		m.gwKey = strings.ReplaceAll(sub.Key, "-", "_") + "_token"
		m.inputKind = setupInputSecret
		m.kvInput.Blur()
		m.secretInput.SetValue("")
		m.secretInput.Placeholder = "API key (empty for keyless local URL)"
		return m, m.secretInput.Focus()
	case setupInputNone, setupInputProviderPicker, setupInputSecret:
		m.cancelInput()
	}
	return m, cmd
}

func (m setupModal) activateSelectedGateway() (setupModal, tea.Cmd) {
	item, ok := m.gwList.SelectedItem()
	if !ok {
		return m, nil
	}
	m.errMsg = ""
	switch item.ID {
	case "skip":
		m.gwConfigured = false
		m.clearSecretValue()
		m.inputKind = setupInputNone
		m.step = setupStepReview
		m.refreshDiff()
		return m, nil
	case "custom":
		m.inputKind = setupInputCustomGW
		m.kvInput.Validate = func(k, v string) error {
			if !config.IsGatewayName(k) {
				return fmt.Errorf("provider name must start with letter/digit and use [a-zA-Z0-9_-]")
			}
			if strings.TrimSpace(v) == "" {
				return fmt.Errorf("endpoint URL is required")
			}
			return nil
		}
		return m, m.kvInput.FocusPair("Name: ", "corp", "URL: ", "https://gateway.example.com")
	default:
		p, found := gatewaypreset.Lookup(item.ID)
		if !found {
			return m, nil
		}
		m.gwName = p.Name
		m.gwPreset = p.Name
		m.gwURL = ""
		m.gwRegion = ""
		m.gwProject = ""
		m.clearSecretValue()
		switch p.Kind {
		case gatewaypreset.KindKeylessLoopback:
			m.gwStore = ""
			m.gwKey = ""
			m.gwConfigured = true
			m.inputKind = setupInputNone
			m.step = setupStepReview
			m.refreshDiff()
			return m, nil
		case gatewaypreset.KindProviderSwitch:
			m.gwStore = ""
			m.gwKey = ""
			m.inputKind = setupInputSwitch
			if p.Switch != nil && p.Switch.RequireProject {
				m.kvInput.Validate = func(k, v string) error {
					if strings.TrimSpace(k) == "" || strings.TrimSpace(v) == "" {
						return fmt.Errorf("both region and project are required for %s", p.Name)
					}
					return nil
				}
				return m, m.kvInput.FocusPair("Region: ", "us-east5", "Project: ", "my-gcp-project")
			}
			m.kvInput.Validate = func(_, v string) error {
				if strings.TrimSpace(v) == "" {
					return fmt.Errorf("region is required for %s", p.Name)
				}
				return nil
			}
			return m, m.kvInput.FocusSingle("Region: ", "us-east-1")
		case gatewaypreset.KindStaticKey:
			if m.selectedRecip == "" {
				m.errMsg = "Static API keys need a vault key first (press Esc then g to generate or e to enter)"
				return m, nil
			}
			m.gwStore = "default"
			m.gwKey = strings.ReplaceAll(p.Name, "-", "_") + "_token"
			m.inputKind = setupInputSecret
			m.secretInput.SetValue("")
			m.secretInput.Placeholder = "paste " + p.Name + " API key"
			return m, m.secretInput.Focus()
		}
	}
	return m, nil
}

func (m setupModal) StartApply() (setupModal, tea.Cmd) {
	return m.applyOnboarding()
}

func (m *setupModal) populateRecipients() {
	items := make([]tui.ListItem, 0, len(m.recipients))
	for i, r := range m.recipients {
		if m.selectedRecip == "" && i == 0 {
			m.selectedRecip = r.PublicKey
		}
		shortSource := homepath.Tilde(r.Source, m.state.homeDir)
		badge := shortSource
		if r.Label != "" && strings.Contains(shortSource, "/") {
			badge = filepath.Base(shortSource)
		}
		if r.Source == "yubikey" {
			badge = "YubiKey"
		}
		if r.PublicKey == m.selectedRecip {
			badge = "selected"
		}
		title := abbreviateRecipient(r.PublicKey)
		desc := shortSource
		if r.Label != "" {
			title = r.Label
			desc = abbreviateRecipient(r.PublicKey)
		}
		items = append(items, tui.ListItem{
			ID:          r.PublicKey,
			Title:       title,
			Description: desc,
			Badge:       badge,
		})
	}
	m.ageList.SetItems(items)
}

func abbreviateRecipient(s string) string {
	runes := []rune(s)
	if len(runes) <= 24 {
		return s
	}
	return string(runes[:14]) + "..." + string(runes[len(runes)-6:])
}

func (m *setupModal) populateHarnesses() {
	m.detectedAgents = m.deps.ScanAgents()
	detectedSet := make(map[string]bool, len(m.detectedAgents))
	for _, name := range m.detectedAgents {
		detectedSet[name] = true
	}
	def := config.DefaultAgentCandidate(m.detectedAgents)
	if def == "" {
		def = "claude"
	}
	if m.selectedHarness == "" {
		m.selectedHarness = def
	}

	var items []tui.ListItem
	for _, d := range harness.All() {
		if !d.Launchable() {
			continue
		}
		badge := ""
		if detectedSet[d.Name] {
			badge = "installed"
		}
		items = append(items, tui.ListItem{
			ID:          d.Name,
			Title:       d.Name,
			Description: "binary: " + nonEmpty(d.Binary, d.Name),
			Badge:       badge,
		})
	}
	sort.SliceStable(items, func(i, j int) bool {
		di := detectedSet[items[i].ID]
		dj := detectedSet[items[j].ID]
		if di != dj {
			return di
		}
		return items[i].ID < items[j].ID
	})
	m.harnessList.SetItems(items)
	for i, it := range m.harnessList.Items() {
		if it.ID == m.selectedHarness {
			m.harnessList.SetCursor(i)
			break
		}
	}
}

func (m *setupModal) populateGateways() {
	items := []tui.ListItem{
		{ID: "skip", Title: "(skip provider setup)", Description: "use native agent login"},
	}
	for _, p := range gatewaypreset.All() {
		items = append(items, tui.ListItem{
			ID:          p.Name,
			Title:       p.Name,
			Description: p.BaseURL,
			Badge:       string(p.Kind),
		})
	}
	items = append(items, tui.ListItem{
		ID:          "custom",
		Title:       "custom provider...",
		Description: "custom HTTPS or loopback endpoint",
		Badge:       "custom",
	})
	m.gwList.SetItems(items)
}

func (m setupModal) buildGatewayConfig() (string, config.GatewayConfig) {
	gw := config.GatewayConfig{
		Preset:  m.gwPreset,
		URL:     m.gwURL,
		BaseURL: m.gwURL,
		Region:  m.gwRegion,
		Project: m.gwProject,
		Store:   m.gwStore,
		Key:     m.gwKey,
	}
	return m.gwName, gw
}

func (m setupModal) validateSelectedGateway() error {
	name, gw := m.buildGatewayConfig()
	ctx := config.Context{
		Agent:    m.selectedHarness,
		Gateways: map[string]config.GatewayConfig{name: gw},
	}
	if err := config.ValidateGateways("profiles.default", ctx, nil); err != nil {
		return err
	}
	return config.ValidateGatewayTarget(name, gw)
}

func (m setupModal) proposedConfig() *config.Config {
	agentName := nonEmpty(m.selectedHarness, "claude")
	agentsMap := make(map[string]config.AgentDef, len(m.detectedAgents)+1)
	for _, name := range m.detectedAgents {
		agentsMap[name] = config.AgentDef{Binary: name}
	}
	if _, ok := agentsMap[agentName]; !ok {
		agentsMap[agentName] = config.AgentDef{Binary: agentName}
	}
	defCtx := config.Context{
		Agent: agentName,
	}
	if m.gwConfigured && m.gwName != "" {
		gwName, gw := m.buildGatewayConfig()
		if gw.Store != "" {
			defCtx.Secret = gw.Store
		}
		defCtx.Gateways = map[string]config.GatewayConfig{gwName: gw}
		if d, ok := harness.Lookup(agentName); ok && d.Reach != harness.ReachNone {
			if slices.Contains(gw.EffectiveHarnesses(), d.Name) {
				defCtx.GatewayChoice = map[string]string{d.Name: gwName}
			}
		}
	}
	return &config.Config{
		ProfileSchema:  true,
		DefaultContext: "default",
		Agents:         agentsMap,
		Contexts: map[string]config.Context{
			"default": defCtx,
		},
	}
}

func (m *setupModal) refreshDiff() {
	var lines []tui.DiffLine
	cfgPath := tui.MiddleEllipsizePath(homepath.Tilde(m.state.configPath, m.state.homeDir), 42)
	if m.state.configExists {
		kind := tui.DiffWarning
		detail := "exists — press f to allow full-directory backup & reset"
		if m.forceOverwrite {
			kind = tui.DiffModified
			detail = "full-directory backup & reset"
		}
		lines = append(lines, tui.DiffLine{Kind: kind, Section: "config", Label: cfgPath, Detail: detail})
	} else {
		lines = append(lines, tui.DiffLine{Kind: tui.DiffAdded, Section: "config", Label: cfgPath, Detail: "new modular config"})
	}
	profPath := tui.MiddleEllipsizePath(homepath.Tilde(config.ProfileFilePath(m.state.configDir, "default"), m.state.homeDir), 42)
	lines = append(lines, tui.DiffLine{
		Kind:    tui.DiffAdded,
		Section: "profile",
		Label:   profPath,
		Detail:  "agent=" + nonEmpty(m.selectedHarness, "claude"),
	})
	if m.gwConfigured && m.gwName != "" {
		detail := "preset=" + nonEmpty(m.gwPreset, "custom")
		if len(m.gwSecretValue) > 0 {
			secPath := tui.MiddleEllipsizePath(homepath.Tilde(filepath.Join(m.state.configDir, "secrets", m.gwStore+".enc.yaml"), m.state.homeDir), 42)
			lines = append(lines, tui.DiffLine{
				Kind:    tui.DiffAdded,
				Section: "secret",
				Label:   secPath,
				Detail:  "encrypt key " + m.gwKey + " (value hidden)",
			})
		}
		lines = append(lines, tui.DiffLine{Kind: tui.DiffAdded, Section: "provider", Label: m.gwName, Detail: detail})
	}
	m.diffView.SetLines(lines)
}

func (m setupModal) applyOnboarding() (setupModal, tea.Cmd) {
	if m.state.cfg != nil {
		if m.state.cfg.LegacyMonolithic {
			m.errMsg = "existing config uses legacy layout; run 'aide config migrate --write' first"
			return m, nil
		}
		if m.state.cfg.NeedsGatewayMigration {
			m.errMsg = "existing config needs migration; run 'aide config migrate --write' first"
			return m, nil
		}
	}
	if config.HasConfigFiles(m.state.configDir) && !m.forceOverwrite {
		m.errMsg = "Existing configuration found — press f to allow backup & reset, or press Esc to edit your existing profiles."
		return m, nil
	}

	m.applying = true
	m.ykVisible = false
	m.ykModal.Reset()
	m.errMsg = ""
	newCfg := m.proposedConfig()
	configPath := m.state.configPath
	configDir := m.state.configDir
	stateDir := m.state.stateDir
	forceOverwrite := m.forceOverwrite
	gwConfigured := m.gwConfigured
	gwName := m.gwName
	gwStore := m.gwStore
	gwKey := m.gwKey
	secretVal := slices.Clone(m.gwSecretValue)
	recip := m.selectedRecip
	prepFn := m.deps.PrepareSecretKeys
	if prepFn == nil {
		prepFn = secrets.PrepareKeysWithUI
	}

	if m.state != nil && m.state.onboardRun != nil && m.state.onboardRun.sess != nil {
		m.state.onboardRun.sess.Cancel()
	}
	run := &onboardApplyRun{}
	if m.state != nil {
		m.state.onboardRun = run
	}

	run.sess = yubikey.Start(context.Background(), func(opCtx context.Context, ui *plugin.ClientUI) error {
		defer clear(secretVal)
		var notes []string
		var backupDir string
		if forceOverwrite {
			var backedUp []string
			var berr error
			backupDir, backedUp, berr = config.BackupConfigDir(configDir, stateDir, time.Now())
			if berr != nil {
				return fmt.Errorf("backing up existing config: %w", berr)
			}
			if len(backedUp) > 0 {
				notes = append(notes, fmt.Sprintf("Backed up %d file(s) to %s", len(backedUp), backupDir))
			}
		}

		restoreSecret := func() error { return nil }
		if gwConfigured && len(secretVal) > 0 {
			storePath, pathErr := safeSecretStorePath(configDir, gwStore)
			if pathErr != nil {
				return fmt.Errorf("encrypting secret %s/%s: %w", gwStore, gwKey, pathErr)
			}
			var (
				prevBytes []byte
				prevMode  os.FileMode
				prevHash  [32]byte
				hadPrev   bool
			)
			if info, lerr := os.Lstat(storePath); lerr == nil {
				if info.Mode()&os.ModeSymlink != 0 {
					return fmt.Errorf("refusing to write symlinked secret store secrets/%s.enc.yaml", gwStore)
				}
				if !info.Mode().IsRegular() {
					return fmt.Errorf("refusing to write non-regular secret store secrets/%s.enc.yaml", gwStore)
				}
				var rerr error
				prevBytes, rerr = os.ReadFile(storePath) // #nosec G304 -- validated via safeSecretStorePath and Lstat
				if rerr != nil {
					return fmt.Errorf("reading secrets/%s.enc.yaml: %w", gwStore, rerr)
				}
				prevMode = info.Mode().Perm()
				prevHash = sha256.Sum256(prevBytes)
				hadPrev = true
			} else if !errors.Is(lerr, os.ErrNotExist) {
				return fmt.Errorf("statting secrets/%s.enc.yaml: %w", gwStore, lerr)
			}

			resetExistingStore := forceOverwrite && hadPrev
			var storeRecips []string
			if !hadPrev || resetExistingStore {
				if recip == "" {
					return fmt.Errorf("encrypting secret %s/%s: a vault public key is required", gwStore, gwKey)
				}
				storeRecips = []string{recip}
			}

			setRestorePrev := func() {
				restoreSecret = func() error {
					if werr := fsutil.AtomicWriteNoFollow(storePath, prevBytes); werr != nil {
						return werr
					}
					if prevMode != 0 && prevMode != 0o600 {
						return os.Chmod(storePath, prevMode)
					}
					return nil
				}
			}
			if resetExistingStore {
				if backupDir != "" {
					backupSecPath := filepath.Join(backupDir, "secrets", gwStore+".enc.yaml")
					if mkErr := os.MkdirAll(filepath.Dir(backupSecPath), 0o700); mkErr != nil {
						return fmt.Errorf("creating secret backup dir: %w", mkErr)
					}
					if werr := fsutil.AtomicWrite(backupSecPath, prevBytes); werr != nil {
						return fmt.Errorf("backing up secrets/%s.enc.yaml: %w", gwStore, werr)
					}
				}
				setRestorePrev()
				if rerr := os.Remove(storePath); rerr != nil && !errors.Is(rerr, os.ErrNotExist) {
					return fmt.Errorf("removing stale secrets/%s.enc.yaml: %w", gwStore, rerr)
				}
			}

			kv := map[string][]byte{gwKey: secretVal}
			prepared, prepHash, existed, err := prepFn(storePath, kv, storeRecips, ui)
			if err != nil {
				_ = restoreSecret()
				return fmt.Errorf("encrypting secret %s/%s: %w", gwStore, gwKey, err)
			}
			if opCtx.Err() != nil {
				_ = restoreSecret()
				return yubikey.ErrCancelled
			}
			expectExisting := hadPrev && !resetExistingStore
			if expectExisting && (!existed || prepHash != prevHash) {
				_ = restoreSecret()
				return fmt.Errorf("secret store secrets/%s.enc.yaml changed during encryption", gwStore)
			}

			if _, lerr := os.Lstat(storePath); lerr == nil {
				if !existed {
					_ = restoreSecret()
					return fmt.Errorf("secret store secrets/%s.enc.yaml was created concurrently", gwStore)
				}
				curBytes, rerr := os.ReadFile(storePath) // #nosec G304 -- validated via safeSecretStorePath and Lstat
				if rerr != nil || sha256.Sum256(curBytes) != prepHash {
					return fmt.Errorf("secret store secrets/%s.enc.yaml changed during encryption", gwStore)
				}
			} else if errors.Is(lerr, os.ErrNotExist) {
				if existed {
					_ = restoreSecret()
					return fmt.Errorf("secret store secrets/%s.enc.yaml disappeared during encryption", gwStore)
				}
			} else {
				_ = restoreSecret()
				return fmt.Errorf("statting secrets/%s.enc.yaml: %w", gwStore, lerr)
			}

			if err := os.MkdirAll(filepath.Dir(storePath), 0o700); err != nil {
				_ = restoreSecret()
				return fmt.Errorf("creating secrets directory: %w", err)
			}
			if err := fsutil.AtomicWriteNoFollow(storePath, prepared); err != nil {
				_ = restoreSecret()
				return fmt.Errorf("writing secrets/%s.enc.yaml: %w", gwStore, err)
			}
			if hadPrev {
				setRestorePrev()
			} else {
				restoreSecret = func() error {
					if rerr := os.Remove(storePath); rerr != nil && !errors.Is(rerr, os.ErrNotExist) {
						return rerr
					}
					return nil
				}
			}
		}

		if opCtx.Err() != nil {
			_ = restoreSecret()
			return yubikey.ErrCancelled
		}
		if err := os.MkdirAll(configDir, 0o750); err != nil {
			_ = restoreSecret()
			return fmt.Errorf("creating config dir: %w", err)
		}
		if err := config.WriteConfigTo(newCfg, configPath); err != nil {
			_ = restoreSecret()
			return fmt.Errorf("writing config: %w", err)
		}

		notes = append(notes, "Wrote "+configPath)
		if gwConfigured && gwName != "" {
			notes = append(notes, "Run 'aide' to sync models automatically")
		}
		run.summary = strings.Join(notes, "; ")
		return nil
	})
	return m, run.sess.WaitCmd()
}

func setupModalFrameDims(termW, termH int) (boxW, boxH, innerW, innerH int, useBorder bool, padX int) {
	termW = max(termW, 1)
	termH = max(termH, 1)
	switch {
	case termW >= 36 && termH >= 12:
		boxW = min(termW-4, 78)
		boxH = min(termH-2, 24)
		useBorder = true
		padX = 1
		innerW = max(boxW-4, 16)
		innerH = max(boxH-2, 4)
	case termW >= 16 && termH >= 8:
		boxW = termW
		boxH = termH
		useBorder = true
		padX = 0
		innerW = max(boxW-2, 12)
		innerH = max(boxH-2, 4)
	default:
		boxW = termW
		boxH = termH
		useBorder = false
		padX = 0
		innerW = termW
		innerH = termH
	}
	return boxW, boxH, innerW, innerH, useBorder, padX
}

// View renders the 3-step First-Run Setup modal box.
func (m setupModal) View(termW, termH int) string {
	boxW, boxH, innerW, innerH, useBorder, padX := setupModalFrameDims(termW, termH)
	var lines []string

	stepLabel := "Step 1 of 3 · Choose Your AI Agent"
	switch m.step {
	case setupStepKeys:
		stepLabel = "Step 2 of 3 · Protect Your API Keys"
	case setupStepReview:
		stepLabel = "Step 3 of 3 · Review & Confirm"
	case setupStepDone:
		stepLabel = "Setup Complete"
	case setupStepAgent:
	}
	skipBtn := m.theme.Muted.Render("[Skip → Settings]")
	if m.theme.NoColor {
		skipBtn = "[Skip -> Settings]"
	}
	if zone.DefaultManager != nil {
		skipBtn = zone.Mark(m.zonePrefix+"skip", skipBtn)
	}
	titleLeft := m.theme.Title.Render(tui.Truncate("First-Run Setup — "+stepLabel, max(innerW-20, 12)))
	lines = append(lines, joinLR(titleLeft, skipBtn, innerW))
	if innerH >= 12 {
		lines = append(lines, tui.RenderDivider(m.theme, innerW))
	}

	switch {
	case m.errMsg != "":
		lines = append(lines, tui.Banner{Level: tui.BannerError, Prefix: "!", Message: m.errMsg}.Render(m.theme, innerW))
	case m.infoMsg != "":
		lines = append(lines, tui.Banner{Level: tui.BannerInfo, Prefix: "i", Message: m.infoMsg}.Render(m.theme, innerW))
	case m.state.configExists && !m.forceOverwrite && m.step == setupStepReview:
		lines = append(lines, tui.Banner{
			Level:   tui.BannerWarn,
			Prefix:  "!",
			Message: "Existing configuration found — press f to allow backup & reset, or Esc to keep current profiles.",
		}.Render(m.theme, innerW))
	}

	switch {
	case m.inputKind == setupInputSecret:
		for _, wl := range wrapPathOrText(fmt.Sprintf("Target vault entry: default › %s:%s", m.gwStore, m.gwKey), innerW, innerW) {
			lines = append(lines, m.theme.Text.Render(wl))
		}
		si := m.secretInput
		tui.FitTextInputWidth(&si, innerW)
		lines = append(lines, si.View())
		lines = append(lines, tui.RenderDivider(m.theme, innerW))
		lines = append(lines, renderKeyHintsWrapped(m.theme, "Enter:encrypt & continue  Esc:cancel", innerW)...)
	case m.inputKind == setupInputProviderPicker:
		for _, wl := range wrapPathOrText("Optional: choose an AI provider preset (or Esc to return):", innerW, innerW) {
			lines = append(lines, m.theme.Muted.Render(wl))
		}
		gwL := m.gwList
		gwL.SetSize(innerW, max(min(len(gwL.FilteredItems())*2, innerH-6), 4))
		lines = append(lines, gwL.View())
		lines = append(lines, tui.RenderDivider(m.theme, innerW))
		lines = append(lines, renderKeyHintsWrapped(m.theme, "j/k:move  Enter:select  /:filter  Esc:back", innerW)...)
	case m.inputKind != setupInputNone:
		kv := m.kvInput
		kv.HideHints = true
		kv.SetWidth(innerW)
		lines = append(lines, kv.View(innerW))
		lines = append(lines, tui.RenderDivider(m.theme, innerW))
		lines = append(lines, renderKeyHintsWrapped(m.theme, "Tab:next field  Enter:apply  Esc:cancel", innerW)...)
	default:
		lines = append(lines, m.renderStepBody(innerW, max(innerH-len(lines)-1, 3))...)
	}

	return renderFitModalBox(lines, boxW, boxH, innerW, innerH, useBorder, padX, m.theme)
}

func (m setupModal) renderStepBody(maxW, availH int) []string {
	var lines []string
	switch m.step {
	case setupStepAgent:
		for _, wl := range wrapPathOrText("Pick the default AI coding agent for your first profile:", maxW, maxW) {
			lines = append(lines, m.theme.Muted.Render(wl))
		}
		hl := m.harnessList
		wantListH := min(max(len(hl.FilteredItems())*2, 4), max(availH-4, 3))
		hl.SetSize(maxW, wantListH)
		lines = append(lines, hl.View())
		lines = append(lines, tui.RenderDivider(m.theme, maxW))
		lines = append(lines, renderKeyHintsWrapped(m.theme, "Enter/n:Next (Protect API Keys)  /:filter  S/Esc:Skip", maxW)...)

	case setupStepKeys:
		idDesc := "Local Vault Key not generated yet (press g to create or e to enter age1...)"
		if m.ageIdentity != nil {
			switch m.ageIdentity.Source {
			case secrets.SourceYubiKey:
				idDesc = "YubiKey hardware key detected"
			case secrets.SourceEnvKey:
				idDesc = "Vault key loaded from environment"
			case secrets.SourceEnvKeyFile, secrets.SourceDefaultFile:
				idDesc = "Local Vault Key: " + tui.MiddleEllipsizePath(homepath.Tilde(m.ageIdentity.KeyData, m.state.homeDir), max(maxW-20, 24))
			}
		}
		for _, wl := range wrapPathOrText("Vault: "+idDesc, maxW, maxW) {
			lines = append(lines, m.theme.Text.Render(wl))
		}
		al := m.ageList
		wantAgeH := min(max(len(al.FilteredItems())*2, 2), max(min(availH-7, 6), 2))
		al.SetSize(maxW, wantAgeH)
		lines = append(lines, al.View())
		provSummary := "Provider: skipped (uses native agent login — press p to add an API provider/key)"
		if m.gwConfigured && m.gwName != "" {
			provSummary = fmt.Sprintf("Provider: %s configured (press p to change)", m.gwName)
		}
		for _, wl := range wrapPathOrText(provSummary, maxW, maxW) {
			lines = append(lines, m.theme.StatusInfo.Render(wl))
		}
		lines = append(lines, tui.RenderDivider(m.theme, maxW))
		lines = append(lines, renderKeyHintsWrapped(m.theme, "g:Generate Key  e:Enter age1...  p:Add Provider/Key  Enter/n:Review  b:Back  Esc:Skip", maxW)...)

	case setupStepReview:
		vaultLabel := "none (native agent login)"
		if m.selectedRecip != "" {
			vaultLabel = abbreviateRecipient(m.selectedRecip)
		}
		summary := fmt.Sprintf("Agent: %s · Vault: %s", nonEmpty(m.selectedHarness, "claude"), vaultLabel)
		for _, wl := range wrapPathOrText(summary, maxW, maxW) {
			lines = append(lines, m.theme.Text.Render(wl))
		}
		if m.state.configExists {
			mark := "[ ]"
			if m.forceOverwrite {
				mark = "[x]"
			}
			for _, wl := range wrapPathOrText(mark+" Backup existing configuration & overwrite (f)", maxW, maxW) {
				lines = append(lines, m.theme.Text.Render(wl))
			}
		}
		lines = append(lines, tui.RenderDivider(m.theme, maxW))
		dv := m.diffView
		dv.SetSize(maxW, min(max(availH-len(lines)-3, 3), 8))
		lines = append(lines, dv.View())
		lines = append(lines, tui.RenderDivider(m.theme, maxW))
		if m.applying {
			lines = append(lines, m.theme.StatusInfo.Render(tui.Truncate("Encrypting secrets & writing configuration...", maxW)))
		} else {
			lines = append(lines, renderKeyHintsWrapped(m.theme, "Enter/a:Apply Setup  f:Allow backup & overwrite  b:Back  Esc:Close", maxW)...)
		}

	case setupStepDone:
		lines = append(lines, m.theme.StatusOK.Render(tui.Truncate("First-Run Setup complete ✓", maxW)))
		lines = append(lines, tui.RenderDivider(m.theme, maxW))
		for _, w := range tui.WrapText(m.applyResult, max(maxW-2, 16)) {
			lines = append(lines, m.theme.Text.Render(w))
		}
		lines = append(lines, tui.RenderDivider(m.theme, maxW))
		lines = append(lines, renderKeyHintsWrapped(m.theme, "Enter/Esc:Open Overview  r:Restart setup", maxW)...)
	}
	return lines
}

func joinLR(left, right string, maxW int) string {
	lw := lipgloss.Width(left)
	rw := lipgloss.Width(right)
	if lw+rw+1 <= maxW {
		return left + strings.Repeat(" ", maxW-lw-rw) + right
	}
	return tui.Truncate(left+" "+right, maxW)
}
