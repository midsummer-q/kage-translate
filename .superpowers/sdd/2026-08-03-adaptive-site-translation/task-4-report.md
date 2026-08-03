# Task 4 Report: HTTP-first Adaptive Capture and Structured Crawl Failures

## Implemented

- Added bounded (16 MiB) HTTP page capture with HTML/XHTML-only acceptance,
  redirected final-URL retention, retry policy, `Retry-After`, cancellation,
  and dynamic-shell classification.
- Added `PageMode`, `PageRenderer`, capture events, injected HTTP/renderer
  dependencies, diagnostics sink/run metadata, and structured crawl failure
  details.
- Preserved browser capture as `clone.DefaultConfig()` and the `kage clone`
  command default. Auto mode uses the HTTP result only for usable static pages;
  it emits decisions and invokes the renderer only for dynamic shells,
  recoverable HTTP exhaustion, or static validation failures.
- Added crawl-delay waiting events and CLI display of waiting/capture decisions.
- Added deterministic `httptest.Server` and fake-renderer coverage; no new test
  depends on live network access.

## Tests and outputs

1. `& C:\Users\17761\Desktop\learncpp\.tools\go1.26.5\go\bin\go.exe test ./clone ./cli -run 'Test(Clone|FetchPage|CrawlDelay)' -v`
   - PASS: `github.com/tamnd/kage/clone` (11.757s)
   - PASS: `github.com/tamnd/kage/cli` (3.073s; no matching CLI tests)
   - Covered HTTP static/dynamic/missing-body classification, redirect URL,
     non-HTML rejection, 500 and 429 retry plus `Retry-After`, timeout retry,
     401 no-retry, cancellation, fake-renderer fallback, existing browser clone
     paths, and long crawl-delay events.

2. `& C:\Users\17761\Desktop\learncpp\.tools\go1.26.5\go\bin\go.exe test -race ./clone`
   - BLOCKED before compilation: `go: -race requires cgo; enable cgo by setting CGO_ENABLED=1`.
   - Retried with `CGO_ENABLED=1`; blocked by missing C compiler:
     `cgo: C compiler "gcc" not found: exec: "gcc": executable file not found in %PATH%`.

3. `& C:\Users\17761\Desktop\learncpp\.tools\go1.26.5\go\bin\go.exe test -short ./...`
   - All packages including `clone` and `cli` passed.
   - Overall suite remains FAIL due to the known unrelated Windows baseline:
     `github.com/tamnd/kage/pack.TestBuildAppDir: AppRun is not executable`.

## Concerns

- Race verification requires a Windows CGO toolchain (for example, `gcc`) that
  is not installed in this environment.
- The brief's exact file allowlist does not include `cli/clone_test.go`; the
  command explicitly pins `PageModeBrowser`, and `clone` tests assert
  `DefaultConfig()` uses browser capture, but no separate CLI-package config
  test was added outside that allowlist.

## Fix round 1

- Static classification now treats an image-only (and other media-only) body as
  usable static HTML. Dynamic fallback is limited to structurally empty bodies,
  or a short body with both an app root and a script.
- Redirect capture is constrained to the seed scheme, port, configured host
  scope, and path prefix. HTTP redirects are rejected before an out-of-scope
  request is made; browser final URLs are checked before any rewrite or write.
- Failure URLs, reasons, details, and events are redacted before result, event,
  custom-sink, or nil-sink boundaries. Config event callbacks are serialized.
- Added `cli/clone_test.go`; it covers configuration construction after flag
  overlays and asserts `PageModeBrowser` remains pinned for `kage clone`.
- Added non-sleeping `Retry-After` unit tests for positive delta-seconds and
  HTTP-date values, plus coverage of 408, 429, 500, 502, 503, and 504.

### Fix round 1 focused verification

`& C:\Users\17761\Desktop\learncpp\.tools\go1.26.5\go\bin\go.exe test ./clone ./cli -run 'Test(Clone|FetchPage|CrawlDelay|RetryAfter|RetryableFetchStatuses|EmitSerializes)' -v`

- PASS: `github.com/tamnd/kage/clone` (11.656s).
- PASS: `github.com/tamnd/kage/cli` (3.230s).
- The deterministic regressions cover media-only static capture, cross-host and
  out-of-prefix redirects without requesting/saving external content, token
  redaction in Event and Result without a diagnostics sink, serialized events,
  browser mode after CLI overlays, and all requested retry cases.

## Fix round 2

- `recordCrawlFailure` now treats a diagnostics sink as a private boundary: it
  can receive `Internal` data for local diagnostic storage. Returned sink data
  is untrusted and passes through `publicFailure` before Event or Result.
- Public failures are redacted again after a sink return, always have
  `Internal=nil` and no `DiagnosticPath`, and retain `PublicReportPath` only
  when it is unchanged by credential redaction.

### Fix round 2 focused verification

`& C:\Users\17761\Desktop\learncpp\.tools\go1.26.5\go\bin\go.exe test ./clone ./cli -run 'Test(CrawlFailure|FetchPage|CloneAuto|CloneConfig|RetryAfter|RetryableFetchStatuses|EmitSerializes|CrawlDelay)' -v`

- PASS: `github.com/tamnd/kage/clone` (3.787s).
- PASS: `github.com/tamnd/kage/cli` (2.671s).
- Added sentinel coverage for nil-sink public Event/Result failures and for a
  malicious custom sink: the sink observes private `Internal`; its unredacted
  token/internal return cannot reach Event or Result; a safe public report path
  remains available.
