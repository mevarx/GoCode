package config

import (
	"errors"
	"fmt"
	"net"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"sort"
	"strings"

	"github.com/BurntSushi/toml"

	"github.com/mevarx/Perrin/internal/hooks"
)

// Config represents top-level configuration options.
type Config struct {
	Provider    ProviderConfig    `toml:"provider"`
	Permissions PermissionsConfig `toml:"permissions"`
	Session     SessionConfig     `toml:"session"`
	Tools       ToolsConfig       `toml:"tools"`
	Context     ContextConfig     `toml:"context"`
	TUI         TUIConfig         `toml:"tui"`
	MCP         MCPConfig         `toml:"mcp"`
	// Hooks configures the hook engine: [[hooks.PreToolUse]] etc. with
	// name/matcher/command/timeout. Event names normalize case-insensitively
	// with underscores stripped; unknown events and keys are rejected at
	// load, matchers must compile, and hooks dedup by command per event.
	Hooks hooks.Config `toml:"hooks"`
}

// TUI motion modes, in decreasing order of movement.
const (
	// TUIMotionAuto follows the terminal's own reduced-motion signal.
	TUIMotionAuto = "auto"
	// TUIMotionReduced stops decorative motion but keeps functional
	// indicators, which degrade to static glyphs.
	TUIMotionReduced = "reduced"
	// TUIMotionOff is the strictest setting: no decoration at all.
	TUIMotionOff = "off"
)

// TUIDefaultTheme is the built-in theme a fresh config selects. The UI owns the
// theme registry; config only owns the default name.
const TUIDefaultTheme = "oled-mono"

// TUIConfig controls the rich TUI's animation and input behaviour.
type TUIConfig struct {
	// Motion gates animation: "auto" honours the terminal's reduced-motion
	// signal, while "reduced" and "off" force it down. Decorative motion
	// (shimmer, mascot springs) stops; functional indicators (the spinner
	// glyph, elapsed badges) become static rather than disappearing.
	Motion string `toml:"motion"`
	// SmoothStreaming paces streamed text and tool-argument previews into the
	// transcript instead of rendering them on arrival. Off by default
	// (render-on-arrival behavior); opt in with smooth_streaming = true.
	SmoothStreaming bool `toml:"smooth_streaming"`
	// ActiveTheme names a built-in or user theme. Matching is
	// case-insensitive; an unknown name falls back to the default with a
	// logged warning at startup.
	ActiveTheme string `toml:"active_theme"`
	// Transparent skips painting the app background, so the terminal's own
	// background shows through.
	Transparent bool `toml:"transparent"`
}

// ContextConfig specifies automatic context management.
type ContextConfig struct {
	// AutoCompact summarizes older turns before the provider window overflows.
	// Truncation remains the last resort. On by default.
	AutoCompact bool `toml:"auto_compact"`
	// KeepRecentTokens is the approximate verbatim tail automatic compaction
	// preserves. Zero or negative uses the built-in default of 20000; it does
	// not affect manual /compact, which stays at two turns.
	KeepRecentTokens int `toml:"keep_recent_tokens"`
}

// ProviderConfig specifies provider settings.
type ProviderConfig struct {
	Default string `toml:"default"`
	// DefaultLocked records that the user explicitly locked Default (either on
	// initial provider setup or when choosing a new default in /provider).
	DefaultLocked bool `toml:"default_locked,omitempty"`
	// StreamUsage asks OpenAI-compatible gateways to report token usage on the
	// final stream chunk (stream_options.include_usage). Parsing usage is
	// always on; this only makes providers that hide it by default send it.
	// Off by default because some gateways reject unknown request fields.
	StreamUsage bool                     `toml:"stream_usage"`
	Ollama      OllamaConfig             `toml:"ollama"`
	OmniRoute   GatewayConfig            `toml:"omniroute"`
	OpenAI      GatewayConfig            `toml:"openai"`
	Gemini      GatewayConfig            `toml:"gemini"`
	Groq        GatewayConfig            `toml:"groq"`
	OpenRouter  GatewayConfig            `toml:"openrouter"`
	Anthropic   GatewayConfig            `toml:"anthropic"`
	Qwen        GatewayConfig            `toml:"qwen"`
	Kimi        GatewayConfig            `toml:"kimi"`
	Hermes      GatewayConfig            `toml:"hermes"`
	XAI         GatewayConfig            `toml:"xai"`
	Mistral     GatewayConfig            `toml:"mistral"`
	MistralVibe GatewayConfig            `toml:"mistral_vibe"`
	MiniMax     GatewayConfig            `toml:"minimax"`
	DeepSeek    GatewayConfig            `toml:"deepseek"`
	Together    GatewayConfig            `toml:"together"`
	Fireworks   GatewayConfig            `toml:"fireworks"`
	Cerebras    GatewayConfig            `toml:"cerebras"`
	Zhipu       GatewayConfig            `toml:"zhipu"`
	Nvidia      GatewayConfig            `toml:"nvidia"`
	OpenCodeGo  GatewayConfig            `toml:"opencode_go"`
	CommandCode GatewayConfig            `toml:"commandcode"`
	Copilot     CopilotConfig            `toml:"copilot"`
	Custom      map[string]GatewayConfig `toml:"custom"`
}

