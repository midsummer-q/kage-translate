# Kage Translation CLI Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** Build a native Go `kage translate` command that turns an existing Kage mirror into a resumable, cache-backed, pure-Chinese offline mirror using DeepSeek.

**Architecture:** Keep Kage's `clone`, `serve`, and `pack` packages unchanged and add an independent `translate` package that reads one mirror and writes another. The package discovers selected HTML pages, identifies conservative content roots, protects HTML structure while translating text-node groups, persists cache and state atomically, and exposes one orchestration entrypoint to a thin Cobra command.

**Tech Stack:** Go 1.26.5, Cobra/Fang, `golang.org/x/net/html`, `github.com/andybalholm/cascadia`, `github.com/bmatcuk/doublestar/v4`, DeepSeek Chat Completions HTTP API, Go `httptest`.

## Global Constraints

- Base implementation on `tamnd/kage` commit `25a6ebe47ce03d2d104d7a89664237ef1f4e00fd`.
- Work in `C:\Users\17761\Desktop\learncpp\.worktrees\kage-translation-cli` on branch `codex/kage-translation-cli`.
- Install Go 1.26.5 as a workspace-local toolchain under `C:\Users\17761\Desktop\learncpp\.tools\go1.26.5`; do not require a machine-wide Go installation.
- Keep the source mirror read-only and reject destination/source overlap, symlinks, junction escapes, and path traversal.
- Keep `clone`, `serve`, and `pack` behavior compatible with upstream Kage.
- Implement a CLI only; do not add a desktop or web GUI.
- Translate pure-Chinese eligible prose by default; do not create bilingual output.
- Translate conservative main content by default; require `--scope all` for whole-page visible text.
- Read credentials only from `DEEPSEEK_API_KEY`; never persist or log the key.
- Do not display price, token, character, or future request-count estimates.
- Treat a one-page live DeepSeek test as the final online check; do not translate a whole site during verification.
- Use test-first implementation and make one focused commit per task.

---

## File Map

New package files in the Kage fork:

```text
translate/config.go         User-visible configuration and validation
translate/pages.go          Safe HTML discovery and glob selection
translate/scope.go          CSS and automatic content-root selection
translate/segments.go       Text-node grouping, protection, and reconstruction
translate/glossary.go       YAML/JSON glossary parsing and digesting
translate/cache.go          Content-addressed atomic cache
translate/state.go          Config snapshot, per-page state, and report
translate/provider.go       Provider interface and batch result types
translate/deepseek.go       DeepSeek HTTP client, retries, and response checks
translate/copy.go           Safe independent mirror construction
translate/runner.go         Page workflow, concurrency, resume, and progress
translate/*_test.go         Focused unit and integration tests
cli/translate.go            Cobra flags, environment key, progress, summary
cli/exit.go                 Typed process exit-code mapping
cli/translate_test.go       Command validation and exit behavior
```

Modified upstream files:

```text
cli/root.go                 Register `translate` and preserve typed exit codes
README.md                   Document clone/translate/serve/pack workflow
go.mod / go.sum             Add Cascadia, doublestar, and YAML dependencies
```

The YAML dependency is `gopkg.in/yaml.v3`. JSON uses Go's standard library.

---

### Task 1: Bootstrap the Kage Fork and Go Toolchain

**Files:**
- Create repository: `C:\Users\17761\Desktop\learncpp\.worktrees\kage-translation-cli`
- Create toolchain: `C:\Users\17761\Desktop\learncpp\.tools\go1.26.5`
- Create: `docs/superpowers/specs/2026-08-03-kage-translation-cli-design.md`
- Create: `docs/superpowers/plans/2026-08-03-kage-translation-cli.md`

**Interfaces:**
- Consumes: upstream commit `25a6ebe47ce03d2d104d7a89664237ef1f4e00fd`.
- Produces: clean branch `codex/kage-translation-cli` and a verified `go1.26.5` command used by every later task.

- [ ] **Step 1: Clone and pin upstream Kage**

