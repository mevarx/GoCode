package tui

import (
	"strings"
	"testing"
	"time"

	"github.com/mevarx/Perrin/internal/agent"
)

func TestWorkerInspectorClosesEmptyConcurrentToolResultAndShowsPatch(t *testing.T) {
	m := newThemeTestModel()
	m.orch.cfg.Enabled = true
	m.inspectedSubagentID = "worker"
	send := func(ev agent.SubagentEvent) {
		t.Helper()
		ev.ID = "worker"
		msg := toTeaMsg(agent.LoopEvent{Kind: agent.EventSubagentUpdate, Subagent: &ev})
		m.orch.applyEvent(msg.(agentSubagentMsg).ev, time.Now())
	}
	send(agent.SubagentEvent{Status: agent.SubagentTool, ToolName: "file_read", ToolCallID: "one"})
	send(agent.SubagentEvent{Status: agent.SubagentTool, ToolName: "file_read", ToolCallID: "two"})
	send(agent.SubagentEvent{Status: agent.SubagentWorking, ToolName: "file_read", ToolCallID: "one", ToolFinished: true})
	sv := m.orch.byID["worker"]
	if len(sv.tools) != 2 || !sv.tools[0].done || sv.tools[1].done {
		t.Fatalf("tool entries after empty completion: %+v", sv.tools)
	}
	send(agent.SubagentEvent{Status: agent.SubagentWorking, Delta: "working narration"})
	send(agent.SubagentEvent{
		Status: agent.SubagentDone, Summary: "\x1b[2JFinal report",
		Result: &agent.WorkerResult{AttemptID: "attempt", PatchID: "edit-id", ChangedPaths: []string{"x.go"},
			Verification: []agent.VerificationEvidence{{Status: agent.VerifySkipped}}},
	})
	view := m.renderSubagentInspector(100, 25)
	for _, want := range []string{"Final report", "/worker show edit-id", "/worker history worker", "Verification: skipped"} {
		if !strings.Contains(view, want) {
			t.Errorf("worker inspector missing %q", want)
		}
	}
	if strings.Contains(view, "\x1b[2J") || strings.Contains(view, "working narration") {
		t.Errorf("worker inspector contains untrusted escape or preamble")
	}
}

func TestWorkerInspectorShowsVerificationPassedAfterRetry(t *testing.T) {
	m := newThemeTestModel()
	m.orch.cfg.Enabled = true
	m.inspectedSubagentID = "worker"
	m.orch.applyEvent(agent.SubagentEvent{
		ID: "worker", Status: agent.SubagentDone, Summary: "Updated tests",
		Result: &agent.WorkerResult{Verification: []agent.VerificationEvidence{{
			Status: agent.VerifyPassedAfterRetry,
			Attempts: []agent.VerificationAttempt{
				{Status: agent.VerifyFailed},
				{Status: agent.VerifyPassed},
			},
		}}},
	}, time.Now())
	if view := m.renderSubagentInspector(100, 25); !strings.Contains(view, "Verification: passed after retry (2 attempts)") {
		t.Fatalf("worker inspector did not distinguish retry success:\n%s", view)
	}
}
