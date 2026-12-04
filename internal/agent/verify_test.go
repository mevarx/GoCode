package agent

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/mevarx/Perrin/internal/provider"
	"github.com/mevarx/Perrin/internal/session"
	"github.com/mevarx/Perrin/internal/tools"
)

// verifyProvider answers each provider round with the tool calls configured
// for that round, then plain text once the rounds are exhausted. It records
// every history it receives so tests can see what the next round observed.
type verifyProvider struct {
	mu        sync.Mutex
	rounds    [][]provider.ToolCall
	histories [][]provider.Message
}

func (p *verifyProvider) Name() string { return "verify-fake" }

func (p *verifyProvider) Models(context.Context) ([]string, error) {
	return []string{"m"}, nil
}

func (p *verifyProvider) Stream(ctx context.Context, _ string, history []provider.Message, _ []provider.ToolSpec) (<-chan provider.StreamChunk, error) {
	p.mu.Lock()
	snapshot := make([]provider.Message, len(history))
	copy(snapshot, history)
	p.histories = append(p.histories, snapshot)
	round := len(p.histories) - 1
	var calls []provider.ToolCall
	if round < len(p.rounds) {
		calls = append(calls, p.rounds[round]...)
	}
	p.mu.Unlock()

	ch := make(chan provider.StreamChunk, 2)
	go func() {
		defer close(ch)
		if len(calls) > 0 {
			ch <- provider.StreamChunk{ToolCalls: calls}
			return
		}
		ch <- provider.StreamChunk{Delta: "done", Done: true}
	}()
	return ch, nil
}

func (p *verifyProvider) callCount() int {
	p.mu.Lock()
	defer p.mu.Unlock()
	return len(p.histories)
}

func (p *verifyProvider) lastHistory() []provider.Message {
	p.mu.Lock()
	defer p.mu.Unlock()
	if len(p.histories) == 0 {
		return nil
	}
	return p.histories[len(p.histories)-1]
}

// verifyFakeTool is a workspace-mutating fake unless readOnly is set.
type verifyFakeTool struct {
	name     string
	readOnly bool
	ran      int32
}

func (t *verifyFakeTool) Spec() tools.ToolSpec {
	return tools.ToolSpec{
		Name:        t.name,
		Description: "test tool",
		Parameters:  json.RawMessage(`{"type":"object"}`),
	}
}

func (t *verifyFakeTool) RequiresApproval() bool { return false }

func (t *verifyFakeTool) Execute(context.Context, json.RawMessage) (tools.Result, error) {
	atomic.AddInt32(&t.ran, 1)
	return tools.Result{Output: "ok"}, nil
}

func (t *verifyFakeTool) ReadOnly() bool { return t.readOnly }

func (t *verifyFakeTool) executions() int { return int(atomic.LoadInt32(&t.ran)) }

func newVerifyEngine(p provider.Provider, reg *tools.Registry) (*AgentLoop, *[]LoopEvent) {
	preg := provider.NewRegistry()
	preg.Register(p)
	loop := NewAgentLoop(preg, NewSession("m"), reg, tools.NewApprovalGate())
	events := &[]LoopEvent{}
	loop.Observe = func(ev LoopEvent) { *events = append(*events, ev) }
	return loop, events
}

func failingVerifyCommand() string {
	if runtime.GOOS == "windows" {
		return "echo VERIFY_FAILED & exit /b 1"
	}
	return "echo VERIFY_FAILED; exit 1"
}

func succeedingVerifyCommand() string {
	if runtime.GOOS == "windows" {
		return "exit /b 0"
	}
	return "true"
}

func autoVerifyNotices(events []LoopEvent) []string {
	var notices []string
	for _, ev := range events {
		if ev.Kind == EventNotice && strings.Contains(ev.Text, "[auto-verify]") {
			notices = append(notices, ev.Text)
		}
	}
	return notices
}

func autoVerifyUserMessages(loop *AgentLoop) []string {
	var messages []string
	for _, msg := range loop.Session.History() {
		if msg.Role == "user" && strings.Contains(msg.Content, "[auto-verify]") {
			messages = append(messages, msg.Content)
		}
	}
	return messages
}

