package main

import (
	"bytes"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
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
	if err := os.WriteFile(filepath.Join(loop.WorkspaceRoot, ".gitignore"), []byte("verify-attempts\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	loop.VerifyCommand = "if test -f verify-attempts; then exit 0; fi; : >verify-attempts; echo initial-failure; exit 7"
	if runtime.GOOS == "windows" {
		loop.VerifyCommand = "if exist verify-attempts (exit /b 0) else (type nul>verify-attempts & echo initial-failure & exit /b 7)"
	}
	loop.VerifyRetryOnFailure = true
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
	checkRetry := func(raw any) {
		t.Helper()
		evidence, ok := raw.(map[string]any)
		if !ok || evidence["status"] != string(agent.VerifyPassedAfterRetry) {
			t.Fatalf("headless verification result: %+v", raw)
		}
		attempts, ok := evidence["attempts"].([]any)
		if !ok || len(attempts) != 2 {
			t.Fatalf("headless verification attempts: %+v", evidence)
		}
		first, ok := attempts[0].(map[string]any)
		if !ok || first["status"] != string(agent.VerifyFailed) || first["output"] != "initial-failure" {
			t.Fatalf("headless initial verification failure: %+v", attempts[0])
		}
	}
	var patchID, workerID, attemptID string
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
		verification, ok := worker["verification"].([]any)
		if !ok || len(verification) != 1 {
			t.Fatalf("worker verification missing: %+v", worker)
		}
		checkRetry(verification[0])
		patchID, _ = worker["patch_id"].(string)
		workerID, _ = worker["id"].(string)
		attemptID, _ = worker["attempt_id"].(string)
		revision, _ := worker["input_revision"].(string)
		if worker["phase"] != "awaiting review" || !strings.HasPrefix(revision, "sha256:") {
			t.Fatalf("missing worker lifecycle fields: %+v", worker)
		}
	}
	if patchID == "" || workerID == "" || attemptID == "" || countRecords(records, "subagent_update") == 0 {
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
	review := run("/worker show " + workerID)
	if len(review) == 0 || !strings.Contains(out.String(), "+after") {
		t.Fatalf("missing review diff: %+v", review)
	}
	loop.Approval.SetPermissions([]string{"file_patch"}, nil)
	run("/worker accept " + patchID)
	checkFile("before\n")
	loop.Approval.SetPermissions(policy.AutoApprove, nil)
	verifiedParent := false
	for _, rec := range run("/worker accept " + patchID) {
		if rec["type"] == "notice" && rec["verification"] != nil {
			checkRetry(rec["verification"])
			verifiedParent = true
		}
	}
	if !verifiedParent {
		t.Fatal("parent verification notice missing")
	}
	checkFile("after\n")
	found := false
	for _, rec := range run("/worker history " + workerID) {
		if rec["type"] != "tool_result" || rec["tool"] != "worker_history" {
			continue
		}
		data, ok := rec["data"].(map[string]any)
		if !ok || data["worker_id"] != workerID || data["apply_status"] != "completed" {
			t.Fatalf("wrong history document: %+v", rec)
		}
		history, ok := data["transitions"].([]any)
		if !ok || len(history) != 3 {
			t.Fatalf("missing worker transitions: %+v", data)
		}
		for i, phase := range []string{"queued", "running", "awaiting review"} {
			event, ok := history[i].(map[string]any)
			if !ok || event["phase"] != phase || event["attempt_id"] != attemptID {
				t.Fatalf("wrong worker transition: %+v", history[i])
			}
		}
		found = true
	}
	if !found {
		t.Fatal("no structured history in headless output")
	}
	for _, rec := range run("/worker resume " + workerID) {
		if rec["type"] == "tool_result" && rec["tool"] == "resume_worker" {
			if rec["is_error"] != true {
				t.Fatalf("resume accepted an already applied worker: %+v", rec)
			}
			return
		}
	}
	t.Fatal("no resume result in headless output")
}
