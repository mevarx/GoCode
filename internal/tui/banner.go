package tui

import (
	"fmt"
	"strings"
	"time"

	"charm.land/lipgloss/v2"
)

// Mascot leads so the user learns to read it before needing the name.
func renderBanner(providerName, modelName, version string, termWidth int) string {
	if termWidth > 0 && termWidth < 54 {
		return renderCompactBanner(providerName, modelName, version, termWidth)
	}

	hero := newMascot().rest().hero(time.Now(), mascotFaceStyles)

	title := gradientWordmark(20)
	tagline := bannerTaglineStyle.Render("terminal coding agent")
	chips := renderSessionChips(providerName, modelName, version)

	// Align name/tagline/chips beside the mascot portrait so the pair reads as one unit.
	rightCol := lipgloss.JoinVertical(
		lipgloss.Left,
		"",
		title,
		tagline,
		"",
		chips,
	)
	meta := lipgloss.JoinHorizontal(
		lipgloss.Top,
		lipgloss.NewStyle().Width(mascotHeroWidth+2).Render(hero),
		"  ",
		rightCol,
	)

	grid := renderBannerQuickStart()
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
	}
	return "\n" + card
}

var mascotHeroWidth = lipgloss.Width(stripANSI(mascotFaceStyles.body.Render("  ╭─────╮")))

// Naming the endpoint here avoids discovering the wrong one mid-task.
func renderSessionChips(providerName, modelName, version string) string {
	chip := func(style lipgloss.Style, label, value string) string {
		if value == "" {
			return ""
		}
		return style.Render(label + value)
	}

	var parts []string
	for _, s := range []string{
		chip(chipVersionStyle, "v", version),
		chip(chipProviderStyle, "", providerName),
		chip(chipModelStyle, "", modelName),
	} {
		if s != "" {
			parts = append(parts, s)
		}
	}
	return strings.Join(parts, " ")
}

func renderBannerQuickStart() string {
	entry := func(key, desc string) string {
		k := bannerKeyStyle.Render(fmt.Sprintf("%-9s", key))
		d := bannerDescStyle.Render(fmt.Sprintf("%-16s", desc))
		return k + " " + d
	}
	rows := []string{
		entry("@file", "attach context") + "   " + entry("/model", "switch model"),
		entry("/theme", "change theme") + "   " + entry("/sessions", "resume session"),
		entry("Ctrl+K", "command palette") + "   " + entry("/help", "all commands"),
	}
	return strings.Join(rows, "\n")
}

// Kept to one line so it can't wrap and push the input box off screen.
func renderBannerHints() string {
	return bannerHintStyle.Render("  /help commands · Ctrl+L switch model · Ctrl+C quit")
}

// Narrow-terminal fallback: no mascot, squeezed into 30 columns it's noise.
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
