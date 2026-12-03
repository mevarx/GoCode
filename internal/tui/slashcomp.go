package tui

import (
	"fmt"
	"sort"
	"strings"

	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"

	"github.com/mevarx/GoCode/internal/agent"
)

const (
	slashCompMinWidth  = 28
	slashCompMaxWidth  = 88
	slashCompMaxHeight = 8
)

type slashCompMode int

const (
	slashModeCommand slashCompMode = iota
	slashModeArg
)

type slashCandidate struct {
	insert string // text inserted into composer (includes leading / for commands)
	label  string // primary column display (usage or value)
	desc   string // muted description / status badge
}

type slashCompletion struct {
	open    bool
	mode    slashCompMode
	cmdName string
	query   string
	items   []slashCandidate
	sel     int
	offset  int
}

// visibleCommandCatalog returns all slash commands exposed in UI menus
// (the live / popup, /help, Command Palette, and Tab completion).
// /model stays hidden until a provider is configured via /provider.
func (m *Model) visibleCommandCatalog() []agent.CommandSpec {
	base := agent.Commands()
	extras := []agent.CommandSpec{
		{
			Name:        "/cls",
			Description: "Clear TUI screen only (keep session history)",
			Usage:       "/cls",
		},
		{
			Name:        "/reset",
			Description: "Reset session history only (keep TUI screen)",
			Usage:       "/reset",
		},
		{
			Name:        "/theme",
			Description: "Open theme picker or switch theme",
			Usage:       "/theme [name]",
		},
	}

	out := make([]agent.CommandSpec, 0, len(base)+len(extras))
	seen := make(map[string]bool, len(base)+len(extras))
	for _, spec := range base {
		if strings.EqualFold(spec.Name, "/model") && !m.providerConfigured {
			continue
		}
		key := strings.ToLower(spec.Name)
		if seen[key] {
			continue
		}
		seen[key] = true
		out = append(out, spec)
		if strings.EqualFold(spec.Name, "/clear") {
			for _, ex := range extras[:2] {
				exKey := strings.ToLower(ex.Name)
				if !seen[exKey] {
					seen[exKey] = true
					out = append(out, ex)
				}
			}
		}
	}
	for _, ex := range extras {
		key := strings.ToLower(ex.Name)
		if !seen[key] {
			seen[key] = true
			out = append(out, ex)
		}
	}
	return out
}

// refreshVisibleCommandCatalog synchronizes the Ctrl+P palette list after
// provider configuration changes unlock or lock /model.
func (m *Model) refreshVisibleCommandCatalog() {
	specs := m.visibleCommandCatalog()
	m.paletteItems = commandPaletteItems(specs)
	m.palette.SetItems(m.paletteItems)
}

func (m *Model) closeSlashCompletion() {
	if !m.slashComp.open {
		return
	}
	m.slashComp = slashCompletion{}
	m.reflow()
}

// syncSlashCompletion opens or updates the live slash popup right above the
// composer whenever a single-line prompt starts with '/'.
func (m *Model) syncSlashCompletion() {
	if m.streaming || m.helpPopup.open || m.fileComp.open || m.inspectedSubagentID != "" || !m.overlays.empty() {
		m.closeSlashCompletion()
		return
	}
	if m.focus != focusEditor && m.focus != focusNone {
		m.closeSlashCompletion()
		return
	}

	val := m.textarea.Value()
	if strings.Contains(val, "\n") || !strings.HasPrefix(val, "/") {
		m.closeSlashCompletion()
		return
	}

	wasOpen := m.slashComp.open
	prevSelInsert := ""
	if m.slashComp.sel >= 0 && m.slashComp.sel < len(m.slashComp.items) {
		prevSelInsert = m.slashComp.items[m.slashComp.sel].insert
	}

	sep := strings.IndexAny(val, " \t")
	var items []slashCandidate
	var mode slashCompMode
	var cmdName, query string

	if sep < 0 {
		mode = slashModeCommand
		query = strings.TrimSpace(val)
		items = m.filterSlashCommands(query)
	} else {
		cmdName = strings.ToLower(strings.TrimSpace(val[:sep]))
		rest := val[sep:]
		trimmed := strings.TrimLeft(rest, " \t")
		if strings.ContainsAny(trimmed, " \t") {
			m.closeSlashCompletion()
			return
		}
		mode = slashModeArg
		query = trimmed
		items = m.filterSlashArgs(cmdName, query)
		if len(items) == 0 && !m.supportsSlashArgs(cmdName) {
			m.closeSlashCompletion()
			return
		}
	}

	sel := 0
	if prevSelInsert != "" {
		for i, it := range items {
			if it.insert == prevSelInsert {
				sel = i
				break
			}
		}
	}

	m.slashComp = slashCompletion{
		open:    true,
		mode:    mode,
		cmdName: cmdName,
		query:   query,
		items:   items,
		sel:     sel,
	}
	m.clampSlashWindow()
	if !wasOpen {
		m.reflow()
	}
}