```powershell
git clone https://github.com/tamnd/kage.git C:\Users\17761\Desktop\learncpp\.worktrees\kage-translation-cli
git -C C:\Users\17761\Desktop\learncpp\.worktrees\kage-translation-cli switch --detach 25a6ebe47ce03d2d104d7a89664237ef1f4e00fd
git -C C:\Users\17761\Desktop\learncpp\.worktrees\kage-translation-cli switch -c codex/kage-translation-cli
```

Expected: `git rev-parse HEAD` prints the pinned SHA and `git status --short` is empty.

- [ ] **Step 2: Install the exact portable Go toolchain**

Fetch `https://go.dev/dl/?mode=json&include=all`, select the `go1.26.5.windows-amd64.zip` record, verify the downloaded archive against its published SHA-256, and extract the archive so this exists:

```text
C:\Users\17761\Desktop\learncpp\.tools\go1.26.5\go\bin\go.exe
```

Run:

```powershell
& C:\Users\17761\Desktop\learncpp\.tools\go1.26.5\go\bin\go.exe version
```

Expected: `go version go1.26.5 windows/amd64`.

- [ ] **Step 3: Copy the approved spec and this plan into the fork**

Use `apply_patch` to create the same two Markdown documents beneath the fork's
`docs/superpowers/` directory. Do not copy them with a shell write command.

- [ ] **Step 4: Run the upstream short baseline**

```powershell
$env:GOTOOLCHAIN='local'
& C:\Users\17761\Desktop\learncpp\.tools\go1.26.5\go\bin\go.exe test -short ./...
```

Expected: all upstream short tests pass before translation code exists.

- [ ] **Step 5: Commit the imported design records**

```powershell
git add docs/superpowers/specs/2026-08-03-kage-translation-cli-design.md docs/superpowers/plans/2026-08-03-kage-translation-cli.md
git commit -m "docs: design translation CLI"
```

---

### Task 2: Configuration, Safe Page Discovery, and Selection

**Files:**
- Create: `translate/config.go`
- Create: `translate/config_test.go`
- Create: `translate/pages.go`
- Create: `translate/pages_test.go`
- Modify: `go.mod`
- Modify: `go.sum`

**Interfaces:**
- Produces:

```go
package translate

type Scope string

const (
    ScopeMain Scope = "main"
    ScopeAll  Scope = "all"
)

type Config struct {
    SourceDir     string
    OutDir        string
    TargetLanguage string
    Selector      string
    Scope         Scope
    MaxPages      int
    Include       []string
    Exclude       []string
    GlossaryPath  string
    Model         string
    BatchSize     int
    Workers       int
    Reserved      string
}

func DefaultConfig(source string) Config
func (c Config) Validate() error

type Page struct {
    RelPath    string
    SourcePath string
    DestPath   string
    SourceHash string
}

func DiscoverPages(cfg Config) ([]Page, error)
```

- [ ] **Step 1: Write failing configuration tests**

Create table tests that assert:

```go
func TestDefaultConfig(t *testing.T) {
    cfg := DefaultConfig(`C:\mirrors\example.com`)
    if cfg.OutDir != `C:\mirrors\example.com-zh-CN` { t.Fatalf("out=%q", cfg.OutDir) }
    if cfg.TargetLanguage != "zh-CN" || cfg.Scope != ScopeMain { t.Fatalf("defaults=%+v", cfg) }
    if cfg.Model != "deepseek-chat" || cfg.BatchSize != 20 || cfg.Workers != 3 { t.Fatalf("defaults=%+v", cfg) }
}

func TestConfigRejectsOverlappingRoots(t *testing.T) {
    cfg := DefaultConfig(t.TempDir())
    cfg.OutDir = filepath.Join(cfg.SourceDir, "translated")
    if err := cfg.Validate(); err == nil { t.Fatal("expected overlap error") }
}
```

Also cover blank target language, invalid scope, non-positive batch/workers,
negative max pages, invalid glob syntax, same source/output, output parent of
source, and a missing source directory.

- [ ] **Step 2: Run tests and verify failure**

```powershell
go test ./translate -run 'Test(DefaultConfig|Config)' -v
```

Expected: FAIL because the package and types do not exist.

- [ ] **Step 3: Implement `Config` and validation**

