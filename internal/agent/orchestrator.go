package agent

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"strings"
	"sync"
	"time"

	"github.com/mevarx/Perrin/internal/provider"
	"github.com/mevarx/Perrin/internal/session"
	"github.com/mevarx/Perrin/internal/tools"
)

// OrchestrationConfig configures heterogeneous multi-provider orchestration:
// one model acts as the planning/delegating Orchestrator while child subagents
// can run concurrently on a separate provider/model (e.g., Anthropic Opus
// orchestrating DeepSeek worker subagents).
type OrchestrationConfig struct {
	Enabled              bool
	OrchestratorProvider string
	OrchestratorModel    string
	SubagentProvider     string
	SubagentModel        string
	MaxConcurrent        int
}

// WorkerResult is the terminal handoff. Live text and tool events continue
// to be delivered independently to the inspectors.
type WorkerResult struct {
	ID              string                 `json:"id"`
	RunID           string                 `json:"run_id"`
	AttemptID       string                 `json:"attempt_id,omitempty"`
	SessionID       string                 `json:"session_id,omitempty"`
	Mode            string                 `json:"mode,omitempty"`
	ExecutionPolicy string                 `json:"execution_policy,omitempty"`
	InputRevision   string                 `json:"input_revision,omitempty"`
	Phase           workerPhase            `json:"phase,omitempty"`
	Role            string                 `json:"role"`
	Task            string                 `json:"task"`
	Provider        string                 `json:"provider"`
	Model           string                 `json:"model"`
	Status          SubagentStatus         `json:"status"`
	Final           string                 `json:"final,omitempty"`
	ResultJSON      json.RawMessage        `json:"result,omitempty"`
	ResultError     *WorkerResultError     `json:"result_error,omitempty"`
	Failure         string                 `json:"failure,omitempty"`
	PatchID         string                 `json:"patch_id,omitempty"`
	ChangedPaths    []string               `json:"changed_paths,omitempty"`
	Verification    []VerificationEvidence `json:"verification,omitempty"`
	resultContract  *workerResultContract
}

func (r WorkerResult) finalText() string {
	if len(r.ResultJSON) > 0 {
		return string(r.ResultJSON)
	}
	return r.Final
}

func compactWorkerSummary(results []WorkerResult) string {
	var summary strings.Builder
	for _, result := range results {
		fmt.Fprintf(&summary, "[%s %s %s/%s] %s", result.Role, result.ID, result.Provider, result.Model, result.Status)
		if result.ExecutionPolicy != "" {
			fmt.Fprintf(&summary, "\nExecution policy %s", result.ExecutionPolicy)
		}
		if final := result.finalText(); final != "" {
			fmt.Fprintf(&summary, "\n%s", boundedWorkerText(final, 3000))
		}
		if result.Failure != "" {
			summary.WriteByte('\n')
			if result.ResultError != nil {
				fmt.Fprintf(&summary, "[%s] ", result.ResultError.Code)
			}
			summary.WriteString(boundedWorkerText(result.Failure, 1000))
		}
		if result.PatchID != "" {
			fmt.Fprintf(&summary, "\nPatch %s (%d files): %s", result.PatchID, len(result.ChangedPaths), boundedWorkerText(strings.Join(result.ChangedPaths, ", "), 1200))
		}
		if len(result.Verification) > 0 {
			last := result.Verification[len(result.Verification)-1]
			fmt.Fprintf(&summary, "\nVerification %s (%d checks)", last.Status.Label(), len(result.Verification))
			if len(last.Attempts) > 1 {
				fmt.Fprintf(&summary, "\nInitial failure before retry: %s", boundedWorkerText(last.Attempts[0].Output, 1300))
			}
			if last.Status == VerifyFailed || last.Status == VerifyTimedOut {
				fmt.Fprintf(&summary, "\n%s", boundedWorkerText(last.Output, 1300))
			}
		}
		summary.WriteString("\n\n")
	}
	return strings.TrimSpace(summary.String())
}

