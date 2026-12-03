package agent

import (
	"os"

	"github.com/mevarx/Perrin/internal/ignore"
	"github.com/mevarx/Perrin/internal/tools"
)

type workerApplyIntent struct {
	tools.MutationIntent
	// The effective parent bytes for each file, in the same order as Files.
	// Nil entries describe files that did not exist before approval.
	Rollback []*workspaceFile `json:"rollback,omitempty"`
}

func (p *workerPatch) applyIntent() workerApplyIntent {
	intent := workerApplyIntent{
		MutationIntent: tools.MutationIntent{Name: "apply_worker_patch", Files: p.fileChanges()},
		Rollback:       make([]*workspaceFile, len(p.Files)),
	}
	for i, file := range p.Files {
		intent.Rollback[i] = file.Before
	}
	return intent
}

func (a *AgentLoop) recoverWorkerApply(intent workerApplyIntent) string {
	if len(intent.Files) != len(intent.Rollback) {
		return "outcome unknown"
	}
	root, err := os.OpenRoot(a.WorkspaceRoot)
	if err != nil {
		return "outcome unknown"
	}
	defer root.Close()
	matcher := ignore.NewSensitiveMatcher(ignore.LoadMatcher(a.WorkspaceRoot), a.WorkerSettings.SensitivePatterns)
	var applied []int
	unchanged := 0
	for i, change := range intent.Files {
		if intent.Rollback[i].state() != change.Before || checkWorkerPath(a.WorkspaceRoot, change.Path, matcher) != nil {
			return "outcome unknown"
		}
		file, err := readWorkspaceFile(root, change.Path, maxWorkerPatchBytes)
		if err != nil {
			return "outcome unknown"
		}
		state := file.state()
		switch {
		case state == change.Before && state == change.After:
			// A content-identical effective edit needs no rollback.
		case state == change.Before:
			unchanged++
		case state == change.After:
			applied = append(applied, i)
		default:
			return "outcome unknown"
		}
	}
	if unchanged == 0 {
		return "recovered applied"
	}
	if len(applied) == 0 {
		return "recovered unchanged"
	}
	for j := len(applied) - 1; j >= 0; j-- {
		i := applied[j]
		change := intent.Files[i]
		current, err := readWorkspaceFile(root, change.Path, maxWorkerPatchBytes)
		if err != nil || current.state() != change.After {
			return "outcome unknown"
		}
		var created []string
		if err := replacePatchFile(root, workerFileChange{Path: change.Path, Before: current, After: intent.Rollback[i]}, &created); err != nil {
			return "outcome unknown"
		}
	}
	return "recovered rolled back"
}
