package agent

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"go/token"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"time"
	"unicode/utf8"

	"github.com/mevarx/Perrin/internal/session"
	"github.com/mevarx/Perrin/internal/tools"
)

const goSemanticPositionSpec = `"path":{"type":"string","description":"Go file path relative to the workspace root"},"line":{"type":"integer","minimum":1},"column":{"type":"integer","minimum":1,"description":"One-based Unicode character column"}`

type goSemanticArgs struct {
	Path    string `json:"path"`
	Line    int    `json:"line"`
	Column  int    `json:"column"`
	Action  string `json:"action"`
	NewName string `json:"new_name"`
}

type goSemanticTool struct {
	loop   *AgentLoop
	rename bool
	start  func(context.Context, string) (*tools.LanguageServer, error)
	plan   *goRenamePlan
}

type goRenamePlan struct {
	args     goSemanticArgs
	revision string
	patch    *workerPatch
}

// RegisterGoSemanticTools binds semantic operations to the current workspace.
func (a *AgentLoop) RegisterGoSemanticTools() {
	for _, rename := range []bool{false, true} {
		t := &goSemanticTool{loop: a, rename: rename, start: startGoLanguageServer}
		a.ToolRegistry.Unregister(t.Spec().Name)
		_ = a.ToolRegistry.Register(t)
	}
}

func (t *goSemanticTool) Spec() tools.ToolSpec {
	if t.rename {
		return tools.ToolSpec{
			Name:        "go_rename",
			Description: "Rename a Go symbol and its references using gopls. Show a workspace diff for approval before applying it.",
			Parameters:  json.RawMessage(`{"type":"object","required":["path","line","column","new_name"],"properties":{` + goSemanticPositionSpec + `,"new_name":{"type":"string"}}}`),
		}
	}
	return tools.ToolSpec{
		Name:        "go_symbol",
		Description: "Find the definition or references of a Go symbol in this workspace using gopls.",
		Parameters:  json.RawMessage(`{"type":"object","required":["path","line","column","action"],"properties":{` + goSemanticPositionSpec + `,"action":{"type":"string","enum":["definition","references"]}}}`),
	}
}

func (t *goSemanticTool) NewApprovalInvocation() tools.Tool {
	return &goSemanticTool{loop: t.loop, rename: t.rename, start: t.start}
}

func (t *goSemanticTool) RequiresApproval() bool { return t.rename }
func (t *goSemanticTool) ReadOnly() bool         { return !t.rename }

func (t *goSemanticTool) parse(raw json.RawMessage) (goSemanticArgs, error) {
	var args goSemanticArgs
	if err := json.Unmarshal(raw, &args); err != nil {
		return args, err
	}
	path := filepath.FromSlash(args.Path)
	if filepath.IsAbs(path) {
		var err error
		path, err = filepath.Rel(t.loop.WorkspaceRoot, path)
		if err != nil {
			return args, errors.New("path is outside the Go workspace")
		}
	}
	path = filepath.Clean(path)
	if !eligibleWorkerPath(path) || filepath.Ext(path) != ".go" || args.Line < 1 || args.Column < 1 {
		return args, errors.New("provide a workspace Go file and positive line and column")
	}
	args.Path = path
	if t.rename {
		if !token.IsIdentifier(args.NewName) || args.NewName == "_" {
			return args, errors.New("new_name must be a non-blank Go identifier")
		}
	} else if args.Action != "definition" && args.Action != "references" {
		return args, errors.New("action must be definition or references")
	}
	return args, nil
}

func (t *goSemanticTool) Preview(ctx context.Context, raw json.RawMessage) (tools.Preview, error) {
	t.plan = nil
	args, err := t.parse(raw)
	if err != nil {
		return tools.Preview{}, err
	}
	plan, err := t.prepareRename(ctx, args)
	if err != nil {
		return tools.Preview{}, err
	}
	t.plan = plan
	return tools.Preview{
		Description: fmt.Sprintf("Rename the Go symbol at %s:%d:%d to %s (%d files).", filepath.ToSlash(args.Path), args.Line, args.Column, args.NewName, len(plan.patch.Files)),
		Diff:        plan.patch.Diff,
	}, nil
}