func boundedWorkerText(text string, limit int) string {
	text, _ = tools.RedactToolOutput(text)
	if len(text) > limit {
		return strings.ToValidUTF8(text[:limit], "") + "…"
	}
	return text
}

func orchestrationSystemAddendum(cfg OrchestrationConfig) string {
	subTarget := strings.TrimSpace(cfg.SubagentProvider)
	if cfg.SubagentModel != "" {
		if subTarget != "" {
			subTarget += "/" + cfg.SubagentModel
		} else {
			subTarget = cfg.SubagentModel
		}
	}
	if subTarget == "" {
		subTarget = "the configured subagent model"
	}
	return fmt.Sprintf(
		"## Multi-Agent Orchestration Mode\n"+
			"You are the **Orchestrator** coordinating specialized worker subagents running on %s.\n"+
			"- Use `delegate_subagent` to assign a focused task (read-only research or isolated edit/verify work when enabled) to a worker subagent.\n"+
			"- Use `delegate_parallel` to fan out independent sub-tasks across multiple worker subagents concurrently (up to %d workers at once).\n"+
			"- Break complex goals into crisp, self-contained sub-tasks with clear acceptance criteria, then synthesize and verify their outputs. Inspect worker patches with `inspect_worker_patch` and request approval with `apply_worker_patch`.",
		subTarget, max(1, cfg.MaxConcurrent),
	)
}

// SetOrchestration updates orchestration settings, registers or unregisters the
// delegation tools on ToolRegistry, and refreshes the system prompt.
func (a *AgentLoop) SetOrchestration(cfg OrchestrationConfig) {
	if cfg.MaxConcurrent <= 0 {
		cfg.MaxConcurrent = 3
	} else if cfg.MaxConcurrent > 6 {
		cfg.MaxConcurrent = 6
	}
	a.Orchestration = cfg
	if a.ToolRegistry != nil {
		a.ToolRegistry.Unregister("delegate_subagent")
		a.ToolRegistry.Unregister("delegate_parallel")
		if cfg.Enabled {
			_ = a.ToolRegistry.Register(&DelegateSubagentTool{Parent: a})
			_ = a.ToolRegistry.Register(&DelegateParallelTool{Parent: a})
			a.registerWorkerPatchTools()
		}
	}
	if a.Session != nil {
		a.EnsureSystemPrompt()
	}
}

type subagentRequest struct {
	Role         string          `json:"role"`
	Task         string          `json:"task"`
	Mode         string          `json:"mode,omitempty"`
	Provider     string          `json:"provider,omitempty"`
	Model        string          `json:"model,omitempty"`
	ResultSchema json.RawMessage `json:"result_schema,omitempty"`
}

// DelegateSubagentTool delegates a single scoped task to a worker subagent.
type DelegateSubagentTool struct {
	Parent *AgentLoop
}

func (t *DelegateSubagentTool) Spec() tools.ToolSpec {
	return tools.ToolSpec{
		Name:        "delegate_subagent",
		Description: "Delegate a scoped sub-task to an autonomous worker subagent (potentially on another provider/model) and return its report.",
		Parameters: json.RawMessage(`{
			"type": "object",
			"properties": {
				"role": {"type": "string", "description": "Short role name, e.g. researcher, implementer, reviewer"},
				"task": {"type": "string", "description": "Detailed task instructions and expected output"},
				"mode": {"type": "string", "enum": ["read_only", "full"], "description": "read_only restricts to inspection/search tools; full includes edit/shell tools"},
				"provider": {"type": "string", "description": "Optional provider override for this subagent"},
				"model": {"type": "string", "description": "Optional model override for this subagent"},
				"result_schema": {"type": "object", "description": "Optional JSON Schema for the worker final response. Perrin returns the parsed result or a validation error."}
			},
			"required": ["role", "task"]
		}`),
	}
}

func (t *DelegateSubagentTool) RequiresApproval() bool { return false }

