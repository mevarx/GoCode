# Perrin focused headless editing replay

December 5, 2026 · Qwen3.5-4B single-model file editing

Focused mode gave the model only file tools. Perrin loaded the Go files
named in each task and searched their directories for local helpers before
the first model request. The final iteration also checked the changes to
each named edit target and the required Go call. The benchmark driver took
these requirements from the task text. The independent verifier ran after
Perrin exited. [Previous diagnostic replay](2026-12-05-go-edit-diagnostics.md)

| Measure | Go diagnostics baseline | Focused context | Focus and edit requirements |
| --- | ---: | ---: | ---: |
| Verified cross-file tasks | 0/3 | 1/3 | 3/3 |
| Verified duplicate-handler tasks | 3/3 | 3/3 | 3/3 |
| Verified overall | 3/6 | 4/6 | 6/6 |
| Model requests | 26 | 21 | 19 |
| Median wall time | 144.2 s | 108.2 s | 119.3 s |

Every final trial emitted `completed`, passed the Go diagnostic check, and
passed the independent tests, file-scope checks, and Git checks. The
duplicate-handler attempts finished in 77.7 to 85.1 seconds. Two cross-file
attempts repaired missing imports after receiving diagnostics and passed
their second Go check. [Final raw attempt records](2026-12-05-focused-edits.jsonl) ·
[Context-only raw attempt records](2026-12-05-focused-context.jsonl)

## Cross-file trials

| Schedule position | Context-only outcome | With edit requirements | Final wall time |
| ---: | --- | --- | ---: |
| 4 | Verified | Verified | 157.650 s |
| 9 | Left one caller unchanged | Verified | 153.481 s |
| 11 | Reimplemented the required helper | Verified | 168.725 s |

All three final cross-file edits preserved capitalization in the display
caller and used the shared normalization function in the routing caller.
Both seeds that missed a requirement in the context-only replay passed the
independent checks in the final replay.

## Reproduce the final replay

Build Perrin at `9db828e91129c3f0e66907dc5215a86af32e5e69` with Go 1.26.11
and put `gopls v0.24.0` on `PATH`. Use the same llama.cpp server setup and
weights as the previous replay. The fixture commits, prompts, sampler seeds,
six-request and 2,048-generated-token budgets, and 180-second outer limit
matched. Perrin used a 178-second turn deadline. Context reads and Go checks
used time from the same wall-clock budget.
[Prior server setup](2026-12-05-go-edit-diagnostics.md) · [Fixture manifest](../fixtures.json)

Use revision `7db518ce974dc60b02a7ea2550e2a7491d368721` for the context-only
iteration. Run its copy of the driver with the same options.

```sh
BENCH_PERRIN_REV=9db828e91129c3f0e66907dc5215a86af32e5e69
go build -ldflags "-X main.commit=$BENCH_PERRIN_REV" -o "$BENCH_TOOL_DIR/perrin" ./cmd/perrin
python3 benchmarks/live/run.py \
  --only-harness perrin --perrin-turn-timeout 178s \
  --perrin-go-edit-diagnostics --perrin-focused-edits \
  --perrin "$BENCH_TOOL_DIR/perrin" --perrin-revision "$BENCH_PERRIN_REV" \
  --model-id Qwen3.5-4B-Q4_K_M \
  --model-sha256 00fe7986ff5f6b463e62455821146049db6f9313603938a70800d1fb69ef11a4 \
  --runtime-version 'llama.cpp b12973 (59b716523)' \
  --attempts 3 --schedule-seed 1729 --work "$BENCH_TOOL_DIR/work" \
  --logs "$BENCH_TOOL_DIR/focused-edit-logs" --output "$BENCH_TOOL_DIR/focused-edit-attempts.jsonl"
```
