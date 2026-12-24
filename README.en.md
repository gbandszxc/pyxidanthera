<div align="center">

<img src="resources/icon.png" width="128" alt="Pyxidanthera icon" />

# Pyxidanthera (Pyxi)

[![Version](https://img.shields.io/github/v/release/gbandszxc/pyxidanthera?label=version)](../../releases)
[![License: MITNC-1.0](https://img.shields.io/badge/license-MITNC--1.0-red)](LICENSE)
![Platform](https://img.shields.io/badge/platform-Windows%20%7C%20macOS%20%7C%20Linux-lightgrey)
![MyGo](https://img.shields.io/badge/MyGo-1.0-EE7C3C)
![Go](https://img.shields.io/badge/Go-1.27-00ADD8?logo=go&logoColor=white)
![Vue](https://img.shields.io/badge/Vue-3-42B883?logo=vuedotjs&logoColor=white)

[![Listed on Awesome MyGo](https://awesomemygo.dev/badge.svg)](https://awesomemygo.dev/apps/pyxidanthera)

[简体中文](README.md) | **English** | [日本語](README.ja.md)

</div>

---

Pyxidanthera is a cross-platform desktop client for Pixiv. It covers everyday browsing of illustrations, manga, and novels, batch-downloads them for offline reading, and rounds it out with purpose-built readers for novels and manga — plus AI-powered whole-novel translation.

![Pyxidanthera’s Discover page showing recommended illustrations, manga, and novels](docs/screenshots/discover.jpg)

## Why this exists

The project began as a set of translation-workflow skills I had designed. To try them out, I wrote a script that batch-downloads Pixiv novels — and since working in the terminal was clunky, I had AI wrap it in a GUI. Viewing and downloading still felt disconnected, though, so an early version simply embedded Pixiv's web app in a webview. The visual mismatch and the memory footprint never sat right with me, so over a week-long holiday I rebuilt the pages I actually use as native screens, and redesigned the manga and novel readers from scratch.

At that point I figured I might as well build the agent backend too — and that closed the loop on the original use case: a one-stop experience for translating and reading.

## ✨ Features

### 🌐 Browse mode

A native interface over Pixiv's read-only content, covering the everyday browsing flow:

- **Home feed**: mixed recommendations and an explore gallery with infinite scroll; filter by illustrations / manga / novels
- **Channel pages**: new, recommended, ranking, and trending tags for illustrations / manga / novels, with a quick R-18 toggle up top
- **Following feed**: new works from artists you follow (illustrations / novels × all-ages / R-18)
- **Search**: keyword search with multi-axis sorting; numeric IDs and Pixiv links jump straight to the matching work, artist, or series; Google-style search-history suggestions
- **Rankings / bookmarks / view history**: rankings by period; public and private bookmarks with tag filters; local view history (one-click clear, WebDAV sync supported)
- **Work viewer**: progressive multi-page loading, full-screen paging with filmstrip thumbnails, related works, comment panel, R-18 blur
- **Novel reader**: chapter and page navigation, ruby (furigana-style) annotation rendering, series navigation, related works and comments
- **Social actions**: bookmark / unbookmark, follow / unfollow, post comments and replies (text, official emoticons and stickers)
- **Reverse image search**: SauceNAO integration — drag-and-drop or paste an image / URL to pin down its Pixiv source, with search history

### 📥 Downloads

| Source | Output |
|---|---|
| Single novel / all novels by a user | TXT / Markdown / EPUB (EPUB embeds in-text images and the cover) |
| Novel series | Bundled download: stitched into TXT / Markdown / EPUB, with a table of contents in Markdown and EPUB |
| Single & multi-page illustrations, all illustrations and manga by a user | Original-quality downloads straight from Pixiv's image servers |
| Ugoira animations | Animated GIF at the original frame resolution |

### 📖 Whole-novel AI translation

- **Bring your own model**: plug in your own API — OpenAI Chat Completions / Responses and Anthropic Messages are supported; keys are stored in the OS credential vault
- **Shared glossary**: before translating, curate character names, aliases, and style notes shared across the whole work, so names stay consistent chapter after chapter
- **Agent-driven pipeline**: multiple roles collaborate (coordinator / translator / reviewer) with tiered review — minor issues don't block delivery, serious ones trigger block-level rework
- **A complete experience**: switch between original / translated / side-by-side at any time; streaming preview with visible reasoning and token usage; translate several novels in parallel in the background; confirmation prompts survive restarts; export the finished translation to a file

### 🔐 Accounts, data & updates

- **Multi-account**: login prefers a separate Chrome / Edge window to extract cookies, with a built-in login window as fallback; switch or sign out at any time
- **Credential safety**: cookies and API keys go only into the OS credential store (Windows Credential Manager / macOS Keychain / Linux Secret Service) — never into the database, never shown in the UI or logs
- **WebDAV sync**: encrypt and sync view history, login sessions, and your SauceNAO key to your own cloud drive — manual, end-to-end encrypted
- **In-app updates**: check, download a signed incremental update, and restart to apply it — no manual reinstall (deb / rpm installs are upgraded by the system package manager)

## 📦 Installation

Grab the installer for your platform from [Releases](../../releases):

| Platform | Installer |
|---|---|
| Windows x64 / arm64 | `.exe` (per-user install, no administrator rights) |
| macOS universal / Apple Silicon | `.dmg` |
| Linux x64 / arm64 | `.deb` / `.rpm` |

> Requirements: Windows 10 / 11 (WebView2 Runtime; included in Windows 11); macOS 12 or later; Linux needs GTK 4.14+ and WebKitGTK 6.0 (Ubuntu / Debian: `sudo apt install libwebkitgtk-6.0-4`). The Linux login flow has not been verified on real hardware.

> **Upgrading from older builds**: Quit the old app and install Pyxidanthera from Releases. If Pyxidanthera finds old data on first launch, you can copy your settings, history and translations. Confirm the import before uninstalling the old app. Sign in again and re-enter API keys and sync credentials in Pyxidanthera.

## 🔨 Building from source

**Prerequisites**: Go 1.27+ and [Bun](https://bun.sh). MyGo does not use cgo, so no C / C++ toolchain is required; the MyGo CLI is pinned by the `tool` directive in `go.mod` (`go tool mygo`) and does not need a global install.

```bash
# Windows (PowerShell)
.\dev.ps1 install      # Install frontend dependencies
.\dev.ps1 dev start    # Start dev services: Vite + mygo dev + app window

# macOS / Linux (Bash)
bash ./dev.sh install
bash ./dev.sh dev start
```

Other common tasks:

```bash
.\dev.ps1 check        # Frontend type check/build + mygo doctor/vet
.\dev.ps1 test         # Go unit and integration tests (fully offline)
.\dev.ps1 build        # Package a release installer
.\dev.ps1 logs dev -f  # Tail dev logs
```

Script subcommands: `install` / `dev` / `frontend` / `build` / `check` / `test` / `test-live` / `test-ui` / `logs`. You can also call the CLI pinned by `go.mod` directly: `go tool mygo dev`, `go tool mygo build`, `go tool mygo generate`, `go tool mygo doctor`, `go tool mygo vet`. For the full script reference, run `.\dev.ps1 -h` / `bash ./dev.sh -h`; packaging, update signing, and the release workflow live in [docs/PACKAGING.md](docs/PACKAGING.md).

## 🏗️ Architecture

A single-process MyGo 1.0 app: a Go 1.27 backend and a Vue 3 / TypeScript / @material/web front end talk directly through bound services, with Bun managing frontend dependencies and builds — **no local HTTP server, no fixed ports, no extra backend processes**. Scraping uses `tls-client` to reproduce the browser's TLS / HTTP2 fingerprint; data lives in SQLite; novel translation runs on a self-written three-protocol wire and agent kernel; in-app updates are provided by `mygo.Updater` with signing and deltas.

Architecture details, the data model, and binding contracts aren't repeated here — go straight to the source of truth, [docs/SPEC.md](docs/SPEC.md).

## 🗂️ Data & credentials

| Platform | Data / config |
|---|---|
| Windows installed build | `%LOCALAPPDATA%\pyxidanthera\{data,config}` |
| Windows portable build (zip) | `<exe>/pyxidanthera/{data,config}` |
| macOS | `~/Library/Application Support/pyxidanthera/{data,config}` |
| Linux | `$XDG_DATA_HOME/pyxidanthera/data`, `$XDG_CONFIG_HOME/pyxidanthera/config` |
| Development | `data/` and `config/` in the repository root |

Login state, translation API keys, WebDAV passwords and sync passphrases are stored in the OS credential store. Your data directory is kept by in-app updates and the uninstaller.

## 📚 Documentation

> The documents below are written in Chinese.

| Document | Contents |
|---|---|
| [docs/SPEC.md](docs/SPEC.md) | Single source of truth: scope / architecture / data model / IPC contract / risk register |
| [GLOSSARY.md](GLOSSARY.md) | Domain glossary |
| [DESIGN.md](DESIGN.md) | Frontend visual & interaction spec (Material 3 token system) |
| [docs/PIXIV-API.md](docs/PIXIV-API.md) | Pixiv endpoint contract reference |
| [docs/PACKAGING.md](docs/PACKAGING.md) | Packaging / distribution / build environment / update signing / release workflow |
| [docs/THIRD-PARTY.md](docs/THIRD-PARTY.md) | Third-party dependencies and license notices |
| [docs/adr/](docs/adr/) | Architecture decision records (ADR 0001 – 0060) |
| [docs/research/](docs/research/) | Captured evidence from external API research |
| [AGENTS.md](AGENTS.md) | Entry point for AI collaboration (required reading before agent changes) |

## ⚠️ Disclaimer

- This tool is for personal, local organizing of content **you have the right to access**. Please follow Pixiv's Terms of Use and the laws of your jurisdiction; do not use it for bulk scraping, redistribution, or commercial purposes.
- This project is not affiliated with pixiv (pixiv Inc.).
- Local-first and private by default: no error reporting, no telemetry. Login credentials are stored only in your machine's OS credential store.

## 📄 License

This project's source code is licensed under the [MIT + NO CLAUDE License (MITNC-1.0)](LICENSE). Third-party dependencies and license notices are listed in [docs/THIRD-PARTY.md](docs/THIRD-PARTY.md).
