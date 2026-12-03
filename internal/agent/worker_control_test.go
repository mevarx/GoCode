package agent

import (
	"testing"

	"github.com/mevarx/Perrin/internal/provider"
	"github.com/mevarx/Perrin/internal/tools"
)

func TestCancelQueuedWorkerDoesNotStartItOrCancelSibling(t *testing.T) {
	registry := provider.NewRegistry()
	mock := &orchMockProvider{
		name: "fixture",
		reply: func(_ int, _ string, _ []provider.Message, _ []provider.ToolSpec) []provider.StreamChunk {
			return []provider.StreamChunk{{Delta: "Finished sibling."}, {Done: true}}
		},
	}
	registry.Register(mock)
	engine := NewAgentLoop(registry, NewSession("fixture"), tools.NewRegistry(), tools.NewApprovalGate())
	engine.SetOrchestration(OrchestrationConfig{Enabled: true, MaxConcurrent: 1})
	engine.Observe = func(ev LoopEvent) {
		if ev.Subagent == nil || ev.Subagent.Status != SubagentQueued || ev.Subagent.Role != "cancel-me" {
			return
		}
		request := WorkerControlRequest{Action: "cancel", WorkerID: ev.Subagent.ID, AttemptID: ev.Subagent.AttemptID}
		if result := engine.ControlWorker(request); !result.Accepted {
			t.Errorf("cancel queued worker: %+v", result)
		}
		if result := engine.ControlWorker(request); result.Accepted {
			t.Error("cancellation was accepted twice")
		}
	}
	results := engine.runWorkers(t.Context(), []subagentRequest{
		{Role: "cancel-me", Task: "Never run this task."},
		{Role: "sibling", Task: "Finish this task."},
	})
	if results[0].Status != SubagentCanceled || results[1].Status != SubagentDone || len(mock.calls) != 1 {
		t.Fatalf("queued cancellation affected the wrong tasks: %+v, calls %d", results, len(mock.calls))
	}
	history, err := engine.workerHistory(results[0].ID)
	if err != nil || len(history) != 3 || history[0].Phase != workerQueued || history[1].Control != "cancel" || history[2].Phase != workerCanceled {
		t.Fatalf("queued cancellation history = %+v, %v", history, err)
	}
}
