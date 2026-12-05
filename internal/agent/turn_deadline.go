package agent

import (
	"context"
	"errors"
	"path/filepath"
	"slices"
	"time"

	"github.com/mevarx/Perrin/internal/provider"
)

var (
	ErrTurnDeadline   = errors.New("turn deadline exceeded")
	ErrTurnIncomplete = errors.New("turn ended without a complete response")
)

// TurnProgress describes acknowledged file changes and the latest applicable
// automatic verification. A passing command is evidence about the checks it ran.
type TurnProgress struct {
	ModifiedFiles      []string           `json:"modified_files"`
	VerificationStatus VerificationStatus `json:"verification_status"`
}

const deadlineSummary = "Time is nearly up. In at most two short sentences, describe the changes already made and what remains unverified or incomplete. Finish now without calling tools."

func (a *AgentLoop) startTurnDeadline(ctx context.Context, m *turnMetrics) (context.Context, context.CancelFunc) {
	ctx, cancel := context.WithTimeoutCause(ctx, a.TurnTimeout, ErrTurnDeadline)
	deadline, _ := ctx.Deadline()
	m.finalizeAt = deadline.Add(-min(time.Until(deadline)/3, time.Minute))
	m.verification = VerifySkipped
	a.Session.startTrackingTurnFiles()
	return ctx, cancel
}

func (a *AgentLoop) turnProgress(m *turnMetrics) *TurnProgress {
	paths := a.Session.finishTrackingTurnFiles()
	for i, path := range paths {
		if filepath.IsAbs(path) && a.WorkspaceRoot != "" {
			if relative, err := filepath.Rel(a.WorkspaceRoot, path); err == nil {
				paths[i] = filepath.ToSlash(relative)
			}
		}
	}
	slices.Sort(paths)
	return &TurnProgress{ModifiedFiles: paths, VerificationStatus: m.verification}
}

func (a *AgentLoop) openDeadlineSummary(ctx context.Context, p provider.Provider, model string, history []provider.Message) (<-chan provider.StreamChunk, error) {
	if p, ok := p.(provider.FinalResponseStreamer); ok {
		return p.StreamFinal(ctx, model, history, a.toolSpecsAsProvider())
	}
	return p.Stream(ctx, model, history, nil)
}