func (t *DelegateSubagentTool) Execute(ctx context.Context, args json.RawMessage) (tools.Result, error) {
	if t.Parent == nil {
		return tools.Result{Error: "orchestrator loop unavailable"}, nil
	}
	var req subagentRequest
	if err := json.Unmarshal(args, &req); err != nil {
		return tools.Result{Error: fmt.Sprintf("invalid arguments: %v", err)}, nil
	}
	results := t.Parent.runWorkers(ctx, []subagentRequest{req})
	return workerToolResult(results), nil
}

// DelegateParallelTool fans out multiple independent subagent tasks concurrently.
type DelegateParallelTool struct {
	Parent *AgentLoop
}

func (t *DelegateParallelTool) Spec() tools.ToolSpec {
	return tools.ToolSpec{
		Name:        "delegate_parallel",
		Description: "Run multiple independent subagent tasks concurrently across the configured subagent provider and synthesize all reports.",
		Parameters: json.RawMessage(`{
			"type": "object",
			"properties": {
				"tasks": {
					"type": "array",
					"items": {
						"type": "object",
						"properties": {
							"role": {"type": "string"},
							"task": {"type": "string"},
							"mode": {"type": "string", "enum": ["read_only", "full"]},
							"provider": {"type": "string"},
							"model": {"type": "string"},
							"result_schema": {"type": "object", "description": "Optional JSON Schema for this worker final response."}
						},
						"required": ["role", "task"]
					}
				}
			},
			"required": ["tasks"]
		}`),
	}
}

func (t *DelegateParallelTool) RequiresApproval() bool { return false }

func (t *DelegateParallelTool) Execute(ctx context.Context, args json.RawMessage) (tools.Result, error) {
	if t.Parent == nil {
		return tools.Result{Error: "orchestrator loop unavailable"}, nil
	}
	var payload struct {
		Tasks []subagentRequest `json:"tasks"`
	}
	if err := json.Unmarshal(args, &payload); err != nil {
		return tools.Result{Error: fmt.Sprintf("invalid arguments: %v", err)}, nil
	}
	if len(payload.Tasks) == 0 {
		return tools.Result{Error: "tasks array must not be empty"}, nil
	}

	return workerToolResult(t.Parent.runWorkers(ctx, payload.Tasks)), nil
}

func workerToolResult(results []WorkerResult) tools.Result {
	data, err := json.Marshal(results)
	if err != nil {
		return tools.Result{Error: err.Error()}
	}
	return tools.Result{Output: compactWorkerSummary(results), Data: data, SkipVerification: true}
}

func (a *AgentLoop) runWorkers(ctx context.Context, tasks []subagentRequest) []WorkerResult {
	runID := a.runID
	if runID == "" {
		runID = session.GenerateID()
	}
	type target struct {
		provider provider.Provider
		err      error
		live     *liveWorker
	}
	targets := make([]target, len(tasks))
	results := make([]WorkerResult, len(tasks))
	needsBaseline := false
	for i, req := range tasks {
		role := strings.TrimSpace(req.Role)
		if role == "" {
			role = "worker"
		}
		mode := "read_only"
		if strings.EqualFold(strings.TrimSpace(req.Mode), "full") {
			mode = "full"
		}
		contract, schemaErr := compileWorkerResultSchema(req.ResultSchema)
		p, providerName, model, targetErr := a.resolveSubagentTarget(req)
		result := WorkerResult{
			ID: session.GenerateID(), AttemptID: session.GenerateID(), RunID: runID,
			Role: role, Task: strings.TrimSpace(req.Task), Mode: mode,
			Provider: providerName, Model: model, Status: SubagentQueued, resultContract: contract,
		}
		if mode == "full" {
			result.ExecutionPolicy = a.WorkerSettings.Runner.Mode()
		}
		if a.Session != nil {
			result.SessionID = a.Session.ID()
		}
		result, live := a.queueWorkerAttempt(ctx, savedWorker{Result: result}, "")
		if live != nil && schemaErr != nil {
			a.retireLiveWorker(live)
			live.cancel()
			result.Status, result.Failure, result.ResultError = SubagentError, schemaErr.Message, schemaErr
			result, _ = a.finishWorker(result, nil, 0, 0)
			live = nil
		}
		needsBaseline = needsBaseline || result.Phase == workerQueued && mode == "full"
		targets[i] = target{provider: p, err: targetErr, live: live}
		results[i] = result
	}

	var baseline *workerBaseline
	var baselineErr error
	var inputRevision string
	if needsBaseline {
		baseline, baselineErr = a.captureWorkerInput(ctx)
		if baselineErr == nil {
			inputRevision = baseline.revision()
		}
	}

	limit := max(1, a.Orchestration.MaxConcurrent)
	sem := make(chan struct{}, limit)
	var wg sync.WaitGroup
	for i, result := range results {
		if result.Phase != workerQueued {
			continue
		}
		if result.Mode == "full" {
			result.InputRevision = inputRevision
		}
		target := targets[i]
		wg.Go(func() {
			defer target.live.cancel()
			select {
			case sem <- struct{}{}:
				defer func() { <-sem }()
				results[i] = a.runSubagent(target.live, result, baseline, baselineErr, target.provider, target.err)
			case <-target.live.ctx.Done():
				a.retireLiveWorker(target.live)
				result.Status, result.Failure = SubagentCanceled, target.live.ctx.Err().Error()
				results[i], _ = a.finishWorker(result, nil, 0, 0)
			}
		})
	}
	wg.Wait()
	return results
}

