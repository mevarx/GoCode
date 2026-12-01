package tui

import (
	"fmt"
	"image/color"
	"path/filepath"
	"strings"

	"charm.land/lipgloss/v2"

	"github.com/charmbracelet/x/ansi"
	"github.com/mevarx/GoCode/internal/tools"
)

type layoutGeometry struct {
	width, height           int
	compact                 bool
	chatWidth, sidebarWidth int
}

func calculateLayout(width, height int) layoutGeometry {
	width, height = max(1, width), max(1, height)
	g := layoutGeometry{width: width, height: height, compact: width < 120 || height < 30}
	if g.compact {
		g.chatWidth = max(1, width-4) // outer frame + inner breathing room
		return g
	}
	g.sidebarWidth = 32
	g.chatWidth = max(1, width-2 /* frame */ -g.sidebarWidth-2 /* gutter */ -2 /* chat insets */)
	return g
}

func cellWidth(s string) int { return lipgloss.Width(s) }

func promptColumn(badge bool) string {
	if badge {
		return " !  "
	}
	return "::: "
}
func (m *Model) updateLayoutEpoch(oldWidth, oldHeight, newWidth, newHeight int) (wasCompact, nowCompact bool) {
	wasCompact = calculateLayout(oldWidth, oldHeight).compact
	nowCompact = calculateLayout(newWidth, newHeight).compact
	if wasCompact != nowCompact {
		m.cache.invalidate()
	}
	return
}

func gradientWordmark(width int) string {
	word := "GoCode"
	if width < len(word) {
		word = word[:width]
	}
	var b strings.Builder
	for i, r := range word {
		c := lipgloss.Blend1D(max(2, len(word)), activeTheme.Tokens.Secondary, activeTheme.Tokens.Primary)[i]
		b.WriteString(lipgloss.NewStyle().Foreground(c).Bold(true).Render(string(r)))
	}
	return b.String()
}

func sidebarWordmark(width int, version string) []string {
	if width <= 0 {
		return nil
	}
	t := activeTheme.Tokens
	rule := gradientRule(t.Primary, t.Secondary, width)
	word := gradientWordmark(width)
	if version != "" {
		ver := sidebarMutedStyle.Render("v" + version)
		gap := width - lipgloss.Width(word) - lipgloss.Width(ver) - 1
		if gap >= 1 {
			word = " " + word + sidebarMutedStyle.Render(strings.Repeat(" ", gap)) + ver
		} else {
			word = " " + word
		}
	} else {
		word = " " + word
	}
	return []string{rule, truncateToWidth(word, width), rule}
}

// contextBarColor picks a semantic colour for the context utilization meter.
func contextBarColor(pct float64) color.Color {
	t := activeTheme.Tokens
	switch {
	case pct >= 85:
		return t.Destructive
	case pct >= 60:
		return t.Warning
	default:
		return t.Success
	}
}

// renderProgressBar draws a sleek Unicode progress bar (━ filled, ░ track)
// on the sidebar's surface colour.
func renderProgressBar(pct float64, width int, fillColor color.Color) string {
	if width <= 0 {
		return ""
	}
	if pct < 0 {
		pct = 0
	}
	if pct > 100 {
		pct = 100
	}
	filled := int(pct/100*float64(width) + 0.5)
	if pct > 0 && filled == 0 {
		filled = 1
	}
	if filled > width {
		filled = width
	}
	empty := width - filled
	bg := activeTheme.Tokens.BgLeastVisible
	filledStr := lipgloss.NewStyle().Foreground(fillColor).Background(bg).Render(strings.Repeat("━", filled))
	emptyStr := lipgloss.NewStyle().Foreground(activeTheme.Tokens.Separator).Background(bg).Render(strings.Repeat("░", empty))
	return filledStr + emptyStr
}

func sidebarSectionHeader(title string, width int) string {
	label := sidebarSectionTitleStyle.Render(title)
	rem := width - lipgloss.Width(label) - 1
	if rem <= 1 {
		return label
	}
	return label + sidebarMutedStyle.Render(" ") + sidebarRuleStyle.Render(strings.Repeat("─", rem))
}

// sidebarScrollStep is the sidebar's scroll granularity (:
// four lines per up/down step).
const sidebarScrollStep = 4

