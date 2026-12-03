package tui

import (
	"fmt"
	"strings"

	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"
)

type shortcutSection struct {
	title string
	items [][2]string
}

var shortcutSections = []shortcutSection{
	{
		title: "Global (works anytime, even while working)",
		items: [][2]string{
			{"Ctrl+/  or  F1", "Toggle this keyboard shortcuts modal"},
			{"Ctrl+P  or  Ctrl+K", "Open command palette"},
			{"Ctrl+L", "Switch model (available once provider configured)"},
			{"Ctrl+A", "Cycle Orchestrator / Read-Only Subagent Inspector"},
			{"Ctrl+T", "Switch or customize theme"},
			{"PgUp / PgDn", "Scroll transcript"},
			{"Ctrl+End", "Jump to bottom & re-arm follow"},
			{"Ctrl+C / Esc", "Stop active turn (press Ctrl+C twice to quit)"},
		},
	},
	{
		title: "Composer & Input",
		items: [][2]string{
			{"Enter", "Send prompt (or queue steering while working)"},
			{"Shift+Enter", "Insert newline"},
			{"Tab", "Complete slash command or move focus to chat"},
			{"@", "Fuzzy-attach workspace file context"},
			{"Alt+P / Alt+N", "Previous / next prompt history"},
			{"Esc", "Clear input or close active popup"},
		},
	},
	{
		title: "Chat & Sidebar Navigation",
		items: [][2]string{
			{"Tab  /  l →", "Cycle focus: composer ↔ chat ↔ sidebar"},
			{"j/k  or  ↑/↓", "Scroll line or sidebar"},
			{"Shift+↑ / Shift+↓", "Select previous / next transcript item"},
			{"Space", "Expand or collapse focused item"},
			{"c  or  y", "Copy selected item to clipboard"},
			{"Shift+← / Shift+→", "Scroll wide content horizontally"},
		},
	},
	{
		title: "Sessions & Slash Commands",
		items: [][2]string{
			{"/provider  /model", "Guided provider setup + ping test, then pick model"},
			{"/orchestrate", "Configure multi-provider Orchestrator & Subagents"},
			{"/sessions", "Resume, rename (Ctrl+R), or delete (Ctrl+X) session"},
			{"/clear  /cls", "Clear current chat messages cleanly"},
			{"/reset", "Clear chat and archive session history"},
			{"/compact  /help", "Summarize context or list all commands"},
		},
	},
}

func (m *Model) openShortcutsDialog() {
	m.shortcutsOffset = 0
	m.overlays.push(overlayShortcuts)
}

func (m *Model) closeShortcutsDialog() {
	m.overlays.pop(overlayShortcuts)
}

func (m *Model) updateShortcutsDialog(msg tea.KeyPressMsg) (Model, tea.Cmd) {
	switch msg.String() {
	case "esc", "enter", "q":
		m.closeShortcutsDialog()
	case "up", "k":
		m.shortcutsOffset = max(0, m.shortcutsOffset-1)
	case "down", "j":
		m.shortcutsOffset = min(m.maxShortcutsOffset(), m.shortcutsOffset+1)
	case "pgup":
		m.shortcutsOffset = max(0, m.shortcutsOffset-6)
	case "pgdown":
		m.shortcutsOffset = min(m.maxShortcutsOffset(), m.shortcutsOffset+6)
	case "home", "g":
		m.shortcutsOffset = 0
	case "end", "G":
		m.shortcutsOffset = m.maxShortcutsOffset()
	}
	return *m, nil
}

func (m *Model) shortcutsBodyLines(innerW int) []string {
	keyW := min(20, max(12, innerW/3))
	keyStyle := lipgloss.NewStyle().Foreground(activeTheme.Tokens.Primary).Bold(true).Width(keyW)
	descStyle := lipgloss.NewStyle().Foreground(activeTheme.Tokens.FgSubtle)
	hdrStyle := lipgloss.NewStyle().Foreground(activeTheme.Tokens.Secondary).Bold(true)

	var lines []string
	for sIdx, sec := range shortcutSections {
		if sIdx > 0 {
			lines = append(lines, "")
		}
		lines = append(lines, hdrStyle.Render(sec.title))
		for _, pair := range sec.items {
			desc := truncateToWidth(pair[1], max(8, innerW-keyW-2))
			lines = append(lines, keyStyle.Render(truncateToWidth(pair[0], keyW))+"  "+descStyle.Render(desc))
		}
	}
	return lines
}

func (m *Model) shortcutsVisibleHeight() int {
	// Keep plenty of headroom inside dialogFrame borders and footer hints.
	return max(8, min(26, m.height-10))
}

func (m *Model) maxShortcutsOffset() int {
	dlgW := max(36, min(78, m.width-4))
	innerW := max(20, dlgW-6)
	total := len(m.shortcutsBodyLines(innerW))
	return max(0, total-m.shortcutsVisibleHeight())
}

func (m *Model) renderShortcutsDialog() string {
	dlgW := max(36, min(78, m.width-4))
	innerW := max(20, dlgW-6)
	lines := m.shortcutsBodyLines(innerW)

	visH := m.shortcutsVisibleHeight()
	maxOff := max(0, len(lines)-visH)
	off := min(m.shortcutsOffset, maxOff)
	end := min(len(lines), off+visH)
	shown := lines[off:end]

	var b strings.Builder
	b.WriteString(strings.Join(shown, "\n"))
	b.WriteString("\n\n")
	if maxOff > 0 {
		b.WriteString(dialogHelp(
			[2]string{"↑↓/PgUp/PgDn", fmt.Sprintf("scroll (%d/%d)", off+1, maxOff+1)},
			[2]string{"Ctrl+/ · F1 · Esc", "close"},
		))
	} else {
		b.WriteString(dialogHelp([2]string{"Ctrl+/ · F1 · Esc", "close"}))
	}
	return dialogFrame("Keyboard Shortcuts", dialogNormal, b.String(), dlgW)
}