func (t *goSemanticTool) Execute(ctx context.Context, raw json.RawMessage) (tools.Result, error) {
	args, err := t.parse(raw)
	if err != nil {
		return tools.Result{Error: err.Error(), SkipVerification: true}, nil
	}
	if !t.rename {
		result, err := t.findSymbol(ctx, args)
		if err != nil {
			return tools.Result{Error: err.Error(), SkipVerification: true}, nil
		}
		return result, nil
	}

	plan := t.plan
	if plan != nil && plan.args != args {
		return tools.Result{Error: "Go rename arguments changed since approval", SkipVerification: true}, nil
	}
	if plan == nil {
		plan, err = t.prepareRename(ctx, args)
		if err != nil {
			return tools.Result{Error: err.Error(), SkipVerification: true}, nil
		}
	}
	if len(plan.patch.Files) == 0 {
		return tools.Result{Output: "The Go rename produced no changes.", SkipVerification: true}, nil
	}
	a := t.loop
	a.reviewMu.Lock()
	defer a.reviewMu.Unlock()
	if store := a.journalStore(); store != nil {
		lock, err := store.LockWorkerApply(a.WorkspaceRoot)
		if err != nil {
			return tools.Result{Error: err.Error(), SkipVerification: true}, nil
		}
		defer lock.Close()
	}
	current, err := captureWorkerBaseline(ctx, a.WorkspaceRoot, a.WorkerSettings.SensitivePatterns)
	if err != nil {
		return tools.Result{Error: err.Error(), SkipVerification: true}, nil
	}
	if current.revision() != plan.revision {
		return tools.Result{Error: "workspace changed since the Go rename preview; request fresh approval", SkipVerification: true}, nil
	}
	if err := ctx.Err(); err != nil {
		return tools.Result{}, err
	}
	result := a.applyWorkspacePatch(plan.patch, "go_rename", "Go rename")
	if result.Error != "" {
		result.SkipVerification = true
	} else {
		result.Output = fmt.Sprintf("Renamed the Go symbol to %s across %d files.", args.NewName, len(plan.patch.Files))
	}
	return result, nil
}

type goSemanticWorkspace struct {
	ctx      context.Context
	root     string
	baseline *workerBaseline
	source   string
	encoding string
	server   *tools.LanguageServer
	params   map[string]any
	close    func()
}

func (t *goSemanticTool) open(ctx context.Context, args goSemanticArgs, method string) (*goSemanticWorkspace, error) {
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	baseline, err := captureWorkerBaseline(ctx, t.loop.WorkspaceRoot, t.loop.WorkerSettings.SensitivePatterns)
	if err != nil {
		cancel()
		return nil, err
	}
	file := baseline.files[args.Path]
	if file == nil || !utf8.Valid(file.Data) {
		cancel()
		return nil, errors.New("selected source is outside the eligible workspace or contains invalid UTF-8")
	}
	doc := newSemanticDocument(file.Data)
	line := args.Line - 1
	offset, err := doc.offset(semanticPosition{Line: line, Character: args.Column - 1}, "utf-32")
	if err != nil {
		cancel()
		return nil, err
	}
	root, _, err := baseline.checkout(ctx)
	if err != nil {
		cancel()
		return nil, err
	}
	resolved, err := filepath.EvalSymlinks(root)
	if err != nil {
		cancel()
		_ = os.RemoveAll(root)
		return nil, err
	}
	ws := &goSemanticWorkspace{ctx: ctx, root: resolved, baseline: baseline, source: args.Path}
	ws.close = func() {
		if ws.server != nil {
			ws.server.Close()
		}
		cancel()
		_ = os.RemoveAll(root)
	}
	if err := ws.connect(t.start, doc, line, offset, method); err != nil {
		cause := ctx.Err()
		ws.close()
		if cause != nil {
			return nil, fmt.Errorf("semantic operation for Go: %w", cause)
		}
		return nil, err
	}
	return ws, nil
}

func (w *goSemanticWorkspace) connect(start func(context.Context, string) (*tools.LanguageServer, error), doc semanticDocument, line, offset int, method string) error {
	server, err := start(w.ctx, w.root)
	if err != nil {
		return err
	}
	w.server = server
	if !server.Capabilities.Supports(method) {
		return fmt.Errorf("gopls does not support %s", method)
	}
	encoding := server.Capabilities.PositionEncoding
	if encoding != "utf-8" && encoding != "utf-16" && encoding != "utf-32" {
		return fmt.Errorf("unsupported gopls position encoding %q", encoding)
	}
	w.encoding = encoding
	uri := tools.LanguageFileURI(filepath.Join(w.root, w.source))
	if err := server.Notify("textDocument/didOpen", map[string]any{
		"textDocument": map[string]any{"uri": uri, "languageId": "go", "version": 1, "text": string(doc.data)},
	}); err != nil {
		return err
	}
	w.params = map[string]any{
		"textDocument": map[string]string{"uri": uri},
		"position":     semanticPosition{Line: line, Character: doc.character(line, offset, encoding)},
	}
	return nil
}