Use `filepath.Abs`, `filepath.EvalSymlinks`, and `os.Stat` to resolve the source.
Resolve the destination through its nearest existing parent and reject equal,
ancestor, or descendant source/output relationships. Validate include/exclude
patterns with `doublestar.ValidatePattern` before any filesystem copy or API
request.

- [ ] **Step 4: Write failing page-discovery tests**

Fixtures must include ordinary HTML, assets, `_kage/state.json`, nested paths,
an included/excluded page, and a symlink or Windows junction when the platform
allows it. Assert deterministic slash-relative ordering, SHA-256 source hashes,
`**` matching, exclusion precedence, and `MaxPages` application after filters.

```go
pages, err := DiscoverPages(cfg)
if err != nil { t.Fatal(err) }
got := []string{pages[0].RelPath, pages[1].RelPath}
want := []string{"guide/index.html", "guide/setup.html"}
if !reflect.DeepEqual(got, want) { t.Fatalf("got %v want %v", got, want) }
```

- [ ] **Step 5: Implement safe deterministic discovery**

Walk with `filepath.WalkDir`, reject symlinks, include regular `.html` files
case-insensitively, skip `cfg.Reserved`, normalize paths with `filepath.ToSlash`,
filter with doublestar, sort, apply `MaxPages`, and hash each selected file.

- [ ] **Step 6: Run focused tests and tidy dependencies**

```powershell
go test ./translate -run 'Test(DefaultConfig|Config|DiscoverPages)' -v
go mod tidy
go test -short ./...
```

Expected: all pass.

- [ ] **Step 7: Commit**

```powershell
git add translate/config.go translate/config_test.go translate/pages.go translate/pages_test.go go.mod go.sum
git commit -m "feat: validate translation inputs and select pages"
```

---

### Task 3: Main-content and CSS Scope Selection

**Files:**
- Create: `translate/scope.go`
- Create: `translate/scope_test.go`
- Modify: `go.mod`
- Modify: `go.sum`

**Interfaces:**
- Consumes: `Config.Scope`, `Config.Selector`.
- Produces:

```go
var ErrContentScope = errors.New("content root could not be identified; use --selector")

func ValidateSelector(selector string) error
func FindContentRoots(doc *html.Node, cfg Config) ([]*html.Node, error)
```

- [ ] **Step 1: Write failing selector and semantic-root tests**

Use table fixtures for explicit `#content`, `.manual article`, child selectors,
an invalid selector, an unsupported attribute/pseudo-class selector, `<main>`,
`<article>`, `[role=main]`, and `ScopeAll`. Assert an explicit selector with zero
matches returns a sanitized error and never falls back to all-page scope.

```go
roots, err := FindContentRoots(parseHTML(t, `<main><p>`+longText+`</p></main>`), DefaultConfig("x"))
if err != nil { t.Fatal(err) }
if len(roots) != 1 || roots[0].Data != "main" { t.Fatalf("roots=%v", roots) }
```

- [ ] **Step 2: Run tests and verify failure**

```powershell
go test ./translate -run 'TestFindContentRoots' -v
```

Expected: FAIL because `FindContentRoots` is undefined.

- [ ] **Step 3: Implement explicit and semantic selection**

Validate the user selector with a small tokenizer that permits only tag, ID,
class, descendant, and `>` child syntax; then compile it with Cascadia. Reject
attribute selectors, pseudo-classes, commas, and sibling combinators before any
copy or provider work. For automatic mode, prefer one visible `main`, then one
visible `article`, then one visible `[role=main]`. Ignore nodes hidden by
`hidden`, `aria-hidden="true"`, or inline `display:none` / `visibility:hidden`
declarations.

- [ ] **Step 4: Write failing heuristic tests**

Create one page with link-heavy navigation and a 200-character prose container,
one ambiguous page with two equally weak candidates, and one page with fewer
than 80 visible prose characters. Assert the prose container wins and the weak
or ambiguous pages return `ErrContentScope`.

- [ ] **Step 5: Implement conservative heuristic scoring**