// CopilotConfig configures GitHub Copilot.
// Uses a long-lived GitHub OAuth token exchanged for a short-lived JWT; see internal/provider/copilot.go.
type CopilotConfig struct {
	// OAuthTokenEnv names the env var holding the GitHub OAuth token, never written into config.toml.
	OAuthTokenEnv string `toml:"oauth_token_env"`
	DefaultModel  string `toml:"default_model"`
	// EditorVersion and EditorPluginVersion are sent as Copilot headers; requests without them are rejected.
	EditorVersion       string `toml:"editor_version"`
	EditorPluginVersion string `toml:"editor_plugin_version"`
}

// GatewayConfig configures an OpenAI-compatible gateway or cloud provider endpoint.
type GatewayConfig struct {
	BaseURL      string `toml:"base_url"`
	APIKey       string `toml:"api_key"`
	APIKeyEnv    string `toml:"api_key_env"`
	DefaultModel string `toml:"default_model"`
}

// OllamaConfig configures local Ollama instance.
type OllamaConfig struct {
	Host         string `toml:"host"`
	DefaultModel string `toml:"default_model"`
}

// PermissionsConfig specifies granular tool permissions.
type PermissionsConfig struct {
	AutoApprove       []string `toml:"auto_approve"`
	Deny              []string `toml:"deny"`
	SensitivePatterns []string `toml:"sensitive_patterns"`
	// Mode selects the prompt policy: "normal" (default, prompt for gated
	// calls) or "yolo" (skip prompts for safe calls; dangerous calls are
	// refused without asking). The deny-list and redaction stay unconditional
	// in every mode; sysadmin is deliberately not offered.
	Mode string `toml:"mode"`
	// DangerousTools lists tool names always classified dangerous, on top of
	// the built-in classifier rules.
	DangerousTools []string `toml:"dangerous_tools"`
}

// MCPConfig specifies Model Context Protocol server configurations.
type MCPConfig struct {
	Servers map[string]MCPServerConfig `toml:"servers"`
}

// MCPServerConfig defines an individual MCP server command and arguments.
type MCPServerConfig struct {
	Command              string            `toml:"command"`
	Args                 []string          `toml:"args"`
	Env                  map[string]string `toml:"env,omitempty"`
	TrustedReadOnlyTools []string          `toml:"trusted_read_only_tools,omitempty"`
	// RequestTimeoutSeconds bounds a single JSON-RPC request to this server.
	// Zero or negative uses the built-in default of 60 seconds.
	RequestTimeoutSeconds int `toml:"request_timeout_seconds"`
}

// SessionConfig specifies session settings.
type SessionConfig struct {
	// Persist controls whether conversations are written to the SQLite store.
	Persist bool `toml:"persist"`
}