func (m *Model) supportsSlashArgs(cmd string) bool {
	switch cmd {
	case "/provider", "/theme", "/orchestrate", "/orch":
		return true
	case "/model":
		return m.providerConfigured
	default:
		return false
	}
}

func (m *Model) filterSlashCommands(query string) []slashCandidate {
	q := strings.ToLower(strings.TrimSpace(query))
	specs := m.visibleCommandCatalog()

	var prefixMatches, subMatches []slashCandidate
	for _, spec := range specs {
		label := spec.Usage
		if label == "" {
			label = spec.Name
		}
		cand := slashCandidate{
			insert: spec.Name,
			label:  label,
			desc:   spec.Description,
		}
		if q == "" || q == "/" {
			prefixMatches = append(prefixMatches, cand)
			continue
		}
		nameLower := strings.ToLower(spec.Name)
		if strings.HasPrefix(nameLower, q) {
			prefixMatches = append(prefixMatches, cand)
			continue
		}
		aliasPrefix := false
		for _, a := range spec.Aliases {
			al := strings.ToLower(a)
			if strings.HasPrefix(al, q) || strings.HasPrefix("/"+al, q) {
				aliasPrefix = true
				break
			}
		}
		if aliasPrefix {
			prefixMatches = append(prefixMatches, cand)
			continue
		}
		if strings.Contains(nameLower, strings.TrimPrefix(q, "/")) ||
			strings.Contains(strings.ToLower(spec.Description), strings.TrimPrefix(q, "/")) {
			subMatches = append(subMatches, cand)
		}
	}
	return append(prefixMatches, subMatches...)
}

func (m *Model) filterSlashArgs(cmd, query string) []slashCandidate {
	q := strings.ToLower(strings.TrimSpace(query))
	var pool []slashCandidate

	switch cmd {
	case "/provider":
		if m.registry != nil {
			for _, st := range m.registry.Statuses() {
				desc := st.StatusDetail
				if st.DefaultModel != "" {
					if desc != "" {
						desc += " · "
					}
					desc += st.DefaultModel
				}
				if st.Active {
					desc = "active · " + desc
				}
				pool = append(pool, slashCandidate{
					insert: st.Name,
					label:  st.Name,
					desc:   desc,
				})
			}
		}
	case "/model":
		if !m.providerConfigured {
			return nil
		}
		for _, modelName := range m.completionPool("/model") {
			desc := m.providerName
			if modelName == m.modelName {
				desc = "active · " + m.providerName
			}
			pool = append(pool, slashCandidate{
				insert: modelName,
				label:  modelName,
				desc:   desc,
			})
		}
	case "/theme":
		for _, th := range ThemeCatalog() {
			desc := th.Label
			if th.Name == m.themeName {
				desc = "active · " + th.Label
			}
			pool = append(pool, slashCandidate{
				insert: th.Name,
				label:  th.Name,
				desc:   desc,
			})
		}
	case "/orchestrate", "/orch":
		pool = []slashCandidate{
			{insert: "on", label: "on", desc: "Enable multi-provider orchestration"},
			{insert: "off", label: "off", desc: "Disable orchestration and run single-agent"},
			{insert: "status", label: "status", desc: "Show current orchestrator & subagent config"},
		}
	default:
		return nil
	}

	if q == "" {
		return pool
	}
	var prefix, sub []slashCandidate
	for _, it := range pool {
		l := strings.ToLower(it.insert)
		switch {
		case strings.HasPrefix(l, q):
			prefix = append(prefix, it)
		case strings.Contains(l, q) || strings.Contains(strings.ToLower(it.desc), q):
			sub = append(sub, it)
		}
	}
	if len(prefix) == 0 && len(sub) == 0 && len(pool) == 0 {
		sort.Slice(pool, func(i, j int) bool { return pool[i].insert < pool[j].insert })
	}
	return append(prefix, sub...)
}