Consider `div`, `section`, and `td` candidates. Compute visible text characters,
link text characters, paragraph count, and heading count. Require at least 80
visible characters and score `textChars - 2*linkChars + 40*paragraphs +
20*headings`. Require the winner to exceed the runner-up by at least 20 percent;
otherwise return `ErrContentScope`.

- [ ] **Step 6: Run focused and short suites**

```powershell
go test ./translate -run 'TestFindContentRoots' -v
go mod tidy
go test -short ./...
```

- [ ] **Step 7: Commit**

```powershell
git add translate/scope.go translate/scope_test.go go.mod go.sum
git commit -m "feat: select conservative translation content roots"
```

---

### Task 4: Protected Segment Extraction and HTML Reconstruction

**Files:**
- Create: `translate/segments.go`
- Create: `translate/segments_test.go`

**Interfaces:**
- Consumes: roots from `FindContentRoots`.
- Produces:

```go
type Segment struct {
    ID   string `json:"id"`
    Text string `json:"text"`
}

type SegmentDocument struct { /* private node bindings */ }

func ExtractSegments(doc *html.Node, roots []*html.Node) (*SegmentDocument, []Segment, error)
func (d *SegmentDocument) Apply(translations map[string]string) error
func (d *SegmentDocument) Render() ([]byte, error)
```

- [ ] **Step 1: Write failing extraction tests**

Use a paragraph containing plain text, `<a>`, `<strong>`, inline `<code>`, a URL,
and a hidden span. Assert one block segment provides sentence context, eligible
text nodes use paired markers such as `[[KAGE_T0]]...[[/KAGE_T0]]`, protected
inline content uses exact markers such as `[[KAGE_P0]]`, and `code`, URL, and
hidden text never become writable translation fields.

- [ ] **Step 2: Run and verify failure**

```powershell
go test ./translate -run 'TestExtractSegments' -v
```

- [ ] **Step 3: Implement block grouping and protected markers**

Create one document-title segment plus segments for headings, paragraphs, list
items, `dt`, `dd`, captions, and table cells. Include the `<title>` even though it
is outside the selected body roots. Group eligible descendant text nodes into
one segment, surrounding each writable node with a unique paired text marker.
Represent excluded inline subtrees and URL-shaped tokens with protected markers.
Skip `script`, `style`, `code`, `pre`, `kbd`, `samp`, `svg`, `math`, and hidden
subtrees.

- [ ] **Step 4: Write failing reconstruction tests**

Assert `Apply` rejects missing IDs, unknown IDs, duplicate or missing markers,
changed protected markers, and text outside paired markers. Assert a valid
Chinese response updates link and emphasis text while code, attributes, element
order, and document structure remain unchanged.

```go
err := sd.Apply(map[string]string{"seg-000001": translatedWithAllMarkers})
if err != nil { t.Fatal(err) }
out, err := sd.Render()
if err != nil { t.Fatal(err) }
if !bytes.Contains(out, []byte("中文说明")) || !bytes.Contains(out, []byte("printf")) { t.Fatal(string(out)) }
```

- [ ] **Step 5: Implement strict application and rendering**

Parse marker sequences without regular-expression backtracking, require every
expected marker exactly once, update only bound text nodes, and render with
`html.Render`. Reject provider output before mutating any node by validating the
entire translation map first.

- [ ] **Step 6: Run tests**

```powershell
go test ./translate -run 'Test(ExtractSegments|SegmentDocument)' -v
go test -short ./...
```

- [ ] **Step 7: Commit**

```powershell
git add translate/segments.go translate/segments_test.go
git commit -m "feat: protect HTML structure during translation"
```

---

### Task 5: Glossary and Content-addressed Cache

**Files:**
- Create: `translate/glossary.go`
- Create: `translate/glossary_test.go`
- Create: `translate/cache.go`
- Create: `translate/cache_test.go`
- Modify: `go.mod`
- Modify: `go.sum`

**Interfaces:**
- Produces:

```go
type Glossary struct {
    Terms  map[string]string
    Digest string
}

func LoadGlossary(path string) (Glossary, error)

type CacheKeyInput struct {
    Source, TargetLanguage, Provider, Model, PromptVersion, GlossaryDigest string
}

type Cache struct { /* private root */ }
func NewCache(root string) *Cache
func CacheKey(in CacheKeyInput) string
func (c *Cache) Get(key string) (string, bool, error)
func (c *Cache) Put(key, translation string) error
```

- [ ] **Step 1: Write failing glossary tests**

Assert YAML and JSON maps produce the same sorted term map and SHA-256 digest,
duplicate/blank terms fail, absent path returns an empty glossary with a stable
digest, and malformed documents fail without echoing their full content.

- [ ] **Step 2: Implement canonical glossary parsing**

Parse JSON with `encoding/json` and YAML with `yaml.v3`, normalize to
`map[string]string`, trim keys/values, sort keys, encode canonical JSON, and hash
that JSON. Do not preserve comments or raw input in state.

- [ ] **Step 3: Write failing cache tests**

Assert every cache-key field changes the digest, entries round-trip as UTF-8,
missing entries return `(value="", ok=false, err=nil)`, corrupt entries fail,
and concurrent puts for the same key produce one valid regular file.

- [ ] **Step 4: Implement sharded atomic cache**

Store each entry as `_kage/translate/cache/<first-two-hex>/<sha256>.json` with
schema version, key, and translation. Write a same-directory temporary file,
`Sync`, close, and atomically rename. Refuse symlinks and non-regular entries.

- [ ] **Step 5: Run tests and tidy**

```powershell
go test ./translate -run 'Test(LoadGlossary|Cache)' -v
go mod tidy
go test -short ./...
```

- [ ] **Step 6: Commit**

```powershell
git add translate/glossary.go translate/glossary_test.go translate/cache.go translate/cache_test.go go.mod go.sum
git commit -m "feat: add glossary and translation cache"
```

---

### Task 6: Atomic Configuration, Page State, and Reports

**Files:**
- Create: `translate/state.go`
- Create: `translate/state_test.go`

**Interfaces:**
- Produces:

```go
type PageStatus string
const (
    StatusPending    PageStatus = "pending"
    StatusExtracted  PageStatus = "extracted"
    StatusTranslated PageStatus = "translated"
    StatusWritten    PageStatus = "written"
    StatusFailed     PageStatus = "failed"
)

type PageState struct {
    RelPath, SourceHash, ConfigFingerprint, OutputHash, Failure string
    Status PageStatus
}

type RunState struct {
    SchemaVersion int
    Pages map[string]PageState
}

type Report struct {
    Selected, Succeeded, Failed []string
    CacheHits, APIRequests int
    Cancelled bool
}

type ConfigSnapshot struct {
    SchemaVersion int
    TargetLanguage, Provider, Model, PromptVersion string
    Scope Scope
    Selector, GlossaryDigest, Fingerprint string
}

func ConfigFingerprint(cfg Config, glossary Glossary) string
func LoadConfigSnapshot(root string) (ConfigSnapshot, bool, error)
func SaveConfigSnapshot(root string, snapshot ConfigSnapshot) error
func LoadRunState(root string) (RunState, error)
func SaveRunState(root string, state RunState) error
func SaveReport(root string, report Report) error
```

- [ ] **Step 1: Write failing persistence tests**

Test missing-state and missing-snapshot defaults, deterministic config
fingerprints, config snapshot compatibility, atomic round-trips, invalid state
transitions, corrupt/oversized JSON, symlinks, output-hash verification,
sanitized failures, and report omission of source text, translation text, and a
sentinel API key.

- [ ] **Step 2: Run and verify failure**

```powershell
go test ./translate -run 'Test(ConfigFingerprint|RunState|Report)' -v
```

- [ ] **Step 3: Implement bounded strict JSON persistence**

Use schema version 1, `json.Decoder.DisallowUnknownFields`, a 1 MiB maximum for
the configuration snapshot, a 16 MiB maximum for state, and a 4 MiB maximum for
reports. Sort report paths. Persist only sanitized failure classes such as
`content_scope`, `provider`, `response_validation`, and `write`; do not persist
raw provider bodies or document text. Enforce only the documented forward state
transitions and permit `failed` to restart from `pending` on a resumed run.