type ToolsConfig struct {
	Shell ShellConfig `toml:"shell"`
	// IsolatedWorkers permits write-capable delegation in disposable Git worktrees.
	IsolatedWorkers bool `toml:"isolated_workers,omitempty"`
	// WorkerExecution selects trusted-local or restricted worker commands
	// and verification. An empty value uses trusted-local execution.
	WorkerExecution string `toml:"worker_execution,omitempty"`
	// MaxToolIterations caps provider round-trips per user turn. Zero or
	// negative uses the built-in default.
	MaxToolIterations int `toml:"max_tool_iterations"`
	// MaxRepeatedToolCalls caps identical tool calls (same name and same
	// arguments) within one turn. Zero or negative uses the built-in default.
	MaxRepeatedToolCalls int `toml:"max_repeated_tool_calls"`
	// MaxContextTokens overrides the per-model context window; zero or
	// negative derives the budget from the active model's window (80%).
	MaxContextTokens int `toml:"max_context_tokens"`
	// VerifyCommand, when set, is run after any provider round that
	// executed a tool able to modify the workspace.
	VerifyCommand string `toml:"verify_command"`
	// GoEditDiagnostics checks edited Go files when no VerifyCommand is set.
	GoEditDiagnostics bool `toml:"go_edit_diagnostics,omitempty"`
	// VerifyTimeoutSeconds bounds the initial attempt and optional retry together.
	// Zero or negative uses 120 seconds.
	VerifyTimeoutSeconds int `toml:"verify_timeout_seconds"`
	// VerifyRetryOnFailure permits one retry after a known nonzero exit.
	VerifyRetryOnFailure bool `toml:"verify_retry_on_failure,omitempty"`
}

type ShellConfig struct {
	TimeoutSeconds int `toml:"timeout_seconds"`
	MaxOutputBytes int `toml:"max_output_bytes"`
	// RedactSecrets controls masking of shell_exec command output only, before
	// that output becomes a tool result. Setting it false does not disable
	// redaction at the transcript boundary: tool results, tool-call arguments,
	// and session exports are always redacted (see tools.RedactToolOutput).
	RedactSecrets bool `toml:"redact_secrets"`
	// EnvScrub lists additional env var names or patterns to drop from
	// child process environments, on top of the built-in credential patterns.
	EnvScrub []string `toml:"env_scrub"`
}

