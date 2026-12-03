package agent

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/mevarx/GoCode/internal/provider"
	"github.com/mevarx/GoCode/internal/tools"
)

// OrchestrationConfig configures heterogeneous multi-provider orchestration:
// one model acts as the planning/delegating Orchestrator while child subagents
// can run concurrently on a separate provider/model (e.g., Anthropic Opus
// orchestrating DeepSeek worker subagents).
type OrchestrationConfig struct {
	Enabled              bool
	OrchestratorProvider string
	OrchestratorModel    string
	SubagentProvider     string
	SubagentModel        string
	MaxConcurrent        int
}

var subagentIDCounter atomic.Int64

func nextSubagentID(role string) string {
	n := subagentIDCounter.Add(1)
	slug := strings.Map(func(r rune) rune {
		switch {
		case r >= 'a' && r <= 'z', r >= '0' && r <= '9':
			return r
		case r >= 'A' && r <= 'Z':
			return r + ('a' - 'A')
		case r == '-' || r == '_':
			return '-'
		default:
			return -1
		}
	}, strings.TrimSpace(role))
	if slug == "" {
		slug = "worker"
	}
	if len(slug) > 16 {
		slug = slug[:16]
	}
	return fmt.Sprintf("sub_%d_%s", n, slug)
}

func orchestrationSystemAddendum(cfg OrchestrationConfig) string {
	subTarget := strings.TrimSpace(cfg.SubagentProvider)
	if cfg.SubagentModel != "" {
		if subTarget != "" {
			subTarget += "/" + cfg.SubagentModel
		} else {
			subTarget = cfg.SubagentModel
		}
	}
	if subTarget == "" {
		subTarget = "the configured subagent model"
	}
	return fmt.Sprintf(
		"## Multi-Agent Orchestration Mode\n"+
			"You are the **Orchestrator** coordinating specialized worker subagents running on %s.\n"+
			"- Use `delegate_subagent` to assign a focused task (read-only research or full edit/verify work) to a worker subagent.\n"+
			"- Use `delegate_parallel` to fan out independent sub-tasks across multiple worker subagents concurrently (up to %d workers at once).\n"+
			"- Break complex goals into crisp, self-contained sub-tasks with clear acceptance criteria, then synthesize and verify their outputs.",
		subTarget, max(1, cfg.MaxConcurrent),
	)
}

// SetOrchestration updates orchestration settings, registers or unregisters the
// delegation tools on ToolRegistry, and refreshes the system prompt.
func (a *AgentLoop) SetOrchestration(cfg OrchestrationConfig) {
	if cfg.MaxConcurrent <= 0 {
		cfg.MaxConcurrent = 3
	} else if cfg.MaxConcurrent > 6 {
		cfg.MaxConcurrent = 6
	}
	a.Orchestration = cfg
	if a.ToolRegistry != nil {
		a.ToolRegistry.Unregister("delegate_subagent")
		a.ToolRegistry.Unregister("delegate_parallel")
		if cfg.Enabled {
			_ = a.ToolRegistry.Register(&DelegateSubagentTool{Parent: a})
			_ = a.ToolRegistry.Register(&DelegateParallelTool{Parent: a})
		}
	}
	if a.Session != nil {
		a.EnsureSystemPrompt()
	}
}

type subagentRequest struct {
	Role     string `json:"role"`
	Task     string `json:"task"`
	Mode     string `json:"mode,omitempty"`
	Provider string `json:"provider,omitempty"`
	Model    string `json:"model,omitempty"`
}

// DelegateSubagentTool delegates a single scoped task to a worker subagent.
type DelegateSubagentTool struct {
	Parent *AgentLoop
}

func (t *DelegateSubagentTool) Spec() tools.ToolSpec {
	return tools.ToolSpec{
		Name:        "delegate_subagent",
		Description: "Delegate a scoped sub-task to an autonomous worker subagent (potentially on another provider/model) and return its report.",
		Parameters: json.RawMessage(`{
			"type": "object",
			"properties": {
				"role": {"type": "string", "description": "Short role name, e.g. researcher, implementer, reviewer"},
				"task": {"type": "string", "description": "Detailed task instructions and expected output"},
				"mode": {"type": "string", "enum": ["read_only", "full"], "description": "read_only restricts to inspection/search tools; full includes edit/shell tools"},
				"provider": {"type": "string", "description": "Optional provider override for this subagent"},
				"model": {"type": "string", "description": "Optional model override for this subagent"}
			},
			"required": ["role", "task"]
		}`),
	}
}

func (t *DelegateSubagentTool) RequiresApproval() bool { return false }

