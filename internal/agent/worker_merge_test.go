package agent

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/mevarx/Perrin/internal/session"
	"github.com/mevarx/Perrin/internal/tools"
)

const (
	mergeBase   = "top=old\nline2\nline3\nline4\nline5\nline6\nbottom=old\n"
	mergeWorker = "top=old\nline2\nline3\nline4\nline5\nline6\nbottom=worker\n"
	mergeParent = "top=parent\nline2\nline3\nline4\nline5\nline6\nbottom=old\n"
	mergeResult = "top=parent\nline2\nline3\nline4\nline5\nline6\nbottom=worker\n"
)

func saveWorkerFixture(t *testing.T, engine *AgentLoop, files map[string]string) string {
	t.Helper()
	baseline, err := captureWorkerBaseline(t.Context(), engine.WorkspaceRoot, nil)
	if err != nil {
		t.Fatal(err)
	}
	dir, tree, err := baseline.checkout(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(dir)
	for path, content := range files {
		workerTestWrite(t, dir, path, content)
	}
	patch, err := baseline.collect(t.Context(), dir, tree)
	if err != nil || patch == nil {
		t.Fatalf("collect worker patch: %v, %v", patch, err)
	}
	if err := engine.saveWorker(WorkerResult{ID: "worker", Status: SubagentDone, PatchID: patch.ID}, patch); err != nil {
		t.Fatal(err)
	}
	return patch.ID
}

func workerReviewResult(t *testing.T, engine *AgentLoop, command string) LoopEvent {
	t.Helper()
	var result LoopEvent
	engine.Observe = func(event LoopEvent) {
		if event.Kind == EventToolResult {
			result = event
		}
	}
	if err := engine.RunTurn(t.Context(), command); err != nil {
		t.Fatal(err)
	}
	if result.Kind != EventToolResult {
		t.Fatalf("missing worker result for %q", command)
	}
	return result
}

func TestWorkerApprovalRejectsChangesAfterEffectivePreview(t *testing.T) {
	root := workerTestRepo(t, map[string]string{"fixture.txt": mergeBase})
	gate := tools.NewApprovalGateWithPermissions(nil, nil)
	engine := NewAgentLoop(nil, NewSession("test"), tools.NewRegistry(), gate)
	engine.WorkspaceRoot = root
	id := saveWorkerFixture(t, engine, map[string]string{"fixture.txt": mergeWorker})
	// Change a line visible as context in the effective preview.
	const current = "top=old\nline2\nline3\nline4\nparent context\nline6\nbottom=old\n"
	const edited = "top=late\nline2\nline3\nline4\nparent context\nline6\nbottom=old\n"
	workerTestWrite(t, root, "fixture.txt", current)
	gate.OnPresentChoice = func(_ string, _ json.RawMessage, preview string) (tools.ApprovalChoice, error) {
		if !strings.Contains(preview, " parent context") || !strings.Contains(preview, "+bottom=worker") {
			return tools.ApprovalDeny, fmt.Errorf("wrong effective preview: %s", preview)
		}
		err := os.WriteFile(filepath.Join(root, "fixture.txt"), []byte(edited), 0o644)
		return tools.ApprovalGrantExact, err
	}
	if result := workerReviewResult(t, engine, "/worker accept "+id); !result.IsError || !strings.Contains(result.Text, "fresh approval") {
		t.Fatalf("expected stale approval error, got %+v", result)
	}
	workerTestRead(t, root, "fixture.txt", edited)
	if gate.SessionGrantCount() != 0 {
		t.Fatal("worker approval became a reusable session grant")
	}
	gate.OnPresentChoice = func(_ string, _ json.RawMessage, _ string) (tools.ApprovalChoice, error) {
		return tools.ApprovalOnce, nil
	}
	// A prepared call must keep its own snapshot when another call to the
	// same registered tool is approved before either one executes.
	tool := &workerPatchTool{loop: engine, apply: true}
	args, err := json.Marshal(map[string]string{"patch_id": id})
	if err != nil {
		t.Fatal(err)
	}
	first, err := gate.PrepareWithID(t.Context(), tool, args, "first")
	if err != nil {
		t.Fatal(err)
	}
	newer := strings.Replace(edited, "top=late", "top=newer", 1)
	workerTestWrite(t, root, "fixture.txt", newer)
	second, err := gate.PrepareWithID(t.Context(), tool, args, "second")
	if err != nil {
		t.Fatal(err)
	}
	if result, err := first(t.Context()); err != nil || !strings.Contains(result.Error, "fresh approval") {
		t.Fatalf("first call lost its preview: %+v, %v", result, err)
	}
	workerTestRead(t, root, "fixture.txt", newer)
	if result, err := second(t.Context()); err != nil || result.Error != "" {
		t.Fatalf("fresh approval failed: %+v, %v", result, err)
	}
	workerTestRead(t, root, "fixture.txt", strings.Replace(newer, "bottom=old", "bottom=worker", 1))
}

func TestWorkerPatchConflictRemainsReviewable(t *testing.T) {
	for _, tc := range []struct{ name, base, worker, parent, conflict string }{
		{"overlap", mergeBase, mergeWorker, strings.Replace(mergeBase, "bottom=old", "bottom=parent", 1), "<<<<<<< parent"},
		{"binary", "original\x00", "worker\x00", "parent\x00", "is not a regular text edit"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root := workerTestRepo(t, map[string]string{"fixture.txt": tc.base, "other.txt": "before\n"})
			gate := tools.NewApprovalGateWithPermissions([]string{"apply_worker_patch"}, nil)
			engine := NewAgentLoop(nil, NewSession("test"), tools.NewRegistry(), gate)
			engine.WorkspaceRoot = root
			id := saveWorkerFixture(t, engine, map[string]string{"fixture.txt": tc.worker, "other.txt": "after\n"})
			workerTestWrite(t, root, "fixture.txt", tc.parent)
			index := workerTestGit(t, root, "ls-files", "--stage")
			if result := workerReviewResult(t, engine, "/worker show "+id); result.IsError || !strings.Contains(result.Text, tc.conflict) || result.Diff == "" {
				t.Fatalf("missing conflict review: %+v", result)
			}
			if result := workerReviewResult(t, engine, "/worker accept "+id); !result.IsError || !strings.Contains(result.Text, tc.conflict) {
				t.Fatalf("expected conflict, got %+v", result)
			}
			workerTestRead(t, root, "fixture.txt", tc.parent)
			workerTestRead(t, root, "other.txt", "before\n")
			if got := workerTestGit(t, root, "ls-files", "--stage"); got != index {
				t.Fatalf("index changed: %s", got)
			}
		})
	}
}

