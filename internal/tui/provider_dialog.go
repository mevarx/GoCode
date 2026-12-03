package tui

import (
	"context"
	"fmt"
	"strings"

	"charm.land/bubbles/v2/list"
	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"

	"github.com/mevarx/GoCode/internal/config"
	"github.com/mevarx/GoCode/internal/provider"
)

type providerWizardStep int

const (
	providerStepSelect providerWizardStep = iota
	providerStepPingAsk
	providerStepPinging
	providerStepPingResult
	providerStepModel
)

type providerItem struct {
	status provider.ProviderStatus
}

func (i providerItem) Title() string {
	if i.status.Active {
		return "● " + i.status.Name
	}
	return "  " + i.status.Name
}

func (i providerItem) Description() string {
	var parts []string
	if i.status.StatusDetail != "" {
		parts = append(parts, i.status.StatusDetail)
	}
	if i.status.DefaultModel != "" {
		parts = append(parts, "default: "+i.status.DefaultModel)
	}
	if len(parts) == 0 {
		return "provider"
	}
	return strings.Join(parts, " · ")
}

func (i providerItem) FilterValue() string {
	return i.status.Name + " " + i.status.StatusDetail + " " + i.status.DefaultModel
}

type providerModelItem struct {
	model     string
	isDefault bool
}

func (i providerModelItem) Title() string {
	if i.isDefault {
		return "★ " + i.model
	}
	return "  " + i.model
}

func (i providerModelItem) Description() string {
	if i.isDefault {
		return "configured default model"
	}
	return "available model"
}

func (i providerModelItem) FilterValue() string { return i.model }

type providerPingMsg struct {
	providerName string
	seq          int
	res          provider.PingResult
}

type providerWizard struct {
	step             providerWizardStep
	providerList     list.Model
	providerItems    []list.Item
	chosen           string
	chosenStatus     provider.ProviderStatus
	pingSeq          int
	pingRes          provider.PingResult
	modelList        list.Model
	modelItems       []list.Item
	lockDefaultProv  bool
	saveDefaultModel bool
}

func (m *Model) openProviderPicker() {
	m.clearCompletion()
	m.closeSlashCompletion()
	m.closeHelpPopup()
	m.closeFileCompletion()

	var items []list.Item
	if m.registry != nil {
		for _, st := range m.registry.Statuses() {
			items = append(items, providerItem{status: st})
		}
	}
	w, h := pickerFrame(m.width, m.height)
	w = min(64, max(34, w))
	h = min(16, max(8, h))

	pl := newFuzzyList(items, "Select Provider", "provider", "type to filter providers", "select", w, h)
	m.providerWiz = providerWizard{
		step:          providerStepSelect,
		providerList:  pl,
		providerItems: items,
	}
	m.overlays.push(overlayProvider)
}

func (m *Model) closeProviderPicker() {
	m.overlays.pop(overlayProvider)
}

func (m *Model) resizeProviderPicker() {
	if !m.overlays.has(overlayProvider) {
		return
	}
	w, h := pickerFrame(m.width, m.height)
	w = min(64, max(34, w))
	h = min(16, max(8, h))
	m.providerWiz.providerList.SetSize(w, h)
	if len(m.providerWiz.modelItems) > 0 {
		m.providerWiz.modelList.SetSize(w, min(14, h))
	}
}

func (m *Model) startProviderPing(name string) tea.Cmd {
	m.providerWiz.pingSeq++
	seq := m.providerWiz.pingSeq
	m.providerWiz.step = providerStepPinging
	m.providerWiz.pingRes = provider.PingResult{}
	if m.registry == nil {
		return func() tea.Msg {
			return providerPingMsg{
				providerName: name,
				seq:          seq,
				res:          provider.PingResult{Err: fmt.Errorf("no provider registry configured")},
			}
		}
	}
	p := m.registry.Get(name)
	return func() tea.Msg {
		res := provider.PingProvider(context.Background(), p)
		return providerPingMsg{
			providerName: name,
			seq:          seq,
			res:          res,
		}
	}
}

func (m *Model) enterProviderModelStep(discovered []string) {
	pw := &m.providerWiz
	defModel := pw.chosenStatus.DefaultModel
	if defModel == "" && m.registry != nil {
		defModel = m.registry.DefaultModelFor(pw.chosen)
	}
	if defModel == "" && pw.chosen == m.providerName {
		defModel = m.modelName
	}

	seen := make(map[string]bool)
	var models []string
	if defModel != "" {
		seen[defModel] = true
		models = append(models, defModel)
	}
	for _, dm := range discovered {
		dm = strings.TrimSpace(dm)
		if dm == "" || seen[dm] {
			continue
		}
		seen[dm] = true
		models = append(models, dm)
	}
	// Include any cached models from the picker snapshot as fallback.
	for _, it := range m.modelPicker.Items() {
		if mi, ok := it.(ModelItem); ok && mi.Provider == pw.chosen && mi.Model != "" && !seen[mi.Model] {
			seen[mi.Model] = true
			models = append(models, mi.Model)
		}
	}
	if len(models) == 0 {
		models = []string{"default"}
	}

	items := make([]list.Item, 0, len(models))
	for _, mod := range models {
		items = append(items, providerModelItem{
			model:     mod,
			isDefault: mod == defModel,
		})
	}
	w, h := pickerFrame(m.width, m.height)
	w = min(64, max(34, w))
	h = min(14, max(8, h))
	ml := newFuzzyList(items, "Select Model · "+pw.chosen, "model", "filter models", "activate", w, h)
	pw.modelItems = items
	pw.modelList = ml
	pw.step = providerStepModel
}

