package dashboard

import (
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
	"github.com/jskswamy/aide/internal/config"
	"github.com/jskswamy/aide/internal/gatewaypreset"
	"github.com/jskswamy/aide/internal/harness"
	"github.com/jskswamy/aide/internal/homepath"
	"github.com/jskswamy/aide/internal/secrets"
	"github.com/jskswamy/aide/internal/tui"
)

type onboardStep int

const (
	onboardStepAge onboardStep = iota
	onboardStepHarness
	onboardStepGateway
	onboardStepReview
	onboardStepDone
)

type onboardInputKind int

const (
	onboardInputNone onboardInputKind = iota
	onboardInputRecipient
	onboardInputSwitch
	onboardInputCustomGW
	onboardInputSecret
)

// OnboardingModel implements Area 1 (Onboarding / Init Wizard).
type OnboardingModel struct {
	state *dashboardState
	deps  Deps
	theme tui.Theme

	step          onboardStep
	ageLoaded     bool
	ageIdentity   *secrets.AgeIdentity
	recipients    []secrets.AgeRecipient
	selectedRecip string
	ageList       tui.FilterList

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
	gwSecretValue string
	gwConfigured  bool

	forceOverwrite bool
	applying       bool
	applyResult    string
	errMsg         string
	infoMsg        string

	inputKind   onboardInputKind
	kvInput     tui.KeyValueInput
	secretInput textinput.Model
	diffView    tui.DiffView

	width  int
	height int
}

