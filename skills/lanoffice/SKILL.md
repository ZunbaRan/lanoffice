---
name: lanoffice
description: Install, start, and operate a zero-cloud LAN collaborative Office & Artifacts workspace (GenOffice strict .docx/.pdf/.pptx/.xlsx + 7 lightweight pure-Go Artifacts Studio editors + 30Hz colored named LAN cursors & live review comments). Use when the user asks to install LanOffice, collaborate on Word/PDF/PPT/Excel or whiteboards/designs with teammates on the same Wi-Fi/intranet, or share a live local document link without cloud uploads.
license: Apache-2.0
---

# LanOffice — LAN Collaborative Office & Artifacts Skill

LanOffice runs a local, zero-cloud HTTP + WebSocket workspace server (`lanoffice`) so the user and teammates on the same LAN can co-edit and review both **strict Office files** (`.docx`, `.pdf`, `.pptx`, `.xlsx` via GenOffice Apache-2.0 pure-web renderers) and **lightweight Artifacts** (Docs, 85+ formula Sheets, 16:9 Slides, Infinite Design Canvas, Whiteboard, Design System, Verify UI) with live 30Hz colored named cursors, real-time review comments, and visible AI Agent activity badges.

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
lanoffice serve --port 7890 --dir ./workspace --name "主办人"
```

Read `lan_url` (e.g. `http://192.168.x.x:7890`) from `lanoffice status` and always present both `local_url` and `lan_url` to the user.

## 3. Common Workflows

### Open an existing local Word / PDF / PPT / Excel file for LAN collaboration
Use `--in-place` when opening files inside a thread/case workspace (such as **Lawrence / OpenCode**) so the file is edited in place without moving it outside the workspace sandbox:

```bash
# In-place mount (recommended for OpenCode / Lawrence thread workspaces)
lanoffice open --in-place /path/to/thread/contract.docx --dir "$(pwd)" --author "Lawrence"

# Or copy/import a standalone file into LanOffice's managed workspace
lanoffice open /path/to/contract.docx --author "AI助手"
```
This attaches a live LAN room (`office-<id>`), monitors disk changes automatically, and prints both local and LAN shareable URLs.

### Bridging Editor Requests Directly to OpenCode / Lawrence
Start `lanoffice serve` with the OpenCode adapter (auto-enabled when `opencode` is in `PATH`):

```bash
lanoffice serve --port 7890 --dir ./workspace --agent-adapter opencode --opencode-url http://127.0.0.1:4096 --agent-name "Lawrence"
```
- The native `Genspark` sidebar is hidden automatically and replaced by the right-hand **「✦ Lawrence + 局域网批注」** drawer.
- Users default to **「仅当前文档（快）」** (fresh lightweight document session) and can switch to **「继承本案会话（Fork）」** (`opencode run --attach ... --fork`) anytime without triggering external chat outbound delivery.
- Add `--agent-allow-lan` on trusted intranets if LAN teammates should execute Agent prompts directly without host approval.
- **Safety rule when executing prompts from LanOffice**: modify the target local file in place (preserving Track Changes & comments) and reply in the session text only—**never** call external outbound messaging tools (`lawrence send` / `dm`).

### Create a new strict Office file or lightweight Artifact
```bash
# Strict Office (.docx / .pdf / .pptx / .xlsx)
lanoffice new docx "2026年度合作框架协议"
lanoffice new pdf "评审文档"

# Lightweight Artifacts Studio (pure Go, zero Node runtime)
lanoffice new whiteboard "系统架构头脑风暴"
lanoffice new design "移动端首页原型"
lanoffice new sheet "Q3预算与排期测算"
lanoffice new slide "技术方案评审"
lanoffice new doc "项目需求文档"
```

### Broadcast visible AI Agent cursor & action badge into a live LAN room
Whenever you inspect, review, or modify a document while teammates have it open:

```bash
lanoffice agent-act --room office-<id> --actor "✦ AI 助手" --phase act --summary "正在核对违约金条款"
```

### List active files and online teammates
```bash
lanoffice list
```

## 4. Privacy & Compliance Rules
- All files remain strictly on the host machine's disk (`workspace/`). Nothing is uploaded to external clouds.
- Every save to a strict Office file archives the previous revision under `workspace/.lanoffice/history/<id>/` before atomically overwriting the file, and broadcasts a live `office_doc_updated` notification to all LAN collaborators.
- Users install and operate this skill independently under the Apache-2.0 license.
