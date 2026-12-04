package tui

import (
	"fmt"
	"strings"
	"time"

	"charm.land/bubbles/v2/textinput"
	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"
	"github.com/charmbracelet/x/ansi"

	"github.com/mevarx/Perrin/internal/agent"
	"github.com/mevarx/Perrin/internal/safetext"
)

type agentSubagentMsg struct {
	ev agent.SubagentEvent
}

type subagentToolEntry struct {
	id     string
	name   string
	args   string
	result string
	done   bool
	isErr  bool
}

type subagentView struct {
	id              string
	attemptID       string
	executionPolicy string
	role            string
	provider        string
	model           string
	task            string
	status          agent.SubagentStatus
	output          strings.Builder
	tools           []subagentToolEntry
	summary         string
	elapsed         time.Duration
	tokens          int
	startedAt       time.Time
	result          *agent.WorkerResult
}

type orchestrationState struct {
	cfg      agent.OrchestrationConfig
	order    []string
	byID     map[string]*subagentView
	scroll   int
	dialog   orchestrateDialogState
	maxShown int
}

type orchestrateDialogState struct {
	focus          int
	providers      []string
	orchProvIdx    int
	subProvIdx     int
	orchModelInput textinput.Model
	subModelInput  textinput.Model
	maxConcurrent  int
	enabled        bool
}

func newOrchestrationState() orchestrationState {
	return orchestrationState{
		byID:     make(map[string]*subagentView),
		maxShown: 6,
		cfg: agent.OrchestrationConfig{
			MaxConcurrent: 3,
		},
	}
}

func (o *orchestrationState) applyEvent(ev agent.SubagentEvent, now time.Time) {
	ev.Role = safetext.Sanitize(ev.Role)
	ev.Provider = safetext.Sanitize(ev.Provider)
	ev.Model = safetext.Sanitize(ev.Model)
	ev.Task = safetext.Sanitize(ev.Task)
	ev.Delta = safetext.Sanitize(ev.Delta)
	ev.ToolName = safetext.Sanitize(ev.ToolName)
	ev.ToolArgs = safetext.Sanitize(ev.ToolArgs)
	ev.ToolResult = safetext.Sanitize(ev.ToolResult)
	ev.Summary = safetext.Sanitize(ev.Summary)
	if o.byID == nil {
		o.byID = make(map[string]*subagentView)
	}
	sv, exists := o.byID[ev.ID]
	if !exists || (ev.AttemptID != "" && sv.attemptID != "" && ev.AttemptID != sv.attemptID) {
		sv = &subagentView{
			id:        ev.ID,
			attemptID: ev.AttemptID,
			role:      ev.Role,
			provider:  ev.Provider,
			model:     ev.Model,
			task:      ev.Task,
			status:    ev.Status,
			startedAt: now,
		}
		o.byID[ev.ID] = sv
		if !exists {
			o.order = append(o.order, ev.ID)
		}
	}
	if ev.AttemptID != "" {
		sv.attemptID = ev.AttemptID
	}
	if ev.ExecutionPolicy != "" {
		sv.executionPolicy = safetext.Sanitize(ev.ExecutionPolicy)
	}
	if ev.Role != "" {
		sv.role = ev.Role
	}
	if ev.Provider != "" {
		sv.provider = ev.Provider
	}
	if ev.Model != "" {
		sv.model = ev.Model
	}
	if ev.Task != "" {
		sv.task = ev.Task
	}
	if ev.Status != "" {
		sv.status = ev.Status
	}
	if ev.Delta != "" && sv.output.Len() < 96<<10 {
		sv.output.WriteString(ev.Delta)
	}
	if ev.Result != nil {
		sv.result = ev.Result
	}
	if ev.ToolName != "" {
		if ev.ToolFinished || ev.ToolResult != "" || ev.ToolIsErr {
			// Match by call ID; older events without an ID still match by name.
			matched := false
			for i := len(sv.tools) - 1; i >= 0; i-- {
				if !sv.tools[i].done && sv.tools[i].name == ev.ToolName && sv.tools[i].id == ev.ToolCallID {
					sv.tools[i].result = ev.ToolResult
					sv.tools[i].done = true
					sv.tools[i].isErr = ev.ToolIsErr
					matched = true
					break
				}
			}
			if !matched {
				sv.tools = append(sv.tools, subagentToolEntry{
					id:     ev.ToolCallID,
					name:   ev.ToolName,
					args:   ev.ToolArgs,
					result: ev.ToolResult,
					done:   true,
					isErr:  ev.ToolIsErr,
				})
			}
		} else {
			sv.tools = append(sv.tools, subagentToolEntry{
				id:   ev.ToolCallID,
				name: ev.ToolName,
				args: ev.ToolArgs,
			})
		}
	}
	if ev.Summary != "" {
		sv.summary = ev.Summary
	}
	if ev.Elapsed > 0 {
		sv.elapsed = ev.Elapsed
	}
	if ev.Tokens > 0 {
		sv.tokens = ev.Tokens
	}
}

