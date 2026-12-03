package agent

import (
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/mevarx/Perrin/internal/provider"
	"github.com/mevarx/Perrin/internal/session"
	"github.com/mevarx/Perrin/internal/tools"
)

func TestWorkerLifecycleSurvivesProcessExit(t *testing.T) {
	if stage := os.Getenv("PERRIN_TEST_WORKER_EXIT"); stage != "" {
		crashWorkerLifecycleFixture(t, stage)
		t.Fatal("fixture did not exit")
	}
	for _, stage := range []string{"generation", "write", "review"} {
		t.Run(stage, func(t *testing.T) {
			root := workerTestRepo(t, map[string]string{"fixture.txt": "before\n"})
			db := filepath.Join(t.TempDir(), "session.db")
			store, err := session.NewStore(db)
			if err != nil {
				t.Fatal(err)
			}
			defer store.Close()
			if _, err := store.CreateSessionWithWorkspace("lifecycle", "", "", "", root); err != nil {
				t.Fatal(err)
			}
			scratch := t.TempDir()
			cmd := exec.CommandContext(t.Context(), os.Args[0], "-test.run=^TestWorkerLifecycleSurvivesProcessExit$")
			cmd.Env = append(os.Environ(),
				"PERRIN_TEST_WORKER_EXIT="+stage, "PERRIN_TEST_WORKER_ROOT="+root, "PERRIN_TEST_WORKER_DB="+db,
				"TMPDIR="+scratch, "TEMP="+scratch, "TMP="+scratch)
			var exitErr *exec.ExitError
			if out, err := cmd.CombinedOutput(); !errors.As(err, &exitErr) || exitErr.ExitCode() != 42 {
				t.Fatalf("child exit = %v: %s", err, out)
			}

			reopen := func() *AgentLoop {
				gate := tools.NewApprovalGateWithPermissions([]string{"apply_worker_patch"}, nil)
				engine := NewAgentLoop(nil, NewSessionWithStore("lifecycle", "", "", store), tools.NewRegistry(), gate)
				engine.WorkspaceRoot = root
				return engine
			}
			engine := reopen()
			var listing string
			engine.Observe = func(event LoopEvent) {
				if event.Kind == EventNotice && strings.Contains(event.Text, "same-name") {
					listing = event.Text
				}
			}
			if err := engine.RunTurn(t.Context(), "/worker list"); err != nil {
				t.Fatal(err)
			}
			workers, err := engine.savedWorkers()
			if err != nil || len(workers) != 2 {
				t.Fatalf("workers = %+v, %v", workers, err)
			}
			if workers[0].Result.ID == workers[1].Result.ID || workers[0].Result.AttemptID == workers[1].Result.AttemptID {
				t.Fatalf("same-name workers share identity: %+v", workers)
			}
			var started savedWorker
			for _, worker := range workers {
				r := worker.Result
				if !strings.Contains(listing, r.ID) || r.ID == "" || r.AttemptID == "" ||
					r.RunID == "" || r.SessionID != "lifecycle" || r.Task == "" || r.Mode != "full" {
					t.Fatalf("worker identity missing: %+v, list %q", r, listing)
				}
				history, err := engine.workerHistory(r.ID)
				if err != nil {
					t.Fatal(err)
				}
				want := []workerPhase{workerQueued}
				if r.InputRevision != "" {
					started = worker
					want = append(want, workerRunning)
				}
				phase := workerInterrupted
				if worker.Patch != nil {
					phase = workerAwaitingReview
				}
				want = append(want, phase)
				var got []workerPhase
				for _, event := range history {
					if event.WorkerID != r.ID || event.AttemptID != r.AttemptID || event.At.IsZero() {
						t.Fatalf("wrong lifecycle event: %+v", event)
					}
					got = append(got, event.Phase)
				}
				if !slices.Equal(got, want) || r.Phase != phase {
					t.Fatalf("history %v, worker phase %q, want %v", got, r.Phase, want)
				}
			}
			if started.Result.ID == "" {
				t.Fatal("no running attempt was captured")
			}
			workerTestRead(t, root, "fixture.txt", "before\n")

			// Reopening a second time must not duplicate interruption events
			// or replay an attempted child write.
			engine = reopen()
			show := workerReviewResult(t, engine, "/worker show "+started.Result.ID)
			history := workerReviewResult(t, engine, "/worker history "+started.Result.ID)
			if !strings.Contains(show.Text, started.Result.AttemptID) || !strings.Contains(show.Text, started.Result.Task) ||
				!strings.Contains(show.Text, started.Result.InputRevision) {
				t.Fatalf("stored task is not discoverable: %+v", show)
			}
			if stage != "review" {
				if strings.Count(history.Text, "interrupted") != 1 || started.Patch != nil {
					t.Fatalf("unexpected restart result: %+v", history)
				}
				if stage == "write" {
					if started.Checkout == "" || !strings.Contains(show.Text, started.Checkout) {
						t.Fatalf("last checkout is not discoverable: %+v", show)
					}
					workerTestRead(t, started.Checkout, "fixture.txt", "after\n")
					workerTestRead(t, root, "fixture.txt", "before\n")
					testResumeWorkerFromFreshSnapshot(t, store, reopen, started)
				} else {
					workerTestRead(t, root, "fixture.txt", "before\n")
				}
				return
			}
			if started.Patch == nil || !strings.Contains(show.Diff, "+after") {
				t.Fatalf("review did not survive restart: %+v", show)
			}
			for attempt := range 2 {
				engine = reopen()
				result := workerReviewResult(t, engine, "/worker accept "+started.Patch.ID)
				if result.IsError || (attempt == 1 && !strings.Contains(result.Text, "already applied")) {
					t.Fatalf("resume approval %d: %+v", attempt, result)
				}
			}
			workerTestRead(t, root, "fixture.txt", "after\n")
			applies, err := store.JournalEntries("lifecycle", root, "apply", "completed")
			if err != nil || len(applies) != 1 || applies[0].ID != started.Patch.ID {
				t.Fatalf("expected one completed mutation: %+v, %v", applies, err)
			}
		})
	}
}

