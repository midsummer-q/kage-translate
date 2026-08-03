# Final Fix A Report

Base: `c5d4cc4eee9635a31823b0de68570762003f501a`

## RED evidence

Before implementation, the focused command

```powershell
go test ./diagnostics ./translate -run 'TestStoreWritesPublicAndInternalDiagnosticsWithoutSecrets|TestFindContentRootsRejects(LinkDominatedSemanticRootForProseFallback|EmptyProfileRuleForProseFallback)' -count=1
```

failed as intended: `Store` returned an absolute `PublicReportPath`, the
link-dominated `main` candidate was accepted, and an empty profile `article`
candidate was accepted. The first sandboxed invocation could not open the
default Go build cache; all following commands used a worktree-local
`GOCACHE`.

## GREEN evidence

The above diagnostics/translate regression command passed after the fixes.

```text
go test ./diagnostics ./translate ./siteflow ./cli -count=1
ok github.com/tamnd/kage/diagnostics
ok github.com/tamnd/kage/translate
ok github.com/tamnd/kage/siteflow
ok github.com/tamnd/kage/cli
```

Focused recovery/progress/workflow tests passed:

```text
go test ./translate ./siteflow -run 'TestRun(RetriesDeepSeekShapedFormatErrorBeforeSplitting|SerializesConcurrentWorkerProgress|FallsBackAfterProtectedMarkerProviderErrorRetries|RetryFailedWithoutPriorReportStopsBeforeProviderWork)|TestWorkflowSummaryUsesGeneratedRunIDAndOverrideNames' -count=1
ok github.com/tamnd/kage/translate
ok github.com/tamnd/kage/siteflow
```

Fresh and corrupt `--retry-failed` report tests passed with zero provider
calls. Required short verification passed:

```text
go test -short ./diagnostics ./translate ./siteflow ./cli -count=1
ok github.com/tamnd/kage/diagnostics
ok github.com/tamnd/kage/translate
ok github.com/tamnd/kage/siteflow
ok github.com/tamnd/kage/cli
```

## Changes

- Model response-validation failures retry the same batch up to three total
  attempts before splitting; a singleton protected-marker provider error then
  uses the existing real text-node fallback, while other singleton format
  errors stop boundedly.
- Public diagnostic references are `reports/errors/...`; write paths and
  internal diagnostic paths remain private. Workflow summaries no longer
  expose `OutDir`, retain safe public failure references, include a generated
  validated run ID, and list sorted override names only.
- Empty and link-dominated semantic/profile roots are rejected with aggregate
  candidate evidence. Semantic/profile roots require non-empty visible text;
  the stricter 80-rune threshold remains for heuristic roots to preserve
  existing author-labelled short-content compatibility.
- All translation callbacks pass through one serialized dispatcher. Terminal
  diagnostics display bounded sanitized detail, structural preview metadata,
  safe attempt outcomes, impact, and advice.

## Concern

`go test -race ./translate -run TestRunSerializesConcurrentWorkerProgress`
could not start in this Windows Go environment because the supplied toolchain
reported `-race requires cgo; enable cgo by setting CGO_ENABLED=1`. The
concurrency regression test is included and passes normally; no race-pass
claim is made.

## Final verification after callback-route preservation

After preserving the pre-existing split between worker `Config.Progress` and
coordinator `emit` callbacks while serializing their delivery, both required
four-package commands passed again:

```text
go test ./diagnostics ./translate ./siteflow ./cli -count=1
ok github.com/tamnd/kage/diagnostics
ok github.com/tamnd/kage/translate
ok github.com/tamnd/kage/siteflow
ok github.com/tamnd/kage/cli

go test -short ./diagnostics ./translate ./siteflow ./cli -count=1
ok github.com/tamnd/kage/diagnostics
ok github.com/tamnd/kage/translate
ok github.com/tamnd/kage/siteflow
ok github.com/tamnd/kage/cli
```
