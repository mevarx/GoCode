package agent

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"github.com/mevarx/Perrin/internal/ignore"
	"github.com/mevarx/Perrin/internal/session"
	"github.com/mevarx/Perrin/internal/tools"
)

// WorkerSettings controls isolated edits and scoped tool construction.
type WorkerSettings struct {
	Isolated          bool
	SensitivePatterns []string
}

type savedWorker struct {
	Result   WorkerResult
	Patch    *workerPatch
	Rejected bool
}

func (a *AgentLoop) saveWorkerStatus(result WorkerResult, status string) error {
	if store := a.journalStore(); store != nil {
		data, err := json.Marshal(savedWorker{Result: result})
		if err != nil {
			return err
		}
		return store.PutJournalEntry(a.Session.ID(), a.WorkspaceRoot, session.JournalEntry{
			ID: result.ID, RunID: result.RunID, Kind: "worker", Status: status, Payload: data,
		})
	}
	return nil
}

func (a *AgentLoop) saveWorker(result WorkerResult, patch *workerPatch) error {
	if store := a.journalStore(); store != nil {
		data, err := json.Marshal(savedWorker{Result: result, Patch: patch})
		if err != nil {
			return err
		}
		return store.PutJournalEntry(a.Session.ID(), a.WorkspaceRoot, session.JournalEntry{
			ID: result.ID, RunID: result.RunID, Kind: "worker", Status: string(result.Status), Payload: data,
		})
	}
	if patch != nil {
		a.workerMu.Lock()
		defer a.workerMu.Unlock()
		if a.workers == nil {
			a.workers = make(map[string]savedWorker)
		}
		a.workers[patch.ID] = savedWorker{Result: result, Patch: patch}
	}
	return nil
}

