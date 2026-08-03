# Adaptive Site Translation Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** Add a one-command `kage translate-site` workflow that automatically adapts crawling, content detection, translation batch size, retries, and resume behavior while emitting detailed, redacted Chinese diagnostics for every final failure.

**Architecture:** Reuse the existing `clone` and `translate` engines and place a small `siteflow` coordinator above them. A shared `diagnostics` package carries structured failures across HTTP crawling, browser fallback, content detection, provider validation, persistence, terminal rendering, and reports; existing advanced commands retain their current defaults and behavior.

**Tech Stack:** Go 1.26.5, Cobra/Fang, `net/http`, `golang.org/x/net/html`, existing Kage browser pool, DeepSeek Chat Completions API, strict JSON, atomic filesystem writes, Go `httptest`.

## Global Constraints

- Work in `C:\Users\17761\Desktop\learncpp\.worktrees\kage-translation-cli` on branch `codex/kage-translation-cli`.
- Use the workspace-local Go executable at `C:\Users\17761\Desktop\learncpp\.tools\go1.26.5\go\bin\go.exe`; do not require a machine-wide Go installation.
- Keep `clone`, `translate`, `serve`, and `pack` command semantics compatible.
- `kage clone` keeps its current browser-render default; HTTP-first adaptive capture is enabled only by `translate-site` unless a future explicit option requests it.
- Respect robots-disallowed paths. Never use browser fallback to bypass login, CAPTCHA, paywalls, or access controls.
- Do not display price or predicted character, token, or API-request counts.
- Successful pages and cached translations must not be repeated after interruption or unrelated page failure.
- Explicit advanced flags override automatic decisions and are recorded in diagnostics.
- API keys, `Authorization`, cookies, proxy credentials, and secret-looking URL values must be redacted before every terminal or filesystem write, including internal diagnostics.
- Full failed model response bodies may be stored only under the local `.kage/diagnostics` tree and must never enter publishable output or `reports/errors`.
- Do not translate complete GDB or CMake sites during verification; use fixtures and a few representative pages.

---

### Task 1: Shared Structured Diagnostics and Secret Redaction

**Files:**
- Create: `diagnostics/failure.go`
- Create: `diagnostics/redact.go`
- Create: `diagnostics/store.go`
- Create: `diagnostics/failure_test.go`
- Create: `diagnostics/redact_test.go`
- Create: `diagnostics/store_test.go`

**Interfaces:**
- Produces:

```go
package diagnostics

type Stage string

const (
    StageProbe       Stage = "probe"
    StageDownload    Stage = "download"
    StageRender      Stage = "render"
    StageParse       Stage = "parse"
    StageContent     Stage = "content_scope"
    StageTranslate   Stage = "translate"
    StageValidate    Stage = "response_validation"
    StageWrite       Stage = "write"
    StageVerify      Stage = "verify"
)

type Attempt struct {
    Action  string `json:"action"`
    Outcome string `json:"outcome"`
    Count   int    `json:"count,omitempty"`
}

type Internal struct {
    CauseChain   []string          `json:"cause_chain,omitempty"`
    Headers      map[string]string `json:"headers,omitempty"`
    ResponseBody string            `json:"response_body,omitempty"`
}

type Failure struct {
    RunID           string    `json:"run_id"`
    Time             time.Time `json:"time"`
    URL              string    `json:"url,omitempty"`
    RelPath          string    `json:"rel_path,omitempty"`
    Stage            Stage     `json:"stage"`
    Code             string    `json:"code"`
    Subcode          string    `json:"subcode,omitempty"`
    Message          string    `json:"message"`
    Cause            string    `json:"cause,omitempty"`
    HTTPStatus       int       `json:"http_status,omitempty"`
    ResponseLength   int       `json:"response_length,omitempty"`
    ResponsePreview  string    `json:"response_preview,omitempty"`
    Retryable        bool      `json:"retryable"`
    Attempts         []Attempt `json:"attempts,omitempty"`
    Advice           []string  `json:"advice,omitempty"`
    PublicReportPath string    `json:"public_report_path,omitempty"`
    DiagnosticPath   string    `json:"diagnostic_path,omitempty"`
    Internal         *Internal `json:"-"`
}

type Sink interface {
    Record(Failure) (Failure, error)
}

type Store struct {
    PublicRoot   string
    InternalRoot string
    Now          func() time.Time
}

func Redact(value string) string
func Preview(value string, maxRunes int) string
func CauseChain(err error) []string
func (s *Store) Record(f Failure) (Failure, error)
```

- `Store.Record` writes one sanitized public JSON record and one credential-redacted internal JSON record by temporary-file-plus-atomic-rename, then returns the failure with both paths populated.

- [ ] **Step 1: Write failing redaction and preview tests**

```go
func TestRedactRemovesCredentialsEverywhere(t *testing.T) {
    input := "Authorization: Bearer sk-secret Cookie: sid=abc " +
        "https://example.test/?api_key=sk-secret&x=1 proxy_password=hunter2"
    got := Redact(input)
    for _, forbidden := range []string{"sk-secret", "sid=abc", "hunter2"} {
        if strings.Contains(got, forbidden) {
            t.Fatalf("redaction leaked %q in %q", forbidden, got)
        }
    }
    if !strings.Contains(got, "[REDACTED]") {
        t.Fatalf("redaction marker missing: %q", got)
    }
}

func TestPreviewNormalizesControlsAndBoundsRunes(t *testing.T) {
    got := Preview("第一行\r\n第二行\x00第三行", 8)
    if utf8.RuneCountInString(got) > 9 || strings.ContainsRune(got, '\x00') {
        t.Fatalf("unsafe preview %q", got)
    }
}
```

- [ ] **Step 2: Run the focused tests and verify they fail**

```powershell
$go = 'C:\Users\17761\Desktop\learncpp\.tools\go1.26.5\go\bin\go.exe'
& $go test ./diagnostics -run 'Test(Redact|Preview)' -v
```

Expected: compilation fails because `Redact` and `Preview` do not exist.

- [ ] **Step 3: Implement failure values, recursive cause capture, redaction, and bounded previews**

Use case-insensitive patterns for bearer tokens, common key names, cookies, proxy credentials, and URL query parameters. Apply `Redact` after control-character normalization. `CauseChain` must follow `errors.Unwrap` without emitting the same text twice and stop after 16 entries.

