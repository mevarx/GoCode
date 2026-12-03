package provider

import (
	"fmt"
	"sort"
	"strings"
	"sync"
)

// defaultContextWindow is the budget assumed for a model family the registry
// does not know. It is deliberately conservative: under-estimating a window is
// recoverable (compaction runs earlier), over-estimating loses a request to a
// provider-side context error.
const defaultContextWindow = 65536

// defaultContextWindows maps model-family prefixes to their context windows in
// tokens. Matching is longest-prefix and case-insensitive, so more specific
// registrations (and newer variants) can be added with RegisterContextWindow.
var defaultContextWindows = map[string]int{
	"gpt-4o":   128000,
	"gpt-4.1":  128000,
	"o1":       200000,
	"o3":       200000,
	"claude":   200000,
	"gemini":   1000000,
	"deepseek": 128000,
	"qwen":     128000,
	"kimi":     128000,
	"llama":    131072,
}

// ProviderStatus summarizes a registered provider's local readiness and default model.
type ProviderStatus struct {
	Name         string
	DefaultModel string
	Configured   bool
	StatusDetail string
	Active       bool
}

type Registry struct {
	mu        sync.RWMutex
	providers map[string]Provider
	active    string
	// contextWindows holds per-model or per-family overrides registered by the
	// caller. They are consulted together with defaultContextWindows.
	contextWindows map[string]int
}

func NewRegistry() *Registry {
	return &Registry{
		providers:      make(map[string]Provider),
		contextWindows: make(map[string]int),
	}
}

func (r *Registry) Register(p Provider) {
	r.mu.Lock()
	defer r.mu.Unlock()
	name := p.Name()
	r.providers[name] = p
	if r.active == "" {
		r.active = name
	}
}

// ClearActive unsets the active provider without unregistering providers so the
// user can choose one interactively inside the UI.
func (r *Registry) ClearActive() {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.active = ""
}

func (r *Registry) Switch(name string) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	if _, ok := r.providers[name]; !ok {
		available := make([]string, 0, len(r.providers))
		for k := range r.providers {
			available = append(available, k)
		}
		sort.Strings(available)
		return fmt.Errorf("unknown provider %q, available: %v", name, available)
	}
	r.active = name
	return nil
}

func (r *Registry) Active() (Provider, error) {
	r.mu.RLock()
	defer r.mu.RUnlock()
	p, ok := r.providers[r.active]
	if !ok {
		return nil, fmt.Errorf("no active provider configured (active=%q, registered=%d)", r.active, len(r.providers))
	}
	return p, nil
}

func (r *Registry) ActiveName() string {
	r.mu.RLock()
	defer r.mu.RUnlock()
	return r.active
}

func (r *Registry) Get(name string) Provider {
	r.mu.RLock()
	defer r.mu.RUnlock()
	return r.providers[name]
}

func (r *Registry) List() []string {
	r.mu.RLock()
	defer r.mu.RUnlock()
	names := make([]string, 0, len(r.providers))
	for k := range r.providers {
		names = append(names, k)
	}
	return names
}

// DefaultModelFor returns the local configured default model for name, if any.
func (r *Registry) DefaultModelFor(name string) string {
	p := r.Get(name)
	if p == nil {
		return ""
	}
	if meta, ok := p.(ProviderMeta); ok {
		return meta.DefaultModel()
	}
	return ""
}

// IsConfigured reports whether provider name has local credentials or daemon config.
func (r *Registry) IsConfigured(name string) bool {
	p := r.Get(name)
	if p == nil {
		return false
	}
	if meta, ok := p.(ProviderMeta); ok {
		return meta.IsConfigured()
	}
	return true
}

// Statuses returns every registered provider ordered active-first, then
// ready/configured alphabetically, then unconfigured alphabetically.
func (r *Registry) Statuses() []ProviderStatus {
	r.mu.RLock()
	active := r.active
	out := make([]ProviderStatus, 0, len(r.providers))
	for name, p := range r.providers {
		st := ProviderStatus{
			Name:       name,
			Configured: true,
			Active:     name == active,
		}
		if meta, ok := p.(ProviderMeta); ok {
			st.DefaultModel = meta.DefaultModel()
			st.Configured = meta.IsConfigured()
			st.StatusDetail = meta.StatusDetail()
		}
		out = append(out, st)
	}
	r.mu.RUnlock()

	sort.Slice(out, func(i, j int) bool {
		if out[i].Active != out[j].Active {
			return out[i].Active
		}
		if out[i].Configured != out[j].Configured {
			return out[i].Configured
		}
		return out[i].Name < out[j].Name
	})
	return out
}

// RegisterContextWindow records the context window of a model or model family.
// The model is matched as a case-insensitive prefix, so registering "gpt-4o"
// also covers "gpt-4o-mini". A non-positive token count or empty prefix is
// ignored.
func (r *Registry) RegisterContextWindow(model string, tokens int) {
	model = strings.ToLower(strings.TrimSpace(model))
	if model == "" || tokens <= 0 {
		return
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.contextWindows == nil {
		r.contextWindows = make(map[string]int)
	}
	r.contextWindows[model] = tokens
}

// ContextWindow returns the context window for model in tokens. Registered
// prefixes win over built-in family defaults when they match at least as much
// text, so an explicit registration can always override a default. An unknown
// model falls back to defaultContextWindow.
func (r *Registry) ContextWindow(model string) int {
	key := strings.ToLower(strings.TrimSpace(model))

	bestLen := 0
	best := 0
	for prefix, tokens := range defaultContextWindows {
		if strings.HasPrefix(key, prefix) && len(prefix) > bestLen {
			bestLen = len(prefix)
			best = tokens
		}
	}

	r.mu.RLock()
	for prefix, tokens := range r.contextWindows {
		// A registered entry with the same prefix replaces the default.
		if strings.HasPrefix(key, prefix) && len(prefix) >= bestLen {
			bestLen = len(prefix)
			best = tokens
		}
	}
	r.mu.RUnlock()

	if best <= 0 {
		return defaultContextWindow
	}
	return best
}
