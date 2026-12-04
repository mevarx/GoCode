package agent

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/mevarx/Perrin/internal/provider"
	"github.com/mevarx/Perrin/internal/tools"
)

func TestRestrictedWorkerShellAndVerification(t *testing.T) {
	root := workerTestRepo(t, map[string]string{".gitignore": "private.txt\n", "file.txt": "before\n"})
	workerTestWrite(t, root, "private.txt", "ignored private fixture\n")
	outside := filepath.Join(t.TempDir(), "outside")
	if err := os.WriteFile(outside, []byte("outside"), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PERRIN_DUMMY_RUNNER_VALUE", "private")
	runner, err := tools.NewWorkspaceRunner(tools.ExecutionRestricted)
	if err != nil {
		t.Fatal(err)
	}
	preflight := runner.Check(t.Context())
	providers := provider.NewRegistry()
	command := fmt.Sprintf(`test "$PWD" = /workspace && test ! -w .git/config && test ! -r %q && test ! -r private.txt && test -z "${PERRIN_DUMMY_RUNNER_VALUE:-}"`, outside)
	shellArgs, err := json.Marshal(map[string]string{"command": command + " && printf 'after\\n' > file.txt"})
	if err != nil {
		t.Fatal(err)
	}
	fixture := &orchMockProvider{
		name: "fixture",
		reply: func(i int, _ string, _ []provider.Message, _ []provider.ToolSpec) []provider.StreamChunk {
			if i == 0 {
				return []provider.StreamChunk{{ToolCalls: []provider.ToolCall{{ID: "edit", Name: "shell_exec", Args: shellArgs}}}}
			}
			return []provider.StreamChunk{{Delta: "Ready for review."}, {Done: true}}
		},
	}
	providers.Register(fixture)
	registry := tools.NewRegistry()
	if err := registry.Register(&tools.ShellExecTool{WorkspaceRoot: root}); err != nil {
		t.Fatal(err)
	}
	approval := tools.NewApprovalGateWithPermissions([]string{"shell_exec", "apply_worker_patch"}, nil)
	engine := NewAgentLoop(providers, NewSession("fixture"), registry, approval)
	engine.WorkspaceRoot = root
	engine.WorkerSettings = WorkerSettings{Isolated: true, Runner: runner}
	engine.VerifyCommand = command + ` && test "$(cat file.txt)" = after`
	result := engine.runWorkers(t.Context(), []subagentRequest{
		{Role: "editor", Task: "Edit file.txt.", Mode: "full", Provider: "fixture"},
	})[0]
	if preflight != nil {
		if result.Status != SubagentUnavailable || !strings.Contains(result.Failure, "restricted worker execution is unavailable") || len(fixture.calls) != 0 {
			t.Fatalf("unavailable backend ran a worker: %+v", result)
		}
		return
	}
	if result.Status != SubagentDone || result.PatchID == "" || result.ExecutionPolicy != tools.ExecutionRestricted ||
		len(result.Verification) != 1 || result.Verification[0].ExecutionPolicy != tools.ExecutionRestricted ||
		result.Verification[0].Status != VerifyPassed {
		t.Fatalf("wrong worker execution or verification: %+v", result)
	}
	workerTestRead(t, root, "file.txt", "before\n")
	index := workerTestGit(t, root, "ls-files", "--stage")

	// A restricted patch can only trigger restricted automatic verification.
	engine.WorkerSettings.Runner = nil
	if result := workerReviewResult(t, engine, "/worker accept "+result.PatchID); !result.IsError {
		t.Fatal("restricted patch applied under trusted automatic verification")
	}
	engine.WorkerSettings.Runner = runner
	engine.VerifyCommand += " && : > verification-did-write"
	var verification *VerificationEvidence
	engine.Observe = func(event LoopEvent) {
		if event.Verification != nil {
			verification = event.Verification
		}
	}
	if err := engine.RunTurn(t.Context(), "/worker accept "+result.PatchID); err != nil {
		t.Fatal(err)
	}
	if verification == nil || verification.Status != VerifyPassed || verification.Workspace != root ||
		verification.ExecutionPolicy != tools.ExecutionRestricted {
		t.Fatalf("combined verification did not run within the policy: %+v", verification)
	}
	workerTestRead(t, root, "file.txt", "after\n")
	workerTestRead(t, root, "private.txt", "ignored private fixture\n")
	if _, err := os.Stat(filepath.Join(root, "verification-did-write")); !os.IsNotExist(err) {
		t.Fatalf("verification wrote into the parent: %v", err)
	}
	if got := workerTestGit(t, root, "ls-files", "--stage"); got != index {
		t.Fatalf("index changed: %s", got)
	}
}