// sidebarLines builds the full sidebar content (logo + data sections) without
// width truncation or the scroll window, so render and max-offset agree.
func (m *Model) sidebarLines(innerWidth int) []string {
	if innerWidth <= 0 {
		innerWidth = max(1, calculateLayout(m.width, m.height).sidebarWidth-3)
	}
	lines := sidebarWordmark(innerWidth, m.version)

	sp := sidebarMutedStyle.Render(" ")
	sections := []string{
		"",
		sidebarSectionHeader("MODEL", innerWidth),
		sidebarAccentStyle.Render("◆ ") + sidebarValueStyle.Render(m.modelName),
		sidebarMutedStyle.Render("  via " + m.providerName),
		sidebarMutedStyle.Render("⌂ " + filepath.Base(m.workspaceRoot)),
	}

	pct, hasPct := m.lastTurn.ContextPercent()
	if m.lastTurn.PromptTokens > 0 || hasPct {
		sections = append(sections, "", sidebarSectionHeader("CONTEXT", innerWidth))
		if hasPct {
			pctLabel := sidebarValueStyle.Render(fmt.Sprintf(" %d%%", int(pct+0.5)))
			barW := max(6, innerWidth-lipgloss.Width(pctLabel))
			sections = append(sections, renderProgressBar(pct, barW, contextBarColor(pct))+pctLabel)
		}
		if metrics := m.renderTurnMetrics(); metrics != "" {
			sections = append(sections, sidebarMutedStyle.Render(metrics))
		}
	}

	// data wiring: session identity, configured MCP servers and the live
	// plan summary. Each section is dropped wholesale when its data is absent.
	if m.sidebar.SessionID != "" {
		sections = append(sections, "", sidebarSectionHeader("SESSION", innerWidth))
		sections = append(sections, sidebarValueStyle.Render("session "+m.sidebar.SessionID))
		if m.sidebar.SessionTitle != "" {
			sections = append(sections, sidebarMutedStyle.Render(m.sidebar.SessionTitle))
		}
	}

	if m.planStore != nil {
		if items := m.planStore.Items(); len(items) > 0 {
			done := 0
			for _, it := range items {
				if it.Status == tools.PlanStatusDone {
					done++
				}
			}
			sections = append(sections, "", sidebarSectionHeader("plan", innerWidth))
			countLabel := sidebarValueStyle.Render(fmt.Sprintf("%d/%d done", done, len(items)))
			barW := max(4, innerWidth-lipgloss.Width(countLabel)-1)
			planPct := float64(done) / float64(len(items)) * 100
			sections = append(sections, renderProgressBar(planPct, barW, activeTheme.Tokens.Success)+sp+countLabel)

			const maxPlanPreview = 5
			for i, it := range items {
				if i == maxPlanPreview {
					sections = append(sections, sidebarMutedStyle.Render(fmt.Sprintf("  +%d more", len(items)-maxPlanPreview)))
					break
				}
				var row string
				switch it.Status {
				case tools.PlanStatusDone:
					row = sidebarPlanDoneStyle.Render("✓ " + it.Text)
				case tools.PlanStatusInProgress:
					row = sidebarPlanActiveStyle.Render("▸ " + it.Text)
				default:
					row = sidebarPlanPendingStyle.Render("○ " + it.Text)
				}
				sections = append(sections, row)
			}
		}
	}

	if len(m.sidebar.MCPServers) > 0 {
		sections = append(sections, "", sidebarSectionHeader("mcp", innerWidth))
		for i, name := range m.sidebar.MCPServers {
			if i == 3 {
				sections = append(sections, sidebarMutedStyle.Render(fmt.Sprintf("  +%d more", len(m.sidebar.MCPServers)-3)))
				break
			}
			sections = append(sections, sidebarOnlineDotStyle.Render("● ")+sidebarValueStyle.Render(name))
		}
	}

	lines = append(lines, sections...)
	return lines
}

