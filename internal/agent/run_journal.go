package agent

import (
	"encoding/json"
	"fmt"
	"os"
	"strings"

	"github.com/mevarx/Perrin/internal/provider"
	"github.com/mevarx/Perrin/internal/session"
	"github.com/mevarx/Perrin/internal/tools"
)

func (a *AgentLoop) journalStore() *session.SessionStore {
	if a.Session == nil || a.Session.ID() == "" || a.WorkspaceRoot == "" {
		return nil
	}
	return a.Session.Store()
}

func (a *AgentLoop) startRun() (func(error), error) {
	a.runID = session.GenerateID()
	store := a.journalStore()
	if store == nil {
		return nil, nil
	}
	sessionID, workspace, runID := a.Session.ID(), a.WorkspaceRoot, a.runID
	lock, err := store.LockJournalSession(sessionID, workspace)
	if err != nil {
		return nil, err
	}
	if a.recoveredSession != a.Session.ID() {
		if err := a.recoverRunJournal(store); err != nil {
			_ = lock.Close()
			return nil, err
		}
		a.recoveredSession = a.Session.ID()
	}
	err = store.PutJournalEntry(sessionID, workspace, session.JournalEntry{
		ID: runID, RunID: runID, Kind: "run", Status: "running",
	})
	if err != nil {
		_ = lock.Close()
		return nil, err
	}
	return func(err error) {
		defer lock.Close()
		status := "completed"
		if err != nil {
			status = "interrupted"
		}
		if err := store.FinishJournalEntry(sessionID, workspace, runID, "running", status); err != nil {
			a.emit(LoopEvent{Kind: EventError, Text: fmt.Sprintf("Could not persist the run outcome: %v", err)})
		}
	}, nil
}

func (a *AgentLoop) mutationRecorder() tools.MutationRecorder {
	if a.workerMutationRecorder != nil {
		return a.workerMutationRecorder
	}
	return a.recordToolMutation
}

func (a *AgentLoop) recordToolMutation(intent tools.MutationIntent) (func(string) error, error) {
	if store := a.journalStore(); store != nil && intent.Fingerprint != "" {
		entries, err := store.JournalEntries(a.Session.ID(), a.WorkspaceRoot, "tool", "outcome unknown")
		if err != nil {
			return nil, err
		}
		for _, entry := range entries {
			var previous tools.MutationIntent
			if err := json.Unmarshal(entry.Payload, &previous); err != nil {
				return nil, err
			}
			if previous.Name == intent.Name && previous.Fingerprint == intent.Fingerprint {
				return nil, fmt.Errorf("operation %s has an unknown outcome; the user can authorize another attempt with /recover retry %s", entry.ID, entry.ID)
			}
		}
	}
	return a.claimMutation(session.GenerateID(), "tool", intent)
}

func (a *AgentLoop) claimMutation(id, kind string, intent any) (func(string) error, error) {
	store := a.journalStore()
	if store == nil {
		return func(string) error { return nil }, nil
	}
	payload, err := json.Marshal(intent)
	if err != nil {
		return nil, err
	}
	sessionID, root := a.Session.ID(), a.WorkspaceRoot
	started, err := store.StartJournalEntry(sessionID, root, session.JournalEntry{
		ID: id, RunID: a.runID, Kind: kind, Status: "pending", Payload: payload,
	})
	if err != nil {
		return nil, err
	}
	if !started {
		return nil, fmt.Errorf("operation %s is already recorded or another apply is pending", id)
	}
	return func(status string) error {
		return store.FinishJournalEntry(sessionID, root, id, "pending", status)
	}, nil
}

func (a *AgentLoop) recoverRunJournal(store *session.SessionStore) error {
	sessionID, workspace := a.Session.ID(), a.WorkspaceRoot
	entries, err := store.JournalEntries(sessionID, workspace, "", "pending")
	if err != nil {
		return err
	}
	var applyLock *os.File
	for _, entry := range entries {
		if entry.Kind != "tool" && entry.Kind != "apply" {
			continue
		}
		var intent workerApplyIntent
		if err := json.Unmarshal(entry.Payload, &intent); err != nil {
			return fmt.Errorf("read operation %s: %w", entry.ID, err)
		}
		status := "outcome unknown"
		if entry.Kind == "apply" && len(intent.Rollback) > 0 {
			if applyLock == nil {
				applyLock, err = store.LockWorkerApply(workspace)
				if err != nil {
					return err
				}
				defer applyLock.Close()
			}
			status = a.recoverWorkerApply(intent)
		} else if len(intent.Files) > 0 {
			status = reconcileFiles(workspace, intent.Files)
		}
		if err := store.FinishJournalEntry(sessionID, workspace, entry.ID, "pending", status); err != nil {
			return err
		}
	}
	running, err := store.JournalEntries(sessionID, workspace, "run", "running")
	if err != nil {
		return err
	}
	for _, entry := range running {
		if err := store.FinishJournalEntry(sessionID, workspace, entry.ID, "running", "interrupted"); err != nil {
			return err
		}
	}
	return a.recoverWorkers(store)
}

