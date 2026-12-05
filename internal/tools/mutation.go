package tools

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"os"
	"path/filepath"
)

// FileState identifies a file's presence and exact bytes without recording its
// contents in the mutation journal.
type FileState struct {
	Exists bool   `json:"exists"`
	Digest string `json:"digest,omitempty"`
	Mode   uint32 `json:"mode,omitempty"`
}

func StateForBytes(data []byte, mode os.FileMode) FileState {
	sum := sha256.Sum256(data)
	return FileState{Exists: true, Digest: hex.EncodeToString(sum[:]), Mode: uint32(mode.Perm())}
}

type FileChange struct {
	Path   string    `json:"path"`
	Before FileState `json:"before"`
	After  FileState `json:"after"`
}

type mutationRecorderKey struct{}
type editedSourceKey struct{}

// WithEditedSource lets a focused edit check inspect the bytes the file tool
// just wrote, without a second read of the workspace.
func WithEditedSource(ctx context.Context) context.Context {
	return context.WithValue(ctx, editedSourceKey{}, true)
}

func captureEditedSource(ctx context.Context, content string) string {
	if ctx.Value(editedSourceKey{}) == true {
		return content
	}
	return ""
}

// MutationRecorder commits an intent and returns the function that settles it.
// Callers start recording after validation and before the first side effect.
type MutationRecorder func(intent MutationIntent) (func(status string) error, error)

type MutationIntent struct {
	Name        string       `json:"name"`
	Files       []FileChange `json:"files,omitempty"`
	Fingerprint string       `json:"fingerprint,omitempty"`
	Summary     string       `json:"summary,omitempty"`
}

func WithMutationRecorder(ctx context.Context, record MutationRecorder) context.Context {
	return context.WithValue(ctx, mutationRecorderKey{}, record)
}

func BeginMutation(ctx context.Context, intent MutationIntent) (func(string) error, error) {
	if record, ok := ctx.Value(mutationRecorderKey{}).(MutationRecorder); ok {
		return record(intent)
	}
	return func(string) error { return nil }, nil
}

func fileChange(path string, current, replacement []byte, workspace string) (FileChange, error) {
	info, err := os.Stat(path)
	if err != nil && !os.IsNotExist(err) {
		return FileChange{}, err
	}
	change := FileChange{Path: path}
	if workspace != "" {
		var relErr error
		change.Path, relErr = filepath.Rel(workspace, path)
		if relErr != nil {
			return change, relErr
		}
	}
	mode := os.FileMode(0o644)
	if info != nil {
		mode = info.Mode()
		change.Before = StateForBytes(current, mode)
	}
	change.After = StateForBytes(replacement, mode)
	return change, nil
}

func beginFileMutation(ctx context.Context, name, path string, current, replacement []byte, workspace string) (func(string) error, error) {
	if _, ok := ctx.Value(mutationRecorderKey{}).(MutationRecorder); !ok {
		return func(string) error { return nil }, nil
	}
	change, err := fileChange(path, current, replacement, workspace)
	if err != nil {
		return nil, err
	}
	return BeginMutation(ctx, MutationIntent{Name: name, Files: []FileChange{change}})
}

func hasMutationRecorder(ctx context.Context) bool {
	_, ok := ctx.Value(mutationRecorderKey{}).(MutationRecorder)
	return ok
}

func toolMutationIntent(name string, args json.RawMessage) MutationIntent {
	var normalized bytes.Buffer
	var object map[string]json.RawMessage
	if json.Unmarshal(args, &object) == nil && object != nil {
		args, _ = json.Marshal(object)
	}
	if err := json.Compact(&normalized, args); err != nil {
		normalized.Write(args)
	}
	digest := sha256.Sum256(normalized.Bytes())
	intent := MutationIntent{Name: name, Fingerprint: hex.EncodeToString(digest[:])}
	if name == "shell_exec" {
		var shell shellExecArgs
		if json.Unmarshal(args, &shell) == nil {
			command, _ := RedactToolOutput(shell.Command)
			runes := []rune(command)
			intent.Summary = string(runes[:min(len(runes), 160)])
		}
	}
	return intent
}