func TestAutoVerifyFailureNotifiesAndContinues(t *testing.T) {
	p := &verifyProvider{rounds: [][]provider.ToolCall{{
		{ID: "c1", Name: "fake_edit", Args: json.RawMessage(`{}`)},
	}}}
	reg := tools.NewRegistry()
	tool := &verifyFakeTool{name: "fake_edit"}
	reg.Register(tool)

	loop, events := newVerifyEngine(p, reg)
	loop.VerifyCommand = failingVerifyCommand()

	if err := loop.RunTurn(context.Background(), "go"); err != nil {
		t.Fatalf("RunTurn returned error: %v", err)
	}
	if tool.executions() != 1 {
		t.Fatalf("expected the fake tool to run once, ran %d times", tool.executions())
	}
	if p.callCount() < 2 {
		t.Fatalf("loop did not continue after verify failure: %d provider calls", p.callCount())
	}

	notices := autoVerifyNotices(*events)
	if len(notices) != 1 {
		t.Fatalf("expected exactly one auto-verify notice, got %d: %v", len(notices), notices)
	}
	if !strings.Contains(notices[0], "failed (exit 1)") {
		t.Fatalf("failure notice missing exit code: %q", notices[0])
	}
	if !strings.Contains(notices[0], "VERIFY_FAILED") {
		t.Fatalf("failure notice missing command output: %q", notices[0])
	}

	messages := autoVerifyUserMessages(loop)
	if len(messages) != 1 {
		t.Fatalf("expected one auto-verify user message, got %d: %v", len(messages), messages)
	}
	if !strings.Contains(messages[0], "[auto-verify] Command failed") || !strings.Contains(messages[0], "VERIFY_FAILED") {
		t.Fatalf("user message missing failure details: %q", messages[0])
	}

	sawInNextRound := false
	for _, msg := range p.lastHistory() {
		if msg.Role == "user" && strings.Contains(msg.Content, "[auto-verify] Command failed") {
			sawInNextRound = true
		}
	}
	if !sawInNextRound {
		t.Fatal("next provider round did not see the verify failure message")
	}
}

func TestAutoVerifySuccessNotifiesWithoutFailureMessage(t *testing.T) {
	p := &verifyProvider{rounds: [][]provider.ToolCall{{
		{ID: "c1", Name: "fake_edit", Args: json.RawMessage(`{}`)},
	}}}
	reg := tools.NewRegistry()
	reg.Register(&verifyFakeTool{name: "fake_edit"})

	loop, events := newVerifyEngine(p, reg)
	loop.VerifyCommand = succeedingVerifyCommand()

	if err := loop.RunTurn(context.Background(), "go"); err != nil {
		t.Fatalf("RunTurn returned error: %v", err)
	}

	notices := autoVerifyNotices(*events)
	if len(notices) != 1 || !strings.Contains(notices[0], "passed") {
		t.Fatalf("expected one success notice, got %v", notices)
	}
	if messages := autoVerifyUserMessages(loop); len(messages) != 0 {
		t.Fatalf("success must not add a failure message, got %v", messages)
	}
}

func TestAutoVerifySkipsReadOnlyOnlyRound(t *testing.T) {
	p := &verifyProvider{rounds: [][]provider.ToolCall{{
		{ID: "c1", Name: "fake_view", Args: json.RawMessage(`{}`)},
	}}}
	reg := tools.NewRegistry()
	reg.Register(&verifyFakeTool{name: "fake_view", readOnly: true})

	loop, events := newVerifyEngine(p, reg)
	loop.VerifyCommand = failingVerifyCommand()

	if err := loop.RunTurn(context.Background(), "go"); err != nil {
		t.Fatalf("RunTurn returned error: %v", err)
	}
	if notices := autoVerifyNotices(*events); len(notices) != 0 {
		t.Fatalf("read-only round ran verify: %v", notices)
	}
	if messages := autoVerifyUserMessages(loop); len(messages) != 0 {
		t.Fatalf("read-only round added verify output: %v", messages)
	}
}

func TestAutoVerifySkipsPlanTool(t *testing.T) {
	store := tools.NewPlanStore()
	p := &verifyProvider{rounds: [][]provider.ToolCall{{
		{ID: "c1", Name: "plan", Args: json.RawMessage(`{"items":[{"id":"1","text":"Step","status":"pending"}]}`)},
	}}}
	reg := tools.NewRegistry()
	reg.Register(&tools.PlanTool{Store: store})

	loop, events := newVerifyEngine(p, reg)
	loop.VerifyCommand = failingVerifyCommand()

	if err := loop.RunTurn(context.Background(), "go"); err != nil {
		t.Fatalf("RunTurn returned error: %v", err)
	}
	if len(store.Items()) != 1 {
		t.Fatal("plan tool did not execute")
	}
	if notices := autoVerifyNotices(*events); len(notices) != 0 {
		t.Fatalf("plan round ran verify: %v", notices)
	}
}