const lifecycleResultSchema = `{"type":"object","properties":{"updated":{"const":true}},"required":["updated"]}`

func testResumeWorkerFromFreshSnapshot(t *testing.T, store *session.SessionStore, reopen func() *AgentLoop, prior savedWorker) {
	t.Helper()
	if len(prior.ResultSchema) == 0 {
		t.Fatal("interrupted worker lost its result schema")
	}
	engine := reopen()
	root := engine.WorkspaceRoot
	registry := provider.NewRegistry()
	registry.Register(&orchMockProvider{
		name: prior.Result.Provider,
		reply: func(i int, model string, history []provider.Message, _ []provider.ToolSpec) []provider.StreamChunk {
			if model != prior.Result.Model {
				return []provider.StreamChunk{{Err: errors.New("resume changed the saved model")}}
			}
			if i == 0 {
				if len(history) == 0 || history[len(history)-1].Content != prior.Result.Task {
					return []provider.StreamChunk{{Err: errors.New("resume changed the saved task")}}
				}
				if !strings.Contains(history[0].Content, "<result_schema>") {
					return []provider.StreamChunk{{Err: errors.New("resume lost the result schema prompt")}}
				}
				return []provider.StreamChunk{{ToolCalls: []provider.ToolCall{{
					ID: "resumed-edit", Name: "file_patch",
					Args: json.RawMessage(`{"path":"fixture.txt","find":"latest","replace":"resumed"}`),
				}}}}
			}
			return []provider.StreamChunk{{Delta: `{"updated":true}`}, {Done: true}}
		},
	})
	engine.Registry = registry
	if err := engine.ToolRegistry.Register(&tools.FilePatchTool{WorkspaceRoot: root}); err != nil {
		t.Fatal(err)
	}
	engine.Approval.SetPermissions([]string{"file_patch", "apply_worker_patch"}, nil)
	command := "/worker resume " + prior.Result.ID
	if result := workerReviewResult(t, engine, command); !result.IsError || !strings.Contains(result.Text, "isolated writing is disabled") {
		t.Fatalf("resume bypassed isolation settings: %+v", result)
	}
	engine.WorkerSettings.Isolated = true
	workerTestWrite(t, root, "fixture.txt", "staged\n")
	workerTestGit(t, root, "add", "--", "fixture.txt")
	workerTestWrite(t, root, "fixture.txt", "latest\n")
	index := workerTestGit(t, root, "ls-files", "--stage")

	res := workerReviewResult(t, engine, command)
	var attempt WorkerResult
	if res.IsError || json.Unmarshal(res.Data, &attempt) != nil ||
		attempt.ID != prior.Result.ID || attempt.AttemptID == "" || attempt.AttemptID == prior.Result.AttemptID ||
		attempt.RunID == prior.Result.RunID || attempt.Phase != workerAwaitingReview || attempt.PatchID == "" ||
		attempt.InputRevision == "" || attempt.InputRevision == prior.Result.InputRevision ||
		string(attempt.ResultJSON) != `{"updated":true}` {
		t.Fatalf("invalid resumed attempt: %+v (%+v)", res, attempt)
	}
	inspected := workerReviewResult(t, reopen(), "/worker show "+attempt.ID)
	var stored WorkerResult
	if inspected.IsError || json.Unmarshal(inspected.Data, &stored) != nil || string(stored.ResultJSON) != string(attempt.ResultJSON) {
		t.Fatalf("structured result was lost on reopen: %+v", inspected)
	}
	workerTestRead(t, prior.Checkout, "fixture.txt", "after\n")
	workerTestRead(t, root, "fixture.txt", "latest\n")
	if result := workerReviewResult(t, reopen(), command); !result.IsError || !strings.Contains(result.Text, "awaiting review") {
		t.Fatalf("duplicate resume = %+v", result)
	}
	events, err := reopen().workerHistory(attempt.ID)
	if err != nil || len(events) != 6 {
		t.Fatalf("history = %+v, %v", events, err)
	}
	if queued := events[3]; queued.Phase != workerQueued || queued.AttemptID != attempt.AttemptID || queued.RunID != attempt.RunID ||
		queued.ResumedFrom == nil || queued.ResumedFrom.AttemptID != prior.Result.AttemptID || queued.ResumedFrom.Checkout != prior.Checkout {
		t.Fatalf("resume lineage was lost: %+v", queued)
	}
	for i := range 2 {
		result := workerReviewResult(t, reopen(), "/worker accept "+attempt.PatchID)
		if result.IsError || (i == 1 && !strings.Contains(result.Text, "already applied")) {
			t.Fatalf("resumed patch approval %d: %+v", i, result)
		}
	}
	workerTestRead(t, root, "fixture.txt", "resumed\n")
	if got := workerTestGit(t, root, "ls-files", "--stage"); got != index {
		t.Fatalf("index changed: %s", got)
	}
	applies, err := store.JournalEntries("lifecycle", root, "apply", "completed")
	if err != nil || len(applies) != 1 || applies[0].ID != attempt.PatchID {
		t.Fatalf("expected exactly one resumed mutation: %+v, %v", applies, err)
	}
}

