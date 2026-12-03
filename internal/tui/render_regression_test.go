package tui

import (
	"context"
	"errors"
	"path/filepath"
	"strings"
	"testing"
	"time"

	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"
	"github.com/mevarx/Perrin/internal/agent"
	"github.com/mevarx/Perrin/internal/config"
	"github.com/mevarx/Perrin/internal/provider"
	"github.com/mevarx/Perrin/internal/tools"
)

func TestClippedToolOutputDoesNotLeakBackground(t *testing.T) {
	m := drive(newTestModel(nil), tea.WindowSizeMsg{Width: 80, Height: 25})
	item := m.renderChatItem(ChatMessage{Role: RoleTool, Label: "Perrin", Content: "Active Provider: ollama\nAvailable Providers: " + strings.Repeat("provider, ", 30)}, false)
	last := strings.Split(item, "\n")[2]
	if !strings.Contains(last, "\x1b[") {
		t.Fatalf("fixture lost its style: %q", last)
	}
	if !strings.HasSuffix(last, "\x1b[m") && !strings.HasSuffix(last, "\x1b[0m") {
		t.Fatalf("truncated tool output leaves its background active: %q", last)
	}
}

func TestHorizontalTranscriptScrollUsesStyledCells(t *testing.T) {
	m := drive(newTestModel(nil), tea.WindowSizeMsg{Width: 80, Height: 25})
	m.hOffset = map[int]int{0: 5}
	msg := ChatMessage{Role: RoleError, Label: "Perrin", Content: "long error: 日🙂abc " + strings.Repeat("tail ", 30)}
	base := stripANSI(m.renderMessage(msg))
	// The prefix before Perrin is two cells; five cells into the line lands on 'r'.
	got := m.renderChatItemView(0, msg, false)
	if !strings.HasPrefix(stripANSI(got), "  rin: long error:") || !strings.Contains(got, "\x1b[") {
		t.Fatalf("horizontal scroll did not preserve text/style: base=%q got=%q", base, got)
	}
	if lipgloss.Width(got) > m.chatContentWidth() {
		t.Fatalf("scrolled item exceeds transcript width: %q", got)
	}
}

func TestRenderedFooterShowsTranscriptKeysAndCompletion(t *testing.T) {
	m := drive(newTestModel(nil), tea.WindowSizeMsg{Width: 140, Height: 40})
	m.workspaceRoot = "workspace"
	for _, want := range []string{"Ctrl+/ shortcuts", "workspace"} {
		if !strings.Contains(stripANSI(m.View().Content), want) {
			t.Errorf("rendered frame hides %q", want)
		}
	}
	m.completionHint = "/compact  /clear"
	if !strings.Contains(stripANSI(m.View().Content), m.completionHint) {
		t.Error("rendered frame hides the active command completion")
	}
}

func TestPerrinReportsWrapInsteadOfHidingProviderNames(t *testing.T) {
	for _, isError := range []bool{false, true} {
		m := drive(newTestModel(nil), tea.WindowSizeMsg{Width: 80, Height: 25})
		m = drive(m, agentToolMsg{name: "Perrin", isError: isError,
			result: "Available providers: " + strings.Repeat("another-provider, ", 8) + "opencode-go"})
		if got := stripANSI(m.View().Content); !strings.Contains(got, "opencode-go") {
			t.Errorf("the last provider is clipped (error=%t): %q", isError, got)
		}
	}
}

func TestSettledAssistantTailCollapsesWithoutAnotherMessage(t *testing.T) {
	m := drive(newTestModel(nil), tea.WindowSizeMsg{Width: 80, Height: 25})
	m.streaming = true
	text := strings.Repeat("paragraph\n\n", 18) + "last paragraph"
	m = drive(m, agentChunkMsg{delta: text})
	m = drive(m, animTickMsg{at: msgNow(), epoch: m.animEpoch, seq: m.clockSeq})
	if strings.Contains(stripANSI(m.viewport.GetContent()), "space to expand") {
		t.Fatal("the live response must not be collapsed")
	}
	m = drive(m, agentDoneMsg{})
	if !strings.Contains(stripANSI(m.viewport.GetContent()), "space to expand") {
		t.Fatal("the transcript reused the uncollapsed live render after the turn ended")
	}
}

func TestToolCardSeparatesAssistantStreamingBlocks(t *testing.T) {
	m := drive(newTestModel(nil), tea.WindowSizeMsg{Width: 80, Height: 25})
	m.streaming = true
	m.motion = MotionSettings{Mode: MotionOff}
	m = drive(m, agentChunkMsg{delta: "before the tool"})
	m = drive(m, agentToolDeltaMsg{name: "read", toolCallID: "call", args: "{}"})
	m = drive(m, agentToolStartMsg{name: "read", toolCallID: "call", args: "{}"})
	m = drive(m, agentToolMsg{name: "read", toolCallID: "call", result: "tool output"})
	m = drive(m, agentChunkMsg{delta: "after the tool"})
	m = drive(m, agentDoneMsg{})
	if len(m.messages) != 3 || m.messages[0].Content != "before the tool" ||
		m.messages[1].Content != "tool output" || m.messages[2].Content != "after the tool" {
		t.Fatalf("assistant text was lost or replayed across the tool card: %+v", m.messages)
	}
}

func TestPromptAndTranscriptRepaintOnThemePreview(t *testing.T) {
	restoreTheme(t)
	m := drive(newTestModel(nil), tea.WindowSizeMsg{Width: 80, Height: 25})
	m.addMessage(ChatMessage{Role: RoleUser, Label: "You", Content: "example"})
	before := m.viewport.GetContent()
	m.openThemePicker()
	for i, item := range m.themeItems {
		if item.(themeItem).name == LightThemeName {
			m.themePicker.Select(i)
			break
		}
	}
	m.previewThemeSelection()
	if activeTheme.Name != LightThemeName || m.viewport.GetContent() == before {
		t.Error("theme preview left the transcript painted in the old theme")
	}
	prompt := m.renderInputArea()
	if !strings.Contains(prompt, sgrFg(activeTheme.Tokens.FgSubtle)) || strings.Contains(prompt, "\x1b[40m") {
		t.Errorf("prompt still uses the default black textarea colors: %q", prompt)
	}
	if !strings.Contains(stripANSI(prompt), "::: Ask Perrin anything") {
		t.Error("framed composer missing Perrin prompt")
	}
}