func (t *DelegateSubagentTool) Execute(ctx context.Context, args json.RawMessage) (tools.Result, error) {
	if t.Parent == nil {
		return tools.Result{Error: "orchestrator loop unavailable"}, nil
	}
	var req subagentRequest
	if err := json.Unmarshal(args, &req); err != nil {
		return tools.Result{Error: fmt.Sprintf("invalid arguments: %v", err)}, nil
	}
	out, err := t.Parent.runSubagent(ctx, req)
	if err != nil {
		return tools.Result{Error: err.Error()}, nil
	}
	return tools.Result{Output: out}, nil
}

// DelegateParallelTool fans out multiple independent subagent tasks concurrently.
type DelegateParallelTool struct {
	Parent *AgentLoop
}

func (t *DelegateParallelTool) Spec() tools.ToolSpec {
	return tools.ToolSpec{
		Name:        "delegate_parallel",
		Description: "Run multiple independent subagent tasks concurrently across the configured subagent provider and synthesize all reports.",
		Parameters: json.RawMessage(`{
			"type": "object",
			"properties": {
				"tasks": {
					"type": "array",
					"items": {
						"type": "object",
						"properties": {
							"role": {"type": "string"},
							"task": {"type": "string"},
							"mode": {"type": "string", "enum": ["read_only", "full"]},
							"provider": {"type": "string"},
							"model": {"type": "string"}
						},
						"required": ["role", "task"]
					}
				}
			},
			"required": ["tasks"]
		}`),
	}
}

func (t *DelegateParallelTool) RequiresApproval() bool { return false }

func (t *DelegateParallelTool) Execute(ctx context.Context, args json.RawMessage) (tools.Result, error) {
	if t.Parent == nil {
		return tools.Result{Error: "orchestrator loop unavailable"}, nil
	}
	var payload struct {
		Tasks []subagentRequest `json:"tasks"`
	}
	if err := json.Unmarshal(args, &payload); err != nil {
		return tools.Result{Error: fmt.Sprintf("invalid arguments: %v", err)}, nil
	}
	if len(payload.Tasks) == 0 {
		return tools.Result{Error: "tasks array must not be empty"}, nil
	}

	limit := max(1, t.Parent.Orchestration.MaxConcurrent)
	sem := make(chan struct{}, limit)
	results := make([]string, len(payload.Tasks))
	var wg sync.WaitGroup

	for i, req := range payload.Tasks {
		wg.Add(1)
		go func(idx int, r subagentRequest) {
			defer wg.Done()
			select {
			case sem <- struct{}{}:
				defer func() { <-sem }()
			case <-ctx.Done():
				results[idx] = fmt.Sprintf("[%s] cancelled: %v", r.Role, ctx.Err())
				return
			}
			out, err := t.Parent.runSubagent(ctx, r)
			if err != nil {
				results[idx] = fmt.Sprintf("[%s] error: %v", r.Role, err)
				return
			}
			results[idx] = fmt.Sprintf("[%s]\n%s", r.Role, out)
		}(i, req)
	}
	wg.Wait()

	return tools.Result{Output: strings.Join(results, "\n\n---\n\n")}, nil
}

func (a *AgentLoop) resolveSubagentTarget(req subagentRequest) (provider.Provider, string, string, error) {
	if a.Registry == nil {
		return nil, "", "", fmt.Errorf("no provider registry configured")
	}
	provName := strings.TrimSpace(req.Provider)
	if provName == "" {
		provName = strings.TrimSpace(a.Orchestration.SubagentProvider)
	}
	if provName == "" {
		provName = a.Registry.ActiveName()
	}
	p := a.Registry.Get(provName)
	if p == nil {
		return nil, "", "", fmt.Errorf("unknown subagent provider %q", provName)
	}

	model := strings.TrimSpace(req.Model)
	if model == "" && strings.TrimSpace(req.Provider) == "" {
		model = strings.TrimSpace(a.Orchestration.SubagentModel)
	}
	if model == "" {
		model = a.Registry.DefaultModelFor(provName)
	}
	if model == "" {
		model = a.resolveModel()
	}
	return p, provName, model, nil
}

func (a *AgentLoop) buildSubagentToolRegistry(mode string) *tools.Registry {
	child := tools.NewRegistry()
	if a.ToolRegistry == nil {
		return child
	}
	readOnlyOnly := !strings.EqualFold(strings.TrimSpace(mode), "full")
	for _, name := range a.ToolRegistry.List() {
		// Prevent recursive delegation loops.
		if name == "delegate_subagent" || name == "delegate_parallel" {
			continue
		}
		if readOnlyOnly && !readOnlyToolNames[name] {
			tl := a.ToolRegistry.Get(name)
			if ro, ok := tl.(interface{ ReadOnly() bool }); !ok || !ro.ReadOnly() {
				continue
			}
		}
		if tl := a.ToolRegistry.Get(name); tl != nil {
			_ = child.Register(tl)
		}
	}
	return child
}