func startGoLanguageServer(ctx context.Context, root string) (*tools.LanguageServer, error) {
	binary, err := exec.LookPath("gopls")
	if err != nil {
		return nil, errors.New("install gopls and add it to PATH to use Go semantic tools")
	}
	return tools.StartLanguageServer(ctx, binary, []string{"serve"}, root, goSemanticEnv("auto"))
}

func goSemanticEnv(workFile string) []string {
	// Start with the base process environment and opt in to standard Go
	// cache paths. This keeps provider credentials and Go flag overrides out.
	env := tools.ScrubbedEnv([]string{"*"})
	for _, key := range []string{"GOPATH", "GOCACHE", "GOMODCACHE", "XDG_CACHE_HOME", "XDG_CONFIG_HOME"} {
		if value := os.Getenv(key); value != "" {
			env = append(env, key+"="+value)
		}
	}
	return append(env, "GOTOOLCHAIN=local", "GOPROXY=off", "GOSUMDB=off", "GOVCS=*:off",
		"GOENV=off", "GOAUTH=off", "GOWORK="+workFile, "GO_TELEMETRY_CHILD=2")
}

func (w *goSemanticWorkspace) pathForURI(uri string) (string, error) {
	path, err := tools.LanguageFilePath(uri)
	if err != nil {
		return "", err
	}
	relative, err := filepath.Rel(w.root, path)
	if err != nil || !eligibleWorkerPath(relative) || w.baseline.files[relative] == nil {
		return "", errors.New("language server location is outside the eligible workspace")
	}
	return relative, nil
}

func (w *goSemanticWorkspace) call(method string, result any) error {
	err := w.server.Call(method, w.params, result)
	if w.ctx.Err() != nil {
		return fmt.Errorf("semantic operation for Go: %w", w.ctx.Err())
	}
	return err
}

type goSemanticLocation struct {
	URI                  string        `json:"uri"`
	Range                semanticRange `json:"range"`
	TargetURI            string        `json:"targetUri"`
	TargetSelectionRange semanticRange `json:"targetSelectionRange"`
}

type goSymbolLocation struct {
	Path   string `json:"path"`
	Line   int    `json:"line"`
	Column int    `json:"column"`
}

func (t *goSemanticTool) findSymbol(ctx context.Context, args goSemanticArgs) (tools.Result, error) {
	method := "textDocument/" + args.Action
	ws, err := t.open(ctx, args, method)
	if err != nil {
		return tools.Result{}, err
	}
	defer ws.close()
	if args.Action == "references" {
		ws.params["context"] = map[string]bool{"includeDeclaration": true}
	}
	var response json.RawMessage
	if err := ws.call(method, &response); err != nil {
		return tools.Result{}, err
	}
	raw := bytes.TrimSpace(response)
	var locations []goSemanticLocation
	if len(raw) > 0 && raw[0] == '{' {
		locations = make([]goSemanticLocation, 1)
		err = json.Unmarshal(raw, &locations[0])
	} else {
		err = json.Unmarshal(raw, &locations)
	}
	if err != nil {
		return tools.Result{}, err
	}

	const maxLocations = 200
	found := make([]goSymbolLocation, 0, min(len(locations), maxLocations))
	docs := make(map[string]semanticDocument)
	seen := make(map[goSymbolLocation]bool)
	truncated := false
	for _, location := range locations {
		uri, pos := location.URI, location.Range.Start
		if location.TargetURI != "" {
			uri, pos = location.TargetURI, location.TargetSelectionRange.Start
		}
		path, err := ws.pathForURI(uri)
		if err != nil {
			continue
		}
		doc, ok := docs[path]
		if !ok {
			doc = newSemanticDocument(ws.baseline.files[path].Data)
			docs[path] = doc
		}
		offset, err := doc.offset(pos, ws.encoding)
		if err != nil {
			continue
		}
		item := goSymbolLocation{filepath.ToSlash(path), pos.Line + 1, doc.character(pos.Line, offset, "utf-32") + 1}
		if seen[item] {
			continue
		}
		if len(found) == maxLocations {
			truncated = true
			break
		}
		seen[item] = true
		found = append(found, item)
	}
	sort.Slice(found, func(i, j int) bool {
		a, b := found[i], found[j]
		if a.Path != b.Path {
			return a.Path < b.Path
		}
		if a.Line != b.Line {
			return a.Line < b.Line
		}
		return a.Column < b.Column
	})
	output := fmt.Sprintf("Found %d workspace locations.", len(found))
	if truncated {
		output = fmt.Sprintf("Showing the first %d workspace locations.", len(found))
	}
	for _, item := range found {
		output += fmt.Sprintf("\n%s:%d:%d", item.Path, item.Line, item.Column)
	}
	data, err := json.Marshal(struct {
		Locations []goSymbolLocation `json:"locations"`
		Truncated bool               `json:"truncated"`
	}{found, truncated})
	return tools.Result{Output: output, Data: data}, err
}

