# Harness correctness benchmarks

The CI workflow runs the scripted `internal/eval` suite through `go test ./...`. The worker integration tests exercise dirty-worktree isolation, conflicting patches, combined verification, and interrupted mutations. The duplicate-handler benchmark checks the bytes on disk independently of the tool's success report.

Run the same fixture against the baseline and the candidate with Go 1.26.11:

```sh
go test ./internal/tools -run '^$' -bench '^BenchmarkDuplicateHandlerTarget$' -benchtime=10x -count=5
```

| Revision | Verified edits | Median time per attempt |
| --- | ---: | ---: |
| `9ab9edf` with the benchmark fixture | 0 / 50 | 0.337 ms |
| Unique-target implementation | 50 / 50 | 0.759 ms |

These runs used Linux amd64 on an AMD EPYC 9V74. Each attempt asks for the ambiguous edit first and offers the precise retry if the tool rejects it. The check requires the first handler to stay unchanged and the second handler to match the expected result.

For a separate live-model run, pin Perrin, Pi, and OMP revisions, then record the fixture revision, model, prompt, budget, timeout, settings, and extensions. Record verified successes out of attempts, median wall time, human interventions, and total spend divided by verified successes. Track unsupported scenarios and single-model versus mixed-model runs in separate rows. Use the scripted fixture outcomes for CI. Live comparison results require provider access and installed releases of the three harnesses.