```go
func Preview(value string, maxRunes int) string {
    value = strings.Map(func(r rune) rune {
        if r == '\n' || r == '\t' || r >= 0x20 {
            return r
        }
        return ' '
    }, Redact(value))
    runes := []rune(value)
    if len(runes) <= maxRunes {
        return value
    }
    return string(runes[:maxRunes]) + "…"
}
```

- [ ] **Step 4: Write failing atomic-store and internal-boundary tests**

```go
func TestStoreWritesPublicAndInternalDiagnosticsWithoutSecrets(t *testing.T) {
    root := t.TempDir()
    store := Store{
        PublicRoot: filepath.Join(root, "reports", "errors"),
        InternalRoot: filepath.Join(root, ".kage", "diagnostics"),
        Now: func() time.Time { return time.Date(2026, 8, 3, 14, 30, 22, 0, time.UTC) },
    }
    saved, err := store.Record(Failure{
        RunID: "run-1", Stage: StageValidate, Code: "model_response_format_invalid",
        Message: "invalid response sk-secret", ResponsePreview: "sk-secret",
        Internal: &Internal{ResponseBody: `{"key":"sk-secret","raw":"full"}`},
    })
    if err != nil { t.Fatal(err) }
    public, _ := os.ReadFile(saved.PublicReportPath)
    internal, _ := os.ReadFile(saved.DiagnosticPath)
    if bytes.Contains(public, []byte("full")) { t.Fatal("public report contains full response") }
    if bytes.Contains(public, []byte("sk-secret")) || bytes.Contains(internal, []byte("sk-secret")) {
        t.Fatal("diagnostic file leaked credential")
    }
    if !bytes.Contains(internal, []byte(`"raw": "full"`)) { t.Fatal(string(internal)) }
}
```

- [ ] **Step 5: Implement strict bounded JSON persistence**

Create directories with mode `0700`, files with mode `0600`, reject symlink components, cap a public record at 1 MiB and an internal record at 16 MiB, sort map keys through normal `encoding/json` behavior, and atomically rename a same-directory temporary file. Public JSON must serialize a copy with `Internal=nil`; internal JSON uses a private wrapper containing the sanitized failure and sanitized `Internal` fields.

- [ ] **Step 6: Run diagnostics tests and the short suite**

```powershell
& $go test ./diagnostics -v
& $go test -short ./...
```

Expected: both commands pass.

- [ ] **Step 7: Commit the diagnostics foundation**

```powershell
git add diagnostics
git commit -m "feat: add structured failure diagnostics"
```

---

### Task 2: Detailed DeepSeek Response Classification and Safe Capture

**Files:**
- Modify: `translate/provider.go`
- Modify: `translate/deepseek.go`
- Modify: `translate/deepseek_test.go`

**Interfaces:**
- Consumes: `diagnostics.Failure`, `diagnostics.Internal`, and `diagnostics.Preview` from Task 1.
- Produces:

```go
type ProviderError struct {
    Kind    ProviderErrorKind
    Failure diagnostics.Failure
}

func (err *ProviderError) Error() string
func (err *ProviderError) Diagnostic() diagnostics.Failure

const (
    ResponseNotJSON             = "not_json"
    ResponseJSONSyntax          = "json_syntax_error"
    ResponseMissingField        = "missing_field"
    ResponseItemCountMismatch   = "item_count_mismatch"
    ResponseUnknownDuplicateID  = "unknown_or_duplicate_id"
    ResponseEmptyTranslation    = "empty_translation"
    ResponseProtectedMarker     = "protected_marker_mismatch"
    ResponseModelRefusal        = "model_refusal"
)
```

`ProviderError.Error` returns a short sanitized English internal message for compatibility. The CLI uses `Diagnostic()` for the detailed Chinese rendering added later.

- [ ] **Step 1: Replace the generic invalid-response test with an exact classification table**