func (o *orchestrationState) activeCount() int {
	n := 0
	for _, id := range o.order {
		if sv := o.byID[id]; sv != nil && sv.isLive() {
			n++
		}
	}
	return n
}

func (o *orchestrationState) totalCount() int {
	return len(o.order)
}

func (sv *subagentView) isLive() bool {
	switch sv.status {
	case agent.SubagentQueued, agent.SubagentThinking, agent.SubagentWorking, agent.SubagentTool:
		return true
	default:
		return false
	}
}

// --- Orchestration setup modal (/orchestrate) --------------------------------

func (m *Model) openOrchestrateDialog() {
	m.clearCompletion()
	m.closeSlashCompletion()
	m.closeHelpPopup()
	m.closeFileCompletion()

	var providers []string
	if m.registry != nil {
		for _, st := range m.registry.Statuses() {
			providers = append(providers, st.Name)
		}
	}
	if len(providers) == 0 && m.providerName != "" {
		providers = []string{m.providerName}
	}

	orchProv := m.orch.cfg.OrchestratorProvider
	if orchProv == "" {
		orchProv = m.providerName
	}
	orchModel := m.orch.cfg.OrchestratorModel
	if orchModel == "" {
		orchModel = m.modelName
	}
	subProv := m.orch.cfg.SubagentProvider
	if subProv == "" && len(providers) > 0 {
		// Default subagent to deepseek when available, else active provider.
		subProv = orchProv
		for _, p := range providers {
			if p == "deepseek" {
				subProv = p
				break
			}
		}
	}
	subModel := m.orch.cfg.SubagentModel
	if subModel == "" && m.registry != nil {
		subModel = m.registry.DefaultModelFor(subProv)
	}
	maxConc := m.orch.cfg.MaxConcurrent
	if maxConc <= 0 {
		maxConc = 3
	}

	orchIdx := 0
	subIdx := 0
	for i, p := range providers {
		if p == orchProv {
			orchIdx = i
		}
		if p == subProv {
			subIdx = i
		}
	}

	om := textinput.New()
	om.SetValue(orchModel)
	om.Placeholder = "orchestrator model id"
	subM := textinput.New()
	subM.SetValue(subModel)
	subM.Placeholder = "subagent model id"

	m.orch.dialog = orchestrateDialogState{
		focus:          0,
		providers:      providers,
		orchProvIdx:    orchIdx,
		subProvIdx:     subIdx,
		orchModelInput: om,
		subModelInput:  subM,
		maxConcurrent:  maxConc,
		enabled:        true,
	}
	m.syncOrchestrateInputFocus()
	m.overlays.push(overlayOrchestrate)
}

func (m *Model) closeOrchestrateDialog() {
	m.orch.dialog.orchModelInput.Blur()
	m.orch.dialog.subModelInput.Blur()
	m.overlays.pop(overlayOrchestrate)
}

func (m *Model) syncOrchestrateInputFocus() {
	d := &m.orch.dialog
	d.orchModelInput.Blur()
	d.subModelInput.Blur()
	switch d.focus {
	case 1:
		d.orchModelInput.Focus()
	case 3:
		d.subModelInput.Focus()
	}
}

