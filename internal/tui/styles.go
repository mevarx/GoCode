// Package tui style tokens: single source of truth for visual language.
// Direction: cool chrome, warm content — colour alone distinguishes UI from output.
//
// Every value here derives from the active theme's semantic tokens; there is no
// hex in this file. rebuildStyles is the one place styles are constructed, so
// a theme switch repaints the whole bag without touching a call site.
package tui

import (
	"image/color"

	"charm.land/lipgloss/v2"
)

// Gutter is 2 cells to match marker glyphs; content indents, labels must not.
const (
	indentGutter = 2
	// One space reads as padding, two as a panel.
	rowPadCompact = 1
	// Extra space makes buttons look pressable.
	rowPadAction = 2
	// Matching weights so rules/dividers read as one UI language.
	separatorGlyph = "─"
	statusSepGlyph = "│"
)

// palette is the presentation view of a theme: semantic tokens grouped the way
// the existing renderers consume them. It exists so the theme refactor keeps
// the v1 style API stable; new code should read activeTheme.Tokens directly.
type palette struct {
	// Surfaces.
	bg      color.Color
	surface color.Color
	border  color.Color

	// Text ramp.
	text  color.Color
	muted color.Color

	// Interactive accent (chrome) and selection highlight.
	accent    color.Color
	highlight color.Color

	// Status semantics.
	success color.Color
	warning color.Color
	danger  color.Color

	onAccent color.Color

	// Speech roles.
	userBg color.Color
	userFg color.Color
	asstFg color.Color
	toolFg color.Color

	// Mascot.
	mascotBody  color.Color
	mascotEye   color.Color
	mascotMouth color.Color
	mascotTip   color.Color

	// Distinct from app background so bar reads as chrome.
	statusBarBg color.Color

	// Low-saturation fills so layered syntax stays legible.
	diffAddBg color.Color
	diffAddFg color.Color
	diffDelBg color.Color
	diffDelFg color.Color
	diffMeta  color.Color

	// Ramp so animated text reads as moving light.
	shimmerDim    color.Color
	shimmerBright color.Color
}

// projectPalette maps the semantic token set onto the legacy presentation
// roles. Each mapping is the nearest role: user messages speak in primary,
// assistant in accent, tool names in info, surfaces in the raised backgrounds.
func projectPalette(t Tokens) palette {
	return palette{
		bg:      t.BgBase,
		surface: t.BgLeastVisible,
		border:  t.Separator,

		text:  t.FgBase,
		muted: t.FgMoreSubtle,

		accent:    t.Primary,
		highlight: t.Secondary,

		success: t.Success,
		warning: t.Warning,
		danger:  t.Destructive,

		onAccent: t.OnPrimary,

		userBg: t.BgLessVisible,
		userFg: t.Primary,
		asstFg: t.Accent,
		toolFg: t.Info,

		mascotBody:  t.FgMoreSubtle,
		mascotEye:   t.Primary,
		mascotMouth: t.FgMostSubtle,
		mascotTip:   t.Success,

		statusBarBg: t.BgLeastVisible,

		diffAddBg: t.DiffInsertCodeBg,
		diffAddFg: t.DiffInsertFg,
		diffDelBg: t.DiffDeleteCodeBg,
		diffDelFg: t.DiffDeleteFg,
		diffMeta:  t.FgMoreSubtle,

		shimmerDim:    t.FgMostSubtle,
		shimmerBright: t.Accent,
	}
}

// col is the presentation palette, rebuilt with every theme switch. It is read
// by the tool-card renderer and the spinner in addition to this file.
var col palette

// Colour roles. Declared here, assigned by rebuildStyles so a theme switch has
// one funnel.
var (
	// colorBg must equal app background to repaint modal region.
	colorBg      color.Color
	colorSurface color.Color

	colorBorder color.Color

	// Muted stays legible but doesn't compete with body.
	colorText    color.Color
	colorMutedFg color.Color

	// Distinct hues so focused/selected never read as same.
	colorAccent    color.Color
	colorHighlight color.Color

	// Separate hues from speech roles: green here means fine, there means assistant.
	colorSuccess color.Color
	colorWarning color.Color
	colorDanger  color.Color

	// Each speaker owns a hue; fills only for quoted user/tool text.
	colorUserFg color.Color
	colorAsstFg color.Color
	colorToolFg color.Color
)

