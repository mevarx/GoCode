package tools

import (
	"path/filepath"
	"strings"

	"github.com/mevarx/Perrin/internal/ignore"
)

// WorkspaceBinder is the explicit opt-in for an additional tool that can be
// rebound to a disposable worktree. External integrations are absent unless
// they provide their own workspace binding.
type WorkspaceBinder interface {
	BindWorkspace(root string) Tool
}

// ForWorkspace re-creates stateful built-ins for a worker; preview snapshots,
// tool roots and file-change callbacks belong to that worker alone.
func (r *Registry) ForWorkspace(root string, patterns []string, modified func(string), runner *WorkspaceRunner) *Registry {
	child := NewRegistry()
	inner := ignore.LoadMatcher(root)
	if runner.Restricted() {
		inner = restrictedCheckoutMatcher{Matcher: inner}
	}
	matcher := ignore.NewSensitiveMatcher(inner, patterns)
	for _, name := range r.List() {
		var bound Tool
		switch tool := r.Get(name).(type) {
		case *FileReadTool:
			bound = &FileReadTool{WorkspaceRoot: root, SensitiveMatcher: matcher, MaxFileBytes: tool.MaxFileBytes}
		case *FileWriteTool:
			bound = &FileWriteTool{WorkspaceRoot: root, SensitiveMatcher: matcher, OnModified: modified}
		case *FilePatchTool:
			bound = &FilePatchTool{WorkspaceRoot: root, SensitiveMatcher: matcher, OnModified: modified}
		case *CodeSearchTool:
			bound = &CodeSearchTool{WorkspaceRoot: root, SensitiveMatcher: matcher, MaxFileBytes: tool.MaxFileBytes, MaxScanLines: tool.MaxScanLines}
		case *ShellExecTool:
			copy := *tool
			copy.WorkspaceRoot = root
			copy.Runner = runner
			copy.EnvScrub = append(append([]string(nil), tool.EnvScrub...), "GIT_*")
			copy.Guard = &ShellGuard{SensitiveMatcher: matcher}
			if tool.Guard != nil {
				copy.Guard.RedactSecretOutput = tool.Guard.RedactSecretOutput
			}
			bound = &copy
		case WorkspaceBinder:
			if !runner.Restricted() {
				bound = tool.BindWorkspace(root)
			}
		}
		if bound != nil {
			_ = child.Register(bound)
		}
	}
	return child
}

// File tools run in Perrin and therefore need the same Git metadata boundary
// as the restricted shell. Check resolved aliases as well as the input path.
type restrictedCheckoutMatcher struct {
	ignore.Matcher
}

func (m restrictedCheckoutMatcher) IsIgnored(path string, isDir bool) bool {
	if m.Matcher.IsIgnored(path, isDir) || inGitMetadata(path) {
		return true
	}
	resolved, err := resolveExistingAncestor(path)
	return err == nil && inGitMetadata(resolved)
}

func inGitMetadata(path string) bool {
	for part := range strings.SplitSeq(filepath.ToSlash(path), "/") {
		if part == ".git" {
			return true
		}
	}
	return false
}