```go
func TestDeepSeekClassifiesInvalidResponses(t *testing.T) {
    cases := []struct{
        name, assistant, subcode string
    }{
        {"plain text", "I cannot return JSON", ResponseNotJSON},
        {"truncated", `{"translations":[`, ResponseJSONSyntax},
        {"missing field", `{"translations":[{"id":"seg-000001"}]}`, ResponseMissingField},
        {"wrong count", `{"translations":[]}`, ResponseItemCountMismatch},
        {"duplicate id", `{"translations":[{"id":"seg-000001","text":"甲"},{"id":"seg-000001","text":"乙"}]}`, ResponseUnknownDuplicateID},
        {"empty", `{"translations":[{"id":"seg-000001","text":""}]}`, ResponseEmptyTranslation},
        {"refusal", `{"error":"I cannot translate this request"}`, ResponseModelRefusal},
    }
    // For each case return one DeepSeek envelope, call Translate, errors.As to
    // *ProviderError, and assert KindResponseValidation plus exact Subcode.
}
```

- [ ] **Step 2: Run the provider classification test and verify failure**

```powershell
& $go test ./translate -run TestDeepSeekClassifiesInvalidResponses -v
```

Expected: compilation fails because response subcodes and `Diagnostic` do not exist.

- [ ] **Step 3: Implement strict envelope and assistant-content decoding with diagnostic positions**

Read the HTTP response body once with the existing 8 MiB limit. Preserve the complete redacted body only in `diagnostics.Internal.ResponseBody`. For a `json.SyntaxError`, set `Failure.Cause` to the parser message and `Failure.ResponseLength` to the byte length; set the preview with `diagnostics.Preview(assistantContent, 500)`.

```go
func newResponseFailure(subcode, cause string, raw []byte, assistant string) *ProviderError {
    return &ProviderError{
        Kind: ProviderErrorResponseValidation,
        Failure: diagnostics.Failure{
            Stage: diagnostics.StageValidate,
            Code: "model_response_format_invalid",
            Subcode: subcode,
            Message: "大模型返回的内容不符合翻译格式",
            Cause: diagnostics.Redact(cause),
            ResponseLength: len(assistant),
            ResponsePreview: diagnostics.Preview(assistant, 500),
            Retryable: true,
            Advice: []string{"程序会自动缩小批次并重试失败内容"},
            Internal: &diagnostics.Internal{ResponseBody: string(raw)},
        },
    }
}
```

- [ ] **Step 4: Add HTTP-status, quota, timeout, and Retry-After diagnostic assertions**

Test `401`, `403`, `402`, `429`, `500`, transport timeout, and cancellation. Assert `HTTPStatus`, stable `Code`, retryability, actual request count, and that neither the provider error nor its diagnostic fields contain the sentinel API key. Keep the existing maximum of four HTTP attempts.

- [ ] **Step 5: Implement classified non-2xx and transport diagnostics**

Map authentication and access failures to non-retryable codes, map `402` or a provider insufficient-balance response to `provider_quota_exhausted`, and retain the existing transient retry set. Record each wait as a `diagnostics.Attempt` without including request text.

- [ ] **Step 6: Run provider and short tests**

```powershell
& $go test ./translate -run TestDeepSeek -v
& $go test -short ./...
```

Expected: all tests pass and current retry counts remain unchanged.

- [ ] **Step 7: Commit detailed provider failures**

```powershell
git add translate/provider.go translate/deepseek.go translate/deepseek_test.go
git commit -m "feat: classify invalid model responses"
```

---

### Task 3: Adaptive Translation Splitting, Page Diagnostics, and Report Schema

**Files:**
- Modify: `translate/config.go`
- Modify: `translate/runner.go`
- Modify: `translate/runner_test.go`
- Modify: `translate/pages.go`
- Modify: `translate/pages_test.go`
- Modify: `translate/state.go`
- Modify: `translate/state_test.go`

**Interfaces:**
- Consumes: `diagnostics.Sink` and the detailed `ProviderError` from Tasks 1-2.
- Produces:

```go
type PageFailure struct {
    RelPath string              `json:"rel_path"`
    Detail  diagnostics.Failure `json:"detail"`
}

type Report struct {
    SchemaVersion int           `json:"schema_version"`
    Selected      []string      `json:"selected"`
    Succeeded     []string      `json:"succeeded"`
    Failed        []string      `json:"failed"`
    Failures      []PageFailure `json:"failures,omitempty"`
    CacheHits     int           `json:"cache_hits"`
    APIRequests   int           `json:"api_requests"`
    Cancelled     bool          `json:"cancelled"`
}

type Event struct {
    Stage, RelPath, Action string
    Completed, Total, CacheHits, APIRequests, Failed int
    Failure *diagnostics.Failure
}

func LoadReport(root string) (Report, bool, error)
```

Add `FailureSink diagnostics.Sink` and `RunID string` to `translate.Config`. They are runtime-only fields and are excluded from configuration fingerprints.

Add `ExactPaths []string` to `translate.Config` as an internal selection surface for `siteflow --retry-failed`. `DiscoverPages` validates each slash-normalized value with `safeRelativePath` and selects exact matches without interpreting glob metacharacters. This field also remains outside the semantic fingerprint.

- [ ] **Step 1: Write failing recursive-split and detailed-failure tests**

```go
func TestRunSplitsFormatInvalidBatchesUntilOnlyBadNodeFails(t *testing.T) {
    provider := &formatFailingProvider{failText: "BAD"}
    cfg := fixtureConfig(t, `<main><p>GOOD A</p><p>BAD</p><p>GOOD B</p></main>`)
    cfg.BatchSize = 4
    sink := &recordingSink{}
    cfg.FailureSink = sink
    result, err := Run(context.Background(), cfg, provider, nil)
    if err != nil { t.Fatal(err) }
    if len(result.Report.Failed) != 1 { t.Fatalf("%+v", result.Report) }
    if !slices.Equal(provider.batchSizes, []int{3, 1, 2, 1, 1}) {
        t.Fatalf("batch sizes = %v", provider.batchSizes)
    }
    detail := result.Report.Failures[0].Detail
    if detail.Subcode != ResponseNotJSON || len(detail.Attempts) == 0 {
        t.Fatalf("detail = %+v", detail)
    }
}
```

Add a second test where the provider returns structurally valid JSON but changes a `[[KAGE_...]]` marker. Assert the final subcode is `protected_marker_mismatch`, singleton translation runs, and the existing text-node fallback still runs before failure.

- [ ] **Step 2: Run the new runner tests and verify failure**

```powershell
& $go test ./translate -run 'TestRunSplitsFormatInvalidBatches|TestRunReportsProtectedMarkerMismatch' -v
```

Expected: compilation fails because detailed failures and the sink do not exist.

- [ ] **Step 3: Extract one adaptive batch function from `processPage`**

```go
func (runner *runCoordinator) translateAdaptive(
    ctx context.Context,
    document *SegmentDocument,
    items []keyedSegment,
    attempts *[]diagnostics.Attempt,
) (map[string]string, int, *diagnostics.Failure, error)
```

The function calls the provider once for the current items. On `ProviderErrorResponseValidation` and `len(items) > 1`, split at `len(items)/2` and recursively process both halves. On one structurally valid segment with invalid protected markers, retry the singleton once and then call the existing `translateTextNodes`. Authentication, quota, and request-validation failures return as fatal errors without further batches. Every successful item enters the cache immediately.

- [ ] **Step 4: Preserve page isolation while attaching the final failure**

Change `failPage` to accept `diagnostics.Failure`, add URL/relative path/run ID, pass it through `FailureSink.Record`, save the returned public/internal paths, transition the page to `StatusFailed`, and append `PageFailure` to the run report. If diagnostic persistence fails, retain the original page failure and add a sanitized `diagnostic_write_failed` cause instead of losing the translation result.

- [ ] **Step 5: Write failing report round-trip and compatibility tests**

Test schema 2 reports with `Failures`, sorted page paths, strict unknown-field rejection, 4 MiB size limit, redaction, and a clean missing report. Keep state and config snapshot schema 1 so existing resume files remain usable.

```go
report := Report{
    SchemaVersion: 2,
    Failed: []string{"b/index.html"},
    Failures: []PageFailure{{RelPath: "b/index.html", Detail: diagnostics.Failure{
        Stage: diagnostics.StageValidate, Code: "model_response_format_invalid",
    }}},
}
if err := SaveReport(root, report); err != nil { t.Fatal(err) }
got, exists, err := LoadReport(root)
if err != nil || !exists || got.Failures[0].Detail.Code != report.Failures[0].Detail.Code {
    t.Fatalf("got=%+v exists=%v err=%v", got, exists, err)
}
```

- [ ] **Step 6: Implement report schema 2 without changing resume-state schema**

Introduce separate constants `stateSchemaVersion = 1` and `reportSchemaVersion = 2`. Persist detailed public failures but never serialize `diagnostics.Failure.Internal`. Validate each failure path and required code/stage. Add `LoadReport` for `--retry-failed` and workflow summaries.

- [ ] **Step 7: Run translation, race, and short tests**

```powershell
& $go test ./translate -run 'Test(Run|Report)' -v
& $go test -race ./translate
& $go test -short ./...
```

Expected: all tests pass; existing cache, marker fallback, resume, and worker bounds still pass.

- [ ] **Step 8: Commit adaptive translation and reports**

```powershell
git add translate/config.go translate/runner.go translate/runner_test.go translate/pages.go translate/pages_test.go translate/state.go translate/state_test.go
git commit -m "feat: adapt translation batches after invalid responses"
```

---

### Task 4: HTTP-first Adaptive Capture and Structured Crawl Failures

**Files:**
- Create: `clone/fetch.go`
- Create: `clone/fetch_test.go`
- Modify: `clone/config.go`
- Modify: `clone/cloner.go`
- Modify: `clone/cloner_test.go`
- Modify: `clone/stats.go`
- Modify: `cli/clone.go`
- Create: `cli/clone_test.go`

**Interfaces:**
- Consumes: `diagnostics.Failure` and `diagnostics.Sink`.
- Produces:

```go
type PageMode string

const (
    PageModeBrowser PageMode = "browser"
    PageModeAuto    PageMode = "auto"
)

type PageRenderer interface {
    Render(context.Context, string) (browser.RenderResult, error)
    Close() error
}

type Event struct {
    Stage   string
    URL     string
    Wait    time.Duration
    Message string
    Failure *diagnostics.Failure
}

// New Config fields:
PageMode   PageMode
HTTPClient *http.Client
Renderer   PageRenderer
Emit       func(Event)
FailureSink diagnostics.Sink
RunID      string
```

`clone.DefaultConfig()` sets `PageModeBrowser`, preserving the current `clone` command. `siteflow` sets `PageModeAuto`.

- [ ] **Step 1: Write failing static-fetch classification tests**

Use `httptest.Server` for static HTML, an empty `<div id="app"></div>` plus scripts, non-HTML content, `429` with `Retry-After`, `500` then success, `401`, timeout, and cancellation.

```go
func TestFetchPageChoosesStaticOrBrowser(t *testing.T) {
    static := `<html><body><main><h1>Guide</h1><p>` + strings.Repeat("useful text ", 20) + `</p></main></body></html>`
    dynamic := `<html><body><div id="app"></div><script src="app.js"></script></body></html>`
    if got := classifyFetchedHTML(static); got != fetchUsableStatic { t.Fatalf("%v", got) }
    if got := classifyFetchedHTML(dynamic); got != fetchNeedsBrowser { t.Fatalf("%v", got) }
}
```

- [ ] **Step 2: Run fetch tests and verify failure**

```powershell
& $go test ./clone -run 'TestFetchPage' -v
```

Expected: compilation fails because adaptive fetch types do not exist.

- [ ] **Step 3: Implement bounded HTTP fetch, retry classification, and dynamic-shell detection**

Limit page bodies to 16 MiB, accept HTML/XHTML only, keep the final redirected URL, and retry only timeouts plus `408`, `429`, `500`, `502`, `503`, and `504` for at most four attempts. Use context-aware waits and `Retry-After`. Treat an empty body, missing body element, or fewer than 80 visible runes combined with script-driven app roots (`app`, `root`, `__next`) as requiring browser fallback.

- [ ] **Step 4: Add a fake renderer and failing cloner fallback test**

```go
type fakeRenderer struct { calls []string; html string }
func (r *fakeRenderer) Render(_ context.Context, url string) (browser.RenderResult, error) {
    r.calls = append(r.calls, url)
    return browser.RenderResult{HTML: r.html, FinalURL: url}, nil
}
func (r *fakeRenderer) Close() error { return nil }

func TestCloneAutoFallsBackOnlyForDynamicPages(t *testing.T) {
    // Serve one complete static page and one JS shell, inject fakeRenderer,
    // run Cloner, then assert only the shell URL appears in renderer.calls.
}
```

- [ ] **Step 5: Integrate page modes without changing browser-default behavior**

Change the cloner pool field to `PageRenderer`. When `Config.Renderer` is nil, lazily construct the existing browser pool. In auto mode, try HTTP first, emit attempts, and call browser rendering only for dynamic-shell, transient-exhaustion, or static-validation failures. Continue using the existing HTML rewrite, sanitization, frontier, asset, and atomic write path after either strategy returns HTML.

- [ ] **Step 6: Emit wait events and structured final crawl failures**

Before a crawl-delay wait longer than one second, emit `Event{Stage:"waiting", Wait:delay}` so the CLI can display the reason and countdown. Extend `clone.Failure` with `Detail diagnostics.Failure` while retaining `Kind`, `URL`, `Referer`, and `Reason` for compatibility. Mark access-control and robots failures non-retryable; mark timeouts, `429`, recoverable `5xx`, and browser startup failures retryable.

- [ ] **Step 7: Verify `kage clone` retains browser mode**

Add a CLI/config test asserting `newCloneCmd` still maps to `PageModeBrowser`. Run existing Chrome-dependent tests only when their current `LookChrome` guard permits them.

```powershell
& $go test ./clone ./cli -run 'Test(Clone|FetchPage|CrawlDelay)' -v
& $go test -race ./clone
& $go test -short ./...
```

- [ ] **Step 8: Commit adaptive capture**

```powershell
git add clone/fetch.go clone/fetch_test.go clone/config.go clone/cloner.go clone/cloner_test.go clone/stats.go cli/clone.go cli/clone_test.go
git commit -m "feat: add adaptive HTTP-first site capture"
```

---

### Task 5: Explainable Content Detection and Validated Site Profiles

**Files:**
- Modify: `translate/config.go`
- Modify: `translate/scope.go`
- Modify: `translate/scope_test.go`
- Modify: `translate/runner.go`
- Modify: `translate/runner_test.go`
- Modify: `translate/state.go`
- Modify: `translate/state_test.go`
- Create: `siteflow/profile.go`
- Create: `siteflow/profile_test.go`

**Interfaces:**
- Produces in `translate`:

```go
type ContentRule struct {
    Kind  string `json:"kind"`
    Value string `json:"value,omitempty"`
}

type CandidateDecision struct {
    Rule         ContentRule `json:"rule"`
    Accepted     bool        `json:"accepted"`
    Reason       string      `json:"reason"`
    VisibleChars int         `json:"visible_chars"`
    LinkChars    int         `json:"link_chars"`
}

type ScopeDecision struct {
    RelPath   string              `json:"rel_path,omitempty"`
    Strategy  string              `json:"strategy"`
    Rule      ContentRule         `json:"rule"`
    Candidates []CandidateDecision `json:"candidates,omitempty"`
}

func FindContentRootsDetailed(doc *html.Node, cfg Config) ([]*html.Node, ScopeDecision, error)
func FindContentRoots(doc *html.Node, cfg Config) ([]*html.Node, error)
```

Add `ProfileRule ContentRule` and `AllowReconfigure bool` to `translate.Config`. An explicit `Selector` remains strict and highest priority; an invalid or stale `ProfileRule` falls through to generic semantic and heuristic detection. `AllowReconfigure` is false for the existing `translate` command and true only for `siteflow`.

- Produces in `siteflow`:

```go
type Profile struct {
    SchemaVersion        int                   `json:"schema_version"`
    Host                 string                `json:"host"`
    ScopePrefix          string                `json:"scope_prefix"`
    PreferredPageMode    clone.PageMode        `json:"preferred_page_mode"`
    ContentRule          translate.ContentRule `json:"content_rule"`
    StructureFingerprint string                `json:"structure_fingerprint"`
}

func LoadProfile(path string) (Profile, bool, error)
func SaveProfile(path string, profile Profile) error
func StructureFingerprint(doc *html.Node) string
func ProfileCurrent(profile Profile, host string, doc *html.Node) bool
func BuildProfile(host, scope string, mode clone.PageMode, doc *html.Node, decisions []translate.ScopeDecision) Profile
```

- [ ] **Step 1: Write failing scope-decision tests**

```go
func TestFindContentRootsDetailedExplainsRejectedCandidates(t *testing.T) {
    doc := parseHTML(t, `<body><nav>`+strings.Repeat("link ", 30)+`</nav><main><h1>Title</h1><p>`+strings.Repeat("text ", 40)+`</p></main></body>`)
    roots, decision, err := FindContentRootsDetailed(doc, DefaultConfig(t.TempDir()))
    if err != nil || len(roots) != 1 { t.Fatal(err) }
    if decision.Strategy != "semantic" || decision.Rule.Kind != "main" {
        t.Fatalf("decision=%+v", decision)
    }
    if len(decision.Candidates) == 0 { t.Fatal("missing candidate evidence") }
}
```

Add tests for explicit selector, valid profile rule, stale profile rule falling back, ambiguous candidates listing rejection reasons, and Texinfo body fallback.

- [ ] **Step 2: Implement detailed decisions while preserving the old wrapper**

Refactor the current scoring code to collect candidate metrics and reasons once. `FindContentRoots` delegates to `FindContentRootsDetailed` and discards the decision, preserving current callers. Supported profile rule kinds are exactly `main`, `article`, `role-main`, and `body`; do not store arbitrary heuristic DOM paths.

- [ ] **Step 3: Write failing profile round-trip and invalidation tests**

Test bounded strict JSON, atomic writes, path safety, deterministic structure fingerprints, host mismatch, changed semantic layout, majority decision selection, and a profile with no stable semantic rule.

```go
func TestProfileCurrentRejectsChangedStructure(t *testing.T) {
    before := parseHTML(t, `<body><main><h1>A</h1><p>Body</p></main></body>`)
    after := parseHTML(t, `<body><div id="app"><article><h1>A</h1><p>Body</p></article></div></body>`)
    profile := BuildProfile("example.test", "/docs/", clone.PageModeAuto, before,
        []translate.ScopeDecision{{Strategy:"semantic", Rule:translate.ContentRule{Kind:"main"}}})
    if ProfileCurrent(profile, "example.test", after) { t.Fatal("stale profile accepted") }
}
```

- [ ] **Step 4: Implement profile persistence and conservative rule selection**

Use schema version 1, a 1 MiB file limit, `json.Decoder.DisallowUnknownFields`, and atomic mode-`0600` writes. Save a content rule only when one supported semantic rule is accepted by a strict majority of successful sampled pages. A missing, invalid, or stale profile returns a clean miss to the workflow rather than a fatal translation error.

- [ ] **Step 5: Return scope decisions from translation results**

Add `ScopeDecisions []ScopeDecision` to `translate.Result`, serialize access under the existing coordinator lock, and sort decisions by `RelPath` before returning. Do not add full page text to decisions or reports.

Include `ProfileRule` in `ConfigFingerprint` because it changes which text is translated. When a stored snapshot is incompatible and `AllowReconfigure` is true, atomically replace the config snapshot and reset page states to pending while retaining content-addressed cache entries; when false, preserve the existing fail-before-provider behavior. Add tests proving siteflow-style reconfiguration reprocesses pages and the legacy command still rejects incompatible settings.

- [ ] **Step 6: Run scope, profile, race, and short tests**

```powershell
& $go test ./translate -run 'TestFindContentRoots' -v
& $go test ./siteflow -run TestProfile -v
& $go test -race ./translate ./siteflow
& $go test -short ./...
```

- [ ] **Step 7: Commit explainable scope and profiles**

```powershell
git add translate/config.go translate/scope.go translate/scope_test.go translate/runner.go translate/runner_test.go translate/state.go translate/state_test.go siteflow/profile.go siteflow/profile_test.go
git commit -m "feat: persist validated site content profiles"
```

---

### Task 6: One-command Site Workflow, Workspace Layout, Resume, and Publish

**Files:**
- Create: `siteflow/config.go`
- Create: `siteflow/layout.go`
- Create: `siteflow/publish.go`
- Create: `siteflow/runner.go`
- Create: `siteflow/runner_test.go`
- Modify: `diagnostics/store.go`
- Modify: `diagnostics/store_test.go`

**Interfaces:**
- Consumes: adaptive `clone`, adaptive `translate`, profiles, and diagnostic storage.
- Produces:

```go
type Overrides struct {
    ScopePrefixSet  bool
    ScopePrefix     string
    MaxPagesSet     bool
    MaxPages        int
    SelectorSet     bool
    Selector        string
    WorkersSet      bool
    Workers         int
    BatchSizeSet    bool
    BatchSize       int
    BrowserPagesSet bool
    BrowserPages    int
    CrawlDelaySet   bool
    CrawlDelay      time.Duration
}

type Config struct {
    URL, OutDir, TargetLanguage, Model, GlossaryPath string
    RetryFailed bool
    Overrides Overrides
    HTTPClient *http.Client
    Renderer clone.PageRenderer
    RunID string
}

type Event struct {
    Phase, Status, Message, URL, RelPath string
    Completed, Total int
    Wait time.Duration
    Failure *diagnostics.Failure
}

type CloneSummary struct {
    Pages   int `json:"pages"`
    Assets  int `json:"assets"`
    Skipped int `json:"skipped"`
    Failed  int `json:"failed"`
}

type Summary struct {
    SchemaVersion int                   `json:"schema_version"`
    RunID         string                `json:"run_id"`
    URL           string                `json:"url"`
    OutDir        string                `json:"out_dir"`
    Clone         CloneSummary          `json:"clone"`
    Translation   translate.Report      `json:"translation"`
    Failures      []diagnostics.Failure `json:"failures,omitempty"`
    Cancelled     bool                  `json:"cancelled"`
}

func DefaultConfig(rawURL, outDir string) Config
func Run(ctx context.Context, cfg Config, provider translate.Provider, emit func(Event)) (Summary, error)
```

- [ ] **Step 1: Write failing layout and `.gitignore` tests**

For `out=C:\work\cmake-zh`, assert resolved directories are:

```text
C:\work\cmake-zh\                 public translated mirror
C:\work\cmake-zh\.kage\source\   source clone root
C:\work\cmake-zh\.kage\translated\ translated staging mirror
C:\work\cmake-zh\.kage\diagnostics\ internal diagnostics
C:\work\cmake-zh\reports\errors\ sanitized reports
```

Assert `.gitignore` contains an idempotent `/.kage/` block without deleting user entries. Reject output roots that are symlinks, files, filesystem roots, or resolve inside their own `.kage` working subtree.

- [ ] **Step 2: Implement safe layout creation**

Create `ResolveLayout(cfg Config) (Layout, error)` and `EnsureLayout(Layout) error`. Resolve the seed with `urlx.ParseSeed`, normalize the output path, create internal directories with `0700`, create public directories with `0755`, and update `.gitignore` using temporary-file-plus-rename.

- [ ] **Step 3: Write a failing fully mocked workflow test**

Use an `httptest.Server` with a static index, a JS-shell page handled by an injected fake renderer, one asset, and one page whose translation provider returns malformed JSON until it receives a singleton. Assert:

```go
summary, err := Run(context.Background(), cfg, provider, collect)
if err != nil { t.Fatal(err) }
if summary.Translation.Cancelled || len(summary.Translation.Failed) != 0 { t.Fatalf("%+v", summary) }
if !fileContains(filepath.Join(cfg.OutDir, "index.html"), "中文") { t.Fatal("missing published translation") }
layout, _ := ResolveLayout(cfg)
seed, _ := urlx.ParseSeed(cfg.URL)
sourceIndex := filepath.Join(layout.SourceRoot, seed.Hostname(), "index.html")
if !fileExists(sourceIndex) { t.Fatal("missing private source mirror") }
if !fileExists(filepath.Join(cfg.OutDir, ".kage", "diagnostics")) { t.Fatal("missing diagnostics directory") }
```

The exact source assertion uses `layout.SourceRoot/<httptest-host>/...`; public output must not contain staging `_kage/translate` metadata.

- [ ] **Step 4: Implement the phase coordinator**

Run these phases in order:

1. Resolve layout and initialize one `diagnostics.Store`.
2. Load and validate a site profile from `.kage/site-profile.json`.
3. Remove the URL fragment and build `clone.Config` with `PageModeAuto`, inferred directory scope, resume enabled, injected client/renderer, profile preference, explicit overrides, and structured events. `inferScopePrefix` keeps a normalized path ending in `/`; for an entry ending in a filename such as `/tutorial/index.html`, it uses `/tutorial/`; for `/` it keeps `/`. A user-provided `--scope-prefix` replaces this value exactly.
4. Run clone once. If retryable page failures remain, run the same resumable clone once more with page workers and browser pages reduced to one; do not retry permanent failures.
5. Locate the host mirror with `clone.Config.HostDir(seed.Hostname())` and build `translate.Config` targeting `.kage/translated`.
6. If `RetryFailed` is set, load the prior translation report and set `translate.Config.ExactPaths` to its failed paths; already-current successful pages remain untouched and filenames containing glob characters remain exact.
7. Run translation, save a refreshed validated profile from scope decisions, publish successful output, save summary, and emit completion.

- [ ] **Step 5: Implement atomic publishing with failed-page exclusion**

`publishMirror(staging, publicRoot string, failed map[string]bool) error` walks only real files, excludes staging `_kage`, internal/public report directories, and failed selected HTML paths, then atomically copies changed files into the public root. If a failed page had an older non-current public output, remove only that exact verified regular file so stale English or stale translation is not presented as current. Never recursively delete a computed directory.

- [ ] **Step 6: Write failing resume and retry-failed tests**

Run the same workflow twice and assert the second run performs zero provider calls for current pages and no static/browser request for clone-visited pages. Interrupt after one translation batch, rerun, and assert cache reuse. Create one failed page plus two successful pages, run with `RetryFailed`, and assert only the failed path reaches the provider.

- [ ] **Step 7: Implement summary persistence and cancellation semantics**

Save `reports/summary.json` atomically with schema version 1. Include actual counts and sanitized failures only. On cancellation stop scheduling, flush clone/translation state, set `Cancelled=true`, save the summary, and return `context.Canceled`. A partial page failure returns a summary without a fatal Go error; the CLI maps it to exit code 2.

- [ ] **Step 8: Run workflow, race, and short tests**

```powershell
& $go test ./siteflow -v
& $go test -race ./siteflow ./clone ./translate
& $go test -short ./...
```

- [ ] **Step 9: Commit the one-command workflow**

```powershell
git add siteflow/config.go siteflow/layout.go siteflow/publish.go siteflow/runner.go siteflow/runner_test.go diagnostics/store.go diagnostics/store_test.go
git commit -m "feat: coordinate adaptive site translation"
```

---

### Task 7: `translate-site` CLI, Chinese Progress, and Detailed Error Rendering

**Files:**
- Create: `cli/translate_site.go`
- Create: `cli/translate_site_test.go`
- Create: `cli/diagnostics.go`
- Create: `cli/diagnostics_test.go`
- Modify: `cli/root.go`
- Modify: `cli/clone.go`
- Modify: `cli/translate.go`
- Modify: `cli/translate_test.go`
- Modify: `siteflow/runner.go`
- Modify: `siteflow/runner_test.go`
- Modify: `translate/config.go`
- Modify: `translate/runner.go`
- Modify: `translate/runner_test.go`
- Modify: `clone/stats.go`
- Modify: `clone/cloner_test.go`

**Interfaces:**
- Consumes: `siteflow.DefaultConfig`, `siteflow.Run`, structured events, and detailed failures.
- Produces:

```go
func newTranslateSiteCmd() *cobra.Command
func renderFailure(w io.Writer, failure diagnostics.Failure)
func renderSiteEvent(w io.Writer, event siteflow.Event)
```

- [ ] **Step 1: Write failing command registration, flag, and default tests**

Assert `translate-site <网址>` is registered with these flags:

```text
--out, -o            optional; default <host>-zh-CN
--to                 default zh-CN
--model              default deepseek-chat
--glossary           optional
--retry-failed       default false
--scope-prefix       advanced override
--max-pages          advanced override; 0 means unlimited
--selector           advanced override
--workers            advanced override
--batch-size         advanced override
--browser-pages      advanced override
--crawl-delay        advanced override
```

Use `cmd.Flags().Changed(name)` when constructing `siteflow.Overrides` so a default flag value is distinguishable from an explicit override.

- [ ] **Step 2: Write failing validation and secret-safety tests**

Inject `runSiteFlow` and `translationGetenv`. Assert malformed URL, unsafe output, negative durations, and invalid worker values fail before any network call. Assert missing `DEEPSEEK_API_KEY` returns exit code 1. Use sentinel key `sk-do-not-print` and verify it is absent from returned errors, stdout, stderr, reports, and internal diagnostics.

- [ ] **Step 3: Implement command mapping and provider construction**

Validate URL and output before reading the key, then create the DeepSeek provider with the existing fixed endpoint. Start `siteflow.Run`, render events on stderr, print final output and actual completion counters on stdout, and map all-success/partial/fatal/cancelled to `0/2/1/130` through `ExitError`.

- [ ] **Step 4: Write failing Chinese progress and detailed-error snapshot tests**

```go
func TestRenderFailureShowsModelFormatDetails(t *testing.T) {
    var out bytes.Buffer
    renderFailure(&out, diagnostics.Failure{
        URL: "https://example.test/Invocation.html",
        RelPath: "Invocation.html/index.html",
        Stage: diagnostics.StageValidate,
        Code: "model_response_format_invalid",
        Subcode: "json_syntax_error",
        Cause: "unexpected end of JSON input at character 386",
        ResponseLength: 1247,
        ResponsePreview: `{"translations":[`,
        Attempts: []diagnostics.Attempt{{Action:"批次从 20 缩小到 5", Outcome:"仍然失败"}},
        Advice: []string{"检查 API 服务状态后使用 --retry-failed"},
        PublicReportPath: `reports/errors/run-1.json`,
    })
    text := out.String()
    for _, want := range []string{"翻译失败", "大模型响应校验", "json_syntax_error", "1247", "响应预览", "--retry-failed", "reports/errors/run-1.json"} {
        if !strings.Contains(text, want) { t.Fatalf("missing %q in %s", want, text) }
    }
}
```

Add progress snapshots for five phases, waiting with duration, browser fallback, batch shrinking, current-page skipping, completion, and cancellation. Do not include estimated values.

- [ ] **Step 5: Implement shared Chinese renderers and upgrade existing `translate` output**

Render sanitized page URL, local path, stage, code/subcode, cause, HTTP status, response length/safe bounded preview, attempts, impact, advice, and a validated public report path. Never render internal diagnostic paths or full response bodies. Set a diagnostics store on the existing `translate` command using the approved `.kage/diagnostics` layout so it also shows detailed final page failures instead of only “有 N 个页面翻译失败”. Update existing clone failure printing to call the same renderer whenever a structured detail is present, while retaining the legacy reason line for older results. Wire canonical browser-fallback and batch-shrink events from the real engines through `siteflow`, and report uncapped failure totals while keeping retained failure detail samples bounded.

- [ ] **Step 6: Run CLI and short tests**

```powershell
& $go test ./cli -run 'Test(TranslateSite|RenderFailure|TranslateCommand)' -v
& $go test -short ./...
```

- [ ] **Step 7: Commit the CLI**

```powershell
git add cli/translate_site.go cli/translate_site_test.go cli/diagnostics.go cli/diagnostics_test.go cli/root.go cli/clone.go cli/translate.go cli/translate_test.go siteflow/runner.go siteflow/runner_test.go translate/config.go translate/runner.go translate/runner_test.go clone/stats.go clone/cloner_test.go
git commit -m "feat: expose adaptive translate-site command"
```

---

### Task 8: Documentation, Publish Boundaries, and Offline Compatibility

**Files:**
- Modify: `README.md`
- Modify: `README.zh-CN.md`
- Modify: `docs/translation.md`
- Modify: `docs/content/getting-started/quick-start.md`
- Modify: `docs/content/reference/cli.md`
- Modify: `.gitignore`
- Modify: `cli/serve.go`
- Create: `cli/serve_test.go`
- Modify: `pack/zim.go`
- Modify: `pack/pack_test.go`
- Modify: `translate/compatibility_test.go`
- Create: `siteflow/compatibility_test.go`
- Modify: `siteflow/publish.go`

**Interfaces:**
- Consumes: the completed one-command CLI and public output layout.
- Produces: English and Chinese user instructions plus executable serve/pack compatibility evidence.

- [ ] **Step 1: Write failing public-boundary compatibility tests**

In `siteflow/compatibility_test.go`, run `siteflow.Run` with an `httptest` site and fake provider, then pack the public output through the existing pack path. Assert translated HTML and assets are readable and `.kage`, full provider responses, translation cache, source pages, and internal staging are absent from packed entries. In `cli/serve_test.go`, create a public mirror fixture containing `index.html`, `_kage/example.test/style.css`, and `.kage/diagnostics/example.json`; assert normal files return HTTP 200 and `/.kage/diagnostics/example.json` returns HTTP 404.

- [ ] **Step 2: Run compatibility tests and verify failure**

```powershell
& $go test ./siteflow ./translate -run Test.*Compatibility -v
```

Expected: the new siteflow compatibility test fails until public output integration is complete; the existing translated-mirror test remains passing.

- [ ] **Step 3: Protect `.kage` from serving and packing**

Wrap the CLI file server with `publicMirrorHandler(root http.FileSystem) http.Handler`, which returns 404 whenever the first cleaned URL path component is `.kage` and otherwise delegates to `http.FileServer`. In `pack/zim.go`, return `filepath.SkipDir` when the mirror-relative directory is exactly `.kage`. Preserve all existing `_kage` asset behavior. Add focused tests proving normal pages and `_kage` assets remain accessible while `.kage` is excluded.

- [ ] **Step 4: Document the one-command workflow in both READMEs**

Use this first-run example without embedding a key:

```powershell
$env:DEEPSEEK_API_KEY = [System.Net.NetworkCredential]::new(
  "", (Read-Host "请输入 DeepSeek API Key" -AsSecureString)
).Password

.\bin\kage.exe translate-site `
  "https://cmake.org/cmake/help/latest/guide/tutorial/index.html" `
  --out ".\cmake-tutorial-zh"
```

Explain automatic scope, HTTP/browser fallback, batch splitting, resume, `--retry-failed`, detailed errors, `.kage` privacy, and advanced overrides. Keep English content in `README.md` and equivalent Chinese content in `README.zh-CN.md`.

Add `/reports/adaptive-site-translation/` to the repository `.gitignore` for the bounded local evidence created by Task 9. This repository rule is separate from the runtime-generated `/.kage/` rule inside translated output directories.

- [ ] **Step 5: Update detailed documentation and CLI reference**

Document every new flag, exit code, phase, report path, model-format subcode, profile invalidation behavior, robots/wait behavior, and the rule that full responses stay local. State explicitly that the command does not bypass access controls and does not produce cost or workload estimates.

- [ ] **Step 6: Run documentation-adjacent tests and inspect diff**

```powershell
& $go test ./siteflow ./translate -run Test.*Compatibility -v
& $go test -short ./...
git diff --check
```

- [ ] **Step 7: Commit documentation and compatibility coverage**

```powershell
git add README.md README.zh-CN.md docs/translation.md docs/content/getting-started/quick-start.md docs/content/reference/cli.md .gitignore cli/serve.go cli/serve_test.go pack/zim.go pack/pack_test.go translate/compatibility_test.go siteflow/compatibility_test.go siteflow/publish.go
git commit -m "docs: explain adaptive site translation"
```

---

### Task 9: Final Verification, Windows Build, and Limited Live Smoke

**Files:**
- Create ignored local evidence under: `reports/adaptive-site-translation/`
- Modify production files only if a reproduced defect first receives a failing automated test.

**Interfaces:**
- Consumes: all previous tasks.
- Produces: a verified Windows executable and bounded evidence against representative documentation pages.

- [ ] **Step 1: Format changed Go packages**

```powershell
$go = 'C:\Users\17761\Desktop\learncpp\.tools\go1.26.5\go\bin\go.exe'
& $go fmt ./diagnostics ./clone ./translate ./siteflow ./cli
```

Expected: command succeeds; inspect `git diff --stat` for unexpected broad rewrites.

- [ ] **Step 2: Run focused packages and the complete short suite**

```powershell
& $go test ./diagnostics ./clone ./translate ./siteflow ./cli
& $go test -short ./...
& $go vet ./...
```

Expected: all commands pass.

- [ ] **Step 3: Run race detection on mutable workflow packages**

```powershell
& $go test -race ./diagnostics ./clone ./translate ./siteflow ./cli
```

Expected: pass with no data-race reports. If the Windows race toolchain is unavailable, record the environment block separately and do not call it a pass.

- [ ] **Step 4: Build and inspect the Windows command surface**

```powershell
$env:CGO_ENABLED = '0'
& $go build -trimpath -o .\bin\kage.exe .\cmd\kage
.\bin\kage.exe translate-site --help
```

Expected: one Windows executable; help lists the one-command and advanced options but no API-key flag.

- [ ] **Step 5: Run a no-network fixture acceptance through package tests**

```powershell
& $go test ./siteflow -run 'TestWorkflow|Test.*Compatibility' -count=1 -v
```

Expected: static capture, fake browser fallback, invalid-model-response splitting, resume, publish boundaries, and detailed diagnostics all pass without a real API key.

- [ ] **Step 6: Run a bounded live crawl smoke**

Use one GDB page and one CMake Tutorial page with `--max-pages 1` through a temporary or ignored output root. Confirm URL fragments are not separate tasks, robots waits are visible, and each crawl produces one usable local page. Do not crawl either complete site.

- [ ] **Step 7: Run at most one live DeepSeek translation page when the authorized environment key is present**

Read `DEEPSEEK_API_KEY` only from the current process environment. Do not print or persist it. Translate one representative page, rerun the same command, and verify the second run uses current output/cache instead of issuing translation requests. If the key is absent or rejected, record that as an environment/service block and keep fixture verification authoritative.

- [ ] **Step 8: Verify credential absence without printing the key**

Search tracked files, reports, public output, internal diagnostics, and adjacent build artifacts for the exact in-memory key. Emit only `secret_findings=0` or sanitized relative paths and a count; never echo the matched value.

- [ ] **Step 9: Inspect final status and history**

```powershell
git status --short
git diff --check
git log --oneline --decorate -12
```

Expected: no unintended files; Tasks 1-8 each have one focused commit and Task 9 adds no commit unless it reproduces and fixes a tested defect. Do not push until the user explicitly requests a push.