// Style bag. Same names as v1 so renderers and tests keep compiling.
var (
	statusBarStyle       lipgloss.Style
	statusProviderStyle  lipgloss.Style
	statusModelStyle     lipgloss.Style
	statusPathStyle      lipgloss.Style
	statusStreamingStyle lipgloss.Style
	statusMetricsStyle   lipgloss.Style
	statusSeparator      string

	userLabelStyle     lipgloss.Style
	asstLabelStyle     lipgloss.Style
	toolLabelStyle     lipgloss.Style
	toolDoneLabelStyle lipgloss.Style
	toolBodyStyle      lipgloss.Style
	toolFaintStyle     lipgloss.Style
	spinnerSuffixStyle lipgloss.Style
	errorStyle         lipgloss.Style
	systemStyle        lipgloss.Style

	inputBoxStyle  lipgloss.Style
	inputHintStyle lipgloss.Style
	steerChipStyle lipgloss.Style

	modalOverlayStyle  lipgloss.Style
	modalToolNameStyle lipgloss.Style
	modalArgKeyStyle   lipgloss.Style
	modalArgValStyle   lipgloss.Style

	colorMascotBody  color.Color
	colorMascotEye   color.Color
	colorMascotMouth color.Color
	colorMascotTip   color.Color

	// Struct so one sprite renders in multiple palettes (tests use unstyled).
	mascotFaceStyles mascotStyles
	// Inline status-bar mascot shares statusBarBg so there are no gaps.
	mascotBarStyles mascotStyles

	bannerTitleStyle   lipgloss.Style
	bannerTaglineStyle lipgloss.Style
	bannerHintStyle    lipgloss.Style
	bannerCardStyle    lipgloss.Style
	bannerDividerStyle lipgloss.Style
	bannerKeyStyle     lipgloss.Style
	bannerDescStyle    lipgloss.Style
	chipTextStyle      lipgloss.Style
	chipVersionStyle   lipgloss.Style
	chipProviderStyle  lipgloss.Style
	chipModelStyle     lipgloss.Style
	compactTitleStyle  lipgloss.Style
	compactMutedStyle  lipgloss.Style
	compactFaintStyle  lipgloss.Style

	// Framed input composer styles.
	composerFocusedStyle   lipgloss.Style
	composerBlurredStyle   lipgloss.Style
	composerBusyStyle      lipgloss.Style
	promptDotsFocusedStyle lipgloss.Style
	promptDotsBlurredStyle lipgloss.Style
	promptBadgeStyle       lipgloss.Style
	composerHintStyle      lipgloss.Style

	// Structured sidebar styles.
	sidebarPanelStyle        lipgloss.Style
	sidebarDividerStyle      lipgloss.Style
	sidebarDividerFocusStyle lipgloss.Style
	sidebarSectionTitleStyle lipgloss.Style
	sidebarRuleStyle         lipgloss.Style
	sidebarValueStyle        lipgloss.Style
	sidebarMutedStyle        lipgloss.Style
	sidebarAccentStyle       lipgloss.Style
	sidebarOnlineDotStyle    lipgloss.Style
	sidebarPlanDoneStyle     lipgloss.Style
	sidebarPlanActiveStyle   lipgloss.Style
	sidebarPlanPendingStyle  lipgloss.Style

	// Transcript card & rail styles.
	userCardStyle     lipgloss.Style
	toolRailStyle     lipgloss.Style
	toolDoneRailStyle lipgloss.Style
)

func overrideOr(override, fallback color.Color) color.Color {
	if override != nil {
		return override
	}
	return fallback
}

func init() {
	rebuildStyles()
}