func TestAutoVerifyEmptyCommandNeverRuns(t *testing.T) {
	p := &verifyProvider{rounds: [][]provider.ToolCall{{
		{ID: "c1", Name: "fake_edit", Args: json.RawMessage(`{}`)},
	}}}
	reg := tools.NewRegistry()
	reg.Register(&verifyFakeTool{name: "fake_edit"})

	loop, events := newVerifyEngine(p, reg)
	loop.VerifyCommand = ""

	if err := loop.RunTurn(context.Background(), "go"); err != nil {
		t.Fatalf("RunTurn returned error: %v", err)
	}
	if notices := autoVerifyNotices(*events); len(notices) != 0 {
		t.Fatalf("empty verify command ran: %v", notices)
	}
	if messages := autoVerifyUserMessages(loop); len(messages) != 0 {
		t.Fatalf("empty verify command added messages: %v", messages)
	}
}

func TestAutoVerifyRunsOncePerRound(t *testing.T) {
	p := &verifyProvider{rounds: [][]provider.ToolCall{{
		{ID: "c1", Name: "fake_edit", Args: json.RawMessage(`{}`)},
		{ID: "c2", Name: "fake_write", Args: json.RawMessage(`{}`)},
	}}}
	reg := tools.NewRegistry()
	reg.Register(&verifyFakeTool{name: "fake_edit"})
	reg.Register(&verifyFakeTool{name: "fake_write"})

	loop, events := newVerifyEngine(p, reg)
	loop.VerifyCommand = succeedingVerifyCommand()

	if err := loop.RunTurn(context.Background(), "go"); err != nil {
		t.Fatalf("RunTurn returned error: %v", err)
	}
	if notices := autoVerifyNotices(*events); len(notices) != 1 {
		t.Fatalf("expected one verify run per round, got %d: %v", len(notices), notices)
	}
}

func TestAutoVerifyTimesOut(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("cmd.exe leaves the spawned child holding the output pipe; timeout kill semantics differ")
	}

	p := &verifyProvider{rounds: [][]provider.ToolCall{{
		{ID: "c1", Name: "fake_edit", Args: json.RawMessage(`{}`)},
	}}}
	reg := tools.NewRegistry()
	reg.Register(&verifyFakeTool{name: "fake_edit"})

	loop, events := newVerifyEngine(p, reg)
	loop.VerifyCommand = "exec sleep 10"
	loop.VerifyTimeout = 200 * time.Millisecond
	loop.VerifyRetryOnFailure = true

	start := time.Now()
	if err := loop.RunTurn(context.Background(), "go"); err != nil {
		t.Fatalf("RunTurn returned error: %v", err)
	}
	if elapsed := time.Since(start); elapsed > 5*time.Second {
		t.Fatalf("verify timeout did not kill the command: took %s", elapsed)
	}

	notices := autoVerifyNotices(*events)
	if len(notices) != 1 || !strings.Contains(notices[0], "timed out") {
		t.Fatalf("expected a timeout notice, got %v", notices)
	}
	messages := autoVerifyUserMessages(loop)
	if len(messages) != 1 || !strings.Contains(messages[0], "timed out") {
		t.Fatalf("expected a timeout user message, got %v", messages)
	}
	if evidence := observedVerification(t, *events); evidence.Status != VerifyTimedOut || len(evidence.Attempts) != 0 {
		t.Fatalf("initial timeout was retried: %+v", evidence)
	}
}