// DefaultConfig returns default configuration values.
func DefaultConfig() Config {
	return Config{
		Provider: ProviderConfig{
			Default: "ollama",
			// Opt-in: parsing usage is always on, requesting it is not.
			StreamUsage: false,
			Ollama: OllamaConfig{
				Host:         "http://127.0.0.1:11434",
				DefaultModel: "",
			},
			OmniRoute: GatewayConfig{
				BaseURL:      "http://127.0.0.1:20128/v1",
				DefaultModel: "auto",
			},
			OpenAI: GatewayConfig{
				BaseURL:      "https://api.openai.com/v1",
				APIKeyEnv:    "OPENAI_API_KEY",
				DefaultModel: "gpt-6.2-sol",
			},
			Gemini: GatewayConfig{
				BaseURL:      "https://generativelanguage.googleapis.com/v1beta/openai",
				APIKeyEnv:    "GEMINI_API_KEY",
				DefaultModel: "gemini-3.5-flash",
			},
			Groq: GatewayConfig{
				BaseURL:      "https://api.groq.com/openai/v1",
				APIKeyEnv:    "GROQ_API_KEY",
				DefaultModel: "openai/gpt-oss-120b",
			},
			OpenRouter: GatewayConfig{
				BaseURL:      "https://openrouter.ai/api/v1",
				APIKeyEnv:    "OPENROUTER_API_KEY",
				DefaultModel: "anthropic/claude-sonnet-4.5",
			},
			Anthropic: GatewayConfig{
				BaseURL:      "https://api.anthropic.com/v1",
				APIKeyEnv:    "ANTHROPIC_API_KEY",
				DefaultModel: "claude-sonnet-5-5",
			},
			Qwen: GatewayConfig{
				BaseURL:      "https://dashscope.aliyuncs.com/compatible-mode/v1",
				APIKeyEnv:    "DASHSCOPE_API_KEY",
				DefaultModel: "qwen3.8-max",
			},
			Kimi: GatewayConfig{
				BaseURL:      "https://api.moonshot.ai/v1",
				APIKeyEnv:    "MOONSHOT_API_KEY",
				DefaultModel: "kimi-k3.1-pro",
			},
			// Hermes gateway on 127.0.0.1:8642, gated by API_SERVER_KEY.
			Hermes: GatewayConfig{
				BaseURL:      "http://127.0.0.1:8642/v1",
				APIKeyEnv:    "HERMES_API_SERVER_KEY",
				DefaultModel: "hermes-agent",
			},
			XAI: GatewayConfig{
				BaseURL:      "https://api.x.ai/v1",
				APIKeyEnv:    "XAI_API_KEY",
				DefaultModel: "grok-4.7",
			},
			Mistral: GatewayConfig{
				BaseURL:      "https://api.mistral.ai/v1",
				APIKeyEnv:    "MISTRAL_API_KEY",
				DefaultModel: "mistral-large-latest",
			},
			// Mistral Vibe's coding model on la Plateforme (Vibe defaults to
			// Mistral Large 4; switch to devstral-medium-latest or
			// mistral-medium-latest for the coding-tuned variants).
			MistralVibe: GatewayConfig{
				BaseURL:      "https://api.mistral.ai/v1",
				APIKeyEnv:    "MISTRAL_API_KEY",
				DefaultModel: "mistral-large-4-0",
			},
			MiniMax: GatewayConfig{
				BaseURL:      "https://api.minimax.io/v1",
				APIKeyEnv:    "MINIMAX_API_KEY",
				DefaultModel: "MiniMax-M3.1-Flash",
			},
			DeepSeek: GatewayConfig{
				BaseURL:      "https://api.deepseek.com/v1",
				APIKeyEnv:    "DEEPSEEK_API_KEY",
				DefaultModel: "deepseek-flash",
			},
			Together: GatewayConfig{
				BaseURL:      "https://api.together.xyz/v1",
				APIKeyEnv:    "TOGETHER_API_KEY",
				DefaultModel: "Qwen/Qwen3-Coder-480B-A35B-Instruct",
			},
			Fireworks: GatewayConfig{
				BaseURL:      "https://api.fireworks.ai/inference/v1",
				APIKeyEnv:    "FIREWORKS_API_KEY",
				DefaultModel: "accounts/fireworks/models/kimi-k2-thinking",
			},
			Cerebras: GatewayConfig{
				BaseURL:      "https://api.cerebras.ai/v1",
				APIKeyEnv:    "CEREBRAS_API_KEY",
				DefaultModel: "qwen-3.8-27b",
			},
			Zhipu: GatewayConfig{
				BaseURL:      "https://open.bigmodel.cn/api/paas/v4",
				APIKeyEnv:    "ZHIPU_API_KEY",
				DefaultModel: "glm-5.2",
			},
			Nvidia: GatewayConfig{
				BaseURL:      "https://integrate.api.nvidia.com/v1",
				APIKeyEnv:    "NVIDIA_API_KEY",
				DefaultModel: "qwen/qwen3-next-80b-a3b-instruct",
			},
			// OpenCode Go: the subscription tier of OpenCode's OpenAI-compatible
			// gateway (curated coding models; /zen/v1 is the pay-as-you-go Zen).
			OpenCodeGo: GatewayConfig{
				BaseURL:      "https://opencode.ai/zen/go/v1",
				APIKeyEnv:    "OPENCODE_API_KEY",
				DefaultModel: "deepseek-v4-flash",
			},
			// Command Code Provider API: OpenAI-compatible at /provider/v1.
			// API access is included on every plan except the $1 Go plan
			// (GOAT, Pro, Max, Team and Provider all work); one key serves the
			// CLI and the API.
			CommandCode: GatewayConfig{
				BaseURL:      "https://api.commandcode.ai/provider/v1",
				APIKeyEnv:    "CMD_API_KEY",
				DefaultModel: "deepseek/deepseek-v4-flash",
			},
			Copilot: CopilotConfig{
				OAuthTokenEnv:       "GITHUB_COPILOT_TOKEN",
				DefaultModel:        "gpt-4.1",
				EditorVersion:       "vscode/1.111.0",
				EditorPluginVersion: "copilot-chat/0.40.0",
			},
			Custom: make(map[string]GatewayConfig),
		},
		Permissions: PermissionsConfig{
			AutoApprove:       []string{"file_read"},
			Deny:              []string{},
			SensitivePatterns: []string{},
			Mode:              "normal",
			DangerousTools:    []string{},
		},
		Session: SessionConfig{
			Persist: true,
		},
		Context: ContextConfig{
			AutoCompact: true,
			// Mirrors agent.DefaultKeepRecentTokens; config cannot import the
			// agent package without a cycle, so the value is repeated here.
			KeepRecentTokens: 20000,
		},
		TUI: TUIConfig{
			Motion: TUIMotionAuto,
			// Render-on-arrival behavior: streamed
			// text lands as it arrives. Pacing bursts into the transcript is
			// opt-in via smooth_streaming = true.
			SmoothStreaming: false,
			ActiveTheme:     TUIDefaultTheme,
			Transparent:     false,
		},
		Tools: ToolsConfig{
			Shell: ShellConfig{
				TimeoutSeconds: 30,
				MaxOutputBytes: 1024 * 1024,
				RedactSecrets:  true,
			},
			MaxContextTokens:     0,
			VerifyTimeoutSeconds: 120,
		},
		MCP: MCPConfig{
			Servers: make(map[string]MCPServerConfig),
		},
	}
}