func TestFramedComposerReflectsFocusAndBusyState(t *testing.T) {
	restoreTheme(t)
	m := drive(newTestModel(nil), tea.WindowSizeMsg{Width: 100, Height: 30})
	m.setFocus(focusEditor)
	focused := m.renderInputArea()
	if !strings.Contains(focused, "╭") || !strings.Contains(stripANSI(focused), "@ file") {
		t.Fatalf("focused composer missing rounded frame or hints:\n%s", focused)
	}
	m.setFocus(focusMain)
	blurred := m.renderInputArea()
	if focused == blurred {
		t.Error("composer did not visually distinguish focused and blurred states")
	}
	m.streaming = true
	m.queuedSteer = 1
	busy := m.renderInputArea()
	if !strings.Contains(stripANSI(busy), " !  ") {
		t.Errorf("busy composer missing steer badge:\n%s", stripANSI(busy))
	}
}

func TestSidebarShowsProgressBarAndPlanChecklist(t *testing.T) {
	restoreTheme(t)
	m := drive(newTestModel(nil), tea.WindowSizeMsg{Width: 140, Height: 40})
	m.lastTurn.PromptTokens = 500
	m.lastTurn.CompletionTokens = 120
	m.lastTurn.ContextTokens = 2500
	m.lastTurn.ContextBudget = 10000
	m.planStore = tools.NewPlanStore()
	m.planStore.Replace([]tools.PlanItem{
		{ID: "1", Text: "Read code", Status: tools.PlanStatusDone},
		{ID: "2", Text: "Edit file", Status: tools.PlanStatusInProgress},
		{ID: "3", Text: "Run tests", Status: tools.PlanStatusPending},
	})
	out := stripANSI(m.renderSidebar(31, 36))
	for _, want := range []string{"context", "━", "25%", "1/3 done", "✓ Read code", "▸ Edit file", "○ Run tests"} {
		if !strings.Contains(out, want) {
			t.Errorf("sidebar missing %q:\n%s", want, out)
		}
	}
}

func TestModalOverlaysUseUnifiedDialogFrame(t *testing.T) {
	restoreTheme(t)
	for _, tc := range []struct {
		kind  overlayKind
		title string
	}{
		{overlayPalette, "Command Palette"},
		{overlayPicker, "Select Model"},
		{overlaySession, "Sessions"},
		{overlayShortcuts, "Keyboard Shortcuts"},
	} {
		m := drive(newTestModel(nil), tea.WindowSizeMsg{Width: 100, Height: 30})
		m.overlays.push(tc.kind)
		out := stripANSI(m.View().Content)
		if !strings.Contains(out, tc.title) || !strings.Contains(out, "╱") {
			t.Errorf("overlay %v missing unified dialog frame title/rule %q", tc.kind, tc.title)
		}
	}
}

func TestHelpPopupOpensAboveComposerAndScrollsWithArrows(t *testing.T) {
	restoreTheme(t)
	m := drive(newTestModel(nil), tea.WindowSizeMsg{Width: 120, Height: 32})
	m.textarea.SetValue("/help")
	m = pressKey(m, tea.KeyPressMsg{Code: tea.KeyEnter})

	if !m.helpPopup.open {
		t.Fatal("submitting /help did not open inline help popup")
	}
	select {
	case got := <-m.inputCh:
		t.Fatalf("/help should not have been sent to inputCh, got %q", got)
	default:
	}

	view := stripANSI(m.View().Content)
	if !strings.Contains(view, "Help · Commands") || !strings.Contains(view, "↑/↓ scroll") {
		t.Fatalf("help popup missing header/footer in View:\n%s", view)
	}

	vis := m.helpPopupVisibleRows()
	for i := 0; i < vis+1; i++ {
		m = pressKey(m, tea.KeyPressMsg{Code: tea.KeyDown})
	}
	if m.helpPopup.sel != vis+1 || m.helpPopup.offset == 0 {
		t.Fatalf("down arrow did not scroll help popup: sel=%d offset=%d", m.helpPopup.sel, m.helpPopup.offset)
	}

	m = pressKey(m, tea.KeyPressMsg{Code: tea.KeyUp})
	if m.helpPopup.sel != vis {
		t.Fatalf("up arrow sel=%d, want %d", m.helpPopup.sel, vis)
	}

	// Select an argument-taking command (/model) and press Enter to stage it.
	for i, it := range m.helpPopup.items {
		if it.Name == "/model" {
			m.helpPopup.sel = i
			break
		}
	}
	m = pressKey(m, tea.KeyPressMsg{Code: tea.KeyEnter})
	if m.helpPopup.open {
		t.Fatal("Enter did not close help popup")
	}
	if got := m.textarea.Value(); got != "/model " {
		t.Fatalf("staged command = %q, want %q", got, "/model ")
	}
}

func TestOLEDThemesResolveAndApply(t *testing.T) {
	restoreTheme(t)
	m := drive(newTestModel(nil), tea.WindowSizeMsg{Width: 100, Height: 30})
	for _, name := range []string{"oled-gold", "oled-mono", "oled-amber"} {
		if err := m.ApplyTheme(name); err != nil {
			t.Fatalf("ApplyTheme(%q) failed: %v", name, err)
		}
		if got := activeTheme.Tokens.Hex("bg_base"); got != "#000000" {
			t.Errorf("theme %q bg_base = %s, want #000000", name, got)
		}
	}
}

func TestMascotHasNoSmilies(t *testing.T) {
	now := nowForTest()
	for _, st := range []mascotState{mascotIdle, mascotThinking, mascotWorking, mascotSuccess, mascotError} {
		m := newMascot()
		m.setState(st, now)
		for _, rendered := range []string{stripANSI(m.inline(now, mascotFaceStyles)), stripANSI(m.hero(now, mascotFaceStyles))} {
			for _, bad := range []string{"︶", "︵", "︷"} {
				if strings.Contains(rendered, bad) {
					t.Errorf("mascot state %v contains smiley glyph %q: %q", st, bad, rendered)
				}
			}
		}
	}
	bot := stripANSI(renderPixelMascot())
	if strings.ContainsAny(bot, "︶︵︷") {
		t.Errorf("pixel mascot contains smiley glyph: %q", bot)
	}
	botRows := strings.Split(bot, "\n")
	wantW := lipgloss.Width(botRows[0])
	for i, row := range botRows {
		if w := lipgloss.Width(row); w != wantW {
			t.Errorf("pixel mascot row %d width = %d, want %d: %q", i, w, wantW, row)
		}
	}
}

