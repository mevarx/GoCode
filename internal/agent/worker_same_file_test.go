package agent

import (
	"os"
	"strings"
	"testing"

	"github.com/mevarx/Perrin/internal/tools"
)

func TestWorkerPatchesDisjointEditsInSameFile(t *testing.T) {
	const (
		header = "first=old\n"
		middle = "line2\nline3\nline4\nline5\nline6\nline7\n"
		footer = "last=old\n"
	)
	for _, order := range [][]string{{"first", "last"}, {"last", "first"}} {
		t.Run(order[0]+"-then-"+order[1], func(t *testing.T) {
			root := workerTestRepo(t, map[string]string{
				"config.txt": header + middle + footer,
				"user.txt":   "committed\n",
			})
			workerTestWrite(t, root, "config.txt", header+middle+"staged=true\n"+footer)
			workerTestWrite(t, root, "user.txt", "staged\n")
			workerTestGit(t, root, "add", "--", "config.txt", "user.txt")
			const dirty = header + middle + "staged=true\nunstaged=true\n" + footer
			workerTestWrite(t, root, "config.txt", dirty)
			workerTestWrite(t, root, "user.txt", "unstaged\n")
			workerTestWrite(t, root, "notes.txt", "untracked\n")
			index := workerTestGit(t, root, "ls-files", "--stage")

			baseline, err := captureWorkerBaseline(t.Context(), root, nil)
			if err != nil {
				t.Fatal(err)
			}
			engine := NewAgentLoop(nil, NewSession("same-file"), tools.NewRegistry(),
				tools.NewApprovalGateWithPermissions([]string{"apply_worker_patch"}, nil))
			engine.WorkspaceRoot = root

			for _, name := range order {
				dir, tree, err := baseline.checkout(t.Context())
				if err != nil {
					t.Fatal(err)
				}
				t.Cleanup(func() {
					if err := os.RemoveAll(dir); err != nil {
						t.Error(err)
					}
				})
				workerTestRead(t, dir, "config.txt", dirty)
				workerTestWrite(t, dir, "config.txt", strings.Replace(dirty, name+"=old", name+"=new", 1))
				patch, err := baseline.collect(t.Context(), dir, tree)
				if err != nil {
					t.Fatal(err)
				}
				if patch == nil || len(patch.Files) != 1 || patch.Files[0].Path != "config.txt" {
					t.Fatalf("unexpected worker patch: %+v", patch)
				}
				patch.ID = name
				if err := engine.saveWorker(WorkerResult{ID: name, Status: SubagentDone, PatchID: name}, patch); err != nil {
					t.Fatal(err)
				}
			}
			workerTestRead(t, root, "config.txt", dirty)

			var result *LoopEvent
			engine.Observe = func(ev LoopEvent) {
				if ev.Kind == EventToolResult {
					result = &ev
				}
			}
			accept := func(name string) LoopEvent {
				t.Helper()
				result = nil
				if err := engine.RunTurn(t.Context(), "/worker accept "+name); err != nil {
					t.Fatal(err)
				}
				if result == nil {
					t.Fatalf("no result for patch %q", name)
				}
				return *result
			}
			if result := accept(order[0]); result.IsError {
				t.Fatalf("first approval failed: %s", result.Text)
			}
			want := strings.Replace(dirty, order[0]+"=old", order[0]+"=new", 1)
			workerTestRead(t, root, "config.txt", want)
			if result := accept(order[1]); result.IsError {
				t.Fatalf("second approval failed: %s", result.Text)
			} else if strings.Contains(result.Diff, "+"+order[0]+"=new") ||
				!strings.Contains(result.Diff, "+"+order[1]+"=new") {
				t.Fatalf("expected diff against the current parent, got %s", result.Diff)
			}
			want = strings.Replace(want, order[1]+"=old", order[1]+"=new", 1)
			workerTestRead(t, root, "config.txt", want)
			workerTestRead(t, root, "user.txt", "unstaged\n")
			workerTestRead(t, root, "notes.txt", "untracked\n")
			if got := workerTestGit(t, root, "ls-files", "--stage"); got != index {
				t.Fatalf("parent index changed:\n%s\nwant:\n%s", got, index)
			}
		})
	}
}
