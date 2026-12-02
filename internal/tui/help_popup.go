package tui

import (
	"fmt"
	"strings"

	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"

	"github.com/mevarx/GoCode/internal/agent"
)

// helpPopup is the scrollable inline command reference rendered directly above
// the input composer when the user submits `/help`.
type helpPopup struct {
	open   bool
	items  []agent.CommandSpec
	sel    int
	offset int
}

func (m *Model) openHelpPopup() {
	m.closeFileCompletion()
	items := append(agent.Commands(),
		agent.CommandSpec{
			Name:        "/cls",
			Description: "Clear TUI screen only (keep session history)",
			Usage:       "/cls",
		},
		agent.CommandSpec{
			Name:        "/reset",
			Description: "Reset session history only (keep TUI screen)",
			Usage:       "/reset",
		},
		agent.CommandSpec{
			Name:        "/theme",
			Description: "Open theme picker or switch theme",
			Usage:       "/theme [name]",
		},
	)
	m.helpPopup = helpPopup{
		open:  true,
		items: items,
	}
	m.reflow()
}

func (m *Model) closeHelpPopup() {
	if !m.helpPopup.open {
		return
	}
	m.helpPopup.open = false
	m.reflow()
}

func (m *Model) helpPopupVisibleRows() int {
	n := len(m.helpPopup.items)
	if n == 0 {
		return 0
	}
	vis := max(3, min(8, m.height/3))
	if n < vis {
		vis = n
	}
	return vis
}

func (m *Model) moveHelpSel(delta int) {
	hp := &m.helpPopup
	n := len(hp.items)
	if n == 0 {
		return
	}
	hp.sel = max(0, min(n-1, hp.sel+delta))
	vis := m.helpPopupVisibleRows()
	if hp.sel < hp.offset {
		hp.offset = hp.sel
	} else if hp.sel >= hp.offset+vis {
		hp.offset = hp.sel - vis + 1
	}
	maxOff := max(0, n-vis)
	hp.offset = max(0, min(maxOff, hp.offset))
}

func (m *Model) updateHelpPopup(msg tea.KeyPressMsg) (Model, tea.Cmd) {
	switch msg.String() {
	case "up", "k":
		m.moveHelpSel(-1)
		return *m, nil
	case "down", "j":
		m.moveHelpSel(1)
		return *m, nil
	case "pgup", "ctrl+u":
		m.moveHelpSel(-m.helpPopupVisibleRows())
		return *m, nil
	case "pgdown", "ctrl+d":
		m.moveHelpSel(m.helpPopupVisibleRows())
		return *m, nil
	case "home", "g":
		m.helpPopup.sel = 0
		m.helpPopup.offset = 0
		return *m, nil
	case "end", "G":
		m.moveHelpSel(len(m.helpPopup.items))
		return *m, nil
	case "esc", "q":
		m.closeHelpPopup()
		return *m, nil
	case "enter":
		if m.helpPopup.sel < 0 || m.helpPopup.sel >= len(m.helpPopup.items) {
			m.closeHelpPopup()
			return *m, nil
		}
		spec := m.helpPopup.items[m.helpPopup.sel]
		m.closeHelpPopup()
		if strings.EqualFold(spec.Name, "/help") {
			return *m, nil
		}
		if strings.EqualFold(spec.Name, "/theme") {
			m.openThemePicker()
			return *m, nil
		}
		if commandTakesArgs(spec.Usage) {
			m.clearCompletion()
			m.textarea.SetValue(spec.Name + " ")
			m.textarea.CursorEnd()
			m.reflow()
			return *m, nil
		}
		m.textarea.SetValue(spec.Name)
		return *m, m.submitPrompt()
	default:
		m.closeHelpPopup()
		return m.handleEditorKey(msg)
	}
}

func (m *Model) renderHelpPopup() string {
	hp := m.helpPopup
	if !hp.open || len(hp.items) == 0 {
		return ""
	}
	tk := activeTheme.Tokens
	cardW := max(24, m.chatContentWidth())
	innerW := max(16, cardW-4)

	vis := m.helpPopupVisibleRows()
	start := max(0, min(hp.offset, max(0, len(hp.items)-vis)))
	end := min(len(hp.items), start+vis)

	// Header row with range indicator.
	title := lipgloss.NewStyle().Foreground(tk.Primary).Background(tk.BgLeastVisible).Bold(true).Render("Help · Commands")
	count := lipgloss.NewStyle().Foreground(tk.FgMoreSubtle).Background(tk.BgLeastVisible).Render(fmt.Sprintf("%d–%d of %d", start+1, end, len(hp.items)))
	gap := max(1, innerW-lipgloss.Width(title)-lipgloss.Width(count))
	header := title + lipgloss.NewStyle().Background(tk.BgLeastVisible).Render(strings.Repeat(" ", gap)) + count

	// Compute command column width so descriptions line up cleanly.
	colW := 18
	for _, it := range hp.items[start:end] {
		if w := lipgloss.Width(it.Usage); w+2 > colW {
			colW = w + 2
		}
	}
	if colW > innerW/2 {
		colW = max(10, innerW/2)
	}

	rows := make([]string, 0, vis+3)
	rows = append(rows, header)
	for i := start; i < end; i++ {
		it := hp.items[i]
		usage := truncateToWidth(it.Usage, colW)
		if pad := colW - lipgloss.Width(usage); pad > 0 {
			usage += strings.Repeat(" ", pad)
		}
		descW := max(0, innerW-2-colW-1)
		desc := truncateToWidth(it.Description, descW)

		if i == hp.sel {
			line := "▸ " + usage + " " + desc
			if pad := innerW - lipgloss.Width(line); pad > 0 {
				line += strings.Repeat(" ", pad)
			}
			rows = append(rows, lipgloss.NewStyle().Background(tk.Primary).Foreground(tk.OnPrimary).Bold(true).Render(line))
		} else {
			u := lipgloss.NewStyle().Background(tk.BgLeastVisible).Foreground(tk.Secondary).Bold(true).Render("  " + usage)
			sp := lipgloss.NewStyle().Background(tk.BgLeastVisible).Render(" ")
			d := lipgloss.NewStyle().Background(tk.BgLeastVisible).Foreground(tk.FgSubtle).Render(desc)
			pad := max(0, innerW-lipgloss.Width(u)-1-lipgloss.Width(d))
			rows = append(rows, u+sp+d+lipgloss.NewStyle().Background(tk.BgLeastVisible).Render(strings.Repeat(" ", pad)))
		}
	}

	footerText := truncateToWidth("↑/↓ scroll · PgUp/PgDn page · Enter run · Esc close", innerW)
	rows = append(rows, lipgloss.NewStyle().Foreground(tk.FgMostSubtle).Background(tk.BgLeastVisible).Render(footerText))

	return lipgloss.NewStyle().
		Border(lipgloss.RoundedBorder()).
		BorderForeground(tk.Primary).
		Background(tk.BgLeastVisible).
		Padding(0, 1).
		Width(cardW).
		Render(strings.Join(rows, "\n"))
}