func TestSidebarShowsTelemetryAndASCIIWave(t *testing.T) {
	restoreTheme(t)
	m := drive(newTestModel(nil), tea.WindowSizeMsg{Width: 140, Height: 40})
	m.streaming = true
	m.turnStarted = msgNow().Add(-2 * time.Second)
	m.streamChars = 400
	out := stripANSI(m.renderSidebar(31, 36))
	for _, want := range []string{"telemetry", "tok/s", "2s", "up "} {
		if !strings.Contains(out, want) {
			t.Errorf("sidebar missing telemetry %q:\n%s", want, out)
		}
	}
	if !strings.ContainsAny(out, "▁▂▃▄▅▆▇█") {
		t.Errorf("streaming sidebar missing ASCII equalizer wave:\n%s", out)
	}
}

func TestResponsiveViewAtMultipleSizes(t *testing.T) {
	restoreTheme(t)
	for _, sz := range []struct{ w, h int }{
		{40, 14},
		{80, 24},
		{100, 28},
		{120, 30},
		{160, 44},
	} {
		m := drive(newTestModel(nil), tea.WindowSizeMsg{Width: sz.w, Height: sz.h})
		view := m.View().Content
		if gotH := lipgloss.Height(view); gotH > sz.h {
			t.Errorf("%dx%d: rendered height %d exceeds terminal height", sz.w, sz.h, gotH)
		}
		for i, line := range strings.Split(view, "\n") {
			if w := lipgloss.Width(line); w > sz.w {
				t.Errorf("%dx%d: line %d width %d exceeds terminal width", sz.w, sz.h, i, w)
			}
		}
	}
}

func TestThemeSlashCommandOpensPickerAndAppliesTheme(t *testing.T) {
	restoreTheme(t)
	m := drive(newTestModel(nil), tea.WindowSizeMsg{Width: 100, Height: 30})
	m.textarea.SetValue("/theme")
	m = pressKey(m, tea.KeyPressMsg{Code: tea.KeyEnter})
	if !m.overlays.has(overlayTheme) {
		t.Fatal("/theme did not open theme picker overlay")
	}
	m = pressKey(m, tea.KeyPressMsg{Code: tea.KeyEsc})

	t.Setenv("APPDATA", t.TempDir())
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	m.textarea.SetValue("/theme oled-gold")
	m = pressKey(m, tea.KeyPressMsg{Code: tea.KeyEnter})
	if activeTheme.Name != "oled-gold" {
		t.Fatalf("/theme oled-gold left active theme as %q", activeTheme.Name)
	}
}

func TestClearClsAndResetCommands(t *testing.T) {
	restoreTheme(t)
	m := drive(newTestModel(nil), tea.WindowSizeMsg{Width: 100, Height: 30})
	m.addMessage(ChatMessage{Role: RoleUser, Label: "You", Content: "hello"})
	m.addMessage(ChatMessage{Role: RoleAssistant, Label: "Perrin", Content: "world"})

	// /cls clears the TUI screen only without sending to inputCh.
	m.textarea.SetValue("/cls")
	m = pressKey(m, tea.KeyPressMsg{Code: tea.KeyEnter})
	if len(m.messages) != 0 {
		t.Fatalf("/cls left %d messages in transcript", len(m.messages))
	}
	select {
	case got := <-m.inputCh:
		t.Fatalf("/cls unexpectedly sent %q to inputCh", got)
	default:
	}

	// /clear clears the TUI screen, sends /clear to inputCh, and suppresses the follow-up cleared notice.
	m.addMessage(ChatMessage{Role: RoleUser, Label: "You", Content: "again"})
	m.textarea.SetValue("/clear")
	m = pressKey(m, tea.KeyPressMsg{Code: tea.KeyEnter})
	if len(m.messages) != 0 {
		t.Fatalf("/clear left %d messages in transcript", len(m.messages))
	}
	select {
	case got := <-m.inputCh:
		if got != "/clear" {
			t.Fatalf("/clear sent %q, want /clear", got)
		}
	case <-time.After(time.Second):
		t.Fatal("/clear did not send /clear to inputCh")
	}
	m = drive(m, agentToolMsg{name: "Perrin", result: "Session history cleared."})
	if len(m.messages) != 0 {
		t.Fatalf("/clear appended follow-up notice: %+v", m.messages)
	}

	// /reset keeps existing TUI messages and sends /clear to reset session history.
	m.addMessage(ChatMessage{Role: RoleUser, Label: "You", Content: "keep me"})
	m.textarea.SetValue("/reset")
	m = pressKey(m, tea.KeyPressMsg{Code: tea.KeyEnter})
	if len(m.messages) != 2 {
		t.Fatalf("/reset messages = %d, want 2 (existing + /reset)", len(m.messages))
	}
	select {
	case got := <-m.inputCh:
		if got != "/clear" {
			t.Fatalf("/reset sent %q, want /clear", got)
		}
	case <-time.After(time.Second):
		t.Fatal("/reset did not send /clear to inputCh")
	}
}

func TestSidebarShowsSystemGitAndQuota(t *testing.T) {
	restoreTheme(t)
	m := drive(newTestModel(nil), tea.WindowSizeMsg{Width: 140, Height: 40})
	m.sysStatus = systemStatus{
		ramUsedBytes:  8 * 1024 * 1024 * 1024,
		ramTotalBytes: 16 * 1024 * 1024 * 1024,
		ramPercent:    50,
		hasRAM:        true,
		batPercent:    78,
		batCharging:   true,
		hasBattery:    true,
		gitBranch:     "main",
		gitStaged:     2,
		gitModified:   3,
		gitUntracked:  1,
		hasGit:        true,
	}
	m.sessionPromptTokens = 1200
	m.sessionCompletionTokens = 350
	m.lastQuota = &provider.Quota{
		RemainingTokens:   45000,
		LimitTokens:       60000,
		RemainingRequests: 18,
		LimitRequests:     30,
	}
	out := stripANSI(m.renderSidebar(31, 44))
	for _, want := range []string{"ram 8.0/16G", "bat 78%+", "git", "⎇ main", "+2 ~3 ?1", "quota", "45.0k/60.0k", "18/30 req left", "used ↑1.2k ↓350"} {
		if !strings.Contains(out, want) {
			t.Errorf("sidebar missing %q:\n%s", want, out)
		}
	}
}

