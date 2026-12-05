# Harness correctness benchmarks

Run the deterministic suite from the repository root with Go and Git installed.

```sh
make eval
```

The equivalent Go commands are in the Makefile. No model credentials are needed. The fixtures use temporary workspaces and scripted providers or direct tool inputs. CI also runs the fixtures through `go test ./...`.

## Deterministic fixture manifest

Pin the checkout containing the fixtures to reproduce their inputs. Each fixture defines its initial repository state, requests, and independent checks alongside the test.

| Scenario | Fixture | Independent check |
| --- | --- | --- |
| Ambiguous edit and stale approval | `internal/tools:TestUniquePatchTargets`, `TestUniquePatchRetryAndFreshPreview` | Ambiguous inputs and stale previews preserve the file. A precise retry changes only the second handler. |
| Disjoint workers editing a dirty file | `internal/agent:TestWorkerPatchesDisjointEditsInSameFile` | Check both acceptance orders, exact file contents after each decision, unrelated dirty files, and Git index entries. |
| Worker patch conflicts and stale approval | `internal/agent:TestWorkerPatchConflictRemainsReviewable`, `TestWorkerApprovalRejectsChangesAfterEffectivePreview` | Check that text overlaps and concurrent binary changes leave every file intact. Edit the parent during the prompt and require a fresh approval. |
| Interrupted worker lifecycle | `internal/agent:TestWorkerLifecycleSurvivesProcessExit`, `TestWorkerLifecycleReadsLegacyRows` | Exit during generation, after a checkout write, and at review. Reopen to view identities and history. Resume an interrupted write against fresh parent bytes, check that the old checkout and index are preserved, and verify that approving a patch twice records one apply. Open worker rows from earlier releases. |
| Interrupted worker apply | `internal/agent:TestWorkerApplyRecoversPartialEffectivePatch` | Exit after the first write, then check rollback to the effective parent bytes, preservation of the index, and a successful approved retry. Diverged files require manual review. |
| Interrupted mutation | `internal/agent:TestRunJournalReopensAfterProcessExit` | Reopen the journal after process exit and check disk contents and retry eligibility. |
| Partial multi-file write | `internal/agent:TestWorkerPatchRollsBackAfterWriteFailure` | Inject a failure on the second file and check that both files have their original bytes. |
| Individually passing changes that fail together | `internal/agent:TestIsolatedWorkersUseDirtyBaselineAndCombinedVerification` | Each worker verifies in isolation. The combined result fails compilation and reports the source location. The parent index is preserved. |
| Session fork and approval scope | `internal/session:TestForkSessionCopiesOnlySelectedConversation`, `TestForkSessionUsesReplayWindowAtSelectedReply`, `cmd/perrin:TestHeadlessSessionForkUsesSeparateApprovals` | Fork before and after compaction, verify source and child diverge independently, and exercise parent and child approval scopes through headless mode. |
| Structured worker results | `internal/agent:TestWorkerResultContractValidation`, `TestWorkerInvalidStructuredResultPreservesPatch`, `cmd/perrin:TestHeadlessWorkerStructuredResults` | Verify parsed results, typed failures, ordered outcomes in a mixed batch, and patch review after a failed report. |
| Restricted worker execution | `internal/tools:TestRestrictedWorkspaceRunnerIsolation`, `TestRestrictedWorkspaceRunnerCancelsDescendants`, `internal/agent:TestRestrictedWorkerShellAndVerification` | Check workspace writes, separation from the host environment and network namespace, and descendant cleanup. Verify worker and combined parent commands use the same policy. |
| Live worker controls | `cmd/perrin:TestHeadlessLiveWorkerControls` | Steer one live worker, reject a stale attempt ID, and cancel a sibling after an isolated write. Check the parent turn, preserved patch, and durable control records. |
| Flaky verification recovery | `internal/agent:TestAutoVerifyRetryPreservesEvidence`, `TestAutoVerifyRetrySharesDeadline`, `cmd/perrin:TestHeadlessWorkerPatchReviewAndApply` | Check the number of edits and command executions, original failure in the next provider turn, both journaled outcomes, the shared timeout, and structured worker and parent evidence. |
| Cross-file Go symbol rename | `internal/agent:TestGoSemanticWorkflow`, `TestGoSemanticWithGopls` | Verify exact file bytes, workspace locations, stale approval rejection, journal entries, and index preservation. The gopls variant runs when the server is on PATH. |
| Review and approval from a client | `cmd/perrin:TestHeadlessWorkerPatchReviewAndApply` | The client receives a diff, a denied approval preserves the file, and an allowed approval writes the expected bytes. |

