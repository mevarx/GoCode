.PHONY: build test lint eval install clean

BINARY=perrin
PKG=./cmd/perrin/

build:
	go build -o bin/$(BINARY) $(PKG)

test:
	@if command -v gcc >/dev/null 2>&1 && [ "$$(go env CGO_ENABLED)" = "1" ]; then \
		go test ./... -race -coverprofile=coverage.out; \
	else \
		echo "note: -race is unavailable (requires cgo and gcc); running tests without the race detector"; \
		go test ./... -coverprofile=coverage.out; \
	fi

lint:
	go vet ./...
	gofmt -l .

eval:
	go test ./internal/eval -count=1
	go test ./internal/tools -run '^(TestUniquePatchTargets|TestUniquePatchRetryAndFreshPreview|TestWorkspaceRunnerSelection|TestRestrictedWorkspaceRunnerIsolation|TestRestrictedWorkspaceRunnerCancelsDescendants)$$' -count=1
	go test ./internal/agent -run '^(TestAutoVerifyRetryPreservesEvidence|TestAutoVerifyRetrySharesDeadline|TestAutoVerifyRetryRequiresSettledOutcome|TestGoSemanticWorkflow|TestGoRenameRejectsInvalidWorkspaceEdits|TestSemanticPositions|TestRestrictedWorkerShellAndVerification|TestWorkerResultContractValidation|TestWorkerResultSchemaReferencesAreOffline|TestWorkerResultSchemaPreservesTranscriptRedaction|TestWorkerInvalidStructuredResultPreservesPatch|TestWorkerLifecycleSurvivesProcessExit|TestWorkerLifecycleReadsLegacyRows|TestWorkerPatchesDisjointEditsInSameFile|TestWorkerApprovalRejectsChangesAfterEffectivePreview|TestWorkerPatchConflictRemainsReviewable|TestWorkerApplyRecoversPartialEffectivePatch|TestRunJournalReopensAfterProcessExit|TestIsolatedWorkersUseDirtyBaselineAndCombinedVerification|TestWorkerPatchRollsBackAfterWriteFailure)$$' -count=1
	go test ./internal/session -run '^TestForkSession' -count=1
	go test ./cmd/perrin -run '^(TestHeadlessSessionForkUsesSeparateApprovals|TestHeadlessWorkerStructuredResults|TestHeadlessWorkerPatchReviewAndApply|TestHeadlessLiveWorkerControls)$$' -count=1

install:
	go install $(PKG)

clean:
	rm -rf bin/ dist/ coverage.out
