package agent

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"unicode/utf8"

	"github.com/mevarx/Perrin/internal/ignore"
)

func (a *AgentLoop) prepareWorkerPatch(ctx context.Context, patch *workerPatch) (*workerPatch, error) {
	root, err := os.OpenRoot(a.WorkspaceRoot)
	if err != nil {
		return nil, err
	}
	defer root.Close()
	matcher := ignore.NewSensitiveMatcher(ignore.LoadMatcher(a.WorkspaceRoot), a.WorkerSettings.SensitivePatterns)
	effective := &workerPatch{ID: patch.ID, Diff: patch.Diff}
	rebased, total := false, 0
	var permissions strings.Builder
	for _, change := range patch.Files {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		if err := checkWorkerPath(a.WorkspaceRoot, change.Path, matcher); err != nil {
			return nil, err
		}
		current, err := readWorkspaceFile(root, change.Path, maxWorkerPatchBytes)
		if err != nil {
			return nil, fmt.Errorf("worker patch conflict: %w", err)
		}
		if current.state() != change.Before.state() {
			merged, err := mergeWorkerFile(ctx, change, current)
			if err != nil {
				return nil, err
			}
			change.Before, change.After = current, merged
			rebased = true
		}
		for _, file := range []*workspaceFile{change.Before, change.After} {
			if file != nil {
				total += len(file.Data)
			}
		}
		if total > maxWorkerPatchBytes {
			return nil, errors.New("effective worker patch exceeds the patch size limit")
		}
		effective.Files = append(effective.Files, change)
		if change.Before != nil && change.After != nil && change.Before.Mode != change.After.Mode {
			fmt.Fprintf(&permissions, "Permissions for %q change from %04o to %04o\n", change.Path, change.Before.Mode, change.After.Mode)
		}
	}
	if rebased {
		effective.Diff, err = effectiveWorkerDiff(ctx, effective.Files)
		if err != nil {
			return nil, err
		}
	}
	effective.Diff = permissions.String() + effective.Diff
	return effective, nil
}

func checkWorkerPath(root, path string, matcher *ignore.SensitiveMatcher) error {
	target := filepath.Join(root, path)
	if matcher.IsIgnored(target, false) || matcher.IsSensitive(target) != "" {
		return fmt.Errorf("worker patch conflict: %s is excluded", path)
	}
	return nil
}

func mergeWorkerFile(ctx context.Context, change workerFileChange, current *workspaceFile) (*workspaceFile, error) {
	base, worker := change.Before, change.After
	for _, file := range []*workspaceFile{base, current, worker} {
		if file == nil || !utf8.Valid(file.Data) || bytes.IndexByte(file.Data, 0) >= 0 {
			return nil, fmt.Errorf("worker patch conflict: %s changed since the worker baseline and is not a regular text edit", change.Path)
		}
	}
	mode := worker.Mode
	if current.Mode != base.Mode {
		if worker.Mode != base.Mode && current.Mode != worker.Mode {
			return nil, fmt.Errorf("worker patch conflict: %s has competing permission changes", change.Path)
		}
		mode = current.Mode
	}
	merged := &workspaceFile{Mode: mode}
	switch {
	case bytes.Equal(current.Data, base.Data):
		merged.Data = worker.Data
	case bytes.Equal(worker.Data, base.Data):
		merged.Data = current.Data
	case bytes.Equal(current.Data, worker.Data):
		// Equal edits from distinct patches still overlap. An accept retry of
		// the same patch is handled through its journal status.
		return nil, fmt.Errorf("worker patch conflict: %s has overlapping edits already in the workspace", change.Path)
	default:
		data, err := mergeWorkerText(ctx, change.Path, current.Data, base.Data, worker.Data)
		if err != nil {
			return nil, err
		}
		merged.Data = data
	}
	return merged, nil
}

func mergeWorkerText(ctx context.Context, path string, current, base, worker []byte) ([]byte, error) {
	dir, err := os.MkdirTemp("", "perrin-worker-merge-")
	if err != nil {
		return nil, err
	}
	defer os.RemoveAll(dir)
	for _, file := range []struct {
		name string
		data []byte
	}{{"parent", current}, {"base", base}, {"worker", worker}} {
		if err := os.WriteFile(filepath.Join(dir, file.name), file.data, 0o600); err != nil {
			return nil, err
		}
	}
	data, err := workspaceGit(ctx, dir, nil, "merge-file", "--stdout", "--diff3", "parent", "base", "worker")
	if err == nil {
		return data, nil
	}
	var exit *exec.ExitError
	if errors.As(err, &exit) && exit.ExitCode() > 0 && exit.ExitCode() <= 127 && len(data) > 0 {
		// Bound diagnostic output and show the overlapping portion, even when
		// the conflict is near the end of a large file.
		if start := bytes.Index(data, []byte("<<<<<<< parent\n")); start >= 0 {
			data = data[start:]
			if end := bytes.Index(data, []byte(">>>>>>> worker\n")); end >= 0 {
				data = data[:end+len(">>>>>>> worker\n")]
			}
		}
		const maxConflictExcerpt = 2048
		if len(data) > maxConflictExcerpt {
			data = data[:maxConflictExcerpt]
			return nil, fmt.Errorf("worker patch conflict: %s has overlapping edits\n%s\n[excerpt truncated]", path, data)
		}
		return nil, fmt.Errorf("worker patch conflict: %s has overlapping edits\n%s", path, data)
	}
	return nil, fmt.Errorf("could not merge worker edits to %s: %w", path, err)
}

func effectiveWorkerDiff(ctx context.Context, changes []workerFileChange) (string, error) {
	baseline := &workerBaseline{files: make(map[string]*workspaceFile, len(changes))}
	after := make(map[string]*workspaceFile, len(changes))
	for _, change := range changes {
		if change.Before != nil {
			baseline.files[change.Path] = change.Before
		}
		if change.After != nil {
			after[change.Path] = change.After
		}
	}
	dir, tree, err := baseline.checkout(ctx)
	if err != nil {
		return "", err
	}
	defer os.RemoveAll(dir)
	for _, change := range changes {
		if change.After == nil {
			continue
		}
		path := filepath.Join(dir, change.Path)
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			return "", err
		}
		if err := os.WriteFile(path, change.After.Data, change.After.Mode); err != nil {
			return "", err
		}
		if err := os.Chmod(path, change.After.Mode); err != nil {
			return "", err
		}
	}
	return workerTreeDiff(ctx, dir, tree, after)
}