func (m *Model) clampSlashWindow() {
	sc := &m.slashComp
	n := len(sc.items)
	if n == 0 {
		sc.sel = 0
		sc.offset = 0
		return
	}
	if sc.sel < 0 {
		sc.sel = 0
	} else if sc.sel >= n {
		sc.sel = n - 1
	}
	vis := min(n, slashCompMaxHeight)
	if sc.sel < sc.offset {
		sc.offset = sc.sel
	} else if sc.sel >= sc.offset+vis {
		sc.offset = sc.sel - vis + 1
	}
	maxOff := max(0, n-vis)
	if sc.offset > maxOff {
		sc.offset = maxOff
	}
	if sc.offset < 0 {
		sc.offset = 0
	}
}

func (m *Model) moveSlashSel(delta int) {
	n := len(m.slashComp.items)
	if n == 0 {
		return
	}
	m.slashComp.sel = (m.slashComp.sel + delta + n) % n
	m.clampSlashWindow()
}

// updateSlashCompletion owns keyboard input while the live / popup is visible.
func (m *Model) updateSlashCompletion(msg tea.KeyPressMsg) (Model, tea.Cmd) {
	switch msg.String() {
	case "up", "ctrl+p":
		if msg.String() == "ctrl+p" {
			m.closeSlashCompletion()
			m.openCommandPalette()
			return *m, nil
		}
		m.moveSlashSel(-1)
		return *m, nil
	case "down", "ctrl+n":
		m.moveSlashSel(1)
		return *m, nil
	case "esc":
		m.closeSlashCompletion()
		return *m, nil
	case "tab":
		return *m, m.acceptSlashSelection(false)
	case "enter":
		return *m, m.acceptSlashSelection(true)
	}

	var cmd tea.Cmd
	m.textarea, cmd = m.textarea.Update(msg)
	m.syncSlashCompletion()
	return *m, cmd
}

func (m *Model) acceptSlashSelection(submitIfReady bool) tea.Cmd {
	sc := m.slashComp
	if !sc.open || len(sc.items) == 0 {
		m.closeSlashCompletion()
		if submitIfReady {
			return m.submitPrompt()
		}
		return nil
	}
	chosen := sc.items[sc.sel]

	if sc.mode == slashModeArg {
		val := m.textarea.Value()
		sep := strings.IndexAny(val, " \t")
		prefix := sc.cmdName + " "
		if sep >= 0 {
			prefix = val[:sep] + " "
		}
		m.setText(prefix + chosen.insert)
		m.closeSlashCompletion()
		if submitIfReady {
			return m.submitPrompt()
		}
		m.setText(prefix + chosen.insert + " ")
		return nil
	}

	// Command selection.
	spec := m.findVisibleSpec(chosen.insert)
	if submitIfReady {
		// Argument-free or interactive modal commands execute immediately on Enter.
		if spec == nil || !strings.Contains(spec.Usage, "<") {
			m.setText(chosen.insert)
			m.closeSlashCompletion()
			return m.submitPrompt()
		}
		// Required-argument commands (like /resume <id>) stage in the composer.
		m.setText(chosen.insert + " ")
		m.closeSlashCompletion()
		return nil
	}

	// Tab completion: fill command, plus space if it accepts or requires arguments.
	if spec != nil && (strings.Contains(spec.Usage, "[") || strings.Contains(spec.Usage, "<")) {
		m.setText(chosen.insert + " ")
		m.syncSlashCompletion()
		return nil
	}
	m.setText(chosen.insert)
	m.closeSlashCompletion()
	return nil
}

func (m *Model) findVisibleSpec(name string) *agent.CommandSpec {
	for _, s := range m.visibleCommandCatalog() {
		if strings.EqualFold(s.Name, name) {
			sc := s
			return &sc
		}
	}
	return nil
}