func TestThemePersistsAcrossPickerFilterAndRestart(t *testing.T) {
	restoreTheme(t)
	cfgDir := t.TempDir()
	t.Setenv("APPDATA", cfgDir)
	t.Setenv("XDG_CONFIG_HOME", cfgDir)

	m := drive(newTestModel(nil), tea.WindowSizeMsg{Width: 120, Height: 32})
	m.openThemePicker()
	for i, item := range m.themeItems {
		if ti, ok := item.(themeItem); ok && ti.name == "oled-gold" {
			m.themePicker.Select(i)
			break
		}
	}
	m = pressKey(m, tea.KeyPressMsg{Code: tea.KeyEnter})
	if m.overlays.has(overlayTheme) {
		t.Fatal("theme picker did not close on Enter")
	}
	if activeTheme.Name != "oled-gold" {
		t.Fatalf("active theme = %q, want oled-gold", activeTheme.Name)
	}

	reloaded, err := config.Load()
	if err != nil {
		t.Fatalf("config.Load failed: %v", err)
	}
	if reloaded.TUI.ActiveTheme != "oled-gold" {
		t.Fatalf("persisted active_theme = %q, want oled-gold", reloaded.TUI.ActiveTheme)
	}
	if applied := ApplyThemeSettings(reloaded.TUI.ActiveTheme); applied.Name != "oled-gold" {
		t.Fatalf("restarted ApplyThemeSettings = %q, want oled-gold", applied.Name)
	}
}

func TestCompanionStageRendersDistinctAnimationsPerState(t *testing.T) {
	restoreTheme(t)
	m := drive(newTestModel(nil), tea.WindowSizeMsg{Width: 120, Height: 34})
	w := m.chatContentWidth()

	idle := stripANSI(m.renderCompanionStage(w))
	if !strings.Contains(idle, "ready") {
		t.Fatalf("idle companion stage missing ready: %q", idle)
	}

	m.streaming = true
	m.turnStarted = msgNow().Add(-time.Second)
	m.mascot.setState(mascotThinking, msgNow())
	thinking := stripANSI(m.renderCompanionStage(w))
	if !strings.Contains(thinking, "thinking") {
		t.Fatalf("thinking companion stage missing thinking: %q", thinking)
	}

	m.mascot.setState(mascotWorking, msgNow())
	m.streamChars = 200
	working := stripANSI(m.renderCompanionStage(w))
	if !strings.Contains(working, "writing") {
		t.Fatalf("working companion stage missing writing: %q", working)
	}

	m = drive(m, agentToolStartMsg{name: "file_read", toolCallID: "t1", args: `{}`})
	toolActive := stripANSI(m.renderCompanionStage(w))
	if !strings.Contains(toolActive, "running") || !strings.Contains(toolActive, "file_read") {
		t.Fatalf("tool companion stage missing running + tool name: %q", toolActive)
	}

	m.streaming = false
	m.pendingTools = make(map[string]*toolCard)
	m.mascot.setState(mascotSuccess, msgNow())
	done := stripANSI(m.renderCompanionStage(w))
	if !strings.Contains(done, "done") {
		t.Fatalf("done companion stage missing done: %q", done)
	}

	m.mascot.setState(mascotError, msgNow())
	errStage := stripANSI(m.renderCompanionStage(w))
	if !strings.Contains(errStage, "stumbled") {
		t.Fatalf("error companion stage missing stumbled: %q", errStage)
	}

	for _, stage := range []string{idle, thinking, working, toolActive, done, errStage} {
		lines := strings.Split(stage, "\n")
		if len(lines) != 2 {
			t.Errorf("companion stage lines = %d, want compact 2 rows: %q", len(lines), stage)
		}
		for i, line := range lines {
			if lw := lipgloss.Width(line); lw > w {
				t.Errorf("companion stage line %d width %d > %d: %q", i, lw, w, line)
			}
			if strings.ContainsAny(line, "︶︵︷") {
				t.Errorf("companion stage contains smiley glyph: %q", line)
			}
		}
	}
}

func TestWideLayoutEdgesAlignFlushWithStatusBar(t *testing.T) {
	restoreTheme(t)
	for _, sz := range []struct{ w, h int }{{120, 30}, {140, 40}, {160, 44}} {
		m := drive(newTestModel(nil), tea.WindowSizeMsg{Width: sz.w, Height: sz.h})
		m.workspaceRoot = "Perrin"
		lines := strings.Split(stripANSI(m.View().Content), "\n")
		if len(lines) != sz.h {
			t.Fatalf("%dx%d: rendered height = %d, want %d", sz.w, sz.h, len(lines), sz.h)
		}
		// Line 1 is the top row of chat + divider + sidebar; line len-2 is the status bar.
		topW := lipgloss.Width(lines[1])
		statusW := lipgloss.Width(lines[len(lines)-2])
		if topW != statusW {
			t.Errorf("%dx%d: top row width %d != status bar width %d", sz.w, sz.h, topW, statusW)
		}
	}
}

func TestSidebarRendersOneWordmark(t *testing.T) {
	m := drive(newTestModel(nil), tea.WindowSizeMsg{Width: 140, Height: 40})
	if got := strings.Count(stripANSI(m.renderSidebar(31, 33)), "Perrin"); got != 1 {
		t.Fatalf("sidebar repeats its wordmark %d times", got)
	}
}

func TestLongModelNamesDoNotDisplaceScrollHelp(t *testing.T) {
	m := drive(newTestModel(nil), tea.WindowSizeMsg{Width: 100, Height: 30})
	m.modelName = "hf.co/" + strings.Repeat("long-model-name-", 14)
	m.workspaceRoot = "workspace"
	if !strings.Contains(stripANSI(m.View().Content), "Ctrl+/ shortcuts") {
		t.Fatal("the model id crowded out the global shortcuts hint")
	}
}

