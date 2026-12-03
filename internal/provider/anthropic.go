package provider

import (
	"bufio"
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

type AnthropicProvider struct {
	mu     sync.RWMutex
	name   string
	cfg    config.GatewayConfig
	client *http.Client
}

func NewAnthropicProvider(cfg config.GatewayConfig) *AnthropicProvider {
	baseTransport := &http.Transport{
		DialContext:         (&net.Dialer{Timeout: 30 * time.Second}).DialContext,
		TLSHandshakeTimeout: 15 * time.Second,
	}
	return &AnthropicProvider{
		name: "anthropic",
		cfg:  cfg,
		client: &http.Client{
			Transport: NewRetryTransport(baseTransport),
			// Ceiling so a stalled gateway can't hold a turn forever.
			Timeout: 10 * time.Minute,
		},
	}
}

func (p *AnthropicProvider) Name() string {
	return p.name
}

func (p *AnthropicProvider) snapshotCfg() config.GatewayConfig {
	p.mu.RLock()
	defer p.mu.RUnlock()
	return p.cfg
}

func (p *AnthropicProvider) DefaultModel() string {
	if m := strings.TrimSpace(p.snapshotCfg().DefaultModel); m != "" {
		return m
	}
	return "claude-sonnet-4-20250514"
}

func (p *AnthropicProvider) IsConfigured() bool {
	return p.getAPIKey() != ""
}

func (p *AnthropicProvider) StatusDetail() string {
	if p.getAPIKey() != "" {
		return "API key set"
	}
	if env := p.snapshotCfg().APIKeyEnv; env != "" {
		return "set " + env
	}
	return "missing API key"
}

// CurrentSettings returns a thread-safe snapshot of editable Anthropic fields.
func (p *AnthropicProvider) CurrentSettings() ProviderSettings {
	cfg := p.snapshotCfg()
	return ProviderSettings{
		BaseURL:      strings.TrimSpace(cfg.BaseURL),
		APIKey:       cfg.APIKey,
		APIKeyEnv:    strings.TrimSpace(cfg.APIKeyEnv),
		DefaultModel: strings.TrimSpace(cfg.DefaultModel),
		NeedsAPIKey:  true,
		HasBaseURL:   true,
	}
}

// ApplySettings validates and applies live Anthropic configuration updates.
func (p *AnthropicProvider) ApplySettings(s ProviderSettings) error {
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

func (p *AnthropicProvider) getAPIKey() string {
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

func (p *AnthropicProvider) Models(ctx context.Context) ([]string, error) {
	return []string{
		"claude-sonnet-4-20250514",
		"claude-opus-4-20250514",
		"claude-3-5-sonnet-20241022",
		"claude-3-5-haiku-20241022",
		"claude-3-opus-20240229",
	}, nil
}

type anthropicRequest struct {
	Model     string             `json:"model"`
	MaxTokens int                `json:"max_tokens"`
	System    string             `json:"system,omitempty"`
	Messages  []anthropicMessage `json:"messages"`
	Tools     []anthropicTool    `json:"tools,omitempty"`
	Stream    bool               `json:"stream"`
}

type anthropicMessage struct {
	Role    string          `json:"role"`
	Content json.RawMessage `json:"content"`
}

type anthropicContentBlock struct {
	Type      string          `json:"type"`
	Text      string          `json:"text,omitempty"`
	ID        string          `json:"id,omitempty"`
	Name      string          `json:"name,omitempty"`
	Input     json.RawMessage `json:"input,omitempty"`
	ToolUseID string          `json:"tool_use_id,omitempty"`
	Content   string          `json:"content,omitempty"`
}

type anthropicTool struct {
	Name        string          `json:"name"`
	Description string          `json:"description"`
	InputSchema json.RawMessage `json:"input_schema"`
}

type anthropicStreamEvent struct {
	Type         string          `json:"type"`
	Index        int             `json:"index,omitempty"`
	Delta        json.RawMessage `json:"delta,omitempty"`
	ContentBlock *struct {
		Type string `json:"type"`
		ID   string `json:"id,omitempty"`
		Name string `json:"name,omitempty"`
	} `json:"content_block,omitempty"`
	// Message is message_start's payload; only its usage is consumed here.
	Message *struct {
		Usage *anthropicUsage `json:"usage"`
	} `json:"message,omitempty"`
	// Usage is message_delta's cumulative output count.
	Usage *anthropicUsage `json:"usage,omitempty"`
	// Error is the in-band {"type":"error","error":{...}} payload.
	Error *struct {
		Type    string `json:"type"`
		Message string `json:"message"`
	} `json:"error"`
}

// anthropicUsage is Anthropic's usage object. message_start reports input_tokens
// once; message_delta reports the running output_tokens total, so the parser
// treats the two as cumulative rather than additive.
type anthropicUsage struct {
	InputTokens  int `json:"input_tokens"`
	OutputTokens int `json:"output_tokens"`
}

type anthropicDelta struct {
	Type        string `json:"type"`
	Text        string `json:"text,omitempty"`
	PartialJSON string `json:"partial_json,omitempty"`
}

// Caps max_tokens per model; claude-3-opus rejects >4096 with "Invalid max_tokens".
func maxTokensForModel(model string) int {
	if strings.HasPrefix(model, "claude-3-opus") {
		return 4096
	}
	return 8192
}

func (p *AnthropicProvider) Stream(ctx context.Context, model string, history []Message, tools []ToolSpec) (<-chan StreamChunk, error) {
	baseURL := strings.TrimRight(p.snapshotCfg().BaseURL, "/")
	url := baseURL + "/messages"

	var systemPrompt string
	var convMessages []Message
	for _, msg := range history {
		if msg.Role == "system" {
			systemPrompt = msg.Content
		} else {
			convMessages = append(convMessages, msg)
		}
	}

	anthropicMsgs := make([]anthropicMessage, 0, len(convMessages))
	for _, msg := range convMessages {
		switch msg.Role {
		case "user":
			if strings.TrimSpace(msg.Content) == "" {
				// Empty user turns marshal as "content":"" which the API rejects.
				continue
			}
			content, _ := json.Marshal(msg.Content)
			anthropicMsgs = append(anthropicMsgs, anthropicMessage{
				Role:    "user",
				Content: content,
			})

		case "assistant":
			blocks := []anthropicContentBlock{}
			if msg.Content != "" {
				blocks = append(blocks, anthropicContentBlock{
					Type: "text",
					Text: msg.Content,
				})
			}
			for _, tc := range msg.ToolCalls {
				blocks = append(blocks, anthropicContentBlock{
					Type:  "tool_use",
					ID:    tc.ID,
					Name:  tc.Name,
					Input: tc.Args,
				})
			}
			if len(blocks) == 0 {
				// Empty assistant turns marshal as "content":[] which the API rejects; drop to keep history sendable.
				continue
			}
			content, _ := json.Marshal(blocks)
			anthropicMsgs = append(anthropicMsgs, anthropicMessage{
				Role:    "assistant",
				Content: content,
			})

		case "tool":
			if strings.TrimSpace(msg.Content) == "" {
				// Empty tool_result blocks are rejected; drop to keep history sendable.
				continue
			}
			blocks := []anthropicContentBlock{{
				Type:      "tool_result",
				ToolUseID: msg.ToolCallID,
				Content:   msg.Content,
			}}
			content, _ := json.Marshal(blocks)
			anthropicMsgs = append(anthropicMsgs, anthropicMessage{
				Role:    "user",
				Content: content,
			})
		}
	}

	reqBody := anthropicRequest{
		Model:     model,
		MaxTokens: maxTokensForModel(model),
		System:    systemPrompt,
		Messages:  anthropicMsgs,
		Stream:    true,
	}

	if len(tools) > 0 {
		anthropicTools := make([]anthropicTool, 0, len(tools))
		for _, ts := range tools {
			anthropicTools = append(anthropicTools, anthropicTool{
				Name:        ts.Name,
				Description: ts.Description,
				InputSchema: validOrDefaultToolSchema(ts.Parameters),
			})
		}
		reqBody.Tools = anthropicTools
	}

	bodyBytes, err := json.Marshal(reqBody)
	if err != nil {
		return nil, fmt.Errorf("failed to marshal anthropic request body: %w", err)
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodPost, url, bytes.NewReader(bodyBytes))
	if err != nil {
		return nil, fmt.Errorf("failed to create anthropic stream request: %w", err)
	}

	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("anthropic-version", "2023-06-01")
	if apiKey := p.getAPIKey(); apiKey != "" {
		req.Header.Set("x-api-key", apiKey)
	}

	resp, err := p.client.Do(req)
	if err != nil {
		return nil, fmt.Errorf("provider %q unreachable at %s: %w", p.name, baseURL, err)
	}

	if resp.StatusCode != http.StatusOK {
		body, _ := io.ReadAll(resp.Body)
		resp.Body.Close()
		return nil, fmt.Errorf("provider %q returned status %d: %s", p.name, resp.StatusCode, string(body))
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

		scanner := bufio.NewScanner(resp.Body)
		// Match OpenAI path's cap; large tool args otherwise abort with "token too long".
		scanner.Buffer(make([]byte, 0, 64*1024), 8*1024*1024)

		type pendingToolCall struct {
			id   string
			name string
			args strings.Builder
		}
		pendingTools := make(map[int]*pendingToolCall)
		var stopReason string

		// Usage is cumulative across the stream: message_start carries the
		// prompt count, message_delta the running completion count.
		var reported Usage
		lastSent := Usage{}
		emitUsage := func() {
			if reported.PromptTokens == 0 && reported.CompletionTokens == 0 {
				return
			}
			if reported == lastSent {
				return
			}
			lastSent = reported
			emitChunk(ctx, ch, StreamChunk{Usage: &Usage{
				PromptTokens:     reported.PromptTokens,
				CompletionTokens: reported.CompletionTokens,
			}})
		}

		for scanner.Scan() {
			line := strings.TrimSpace(scanner.Text())
			if line == "" || strings.HasPrefix(line, ":") {
				continue
			}
			if !strings.HasPrefix(line, "data:") {
				continue
			}

			data := strings.TrimSpace(strings.TrimPrefix(line, "data:"))
			if data == "" {
				continue
			}

			var event anthropicStreamEvent
			if err := json.Unmarshal([]byte(data), &event); err != nil {
				continue
			}

			switch event.Type {
			case "message_start":
				if event.Message != nil && event.Message.Usage != nil {
					reported.PromptTokens = event.Message.Usage.InputTokens
					reported.CompletionTokens = event.Message.Usage.OutputTokens
					emitUsage()
				}

			case "content_block_start":
				if event.ContentBlock != nil && event.ContentBlock.Type == "tool_use" {
					pendingTools[event.Index] = &pendingToolCall{
						id:   event.ContentBlock.ID,
						name: event.ContentBlock.Name,
					}
					// Announce the call as soon as its identity is known; the
					// arguments stream in input_json_delta fragments.
					if !emitChunk(ctx, ch, StreamChunk{ToolCallDelta: &ToolCallDelta{
						Index: event.Index,
						ID:    event.ContentBlock.ID,
						Name:  event.ContentBlock.Name,
					}}) {
						return
					}
				}

			case "content_block_delta":
				var delta anthropicDelta
				if err := json.Unmarshal(event.Delta, &delta); err != nil {
					continue
				}

				switch delta.Type {
				case "text_delta":
					if delta.Text != "" {
						if !emitChunk(ctx, ch, StreamChunk{Delta: delta.Text}) {
							return
						}
					}
				case "input_json_delta":
					if pt, ok := pendingTools[event.Index]; ok {
						pt.args.WriteString(delta.PartialJSON)
						if delta.PartialJSON != "" {
							if !emitChunk(ctx, ch, StreamChunk{ToolCallDelta: &ToolCallDelta{
								Index:     event.Index,
								ID:        pt.id,
								Name:      pt.name,
								ArgsDelta: delta.PartialJSON,
							}}) {
								return
							}
						}
					}
				}

			case "content_block_stop":
				if pt, ok := pendingTools[event.Index]; ok {
					argsStr := pt.args.String()
					if strings.TrimSpace(argsStr) == "" {
						argsStr = "{}"
					}
					if !emitChunk(ctx, ch, StreamChunk{
						ToolCalls: []ToolCall{{
							ID:   pt.id,
							Name: pt.name,
							Args: json.RawMessage(argsStr),
						}},
					}) {
						return
					}
					delete(pendingTools, event.Index)
				}

			case "message_delta":
				// stop_reason travels here, before message_stop.
				var delta struct {
					StopReason string `json:"stop_reason"`
				}
				if err := json.Unmarshal(event.Delta, &delta); err == nil && delta.StopReason != "" {
					stopReason = delta.StopReason
				}
				// message_delta's usage is the cumulative output count; input
				// tokens are only repeated by some gateways, so keep the
				// message_start value when they are omitted.
				if event.Usage != nil {
					if event.Usage.InputTokens > 0 {
						reported.PromptTokens = event.Usage.InputTokens
					}
					if event.Usage.OutputTokens > 0 {
						reported.CompletionTokens = event.Usage.OutputTokens
					}
					emitUsage()
				}

			case "message_stop":
				// Truncation ("max_tokens") is a normal terminal finish, not an
				// error: the loop owns the user-facing warning and must keep the
				// text already streamed. A block cut off mid-json never reached
				// content_block_stop, so its arguments are never emitted.
				emitUsage()
				emitChunk(ctx, ch, StreamChunk{Done: true, FinishReason: stopReason})
				return

			case "error":
				msg := ""
				if event.Error != nil {
					msg = strings.TrimSpace(event.Error.Type + ": " + event.Error.Message)
				}
				if msg == "" || msg == ":" {
					msg = string(event.Delta)
				}
				emitChunk(ctx, ch, StreamChunk{
					Err:  fmt.Errorf("anthropic stream error: %s", msg),
					Done: true,
				})
				return
			}
		}

		if err := scanner.Err(); err != nil {
			emitChunk(ctx, ch, StreamChunk{Err: fmt.Errorf("error reading stream from anthropic: %w", err), Done: true})
		}
	}()

	return ch, nil
}
