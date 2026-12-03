package tui

import (
	"fmt"
	"image/color"
	"strings"

	"charm.land/lipgloss/v2"

	"github.com/mevarx/GoCode/internal/safetext"
)

// companionPalette maps sprite grid runes to the active theme's semantic
// tokens so the monochrome Pixel Cat silhouette adapts across every palette.
// Spaces and '.' remain transparent, letting the terminal background cut out
// crisp negative-space eyes and stance gaps.
func companionPalette() map[rune]color.Color {
	t := activeTheme.Tokens
	return map[rune]color.Color{
		'P': t.Primary,      // Cat silhouette (white on OLED Mono)
		'S': t.Secondary,    // Titanium silver scarf & highlights
		'G': t.Success,      // Subtle emerald glint during tools/done
		'R': t.Destructive,  // Subtle crimson spark on error
		'W': t.FgMoreSubtle, // Muted ambient detail
	}
}

// renderHalfBlockSprite renders a 2D pixel grid using Unicode upper/lower half
// blocks (▀, ▄, █) at 2x vertical resolution. Spaces and '.' are transparent.
func renderHalfBlockSprite(grid []string, pal map[rune]color.Color) string {
	if len(grid) == 0 {
		return ""
	}
	runeRows := make([][]rune, len(grid))
	maxW := 0
	for i, row := range grid {
		r := []rune(row)
		runeRows[i] = r
		if len(r) > maxW {
			maxW = len(r)
		}
	}
	if len(runeRows)%2 == 1 {
		runeRows = append(runeRows, make([]rune, maxW))
	}

	out := make([]string, 0, len(runeRows)/2)
	for y := 0; y < len(runeRows); y += 2 {
		topRow := runeRows[y]
		botRow := runeRows[y+1]
		var line strings.Builder
		for x := 0; x < maxW; x++ {
			var topR, botR rune
			if x < len(topRow) {
				topR = topRow[x]
			}
			if x < len(botRow) {
				botR = botRow[x]
			}
			topC, hasTop := pal[topR]
			botC, hasBot := pal[botR]
			switch {
			case !hasTop && !hasBot:
				line.WriteByte(' ')
			case hasTop && !hasBot:
				line.WriteString(lipgloss.NewStyle().Foreground(topC).Render("▀"))
			case !hasTop && hasBot:
				line.WriteString(lipgloss.NewStyle().Foreground(botC).Render("▄"))
			case topR == botR:
				line.WriteString(lipgloss.NewStyle().Foreground(topC).Render("█"))
			default:
				line.WriteString(lipgloss.NewStyle().Foreground(topC).Background(botC).Render("▀"))
			}
		}
		out = append(out, line.String())
	}
	return strings.Join(out, "\n")
}

// activeToolName returns the most recently created live tool call's display name.
func (m *Model) activeToolName() string {
	var newest *toolCard
	for _, tc := range m.pendingTools {
		if tc == nil {
			continue
		}
		if newest == nil || tc.index > newest.index {
			newest = tc
		}
	}
	if newest == nil || newest.index < 0 || newest.index >= len(m.messages) {
		return ""
	}
	raw := safetext.Sanitize(m.messages[newest.index].Label)
	return strings.Join(strings.Fields(raw), " ")
}

