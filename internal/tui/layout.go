package tui

import (
	"fmt"
	"image/color"
	"math"
	"path/filepath"
	"strings"
	"time"

	"charm.land/lipgloss/v2"

	"github.com/charmbracelet/x/ansi"
	"github.com/mevarx/Perrin/internal/tools"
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
	return gradientWordmarkOn(width, nil)
}

func gradientWordmarkOn(width int, bg color.Color) string {
	word := "Perrin"
	if width < len(word) {
		word = word[:width]
	}
	var b strings.Builder
	for i, r := range word {
		c := lipgloss.Blend1D(max(2, len(word)), activeTheme.Tokens.Secondary, activeTheme.Tokens.Primary)[i]
		st := lipgloss.NewStyle().Foreground(c).Bold(true)
		if bg != nil {
			st = st.Background(bg)
		}
		b.WriteString(st.Render(string(r)))
	}
	return b.String()
}

func renderAccentBar(width int, glyph string) string {
	if width <= 0 {
		return ""
	}
	t := activeTheme.Tokens
	shades := lipgloss.Blend1D(max(2, width), t.Primary, t.Secondary)
	var b strings.Builder
	for i := 0; i < width; i++ {
		b.WriteString(lipgloss.NewStyle().Foreground(shades[i]).Background(t.BgLeastVisible).Render(glyph))
	}
	return b.String()
}

func sidebarWordmark(width int, version string) []string {
	if width <= 0 {
		return nil
	}
	t := activeTheme.Tokens
	topBar := renderAccentBar(width, "━")
	botBar := lipgloss.NewStyle().Foreground(t.Separator).Background(t.BgLeastVisible).Render(strings.Repeat("─", width))
	prefix := lipgloss.NewStyle().Foreground(t.Primary).Background(t.BgLeastVisible).Bold(true).Render("▸ ")
	word := prefix + gradientWordmarkOn(max(1, width-2), t.BgLeastVisible)
	if verStr := formatVersionLabel(version); verStr != "" {
		ver := sidebarMutedStyle.Render(verStr)
		gap := width - lipgloss.Width(word) - lipgloss.Width(ver)
		if gap >= 1 {
			word = word + sidebarMutedStyle.Render(strings.Repeat(" ", gap)) + ver
		}
	}
	return []string{topBar, truncateToWidth(word, width), botBar}
}

