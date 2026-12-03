package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/mevarx/Perrin/internal/agent"
	"github.com/mevarx/Perrin/internal/provider"
)

func TestHeadlessWorkerStructuredResults(t *testing.T) {
	p := &headlessScriptProvider{scripts: [][]provider.StreamChunk{
		{{ToolCalls: []provider.ToolCall{{
			ID: "delegate", Name: "delegate_parallel",
			Args: json.RawMessage(`{"tasks":[
				{"role":"structured","task":"Count files","provider":"valid","result_schema":{"type":"object","required":["count"],"properties":{"count":{"type":"integer"}}}},
				{"role":"mismatch","task":"Count tests","provider":"mismatch","result_schema":{"type":"object","required":["count"],"properties":{"count":{"type":"integer"}}}},
				{"role":"bad schema","task":"Do not run","provider":"invalid","result_schema":{"type":12}},
				{"role":"text","task":"Write a plain report","provider":"text"}
			]}`),
		}}}},
		{{Delta: "Summarized."}, {Done: true}},
	}}
	loop := newHeadlessLoop(t, p, nil)
	var invalidCalls atomic.Int32
	for _, fixture := range []struct {
		provider string
		output   string
		schema   bool
	}{
		{"valid", `{"count":3}`, true},
		{"mismatch", `{"count":"private-invalid-output"}`, true},
		{"invalid", "invalid schema worker ran", false},
		{"text", "Plain report.", false},
	} {
		loop.Registry.Register(&controlTestProvider{name: fixture.provider, stream: func(_ context.Context, history []provider.Message) ([]provider.StreamChunk, error) {
			if fixture.provider == "invalid" {
				invalidCalls.Add(1)
			}
			hasSchema := slices.ContainsFunc(history, func(m provider.Message) bool {
				return m.Role == "system" && strings.Contains(m.Content, "<result_schema>")
			})
			if hasSchema != fixture.schema {
				return nil, fmt.Errorf("unexpected schema prompt for %s", fixture.provider)
			}
			return []provider.StreamChunk{{Delta: fixture.output}, {Done: true}}, nil
		}})
	}
	loop.SetOrchestration(agent.OrchestrationConfig{Enabled: true, MaxConcurrent: 4})
	var out bytes.Buffer
	if err := runHeadless(t.Context(), strings.NewReader(`{"type":"user","text":"Delegate the tasks."}`+"\n"), &out, loop); err != nil {
		t.Fatal(err)
	}
	records := decodeHeadlessRecords(t, out.String())
	if countRecords(records, "turn_done") != 1 || countRecords(records, "error") != 0 ||
		strings.Contains(out.String(), "private-invalid-output") || invalidCalls.Load() != 0 {
		t.Fatalf("unexpected protocol output or invalid-schema execution: %s", out.String())
	}
	var rows []any
	for _, record := range records {
		if record["type"] == "tool_result" && record["tool"] == "delegate_parallel" {
			rows, _ = record["data"].([]any)
		}
	}
	if len(rows) != 4 {
		t.Fatalf("missing ordered worker results: %+v", rows)
	}
	valid, _ := rows[0].(map[string]any)
	mismatch, _ := rows[1].(map[string]any)
	badSchema, _ := rows[2].(map[string]any)
	plain, _ := rows[3].(map[string]any)
	data, _ := valid["result"].(map[string]any)
	if valid["status"] != "done" || data["count"] != float64(3) || valid["result_error"] != nil {
		t.Fatalf("valid result = %+v", valid)
	}
	shapeError, _ := mismatch["result_error"].(map[string]any)
	if mismatch["status"] != "error" || mismatch["result"] != nil || mismatch["final"] != nil ||
		shapeError["code"] != "schema_mismatch" || shapeError["path"] != "/count" || shapeError["keyword"] != "type" {
		t.Fatalf("mismatched result = %+v", mismatch)
	}
	schemaError, _ := badSchema["result_error"].(map[string]any)
	if badSchema["status"] != "error" || schemaError["code"] != "invalid_schema" {
		t.Fatalf("invalid schema result = %+v", badSchema)
	}
	if plain["status"] != "done" || plain["final"] != "Plain report." || plain["result"] != nil || plain["result_error"] != nil {
		t.Fatalf("plain text contract changed: %+v", plain)
	}
}
