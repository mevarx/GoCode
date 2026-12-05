package agent

import (
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/mevarx/Perrin/internal/provider"
	"github.com/mevarx/Perrin/internal/tools"
)

func TestFocusedEditContextUsesFileToolsAndHonorsPolicy(t *testing.T) {
	for _, tc := range []struct {
		name       string
		deny       []string
		wantSource bool
		wantHelper bool
	}{
		{name: "source and helper", wantSource: true, wantHelper: true},
		{name: "search denied", deny: []string{"code_search"}, wantSource: true},
		{name: "file read denied", deny: []string{"file_read"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root := t.TempDir()
			for path, source := range map[string]string{
				"caller.go":       "package sample\nfunc Caller() int { return Shared() }\n",
				"helper.go":       "package sample\nfunc Shared() int { return 42 }\n",
				"nested/other.go": "package another\nfunc Shared() int { return 4242 }\n",
			} {
				path = filepath.Join(root, filepath.FromSlash(path))
				if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(path, []byte(source), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			p := &verifyProvider{rounds: [][]provider.ToolCall{{
				{ID: "hidden", Name: "scratchpad", Args: json.RawMessage(`{"content":"unexpected write"}`)},
			}}}
			loop := engineWith(p, NewSession("m"))
			loop.WorkspaceRoot, loop.FocusedEdits = root, true
			loop.EditContextFiles = []string{"caller.go"}
			loop.Approval.SetPermissions(nil, tc.deny)
			loop.Scratchpad = tools.NewScratchpadStore()
			for _, tool := range []tools.Tool{
				&tools.FileReadTool{WorkspaceRoot: root},
				&tools.CodeSearchTool{WorkspaceRoot: root},
				&tools.ScratchpadTool{Store: loop.Scratchpad},
			} {
				if err := loop.ToolRegistry.Register(tool); err != nil {
					t.Fatal(err)
				}
			}
			loop.EnsureSystemPrompt()
			if slices.ContainsFunc(loop.toolSpecsAsProvider(), func(s provider.ToolSpec) bool { return s.Name == "scratchpad" }) {
				t.Fatal("focused session advertised scratchpad")
			}
			if err := loop.RunTurn(t.Context(), "Update Caller"); err != nil {
				t.Fatal(err)
			}
			if loop.Scratchpad.Get() != "" {
				t.Fatal("focused session executed scratchpad")
			}
			first := p.histories[0]
			var context strings.Builder
			for _, message := range first {
				if message.Role == "tool" {
					context.WriteString(message.Content)
				}
			}
			if text := context.String(); strings.Contains(text, "func Caller() int") != tc.wantSource ||
				strings.Contains(text, "return 42 }") != tc.wantHelper || strings.Contains(text, "4242") {
				t.Fatalf("unexpected prepared context: %s", text)
			}
		})
	}
}

func TestFocusedEditRequirementsRetryACompletedResponse(t *testing.T) {
	root := t.TempDir()
	path := filepath.Join(root, "caller.go")
	if err := os.WriteFile(path, []byte("package demo\nfunc Caller() int { return 1 }\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	other := filepath.Join(root, "other.go")
	if err := os.WriteFile(other, []byte("package demo\nfunc Other() int { return 3 }\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	p := &verifyProvider{rounds: [][]provider.ToolCall{
		{{ID: "first", Name: "file_patch", Args: json.RawMessage(`{"path":"caller.go","find":"return 1","replace":"return 2"}`)}},
		{}, // The model attempts to finish with an incomplete call contract.
		{
			{ID: "repair", Name: "file_patch", Args: json.RawMessage(`{"path":"caller.go","find":"return 2","replace":"return Shared()"}`)},
			{ID: "second", Name: "file_patch", Args: json.RawMessage(`{"path":"other.go","find":"return 3","replace":"return 4"}`)},
		},
	}}
	loop := engineWith(p, NewSession("m"))
	loop.WorkspaceRoot, loop.FocusedEdits = root, true
	loop.RequiredEditFiles = []string{"caller.go", "other.go"}
	loop.RequiredGoCalls = []GoCallRequirement{{Path: "caller.go", Caller: "Caller", Callee: "Shared"}}
	loop.Approval.SetPermissions([]string{"file_patch"}, nil)
	if err := loop.ToolRegistry.Register(&tools.FilePatchTool{WorkspaceRoot: root}); err != nil {
		t.Fatal(err)
	}
	if err := loop.RunTurn(t.Context(), "Update Caller to use Shared"); err != nil {
		t.Fatal(err)
	}
	if p.callCount() != 4 || !slices.ContainsFunc(p.histories[2], func(m provider.Message) bool {
		return m.Role == "user" && strings.Contains(m.Content, "Caller must call Shared") && strings.Contains(m.Content, "change other.go")
	}) {
		t.Fatalf("did not retry the premature completion, requests = %d", p.callCount())
	}
	contents, err := os.ReadFile(path)
	if err != nil || !strings.Contains(string(contents), "return Shared()") {
		t.Fatalf("required call missing: %s, %v", contents, err)
	}
}
