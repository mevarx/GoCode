package tui

import (
	"fmt"
	"strings"

	"charm.land/lipgloss/v2"
)

// renderPixelMascot draws a crisp 12x8 monochrome half-block Pixel Cat
// (4 terminal rows high) with pointed ears, cutout eyes, titanium scarf,
// and curled tail adapted cleanly from activeTheme.Tokens.
func renderPixelMascot() string {
	grid := []string{
		"...PP..PP...",
		"...PPPPPP...",
		"..PP.PP.PP..",
		"..PPPPPPPP..",
		".SSSSSSSS...",
		"SS.PPPPPP.P.",
		"...PPPPPPP..",
		"...PP..PP...",
	}
	return renderHalfBlockSprite(grid, companionPalette())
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

// renderBannerWithProviderState builds the startup hero card, adapting quick-start
// shortcuts when no provider is configured yet (hiding /model until /provider runs).
func renderBannerWithProviderState(providerName, modelName, version string, termWidth int, providerConfigured bool) string {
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

	grid := renderBannerQuickStart(termWidth == 0 || termWidth >= 68, providerConfigured)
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
	if verChip := chip(chipVersionStyle, formatVersionLabel(version)); verChip != "" {
		parts = append(parts, verChip)
	}
	if providerName == "" {
		parts = append(parts, chip(chipProviderStyle, "no provider · /provider"))
	} else {
		if pChip := chip(chipProviderStyle, providerName); pChip != "" {
			parts = append(parts, pChip)
		}
		if mChip := chip(chipModelStyle, modelName); mChip != "" {
			parts = append(parts, mChip)
		}
	}
	return strings.Join(parts, " ")
}

func renderBannerQuickStart(twoCol, providerConfigured bool) string {
	entry := func(key, desc string) string {
		k := bannerKeyStyle.Render(fmt.Sprintf("%-9s", key))
		d := bannerDescStyle.Render(fmt.Sprintf("%-16s", desc))
		return k + " " + d
	}
	secondCmd, secondDesc := "/provider", "choose provider"
	if providerConfigured {
		secondCmd, secondDesc = "/model", "switch model"
	}
	if !twoCol {
		return strings.Join([]string{
			entry("@file", "attach context"),
			entry(secondCmd, secondDesc),
			entry("/theme", "change theme"),
			entry("/help", "commands"),
		}, "\n")
	}
	rows := []string{
		entry("@file", "attach context") + "   " + entry(secondCmd, secondDesc),
		entry("/theme", "change theme") + "   " + entry("/orchestrate", "subagents"),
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