// namedGateway pairs a gateway config with the provider name used in messages.
type namedGateway struct {
	name string
	cfg  GatewayConfig
}

// allGateways returns every configured gateway: the built-ins in a stable
// order, then custom providers sorted by name.
func allGateways(p ProviderConfig) []namedGateway {
	gateways := []namedGateway{
		{"omniroute", p.OmniRoute},
		{"openai", p.OpenAI},
		{"gemini", p.Gemini},
		{"groq", p.Groq},
		{"openrouter", p.OpenRouter},
		{"anthropic", p.Anthropic},
		{"qwen", p.Qwen},
		{"kimi", p.Kimi},
		{"hermes", p.Hermes},
		{"xai", p.XAI},
		{"mistral", p.Mistral},
		{"minimax", p.MiniMax},
		{"deepseek", p.DeepSeek},
		{"together", p.Together},
		{"fireworks", p.Fireworks},
		{"cerebras", p.Cerebras},
		{"zhipu", p.Zhipu},
		{"nvidia", p.Nvidia},
	}

	customNames := make([]string, 0, len(p.Custom))
	for name := range p.Custom {
		customNames = append(customNames, name)
	}
	sort.Strings(customNames)
	for _, name := range customNames {
		gateways = append(gateways, namedGateway{name, p.Custom[name]})
	}
	return gateways
}

// ValidateProviderBaseURL checks an OpenAI-compatible endpoint. Endpoints must
// be absolute http(s) URLs without credentials, a query, or a fragment, and
// plain HTTP is only allowed for localhost/loopback targets. A trailing slash
// is trimmed.
func ValidateProviderBaseURL(raw string) (string, error) {
	parsed, err := url.Parse(strings.TrimSpace(raw))
	if err != nil || parsed.Host == "" || (parsed.Scheme != "https" && parsed.Scheme != "http") {
		return "", fmt.Errorf("base URL must be an absolute http or https URL")
	}
	if parsed.User != nil || parsed.RawQuery != "" || parsed.Fragment != "" {
		return "", fmt.Errorf("base URL must not contain credentials, a query, or a fragment")
	}
	if parsed.Scheme == "http" {
		host := strings.ToLower(parsed.Hostname())
		ip := net.ParseIP(host)
		if host != "localhost" && !strings.HasSuffix(host, ".localhost") && (ip == nil || !ip.IsLoopback()) {
			return "", fmt.Errorf("base URL must use HTTPS unless it targets localhost")
		}
	}
	return strings.TrimRight(parsed.String(), "/"), nil
}

// validateProviderBaseURLs rejects a config whose effective endpoint would send
// a key over cleartext or to a malformed URL. Copilot and Ollama have their own
// host handling and are not checked here.
func validateProviderBaseURLs(cfg Config) error {
	for _, gw := range allGateways(cfg.Provider) {
		if gw.cfg.BaseURL == "" {
			continue
		}
		if _, err := ValidateProviderBaseURL(gw.cfg.BaseURL); err != nil {
			return fmt.Errorf("provider %q has invalid base_url: %w", gw.name, err)
		}
	}
	return nil
}

// InlineAPIKeyWarnings reports every provider whose key is stored in config.toml
// instead of an environment variable. The key value itself is never included.
func InlineAPIKeyWarnings(cfg Config) []string {
	var warnings []string
	for _, gw := range allGateways(cfg.Provider) {
		if gw.cfg.APIKey != "" {
			warnings = append(warnings, fmt.Sprintf("⚠ %s: inline api_key stored in plaintext; prefer api_key_env", gw.name))
		}
	}
	return warnings
}

