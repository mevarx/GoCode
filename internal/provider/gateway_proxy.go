package provider

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"strings"
	"sync"
	"time"

	"github.com/mevarx/Perrin/internal/config"
)

// maxGatewayErrorBodyBytes caps the non-200 body echoed into an error string so a
// huge error page cannot exhaust memory or flood the logs.
const maxGatewayErrorBodyBytes = 16 << 10

type GatewayProxyProvider struct {
	mu     sync.RWMutex
	name   string
	cfg    config.GatewayConfig
	client *http.Client
	// streamUsage asks an OpenAI-compatible gateway to include token usage on
	// the final stream chunk. It is opt-in because gateways that reject
	// unknown body fields would otherwise fail the whole request.
	streamUsage bool
}

func NewGatewayProxyProvider(name string, cfg config.GatewayConfig) *GatewayProxyProvider {
	baseTransport := &http.Transport{
		DialContext:         (&net.Dialer{Timeout: 30 * time.Second}).DialContext,
		TLSHandshakeTimeout: 15 * time.Second,
	}
	return &GatewayProxyProvider{
		name: name,
		cfg:  cfg,
		client: &http.Client{
			Transport: NewRetryTransport(baseTransport),
			// Ceiling so a stalled gateway can't hold a turn forever.
			Timeout: 10 * time.Minute,
		},
	}
}

func (p *GatewayProxyProvider) Name() string {
	return p.name
}

func (p *GatewayProxyProvider) snapshotCfg() config.GatewayConfig {
	p.mu.RLock()
	defer p.mu.RUnlock()
	return p.cfg
}

func (p *GatewayProxyProvider) DefaultModel() string {
	return strings.TrimSpace(p.snapshotCfg().DefaultModel)
}

func (p *GatewayProxyProvider) IsConfigured() bool {
	return p.getAPIKey() != "" || p.name == "omniroute"
}

func (p *GatewayProxyProvider) StatusDetail() string {
	if p.getAPIKey() != "" {
		return "API key set"
	}
	if p.name == "omniroute" {
		return "local gateway"
	}
	if env := p.snapshotCfg().APIKeyEnv; env != "" {
		return "set " + env
	}
	return "missing API key"
}

// CurrentSettings returns a thread-safe snapshot of editable gateway fields.
func (p *GatewayProxyProvider) CurrentSettings() ProviderSettings {
	cfg := p.snapshotCfg()
	return ProviderSettings{
		BaseURL:      strings.TrimSpace(cfg.BaseURL),
		APIKey:       cfg.APIKey,
		APIKeyEnv:    strings.TrimSpace(cfg.APIKeyEnv),
		DefaultModel: strings.TrimSpace(cfg.DefaultModel),
		NeedsAPIKey:  p.name != "omniroute",
		HasBaseURL:   true,
	}
}

