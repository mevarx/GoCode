package tui

import (
	"strings"
	"testing"
	"time"

	tea "charm.land/bubbletea/v2"

	"github.com/mevarx/Perrin/internal/agent"
)

func TestWorkerControlBypassesTUIPromptAndSteeringQueues(t *testing.T) {
	ctx := t.Context()
	m := newThemeTestModel()
	m.streaming = true
	m.inputCh = make(chan string, 1)
	m.steerCh = make(chan string, 1)
	m.setText("/worker steer worker@attempt inspect   these files")
	engine := &agent.AgentLoop{}
	work := make(chan struct{}, 1)
	output := make(chan tea.Msg, 1)
	done := make(chan struct{})
	go acceptPromptLoop(ctx, engine, m.inputCh, work, output, done)

	m.steerPrompt()
	select {
	case message := <-output:
		control, ok := message.(agentWorkerControlMsg)
		if !ok || control.result.Accepted || control.result.WorkerID != "worker" || control.result.AttemptID != "attempt" {
			t.Fatalf("unexpected control reply: %+v", message)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("TUI worker control did not return while the turn was active")
	}
	if engine.AcceptSequence() != 0 || len(work) != 0 || len(m.steerCh) != 0 || m.queuedSteer != 0 || !m.streaming {
		t.Fatal("worker control changed the parent turn or entered one of its input queues")
	}
}

func TestWorkerInspectorShowsTheCurrentAttemptTarget(t *testing.T) {
	m := newThemeTestModel()
	m.inspectedSubagentID = "worker"
	now := time.Now()
	m.orch.applyEvent(agent.SubagentEvent{
		ID: "worker", AttemptID: "prior", Status: agent.SubagentDone, Summary: "prior report",
		Result: &agent.WorkerResult{ID: "worker", AttemptID: "prior"},
	}, now)
	m.orch.applyEvent(agent.SubagentEvent{
		ID: "worker", AttemptID: "latest", Status: agent.SubagentThinking, Task: "new attempt",
	}, now)

	view := m.renderSubagentInspector(100, 25)
	if !strings.Contains(view, "Worker target worker@latest") || strings.Contains(view, "prior report") ||
		len(m.orch.order) != 1 || m.orch.byID["worker"].result != nil {
		t.Fatalf("inspector carried over the earlier attempt: %q", view)
	}
}
