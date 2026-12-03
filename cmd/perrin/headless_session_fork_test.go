package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"path/filepath"
	"strings"
	"testing"

	"github.com/mevarx/Perrin/internal/agent"
	"github.com/mevarx/Perrin/internal/provider"
	"github.com/mevarx/Perrin/internal/session"
)

func TestHeadlessSessionForkUsesSeparateApprovals(t *testing.T) {
	tool := &headlessFakeTool{name: "file_write", requires: true, output: "approved write"}
	p := &headlessScriptProvider{scripts: [][]provider.StreamChunk{
		{{ToolCalls: []provider.ToolCall{{ID: "child-write", Name: "file_write", Args: json.RawMessage(`{"path":"fixture.txt"}`)}}}},
		{{Delta: "Child complete."}, {Done: true}},
		{{ToolCalls: []provider.ToolCall{{ID: "parent-write", Name: "file_write", Args: json.RawMessage(`{"path":"fixture.txt"}`)}}}},
		{{Delta: "Parent complete."}, {Done: true}},
	}}
	gate := newHeadlessApprovalGate(headlessPolicy{})
	loop := newHeadlessLoop(t, p, gate, tool)
	store, err := session.NewStore(filepath.Join(t.TempDir(), "sessions.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	if _, err := store.CreateSessionWithWorkspace("parent", "Parent", "headless-script", "test-model", loop.WorkspaceRoot); err != nil {
		t.Fatal(err)
	}
	loop.Session = agent.NewSessionWithStore("parent", "headless-script", "test-model", store)
	loop.Session.AddMessage(provider.Message{Role: "user", Content: "Initial problem."})
	loop.Session.AddMessage(provider.Message{Role: "assistant", Content: "First reply."})
	loop.Session.AddMessage(provider.Message{Role: "user", Content: "Later direction."})
	loop.Session.AddMessage(provider.Message{Role: "assistant", Content: "Reply after the fork point."})
	gate.AutoApproveSession("parent")

	run := func(prompts ...string) []map[string]any {
		t.Helper()
		var in, out bytes.Buffer
		enc := json.NewEncoder(&in)
		for _, text := range prompts {
			if err := enc.Encode(map[string]string{"type": "user", "text": text}); err != nil {
				t.Fatal(err)
			}
		}
		if err := runHeadless(t.Context(), &in, &out, loop); err != nil {
			t.Fatal(err)
		}
		records := decodeHeadlessRecords(t, out.String())
		if countRecords(records, "error") != 0 || countRecords(records, "turn_done") != len(prompts) {
			t.Fatalf("unexpected headless transcript: %s", out.String())
		}
		return records
	}

	var cutoff float64
	for _, frame := range run("/fork points") {
		if frame["type"] == "tool_result" && frame["tool"] == "session_fork_points" {
			data, ok := frame["data"].(map[string]any)
			if !ok {
				t.Fatalf("missing fork-point data: %+v", frame)
			}
			points, ok := data["points"].([]any)
			if !ok || len(points) != 2 {
				t.Fatalf("missing saved replies: %+v", data)
			}
			point, _ := points[1].(map[string]any)
			cutoff, _ = point["message_id"].(float64)
		}
	}
	if cutoff == 0 {
		t.Fatal("no fork-point identifier")
	}
	var childID string
	for _, frame := range run(fmt.Sprintf("/fork %.0f", cutoff)) {
		if frame["type"] == "tool_result" && frame["tool"] == "session_fork" {
			data, _ := frame["data"].(map[string]any)
			childID, _ = data["session_id"].(string)
			if data["parent_session_id"] != "parent" || data["parent_message_id"] != cutoff {
				t.Fatalf("wrong source origin: %+v", data)
			}
		}
	}
	if childID == "" || loop.Session.ID() != "parent" {
		t.Fatalf("unexpected active session or child ID: %q, %q", loop.Session.ID(), childID)
	}
	rec, err := store.GetSession(childID)
	if err != nil || rec == nil || len(rec.Messages) != 2 || rec.Messages[1].Content != "First reply." {
		t.Fatalf("incorrect child history: %+v, %v", rec, err)
	}

	records := run("/resume "+childID, "Write from the fork.", "/resume parent", "Write from the parent.")
	var outcomes []string
	for _, frame := range records {
		if frame["type"] == "tool_result" && frame["tool"] == "file_write" {
			text, _ := frame["text"].(string)
			outcomes = append(outcomes, text)
		}
	}
	if len(outcomes) != 2 || !strings.Contains(outcomes[0], "User denied") ||
		!strings.Contains(outcomes[1], "approved write") || len(tool.executedArgs()) != 1 {
		t.Fatalf("approval scopes leaked or were lost: %+v", outcomes)
	}
}