// renderSidebarASCIIWave draws a live ASCII equalizer waveform while a turn is
// streaming with decorative motion enabled, or a calm geometric baseline while idle.
func (m *Model) renderSidebarASCIIWave(width int, now time.Time) string {
	if width <= 0 {
		return ""
	}
	t := activeTheme.Tokens
	bg := t.BgLeastVisible
	if !m.streaming {
		core := "───◈───"
		if width <= lipgloss.Width(core) {
			return sidebarMutedStyle.Render(truncateToWidth(core, width))
		}
		left := (width - lipgloss.Width(core)) / 2
		right := width - lipgloss.Width(core) - left
		return sidebarRuleStyle.Render(strings.Repeat("─", left)) +
			lipgloss.NewStyle().Foreground(t.Primary).Background(bg).Render("───") +
			lipgloss.NewStyle().Foreground(t.Accent).Background(bg).Bold(true).Render("◈") +
			lipgloss.NewStyle().Foreground(t.Primary).Background(bg).Render("───") +
			sidebarRuleStyle.Render(strings.Repeat("─", right))
	}
	if !m.decorativeMotion() {
		core := "━━━◆━━━"
		if width <= lipgloss.Width(core) {
			return lipgloss.NewStyle().Foreground(t.Primary).Background(bg).Render(truncateToWidth(core, width))
		}
		left := (width - lipgloss.Width(core)) / 2
		right := width - lipgloss.Width(core) - left
		return sidebarRuleStyle.Render(strings.Repeat("─", left)) +
			lipgloss.NewStyle().Foreground(t.Primary).Background(bg).Bold(true).Render(core) +
			sidebarRuleStyle.Render(strings.Repeat("─", right))
	}

	bars := []rune{'▁', '▂', '▃', '▄', '▅', '▆', '▇', '█'}
	phase := float64(clockFrame(now)) * 0.45
	shades := lipgloss.Blend1D(max(2, width), t.Primary, t.Secondary)
	var b strings.Builder
	for i := 0; i < width; i++ {
		v := 0.5 * (1 + math.Sin(phase+float64(i)*0.55))
		idx := int(v * float64(len(bars)-1))
		if idx < 0 {
			idx = 0
		} else if idx >= len(bars) {
			idx = len(bars) - 1
		}
		b.WriteString(lipgloss.NewStyle().Foreground(shades[i]).Background(bg).Render(string(bars[idx])))
	}
	return b.String()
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
	now := msgNow()
	sections := []string{
		"",
		sidebarSectionHeader("model", innerWidth),
	}
	if m.providerName == "" {
		sections = append(sections,
			sidebarMutedStyle.Render("◆ no provider selected"),
			sidebarMutedStyle.Render("  run /provider to setup"),
		)
	} else {
		sections = append(sections,
			sidebarAccentStyle.Render("◆ ")+sidebarValueStyle.Render(m.modelName),
			sidebarMutedStyle.Render("  via "+m.providerName),
		)
	}
	sections = append(sections, sidebarMutedStyle.Render("⌂ "+filepath.Base(m.workspaceRoot)))

	// telemetry: live ASCII signal waveform, token throughput (tok/s), turn timer, and session uptime.
	sections = append(sections, "", sidebarSectionHeader("telemetry", innerWidth))
	sections = append(sections, m.renderSidebarASCIIWave(innerWidth, now))
	var speedParts []string
	if tps, ok := m.currentTokPerSec(now); ok {
		speedParts = append(speedParts, fmt.Sprintf("%.1f tok/s", tps))
	}
	if m.streaming && !m.turnStarted.IsZero() {
		speedParts = append(speedParts, "◷ "+formatTurnElapsed(now.Sub(m.turnStarted)))
	} else if m.lastTurn.Elapsed > 0 {
		speedParts = append(speedParts, "◷ "+formatTurnElapsed(m.lastTurn.Elapsed))
	}
	if !m.sessionStarted.IsZero() {
		speedParts = append(speedParts, "up "+formatTurnElapsed(now.Sub(m.sessionStarted)))
	}
	if len(speedParts) > 0 {
		sections = append(sections, sidebarValueStyle.Render(strings.Join(speedParts, " · ")))
	}
	if sysRow := m.renderSystemRow(); sysRow != "" {
		sections = append(sections, sysRow)
	}

	if m.sysStatus.hasGit {
		sections = append(sections, "", sidebarSectionHeader("git", innerWidth))
		sections = append(sections, m.renderGitRow())
	}

	if m.lastQuota != nil || m.sessionPromptTokens > 0 || m.sessionCompletionTokens > 0 {
		sections = append(sections, "", sidebarSectionHeader("quota", innerWidth))
		if q := m.lastQuota; q != nil {
			if q.LimitTokens > 0 {
				remPct := float64(q.RemainingTokens) / float64(q.LimitTokens) * 100
				barColor := activeTheme.Tokens.Success
				if remPct <= 15 {
					barColor = activeTheme.Tokens.Destructive
				} else if remPct <= 35 {
					barColor = activeTheme.Tokens.Warning
				}
				remLabel := sidebarValueStyle.Render(fmt.Sprintf(" %s/%s", formatTokenCount(q.RemainingTokens), formatTokenCount(q.LimitTokens)))
				barW := max(4, innerWidth-lipgloss.Width(remLabel))
				sections = append(sections, renderProgressBar(remPct, barW, barColor)+remLabel)
			} else if q.RemainingTokens > 0 {
				sections = append(sections, sidebarValueStyle.Render(fmt.Sprintf("%s tok left", formatTokenCount(q.RemainingTokens))))
			}
			if q.LimitRequests > 0 {
				sections = append(sections, sidebarMutedStyle.Render(fmt.Sprintf("%d/%d req left", q.RemainingRequests, q.LimitRequests)))
			}
		}
		if m.sessionPromptTokens > 0 || m.sessionCompletionTokens > 0 {
			sections = append(sections, sidebarMutedStyle.Render(fmt.Sprintf("used ↑%s ↓%s",
				formatTokenCount(m.sessionPromptTokens),
				formatTokenCount(m.sessionCompletionTokens))))
		}
	}

	pct, hasPct := m.lastTurn.ContextPercent()
	if m.lastTurn.PromptTokens > 0 || hasPct {
		sections = append(sections, "", sidebarSectionHeader("context", innerWidth))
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
		sections = append(sections, "", sidebarSectionHeader("session", innerWidth))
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

	if m.orch.cfg.Enabled || len(m.orch.order) > 0 {
		sections = append(sections, "", sidebarSectionHeader("orchestration", innerWidth))
		orchProv := m.orch.cfg.OrchestratorProvider
		if orchProv == "" {
			orchProv = m.providerName
		}
		sections = append(sections, sidebarAccentStyle.Render("◈ ")+sidebarValueStyle.Render(orchProv))
		frame := 0
		if m.decorativeMotion() {
			frame = int(clockFrame(now))
		}
		spinners := []string{"◐", "◓", "◑", "◒"}
		shown := min(4, len(m.orch.order))
		for i := 0; i < shown; i++ {
			id := m.orch.order[i]
			sv := m.orch.byID[id]
			if sv == nil {
				continue
			}
			glyph := "✓"
			if sv.status == "error" {
				glyph = "✗"
			} else if sv.isLive() {
				glyph = spinners[(frame/2)%len(spinners)]
			}
			mark := " "
			if id == m.inspectedSubagentID {
				mark = "▸"
			}
			sections = append(sections, sidebarMutedStyle.Render(fmt.Sprintf("%s%s %s (%s)", mark, glyph, sv.role, sv.provider)))
		}
		if len(m.orch.order) > shown {
			sections = append(sections, sidebarMutedStyle.Render(fmt.Sprintf("  +%d more subagents", len(m.orch.order)-shown)))
		}
		if len(m.orch.order) > 0 {
			sections = append(sections, sidebarMutedStyle.Render("Ctrl+A inspect read-only"))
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

func (m *Model) renderSystemRow() string {
	t := activeTheme.Tokens
	bg := t.BgLeastVisible
	var parts []string
	if m.sysStatus.hasRAM {
		ramColor := t.FgSubtle
		switch {
		case m.sysStatus.ramPercent >= 90:
			ramColor = t.Destructive
		case m.sysStatus.ramPercent >= 75:
			ramColor = t.Warning
		}
		usedGB := float64(m.sysStatus.ramUsedBytes) / (1024 * 1024 * 1024)
		totalGB := float64(m.sysStatus.ramTotalBytes) / (1024 * 1024 * 1024)
		label := fmt.Sprintf("ram %d%%", int(m.sysStatus.ramPercent+0.5))
		if totalGB >= 1 {
			label = fmt.Sprintf("ram %.1f/%.0fG", usedGB, totalGB)
		}
		parts = append(parts, lipgloss.NewStyle().Foreground(ramColor).Background(bg).Render(label))
	}
	if m.sysStatus.hasBattery {
		batColor := t.FgSubtle
		switch {
		case m.sysStatus.batPercent <= 15:
			batColor = t.Destructive
		case m.sysStatus.batPercent <= 30:
			batColor = t.Warning
		}
		bolt := ""
		if m.sysStatus.batCharging {
			bolt = "+"
		}
		parts = append(parts, lipgloss.NewStyle().Foreground(batColor).Background(bg).Render(fmt.Sprintf("bat %d%%%s", m.sysStatus.batPercent, bolt)))
	}
	if len(parts) == 0 {
		return ""
	}
	return strings.Join(parts, sidebarMutedStyle.Render(" · "))
}

func (m *Model) renderGitRow() string {
	t := activeTheme.Tokens
	bg := t.BgLeastVisible
	branch := lipgloss.NewStyle().Foreground(t.Primary).Background(bg).Bold(true).Render("⎇ " + m.sysStatus.gitBranch)
	var changes []string
	if m.sysStatus.gitStaged > 0 {
		changes = append(changes, lipgloss.NewStyle().Foreground(t.Success).Background(bg).Render(fmt.Sprintf("+%d", m.sysStatus.gitStaged)))
	}
	if m.sysStatus.gitModified > 0 {
		changes = append(changes, lipgloss.NewStyle().Foreground(t.Warning).Background(bg).Render(fmt.Sprintf("~%d", m.sysStatus.gitModified)))
	}
	if m.sysStatus.gitUntracked > 0 {
		changes = append(changes, lipgloss.NewStyle().Foreground(t.FgMoreSubtle).Background(bg).Render(fmt.Sprintf("?%d", m.sysStatus.gitUntracked)))
	}
	if len(changes) == 0 {
		return branch + sidebarMutedStyle.Render(" · ") + lipgloss.NewStyle().Foreground(t.FgSubtle).Background(bg).Render("clean")
	}
	return branch + sidebarMutedStyle.Render(" ") + strings.Join(changes, sidebarMutedStyle.Render(" "))
}

func (m *Model) renderSidebar(width, height int) string {
	if width <= 0 || height <= 0 {
		return ""
	}
	innerW := max(1, width-2)
	lines := m.sidebarLines(innerW)
	bgFill := lipgloss.NewStyle().Background(activeTheme.Tokens.BgLeastVisible)
	for i := range lines {
		ln := truncateToWidth(lines[i], innerW)
		if pad := innerW - lipgloss.Width(ln); pad > 0 {
			ln += bgFill.Render(strings.Repeat(" ", pad))
		}
		lines[i] = ln
	}
	off := min(m.sidebarOffset, max(0, len(lines)-height))
	if off > 0 {
		lines = lines[off:]
	}
	if len(lines) > height {
		lines = lines[:height]
	}
	blank := bgFill.Render(strings.Repeat(" ", innerW))
	for len(lines) < height {
		lines = append(lines, blank)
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
	sidebarW := max(1, (m.width-2)-g.chatWidth-3)
	innerW := max(1, sidebarW-2)
	return max(0, len(m.sidebarLines(innerW))-height)
}

func (m *Model) scrollSidebar(delta int) {
	m.sidebarOffset = min(m.sidebarMaxOffset(), max(0, m.sidebarOffset+delta))
}

func (m *Model) renderCompactHeader(width int) string {
	t := activeTheme.Tokens
	now := msgNow()
	path := workspaceShortName(m.workspaceRoot)
	var parts []string
	if m.modelName != "" && width >= 72 {
		parts = append(parts, truncateToWidth(m.modelName, 24))
	}
	if tps, ok := m.currentTokPerSec(now); ok && width >= 64 {
		parts = append(parts, fmt.Sprintf("%.1f tok/s", tps))
	}
	if pct, ok := m.lastTurn.ContextPercent(); ok {
		parts = append(parts, "ctx "+formatTokenCount(int(pct))+"%")
	}
	if path != "" {
		parts = append(parts, path)
	}
	parts = append(parts, "ctrl+c quit")
	barStyle := lipgloss.NewStyle().Background(t.BgLeastVisible).Foreground(t.FgMoreSubtle)
	sep := lipgloss.NewStyle().Background(t.BgLeastVisible).Foreground(t.Primary).Render(" ▸ ")
	left := barStyle.Render(" ") + gradientWordmarkOn(width, t.BgLeastVisible) + sep
	body := truncateToWidth(left+barStyle.Render(strings.Join(parts, " · ")), width)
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
