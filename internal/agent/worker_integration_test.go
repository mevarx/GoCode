package agent

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/mevarx/Perrin/internal/provider"
	"github.com/mevarx/Perrin/internal/session"
	"github.com/mevarx/Perrin/internal/tools"
)

func workerTestGit(t *testing.T, root string, args ...string) string {
	t.Helper()
	out, err := workspaceGit(t.Context(), root, nil, args...)
	if err != nil {
		t.Fatal(err)
	}
	return string(out)
}

func workerTestRepo(t *testing.T, files map[string]string) string {
	t.Helper()
	root := t.TempDir()
	workerTestGit(t, root, "init", "--quiet", "--template=")
	workerTestGit(t, root, "config", "core.autocrlf", "false")
	for path, content := range files {
		workerTestWrite(t, root, path, content)
	}
	workerTestGit(t, root, "add", "--all")
	workerTestGit(t, root, "-c", "user.name=Fixture", "-c", "user.email=fixture@example.com",
		"commit", "--quiet", "-m", "fixture")
	return root
}

func workerTestWrite(t *testing.T, root, path, text string) {
	t.Helper()
	path = filepath.Join(root, path)
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(text), 0o644); err != nil {
		t.Fatal(err)
	}
}

func workerTestRead(t *testing.T, root, path, want string) {
	t.Helper()
	got, err := os.ReadFile(filepath.Join(root, path))
	if err != nil || string(got) != want {
		t.Fatalf("%s = %q, %v; want %q", path, got, err, want)
	}
}

