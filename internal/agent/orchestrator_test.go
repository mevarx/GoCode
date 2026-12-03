package agent

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"sync"
	"testing"

	"github.com/mevarx/Perrin/internal/provider"
	"github.com/mevarx/Perrin/internal/tools"
)

type orchCall struct {
	model string
	tools []string
}

type orchMockProvider struct {
	name  string
	mu    sync.Mutex
	calls []orchCall
	reply func(callIdx int, model string, history []provider.Message, toolSpecs []provider.ToolSpec) []provider.StreamChunk
}

func (p *orchMockProvider) Name() string { return p.name }

func (p *orchMockProvider) Models(context.Context) ([]string, error) {
	return []string{p.name + "-default"}, nil
}

func (p *orchMockProvider) Stream(_ context.Context, model string, history []provider.Message, toolSpecs []provider.ToolSpec) (<-chan provider.StreamChunk, error) {
	toolNames := make([]string, 0, len(toolSpecs))
	for _, ts := range toolSpecs {
		toolNames = append(toolNames, ts.Name)
	}
	p.mu.Lock()
	idx := len(p.calls)
	p.calls = append(p.calls, orchCall{model: model, tools: toolNames})
	p.mu.Unlock()

	chunks := p.reply(idx, model, history, toolSpecs)
	ch := make(chan provider.StreamChunk, len(chunks)+1)
	for _, c := range chunks {
		ch <- c
	}
	close(ch)
	return ch, nil
}

type orchProbeTool struct{}

func (t *orchProbeTool) Spec() tools.ToolSpec {
	return tools.ToolSpec{
		Name:        "orch_probe",
		Description: "Read-only test probe tool",
		Parameters:  json.RawMessage(`{"type":"object","properties":{"q":{"type":"string"}}}`),
	}
}

func (t *orchProbeTool) RequiresApproval() bool { return false }

func (t *orchProbeTool) Execute(_ context.Context, args json.RawMessage) (tools.Result, error) {
	return tools.Result{Output: "probe:" + strings.TrimSpace(string(args))}, nil
}