func (a *AgentLoop) reviewableWorkers() ([]savedWorker, error) {
	if store := a.journalStore(); store != nil {
		entries, err := store.JournalEntries(a.Session.ID(), a.WorkspaceRoot, "worker", "")
		if err != nil {
			return nil, err
		}
		var workers []savedWorker
		for _, entry := range entries {
			var worker savedWorker
			if err := json.Unmarshal(entry.Payload, &worker); err != nil {
				return nil, err
			}
			worker.Rejected = entry.Status == "rejected"
			if worker.Patch != nil {
				workers = append(workers, worker)
			}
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

func (a *AgentLoop) workerForPatch(id string) (savedWorker, error) {
	workers, err := a.reviewableWorkers()
	if err != nil {
		return savedWorker{}, err
	}
	for _, worker := range workers {
		if worker.Patch.ID == id {
			return worker, nil
		}
	}
	return savedWorker{}, fmt.Errorf("worker patch %q was not found in this session and workspace", id)
}

func (a *AgentLoop) applyStatus(id string) (string, error) {
	if store := a.journalStore(); store != nil {
		entries, err := store.JournalEntries(a.Session.ID(), a.WorkspaceRoot, "apply", "")
		if err != nil {
			return "", err
		}
		for _, entry := range entries {
			if entry.ID == id {
				return entry.Status, nil
			}
		}
	}
	return a.appliedPatches[id], nil
}

const workerPatchArgs = `{"type":"object","required":["patch_id"],"properties":{"patch_id":{"type":"string","description":"Patch ID reported by the worker"}}}`

type workerPatchTool struct {
	loop     *AgentLoop
	apply    bool
	prepared *workerPatch
}

func (t *workerPatchTool) Spec() tools.ToolSpec {
	name, description := "inspect_worker_patch", "Read a worker patch and the verification it ran."
	if t.apply {
		name, description = "apply_worker_patch", "Request approval to apply a reviewed worker patch, preserving the parent Git index."
	}
	return tools.ToolSpec{Name: name, Description: description, Parameters: json.RawMessage(workerPatchArgs)}
}

func (t *workerPatchTool) NewApprovalInvocation() tools.Tool {
	return &workerPatchTool{loop: t.loop, apply: t.apply}
}

func (t *workerPatchTool) RequiresApproval() bool { return t.apply }
func (t *workerPatchTool) ReadOnly() bool         { return !t.apply }

func (t *workerPatchTool) load(args json.RawMessage) (savedWorker, error) {
	var input struct {
		ID string `json:"patch_id"`
	}
	if err := json.Unmarshal(args, &input); err != nil {
		return savedWorker{}, err
	}
	return t.loop.workerForPatch(input.ID)
}

func (t *workerPatchTool) Preview(ctx context.Context, args json.RawMessage) (tools.Preview, error) {
	a := t.loop
	a.reviewMu.Lock()
	defer a.reviewMu.Unlock()
	worker, err := t.load(args)
	if err != nil {
		return tools.Preview{}, err
	}
	preview := tools.Preview{Description: compactWorkerSummary([]WorkerResult{worker.Result}), Diff: worker.Patch.Diff}
	status, err := a.applyStatus(worker.Patch.ID)
	if err != nil {
		return tools.Preview{}, err
	}
	if status == "completed" || status == "recovered applied" {
		return tools.Preview{Description: "Worker patch " + worker.Patch.ID + " was already applied."}, nil
	}
	if !t.apply || !workerPatchCanApply(worker, status) {
		return preview, nil
	}
	effective, err := a.prepareWorkerPatch(ctx, worker.Patch)
	if err != nil {
		return tools.Preview{}, err
	}
	t.prepared = effective
	preview.Description += "\nThis approval applies to the displayed patch only."
	preview.Diff = effective.Diff
	return preview, nil
}

func workerPatchCanApply(worker savedWorker, status string) bool {
	return !worker.Rejected && (status == "" || status == "rolled back" || status == "recovered unchanged" || status == "recovered rolled back")
}

func (t *workerPatchTool) Execute(ctx context.Context, args json.RawMessage) (tools.Result, error) {
	a := t.loop
	a.reviewMu.Lock()
	defer a.reviewMu.Unlock()
	worker, err := t.load(args)
	if err != nil {
		return tools.Result{Error: err.Error()}, nil
	}
	patch := worker.Patch
	status, err := a.applyStatus(patch.ID)
	if err != nil {
		return tools.Result{Error: err.Error()}, nil
	}
	if !t.apply {
		output := compactWorkerSummary([]WorkerResult{worker.Result})
		if status != "" {
			output += "\nApply status: " + status
		}
		if worker.Rejected {
			output += "\nRejected by the user."
		}
		diff := patch.Diff
		if workerPatchCanApply(worker, status) {
			effective, err := a.prepareWorkerPatch(ctx, patch)
			if err != nil {
				output += "\n" + err.Error()
			} else {
				diff = effective.Diff
			}
		}
		return tools.Result{Output: output, Diff: diff}, nil
	}
	if status == "completed" || status == "recovered applied" {
		return tools.Result{Output: "Worker patch " + patch.ID + " was already applied.", SkipVerification: true}, nil
	}
	if !workerPatchCanApply(worker, status) {
		return tools.Result{Error: fmt.Sprintf("worker patch %s cannot be applied again (status %q, rejected %t)", patch.ID, status, worker.Rejected)}, nil
	}
	if err := ctx.Err(); err != nil {
		return tools.Result{}, err
	}
	if store := a.journalStore(); store != nil {
		lock, err := store.LockWorkerApply(a.WorkspaceRoot)
		if err != nil {
			return tools.Result{Error: err.Error()}, nil
		}
		defer lock.Close()
	}
	if t.prepared != nil && t.prepared.ID == patch.ID {
		return a.applyWorkerPatch(t.prepared), nil
	}
	effective, err := a.prepareWorkerPatch(ctx, patch)
	if err != nil {
		return tools.Result{Error: err.Error()}, nil
	}
	return a.applyWorkerPatch(effective), nil
}

func (a *AgentLoop) registerWorkerPatchTools() {
	a.ToolRegistry.Unregister("inspect_worker_patch")
	a.ToolRegistry.Unregister("apply_worker_patch")
	_ = a.ToolRegistry.Register(&workerPatchTool{loop: a})
	_ = a.ToolRegistry.Register(&workerPatchTool{loop: a, apply: true})
}

func (a *AgentLoop) workerCommand(ctx context.Context, args []string) {
	action := "list"
	if len(args) > 0 {
		action = args[0]
	}
	if action == "list" && len(args) <= 1 {
		workers, err := a.reviewableWorkers()
		if err != nil {
			a.emit(LoopEvent{Kind: EventError, Text: err.Error()})
			return
		}
		a.reviewMu.Lock()
		defer a.reviewMu.Unlock()
		var lines []string
		for _, worker := range workers {
			status, err := a.applyStatus(worker.Patch.ID)
			if err != nil {
				a.emit(LoopEvent{Kind: EventError, Text: err.Error()})
				return
			}
			if worker.Rejected {
				status = "rejected"
			}
			if status == "" {
				status = "ready for review"
			}
			lines = append(lines, fmt.Sprintf("%s  %s  %s", worker.Patch.ID, worker.Result.Role, status))
		}
		if len(lines) == 0 {
			lines = append(lines, "No worker patches in this session.")
		}
		a.emit(LoopEvent{Kind: EventNotice, Text: strings.Join(lines, "\n")})
		return
	}
	if len(args) != 2 || (action != "show" && action != "accept" && action != "reject") {
		a.emit(LoopEvent{Kind: EventError, Text: "Usage: /worker [list|show ID|accept ID|reject ID]"})
		return
	}
	if action == "reject" {
		err := a.rejectWorkerPatch(args[1])
		if err != nil {
			a.emit(LoopEvent{Kind: EventError, Text: err.Error()})
		} else {
			a.emit(LoopEvent{Kind: EventNotice, Text: "Rejected worker patch " + args[1]})
		}
		return
	}
	tool := &workerPatchTool{loop: a, apply: action == "accept"}
	input, _ := json.Marshal(map[string]string{"patch_id": args[1]})
	result, err := a.Approval.WrapExecution(ctx, tool, input)
	if err != nil {
		a.emit(LoopEvent{Kind: EventError, Text: err.Error()})
		return
	}
	a.emit(LoopEvent{Kind: EventToolResult, Tool: tool.Spec().Name, Text: result.String(), Diff: result.Diff, IsError: result.Error != ""})
	if action == "accept" && result.Executed && result.Error == "" && !result.SkipVerification {
		a.runAutoVerify(ctx)
	}
}

func (a *AgentLoop) rejectWorkerPatch(id string) error {
	a.reviewMu.Lock()
	defer a.reviewMu.Unlock()
	worker, err := a.workerForPatch(id)
	if err != nil {
		return err
	}
	if status, err := a.applyStatus(id); err != nil {
		return err
	} else if status != "" && !worker.Rejected && !workerPatchCanApply(worker, status) {
		return fmt.Errorf("worker patch %s has an apply outcome: %s", id, status)
	}
	if worker.Rejected {
		return nil
	}
	if store := a.journalStore(); store != nil {
		return store.FinishJournalEntry(a.Session.ID(), a.WorkspaceRoot, worker.Result.ID, string(worker.Result.Status), "rejected")
	}
	a.workerMu.Lock()
	defer a.workerMu.Unlock()
	worker.Rejected = true
	a.workers[id] = worker
	return nil
}

func (a *AgentLoop) applyWorkerPatch(patch *workerPatch) tools.Result {
	root, err := os.OpenRoot(a.WorkspaceRoot)
	if err != nil {
		return tools.Result{Error: err.Error()}
	}
	defer root.Close()

	matcher := ignore.NewSensitiveMatcher(ignore.LoadMatcher(a.WorkspaceRoot), a.WorkerSettings.SensitivePatterns)
	for _, change := range patch.Files {
		if err := checkWorkerPath(a.WorkspaceRoot, change.Path, matcher); err != nil {
			return tools.Result{Error: err.Error()}
		}
		if err := checkPatchFile(root, change.Path, change.Before); err != nil {
			return tools.Result{Error: "worker patch needs a fresh approval: " + err.Error()}
		}
	}

	finish, err := a.claimMutation(patch.ID, "apply", patch.applyIntent())
	if err != nil {
		return tools.Result{Error: fmt.Sprintf("cannot record apply intent: %v", err)}
	}
	applyErr, rollbackErr := applyPatchFiles(root, patch.Files, replacePatchFile)
	if rollbackErr != nil {
		return tools.Result{Error: fmt.Sprintf("apply outcome unknown: %v; rollback: %v", applyErr, rollbackErr), OutcomeUnknown: true}
	}
	if applyErr != nil {
		if err := finish("rolled back"); err != nil {
			return tools.Result{Error: fmt.Sprintf("apply outcome unknown: cannot persist rollback: %v", err), OutcomeUnknown: true}
		}
		return tools.Result{Error: fmt.Sprintf("worker patch apply rolled back: %v", applyErr)}
	}
	if err := finish("completed"); err != nil {
		return tools.Result{Error: fmt.Sprintf("apply outcome unknown: cannot persist result: %v", err), OutcomeUnknown: true}
	}
	if a.appliedPatches == nil {
		a.appliedPatches = make(map[string]string)
	}
	a.appliedPatches[patch.ID] = "completed"
	for _, change := range patch.Files {
		a.Session.TrackModifiedFile(filepath.Join(a.WorkspaceRoot, change.Path))
	}
	tools.InvalidateSensitiveIdentityCache(a.WorkspaceRoot)
	return tools.Result{Output: fmt.Sprintf("Applied worker patch %s (%d files).", patch.ID, len(patch.Files)), Diff: patch.Diff}
}

func applyPatchFiles(root *os.Root, files []workerFileChange, replace func(*os.Root, workerFileChange, *[]string) error) (error, error) {
	var created []string
	for i, change := range files {
		err := checkPatchFile(root, change.Path, change.Before)
		if err == nil {
			err = replace(root, change, &created)
		}
		if err != nil {
			return err, rollbackPatch(root, files[:i], created)
		}
	}
	return nil, nil
}

func checkPatchFile(root *os.Root, path string, expected *workspaceFile) error {
	file, err := readWorkspaceFile(root, path, maxWorkerPatchBytes)
	if err != nil {
		return err
	}
	if file.state() != expected.state() {
		return fmt.Errorf("%s changed since the worker baseline", path)
	}
	return nil
}

func replacePatchFile(root *os.Root, change workerFileChange, created *[]string) error {
	path, file := change.Path, change.After
	if file == nil {
		if err := checkPatchFile(root, path, change.Before); err != nil {
			return err
		}
		return root.Remove(path)
	}
	dir := filepath.Dir(path)
	if err := createPatchDirs(root, dir, created); err != nil {
		return err
	}
	tmp := filepath.Join(dir, ".perrin-"+session.GenerateID())
	f, err := root.OpenFile(tmp, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return err
	}
	defer root.Remove(tmp)
	_, err = f.Write(file.Data)
	if err == nil {
		err = f.Chmod(file.Mode)
	}
	if err == nil {
		err = f.Sync()
	}
	if err := errors.Join(err, f.Close()); err != nil {
		return err
	}
	if err := checkPatchFile(root, path, change.Before); err != nil {
		return err
	}
	return root.Rename(tmp, path)
}

func createPatchDirs(root *os.Root, dir string, created *[]string) error {
	if dir == "." {
		return nil
	}
	info, err := root.Lstat(dir)
	if err == nil {
		if !info.IsDir() {
			return fmt.Errorf("%s is not a directory", dir)
		}
		return nil
	}
	if !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	if err := createPatchDirs(root, filepath.Dir(dir), created); err != nil {
		return err
	}
	if err := root.Mkdir(dir, 0o755); err != nil {
		return err
	}
	*created = append(*created, dir)
	return nil
}

func rollbackPatch(root *os.Root, applied []workerFileChange, created []string) error {
	var rollbackErr error
	for i := len(applied) - 1; i >= 0; i-- {
		change := applied[i]
		if err := checkPatchFile(root, change.Path, change.After); err != nil {
			rollbackErr = errors.Join(rollbackErr, err)
			continue
		}
		var unused []string
		rollbackErr = errors.Join(rollbackErr, replacePatchFile(root, workerFileChange{Path: change.Path, Before: change.After, After: change.Before}, &unused))
	}
	for i := len(created) - 1; i >= 0; i-- {
		rollbackErr = errors.Join(rollbackErr, root.Remove(created[i]))
	}
	return rollbackErr
}
