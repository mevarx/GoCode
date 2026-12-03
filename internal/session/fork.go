package session

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/mevarx/Perrin/internal/tools"
)

// SessionFork identifies the original session and immutable message row used
// to create a fork. The child owns its transcript even if the source is deleted.
type SessionFork struct {
	SessionID       string `json:"session_id"`
	ParentSessionID string `json:"parent_session_id"`
	ParentMessageID int64  `json:"parent_message_id"`
}

type ForkPoint struct {
	MessageID int64     `json:"message_id"`
	Excerpt   string    `json:"excerpt"`
	CreatedAt time.Time `json:"created_at"`
}

// An assistant tool-call envelope is not a reply boundary. Summary rows
// also are not exposed as replies, although they may anchor a replay window.
const forkPointFilter = `role = 'assistant' AND is_summary_message = 0
	AND coalesce(tool_calls, '') IN ('', '[]', 'null')`

// ListForkPoints returns the latest saved reply boundaries. A positive before
// ID starts the next page immediately before that row.
func (s *SessionStore) ListForkPoints(ctx context.Context, sessionID string, before int64, limit int) ([]ForkPoint, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	if limit <= 0 {
		limit = 20
	}
	rows, err := s.db.QueryContext(ctx, `
		SELECT id, substr(content, 1, 160), created_at FROM messages
		WHERE session_id = ? AND (? = 0 OR id < ?) AND `+forkPointFilter+`
		ORDER BY id DESC LIMIT ?
	`, sessionID, before, before, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	points := make([]ForkPoint, 0)
	for rows.Next() {
		var p ForkPoint
		if err := rows.Scan(&p.MessageID, &p.Excerpt, &p.CreatedAt); err != nil {
			return nil, err
		}
		p.Excerpt, _ = tools.RedactToolOutput(p.Excerpt)
		p.Excerpt = truncateTitle(strings.Join(strings.Fields(p.Excerpt), " "))
		points = append(points, p)
	}
	return points, rows.Err()
}

// ForkSession copies the saved replay window through a selected assistant
// reply. A zero message ID selects the latest reply. Child history and its
// origin are committed together. Only conversation history is copied.
func (s *SessionStore) ForkSession(ctx context.Context, source string, messageID int64) (*SessionFork, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()

	var title, providerName, model, workspace, summary string
	if err := tx.QueryRowContext(ctx, `
		SELECT title, provider, model, workspace, summary_message_id FROM sessions WHERE id = ?
	`, source).Scan(&title, &providerName, &model, &workspace, &summary); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil, fmt.Errorf("session %q not found", source)
		}
		return nil, err
	}
	var cutoff int64
	if err := tx.QueryRowContext(ctx, `
		SELECT id FROM messages WHERE session_id = ? AND (? = 0 OR id = ?) AND `+forkPointFilter+`
		ORDER BY id DESC LIMIT 1
	`, source, messageID, messageID).Scan(&cutoff); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			if messageID == 0 {
				return nil, errors.New("the session has no saved assistant reply to fork")
			}
			return nil, fmt.Errorf("message %d is not a saved assistant reply in this session", messageID)
		}
		return nil, err
	}

	// Compaction keeps old rows and appends each new replay window. Find
	// the latest published window at or before the selected reply.
	var from int64
	if latest, err := strconv.ParseInt(summary, 10, 64); err == nil && latest > 0 {
		if err := tx.QueryRowContext(ctx, `
			SELECT coalesce(max(id), 0) FROM messages
			WHERE session_id = ? AND is_summary_message = 1 AND id <= ?
		`, source, min(latest, cutoff)).Scan(&from); err != nil {
			return nil, err
		}
	}
	fork := SessionFork{SessionID: GenerateID(), ParentSessionID: source, ParentMessageID: cutoff}
	now := time.Now().UTC()
	if _, err := tx.ExecContext(ctx, `
		INSERT INTO sessions (id, title, provider, model, workspace, created_at, updated_at)
		VALUES (?, ?, ?, ?, ?, ?, ?)
	`, fork.SessionID, truncateTitle("Fork of "+title), providerName, model, workspace, now, now); err != nil {
		return nil, err
	}
	if _, err := tx.ExecContext(ctx, `
		INSERT INTO messages (session_id, role, content, tool_calls, tool_call_id, reasoning_content, is_summary_message, created_at)
		SELECT ?, role, content, tool_calls, tool_call_id, reasoning_content, is_summary_message, created_at
		FROM messages WHERE session_id = ? AND id BETWEEN ? AND ? ORDER BY id
	`, fork.SessionID, source, from, cutoff); err != nil {
		return nil, err
	}
	if from > 0 {
		if _, err := tx.ExecContext(ctx, `
			UPDATE sessions SET summary_message_id = (
				SELECT cast(min(id) AS text) FROM messages WHERE session_id = ?
			) WHERE id = ?
		`, fork.SessionID, fork.SessionID); err != nil {
			return nil, err
		}
	}
	if _, err := tx.ExecContext(ctx, `
		INSERT INTO session_forks (session_id, parent_session_id, parent_message_id) VALUES (?, ?, ?)
	`, fork.SessionID, source, cutoff); err != nil {
		return nil, err
	}
	if err := tx.Commit(); err != nil {
		return nil, err
	}
	return &fork, nil
}
