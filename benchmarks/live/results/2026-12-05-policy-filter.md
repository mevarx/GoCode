# Perrin deny-list benchmark replay

December 5, 2026 · Single-model file editing

Perrin sent the model a filtered tool list at commit
`a63f8a6846a3812af887af658e108e59d5fd5d48`. The replay used Perrin's same six
trials from the earlier comparison, with the same fixtures, prompts, model
weights, sampling seeds, relative order, and request, token, and time limits.
[December 4 baseline](2026-12-04.md)

| Metric | Baseline | Filtered tool list |
| --- | ---: | ---: |
| Verified duplicate-handler edits | 0/3 | 0/3 |
| Verified cross-file edits | 0/3 | 0/3 |
| Policy-denied tool results | 8 | 0 |
| Wall-clock timeouts | 4 | 0 |
| Request-limit failures | 0 | 4 |
| Incorrect outcomes | 2 | 2 |
| Median wall time | 180.0 s | 119.2 s |
| Model requests | 29 | 36 |

The eight denied results in the baseline were `go_symbol` calls. Four replay
trials reached the model request limit. The other two finished and failed
the independent checks. The replay had zero integrity failures and zero
human interventions. [Raw replay records](2026-12-05-policy-filter.jsonl)

The table compares these individual runs on one local model. Denied call
counts come from the headless tool-result events. The headless regression
test separately checks that an explicitly denied definition is absent from
outbound model requests and that a provider-supplied call to it is rejected.

## Reproduce the replay

Use the original llama.cpp setup and build Perrin with
`BENCH_PERRIN_REV=a63f8a6846a3812af887af658e108e59d5fd5d48`.
Select Perrin from the original seeded schedule with `--only-harness perrin`.
This keeps its original trial numbers.
[Setup and model weights](../README.md)

```sh
python3 benchmarks/live/run.py \
  --only-harness perrin \
  --perrin "$BENCH_TOOL_DIR/perrin" \
  --perrin-revision a63f8a6846a3812af887af658e108e59d5fd5d48 \
  --model-id Qwen3-1.7B-Q4_K_M \
  --model-sha256 b139949c5bd74937ad8ed8c8cf3d9ffb1e99c866c823204dc42c0d91fa181897 \
  --runtime-version 'llama.cpp b12973 (59b716523)' \
  --attempts 3 --schedule-seed 1729 --work "$BENCH_TOOL_DIR/work" \
  --logs "$BENCH_TOOL_DIR/policy-logs" --output "$BENCH_TOOL_DIR/policy-attempts.jsonl"
```
