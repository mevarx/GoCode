package tools

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

const patchFixture = "first handler {\n  return old\n}\nsecond handler {\n  return old\n}\n"

func patchFixtureArgs(find string) json.RawMessage {
	args, _ := json.Marshal(filePatchArgs{Path: "handlers.txt", Find: find, Replace: strings.ReplaceAll(find, "old", "new")})
	return args
}

func TestUniquePatchTargets(t *testing.T) {
	for _, tc := range []struct {
		name, source, find, want string
	}{
		{"missing", patchFixture, "missing", "not found"},
		{"duplicate", patchFixture, "return old", "lines 2–2"},
		{"overlap", "aaaa", "aa", "byte 2"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root := t.TempDir()
			path := filepath.Join(root, "handlers.txt")
			if err := os.WriteFile(path, []byte(tc.source), 0o644); err != nil {
				t.Fatal(err)
			}
			tool := &FilePatchTool{WorkspaceRoot: root}
			args := patchFixtureArgs(tc.find)
			_, err := tool.Preview(t.Context(), args)
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("preview = %v", err)
			}
			result, err := tool.Execute(t.Context(), args)
			if err != nil || !strings.Contains(result.Error, tc.want) {
				t.Fatalf("execute = %+v, %v", result, err)
			}
			got, err := os.ReadFile(path)
			if err != nil || string(got) != tc.source {
				t.Fatalf("changed file: %q, %v", got, err)
			}
		})
	}
}

func TestUniquePatchRetryAndFreshPreview(t *testing.T) {
	root := t.TempDir()
	path := filepath.Join(root, "handlers.txt")
	if err := os.WriteFile(path, []byte(patchFixture), 0o644); err != nil {
		t.Fatal(err)
	}
	tool := &FilePatchTool{WorkspaceRoot: root}
	if _, err := tool.Preview(t.Context(), patchFixtureArgs("return old")); err == nil {
		t.Fatal("ambiguous preview succeeded")
	}
	args := patchFixtureArgs("second handler {\n  return old")
	if _, err := tool.Preview(t.Context(), args); err != nil {
		t.Fatal(err)
	}
	changed := patchFixture + "\n" + patchFixture
	if err := os.WriteFile(path, []byte(changed), 0o644); err != nil {
		t.Fatal(err)
	}
	result, err := tool.Execute(t.Context(), args)
	if err != nil || !strings.Contains(result.Error, "re-approval required") {
		t.Fatalf("stale preview: %+v, %v", result, err)
	}
	if err := os.WriteFile(path, []byte(patchFixture), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := tool.Preview(t.Context(), args); err != nil {
		t.Fatal(err)
	}
	if result, err := tool.Execute(t.Context(), args); err != nil || result.Error != "" {
		t.Fatalf("unique retry: %+v, %v", result, err)
	}
	want := strings.Replace(patchFixture, "second handler {\n  return old", "second handler {\n  return new", 1)
	if got, err := os.ReadFile(path); err != nil || string(got) != want {
		t.Fatalf("wrong edit: %q, %v", got, err)
	}
}

// The held-out check is the final file, independent of the tool's own report.
// This benchmark also runs against the original first-match implementation.
func BenchmarkDuplicateHandlerTarget(b *testing.B) {
	root := b.TempDir()
	path := filepath.Join(root, "handlers.txt")
	short := patchFixtureArgs("return old")
	long := patchFixtureArgs("second handler {\n  return old")
	want := strings.Replace(patchFixture, "second handler {\n  return old", "second handler {\n  return new", 1)
	tool := &FilePatchTool{WorkspaceRoot: root}
	success := 0
	for b.Loop() {
		if err := os.WriteFile(path, []byte(patchFixture), 0o644); err != nil {
			b.Fatal(err)
		}
		result, err := tool.Execute(b.Context(), short)
		if err != nil {
			b.Fatal(err)
		}
		if result.Error != "" {
			if _, err := tool.Execute(b.Context(), long); err != nil {
				b.Fatal(err)
			}
		}
		got, err := os.ReadFile(path)
		if err != nil {
			b.Fatal(err)
		}
		if string(got) == want {
			success++
		}
	}
	b.ReportMetric(float64(success), "verified")
}