// NewOnboardingModel builds the Area 1 sub-model.
func NewOnboardingModel(state *dashboardState, deps Deps, theme tui.Theme) OnboardingModel {
	if deps.DiscoverAgeKey == nil {
		deps.DiscoverAgeKey = secrets.DiscoverAgeKey
	}
	if deps.DiscoverRecipients == nil {
		deps.DiscoverRecipients = secrets.DiscoverRecipients
	}
	if deps.GenerateAgeKey == nil {
		deps.GenerateAgeKey = secrets.GenerateDefaultAgeKey
	}
	if deps.ScanAgents == nil {
		deps.ScanAgents = defaultScanAgents
	}

	si := textinput.New()
	si.EchoMode = textinput.EchoPassword
	si.EchoCharacter = '*'
	si.Prompt = "API Key: "
	si.Placeholder = "sk-..."
	theme.ApplyTextInputStyles(&si)

	m := OnboardingModel{
		state:          state,
		deps:           deps,
		theme:          theme,
		ageList:        tui.NewFilterList(theme, nil),
		harnessList:    tui.NewFilterList(theme, nil),
		gwList:         tui.NewFilterList(theme, nil),
		kvInput:        tui.NewKeyValueInput(theme),
		secretInput:    si,
		diffView:       tui.NewDiffView(theme, nil),
		forceOverwrite: state.forceInit,
		gwStore:        "default",
		width:          76,
		height:         18,
	}
	m.ageList.EmptyText = "(no age recipients discovered; press g to generate or k to enter)"
	m.harnessList.EmptyText = "(no launchable harnesses)"
	m.gwList.EmptyText = "(no gateway presets)"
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

// Init asynchronously discovers age identities and recipients.
func (m OnboardingModel) Init() tea.Cmd {
	discoverID := m.deps.DiscoverAgeKey
	discoverRecips := m.deps.DiscoverRecipients
	return func() tea.Msg {
		id, _ := discoverID()
		recips, err := discoverRecips()
		return onboardAgeLoadedMsg{
			identity:   id,
			recipients: recips,
			err:        err,
		}
	}
}

// SyncFromState updates overwrite policy if config state changed externally.
func (m *OnboardingModel) SyncFromState() {
	if m.state.forceInit {
		m.forceOverwrite = true
	}
	m.refreshDiff()
}

// SetSize updates viewport and widget dimensions.
func (m *OnboardingModel) SetSize(w, h int) {
	m.width = max(w, 16)
	m.height = max(h, 4)
	listH := max(m.height-7, 3)
	m.ageList.SetSize(m.width, max(min(listH-4, 6), 2))
	m.harnessList.SetSize(m.width, listH)
	m.gwList.SetSize(m.width, listH)
	m.diffView.SetSize(m.width, listH)
	m.kvInput.SetWidth(m.width)
	m.secretInput.SetWidth(max(m.width-12, 12))
}

// IsCapturingInput reports whether a filter or text input is capturing keys.
func (m OnboardingModel) IsCapturingInput() bool {
	if m.inputKind != onboardInputNone || m.kvInput.IsCapturing() {
		return true
	}
	switch m.step {
	case onboardStepAge:
		return m.ageList.IsFiltering()
	case onboardStepHarness:
		return m.harnessList.IsFiltering()
	case onboardStepGateway:
		return m.gwList.IsFiltering()
	case onboardStepReview, onboardStepDone:
		return false
	default:
		return false
	}
}

// HandleEsc clears any active input/filter or steps backward without quitting.
func (m *OnboardingModel) HandleEsc() bool {
	if m.inputKind != onboardInputNone {
		m.cancelInput()
		return true
	}
	switch m.step {
	case onboardStepAge:
		if m.ageList.IsFiltering() || m.ageList.FilterValue() != "" {
			m.ageList.ClearFilter()
			return true
		}
		return false
	case onboardStepHarness:
		if m.harnessList.IsFiltering() || m.harnessList.FilterValue() != "" {
			m.harnessList.ClearFilter()
			return true
		}
		m.step = onboardStepAge
		return true
	case onboardStepGateway:
		if m.gwList.IsFiltering() || m.gwList.FilterValue() != "" {
			m.gwList.ClearFilter()
			return true
		}
		m.step = onboardStepHarness
		return true
	case onboardStepReview:
		m.step = onboardStepGateway
		return true
	case onboardStepDone:
		return false
	default:
		return false
	}
}

func (m *OnboardingModel) cancelInput() {
	m.inputKind = onboardInputNone
	m.kvInput.Blur()
	m.kvInput.Validate = nil
	m.secretInput.Blur()
	m.secretInput.SetValue("")
}

// Update handles async events and wizard keyboard flow.
func (m OnboardingModel) Update(msg tea.Msg) (OnboardingModel, tea.Cmd) {
	switch msg := msg.(type) {
	case onboardAgeLoadedMsg:
		m.ageLoaded = true
		m.ageIdentity = msg.identity
		m.recipients = msg.recipients
		if msg.err != nil {
			m.errMsg = msg.err.Error()
		}
		m.populateRecipients()
		return m, nil

	case onboardAppliedMsg:
		m.applying = false
		if msg.err != nil {
			m.errMsg = msg.err.Error()
			return m, nil
		}
		m.errMsg = ""
		m.applyResult = msg.summary
		m.gwSecretValue = "" // clear plaintext from memory once encrypted & written
		m.step = onboardStepDone
		return m, nil
	}

	if m.inputKind == onboardInputSecret {
		return m.updateSecretInput(msg)
	}
	if m.inputKind != onboardInputNone {
		return m.updateKVInput(msg)
	}

	if m.applying {
		return m, nil
	}

	if mm, isMouse := msg.(tea.MouseMsg); isMouse {
		return m.updateMouse(mm)
	}

	km, ok := msg.(tea.KeyPressMsg)
	if !ok {
		switch m.step {
		case onboardStepAge:
			if m.ageList.IsFiltering() {
				var cmd tea.Cmd
				m.ageList, _, cmd = m.ageList.Update(msg)
				return m, cmd
			}
		case onboardStepHarness:
			if m.harnessList.IsFiltering() {
				var cmd tea.Cmd
				m.harnessList, _, cmd = m.harnessList.Update(msg)
				return m, cmd
			}
		case onboardStepGateway:
			if m.gwList.IsFiltering() {
				var cmd tea.Cmd
				m.gwList, _, cmd = m.gwList.Update(msg)
				return m, cmd
			}
		case onboardStepReview, onboardStepDone:
		}
		return m, nil
	}

	switch m.step {
	case onboardStepAge:
		return m.updateStepAge(km)
	case onboardStepHarness:
		return m.updateStepHarness(km)
	case onboardStepGateway:
		return m.updateStepGateway(km)
	case onboardStepReview:
		return m.updateStepReview(km)
	case onboardStepDone:
		if km.String() == "r" {
			m.step = onboardStepAge
			m.applyResult = ""
			m.errMsg = ""
		}
		return m, nil
	default:
		return m, nil
	}
}

func (m OnboardingModel) updateMouse(mm tea.MouseMsg) (OnboardingModel, tea.Cmd) {
	switch m.step {
	case onboardStepAge:
		var toggled *tui.ListItem
		var cmd tea.Cmd
		m.ageList, toggled, cmd = m.ageList.Update(mm)
		if toggled != nil && toggled.ID != "" {
			m.selectedRecip = toggled.ID
			m.populateRecipients()
		}
		return m, cmd
	case onboardStepHarness:
		var toggled *tui.ListItem
		var cmd tea.Cmd
		m.harnessList, toggled, cmd = m.harnessList.Update(mm)
		if toggled != nil && toggled.ID != "" {
			m.selectedHarness = toggled.ID
			m.step = onboardStepGateway
		}
		return m, cmd
	case onboardStepGateway:
		var toggled *tui.ListItem
		var cmd tea.Cmd
		m.gwList, toggled, cmd = m.gwList.Update(mm)
		if toggled != nil {
			return m.activateSelectedGateway()
		}
		return m, cmd
	case onboardStepReview:
		var cmd tea.Cmd
		m.diffView, cmd = m.diffView.Update(mm)
		return m, cmd
	case onboardStepDone:
	}
	return m, nil
}

func (m OnboardingModel) updateSecretInput(msg tea.Msg) (OnboardingModel, tea.Cmd) {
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
			m.errMsg = "An age public key is required to encrypt secrets; return to Step 1 (Esc then b)"
			return m, nil
		}
		m.gwSecretValue = val
		if m.gwSecretValue == "" {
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
			m.errMsg = err.Error()
			return m, nil
		}
		m.gwConfigured = true
		m.errMsg = ""
		m.cancelInput()
		m.step = onboardStepReview
		m.refreshDiff()
		return m, nil
	default:
	}
	var cmd tea.Cmd
	m.secretInput, cmd = m.secretInput.Update(km)
	return m, cmd
}

