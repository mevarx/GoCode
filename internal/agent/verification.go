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
	VerifyPassed   VerificationStatus = "passed"
	VerifyFailed   VerificationStatus = "failed"
	VerifySkipped  VerificationStatus = "skipped"
	VerifyTimedOut VerificationStatus = "timed_out"
)

type VerificationEvidence struct {
	Command         string                   `json:"command"`
	Workspace       string                   `json:"workspace"`
	ExecutionPolicy string                   `json:"execution_policy,omitempty"`
	Status          VerificationStatus       `json:"status"`
	ExitCode        *int                     `json:"exit_code,omitempty"`
	DurationMS      int64                    `json:"duration_ms"`
	Output          string                   `json:"output,omitempty"`
	Diagnostics     []VerificationDiagnostic `json:"diagnostics,omitempty"`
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
func (a *AgentLoop) runAutoVerify(ctx context.Context) {
	evidence := a.skippedVerification()
	command := strings.TrimSpace(a.VerifyCommand)
	if command == "" || ctx.Err() != nil {
		if a.isChildAgent {
			a.verification = append(a.verification, evidence)
		}
		return
	}
	timeout := a.VerifyTimeout
	if timeout <= 0 {
		timeout = DefaultVerifyTimeout
	}
	vctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	settle, err := a.mutationRecorder()(tools.MutationIntent{Name: "verify_command", Summary: evidence.Command})
	if err != nil {
		a.emit(LoopEvent{Kind: EventError, Text: fmt.Sprintf("Could not record verification intent: %v", err)})
		if a.isChildAgent {
			evidence.Output = "Verification intent could not be persisted."
			a.verification = append(a.verification, evidence)
		}
		return
	}
	out := &cappedBuffer{limit: maxVerifyOutput}
	started := time.Now()
	scrub := []string{"GIT_*"}
	if a.ToolRegistry != nil {
		if shell, ok := a.ToolRegistry.Get("shell_exec").(*tools.ShellExecTool); ok {
			scrub = append(scrub, shell.EnvScrub...)
		}
	}
	err = a.runVerificationCommand(vctx, command, scrub, out)
	evidence.DurationMS = time.Since(started).Milliseconds()
	output := strings.TrimSpace(out.String())
	if err != nil && output == "" {
		output = err.Error()
	}
	if out.truncated {
		output += "\n… (truncated)"
	}
	evidence.Output, _ = tools.RedactToolOutput(output)
	evidence.Diagnostics = verificationDiagnostics(evidence.Output)
	if a.WorkerSettings.Runner.Restricted() {
		for i := range evidence.Diagnostics {
			if relative, ok := strings.CutPrefix(evidence.Diagnostics[i].Path, "/workspace/"); ok {
				evidence.Diagnostics[i].Path = filepath.Join(a.WorkspaceRoot, filepath.FromSlash(relative))
			}
		}
	}

	code := 0
	switch {
	case vctx.Err() == context.DeadlineExceeded:
		evidence.Status = VerifyTimedOut
		code = exitCode(err)
	case err == nil && ctx.Err() == nil:
		evidence.Status = VerifyPassed
	default:
		evidence.Status = VerifyFailed
		code = exitCode(err)
	}
	evidence.ExitCode = &code

	status := "completed"
	if vctx.Err() != nil {
		status = "outcome unknown"
	}
	if err := settle(status); err != nil {
		a.emit(LoopEvent{Kind: EventError, Text: fmt.Sprintf("Could not persist verification outcome: %v", err)})
	}
	if a.isChildAgent {
		a.verification = append(a.verification, evidence)
	} else if store := a.journalStore(); store != nil {
		data, err := json.Marshal(evidence)
		if err == nil {
			err = store.PutJournalEntry(a.Session.ID(), a.WorkspaceRoot, session.JournalEntry{
				ID: session.GenerateID(), RunID: a.runID, Kind: "verification", Status: string(evidence.Status), Payload: data,
			})
		}
		if err != nil {
			a.emit(LoopEvent{Kind: EventError, Text: fmt.Sprintf("Could not persist verification evidence: %v", err)})
		}
	}
	notice := fmt.Sprintf("[auto-verify] %s passed", evidence.Command)
	if evidence.Status != VerifyPassed {
		message := fmt.Sprintf("[auto-verify] Command failed (exit %d): %s", code, evidence.Command)
		notice = fmt.Sprintf("[auto-verify] %s failed (exit %d)", evidence.Command, code)
		if evidence.Status == VerifyTimedOut {
			suffix := fmt.Sprintf(" (timed out after %s)", timeout)
			message += suffix
			notice += suffix
		}
		if evidence.Output != "" {
			message += "\n" + evidence.Output
			notice += "\n" + evidence.Output
		}
		a.Session.AddMessage(provider.Message{Role: "user", Content: message})
	}
	a.emit(LoopEvent{Kind: EventNotice, Text: notice, Verification: &evidence})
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