// mascotStyles carries the four mascot roles as independent styles, so one
// sprite can render in any palette.
type mascotStyles struct {
	body  lipgloss.Style
	eye   lipgloss.Style
	mouth lipgloss.Style
	tip   lipgloss.Style
}

// rebuildStyles is the theme → style derivation function: one pass, every
// token. It runs at package init and on each ActivateTheme.
func rebuildStyles() {
	col = projectPalette(activeTheme.Tokens)

	// Colour roles.
	colorBg = col.bg
	colorSurface = col.surface
	colorBorder = col.border
	colorText = col.text
	colorMutedFg = col.muted
	colorAccent = col.accent
	colorHighlight = col.highlight
	colorSuccess = col.success
	colorWarning = col.warning
	colorDanger = col.danger
	colorUserFg = col.userFg
	colorAsstFg = col.asstFg
	colorToolFg = col.toolFg

	// Status bar. Side padding is load-bearing for renderStatusBar width math.
	statusBarStyle = lipgloss.NewStyle().
		Background(col.statusBarBg).
		Foreground(colorMutedFg).
		Padding(0, rowPadCompact)

	statusProviderStyle = statusBarStyle.
		Foreground(colorAccent).
		Bold(true)

	statusModelStyle = statusBarStyle.
		Foreground(colorHighlight)

	statusPathStyle = statusBarStyle.
		Foreground(colorMutedFg)

	// Warning, not accent, so running turn differs from provider name.
	statusStreamingStyle = statusBarStyle.
		Foreground(colorWarning).
		Bold(true)

	// Padding already spaces glyph; no extra spaces or gap triples.
	statusSeparator = statusBarStyle.
		Foreground(colorBorder).
		Render(statusSepGlyph)

	// Turn metrics are secondary information: muted like the workspace path.
	statusMetricsStyle = statusBarStyle.
		Foreground(colorMutedFg)

	// Shimmer band: same fill and weight as the bar, three brightness tiers.
	shimmerTierStyles = [3]lipgloss.Style{
		lipgloss.NewStyle().Background(col.statusBarBg).Bold(true).Foreground(col.shimmerDim),
		lipgloss.NewStyle().Background(col.statusBarBg).Bold(true).Foreground(col.accent),
		lipgloss.NewStyle().Background(col.statusBarBg).Bold(true).Foreground(col.shimmerBright),
	}

	// Labels margin-free; bodies share one gutter for a single aligned column.
	userLabelStyle = lipgloss.NewStyle().
		Foreground(colorUserFg).
		Bold(true)

	asstLabelStyle = lipgloss.NewStyle().
		Foreground(colorAsstFg).
		Bold(true)

	toolLabelStyle = lipgloss.NewStyle().
		Foreground(colorToolFg).
		Bold(true)

	// A finished tool card leads with its ✓, so the label carries the success
	// role instead of the tool hue; the body stays in the tool bubble.
	toolDoneLabelStyle = lipgloss.NewStyle().
		Foreground(colorSuccess).
		Bold(true)

	// The tool-card body sits indented on the less-visible
	// surface with a left accent rail; params render faint inside it.
	toolBodyStyle = lipgloss.NewStyle().
		Border(lipgloss.NormalBorder(), false, false, false, true).
		BorderForeground(colorToolFg).
		Background(activeTheme.Tokens.BgLessVisible).
		Padding(0, rowPadCompact).
		MarginLeft(indentGutter)

	toolFaintStyle = lipgloss.NewStyle().
		Foreground(activeTheme.Tokens.FgMoreSubtle)

	// The spinner's elapsed suffix is data, not decoration: faint like the
	// params so it never competes with the cycling glyphs.
	spinnerSuffixStyle = lipgloss.NewStyle().
		Foreground(activeTheme.Tokens.FgMoreSubtle)

	// Gutter already in text prefix; margin would indent twice.
	errorStyle = lipgloss.NewStyle().
		Foreground(colorDanger).
		Bold(true)

	systemStyle = lipgloss.NewStyle().
		Foreground(colorMutedFg).
		Italic(true)

	// Focus is hue plus fill so it survives flattened colour; blurred keeps same geometry.
	inputBoxStyle = lipgloss.NewStyle().
		Border(lipgloss.RoundedBorder()).
		BorderForeground(colorAccent).
		Background(colorSurface).
		Padding(0, rowPadCompact)

	inputHintStyle = lipgloss.NewStyle().
		Foreground(colorMutedFg).
		Italic(true)

	// Queued-steering indicator: visible but quieter than the input border.
	steerChipStyle = lipgloss.NewStyle().
		Foreground(colorAccent).
		PaddingLeft(rowPadCompact)

	// Neutral panel; danger signal lives in title/deny button only.
	modalOverlayStyle = lipgloss.NewStyle().
		Border(lipgloss.RoundedBorder()).
		BorderForeground(colorBorder).
		Padding(1, rowPadAction).
		Background(colorBg)

	modalToolNameStyle = lipgloss.NewStyle().
		Foreground(colorWarning).
		Bold(true)

	// Muted keys, body values so args read as pairs.
	modalArgKeyStyle = lipgloss.NewStyle().
		Foreground(colorMutedFg)

	modalArgValStyle = lipgloss.NewStyle().
		Foreground(colorText)

		// Same chrome as UI; only eye/tip saturated.
	colorMascotBody = col.mascotBody
	colorMascotEye = col.mascotEye
	colorMascotMouth = col.mascotMouth
	colorMascotTip = col.mascotTip

	// Struct so one sprite renders in multiple palettes (tests use unstyled).
	mascotFaceStyles = mascotStyles{
		body:  lipgloss.NewStyle().Foreground(colorMascotBody),
		eye:   lipgloss.NewStyle().Foreground(colorMascotEye).Bold(true),
		mouth: lipgloss.NewStyle().Foreground(colorMascotMouth),
		tip:   lipgloss.NewStyle().Foreground(colorMascotTip).Bold(true),
	}
	mascotBarStyles = mascotStyles{
		body:  lipgloss.NewStyle().Foreground(colorMascotBody).Background(col.statusBarBg),
		eye:   lipgloss.NewStyle().Foreground(colorMascotEye).Background(col.statusBarBg).Bold(true),
		mouth: lipgloss.NewStyle().Foreground(colorMascotMouth).Background(col.statusBarBg),
		tip:   lipgloss.NewStyle().Foreground(colorMascotTip).Background(col.statusBarBg).Bold(true),
	}

	// Startup banner tokens.
	bannerTitleStyle = lipgloss.NewStyle().Foreground(colorText).Bold(true)

	bannerTaglineStyle = lipgloss.NewStyle().Foreground(colorMutedFg).Italic(true)

	bannerHintStyle = lipgloss.NewStyle().Foreground(colorMutedFg).Italic(true)

	bannerCardStyle = lipgloss.NewStyle().
		Border(lipgloss.RoundedBorder()).
		BorderForeground(colorBorder).
		Background(col.surface).
		Padding(1, 3)

	bannerDividerStyle = lipgloss.NewStyle().
		Foreground(colorBorder).
		Background(col.surface)

	bannerKeyStyle = lipgloss.NewStyle().
		Foreground(colorAccent).
		Background(col.surface).
		Bold(true)

	bannerDescStyle = lipgloss.NewStyle().
		Foreground(colorMutedFg).
		Background(col.surface)

	// Soft-tinted pills for metadata chips.
	chipTextStyle = lipgloss.NewStyle().Background(col.userBg).Bold(true).Padding(0, rowPadCompact)

	chipVersionStyle = chipTextStyle.Foreground(colorAccent)
	chipProviderStyle = chipTextStyle.Foreground(colorSuccess)
	chipModelStyle = chipTextStyle.Foreground(colorWarning)

	compactTitleStyle = lipgloss.NewStyle().Foreground(colorAccent).Bold(true)
	compactMutedStyle = lipgloss.NewStyle().Foreground(colorMutedFg)
	compactFaintStyle = lipgloss.NewStyle().Foreground(colorMutedFg)

	// Framed input composer styles.
	t := activeTheme.Tokens
	ov := activeTheme.Overrides
	composerFocusedStyle = lipgloss.NewStyle().
		Border(lipgloss.RoundedBorder()).
		BorderForeground(overrideOr(ov.ShellBorderFocused, t.Primary)).
		Background(t.BgLessVisible).
		Padding(0, rowPadCompact)

	composerBlurredStyle = lipgloss.NewStyle().
		Border(lipgloss.RoundedBorder()).
		BorderForeground(overrideOr(ov.ShellBorderBlurred, t.Separator)).
		Background(t.BgLessVisible).
		Padding(0, rowPadCompact)

	composerBusyStyle = lipgloss.NewStyle().
		Border(lipgloss.RoundedBorder()).
		BorderForeground(t.Warning).
		Background(t.BgLessVisible).
		Padding(0, rowPadCompact)

	promptDotsFocusedStyle = lipgloss.NewStyle().
		Foreground(overrideOr(ov.PromptDotsFocused, t.Primary)).
		Background(t.BgLessVisible).
		Bold(true)

	promptDotsBlurredStyle = lipgloss.NewStyle().
		Foreground(overrideOr(ov.PromptDotsBlurred, t.FgMostSubtle)).
		Background(t.BgLessVisible)

	promptBadgeStyle = lipgloss.NewStyle().
		Foreground(overrideOr(ov.PromptBadgeFg, t.OnPrimary)).
		Background(overrideOr(ov.PromptBadgeBg, t.Warning)).
		Bold(true)

	composerHintStyle = lipgloss.NewStyle().
		Foreground(t.FgMostSubtle).
		Background(t.BgLessVisible)

	// Structured sidebar styles.
	sidebarPanelStyle = lipgloss.NewStyle().
		Background(t.BgLeastVisible).
		Padding(0, rowPadCompact)

	sidebarDividerStyle = lipgloss.NewStyle().
		Foreground(t.Separator)

	sidebarDividerFocusStyle = lipgloss.NewStyle().
		Foreground(t.Primary)

	sidebarSectionTitleStyle = lipgloss.NewStyle().
		Foreground(t.FgMoreSubtle).
		Background(t.BgLeastVisible).
		Bold(true)

	sidebarRuleStyle = lipgloss.NewStyle().
		Foreground(t.Separator).
		Background(t.BgLeastVisible)

	sidebarValueStyle = lipgloss.NewStyle().
		Foreground(t.FgBase).
		Background(t.BgLeastVisible)

	sidebarMutedStyle = lipgloss.NewStyle().
		Foreground(t.FgMoreSubtle).
		Background(t.BgLeastVisible)

	sidebarAccentStyle = lipgloss.NewStyle().
		Foreground(t.Secondary).
		Background(t.BgLeastVisible).
		Bold(true)

	sidebarOnlineDotStyle = lipgloss.NewStyle().
		Foreground(t.Success).
		Background(t.BgLeastVisible)

	sidebarPlanDoneStyle = lipgloss.NewStyle().
		Foreground(t.Success).
		Background(t.BgLeastVisible)

	sidebarPlanActiveStyle = lipgloss.NewStyle().
		Foreground(t.Primary).
		Background(t.BgLeastVisible).
		Bold(true)

	sidebarPlanPendingStyle = lipgloss.NewStyle().
		Foreground(t.FgMoreSubtle).
		Background(t.BgLeastVisible)

	// Transcript cards and rails.
	userCardStyle = lipgloss.NewStyle().
		Background(col.userBg).
		Foreground(colorText).
		Padding(0, rowPadCompact)

	toolRailStyle = lipgloss.NewStyle().
		Foreground(colorToolFg)

	toolDoneRailStyle = lipgloss.NewStyle().
		Foreground(colorSuccess)
}
