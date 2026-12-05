package agent

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/mevarx/Perrin/internal/provider"
	"github.com/mevarx/Perrin/internal/session"
	"github.com/mevarx/Perrin/internal/tools"
)

type VerificationStatus string

const (
	VerifyPassed           VerificationStatus = "passed"
	VerifyPassedAfterRetry VerificationStatus = "passed_after_retry"
	VerifyFailed           VerificationStatus = "failed"
	VerifySkipped          VerificationStatus = "skipped"
	VerifyTimedOut         VerificationStatus = "timed_out"
)

// Label returns the status text used in notices and the worker inspector.
func (s VerificationStatus) Label() string {
	return strings.ReplaceAll(string(s), "_", " ")
}

type VerificationEvidence struct {
	Command         string                   `json:"command"`
	Workspace       string                   `json:"workspace"`
	ExecutionPolicy string                   `json:"execution_policy,omitempty"`
	Status          VerificationStatus       `json:"status"`
	ExitCode        *int                     `json:"exit_code,omitempty"`
	DurationMS      int64                    `json:"duration_ms"`
	Output          string                   `json:"output,omitempty"`
	Diagnostics     []VerificationDiagnostic `json:"diagnostics,omitempty"`
	Attempts        []VerificationAttempt    `json:"attempts,omitempty"`
}

// VerificationAttempt preserves each command result when verification retries.
type VerificationAttempt struct {
	Status      VerificationStatus       `json:"status"`
	ExitCode    *int                     `json:"exit_code,omitempty"`
	DurationMS  int64                    `json:"duration_ms"`
	Output      string                   `json:"output,omitempty"`
	Diagnostics []VerificationDiagnostic `json:"diagnostics,omitempty"`
}

func (e *VerificationEvidence) recordAttempt(attempt VerificationAttempt) {
	e.Status = attempt.Status
	e.ExitCode = attempt.ExitCode
	e.DurationMS += attempt.DurationMS
	e.Output = attempt.Output
	e.Diagnostics = attempt.Diagnostics
}

type VerificationDiagnostic struct {
	Path    string `json:"path"`
	Line    int    `json:"line,omitempty"`
	Column  int    `json:"column,omitempty"`
	Message string `json:"message"`
}

var goDiagnostic = regexp.MustCompile(`^\s*(.+?\.go)(?::([0-9]+)(?::([0-9]+))?)?:\s+(\S.*)$`)

func verificationDiagnostics(output string) []VerificationDiagnostic {
	var diagnostics []VerificationDiagnostic
	for text := range strings.SplitSeq(output, "\n") {
		fields := goDiagnostic.FindStringSubmatch(text)
		if fields == nil {
			continue
		}
		line, _ := strconv.Atoi(fields[2])
		column, _ := strconv.Atoi(fields[3])
		diagnostics = append(diagnostics, VerificationDiagnostic{
			Path: fields[1], Line: line, Column: column, Message: fields[4],
		})
		if len(diagnostics) == 32 {
			break
		}
	}
	return diagnostics
}

func (a *AgentLoop) skippedVerification() VerificationEvidence {
	command, _ := tools.RedactToolOutput(strings.TrimSpace(a.VerifyCommand))
	return VerificationEvidence{Command: command, Workspace: a.WorkspaceRoot, Status: VerifySkipped, ExecutionPolicy: a.WorkerSettings.Runner.Mode()}
}

// runAutoVerify executes the configured verification in this loop's workspace.
// A configured command is explicit opt-in, the same as before.
func (a *AgentLoop) runAutoVerify(ctx context.Context) VerificationStatus {
	evidence := a.skippedVerification()
	command := strings.TrimSpace(a.VerifyCommand)
	if command == "" || ctx.Err() != nil {
		if a.isChildAgent {
			a.verification = append(a.verification, evidence)
		}
		return evidence.Status
	}
	timeout := a.VerifyTimeout
	if timeout <= 0 {
		timeout = DefaultVerifyTimeout
	}
	vctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	scrub := []string{"GIT_*"}
	if a.ToolRegistry != nil {
		if shell, ok := a.ToolRegistry.Get("shell_exec").(*tools.ShellExecTool); ok {
			scrub = append(scrub, shell.EnvScrub...)
		}
	}

	first, retryable := a.runVerificationAttempt(vctx, command, evidence.Command, scrub)
	evidence.recordAttempt(first)
	if first.Status == VerifySkipped {
		if a.isChildAgent {
			a.verification = append(a.verification, evidence)
		}
		return evidence.Status
	}

	id := session.GenerateID()
	// Persisted parent runs save the first result before dispatching a retry.
	// Recovery can then inspect that result alongside the pending intent.
	saved := a.persistVerification(id, evidence)
	if a.VerifyRetryOnFailure && retryable && saved && vctx.Err() == nil {
		second, _ := a.runVerificationAttempt(vctx, command, evidence.Command, scrub)
		if second.Status != VerifySkipped {
			evidence.Attempts = []VerificationAttempt{first, second}
			evidence.recordAttempt(second)
			if second.Status == VerifyPassed {
				evidence.Status = VerifyPassedAfterRetry
			}
			a.persistVerification(id, evidence)
		}
	}
	if a.isChildAgent {
		a.verification = append(a.verification, evidence)
	}

	notice, message := evidence.notifications(timeout)
	if message != "" {
		a.Session.AddMessage(provider.Message{Role: "user", Content: message})
	}
	a.emit(LoopEvent{Kind: EventNotice, Text: notice, Verification: &evidence})
	return evidence.Status
}

