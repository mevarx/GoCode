package tools

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os/exec"
	"runtime"
	"strings"
	"time"
)

type ShellExecTool struct {
	Timeout        time.Duration
	WorkspaceRoot  string
	MaxOutputBytes int
	Runner         *WorkspaceRunner
	// EnvScrub lists additional env var names or patterns to drop from the
	// child process environment, on top of the built-in credential patterns.
	EnvScrub []string
	// Guard redacts secrets and warns about sensitive paths in previews. May be nil.
	Guard *ShellGuard
}

type shellExecArgs struct {
	Command string `json:"command"`
}

func (s *ShellExecTool) Spec() ToolSpec {
	desc := "Execute a shell command and return its stdout and stderr."
	if s.Runner.Restricted() {
		desc += " Runs in the sandbox at /workspace with private temporary files and no network."
	} else {
		desc += " Use this to run build commands, tests, list files, inspect the system, etc. The command runs in the user's shell with the workspace as its working directory. The shell is NOT confined to the workspace: it can read any file the user can. Do not use it to read credential or secret files — use file_read, which enforces the workspace boundary and sensitive-file protection."
	}
	return ToolSpec{
		Name:        "shell_exec",
		Description: desc,
		Parameters: json.RawMessage(`{
			"type": "object",
			"required": ["command"],
			"properties": {
				"command": {
					"type": "string",
					"description": "The shell command to execute"
				}
			}
		}`),
	}
}

func (s *ShellExecTool) RequiresApproval() bool {
	return true
}

// Preview returns command execution metadata without running the command.
func (s *ShellExecTool) Preview(ctx context.Context, args json.RawMessage) (Preview, error) {
	var a shellExecArgs
	if err := json.Unmarshal(args, &a); err != nil {
		return Preview{}, fmt.Errorf("invalid arguments: %v", err)
	}

	if strings.TrimSpace(a.Command) == "" {
		return Preview{}, fmt.Errorf("command cannot be empty")
	}

	timeout := s.timeout()
	workDir := s.WorkspaceRoot
	if s.Runner.Restricted() {
		workDir = "/workspace"
	} else if workDir == "" {
		workDir = "(current directory)"
	}

	desc := fmt.Sprintf("Command: %s\nWorking directory: %s\nTimeout: %s", a.Command, workDir, timeout)
	if s.Runner.Restricted() {
		desc += "\nExecution policy: " + s.Runner.Description()
	}
	desc += DescribeFlags(s.Guard.FlagSensitivePaths(a.Command))
	return Preview{
		Description: desc,
		Command:     a.Command,
		WorkDir:     workDir,
	}, nil
}

func (s *ShellExecTool) Execute(ctx context.Context, args json.RawMessage) (Result, error) {
	var a shellExecArgs
	if err := json.Unmarshal(args, &a); err != nil {
		return Result{Error: fmt.Sprintf("invalid arguments: %v", err)}, nil
	}

	if strings.TrimSpace(a.Command) == "" {
		return Result{Error: "command cannot be empty"}, nil
	}

	timeout := s.timeout()
	timeoutCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	maxOutput := s.maxOutput()
	stdoutBuf := &cappedWriter{max: maxOutput}
	stderrBuf := &cappedWriter{max: maxOutput}
	err := s.Runner.Run(timeoutCtx, s.WorkspaceRoot, a.Command, s.EnvScrub, stdoutBuf, stderrBuf)

	stdoutStr := stdoutBuf.String()
	if stdoutBuf.capped {
		stdoutStr += "\n... (output truncated)"
	}
	stderrStr := stderrBuf.String()
	if stderrBuf.capped {
		stderrStr += "\n... (output truncated)"
	}

	// SECURITY: redact credentials before they reach the model or transcript.
	var redactions []string
	if s.Guard != nil {
		var hits []string
		stdoutStr, hits = s.Guard.RedactSecrets(stdoutStr)
		redactions = append(redactions, hits...)
		stderrStr, hits = s.Guard.RedactSecrets(stderrStr)
		redactions = append(redactions, hits...)
	}

	var output strings.Builder
	if len(stdoutStr) > 0 {
		output.WriteString("STDOUT:\n")
		output.WriteString(stdoutStr)
	}
	if len(stderrStr) > 0 {
		if output.Len() > 0 {
			output.WriteString("\n")
		}
		output.WriteString("STDERR:\n")
		output.WriteString(stderrStr)
	}

	result := Result{
		Output: output.String(),
	}
	result.Output += DescribeRedactions(redactions)

	if err != nil {
		if timeoutCtx.Err() == context.DeadlineExceeded {
			result.Error = fmt.Sprintf("command timed out after %s", timeout)
		} else if ctx.Err() == context.Canceled {
			result.Error = "command was cancelled"
		} else {
			result.Error = fmt.Sprintf("command failed: %v", err)
		}
		if output.Len() > 0 {
			result.Error = fmt.Sprintf("%s\n%s", result.Error, output.String())
		}
	}

	return result, nil
}

