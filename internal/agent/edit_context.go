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
	"unicode"

	"github.com/mevarx/Perrin/internal/provider"
	"github.com/mevarx/Perrin/internal/session"
	"github.com/mevarx/Perrin/internal/tools"
)

const (
	maxEditContextFiles = 4
	maxEditContextBytes = 6 << 10
	maxEditContextNames = 6
	maxGoContractBytes  = 256 << 10
)

// GoCallRequirement names a call that must appear in an edited Go function.
type GoCallRequirement struct {
	Path   string
	Caller string
	Callee string
}

func ParseGoCallRequirements(specs []string) ([]GoCallRequirement, error) {
	if len(specs) > maxEditContextFiles {
		return nil, fmt.Errorf("--headless-require-go-call supports up to %d requirements", maxEditContextFiles)
	}
	var result []GoCallRequirement
	for _, spec := range specs {
		parts := strings.Split(spec, ":")
		if len(parts) != 3 || filepath.Ext(parts[0]) != ".go" || !token.IsIdentifier(parts[1]) ||
			!token.IsIdentifier(parts[2]) || parts[1] == "_" || parts[2] == "_" {
			return nil, fmt.Errorf("--headless-require-go-call needs path.go:caller:callee: %q", spec)
		}
		if err := ValidateEditFiles("--headless-require-go-call", parts[:1]); err != nil {
			return nil, err
		}
		result = append(result, GoCallRequirement{Path: filepath.Clean(parts[0]), Caller: parts[1], Callee: parts[2]})
	}
	return result, nil
}

func isFocusedEditTool(name string) bool {
	switch name {
	case "file_read", "code_search", "file_patch", "file_write":
		return true
	default:
		return false
	}
}

// ValidateEditFiles accepts a bounded list of workspace-relative paths.
func ValidateEditFiles(flag string, paths []string) error {
	if len(paths) > maxEditContextFiles {
		return fmt.Errorf("%s supports up to %d paths", flag, maxEditContextFiles)
	}
	for _, path := range paths {
		if !filepath.IsLocal(path) || filepath.Clean(path) == "." || strings.IndexFunc(path, unicode.IsControl) >= 0 {
			return fmt.Errorf("%s requires a workspace-relative file path: %q", flag, path)
		}
	}
	return nil
}

func trackPreparedEdits(record tools.MutationRecorder, tool *preparedToolCall) tools.MutationRecorder {
	return func(intent tools.MutationIntent) (func(string) error, error) {
		settle, err := record(intent)
		if err != nil {
			return nil, err
		}
		return func(status string) error {
			if err := settle(status); err != nil {
				return err
			}
			if status == "completed" {
				tool.fileChanges = append(tool.fileChanges, intent.Files...)
			}
			return nil
		}, nil
	}
}

func (a *AgentLoop) recordSettledEdits(entries []*preparedToolCall, m *turnMetrics) {
	if len(a.RequiredEditFiles) == 0 && len(a.RequiredGoCalls) == 0 {
		return
	}
	for _, entry := range entries {
		for _, change := range entry.fileChanges {
			path := filepath.Clean(change.Path)
			if previous, ok := m.editStates[path]; ok {
				change.Before = previous.Before
			}
			if m.editStates == nil {
				m.editStates = make(map[string]tools.FileChange)
			}
			m.editStates[path] = change
		}
		if entry.result.EditedPath != "" && entry.err == nil && entry.result.Error == "" {
			a.recordGoCallChecks(entry.result.EditedPath, entry.result.EditedSource, m)
		}
	}
}

func (a *AgentLoop) pendingEditRequirements(m *turnMetrics) []string {
	var pending []string
	for _, path := range a.RequiredEditFiles {
		path = filepath.Clean(path)
		if edit := m.editStates[path]; edit.Before == edit.After {
			pending = append(pending, "change "+filepath.ToSlash(path))
		}
	}
	for _, check := range a.RequiredGoCalls {
		if !m.satisfiedGoCalls[check] {
			pending = append(pending, fmt.Sprintf("in %s, %s must call %s", filepath.ToSlash(check.Path), check.Caller, check.Callee))
		}
	}
	return pending
}

func pendingEditsNotice(pending []string) string {
	return "[Turn progress] Pending edit requirements: " + strings.Join(pending, "; ") + "."
}

func (a *AgentLoop) recordGoCallChecks(edited, source string, m *turnMetrics) {
	if len(a.RequiredGoCalls) == 0 {
		return
	}
	path := filepath.Clean(edited)
	if filepath.IsAbs(path) {
		var err error
		path, err = filepath.Rel(a.WorkspaceRoot, path)
		if err != nil {
			return
		}
	}
	var file *ast.File
	if len(source) <= maxGoContractBytes {
		parsed, err := parser.ParseFile(token.NewFileSet(), path, source, parser.SkipObjectResolution)
		if err == nil {
			file = parsed
		}
	}
	if m.satisfiedGoCalls == nil {
		m.satisfiedGoCalls = make(map[GoCallRequirement]bool)
	}
	for _, check := range a.RequiredGoCalls {
		if check.Path == path {
			m.satisfiedGoCalls[check] = fileHasGoCall(file, check)
		}
	}
}

func fileHasGoCall(file *ast.File, check GoCallRequirement) bool {
	if file == nil {
		return false
	}
	for _, declaration := range file.Decls {
		fn, ok := declaration.(*ast.FuncDecl)
		if !ok || fn.Recv != nil || fn.Body == nil || fn.Name.Name != check.Caller {
			continue
		}
		found := false
		ast.Inspect(fn.Body, func(node ast.Node) bool {
			if call, ok := node.(*ast.CallExpr); ok {
				target := call.Fun
				switch expr := target.(type) {
				case *ast.IndexExpr:
					target = expr.X
				case *ast.IndexListExpr:
					target = expr.X
				}
				if name, ok := target.(*ast.Ident); ok && name.Name == check.Callee {
					found = true
				}
			}
			return !found
		})
		return found
	}
	return false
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
		source, _, _ = strings.Cut(source, "\n\n[Turn progress] ")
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