// SecretEnvNames returns every non-empty environment variable name that can
// hold a provider credential, plus the shell's extra scrub entries. Child
// processes started by Perrin get these variables removed.
func SecretEnvNames(cfg Config) []string {
	names := make([]string, 0, 24)
	seen := make(map[string]bool)

	add := func(name string) {
		if name == "" || seen[name] {
			return
		}
		seen[name] = true
		names = append(names, name)
	}

	p := cfg.Provider
	for _, gw := range allGateways(p) {
		add(gw.cfg.APIKeyEnv)
	}

	add(p.Copilot.OAuthTokenEnv)

	for _, name := range cfg.Tools.Shell.EnvScrub {
		add(name)
	}

	return names
}

// Load reads configuration from file or returns defaults if non-existent.
func Load() (Config, error) {
	cfg := DefaultConfig()

	path := ConfigFilePath()
	data, err := os.ReadFile(path)
	if err != nil {
		if os.IsNotExist(err) {
			return cfg, nil
		}
		return cfg, fmt.Errorf("failed to read config file %s: %w", path, err)
	}
	_ = os.Chmod(path, 0o600)

	if err := decodeConfig(data, &cfg, path); err != nil {
		return cfg, err
	}
	if err := validateProviderBaseURLs(cfg); err != nil {
		return cfg, fmt.Errorf("config file %s: %w", path, err)
	}

	if cfg.MCP.Servers == nil {
		cfg.MCP.Servers = make(map[string]MCPServerConfig)
	}
	if cfg.Provider.Custom == nil {
		cfg.Provider.Custom = make(map[string]GatewayConfig)
	}

	return cfg, nil
}

// LoadFromPath reads configuration from a specific file path.
func LoadFromPath(path string) (Config, error) {
	cfg := DefaultConfig()

	data, err := os.ReadFile(path)
	if err != nil {
		return cfg, fmt.Errorf("failed to read config file %s: %w", path, err)
	}
	_ = os.Chmod(path, 0o600)

	if err := decodeConfig(data, &cfg, path); err != nil {
		return cfg, err
	}
	if err := validateProviderBaseURLs(cfg); err != nil {
		return cfg, fmt.Errorf("config file %s: %w", path, err)
	}

	if cfg.MCP.Servers == nil {
		cfg.MCP.Servers = make(map[string]MCPServerConfig)
	}
	if cfg.Provider.Custom == nil {
		cfg.Provider.Custom = make(map[string]GatewayConfig)
	}

	return cfg, nil
}

// decodeConfig parses TOML and rejects unknown keys; a misspelled key would
// otherwise silently keep the default and disable a control the user set.
func decodeConfig(data []byte, cfg *Config, path string) error {
	md, err := toml.Decode(string(data), cfg)
	if err != nil {
		return fmt.Errorf("failed to parse config file %s: %w", path, err)
	}
	if undecoded := md.Undecoded(); len(undecoded) > 0 {
		keys := make([]string, 0, len(undecoded))
		for _, k := range undecoded {
			keys = append(keys, k.String())
		}
		return fmt.Errorf("config file %s contains unknown keys: %s", path, strings.Join(keys, ", "))
	}
	if err := normalizeTUIMotion(cfg); err != nil {
		return fmt.Errorf("config file %s: %w", path, err)
	}
	if err := normalizeTUITheme(cfg); err != nil {
		return fmt.Errorf("config file %s: %w", path, err)
	}
	if err := normalizePermissionMode(cfg); err != nil {
		return fmt.Errorf("config file %s: %w", path, err)
	}
	normalizedHooks, err := hooks.NormalizeConfig(cfg.Hooks)
	if err != nil {
		return fmt.Errorf("config file %s: %w", path, err)
	}
	cfg.Hooks = normalizedHooks
	return nil
}

// normalizePermissionMode fills the default mode and rejects unknown values:
// a misspelled mode must not silently fall back to prompting (or worse, to
// skipping prompts). Only normal and yolo exist; sysadmin is omitted because
// a nothing-blocked mode contradicts the unconditional deny-list invariant.
func normalizePermissionMode(cfg *Config) error {
	mode := strings.ToLower(strings.TrimSpace(cfg.Permissions.Mode))
	switch mode {
	case "":
		cfg.Permissions.Mode = "normal"
	case "normal", "yolo":
		cfg.Permissions.Mode = mode
	default:
		return fmt.Errorf("permissions.mode %q is not valid (want normal or yolo)", cfg.Permissions.Mode)
	}
	return nil
}

