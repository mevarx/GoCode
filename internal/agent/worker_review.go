package agent

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/mevarx/Perrin/internal/ignore"
	"github.com/mevarx/Perrin/internal/session"
	"github.com/mevarx/Perrin/internal/tools"
)

// WorkerSettings controls isolated edits and scoped tool construction.
type WorkerSettings struct {
	Isolated          bool
	Runner            *tools.WorkspaceRunner
	SensitivePatterns []string
}

func (a *AgentLoop) workerForPatch(id string) (savedWorker, error) {
	return a.findWorker(id, false)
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
		if status == "completed" || status == "recovered applied" {
			worker.Result.Phase = workerCompleted
		}
		output := workerTaskSummary(worker)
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
		data := workerResultData(worker.Result)
		return tools.Result{Output: output, Diff: diff, Data: data}, nil
	}
	if status == "completed" || status == "recovered applied" {
		return tools.Result{Output: "Worker patch " + patch.ID + " was already applied.", SkipVerification: true}, nil
	}
	if !workerPatchCanApply(worker, status) {
		return tools.Result{Error: fmt.Sprintf("worker patch %s cannot be applied again (status %q, rejected %t)", patch.ID, status, worker.Rejected)}, nil
	}
	if worker.Result.ExecutionPolicy == tools.ExecutionRestricted && strings.TrimSpace(a.VerifyCommand) != "" && !a.WorkerSettings.Runner.Restricted() {
		return tools.Result{Error: "Select restricted execution before applying this worker patch with automatic verification enabled."}, nil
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
		workers, err := a.savedWorkers()
		if err != nil {
			a.emit(LoopEvent{Kind: EventError, Text: err.Error()})
			return
		}
		a.reviewMu.Lock()
		defer a.reviewMu.Unlock()
		var lines []string
		for _, worker := range workers {
			if worker.Patch == nil {
				lines = append(lines, fmt.Sprintf("%s  %s  %s", worker.Result.ID, worker.Result.Role, worker.Result.Phase))
				continue
			}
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
			lines = append(lines, fmt.Sprintf("%s  %s  %s  (worker %s)", worker.Patch.ID, worker.Result.Role, status, worker.Result.ID))
		}
		if len(lines) == 0 {
			lines = append(lines, "No workers in this session.")
		}
		a.emit(LoopEvent{Kind: EventNotice, Text: strings.Join(lines, "\n")})
		return
	}
	if req, ok := ParseWorkerControl("/worker " + strings.Join(args, " ")); ok {
		result := a.ControlWorker(req)
		a.emit(LoopEvent{Kind: EventToolResult, Tool: "worker_control", Text: result.Text, IsError: !result.Accepted})
		return
	}
	if len(args) != 2 || (action != "show" && action != "history" && action != "resume" && action != "accept" && action != "reject") {
		a.emit(LoopEvent{Kind: EventError, Text: "Usage: /worker [list|show ID|history ID|steer ID GUIDANCE|cancel ID|resume ID|accept ID|reject ID]"})
		return
	}
	if action == "resume" {
		result := a.resumeWorker(ctx, args[1])
		a.emit(LoopEvent{Kind: EventToolResult, Tool: "resume_worker", Text: result.String(), Data: result.Data, IsError: result.Error != ""})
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
	id := args[1]
	if action == "show" || action == "history" {
		worker, err := a.findWorker(id, true)
		if err != nil {
			a.emit(LoopEvent{Kind: EventError, Text: err.Error()})
			return
		}
		if action == "history" {
			a.showWorkerHistory(worker)
			return
		}
		if worker.Patch == nil {
			data := workerResultData(worker.Result)
			a.emit(LoopEvent{Kind: EventToolResult, Tool: "inspect_worker", Text: workerTaskSummary(worker), Data: data})
			return
		}
		id = worker.Patch.ID
	}
	tool := &workerPatchTool{loop: a, apply: action == "accept"}
	input, _ := json.Marshal(map[string]string{"patch_id": id})
	result, err := a.Approval.WrapExecution(ctx, tool, input)
	if err != nil {
		a.emit(LoopEvent{Kind: EventError, Text: err.Error()})
		return
	}
	a.emit(LoopEvent{Kind: EventToolResult, Tool: tool.Spec().Name, Text: result.String(), Diff: result.Diff, Data: result.Data, IsError: result.Error != ""})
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
	worker.Rejected = true
	return a.transitionWorker(worker, workerRejected, worker.status)
}

func (a *AgentLoop) showWorkerHistory(worker savedWorker) {
	events, err := a.workerHistory(worker.Result.ID)
	if err != nil {
		a.emit(LoopEvent{Kind: EventError, Text: err.Error()})
		return
	}
	lines := []string{"Worker " + worker.Result.ID}
	details := struct {
		WorkerID    string             `json:"worker_id"`
		Transitions []workerTransition `json:"transitions"`
		ApplyStatus string             `json:"apply_status,omitempty"`
	}{WorkerID: worker.Result.ID, Transitions: events}
	for _, event := range events {
		phase := string(event.Phase)
		switch event.Control {
		case "steer":
			phase = "guidance queued"
		case "cancel":
			phase = "cancellation requested"
		}
		line := fmt.Sprintf("%s  %s", event.At.Format(time.RFC3339), phase)
		if event.AttemptID != "" {
			line += "  attempt " + event.AttemptID
		}
		if event.Guidance != "" {
			line += "  " + event.Guidance
		}
		if event.Checkout != "" {
			line += "  checkout " + event.Checkout
		}
		if event.ResumedFrom != nil {
			line += "  resumed from " + event.ResumedFrom.AttemptID
			if event.ResumedFrom.Checkout != "" {
				line += "  previous checkout " + event.ResumedFrom.Checkout
			}
		}
		lines = append(lines, line)
	}
	if len(events) == 0 {
		lines = append(lines, "No transitions recorded. Current phase: "+string(worker.Result.Phase))
	}
	if worker.Patch != nil {
		a.reviewMu.Lock()
		status, err := a.applyStatus(worker.Patch.ID)
		a.reviewMu.Unlock()
		if err != nil {
			a.emit(LoopEvent{Kind: EventError, Text: err.Error()})
			return
		}
		if status != "" {
			details.ApplyStatus = status
			lines = append(lines, "Apply status: "+status)
		}
	}
	data, _ := json.Marshal(details)
	a.emit(LoopEvent{Kind: EventToolResult, Tool: "worker_history", Text: strings.Join(lines, "\n"), Data: data})
}

func (a *AgentLoop) applyWorkerPatch(patch *workerPatch) tools.Result {
	result := a.applyWorkspacePatch(patch, "apply_worker_patch", "worker patch")
	if result.Error == "" {
		result.Output = fmt.Sprintf("Applied worker patch %s (%d files).", patch.ID, len(patch.Files))
	}
	return result
}

func (a *AgentLoop) applyWorkspacePatch(patch *workerPatch, toolName, label string) tools.Result {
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
			return tools.Result{Error: label + " needs a fresh approval: " + err.Error()}
		}
	}

	intent := patch.applyIntent()
	intent.Name = toolName
	finish, err := a.claimMutation(patch.ID, "apply", intent)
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
		return tools.Result{Error: fmt.Sprintf("%s apply rolled back: %v", label, applyErr)}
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
	return tools.Result{Diff: patch.Diff}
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