The same-file fixture measured **0 of 2 verified completions** before three-way merging, with no observed integrity failures. The second approval was rejected in both orders at `01b9c2dcd4e4477a451b49d44d5f8eef85045d81`. The fixture now requires **2 of 2 verified completions** and checks that the second approval shows the diff against the current parent.

## Duplicate-handler benchmark

Run the same fixture against the baseline and the candidate with Go 1.26.11.

```sh
go test ./internal/tools -run '^$' -bench '^BenchmarkDuplicateHandlerTarget$' -benchtime=10x -count=5
```

| Revision | Verified edits | Median time per attempt |
| --- | ---: | ---: |
| `9ab9edf` with the benchmark fixture | 0 / 50 | 0.337 ms |
| Unique-target implementation | 50 / 50 | 0.759 ms |

These runs used Linux amd64 on an AMD EPYC 9V74. Each attempt asks for the ambiguous edit first and offers the precise retry if the tool rejects it. The check requires the first handler to stay unchanged and the second handler to match the expected result.

## Live comparison report

See the [single-model editing baseline](../benchmarks/live/results/2026-12-04.md) and [reproduction commands](../benchmarks/live/README.md). The [Perrin deny-list replay](../benchmarks/live/results/2026-12-05-policy-filter.md) repeats the six Perrin trials with policy-denied tool definitions filtered. The [Qwen3.5-4B comparison](../benchmarks/live/results/2026-12-05-qwen35-4b.md) repeats the full 18-attempt schedule on the larger local model. Use the same fixture commit, starting state, prompt, model version, reasoning settings, and budgets wherever supported. Pin the installed version and Git revision of each harness. Record the tools, permissions, and extensions for each track. Randomize run order, start from a fresh workspace each time, and fix the provider-outage retry rule before running.

The [Perrin headless deadline replay](../benchmarks/live/results/2026-12-05-headless-deadline.md) repeats the six Perrin trials from the 4B comparison with an internal turn deadline and stable tool schema ordering.

The [Perrin plan-cache replay](../benchmarks/live/results/2026-12-05-plan-cache.md) measures prompt evaluation after plan updates and repeats those six trials under the same limits.

The [Go edit diagnostics replay](../benchmarks/live/results/2026-12-05-go-edit-diagnostics.md) repeats the six trials with Perrin's opt-in Go check and records the errors sent back to the model after edits.

The [focused headless editing replay](../benchmarks/live/results/2026-12-05-focused-edits.md) measures file context and explicit edit requirements against the same six trials.

Record one row per attempt. Keep the fixture manifest and exact prompts with the report.

| Field | Record |
| --- | --- |
| Identity | Harness version and commit, fixture ID and commit, track, attempt number, and execution order |
| Inputs | Provider and model, configuration, workspace state, tool permissions, timeout, and token budget |
| Result | `verified`, `incorrect`, `integrity_failure`, `approval_blocked`, `tool_error`, `timeout`, `unsupported`, or `provider_error` |
| Evidence | Independent file, index, build, test, or session checks, plus the reason for failure when applicable |
| Resources | Wall time, human interventions, provider-reported token counts, cost, and pricing date |

Summarize verified completions out of planned attempts per harness, track, and workload. Keep unsupported tasks in the denominator and disclose provider outages and retries separately. Report median wall time, integrity failures, human interventions, and total spend divided by verified completions. Include spend on failed attempts. Mark cost per verified completion as unavailable when there are zero verified completions or pricing data is missing. Keep single-model and mixed-model results separate.