func (m *Model) updateProviderPicker(msg tea.KeyPressMsg) (Model, tea.Cmd) {
	pw := &m.providerWiz
	key := msg.String()

	switch pw.step {
	case providerStepSelect:
		switch key {
		case "esc":
			if !pw.providerList.SettingFilter() {
				m.closeProviderPicker()
				return *m, nil
			}
		case "enter":
			if !pw.providerList.SettingFilter() {
				if sel, ok := pw.providerList.SelectedItem().(providerItem); ok {
					pw.chosen = sel.status.Name
					pw.chosenStatus = sel.status
					// Lock the initial provider automatically when fresh (!m.providerLocked),
					// or when re-choosing an already-locked default; otherwise opt-in.
					pw.lockDefaultProv = !m.providerLocked || sel.status.Name == m.providerName
					pw.saveDefaultModel = false
					pw.step = providerStepPingAsk
					return *m, nil
				}
			}
		case "up":
			pw.providerList.CursorUp()
			return *m, nil
		case "down", "ctrl+n":
			pw.providerList.CursorDown()
			return *m, nil
		}
		var cmd tea.Cmd
		pw.providerList, cmd = filterListUpdate(pw.providerList, pw.providerItems, msg)
		return *m, cmd

	case providerStepPingAsk:
		switch key {
		case "y", "Y", "enter":
			return *m, m.startProviderPing(pw.chosen)
		case "n", "N":
			pw.pingRes = provider.PingResult{}
			m.enterProviderModelStep(nil)
			return *m, nil
		case "esc":
			pw.step = providerStepSelect
			return *m, nil
		}
		return *m, nil

	case providerStepPinging:
		switch key {
		case "n", "N", "esc":
			pw.pingSeq++
			m.enterProviderModelStep(nil)
			return *m, nil
		}
		return *m, nil

	case providerStepPingResult:
		switch key {
		case "r", "R":
			return *m, m.startProviderPing(pw.chosen)
		case "c", "C", "enter":
			m.enterProviderModelStep(pw.pingRes.Models)
			return *m, nil
		case "esc":
			pw.step = providerStepSelect
			return *m, nil
		}
		return *m, nil

	case providerStepModel:
		switch key {
		case "esc":
			if !pw.modelList.SettingFilter() {
				pw.step = providerStepPingAsk
				return *m, nil
			}
		case "tab":
			pw.lockDefaultProv = !pw.lockDefaultProv
			return *m, nil
		case "ctrl+d":
			pw.saveDefaultModel = !pw.saveDefaultModel
			return *m, nil
		case "enter":
			if !pw.modelList.SettingFilter() {
				chosenModel := pw.chosenStatus.DefaultModel
				if sel, ok := pw.modelList.SelectedItem().(providerModelItem); ok {
					chosenModel = sel.model
				}
				m.closeProviderPicker()
				cmd := m.applyProviderSwitch(pw.chosen, chosenModel, pw.lockDefaultProv, pw.saveDefaultModel)
				return *m, cmd
			}
		case "up":
			pw.modelList.CursorUp()
			return *m, nil
		case "down", "ctrl+n":
			pw.modelList.CursorDown()
			return *m, nil
		}
		var cmd tea.Cmd
		pw.modelList, cmd = filterListUpdate(pw.modelList, pw.modelItems, msg)
		return *m, cmd
	}

	return *m, nil
}