func (a *AgentLoop) runSubagent(ctx context.Context, req subagentRequest) (string, error) {
	role := strings.TrimSpace(req.Role)
	if role == "" {
		role = "subagent"
	}
	task := strings.TrimSpace(req.Task)
	if task == "" {
		return "", fmt.Errorf("subagent task cannot be empty")
	}

	subProv, provName, model, err := a.resolveSubagentTarget(req)
	if err != nil {
		return "", err
	}

	subID := nextSubagentID(role)
	started := time.Now()

	a.emit(LoopEvent{
		Kind: EventSubagentUpdate,
		Subagent: &SubagentEvent{
			ID:       subID,
			Role:     role,
			Provider: provName,
			Model:    model,
			Task:     task,
			Status:   SubagentThinking,
		},
	})

	childSession := NewSession(model)
	childSession.SetProvider(provName)
	opts := DefaultPromptOptions(a.WorkspaceRoot, provName, model)
	sys := BuildSystemPromptWithOptions(opts) + fmt.Sprintf(
		"\n\nYou are operating as subagent **%s** under an orchestrator.\n"+
			"Complete only the delegated task concisely and return verified facts, file paths, and findings.",
		role,
	)
	childSession.AddMessage(provider.Message{Role: "system", Content: sys})

	childTools := a.buildSubagentToolRegistry(req.Mode)

	var mu sync.Mutex
	var outBuf strings.Builder
	var totalTokens int

	childLoop := &AgentLoop{
		Registry:         a.Registry,
		Session:          childSession,
		ToolRegistry:     childTools,
		Approval:         a.Approval, // shared gate checks safety without mutating Approval.Bus
		ContextManager:   NewContextManager(0),
		WorkspaceRoot:    a.WorkspaceRoot,
		GuardConfig:      a.GuardConfig,
		ProviderOverride: subProv,
		ModelOverride:    model,
		NonInteractive:   true,
		isChildAgent:     true,
		Observe: func(ev LoopEvent) {
			switch ev.Kind {
			case EventDelta:
				mu.Lock()
				outBuf.WriteString(ev.Text)
				mu.Unlock()
				a.emit(LoopEvent{
					Kind: EventSubagentUpdate,
					Subagent: &SubagentEvent{
						ID:       subID,
						Role:     role,
						Provider: provName,
						Model:    model,
						Task:     task,
						Status:   SubagentWorking,
						Delta:    ev.Text,
					},
				})
			case EventToolStart:
				a.emit(LoopEvent{
					Kind: EventSubagentUpdate,
					Subagent: &SubagentEvent{
						ID:       subID,
						Role:     role,
						Provider: provName,
						Model:    model,
						Task:     task,
						Status:   SubagentTool,
						ToolName: ev.Tool,
						ToolArgs: ev.Args,
					},
				})
			case EventToolResult:
				a.emit(LoopEvent{
					Kind: EventSubagentUpdate,
					Subagent: &SubagentEvent{
						ID:         subID,
						Role:       role,
						Provider:   provName,
						Model:      model,
						Task:       task,
						Status:     SubagentWorking,
						ToolName:   ev.Tool,
						ToolResult: ev.Text,
						ToolIsErr:  ev.IsError,
					},
				})
			case EventTurnEnd:
				if ev.Metrics != nil {
					mu.Lock()
					totalTokens = ev.Metrics.PromptTokens + ev.Metrics.CompletionTokens
					mu.Unlock()
				}
			}
		},
	}

	turnErr := childLoop.RunTurn(ctx, task)
	elapsed := time.Since(started)

	mu.Lock()
	finalText := strings.TrimSpace(outBuf.String())
	tokens := totalTokens
	mu.Unlock()

	if turnErr != nil {
		a.emit(LoopEvent{
			Kind: EventSubagentUpdate,
			Subagent: &SubagentEvent{
				ID:       subID,
				Role:     role,
				Provider: provName,
				Model:    model,
				Task:     task,
				Status:   SubagentError,
				Summary:  turnErr.Error(),
				Elapsed:  elapsed,
				Tokens:   tokens,
			},
		})
		return "", turnErr
	}

	if finalText == "" {
		finalText = "(completed with no text output)"
	}
	a.emit(LoopEvent{
		Kind: EventSubagentUpdate,
		Subagent: &SubagentEvent{
			ID:       subID,
			Role:     role,
			Provider: provName,
			Model:    model,
			Task:     task,
			Status:   SubagentDone,
			Summary:  finalText,
			Elapsed:  elapsed,
			Tokens:   tokens,
		},
	})
	return finalText, nil
}