// renderCompanionStage renders the compact 2-row half-block monochrome Pixel Cat
// perched directly on the top-left edge of the input composer, with subtle
// state-aware animations (idle vigil, thinking, streaming, tool run, done, error).
func (m *Model) renderCompanionStage(width int) string {
	if m.height < 18 || width < 34 {
		return ""
	}

	now := msgNow()
	frame := 0
	if m.decorativeMotion() {
		frame = int(clockFrame(now))
	}

	pal := companionPalette()
	subtle := lipgloss.NewStyle().Foreground(col.muted)
	accent := lipgloss.NewStyle().Foreground(col.accent).Bold(true)
	silver := lipgloss.NewStyle().Foreground(col.highlight)
	success := lipgloss.NewStyle().Foreground(col.success).Bold(true)
	danger := lipgloss.NewStyle().Foreground(col.danger).Bold(true)

	toolName := m.activeToolName()

	var spriteGrid []string
	var row0Right, statusText string

	if m.orch.cfg.Enabled && (m.streaming || m.orch.activeCount() > 0) && m.mascot.state != mascotSuccess && m.mascot.state != mascotError {
		conductorFrames := [][]string{
			{
				"..P....P..",
				"..PPPPPP..",
				"..P.PP.P..",
				"SSPPPPPPP.",
			},
			{
				"..P....P..",
				"..PPPPPP..",
				".SP.PP.P..",
				"S.PPPPPP.P",
			},
		}
		idx := (frame / 2) % len(conductorFrames)
		spriteGrid = conductorFrames[idx]

		waves := []string{
			" · ▸  ◇ ◈ ◇",
			" ·  ▸ ◈ ◇ ◈",
			" ✦ ◀  ◇ ◈ ◇",
			" · ▸  ◈ ✦ ◇",
		}
		row0Right = silver.Render(waves[(frame/2)%len(waves)])

		subProv := m.orch.cfg.SubagentProvider
		if subProv == "" {
			subProv = m.providerName
		}
		label := fmt.Sprintf("orchestrating · %d/%d agents · %s",
			m.orch.activeCount(), max(1, m.orch.totalCount()), subProv)
		statusText = accent.Render(truncateToWidth(label, max(12, width-14)))

		spriteLines := strings.Split(renderHalfBlockSprite(spriteGrid, pal), "\n")
		for len(spriteLines) < 2 {
			spriteLines = append(spriteLines, "")
		}
		row0 := alignLeftRight(" "+spriteLines[0]+row0Right, "", width)
		row1 := alignLeftRight(" "+spriteLines[1], statusText, width)
		return row0 + "\n" + row1
	}

	switch m.mascot.state {
	case mascotThinking:
		thinkFrames := [][]string{
			{
				"..P....P..",
				"..PPPPPP..",
				"..P.PP.P..",
				".SPPPPPP.P",
			},
			{
				"..P....P..",
				"..PPPPPP..",
				"..PP.PP.P.",
				".SPPPPPP.P",
			},
		}
		idx := (frame / 6) % len(thinkFrames)
		spriteGrid = thinkFrames[idx]

		dots := []string{" · ∘ ·", " ∘ · ∘", " · ∘ ·"}
		row0Right = subtle.Render(dots[(frame/4)%len(dots)])
		statusText = accent.Render("thinking")
		if !m.turnStarted.IsZero() {
			if d := now.Sub(m.turnStarted); d > 0 {
				statusText += subtle.Render(" · " + formatTurnElapsed(d))
			}
		}

	case mascotWorking:
		if toolName != "" {
			toolFrames := [][]string{
				{
					"..P....P..",
					"..PPPPPP..",
					"..P.PP.P..",
					"SSPPPPPPP.",
				},
				{
					"..P....P..",
					"..PPPPPP..",
					".SP.PP.P..",
					"S.PPPPPP.P",
				},
			}
			idx := (frame / 3) % len(toolFrames)
			spriteGrid = toolFrames[idx]

			pulses := []string{" ─ ✦", " ──✧"}
			row0Right = success.Render(pulses[idx])
			label := truncateToWidth("running · "+toolName, max(8, width-14))
			statusText = success.Render(label)
		} else {
			writeFrames := [][]string{
				{
					"..P....P..",
					"..PPPPPP..",
					"..P.PP.P..",
					"SSPPPPPPP.",
				},
				{
					"..P....P..",
					"..PPPPPP..",
					".SP.PP.P..",
					"S.PPPPPP.P",
				},
				{
					"..P....P..",
					"..PPPPPP..",
					"..P.PP.PP.",
					"SSPPPPPP..",
				},
			}
			idx := (frame / 2) % len(writeFrames)
			spriteGrid = writeFrames[idx]

			sparks := []string{" · ✦ ·", "  · ✧ ·", " · ✦ · ", "✧ · ✦  "}
			row0Right = silver.Render(sparks[(frame/2)%len(sparks)])
			statusText = accent.Render("writing")
			if tps, ok := m.currentTokPerSec(now); ok {
				statusText += subtle.Render(fmt.Sprintf(" · %.0f tok/s", tps))
			}
		}

	case mascotSuccess:
		doneFrames := [][]string{
			{
				"..P....P..",
				"..PPPPPP..",
				"..P.PP.P..",
				".SPPPPPP.P",
			},
			{
				"..P....P..",
				"..PPPPPP..",
				".SP.PP.P..",
				"SSPPPPPPP.",
			},
		}
		idx := (frame / 6) % len(doneFrames)
		spriteGrid = doneFrames[idx]
		sparkles := []string{" ✦", " ✧"}
		row0Right = success.Render(sparkles[idx])
		statusText = success.Render("done")
		if m.lastTurn.Elapsed > 0 {
			statusText += subtle.Render(" · " + formatTurnElapsed(m.lastTurn.Elapsed))
		}

	case mascotError:
		errFrames := [][]string{
			{
				"..P....P..",
				"..PPPPPP..",
				"..P.PP.P..",
				".SPPPPPP.P",
			},
			{
				"..P....P..",
				"..PPPPPP..",
				".SP.PP.P..",
				"S.PPPPPP.P",
			},
		}
		idx := (frame / 4) % len(errFrames)
		spriteGrid = errFrames[idx]
		alerts := []string{" !", " ·"}
		row0Right = danger.Render(alerts[idx])
		statusText = danger.Render("stumbled")

	default:
		// Calm idle vigil: gentle scarf breeze and occasional blink.
		idleFrames := [][]string{
			{
				"..P....P..",
				"..PPPPPP..",
				"..P.PP.P..",
				"SSPPPPPPP.",
			},
			{
				"..P....P..",
				"..PPPPPP..",
				".SP.PP.P..",
				"S.PPPPPP.P",
			},
			{
				"..P....P..",
				"..PPPPPP..",
				"..PPPPPP..",
				"SSPPPPPPP.",
			},
		}
		step := (frame / 8) % 16
		idx := 0
		if step%2 == 1 {
			idx = 1
		}
		if step == 15 {
			idx = 2
		}
		spriteGrid = idleFrames[idx]

		ambient := []string{" ☾ ·", " ☾  ·"}
		row0Right = silver.Render(ambient[(frame/12)%len(ambient)])
		statusText = subtle.Render("ready")
	}

	spriteLines := strings.Split(renderHalfBlockSprite(spriteGrid, pal), "\n")
	for len(spriteLines) < 2 {
		spriteLines = append(spriteLines, "")
	}

	row0 := alignLeftRight(" "+spriteLines[0]+row0Right, "", width)
	row1 := alignLeftRight(" "+spriteLines[1], statusText, width)

	return row0 + "\n" + row1
}

// alignLeftRight joins left and right segments with spaces so total width
// fits cleanly up to width (never exceeding width).
func alignLeftRight(left, right string, width int) string {
	lw := lipgloss.Width(left)
	rw := lipgloss.Width(right)
	if rw == 0 {
		if lw >= width {
			return truncateToWidth(left, width)
		}
		return padCellWidth(left, width)
	}
	if lw+1+rw > width {
		avail := max(0, width-1-rw)
		left = truncateToWidth(left, avail)
		lw = lipgloss.Width(left)
	}
	gap := max(1, width-lw-rw)
	return left + strings.Repeat(" ", gap) + right
}

// padCellWidth pads a styled string on the right with spaces to reach width.
func padCellWidth(s string, width int) string {
	w := lipgloss.Width(s)
	if w >= width {
		return s
	}
	return s + strings.Repeat(" ", width-w)
}
