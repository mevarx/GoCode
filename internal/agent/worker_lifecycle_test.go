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
				}
				workerTestRead(t, root, "fixture.txt", "before\n")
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
	engine.runWorkers(t.Context(), []subagentRequest{
		{Role: "same-name", Task: "edit the fixture", Mode: "full", Provider: "fixture"},
		{Role: "same-name", Task: "edit the fixture independently", Mode: "full", Provider: "fixture"},
	})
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
	if ev := workerReviewResult(t, engine, "/worker show finished"); !strings.Contains(ev.Text, "completed") || !strings.Contains(ev.Text, "Old report") {
		t.Fatalf("legacy result was lost: %+v", ev)
	}
}