// renderSlashCompletion draws the live matching-commands popup right above the composer.
func (m *Model) renderSlashCompletion() string {
	sc := m.slashComp
	if !sc.open {
		return ""
	}
	tk := activeTheme.Tokens
	cardW := max(slashCompMinWidth, min(slashCompMaxWidth, m.chatContentWidth()))
	innerW := max(16, cardW-4)

	headerLeft := "/ commands"
	if sc.mode == slashModeArg && sc.cmdName != "" {
		headerLeft = sc.cmdName + " options"
	}
	title := lipgloss.NewStyle().
		Foreground(tk.Primary).
		Background(tk.BgLeastVisible).
		Bold(true).
		Render(headerLeft)

	if len(sc.items) == 0 {
		empty := lipgloss.NewStyle().
			Foreground(tk.FgMoreSubtle).
			Background(tk.BgLeastVisible).
			Render("no matching commands")
		body := title + "\n" + empty
		return lipgloss.NewStyle().
			Border(lipgloss.RoundedBorder()).
			BorderForeground(tk.Primary).
			Background(tk.BgLeastVisible).
			Padding(0, 1).
			Width(cardW).
			Render(body)
	}

	vis := min(len(sc.items), slashCompMaxHeight)
	start := max(0, min(sc.offset, len(sc.items)-vis))
	end := min(len(sc.items), start+vis)

	count := lipgloss.NewStyle().
		Foreground(tk.FgMoreSubtle).
		Background(tk.BgLeastVisible).
		Render(fmt.Sprintf("%d match", len(sc.items)))
	if len(sc.items) != 1 {
		count = lipgloss.NewStyle().
			Foreground(tk.FgMoreSubtle).
			Background(tk.BgLeastVisible).
			Render(fmt.Sprintf("%d matches", len(sc.items)))
	}
	gap := max(1, innerW-lipgloss.Width(title)-lipgloss.Width(count))
	header := title + lipgloss.NewStyle().Background(tk.BgLeastVisible).Render(strings.Repeat(" ", gap)) + count

	colW := 16
	for _, it := range sc.items[start:end] {
		if w := lipgloss.Width(it.label) + 2; w > colW {
			colW = w
		}
	}
	colW = min(colW, max(12, innerW/2))

	rows := make([]string, 0, end-start)
	for i := start; i < end; i++ {
		it := sc.items[i]
		nameTxt := truncateToWidth(it.label, colW-1)
		if pad := colW - lipgloss.Width(nameTxt); pad > 0 {
			nameTxt += strings.Repeat(" ", pad)
		}
		descTxt := truncateToWidth(it.desc, max(0, innerW-colW-2))
		line := " " + nameTxt + " " + descTxt
		if pad := innerW - lipgloss.Width(line); pad > 0 {
			line += strings.Repeat(" ", pad)
		}
		if i == sc.sel {
			rows = append(rows, lipgloss.NewStyle().
				Foreground(tk.OnPrimary).
				Background(tk.Primary).
				Bold(true).
				Render(line))
		} else {
			nameStyled := lipgloss.NewStyle().
				Foreground(tk.Primary).
				Background(tk.BgLeastVisible).
				Bold(true).
				Render(" " + nameTxt)
			descStyled := lipgloss.NewStyle().
				Foreground(tk.FgMoreSubtle).
				Background(tk.BgLeastVisible).
				Render(" " + descTxt)
			fill := max(0, innerW-lipgloss.Width(nameStyled)-lipgloss.Width(descStyled))
			row := nameStyled + descStyled
			if fill > 0 {
				row += lipgloss.NewStyle().Background(tk.BgLeastVisible).Render(strings.Repeat(" ", fill))
			}
			rows = append(rows, row)
		}
	}

	hint := lipgloss.NewStyle().
		Foreground(tk.FgMoreSubtle).
		Background(tk.BgLeastVisible).
		Render("↑↓ move · Tab complete · Enter run · Esc dismiss")

	body := header + "\n" + strings.Join(rows, "\n") + "\n" + truncateToWidth(hint, innerW)
	return lipgloss.NewStyle().
		Border(lipgloss.RoundedBorder()).
		BorderForeground(tk.Primary).
		Background(tk.BgLeastVisible).
		Padding(0, 1).
		Width(cardW).
		Render(body)
}