func (a *AgentLoop) queueWorkerAttempt(ctx context.Context, worker savedWorker, expected string) (WorkerResult, *liveWorker) {
	worker.Result.Status, worker.Result.Phase = SubagentQueued, workerQueued
	result := worker.Result
	if err := a.transitionWorker(worker, workerQueued, expected); err != nil {
		result.Status, result.Phase = SubagentError, workerFailed
		result.Failure = fmt.Sprintf("Could not record queued worker: %v", err)
		a.emitWorker(result, SubagentEvent{Status: result.Status, Summary: result.Failure, Result: &result})
		return result, nil
	}
	live := a.registerLiveWorker(ctx, result)
	a.emitWorker(result, SubagentEvent{Status: SubagentQueued})
	return result, live
}

func (a *AgentLoop) captureWorkerInput(ctx context.Context) (*workerBaseline, error) {
	if !a.WorkerSettings.Isolated {
		return nil, errors.New("isolated writing is disabled; use read_only or enable tools.isolated_workers")
	}
	if err := a.WorkerSettings.Runner.Check(ctx); err != nil {
		return nil, err
	}
	return captureWorkerBaseline(ctx, a.WorkspaceRoot, a.WorkerSettings.SensitivePatterns)
}

func (a *AgentLoop) resolveSubagentTarget(req subagentRequest) (provider.Provider, string, string, error) {
	if a.Registry == nil {
		return nil, "", "", fmt.Errorf("no provider registry configured")
	}
	provName := strings.TrimSpace(req.Provider)
	if provName == "" {
		provName = strings.TrimSpace(a.Orchestration.SubagentProvider)
	}
	if provName == "" {
		provName = a.Registry.ActiveName()
	}
	p := a.Registry.Get(provName)
	if p == nil {
		return nil, provName, strings.TrimSpace(req.Model), fmt.Errorf("unknown subagent provider %q", provName)
	}

	model := strings.TrimSpace(req.Model)
	if model == "" && strings.TrimSpace(req.Provider) == "" {
		model = strings.TrimSpace(a.Orchestration.SubagentModel)
	}
	if model == "" {
		model = a.Registry.DefaultModelFor(provName)
	}
	if model == "" {
		model = a.resolveModel()
	}
	return p, provName, model, nil
}

func (a *AgentLoop) buildReadOnlyWorkerRegistry() *tools.Registry {
	child := tools.NewRegistry()
	if a.ToolRegistry == nil {
		return child
	}
	for _, name := range a.ToolRegistry.List() {
		tool := a.ToolRegistry.Get(name)
		if tool == nil || name == "plan" || name == "scratchpad" || name == "inspect_worker_patch" {
			continue
		}
		if a.toolIsReadOnly(tool, name) {
			_ = child.Register(tool)
		}
	}
	return child
}

