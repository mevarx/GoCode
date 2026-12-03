package agent

import (
	"encoding/json"
	"fmt"
	"sort"
	"strings"
	"time"

	"github.com/mevarx/Perrin/internal/session"
	"github.com/mevarx/Perrin/internal/tools"
)

type workerPhase string

const (
	workerQueued         workerPhase = "queued"
	workerRunning        workerPhase = "running"
	workerInterrupted    workerPhase = "interrupted"
	workerAwaitingReview workerPhase = "awaiting review"
	workerCompleted      workerPhase = "completed"
	workerFailed         workerPhase = "failed"
	workerCanceled       workerPhase = "canceled"
	workerRejected       workerPhase = "rejected"
)

type savedWorker struct {
	ResultSchema json.RawMessage `json:",omitempty"`
	Result       WorkerResult
	Patch        *workerPatch
	Checkout     string `json:",omitempty"`
	Rejected     bool   `json:",omitempty"`
	status       string
	resumedFrom  *workerAttemptReference
}

type workerTransition struct {
	WorkerID      string                  `json:"worker_id"`
	AttemptID     string                  `json:"attempt_id"`
	RunID         string                  `json:"run_id,omitempty"`
	InputRevision string                  `json:"input_revision,omitempty"`
	Checkout      string                  `json:"checkout,omitempty"`
	ResumedFrom   *workerAttemptReference `json:"resumed_from,omitempty"`
	Phase         workerPhase             `json:"phase,omitempty"`
	Control       string                  `json:"control,omitempty"`
	Guidance      string                  `json:"guidance,omitempty"`
	At            time.Time               `json:"at"`
}

// workerAttemptReference preserves the old checkout and snapshot even for
// interrupted rows recorded before history included this information.
type workerAttemptReference struct {
	AttemptID     string `json:"attempt_id"`
	RunID         string `json:"run_id"`
	InputRevision string `json:"input_revision,omitempty"`
	Checkout      string `json:"checkout,omitempty"`
}

func terminalWorkerPhase(result WorkerResult, patch *workerPatch) workerPhase {
	switch {
	case patch != nil:
		return workerAwaitingReview
	case result.Status == SubagentDone:
		return workerCompleted
	case result.Status == SubagentCanceled:
		return workerCanceled
	default:
		return workerFailed
	}
}

func (a *AgentLoop) transitionWorker(worker savedWorker, phase workerPhase, expected string) error {
	worker.Result.Phase = phase
	worker.status = string(phase)
	result := worker.Result
	if result.resultContract != nil {
		worker.ResultSchema = result.resultContract.raw
		worker.Result.resultContract = nil
	}
	event := workerTransition{
		WorkerID: result.ID, AttemptID: result.AttemptID, RunID: result.RunID,
		InputRevision: result.InputRevision, ResumedFrom: worker.resumedFrom, Phase: phase, At: time.Now().UTC(),
	}
	if phase == workerInterrupted {
		event.Checkout = boundedWorkerText(worker.Checkout, 1024)
	}
	if store := a.journalStore(); store != nil {
		data, err := json.Marshal(worker)
		if err != nil {
			return err
		}
		eventData, err := json.Marshal(event)
		if err != nil {
			return err
		}
		return store.RecordWorkerTransition(a.Session.ID(), a.WorkspaceRoot,
			session.JournalEntry{ID: result.ID, RunID: result.RunID, Status: string(phase), Payload: data}, expected,
			session.JournalEntry{ID: session.GenerateID(), RunID: result.RunID, Status: result.ID, Payload: eventData})
	}
	a.workerMu.Lock()
	defer a.workerMu.Unlock()
	if a.workers == nil {
		a.workers = make(map[string]savedWorker)
	}
	if prior := a.workers[result.ID]; prior.status != expected {
		return fmt.Errorf("worker %s changed before transition to %s", result.ID, phase)
	}
	a.workers[result.ID] = worker
	a.workerEvents = append(a.workerEvents, event)
	return nil
}

func (a *AgentLoop) recordWorkerControl(result WorkerResult, req WorkerControlRequest) error {
	event := workerTransition{
		WorkerID: result.ID, AttemptID: result.AttemptID, RunID: result.RunID,
		At: time.Now().UTC(), Control: req.Action, Guidance: boundedWorkerText(req.Guidance, 3000),
	}
	if store := a.journalStore(); store != nil {
		data, err := json.Marshal(event)
		if err != nil {
			return err
		}
		return store.PutJournalEntry(a.Session.ID(), a.WorkspaceRoot, session.JournalEntry{
			ID: session.GenerateID(), RunID: result.RunID, Kind: "worker_event", Status: result.ID, Payload: data,
		})
	}
	a.workerMu.Lock()
	defer a.workerMu.Unlock()
	a.workerEvents = append(a.workerEvents, event)
	return nil
}

func (a *AgentLoop) saveWorker(result WorkerResult, patch *workerPatch) error {
	return a.transitionWorker(savedWorker{Result: result, Patch: patch}, terminalWorkerPhase(result, patch), string(result.Phase))
}

