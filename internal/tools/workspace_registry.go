package tools

import "github.com/mevarx/Perrin/internal/ignore"

// WorkspaceBinder is the explicit opt-in for an additional tool that can be
// rebound to a disposable worktree. External integrations are absent unless
// they provide their own workspace binding.
type WorkspaceBinder interface {
	BindWorkspace(root string) Tool
}

// ForWorkspace re-creates stateful built-ins for a worker; preview snapshots,
// tool roots and file-change callbacks belong to that worker alone.
func (r *Registry) ForWorkspace(root string, patterns []string, modified func(string)) *Registry {
	child := NewRegistry()
	matcher := ignore.NewSensitiveMatcher(ignore.LoadMatcher(root), patterns)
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
			copy.EnvScrub = append(append([]string(nil), tool.EnvScrub...), "GIT_*")
			copy.Guard = &ShellGuard{SensitiveMatcher: matcher}
			if tool.Guard != nil {
				copy.Guard.RedactSecretOutput = tool.Guard.RedactSecretOutput
			}
			bound = &copy
		case WorkspaceBinder:
			bound = tool.BindWorkspace(root)
		}
		if bound != nil {
			_ = child.Register(bound)
		}
	}
	return child
}