func TestIsolatedWorkersUseDirtyBaselineAndCombinedVerification(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
	defer cancel()
	root := workerTestRepo(t, map[string]string{
		"go.mod":      "module example.com/workerfixture\n\ngo 1.26\n",
		"x.go":        "package fixture\nconst shared = 1\n",
		"y.go":        "package fixture\nfunc result() int { return 2 }\n",
		"user.txt":    "original\n",
		"removed.txt": "deleted before delegation\n",
		".gitignore":  "ignored.txt\n",
	})
	workerTestWrite(t, root, "user.txt", "staged\n")
	workerTestGit(t, root, "add", "user.txt")
	workerTestWrite(t, root, "user.txt", "unstaged\n")
	workerTestWrite(t, root, "notes.txt", "untracked\n")
	workerTestWrite(t, root, "ignored.txt", "ignored\n")
	if err := os.Remove(filepath.Join(root, "removed.txt")); err != nil {
		t.Fatal(err)
	}
	beforeIndex := workerTestGit(t, root, "ls-files", "--stage")

	// Both models check the same dirty baseline before making disjoint edits.
	registry := provider.NewRegistry()
	for _, modelName := range []string{"worker-a", "worker-b"} {
		registry.Register(&orchMockProvider{
			name: modelName,
			reply: func(i int, _ string, history []provider.Message, specs []provider.ToolSpec) []provider.StreamChunk {
				switch i {
				case 0:
					return []provider.StreamChunk{{Delta: "Checking baseline.", ToolCalls: []provider.ToolCall{
						{ID: "read1", Name: "file_read", Args: json.RawMessage(`{"path":"user.txt"}`)},
						{ID: "read2", Name: "file_read", Args: json.RawMessage(`{"path":"notes.txt"}`)},
						{ID: "read3", Name: "file_read", Args: json.RawMessage(`{"path":"removed.txt"}`)},
						{ID: "read4", Name: "file_read", Args: json.RawMessage(`{"path":"ignored.txt"}`)},
					}}}
				case 1:
					baseline := history[len(history)-4:]
					if !strings.Contains(baseline[0].Content, "unstaged") ||
						!strings.Contains(baseline[1].Content, "untracked") ||
						!strings.Contains(strings.ToLower(baseline[2].Content), "not found") ||
						!strings.Contains(strings.ToLower(baseline[3].Content), "ignored") {
						return []provider.StreamChunk{{Err: fmt.Errorf("wrong baseline: %+v", baseline)}}
					}
					args := json.RawMessage(`{"path":"x.go","find":"shared = 1","replace":"shared = \"text\""}`)
					if modelName == "worker-b" {
						args = json.RawMessage(`{"path":"y.go","find":"return 2","replace":"return shared"}`)
					}
					return []provider.StreamChunk{{ToolCalls: []provider.ToolCall{{ID: "edit", Name: "file_patch", Args: args}}}}
				default:
					return []provider.StreamChunk{{Delta: "Finished " + modelName}, {Done: true}}
				}
			},
		})
	}
	toolRegistry := tools.NewRegistry()
	for _, tool := range []tools.Tool{&tools.FileReadTool{WorkspaceRoot: root}, &tools.FilePatchTool{WorkspaceRoot: root}} {
		if err := toolRegistry.Register(tool); err != nil {
			t.Fatal(err)
		}
	}
	gate := tools.NewApprovalGateWithPermissions([]string{"file_patch", "apply_worker_patch"}, nil)
	db := filepath.Join(t.TempDir(), "session.db")
	store, err := session.NewStore(db)
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	if _, err := store.CreateSessionWithWorkspace("workers", "", "worker-a", "a", root); err != nil {
		t.Fatal(err)
	}
	engine := NewAgentLoop(registry, NewSessionWithStore("workers", "worker-a", "a", store), toolRegistry, gate)
	engine.WorkspaceRoot = root
	engine.WorkerSettings = WorkerSettings{Isolated: true}
	engine.VerifyCommand = "go test ./..."
	engine.SetOrchestration(OrchestrationConfig{Enabled: true, MaxConcurrent: 2})
	results := engine.runWorkers(ctx, []subagentRequest{
		{Role: "first", Task: "edit X", Mode: "full", Provider: "worker-a"},
		{Role: "second", Task: "edit Y", Mode: "full", Provider: "worker-b"},
	})
	for i, result := range results {
		want := []string{"worker-a", "worker-b"}[i]
		if result.Status != SubagentDone || result.Provider != want || result.Final != "Finished "+want ||
			result.PatchID == "" || len(result.ChangedPaths) != 1 || len(result.Verification) != 1 ||
			result.Verification[0].Status != VerifyPassed {
			t.Fatalf("worker %d: %+v", i, result)
		}
		if _, err := os.Stat(result.Verification[0].Workspace); !os.IsNotExist(err) {
			t.Fatalf("checkout was not removed: %v", err)
		}
	}
	if results[0].RunID == "" || results[0].RunID != results[1].RunID || results[0].ID == results[1].ID {
		t.Fatalf("invalid worker identities: %+v", results)
	}
	workerTestRead(t, root, "x.go", "package fixture\nconst shared = 1\n")
	workerTestRead(t, root, "y.go", "package fixture\nfunc result() int { return 2 }\n")

	var verification []VerificationEvidence
	engine.Observe = func(ev LoopEvent) {
		if ev.Verification != nil {
			verification = append(verification, *ev.Verification)
		}
	}
	for _, result := range results {
		if err := engine.RunTurn(ctx, "/worker accept "+result.PatchID); err != nil {
			t.Fatal(err)
		}
	}
	if len(verification) != 2 || verification[0].Status != VerifyPassed || verification[1].Status != VerifyFailed {
		t.Fatalf("combined verification: %+v", verification)
	}
	failure := verification[1]
	if failure.Workspace != root || failure.ExitCode == nil || *failure.ExitCode == 0 ||
		len(failure.Diagnostics) == 0 || !strings.HasSuffix(failure.Diagnostics[0].Path, "y.go") ||
		failure.Diagnostics[0].Line != 2 {
		t.Fatalf("missing compiler location: %+v", failure)
	}
	workerTestRead(t, root, "user.txt", "unstaged\n")
	workerTestRead(t, root, "notes.txt", "untracked\n")
	workerTestRead(t, root, "ignored.txt", "ignored\n")
	if index := workerTestGit(t, root, "ls-files", "--stage"); index != beforeIndex {
		t.Fatalf("parent staging changed:\n%s\nwant:\n%s", index, beforeIndex)
	}

	resumed := NewAgentLoop(registry, NewSessionWithStore("workers", "worker-a", "a", store), tools.NewRegistry(), gate)
	resumed.WorkspaceRoot = root
	workerTestWrite(t, root, "x.go", "subsequent edit\n")
	if err := resumed.RunTurn(ctx, "/worker accept "+results[0].PatchID); err != nil {
		t.Fatal(err)
	}
	workerTestRead(t, root, "x.go", "subsequent edit\n")
}