func (m *Model) updateOrchestrateDialog(msg tea.KeyPressMsg) (Model, tea.Cmd) {
	d := &m.orch.dialog
	key := msg.String()

	switch key {
	case "esc":
		m.closeOrchestrateDialog()
		return *m, nil
	case "tab", "down":
		d.focus = (d.focus + 1) % 6
		m.syncOrchestrateInputFocus()
		return *m, nil
	case "shift+tab", "up":
		d.focus = (d.focus + 5) % 6
		m.syncOrchestrateInputFocus()
		return *m, nil
	case "left", "right":
		delta := 1
		if key == "left" {
			delta = -1
		}
		switch d.focus {
		case 0:
			if len(d.providers) > 0 {
				d.orchProvIdx = (d.orchProvIdx + delta + len(d.providers)) % len(d.providers)
				p := d.providers[d.orchProvIdx]
				if m.registry != nil {
					if dm := m.registry.DefaultModelFor(p); dm != "" {
						d.orchModelInput.SetValue(dm)
					}
				}
			}
			return *m, nil
		case 2:
			if len(d.providers) > 0 {
				d.subProvIdx = (d.subProvIdx + delta + len(d.providers)) % len(d.providers)
				p := d.providers[d.subProvIdx]
				if m.registry != nil {
					if dm := m.registry.DefaultModelFor(p); dm != "" {
						d.subModelInput.SetValue(dm)
					}
				}
			}
			return *m, nil
		case 4:
			d.maxConcurrent = max(1, min(4, d.maxConcurrent+delta))
			return *m, nil
		case 5:
			d.enabled = !d.enabled
			return *m, nil
		}
	case "space":
		if d.focus == 5 {
			d.enabled = !d.enabled
			return *m, nil
		}
	case "enter", "ctrl+s":
		var orchProv, subProv string
		if len(d.providers) > 0 {
			orchProv = d.providers[d.orchProvIdx]
			subProv = d.providers[d.subProvIdx]
		}
		cfg := agent.OrchestrationConfig{
			Enabled:              d.enabled,
			OrchestratorProvider: orchProv,
			OrchestratorModel:    strings.TrimSpace(d.orchModelInput.Value()),
			SubagentProvider:     subProv,
			SubagentModel:        strings.TrimSpace(d.subModelInput.Value()),
			MaxConcurrent:        d.maxConcurrent,
		}
		m.applyOrchestrationConfig(cfg)
		m.closeOrchestrateDialog()
		return *m, m.orchestrationToast(cfg)
	}

	if d.focus == 1 {
		var cmd tea.Cmd
		d.orchModelInput, cmd = d.orchModelInput.Update(msg)
		return *m, cmd
	}
	if d.focus == 3 {
		var cmd tea.Cmd
		d.subModelInput, cmd = d.subModelInput.Update(msg)
		return *m, cmd
	}
	return *m, nil
}

func (m *Model) applyOrchestrationConfig(cfg agent.OrchestrationConfig) {
	if cfg.MaxConcurrent <= 0 {
		cfg.MaxConcurrent = 3
	}
	m.orch.cfg = cfg
	if m.engine != nil {
		m.engine.SetOrchestration(cfg)
	}
	if cfg.Enabled && cfg.OrchestratorProvider != "" {
		m.providerName = cfg.OrchestratorProvider
		if cfg.OrchestratorModel != "" {
			m.modelName = cfg.OrchestratorModel
		}
		m.providerConfigured = true
		m.refreshVisibleCommandCatalog()
	}
}

func (m *Model) orchestrationToast(cfg agent.OrchestrationConfig) tea.Cmd {
	if !cfg.Enabled {
		return m.showToast(toastInfo, "Orchestration disabled (single-agent mode)")
	}
	return m.showToast(toastSuccess, fmt.Sprintf("Orchestrator: %s/%s → Subagents: %s/%s",
		cfg.OrchestratorProvider, cfg.OrchestratorModel, cfg.SubagentProvider, cfg.SubagentModel))
}

