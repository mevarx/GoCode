package provider

import (
	"net/http"
	"testing"
)

func TestParseQuotaHeaders(t *testing.T) {
	t.Run("empty headers returns nil", func(t *testing.T) {
		if got := parseQuotaHeaders(http.Header{}); got != nil {
			t.Fatalf("got %+v, want nil", got)
		}
	})

	t.Run("openai-compatible headers", func(t *testing.T) {
		h := http.Header{}
		h.Set("x-ratelimit-remaining-tokens", "45000")
		h.Set("x-ratelimit-limit-tokens", "60000")
		h.Set("x-ratelimit-remaining-requests", "18")
		h.Set("x-ratelimit-limit-requests", "30")
		h.Set("x-ratelimit-reset-tokens", "12s")
		got := parseQuotaHeaders(h)
		if got == nil {
			t.Fatal("got nil, want parsed quota")
		}
		if got.RemainingTokens != 45000 || got.LimitTokens != 60000 ||
			got.RemainingRequests != 18 || got.LimitRequests != 30 || got.Reset != "12s" {
			t.Fatalf("unexpected quota: %+v", got)
		}
	})

	t.Run("anthropic headers", func(t *testing.T) {
		h := http.Header{}
		h.Set("anthropic-ratelimit-tokens-remaining", "80000")
		h.Set("anthropic-ratelimit-tokens-limit", "100000")
		h.Set("anthropic-ratelimit-requests-remaining", "95")
		h.Set("anthropic-ratelimit-requests-limit", "100")
		h.Set("anthropic-ratelimit-tokens-reset", "2026-12-02T15:00:00Z")
		got := parseQuotaHeaders(h)
		if got == nil {
			t.Fatal("got nil, want parsed quota")
		}
		if got.RemainingTokens != 80000 || got.LimitTokens != 100000 ||
			got.RemainingRequests != 95 || got.LimitRequests != 100 {
			t.Fatalf("unexpected quota: %+v", got)
		}
	})
}
