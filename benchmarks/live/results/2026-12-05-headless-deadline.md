# Perrin headless deadline replay with Qwen3.5-4B

December 5, 2026 · Single-model file editing

Perrin verified **3 of 6 tasks**, up from **0 of 6**. All three
duplicate-handler trials passed and finished in 104 seconds on average.
The cross-file fixture stayed at 0 of 3. A verified task requires both a
completed turn and a passing independent workspace check.
[Raw attempt records](2026-12-05-headless-deadline.jsonl) · [Baseline records](2026-12-05-qwen35-4b.jsonl)

| Measure | Perrin baseline | Deadline replay |
| --- | ---: | ---: |
| Verified duplicate-handler tasks | 0/3 | 3/3 |
| Verified cross-file tasks | 0/3 | 0/3 |
| Verified overall | 0/6 | 3/6 |
| Workspaces that passed independent checks | 2/6 | 3/6 |
| Completed headless turns | 0/6 | 4/6 |
| Timeouts | 6 | 2 |
| Median wall time | 180.1 s | 127.5 s |
| Model requests | 19 | 25 |

| Schedule position | Fixture | Baseline | Replay | Replay wall time |
| ---: | --- | --- | --- | ---: |
| 4 | Cross-file regression | Timeout | Timeout | 178.051 s |
| 9 | Cross-file regression | Timeout | Timeout | 178.052 s |
| 11 | Cross-file regression | Timeout | Incorrect | 150.595 s |
| 13 | Duplicate handler | Timeout, workspace passed | Verified | 103.583 s |
| 15 | Duplicate handler | Timeout | Verified | 104.462 s |
| 18 | Duplicate handler | Timeout, workspace passed | Verified | 104.345 s |

Both timed-out replay turns emitted `turn_done` with `timed_out` before the
external watchdog. The third cross-file trial returned a final response
after editing two files. The held-out Go checks rejected its workspace.
The three duplicate-handler trials completed in four requests each and
passed the file-scope, held-out Go, and Git checks. Perrin's automatic
verification was skipped in this track. The benchmark ran its checks
independently after the process exited. [Driver and verifier](../run.py)

This replay measures stable tool schema ordering and the deadline behavior
together. The duplicate-handler trials finished before the time reserved
for the bounded final request. The cross-file trial at position 11 used
the reserved time to return a summary. The replay used one local model
and six attempts.

## Reproduce the replay

Build Perrin at `1e0e17d311900be7b1e40dfd191e5e20d9b8d844` and record that
revision in the binary. Follow the 4B comparison setup and run llama.cpp
with the same Qwen3.5-4B Q4_K_M artifact, three CPU threads, reasoning off,
and a 16,384-token context. The driver ran only Perrin's entries from the
original schedule. The fixture manifest, starting commits, sampler seeds,
six-request cap, 2,048 generated-token budget, 768-token per-request cap,
and 180-second external limit matched the baseline. Perrin had a 178-second
internal deadline. Its final request used a 96-token cap within the shared
limits. [Setup](../README.md) · [4B baseline](2026-12-05-qwen35-4b.md) · [Fixtures](../fixtures.json)

```sh
python3 benchmarks/live/run.py \
  --only-harness perrin --perrin-turn-timeout 178s \
  --perrin "$BENCH_TOOL_DIR/perrin" --perrin-revision 1e0e17d311900be7b1e40dfd191e5e20d9b8d844 \
  --model-id Qwen3.5-4B-Q4_K_M \
  --model-sha256 00fe7986ff5f6b463e62455821146049db6f9313603938a70800d1fb69ef11a4 \
  --runtime-version 'llama.cpp b12973 (59b716523)' \
  --attempts 3 --schedule-seed 1729 --work "$BENCH_TOOL_DIR/work" \
  --logs "$BENCH_TOOL_DIR/deadline-logs" --output "$BENCH_TOOL_DIR/deadline-attempts.jsonl"
```
