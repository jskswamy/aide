package dashboard

import (
	"fmt"
	"slices"
	"strings"

	tea "charm.land/bubbletea/v2"
	"github.com/jskswamy/aide/internal/config"
	"github.com/jskswamy/aide/internal/gatewaypreset"
	"github.com/jskswamy/aide/internal/secrets"
	"github.com/jskswamy/aide/internal/tui"
	zone "github.com/lrstanley/bubblezone/v2"
)

type providersModel struct {
	state      *dashboardState
	theme      tui.Theme
	list       tui.FilterList
	editing    bool
	editName   string
	sheet      tui.PropertySheet
	errMsg     string
	infoMsg    string
	zonePrefix string
	width      int
	height     int
}

func newProvidersModel(state *dashboardState, theme tui.Theme) providersModel {
	fl := tui.NewFilterList(theme, nil)
	fl.EmptyText = "(no AI providers configured; press a to add a provider)"
	return providersModel{
		state:      state,
		theme:      theme,
		list:       fl,
		sheet:      tui.NewPropertySheet(theme),
		zonePrefix: "prov-",
		width:      76,
		height:     18,
	}
}

func (m *providersModel) SetSize(w, h int) {
	m.width = max(w, 16)
	m.height = max(h, 4)
	m.list.SetSize(m.width, max(m.height-8, 3))
}

func (m providersModel) IsCapturingInput() bool {
	return m.sheet.IsEditing() || m.list.IsFiltering()
}

func (m *providersModel) HandleEsc() bool {
	if m.sheet.IsEditing() {
		var cmd tea.Cmd
		m.sheet, cmd = m.sheet.Update(tea.KeyPressMsg{Code: tea.KeyEsc})
		_ = cmd
		return true
	}
	if m.editing {
		m.editing = false
		m.editName = ""
		m.sheet.SetRows(nil)
		return true
	}
	if m.list.IsFiltering() || m.list.FilterValue() != "" {
		m.list.ClearFilter()
		return true
	}
	return false
}

func (m *providersModel) SyncFromState(activeProfile string) {
	m.sheet.SetPathContext(m.state.homeDir, m.state.cwd)
	cfg := m.state.draftConfig()
	if cfg == nil || activeProfile == "" {
		m.list.SetItems(nil)
		m.sheet.SetRows(nil)
		return
	}
	ctx, ok := cfg.Contexts[activeProfile]
	if !ok {
		m.list.SetItems(nil)
		m.sheet.SetRows(nil)
		return
	}

	h := cfg.HarnessOf(ctx.Agent)
	gwNames := sortedMapKeys(ctx.Gateways)
	items := make([]tui.ListItem, 0, len(gwNames))
	for _, name := range gwNames {
		gw := ctx.Gateways[name]
		presetLabel := nonEmpty(gw.Preset, "Custom Endpoint")
		u := nonEmpty(gw.URL, gw.BaseURL)
		if p, found := gatewaypreset.Lookup(gw.Preset); found && u == "" {
			u = p.BaseURL
		}
		keyStatus := providerKeyStateLabel(providerKeyState(m.state, gw))
		desc := u
		if sw := gw.SwitchSpec(); sw != nil {
			desc = "region: " + nonEmpty(gw.Region, "unset")
			if sw.Capability != "" {
				desc += " · uses " + sw.Capability + " tool"
			}
		} else if gw.Store != "" && gw.Key != "" {
			desc = strings.TrimSpace(fmt.Sprintf("%s  (%s:%s)", desc, gw.Store, gw.Key))
		}
		var badges []string
		if ctx.GatewayChoice[h] == name {
			badges = append(badges, "active")
		}
		badges = append(badges, keyStatus)
		items = append(items, tui.ListItem{
			ID:          name,
			Title:       fmt.Sprintf("%s [%s]", name, presetLabel),
			Description: desc,
			Badge:       strings.Join(badges, " · "),
		})
	}
	m.list.SetItems(items)

	if m.editing {
		if _, exists := ctx.Gateways[m.editName]; !exists {
			m.editing = false
			m.editName = ""
			m.sheet.SetRows(nil)
		} else {
			m.syncEditSheet(activeProfile)
		}
	}
}