// applyProviderSwitch switches the active provider and model mid-session cleanly:
// updates the registry, session + rebuilt system prompt (keeping chat history),
// clears stale quota/throughput telemetry, unlocks /model, and optionally persists
// default provider / default model to config.toml.
func (m *Model) applyProviderSwitch(provName, modelName string, lockDefaultProv, saveDefaultModel bool) tea.Cmd {
	provName = strings.TrimSpace(provName)
	if provName == "" {
		return nil
	}
	if m.registry != nil {
		if err := m.registry.Switch(provName); err != nil {
			return m.showToast(toastError, err.Error())
		}
		if modelName == "" {
			modelName = m.registry.DefaultModelFor(provName)
		}
	}
	if modelName == "" {
		modelName = m.modelName
	}

	m.providerName = provName
	m.modelName = modelName
	m.providerConfigured = true
	if lockDefaultProv {
		m.providerLocked = true
	}
	m.lastQuota = nil
	m.lastTurnTokPerSec = 0
	m.refreshVisibleCommandCatalog()

	if m.agentSession != nil {
		m.agentSession.SetProvider(provName)
		m.agentSession.SetModel(modelName)
	}
	if m.engine != nil {
		m.engine.EnsureSystemPrompt()
	}

	toastMsg := fmt.Sprintf("Provider: %s · %s", provName, modelName)
	if lockDefaultProv || saveDefaultModel {
		if err := config.SaveProviderSelection(m.configPath, provName, modelName, lockDefaultProv, saveDefaultModel); err != nil {
			toastMsg += fmt.Sprintf(" (save failed: %v)", err)
		} else if lockDefaultProv && saveDefaultModel {
			toastMsg += " (locked default)"
		} else if lockDefaultProv {
			toastMsg += " (default provider locked)"
		} else if saveDefaultModel {
			toastMsg += " (default model saved)"
		}
	}

	// Keep the picker snapshot aligned with discovered models if we pinged,
	// then refresh in background.
	var items []list.Item
	for _, dm := range m.providerWiz.pingRes.Models {
		if dm != "" {
			items = append(items, ModelItem{Provider: provName, Model: dm})
		}
	}
	if len(items) == 0 && modelName != "" {
		items = append(items, ModelItem{Provider: provName, Model: modelName})
	}
	if len(items) > 0 {
		m.modelPicker.SetItems(items)
		m.selectModelItem(ModelItem{Provider: provName, Model: modelName})
	}

	return tea.Batch(m.showToast(toastSuccess, toastMsg), m.refreshModelPicker())
}

func (m *Model) renderProviderPicker() string {
	dlgW := max(40, min(78, m.width-4))
	tk := activeTheme.Tokens
	pw := m.providerWiz

	switch pw.step {
	case providerStepSelect:
		return dialogFrame("Switch Provider", dialogNormal, pw.providerList.View(), dlgW)

	case providerStepPingAsk:
		title := lipgloss.NewStyle().Foreground(tk.Primary).Bold(true).Render("Connection Ping Test · " + pw.chosen)
		detail := pw.chosenStatus.StatusDetail
		if detail == "" {
			detail = "provider"
		}
		info := lipgloss.NewStyle().Foreground(tk.FgSubtle).Render(
			fmt.Sprintf("Status: %s\n\nRun a live connection ping test to verify %s\nand fetch its available models right now?",
				detail, pw.chosen),
		)
		help := dialogHelp(
			[2]string{"y / enter", "run ping test"},
			[2]string{"n", "skip ping"},
			[2]string{"esc", "back"},
		)
		body := title + "\n\n" + info + "\n\n" + help
		return dialogFrame("Provider Connection", dialogNormal, body, dlgW)

	case providerStepPinging:
		title := lipgloss.NewStyle().Foreground(tk.Primary).Bold(true).Render("Pinging " + pw.chosen + "…")
		sub := lipgloss.NewStyle().Foreground(tk.FgSubtle).Render("Checking endpoint reachability and discovering available models (5s timeout)…")
		help := dialogHelp([2]string{"n / esc", "skip wait"})
		return dialogFrame("Provider Connection", dialogNormal, title+"\n\n"+sub+"\n\n"+help, dlgW)

	case providerStepPingResult:
		title := lipgloss.NewStyle().Foreground(tk.Destructive).Bold(true).Render("✗ Ping Failed · " + pw.chosen)
		errTxt := "connection failed"
		if pw.pingRes.Err != nil {
			errTxt = pw.pingRes.Err.Error()
		}
		info := lipgloss.NewStyle().Foreground(tk.FgSubtle).Render(errTxt)
		help := dialogHelp(
			[2]string{"r", "retry ping"},
			[2]string{"c / enter", "continue with defaults"},
			[2]string{"esc", "back"},
		)
		return dialogFrame("Provider Connection", dialogDeleting, title+"\n\n"+info+"\n\n"+help, dlgW)

	case providerStepModel:
		var statusBanner string
		if pw.pingRes.OK {
			statusBanner = lipgloss.NewStyle().Foreground(tk.Success).Bold(true).Render(
				fmt.Sprintf("✓ Live ping OK (%dms · %d models)\n\n", pw.pingRes.Latency.Milliseconds(), len(pw.pingRes.Models)),
			)
		}
		lockCheck := "[ ] Lock \"" + pw.chosen + "\" as default provider"
		if pw.lockDefaultProv {
			lockCheck = "[✓] Lock \"" + pw.chosen + "\" as default provider"
		}
		defCheck := "[ ] Save selected model as default for \"" + pw.chosen + "\""
		if pw.saveDefaultModel {
			defCheck = "[✓] Save selected model as default for \"" + pw.chosen + "\""
		}
		toggles := lipgloss.NewStyle().Foreground(tk.FgBase).Render(lockCheck + "\n" + defCheck)
		help := dialogHelp(
			[2]string{"tab", "toggle default provider"},
			[2]string{"ctrl+d", "toggle default model"},
			[2]string{"enter", "activate"},
			[2]string{"esc", "back"},
		)
		body := statusBanner + pw.modelList.View() + "\n\n" + toggles + "\n\n" + help
		return dialogFrame("Choose Model · "+pw.chosen, dialogNormal, body, dlgW)
	}
	return dialogFrame("Switch Provider", dialogNormal, "", dlgW)
}