func (a *AgentLoop) emitWorker(result WorkerResult, event SubagentEvent) {
	event.ID, event.AttemptID, event.Role, event.Task = result.ID, result.AttemptID, result.Role, result.Task
	event.Provider, event.Model = result.Provider, result.Model
	event.ExecutionPolicy = result.ExecutionPolicy
	a.emit(LoopEvent{Kind: EventSubagentUpdate, Subagent: &event})
}

func (a *AgentLoop) finishWorker(result WorkerResult, patch *workerPatch, elapsed time.Duration, tokens int) (WorkerResult, bool) {
	result.Final = boundedWorkerText(result.Final, maxWorkerFinalBytes)
	result.Failure = boundedWorkerText(result.Failure, 2000)
	if patch != nil {
		result.PatchID = patch.ID
		for _, file := range patch.Files {
			result.ChangedPaths = append(result.ChangedPaths, file.Path)
		}
	}
	err := a.saveWorker(result, patch)
	result.resultContract = nil
	if err != nil {
		result.Status = SubagentError
		result.Failure = fmt.Sprintf("could not persist worker result: %v", err)
		result.PatchID, result.ChangedPaths = "", nil
		patch = nil
	}
	result.Phase = terminalWorkerPhase(result, patch)
	summary := result.finalText()
	if result.Failure != "" {
		summary = result.Failure
	}
	a.emitWorker(result, SubagentEvent{
		Status: result.Status, Summary: summary, Elapsed: elapsed, Tokens: tokens, Result: &result,
	})
	return result, err == nil
}