// TestAutoVerifyRetryPreservesEvidence checks the file, next model round,
// notice, and saved session independently of the command's own output.
func TestAutoVerifyRetryPreservesEvidence(t *testing.T) {
	for _, tc := range []struct {
		name     string
		retry    bool
		second   int
		want     VerificationStatus
		attempts int
	}{
		{"off by default", false, 0, VerifyFailed, 1},
		{"passes on retry", true, 0, VerifyPassedAfterRetry, 2},
		{"fails twice", true, 8, VerifyFailed, 2},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p := &verifyProvider{rounds: [][]provider.ToolCall{{
				{ID: "edit", Name: "fake_edit", Args: json.RawMessage(`{}`)},
			}}}
			reg := tools.NewRegistry()
			edit := &verifyFakeTool{name: "fake_edit"}
			if err := reg.Register(edit); err != nil {
				t.Fatal(err)
			}
			loop, events := newVerifyEngine(p, reg)
			loop.VerifyCommand = retryVerifyCommand(tc.second)
			loop.VerifyRetryOnFailure = tc.retry
			loop.WorkspaceRoot = t.TempDir()
			store, err := session.NewStore(filepath.Join(t.TempDir(), "verify.db"))
			if err != nil {
				t.Fatal(err)
			}
			defer store.Close()
			if _, err := store.CreateSessionWithWorkspace("verify-retry", "", "", "m", loop.WorkspaceRoot); err != nil {
				t.Fatal(err)
			}
			loop.Session = NewSessionWithStore("verify-retry", "", "m", store)
			dispatched := 0
			loop.workerMutationRecorder = func(intent tools.MutationIntent) (func(string) error, error) {
				if intent.Name == "verify_command" {
					dispatched++
					if dispatched == 2 {
						entries, err := store.JournalEntries(loop.Session.ID(), loop.WorkspaceRoot, "verification", "failed")
						if err != nil || len(entries) != 1 || !strings.Contains(string(entries[0].Payload), "initial failure") {
							return nil, fmt.Errorf("first result was not saved before retry: %+v (%v)", entries, err)
						}
					}
				}
				return loop.recordToolMutation(intent)
			}
			if err := loop.RunTurn(t.Context(), "edit"); err != nil {
				t.Fatal(err)
			}
			if edit.executions() != 1 {
				t.Fatalf("an edit was repeated: %d executions", edit.executions())
			}

			data, err := os.ReadFile(filepath.Join(loop.WorkspaceRoot, "verify-attempts"))
			if err != nil || len(strings.Fields(string(data))) != tc.attempts {
				t.Fatalf("command attempts = %q (%v), want %d", data, err, tc.attempts)
			}
			evidence := observedVerification(t, *events)
			if evidence.Status != tc.want {
				t.Fatalf("status = %q, want %q", evidence.Status, tc.want)
			}
			if tc.attempts == 1 {
				checkVerificationAttempt(t, evidence.ExitCode, evidence.Output, evidence.Diagnostics)
				if len(evidence.Attempts) != 0 {
					t.Fatalf("single attempt changed the JSON shape: %+v", evidence)
				}
			} else {
				if len(evidence.Attempts) != 2 || evidence.Attempts[0].Status != VerifyFailed {
					t.Fatalf("retry did not preserve the first failure: %+v", evidence)
				}
				first, second := evidence.Attempts[0], evidence.Attempts[1]
				checkVerificationAttempt(t, first.ExitCode, first.Output, first.Diagnostics)
				if second.ExitCode == nil || *second.ExitCode != tc.second || !strings.Contains(second.Output, "RETRY_OUTPUT") ||
					evidence.ExitCode == nil || *evidence.ExitCode != tc.second || evidence.DurationMS != first.DurationMS+second.DurationMS {
					t.Fatalf("unexpected retry evidence: %+v", evidence)
				}
			}
			notices := autoVerifyNotices(*events)
			if len(notices) != 1 || !strings.Contains(notices[0], "initial failure") {
				t.Fatalf("first failure is missing from the UI notice: %v", notices)
			}
			sawFailure := false
			for _, msg := range p.lastHistory() {
				if msg.Role == "user" && strings.Contains(msg.Content, "fixture.go:7:2: initial failure") {
					sawFailure = true
				}
			}
			if !sawFailure {
				t.Fatal("first failure is missing from the next provider round")
			}
			entries, err := store.JournalEntries(loop.Session.ID(), loop.WorkspaceRoot, "verification", "")
			if err != nil || len(entries) != 1 || entries[0].Status != string(tc.want) {
				t.Fatalf("verification journal: %+v, %v", entries, err)
			}
			wire, err := json.Marshal(evidence)
			if err != nil || string(entries[0].Payload) != string(wire) {
				t.Fatalf("journal evidence differs from the notice: %s versus %s (%v)", entries[0].Payload, wire, err)
			}
			operations, err := store.JournalEntries(loop.Session.ID(), loop.WorkspaceRoot, "tool", "completed")
			if err != nil {
				t.Fatal(err)
			}
			attempts := 0
			for _, entry := range operations {
				var intent tools.MutationIntent
				if err := json.Unmarshal(entry.Payload, &intent); err != nil {
					t.Fatal(err)
				}
				if intent.Name == "verify_command" {
					attempts++
				}
			}
			if attempts != tc.attempts {
				t.Fatalf("journaled command attempts = %d, want %d", attempts, tc.attempts)
			}
		})
	}
}

