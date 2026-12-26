---
name: lanoffice
description: "Zero-cloud LAN collaborative Office & visual Artifacts workspace (GenOffice strict .docx/.pdf/.pptx/.xlsx + 8 lightweight pure-Go Artifacts Studio editors including Velvet Canvas + Retina PNG capture + 30Hz LAN cursors, comments, and progressive delta sync). Use to collaborate on Office documents, Velvet infinite canvases, whiteboards, timelines, or designs on the same LAN, and compose with domain skills to deliver rich visual previews plus live LAN links."
license: Apache-2.0
---

# LanOffice — LAN Collaborative Office & Visual Artifacts Skill

LanOffice runs a local, zero-cloud HTTP + WebSocket workspace server (`lanoffice`) so users and teammates on the same LAN can co-edit and review both **strict Office files** (`.docx`, `.pdf`, `.pptx`, `.xlsx` via GenOffice Apache-2.0 pure-web renderers) and **lightweight visual Artifacts** (Docs, 85+ formula Sheets, 16:9 Slides, Infinite Design Canvas, Whiteboard, Design System) with live 30Hz colored named cursors, real-time auto-save, a two-track **Native Annotations vs LAN Comments** workflow, and built-in Retina PNG capture (`lanoffice capture`).

> Looking for personal owner-scoped interactive mini-apps (**Lawrence's Desk & App Dock**, **Schedule / Calendar**, **Feed (`动态`)**, or **Interactive Forms**)? Use the independent sibling skills `lawrence-desk`, `app-calendar`, `app-subscriptions`, and `app-form` (`skills/*/SKILL.md`).

## 1. Self-Install & Self-Update Procedure (For AI Agents)

### Self-Install (First Time)
Check if `lanoffice` is already installed (`command -v lanoffice || test -x ~/.local/bin/lanoffice`). If not installed, run the fast installer (works on macOS & Linux `amd64`/`arm64`, falling back to source build automatically if needed):

```bash
curl -fsSL https://raw.githubusercontent.com/ZunbaRan/lanoffice/main/scripts/install.sh | bash
export PATH="$HOME/.local/bin:$PATH"
lanoffice version
```

<details>
<summary>Manual source build (only if building offline or modifying Go/TS code; requires <code>go &gt;= 1.25</code> and <code>node &gt;= 22</code>)</summary>

```bash
git clone https://github.com/ZunbaRan/lanoffice.git ~/.lanoffice-src
cd ~/.lanoffice-src
./scripts/build.sh
./scripts/build-office.sh
mkdir -p ~/.local/bin ~/.lanoffice ~/.agents/skills/lanoffice
ln -sf ~/.lanoffice-src/bin/lanoffice ~/.local/bin/lanoffice
ln -sf ~/.lanoffice-src/bin/artifacts-app ~/.local/bin/artifacts-app
rm -rf ~/.lanoffice/office-dist && ln -sf ~/.lanoffice-src/web/office-dist ~/.lanoffice/office-dist
cp ~/.lanoffice-src/skills/lanoffice/SKILL.md ~/.agents/skills/lanoffice/SKILL.md
~/.local/bin/lanoffice version
```
</details>

> Note: `lanoffice` automatically discovers `~/.lanoffice/office-dist` (or `--office-dist <path>` / `LANOFFICE_OFFICE_DIST`), so it can be launched from any working directory.

### Self-Update (When User Asks to Update LanOffice)
Whenever the user asks to update or upgrade `lanoffice` (or its companion App Skills), run:

```bash
lanoffice update
```

(If `lanoffice` is older than `v0.5.2` and lacks the `update` subcommand, run `curl -fsSL https://raw.githubusercontent.com/ZunbaRan/lanoffice/main/scripts/update.sh | bash` instead.)

- `lanoffice update` pulls the latest commits, rebuilds `lanoffice` and `artifacts-app`, refreshes `~/.local/bin` and `~/.lawrence/bin`, syncs ONLY the skills currently installed in `~/.lawrence/user-skills/` and `~/.agents/skills/`, preserves all `~/.lanoffice/` workspaces and Owner Vault data, and hot-restarts the `:7890` singleton daemon.
- Verify completion with `lanoffice version && lanoffice status`.

## 2. Starting the Host-Level Singleton Server (Multi-Workspace Safe)

LanOffice enforces a **single host-level daemon** via an OS file lock (`~/.lanoffice/daemon.lock`) and discovery manifest (`~/.lanoffice/daemon.json`), so multiple workspaces never spawn duplicate servers or collide on ports.

Always use the idempotent `lanoffice ensure` command first:

```bash
lanoffice ensure
```

- If the singleton server is already running, `lanoffice ensure` returns its `local_url` and `lan_url` in ~5 ms (`"already_running": true`) without starting a second instance.
- If not running, it starts the detached singleton daemon (`~/.lanoffice/hub`), connected to local OpenCode (`http://127.0.0.1:4096`), and waits until healthy.
- Calling `lanoffice serve` directly while another instance is running is strictly rejected.
- All CLI commands (`open`, `new`, `list`, `check`, `delta`, `inspect`, `capture`, `unmount`) automatically discover the active singleton from `~/.lanoffice/daemon.json`.

### Workspace Grouping & Option B Case-Level LAN Isolation
- Mounting a file (`lanoffice open <file> --dir "$(pwd)"`) or creating a Studio artifact (`lanoffice new design "Case Timeline" --dir "$(pwd)"`) automatically binds it to the calling workspace (reading `[project] name` from `project.toml` if present, otherwise the directory name) while keeping files in place.
- On the host (`127.0.0.1`), `/` shows all workspaces grouped in the left sidebar.
- On the LAN (`192.168.x.x`), bare `/` is **locked** so guests never see unrelated cases; share either the specific document link (`LAN Doc` / `LAN URL`) or the tokenized single-workspace link (`LAN WS`, `/?ws=<id>&t=<token>`).

## 3. Composing With Other Skills & Choosing GenOffice vs Artifacts

Once `lanoffice` is installed, treat it as your **visual presentation & LAN collaboration layer** that upgrades the output of other skills:

- **Strict Office (`GenOffice`: `lanoffice open <file>` or `lanoffice new docx|xlsx|pptx|pdf`)**:
  - Choose naturally from context whenever **exact Office formatting, Track Changes redlines, native Word/PDF annotations, or external file delivery** matters.
  - Pairs naturally with **contract review & formal drafting skills** (e.g. `contract-reviewer`, `document-redline-compare`, `docx`, `format-cn-formal-documents`, litigation/corporate filings): after generating or redlining a `.docx`, mount it in-place with `lanoffice open` so the user and colleagues can review redlines, leave native margin annotations, and `@Lawrence` in the LAN comments pane.
- **Lightweight Visual Artifacts (`lanoffice new canvas|design|whiteboard|doc|slide|sheet|design-system`)**:
  - Choose naturally for **everyday lightweight documents** (when strict `.docx` layout is not needed) and **rich visual storytelling / spatial synthesis**.
  - **Velvet Infinite Canvas (`canvas`) vs Classic Whiteboard (`whiteboard`)**:
    - Both coexist side-by-side! Use **`canvas`** (`lanoffice new canvas "<Title>"`) when you want tldraw-grade interactive diagramming: Frame artboards (`F`), pressure-sensitive ink + bottom-layer Highlighter (`W`) + transient Laser Pointer (`K`), stateful A* obstacle-avoiding elbow arrows & smart circular-arc connectors, 4-edge magnetic port snapping (`top` / `right` / `bottom` / `left` + `offset`), arbitrary OBB rotation/flip, atomic `⌘G` grouping, Equal-Spacing distance rulers, `⌘C/⌘V` image/shape clipboard + `⌘⇧C` Copy as 2x PNG, spatial `@Lawrence` comments, and instant Agent auto-layout commands (`lanoffice canvas layout|briefing|timeline|lint --fix <id-or-dir>`).
    - **Velvet Canvas Authoring Rules (Critical for User Editability)**:
      1. Prefer high-level generators first: `lanoffice canvas briefing` (entity-card relationship boards), `lanoffice canvas layout` (topological flowcharts), or `lanoffice canvas timeline` (chronological exhibits).
      2. Whenever writing or editing `db/elements/<id>.json` directly: assign a shared `"groupId"` to every multi-part card or header banner (background `geo` + accent stripe + `text` rows) so users can drag a card as one unit; mark large backdrop boards with `"lockedBackground": true` (or use `type: "frame"`); set `"startBinding"` and `"endBinding"` on every connector arrow (`{"shapeId":"<cardBgId>","anchor":[0.5,0.5],"side":"right","offset":0.5}`, `side` optional); and always finish with `lanoffice canvas lint <id-or-dir> --fix`.
    - Keep **`whiteboard`** for lightweight classic brainstorming boards using `db/board/meta.json`.
  - Pairs naturally with **chronology, research & analysis skills**:
    - **Case Timeline / Transaction Chronology (`chronology`)**: create `lanoffice new design "<Timeline Title>" --dir "$(pwd)"`, write a clean HTML5/CSS3/SVG visual timeline into `<Root>/project/Main.html`, then capture and share it.
    - **Relationship Graphs / Deal Structure / Brainstorming (`evidence-analysis`, `diligence-issue-extraction`)**: use `whiteboard` when users need draggable nodes and sticky notes, `design` for high-density infographics, `sheet` for calculation matrices, `slide` for pitch/review decks, or `doc` for lightweight team memos.

## 4. Channel Dual Delivery (Retina Visual Snapshot + Live LAN Link)

Recipients in chat channels (Feishu, WhatsApp, Email, mobile) are often **not on the same LAN** at that moment, so a `192.168.x.x` link alone cannot always be opened immediately.

When delivering a visual Artifact (`design`, `whiteboard`, `slide`, `doc`) or key Office document over a messaging channel, **deliver both a crisp visual preview image AND the live LAN link**:

```bash
# Render a Retina 2x PNG preview directly inside the current workspace
lanoffice capture <id-or-file> --out "$(pwd)/<name>_preview.png"
```

- **Always save `--out` inside the current workspace** (`$(pwd)/...`) so outbound channel attachment checks pass cleanly.
- For **`design` artifacts**, `lanoffice capture` automatically captures the clean full-page `project/Main.html` artboard with zero editor chrome (pass `--editor` if you want the full Studio UI instead, or `--artboard <file.html>` for another artboard).
- For **GenOffice `.docx/.pdf/.pptx/.xlsx`**, `lanoffice capture` waits automatically until document rendering finishes before taking the Retina screenshot.
- In your channel reply:
  1. Attach the PNG preview image alongside concise takeaways (immediately readable anywhere, even outside the LAN).
  2. Include the **LAN Doc / LAN URL** (and **LAN WS** when sharing a multi-file case hub) so teammates on the same Wi-Fi/intranet can click straight in to zoom, edit, comment, and `@Lawrence`.

## 5. Progressive Document Change Sync Protocol (Context Efficiency)

When the user discusses a document that has been mounted in LanOffice, **NEVER blindly re-read the entire `.docx` file**. Follow this 3-step progressive protocol strictly:

### Step 1 — Lightweight Change Beacon (`lanoffice check`, < 80 tokens)
Always run `check` first with your session/reader ID (e.g. `--reader main` or your OpenCode session ID):

```bash
lanoffice check /path/to/contract.docx --reader main
```

- If it prints **`CLEAN ... (0 changes)`**: Stop immediately. Nothing changed in the browser since your last read — answer directly from existing context without re-reading the document.
- If it prints **`DIRTY ... (comments=..., docx_comments_added=..., body_paras=...)`**: Proceed to Step 2 and fetch ONLY the changed scopes you need.

### Step 2 — Selective Delta Slice (`lanoffice delta`)
Fetch only what actually changed, and pass `--mark-read` to advance your independent reader watermark:

```bash
# Read only newly added/replied internal LAN comments
lanoffice delta /path/to/contract.docx --reader main --scope comments --mark-read

# Read only newly added/edited/resolved native Word annotations (word/comments.xml) + anchored clauses
lanoffice delta /path/to/contract.docx --reader main --scope docx-comments --mark-read

# Read only changed body paragraphs (±1 neighboring context paragraph)
lanoffice delta /path/to/contract.docx --reader main --scope body --mark-read

# Or fetch all changed slices at once
lanoffice delta /path/to/contract.docx --reader main --scope all --mark-read
```

### Step 3 — Targeted Local Inspection (`lanoffice inspect`)
Only if a delta references another clause you need to verify, inspect just that clause or paragraph range instead of reading the whole file:

```bash
lanoffice inspect /path/to/contract.docx --query "1.2"
lanoffice inspect /path/to/contract.docx --para 12-20
lanoffice inspect /path/to/contract.docx --docx-comments
```

## 6. Two-Track Workflow: Native Annotations vs LAN Comments

- **Native Office Annotations** (`word/comments.xml` in `.docx`, PDF notes, etc.): travel inside the file for external delivery. In Word, native annotations stay in paper-margin contextual balloons for formal remarks and human fine-tuning; they do **not** trigger `@Lawrence`. Browser edits auto-save within ~1.2s so `lanoffice check` sees them immediately.
- **Universal LAN Comments** (right-hand docked discussion pane across Docs/PDF/Slides/Sheets & Studio editors): stored in LanOffice room metadata and **never written into the Office file**. Users select text, open the comment thread, and discuss or `@Lawrence`.
  - When responding to an `@Lawrence` comment asking for an **explanation / Q&A**, reply in text only and do **not** modify the disk file.
  - When responding to an `@Lawrence` comment asking to **edit clauses or add formal annotations**, edit the local file in place (preserving Track Changes `<w:ins>`/`<w:del>` authored as `Lawrence (AI)` and/or `word/comments.xml` annotations), then post a brief completion summary in your reply so LanOffice appends it back to that comment thread and hot-reloads the browser.
  - **Safety rule**: Never call external outbound messaging tools (`lawrence gateway send` / `message`, Feishu, WhatsApp, email) while serving an in-document LanOffice comment callback.

## 7. Common CLI Commands

```bash
# Ensure host singleton is up, then mount a case file in-place (prints LAN Doc + LAN WS links)
lanoffice ensure
lanoffice open /path/to/case/contract.docx --dir "$(pwd)" --author "Lawrence"

# Create a new strict Office file or lightweight visual Artifact inside the current case workspace
lanoffice new docx "2026 Master Services Agreement" --dir "$(pwd)"
lanoffice new design "Cross-Border M&A Timeline" --dir "$(pwd)"
lanoffice new canvas "Deal Structure & Parties Canvas" --dir "$(pwd)"
lanoffice new whiteboard "System Architecture Brainstorm" --dir "$(pwd)"
lanoffice new sheet "Q3 Budget & Forecast" --dir "$(pwd)"
lanoffice new slide "Partner Review Deck" --dir "$(pwd)"
lanoffice new doc "Investigation Memorandum" --dir "$(pwd)"

# Agent-native Velvet Canvas auto-layout, briefing diagram, timeline exhibit & linter
lanoffice canvas summary <canvas-id-or-dir>
lanoffice canvas layout <canvas-id-or-dir> '{"title":"Agent Flow","direction":"LR","nodes":[{"id":"a","label":"Input","color":"blue"},{"id":"b","label":"Lawrence","kind":"diamond","color":"violet"}],"edges":[{"from":"a","to":"b","label":"Wake"}]}' --replace
lanoffice canvas briefing <canvas-id-or-dir> '{"title":"Parties & Correspondence","subtitle":"Case 01","cards":[{"id":"p1","row":0,"col":0,"eyebrow":"Claimant","title":"Shen Yilan","tone":"slate"},{"id":"p2","row":0,"col":1,"eyebrow":"Vendor","title":"Amber Spindle Ltd","tone":"teal"}],"edges":[{"from":"p1","to":"p2","label":"SPA"}]}' --replace
lanoffice canvas timeline <canvas-id-or-dir> '{"title":"Timeline of Events","events":[{"date":"4 Jan 2022","title":"Agreement signed","detail":"Formal SPA executed","tone":"teal","highlight":"amber"}]}'
lanoffice canvas lint <canvas-id-or-dir> --fix

# Capture a crisp Retina PNG preview (for off-LAN / visual channel delivery)
lanoffice capture <id-or-file> --out "$(pwd)/preview.png"

# Detach a file or artifact from the Hub without deleting disk files
lanoffice unmount <file-or-studio-id>

# Stop the singleton daemon cleanly
lanoffice stop
```

## 8. Privacy & Compliance Rules
- All files remain strictly on the host machine's disk (`workspace/` or `--in-place` target path). Nothing is uploaded to external clouds.
- Every version is archived under `workspace/.lanoffice/history/<id>/` for lossless rollback and exact `delta` comparison.
- Users install and operate this skill independently under the Apache-2.0 license.
