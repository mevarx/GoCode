package provider

import (
	"context"
	"encoding/json"
	"fmt"
	"net/url"
	"strings"
	"time"
)

type Message struct {
	Role       string     `json:"role"`
	Content    string     `json:"content"`
	ToolCalls  []ToolCall `json:"tool_calls,omitempty"`
	ToolCallID string     `json:"tool_call_id,omitempty"`
	// ReasoningContent must be replayed into history; MiniMax/DeepSeek require the full chain across tool-call turns.
	ReasoningContent string `json:"reasoning_content,omitempty"`
}

type ToolCall struct {
	ID   string          `json:"id"`
	Name string          `json:"name"`
	Args json.RawMessage `json:"args"`
}

// Usage reports the token counts a provider attributes to one request. It is
// advisory: a provider that reports nothing leaves StreamChunk.Usage nil, and a
// provider that reports only one side leaves the other at zero.
type Usage struct {
	PromptTokens     int
	CompletionTokens int
}

// Quota reports remaining rate-limit/quota budgets from provider HTTP response
// headers when a provider exposes them (OpenAI-compatible, Groq, Cerebras,
// OpenRouter, Anthropic). Zero fields mean unreported.
type Quota struct {
	RemainingTokens   int
	LimitTokens       int
	RemainingRequests int
	LimitRequests     int
	Reset             string
}

// ToolCallDelta is one streamed fragment of a tool call. Index identifies the
// call inside the assistant message; ID and Name are best-effort, because some
// dialects deliver them on a later fragment (a consumer must handle empties).
// ArgsDelta is the raw JSON fragment to append to the call's argument buffer.
type ToolCallDelta struct {
	Index     int
	ID        string
	Name      string
	ArgsDelta string
}

type StreamChunk struct {
	Delta string
	// Reasoning streams separately and is replayed next turn; MiniMax/DeepSeek require the full chain.
	Reasoning string
	ToolCalls []ToolCall
	// ToolCallDelta, when non-nil, carries one fragment of a tool call as it
	// streams. ToolCalls still arrives complete for compatibility: a consumer
	// that ignores deltas sees exactly the behaviour it saw before.
	ToolCallDelta *ToolCallDelta
	Done          bool
	Err           error
	// FinishReason is the provider stop reason; empty if unreported. "length"/"max_tokens" means truncated.
	FinishReason string
	// Usage, when non-nil, carries provider-reported token counts. Parsing is
	// always on; a provider that never reports usage leaves it nil and the
	// agent loop falls back to its local estimate.
	Usage *Usage
	// Quota, when non-nil, carries rate-limit/quota remaining budgets parsed
	// from the response headers.
	Quota *Quota
}

type ToolSpec struct {
	Name        string          `json:"name"`
	Description string          `json:"description"`
	Parameters  json.RawMessage `json:"parameters"`
}

type Provider interface {
	Name() string
	Models(ctx context.Context) ([]string, error)
	Stream(ctx context.Context, model string, history []Message, tools []ToolSpec) (<-chan StreamChunk, error)
}

// FinalResponseStreamer lets providers request a short answer with tool execution
// disabled while retaining the same advertised schemas for prompt caching.
type FinalResponseStreamer interface {
	StreamFinal(context.Context, string, []Message, []ToolSpec) (<-chan StreamChunk, error)
}

// ProviderMeta exposes local configuration metadata synchronously with zero network I/O.
type ProviderMeta interface {
	DefaultModel() string
	IsConfigured() bool
	StatusDetail() string
}

// ProviderSettings describes editable runtime settings for a provider so the TUI
// popup can configure endpoints, keys, env vars, and default models without CLI flags.
type ProviderSettings struct {
	BaseURL      string
	APIKey       string
	APIKeyEnv    string
	DefaultModel string
	NeedsAPIKey  bool
	HasBaseURL   bool
	IsCopilot    bool
}

// ConfigurableProvider lets the TUI inspect and update provider credentials,
// endpoints, and default models live in-session.
type ConfigurableProvider interface {
	CurrentSettings() ProviderSettings
	ApplySettings(s ProviderSettings) error
}

func validateGatewayBaseURL(raw string) (string, error) {
	trimmed := strings.TrimRight(strings.TrimSpace(raw), "/")
	if trimmed == "" {
		return "", fmt.Errorf("base URL cannot be empty")
	}
	u, err := url.Parse(trimmed)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		return "", fmt.Errorf("base URL %q must be a valid http(s) URL", raw)
	}
	return trimmed, nil
}

// PingResult summarizes a live connectivity and model-discovery probe.
type PingResult struct {
	OK      bool
	Latency time.Duration
	Models  []string
	Err     error
}

// PingProvider checks whether p is configured and reachable via a bounded 5s
// live model-list request, returning measured latency and discovered models.
func PingProvider(ctx context.Context, p Provider) PingResult {
	if p == nil {
		return PingResult{Err: fmt.Errorf("no provider selected")}
	}
	if meta, ok := p.(ProviderMeta); ok && !meta.IsConfigured() {
		return PingResult{
			Err: fmt.Errorf("provider %q is not configured (%s)", p.Name(), meta.StatusDetail()),
		}
	}
	pctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	start := time.Now()
	models, err := p.Models(pctx)
	elapsed := time.Since(start)
	if err != nil {
		return PingResult{
			Latency: elapsed,
			Err:     err,
		}
	}
	return PingResult{
		OK:      true,
		Latency: elapsed,
		Models:  models,
	}
}
