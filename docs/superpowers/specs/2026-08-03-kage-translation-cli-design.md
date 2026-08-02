# Kage Translation CLI Design

Date: 2026-08-03

## 1. Context

The current generic site translator will be replaced by a fork of
[`tamnd/kage`](https://github.com/tamnd/kage). Kage becomes the website capture,
offline serving, and packaging foundation. Translation is added as a separate,
native Go stage in the same command-line program.

The initial implementation targets the upstream `main` line represented by
commit `25a6ebe47ce03d2d104d7a89664237ef1f4e00fd`. It follows Kage's existing
package boundaries: `clone` captures a rendered offline mirror, `serve` previews
it, and `pack` produces portable artifacts.

## 2. Goals

- Provide a command-line-only website translation workflow.
- Preserve Kage's existing Chrome-based capture, offline serving, and packing.
- Translate an already-cloned mirror into a separate pure-Chinese mirror.
- Translate the main content by default, with CSS-selector and full-page modes.
- Preserve document structure, links, styles, images, code, commands, and URLs.
- Use DeepSeek through a small provider interface.
- Support page selection, caching, safe retries, and interruption recovery.
- Build as a single Windows command-line executable.

## 3. Non-goals

- No desktop or web GUI.
- No translation during `kage clone`.
- No modification of the source mirror.
- No bilingual output in the first version.
- No pricing, character-count, token-count, or request-count estimates.
- No provider other than DeepSeek in the first version.
- No automatic fallback to translating the entire page when main-content
  detection is uncertain.

## 4. User Workflow

The commands remain separate:

```powershell
kage clone https://example.com
kage translate <mirror-directory> --to zh-CN
kage serve <translated-directory>
kage pack <translated-directory>
```

Only `clone` and `translate` are required. `serve` and `pack` remain optional
Kage capabilities for previewing and distributing translated mirrors.

The translation command reads the source mirror and writes to
`<source-directory>-zh-CN` by default. `--out` selects another destination. The
source and destination must be different, and the destination must not be
inside the source tree.

## 5. Architecture

The fork adds one CLI command and a native Go translation package:

```text
cli/translate.go          Cobra command, flags, validation, terminal reporting
translate/
|-- runner.go             End-to-end workflow coordination
|-- pages.go              Page discovery, ordering, include/exclude filtering
|-- scope.go              Main-content detection and CSS selector handling
|-- segments.go           Protected extraction and HTML reconstruction
|-- provider.go           Translation provider interface and request models
|-- deepseek.go           DeepSeek HTTP implementation
|-- cache.go              Content-addressed translation cache
\-- state.go              Configuration, page state, reports, and resume logic
```

`clone` remains responsible only for capturing a mirror. `translate` operates
only on files already on disk. `serve` and `pack` require no translation-aware
behavior because the translated result remains a normal Kage mirror.

The provider boundary supports one operation: translate an ordered batch of
identified segments and return one translation for every identifier. The first
implementation supports DeepSeek only, while the boundary prevents provider
details from leaking into extraction, caching, or orchestration.

## 6. Command-line Interface

Base command:

```powershell
kage translate <mirror-directory> --to zh-CN
```

Supported first-version flags:

```text
--out <directory>          Translated mirror destination
--selector <css>           Explicit main-content selector
--scope main|all           Main-content mode or all-visible-text mode
--max-pages <number>       Maximum selected pages to translate
--include <path-pattern>   Include matching mirror paths; repeatable
--exclude <path-pattern>   Exclude matching mirror paths; repeatable
--glossary <yaml-or-json>  Optional terminology file
--model <model>            DeepSeek model; default deepseek-chat
--batch-size <number>      Maximum segments in one provider request
--workers <number>         Concurrent provider requests
```

`DEEPSEEK_API_KEY` is the only supported credential source. The key is held in
memory, never written to the mirror, configuration, cache, state, report, or
logs. The first version uses DeepSeek's fixed public API endpoint and does not
support a custom base URL.

The first successful run persists effective non-secret settings to
`_kage/translate/config.json`. Resumed runs must use compatible target language,
model, scope, selector, glossary version, and prompt version. Incompatible
settings fail before provider calls instead of mixing translations.

The terminal reports actual progress only: current page, completed page count,
cache hits, actual API requests, and failures. It does not perform or display
cost, token, character, or request estimates.

## 7. Page Discovery and Selection

`translate` scans regular `.html` files under the source mirror while excluding
Kage's reserved internal directory and unsafe filesystem entries. Pages are
processed in deterministic path order.

Selection is applied in this order:

1. Ignore Kage internal files and non-HTML files.
2. Apply repeated `--include` patterns when present.
3. Apply repeated `--exclude` patterns.
4. Apply `--max-pages` to the remaining deterministic list.

Patterns are matched against slash-normalized, mirror-relative paths. They use
glob syntax with `*` and `?` within one path component and `**` across path
components. An invalid pattern fails command validation before any provider
request.

Assets and unselected HTML pages are still copied so the translated mirror
retains the original link and resource structure. Only selected pages have
their text replaced.

## 8. Content Scope

The default is `--scope main`. The content root is chosen in this order:

1. The explicit `--selector`, when supplied.
2. Strong semantic candidates such as `main`, `article`, and recognized
   documentation content containers.
3. A conservative text-density and link-density heuristic.

If no candidate is reliable, the page is reported as failed with guidance to
use `--selector`. The workflow never silently broadens to the complete page.
`--scope all` explicitly translates all eligible visible text.

The first version supports the CSS selector subset needed for normal content
roots: tag, ID, class, descendant, and child selectors. Unsupported selector
syntax fails during command validation.

## 9. Segment Extraction and Reconstruction

Eligible headings, paragraphs, list items, descriptions, captions, and table
cells become translation segments. Inline links and emphasis are represented by
stable protected placeholders so the model receives natural block-level text
without receiving writable HTML. Translations are accepted only when every
required placeholder is present exactly once and every requested segment ID is
returned exactly once.

The following content is excluded by default:

- `script`, `style`, `code`, `pre`, `kbd`, and `samp`
- SVG and mathematical content
- elements hidden by an HTML `hidden` attribute, `aria-hidden="true"`, or an
  inline `display:none`/`visibility:hidden` declaration
- URL-shaped tokens, command flags, and identifiers inside protected code
  elements
- Kage metadata and internal files

The output replaces eligible source text with Chinese text. It does not retain
the original prose alongside the translation. Protected content and HTML
structure remain unchanged.

## 10. DeepSeek Provider

The DeepSeek implementation sends structured batches containing stable segment
IDs, protected source text, target language, glossary entries, and prompt
version. It uses `deepseek-chat` by default and permits a model override.

The glossary version is the SHA-256 digest of its canonical parsed content. The
prompt version is a constant owned by the binary and changes whenever prompt or
response semantics change.

Responses must be valid structured data with a one-to-one ID mapping. Missing,
duplicate, unknown, or malformed translations fail the affected batch. Provider
errors are sanitized before they cross into logs or reports.

Timeouts, rate limits, and transient server errors receive at most three retries
with exponential backoff and jitter. Authentication and request-validation
errors stop the run immediately. New provider requests stop when cancellation
is observed. The reported API-request count includes every HTTP attempt,
including retries.

## 11. Cache, State, and Resume

The destination stores translation metadata under `_kage/translate/`:

```text
_kage/translate/
|-- config.json
|-- state.json
|-- report.json
\-- cache/
    \-- <content-addressed entries>
```

A cache key includes normalized source content, target language, provider,
model, prompt version, and glossary version. Cache entries are written
atomically and never contain credentials. Repeated text across pages therefore
requires one successful translation.

Page state follows:

```text
pending -> extracted -> translated -> written
                         |
                         +-> failed
```

State files and translated pages use temporary-file-plus-atomic-replace writes.
Each successful translated segment is cached before its page is committed. A
resumed command skips current written pages, uses cached segments, and retries
unfinished or failed pages. A written page is current only when its recorded
source-file hash, configuration fingerprint, and destination-file hash still
match; otherwise it is processed again.

Pressing Ctrl+C stops scheduling new requests, lets already-returned results be
recorded safely, persists state, and exits with code 130.

## 12. Output Construction and Filesystem Safety

The original mirror is treated as read-only. The translated destination is
constructed as a normal independent Kage mirror. In the first version,
unchanged files are copied rather than hard-linked so the destination does not
share mutable filesystem state with the source.

All discovered paths must be regular files or directories beneath the resolved
source root. Symlinks, junction escapes, path traversal, and output/source
overlap fail closed. Each translated HTML page is written to a temporary sibling
and atomically replaces only its destination counterpart.

## 13. Error Handling and Reports

A page-level extraction, translation, validation, or write failure does not
stop unrelated pages. Fatal configuration, credential, state-corruption, or
filesystem-safety failures stop the run before further provider calls.

Exit codes are:

```text
0    All selected pages succeeded
1    Fatal configuration, credential, or workflow error
2    Run completed with one or more failed pages
130  User cancellation
```

`_kage/translate/report.json` records selected, succeeded, and failed pages;
cache hits; actual API requests; and sanitized failure classifications. It does
not record source prose, translated prose, provider payloads, or secrets.

## 14. Verification

The first version is verified with focused coverage:

1. Unit tests for page selection, selector handling, content heuristics,
   exclusions, placeholder preservation, cache keys, path confinement, provider
   response validation, retry classification, and secret redaction.
2. An integration test using local HTML fixtures and a fake translation provider
   to exercise scanning, translation, caching, resume, and output generation.
3. Existing Kage tests to ensure `clone`, `serve`, and `pack` behavior remains
   intact.
4. A Windows command-line executable build.
5. One real single-page website translation using DeepSeek after local tests and
   build succeed.

The real test is intentionally limited to one page. It verifies that the
translated mirror is pure Chinese in eligible prose, protected code is
unchanged, links and assets remain usable, rerunning uses the cache, and the
result works with `kage serve` and `kage pack`.

## 15. Completion Criteria

The feature is complete when:

- `clone -> translate -> serve` produces a browsable pure-Chinese offline site.
- Translation defaults to conservative main-content scope.
- CSS selector, full-page mode, page limits, and path filters work.
- Code and protected inline markup survive unchanged.
- The original mirror remains byte-for-byte untouched by translation.
- Interrupted work resumes without retranslating valid cached segments.
- Partial page failures are reported without corrupting successful output.
- Secrets cannot be found in persisted files or normal error output.
- The translated mirror can be served and packed by Kage.
- The fork builds as a single Windows CLI executable.

## 16. Toolchain Setup

The target machine does not currently have Go installed. Toolchain installation
is deferred until implementation begins. The implementation workflow will first
re-check the machine, then install the Go version required by the selected Kage
revision. No Go installation is part of this design-only change.