func crashWorkerLifecycleFixture(t *testing.T, stage string) {
	t.Helper()
	root := os.Getenv("PERRIN_TEST_WORKER_ROOT")
	store, err := session.NewStore(os.Getenv("PERRIN_TEST_WORKER_DB"))
	if err != nil {
		t.Fatal(err)
	}
	registry := provider.NewRegistry()
	registry.Register(&orchMockProvider{
		name: "fixture",
		reply: func(i int, _ string, _ []provider.Message, _ []provider.ToolSpec) []provider.StreamChunk {
			if stage == "generation" {
				os.Exit(42)
			}
			if i == 0 {
				return []provider.StreamChunk{{ToolCalls: []provider.ToolCall{{
					ID: "write", Name: "file_patch",
					Args: json.RawMessage(`{"path":"fixture.txt","find":"before","replace":"after"}`),
				}}}}
			}
			if stage == "write" {
				os.Exit(42)
			}
			return []provider.StreamChunk{{Delta: "Ready for review."}, {Done: true}}
		},
	})
	toolRegistry := tools.NewRegistry()
	if err := toolRegistry.Register(&tools.FilePatchTool{WorkspaceRoot: root}); err != nil {
		t.Fatal(err)
	}
	gate := tools.NewApprovalGateWithPermissions([]string{"file_patch"}, nil)
	engine := NewAgentLoop(registry, NewSessionWithStore("lifecycle", "fixture", "model", store), toolRegistry, gate)
	engine.WorkspaceRoot = root
	engine.WorkerSettings.Isolated = true
	engine.SetOrchestration(OrchestrationConfig{Enabled: true, MaxConcurrent: 1})
	if _, err := engine.startRun(); err != nil {
		t.Fatal(err)
	}
	engine.Observe = func(event LoopEvent) {
		if stage == "review" && event.Subagent != nil && event.Subagent.Result != nil && event.Subagent.Result.PatchID != "" {
			os.Exit(42)
		}
	}
	tasks := []subagentRequest{
		{Role: "same-name", Task: "edit the fixture", Mode: "full", Provider: "fixture"},
		{Role: "same-name", Task: "edit the fixture independently", Mode: "full", Provider: "fixture"},
	}
	if stage == "write" {
		for i := range tasks {
			tasks[i].ResultSchema = json.RawMessage(lifecycleResultSchema)
		}
	}
	engine.runWorkers(t.Context(), tasks)
}