func TestGlobalShortcutsDialogWorksWhileStreaming(t *testing.T) {
	restoreTheme(t)
	m := drive(newTestModel(nil), tea.WindowSizeMsg{Width: 120, Height: 34})
	m.streaming = true

	m = pressKey(m, tea.KeyPressMsg{Code: '/', Mod: tea.ModCtrl})
	if !m.overlays.has(overlayShortcuts) {
		t.Fatal("ctrl+/ did not open shortcuts modal while streaming")
	}
	if !m.streaming {
		t.Fatal("opening shortcuts interrupted active stream")
	}
	out := stripANSI(m.View().Content)
	for _, want := range []string{"Keyboard Shortcuts", "Ctrl+P", "Ctrl+L", "Ctrl+T", "Shift+Enter", "PgUp"} {
		if !strings.Contains(out, want) {
			t.Errorf("shortcuts modal missing %q", want)
		}
	}

	m = pressKey(m, tea.KeyPressMsg{Code: tea.KeyF1})
	if m.overlays.has(overlayShortcuts) {
		t.Fatal("second shortcut press (F1) did not toggle modal closed")
	}
	if !m.streaming {
		t.Fatal("closing shortcuts interrupted active stream")
	}
}

func TestCompanionSettlesBackToIdleAfterDoneAndError(t *testing.T) {
	restoreTheme(t)
	m := drive(newTestModel(nil), tea.WindowSizeMsg{Width: 120, Height: 34})
	w := m.chatContentWidth()

	m.streaming = true
	next, cmd := m.Update(agentDoneMsg{})
	m = next.(Model)
	if cmd == nil {
		t.Fatal("agentDoneMsg returned nil cmd; mascot settle timer missing")
	}
	if m.mascot.state != mascotSuccess {
		t.Fatalf("after clean done: mascot.state = %v, want mascotSuccess", m.mascot.state)
	}
	// Stale seq must not settle early.
	m = drive(m, mascotSettleMsg{seq: m.mascotSettleSeq - 1})
	if m.mascot.state != mascotSuccess {
		t.Fatalf("stale mascotSettleMsg settled mascot prematurely to %v", m.mascot.state)
	}
	// Active seq must relax cleanly back to ready.
	m = drive(m, mascotSettleMsg{seq: m.mascotSettleSeq})
	if m.mascot.state != mascotIdle {
		t.Fatalf("mascotSettleMsg did not relax mascotSuccess -> mascotIdle, got %v", m.mascot.state)
	}
	if !strings.Contains(stripANSI(m.renderCompanionStage(w)), "ready") {
		t.Fatalf("settled companion stage missing ready")
	}

	// Error state also settles cleanly back to idle.
	m.streaming = true
	m = drive(m, agentDoneMsg{err: errors.New("boom")})
	if m.mascot.state != mascotError {
		t.Fatalf("after error done: mascot.state = %v, want mascotError", m.mascot.state)
	}
	m = drive(m, mascotSettleMsg{seq: m.mascotSettleSeq})
	if m.mascot.state != mascotIdle {
		t.Fatalf("mascotSettleMsg did not relax mascotError -> mascotIdle, got %v", m.mascot.state)
	}
}

func TestAgentDoneClearsOrphanedPendingToolsAndTurnStarted(t *testing.T) {
	restoreTheme(t)
	m := drive(newTestModel(nil), tea.WindowSizeMsg{Width: 120, Height: 34})
	m.streaming = true
	m.turnStarted = msgNow().Add(-5 * time.Second)
	m.lastTurn = agent.TurnMetrics{Elapsed: 3 * time.Second, PromptTokens: 100, CompletionTokens: 50}
	m = drive(m, agentToolStartMsg{name: "file_read", toolCallID: "orphan-1", args: `{}`})
	if len(m.pendingTools) == 0 {
		t.Fatal("setup: pendingTools was empty")
	}

	m = drive(m, agentDoneMsg{})
	if len(m.pendingTools) != 0 {
		t.Fatalf("pendingTools not cleared after agentDoneMsg: %d left", len(m.pendingTools))
	}
	if !m.turnStarted.IsZero() {
		t.Fatalf("turnStarted not cleared after agentDoneMsg: %v", m.turnStarted)
	}
	if got := m.renderTurnMetrics(); !strings.Contains(got, "3s") {
		t.Fatalf("settled renderTurnMetrics() = %q, want fixed 3s", got)
	}
}

func TestCompanionKeepsCutoutEyesInEveryStateOnOLEDMono(t *testing.T) {
	restoreTheme(t)
	if _, err := ActivateTheme("oled-mono"); err != nil {
		t.Fatalf("activate oled-mono: %v", err)
	}
	m := drive(newTestModel(nil), tea.WindowSizeMsg{Width: 120, Height: 34})
	w := m.chatContentWidth()

	states := []struct {
		name string
		prep func(*Model)
	}{
		{"idle", func(mm *Model) { mm.mascot.setState(mascotIdle, msgNow()) }},
		{"thinking", func(mm *Model) { mm.streaming = true; mm.mascot.setState(mascotThinking, msgNow()) }},
		{"streaming", func(mm *Model) { mm.pendingTools = map[string]*toolCard{}; mm.mascot.setState(mascotWorking, msgNow()) }},
		{"tool", func(mm *Model) {
			*mm = drive(*mm, agentToolStartMsg{name: "shell_exec", toolCallID: "t1", args: `{}`})
			mm.mascot.setState(mascotWorking, msgNow())
		}},
		{"done", func(mm *Model) {
			mm.streaming = false
			mm.pendingTools = map[string]*toolCard{}
			mm.mascot.setState(mascotSuccess, msgNow())
		}},
		{"error", func(mm *Model) { mm.streaming = false; mm.mascot.setState(mascotError, msgNow()) }},
	}

	for _, tc := range states {
		tc.prep(&m)
		stage := stripANSI(m.renderCompanionStage(w))
		lines := strings.Split(stage, "\n")
		if len(lines) != 2 {
			t.Fatalf("%s: expected 2 rows, got %d: %q", tc.name, len(lines), stage)
		}
		// Face row (row 1) must have transparent upper-half cutout eyes ("▄"), not an unbroken rectangle.
		if !strings.ContainsRune(lines[1], '▄') {
			t.Errorf("%s: companion lost cutout eye cells on face row: %q", tc.name, lines[1])
		}
	}
}