- [ ] **Step 4: Implement current-page verification**

Add a private helper that treats a `written` page as current only if source hash
and config fingerprint match and the destination is a regular file whose
SHA-256 equals `OutputHash`.

- [ ] **Step 5: Run tests**

```powershell
go test ./translate -run 'Test(ConfigFingerprint|RunState|Report)' -v
go test -short ./...
```

- [ ] **Step 6: Commit**

```powershell
git add translate/state.go translate/state_test.go
git commit -m "feat: persist resumable translation state"
```

---

### Task 7: DeepSeek Provider and Retry Policy

**Files:**
- Create: `translate/provider.go`
- Create: `translate/deepseek.go`
- Create: `translate/deepseek_test.go`

**Interfaces:**
- Produces:

```go
const PromptVersion = "kage-translate-v1"

type BatchResult struct {
    Translations map[string]string
    APIRequests  int
}

type Provider interface {
    Translate(ctx context.Context, segments []Segment, target string, glossary Glossary) (BatchResult, error)
}

type DeepSeekOptions struct {
    APIKey, Model, Endpoint string
    Client *http.Client
    Sleep func(context.Context, time.Duration) error
    Jitter func(time.Duration) time.Duration
}

func NewDeepSeekProvider(opts DeepSeekOptions) (Provider, error)
```

The CLI always passes endpoint `https://api.deepseek.com/chat/completions`; the
option remains injectable for `httptest` only.

- [ ] **Step 1: Write failing request/response tests**

Use `httptest.Server` to assert bearer authentication, `deepseek-chat`, JSON-only
response instruction, target language, glossary terms, stable IDs, and no HTML.
Return a structured response and assert the exact ID map and `APIRequests == 1`.

- [ ] **Step 2: Implement one-attempt request and strict parsing**

Use `net/http` with a 60-second client timeout. Limit response bodies to 8 MiB.
Decode the DeepSeek envelope, then strict-decode assistant content shaped as:

```json
{"translations":[{"id":"seg-000001","text":"..."}]}
```

Reject missing, duplicate, or unknown IDs and empty translations.

- [ ] **Step 3: Write failing retry and secrecy tests**

Cover 429 with `Retry-After`, 500 then success, timeout, 400, 401, malformed JSON,
cancellation during backoff, and three exhausted transient retries. Assert 400
and 401 make one request, transient errors make at most four total attempts
(initial plus three retries), and neither errors nor logs contain a sentinel key
or raw response body.

- [ ] **Step 4: Implement classified retries**

Retry only 408, 429, 500, 502, 503, 504, and transport timeouts. Use exponential
delays starting at 500 ms, cap at 8 seconds, add bounded jitter, honor a valid
shorter `Retry-After`, and use the injected context-aware sleep. Return sanitized
typed errors for authentication, request validation, transient exhaustion, and
response validation.

- [ ] **Step 5: Run tests**

```powershell
go test ./translate -run 'TestDeepSeek' -v
go test -short ./...
```

- [ ] **Step 6: Commit**

```powershell
git add translate/provider.go translate/deepseek.go translate/deepseek_test.go
git commit -m "feat: add secure DeepSeek translation provider"
```

---

### Task 8: Safe Mirror Copy and Translation Runner

**Files:**
- Create: `translate/copy.go`
- Create: `translate/copy_test.go`
- Create: `translate/runner.go`
- Create: `translate/runner_test.go`

**Interfaces:**
- Consumes: Tasks 2-7 public interfaces.
- Produces:

```go
type Event struct {
    Stage, RelPath string
    Completed, Total, CacheHits, APIRequests, Failed int
}

type Result struct {
    OutDir string
    Report Report
}

type EmitFunc func(Event)

func Run(ctx context.Context, cfg Config, provider Provider, emit EmitFunc) (Result, error)
```

- [ ] **Step 1: Write failing safe-copy tests**

Assert a source fixture copies into an independent destination, Kage assets and
unselected pages remain byte-identical, `_kage/translate` from a source is not
copied, destination changes do not change source files, and symlink/junction or
special-file inputs fail before creating translated output.