func (m *Model) renderOrchestrateDialog() string {
	dlgW := max(44, min(78, m.width-4))
	tk := activeTheme.Tokens
	d := m.orch.dialog

	orchProv := m.providerName
	subProv := m.providerName
	if len(d.providers) > 0 {
		orchProv = d.providers[d.orchProvIdx]
		subProv = d.providers[d.subProvIdx]
	}

	rowStyle := func(idx int, label, val string) string {
		prefix := "  "
		lStyle := lipgloss.NewStyle().Foreground(tk.FgSubtle)
		vStyle := lipgloss.NewStyle().Foreground(tk.FgBase)
		if d.focus == idx {
			prefix = lipgloss.NewStyle().Foreground(tk.Primary).Bold(true).Render("▸ ")
			lStyle = lipgloss.NewStyle().Foreground(tk.Primary).Bold(true)
			vStyle = lipgloss.NewStyle().Foreground(tk.Primary).Bold(true)
		}
		return prefix + lStyle.Width(22).Render(label) + vStyle.Render(val)
	}

	statusVal := "[ OFF ] Single agent"
	if d.enabled {
		statusVal = "[ ON  ] Multi-provider orchestration"
	}

	lines := []string{
		rowStyle(0, "Orchestrator provider", "◀ "+orchProv+" ▶"),
		rowStyle(1, "Orchestrator model", d.orchModelInput.View()),
		"",
		rowStyle(2, "Subagent provider", "◀ "+subProv+" ▶"),
		rowStyle(3, "Subagent model", d.subModelInput.View()),
		rowStyle(4, "Max concurrent workers", fmt.Sprintf("◀ %d ▶", d.maxConcurrent)),
		"",
		rowStyle(5, "Orchestration mode", statusVal),
		"",
		lipgloss.NewStyle().Foreground(tk.FgMoreSubtle).Render("Inspect live subagents anytime with Ctrl+A (read-only view)."),
		dialogHelp(
			[2]string{"↑↓/tab", "field"},
			[2]string{"←→", "cycle"},
			[2]string{"enter", "apply"},
			[2]string{"esc", "cancel"},
		),
	}
	return dialogFrame("Multi-Provider Orchestration", dialogNormal, strings.Join(lines, "\n"), dlgW)
}

// --- Read-Only Subagent Inspector & Special Animations ----------------------

func (m *Model) cycleAgentInspector() {
	if len(m.orch.order) == 0 {
		m.inspectedSubagentID = ""
		return
	}
	if m.inspectedSubagentID == "" {
		m.inspectedSubagentID = m.orch.order[0]
		m.orch.scroll = 0
		m.reflow()
		return
	}
	for i, id := range m.orch.order {
		if id == m.inspectedSubagentID {
			if i+1 < len(m.orch.order) {
				m.inspectedSubagentID = m.orch.order[i+1]
			} else {
				m.inspectedSubagentID = ""
			}
			m.orch.scroll = 0
			m.reflow()
			return
		}
	}
	m.inspectedSubagentID = ""
	m.orch.scroll = 0
	m.reflow()
}

func (m *Model) exitSubagentInspector() {
	if m.inspectedSubagentID == "" {
		return
	}
	m.inspectedSubagentID = ""
	m.orch.scroll = 0
	m.reflow()
}

