package session

import (
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
)

// JournalEntry records a run, worker, tool execution or patch application.
// Payloads contain the data needed to inspect or reconcile the operation.
type JournalEntry struct {
	ID      string
	RunID   string
	Kind    string
	Status  string
	Payload json.RawMessage
}

func (s *SessionStore) PutJournalEntry(sessionID, workspace string, entry JournalEntry) error {
	_, err := s.db.Exec(`
		INSERT INTO run_journal (session_id, workspace, id, run_id, kind, status, payload)
		VALUES (?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT (session_id, workspace, id) DO UPDATE SET
			status = excluded.status, payload = excluded.payload
	`, sessionID, normalizeWorkspace(workspace), entry.ID, entry.RunID, entry.Kind, entry.Status, entry.Payload)
	return err
}

// StartJournalEntry claims an operation ID before its side effect. Concurrent
// clients cannot both win the same claim. A worker apply that left the
// workspace intact can be claimed again after a fresh approval.
func (s *SessionStore) StartJournalEntry(sessionID, workspace string, entry JournalEntry) (bool, error) {
	result, err := s.db.Exec(`
		INSERT INTO run_journal (session_id, workspace, id, run_id, kind, status, payload)
		VALUES (?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT (session_id, workspace, id) DO UPDATE SET
			run_id = excluded.run_id, status = excluded.status, payload = excluded.payload
		WHERE excluded.kind = 'apply' AND run_journal.kind = 'apply'
		AND run_journal.status IN ('rolled back', 'recovered unchanged', 'recovered rolled back')
	`, sessionID, normalizeWorkspace(workspace), entry.ID, entry.RunID, entry.Kind, entry.Status, entry.Payload)
	if err != nil {
		return false, err
	}
	n, err := result.RowsAffected()
	return n == 1, err
}

// FinishJournalEntry settles an intent only while it has the expected status.
func (s *SessionStore) FinishJournalEntry(sessionID, workspace, id, expected, status string) error {
	result, err := s.db.Exec(`
		UPDATE run_journal SET status = ?
		WHERE session_id = ? AND workspace = ? AND id = ? AND status = ?
	`, status, sessionID, normalizeWorkspace(workspace), id, expected)
	if err != nil {
		return err
	}
	n, err := result.RowsAffected()
	if err == nil && n != 1 {
		err = errors.New("journal entry changed before settlement")
	}
	return err
}

func (s *SessionStore) JournalEntries(sessionID, workspace, kind, status string) ([]JournalEntry, error) {
	rows, err := s.db.Query(`
		SELECT id, run_id, kind, status, payload FROM run_journal
		WHERE session_id = ? AND workspace = ?
		AND (? = '' OR kind = ?) AND (? = '' OR status = ?)
		ORDER BY rowid
	`, sessionID, normalizeWorkspace(workspace), kind, kind, status, status)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var entries []JournalEntry
	for rows.Next() {
		var entry JournalEntry
		var payload []byte
		if err := rows.Scan(&entry.ID, &entry.RunID, &entry.Kind, &entry.Status, &payload); err != nil {
			return nil, fmt.Errorf("read run journal: %w", err)
		}
		entry.Payload = payload
		entries = append(entries, entry)
	}
	return entries, rows.Err()
}

// LockJournalSession holds an OS lock across the turn. A second process can
// only reconcile an intent after its original owner has exited or released it.
func (s *SessionStore) LockJournalSession(sessionID, workspace string) (*os.File, error) {
	return s.lockJournal("", normalizeWorkspace(workspace)+"\x00"+sessionID, "another Perrin turn may be active")
}

// LockWorkerApply serializes patch writes and recovery across sessions.
func (s *SessionStore) LockWorkerApply(workspace string) (*os.File, error) {
	return s.lockJournal("worker-apply-", normalizeWorkspace(workspace), "another worker patch may be applying")
}

func (s *SessionStore) lockJournal(scope, key, busy string) (*os.File, error) {
	if err := os.MkdirAll(s.lockDir, 0o700); err != nil {
		return nil, err
	}
	digest := sha256.Sum256([]byte(key))
	path := filepath.Join(s.lockDir, fmt.Sprintf("%s%x.lock", scope, digest))
	file, err := os.OpenFile(path, os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return nil, err
	}
	if err := lockJournalFile(file); err != nil {
		_ = file.Close()
		return nil, fmt.Errorf("could not lock the journal (%s): %w", busy, err)
	}
	return file, nil
}
