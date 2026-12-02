package tui

import (
	"fmt"
	"strings"

	"charm.land/lipgloss/v2"
)

// renderPixelMascot draws a symmetric 11-cell geometric Claude/Codex-style
// block cyber-bot with zero smilies.
func renderPixelMascot() string {
	chassis := lipgloss.NewStyle().Foreground(col.accent)
	visor := lipgloss.NewStyle().Foreground(col.highlight).Bold(true)
	core := lipgloss.NewStyle().Foreground(col.success).Bold(true)
	trim := lipgloss.NewStyle().Foreground(col.muted)

	rows := []string{
		trim.Render("    ▗") + core.Render("▄") + trim.Render("▖    "),
		chassis.Render("  ▛▀▀▀▀▀▜  "),
		chassis.Render(" ▐") + visor.Render(" ▪ ━ ▪ ") + chassis.Render("▌ "),
		chassis.Render("  ▙▄▄") + core.Render("◈") + chassis.Render("▄▄▟  "),
		trim.Render("   ▟") + chassis.Render("▀▀▀") + trim.Render("▙   "),
	}
	return strings.Join(rows, "\n")
}

// renderGoCodeBlockLogo draws a crisp 3-line geometric block-letter GOCODE wordmark
// with a horizontal theme gradient.
func renderGoCodeBlockLogo() string {
	lines := []string{
		"█▀▀ █▀█ █▀▀ █▀█ █▀▄ █▀▀",
		"█ █ █ █ █   █ █ █ █ █▀▀",
		"▀▀▀ ▀▀▀ ▀▀▀ ▀▀▀ ▀▀  ▀▀▀",
	}
	maxW := lipgloss.Width(lines[0])
	shades := lipgloss.Blend1D(max(2, maxW), activeTheme.Tokens.Primary, activeTheme.Tokens.Secondary)
	out := make([]string, len(lines))
	for r, line := range lines {
		var b strings.Builder
		colIdx := 0
		for _, ch := range line {
			c := shades[min(colIdx, len(shades)-1)]
			b.WriteString(lipgloss.NewStyle().Foreground(c).Bold(true).Render(string(ch)))
			colIdx++
		}
		out[r] = b.String()
	}
	return strings.Join(out, "\n")
}

func formatVersionLabel(version string) string {
	if version == "" || version == "dev" || strings.HasPrefix(version, "v") {
		return version
	}
	return "v" + version
}

// renderBanner builds a responsive startup hero scaled to the terminal width.
func renderBanner(providerName, modelName, version string, termWidth int) string {
	if termWidth > 0 && termWidth < 54 {
		return renderCompactBanner(providerName, modelName, version, termWidth)
	}

	bot := renderPixelMascot()
	tagline := bannerTaglineStyle.Render("autonomous terminal coding agent")
	chips := renderSessionChips(providerName, modelName, version)

	var titleBlock string
	if termWidth == 0 || termWidth >= 68 {
		titleBlock = lipgloss.JoinVertical(
			lipgloss.Left,
			renderGoCodeBlockLogo(),
			tagline,
			"",
			chips,
		)
	} else {
		titleBlock = lipgloss.JoinVertical(
			lipgloss.Left,
			"",
			gradientWordmark(20),
			tagline,
			"",
			chips,
		)
	}

	meta := lipgloss.JoinHorizontal(
		lipgloss.Top,
		bot,
		"   ",
		titleBlock,
	)

	grid := renderBannerQuickStart(termWidth == 0 || termWidth >= 68)
	innerW := max(lipgloss.Width(meta), lipgloss.Width(grid))
	divider := bannerDividerStyle.Render(strings.Repeat("─", innerW))

	cardBody := lipgloss.JoinVertical(
		lipgloss.Left,
		meta,
		"",
		divider,
		"",
		grid,
	)

	card := bannerCardStyle.Render(cardBody)
	if termWidth > lipgloss.Width(card) {
		card = lipgloss.NewStyle().
			Width(termWidth).
			Align(lipgloss.Center).
			Render(card)
	} else if termWidth > 0 {
		card = lipgloss.NewStyle().MaxWidth(termWidth).Render(card)
	}
	return card
}

// Naming the endpoint here avoids discovering the wrong one mid-task.
func renderSessionChips(providerName, modelName, version string) string {
	chip := func(style lipgloss.Style, value string) string {
		if value == "" {
			return ""
		}
		return style.Render(value)
	}

	var parts []string
	for _, s := range []string{
		chip(chipVersionStyle, formatVersionLabel(version)),
		chip(chipProviderStyle, providerName),
		chip(chipModelStyle, modelName),
	} {
		if s != "" {
			parts = append(parts, s)
		}
	}
	return strings.Join(parts, " ")
}

func renderBannerQuickStart(twoCol bool) string {
	entry := func(key, desc string) string {
		k := bannerKeyStyle.Render(fmt.Sprintf("%-9s", key))
		d := bannerDescStyle.Render(fmt.Sprintf("%-16s", desc))
		return k + " " + d
	}
	if !twoCol {
		return strings.Join([]string{
			entry("@file", "attach context"),
			entry("/model", "switch model"),
			entry("/theme", "change theme"),
			entry("/help", "commands"),
		}, "\n")
	}
	rows := []string{
		entry("@file", "attach context") + "   " + entry("/model", "switch model"),
		entry("/theme", "change theme") + "   " + entry("/sessions", "resume session"),
		entry("Ctrl+K", "command palette") + "   " + entry("/help", "all commands"),
	}
	return strings.Join(rows, "\n")
}

// Narrow-terminal fallback: no pixel bot, clean minimal header.
func renderCompactBanner(providerName, modelName, version string, termWidth int) string {
	center := lipgloss.NewStyle().Align(lipgloss.Center).Width(termWidth)

	return strings.Join([]string{
		compactTitleStyle.Render(center.Render("GoCode")),
		compactMutedStyle.Render(center.Render("terminal coding agent")),
		compactFaintStyle.Render(center.Render(fmt.Sprintf("%s · %s · v%s", providerName, modelName, version))),
		"",
		compactFaintStyle.Render(center.Render("/help for commands")),
	}, "\n")
}