func (a *AgentLoop) runSubagent(live *liveWorker, result WorkerResult, baseline *workerBaseline, baselineErr error, p provider.Provider, targetErr error) (ret WorkerResult) {
	ctx := live.ctx
	started := time.Now()
	var patch *workerPatch
	var totalTokens int
	root := a.WorkspaceRoot
	var disposable string
	result.Status = SubagentError
	defer func() {
		a.retireLiveWorker(live)
		var recorded bool
		ret, recorded = a.finishWorker(ret, patch, time.Since(started), totalTokens)
		if disposable != "" && (recorded || result.Phase != workerRunning) {
			_ = os.RemoveAll(disposable)
		}
	}()

	if ctx.Err() != nil {
		result.Status, result.Failure = SubagentCanceled, ctx.Err().Error()
		return result
	}
	if result.Task == "" {
		result.Failure = "subagent task cannot be empty"
		return result
	}
	if targetErr != nil {
		result.Failure = targetErr.Error()
		return result
	}
	providerName, model := result.Provider, result.Model

	isolated := result.Mode == "full"
	var tree string
	if isolated {
		if baselineErr == nil {
			disposable, tree, baselineErr = baseline.checkout(ctx)
		}
		if baselineErr != nil {
			result.Status, result.Failure = SubagentUnavailable, baselineErr.Error()
			if ctx.Err() != nil {
				result.Status = SubagentCanceled
			}
			return result
		}
		root = disposable
	}
	if err := a.transitionWorker(savedWorker{Result: result, Checkout: disposable}, workerRunning, string(workerQueued)); err != nil {
		result.Failure = err.Error()
		return result
	}
	result.Phase = workerRunning

	childSession := NewSession(model)
	childSession.SetProvider(providerName)
	opts := DefaultPromptOptions(root, providerName, model)
	sys := BuildSystemPromptWithOptions(opts) + fmt.Sprintf(
		"\n\nYou are operating as subagent **%s** under an orchestrator.\n"+
			"Complete only the delegated task concisely and return verified facts, file paths, and findings.",
		result.Role,
	)
	if contract := result.resultContract; contract != nil {
		sys += "\n\nReturn exactly one JSON value as your final response. Match the supplied JSON Schema and omit Markdown fences and surrounding prose. Use tools as needed before the final response.\n<result_schema>\n" + string(contract.raw) + "\n</result_schema>"
	}
	childSession.AddMessage(provider.Message{Role: "system", Content: sys})
	childTools := a.buildReadOnlyWorkerRegistry()
	approval := a.Approval
	if approval == nil {
		approval = tools.NewApprovalGate()
	}
	if isolated {
		childTools = a.ToolRegistry.ForWorkspace(root, a.WorkerSettings.SensitivePatterns, childSession.TrackModifiedFile, a.WorkerSettings.Runner)
	}
	worker := &AgentLoop{
		Registry: a.Registry, Session: childSession, ToolRegistry: childTools,
		Approval: approval, ContextManager: NewContextManager(0), WorkspaceRoot: root,
		GuardConfig: a.GuardConfig, ProviderOverride: p, ModelOverride: model,
		NonInteractive: true, isChildAgent: true,
	}
	if isolated {
		worker.VerifyCommand, worker.VerifyTimeout = a.VerifyCommand, a.VerifyTimeout
		worker.VerifyRetryOnFailure = a.VerifyRetryOnFailure
		worker.WorkerSettings.Runner = a.WorkerSettings.Runner
		if a.journalStore() != nil {
			worker.workerMutationRecorder = func(intent tools.MutationIntent) (func(string) error, error) {
				intent.Name = "worker " + result.ID + " " + intent.Name
				intent.Files = nil
				return a.recordToolMutation(intent)
			}
		}
	}
	var eventError string
	worker.Observe = func(ev LoopEvent) {
		switch ev.Kind {
		case EventTurnStart:
			a.attachLiveWorker(live, worker)
			a.emitWorker(result, SubagentEvent{Status: SubagentThinking})
		case EventDelta:
			if result.resultContract == nil {
				a.emitWorker(result, SubagentEvent{Status: SubagentWorking, Delta: ev.Text})
			}
		case EventToolStart, EventToolResult:
			update := SubagentEvent{
				Status: SubagentTool, ToolName: ev.Tool, ToolArgs: ev.Args,
				ToolCallID: ev.ToolCallID, ToolFinished: ev.Kind == EventToolResult,
				ToolResult: ev.Text, ToolIsErr: ev.IsError,
			}
			if update.ToolFinished {
				update.Status = SubagentWorking
			}
			a.emitWorker(result, update)
		case EventError:
			eventError = ev.Text
		case EventTurnEnd:
			a.retireLiveWorker(live)
			if ev.Metrics != nil {
				totalTokens = ev.Metrics.PromptTokens + ev.Metrics.CompletionTokens
			}
		}
	}
	turnErr := worker.RunTurn(ctx, result.Task)
	result.Status = SubagentDone
	switch {
	case errors.Is(turnErr, context.Canceled), errors.Is(turnErr, context.DeadlineExceeded):
		result.Status, result.Failure = SubagentCanceled, turnErr.Error()
	case turnErr != nil:
		result.Status, result.Failure = SubagentError, turnErr.Error()
	case !worker.terminalResponseSet:
		result.Status, result.Failure = SubagentError, eventError
		if result.Failure == "" {
			result.Failure = "worker stopped before reporting a final response"
		}
	default:
		text := strings.TrimSpace(worker.terminalResponse)
		if contract := result.resultContract; contract != nil {
			result.ResultJSON, result.ResultError = contract.validate(text)
			if result.ResultError != nil {
				result.Status, result.Failure = SubagentError, result.ResultError.Message
			}
		} else {
			result.Final = text
		}
	}

	if isolated {
		result.Verification = worker.verification
		if len(result.Verification) == 0 {
			result.Verification = []VerificationEvidence{worker.skippedVerification()}
		}
		// Cancellation must still leave a reviewable result. Collection has
		// its own bound and completes before removing the checkout.
		collectCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 15*time.Second)
		var err error
		patch, err = baseline.collect(collectCtx, root, tree)
		cancel()
		if err != nil {
			result.Failure = strings.TrimSpace(result.Failure + " Could not collect worker changes: " + err.Error())
			if result.Status == SubagentDone {
				result.Status = SubagentError
			}
		}
	}
	return result
}
