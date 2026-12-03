package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"github.com/mevarx/Perrin/internal/agent"
	"github.com/mevarx/Perrin/internal/provider"
	"github.com/mevarx/Perrin/internal/session"
	"github.com/mevarx/Perrin/internal/tools"
)

type controlTestProvider struct {
	name   string
	stream func(context.Context, []provider.Message) ([]provider.StreamChunk, error)
}

func (p *controlTestProvider) Name() string { return p.name }

func (p *controlTestProvider) Models(context.Context) ([]string, error) {
	return []string{"fixture"}, nil
}

func (p *controlTestProvider) Stream(ctx context.Context, _ string, history []provider.Message, _ []provider.ToolSpec) (<-chan provider.StreamChunk, error) {
	chunks, err := p.stream(ctx, history)
	if err != nil {
		return nil, err
	}
	out := make(chan provider.StreamChunk, len(chunks))
	for _, chunk := range chunks {
		out <- chunk
	}
	close(out)
	return out, nil
}

type workerControlOutput struct {
	bytes.Buffer
	accepted chan string
}

func (w *workerControlOutput) Write(p []byte) (int, error) {
	var frame struct {
		Type     string `json:"type"`
		Action   string `json:"action"`
		Accepted bool   `json:"accepted"`
	}
	if json.Unmarshal(p, &frame) == nil && frame.Type == "worker_control" && frame.Accepted {
		w.accepted <- frame.Action
	}
	return w.Buffer.Write(p)
}