func (a *AgentLoop) runVerificationAttempt(ctx context.Context, command, summary string, scrub []string) (VerificationAttempt, bool) {
	if ctx.Err() != nil {
		return VerificationAttempt{Status: VerifySkipped}, false
	}
	settle, err := a.mutationRecorder()(tools.MutationIntent{Name: "verify_command", Summary: summary})
	if err != nil {
		a.emit(LoopEvent{Kind: EventError, Text: fmt.Sprintf("Could not record verification intent: %v", err)})
		return VerificationAttempt{Status: VerifySkipped, Output: "Verification intent could not be persisted."}, false
	}

	out := &cappedBuffer{limit: maxVerifyOutput}
	started := time.Now()
	err = a.runVerificationCommand(ctx, command, scrub, out)
	duration := time.Since(started).Milliseconds()
	ctxErr := ctx.Err()
	output := strings.TrimSpace(out.String())
	if err != nil && output == "" {
		output = err.Error()
	}
	if out.truncated {
		output += "\n… (truncated)"
	}
	output, _ = tools.RedactToolOutput(output)
	diagnostics := verificationDiagnostics(output)
	if a.WorkerSettings.Runner.Restricted() {
		for i := range diagnostics {
			if relative, ok := strings.CutPrefix(diagnostics[i].Path, "/workspace/"); ok {
				diagnostics[i].Path = filepath.Join(a.WorkspaceRoot, filepath.FromSlash(relative))
			}
		}
	}

	attempt := VerificationAttempt{DurationMS: duration, Output: output, Diagnostics: diagnostics}
	code := exitCode(err)
	switch {
	case ctxErr == context.DeadlineExceeded:
		attempt.Status = VerifyTimedOut
	case err == nil && ctxErr == nil:
		attempt.Status = VerifyPassed
		code = 0
	default:
		attempt.Status = VerifyFailed
	}
	attempt.ExitCode = &code

	status := "completed"
	if ctxErr != nil {
		status = "outcome unknown"
	}
	if err := settle(status); err != nil {
		a.emit(LoopEvent{Kind: EventError, Text: fmt.Sprintf("Could not persist verification outcome: %v", err)})
		return attempt, false
	}
	return attempt, ctxErr == nil && code > 0
}

func (a *AgentLoop) persistVerification(id string, evidence VerificationEvidence) bool {
	store := a.journalStore()
	if a.isChildAgent || store == nil {
		return true
	}
	data, err := json.Marshal(evidence)
	if err == nil {
		err = store.PutJournalEntry(a.Session.ID(), a.WorkspaceRoot, session.JournalEntry{
			ID: id, RunID: a.runID, Kind: "verification", Status: string(evidence.Status), Payload: data,
		})
	}
	if err != nil {
		a.emit(LoopEvent{Kind: EventError, Text: fmt.Sprintf("Could not persist verification evidence: %v", err)})
	}
	return err == nil
}

func (e VerificationEvidence) notifications(timeout time.Duration) (notice, message string) {
	switch e.Status {
	case VerifyPassed:
		return fmt.Sprintf("[auto-verify] %s passed", e.Command), ""
	case VerifyPassedAfterRetry:
		notice = fmt.Sprintf("[auto-verify] %s passed after retry", e.Command)
		message = fmt.Sprintf("[auto-verify] Command passed after retry: %s", e.Command)
	default:
		notice = fmt.Sprintf("[auto-verify] %s failed (exit %d)", e.Command, *e.ExitCode)
		message = fmt.Sprintf("[auto-verify] Command failed (exit %d): %s", *e.ExitCode, e.Command)
		if e.Status == VerifyTimedOut {
			suffix := fmt.Sprintf(" (timed out after %s)", timeout)
			notice += suffix
			message += suffix
		}
	}
	detail := e.Output
	if len(e.Attempts) == 2 {
		first, second := e.Attempts[0], e.Attempts[1]
		detail = fmt.Sprintf("First attempt failed (exit %d)", *first.ExitCode)
		if first.Output != "" {
			detail += "\n" + first.Output
		}
		detail += "\nRetry " + second.Status.Label()
		if second.Status == VerifyFailed {
			detail += fmt.Sprintf(" (exit %d)", *second.ExitCode)
		}
		if second.Output != "" {
			detail += "\n" + second.Output
		}
	}
	if detail != "" {
		notice += "\n" + detail
		message += "\n" + detail
	}
	return notice, message
}

func (a *AgentLoop) runVerificationCommand(ctx context.Context, command string, scrub []string, out *cappedBuffer) error {
	runner := a.WorkerSettings.Runner
	root := a.WorkspaceRoot
	if runner.Restricted() && !a.isChildAgent {
		// Verify the combined eligible tree without exposing the parent's
		// ignored files, Git metadata, or writes from the verification run.
		baseline, err := captureWorkerBaseline(ctx, root, a.WorkerSettings.SensitivePatterns)
		if err != nil {
			return fmt.Errorf("capture workspace for restricted verification: %w", err)
		}
		checkout, _, err := baseline.checkout(ctx)
		if err != nil {
			return fmt.Errorf("create workspace for restricted verification: %w", err)
		}
		defer os.RemoveAll(checkout)
		root = checkout
	}
	return runner.Run(ctx, root, command, scrub, out, out)
}

func exitCode(err error) int {
	var exitErr *exec.ExitError
	if errors.As(err, &exitErr) {
		return exitErr.ExitCode()
	}
	return -1
}
