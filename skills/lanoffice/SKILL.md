---
name: lanoffice
description: Zero-cloud LAN collaborative Office & visual Artifacts workspace (GenOffice strict .docx/.pdf/.pptx/.xlsx + 7 lightweight pure-Go Artifacts Studio editors + crisp Retina PNG capture + 30Hz LAN cursors, comments, and progressive delta sync). Use to collaborate on Office files, whiteboards, timelines, or designs on the same LAN, AND proactively compose with other skills (e.g. contract review -> GenOffice redline review; case chronology / analysis -> visual Artifacts design/whiteboard + PNG snapshot) to deliver rich "图文并茂" channel updates (preview image for off-LAN readers + live LAN link for on-LAN teammates).
license: Apache-2.0
---

# LanOffice — LAN Collaborative Office & Visual Artifacts Skill

LanOffice runs a local, zero-cloud HTTP + WebSocket workspace server (`lanoffice`) so the user and teammates on the same LAN can co-edit and review both **strict Office files** (`.docx`, `.pdf`, `.pptx`, `.xlsx` via GenOffice Apache-2.0 pure-web renderers) and **lightweight visual Artifacts** (Docs, 85+ formula Sheets, 16:9 Slides, Infinite Design Canvas, Whiteboard, Design System) with live 30Hz colored named cursors, real-time auto-save, a strict two-track **「批注」 vs 「评论」** workflow, and built-in Retina PNG capture (`lanoffice capture`).

## 1. Self-Install Procedure (For AI Agents)

Check if `lanoffice` is already installed (`command -v lanoffice || test -x ~/.local/bin/lanoffice`). If not installed, run the following commands automatically (requires `git`, `go >= 1.25`, and `node >= 22` only for building the static GenOffice web bundle):

```bash
git clone https://github.com/ZunbaRan/lanoffice.git ~/.lanoffice-src
cd ~/.lanoffice-src
./scripts/build.sh
./scripts/build-office.sh
mkdir -p ~/.local/bin ~/.lanoffice ~/.agents/skills/lanoffice
ln -sf ~/.lanoffice-src/bin/lanoffice ~/.local/bin/lanoffice
rm -rf ~/.lanoffice/office-dist && ln -sf ~/.lanoffice-src/web/office-dist ~/.lanoffice/office-dist
cp ~/.lanoffice-src/SKILL.md ~/.agents/skills/lanoffice/SKILL.md
~/.local/bin/lanoffice version
```

> Note: `lanoffice` automatically discovers `~/.lanoffice/office-dist` (or `--office-dist <path>` / `LANOFFICE_OFFICE_DIST`), so it can be launched from any working directory.

## 2. Starting the Host-Level Singleton Server (Multi-Workspace Safe)

LanOffice enforces a **single host-level daemon** via an OS file lock (`~/.lanoffice/daemon.lock`) and discovery manifest (`~/.lanoffice/daemon.json`), so multiple workspaces (e.g. Lawrence case workspaces that each copy this skill) **never** spawn duplicate servers or collide on ports.

Always use the idempotent `lanoffice ensure` command first:

```bash
lanoffice ensure
```

- If the singleton server is already running, `lanoffice ensure` returns its `local_url` and `lan_url` in ~5 ms (`"already_running": true`) without starting a second instance.
- If not running, it starts the detached singleton daemon (`~/.lanoffice/hub`), connected to local OpenCode (`http://127.0.0.1:4096`), and waits until healthy.
- Calling `lanoffice serve` directly while another instance is running is strictly rejected.
- All CLI commands (`open`, `new`, `list`, `check`, `delta`, `inspect`, `capture`, `unmount`) automatically discover the active singleton from `~/.lanoffice/daemon.json`.

### Workspace Grouping & Option B Case-Level LAN Isolation
- Mounting a file (`lanoffice open <file> --dir "$(pwd)"`) or creating a Studio artifact (`lanoffice new design "案件时间线" --dir "$(pwd)"`) automatically binds it to the calling workspace (reading `[project] name` from `project.toml` if present, otherwise the directory name) while keeping files in place.
- On the host (`127.0.0.1`), `/` shows all workspaces grouped in the left sidebar.
- On the LAN (`192.168.x.x`), bare `/` is **locked** so guests never see unrelated cases; share either the specific document link (`LAN Doc` / `LAN URL`) or the tokenized single-workspace link (`LAN WS`, `/?ws=<id>&t=<token>`).

## 3. Composing With Other Skills & Choosing GenOffice vs Artifacts

Once `lanoffice` is installed, treat it as your **visual presentation & LAN collaboration layer** that upgrades the output of other skills — you do not have to wait for the user to explicitly say "lanoffice" when collaborative review or visual presentation clearly helps:

- **Strict Office (`GenOffice`: `lanoffice open <file>` or `lanoffice new docx|xlsx|pptx|pdf`)**:
  - Choose naturally from context whenever **exact Office formatting, Track Changes redlines, native Word/PDF annotations, or external file delivery** matters.
  - Pairs naturally with **contract review & formal drafting skills** (e.g. `contract-reviewer`, `document-redline-compare`, `docx`, `format-cn-formal-documents`, litigation/corporate filings): after generating or redlining a `.docx`, mount it in-place with `lanoffice open` so the user and colleagues can review redlines, leave native margin 「批注」, and `@Lawrence` in 「评论」.
