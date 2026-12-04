package agent

import (
	"context"
	"fmt"
	"strings"

	"github.com/mevarx/Perrin/internal/session"
	"github.com/mevarx/Perrin/internal/tools"
)

func (r WorkerResult) hasResumeInput() bool {
	return strings.TrimSpace(r.Task) != "" && strings.TrimSpace(r.Provider) != "" &&
		strings.TrimSpace(r.Model) != "" && (r.Mode == "full" || r.Mode == "read_only")
}

// resumeWorker starts a fresh attempt from the saved task. The prior attempt
// remains in history, and an isolated retry takes its own parent snapshot.
func (a *AgentLoop) resumeWorker(ctx context.Context, id string) tools.Result {
	prior, err := a.findWorker(id, true)
	if err != nil {
		return tools.Result{Error: err.Error()}
	}
	r := prior.Result
	if r.Phase != workerInterrupted || prior.Patch != nil {
		return tools.Result{Error: fmt.Sprintf("worker %s is %s. Only interrupted workers without a saved patch can be resumed.", r.ID, r.Phase)}
	}
	if !r.hasResumeInput() {
		return tools.Result{Error: fmt.Sprintf("worker %s is missing recorded task, mode, or model details. Delegate the task again.", r.ID)}
	}
	contract, schemaErr := compileWorkerResultSchema(prior.ResultSchema)
	if schemaErr != nil {
		return tools.Result{Error: schemaErr.Message}
	}
	p, _, _, err := a.resolveSubagentTarget(subagentRequest{Provider: r.Provider, Model: r.Model})
	if err != nil {
		return tools.Result{Error: err.Error()}
	}
	var baseline *workerBaseline
	if r.Mode == "full" {
		if r.ExecutionPolicy == tools.ExecutionRestricted && !a.WorkerSettings.Runner.Restricted() {
			return tools.Result{Error: "Select restricted execution before resuming this worker."}
		}
		if a.ToolRegistry == nil {
			return tools.Result{Error: "worker tools are unavailable in this session"}
		}
		baseline, err = a.captureWorkerInput(ctx)
		if err != nil {
			return tools.Result{Error: err.Error()}
		}
	}
	if err := ctx.Err(); err != nil {
		return tools.Result{Error: err.Error()}
	}
	attempt := WorkerResult{
		ID: r.ID, AttemptID: session.GenerateID(), RunID: a.runID, SessionID: a.Session.ID(),
		Role: r.Role, Task: r.Task, Mode: r.Mode, Provider: r.Provider, Model: r.Model, resultContract: contract,
	}
	if baseline != nil {
		attempt.ExecutionPolicy = a.WorkerSettings.Runner.Mode()
		attempt.InputRevision = baseline.revision()
	}
	attempt, live := a.queueWorkerAttempt(ctx, savedWorker{
		Result: attempt,
		resumedFrom: &workerAttemptReference{
			AttemptID: r.AttemptID, RunID: r.RunID, InputRevision: r.InputRevision,
			Checkout: boundedWorkerText(prior.Checkout, 1024),
		},
	}, prior.status)
	if live != nil {
		defer live.cancel()
		attempt = a.runSubagent(live, attempt, baseline, nil, p, nil)
	}
	text := workerTaskSummary(savedWorker{Result: attempt})
	result := tools.Result{Output: text, Data: workerResultData(attempt)}
	if attempt.Status != SubagentDone {
		result.Error = text
	}
	return result
}
