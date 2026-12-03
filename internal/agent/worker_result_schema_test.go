package agent

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/mevarx/Perrin/internal/provider"
	"github.com/mevarx/Perrin/internal/tools"
)

func TestWorkerResultContractValidation(t *testing.T) {
	schema := json.RawMessage(`{
		"type":"object","additionalProperties":false,"required":["findings"],
		"properties":{"findings":{"type":"array","items":{"$ref":"#/$defs/finding"}}},
		"$defs":{"finding":{"type":"object","required":["count"],"properties":{"count":{"type":"integer"}}}}
	}`)
	contract, schemaErr := compileWorkerResultSchema(schema)
	if schemaErr != nil {
		t.Fatalf("valid schema rejected: %+v", schemaErr)
	}
	for _, tc := range []struct {
		name, input, code, path, keyword string
	}{
		{"valid", `{"findings":[{"count":9007199254740993}]}`, "", "", ""},
		{"shape", `{"findings":[{"count":"many"}]}`, "schema_mismatch", "/findings/0/count", "type"},
		{"required", `{}`, "schema_mismatch", "", "required"},
		{"extra", `{"findings":[],"extra":true}`, "schema_mismatch", "", "additionalProperties"},
		{"trailing", `{"findings":[]} {}`, "invalid_json", "", ""},
		{"fenced", "```json\n{\"findings\":[]}\n```", "invalid_json", "", ""},
		{"too large", strings.Repeat("x", maxWorkerFinalBytes+1), "result_too_large", "", ""},
		{"numeric range", `{"findings":[{"count":1e1025}]}`, "result_too_complex", "", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			output, failure := contract.validate(tc.input)
			if tc.code == "" {
				if failure != nil || string(output) != tc.input {
					t.Fatalf("valid result = %s, %+v", output, failure)
				}
				return
			}
			if output != nil || failure == nil || failure.Code != tc.code {
				t.Fatalf("invalid result = %s, %+v; want %s", output, failure, tc.code)
			}
			if tc.keyword != "" && (failure.Path == nil || *failure.Path != tc.path || failure.Keyword != tc.keyword) {
				t.Fatalf("unexpected validation location: %+v", failure)
			}
		})
	}
}

func TestWorkerResultSchemaReferencesAreOffline(t *testing.T) {
	var requests atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests.Add(1)
		_, _ = w.Write([]byte(`{"type":"object"}`))
	}))
	defer server.Close()
	for _, raw := range []string{
		`null`, `{"type":123}`, `{"$ref":"` + server.URL + `/schema.json"}`,
		`{"$ref":"file:///tmp/perrin-schema-fixture.json"}`,
	} {
		if schema, failure := compileWorkerResultSchema(json.RawMessage(raw)); schema != nil || failure == nil || failure.Code != "invalid_schema" {
			t.Fatalf("unexpected schema validation: %+v, %+v", schema, failure)
		}
	}
	if got := requests.Load(); got != 0 {
		t.Fatalf("validator made %d network request(s)", got)
	}
}

func TestWorkerResultSchemaPreservesTranscriptRedaction(t *testing.T) {
	const sample = `{"api_key":"demo-sensitive-value-00000"}`
	validated, failure := compileWorkerResultSchema(json.RawMessage(`{"type":"object","properties":{"api_key":{"type":"string"}}}`))
	if failure != nil {
		t.Fatalf("valid schema rejected: %+v", failure)
	}
	result, failure := validated.validate(sample)
	if failure != nil || !json.Valid(result) || strings.Contains(string(result), "demo-sensitive-value") {
		t.Fatalf("expected redacted JSON: %s, %+v", result, failure)
	}
	strict, failure := compileWorkerResultSchema(json.RawMessage(`{"const":` + sample + `}`))
	if failure != nil {
		t.Fatalf("valid schema rejected: %+v", failure)
	}
	if value, failure := strict.validate(sample); value != nil || failure == nil || failure.Code != "redaction_conflict" {
		t.Fatalf("expected redaction conflict: %s, %+v", value, failure)
	}
	if _, failure := strict.validate(`{}`); failure == nil || strings.Contains(failure.Message, "demo-sensitive-value") {
		t.Fatalf("validation error leaked the schema literal: %+v", failure)
	}
}

func TestWorkerInvalidStructuredResultPreservesPatch(t *testing.T) {
	root := workerTestRepo(t, map[string]string{"target.txt": "before\n"})
	registry := provider.NewRegistry()
	registry.Register(&orchMockProvider{
		name: "fixture",
		reply: func(i int, _ string, _ []provider.Message, _ []provider.ToolSpec) []provider.StreamChunk {
			if i == 0 {
				return []provider.StreamChunk{{ToolCalls: []provider.ToolCall{{
					ID: "edit", Name: "file_patch",
					Args: json.RawMessage(`{"path":"target.txt","find":"before","replace":"after"}`),
				}}}}
			}
			return []provider.StreamChunk{{Delta: "I did the edit."}, {Done: true}}
		},
	})
	reg := tools.NewRegistry()
	if err := reg.Register(&tools.FilePatchTool{WorkspaceRoot: root}); err != nil {
		t.Fatal(err)
	}
	gate := tools.NewApprovalGateWithPermissions([]string{"file_patch", "apply_worker_patch"}, nil)
	engine := NewAgentLoop(registry, NewSession("fixture"), reg, gate)
	engine.WorkspaceRoot = root
	engine.WorkerSettings.Isolated = true
	result := engine.runWorkers(t.Context(), []subagentRequest{{
		Role: "editor", Task: "Change the file.", Provider: "fixture", Mode: "full",
		ResultSchema: json.RawMessage(`{"type":"object"}`),
	}})[0]
	if result.Status != SubagentError || result.Phase != workerAwaitingReview || result.ResultJSON != nil ||
		result.ResultError == nil || result.ResultError.Code != "invalid_json" || result.PatchID == "" {
		t.Fatalf("invalid report lost the patch: %+v", result)
	}
	workerTestRead(t, root, "target.txt", "before\n")
	review := workerReviewResult(t, engine, "/worker show "+result.ID)
	if review.IsError || !strings.Contains(review.Diff, "+after") {
		t.Fatalf("patch review was lost: %+v", review)
	}
	if applied := workerReviewResult(t, engine, "/worker accept "+result.PatchID); applied.IsError {
		t.Fatalf("patch approval failed: %+v", applied)
	}
	workerTestRead(t, root, "target.txt", "after\n")
}