func (m *providersModel) selectByID(name string) {
	for i, it := range m.list.Items() {
		if it.ID == name {
			m.list.SetCursor(i)
			return
		}
	}
}

func (m *providersModel) syncEditSheet(activeProfile string) {
	cfg := m.state.draftConfig()
	if cfg == nil {
		return
	}
	ctx, ok := cfg.Contexts[activeProfile]
	if !ok {
		return
	}
	gw, exists := ctx.Gateways[m.editName]
	if !exists {
		m.sheet.SetRows(nil)
		return
	}
	ro := m.state.isReadOnly()
	gwName := m.editName
	presetObj, isPreset := gatewaypreset.Lookup(gw.Preset)
	isSwitch := isPreset && presetObj.Kind == gatewaypreset.KindProviderSwitch

	mutateGW := func(fn func(g *config.GatewayConfig) error) error {
		return m.state.mutateProfile(activeProfile, func(c *config.Context) error {
			cur, ok := c.Gateways[gwName]
			if !ok {
				return fmt.Errorf("provider %q not found", gwName)
			}
			if err := fn(&cur); err != nil {
				return err
			}
			c.Gateways[gwName] = cur
			return nil
		})
	}

	var rows []tui.PropertyRow
	rows = append(rows, tui.PropertyRow{
		ID:       "pv-preset",
		Kind:     tui.RowCycle,
		Label:    "Preset",
		Value:    nonEmpty(gw.Preset, "custom"),
		Options:  gatewayPresetOptions(),
		ReadOnly: ro,
		OnCycle: func(val string) error {
			return mutateGW(func(g *config.GatewayConfig) error {
				if val == "custom" {
					g.Preset = ""
					g.Region = ""
					g.Project = ""
					return nil
				}
				p, found := gatewaypreset.Lookup(val)
				if !found {
					return fmt.Errorf("unknown preset %q", val)
				}
				g.Preset = p.Name
				switch p.Kind {
				case gatewaypreset.KindProviderSwitch:
					g.Store = ""
					g.Key = ""
					g.URL = ""
					g.BaseURL = ""
					g.NoAuth = false
					g.API = ""
				case gatewaypreset.KindKeylessLoopback:
					g.Store = ""
					g.Key = ""
					g.NoAuth = true
					g.URL = p.BaseURL
					g.BaseURL = p.BaseURL
					g.API = string(p.API)
				case gatewaypreset.KindStaticKey:
					g.NoAuth = false
					g.URL = p.BaseURL
					g.BaseURL = p.BaseURL
					g.API = string(p.API)
				}
				return nil
			})
		},
	})

	if !isSwitch {
		urlVal := nonEmpty(gw.URL, gw.BaseURL)
		rows = append(rows,
			tui.PropertyRow{
				ID:          "pv-url",
				Kind:        tui.RowText,
				Label:       "Endpoint URL",
				Value:       urlVal,
				Placeholder: "https://api.anthropic.com",
				ReadOnly:    ro,
				OnSubmit: func(val string) error {
					trimmed := strings.TrimSpace(val)
					return mutateGW(func(g *config.GatewayConfig) error {
						g.URL = trimmed
						g.BaseURL = trimmed
						return nil
					})
				},
			},
			tui.PropertyRow{
				ID:       "pv-noauth",
				Kind:     tui.RowToggle,
				Label:    "No Auth Required",
				BoolVal:  gw.NoAuth,
				ReadOnly: ro,
				OnToggle: func(val bool) error {
					return mutateGW(func(g *config.GatewayConfig) error {
						g.NoAuth = val
						if val {
							g.Store = ""
							g.Key = ""
						}
						return nil
					})
				},
			},
		)
		if !gw.NoAuth {
			storeName := nonEmpty(gw.Store, nonEmpty(ctx.Secret, "default"))
			availText := "(none)"
			if sp, err := safeSecretStorePath(m.state.configDir, storeName); err == nil {
				if names, known := secrets.KeyNames(sp); known && len(names) > 0 {
					availText = strings.Join(names, ", ")
				}
			}
			rows = append(rows,
				tui.PropertyRow{
					ID:          "pv-store-key",
					Kind:        tui.RowText,
					Label:       "Vault Entry (store:key)",
					Value:       formatStoreKey(gw.Store, gw.Key),
					Placeholder: storeName + ":api_token",
					ReadOnly:    ro,
					OnSubmit: func(val string) error {
						ns, nk, err := parseStoreKey(val, nonEmpty(ctx.Secret, "default"))
						if err != nil {
							return err
						}
						os, okKey := gw.Store, gw.Key
						if m.state.stage != nil && os != "" && okKey != "" && ns != "" && nk != "" && (os != ns || okKey != nk) {
							shared := isSecretKeyShared(m.state.draftConfig(), activeProfile, gwName, os, okKey)
							m.state.stage.MigrateSecretKey(os, okKey, ns, nk, shared)
						}
						return mutateGW(func(g *config.GatewayConfig) error {
							g.Store = ns
							g.Key = nk
							return nil
						})
					},
				},
				tui.PropertyRow{
					ID:       "pv-avail",
					Kind:     tui.RowAction,
					Label:    "Saved Keys in Vault",
					Value:    availText,
					ReadOnly: true,
				},
			)
		}
	}

	if isSwitch && presetObj.Switch != nil && presetObj.Switch.RegionEnv != "" {
		rows = append(rows, tui.PropertyRow{
			ID:          "pv-region",
			Kind:        tui.RowText,
			Label:       "Cloud Region",
			Value:       gw.Region,
			Placeholder: "us-east-1",
			ReadOnly:    ro,
			OnSubmit: func(val string) error {
				return mutateGW(func(g *config.GatewayConfig) error {
					g.Region = strings.TrimSpace(val)
					return nil
				})
			},
		})
	}
	if isSwitch && presetObj.Switch != nil && presetObj.Switch.ProjectEnv != "" {
		rows = append(rows, tui.PropertyRow{
			ID:          "pv-project",
			Kind:        tui.RowText,
			Label:       "Cloud Project",
			Value:       gw.Project,
			Placeholder: "my-gcp-project",
			ReadOnly:    ro,
			OnSubmit: func(val string) error {
				return mutateGW(func(g *config.GatewayConfig) error {
					g.Project = strings.TrimSpace(val)
					return nil
				})
			},
		})
	}

	rows = append(rows, tui.PropertyRow{
		ID:          "pv-model",
		Kind:        tui.RowText,
		Label:       "Default Model",
		Value:       gw.Model,
		Placeholder: "(agent default)",
		ReadOnly:    ro,
		OnSubmit: func(val string) error {
			return mutateGW(func(g *config.GatewayConfig) error {
				g.Model = strings.TrimSpace(val)
				return nil
			})
		},
	})
	m.sheet.SetRows(rows)
}