func decodeWorker(entry session.JournalEntry) (savedWorker, error) {
	var worker savedWorker
	if err := json.Unmarshal(entry.Payload, &worker); err != nil {
		return savedWorker{}, fmt.Errorf("read worker %s: %w", entry.ID, err)
	}
	worker.status = entry.Status
	// Older journal rows have only a terminal tool status in their payload.
	switch entry.Status {
	case string(workerQueued), string(workerRunning):
		worker.Result.Phase = workerPhase(entry.Status)
	case string(workerInterrupted):
		worker.Result.Phase, worker.Result.Status = workerInterrupted, SubagentInterrupted
	case string(workerRejected):
		worker.Result.Phase, worker.Rejected = workerRejected, true
	default:
		if worker.Result.Phase == "" {
			worker.Result.Phase = terminalWorkerPhase(worker.Result, worker.Patch)
		}
	}
	return worker, nil
}

func (a *AgentLoop) savedWorkers() ([]savedWorker, error) {
	if store := a.journalStore(); store != nil {
		entries, err := store.JournalEntries(a.Session.ID(), a.WorkspaceRoot, "worker", "")
		if err != nil {
			return nil, err
		}
		workers := make([]savedWorker, 0, len(entries))
		for _, entry := range entries {
			worker, err := decodeWorker(entry)
			if err != nil {
				return nil, err
			}
			workers = append(workers, worker)
		}
		return workers, nil
	}
	a.workerMu.Lock()
	defer a.workerMu.Unlock()
	workers := make([]savedWorker, 0, len(a.workers))
	for _, worker := range a.workers {
		workers = append(workers, worker)
	}
	sort.Slice(workers, func(i, j int) bool { return workers[i].Result.ID < workers[j].Result.ID })
	return workers, nil
}

func (a *AgentLoop) findWorker(id string, allowWorkerID bool) (savedWorker, error) {
	workers, err := a.savedWorkers()
	if err != nil {
		return savedWorker{}, err
	}
	for _, worker := range workers {
		if (allowWorkerID && worker.Result.ID == id) || (worker.Patch != nil && worker.Patch.ID == id) {
			return worker, nil
		}
	}
	return savedWorker{}, fmt.Errorf("worker or patch %q was not found in this session and workspace", id)
}

func (a *AgentLoop) workerHistory(workerID string) ([]workerTransition, error) {
	if store := a.journalStore(); store != nil {
		entries, err := store.JournalEntries(a.Session.ID(), a.WorkspaceRoot, "worker_event", workerID)
		if err != nil {
			return nil, err
		}
		events := make([]workerTransition, 0, len(entries))
		for _, entry := range entries {
			var event workerTransition
			if err := json.Unmarshal(entry.Payload, &event); err != nil {
				return nil, err
			}
			events = append(events, event)
		}
		return events, nil
	}
	a.workerMu.Lock()
	defer a.workerMu.Unlock()
	events := make([]workerTransition, 0)
	for _, event := range a.workerEvents {
		if event.WorkerID == workerID {
			events = append(events, event)
		}
	}
	return events, nil
}

func (a *AgentLoop) recoverWorkers(store *session.SessionStore) error {
	for _, phase := range []workerPhase{workerQueued, workerRunning} {
		entries, err := store.JournalEntries(a.Session.ID(), a.WorkspaceRoot, "worker", string(phase))
		if err != nil {
			return err
		}
		for _, entry := range entries {
			worker, err := decodeWorker(entry)
			if err != nil {
				return err
			}
			worker.Result.Status = SubagentInterrupted
			worker.Result.Failure = "Perrin exited before the worker recorded a final result."
			if err := a.transitionWorker(worker, workerInterrupted, entry.Status); err != nil {
				return err
			}
		}
	}
	return nil
}

func workerTaskSummary(worker savedWorker) string {
	r := worker.Result
	parts := []string{compactWorkerSummary([]WorkerResult{r}), "Lifecycle: " + string(r.Phase)}
	if r.Mode != "" {
		parts = append(parts, "Mode: "+r.Mode)
	}
	if r.AttemptID != "" {
		parts = append(parts, "Attempt: "+r.AttemptID)
	}
	if r.InputRevision != "" {
		parts = append(parts, "Input snapshot: "+r.InputRevision)
	}
	if r.Task != "" {
		parts = append(parts, "Task: "+boundedWorkerText(r.Task, 3000))
	}
	if r.Phase == workerInterrupted {
		if worker.Checkout != "" {
			parts = append(parts, "Last checkout: "+boundedWorkerText(worker.Checkout, 1024))
		}
		if r.hasResumeInput() {
			parts = append(parts, "Start a fresh attempt with /worker resume "+r.ID)
		}
	}
	text, _ := tools.RedactToolOutput(strings.Join(parts, "\n"))
	return text
}

func workerResultData(result WorkerResult) json.RawMessage {
	result.Task = boundedWorkerText(result.Task, 3000)
	result.Role = boundedWorkerText(result.Role, 256)
	result.Provider = boundedWorkerText(result.Provider, 256)
	result.Model = boundedWorkerText(result.Model, 256)
	data, _ := json.Marshal(result)
	return data
}
