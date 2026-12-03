// Package eval is a deterministic, network-free evaluation harness for the
// agent loop. Tests script the provider, so tool dispatch, truncation,
// approval gating, compaction, and workspace-scoped resume can be checked with
// `go test ./internal/eval` without credentials or a network. The repository
// also runs the tool, worker, and headless fixtures with `make eval`.
package eval