// normalizeTUITheme fills the default theme name and rejects names that could
// not possibly resolve: the theme registry only matches sane stems, so a
// broken value is better reported at load than logged at startup.
func normalizeTUITheme(cfg *Config) error {
	name := strings.TrimSpace(cfg.TUI.ActiveTheme)
	if name == "" {
		cfg.TUI.ActiveTheme = TUIDefaultTheme
		return nil
	}
	if !validThemeName(name) {
		return fmt.Errorf("tui.active_theme %q is not a valid theme name (letters, digits, '-', '_' or '.')", cfg.TUI.ActiveTheme)
	}
	cfg.TUI.ActiveTheme = name
	return nil
}

// validThemeName mirrors the UI's theme-name contract. User theme files use
// the same shape as their file stem, so a name that resolves to a built-in and
// a name that resolves to a file are validated identically.
func validThemeName(name string) bool {
	if name == "" || len(name) > 64 || name == "." || name == ".." {
		return false
	}
	for _, r := range name {
		switch {
		case r >= 'a' && r <= 'z', r >= 'A' && r <= 'Z', r >= '0' && r <= '9':
		case r == '-', r == '_', r == '.':
		default:
			return false
		}
	}
	return true
}

// normalizeTUIMotion validates the [tui] motion mode and fills an empty value
// with the default. Strict config rejects unknown keys so a typo cannot
// silently do nothing; a wrong value deserves the same treatment.
func normalizeTUIMotion(cfg *Config) error {
	switch mode := strings.ToLower(strings.TrimSpace(cfg.TUI.Motion)); mode {
	case "", TUIMotionAuto:
		cfg.TUI.Motion = TUIMotionAuto
	case TUIMotionReduced:
		cfg.TUI.Motion = TUIMotionReduced
	case TUIMotionOff:
		cfg.TUI.Motion = TUIMotionOff
	default:
		return fmt.Errorf("tui.motion must be %q, %q or %q, got %q",
			TUIMotionAuto, TUIMotionReduced, TUIMotionOff, cfg.TUI.Motion)
	}
	return nil
}

// Save writes the configuration to the config.toml file.
func Save(cfg Config) error {
	return writeConfigFile(cfg, ConfigFilePath())
}

// SaveToPath writes the configuration to a specific file path.
func SaveToPath(cfg Config, path string) error {
	return writeConfigFile(cfg, path)
}

// writeConfigFile creates the parent directory owner-only and writes path with
// mode 0600. An existing file keeps its old mode through O_CREATE, so chmod it
// as well.
func writeConfigFile(cfg Config, path string) error {
	// A bare filename has "." as its parent; chmod'ing the working directory
	// would be surprising, so only treat a real directory as one to create.
	if dir := filepath.Dir(path); dir != "." {
		if err := ensurePrivateDir(dir); err != nil {
			return fmt.Errorf("failed to create config directory: %w", err)
		}
	}

	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_TRUNC, 0o600)
	if err != nil {
		return fmt.Errorf("failed to create config file: %w", err)
	}
	defer f.Close()

	if runtime.GOOS != "windows" {
		if err := f.Chmod(0o600); err != nil {
			return fmt.Errorf("failed to restrict config file permissions: %w", err)
		}
	}

	if err := toml.NewEncoder(f).Encode(cfg); err != nil {
		return fmt.Errorf("failed to encode config to TOML: %w", err)
	}

	return nil
}

func gatewayConfigPtr(cfg *Config, providerName string) *GatewayConfig {
	switch strings.ToLower(strings.TrimSpace(providerName)) {
	case "omniroute":
		return &cfg.Provider.OmniRoute
	case "openai":
		return &cfg.Provider.OpenAI
	case "gemini":
		return &cfg.Provider.Gemini
	case "groq":
		return &cfg.Provider.Groq
	case "openrouter":
		return &cfg.Provider.OpenRouter
	case "anthropic":
		return &cfg.Provider.Anthropic
	case "qwen":
		return &cfg.Provider.Qwen
	case "kimi":
		return &cfg.Provider.Kimi
	case "hermes":
		return &cfg.Provider.Hermes
	case "xai":
		return &cfg.Provider.XAI
	case "mistral":
		return &cfg.Provider.Mistral
	case "mistral-vibe":
		return &cfg.Provider.MistralVibe
	case "minimax":
		return &cfg.Provider.MiniMax
	case "deepseek":
		return &cfg.Provider.DeepSeek
	case "together":
		return &cfg.Provider.Together
	case "fireworks":
		return &cfg.Provider.Fireworks
	case "cerebras":
		return &cfg.Provider.Cerebras
	case "zhipu":
		return &cfg.Provider.Zhipu
	case "nvidia":
		return &cfg.Provider.Nvidia
	case "opencode-go":
		return &cfg.Provider.OpenCodeGo
	case "commandcode":
		return &cfg.Provider.CommandCode
	default:
		return nil
	}
}