type tuiTestProvider struct {
	name         string
	defaultModel string
	configured   bool
	detail       string
	models       []string
}

func (p *tuiTestProvider) Name() string { return p.name }
func (p *tuiTestProvider) Models(context.Context) ([]string, error) {
	return append([]string(nil), p.models...), nil
}
func (p *tuiTestProvider) Stream(context.Context, string, []provider.Message, []provider.ToolSpec) (<-chan provider.StreamChunk, error) {
	ch := make(chan provider.StreamChunk)
	close(ch)
	return ch, nil
}
func (p *tuiTestProvider) DefaultModel() string { return p.defaultModel }
func (p *tuiTestProvider) IsConfigured() bool   { return p.configured }
func (p *tuiTestProvider) StatusDetail() string { return p.detail }

func TestSlashPopupFiltersAndHidesModelUntilProviderConfigured(t *testing.T) {
	restoreTheme(t)
	m := drive(NewModel("", "", "0.8.5", "", NewApprovalBridge(), make(chan string, 1), make(chan string, 1), make(chan tea.Msg, 16), make(chan struct{}, 1), nil, testMotion()),
		tea.WindowSizeMsg{Width: 120, Height: 34},
	)
	if m.providerConfigured {
		t.Fatal("fresh unconfigured model should start with providerConfigured == false")
	}

	// /model must be hidden across catalog, palette, hero card, and / popup until a provider is configured.
	for _, spec := range m.visibleCommandCatalog() {
		if spec.Name == "/model" {
			t.Fatal("/model should be hidden in visibleCommandCatalog before provider setup")
		}
	}
	for _, it := range m.paletteItems {
		if pi, ok := it.(commandItem); ok && pi.Name == "/model" {
			t.Fatal("/model should be hidden in Command Palette before provider setup")
		}
	}
	heroView := stripANSI(m.View().Content)
	if strings.Contains(heroView, "/model") {
		t.Fatalf("hero quick-start should hide /model before provider setup:\n%s", heroView)
	}

	// Typing "/" opens the live popup; typing "pr" narrows to include /provider (+ /providers).
	for _, r := range []rune{'/', 'p', 'r'} {
		m = pressKey(m, tea.KeyPressMsg{Code: r, Text: string(r)})
	}
	if !m.slashComp.open {
		t.Fatal("expected live slash completion popup to open on /pr")
	}
	foundProvider := false
	for _, it := range m.slashComp.items {
		if it.insert == "/provider" {
			foundProvider = true
			break
		}
	}
	if !foundProvider {
		t.Fatalf("expected /provider in matches for /pr, got %+v", m.slashComp.items)
	}
	popupView := stripANSI(m.View().Content)
	if !strings.Contains(popupView, "/ commands") || !strings.Contains(popupView, "/provider") {
		t.Fatalf("slash popup did not render /provider above composer:\n%s", popupView)
	}

	// Close slash popup, clear composer, and open /help via typing to confirm /model stays hidden while unconfigured.
	m = pressKey(m, tea.KeyPressMsg{Code: tea.KeyEsc})
	m.textarea.SetValue("")
	for _, r := range []rune{'/', 'h', 'e', 'l', 'p'} {
		m = pressKey(m, tea.KeyPressMsg{Code: r, Text: string(r)})
	}
	m = pressKey(m, tea.KeyPressMsg{Code: tea.KeyEnter})
	if !m.helpPopup.open {
		t.Fatal("expected /help popup to open")
	}
	for _, it := range m.helpPopup.items {
		if it.Name == "/model" {
			t.Fatal("/help should hide /model before provider setup")
		}
	}
	m.closeHelpPopup()

	// Configuring a provider unlocks /model in catalog, palette, and /m popup.
	m.applyProviderSwitch("ollama", "codellama", false, false)
	if !m.providerConfigured {
		t.Fatal("applyProviderSwitch did not mark providerConfigured = true")
	}
	foundModel := false
	for _, spec := range m.visibleCommandCatalog() {
		if spec.Name == "/model" {
			foundModel = true
			break
		}
	}
	if !foundModel {
		t.Fatal("/model remained hidden after provider setup")
	}
	m.textarea.SetValue("")
	for _, r := range []rune{'/', 'm', 'o'} {
		m = pressKey(m, tea.KeyPressMsg{Code: r, Text: string(r)})
	}
	foundInPopup := false
	for _, it := range m.slashComp.items {
		if it.insert == "/model" {
			foundInPopup = true
			break
		}
	}
	if !foundInPopup {
		t.Fatalf("/model missing from slash popup after provider setup: %+v", m.slashComp.items)
	}
}