func TestOrchestrationDelegatesToSeparateSubagentProviderAndEmitsUpdates(t *testing.T) {
	reg := provider.NewRegistry()

	opus := &orchMockProvider{
		name: "mock-opus",
		reply: func(idx int, _ string, history []provider.Message, _ []provider.ToolSpec) []provider.StreamChunk {
			switch idx {
			case 0:
				return []provider.StreamChunk{
					{
						ToolCalls: []provider.ToolCall{
							{
								ID:   "tc_single",
								Name: "delegate_subagent",
								Args: json.RawMessage(`{"role":"scanner","task":"scan repo files","mode":"readonly"}`),
							},
							{
								ID:   "tc_parallel",
								Name: "delegate_parallel",
								Args: json.RawMessage(`{"tasks":[{"role":"worker-a","task":"task A"},{"role":"worker-b","task":"task B"}]}`),
							},
						},
					},
					{Done: true},
				}
			default:
				last := history[len(history)-1].Content
				return []provider.StreamChunk{
					{Delta: "Synthesized from workers: " + fmt.Sprintf("%d", len(last))},
					{Done: true},
				}
			}
		},
	}

	deepseek := &orchMockProvider{
		name: "mock-deepseek",
		reply: func(_ int, _ string, history []provider.Message, _ []provider.ToolSpec) []provider.StreamChunk {
			// If tool result already arrived in this subagent session, finish with summary.
			last := history[len(history)-1]
			if last.Role == "tool" {
				return []provider.StreamChunk{
					{Delta: "worker done (" + last.Content + ")"},
					{Done: true},
				}
			}
			// First subagent turn runs the read-only probe tool.
			return []provider.StreamChunk{
				{
					Delta: "checking...",
					ToolCalls: []provider.ToolCall{
						{
							ID:   "sub_tc_1",
							Name: "orch_probe",
							Args: json.RawMessage(`{"q":` + fmt.Sprintf("%q", last.Content) + `}`),
						},
					},
				},
				{Done: true},
			}
		},
	}

	reg.Register(opus)
	reg.Register(deepseek)
	_ = reg.Switch("mock-opus")

	toolReg := tools.NewRegistry()
	if err := toolReg.Register(&orchProbeTool{}); err != nil {
		t.Fatalf("Register probe tool: %v", err)
	}

	sess := NewSession("claude-opus-test")
	sess.SetProvider("mock-opus")

	var evMu sync.Mutex
	var events []LoopEvent

	loop := NewAgentLoop(reg, sess, toolReg, tools.NewApprovalGate())
	loop.ContextManager = NewContextManager(0)
	loop.WorkspaceRoot = t.TempDir()
	loop.Observe = func(ev LoopEvent) {
		evMu.Lock()
		events = append(events, ev)
		evMu.Unlock()
	}
	loop.SetOrchestration(OrchestrationConfig{
		Enabled:              true,
		OrchestratorProvider: "mock-opus",
		OrchestratorModel:    "claude-opus-test",
		SubagentProvider:     "mock-deepseek",
		SubagentModel:        "deepseek-coder-test",
		MaxConcurrent:        2,
	})

	if err := loop.RunTurn(context.Background(), "Inspect everything"); err != nil {
		t.Fatalf("RunTurn failed: %v", err)
	}

	opus.mu.Lock()
	opusCalls := append([]orchCall(nil), opus.calls...)
	opus.mu.Unlock()
	if len(opusCalls) != 2 {
		t.Fatalf("expected 2 orchestrator rounds, got %d", len(opusCalls))
	}
	for _, c := range opusCalls {
		if c.model != "claude-opus-test" {
			t.Errorf("orchestrator call model = %q, want claude-opus-test", c.model)
		}
	}

	deepseek.mu.Lock()
	subCalls := append([]orchCall(nil), deepseek.calls...)
	deepseek.mu.Unlock()
	if len(subCalls) == 0 {
		t.Fatal("expected subagents to hit mock-deepseek provider")
	}
	for _, c := range subCalls {
		if c.model != "deepseek-coder-test" {
			t.Errorf("subagent model = %q, want deepseek-coder-test", c.model)
		}
		for _, tn := range c.tools {
			if tn == "delegate_subagent" || tn == "delegate_parallel" {
				t.Errorf("child subagent tool registry leaked delegation tool %q", tn)
			}
		}
	}

	seenStatus := map[SubagentStatus]bool{}
	seenIDs := map[string]bool{}
	evMu.Lock()
	for _, ev := range events {
		if ev.Kind == EventSubagentUpdate && ev.Subagent != nil {
			seenStatus[ev.Subagent.Status] = true
			seenIDs[ev.Subagent.ID] = true
		}
	}
	evMu.Unlock()

	if len(seenIDs) != 3 {
		t.Fatalf("expected 3 distinct subagents (1 single + 2 parallel), got %d (%v)", len(seenIDs), seenIDs)
	}
	for _, want := range []SubagentStatus{SubagentThinking, SubagentWorking, SubagentTool, SubagentDone} {
		if !seenStatus[want] {
			t.Errorf("missing SubagentStatus %q in observed EventSubagentUpdate events", want)
		}
	}
}

func TestHandleProviderCommandSwitchesProviderModelAndKeepsHistory(t *testing.T) {
	reg := provider.NewRegistry()
	reg.Register(&orchMockProvider{name: "prov-a"})
	reg.Register(&orchMockProvider{name: "prov-b"})
	_ = reg.Switch("prov-a")

	sess := NewSession("model-a")
	sess.SetProvider("prov-a")
	sess.AddMessage(provider.Message{Role: "system", Content: "initial system prompt"})
	sess.AddMessage(provider.Message{Role: "user", Content: "preserve this history"})

	res := HandleCommand(context.Background(), CommandContext{
		Session:        sess,
		Registry:       reg,
		ContextManager: NewContextManager(0),
		WorkspaceRoot:  t.TempDir(),
	}, "/provider prov-b explicit-model-b")

	if !res.Handled || res.Error != nil {
		t.Fatalf("HandleCommand /provider failed: %+v", res)
	}
	if reg.ActiveName() != "prov-b" {
		t.Fatalf("ActiveName = %q, want prov-b", reg.ActiveName())
	}
	if sess.Provider() != "prov-b" || sess.Model() != "explicit-model-b" {
		t.Fatalf("session = (%q, %q), want (prov-b, explicit-model-b)", sess.Provider(), sess.Model())
	}
	msgs := sess.messages
	if len(msgs) != 2 || msgs[1].Content != "preserve this history" {
		t.Fatalf("prior conversation messages were lost or corrupted: %+v", msgs)
	}
	if !strings.Contains(msgs[0].Content, "explicit-model-b") {
		t.Fatalf("system prompt was not rebuilt with new model: %q", msgs[0].Content)
	}
}