// renderOrchestrationBar draws the live animated multi-provider topology strip
// showing the Orchestrator linked with traveling packets to its Subagents.
func (m *Model) renderOrchestrationBar(width int) string {
	if width <= 0 || (!m.orch.cfg.Enabled && len(m.orch.order) == 0) {
		return ""
	}
	tk := activeTheme.Tokens
	bg := tk.BgLeastVisible
	frame := 0
	if m.decorativeMotion() {
		frame = int(clockFrame(msgNow()))
	}

	orchName := m.orch.cfg.OrchestratorProvider
	if orchName == "" {
		orchName = m.providerName
	}
	if m.orch.cfg.OrchestratorModel != "" {
		orchName += "/" + m.orch.cfg.OrchestratorModel
	}

	orchStyle := lipgloss.NewStyle().Foreground(tk.FgSubtle).Background(bg)
	if m.inspectedSubagentID == "" {
		orchStyle = lipgloss.NewStyle().Foreground(tk.OnPrimary).Background(tk.Primary).Bold(true)
	}
	parts := []string{orchStyle.Render(" ◈ " + orchName + " ")}

	activeCount := m.orch.activeCount()
	pulses := []string{" ━▸━━ ", " ━━▸━ ", " ━━━▸ "}
	pulseStr := " ──── "
	if activeCount > 0 || m.streaming {
		pulseStr = pulses[(frame/2)%len(pulses)]
	}
	parts = append(parts, lipgloss.NewStyle().Foreground(tk.Secondary).Background(bg).Render(pulseStr))

	if len(m.orch.order) == 0 {
		subLabel := m.orch.cfg.SubagentProvider
		if m.orch.cfg.SubagentModel != "" {
			subLabel += "/" + m.orch.cfg.SubagentModel
		}
		parts = append(parts, lipgloss.NewStyle().Foreground(tk.FgMoreSubtle).Background(bg).Render("◇ ready · "+subLabel))
	} else {
		spinners := []string{"◐", "◓", "◑", "◒"}
		for _, id := range m.orch.order {
			sv := m.orch.byID[id]
			if sv == nil {
				continue
			}
			glyph := "✓"
			if !sv.isLive() && sv.status != agent.SubagentDone {
				glyph = "✗"
			} else if sv.isLive() {
				glyph = spinners[(frame/2)%len(spinners)]
			}
			pillText := fmt.Sprintf(" %s %s (%s) ", glyph, sv.role, sv.provider)
			st := lipgloss.NewStyle().Foreground(tk.FgSubtle).Background(bg)
			if id == m.inspectedSubagentID {
				st = lipgloss.NewStyle().Foreground(tk.OnPrimary).Background(tk.Primary).Bold(true)
			} else if sv.isLive() {
				st = lipgloss.NewStyle().Foreground(tk.Primary).Background(bg).Bold(true)
			}
			parts = append(parts, st.Render(pillText))
		}
	}

	right := lipgloss.NewStyle().Foreground(tk.FgMoreSubtle).Background(bg).Render("Ctrl+A inspect ")
	left := strings.Join(parts, "")
	line := alignLeftRight(left, right, width)
	return lipgloss.NewStyle().Background(bg).Width(width).Render(truncateToWidth(line, width))
}

