# Kage Translate

[English](README.md) | [简体中文](README.zh-CN.md)

Kage Translate is a command-line tool that renders websites in Chrome, saves them as script-free offline mirrors, and translates those mirrors with DeepSeek while preserving HTML structure, links, code, styles, images, and other assets.

It is based on [tamnd/kage](https://github.com/tamnd/kage). This fork keeps Kage's offline mirroring, serving, and packing features and adds a resumable website-translation workflow.

## Why Kage Translate?

Saving a modern website with a browser often produces an incomplete copy that still depends on JavaScript or remote resources. Kage first renders each page in a real browser, snapshots the final DOM, removes scripts and event handlers, downloads supported assets, and rewrites links for offline use.

Kage Translate then works on that local mirror. It translates selected text through the DeepSeek API and writes a separate translated mirror, so the original download remains unchanged. Translation state and cache files allow interrupted work to continue without translating every completed page again.

## Features

- Render pages with headless Chrome or Chromium before saving them.
- Remove JavaScript and event handlers from the offline copy.
- Localize CSS, images, fonts, and other supported assets.
- Translate to Simplified Chinese or another target language with DeepSeek.
- Preserve HTML structure, URLs, code blocks, commands, and assets.
- Translate the detected main content or the entire page.
- Select pages with repeatable include and exclude patterns.
- Override main-content detection with a CSS selector.
- Apply JSON or YAML terminology glossaries.
- Resume interrupted crawls and translations.
- Reuse cached translations to reduce duplicate API requests.
- Serve or pack the resulting offline mirror.

## Requirements

- Go 1.26.5 or newer for building from source.
- Chrome or Chromium for `kage clone`.
- A DeepSeek API key for `kage translate`.

The repository does not yet publish its own release archives or package-manager packages. Build the CLI from source for now.

## Build from source

```powershell
git clone https://github.com/midsummer-q/kage-translate.git
cd kage-translate
go build -o bin/kage.exe ./cmd/kage
```

On macOS or Linux, build `bin/kage` instead:

```bash
go build -o bin/kage ./cmd/kage
```

The executable is still named `kage` because this project retains the original command surface.

## One-command site translation

`translate-site` captures, translates, and publishes one public offline mirror
in a single resumable command. It automatically keeps the crawl in scope,
starts HTTP-first, falls back to browser rendering when a page needs it, and
shrinks an invalid translation batch before retrying it.

```powershell
$env:DEEPSEEK_API_KEY = [System.Net.NetworkCredential]::new(
  "", (Read-Host "请输入 DeepSeek API Key" -AsSecureString)
).Password

.\bin\kage.exe translate-site `
  "https://cmake.org/cmake/help/latest/guide/tutorial/index.html" `
  --out ".\cmake-tutorial-zh"
```

The public files are in `--out`; capture source, translated staging data,
profiles, caches, and full provider responses stay private in `--out/.kage/`.
`serve` and `pack` exclude that private directory, while public
`reports/errors/` is intentionally retained for shareable, redacted failures.
Run the same command to resume. Use `--retry-failed` to retry only previous
failures. Terminal errors name the safe page path, stage, code/subcode, HTTP
status, retry count, and public report path, never a key, raw response, or
private diagnostic path.

Advanced overrides are `--scope-prefix`, `--max-pages`, `--selector`,
`--workers`, `--batch-size`, `--browser-pages`, and `--crawl-delay`. Without
an override, capture uses 4 workers and 4 browser pages; translation uses 3
workers and batches 20 fragments. The command respects robots rules and crawl
waits, does not bypass
access controls, and does not produce cost or workload estimates.

## Quick start

The following PowerShell workflow clones a documentation site, asks for the API key without echoing it, translates the mirror to Simplified Chinese, and starts a local preview server:

```powershell
./bin/kage.exe clone "https://example.com/docs/" --out "./mirrors"
$env:DEEPSEEK_API_KEY = [System.Net.NetworkCredential]::new("", (Read-Host "DeepSeek API Key" -AsSecureString)).Password
./bin/kage.exe translate "./mirrors/example.com" --out "./translated/example.com-zh-CN"
./bin/kage.exe serve "./translated/example.com-zh-CN"
```

Open `http://127.0.0.1:8800` in a browser. When the translation is finished, remove the key from the current PowerShell process:

```powershell
Remove-Item Env:DEEPSEEK_API_KEY
```

## Commands

| Command | Description |
| --- | --- |
| `kage clone <url>` | Render and save a browsable, script-free website mirror. |
| `kage translate <mirror-dir>` | Translate an existing mirror into a separate output directory. |
| `kage translate-site <url>` | Capture, translate, and publish a separate Chinese static site. |
| `kage serve [dir]` | Preview a mirror with a local HTTP server. |
| `kage pack <mirror-dir>` | Pack a mirror into a ZIM archive or self-contained viewer. |
| `kage open <file.zim>` | Serve a packed ZIM archive for offline reading. |
| `kage parquet` | Convert a ZIM archive to a Parquet dataset and back. |
| `kage completion` | Generate shell-completion scripts. |

Run `kage <command> --help` for the complete flag list.

## Clone options

Common `kage clone` flags:

| Flag | Default | Description |
| --- | --- | --- |
| `-o, --out` | platform data directory | Output root; the mirror is written below `<out>/<host>/`. |
| `--scope-prefix` | empty | Follow only page paths that start with this prefix. |
| `-p, --max-pages` | `0` | Stop after this many pages; `0` means unlimited. |
| `-d, --max-depth` | `0` | Limit link-follow depth; `0` means unlimited. |
| `--exclude` | empty | Skip matching path prefixes; repeat the flag for multiple prefixes. |
| `--workers` | `4` | Number of concurrent page-render workers. |
| `--browser-pages` | `4` | Number of Chrome pages in the browser pool. |
| `--refresh` | `false` | Re-render pages in an existing mirror to update their content. |
| `-f, --force` | `false` | Delete the existing host mirror and start again. |

Example: clone only one documentation section and stop after 100 pages:

```powershell
./bin/kage.exe clone "https://example.com/docs/" `
  --out "./mirrors" `
  --scope-prefix "/docs/" `
  --max-pages 100 `
  --workers 4 `
  --browser-pages 4
```

`kage clone` obeys `robots.txt` by default. Use conservative concurrency on public websites.

## Translation options

`kage translate` defaults to Simplified Chinese and main-content translation.

| Flag | Default | Description |
| --- | --- | --- |
| `-o, --out` | `<mirror-dir>-zh-CN` | Destination for the separate translated mirror. |
| `--to` | `zh-CN` | Target language, such as `zh-CN` or `ja-JP`. |
| `--scope` | `main` | `main` translates detected main content; `all` translates the whole page. |
| `--selector` | empty | CSS selector that identifies the content region when automatic detection is unsuitable. |
| `--include` | empty | Translate matching mirror-relative paths; repeatable. |
| `--exclude` | empty | Skip matching mirror-relative paths; repeatable. |
| `--max-pages` | `0` | Translate at most this many selected pages; `0` means unlimited. |
| `--glossary` | empty | Path to a JSON or YAML terminology glossary. |
| `--model` | `deepseek-chat` | DeepSeek model name. |
| `--workers` | `3` | Number of pages processed concurrently. |
| `--batch-size` | `20` | Maximum number of text fragments in one API request. |

Use `--scope main` for documentation and articles when the automatic content detector works. Use `--scope all` when navigation, captions, and other surrounding page text must also be translated. If automatic detection selects the wrong region, pass a CSS selector such as `--selector "main"` or `--selector "#content"`.

## Translate selected pages

Repeat `--include` to translate only specific mirror-relative pages:

```powershell
./bin/kage.exe translate "./mirrors/example.com" `
  --out "./translated/example.com-zh-CN" `
  --scope all `
  --include "docs/introduction.html" `
  --include "docs/getting-started.html" `
  --workers 3 `
  --batch-size 20
```

An include value refers to the path inside the source mirror, not the original web URL. Repeat `--exclude` in the same way to omit matching paths.

## Resume and output files

Translation never modifies the source mirror. The destination is a full independent mirror containing copied assets and translated HTML.

Progress, configuration, report, and cache data are stored below `<output>/_kage/translate/`. If a run is interrupted, run the same command again with the same output directory. Pages whose source content, translated output, and translation settings are still current are skipped; incomplete or failed pages are retried, and reusable text translations are read from the cache.

Use a new output directory when changing translation semantics such as the target language, model, scope, selector, or glossary.

## API key security

`kage translate` reads the key only from the `DEEPSEEK_API_KEY` environment variable. The application does not intentionally write the key to its configuration, cache, state, report, or logs.

- Never paste a real key into a command that will be committed to Git.
- Do not put the key in README files, screenshots, issue reports, or shell-history examples.
- Prefer a hidden prompt such as the PowerShell example above.
- Remove the environment variable after use.
- Revoke and replace a key immediately if it is exposed.

## Detailed documentation

See [docs/translation.md](docs/translation.md) for the complete Windows workflow, page filters, selectors, glossary format, resume behavior, reports, and troubleshooting guidance.

## Upstream and license

Kage Translate is derived from [Kage](https://github.com/tamnd/kage), created by Duc-Tam Nguyen. The original project provides the website rendering, sanitizing, asset localization, serving, and packing foundations; this fork adds the DeepSeek-based translation workflow and related resume, filtering, glossary, cache, and reporting features.

This repository retains the upstream [MIT License](LICENSE) and copyright notice. Kage Translate is an independent derivative project and is not an official release of the upstream Kage project.
