package provider

import (
	"context"
	"errors"
	"sync"
	"testing"
)

func TestContextWindowDefaults(t *testing.T) {
	r := NewRegistry()

	cases := []struct {
		model string
		want  int
	}{
		{"gpt-4o-mini", 128000},
		{"gpt-4.1-2025-04-14", 128000},
		{"o1-preview", 200000},
		{"o3-mini", 200000},
		{"claude-sonnet-4-20250514", 200000},
		{"CLAUDE-OPUS-4", 200000},
		{"gemini-2.5-pro", 1000000},
		{"deepseek-chat", 128000},
		{"qwen-max", 128000},
		{"kimi-k2", 128000},
		{"llama-3.3-70b", 131072},
		{"some-unknown-model", defaultContextWindow},
		{"", defaultContextWindow},
	}

	for _, tc := range cases {
		if got := r.ContextWindow(tc.model); got != tc.want {
			t.Errorf("ContextWindow(%q) = %d, want %d", tc.model, got, tc.want)
		}
	}
}

func TestContextWindowLongestPrefixWins(t *testing.T) {
	r := NewRegistry()
	r.RegisterContextWindow("gpt-4o-mini", 64000)
	r.RegisterContextWindow("Gpt-4o-mini-2024", 32000)

	if got := r.ContextWindow("gpt-4o-mini-2024-07-18"); got != 32000 {
		t.Errorf("longest registered prefix should win, got %d", got)
	}
	if got := r.ContextWindow("gpt-4o-mini"); got != 64000 {
		t.Errorf("model-specific registration should beat the family default, got %d", got)
	}
	if got := r.ContextWindow("gpt-4o"); got != 128000 {
		t.Errorf("unrelated model must keep the family default, got %d", got)
	}
}

func TestRegisterContextWindowRejectsInvalid(t *testing.T) {
	r := NewRegistry()
	r.RegisterContextWindow("", 1000)
	r.RegisterContextWindow("m", 0)
	r.RegisterContextWindow("m", -1)

	if got := r.ContextWindow("m"); got != defaultContextWindow {
		t.Errorf("invalid registrations must be ignored, got %d", got)
	}
}

type mockMetaProvider struct {
	name         string
	defaultModel string
	configured   bool
	detail       string
	models       []string
	modelsErr    error
}

func (m *mockMetaProvider) Name() string { return m.name }
func (m *mockMetaProvider) Models(context.Context) ([]string, error) {
	if m.modelsErr != nil {
		return nil, m.modelsErr
	}
	return append([]string(nil), m.models...), nil
}
func (m *mockMetaProvider) Stream(context.Context, string, []Message, []ToolSpec) (<-chan StreamChunk, error) {
	ch := make(chan StreamChunk)
	close(ch)
	return ch, nil
}
func (m *mockMetaProvider) DefaultModel() string { return m.defaultModel }
func (m *mockMetaProvider) IsConfigured() bool   { return m.configured }
func (m *mockMetaProvider) StatusDetail() string { return m.detail }

func TestProviderMetaPingAndConcurrentRegistry(t *testing.T) {
	r := NewRegistry()
	live := &mockMetaProvider{
		name:         "zeta",
		defaultModel: "zeta-pro",
		configured:   true,
		detail:       "ready",
		models:       []string{"zeta-pro", "zeta-fast"},
	}
	offline := &mockMetaProvider{
		name:         "alpha",
		defaultModel: "alpha-1",
		configured:   false,
		detail:       "missing key",
		modelsErr:    errors.New("dial tcp: connection refused"),
	}
	r.Register(live)
	r.Register(offline)

	// Registration alone still sets first registered active; ClearActive enters unconfigured state.
	r.ClearActive()
	if got := r.ActiveName(); got != "" {
		t.Fatalf("after ClearActive ActiveName = %q, want empty", got)
	}
	if _, err := r.Active(); err == nil {
		t.Fatal("expected Active() error when no active provider is selected")
	}

	if err := r.Switch("zeta"); err != nil {
		t.Fatalf("Switch(zeta) failed: %v", err)
	}
	if got := r.DefaultModelFor("zeta"); got != "zeta-pro" {
		t.Fatalf("DefaultModelFor(zeta) = %q, want zeta-pro", got)
	}
	if !r.IsConfigured("zeta") || r.IsConfigured("alpha") {
		t.Fatalf("IsConfigured mismatch: zeta=%v alpha=%v", r.IsConfigured("zeta"), r.IsConfigured("alpha"))
	}

	statuses := r.Statuses()
	if len(statuses) != 2 || statuses[0].Name != "zeta" || !statuses[0].Active || statuses[1].Name != "alpha" || statuses[1].Active {
		t.Fatalf("unexpected sorted Statuses (active/configured first): %+v", statuses)
	}

	// PingProvider handles nil, offline error, and live success.
	if res := PingProvider(context.Background(), nil); res.OK || res.Err == nil {
		t.Fatalf("PingProvider(nil) should fail cleanly: %+v", res)
	}
	if res := PingProvider(context.Background(), offline); res.OK || res.Err == nil {
		t.Fatalf("PingProvider(offline) should fail: %+v", res)
	}
	okRes := PingProvider(context.Background(), live)
	if !okRes.OK || okRes.Err != nil || len(okRes.Models) != 2 || okRes.Latency < 0 {
		t.Fatalf("PingProvider(live) failed: %+v", okRes)
	}

	// Concurrent reads and switches should be race-free.
	var wg sync.WaitGroup
	for i := 0; i < 16; i++ {
		wg.Add(1)
		go func(id int) {
			defer wg.Done()
			for j := 0; j < 25; j++ {
				_ = r.List()
				_ = r.Statuses()
				_ = r.DefaultModelFor("zeta")
				_ = r.IsConfigured("alpha")
				_, _ = r.Active()
				if (id+j)%2 == 0 {
					_ = r.Switch("zeta")
				} else {
					_ = r.Switch("alpha")
				}
			}
		}(i)
	}
	wg.Wait()
}