// ApplySettings validates and applies live gateway configuration updates.
func (p *GatewayProxyProvider) ApplySettings(s ProviderSettings) error {
	baseURL := strings.TrimSpace(s.BaseURL)
	if baseURL != "" {
		valid, err := validateGatewayBaseURL(baseURL)
		if err != nil {
			return err
		}
		baseURL = valid
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	if baseURL != "" {
		p.cfg.BaseURL = baseURL
	}
	p.cfg.APIKey = strings.TrimSpace(s.APIKey)
	p.cfg.APIKeyEnv = strings.TrimSpace(s.APIKeyEnv)
	p.cfg.DefaultModel = strings.TrimSpace(s.DefaultModel)
	return nil
}

// WithStreamUsage turns on stream_options.include_usage for this provider.
// Parsing usage needs no switch; only the request opt-in does.
func (p *GatewayProxyProvider) WithStreamUsage(enabled bool) *GatewayProxyProvider {
	p.streamUsage = enabled
	return p
}

func (p *GatewayProxyProvider) getAPIKey() string {
	cfg := p.snapshotCfg()
	if cfg.APIKey != "" {
		return cfg.APIKey
	}
	if cfg.APIKeyEnv != "" {
		if key := os.Getenv(cfg.APIKeyEnv); key != "" {
			return key
		}
	}
	return ""
}

func (p *GatewayProxyProvider) setCustomHeaders(req *http.Request) {
	if apiKey := p.getAPIKey(); apiKey != "" {
		req.Header.Set("Authorization", "Bearer "+apiKey)
	}
	if p.name == "openrouter" {
		req.Header.Set("HTTP-Referer", "https://github.com/mevarx/Perrin")
		req.Header.Set("X-Title", "Perrin")
	}
}

func (p *GatewayProxyProvider) Models(ctx context.Context) ([]string, error) {
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()

	baseURL := strings.TrimRight(p.snapshotCfg().BaseURL, "/")
	url := baseURL + "/models"
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return nil, fmt.Errorf("failed to create request for %s: %w", p.name, err)
	}

	p.setCustomHeaders(req)

	resp, err := p.client.Do(req)
	if err != nil {
		return nil, fmt.Errorf("provider %q unreachable at %s: %w", p.name, baseURL, err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		body, _ := io.ReadAll(io.LimitReader(resp.Body, maxGatewayErrorBodyBytes))
		return nil, fmt.Errorf("gateway %q returned status %d: %s", p.name, resp.StatusCode, string(body))
	}

	var result struct {
		Data []struct {
			ID string `json:"id"`
		} `json:"data"`
	}

	if err := json.NewDecoder(resp.Body).Decode(&result); err != nil {
		return nil, fmt.Errorf("failed to decode models response from %s: %w", p.name, err)
	}

	models := make([]string, 0, len(result.Data))
	for _, m := range result.Data {
		if m.ID != "" {
			models = append(models, m.ID)
		}
	}

	return models, nil
}

type openAIMessage struct {
	Role       string           `json:"role"`
	Content    string           `json:"content,omitempty"`
	ToolCalls  []openAIToolCall `json:"tool_calls,omitempty"`
	ToolCallID string           `json:"tool_call_id,omitempty"`
	// ReasoningContent is replayed so MiniMax/DeepSeek keep the chain across tool-call round trips.
	ReasoningContent string `json:"reasoning_content,omitempty"`
}

type openAIToolCall struct {
	ID       string                 `json:"id"`
	Type     string                 `json:"type"`
	Function openAIToolCallFunction `json:"function"`
}

type openAIToolCallFunction struct {
	Name      string `json:"name"`
	Arguments string `json:"arguments"`
}

type openAIToolSpec struct {
	Type     string             `json:"type"`
	Function openAIToolFunction `json:"function"`
}

// openAIToolFunction is ToolSpec's wire shape; alias avoids a hand-synced parallel struct.
type openAIToolFunction ToolSpec

type openAIStreamChunk struct {
	// Error is the in-band {"error":{...}} payload some APIs pack into a 200 response.
	Error *struct {
		Message string `json:"message"`
		Type    string `json:"type"`
		Code    string `json:"code"`
	} `json:"error"`
	// Usage arrives on the final chunk when the caller opted in with
	// stream_options.include_usage (or when a gateway always reports it).
	Usage *struct {
		PromptTokens     int `json:"prompt_tokens"`
		CompletionTokens int `json:"completion_tokens"`
	} `json:"usage"`
	Choices []struct {
		Delta struct {
			Content string `json:"content"`
			// ReasoningContent is the DeepSeek-style thinking field (MiniMax, DeepSeek, Hermes).
			ReasoningContent string `json:"reasoning_content"`
			ToolCalls        []struct {
				Index    int    `json:"index"`
				ID       string `json:"id"`
				Type     string `json:"type"`
				Function struct {
					Name      string `json:"name"`
					Arguments string `json:"arguments"`
				} `json:"function"`
			} `json:"tool_calls"`
		} `json:"delta"`
		FinishReason string `json:"finish_reason"`
	} `json:"choices"`
}

func (p *GatewayProxyProvider) Stream(ctx context.Context, model string, history []Message, tools []ToolSpec) (<-chan StreamChunk, error) {
	return p.stream(ctx, model, history, tools, false)
}

func (p *GatewayProxyProvider) StreamFinal(ctx context.Context, model string, history []Message, tools []ToolSpec) (<-chan StreamChunk, error) {
	return p.stream(ctx, model, history, tools, true)
}

func (p *GatewayProxyProvider) stream(ctx context.Context, model string, history []Message, tools []ToolSpec, final bool) (<-chan StreamChunk, error) {
	baseURL := strings.TrimRight(p.snapshotCfg().BaseURL, "/")
	url := baseURL + "/chat/completions"

	payload := map[string]interface{}{
		"model":    model,
		"messages": buildOpenAIMessages(history),
		"stream":   true,
	}

	if len(tools) > 0 {
		payload["tools"] = buildOpenAITools(tools)
		if final {
			payload["tool_choice"] = "none"
		}
	}
	if final {
		payload["max_tokens"] = 96
	}

	if p.streamUsage {
		// OpenAI-compatible opt-in: without it most gateways omit usage from
		// the stream entirely. Sent only when configured, because strict
		// gateways reject unknown body fields.
		payload["stream_options"] = map[string]bool{"include_usage": true}
	}

	bodyBytes, err := json.Marshal(payload)
	if err != nil {
		return nil, fmt.Errorf("failed to marshal request body: %w", err)
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodPost, url, bytes.NewReader(bodyBytes))
	if err != nil {
		return nil, fmt.Errorf("failed to create stream request: %w", err)
	}

	req.Header.Set("Content-Type", "application/json")
	p.setCustomHeaders(req)

	resp, err := p.client.Do(req)
	if err != nil {
		return nil, fmt.Errorf("provider %q unreachable at %s: %w", p.name, baseURL, err)
	}

	if resp.StatusCode != http.StatusOK {
		body, _ := io.ReadAll(io.LimitReader(resp.Body, maxGatewayErrorBodyBytes))
		resp.Body.Close()
		return nil, fmt.Errorf("gateway %q returned status %d: %s", p.name, resp.StatusCode, string(body))
	}

	if check := checkEventStreamContentType(resp, p.name); check != nil {
		return nil, check
	}

	ch := make(chan StreamChunk, 64)
	quota := parseQuotaHeaders(resp.Header)

	go func() {
		defer resp.Body.Close()
		defer close(ch)
		if quota != nil {
			emitChunk(ctx, ch, StreamChunk{Quota: quota})
		}
		streamOpenAISSE(ctx, resp.Body, ch, p.name)
	}()

	return ch, nil
}
