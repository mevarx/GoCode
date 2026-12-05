package main

import (
	"bufio"
	"bytes"
	"context"
	"fmt"
	"io"
	"log/slog"
	"os"
	"os/signal"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
	"syscall"
	"time"

	"github.com/spf13/cobra"

	"github.com/mevarx/Perrin/internal/agent"
	"github.com/mevarx/Perrin/internal/config"
	"github.com/mevarx/Perrin/internal/ignore"
	"github.com/mevarx/Perrin/internal/mcp"
	"github.com/mevarx/Perrin/internal/provider"
	"github.com/mevarx/Perrin/internal/session"
	"github.com/mevarx/Perrin/internal/tools"
	"github.com/mevarx/Perrin/internal/tui"
)

var (
	// Build-injected version information.
	version   = "dev"
	commit    = "unknown"
	buildDate = "unknown"
)

var (
	flagProvider            string
	flagModel               string
	flagConfig              string
	flagTUI                 bool
	flagVerbose             bool
	flagNew                 bool
	flagSessionID           string
	flagWorkdir             string
	flagTail                int
	flagFollow              bool
	flagHeadless            bool
	flagHeadlessTurnTimeout time.Duration
	flagHeadlessEdit        bool
	flagHeadlessContext     []string
	flagHeadlessRequired    []string
	flagHeadlessGoCalls     []string
	flagPolicy              string
	flagYolo                bool
	flagOrchestrate         bool
)

func main() {
	rootCmd := &cobra.Command{
		Use:   "perrin",
		Short: "Perrin — AI agent harness built around Go",
		Long:  "Perrin is a Go-native AI agent harness. Local-first, provider-agnostic, approval-gated, multi-agent capable.",
		RunE:  runAgent,
	}

	rootCmd.Version = fmt.Sprintf("%s (commit: %s, built: %s)", version, commit, buildDate)

	rootCmd.Flags().StringVar(&flagProvider, "provider", "", "LLM provider to use")
	rootCmd.Flags().StringVar(&flagModel, "model", "", "Model to use")
	rootCmd.PersistentFlags().StringVar(&flagConfig, "config", "", "Path to config file")
	rootCmd.Flags().StringVar(&flagWorkdir, "workdir", "", "Workspace root directory (defaults to current directory)")
	rootCmd.Flags().BoolVar(&flagTUI, "tui", true, "Enable rich TUI (set --tui=false for plain mode)")
	rootCmd.Flags().BoolVar(&flagNew, "new", false, "Start a new session instead of auto-resuming")
	rootCmd.Flags().StringVar(&flagSessionID, "session", "", "Resume a specific session by ID")
	rootCmd.Flags().BoolVar(&flagOrchestrate, "orchestrate", false, "Enable orchestration at startup")
	rootCmd.Flags().BoolVar(&flagHeadless, "headless", false, "Drive the agent over a JSONL protocol on stdin/stdout (no TUI)")
	rootCmd.Flags().DurationVar(&flagHeadlessTurnTimeout, "headless-turn-timeout", 0, "Wall-clock budget for each headless turn (0 disables)")
	rootCmd.Flags().BoolVar(&flagHeadlessEdit, "headless-edit", false, "Focus a headless session on file tools and direct edits")
	rootCmd.Flags().StringArrayVar(&flagHeadlessContext, "headless-context-file", nil, "Workspace file to read before each headless turn (repeatable)")
	rootCmd.Flags().StringArrayVar(&flagHeadlessRequired, "headless-require-edit", nil, "Workspace file that must change before a focused edit turn completes (repeatable)")
	rootCmd.Flags().StringArrayVar(&flagHeadlessGoCalls, "headless-require-go-call", nil, "Require an edited Go function to make a named call (path.go:caller:callee, repeatable)")
	rootCmd.Flags().StringVar(&flagPolicy, "policy", "", "Approval policy JSON for headless mode: {\"auto_approve\":[...],\"deny\":[...]}")
	rootCmd.Flags().BoolVar(&flagYolo, "yolo", false, "Yolo permission mode: skip prompts for non-dangerous calls; dangerous calls are refused (deny-list still applies)")
	rootCmd.PersistentFlags().BoolVarP(&flagVerbose, "verbose", "v", false, "Enable debug logging")

	doctorCmd := &cobra.Command{
		Use:   "doctor",
		Short: "Check health and reachability of configured AI providers",
		RunE:  runDoctor,
	}
	rootCmd.AddCommand(doctorCmd)

	mcpCmd := &cobra.Command{
		Use:   "mcp",
		Short: "Manage Model Context Protocol (MCP) servers",
	}

	mcpAddCmd := &cobra.Command{
		Use:   "add <name> <command> [args...]",
		Short: "Add or update an MCP server configuration",
		Args:  cobra.MinimumNArgs(2),
		RunE:  runMCPAdd,
		// Server commands take their own flags, so disable parsing; `--` still ends Perrin's flags.
		DisableFlagParsing: true,
	}

	mcpListCmd := &cobra.Command{
		Use:   "list",
		Short: "List all configured MCP servers",
		RunE:  runMCPList,
	}

	mcpRemoveCmd := &cobra.Command{
		Use:   "remove <name>",
		Short: "Remove an MCP server configuration",
		Args:  cobra.ExactArgs(1),
		RunE:  runMCPRemove,
	}

	mcpCmd.AddCommand(mcpAddCmd, mcpListCmd, mcpRemoveCmd)
	rootCmd.AddCommand(mcpCmd)
	rootCmd.AddCommand(newSessionCommand())
	rootCmd.AddCommand(newProviderCommand())
	rootCmd.AddCommand(newAuthCommand())

	logsCmd := &cobra.Command{
		Use:   "logs",
		Short: "View or follow Perrin application logs",
		RunE:  runLogs,
	}
	logsCmd.Flags().IntVarP(&flagTail, "tail", "n", 50, "Number of lines to show from the end of the log")
	logsCmd.Flags().BoolVarP(&flagFollow, "follow", "f", false, "Follow log output continuously")
	rootCmd.AddCommand(logsCmd)

	if err := rootCmd.Execute(); err != nil {
		os.Exit(1)
	}
}