func TestWorkerApplyRecoversPartialEffectivePatch(t *testing.T) {
	if id := os.Getenv("PERRIN_TEST_PARTIAL_WORKER_ID"); id != "" {
		root, db := os.Getenv("PERRIN_TEST_PARTIAL_WORKER_ROOT"), os.Getenv("PERRIN_TEST_PARTIAL_WORKER_DB")
		store, err := session.NewStore(db)
		if err != nil {
			t.Fatal(err)
		}
		engine := &AgentLoop{WorkspaceRoot: root, Session: NewSessionWithStore("merge", "", "", store)}
		if _, err := engine.startRun(); err != nil {
			t.Fatal(err)
		}
		lock, err := store.LockWorkerApply(root)
		if err != nil {
			t.Fatal(err)
		}
		defer lock.Close()
		worker, err := engine.workerForPatch(id)
		if err != nil {
			t.Fatal(err)
		}
		effective, err := engine.prepareWorkerPatch(t.Context(), worker.Patch)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := engine.claimMutation(id, "apply", effective.applyIntent()); err != nil {
			t.Fatal(err)
		}
		handle, err := os.OpenRoot(root)
		if err != nil {
			t.Fatal(err)
		}
		var dirs []string
		if err := replacePatchFile(handle, effective.Files[0], &dirs); err != nil {
			t.Fatal(err)
		}
		os.Exit(42)
	}

	for _, diverged := range []bool{false, true} {
		t.Run(fmt.Sprintf("diverged=%t", diverged), func(t *testing.T) {
			root := workerTestRepo(t, map[string]string{"a.txt": mergeBase, "b.txt": "before\n", "user.txt": "clean\n"})
			db := filepath.Join(t.TempDir(), "session.db")
			store, err := session.NewStore(db)
			if err != nil {
				t.Fatal(err)
			}
			defer store.Close()
			if _, err := store.CreateSessionWithWorkspace("merge", "", "", "", root); err != nil {
				t.Fatal(err)
			}
			gate := tools.NewApprovalGateWithPermissions([]string{"apply_worker_patch"}, nil)
			engine := NewAgentLoop(nil, NewSessionWithStore("merge", "", "", store), tools.NewRegistry(), gate)
			engine.WorkspaceRoot = root
			id := saveWorkerFixture(t, engine, map[string]string{"a.txt": mergeWorker, "b.txt": "after\n"})
			workerTestWrite(t, root, "a.txt", mergeParent)
			workerTestGit(t, root, "add", "--", "a.txt")
			workerTestWrite(t, root, "user.txt", "unrelated dirty content\n")
			index := workerTestGit(t, root, "ls-files", "--stage")
			cmd := exec.CommandContext(t.Context(), os.Args[0], "-test.run=^TestWorkerApplyRecoversPartialEffectivePatch$")
			cmd.Env = append(os.Environ(), "PERRIN_TEST_PARTIAL_WORKER_ID="+id, "PERRIN_TEST_PARTIAL_WORKER_ROOT="+root, "PERRIN_TEST_PARTIAL_WORKER_DB="+db)
			var exitErr *exec.ExitError
			if out, err := cmd.CombinedOutput(); !errors.As(err, &exitErr) || exitErr.ExitCode() != 42 {
				t.Fatalf("child exit = %v: %s", err, out)
			}
			workerTestRead(t, root, "a.txt", mergeResult)
			workerTestRead(t, root, "b.txt", "before\n")
			if diverged {
				workerTestWrite(t, root, "b.txt", "edited after crash\n")
			}
			review := workerReviewResult(t, engine, "/worker show "+id)
			if diverged {
				if !strings.Contains(review.Text, "outcome unknown") {
					t.Fatalf("expected unknown outcome: %+v", review)
				}
				workerTestRead(t, root, "a.txt", mergeResult)
				workerTestRead(t, root, "b.txt", "edited after crash\n")
			} else {
				if !strings.Contains(review.Text, "recovered rolled back") {
					t.Fatalf("expected rollback: %+v", review)
				}
				workerTestRead(t, root, "a.txt", mergeParent)
				workerTestRead(t, root, "b.txt", "before\n")
				if result := workerReviewResult(t, engine, "/worker accept "+id); result.IsError {
					t.Fatalf("approved retry failed: %+v", result)
				}
				workerTestRead(t, root, "a.txt", mergeResult)
				workerTestRead(t, root, "b.txt", "after\n")
			}
			workerTestRead(t, root, "user.txt", "unrelated dirty content\n")
			if got := workerTestGit(t, root, "ls-files", "--stage"); got != index {
				t.Fatalf("index changed: %s", got)
			}
		})
	}
}
