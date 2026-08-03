---
title: "CLI reference"
description: "Every kage command and flag."
weight: 10
---

```
kage [command] [flags]
```

Four commands: `clone` fetches a site into an offline folder, `serve` previews
one, `pack` collapses a mirror into a single file, and `open` serves a packed
file. Run `kage <command> --help` for the canonical, up-to-date list.

## kage clone

```
kage clone <url> [flags]
```

Renders each page in headless Chrome, strips all JavaScript, localises CSS,
images, and fonts, and writes a browsable mirror to `<out>/<host>/`.

### Output

| Flag | Default | Meaning |
|------|---------|---------|
| `-o, --out` | `$HOME/data/kage` | Output root; the mirror lands in `<out>/<host>/` |
| `--reserved` | `_kage` | Reserved directory name for assets and crawl state |
| `-f, --force` | `false` | Delete any existing mirror for the host before crawling |
| `--refresh` | `false` | Re-render every page in place to pull in changed content |
| `--no-resume` | `false` | Do not read or write resume state |

### Scope

| Flag | Default | Meaning |
|------|---------|---------|
| `-p, --max-pages` | `0` | Stop after N pages (0 = unlimited) |
| `-d, --max-depth` | `0` | Link-follow depth cap (0 = unlimited) |
| `--scope-prefix` | | Only crawl pages whose path starts with this prefix |
| `--subdomains` | `false` | Treat subdomains of the seed host as in scope |
| `--exclude` | | Path prefixes to skip (repeatable) |
| `--traversal` | `bfs` | Frontier order: `bfs` or `dfs` |

### Politeness

| Flag | Default | Meaning |
|------|---------|---------|
| `--no-robots` | `false` | Ignore `robots.txt` |
| `--crawl-delay` | `0s` | Override robots.txt `Crawl-delay` between page starts (0 = use robots.txt) |
| `--no-sitemap` | `false` | Do not seed URLs from `sitemap.xml` |
| `--user-agent` | Chrome UA | User-Agent for asset and robots fetches |

### Rendering

| Flag | Default | Meaning |
|------|---------|---------|
| `--scroll` | `false` | Auto-scroll each page to trigger lazy loading |
| `--settle` | `1.5s` | Network-idle quiet period before snapshotting the DOM |
| `--render-timeout` | `30s` | Hard cap per page render |
| `--headful` | `false` | Run Chrome with a visible window (debugging) |
| `--chrome` | | Path to the Chrome/Chromium binary |
| `--control-url` | | Attach to an existing Chrome DevTools endpoint |
| `--keep-noscript` | `false` | Unwrap `<noscript>` content instead of dropping it |

### Concurrency and limits

| Flag | Default | Meaning |
|------|---------|---------|
| `--workers` | `4` | Concurrent page render workers |
| `--asset-workers` | `8` | Concurrent asset download workers |
| `--browser-pages` | `4` | Chrome page-pool size |
| `--timeout` | `30s` | Per-request timeout |
| `-q, --quiet` | `false` | Suppress per-page progress lines |

## kage serve

```
kage serve [dir] [flags]
```

Runs a local static file server over a cloned folder. With no `dir`, serves the
current directory. A top-level `.kage` workflow directory (including case
variants and symlink aliases) is never served; legacy `_kage` localized assets
remain available.

| Flag | Default | Meaning |
|------|---------|---------|
| `-a, --addr` | `127.0.0.1:8800` | Address to listen on |

## kage translate-site

```
kage translate-site <url> [flags]
```

Captures an in-scope site, uses HTTP first with browser fallback where needed,
translates selected content, and publishes a standalone public mirror. It
respects `robots.txt` and any resulting crawl delay; it does not bypass access
controls and makes no cost or workload estimates.