// gatewayProviderNames lists built-in OpenAI-compatible providers served by GatewayProxyProvider.
var gatewayProviderNames = []string{
	"omniroute", "openai", "gemini", "groq", "openrouter", "qwen", "kimi",
	"hermes", "xai", "mistral", "mistral-vibe", "minimax", "deepseek", "together",
	"fireworks", "cerebras", "zhipu", "nvidia", "opencode-go", "commandcode",
}

// gatewayConfigFor resolves a provider name; an explicit custom entry wins over the built-in.
func gatewayConfigFor(cfg config.ProviderConfig, name string) config.GatewayConfig {
	if custom, ok := cfg.Custom[name]; ok {
		return custom
	}
	switch name {
	case "omniroute":
		return cfg.OmniRoute
	case "openai":
		return cfg.OpenAI
	case "gemini":
		return cfg.Gemini
	case "groq":
		return cfg.Groq
	case "openrouter":
		return cfg.OpenRouter
	case "qwen":
		return cfg.Qwen
	case "kimi":
		return cfg.Kimi
	case "hermes":
		return cfg.Hermes
	case "xai":
		return cfg.XAI
	case "mistral":
		return cfg.Mistral
	case "mistral-vibe":
		return cfg.MistralVibe
	case "minimax":
		return cfg.MiniMax
	case "deepseek":
		return cfg.DeepSeek
	case "together":
		return cfg.Together
	case "fireworks":
		return cfg.Fireworks
	case "cerebras":
		return cfg.Cerebras
	case "zhipu":
		return cfg.Zhipu
	case "nvidia":
		return cfg.Nvidia
	case "opencode-go":
		return cfg.OpenCodeGo
	case "commandcode":
		return cfg.CommandCode
	case "anthropic":
		return cfg.Anthropic
	default:
		return cfg.Custom[name]
	}
}

