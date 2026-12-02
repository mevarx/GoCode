package provider

import (
	"net/http"
	"strconv"
	"strings"
)

// parseQuotaHeaders extracts provider rate-limit / quota remaining headers
// from an HTTP response. Returns nil if no quota headers are present.
func parseQuotaHeaders(h http.Header) *Quota {
	if h == nil {
		return nil
	}
	intHeader := func(keys ...string) (int, bool) {
		for _, k := range keys {
			if raw := strings.TrimSpace(h.Get(k)); raw != "" {
				if v, err := strconv.Atoi(raw); err == nil && v >= 0 {
					return v, true
				}
			}
		}
		return 0, false
	}
	strHeader := func(keys ...string) string {
		for _, k := range keys {
			if raw := strings.TrimSpace(h.Get(k)); raw != "" {
				return raw
			}
		}
		return ""
	}

	var q Quota
	var found bool
	if v, ok := intHeader("x-ratelimit-remaining-tokens", "anthropic-ratelimit-tokens-remaining"); ok {
		q.RemainingTokens = v
		found = true
	}
	if v, ok := intHeader("x-ratelimit-limit-tokens", "anthropic-ratelimit-tokens-limit"); ok {
		q.LimitTokens = v
		found = true
	}
	if v, ok := intHeader("x-ratelimit-remaining-requests", "anthropic-ratelimit-requests-remaining"); ok {
		q.RemainingRequests = v
		found = true
	}
	if v, ok := intHeader("x-ratelimit-limit-requests", "anthropic-ratelimit-requests-limit"); ok {
		q.LimitRequests = v
		found = true
	}
	q.Reset = strHeader("x-ratelimit-reset-tokens", "anthropic-ratelimit-tokens-reset", "x-ratelimit-reset-requests", "anthropic-ratelimit-requests-reset")

	if !found {
		return nil
	}
	return &q
}
