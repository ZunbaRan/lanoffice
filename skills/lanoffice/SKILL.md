---
name: lanoffice
description: Install, start, and operate a zero-cloud LAN collaborative Office & Artifacts workspace (GenOffice strict .docx/.pdf/.pptx/.xlsx + 7 lightweight pure-Go Artifacts Studio editors + 30Hz colored named LAN cursors, universal internal comments, real-time auto-save, and progressive delta sync). Use when the user asks to install LanOffice, collaborate on Word/PDF/PPT/Excel or whiteboards/designs with teammates on the same Wi-Fi/intranet, or check/sync browser edits and comments from an external OpenCode/Agent session.
license: Apache-2.0
---

# LanOffice — LAN Collaborative Office & Artifacts Skill

LanOffice runs a local, zero-cloud HTTP + WebSocket workspace server (`lanoffice`) so the user and teammates on the same LAN can co-edit and review both **strict Office files** (`.docx`, `.pdf`, `.pptx`, `.xlsx` via GenOffice Apache-2.0 pure-web renderers) and **lightweight Artifacts** (Docs, 85+ formula Sheets, 16:9 Slides, Infinite Design Canvas, Whiteboard, Design System, Verify UI) with live 30Hz colored named cursors, real-time auto-save, and a strict two-track **「批注」 vs 「评论」** workflow.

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

## 2. Starting the LAN Server

Check if a server is already running first:

```bash
lanoffice status --server http://127.0.0.1:7890
```

If not running, launch it as a background process bound to `0.0.0.0` so teammates on the same LAN can join immediately:

```bash
lanoffice serve --port 7890 --dir ./workspace --name "主办人" --agent-adapter opencode --opencode-url http://127.0.0.1:4096 --agent-name "Lawrence"
```

Read `lan_url` (e.g. `http://192.168.x.x:7890`) from `lanoffice status` and always present both `local_url` and `lan_url` to the user.

## 3. Progressive Document Change Sync Protocol (CRITICAL FOR CONTEXT EFFICIENCY)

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

## 4. Two-Track Workflow: 「批注」 vs 「评论」

- **Native Office 「批注」** (`word/comments.xml` in `.docx`, PDF notes, etc.): travels inside the file for external delivery. In Word, native annotations stay in paper-margin contextual balloons ("上下文") for formal remarks and human fine-tuning; they do **not** trigger `@Lawrence`. Browser edits auto-save within ~1.2s so `lanoffice check` sees them immediately.
- **Universal LAN 「评论」** (right-hand Office docked pane across Docs/PDF/Slides/Sheets): stored in LanOffice room metadata and **never written into the Office file**. Users select text -> click floating **`评论`** -> discuss or `@Lawrence`.
  - When responding to an `@Lawrence` comment asking for an **explanation / Q&A**, reply in text only and do **not** modify the disk file.
  - When responding to an `@Lawrence` comment asking to **edit clauses or add formal annotations**, edit the local file in place (preserving Track Changes `<w:ins>`/`<w:del>` authored as `Lawrence (AI)` and/or `word/comments.xml` annotations), then post a brief completion summary in your reply so LanOffice appends it back to that comment thread and hot-reloads the browser.
  - **Safety rule**: Never call external outbound messaging tools (`lawrence send` / `dm`, Feishu, WeChat, email) while serving a LanOffice comment request.

## 5. Common CLI Commands

```bash
# Mount an existing local file in-place (recommended for OpenCode / case workspaces)
lanoffice open --in-place /path/to/thread/contract.docx --dir "$(pwd)" --author "Lawrence"

# Or copy/import a standalone file into LanOffice's managed workspace
lanoffice open /path/to/contract.docx --author "AI助手"

# Create a new strict Office file or lightweight Artifact
lanoffice new docx "2026年度合作框架协议"
lanoffice new pdf "评审文档"
lanoffice new whiteboard "系统架构头脑风暴"
lanoffice new design "移动端首页原型"
lanoffice new sheet "Q3预算与排期测算"
lanoffice new slide "技术方案评审"

# Broadcast visible AI Agent cursor & action badge into a live LAN room
lanoffice agent-act --room office-<id> --actor "✦ AI 助手" --phase act --summary "正在核对违约金条款"

# List active files and online teammates
lanoffice list
```

## 6. Privacy & Compliance Rules
- All files remain strictly on the host machine's disk (`workspace/` or `--in-place` target path). Nothing is uploaded to external clouds.
- Every version is archived under `workspace/.lanoffice/history/<id>/` for lossless rollback and exact `delta` comparison.
- Users install and operate this skill independently under the Apache-2.0 license.