- **Lightweight Visual Artifacts (`lanoffice new design|whiteboard|doc|slide|sheet|design-system`)**:
  - Choose naturally for **everyday lightweight documents** (when strict `.docx` layout isn't needed) and **rich visual storytelling / spatial synthesis**.
  - Pairs naturally with **chronology, research & analysis skills**:
    - **Case Timeline / Transaction Chronology (`chronology` 案件时间线)**: create `lanoffice new design "<案件时间线>" --dir "$(pwd)"`, write a clean, structured HTML5/CSS3/SVG visual timeline into `<Root>/project/Main.html`, then capture and share it!
    - **Evidence Mapping / Deal Structure / Brainstorming (`evidence-analysis`, `diligence-issue-extraction`)**: use `whiteboard` or `design` for spatial boards, `sheet` for calculation matrices, `slide` for pitch/review decks, or `doc` for lightweight team memos.

## 4. Channel "图文并茂" Dual Delivery (Visual Snapshot + LAN Link)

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
  1. Attach the PNG preview image alongside concise takeaways (**图文并茂**, immediately readable anywhere, even outside the LAN).
  2. Include the **LAN Doc / LAN URL** (and **LAN WS** when sharing a multi-file case hub) so teammates on the same Wi-Fi/intranet can click straight in to zoom, edit, comment, and `@Lawrence`.

## 5. Progressive Document Change Sync Protocol (CRITICAL FOR CONTEXT EFFICIENCY)

When the user discusses a document that has been mounted in LanOffice (for example, after reviewing it in the browser and returning to this chat session), **NEVER blindly re-read the entire `.docx` file**. Follow this 3-step progressive protocol strictly:

### Step 1 — Lightweight Change Beacon (`lanoffice check`, < 80 tokens)
Always run `check` first with your session/reader ID (e.g. `--reader main` or your OpenCode session ID):

```bash
lanoffice check /path/to/contract.docx --reader main
```

- If it prints **`CLEAN ... (0 changes)`**: Stop immediately. Nothing changed in the browser since your last read — answer directly from existing context without re-reading the document.
- If it prints **`DIRTY ... (comments=..., docx_comments_added=..., body_paras=...)`**: Proceed to Step 2 and fetch ONLY the changed scopes you need.

### Step 2 — Selective Delta Slice (`lanoffice delta`)
Fetch only what actually changed, and pass `--mark-read` to advance your independent reader watermark (without interfering with other sessions):

```bash
# Read only newly added/replied internal LAN 「评论」
lanoffice delta /path/to/contract.docx --reader main --scope comments --mark-read

# Read only newly added/edited/resolved native Word 「批注」(word/comments.xml) + their anchored clauses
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

## 6. Two-Track Workflow: 「批注」 vs 「评论」

- **Native Office 「批注」** (`word/comments.xml` in `.docx`, PDF notes, etc.): travels inside the file for external delivery. In Word, native annotations stay in paper-margin contextual balloons ("上下文") for formal remarks and human fine-tuning; they do **not** trigger `@Lawrence`. Browser edits auto-save within ~1.2s so `lanoffice check` sees them immediately.
- **Universal LAN 「评论」** (right-hand Office docked pane across Docs/PDF/Slides/Sheets): stored in LanOffice room metadata and **never written into the Office file**. Users select text -> click floating **`评论`** -> discuss or `@Lawrence`.
  - When responding to an `@Lawrence` comment asking for an **explanation / Q&A**, reply in text only and do **not** modify the disk file.
  - When responding to an `@Lawrence` comment asking to **edit clauses or add formal annotations**, edit the local file in place (preserving Track Changes `<w:ins>`/`<w:del>` authored as `Lawrence (AI)` and/or `word/comments.xml` annotations), then post a brief completion summary in your reply so LanOffice appends it back to that comment thread and hot-reloads the browser.
  - **Safety rule**: Never call external outbound messaging tools (`lawrence send` / `dm`, Feishu, WeChat, email) while serving a LanOffice comment request.

## 7. Common CLI Commands

```bash
# Ensure host singleton is up, then mount a case file in-place (prints LAN Doc + LAN WS links)
lanoffice ensure
lanoffice open /path/to/case/contract.docx --dir "$(pwd)" --author "Lawrence"

# Create a new strict Office file or lightweight visual Artifact inside the current case workspace
lanoffice new docx "2026年度合作框架协议" --dir "$(pwd)"
lanoffice new design "跨境并购案件时间线" --dir "$(pwd)"
lanoffice new whiteboard "系统架构头脑风暴" --dir "$(pwd)"
lanoffice new sheet "Q3预算与排期测算" --dir "$(pwd)"
lanoffice new slide "技术方案评审" --dir "$(pwd)"
lanoffice new doc "项目需求文档" --dir "$(pwd)"

# Capture a crisp Retina PNG preview (for off-LAN / "图文并茂" channel delivery)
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