func TestProviderWizardPingLockDefaultAndUnlockModel(t *testing.T) {
	restoreTheme(t)
	tmpDir := t.TempDir()
	cfgPath := filepath.Join(tmpDir, "config.toml")
	reg := provider.NewRegistry()
	reg.Register(&tuiTestProvider{
		name:         "ollama",
		defaultModel: "alpha-base",
		configured:   true,
		detail:       "ready",
		models:       []string{"alpha-base", "alpha-pro"},
	})
	reg.ClearActive()

	m := NewModel("", "", "0.8.5", tmpDir, NewApprovalBridge(), make(chan string, 1), make(chan string, 1), make(chan tea.Msg, 16), make(chan struct{}, 1), nil, testMotion())
	m.configPath = cfgPath
	m.registry = reg
	m = drive(m, tea.WindowSizeMsg{Width: 110, Height: 34})

	// Launch /provider from the composer.
	m.textarea.SetValue("/provider")
	m = pressKey(m, tea.KeyPressMsg{Code: tea.KeyEnter})
	if !m.overlays.has(overlayProvider) || m.providerWiz.step != providerStepSelect {
		t.Fatalf("expected overlayProvider at select step, has=%v step=%v", m.overlays.has(overlayProvider), m.providerWiz.step)
	}

	// Pick first provider -> asks for ping test, pre-checking lockDefaultProv on fresh install.
	m = pressKey(m, tea.KeyPressMsg{Code: tea.KeyEnter})
	if m.providerWiz.step != providerStepPingAsk {
		t.Fatalf("step = %v, want providerStepPingAsk", m.providerWiz.step)
	}
	if !m.providerWiz.lockDefaultProv {
		t.Fatal("fresh unlocked setup should pre-check lockDefaultProv for initial provider")
	}

	// Confirm live ping test -> moves to pinging, then simulated async ping result arrives.
	m = pressKey(m, tea.KeyPressMsg{Code: 'y', Text: "y"})
	if m.providerWiz.step != providerStepPinging {
		t.Fatalf("step = %v, want providerStepPinging", m.providerWiz.step)
	}
	// First verify offline ping lands on providerStepPingResult and allows [R] retry.
	seq := m.providerWiz.pingSeq
	m = drive(m, providerPingMsg{
		providerName: "ollama",
		seq:          seq,
		res: provider.PingResult{
			OK:  false,
			Err: errors.New("dial tcp: timeout"),
		},
	})
	if m.providerWiz.step != providerStepPingResult {
		t.Fatalf("offline ping step = %v, want providerStepPingResult", m.providerWiz.step)
	}
	m = pressKey(m, tea.KeyPressMsg{Code: 'r', Text: "r"})
	if m.providerWiz.step != providerStepPinging {
		t.Fatalf("retry step = %v, want providerStepPinging", m.providerWiz.step)
	}
	// Successful ping advances straight into providerStepModel with discovered models.
	seq = m.providerWiz.pingSeq
	m = drive(m, providerPingMsg{
		providerName: "ollama",
		seq:          seq,
		res: provider.PingResult{
			OK:      true,
			Latency: 12 * time.Millisecond,
			Models:  []string{"alpha-base", "alpha-pro"},
		},
	})
	if m.providerWiz.step != providerStepModel {
		t.Fatalf("step = %v, want providerStepModel", m.providerWiz.step)
	}
	// Verify [Tab] toggles lockDefaultProv cleanly both ways and stays locked at true.
	m = pressKey(m, tea.KeyPressMsg{Code: tea.KeyTab})
	if m.providerWiz.lockDefaultProv {
		t.Fatal("Tab did not toggle lockDefaultProv off")
	}
	m = pressKey(m, tea.KeyPressMsg{Code: tea.KeyTab})
	if !m.providerWiz.lockDefaultProv {
		t.Fatal("Tab did not toggle lockDefaultProv back on")
	}
	m = pressKey(m, tea.KeyPressMsg{Code: tea.KeyDown})
	m = pressKey(m, tea.KeyPressMsg{Code: 'd', Mod: tea.ModCtrl})
	if !m.providerWiz.saveDefaultModel {
		t.Fatal("Ctrl+D did not enable saveDefaultModel")
	}
	m = pressKey(m, tea.KeyPressMsg{Code: tea.KeyEnter})

	if m.overlays.has(overlayProvider) {
		t.Fatal("provider wizard did not close after model confirmation")
	}
	if !m.providerConfigured || !m.providerLocked || m.providerName != "ollama" || m.modelName != "alpha-pro" {
		t.Fatalf("unexpected provider state after wizard: configured=%v locked=%v prov=%q model=%q",
			m.providerConfigured, m.providerLocked, m.providerName, m.modelName)
	}
	if reg.ActiveName() != "ollama" {
		t.Fatalf("registry ActiveName = %q, want ollama", reg.ActiveName())
	}

	savedCfg, err := config.LoadFromPath(cfgPath)
	if err != nil {
		t.Fatalf("LoadFromPath(%s): %v", cfgPath, err)
	}
	if savedCfg.Provider.Default != "ollama" || !savedCfg.Provider.DefaultLocked {
		t.Fatalf("saved provider lock mismatch: %+v", savedCfg.Provider)
	}
	if savedCfg.Provider.Ollama.DefaultModel != "alpha-pro" {
		t.Fatalf("saved default model mismatch: Provider.Ollama.DefaultModel=%q, want alpha-pro", savedCfg.Provider.Ollama.DefaultModel)
	}
}

func TestOrchestrationSubagentInspectorIsReadOnlyAndAnimates(t *testing.T) {
	restoreTheme(t)
	m := drive(newTestModel(nil), tea.WindowSizeMsg{Width: 120, Height: 34})
	if err := m.ApplyTheme("oled-mono"); err != nil {
		t.Fatalf("ApplyTheme(oled-mono): %v", err)
	}
	m.applyOrchestrationConfig(agent.OrchestrationConfig{
		Enabled:              true,
		OrchestratorProvider: "anthropic",
		OrchestratorModel:    "claude-opus-4",
		SubagentProvider:     "deepseek",
		SubagentModel:        "deepseek-chat",
		MaxConcurrent:        2,
	})
	m.streaming = true
	m = drive(m, agentSubagentMsg{ev: agent.SubagentEvent{
		ID:       "sub_1_scanner",
		Role:     "scanner",
		Provider: "deepseek",
		Model:    "deepseek-chat",
		Task:     "inspect internal/tui",
		Status:   agent.SubagentTool,
		ToolName: "read_file",
		ToolArgs: `{"path":"internal/tui/model.go"}`,
	}})
	m = drive(m, agentSubagentMsg{ev: agent.SubagentEvent{
		ID:     "sub_1_scanner",
		Status: agent.SubagentWorking,
		Delta:  "Scanning layout files...",
	}})

	mainView := stripANSI(m.View().Content)
	if !strings.Contains(mainView, "claude-opus-4") || !strings.Contains(mainView, "scanner") {
		t.Fatalf("orchestration topology bar missing orchestrator/subagent:\n%s", mainView)
	}
	comp := stripANSI(m.renderCompanionStage(m.chatContentWidth()))
	if !strings.Contains(comp, "orchestrating · 1/1 agents · deepseek") ||
		(!strings.ContainsRune(comp, '◈') && !strings.ContainsRune(comp, '◇')) {
		t.Fatalf("conductor mascot did not show orchestration status/signal: %q", comp)
	}

	// Open Read-Only Subagent Inspector via Ctrl+A.
	m = pressKey(m, tea.KeyPressMsg{Code: 'a', Mod: tea.ModCtrl})
	if m.inspectedSubagentID != "sub_1_scanner" {
		t.Fatalf("Ctrl+A inspectedSubagentID = %q, want sub_1_scanner", m.inspectedSubagentID)
	}
	inspView := stripANSI(m.View().Content)
	for _, want := range []string{"Read-Only Subagent View", "scanner", "deepseek-chat", "read_file", "Scanning layout files..."} {
		if !strings.Contains(inspView, want) {
			t.Fatalf("inspector view missing %q:\n%s", want, inspView)
		}
	}

	// Typing or pressing Enter must NOT send user input while inspecting a subagent.
	for _, r := range []rune{'h', 'i'} {
		m = pressKey(m, tea.KeyPressMsg{Code: r, Text: string(r)})
	}
	m = pressKey(m, tea.KeyPressMsg{Code: tea.KeyEnter})
	select {
	case got := <-m.inputCh:
		t.Fatalf("read-only subagent inspector allowed input submission: %q", got)
	default:
	}

	// Esc exits back to main Orchestrator view.
	m = pressKey(m, tea.KeyPressMsg{Code: tea.KeyEsc})
	if m.inspectedSubagentID != "" {
		t.Fatalf("Esc did not exit subagent inspector, still inspecting %q", m.inspectedSubagentID)
	}
}