- [ ] **Step 2: Implement independent mirror copy**

Walk regular files and directories beneath the resolved source. Copy bytes with
bounded buffers and preserved readable permissions. Skip source translation
metadata. Use destination sibling temporary files and atomic rename. Never use
hard links.

- [ ] **Step 3: Write a failing end-to-end fake-provider test**

The fixture must include two selected HTML pages with repeated prose, one asset,
one unselected HTML page, and code. A deterministic fake provider returns valid
marker-preserving Chinese. Assert:

- two selected pages become Chinese;
- code and attributes remain unchanged;
- the unselected page and asset are copied unchanged;
- repeated segments produce cache hits;
- state reaches `written` and report counts match actual calls;
- source-tree hashes are identical before and after.

- [ ] **Step 4: Implement the sequential runner**

First validate config and `ValidateSelector(cfg.Selector)`, load glossary,
discover pages, copy the mirror, load or create compatible state, and create the
cache. For each page: verify current state, parse HTML, find roots, extract
segments, resolve cached segments, batch uncached segments, call the provider,
cache validated results, apply all translations, atomically write HTML, hash
output, persist written state, and emit an event. Continue after page-level
failures and save a report.

- [ ] **Step 5: Write failing resume/cancellation tests**

Cancel after the first provider batch and assert state/report are valid; rerun
and assert cached segments are not requested again. Modify one source page and
assert only that page is reprocessed. Corrupt one destination page and assert
its output hash forces repair. Change model/selector/glossary and assert a
configuration mismatch occurs before provider calls.

- [ ] **Step 6: Add bounded worker concurrency**

Use `cfg.Workers` page workers and keep each provider batch at or below
`cfg.BatchSize`. Protect aggregate counts and state writes, preserve deterministic
report ordering, stop scheduling on cancellation or fatal errors, and allow
already-completed validated batches to enter the cache.

- [ ] **Step 7: Run focused and race tests**

```powershell
go test ./translate -run 'Test(CopyMirror|Run)' -v
go test -race ./translate
go test -short ./...
```

- [ ] **Step 8: Commit**

```powershell
git add translate/copy.go translate/copy_test.go translate/runner.go translate/runner_test.go
git commit -m "feat: translate mirrors with resume and progress"
```

---

### Task 9: Cobra Command, Progress, and Exit Codes

**Files:**
- Create: `cli/translate.go`
- Create: `cli/translate_test.go`
- Create: `cli/exit.go`
- Create: `cli/exit_test.go`
- Modify: `cli/root.go`

**Interfaces:**
- Consumes: `translate.DefaultConfig`, `translate.NewDeepSeekProvider`, and
  `translate.Run`.
- Produces:

```go
func newTranslateCmd() *cobra.Command

type ExitError struct {
    Code int
    Err  error
}

func (e *ExitError) Error() string
func (e *ExitError) Unwrap() error
func (e *ExitError) ExitCode() int
```

- [ ] **Step 1: Write failing CLI flag tests**

Construct `newTranslateCmd`, set arguments without executing network work, and
assert the full flag surface and defaults: `--to zh-CN`, `--scope main`,
`--max-pages 0`, repeatable include/exclude, glossary, model `deepseek-chat`,
batch size 20, workers 3, and optional out/selector. Assert invalid values fail
before checking `DEEPSEEK_API_KEY`.

- [ ] **Step 2: Implement flag binding and configuration**

Add `translateFlags`, map flags to `translate.Config`, validate it, read
`DEEPSEEK_API_KEY`, reject blank keys with `ExitError{Code:1}`, construct the
fixed-endpoint provider, call `translate.Run`, print actual progress to stderr,
and print the destination plus succeeded/failed/cache/API counts.

- [ ] **Step 3: Write failing exit-code tests**

Assert all-success maps to 0, fatal errors to 1, report failures to 2, and
`context.Canceled` to 130. Assert the sentinel API key never appears in captured
stdout/stderr or returned error strings.

- [ ] **Step 4: Implement typed exit mapping in `cli/root.go`**

Register `newTranslateCmd()`. After `fang.Execute`, use `errors.As` for an
interface `{ ExitCode() int }`; return its code and otherwise return 1. Ensure
normal help/version behavior remains 0.