func (m *Model) renderSidebar(width, height int) string {
	if width <= 0 || height <= 0 {
		return ""
	}
	innerW := max(1, width-2)
	lines := m.sidebarLines(innerW)
	for i := range lines {
		lines[i] = truncateToWidth(lines[i], innerW)
	}
	off := min(m.sidebarOffset, max(0, len(lines)-height))
	if off > 0 {
		lines = lines[off:]
	}
	if len(lines) > height {
		lines = lines[:height]
	}
	for len(lines) < height {
		lines = append(lines, "")
	}
	return sidebarPanelStyle.Width(width).Height(height).Render(strings.Join(lines, "\n"))
}

// sidebarMaxOffset is the furthest the sidebar can scroll (0 in compact mode).
func (m *Model) sidebarMaxOffset() int {
	g := calculateLayout(m.width, m.height)
	if g.compact {
		return 0
	}
	height := max(1, m.height-3)
	innerW := max(1, g.sidebarWidth-3)
	return max(0, len(m.sidebarLines(innerW))-height)
}

func (m *Model) scrollSidebar(delta int) {
	m.sidebarOffset = min(m.sidebarMaxOffset(), max(0, m.sidebarOffset+delta))
}

func (m *Model) renderCompactHeader(width int) string {
	t := activeTheme.Tokens
	path := workspaceShortName(m.workspaceRoot)
	parts := []string{path}
	if pct, ok := m.lastTurn.ContextPercent(); ok {
		parts = append(parts, "ctx "+formatTokenCount(int(pct))+"%")
	}
	parts = append(parts, "ctrl+c quit")
	barStyle := lipgloss.NewStyle().Background(t.BgLeastVisible).Foreground(t.FgMoreSubtle)
	sep := lipgloss.NewStyle().Background(t.BgLeastVisible).Foreground(t.Primary).Render(" ╱╱╱ ")
	left := barStyle.Render(" ") + gradientWordmark(width) + sep
	body := truncateToWidth(left+barStyle.Render(strings.Join(parts, " • ")), width)
	pad := max(0, width-lipgloss.Width(body))
	return body + barStyle.Render(strings.Repeat(" ", pad))
}

func gutter(role ChatRole, focused bool) string {
	if focused {
		color := activeTheme.Tokens.SuccessMostSubtle
		if role == RoleUser {
			color = activeTheme.Tokens.Primary
		}
		return lipgloss.NewStyle().Foreground(color).Render("▌ ")
	}
	if role == RoleUser {
		return lipgloss.NewStyle().Foreground(activeTheme.Tokens.Primary).Render("│ ")
	}
	return "  "
}

func (m *Model) renderChatItem(msg ChatMessage, focused bool) string {
	return m.renderChatItemView(-1, msg, focused)
}

// renderChatItemView renders one transcript item with its per-index view state:
// long items collapse to the first collapseLines lines plus an affordance, and
// H/L horizontal scroll shifts the content. i < 0 renders the plain base item
// (used by direct renderChatItem callers and tests).
func (m *Model) renderChatItemView(i int, msg ChatMessage, focused bool) string {
	body := m.renderMessage(msg)
	body = strings.TrimRight(body, "\n")
	capWidth := m.chatLineWidth()
	lines := strings.Split(body, "\n")
	if i >= 0 && !m.expanded[i] && len(lines) > collapseLines && !m.liveTail(i, msg) {
		hidden := len(lines) - collapseLines
		lines = append(lines[:collapseLines], collapseAffordance(hidden))
	}
	off := 0
	if i >= 0 {
		off = m.hOffset[i]
	}
	prefix := gutter(msg.Role, focused)
	out := make([]string, len(lines))
	for j, line := range lines {
		if off > 0 {
			line = ansi.TruncateLeft(line, off, "")
		}
		line = truncateToWidth(line, capWidth)
		out[j] = prefix + line
	}
	return strings.Join(out, "\n")
}

// liveTail is the streaming assistant block: never collapsed, so new tokens stay
// visible while a turn runs.
func (m *Model) liveTail(i int, msg ChatMessage) bool {
	return m.streaming && i == len(m.messages)-1 && msg.Role == RoleAssistant
}

func (m *Model) chatContentWidth() int { return calculateLayout(m.width, m.height).chatWidth }

// chatLineWidth leaves two cells for the per-line transcript gutter.
func (m *Model) chatLineWidth() int { return min(120, max(1, m.chatContentWidth()-2)) }
