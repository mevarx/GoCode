package tools

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/mevarx/Perrin/internal/ignore"
)

type FilePatchTool struct {
	IgnoreMatcher    ignore.Matcher
	SensitiveMatcher *ignore.SensitiveMatcher
	WorkspaceRoot    string
	OnModified       func(path string)

	snapshots fileSnapshotStore
}

type filePatchArgs struct {
	Path    string `json:"path"`
	Find    string `json:"find"`
	Replace string `json:"replace"`
}

func (f *FilePatchTool) Spec() ToolSpec {
	return ToolSpec{
		Name:        "file_patch",
		Description: "Apply a find-and-replace edit to a file. Replaces exactly one match of 'find' with 'replace'. Use this for targeted edits instead of rewriting the entire file. The user will see a diff of the changes before approving.",
		Parameters: json.RawMessage(`{
			"type": "object",
			"required": ["path", "find", "replace"],
			"properties": {
				"path": {
					"type": "string",
					"description": "Absolute or relative path to the file to patch (relative to workspace root)"
				},
				"find": {
					"type": "string",
					"description": "The exact string to find in the file (must match exactly once)"
				},
				"replace": {
					"type": "string",
					"description": "The string to replace the found text with"
				}
			}
		}`),
	}
}

func (f *FilePatchTool) RequiresApproval() bool {
	return true
}

// Preview shows a diff preview without modifying files.
func (f *FilePatchTool) Preview(ctx context.Context, args json.RawMessage) (Preview, error) {
	a, path, oldContent, err := f.readTarget(args)
	if err != nil {
		return Preview{}, err
	}

	newContent, err := uniqueReplacement(path, oldContent, a)
	if err != nil {
		return Preview{}, err
	}
	diff := generateUnifiedDiff(path, oldContent, newContent)

	// SECURITY: remember the file the diff was computed from so Execute can
	// refuse to apply a patch the user did not approve.
	snap, err := snapshotForContent(path, []byte(oldContent))
	if err != nil {
		return Preview{}, fmt.Errorf("failed to resolve %s: %v", path, err)
	}
	f.snapshots.put(filePatchSnapshotKey(path, a.Find, a.Replace), snap)

	return Preview{
		Description: fmt.Sprintf("Patch %s", path),
		Diff:        diff,
	}, nil
}

// Execute applies the patch. Called only after approval.
func (f *FilePatchTool) Execute(ctx context.Context, args json.RawMessage) (Result, error) {
	a, path, oldContent, err := f.readTarget(args)
	if err != nil {
		return Result{Error: err.Error()}, nil
	}

	// SECURITY: refuse a patch whose precondition changed after preview.
	snapKey := filePatchSnapshotKey(path, a.Find, a.Replace)
	if snap, ok := f.snapshots.get(snapKey); ok {
		current, snapErr := snapshotForContent(path, []byte(oldContent))
		if snapErr != nil {
			return Result{Error: fmt.Sprintf("%s: cannot verify file state: %v", path, snapErr)}, nil
		}
		if !snap.matches(current) {
			return Result{Error: fileChangedSinceApprovalError(path)}, nil
		}
	}

	newContent, err := uniqueReplacement(path, oldContent, a)
	if err != nil {
		return Result{Error: err.Error()}, nil
	}
	diff := generateUnifiedDiff(path, oldContent, newContent)

	finish, err := beginFileMutation(ctx, "file_patch", path, []byte(oldContent), []byte(newContent), f.WorkspaceRoot)
	if err != nil {
		return Result{Error: fmt.Sprintf("cannot record file mutation: %v", err)}, nil
	}
	if err := os.WriteFile(path, []byte(newContent), 0o644); err != nil {
		return Result{Error: fmt.Sprintf("cannot write file: %v", err), OutcomeUnknown: hasMutationRecorder(ctx)}, nil
	}
	if err := finish("completed"); err != nil {
		return Result{Error: fmt.Sprintf("outcome unknown: cannot persist the file result: %v", err), OutcomeUnknown: true}, nil
	}
	f.snapshots.remove(snapKey)

	// SECURITY: drop pre-write identities so the next check cannot serve stale hardlinks.
	InvalidateSensitiveIdentityCache(f.WorkspaceRoot)

	if f.OnModified != nil {
		f.OnModified(path)
	}

	return Result{
		Output: fmt.Sprintf("Successfully patched %s", path), Diff: diff,
		EditedPath: path, EditedSource: captureEditedSource(ctx, newContent),
	}, nil
}