- [ ] **Step 5: Run CLI and existing tests**

```powershell
go test ./cli -run 'Test(Translate|Exit)' -v
go test -short ./...
```

- [ ] **Step 6: Commit**

```powershell
git add cli/translate.go cli/translate_test.go cli/exit.go cli/exit_test.go cli/root.go
git commit -m "feat: expose kage translate command"
```

---

### Task 10: User Documentation and Offline Compatibility

**Files:**
- Modify: `README.md`
- Create: `docs/translation.md`
- Create: `translate/compatibility_test.go`

**Interfaces:**
- Consumes: completed CLI.
- Produces: user-facing clone/translate/serve/pack instructions and executable
  compatibility checks.

- [ ] **Step 1: Write failing compatibility tests**

Create a translated fixture via a fake provider, start the existing static
handler used by `serve` against the destination, fetch translated HTML and an
asset, then pack the destination to ZIM and read the same entries back. Assert
Chinese prose and unchanged assets in both paths.

- [ ] **Step 2: Run and verify failure**

```powershell
go test ./translate -run 'TestTranslatedMirrorCompatibility' -v
```

Expected: PASS if the translated mirror is already a normal Kage mirror. If it
fails, reduce the incompatibility to the smallest failing translation-side test
before changing production code.

- [ ] **Step 3: Complete compatibility integration**

Adapt only translation-side metadata or fixture setup if required. Do not add
translation-specific branches to `serve` or `pack`; the translated destination
must remain a normal mirror.

- [ ] **Step 4: Document exact Windows usage**

Add examples for setting `DEEPSEEK_API_KEY`, cloning a limited test mirror,
translating all selected pages, using `--selector`, using `--scope all`, limiting
and filtering pages, resuming, reading `report.json`, serving, and packing.
State explicitly that the source mirror is never modified and that API keys are
not stored.

- [ ] **Step 5: Run documentation-adjacent tests**

```powershell
go test ./translate -run 'TestTranslatedMirrorCompatibility' -v
go test -short ./...
```

- [ ] **Step 6: Commit**

```powershell
git add README.md docs/translation.md translate/compatibility_test.go
git commit -m "docs: explain website translation workflow"
```

---

### Task 11: Final Verification and One-page Live Test

**Files:**
- Create ignored local results under: `reports/translation-live-test/`
- Modify source only if a verified defect is found and covered by a failing test.

**Interfaces:**
- Consumes: completed Kage translation CLI.
- Produces: verified Windows executable and one real translated page.

- [ ] **Step 1: Run formatting, vet, and the short suite**

```powershell
gofmt -w cli translate
go vet ./...
go test -short ./...
go test -race ./translate ./cli
```

Expected: all commands pass.

- [ ] **Step 2: Build the Windows CLI**

```powershell
$env:CGO_ENABLED='0'
go build -trimpath -o bin\kage.exe .\cmd\kage
.\bin\kage.exe translate --help
```

Expected: one `kage.exe`; help lists the approved translation options without an
API-key flag.

- [ ] **Step 3: Run one local fake-provider acceptance pass**

Run the integration fixture through the built command's internal test harness,
then assert source hashes unchanged, translated HTML contains Chinese, code is
unchanged, second run makes zero provider calls, and `serve`/`pack` outputs are
readable.

- [ ] **Step 4: Run one real-page DeepSeek test**

Use the user's authorized `DEEPSEEK_API_KEY` from the existing local environment
without printing it. Clone at most one page from the selected public test site,
translate at most that one page, and store output under ignored `reports/`.
Record only page counts, actual requests, cache hits, sanitized failures, output
path, and file hashes.

- [ ] **Step 5: Verify credential absence**

Search the fork, built artifacts' adjacent reports, state, cache, logs, and
translated output for the exact in-memory key without printing the key. Report
only `secret_findings=0` or a count and sanitized paths.

- [ ] **Step 6: Review final diff and history**

```powershell
git status --short
git diff --check
git log --oneline --decorate -12
```

Expected: clean worktree and one focused commit for each implementation task.