func (m OnboardingModel) updateKVInput(msg tea.Msg) (OnboardingModel, tea.Cmd) {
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
	case onboardInputRecipient:
		m.selectedRecip = sub.Value
		m.recipients = append([]secrets.AgeRecipient{{
			PublicKey: sub.Value,
			Source:    "manual",
			Label:     "entered",
		}}, m.recipients...)
		m.populateRecipients()
		m.errMsg = ""
		m.infoMsg = "Selected age recipient: " + sub.Value
		m.cancelInput()
	case onboardInputSwitch:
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
		m.cancelInput()
		m.step = onboardStepReview
		m.refreshDiff()
	case onboardInputCustomGW:
		m.gwName = sub.Key
		m.gwPreset = ""
		m.gwURL = sub.Value
		m.gwRegion = ""
		m.gwProject = ""
		m.gwStore = "default"
		m.gwKey = strings.ReplaceAll(sub.Key, "-", "_") + "_token"
		m.inputKind = onboardInputSecret
		m.kvInput.Blur()
		m.secretInput.SetValue("")
		m.secretInput.Placeholder = "bearer token (empty if loopback keyless)"
		return m, m.secretInput.Focus()
	case onboardInputNone, onboardInputSecret:
		m.cancelInput()
	}
	return m, cmd
}

func (m OnboardingModel) updateStepAge(km tea.KeyPressMsg) (OnboardingModel, tea.Cmd) {
	if !m.ageList.IsFiltering() {
		switch km.String() {
		case "enter":
			if item, ok := m.ageList.SelectedItem(); ok && item.ID != "" {
				m.selectedRecip = item.ID
			}
			m.errMsg = ""
			m.step = onboardStepHarness
			return m, nil
		case "g":
			rec, err := m.deps.GenerateAgeKey("")
			if err != nil {
				m.errMsg = err.Error()
				return m, nil
			}
			m.recipients = append([]secrets.AgeRecipient{rec}, m.recipients...)
			m.selectedRecip = rec.PublicKey
			m.populateRecipients()
			m.errMsg = ""
			m.infoMsg = "Generated age key: " + rec.PublicKey
			return m, nil
		case "e", "K":
			m.inputKind = onboardInputRecipient
			m.kvInput.Validate = func(_, v string) error {
				return secrets.ValidateRecipient(v)
			}
			return m, m.kvInput.FocusSingle("Recipient: ", "age1...")
		case "k":
			if len(m.recipients) <= 1 {
				m.inputKind = onboardInputRecipient
				m.kvInput.Validate = func(_, v string) error {
					return secrets.ValidateRecipient(v)
				}
				return m, m.kvInput.FocusSingle("Recipient: ", "age1...")
			}
		case "n", "s":
			if item, ok := m.ageList.SelectedItem(); ok && item.ID != "" && m.selectedRecip == "" {
				m.selectedRecip = item.ID
			}
			m.errMsg = ""
			m.step = onboardStepHarness
			return m, nil
		}
	}
	var cmd tea.Cmd
	var toggled *tui.ListItem
	m.ageList, toggled, cmd = m.ageList.Update(km)
	if toggled != nil && toggled.ID != "" {
		m.selectedRecip = toggled.ID
		m.populateRecipients()
	}
	return m, cmd
}