// filePatchSnapshotKey identifies a preview by target path and patch operation.
func filePatchSnapshotKey(path, find, replace string) string {
	return path + "\x00" + find + "\x00" + replace
}

func (f *FilePatchTool) readTarget(args json.RawMessage) (filePatchArgs, string, string, error) {
	var a filePatchArgs
	if err := json.Unmarshal(args, &a); err != nil {
		return a, "", "", fmt.Errorf("invalid arguments: %v", err)
	}

	if a.Path == "" {
		return a, "", "", fmt.Errorf("path cannot be empty")
	}
	if a.Find == "" {
		return a, "", "", fmt.Errorf("find string cannot be empty")
	}

	var path string
	if f.WorkspaceRoot != "" {
		validatedPath, err := ValidatePath(f.WorkspaceRoot, a.Path)
		if err != nil {
			return a, "", "", err
		}
		path = validatedPath
	} else {
		path = filepath.Clean(a.Path)
	}

	if f.SensitiveMatcher != nil {
		blocked, reason, err := CheckSensitiveFile(f.SensitiveMatcher, path, false)
		if err != nil {
			return a, "", "", err
		}
		if blocked {
			return a, "", "", fmt.Errorf("%s: %s", path, reason)
		}
		// SECURITY: hardlink aliases share inodes with sensitive files.
		if f.WorkspaceRoot != "" {
			if info, statErr := os.Stat(path); statErr == nil && !info.IsDir() {
				if IsBlockedByIdentity(SensitiveIdentitySet(f.WorkspaceRoot, f.SensitiveMatcher), info) {
					return a, "", "", fmt.Errorf("%s: access denied: matches a sensitive file (hardlink alias)", path)
				}
			}
		}
	} else if f.IgnoreMatcher != nil && f.IgnoreMatcher.IsIgnored(path, false) {
		return a, "", "", fmt.Errorf("file %s is ignored by ignore rules (.perrinignore/.gitignore)", path)
	}

	data, err := os.ReadFile(path)
	if err != nil {
		if os.IsNotExist(err) {
			return a, "", "", fmt.Errorf("file not found: %s", path)
		}
		return a, "", "", fmt.Errorf("cannot read file: %v", err)
	}

	return a, path, string(data), nil
}

func uniqueReplacement(path, content string, args filePatchArgs) (string, error) {
	first := strings.Index(content, args.Find)
	if first < 0 {
		return "", fmt.Errorf("find string not found in %s", path)
	}
	// Advance by one byte so overlapping candidates are also ambiguous.
	second := strings.Index(content[first+1:], args.Find)
	if second < 0 {
		return content[:first] + args.Replace + content[first+len(args.Find):], nil
	}

	const maxCandidates = 5
	var detail strings.Builder
	lastOffset, line := 0, 1
	matchLines := strings.Count(args.Find[:len(args.Find)-1], "\n")
	offset := first
	for i := 0; i < maxCandidates; i++ {
		line += strings.Count(content[lastOffset:offset], "\n")
		start := max(0, offset-48)
		end := min(len(content), offset+min(len(args.Find), 96)+48)
		fmt.Fprintf(&detail, "\n  lines %d–%d, byte %d: %q", line, line+matchLines, offset+1, content[start:end])
		lastOffset = offset
		next := strings.Index(content[offset+1:], args.Find)
		if next < 0 {
			break
		}
		offset += next + 1
		if i == maxCandidates-1 {
			detail.WriteString("\n  … additional candidates omitted")
		}
	}
	return "", fmt.Errorf("find string matches multiple locations in %s. Use a longer find string with unique surrounding context.%s", path, detail.String())
}