func retryVerifyCommand(secondExit int) string {
	if runtime.GOOS == "windows" {
		return fmt.Sprintf("if exist verify-attempts (echo second>>verify-attempts & echo RETRY_OUTPUT & exit /b %d) else (echo first>verify-attempts & echo fixture.go:7:2: initial failure & exit /b 7)", secondExit)
	}
	return fmt.Sprintf("if test -f verify-attempts; then echo second >>verify-attempts; echo RETRY_OUTPUT; exit %d; fi; echo first >verify-attempts; echo 'fixture.go:7:2: initial failure'; exit 7", secondExit)
}

func observedVerification(t *testing.T, events []LoopEvent) VerificationEvidence {
	t.Helper()
	var evidence *VerificationEvidence
	for _, event := range events {
		if event.Verification != nil {
			if evidence != nil {
				t.Fatal("multiple verification events")
			}
			evidence = event.Verification
		}
	}
	if evidence == nil {
		t.Fatal("verification evidence not published")
	}
	return *evidence
}

func checkVerificationAttempt(t *testing.T, code *int, output string, diagnostics []VerificationDiagnostic) {
	t.Helper()
	if code == nil || *code != 7 || !strings.Contains(output, "fixture.go:7:2: initial failure") ||
		len(diagnostics) != 1 || diagnostics[0].Line != 7 || diagnostics[0].Column != 2 {
		t.Fatalf("initial failure did not survive: code %v, output %q, diagnostics %+v", code, output, diagnostics)
	}
}

func TestAutoVerifyRetrySharesDeadline(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("requires a POSIX sleep fixture")
	}
	loop, events := newVerifyEngine(&verifyProvider{}, tools.NewRegistry())
	loop.WorkspaceRoot = t.TempDir()
	loop.VerifyCommand = "if test -f verify-attempts; then echo retry >>verify-attempts; exec sleep 1.8; fi; echo first >verify-attempts; sleep 0.8; exit 7"
	loop.VerifyRetryOnFailure = true
	loop.VerifyTimeout = 2 * time.Second
	loop.runAutoVerify(t.Context())
	evidence := observedVerification(t, *events)
	if evidence.Status != VerifyTimedOut || len(evidence.Attempts) != 2 ||
		evidence.Attempts[0].Status != VerifyFailed || evidence.Attempts[1].Status != VerifyTimedOut {
		t.Fatalf("attempts did not share the timeout: %+v", evidence)
	}
}

func TestAutoVerifyRetryRequiresSettledOutcome(t *testing.T) {
	loop, events := newVerifyEngine(&verifyProvider{}, tools.NewRegistry())
	loop.WorkspaceRoot = t.TempDir()
	loop.VerifyCommand = retryVerifyCommand(0)
	loop.VerifyRetryOnFailure = true
	intents := 0
	loop.workerMutationRecorder = func(tools.MutationIntent) (func(string) error, error) {
		intents++
		return func(string) error { return errors.New("fixture cannot settle the outcome") }, nil
	}
	loop.runAutoVerify(t.Context())
	if evidence := observedVerification(t, *events); evidence.Status != VerifyFailed || intents != 1 || len(evidence.Attempts) != 0 {
		t.Fatalf("command retried with an unsettled outcome: %+v, intents %d", evidence, intents)
	}
}

func TestCappedBufferBoundsOutput(t *testing.T) {
	b := &cappedBuffer{limit: 8}
	n, err := b.Write([]byte("1234567890"))
	if err != nil || n != 10 {
		t.Fatalf("Write returned (%d, %v), want (10, nil)", n, err)
	}
	if got := b.String(); got != "12345678" {
		t.Fatalf("buffer not capped: %q", got)
	}
	if !b.truncated {
		t.Fatal("expected truncation flag")
	}
}