func TestWorkerPatchAddDeleteRenameConflictAndReject(t *testing.T) {
	root := workerTestRepo(t, map[string]string{"move.txt": "renamed content\n", "remove.txt": "remove me\n", "edit.txt": "original\n"})
	baseline, err := captureWorkerBaseline(t.Context(), root, nil)
	if err != nil {
		t.Fatal(err)
	}
	child, tree, err := baseline.checkout(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(child)
	for _, op := range []func() error{
		func() error { return os.Rename(filepath.Join(child, "move.txt"), filepath.Join(child, "moved.txt")) },
		func() error { return os.Remove(filepath.Join(child, "remove.txt")) },
	} {
		if err := op(); err != nil {
			t.Fatal(err)
		}
	}
	workerTestWrite(t, child, "nested/new.txt", "new\n")
	workerTestWrite(t, child, "edit.txt", "worker edit\n")
	patch, err := baseline.collect(t.Context(), child, tree)
	if err != nil || patch == nil || len(patch.Files) != 5 || !strings.Contains(patch.Diff, "rename from move.txt") {
		t.Fatalf("patch = %+v, %v", patch, err)
	}

	engine := NewAgentLoop(nil, NewSession("test"), tools.NewRegistry(),
		tools.NewApprovalGateWithPermissions([]string{"apply_worker_patch"}, nil))
	engine.WorkspaceRoot = root
	first, second, rejected := *patch, *patch, *patch
	first.ID, second.ID, rejected.ID = "first", "second", "rejected"
	for _, p := range []*workerPatch{&first, &second, &rejected} {
		if err := engine.saveWorker(WorkerResult{ID: p.ID, Status: SubagentDone, PatchID: p.ID}, p); err != nil {
			t.Fatal(err)
		}
	}
	var event LoopEvent
	engine.Observe = func(ev LoopEvent) {
		if ev.Kind == EventToolResult {
			event = ev
		}
	}
	if err := engine.RunTurn(t.Context(), "/worker reject rejected"); err != nil {
		t.Fatal(err)
	}
	if err := engine.RunTurn(t.Context(), "/worker accept rejected"); err != nil || !event.IsError {
		t.Fatalf("accepted rejected patch: %+v, %v", event, err)
	}
	workerTestRead(t, root, "move.txt", "renamed content\n")

	workerTestWrite(t, root, "remove.txt", "user edit\n")
	if err := engine.RunTurn(t.Context(), "/worker accept first"); err != nil || !event.IsError || !strings.Contains(event.Text, "conflict") {
		t.Fatalf("no conflict for user edit: %+v, %v", event, err)
	}
	workerTestRead(t, root, "edit.txt", "original\n")
	workerTestWrite(t, root, "remove.txt", "remove me\n")

	if err := engine.RunTurn(t.Context(), "/worker accept first"); err != nil || event.IsError {
		t.Fatalf("apply failed: %+v, %v", event, err)
	}
	workerTestRead(t, root, "moved.txt", "renamed content\n")
	workerTestRead(t, root, "nested/new.txt", "new\n")
	for _, path := range []string{"move.txt", "remove.txt"} {
		if _, err := os.Stat(filepath.Join(root, path)); !os.IsNotExist(err) {
			t.Fatalf("%s should be removed: %v", path, err)
		}
	}
	if err := engine.RunTurn(t.Context(), "/worker accept second"); err != nil || !event.IsError || !strings.Contains(event.Text, "conflict") {
		t.Fatalf("overlapping patch was accepted: %+v, %v", event, err)
	}
}

func TestWorkerPatchRollsBackAfterWriteFailure(t *testing.T) {
	dir := t.TempDir()
	workerTestWrite(t, dir, "a", "original")
	workerTestWrite(t, dir, "b", "original")
	root, err := os.OpenRoot(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	a, err := readWorkspaceFile(root, "a", 100)
	if err != nil {
		t.Fatal(err)
	}
	b, err := readWorkspaceFile(root, "b", 100)
	if err != nil {
		t.Fatal(err)
	}
	updated := &workspaceFile{Data: []byte("changed"), Mode: a.Mode}
	changes := []workerFileChange{{Path: "a", Before: a, After: updated}, {Path: "b", Before: b, After: updated}}
	fail := errors.New("injected IO error")
	applyErr, rollbackErr := applyPatchFiles(root, changes, func(root *os.Root, path string, data *workspaceFile, dirs *[]string) error {
		if path == "b" {
			return fail
		}
		return replacePatchFile(root, path, data, dirs)
	})
	if !errors.Is(applyErr, fail) || rollbackErr != nil {
		t.Fatalf("partial apply = %v, rollback = %v", applyErr, rollbackErr)
	}
	for _, path := range []string{"a", "b"} {
		workerTestRead(t, dir, path, "original")
	}
}

func TestRunJournalReopensAfterProcessExit(t *testing.T) {
	if mode := os.Getenv("PERRIN_TEST_JOURNAL_EXIT"); mode != "" {
		root, dbPath := os.Getenv("PERRIN_TEST_JOURNAL_ROOT"), os.Getenv("PERRIN_TEST_JOURNAL_DB")
		store, err := session.NewStore(dbPath)
		if err != nil {
			t.Fatal(err)
		}
		locked, err := store.LockJournalSession("recover", root)
		if err != nil {
			t.Fatal(err)
		}
		defer locked.Close()
		engine := &AgentLoop{Session: NewSessionWithStore("recover", "", "", store), WorkspaceRoot: root, runID: "exit-run"}
		_, err = engine.recordToolMutation(tools.MutationIntent{Name: "shell_exec", Fingerprint: "fixture"})
		if err != nil {
			t.Fatal(err)
		}
		workerTestWrite(t, root, "shell-count", "1")
		recorder := func(intent tools.MutationIntent) (func(string) error, error) {
			finish, err := engine.recordToolMutation(intent)
			if err != nil {
				return nil, err
			}
			if mode == "before" {
				os.Exit(42)
			}
			return func(status string) error {
				if mode == "persisted" {
					if err := finish(status); err != nil {
						return err
					}
				}
				os.Exit(42)
				return nil
			}, nil
		}
		tool := &tools.FilePatchTool{WorkspaceRoot: root}
		_, _ = tool.Execute(tools.WithMutationRecorder(t.Context(), recorder),
			json.RawMessage(`{"path":"target","find":"before","replace":"after"}`))
		t.Fatal("fixture did not exit at the requested boundary")
	}
	for _, tc := range []struct{ stage, status, content string }{
		{"before", "recovered unchanged", "before"},
		{"effect", "recovered applied", "after"},
		{"persisted", "completed", "after"},
	} {
		t.Run(tc.stage, func(t *testing.T) {
			root := t.TempDir()
			workerTestWrite(t, root, "target", "before")
			dbPath := filepath.Join(t.TempDir(), "session.db")
			store, err := session.NewStore(dbPath)
			if err != nil {
				t.Fatal(err)
			}
			defer store.Close()
			if _, err := store.CreateSessionWithWorkspace("recover", "", "", "", root); err != nil {
				t.Fatal(err)
			}
			cmd := exec.CommandContext(t.Context(), os.Args[0], "-test.run=^TestRunJournalReopensAfterProcessExit$")
			cmd.Env = append(os.Environ(), "PERRIN_TEST_JOURNAL_EXIT="+tc.stage, "PERRIN_TEST_JOURNAL_ROOT="+root, "PERRIN_TEST_JOURNAL_DB="+dbPath)
			var exitErr *exec.ExitError
			if out, err := cmd.CombinedOutput(); !errors.As(err, &exitErr) || exitErr.ExitCode() != 42 {
				t.Fatalf("child = %v: %s", err, out)
			}
			engine := &AgentLoop{Session: NewSessionWithStore("recover", "", "", store), WorkspaceRoot: t.TempDir()}
			if end, err := engine.startRun(); err != nil {
				t.Fatal(err)
			} else {
				end(nil)
			}
			if entries, err := store.JournalEntries("recover", engine.WorkspaceRoot, "tool", ""); err != nil || len(entries) != 0 {
				t.Fatalf("recovered another workspace: %+v, %v", entries, err)
			}
			engine.WorkspaceRoot, engine.recoveredSession = root, ""
			end, err := engine.startRun()
			if err != nil {
				t.Fatal(err)
			}
			end(nil)
			entries, err := store.JournalEntries("recover", root, "tool", "")
			if err != nil || len(entries) != 2 || entries[0].Status != "outcome unknown" || entries[1].Status != tc.status {
				t.Fatalf("journal = %+v, %v", entries, err)
			}
			workerTestRead(t, root, "target", tc.content)
			workerTestRead(t, root, "shell-count", "1")
			intent := tools.MutationIntent{Name: "shell_exec", Fingerprint: "fixture"}
			if _, err := engine.recordToolMutation(intent); err == nil {
				t.Fatal("uncertain shell action could be repeated")
			}
			if err := engine.RunTurn(t.Context(), "/recover retry "+entries[0].ID); err != nil {
				t.Fatal(err)
			}
			finish, err := engine.recordToolMutation(intent)
			if err != nil {
				t.Fatal(err)
			}
			if err := finish("completed"); err != nil {
				t.Fatal(err)
			}
		})
	}
}

func TestWorkerHandoffPreservesOrderAndSiblingOutcomes(t *testing.T) {
	registry := provider.NewRegistry()
	finishedFast := make(chan struct{})
	for _, name := range []string{"slow", "failed", "canceled"} {
		registry.Register(&orchMockProvider{
			name: name,
			reply: func(_ int, _ string, _ []provider.Message, _ []provider.ToolSpec) []provider.StreamChunk {
				switch name {
				case "slow":
					<-finishedFast
					return []provider.StreamChunk{{Delta: "Final answer", Done: true}}
				case "failed":
					return []provider.StreamChunk{{Err: errors.New("failed independently")}}
				default:
					return []provider.StreamChunk{{Err: context.Canceled}}
				}
			},
		})
	}
	engine := NewAgentLoop(registry, NewSession("test"), tools.NewRegistry(), tools.NewApprovalGate())
	engine.SetOrchestration(OrchestrationConfig{Enabled: true, MaxConcurrent: 3})
	engine.Observe = func(ev LoopEvent) {
		if ev.Subagent != nil && ev.Subagent.Role == "second" && ev.Subagent.Result != nil {
			close(finishedFast)
		}
	}
	results := engine.runWorkers(t.Context(), []subagentRequest{
		{Role: "first", Task: "Inspect A", Provider: "slow"},
		{Role: "second", Task: "Inspect B", Provider: "failed"},
		{Role: "third", Task: "Inspect C", Provider: "canceled"},
	})
	if len(results) != 3 || results[0].Role != "first" || results[0].Final != "Final answer" ||
		results[1].Role != "second" || results[1].Status != SubagentError ||
		!strings.Contains(results[1].Failure, "failed independently") ||
		results[2].Role != "third" || results[2].Status != SubagentCanceled {
		t.Fatalf("unordered or incorrect outcomes: %+v", results)
	}
}
