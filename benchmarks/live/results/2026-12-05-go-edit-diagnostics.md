# Perrin Go edit diagnostics replay

December 5, 2026 · Qwen3.5-4B single-model file editing

This replay enabled Perrin's `go_edit_diagnostics` setting. After an
approved Go edit, Perrin ran `gopls check` against a snapshot and sent any
errors to the model, using time from the same 180-second outer limit.
[Previous replay](2026-12-05-plan-cache.md)

| Measure | Plan-cache baseline | Diagnostics replay |
| --- | ---: | ---: |
| Verified duplicate-handler tasks | 3/3 | 3/3 |
| Verified cross-file tasks | 0/3 | 0/3 |
| Verified overall | 3/6 | 3/6 |
| Model requests | 29 | 26 |
| Median wall time | 130.1 s | 144.2 s |

The three duplicate-handler attempts passed the Go edit check and the
independent exact-byte, held-out Go, and Git checks. They finished in
100 to 110 seconds. The added Go checks took 74 to 148 milliseconds.
[Six raw attempt records](2026-12-05-go-edit-diagnostics.jsonl)

## Cross-file results

| Schedule position | Previous outcome | Diagnostics replay | Go check |
| ---: | --- | --- | --- |
| 4 | Request limit | Timeout | No Go edits reached the check |
| 9 | Request limit | Timeout | `undefined: strings` in both edited files, 1.09 s |
| 11 | Incorrect patch | Timeout | `undefined: strings` in both edited files, 1.20 s |

The edited trials received the compiler diagnostics and opened both files
in a follow-up request. Both reached the deadline with the errors still
present. An independent verifier scored all three cross-file attempts as
unverified. A scripted regression test separately verifies that the
harness can apply an import repair after its usual summary cutoff and
report a clean check within the hard deadline.

## Reproduce the replay

Build Perrin at `0fc7bc4740c7a531b1da409388e0cfa877a99b16`. Install
`gopls v0.24.0` and put it and the Go toolchain on `PATH`. Use the model
and server setup from the plan-cache report. The replay kept the schedule,
fixtures, sampler seeds, tool permissions, and independent verifier.
Each attempt had a 178-second Perrin deadline, a 180-second process limit,
and a six-request, 2,048-generated-token budget. The diagnostics ran only
after real Go file edits and used time from the same wall-clock budget.
[Plan-cache setup](2026-12-05-plan-cache.md) · [Fixture manifest](../fixtures.json)

```sh
BENCH_PERRIN_REV=0fc7bc4740c7a531b1da409388e0cfa877a99b16
go build -ldflags "-X main.commit=$BENCH_PERRIN_REV" -o "$BENCH_TOOL_DIR/perrin" ./cmd/perrin
python3 benchmarks/live/run.py \
  --only-harness perrin --perrin-turn-timeout 178s --perrin-go-edit-diagnostics \
  --perrin "$BENCH_TOOL_DIR/perrin" --perrin-revision "$BENCH_PERRIN_REV" \
  --model-id Qwen3.5-4B-Q4_K_M \
  --model-sha256 00fe7986ff5f6b463e62455821146049db6f9313603938a70800d1fb69ef11a4 \
  --runtime-version 'llama.cpp b12973 (59b716523)' \
  --attempts 3 --schedule-seed 1729 --work "$BENCH_TOOL_DIR/work" \
  --logs "$BENCH_TOOL_DIR/go-diagnostics-logs" --output "$BENCH_TOOL_DIR/go-diagnostics-attempts.jsonl"
```
