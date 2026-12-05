package agent

import (
	"context"
	"encoding/json"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"go/types"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"

	"github.com/mevarx/Perrin/internal/provider"
	"github.com/mevarx/Perrin/internal/session"
	"github.com/mevarx/Perrin/internal/tools"
)

const (
	maxEditContextFiles = 4
	maxEditContextBytes = 6 << 10
	maxEditContextNames = 6
)

func isFocusedEditTool(name string) bool {
	switch name {
	case "file_read", "code_search", "file_patch", "file_write":
		return true
	default:
		return false
	}
}

// ValidateEditContextFiles accepts a bounded list of workspace-relative paths.
func ValidateEditContextFiles(paths []string) error {
	if len(paths) > maxEditContextFiles {
		return fmt.Errorf("--headless-context-file supports up to %d paths", maxEditContextFiles)
	}
	for _, path := range paths {
		if !filepath.IsLocal(path) || filepath.Clean(path) == "." {
			return fmt.Errorf("--headless-context-file requires a workspace-relative file path: %q", path)
		}
	}
	return nil
}

// prepareEditContext inserts ordinary tool calls and results before the first
// model request. The regular approval, hook, and result redaction paths apply.
func (a *AgentLoop) prepareEditContext(ctx context.Context, m *turnMetrics) error {
	if len(a.EditContextFiles) == 0 || a.ToolRegistry == nil || a.Approval == nil ||
		a.ToolRegistry.Get("file_read") == nil || a.Approval.IsDenied("file_read") {
		return nil
	}
	var reads []provider.ToolCall
	paths := make(map[string]string)
	seen := make(map[string]bool)
	for _, path := range a.EditContextFiles {
		path = filepath.Clean(path)
		if seen[path] {
			continue
		}
		seen[path] = true
		if !a.smallContextFile(path) {
			a.emit(LoopEvent{Kind: EventNotice, Text: fmt.Sprintf("[Edit context] Read %s with the file tool when needed.", path)})
			continue
		}
		args, _ := json.Marshal(map[string]string{"path": path})
		id := "ctx_" + session.GenerateID()
		reads = append(reads, provider.ToolCall{ID: id, Name: "file_read", Args: args})
		paths[id] = path
	}
	if err := a.runEditContextTools(ctx, reads, m); err != nil {
		return err
	}
	if a.ToolRegistry.Get("code_search") == nil || a.Approval.IsDenied("code_search") {
		return nil
	}
	return a.runEditContextTools(ctx, a.goHelperSearches(paths), m)
}

func (a *AgentLoop) smallContextFile(path string) bool {
	resolved, err := tools.ValidatePath(a.WorkspaceRoot, path)
	if err != nil {
		return false
	}
	info, err := os.Stat(resolved)
	return err == nil && info.Mode().IsRegular() && info.Size() <= maxEditContextBytes
}

func (a *AgentLoop) runEditContextTools(ctx context.Context, calls []provider.ToolCall, m *turnMetrics) error {
	if len(calls) == 0 {
		return nil
	}
	a.Session.AddMessage(provider.Message{Role: "assistant", ToolCalls: calls})
	return a.handleToolCalls(ctx, calls, m)
}

func (a *AgentLoop) goHelperSearches(paths map[string]string) []provider.ToolCall {
	byDirectory := make(map[string][]string)
	var dirs []string
	for _, message := range a.Session.History() {
		path, ok := paths[message.ToolCallID]
		if !ok || message.Role != "tool" || filepath.Ext(path) != ".go" || !strings.HasPrefix(message.Content, "[path: ") {
			continue
		}
		_, source, _ := strings.Cut(message.Content, "\n")
		dir := filepath.Dir(path)
		if _, ok := byDirectory[dir]; !ok {
			dirs = append(dirs, dir)
		}
		byDirectory[dir] = append(byDirectory[dir], goUnqualifiedCalls(source)...)
	}
	var calls []provider.ToolCall
	for _, dir := range dirs {
		names := byDirectory[dir]
		slices.Sort(names)
		names = slices.Compact(names)
		if len(names) == 0 {
			continue
		}
		names = names[:min(maxEditContextNames, len(names))]
		args, _ := json.Marshal(map[string]any{
			"query": `^func\s+(` + strings.Join(names, "|") + `)\s*[(\[]`,
			"path":  dir, "glob": "*.go", "flat": true, "case_sensitive": true,
			"context_lines": 5, "max_results": maxEditContextNames,
		})
		calls = append(calls, provider.ToolCall{ID: "ctx_" + session.GenerateID(), Name: "code_search", Args: args})
	}
	return calls
}

func goUnqualifiedCalls(source string) []string {
	file, _ := parser.ParseFile(token.NewFileSet(), "context.go", source, parser.SkipObjectResolution)
	if file == nil {
		return nil
	}
	defined := make(map[string]bool)
	for _, decl := range file.Decls {
		if f, ok := decl.(*ast.FuncDecl); ok && f.Recv == nil {
			defined[f.Name.Name] = true
		}
	}
	var names []string
	ast.Inspect(file, func(node ast.Node) bool {
		if call, ok := node.(*ast.CallExpr); ok {
			if name, ok := call.Fun.(*ast.Ident); ok && !defined[name.Name] && types.Universe.Lookup(name.Name) == nil {
				names = append(names, regexp.QuoteMeta(name.Name))
			}
		}
		return true
	})
	return names
}
