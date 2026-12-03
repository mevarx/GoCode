package main

import (
	"bytes"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/mevarx/Perrin/internal/agent"
	"github.com/mevarx/Perrin/internal/provider"
	"github.com/mevarx/Perrin/internal/tools"
)

func TestHeadlessWorkerPatchReviewAndApply(t *testing.T) {
	p := &headlessScriptProvider{scripts: [][]provider.StreamChunk{
		{{ToolCalls: []provider.ToolCall{{
			ID: "delegate", Name: "delegate_subagent",
			Args: json.RawMessage(`{"role":"editor","task":"Edit the notes","mode":"full"}`),
		}}}},
		{{Delta: "Working", ToolCalls: []provider.ToolCall{{
			ID: "patch", Name: "file_patch",
			Args: json.RawMessage(`{"path":"notes.txt","find":"before","replace":"after"}`),
		}}}},
		{{Delta: "Review this change."}},
		{{Delta: "Ready for review."}},
	}}
	policy := headlessPolicy{AutoApprove: []string{"file_patch", "apply_worker_patch"}}
	loop := newHeadlessLoop(t, p, newHeadlessApprovalGate(policy), &tools.FilePatchTool{})
	for _, args := range [][]string{{"init", "--quiet", "--template="}, {"add", "notes.txt"}} {
		if args[0] == "add" {
			if err := os.WriteFile(filepath.Join(loop.WorkspaceRoot, "notes.txt"), []byte("before\n"), 0o644); err != nil {
				t.Fatal(err)
			}
		}
		cmd := exec.CommandContext(t.Context(), "git", args...)
		cmd.Dir = loop.WorkspaceRoot
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v %s", args, err, out)
		}
	}
	loop.WorkerSettings.Isolated = true
	loop.SetOrchestration(agent.OrchestrationConfig{Enabled: true})
	var out bytes.Buffer
	run := func(text string) []map[string]any {
		t.Helper()
		out.Reset()
		input, err := json.Marshal(map[string]string{"type": "user", "text": text})
		if err != nil {
			t.Fatal(err)
		}
		if err := runHeadless(t.Context(), bytes.NewReader(append(input, '\n')), &out, loop); err != nil {
			t.Fatal(err)
		}
		return decodeHeadlessRecords(t, out.String())
	}
	var patchID string
	records := run("Delegate this edit.")
	for _, rec := range records {
		if rec["type"] != "tool_result" || rec["tool"] != "delegate_subagent" {
			continue
		}
		rows, ok := rec["data"].([]any)
		if !ok || len(rows) != 1 {
			t.Fatalf("missing structured worker result: %+v", rec)
		}
		worker, ok := rows[0].(map[string]any)
		if !ok || worker["final"] != "Review this change." || worker["status"] != "done" {
			t.Fatalf("wrong terminal result: %+v", rows[0])
		}
		patchID, _ = worker["patch_id"].(string)
	}
	if patchID == "" || countRecords(records, "subagent_update") == 0 {
		t.Fatalf("worker result and telemetry missing: %+v", records)
	}
	checkFile := func(want string) {
		t.Helper()
		got, err := os.ReadFile(filepath.Join(loop.WorkspaceRoot, "notes.txt"))
		if err != nil || string(got) != want {
			t.Fatalf("notes.txt = %q (%v), want %q", got, err, want)
		}
	}
	checkFile("before\n")
	review := run("/worker show " + patchID)
	if len(review) == 0 || !strings.Contains(out.String(), "+after") {
		t.Fatalf("missing review diff: %+v", review)
	}
	loop.Approval.SetPermissions([]string{"file_patch"}, nil)
	run("/worker accept " + patchID)
	checkFile("before\n")
	loop.Approval.SetPermissions(policy.AutoApprove, nil)
	run("/worker accept " + patchID)
	checkFile("after\n")
}