func (m *providersModel) toggleActive(activeProfile string) {
	if m.state.isReadOnly() {
		m.errMsg = m.state.stage.ReadOnlyReason()
		return
	}
	it, ok := m.list.SelectedItem()
	if !ok {
		return
	}
	cfg := m.state.draftConfig()
	if cfg == nil {
		return
	}
	ctx, ok := cfg.Contexts[activeProfile]
	if !ok {
		return
	}
	h := cfg.HarnessOf(ctx.Agent)
	if h == "" {
		m.errMsg = "Set profile AI agent before choosing active provider"
		return
	}
	if err := m.state.mutateProfile(activeProfile, func(c *config.Context) error {
		if c.GatewayChoice == nil {
			c.GatewayChoice = map[string]string{}
		}
		if c.GatewayChoice[h] == it.ID {
			delete(c.GatewayChoice, h)
			if len(c.GatewayChoice) == 0 {
				c.GatewayChoice = nil
			}
		} else {
			c.GatewayChoice[h] = it.ID
		}
		return nil
	}); err != nil {
		m.errMsg = err.Error()
		return
	}
	m.errMsg = ""
	m.infoMsg = fmt.Sprintf("Updated active provider for %s", activeProfile)
	m.SyncFromState(activeProfile)
}

func (m *providersModel) removeSelected(activeProfile string) {
	if m.state.isReadOnly() {
		m.errMsg = m.state.stage.ReadOnlyReason()
		return
	}
	it, ok := m.list.SelectedItem()
	if !ok {
		return
	}
	if err := m.state.mutateProfile(activeProfile, func(c *config.Context) error {
		delete(c.Gateways, it.ID)
		if len(c.Gateways) == 0 {
			c.Gateways = nil
		}
		for h, ch := range c.GatewayChoice {
			if ch == it.ID {
				delete(c.GatewayChoice, h)
			}
		}
		if len(c.GatewayChoice) == 0 {
			c.GatewayChoice = nil
		}
		return nil
	}); err != nil {
		m.errMsg = err.Error()
		return
	}
	m.errMsg = ""
	m.infoMsg = fmt.Sprintf("Removed provider %q", it.ID)
	m.SyncFromState(activeProfile)
}