// SetProviderDefaultModel updates the default_model configured for providerName.
func SetProviderDefaultModel(cfg *Config, providerName, model string) {
	if cfg == nil {
		return
	}
	model = strings.TrimSpace(model)
	if model == "" {
		return
	}
	switch strings.ToLower(strings.TrimSpace(providerName)) {
	case "ollama":
		cfg.Provider.Ollama.DefaultModel = model
	case "copilot":
		cfg.Provider.Copilot.DefaultModel = model
	default:
		if gp := gatewayConfigPtr(cfg, providerName); gp != nil {
			gp.DefaultModel = model
			return
		}
		if cfg.Provider.Custom == nil {
			return
		}
		if g, ok := cfg.Provider.Custom[providerName]; ok {
			g.DefaultModel = model
			cfg.Provider.Custom[providerName] = g
		}
	}
}

func loadConfigForSave(configPath string) (Config, error) {
	if configPath != "" {
		cfg, err := LoadFromPath(configPath)
		if errors.Is(err, os.ErrNotExist) {
			return DefaultConfig(), nil
		}
		return cfg, err
	}
	return Load()
}

func saveConfigForPath(cfg Config, configPath string) error {
	if configPath != "" {
		return SaveToPath(cfg, configPath)
	}
	return Save(cfg)
}

// SaveProviderSelection persists the user's provider choice and/or default model
// into configPath (or ConfigFilePath when configPath is empty).
func SaveProviderSelection(configPath, providerName, model string, lockDefaultProvider, saveDefaultModel bool) error {
	cfg, err := loadConfigForSave(configPath)
	if err != nil {
		return err
	}
	if lockDefaultProvider && strings.TrimSpace(providerName) != "" {
		cfg.Provider.Default = strings.TrimSpace(providerName)
		cfg.Provider.DefaultLocked = true
	}
	if saveDefaultModel && strings.TrimSpace(model) != "" {
		SetProviderDefaultModel(&cfg, providerName, model)
	}
	return saveConfigForPath(cfg, configPath)
}

// SaveProviderSettings persists endpoint, API key / env var, and default model
// edits made inside the interactive provider popup. Raw Copilot OAuth tokens
// are intentionally never persisted to disk.
func SaveProviderSettings(configPath, providerName, baseURL, apiKey, apiKeyEnv, defaultModel string) error {
	cfg, err := loadConfigForSave(configPath)
	if err != nil {
		return err
	}

	name := strings.TrimSpace(providerName)
	baseURL = strings.TrimSpace(baseURL)
	apiKey = strings.TrimSpace(apiKey)
	apiKeyEnv = strings.TrimSpace(apiKeyEnv)
	defaultModel = strings.TrimSpace(defaultModel)

	switch strings.ToLower(name) {
	case "ollama":
		if baseURL != "" {
			cfg.Provider.Ollama.Host = baseURL
		}
		cfg.Provider.Ollama.DefaultModel = defaultModel
	case "copilot":
		if apiKeyEnv != "" {
			cfg.Provider.Copilot.OAuthTokenEnv = apiKeyEnv
		}
		cfg.Provider.Copilot.DefaultModel = defaultModel
	default:
		if gp := gatewayConfigPtr(&cfg, name); gp != nil {
			if baseURL != "" {
				gp.BaseURL = baseURL
			}
			gp.APIKey = apiKey
			gp.APIKeyEnv = apiKeyEnv
			gp.DefaultModel = defaultModel
		} else {
			if cfg.Provider.Custom == nil {
				cfg.Provider.Custom = make(map[string]GatewayConfig)
			}
			g := cfg.Provider.Custom[name]
			if baseURL != "" {
				g.BaseURL = baseURL
			}
			g.APIKey = apiKey
			g.APIKeyEnv = apiKeyEnv
			g.DefaultModel = defaultModel
			cfg.Provider.Custom[name] = g
		}
	}

	return saveConfigForPath(cfg, configPath)
}
