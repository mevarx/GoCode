package tools

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"time"
)

const (
	ExecutionTrusted    = "trusted"
	ExecutionRestricted = "restricted"
)

// WorkspaceRunner selects how a shell command is launched. A nil runner uses
// the existing trusted-local execution path.
type WorkspaceRunner struct {
	restricted bool
}

func NewWorkspaceRunner(mode string) (*WorkspaceRunner, error) {
	switch strings.TrimSpace(mode) {
	case "", ExecutionTrusted:
		return nil, nil
	case ExecutionRestricted:
		return &WorkspaceRunner{restricted: true}, nil
	default:
		return nil, fmt.Errorf("invalid tools.worker_execution %q (expected trusted or restricted)", mode)
	}
}

func (r *WorkspaceRunner) Restricted() bool {
	return r != nil && r.restricted
}

func (r *WorkspaceRunner) Mode() string {
	if r.Restricted() {
		return ExecutionRestricted
	}
	return ExecutionTrusted
}

func (r *WorkspaceRunner) Description() string {
	if r.Restricted() {
		return "restricted Linux execution, workspace writes, read-only system tools, private temporary files, no network or inherited environment"
	}
	return "trusted local execution with the invoking user's filesystem and network access"
}

// Check exercises the same namespace setup as a restricted command. A
// missing backend or unsupported host fails before a worker is started.
func (r *WorkspaceRunner) Check(ctx context.Context) error {
	if !r.Restricted() {
		return nil
	}
	dir, err := os.MkdirTemp("", "perrin-runner-check-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(dir)
	checkCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	out := &cappedWriter{max: 2048}
	if err := r.Run(checkCtx, dir, "true", nil, io.Discard, out); err != nil {
		detail := strings.TrimSpace(out.String())
		if detail != "" {
			return fmt.Errorf("restricted worker execution is unavailable: %w (%s)", err, detail)
		}
		return fmt.Errorf("restricted worker execution is unavailable: %w", err)
	}
	return nil
}

// Run uses a desktop shell or a Bubblewrap namespace, with the same bounded
// output and cancellation plumbing in both modes.
func (r *WorkspaceRunner) Run(ctx context.Context, root, command string, scrub []string, stdout, stderr io.Writer) error {
	if !r.Restricted() {
		return RunWorkspaceCommand(ctx, root, command, scrub, stdout, stderr)
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	cmd, err := restrictedWorkspaceCommand(root, command)
	if err != nil {
		return err
	}
	err = runWorkspaceProcess(ctx, cmd, stdout, stderr)
	if ctx.Err() != nil {
		return ctx.Err()
	}
	return err
}

func restrictedWorkspaceCommand(root, command string) (*exec.Cmd, error) {
	if runtime.GOOS != "linux" {
		return nil, errors.New("restricted execution requires a Linux host with Bubblewrap")
	}
	// Do not resolve the enforcement backend through the workspace's PATH.
	backend := "/usr/bin/bwrap"
	info, err := os.Stat(backend)
	if err != nil || !info.Mode().IsRegular() || info.Mode().Perm()&0o111 == 0 {
		return nil, errors.New("install Bubblewrap at /usr/bin/bwrap to use restricted execution")
	}
	if !filepath.IsAbs(root) {
		return nil, errors.New("restricted execution requires an absolute workspace path")
	}
	root, err = filepath.EvalSymlinks(root)
	if err != nil {
		return nil, fmt.Errorf("resolve restricted workspace: %w", err)
	}
	if root == "/" {
		return nil, errors.New("the filesystem root cannot be a restricted workspace")
	}
	args := []string{
		"--unshare-user", "--unshare-all", "--disable-userns",
		"--die-with-parent", "--new-session", "--cap-drop", "ALL",
		"--ro-bind", "/usr", "/usr",
		"--ro-bind", "/bin", "/bin",
		"--ro-bind-try", "/lib", "/lib",
		"--ro-bind-try", "/lib64", "/lib64",
		"--ro-bind-try", "/etc/ld.so.cache", "/etc/ld.so.cache",
		"--ro-bind-try", "/etc/alternatives", "/etc/alternatives",
		"--proc", "/proc", "--dev", "/dev",
		"--tmpfs", "/tmp", "--dir", "/tmp/perrin-home",
		"--bind", root, "/workspace",
	}
	// Perrin reads the checkout's Git metadata after each restricted run.
	// Keep it read-only in the command namespace.
	gitDir := filepath.Join(root, ".git")
	if info, err := os.Lstat(gitDir); err == nil {
		if !info.IsDir() {
			return nil, errors.New("restricted workspace Git metadata must be a directory")
		}
		args = append(args, "--ro-bind", gitDir, "/workspace/.git")
	} else if !os.IsNotExist(err) {
		return nil, fmt.Errorf("inspect restricted workspace Git metadata: %w", err)
	}
	args = append(args,
		"--chdir", "/workspace", "--clearenv",
		"--setenv", "PATH", "/usr/local/bin:/usr/bin:/bin",
		"--setenv", "HOME", "/tmp/perrin-home",
		"--setenv", "TMPDIR", "/tmp",
		"--setenv", "PWD", "/workspace",
		"--setenv", "LANG", "C.UTF-8",
		"--", "/bin/sh", "-c", command,
	)
	cmd := exec.Command(backend, args...)
	cmd.Env = []string{"PATH=/usr/bin:/bin", "LANG=C"}
	return cmd, nil
}