func (m *providersModel) missingToolForSelected(activeProfile string) string {
	cfg := m.state.draftConfig()
	it, ok := m.list.SelectedItem()
	if !ok || cfg == nil {
		return ""
	}
	ctx, ok := cfg.Contexts[activeProfile]
	if !ok {
		return ""
	}
	gw, ok := ctx.Gateways[it.ID]
	if !ok {
		return ""
	}
	if sw := gw.SwitchSpec(); sw != nil && sw.Capability != "" {
		if !slices.Contains(ctx.Capabilities, sw.Capability) {
			return sw.Capability
		}
	}
	return ""
}

func (m *providersModel) enableRequiredTool(activeProfile, toolName string) {
	if m.state.isReadOnly() || toolName == "" {
		return
	}
	if err := m.state.mutateProfile(activeProfile, func(c *config.Context) error {
		if !slices.Contains(c.Capabilities, toolName) {
			c.Capabilities = append(slices.Clone(c.Capabilities), toolName)
			slices.Sort(c.Capabilities)
		}
		return nil
	}); err != nil {
		m.errMsg = err.Error()
		return
	}
	m.errMsg = ""
	m.infoMsg = fmt.Sprintf("Enabled %q tool on %s", toolName, activeProfile)
	m.SyncFromState(activeProfile)
}

