# LanOffice

**Zero-cloud, Apache-2.0 LAN Collaborative Office & Artifacts Workspace — installable as an AI Agent Skill.**

LanOffice combines three independent capabilities into one single-binary Go server with zero Electron and zero Docker required:

1. **LAN Real-Time Collaboration Engine (`pkg/lanhub`)**
   - 30Hz spring-smoothed colored named multiplayer cursors (`小人名`) + click ripples
   - First-class AI Agent collaborative presence (`✦ AI Agent` trajectory & live action badges)
   - Automatic LAN IPv4 discovery + UDP room beacons + real-time save-sync & review comments over WebSocket
2. **Artifacts Studio 7-in-1 (`pkg/artifacts`)**
   - 100% self-owned pure-Go editors (< 900 KB total, zero Node.js):
     - **Light Docs** (multi-tab Markdown/rich doc + native `.docx` export)
     - **Light Sheets** (Canvas 2D grid + 85+ formulas + native `.xlsx` export)
     - **Light Slides** (16:9 HTML/CSS deck + native `.pptx` export)
     - **Infinite Design Canvas** (HTML5/CSS3/JS multi-artboard prototyping + element comments)
     - **Whiteboard** (infinite diagramming + sticky notes + SVG export)
     - **Design System** (design tokens + WCAG contrast)
     - **Verify UI** (side-by-side design vs implementation inspector)
3. **Strict-Format Office Suite (`pkg/office` + GenOffice Web Renderers, Apache-2.0)**
   - Powered by upstream [GenOffice](https://github.com/genspark-ai/genoffice) (Apache-2.0) pure-browser web renderers (`docs`, `pdf`, `slides`, `sheets`) decoupled from Electron via lightweight HTTP/WebSocket browser bridges (`pkg/office/bridges/`).
   - **Strict Docs (`.docx`)**: High-fidelity Word rendering (red-header double borders, Chinese multi-level numbering, crop marks, dynamic page numbers, track changes, comments, dashed merged tables) + `paragraph-patch` byte-level lossless saving back to disk + automatic revision snapshots.
   - **Strict PDF (`.pdf`)**: Pure-browser `pdfjs-dist` + `pdf-lib` viewing & collaboration.
   - **Strict Slides (`.pptx`) & Sheets (`.xlsx`)**: Web SPA renderers + optional RPC bridge (`office-bridge/`), with instant fallback to built-in pure-Go Artifacts Slides/Sheets.
   - **Injected LAN Collab Overlay**: Every GenOffice editor automatically receives live multiplayer cursors, online teammate pills, one-click LAN share links, real-time review comments, and save-sync reload toasts.

---

## Quick Start

```bash
# 1. Clone and build the pure-Go single binary (Artifacts 7-in-1 + LAN Collab + Office API)
git clone https://github.com/ZunbaRan/lanoffice.git
cd lanoffice
./scripts/build.sh

# 2. Build GenOffice (Apache-2.0) pure-browser web renderers (no Electron download)
./scripts/build-office.sh

# 3. Start the unified LAN workspace server
./bin/lanoffice serve --port 7890 --dir ./workspace
```

Open the printed **LAN Share URL** (e.g. `http://192.168.1.20:7890`) on any computer on the same Wi-Fi/intranet to collaborate immediately—no accounts, no cloud, no Docker.

## Install as an AI Agent Skill

LanOffice ships standard `SKILL.md` and `skills/lanoffice/SKILL.md` manifests so Claude Code, Codex, OpenCode, Antigravity, or Agent Lite users can install it as a skill-level dependency:

```bash
# Using skills CLI (or clone into your agent's skills directory)
npx skills add ZunbaRan/lanoffice
```

Once installed, ask your agent:
- *"Start LanOffice and open `./contract.docx` so my teammates on the LAN can review it with me."*
- *"Create a LAN whiteboard for our architecture review and send me the share link."*

## CLI Reference

```bash
lanoffice serve [--port 7890] [--host 0.0.0.0] [--dir ./workspace] [--office-dist ./web/office-dist]
lanoffice open <file.docx|pdf|pptx|xlsx>     # Import file & print LAN share link
lanoffice new <docx|pdf|pptx|xlsx|doc|sheet|slide|design|whiteboard> <title>
lanoffice list                               # List managed Office files & Artifacts
lanoffice status                             # Check health, LAN IP & loaded renderers
lanoffice agent-act --room <id> --summary "正在核对条款"
```

## Office Engine Benchmark Reference

See [docs/ENGINE_BENCHMARK.md](docs/ENGINE_BENCHMARK.md) and [docs/benchmark/strict-word/](docs/benchmark/strict-word/) for our reproducible 10-dimension Chinese `.docx` rendering benchmark across 9 open-source Office engines (ONLYOFFICE, WordCraft, GenOffice, VibeOffice, EigenPal, SuperDoc, OpenDoc, docx-preview, canvas-editor).

## License & Attribution

Licensed under the **Apache License, Version 2.0** ([LICENSE](LICENSE)).
See [NOTICE](NOTICE) for full upstream attributions to [genspark-ai/genoffice](https://github.com/genspark-ai/genoffice) (Apache-2.0) and [ZunbaRan/agent-lite](https://github.com/ZunbaRan/agent-lite).
