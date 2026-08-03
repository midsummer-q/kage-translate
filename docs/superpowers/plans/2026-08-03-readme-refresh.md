# Kage Translate README Refresh Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** Publish an accurate English README and a matching Simplified Chinese README for `kage-translate`, with credentials and machine-specific artifacts removed.

**Architecture:** Keep `README.md` as the canonical English entry point and add `README.zh-CN.md` as a complete Chinese counterpart. Both documents describe the same CLI surface and link to each other; `.gitignore` protects local GDB test outputs from accidental publication.

**Tech Stack:** Markdown, PowerShell verification commands, Go/Cobra CLI help output, Git.

## Global Constraints

- The public project name is `Kage Translate`; the executable and command examples remain `kage`.
- `README.md` remains English and `README.zh-CN.md` is Simplified Chinese.
- Preserve the existing MIT `LICENSE` and credit `tamnd/kage` and Duc-Tam Nguyen.
- Do not advertise a new `go install` module path while `go.mod` still declares `github.com/tamnd/kage`.
- Do not include real API keys, absolute local paths, generated mirrors, or claims about upstream releases and package repositories.
- Document only commands and flags confirmed by the current CLI help output.

---

### Task 1: Publish the bilingual repository documentation

**Files:**
- Modify: `README.md`
- Create: `README.zh-CN.md`
- Modify: `.gitignore`

**Interfaces:**
- Consumes: Current `kage --help`, `kage clone --help`, `kage translate --help`, and `kage serve --help` output.
- Produces: Reciprocal English and Chinese project entry points plus publication-safe ignore rules.

- [ ] **Step 1: Record the pre-change credential and repository checks**

Run:

```powershell
git grep -Il -E 'sk-[A-Za-z0-9]{16,}'
git status --short
```

Expected: the first command reports `README.md`; status also shows the local GDB mirror/output directories as untracked.

- [ ] **Step 2: Add local GDB development outputs to `.gitignore`**

Append these root-relative rules:

```gitignore
/gdb-mirror/
/gdb-selected-zh-CN/
```

- [ ] **Step 3: Replace `README.md` with the English publication README**

Use this exact heading order:

```markdown
# Kage Translate
[English](README.md) | [简体中文](README.zh-CN.md)

## Why Kage Translate?
## Features
## Requirements
## Build from source
## Quick start
## Commands
## Clone options
## Translation options
## Translate selected pages
## Resume and output files
## API key security
## Detailed documentation
## Upstream and license
```

The opening paragraph must describe the tool as a CLI that creates script-free offline website mirrors and translates them with DeepSeek while preserving HTML structure, links, code, and assets. The upstream section must link to `https://github.com/tamnd/kage`, explain that this repository adds the translation workflow, and identify the retained MIT license.

Use these exact source-build commands:

```powershell
git clone https://github.com/midsummer-q/kage-translate.git
cd kage-translate
go build -o bin/kage.exe ./cmd/kage
```

Use a generic PowerShell quick start with a prompt that does not echo the key:

```powershell
./bin/kage.exe clone "https://example.com/docs/" --out "./mirrors"
$env:DEEPSEEK_API_KEY = [System.Net.NetworkCredential]::new("", (Read-Host "DeepSeek API Key" -AsSecureString)).Password
./bin/kage.exe translate "./mirrors/example.com" --out "./translated/example.com-zh-CN"
./bin/kage.exe serve "./translated/example.com-zh-CN"
```

Describe all root commands in a compact table. Explain the commonly used clone flags (`--out`, `--scope-prefix`, `--max-pages`, `--max-depth`, `--exclude`, `--workers`, `--browser-pages`, `--refresh`, `--force`) and every current translate flag (`--out`, `--to`, `--scope`, `--selector`, `--include`, `--exclude`, `--max-pages`, `--glossary`, `--model`, `--workers`, `--batch-size`). Link detailed translation behavior to `docs/translation.md` instead of duplicating it.

- [ ] **Step 4: Create the matching Simplified Chinese README**

Create `README.zh-CN.md` with the same heading order, command snippets, options, warnings, upstream attribution, and relative links as the English README. Begin with:

```markdown
# Kage Translate
[English](README.md) | [简体中文](README.zh-CN.md)
```

Keep command names, flags, paths, environment-variable names, product names, and URLs unchanged. Translate explanations and table descriptions into clear Simplified Chinese. Explicitly state that `--scope main` is the default, `--scope all` translates the whole page, repeated `--include` limits processing to matching mirror-relative paths, translation writes to a separate output mirror, and interrupted work can be rerun safely.

- [ ] **Step 5: Verify documentation safety, accuracy, and links**

Run:

```powershell
rg -n 'sk-[A-Za-z0-9]{16,}|C:\\Users\\|tamnd/kage/actions|ghcr.io/tamnd|kage.tamnd.com' README.md README.zh-CN.md
./bin/kage.exe --help
./bin/kage.exe clone --help
./bin/kage.exe translate --help
./bin/kage.exe serve --help
$files = @('README.md', 'README.zh-CN.md')
$links = foreach ($file in $files) {
  $text = Get-Content -Raw -Encoding UTF8 $file
  [regex]::Matches($text, '\]\((?!https?://|#)([^)]+)\)') | ForEach-Object { $_.Groups[1].Value }
}
$links | Sort-Object -Unique | ForEach-Object { "$_ = $(Test-Path $_)" }
```

Expected: the credential/local-path/upstream-claim search returns no matches; all CLI help commands exit successfully; every relative Markdown link target returns `True`.

- [ ] **Step 6: Review the complete publication diff**

Run:

```powershell
git status --short
git diff -- README.md README.zh-CN.md .gitignore
```

Expected: generated GDB directories no longer appear in status, and the diff contains only the intended bilingual documentation and ignore changes.

- [ ] **Step 7: Commit the bilingual README refresh**

```powershell
git add -- README.md README.zh-CN.md .gitignore
git commit -m "docs: publish bilingual Kage Translate readme"
git grep -Il -E 'sk-[A-Za-z0-9]{16,}'
```

Expected: the commit succeeds and no tracked file contains a credential-like value.