func (m providersModel) Update(msg tea.Msg, activeProfile string) (providersModel, tea.Cmd) {
	if m.editing {
		prevRev := m.state.stageRevision()
		var cmd tea.Cmd
		m.sheet, cmd = m.sheet.Update(msg)
		if m.sheet.ErrMsg() != "" {
			m.errMsg = m.sheet.ErrMsg()
		} else if m.state.stageRevision() != prevRev {
			m.errMsg = ""
			m.SyncFromState(activeProfile)
		}
		return m, cmd
	}

	if mm, ok := msg.(tea.MouseMsg); ok {
		if !m.list.IsFiltering() {
			if mc, isClick := mm.(tea.MouseClickMsg); isClick && mc.Button == tea.MouseLeft && zone.DefaultManager != nil {
				if zone.Get(m.zonePrefix + "add").InBounds(mm) {
					return m, func() tea.Msg { return openAddProviderModalMsg{} }
				}
				if zone.Get(m.zonePrefix + "set-key").InBounds(mm) {
					if it, ok := m.list.SelectedItem(); ok {
						return m, func() tea.Msg { return openTokenModalMsg{gwName: it.ID} }
					}
				}
				if zone.Get(m.zonePrefix + "set-active").InBounds(mm) {
					m.toggleActive(activeProfile)
					return m, nil
				}
				if zone.Get(m.zonePrefix + "enable-tool").InBounds(mm) {
					if need := m.missingToolForSelected(activeProfile); need != "" {
						m.enableRequiredTool(activeProfile, need)
						return m, nil
					}
				}
			}
		}
		var cmd tea.Cmd
		m.list, _, cmd = m.list.Update(mm)
		return m, cmd
	}

	km, ok := msg.(tea.KeyPressMsg)
	if !ok {
		if m.list.IsFiltering() {
			var cmd tea.Cmd
			m.list, _, cmd = m.list.Update(msg)
			return m, cmd
		}
		return m, nil
	}

	if !m.list.IsFiltering() {
		switch km.String() {
		case "a":
			return m, func() tea.Msg { return openAddProviderModalMsg{} }
		case " ", "s":
			m.toggleActive(activeProfile)
			return m, nil
		case "enter":
			if it, ok := m.list.SelectedItem(); ok {
				cfg := m.state.draftConfig()
				if cfg != nil {
					if gw, exists := cfg.Contexts[activeProfile].Gateways[it.ID]; exists && !gw.NoAuth && gw.SwitchSpec() == nil && gw.Store != "" && gw.Key != "" {
						return m, func() tea.Msg { return openTokenModalMsg{gwName: it.ID} }
					}
				}
				m.editing = true
				m.editName = it.ID
				m.syncEditSheet(activeProfile)
			}
			return m, nil
		case "K":
			if it, ok := m.list.SelectedItem(); ok {
				return m, func() tea.Msg { return openTokenModalMsg{gwName: it.ID} }
			}
			return m, nil
		case "e":
			if need := m.missingToolForSelected(activeProfile); need != "" {
				m.enableRequiredTool(activeProfile, need)
				return m, nil
			}
			if it, ok := m.list.SelectedItem(); ok {
				m.editing = true
				m.editName = it.ID
				m.syncEditSheet(activeProfile)
			}
			return m, nil
		case "E":
			if it, ok := m.list.SelectedItem(); ok {
				m.editing = true
				m.editName = it.ID
				m.syncEditSheet(activeProfile)
			}
			return m, nil
		case "d", "x", "backspace", "delete":
			m.removeSelected(activeProfile)
			return m, nil
		}
	}

	var cmd tea.Cmd
	m.list, _, cmd = m.list.Update(km)
	return m, cmd
}

