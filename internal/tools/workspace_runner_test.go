package tools

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"
)

func TestWorkspaceRunnerSelection(t *testing.T) {
	for _, name := range []string{"", ExecutionTrusted} {
		runner, err := NewWorkspaceRunner(name)
		if err != nil || runner.Mode() != ExecutionTrusted || runner.Restricted() {
			t.Fatalf("trusted setting %q = %v, %v", name, runner, err)
		}
	}
	if _, err := NewWorkspaceRunner("unrecognized"); err == nil {
		t.Fatal("unknown execution mode silently became trusted")
	}
	if runtime.GOOS != "linux" {
		runner, err := NewWorkspaceRunner(ExecutionRestricted)
		if err != nil {
			t.Fatal(err)
		}
		var out bytes.Buffer
		err = runner.Run(t.Context(), t.TempDir(), "echo should-not-run", nil, &out, &out)
		if err == nil || !strings.Contains(err.Error(), "requires a Linux host") || out.Len() != 0 {
			t.Fatalf("unsupported host did not fail closed: %q, %v", out.String(), err)
		}
	}
}

func requireRestrictedRunner(t *testing.T) *WorkspaceRunner {
	t.Helper()
	runner, err := NewWorkspaceRunner(ExecutionRestricted)
	if err != nil {
		t.Fatal(err)
	}
	if err := runner.Check(t.Context()); err != nil {
		t.Skipf("restricted execution unavailable on this host: %v", err)
	}
	return runner
}

func TestRestrictedWorkspaceRunnerIsolation(t *testing.T) {
	runner := requireRestrictedRunner(t)
	root := t.TempDir()
	outside := filepath.Join(t.TempDir(), "sentinel")
	if err := os.WriteFile(outside, []byte("outside"), 0o600); err != nil {
		t.Fatal(err)
	}
	gitDir := filepath.Join(root, ".git")
	if err := os.Mkdir(gitDir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(gitDir, "fixture"), []byte("metadata"), 0o600); err != nil {
		t.Fatal(err)
	}
	hostNet, err := os.Readlink("/proc/self/ns/net")
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("PERRIN_DUMMY_RUNNER_VALUE", "outside")
	cmd := fmt.Sprintf(`set -eu
test "$PWD" = /workspace
test -z "${PERRIN_DUMMY_RUNNER_VALUE:-}"
test ! -r %q
test -r .git/fixture
test ! -w .git/fixture
test "$(readlink /proc/self/ns/net)" != %q
printf 'allowed\n' > result.txt
printf 'private\n' > "$HOME/test"
`, outside, hostNet)
	var out bytes.Buffer
	if err := runner.Run(t.Context(), root, cmd, nil, &out, &out); err != nil {
		t.Fatalf("sandbox fixture: %v, %s", err, out.String())
	}
	if got, err := os.ReadFile(filepath.Join(root, "result.txt")); err != nil || string(got) != "allowed\n" {
		t.Fatalf("workspace writes unavailable: %q, %v", got, err)
	}
	if err := os.Symlink(filepath.Join(".git", "fixture"), filepath.Join(root, "alias.txt")); err != nil {
		t.Fatal(err)
	}
	registry := NewRegistry()
	if err := registry.Register(&FileWriteTool{}); err != nil {
		t.Fatal(err)
	}
	file := registry.ForWorkspace(root, nil, nil, runner).Get("file_write")
	for _, args := range []string{`{"path":".git/fixture","content":"changed"}`, `{"path":"alias.txt","content":"changed"}`} {
		if got, err := file.Execute(t.Context(), []byte(args)); err != nil || got.Error == "" {
			t.Fatalf("file tool could write checkout metadata: %+v, %v", got, err)
		}
	}
}

func TestRestrictedWorkspaceRunnerCancelsDescendants(t *testing.T) {
	runner := requireRestrictedRunner(t)
	root := t.TempDir()
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	started := filepath.Join(root, "started")
	finished := make(chan error, 1)
	go func() {
		var out bytes.Buffer
		// The child opens a session of its own. Namespace teardown must
		// still stop it before it can write the sentinel file.
		finished <- runner.Run(ctx, root,
			`setsid /bin/sh -c ': > started; while [ ! -e release ]; do sleep 0.05; done; : > escaped' & wait`, nil, &out, &out)
	}()
	deadline := time.Now().Add(5 * time.Second)
	for {
		if _, err := os.Stat(started); err == nil {
			break
		}
		select {
		case err := <-finished:
			t.Fatalf("sandbox exited before cancellation: %v", err)
		default:
		}
		if time.Now().After(deadline) {
			t.Fatal("background child did not start")
		}
		time.Sleep(5 * time.Millisecond)
	}
	cancel()
	select {
	case err := <-finished:
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("sandbox cancellation = %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("sandbox did not terminate")
	}
	if err := os.WriteFile(filepath.Join(root, "release"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	time.Sleep(time.Second)
	if _, err := os.Stat(filepath.Join(root, "escaped")); !os.IsNotExist(err) {
		t.Fatalf("background child survived cancellation: %v", err)
	}
}