type goWorkspaceEdit struct {
	Changes         map[string][]semanticTextEdit `json:"changes"`
	DocumentChanges []struct {
		TextDocument *struct {
			URI     string `json:"uri"`
			Version *int   `json:"version"`
		} `json:"textDocument"`
		Edits []semanticTextEdit `json:"edits"`
		Kind  string             `json:"kind"`
	} `json:"documentChanges"`
}

func (t *goSemanticTool) prepareRename(ctx context.Context, args goSemanticArgs) (*goRenamePlan, error) {
	const method = "textDocument/rename"
	ws, err := t.open(ctx, args, method)
	if err != nil {
		return nil, err
	}
	defer ws.close()
	ws.params["newName"] = args.NewName
	var edit goWorkspaceEdit
	if err := ws.call(method, &edit); err != nil {
		return nil, err
	}
	changes, err := ws.renameChanges(edit)
	if err != nil {
		return nil, err
	}
	patch := &workerPatch{ID: session.GenerateID(), Files: changes}
	if len(changes) > 0 {
		patch.Diff, err = effectiveWorkerDiff(ws.ctx, changes)
		if err != nil {
			return nil, err
		}
	}
	return &goRenamePlan{args: args, revision: ws.baseline.revision(), patch: patch}, nil
}

func (w *goSemanticWorkspace) renameChanges(edit goWorkspaceEdit) ([]workerFileChange, error) {
	if edit.Changes != nil && edit.DocumentChanges != nil {
		return nil, errors.New("language server returned ambiguous workspace edits")
	}
	editsByURI := edit.Changes
	if edit.DocumentChanges != nil {
		editsByURI = make(map[string][]semanticTextEdit, len(edit.DocumentChanges))
		for _, change := range edit.DocumentChanges {
			doc := change.TextDocument
			if change.Kind != "" || doc == nil {
				return nil, errors.New("rename supports edits to existing Go source files only")
			}
			if _, exists := editsByURI[doc.URI]; exists {
				return nil, errors.New("language server returned duplicate document edits")
			}
			path, err := w.pathForURI(doc.URI)
			if err != nil {
				return nil, err
			}
			version := 0
			if path == w.source {
				version = 1
			}
			if doc.Version != nil && *doc.Version != version {
				return nil, errors.New("language server returned edits for a different document version")
			}
			editsByURI[doc.URI] = change.Edits
		}
	}

	paths := make(map[string]bool, len(editsByURI))
	changes := make([]workerFileChange, 0, len(editsByURI))
	totalBytes, totalEdits := 0, 0
	for uri, edits := range editsByURI {
		path, err := w.pathForURI(uri)
		if err != nil {
			return nil, err
		}
		if filepath.Ext(path) != ".go" || paths[path] {
			return nil, errors.New("language server returned duplicate or non-Go source edits")
		}
		paths[path] = true
		before := w.baseline.files[path]
		totalEdits += len(edits)
		totalBytes += len(before.Data)
		if totalEdits > 4096 || totalBytes > maxWorkerPatchBytes || !utf8.Valid(before.Data) {
			return nil, errors.New("rename exceeds edit limits or contains invalid UTF-8")
		}
		data, err := newSemanticDocument(before.Data).apply(edits, w.encoding)
		if err != nil {
			return nil, fmt.Errorf("invalid Go rename edit in %s: %w", filepath.ToSlash(path), err)
		}
		if bytes.Equal(data, before.Data) {
			continue
		}
		totalBytes += len(data)
		if totalBytes > maxWorkerPatchBytes {
			return nil, errors.New("rename exceeds the workspace edit size limit")
		}
		changes = append(changes, workerFileChange{Path: path, Before: before, After: &workspaceFile{Data: data, Mode: before.Mode}})
	}
	sort.Slice(changes, func(i, j int) bool { return changes[i].Path < changes[j].Path })
	return changes, nil
}
