package agent

import (
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/mevarx/Perrin/internal/provider"
	"github.com/mevarx/Perrin/internal/tools"
)

func TestGoEditDiagnosticsLeavesTimeToRepair(t *testing.T) {
	const original = "package demo\n\nfunc Display(raw string) string { return raw }\n"
	root := t.TempDir()
	path := filepath.Join(root, "display.go")
	if err := os.WriteFile(path, []byte(original), 0o600); err != nil {
		t.Fatal(err)
	}
	p := &verifyProvider{rounds: [][]provider.ToolCall{
		{{ID: "a", Name: "file_patch", Args: json.RawMessage(`{"path":"display.go","find":"return raw","replace":"return strings.TrimSpace(raw)"}`)}},
		{{ID: "b", Name: "file_patch", Args: json.RawMessage(`{"path":"display.go","find":"package demo","replace":"package demo\n\nimport \"strings\""}`)}},
	}}
	loop := engineWith(p, NewSession("m"))
	loop.Approval.SetPermissions([]string{"file_patch"}, nil)
	loop.WorkspaceRoot = root
	loop.GoEditDiagnostics = true
	loop.TurnTimeout = 3 * time.Second
	if err := loop.ToolRegistry.Register(&tools.FilePatchTool{WorkspaceRoot: root, OnModified: loop.Session.TrackModifiedFile}); err != nil {
		t.Fatal(err)
	}
	checks := 0
	loop.goEditCheck = func(ctx context.Context, edits map[string]struct{}) ([]VerificationDiagnostic, error) {
		checks++
		if _, ok := edits[path]; !ok || len(edits) != 1 {
			t.Errorf("diagnostic edit targets = %v, want %s", edits, path)
		}
		if checks == 1 {
			// Cross the normal final-response cutoff so the next patch proves
			// known Go errors allow a repair round under the hard deadline.
			deadline, _ := ctx.Deadline()
			timer := time.NewTimer(time.Until(deadline.Add(-700 * time.Millisecond)))
			defer timer.Stop()
			select {
			case <-timer.C:
			case <-ctx.Done():
				return nil, ctx.Err()
			}
			return []VerificationDiagnostic{{Path: "display.go", Line: 3, Column: 42, Message: "undefined: strings"}}, nil
		}
		return nil, nil
	}
	var observed []VerificationStatus
	var progress *TurnProgress
	loop.Observe = func(e LoopEvent) {
		if e.Verification != nil {
			observed = append(observed, e.Verification.Status)
		}
		if e.Kind == EventTurnEnd {
			progress = e.Progress
		}
	}
	if err := loop.RunTurn(t.Context(), "Trim the display name"); err != nil {
		t.Fatal(err)
	}
	if checks != 2 || !slices.Equal(observed, []VerificationStatus{VerifyFailed, VerifyPassed}) {
		t.Fatalf("checks=%d, evidence=%v", checks, observed)
	}
	if progress == nil || progress.VerificationStatus != VerifyPassed {
		t.Fatalf("turn progress = %+v, want passed", progress)
	}
	if !slices.ContainsFunc(p.histories[1], func(m provider.Message) bool {
		return strings.Contains(m.Content, "display.go:3:42: undefined: strings")
	}) {
		t.Fatal("repair request received no compiler diagnostic")
	}
	contents, err := os.ReadFile(path)
	if err != nil || !strings.Contains(string(contents), `import "strings"`) {
		t.Fatalf("import repair missing from %s: %s, %v", path, contents, err)
	}
}

func TestGoEditDiagnosticsWithGopls(t *testing.T) {
	if _, err := exec.LookPath("gopls"); err != nil {
		t.Skip("gopls is not on PATH")
	}
	if runtime.GOOS == "linux" {
		t.Setenv("HOME", "")
		t.Setenv("GOCACHE", "")
		t.Setenv("XDG_CACHE_HOME", t.TempDir())
		t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	}
	root := workerTestRepo(t, map[string]string{
		"go.mod": goSemanticModule, "display.go": "package fixture\nfunc Display(s string) string { return strings.TrimSpace(s) }\n",
	})
	path := filepath.Join(root, "display.go")
	a := &AgentLoop{WorkspaceRoot: root}
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
	defer cancel()
	diagnostics, err := a.collectGoEditDiagnostics(ctx, map[string]struct{}{path: {}})
	if err != nil || len(diagnostics) != 1 || diagnostics[0].Path != "display.go" || diagnostics[0].Message != "undefined: strings" {
		t.Fatalf("gopls diagnostics = %+v, %v", diagnostics, err)
	}
}

func TestGoDiagnosticModulesStayInSnapshot(t *testing.T) {
	files := map[string]*workspaceFile{
		"go.mod":                         {Data: []byte(goSemanticModule + "replace example.com/local => ./local\n")},
		filepath.Join("local", "go.mod"): {Data: []byte("module example.com/local\n\ngo 1.26.0\n")},
	}
	paths := []string{"display.go"}
	if err := validateGoDiagnosticModules(files, paths); err != nil {
		t.Fatalf("in-workspace replacement rejected: %v", err)
	}
	files["go.work"] = &workspaceFile{Data: []byte("go 1.26.0\nuse ../outside\n")}
	if err := validateGoDiagnosticModules(files, paths); err == nil {
		t.Fatal("external go.work module accepted")
	}
	delete(files, "go.work")
	files["go.mod"] = &workspaceFile{Data: []byte(goSemanticModule + "replace example.com/local => ../outside\n")}
	if err := validateGoDiagnosticModules(files, paths); err == nil {
		t.Fatal("external go.mod replacement accepted")
	}
}
