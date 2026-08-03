# Kage Translate README Refresh Design

## Goal

Prepare the repository documentation for publication as `kage-translate` without changing the existing `kage` executable name. The documentation must make the translation feature discoverable, accurately describe the commands that exist, preserve upstream attribution, and contain no credentials or machine-specific test artifacts.

## Files

- `README.md` remains the primary English README.
- `README.zh-CN.md` provides a complete Simplified Chinese counterpart.
- Both files begin with a language switch linking to the other version.
- `.gitignore` excludes local GDB mirror and translated-output directories used during development.

## Content Structure

Both README files use the same structure:

1. Project name and one-sentence purpose.
2. Upstream attribution to `tamnd/kage` and a short explanation of what this fork adds.
3. Feature summary covering browser-based mirroring, script removal, DeepSeek translation, HTML/code preservation, page filtering, caching, and resume support.
4. Requirements and source-build instructions that work before this fork has its own release artifacts.
5. A minimal Windows/PowerShell quick start for cloning, translating, and serving a site.
6. Command overview and the most useful clone/translate options.
7. API-key handling and security notes.
8. Links to detailed translation documentation, upstream project, and the MIT license.

## Publication Rules

- Remove upstream CI, release, package-manager, container, and website claims that do not describe this fork.
- Do not advertise a `go install` path for the new repository until the Go module path is migrated.
- Never include a real API key. Examples use a masked prompt and explain that secrets must not be committed.
- Remove local GDB commands, absolute paths, generated mirrors, and test-output references from public documentation.
- Retain the existing `LICENSE` file and clearly credit the original Kage project and author.
- Keep `kage` in command examples because the executable and Cobra root command have not been renamed.

## Verification

- Search both README files for credential-like `sk-` strings and local absolute paths.
- Check every documented command and flag against the current CLI source/help output.
- Verify reciprocal language links and all relative documentation/license links.
- Review `git diff` to ensure generated GDB content and unrelated files are not included.