func (m OnboardingModel) updateStepHarness(km tea.KeyPressMsg) (OnboardingModel, tea.Cmd) {
	if !m.harnessList.IsFiltering() {
		switch km.String() {
		case "enter":
			if item, ok := m.harnessList.SelectedItem(); ok && item.ID != "" {
				m.selectedHarness = item.ID
			}
			m.errMsg = ""
			m.step = onboardStepGateway
			return m, nil
		case "b":
			m.step = onboardStepAge
			return m, nil
		case "n":
			if item, ok := m.harnessList.SelectedItem(); ok && item.ID != "" {
				m.selectedHarness = item.ID
			}
			m.errMsg = ""
			m.step = onboardStepGateway
			return m, nil
		}
	}
	var cmd tea.Cmd
	var toggled *tui.ListItem
	m.harnessList, toggled, cmd = m.harnessList.Update(km)
	if toggled != nil && toggled.ID != "" {
		m.selectedHarness = toggled.ID
		m.step = onboardStepGateway
	}
	return m, cmd
}

func (m OnboardingModel) updateStepGateway(km tea.KeyPressMsg) (OnboardingModel, tea.Cmd) {
	if !m.gwList.IsFiltering() {
		switch km.String() {
		case "enter":
			return m.activateSelectedGateway()
		case "b":
			m.step = onboardStepHarness
			return m, nil
		case "s", "n":
			m.gwConfigured = false
			m.gwSecretValue = ""
			m.errMsg = ""
			m.step = onboardStepReview
			m.refreshDiff()
			return m, nil
		}
	}
	var cmd tea.Cmd
	var toggled *tui.ListItem
	m.gwList, toggled, cmd = m.gwList.Update(km)
	if toggled != nil {
		return m.activateSelectedGateway()
	}
	return m, cmd
}

