package agent

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/mevarx/Perrin/internal/session"
	"github.com/mevarx/Perrin/internal/tools"
)

const (
	goSemanticDeclaration = "package fixture\n\nfunc /* 🐈 */ Count() int { return 1 }\n"
	goSemanticConsumer    = "package fixture\n\nvar result = Count()\nvar label = \"Count\"\nfunc local() int { Count := 2; return Count }\n"
	goSemanticModule      = "module example.com/fixture\n\ngo 1.26.0\n"
	goSemanticColumn      = 14
)

func TestGoSemanticWorkflow(t *testing.T) {
	checkGoSemanticWorkflow(t, startGoSemanticFixture)
}

func TestGoSemanticWithGopls(t *testing.T) {
	if _, err := exec.LookPath("gopls"); err != nil {
		t.Skip("gopls is not on PATH")
	}
	checkGoSemanticWorkflow(t, startGoLanguageServer)
}

func checkGoSemanticWorkflow(t *testing.T, start func(context.Context, string) (*tools.LanguageServer, error)) {
	t.Helper()
	root := workerTestRepo(t, map[string]string{
		"go.mod": goSemanticModule, "declare.go": goSemanticDeclaration, "use.go": goSemanticConsumer,
	})
	index := workerTestGit(t, root, "ls-files", "--stage")
	store, err := session.NewStore(filepath.Join(t.TempDir(), "session.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	if _, err := store.CreateSessionWithWorkspace("go-semantic", "", "", "", root); err != nil {
		t.Fatal(err)
	}
	gate := tools.NewApprovalGateWithPermissions(nil, nil)
	engine := NewAgentLoop(nil, NewSessionWithStore("go-semantic", "", "", store), tools.NewRegistry(), gate)
	engine.WorkspaceRoot = root
	engine.RegisterGoSemanticTools()

	for _, name := range []string{"go_symbol", "go_rename"} {
		tool := engine.ToolRegistry.Get(name).(*goSemanticTool)
		tool.start = start
	}
	count := 0
	gate.OnPresentPrompt = func(prompt tools.ApprovalPrompt) (tools.ApprovalChoice, error) {
		count++
		if prompt.ToolName != "go_rename" || !prompt.SingleUse {
			return tools.ApprovalDeny, fmt.Errorf("unexpected rename approval: %+v", prompt)
		}
		preview := prompt.Preview
		if !strings.Contains(preview, "+func /* 🐈 */ Total()") || !strings.Contains(preview, "+var result = Total()") {
			return tools.ApprovalDeny, fmt.Errorf("missing cross-file diff: %s", preview)
		}
		if count == 1 {
			return tools.ApprovalDeny, nil
		}
		if count == 2 {
			// An unrelated eligible file can change where references resolve.
			return tools.ApprovalOnce, os.WriteFile(filepath.Join(root, "new.go"), []byte("package fixture\nvar another = Count()\n"), 0o644)
		}
		return tools.ApprovalGrantExact, nil
	}
	run := func(name, raw string) tools.Result {
		t.Helper()
		execute, err := gate.PrepareWithID(t.Context(), engine.ToolRegistry.Get(name), json.RawMessage(raw), "")
		if err != nil {
			t.Fatal(err)
		}
		result, err := execute(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		return result
	}
	definition := run("go_symbol", `{"path":"use.go","line":3,"column":14,"action":"definition"}`)
	if definition.Error != "" || !strings.Contains(definition.Output, "declare.go:3:14") || count != 0 {
		t.Fatalf("definition: %+v; approvals=%d", definition, count)
	}
	references := run("go_symbol", `{"path":"declare.go","line":3,"column":14,"action":"references"}`)
	if references.Error != "" || !strings.Contains(references.Output, "declare.go:3:14") ||
		!strings.Contains(references.Output, "use.go:3:14") || strings.Contains(references.Output, "use.go:5:") {
		t.Fatalf("references: %+v", references)
	}

	const rename = `{"path":"declare.go","line":3,"column":14,"new_name":"Total"}`
	if result := run("go_rename", rename); result.Error != "" || !strings.Contains(result.Output, "User denied") {
		t.Fatalf("denied rename: %+v", result)
	}
	if result := run("go_rename", rename); !strings.Contains(result.Error, "fresh approval") {
		t.Fatalf("stale rename: %+v", result)
	}
	workerTestRead(t, root, "declare.go", goSemanticDeclaration)
	workerTestRead(t, root, "use.go", goSemanticConsumer)
	workerTestRead(t, root, "new.go", "package fixture\nvar another = Count()\n")
	if result := run("go_rename", rename); result.Error != "" || !strings.Contains(result.Output, "across 3 files") {
		t.Fatalf("approved rename: %+v", result)
	}
	workerTestRead(t, root, "declare.go", strings.Replace(goSemanticDeclaration, "Count()", "Total()", 1))
	workerTestRead(t, root, "use.go", strings.Replace(goSemanticConsumer, "Count()", "Total()", 1))
	workerTestRead(t, root, "new.go", "package fixture\nvar another = Total()\n")
	if count != 3 || gate.SessionGrantCount() != 0 {
		t.Fatalf("approvals=%d reusable grants=%d", count, gate.SessionGrantCount())
	}
	if got := workerTestGit(t, root, "ls-files", "--stage"); got != index {
		t.Fatalf("Git index changed: %q", got)
	}
	entries, err := store.JournalEntries(engine.Session.ID(), root, "apply", "completed")
	if err != nil || len(entries) != 1 {
		t.Fatalf("journal: %+v, %v", entries, err)
	}
	var intent workerApplyIntent
	if err := json.Unmarshal(entries[0].Payload, &intent); err != nil || intent.Name != "go_rename" || len(intent.Files) != 3 {
		t.Fatalf("journal intent: %+v, %v", intent, err)
	}
}

func TestGoRenameRejectsInvalidWorkspaceEdits(t *testing.T) {
	root := t.TempDir()
	uri := tools.LanguageFileURI(filepath.Join(root, "main.go"))
	outside := tools.LanguageFileURI(filepath.Join(filepath.Dir(root), "other.go"))
	ws := goSemanticWorkspace{
		root: root, source: "main.go", encoding: "utf-16",
		baseline: &workerBaseline{files: map[string]*workspaceFile{"main.go": {Data: []byte("Count\n")}}},
	}
	span := semanticTextEdit{Range: semanticRange{End: semanticPosition{Character: 5}}, NewText: "Total"}
	for name, edit := range map[string]goWorkspaceEdit{
		"external file": {Changes: map[string][]semanticTextEdit{outside: {span}}},
		"duplicate":     {Changes: map[string][]semanticTextEdit{uri: {span, span}}},
		"missing file":  {Changes: map[string][]semanticTextEdit{tools.LanguageFileURI(filepath.Join(root, "ignored.go")): {span}}},
	} {
		t.Run(name, func(t *testing.T) {
			if _, err := ws.renameChanges(edit); err == nil {
				t.Fatal("accepted invalid workspace edit")
			}
		})
	}
	for _, raw := range []string{
		`{"documentChanges":[{"kind":"rename","oldUri":"file:///old.go","newUri":"file:///new.go"}]}`,
		fmt.Sprintf(`{"documentChanges":[{"textDocument":{"uri":%q,"version":2},"edits":[]}]}`, uri),
	} {
		var edit goWorkspaceEdit
		if err := json.Unmarshal([]byte(raw), &edit); err != nil {
			t.Fatal(err)
		}
		if _, err := ws.renameChanges(edit); err == nil {
			t.Fatalf("accepted %s", raw)
		}
	}
}

func TestSemanticPositions(t *testing.T) {
	doc := newSemanticDocument([]byte("a🐈日z\r\nx\n"))
	for encoding, units := range map[string]int{"utf-8": 8, "utf-16": 4, "utf-32": 3} {
		offset, err := doc.offset(semanticPosition{Character: units}, encoding)
		if err != nil || offset != 8 || doc.character(0, offset, encoding) != units {
			t.Fatalf("%s: offset=%d err=%v", encoding, offset, err)
		}
	}
	for _, pos := range []semanticPosition{{Character: 2}, {Character: 6}, {Line: 3}} {
		if _, err := doc.offset(pos, "utf-16"); err == nil {
			t.Fatalf("accepted invalid position %+v", pos)
		}
	}
	data, err := doc.apply([]semanticTextEdit{{
		Range:   semanticRange{Start: semanticPosition{Character: 4}, End: semanticPosition{Character: 5}},
		NewText: "new",
	}}, "utf-16")
	if err != nil || string(data) != "a🐈日new\r\nx\n" {
		t.Fatalf("edited bytes %q, %v", data, err)
	}
}

func startGoSemanticFixture(ctx context.Context, root string) (*tools.LanguageServer, error) {
	return tools.StartLanguageServer(ctx, os.Args[0], []string{"-test.run=^TestGoSemanticFixtureProcess$"}, root,
		append(tools.ScrubbedEnv(nil), "PERRIN_TEST_SEMANTIC_FIXTURE=1"))
}

// TestGoSemanticFixtureProcess provides deterministic LSP traffic on CI hosts
// where the optional gopls binary is absent.
func TestGoSemanticFixtureProcess(t *testing.T) {
	if os.Getenv("PERRIN_TEST_SEMANTIC_FIXTURE") != "1" {
		return
	}
	in := bufio.NewReader(os.Stdin)
	var root string
	for {
		line, err := in.ReadString('\n')
		if err == io.EOF {
			os.Exit(0)
		}
		length, lengthErr := strconv.Atoi(strings.TrimSpace(strings.TrimPrefix(line, "Content-Length: ")))
		if err != nil || lengthErr != nil || length < 0 || length > 1<<20 {
			os.Exit(2)
		}
		line, err = in.ReadString('\n')
		if err != nil || line != "\r\n" {
			os.Exit(2)
		}
		raw := make([]byte, length)
		if _, err := io.ReadFull(in, raw); err != nil {
			os.Exit(2)
		}
		var msg struct {
			ID     int    `json:"id"`
			Method string `json:"method"`
			Params struct {
				RootURI  string           `json:"rootUri"`
				Position semanticPosition `json:"position"`
				NewName  string           `json:"newName"`
			} `json:"params"`
		}
		if err := json.Unmarshal(raw, &msg); err != nil {
			os.Exit(2)
		}
		if msg.ID == 0 {
			continue
		}
		loc := func(path string, col int) goSemanticLocation {
			return goSemanticLocation{
				URI:   tools.LanguageFileURI(filepath.Join(root, path)),
				Range: semanticRange{Start: semanticPosition{2, col}, End: semanticPosition{2, col + len("Count")}},
			}
		}
		declaration, usage := loc("declare.go", goSemanticColumn), loc("use.go", goSemanticColumn-1)
		var result any
		switch msg.Method {
		case "initialize":
			root, err = tools.LanguageFilePath(msg.Params.RootURI)
			if err != nil {
				os.Exit(2)
			}
			result = map[string]any{"capabilities": map[string]bool{"definitionProvider": true, "referencesProvider": true, "renameProvider": true}}
		case "textDocument/definition":
			if msg.Params.Position != usage.Range.Start {
				os.Exit(2)
			}
			result = declaration
		case "textDocument/references":
			if msg.Params.Position != declaration.Range.Start {
				os.Exit(2)
			}
			result = []goSemanticLocation{declaration, usage, loc("../external.go", 0)}
		case "textDocument/rename":
			if msg.Params.Position != declaration.Range.Start {
				os.Exit(2)
			}
			edits := make(map[string][]semanticTextEdit)
			locations := []goSemanticLocation{declaration, usage}
			if _, err := os.Stat(filepath.Join(root, "new.go")); err == nil {
				locations = append(locations, goSemanticLocation{
					URI:   tools.LanguageFileURI(filepath.Join(root, "new.go")),
					Range: semanticRange{Start: semanticPosition{1, 14}, End: semanticPosition{1, 19}},
				})
			}
			for _, location := range locations {
				edits[location.URI] = []semanticTextEdit{{Range: location.Range, NewText: msg.Params.NewName}}
			}
			result = goWorkspaceEdit{Changes: edits}
		default:
			os.Exit(2)
		}
		body, err := json.Marshal(map[string]any{"jsonrpc": "2.0", "id": msg.ID, "result": result})
		if err != nil {
			os.Exit(2)
		}
		_, _ = fmt.Fprintf(os.Stdout, "Content-Length: %d\r\n\r\n%s", len(body), body)
	}
}