func setupLogging(verbose bool) (cleanup func(), err error) {
	logFilePath := config.LogFilePath()
	if err := os.MkdirAll(filepath.Dir(logFilePath), 0o700); err != nil {
		return nil, err
	}

	logFile, err := os.OpenFile(logFilePath, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
	if err != nil {
		return nil, err
	}
	// O_CREATE's mode applies only to a new file; tighten a pre-existing log too.
	// Windows ignores POSIX mode bits and fails File.Chmod with "not supported by windows".
	if runtime.GOOS != "windows" {
		if err := logFile.Chmod(0o600); err != nil {
			logFile.Close()
			return nil, err
		}
	}

	level := slog.LevelInfo
	if verbose {
		level = slog.LevelDebug
	}

	var writer io.Writer = logFile
	if verbose {
		writer = io.MultiWriter(os.Stderr, logFile)
	}

	slog.SetDefault(slog.New(slog.NewTextHandler(writer, &slog.HandlerOptions{Level: level})))
	return func() { logFile.Close() }, nil
}

func runAgent(cmd *cobra.Command, args []string) error {
	if flagHeadlessTurnTimeout < 0 || (flagHeadlessTurnTimeout > 0 && !flagHeadless) {
		return fmt.Errorf("--headless-turn-timeout requires headless mode and a nonnegative duration")
	}
	if !flagHeadless && (flagHeadlessEdit || len(flagHeadlessContext) > 0 || len(flagHeadlessRequired) > 0 || len(flagHeadlessGoCalls) > 0) {
		return fmt.Errorf("headless edit and context flags require headless mode")
	}
	if (len(flagHeadlessRequired) > 0 || len(flagHeadlessGoCalls) > 0) && !flagHeadlessEdit {
		return fmt.Errorf("headless edit requirements need --headless-edit")
	}
	if err := agent.ValidateEditFiles("--headless-context-file", flagHeadlessContext); err != nil {
		return err
	}
	if err := agent.ValidateEditFiles("--headless-require-edit", flagHeadlessRequired); err != nil {
		return err
	}
	requiredCalls, err := agent.ParseGoCallRequirements(flagHeadlessGoCalls)
	if err != nil {
		return err
	}
	if err := config.EnsureDirs(); err != nil {
		return fmt.Errorf("failed to create data dirs: %w", err)
	}

	logCleanup, err := setupLogging(flagVerbose)
	if err != nil {
		if !flagHeadless && flagTUI && !flagVerbose {
			// Keep slog off stderr while AltScreen TUI owns the terminal.
			slog.SetDefault(slog.New(slog.NewTextHandler(io.Discard, nil)))
		} else {
			slog.Warn("failed to initialize file logging", "error", err)
		}
	} else {
		defer logCleanup()
	}

	var cfg config.Config
	if flagConfig != "" {
		cfg, err = config.LoadFromPath(flagConfig)
	} else {
		cfg, err = config.Load()
	}
	if err != nil {
		return fmt.Errorf("failed to load config: %w", err)
	}

	workerRunner, err := tools.NewWorkspaceRunner(cfg.Tools.WorkerExecution)
	if err != nil {
		return err
	}

	for _, warning := range config.InlineAPIKeyWarnings(cfg) {
		fmt.Fprintln(os.Stderr, warning)
	}

	providerRegistry := provider.NewRegistry()

	ollamaProvider, err := provider.NewOllamaProvider(cfg.Provider.Ollama.Host)
	if err != nil {
		return fmt.Errorf("failed to initialize ollama provider: %w", err)
	}
	ollamaProvider.WithDefaultModel(cfg.Provider.Ollama.DefaultModel)
	providerRegistry.Register(ollamaProvider)

	for _, name := range gatewayProviderNames {
		gCfg := gatewayConfigFor(cfg.Provider, name)
		providerRegistry.Register(provider.NewGatewayProxyProvider(name, gCfg))
	}

	providerRegistry.Register(provider.NewAnthropicProvider(cfg.Provider.Anthropic))
	providerRegistry.Register(provider.NewCopilotProvider(cfg.Provider.Copilot))
	if err := registerCustomProviders(providerRegistry, cfg.Provider.Custom); err != nil {
		return fmt.Errorf("failed to configure custom providers: %w", err)
	}

	// stream_usage is a [provider]-level switch: it applies to every
	// OpenAI-compatible gateway, built-in or custom, but not to the native
	// Anthropic, Copilot or Ollama dialects, which report usage already.
	applyStreamUsage(providerRegistry, cfg.Provider.StreamUsage)

	// With persist=false the store is never opened, so nothing is read or written.
	sessionStore, err := openSessionStore(cfg.Session.Persist, filepath.Join(config.SessionDir(), "sessions.db"))
	if err != nil {
		slog.Warn("failed to open session store", "error", err)
		fmt.Fprintf(os.Stderr, "warning: session persistence disabled: %v\n", err)
	}
	if sessionStore != nil {
		defer func() {
			if cerr := sessionStore.Close(); cerr != nil {
				slog.Warn("failed to close session store", "error", cerr)
			}
		}()
	}

	// The workspace must be known before session selection: auto-resume is
	// scoped to it, so repo A's transcript is never replayed in repo B.
	workspaceRoot := flagWorkdir
	if workspaceRoot == "" {
		workspaceRoot, _ = os.Getwd()
	}
	workspaceRoot, _ = filepath.Abs(workspaceRoot)

	var activeSessionRec *session.SessionRecord
	if sessionStore != nil && !flagNew {
		activeSessionRec, err = selectSessionForResume(sessionStore, flagSessionID, workspaceRoot)
		if err != nil {
			slog.Warn("failed to select session to resume", "error", err)
		}
		if activeSessionRec == nil && flagSessionID != "" {
			slog.Info("session not found, creating new", "id", flagSessionID)
		}
	}

	providerConfigured := !flagTUI || flagHeadless || cfg.Provider.DefaultLocked || flagProvider != "" || (activeSessionRec != nil && activeSessionRec.Provider != "")

	providerName := ""
	if providerConfigured {
		providerName = cfg.Provider.Default
		if flagProvider != "" {
			providerName = flagProvider
		} else if activeSessionRec != nil && activeSessionRec.Provider != "" {
			providerName = activeSessionRec.Provider
		}
		if err := providerRegistry.Switch(providerName); err != nil {
			if !flagTUI || flagHeadless || flagProvider != "" {
				return fmt.Errorf("failed to select provider: %w", err)
			}
			slog.Warn("failed to select configured provider; starting unconfigured", "provider", providerName, "error", err)
			providerRegistry.ClearActive()
			providerName = ""
			providerConfigured = false
		}
	} else {
		providerRegistry.ClearActive()
	}

	var model string
	if flagModel != "" {
		model = flagModel
	} else if activeSessionRec != nil && activeSessionRec.Model != "" && providerConfigured {
		model = activeSessionRec.Model
	} else if providerName != "" {
		model = providerRegistry.DefaultModelFor(providerName)
	}

	var sess *agent.Session
	if activeSessionRec != nil {
		sess = agent.NewSessionWithStore(activeSessionRec.ID, providerName, model, sessionStore)
		sess.LoadMessages(activeSessionRec.Messages)
		sess.SetScratchpad(activeSessionRec.Scratchpad)
		slog.Info("resumed session", "id", activeSessionRec.ID, "messages", len(activeSessionRec.Messages))
	} else {
		newID := session.GenerateID()
		if flagSessionID != "" {
			newID = flagSessionID
		}
		if sessionStore != nil {
			rec, err := sessionStore.CreateSessionWithWorkspace(newID, "", providerName, model, workspaceRoot)
			if err == nil {
				newID = rec.ID
			}
		}

		sess = agent.NewSessionWithStore(newID, providerName, model, sessionStore)

		opts := agent.DefaultPromptOptions(workspaceRoot, providerName, model)
		sysPrompt := agent.BuildSystemPromptWithOptions(opts)
		sess.AddMessage(provider.Message{
			Role:    "system",
			Content: sysPrompt,
		})
	}

	ignoreMatcher := ignore.LoadMatcher(workspaceRoot)
	sensitiveMatcher := ignore.NewSensitiveMatcher(ignoreMatcher, cfg.Permissions.SensitivePatterns)

	// one hook engine for every UI path. SessionStart fires now (the
	// session exists); SessionEnd is deferred so every exit path below —
	// headless, TUI, plain, or a later startup error — runs it once.
	hookRunner, err := buildHookRunner(cfg)
	if err != nil {
		return fmt.Errorf("failed to configure hooks: %w", err)
	}
	sessionSource := "startup"
	if activeSessionRec != nil {
		sessionSource = "resume"
	}
	fireSessionStart(hookRunner, sess.ID(), workspaceRoot, sessionSource)
	defer fireSessionEnd(hookRunner, sess.ID(), workspaceRoot)

	toolRegistry := tools.NewRegistry()
	shellTimeout := time.Duration(cfg.Tools.Shell.TimeoutSeconds) * time.Second
	toolRegistry.Register(&tools.ShellExecTool{
		Timeout:        shellTimeout,
		WorkspaceRoot:  workspaceRoot,
		MaxOutputBytes: cfg.Tools.Shell.MaxOutputBytes,
		EnvScrub:       config.SecretEnvNames(cfg),
		Guard: &tools.ShellGuard{
			SensitiveMatcher:   sensitiveMatcher,
			RedactSecretOutput: cfg.Tools.Shell.RedactSecrets,
		},
	})
	toolRegistry.Register(&tools.FileReadTool{
		SensitiveMatcher: sensitiveMatcher,
		WorkspaceRoot:    workspaceRoot,
	})
	toolRegistry.Register(&tools.FileWriteTool{
		SensitiveMatcher: sensitiveMatcher,
		WorkspaceRoot:    workspaceRoot,
		OnModified:       sess.TrackModifiedFile,
	})
	toolRegistry.Register(&tools.FilePatchTool{
		SensitiveMatcher: sensitiveMatcher,
		WorkspaceRoot:    workspaceRoot,
		OnModified:       sess.TrackModifiedFile,
	})
	toolRegistry.Register(&tools.CodeSearchTool{
		SensitiveMatcher: sensitiveMatcher,
		WorkspaceRoot:    workspaceRoot,
	})

	planStore := tools.NewPlanStore()
	toolRegistry.Register(&tools.PlanTool{Store: planStore})

	scratchpadStore := tools.NewScratchpadStore()
	toolRegistry.Register(&tools.ScratchpadTool{Store: scratchpadStore})
	if sess.Scratchpad() != "" {
		_ = scratchpadStore.Set(sess.Scratchpad())
	}

	verifyCommand := strings.TrimSpace(cfg.Tools.VerifyCommand)
	verifyTimeout := time.Duration(cfg.Tools.VerifyTimeoutSeconds) * time.Second
	if verifyTimeout <= 0 {
		verifyTimeout = agent.DefaultVerifyTimeout
	}

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	sigCh := make(chan os.Signal, 1)
	signal.Notify(sigCh, syscall.SIGINT, syscall.SIGTERM)
	go func() {
		<-sigCh
		cancel()
	}()

	mcpManager := mcp.NewManager(cfg.MCP.Servers)
	mcpManager.EnvScrub = config.SecretEnvNames(cfg)
	if err := mcpManager.StartAll(ctx, toolRegistry); err != nil {
		fmt.Fprintf(os.Stderr, "warning: MCP server startup failed: %v\n", err)
		slog.Warn("mcp startup", "error", err)
	}
	defer mcpManager.CloseAll()

	// Headless has no human to prompt: only the policy allowlist may run, and
	// every other approval-gated call is denied. Without --headless the policy
	// is not read and the configured permissions apply.
	var approval *tools.ApprovalGate
	if flagHeadless {
		policy, err := loadHeadlessPolicy(flagPolicy)
		if err != nil {
			return err
		}
		approval = newHeadlessApprovalGate(policy)
		// Opt-in never-prompting session: with
		// auto_approve_session every non-denied gated call is granted without
		// a prompt. Default off keeps the deny-by-default policy contract.
		if policy.AutoApproveSession {
			approval.AutoApproveSession(sess.ID())
		}
	} else {
		approval = tools.NewApprovalGateWithPermissions(cfg.Permissions.AutoApprove, cfg.Permissions.Deny)
		approval.SetDangerTools(cfg.Permissions.DangerousTools)
	}
	// --yolo overrides the configured mode for this run (TUI, plain and
	// headless alike). The mode is validated at config load; the deny-list
	// outranks it in every case.
	if flagYolo {
		_ = approval.SetMode(tools.ModeYolo)
	} else if !flagHeadless {
		_ = approval.SetMode(tools.PermissionMode(cfg.Permissions.Mode))
	}

	// One guard config for both UI paths so they agree on when a turn may stop.
	guardCfg := agent.LoopGuardConfig{
		MaxIterations:    cfg.Tools.MaxToolIterations,
		MaxRepeatedCalls: cfg.Tools.MaxRepeatedToolCalls,
	}

	loop := agent.NewAgentLoop(providerRegistry, sess, toolRegistry, approval)
	loop.WorkspaceRoot = workspaceRoot
	loop.GuardConfig = guardCfg
	loop.ContextManager = agent.NewContextManager(cfg.Tools.MaxContextTokens)
	loop.ContextManager.AutoCompact = cfg.Context.AutoCompact
	loop.ContextManager.KeepRecentTokens = cfg.Context.KeepRecentTokens
	loop.Plan = planStore
	loop.Scratchpad = scratchpadStore
	loop.VerifyCommand = verifyCommand
	loop.GoEditDiagnostics = cfg.Tools.GoEditDiagnostics
	loop.VerifyTimeout = verifyTimeout
	loop.VerifyRetryOnFailure = cfg.Tools.VerifyRetryOnFailure
	// tool hooks fire in every mode; headless skips TURN hooks only
	// (NonInteractive parity). The TUI path installs the same runner below.
	loop.Hooks = hookRunner
	loop.NonInteractive = flagHeadless
	workers := agent.WorkerSettings{Isolated: cfg.Tools.IsolatedWorkers, SensitivePatterns: cfg.Permissions.SensitivePatterns, Runner: workerRunner}
	orchestration := agent.OrchestrationConfig{Enabled: flagOrchestrate}
	loop.WorkerSettings = workers
	loop.RegisterGoSemanticTools()
	loop.SetOrchestration(orchestration)

	// Headless wins over --tui: the default --tui=true must not open a TUI on a
	// machine driven through the JSONL protocol.
	if flagHeadless {
		loop.TurnTimeout = flagHeadlessTurnTimeout
		loop.FocusedEdits = flagHeadlessEdit
		loop.EditContextFiles = flagHeadlessContext
		loop.RequiredEditFiles = flagHeadlessRequired
		loop.RequiredGoCalls = requiredCalls
		return runHeadless(ctx, os.Stdin, os.Stdout, loop)
	}

	if flagTUI {
		motion := tui.MotionSettings{Mode: cfg.TUI.Motion, SmoothStreaming: cfg.TUI.SmoothStreaming}
		theme := tui.ThemeSettings{Name: cfg.TUI.ActiveTheme, Transparent: cfg.TUI.Transparent, ConfigPath: flagConfig}
		sidebar := tui.SidebarInfo{
			SessionID:          sess.ID(),
			MCPServers:         mcpServerNames(cfg),
			ProviderConfigured: providerConfigured,
			ProviderLocked:     cfg.Provider.DefaultLocked,
		}
		if sess.Store() != nil {
			if rec, err := sess.Store().GetSession(sess.ID()); err == nil && rec != nil {
				sidebar.SessionTitle = rec.Title
			}
		}
		return tui.Run(ctx, providerRegistry, sess, toolRegistry, approval, version, workspaceRoot, guardCfg, cfg.Tools.MaxContextTokens, cfg.Context.AutoCompact, cfg.Context.KeepRecentTokens, planStore, scratchpadStore, verifyCommand, verifyTimeout, cfg.Tools.VerifyRetryOnFailure, motion, theme, sidebar, hookRunner, workers, orchestration)
	}

	return loop.Run(ctx)
}

// selectSessionForResume decides which persisted session to load at startup.
// An explicit ID always wins: the user asked for that transcript by name, and
// the prompt is rebuilt for the current workspace afterwards. Without one,
// auto-resume is scoped to workspaceRoot so another repository's transcript is
// never sent to the provider. A nil record means "start a fresh session".
func selectSessionForResume(store *session.SessionStore, explicitID, workspaceRoot string) (*session.SessionRecord, error) {
	if store == nil {
		return nil, nil
	}
	if explicitID != "" {
		return store.GetSession(explicitID)
	}
	return store.GetLastSessionForWorkspace(workspaceRoot)
}

// openSessionStore opens the store when persistence is enabled; split out for testability.
func openSessionStore(persist bool, dbPath string) (*session.SessionStore, error) {
	if !persist {
		slog.Info("session persistence disabled by config")
		return nil, nil
	}
	store, err := session.NewStore(dbPath)
	if err != nil {
		slog.Warn("failed to open session store", "path", dbPath, "error", err)
		return nil, err
	}
	return store, nil
}

// mcpServerNames lists configured MCP server names in a stable order for the
// sidebar; an empty config yields nil so the section is dropped wholesale.
func mcpServerNames(cfg config.Config) []string {
	if len(cfg.MCP.Servers) == 0 {
		return nil
	}
	names := make([]string, 0, len(cfg.MCP.Servers))
	for name := range cfg.MCP.Servers {
		names = append(names, name)
	}
	sort.Strings(names)
	return names
}

func runMCPAdd(cmd *cobra.Command, args []string) error {
	// Flag parsing is off, so extract Perrin's flags by hand.
	rest, configPath := splitMCPAddArgs(args)
	if configPath != "" {
		flagConfig = configPath
	}
	args = rest

	cfg, err := loadCLIConfig()
	if err != nil {
		return err
	}

	name := args[0]
	command := args[1]
	mcpArgs := args[2:]

	if cfg.MCP.Servers == nil {
		cfg.MCP.Servers = make(map[string]config.MCPServerConfig)
	}

	cfg.MCP.Servers[name] = config.MCPServerConfig{
		Command: command,
		Args:    mcpArgs,
	}

	if err := saveCLIConfig(cfg); err != nil {
		return fmt.Errorf("failed to save config: %w", err)
	}

	fmt.Printf("✓ Added MCP server %q: %s %s\n", name, command, strings.Join(mcpArgs, " "))
	return nil
}

// splitMCPAddArgs separates Perrin's flags (before the server name) from the server command; `--` ends Perrin's section.
func splitMCPAddArgs(args []string) (serverArgs []string, configPath string) {
	// Split off the post-`--` section first; it can appear anywhere.
	head := args
	var tail []string
	if i := indexOfString(args, "--"); i >= 0 {
		head, tail = args[:i], args[i+1:]
	}

	serverStart := -1
	for i := 0; i < len(head); i++ {
		arg := head[i]
		switch {
		case arg == "--config" || arg == "-config":
			if i+1 < len(head) {
				configPath = head[i+1]
				i++
				continue
			}
		case strings.HasPrefix(arg, "--config="):
			configPath = strings.TrimPrefix(arg, "--config=")
		case arg == "--verbose" || arg == "-verbose" || arg == "-v":
			flagVerbose = true
		default:
			// First positional starts the server command, so --config here belongs to the server.
			serverStart = i
		}
		if serverStart >= 0 {
			break
		}
	}

	if serverStart < 0 {
		serverStart = len(head)
	}

	// A --config after `--` is ours since the separator ended the server command.
	tailArgs, tailConfig := splitTailConfig(tail)
	if tailConfig != "" {
		configPath = tailConfig
	}

	serverArgs = append(append([]string{}, head[serverStart:]...), tailArgs...)
	if len(serverArgs) == 0 {
		serverArgs = nil
	}
	return serverArgs, configPath
}

func splitTailConfig(tail []string) (rest []string, configPath string) {
	for i := 0; i < len(tail); i++ {
		a := tail[i]
		switch {
		case strings.HasPrefix(a, "--config="):
			configPath = strings.TrimPrefix(a, "--config=")
			rest = append(rest, removeAt(tail, i)...)
			return rest, configPath
		case (a == "--config" || a == "-config") && i+1 < len(tail):
			configPath = tail[i+1]
			rest = append(rest, removeSlice(tail, i, i+2)...)
			return rest, configPath
		}
	}
	return tail, ""
}

func indexOfString(haystack []string, needle string) int {
	for i, s := range haystack {
		if s == needle {
			return i
		}
	}
	return -1
}

func removeAt(args []string, i int) []string {
	return append(args[:i:i], args[i+1:]...)
}

func removeSlice(args []string, from, to int) []string {
	out := make([]string, 0, len(args)-(to-from))
	out = append(out, args[:from]...)
	return append(out, args[to:]...)
}

func runMCPList(cmd *cobra.Command, args []string) error {
	cfg, err := loadCLIConfig()
	if err != nil {
		return err
	}

	if len(cfg.MCP.Servers) == 0 {
		fmt.Println("No MCP servers configured.")
		fmt.Println("Add one with: perrin mcp add <name> <command> [args...]")
		return nil
	}

	fmt.Println("Configured MCP Servers:")
	fmt.Println(strings.Repeat("─", 60))
	for name, srv := range cfg.MCP.Servers {
		fmt.Printf("• %-16s %s %s\n", name, srv.Command, strings.Join(srv.Args, " "))
	}
	fmt.Println(strings.Repeat("─", 60))
	return nil
}

func runMCPRemove(cmd *cobra.Command, args []string) error {
	cfg, err := loadCLIConfig()
	if err != nil {
		return err
	}

	name := args[0]
	if _, ok := cfg.MCP.Servers[name]; !ok {
		return fmt.Errorf("MCP server %q not found in config", name)
	}

	delete(cfg.MCP.Servers, name)

	if err := saveCLIConfig(cfg); err != nil {
		return fmt.Errorf("failed to save config: %w", err)
	}

	fmt.Printf("✓ Removed MCP server %q\n", name)
	return nil
}

func runLogs(cmd *cobra.Command, args []string) error {
	logPath := config.LogFilePath()
	file, err := os.Open(logPath)
	if err != nil {
		if os.IsNotExist(err) {
			fmt.Printf("No log file found at %s\n", logPath)
			return nil
		}
		return fmt.Errorf("failed to open log file %s: %w", logPath, err)
	}
	defer file.Close()

	// Only the requested tail is loaded; a multi-GB log must not be buffered.
	if flagTail > 0 {
		lines, err := tailFileLines(file, flagTail)
		if err != nil {
			return fmt.Errorf("failed to read log file %s: %w", logPath, err)
		}
		for _, line := range lines {
			fmt.Println(line)
		}
	} else {
		scanner := bufio.NewScanner(file)
		for scanner.Scan() {
			fmt.Println(scanner.Text())
		}
		if err := scanner.Err(); err != nil {
			return fmt.Errorf("failed to read log file %s: %w", logPath, err)
		}
	}

	if !flagFollow {
		return nil
	}

	if _, err := file.Seek(0, io.SeekEnd); err != nil {
		return fmt.Errorf("failed to seek log file %s: %w", logPath, err)
	}

	ctx := cmd.Context()
	reader := bufio.NewReader(file)
	for {
		select {
		case <-ctx.Done():
			return nil
		default:
			line, err := reader.ReadString('\n')
			if err != nil {
				if err == io.EOF {
					time.Sleep(150 * time.Millisecond)
					continue
				}
				return err
			}
			fmt.Print(line)
		}
	}
}

// tailFileLines returns the last n lines of f, reading backwards from the end
// in fixed-size chunks. Memory is bounded by the chunk size plus the tail.
func tailFileLines(f *os.File, n int) ([]string, error) {
	if n <= 0 {
		return nil, nil
	}
	info, err := f.Stat()
	if err != nil {
		return nil, err
	}
	if info.Size() == 0 {
		return nil, nil
	}

	const chunkSize = 32 * 1024
	var buf []byte
	newlines := 0
	pos := info.Size()
	for pos > 0 && newlines <= n {
		readSize := int64(chunkSize)
		if pos < readSize {
			readSize = pos
		}
		pos -= readSize
		part := make([]byte, readSize)
		if _, err := f.ReadAt(part, pos); err != nil && err != io.EOF {
			return nil, err
		}
		newlines += bytes.Count(part, []byte{'\n'})
		buf = append(part, buf...)
	}

	text := string(buf)
	if pos > 0 {
		// The window starts mid-line: drop that partial line.
		if idx := strings.IndexByte(text, '\n'); idx >= 0 {
			text = text[idx+1:]
		} else {
			text = ""
		}
	}
	text = strings.TrimSuffix(text, "\n")
	if text == "" {
		return nil, nil
	}
	lines := strings.Split(text, "\n")
	if len(lines) > n {
		lines = lines[len(lines)-n:]
	}
	return lines, nil
}

func runDoctor(cmd *cobra.Command, args []string) error {
	cfg, err := loadCLIConfig()
	if err != nil {
		return fmt.Errorf("failed to load config: %w", err)
	}

	ctx := context.Background()
	fmt.Println("Perrin Doctor — Diagnostic Health Check")
	fmt.Println("──────────────────────────────────────────")

	runner, err := tools.NewWorkspaceRunner(cfg.Tools.WorkerExecution)
	if err != nil {
		return err
	}
	if err := runner.Check(ctx); err != nil {
		fmt.Printf("✗ worker execution %v\n", err)
	} else {
		fmt.Printf("✓ worker execution %s\n", runner.Description())
	}

	for _, warning := range config.InlineAPIKeyWarnings(cfg) {
		fmt.Println(warning)
	}

	ollamaProvider, err := provider.NewOllamaProvider(cfg.Provider.Ollama.Host)
	if err != nil {
		fmt.Printf("✗ %-14s failed initialization: %v\n", "ollama", err)
	} else {
		models, err := ollamaProvider.Models(ctx)
		if err != nil {
			fmt.Printf("✗ %-14s unreachable at %s — is Ollama running?\n", "ollama", cfg.Provider.Ollama.Host)
		} else {
			fmt.Printf("✓ %-14s reachable at %s (%d models available)\n", "ollama", cfg.Provider.Ollama.Host, len(models))
		}
	}

	providerNames := append([]string(nil), gatewayProviderNames...)
	customNames := make([]string, 0, len(cfg.Provider.Custom))
	for name := range cfg.Provider.Custom {
		customNames = append(customNames, name)
	}
	sort.Strings(customNames)
	providerNames = append(providerNames, customNames...)
	for _, name := range providerNames {
		gCfg := gatewayConfigFor(cfg.Provider, name)
		gw := provider.NewGatewayProxyProvider(name, gCfg)

		hasKey := gCfg.APIKey != ""
		if !hasKey && gCfg.APIKeyEnv != "" {
			hasKey = os.Getenv(gCfg.APIKeyEnv) != ""
		}

		if !hasKey && gCfg.BaseURL != "" && gCfg.APIKeyEnv != "" {
			fmt.Printf("⚠ %-14s no API key (set %s env var or api_key in config)\n", name, gCfg.APIKeyEnv)
			continue
		}

		models, err := gw.Models(ctx)
		if err != nil {
			fmt.Printf("✗ %-14s unreachable at %s\n", name, gCfg.BaseURL)
		} else {
			fmt.Printf("✓ %-14s reachable at %s (default: %s, %d models)\n", name, gCfg.BaseURL, gCfg.DefaultModel, len(models))
		}
	}

	anthropicCfg := cfg.Provider.Anthropic
	hasAnthropicKey := anthropicCfg.APIKey != ""
	if !hasAnthropicKey && anthropicCfg.APIKeyEnv != "" {
		hasAnthropicKey = os.Getenv(anthropicCfg.APIKeyEnv) != ""
	}

	if !hasAnthropicKey {
		fmt.Printf("⚠ %-14s no API key (set %s env var or api_key in config)\n", "anthropic", anthropicCfg.APIKeyEnv)
	} else {
		ap := provider.NewAnthropicProvider(anthropicCfg)
		models, _ := ap.Models(ctx)
		fmt.Printf("✓ %-14s configured (default: %s, %d models known)\n", "anthropic", anthropicCfg.DefaultModel, len(models))
	}

	// Ask the provider for token state so `doctor` agrees with actual auth (file tokens included).
	cp := provider.NewCopilotProvider(cfg.Provider.Copilot)
	fmt.Println(copilotDoctorLine(cp, ctx, cfg.Provider.Copilot.DefaultModel))

	// Session transcripts live in SQLite plus its WAL/SHM sidecars; flag any
	// path that would let another local user read them.
	if runtime.GOOS == "windows" {
		fmt.Printf("• %-14s permission check skipped on Windows\n", "sessions")
	} else {
		dir := config.SessionDir()
		dbPath := filepath.Join(dir, "sessions.db")
		var warnings []string
		for _, path := range []string{dir, dbPath, dbPath + "-wal", dbPath + "-shm"} {
			if warning := sessionStorageWarning(path); warning != "" {
				warnings = append(warnings, warning)
			}
		}
		if len(warnings) == 0 {
			fmt.Printf("✓ %-14s owner-only storage (0600/0700)\n", "sessions")
		} else {
			for _, warning := range warnings {
				fmt.Println(warning)
			}
		}
	}

	fmt.Println("──────────────────────────────────────────")
	return nil
}

// sessionStorageWarning reports a session path that is readable or writable by
// group/other, or "" when it is owner-only, absent, or Windows has no mode bits.
func sessionStorageWarning(path string) string {
	if runtime.GOOS == "windows" {
		return ""
	}
	info, err := os.Stat(path)
	if err != nil {
		return ""
	}
	perm := info.Mode().Perm()
	if perm&0o077 == 0 {
		return ""
	}
	return fmt.Sprintf("⚠ %s is group/other-readable (mode %04o); expected 0600/0700", path, perm)
}

// copilotDoctorLine renders the `doctor` status line; it asks the provider so reported state matches actual auth.
func copilotDoctorLine(cp *provider.CopilotProvider, ctx context.Context, defaultModel string) string {
	if !cp.HasToken() {
		return fmt.Sprintf("⚠ %-14s no GitHub OAuth token (run `perrin auth copilot`, or set $%s)", "copilot", cp.TokenEnvName())
	}
	models, err := cp.Models(ctx)
	if err != nil {
		return fmt.Sprintf("✗ %-14s token exchange failed: %v", "copilot", err)
	}
	return fmt.Sprintf("✓ %-14s reachable (default: %s, %d models)", "copilot", defaultModel, len(models))
}