// renderSubagentInspector draws the live read-only output and tool calls of
// whichever subagent the user is currently inspecting.
func (m *Model) renderSubagentInspector(width, height int) string {
	sv := m.orch.byID[m.inspectedSubagentID]
	if sv == nil {
		return ""
	}
	tk := activeTheme.Tokens
	innerW := max(20, width-2)
	frame := 0
	if m.decorativeMotion() {
		frame = int(clockFrame(msgNow()))
	}
	spinners := []string{"◐", "◓", "◑", "◒"}
	icon := "✓"
	if !sv.isLive() && sv.status != agent.SubagentDone {
		icon = "✗"
	} else if sv.isLive() {
		icon = spinners[(frame/2)%len(spinners)]
	}

	elapsed := sv.elapsed
	if elapsed == 0 && !sv.startedAt.IsZero() && sv.isLive() {
		elapsed = msgNow().Sub(sv.startedAt)
	}

	header := lipgloss.NewStyle().Foreground(tk.Primary).Bold(true).Render(
		fmt.Sprintf("%s Subagent: %s · %s/%s · %s (%s)",
			icon, sv.role, sv.provider, sv.model, sv.status, formatTurnElapsed(elapsed)),
	)
	taskLine := lipgloss.NewStyle().Foreground(tk.FgMoreSubtle).Render(
		truncateToWidth("Task: "+sv.task, innerW),
	)
	rule := lipgloss.NewStyle().Foreground(tk.Separator).Render(strings.Repeat("─", innerW))

	var bodyLines []string
	bodyLines = append(bodyLines, header, taskLine)
	if sv.executionPolicy != "" {
		bodyLines = append(bodyLines, "Execution policy "+sv.executionPolicy)
	}
	if sv.isLive() && sv.attemptID != "" {
		label := "Worker target " + safetext.Sanitize(sv.id+"@"+sv.attemptID)
		bodyLines = append(bodyLines, strings.Split(ansi.Wrap(label, innerW, ""), "\n")...)
	}
	bodyLines = append(bodyLines, rule, "")

	if len(sv.tools) > 0 {
		for _, tc := range sv.tools {
			stIcon := spinners[(frame/2)%len(spinners)]
			if tc.done {
				stIcon = "✓"
				if tc.isErr {
					stIcon = "✗"
				}
			}
			tLine := lipgloss.NewStyle().Foreground(tk.Secondary).Bold(true).Render(stIcon + " " + tc.name)
			if tc.args != "" {
				tLine += lipgloss.NewStyle().Foreground(tk.FgMoreSubtle).Render(" " + truncateToWidth(tc.args, max(8, innerW-lipgloss.Width(tLine)-2)))
			}
			bodyLines = append(bodyLines, tLine)
			if tc.result != "" {
				for _, rl := range strings.Split(ansi.Wrap(truncateToWidth(tc.result, 240), max(10, innerW-4), ""), "\n") {
					bodyLines = append(bodyLines, lipgloss.NewStyle().Foreground(tk.FgSubtle).Render("  │ "+rl))
				}
			}
		}
		bodyLines = append(bodyLines, "")
	}

	out := sv.output.String()
	if sv.result != nil {
		out = sv.summary
		if sv.result.AttemptID != "" {
			for _, line := range strings.Split(ansi.Wrap("History /worker history "+sv.id, innerW, ""), "\n") {
				bodyLines = append(bodyLines, lipgloss.NewStyle().Foreground(tk.FgMoreSubtle).Render(line))
			}
		}
		if sv.result.PatchID != "" {
			bodyLines = append(bodyLines, fmt.Sprintf("Review %d changed files with /worker show %s", len(sv.result.ChangedPaths), sv.result.PatchID))
		}
		if checks := sv.result.Verification; len(checks) > 0 {
			check := checks[len(checks)-1]
			label := "Verification: " + check.Status.Label()
			if len(check.Attempts) > 1 {
				label += fmt.Sprintf(" (%d attempts)", len(check.Attempts))
			}
			bodyLines = append(bodyLines, label)
		}
	} else if out == "" {
		out = sv.summary
	}
	if out == "" {
		out = "Subagent is running under orchestrator direction…"
	}
	for _, ln := range strings.Split(ansi.Wrap(out, innerW, ""), "\n") {
		bodyLines = append(bodyLines, lipgloss.NewStyle().Foreground(tk.FgBase).Render(ln))
	}

	maxScroll := max(0, len(bodyLines)-height)
	off := min(m.orch.scroll, maxScroll)
	end := min(len(bodyLines), off+height)
	visible := append([]string(nil), bodyLines[off:end]...)
	for len(visible) < height {
		visible = append(visible, "")
	}
	return lipgloss.NewStyle().Padding(0, 1).Width(width).Render(strings.Join(visible, "\n"))
}

// renderReadOnlyComposerLock replaces the interactive prompt box while inspecting
// a subagent so the user clearly sees input is disabled under orchestrator control.
func (m *Model) renderReadOnlyComposerLock(width int) string {
	tk := activeTheme.Tokens
	orchName := m.orch.cfg.OrchestratorProvider
	if orchName == "" {
		orchName = m.providerName
	}
	if m.orch.cfg.OrchestratorModel != "" {
		orchName += "/" + m.orch.cfg.OrchestratorModel
	}
	innerW := max(20, width-6)
	line1 := lipgloss.NewStyle().Foreground(tk.Primary).Bold(true).Render(
		truncateToWidth("⊘ Read-Only Subagent View · Orchestrator ("+orchName+") is directing this agent", innerW),
	)
	line2 := lipgloss.NewStyle().Foreground(tk.FgMoreSubtle).Render(
		truncateToWidth("Input disabled while inspecting · Ctrl+A switch agent · ↑↓ scroll · Esc return to Orchestrator", innerW),
	)
	return lipgloss.NewStyle().
		Border(lipgloss.RoundedBorder()).
		BorderForeground(tk.Separator).
		Background(tk.BgLeastVisible).
		Padding(0, 1).
		Width(max(1, width)).
		Render(line1 + "\n" + line2)
}