func TestHeadlessLiveWorkerControls(t *testing.T) {
	p := &headlessScriptProvider{scripts: [][]provider.StreamChunk{
		{{ToolCalls: []provider.ToolCall{{
			ID: "delegate", Name: "delegate_parallel",
			Args: json.RawMessage(`{"tasks":[{"role":"reader","task":"Inspect the file","provider":"reader"},{"role":"editor","task":"Change the file","provider":"editor","mode":"full"}]}`),
		}}}},
		{{Delta: "Parent finished."}, {Done: true}},
	}}
	gate := newHeadlessApprovalGate(headlessPolicy{AutoApprove: []string{"file_patch"}})
	loop := newHeadlessLoop(t, p, gate, &tools.FileReadTool{}, &tools.FilePatchTool{})
	root := loop.WorkspaceRoot
	fixture := filepath.Join(root, "fixture.txt")
	if err := os.WriteFile(fixture, []byte("before\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	for _, args := range [][]string{{"init", "--quiet", "--template="}, {"config", "core.autocrlf", "false"}, {"add", "--", "fixture.txt"}} {
		cmd := exec.CommandContext(t.Context(), "git", args...)
		cmd.Dir = root
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v: %s", args, err, out)
		}
	}
	store, err := session.NewStore(filepath.Join(t.TempDir(), "session.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	if _, err := store.CreateSessionWithWorkspace("controls", "", "", "", root); err != nil {
		t.Fatal(err)
	}
	loop.Session = agent.NewSessionWithStore("controls", "headless-script", "test-model", store)
	loop.WorkerSettings.Isolated = true
	loop.SetOrchestration(agent.OrchestrationConfig{Enabled: true, MaxConcurrent: 2})

	releaseReader, editorWrote := make(chan struct{}), make(chan struct{})
	readerRound, editorRound := 0, 0
	loop.Registry.Register(&controlTestProvider{name: "reader", stream: func(ctx context.Context, history []provider.Message) ([]provider.StreamChunk, error) {
		readerRound++
		if readerRound == 1 {
			select {
			case <-ctx.Done():
				return nil, ctx.Err()
			case <-releaseReader:
			}
			return []provider.StreamChunk{{ToolCalls: []provider.ToolCall{{
				ID: "read", Name: "file_read", Args: json.RawMessage(`{"path":"fixture.txt"}`),
			}}}}, nil
		}
		if !slices.ContainsFunc(history, func(m provider.Message) bool {
			return m.Role == "user" && m.Content == "[steering] inspect   the new requirement"
		}) {
			return nil, errors.New("targeted guidance never reached the reader")
		}
		return []provider.StreamChunk{{Delta: "Reader finished with guidance."}, {Done: true}}, nil
	}})
	loop.Registry.Register(&controlTestProvider{name: "editor", stream: func(ctx context.Context, history []provider.Message) ([]provider.StreamChunk, error) {
		editorRound++
		if editorRound == 1 {
			return []provider.StreamChunk{{ToolCalls: []provider.ToolCall{{
				ID: "edit", Name: "file_patch", Args: json.RawMessage(`{"path":"fixture.txt","find":"before","replace":"after"}`),
			}}}}, nil
		}
		close(editorWrote)
		<-ctx.Done()
		return nil, ctx.Err()
	}})
	started := make(chan agent.SubagentEvent, 2)
	loop.Observe = func(ev agent.LoopEvent) {
		if ev.Subagent != nil && ev.Subagent.Status == agent.SubagentThinking {
			started <- *ev.Subagent
		}
	}

	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	defer cancel()
	in, writer := io.Pipe()
	defer in.Close()
	out := &workerControlOutput{accepted: make(chan string, 4)}
	writerDone := make(chan struct{})
	go func() {
		defer close(writerDone)
		defer writer.Close()
		encoder := json.NewEncoder(writer)
		_ = encoder.Encode(map[string]string{"type": "user", "text": "Delegate both tasks."})
		workers := make(map[string]agent.SubagentEvent)
		for len(workers) < 2 {
			select {
			case ev := <-started:
				workers[ev.Role] = ev
			case <-ctx.Done():
				return
			}
		}
		select {
		case <-editorWrote:
		case <-ctx.Done():
			return
		}
		reader, editor := workers["reader"], workers["editor"]
		_ = encoder.Encode(map[string]string{"type": "worker_cancel", "worker_id": reader.ID, "attempt_id": "stale-attempt"})
		_ = encoder.Encode(map[string]string{"type": "worker_steer", "worker_id": reader.ID, "attempt_id": reader.AttemptID, "text": "inspect   the new requirement"})
		_ = encoder.Encode(map[string]string{"type": "worker_cancel", "worker_id": editor.ID, "attempt_id": editor.AttemptID})
		// Writing to the pipe alone does not mean the input loop has handled
		// the control frames. Wait for both acknowledgements before round two.
		for range 2 {
			select {
			case <-out.accepted:
			case <-ctx.Done():
				return
			}
		}
		close(releaseReader)
		_ = encoder.Encode(map[string]string{"type": "exit"})
	}()
	err = runHeadless(ctx, in, out, loop)
	_ = in.Close()
	<-writerDone
	if err != nil {
		t.Fatal(err)
	}

	records := decodeHeadlessRecords(t, out.String())
	if countRecords(records, "turn_done") != 1 || countRecords(records, "error") != 0 {
		t.Fatalf("controls changed parent turn accounting: %s", out.String())
	}
	var acks []map[string]any
	var workers []any
	for _, record := range records {
		if record["type"] == "worker_control" {
			acks = append(acks, record)
		}
		if record["type"] == "tool_result" && record["tool"] == "delegate_parallel" {
			workers, _ = record["data"].([]any)
		}
	}
	if len(acks) != 3 || acks[0]["accepted"] != false || acks[1]["accepted"] != true || acks[2]["accepted"] != true {
		t.Fatalf("unexpected worker acknowledgements: %+v", acks)
	}
	if len(workers) != 2 {
		t.Fatalf("missing terminal worker results: %+v", workers)
	}
	reader, _ := workers[0].(map[string]any)
	editor, _ := workers[1].(map[string]any)
	if reader["status"] != "done" || reader["final"] != "Reader finished with guidance." || reader["id"] != acks[1]["worker_id"] {
		t.Fatalf("reader was not steered independently: %+v", reader)
	}
	if editor["status"] != "canceled" || editor["phase"] != "awaiting review" || editor["patch_id"] == nil || editor["id"] != acks[2]["worker_id"] {
		t.Fatalf("editor cancellation lost the pending patch: %+v", editor)
	}
	if got, err := os.ReadFile(fixture); err != nil || string(got) != "before\n" {
		t.Fatalf("parent changed after cancellation: %q, %v", got, err)
	}
	for _, ack := range acks[1:] {
		entries, err := store.JournalEntries("controls", root, "worker_event", ack["worker_id"].(string))
		if err != nil {
			t.Fatal(err)
		}
		if !slices.ContainsFunc(entries, func(entry session.JournalEntry) bool {
			var event map[string]any
			return json.Unmarshal(entry.Payload, &event) == nil && event["control"] == ack["action"] &&
				event["attempt_id"] == ack["attempt_id"]
		}) {
			t.Fatalf("accepted control missing from persistent history: %+v", ack)
		}
	}
}
