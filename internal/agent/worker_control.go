package agent

import (
	"context"
	"fmt"
	"strings"
	"unicode"
)

type WorkerControlRequest struct {
	Action    string
	WorkerID  string
	AttemptID string
	Guidance  string
}

type WorkerControlResult struct {
	Action    string `json:"action"`
	WorkerID  string `json:"worker_id"`
	AttemptID string `json:"attempt_id,omitempty"`
	Accepted  bool   `json:"accepted"`
	Text      string `json:"text"`
}

// ParseWorkerControl recognizes the live worker commands without consuming
// ordinary prompts or other /worker commands. The optional ID@ATTEMPT form
// prevents a delayed command from targeting a later resume.
func ParseWorkerControl(input string) (WorkerControlRequest, bool) {
	next := func(s string) (string, string) {
		s = strings.TrimSpace(s)
		if i := strings.IndexFunc(s, unicode.IsSpace); i >= 0 {
			return s[:i], strings.TrimSpace(s[i:])
		}
		return s, ""
	}
	command, rest := next(input)
	action, rest := next(rest)
	if command != "/worker" || (action != "steer" && action != "cancel") {
		return WorkerControlRequest{}, false
	}
	ref, guidance := next(rest)
	id, attempt, qualified := strings.Cut(ref, "@")
	if qualified && (attempt == "" || strings.Contains(attempt, "@")) {
		id = ""
	}
	return WorkerControlRequest{Action: action, WorkerID: id, AttemptID: attempt, Guidance: guidance}, true
}

type liveWorker struct {
	result WorkerResult
	ctx    context.Context
	cancel context.CancelFunc
	loop   *AgentLoop // set between the child's turn start and turn end
}

func (a *AgentLoop) registerLiveWorker(ctx context.Context, result WorkerResult) *liveWorker {
	ctx, cancel := context.WithCancel(ctx)
	live := &liveWorker{result: result, ctx: ctx, cancel: cancel}
	a.workerControlMu.Lock()
	defer a.workerControlMu.Unlock()
	if a.liveWorkers == nil {
		a.liveWorkers = make(map[string]*liveWorker)
	}
	a.liveWorkers[result.ID] = live
	return live
}

func (a *AgentLoop) attachLiveWorker(live *liveWorker, loop *AgentLoop) {
	a.workerControlMu.Lock()
	defer a.workerControlMu.Unlock()
	live.loop = loop
}

func (a *AgentLoop) retireLiveWorker(live *liveWorker) {
	a.workerControlMu.Lock()
	defer a.workerControlMu.Unlock()
	id := live.result.ID
	if a.liveWorkers[id] == live {
		delete(a.liveWorkers, id)
	}
}

// ControlWorker is independent of turn dispatch. It targets a single
// attempt context, leaving the parent turn and sibling attempts active.
func (a *AgentLoop) ControlWorker(req WorkerControlRequest) WorkerControlResult {
	req.WorkerID = strings.TrimSpace(req.WorkerID)
	req.AttemptID = strings.TrimSpace(req.AttemptID)
	result := WorkerControlResult{Action: req.Action, WorkerID: req.WorkerID, AttemptID: req.AttemptID}
	req.Guidance = strings.TrimSpace(req.Guidance)
	switch {
	case req.Action == "steer" && (req.WorkerID == "" || req.Guidance == ""):
		result.Text = "Usage: /worker steer WORKER_ID GUIDANCE"
		return result
	case req.Action == "cancel" && (req.WorkerID == "" || req.Guidance != ""):
		result.Text = "Usage: /worker cancel WORKER_ID"
		return result
	case req.Action != "steer" && req.Action != "cancel":
		result.Text = "Unknown worker control action."
		return result
	}

	a.workerControlMu.Lock()
	defer a.workerControlMu.Unlock()
	live := a.liveWorkers[req.WorkerID]
	if live == nil || live.ctx.Err() != nil || (req.AttemptID != "" && req.AttemptID != live.result.AttemptID) {
		result.Text = "The requested worker attempt is no longer active."
		return result
	}
	result.AttemptID = live.result.AttemptID
	if req.Action == "steer" && live.loop == nil {
		result.Text = "The worker is still waiting to start."
		return result
	}
	if req.Action == "cancel" {
		live.cancel()
		result.Text = fmt.Sprintf("Cancellation requested for worker %s.", req.WorkerID)
	} else {
		// The child registers at EventTurnStart and unregisters at
		// EventTurnEnd, so the steering window is open while attached.
		if !live.loop.Steer(req.Guidance) {
			result.Text = "The worker is no longer accepting guidance."
			return result
		}
		result.Text = fmt.Sprintf("Guidance queued for worker %s's next model round.", req.WorkerID)
	}
	result.Accepted = true
	if err := a.recordWorkerControl(live.result, req); err != nil {
		result.Text += fmt.Sprintf(" Could not save this request in worker history: %v", err)
	}
	return result
}