func TestWorkerLifecycleReadsLegacyRows(t *testing.T) {
	root := workerTestRepo(t, map[string]string{"fixture.txt": "before\n"})
	store, err := session.NewStore(filepath.Join(t.TempDir(), "session.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	if _, err := store.CreateSessionWithWorkspace("legacy", "", "", "", root); err != nil {
		t.Fatal(err)
	}
	legacy := []session.JournalEntry{
		{ID: "unfinished", Kind: "worker", Status: "running", Payload: json.RawMessage(`{"Result":{"id":"unfinished","task":"Inspect old code","status":"error"}}`)},
		{ID: "finished", Kind: "worker", Status: "done", Payload: json.RawMessage(`{"Result":{"id":"finished","task":"Review old code","status":"done","final":"Old report"}}`)},
	}
	for _, entry := range legacy {
		if err := store.PutJournalEntry("legacy", root, entry); err != nil {
			t.Fatal(err)
		}
	}
	engine := NewAgentLoop(nil, NewSessionWithStore("legacy", "", "", store), tools.NewRegistry(), tools.NewApprovalGate())
	engine.WorkspaceRoot = root
	if ev := workerReviewResult(t, engine, "/worker show unfinished"); !strings.Contains(ev.Text, "interrupted") || !strings.Contains(ev.Text, "Inspect old code") {
		t.Fatalf("legacy running worker was lost: %+v", ev)
	}
	if ev := workerReviewResult(t, engine, "/worker resume unfinished"); !ev.IsError || !strings.Contains(ev.Text, "missing recorded") {
		t.Fatalf("incomplete legacy task resumed: %+v", ev)
	}
	if ev := workerReviewResult(t, engine, "/worker show finished"); !strings.Contains(ev.Text, "completed") || !strings.Contains(ev.Text, "Old report") {
		t.Fatalf("legacy result was lost: %+v", ev)
	}
}