func TestProviderPopupConfiguresUnconfiguredProviderAndPersists(t *testing.T) {
	restoreTheme(t)
	t.Setenv("TEST_FW_UNSET_KEY", "")
	tmpDir := t.TempDir()
	cfgPath := filepath.Join(tmpDir, "config.toml")

	fw := provider.NewGatewayProxyProvider("fireworks", config.GatewayConfig{
		BaseURL:      "https://api.fireworks.ai/inference/v1",
		APIKeyEnv:    "TEST_FW_UNSET_KEY",
		DefaultModel: "accounts/fireworks/models/kimi-k2-thinking",
	})
	reg := provider.NewRegistry()
	reg.Register(fw)
	reg.ClearActive()

	m := NewModel("", "", "0.8.5", tmpDir, NewApprovalBridge(), make(chan string, 1), make(chan string, 1), make(chan tea.Msg, 16), make(chan struct{}, 1), nil, testMotion())
	m.configPath = cfgPath
	m.registry = reg
	m = drive(m, tea.WindowSizeMsg{Width: 110, Height: 34})

	// /providers opens the same interactive switcher & configurator popup.
	m.textarea.SetValue("/providers")
	m = pressKey(m, tea.KeyPressMsg{Code: tea.KeyEnter})
	if !m.overlays.has(overlayProvider) || m.providerWiz.step != providerStepSelect {
		t.Fatalf("expected /providers to open provider popup, has=%v step=%v", m.overlays.has(overlayProvider), m.providerWiz.step)
	}
	listView := stripANSI(m.View().Content)
	if !strings.Contains(listView, "○ fireworks") || !strings.Contains(listView, "configure") {
		t.Fatalf("provider popup missing unconfigured indicator/hint:\n%s", listView)
	}

	// Selecting unconfigured provider with Enter opens providerStepConfigure automatically.
	m = pressKey(m, tea.KeyPressMsg{Code: tea.KeyEnter})
	if m.providerWiz.step != providerStepConfigure {
		t.Fatalf("step = %v, want providerStepConfigure", m.providerWiz.step)
	}
	for _, r := range "fw_test_secret_123" {
		m = pressKey(m, tea.KeyPressMsg{Code: r, Text: string(r)})
	}
	m = pressKey(m, tea.KeyPressMsg{Code: tea.KeyEnter})
	if m.providerWiz.step != providerStepPingAsk {
		t.Fatalf("after saving settings step = %v, want providerStepPingAsk (err=%q)", m.providerWiz.step, m.providerWiz.cfgErr)
	}
	if !reg.IsConfigured("fireworks") {
		t.Fatal("fireworks provider should be configured live after popup save")
	}

	savedCfg, err := config.LoadFromPath(cfgPath)
	if err != nil {
		t.Fatalf("LoadFromPath(%s): %v", cfgPath, err)
	}
	if savedCfg.Provider.Fireworks.APIKey != "fw_test_secret_123" {
		t.Fatalf("persisted fireworks key = %q, want fw_test_secret_123", savedCfg.Provider.Fireworks.APIKey)
	}

	// Failed ping offers [E] to jump straight back to configure.
	m = pressKey(m, tea.KeyPressMsg{Code: 'y', Text: "y"})
	seq := m.providerWiz.pingSeq
	m = drive(m, providerPingMsg{
		providerName: "fireworks",
		seq:          seq,
		res:          provider.PingResult{Err: errors.New("unauthorized")},
	})
	if m.providerWiz.step != providerStepPingResult {
		t.Fatalf("failed ping step = %v, want providerStepPingResult", m.providerWiz.step)
	}
	m = pressKey(m, tea.KeyPressMsg{Code: 'e', Text: "e"})
	if m.providerWiz.step != providerStepConfigure {
		t.Fatalf("pressing 'e' from failed ping did not open providerStepConfigure, got %v", m.providerWiz.step)
	}

	// Esc returns to list; pressing 'c' on configured provider also opens providerStepConfigure.
	m = pressKey(m, tea.KeyPressMsg{Code: tea.KeyEsc})
	if m.providerWiz.step != providerStepSelect {
		t.Fatalf("Esc from configure step = %v, want providerStepSelect", m.providerWiz.step)
	}
	m = pressKey(m, tea.KeyPressMsg{Code: 'c', Text: "c"})
	if m.providerWiz.step != providerStepConfigure {
		t.Fatalf("pressing 'c' from list did not open providerStepConfigure, got %v", m.providerWiz.step)
	}
	m.closeProviderPicker()

	// `/provider --fireworks` strips `--` cleanly when executed as slash command.
	m.textarea.SetValue("/provider --fireworks")
	m = pressKey(m, tea.KeyPressMsg{Code: tea.KeyEnter})
	if m.providerName != "fireworks" || !m.providerConfigured {
		t.Fatalf("`/provider --fireworks` did not switch provider cleanly: prov=%q configured=%v", m.providerName, m.providerConfigured)
	}
}