func (m OnboardingModel) activateSelectedGateway() (OnboardingModel, tea.Cmd) {
	item, ok := m.gwList.SelectedItem()
	if !ok {
		return m, nil
	}
	m.errMsg = ""
	switch item.ID {
	case "skip":
		m.gwConfigured = false
		m.gwSecretValue = ""
		m.step = onboardStepReview
		m.refreshDiff()
		return m, nil
	case "custom":
		m.inputKind = onboardInputCustomGW
		m.kvInput.Validate = func(k, v string) error {
			if !config.IsGatewayName(k) {
				return fmt.Errorf("gateway name must be alphanumeric/-/_")
			}
			if strings.TrimSpace(v) == "" {
				return fmt.Errorf("gateway URL is required")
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
		m.gwSecretValue = ""
		switch p.Kind {
		case gatewaypreset.KindKeylessLoopback:
			m.gwStore = ""
			m.gwKey = ""
			m.gwConfigured = true
			m.step = onboardStepReview
			m.refreshDiff()
			return m, nil
		case gatewaypreset.KindProviderSwitch:
			m.gwStore = ""
			m.gwKey = ""
			m.inputKind = onboardInputSwitch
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
				m.errMsg = "Static-key gateways need an age key in Step 1 (press b to generate/enter one, or s to skip)"
				return m, nil
			}
			m.gwStore = "default"
			m.gwKey = strings.ReplaceAll(p.Name, "-", "_") + "_token"
			m.inputKind = onboardInputSecret
			m.secretInput.SetValue("")
			m.secretInput.Placeholder = "paste " + p.Name + " API key"
			return m, m.secretInput.Focus()
		}
	}
	return m, nil
}

func (m OnboardingModel) updateStepReview(km tea.KeyPressMsg) (OnboardingModel, tea.Cmd) {
	switch km.String() {
	case "enter", "a":
		return m.applyOnboarding()
	case "b":
		m.step = onboardStepGateway
		return m, nil
	case "f":
		m.forceOverwrite = !m.forceOverwrite
		m.errMsg = ""
		m.refreshDiff()
		return m, nil
	}
	var cmd tea.Cmd
	m.diffView, cmd = m.diffView.Update(km)
	return m, cmd
}

func (m *OnboardingModel) populateRecipients() {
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

func (m *OnboardingModel) populateHarnesses() {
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
			badge = "on PATH"
		}
		items = append(items, tui.ListItem{
			ID:          d.Name,
			Title:       d.Name,
			Description: "reach: " + nonEmpty(string(d.Reach), "none"),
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

func (m *OnboardingModel) populateGateways() {
	items := []tui.ListItem{
		{ID: "skip", Title: "(skip gateway setup)", Description: "configure only profile and agent"},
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
		Title:       "custom gateway...",
		Description: "custom HTTPS or loopback endpoint",
		Badge:       "custom",
	})
	m.gwList.SetItems(items)
}

func (m OnboardingModel) buildGatewayConfig() (string, config.GatewayConfig) {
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

func (m OnboardingModel) validateSelectedGateway() error {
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

func (m OnboardingModel) proposedConfig() *config.Config {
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

func (m *OnboardingModel) refreshDiff() {
	var lines []tui.DiffLine
	cfgPath := homepath.Tilde(m.state.configPath, m.state.homeDir)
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
	profPath := homepath.Tilde(config.ProfileFilePath(m.state.configDir, "default"), m.state.homeDir)
	lines = append(lines, tui.DiffLine{
		Kind:    tui.DiffAdded,
		Section: "profile",
		Label:   profPath,
		Detail:  "agent=" + nonEmpty(m.selectedHarness, "claude"),
	})
	if m.gwConfigured && m.gwName != "" {
		detail := "preset=" + nonEmpty(m.gwPreset, "custom")
		if m.gwSecretValue != "" {
			secPath := homepath.Tilde(filepath.Join(m.state.configDir, "secrets", m.gwStore+".enc.yaml"), m.state.homeDir)
			lines = append(lines, tui.DiffLine{
				Kind:    tui.DiffAdded,
				Section: "secret",
				Label:   secPath,
				Detail:  "encrypt key " + m.gwKey + " (no plaintext)",
			})
		}
		lines = append(lines, tui.DiffLine{Kind: tui.DiffAdded, Section: "gateway", Label: m.gwName, Detail: detail})
	}
	m.diffView.SetLines(lines)
}

func (m OnboardingModel) applyOnboarding() (OnboardingModel, tea.Cmd) {
	if m.state.cfg != nil {
		if m.state.cfg.LegacyMonolithic {
			m.errMsg = "existing config uses legacy layout; run 'aide config migrate' first"
			return m, nil
		}
		if m.state.cfg.NeedsGatewayMigration {
			m.errMsg = "existing config needs gateway migration; run 'aide config migrate --write' first"
			return m, nil
		}
	}
	if config.HasConfigFiles(m.state.configDir) && !m.forceOverwrite {
		m.errMsg = "Existing config detected — destructive reset disabled. Press f to allow full-directory backup & reset, or switch to 2:Profiles."
		return m, nil
	}

	m.applying = true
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
	secretVal := m.gwSecretValue
	recip := m.selectedRecip

	return m, func() tea.Msg {
		var notes []string
		if forceOverwrite {
			backupDir, backedUp, berr := config.BackupConfigDir(configDir, stateDir, time.Now())
			if berr != nil {
				return onboardAppliedMsg{err: fmt.Errorf("backing up existing config: %w", berr)}
			}
			if len(backedUp) > 0 {
				notes = append(notes, fmt.Sprintf("Backed up %d file(s) to %s", len(backedUp), backupDir))
			}
		}

		restoreSecret := func() error { return nil }
		if gwConfigured && secretVal != "" {
			secretsDir := filepath.Join(configDir, "secrets")
			mgr := secrets.NewManager(secretsDir, "")
			rest, err := mgr.ReplaceKey(gwStore, secretsDir, gwKey, secretVal, recip)
			if err != nil {
				return onboardAppliedMsg{err: fmt.Errorf("encrypting secret %s/%s: %w", gwStore, gwKey, err)}
			}
			restoreSecret = rest
		}

		if err := os.MkdirAll(configDir, 0o750); err != nil {
			_ = restoreSecret()
			return onboardAppliedMsg{err: fmt.Errorf("creating config dir: %w", err)}
		}
		if err := config.WriteConfigTo(newCfg, configPath); err != nil {
			_ = restoreSecret()
			return onboardAppliedMsg{err: fmt.Errorf("writing config: %w", err)}
		}

		notes = append(notes, "Wrote "+configPath)
		if gwConfigured && gwName != "" {
			notes = append(notes, "Run 'aide gateway sync' to fetch models, or launch 'aide' to sync automatically")
		}

		return onboardAppliedMsg{summary: strings.Join(notes, "; ")}
	}
}

// View renders the active onboarding wizard step.
func (m OnboardingModel) View(width, _ int) string {
	maxW := max(width, 16)
	var lines []string

	stepNames := []string{"1. Age Key", "2. Default Harness", "3. Gateway (Optional)", "4. Review & Write", "Complete"}
	title := fmt.Sprintf("Onboarding Wizard — Step %s", stepNames[min(int(m.step), len(stepNames)-1)])
	lines = append(lines, formatSectionHeader(m.theme, title, maxW))

	switch {
	case m.errMsg != "":
		lines = append(lines, tui.Banner{Level: tui.BannerError, Prefix: "!", Message: m.errMsg}.Render(m.theme, maxW))
	case m.infoMsg != "":
		lines = append(lines, tui.Banner{Level: tui.BannerInfo, Prefix: "i", Message: m.infoMsg}.Render(m.theme, maxW))
	case m.state.configExists && !m.forceOverwrite && m.step != onboardStepDone:
		lines = append(lines, tui.Banner{
			Level:   tui.BannerWarn,
			Prefix:  "!",
			Message: "Existing config detected — destructive reset disabled. Press f on Review to allow full-directory backup & reset, or switch to 2:Profiles.",
		}.Render(m.theme, maxW))
	}

	if m.inputKind == onboardInputSecret {
		lines = append(lines, m.theme.Text.Render(tui.Truncate("Gateway "+m.gwName+" -> store "+m.gwStore+" key "+m.gwKey, maxW)))
		lines = append(lines, tui.Truncate(m.secretInput.View(), maxW))
		lines = append(lines, tui.RenderKeyHints(m.theme, "Enter:encrypt & continue  Esc:cancel", maxW))
		return strings.Join(lines, "\n")
	}
	if m.inputKind != onboardInputNone {
		lines = append(lines, m.kvInput.View(maxW))
		return strings.Join(lines, "\n")
	}

	gutter := ""
	if !m.theme.NoColor {
		gutter = m.theme.StatusInfo.Render("▎ ")
	}

	switch m.step {
	case onboardStepAge:
		idDesc := "none detected (press g to generate or Enter to continue with native agent login)"
		if m.ageIdentity != nil {
			switch m.ageIdentity.Source {
			case secrets.SourceYubiKey:
				idDesc = "YubiKey plugin detected (enter age1yubikey1... recipient with e)"
			case secrets.SourceEnvKey:
				idDesc = "SOPS_AGE_KEY"
			case secrets.SourceEnvKeyFile:
				idDesc = "SOPS_AGE_KEY_FILE: " + m.ageIdentity.KeyData
			case secrets.SourceDefaultFile:
				idDesc = "keys file: " + m.ageIdentity.KeyData
			}
		}
		lines = append(lines, m.theme.Text.Render(tui.Truncate("Identity: "+idDesc, maxW)))
		lines = append(lines, m.ageList.View())
		if sel, ok := m.ageList.SelectedItem(); ok {
			src := sel.Description
			for _, r := range m.recipients {
				if r.PublicKey == sel.ID {
					src = homepath.Tilde(r.Source, m.state.homeDir)
					break
				}
			}
			lines = append(lines, tui.RenderDivider(m.theme, maxW))
			lines = append(lines, tui.Truncate(gutter+m.theme.Title.Render("Public key: ")+m.theme.Text.Render(sel.ID), maxW))
			lines = append(lines, tui.Truncate(gutter+m.theme.Title.Render("Source:     ")+m.theme.Muted.Render(src), maxW))
		}
		lines = append(lines, tui.RenderKeyHints(m.theme, "g:generate key  e:enter age1...  Enter/n:next  /:filter", maxW))

	case onboardStepHarness:
		lines = append(lines, m.theme.Text.Render(tui.Truncate("Pick default agent harness (selected: "+nonEmpty(m.selectedHarness, "none")+"):", maxW)))
		lines = append(lines, m.harnessList.View())
		if sel, ok := m.harnessList.SelectedItem(); ok {
			lines = append(lines, tui.RenderDivider(m.theme, maxW))
			badge := nonEmpty(sel.Badge, "binary check")
			lines = append(lines, tui.Truncate(gutter+m.theme.Title.Render(sel.Title+" ["+badge+"]: ")+m.theme.Muted.Render(nonEmpty(sel.Description, "AI coding harness")), maxW))
			reachHelp := "Sets default_agent in ~/.config/aide/config.yaml."
			switch {
			case strings.Contains(sel.Description, "reach: slot"):
				reachHelp = "reach: slot — routes through 1 active LLM gateway; sets default_agent in config.yaml."
			case strings.Contains(sel.Description, "reach: multi"):
				reachHelp = "reach: multi — supports multiple simultaneous LLM gateways; sets default_agent."
			case strings.Contains(sel.Description, "reach: none"):
				reachHelp = "reach: none — uses native agent login; sets default_agent in config.yaml."
			}
			lines = append(lines, tui.Truncate(gutter+m.theme.Muted.Render(reachHelp), maxW))
		}
		lines = append(lines, tui.RenderKeyHints(m.theme, "Enter/n:select & next  b:back  /:filter", maxW))

	case onboardStepGateway:
		lines = append(lines, m.theme.Text.Render(tui.Truncate("Select an LLM gateway preset or skip:", maxW)))
		lines = append(lines, m.gwList.View())
		if sel, ok := m.gwList.SelectedItem(); ok {
			lines = append(lines, tui.RenderDivider(m.theme, maxW))
			if sel.ID == "skip" {
				lines = append(lines, tui.Truncate(gutter+m.theme.Title.Render("Skip gateway setup: ")+m.theme.Muted.Render("Uses your agent's native OAuth/API login without a gateway."), maxW))
				lines = append(lines, tui.Truncate(gutter+m.theme.Muted.Render("Press Enter or s to continue to Review & Write."), maxW))
			} else {
				badge := nonEmpty(sel.Badge, "preset")
				lines = append(lines, tui.Truncate(gutter+m.theme.Title.Render(sel.Title+" ["+badge+"]: ")+m.theme.Muted.Render(nonEmpty(sel.Description, "Gateway preset")), maxW))
				lines = append(lines, tui.Truncate(gutter+m.theme.Muted.Render("Press Enter to configure this preset, or s to skip."), maxW))
			}
		}
		lines = append(lines, tui.RenderKeyHints(m.theme, "Enter:configure  s:skip  b:back  /:filter", maxW))

	case onboardStepReview:
		forceFlag := m.theme.Muted.Render("[ ]")
		if m.forceOverwrite {
			forceFlag = m.theme.StatusOK.Render("[x]")
		}
		if m.theme.NoColor {
			fRaw := "[ ]"
			if m.forceOverwrite {
				fRaw = "[x]"
			}
			lines = append(lines, m.theme.Text.Render(tui.Truncate(fmt.Sprintf("%s overwrite existing with full backup (f)", fRaw), maxW)))
		} else {
			optLine := fmt.Sprintf("%s %s %s",
				forceFlag,
				m.theme.Text.Render("overwrite existing with full backup"),
				m.theme.KeyBadge.Render("(f)"),
			)
			lines = append(lines, tui.Truncate(optLine, maxW))
		}
		lines = append(lines, tui.RenderDivider(m.theme, maxW))
		lines = append(lines, m.diffView.View())
		if m.applying {
			lines = append(lines, m.theme.StatusInfo.Render(tui.Truncate("Writing configuration and encrypting secrets...", maxW)))
		} else {
			lines = append(lines, tui.RenderKeyHints(m.theme, "Enter/a:apply  f:force  b:back", maxW))
		}

	case onboardStepDone:
		lines = append(lines, m.theme.StatusOK.Render(tui.Truncate("Onboarding complete!", maxW)))
		lines = append(lines, tui.RenderDivider(m.theme, maxW))
		for _, w := range tui.WrapText(m.applyResult, max(maxW-2, 16)) {
			lines = append(lines, tui.Truncate(gutter+m.theme.Text.Render(w), maxW))
		}
		lines = append(lines, tui.RenderKeyHints(m.theme, "2:Profiles  3:Capabilities  4:Provision/Doctor  5:Usage  r:restart wizard", maxW))
	}
	return strings.Join(lines, "\n")
}