// shellTerminateGrace is how long a timed-out shell has to exit after a
// graceful interrupt before its process group is killed outright.
const shellTerminateGrace = 2 * time.Second

// RunWorkspaceCommand runs a shell command using the same environment and
// cancellation rules as shell_exec. Callers supply bounded output writers.
func RunWorkspaceCommand(ctx context.Context, root, command string, scrub []string, stdout, stderr io.Writer) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	var cmd *exec.Cmd
	if runtime.GOOS == "windows" {
		cmd = exec.Command("cmd", "/C", command)
	} else {
		cmd = exec.Command("sh", "-c", command)
	}
	cmd.Dir = root
	cmd.Env = ScrubbedEnv(scrub)
	if root != "" && runtime.GOOS != "windows" {
		cmd.Env = append(cmd.Env, "PWD="+root)
	}
	return runWorkspaceProcess(ctx, cmd, stdout, stderr)
}

// RunWorkspaceProgram runs a fixed executable and arguments without a shell.
func RunWorkspaceProgram(ctx context.Context, root, executable string, args, env []string, stdout, stderr io.Writer) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	cmd := exec.Command(executable, args...)
	cmd.Dir, cmd.Env = root, env
	return runWorkspaceProcess(ctx, cmd, stdout, stderr)
}

func runWorkspaceProcess(ctx context.Context, cmd *exec.Cmd, stdout, stderr io.Writer) error {
	configureShellProcess(cmd)
	cmd.WaitDelay = waitDelayGrace
	cmd.Stdout, cmd.Stderr = stdout, stderr
	return runShellProcess(ctx, cmd)
}

// runShellProcess starts cmd and waits for it, terminating the shell's whole
// process group when ctx is done. Wait is called exactly once and the wait
// goroutine is always drained, so no pipes or goroutines leak.
func runShellProcess(ctx context.Context, cmd *exec.Cmd) error {
	if err := cmd.Start(); err != nil {
		return err
	}

	waitDone := make(chan error, 1)
	go func() { waitDone <- cmd.Wait() }()

	select {
	case err := <-waitDone:
		return err
	case <-ctx.Done():
	}

	// SECURITY: backgrounded grandchildren survive a plain shell kill, so signal
	// the entire process group instead.
	_ = interruptShellProcess(cmd)

	grace := time.NewTimer(shellTerminateGrace)
	defer grace.Stop()
	select {
	case err := <-waitDone:
		_ = killShellProcess(cmd)
		return err
	case <-grace.C:
		_ = killShellProcess(cmd)
		return <-waitDone
	}
}

// waitDelayGrace bounds pipe release after exit/cancellation.
const waitDelayGrace = 2 * time.Second

// cappedWriter discards bytes beyond max instead of buffering them.
type cappedWriter struct {
	buf    []byte
	max    int
	capped bool
}

func (w *cappedWriter) Write(p []byte) (int, error) {
	if w.max > 0 && len(w.buf) >= w.max {
		w.capped = true
		return len(p), nil
	}
	if w.max > 0 {
		if room := w.max - len(w.buf); len(p) > room {
			w.buf = append(w.buf, p[:room]...)
			w.capped = true
			return len(p), nil
		}
	}
	w.buf = append(w.buf, p...)
	return len(p), nil
}

func (w *cappedWriter) String() string {
	return string(w.buf)
}

func (s *ShellExecTool) timeout() time.Duration {
	if s.Timeout > 0 {
		return s.Timeout
	}
	return 30 * time.Second
}

func (s *ShellExecTool) maxOutput() int {
	if s.MaxOutputBytes > 0 {
		return s.MaxOutputBytes
	}
	return 1024 * 1024 // 1MB default
}
