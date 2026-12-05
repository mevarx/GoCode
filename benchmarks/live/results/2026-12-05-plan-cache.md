# Perrin plan updates and prompt caching

December 5, 2026 · Qwen3.5-4B single-model file editing

Perrin now delivers the latest checklist in the `plan` tool result and
refreshes the system prompt at the end of the turn. On two matched trials,
llama.cpp evaluated about 89% fewer prompt tokens on the request after the
first plan update. [Headless deadline baseline](2026-12-05-headless-deadline.md)

| Cross-file trial | Tokens evaluated before | Tokens evaluated after | Prompt evaluation before | Prompt evaluation after |
| --- | ---: | ---: | ---: | ---: |
| Schedule position 4 | 870 | 92 | 26.91 s | 3.29 s |
| Schedule position 9 | 873 | 97 | 27.81 s | 3.73 s |

These are the tokens evaluated by llama.cpp after prefix reuse, taken from
the server's `prompt eval time` entries for the second request. The first
request in each of these trials wrote a plan. Position 11 opened with file
reads, so it has no matching plan update.

## Verified tasks

| Measure | Headless deadline baseline | Plan-cache replay |
| --- | ---: | ---: |
| Verified duplicate-handler tasks | 3/3 | 3/3 |
| Verified cross-file tasks | 0/3 | 0/3 |
| Verified overall | 3/6 | 3/6 |
| Model requests | 25 | 29 |
| Median wall time | 127.5 s | 130.1 s |

Two cross-file attempts exhausted the six-request budget after spending
several rounds on planning and reads. The remaining attempt read the
helper, then finished with an incomplete patch. It left one caller unchanged
and introduced a `strings` reference without its import in the other caller.
The duplicate-handler tasks all passed the exact-byte, held-out Go, and Git
checks. [Six raw attempt records](2026-12-05-plan-cache.jsonl)

A separate guidance-only experiment failed to correct the cross-file edits.
Its live duplicate-handler checks returned errors after the expected bytes
had been written. Reapplying the recorded patches to fresh fixtures passed
the independent verifier for all three. The table above uses the completed
plan-cache replay. Its last duplicate-handler trial was restarted after the
Cloud workspace disconnected, using the same fixture, seed, and limits.

## Reproduce the replay

Follow the headless deadline setup. The two candidates kept the fixture
manifest, original schedule and sampler seeds, model weights, llama.cpp
build, allowed tools, and independent verifier. Each attempt had a
178-second Perrin deadline, a 180-second process limit, a six-request limit,
and a total budget of 2,048 generated tokens. The regular per-request cap
was 768 tokens and the bounded final request cap was 96.
[Deadline setup](2026-12-05-headless-deadline.md) · [Fixture manifest](../fixtures.json)

Build the chosen revision into `$BENCH_TOOL_DIR/perrin` and embed its commit
with `-ldflags "-X main.commit=$BENCH_PERRIN_REV"`. Use
`7d7c8a102a3e6d21bf7410691d9fc4d396fbf101` for the plan-cache change and
`51fb34bffda12b40bb3d949a1d681ec116f505e5` for the guidance experiment.
Capture llama.cpp's server log to compare `prompt eval time` and the number
of tokens evaluated. The driver records total prompt tokens, which include
the cached prefix.

```sh
python3 benchmarks/live/run.py \
  --only-harness perrin --perrin-turn-timeout 178s \
  --perrin "$BENCH_TOOL_DIR/perrin" --perrin-revision "$BENCH_PERRIN_REV" \
  --model-id Qwen3.5-4B-Q4_K_M \
  --model-sha256 00fe7986ff5f6b463e62455821146049db6f9313603938a70800d1fb69ef11a4 \
  --runtime-version 'llama.cpp b12973 (59b716523)' \
  --attempts 3 --schedule-seed 1729 --work "$BENCH_TOOL_DIR/work" \
  --logs "$BENCH_TOOL_DIR/plan-cache-logs" --output "$BENCH_TOOL_DIR/plan-cache-attempts.jsonl"
```