func (m providersModel) View(width, height int, activeProfile string) string {
	maxW := max(width, 16)
	var lines []string

	if m.editing {
		lines = append(lines, formatSectionHeader(m.theme, fmt.Sprintf("AI Providers & Keys › %s › %s (Esc:back)", activeProfile, m.editName), maxW))
		if m.errMsg != "" {
			lines = append(lines, tui.Banner{Level: tui.BannerError, Prefix: "!", Message: m.errMsg}.Render(m.theme, maxW))
		}
		sheetH := max(height-len(lines)-2, 4)
		lines = append(lines, clampBody(m.sheet.View(maxW, sheetH), maxW, sheetH))
		lines = append(lines, tui.RenderKeyHints(m.theme, "j/k:row  ←/→/Space:toggle  Enter:edit  Esc:provider list", maxW))
		return strings.Join(lines, "\n")
	}

	addBtn := m.theme.KeyBadge.Render("[+ Add Provider (a)]")
	if zone.DefaultManager != nil {
		addBtn = zone.Mark(m.zonePrefix+"add", addBtn)
	}
	head := formatSectionHeader(m.theme, "AI Providers & Keys › "+activeProfile, max(maxW-22, 12))
	lines = append(lines, joinLR(head, addBtn, maxW))
	lines = append(lines, m.theme.Muted.Render(tui.Truncate("API endpoints and encrypted vault keys for "+activeProfile+".", maxW)))

	if m.errMsg != "" {
		lines = append(lines, tui.Banner{Level: tui.BannerError, Prefix: "!", Message: m.errMsg}.Render(m.theme, maxW))
	} else if m.infoMsg != "" {
		lines = append(lines, tui.Banner{Level: tui.BannerInfo, Prefix: "i", Message: m.infoMsg}.Render(m.theme, maxW))
	}

	if need := m.missingToolForSelected(activeProfile); need != "" {
		enBtn := m.theme.KeyBadge.Render("[Enable " + need + " (e)]")
		if zone.DefaultManager != nil {
			enBtn = zone.Mark(m.zonePrefix+"enable-tool", enBtn)
		}
		warn := tui.Banner{Level: tui.BannerWarn, Prefix: "!", Message: fmt.Sprintf("Selected provider needs the %q tool enabled", need)}.Render(m.theme, max(maxW-20, 12))
		lines = append(lines, joinLR(warn, enBtn, maxW))
	}

	// Quick action bar for selected provider.
	if it, ok := m.list.SelectedItem(); ok {
		setAct := m.theme.KeyBadge.Render("[Set Active (Space)]")
		setKey := ""
		cfg := m.state.draftConfig()
		if cfg != nil {
			if gw, exists := cfg.Contexts[activeProfile].Gateways[it.ID]; exists && !gw.NoAuth && gw.SwitchSpec() == nil && gw.Store != "" && gw.Key != "" {
				lbl := "[Set API Key (Enter)]"
				if providerKeyState(m.state, gw) != keyStateMissing {
					lbl = "[Update Key (Enter)]"
				}
				setKey = m.theme.StatusInfo.Render(lbl)
				if zone.DefaultManager != nil {
					setKey = zone.Mark(m.zonePrefix+"set-key", setKey)
				}
			}
		}
		if zone.DefaultManager != nil {
			setAct = zone.Mark(m.zonePrefix+"set-active", setAct)
		}
		bar := setAct
		if setKey != "" {
			bar += "  " + setKey
		}
		lines = append(lines, tui.Truncate(bar, maxW))
	}

	listH := max(height-countRenderedLines(lines)-1, 3)
	fl := m.list
	fl.SetSize(maxW, listH)
	lines = append(lines, fl.View())
	lines = append(lines, tui.RenderKeyHints(m.theme, "j/k:move  Space/s:set active  Enter/K:set key  E:edit details  a:+add  d:remove  Esc:sidebar", maxW))
	return strings.Join(lines, "\n")
}

func gatewayPresetOptions() []string {
	all := gatewaypreset.All()
	opts := make([]string, 0, len(all)+1)
	opts = append(opts, "custom")
	for _, p := range all {
		opts = append(opts, p.Name)
	}
	return opts
}

func formatStoreKey(store, key string) string {
	if store == "" && key == "" {
		return ""
	}
	if store == "" {
		return key
	}
	if key == "" {
		return store + ":"
	}
	return store + ":" + key
}

func parseStoreKey(raw, defaultStore string) (string, string, error) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return "", "", nil
	}
	var store, key string
	if s, k, ok := strings.Cut(trimmed, ":"); ok {
		store = strings.TrimSpace(s)
		key = strings.TrimSpace(k)
	} else {
		store = nonEmpty(defaultStore, "default")
		key = trimmed
	}
	if err := validateSecretStoreName(store); err != nil {
		return "", "", err
	}
	if key == "" {
		return "", "", fmt.Errorf("key name cannot be empty (use store:KEY)")
	}
	if !isValidSecretKeyIdent(key) {
		return "", "", fmt.Errorf("invalid key name %q (must start with letter or '_' and use letters, digits, or '_')", key)
	}
	return store, key, nil
}

func isValidSecretKeyIdent(k string) bool {
	if k == "" {
		return false
	}
	for i, r := range k {
		isLetter := (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || r == '_'
		isDigit := r >= '0' && r <= '9'
		if i == 0 && !isLetter {
			return false
		}
		if i > 0 && !isLetter && !isDigit {
			return false
		}
	}
	return true
}

func isSecretKeyShared(cfg *config.Config, excludeProf, excludeGW, store, key string) bool {
	if cfg == nil {
		return false
	}
	for pName, ctx := range cfg.Contexts {
		for gName, gw := range ctx.Gateways {
			if pName == excludeProf && gName == excludeGW {
				continue
			}
			if !gw.NoAuth && gw.Store == store && gw.Key == key {
				return true
			}
		}
	}
	return false
}