| Flag | Default | Meaning |
|---|---|---|
| `-o, --out` | `<host>-zh-CN` | Public output directory |
| `--to` | `zh-CN` | Target language |
| `--model` | `deepseek-chat` | DeepSeek model name |
| `--glossary` | empty | JSON or YAML terminology glossary |
| `--retry-failed` | `false` | Retry only pages that failed in the previous run |
| `--scope-prefix` | empty | Advanced: path prefix to crawl |
| `--max-pages` | `0` | Advanced: maximum pages; `0` is unbounded |
| `--selector` | empty | Advanced: main-content CSS selector |
| `--workers` | unset; capture `4`, translation `3` | Advanced: override both worker counts |
| `--batch-size` | unset; translation `20` | Advanced: text fragments per model request |
| `--browser-pages` | unset; capture `4` | Advanced: browser page-pool size |
| `--crawl-delay` | robots rule | Advanced: delay between page starts |

The command phases are capture, translation, publish, and complete. It reports
browser fallback, crawl waits, batch shrinking, current-page skips, completed,
cancelled, and final failures. A model-format failure uses code
`model_response_format_invalid` with one of these format subcodes; the command
retries and shrinks batches when safe:

| Subcode | Meaning |
|---|---|
| `not_json` | The provider response is not JSON. |
| `json_syntax_error` | The response has invalid or extra JSON syntax. |
| `missing_field` | A required response field is absent. |
| `item_count_mismatch` | The response item count differs from the request. |
| `unknown_or_duplicate_id` | A response ID is unknown or repeated. |
| `empty_translation` | A returned translation is empty. |
| `protected_marker_mismatch` | Protected code/markup markers changed. |
| `model_refusal` | The model declined to provide a translation. |

A changed or invalid site profile is ignored and
relearned rather than being applied to a different page shape.

Output layout: `.kage/source/`, `.kage/translated/`, `.kage/diagnostics/`, the
profile, cache, and complete provider responses are local/private; public
content is at the output root. `reports/summary.json` and redacted
`reports/errors/` are public. `serve` and `pack` exclude `.kage` (case
insensitively, including aliases), but packing retains legacy `_kage` assets.

Exit code `0` means all selected pages completed, `1` is a fatal argument,
credential, state, or filesystem error, `2` is a completed run with partial
failures, and `130` means Ctrl-C cancelled a resumable run. Detailed terminal
errors expose only the safe URL/path, phase, code/subcode, status, response
length, retry count, advice, and public report path. Raw provider bodies and
private diagnostics stay local and are never printed or packed.

## kage pack

```
kage pack <mirror-dir> [flags]
```

Packs a cloned mirror into one distributable file: an open ZIM archive, or a
self-contained executable that serves the site offline when run. A bare host name
is resolved against the default output directory, so `kage pack example.com`
works right after `kage clone example.com`.

| Flag | Default | Meaning |
|------|---------|---------|
| `--format` | `zim` | Output format: `zim` or `binary` |
| `-o, --out` | per format | Output path; `<host>.zim` for zim, `<host>` (or `<host>.exe`) for binary |
| `--base` | this kage | Base kage binary to append to (`--format binary`); point at another platform's binary to build a viewer for it |
| `--app` | `false` | Wrap the viewer in a double-click desktop app (`.app` on macOS, `.AppImage`/`.AppDir` on Linux) with the site's favicon as the icon |
| `--icon` | site favicon | Icon file for `--app`, overriding the favicon found in the mirror |
| `--no-compress` | `false` | Store every cluster raw, no zstd |
| `--title` | main page `<title>` | Archive title |
| `--description` | host-derived line | Archive description (mandatory metadata, defaulted when unset) |
| `--language` | `eng` | Archive language code |
| `--date` | today | Archive date (`YYYY-MM-DD`); pass a fixed value for a reproducible file |

## kage open

```
kage open <file.zim> [flags]
```

Serves a packed ZIM over a local HTTP server for offline reading, the read side
of `kage pack --format zim`.

| Flag | Default | Meaning |
|------|---------|---------|
| `-a, --addr` | `127.0.0.1:8800` | Address to listen on |
| `--open` | `true` | Open the default browser (`--open=false` to skip) |

Built with `-tags webview` (which needs cgo), `kage open` shows the archive in a
native window instead of the browser, and `--open` no longer applies. The default
`CGO_ENABLED=0` build uses the browser.