func (a *AgentLoop) reportRecoveredMutations(addToHistory bool) {
	store := a.journalStore()
	if store == nil {
		return
	}
	entries, err := store.JournalEntries(a.Session.ID(), a.WorkspaceRoot, "", "")
	if err != nil {
		a.emit(LoopEvent{Kind: EventError, Text: fmt.Sprintf("Could not read recovery history: %v", err)})
		return
	}
	var notices []string
	var retryTool, retryWorker, inspectWorker bool
	for _, entry := range entries {
		if entry.Kind == "worker" && entry.Status == string(workerInterrupted) {
			notices = append(notices, "worker "+entry.ID+" interrupted")
			inspectWorker = true
			continue
		}
		switch entry.Status {
		case "recovered applied", "recovered unchanged", "recovered rolled back", "outcome unknown":
			var intent tools.MutationIntent
			if json.Unmarshal(entry.Payload, &intent) != nil {
				continue
			}
			detail := fmt.Sprintf("%s (%s): %s", intent.Name, entry.ID, entry.Status)
			if intent.Summary != "" {
				detail += " — " + intent.Summary
			}
			notices = append(notices, detail)
			retryTool = retryTool || entry.Kind == "tool" && entry.Status == "outcome unknown"
			retryWorker = retryWorker || entry.Kind == "apply" && (entry.Status == "recovered unchanged" || entry.Status == "recovered rolled back")
		}
	}
	if len(notices) > 0 {
		text := "Interrupted operations: " + strings.Join(notices, "\n")
		if retryTool {
			text += "\nUse /recover retry ID to authorize a fresh tool attempt after review."
		}
		if retryWorker {
			text += "\nUse /worker show ID to review a recovered patch before accepting again."
		}
		if inspectWorker {
			text += "\nUse /worker list to find interrupted tasks and /worker show ID to inspect their attempts."
		}
		a.emit(LoopEvent{Kind: EventNotice, Text: text})
		if addToHistory {
			a.Session.AddMessage(provider.Message{Role: "user", Content: "[Perrin recovery] " + text +
				"\nAsk the user for an explicit decision before retrying any uncertain operation."})
		}
	}
}

func reconcileFiles(workspace string, changes []tools.FileChange) string {
	root, err := os.OpenRoot(workspace)
	if err != nil {
		return "outcome unknown"
	}
	defer root.Close()
	allBefore, allAfter := true, true
	for _, change := range changes {
		file, err := readWorkspaceFile(root, change.Path, maxWorkerSnapshotBytes)
		if err != nil {
			return "outcome unknown"
		}
		state := file.state()
		allBefore = allBefore && state == change.Before
		// For a new file, the process umask may have changed the mode.
		if !change.Before.Exists && state.Exists && change.After.Exists {
			state.Mode = change.After.Mode
		}
		allAfter = allAfter && state == change.After
	}
	switch {
	case allAfter:
		return "recovered applied"
	case allBefore:
		return "recovered unchanged"
	default:
		return "outcome unknown"
	}
}

func (a *AgentLoop) recoveryCommand(args []string) CommandResult {
	if len(args) == 0 {
		a.reportRecoveredMutations(false)
		return CommandResult{Handled: true}
	}
	if len(args) != 2 || args[0] != "retry" {
		return CommandResult{Handled: true, Error: fmt.Errorf("usage: /recover [retry ID]")}
	}
	store := a.journalStore()
	if store == nil {
		return CommandResult{Handled: true, Error: fmt.Errorf("no recovery journal for this session")}
	}
	entries, err := store.JournalEntries(a.Session.ID(), a.WorkspaceRoot, "tool", "outcome unknown")
	if err != nil {
		return CommandResult{Handled: true, Error: err}
	}
	for _, entry := range entries {
		if entry.ID == args[1] {
			if err := store.FinishJournalEntry(a.Session.ID(), a.WorkspaceRoot, entry.ID, "outcome unknown", "retry authorized"); err != nil {
				return CommandResult{Handled: true, Error: err}
			}
			return CommandResult{Handled: true, Output: "Authorized a fresh attempt for " + entry.ID + ". Ask Perrin to run the operation when ready."}
		}
	}
	return CommandResult{Handled: true, Error: fmt.Errorf("unresolved tool operation %q is not in this session and workspace", args[1])}
}
