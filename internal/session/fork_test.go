package session

import (
	"encoding/json"
	"path/filepath"
	"reflect"
	"strconv"
	"testing"

	"github.com/mevarx/Perrin/internal/provider"
)

func TestForkSessionCopiesOnlySelectedConversation(t *testing.T) {
	dbPath := filepath.Join(t.TempDir(), "sessions.db")
	store, err := NewStore(dbPath)
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	workspace := t.TempDir()
	if _, err := store.CreateSessionWithWorkspace("parent", "Main task", "fixture", "model", workspace); err != nil {
		t.Fatal(err)
	}
	first := []provider.Message{
		{Role: "user", Content: "Inspect the file."},
		{Role: "assistant", ReasoningContent: "retained reasoning", ToolCalls: []provider.ToolCall{
			{ID: "original-call", Name: "file_read", Args: json.RawMessage(`{"path":"fixture.txt"}`)},
		}},
		{Role: "tool", ToolCallID: "original-call", Content: "File contents."},
		{Role: "assistant", Content: "First reply."},
	}
	for _, message := range append(append([]provider.Message(nil), first...),
		provider.Message{Role: "user", Content: "Follow-up."},
		provider.Message{Role: "assistant", Content: "Later reply."},
		provider.Message{Role: "user", Content: "Still pending."},
		provider.Message{Role: "assistant", ToolCalls: []provider.ToolCall{{ID: "pending-call", Name: "shell_exec"}}},
	) {
		if err := store.AppendMessage("parent", message); err != nil {
			t.Fatal(err)
		}
	}
	if err := store.UpdateScratchpad("parent", "work after the selected event"); err != nil {
		t.Fatal(err)
	}
	if err := store.PutJournalEntry("parent", workspace, JournalEntry{
		ID: "pending-worker", Kind: "worker", Status: "awaiting review",
	}); err != nil {
		t.Fatal(err)
	}
	page, err := store.ListForkPoints(t.Context(), "parent", 0, 1)
	if err != nil || len(page) != 1 || page[0].Excerpt != "Later reply." {
		t.Fatalf("latest point = %+v, %v", page, err)
	}
	older, err := store.ListForkPoints(t.Context(), "parent", page[0].MessageID, 10)
	if err != nil || len(older) != 1 || older[0].Excerpt != "First reply." {
		t.Fatalf("older points = %+v, %v", older, err)
	}
	cutoff := older[0].MessageID
	var callID int64
	if err := store.db.QueryRow(`SELECT id FROM messages WHERE session_id = 'parent' AND role = 'assistant' AND content = '' ORDER BY id LIMIT 1`).Scan(&callID); err != nil {
		t.Fatal(err)
	}
	if _, err := store.ForkSession(t.Context(), "parent", callID); err == nil {
		t.Fatal("forked at an unfinished tool-call envelope")
	}
	fork, err := store.ForkSession(t.Context(), "parent", cutoff)
	if err != nil {
		t.Fatal(err)
	}
	if fork.ParentSessionID != "parent" || fork.ParentMessageID != cutoff || fork.SessionID == "parent" {
		t.Fatalf("wrong fork origin: %+v", fork)
	}
	forks, err := store.ListSessions(10)
	if err != nil || len(forks) != 2 || forks[0].Fork == nil || *forks[0].Fork != *fork {
		t.Fatalf("fork not in session listing: %+v, %v", forks, err)
	}
	child, err := store.GetSession(fork.SessionID)
	if err != nil || child == nil || child.Fork == nil || *child.Fork != *fork || child.Workspace != normalizeWorkspace(workspace) ||
		child.Provider != "fixture" || child.Model != "model" || child.Scratchpad != "" || !reflect.DeepEqual(child.Messages, first) {
		t.Fatalf("unexpected child transcript or metadata: %+v, %v", child, err)
	}
	entries, err := store.JournalEntries(child.ID, workspace, "", "")
	if err != nil || len(entries) != 0 {
		t.Fatalf("child inherited parent journal: %+v, %v", entries, err)
	}
	if err := store.AppendMessage(child.ID, provider.Message{Role: "user", Content: "New branch only."}); err != nil {
		t.Fatal(err)
	}
	parent, err := store.GetSession("parent")
	if err != nil || parent == nil || len(parent.Messages) != 8 || parent.Fork != nil {
		t.Fatalf("source changed after fork: %+v, %v", parent, err)
	}
	if err := store.DeleteSession("parent"); err != nil {
		t.Fatal(err)
	}
	opened, err := NewStore(dbPath)
	if err != nil {
		t.Fatal(err)
	}
	defer opened.Close()
	got, err := opened.GetSession(child.ID)
	if err != nil || got == nil || got.Fork == nil || *got.Fork != *fork ||
		len(got.Messages) != 5 || got.Messages[4].Content != "New branch only." {
		t.Fatalf("fork did not survive source deletion: %+v, %v", got, err)
	}
}

func TestForkSessionUsesReplayWindowAtSelectedReply(t *testing.T) {
	store, err := NewStore(filepath.Join(t.TempDir(), "sessions.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	if _, err := store.CreateSession("parent", "", "fixture", "model"); err != nil {
		t.Fatal(err)
	}
	appendMessage := func(role, content string) {
		t.Helper()
		if err := store.AppendMessage("parent", provider.Message{Role: role, Content: content}); err != nil {
			t.Fatal(err)
		}
	}
	appendSummary := func(content string) {
		t.Helper()
		row, err := store.AppendSummaryMessage("parent", provider.Message{Role: "assistant", Content: content})
		if err != nil {
			t.Fatal(err)
		}
		if err := store.SetSummaryAnchor("parent", strconv.FormatInt(row, 10)); err != nil {
			t.Fatal(err)
		}
	}
	appendMessage("user", "Original question.")
	appendMessage("assistant", "Original reply.")
	appendSummary("First summary.")
	appendMessage("assistant", "Reply after first compaction.")
	appendSummary("Second summary.")
	appendMessage("assistant", "Reply after second compaction.")

	points, err := store.ListForkPoints(t.Context(), "parent", 0, 10)
	if err != nil || len(points) != 3 {
		t.Fatalf("points = %+v, %v", points, err)
	}
	for _, tc := range []struct {
		cutoff int64
		user   string
		reply  string
	}{
		{points[2].MessageID, "Original question.", "Original reply."},
		{points[1].MessageID, "First summary.", "Reply after first compaction."},
		{0, "Second summary.", "Reply after second compaction."},
	} {
		fork, err := store.ForkSession(t.Context(), "parent", tc.cutoff)
		if err != nil {
			t.Fatal(err)
		}
		rec, err := store.GetSession(fork.SessionID)
		want := []provider.Message{{Role: "user", Content: tc.user}, {Role: "assistant", Content: tc.reply}}
		if err != nil || rec == nil || !reflect.DeepEqual(rec.Messages, want) {
			t.Fatalf("fork at %d = %+v, %v; want %v", tc.cutoff, rec, err, want)
		}
	}
}
