---
name: lanoffice
description: Start and operate a zero-cloud LAN collaborative Office & Artifacts workspace (GenOffice strict .docx/.pdf/.pptx/.xlsx + 7 lightweight Artifacts Studio editors + 30Hz colored named LAN cursors & live review comments). Use when the user wants to collaborate on Office documents, contracts, spreadsheets, slides, whiteboards, or design prototypes with teammates on the same Wi-Fi/intranet, or share a live local document link without uploading files to the cloud.
license: Apache-2.0
---

# LanOffice — LAN Collaborative Office & Artifacts Skill

LanOffice runs a local, zero-cloud HTTP + WebSocket workspace server (`lanoffice`) so you and teammates on the same LAN can co-edit and review both **strict Office files** (`.docx`, `.pdf`, `.pptx`, `.xlsx` via GenOffice pure-web renderers) and **lightweight Artifacts** (Docs, 85+ formula Sheets, 16:9 Slides, Infinite Design Canvas, Whiteboard, Design System, Verify UI) with live 30Hz colored named cursors, real-time review comments, and visible AI Agent activity badges.

## 1. Prerequisites & First-Time Setup

Check whether `lanoffice` is installed in `PATH` or build it from source:

```bash
which lanoffice || (git clone https://github.com/ZunbaRan/lanoffice.git ~/.lanoffice-src && cd ~/.lanoffice-src && ./scripts/build.sh && ./scripts/build-office.sh && ln -sf "$(pwd)/bin/lanoffice" /usr/local/bin/lanoffice)
```

> Note: `./scripts/build.sh` builds the pure-Go single binary (Artifacts 7-in-1 + LAN Collab + Office API). `./scripts/build-office.sh` builds the Apache-2.0 GenOffice pure-browser web renderers (`docs`, `pdf`, `slides`, `sheets`) into `web/office-dist/` with zero Electron dependency.

## 2. Starting the LAN Collaborative Server

Start the server in the background bound to `0.0.0.0` so colleagues on the same LAN can join immediately:

```bash
lanoffice serve --port 7890 --dir ./workspace --name "主办人"
```

Verify status and retrieve the shareable LAN IP URL:

```bash
lanoffice status --server http://127.0.0.1:7890
```

Always share the returned `lan_url` (e.g. `http://192.168.x.x:7890/...`) with the user so teammates on the same LAN can click straight in.

## 3. Common Workflows

### Open an existing local Word / PDF / PPT / Excel file for LAN collaboration
```bash
lanoffice open /path/to/contract.docx --author "AI助手"
```
This imports the file into `workspace/office/`, attaches a live LAN room (`office-<id>`), and prints both the local URL and the LAN share URL.

### Create a new strict Office file or lightweight Artifact
```bash
# Strict Office (.docx / .pdf / .pptx / .xlsx)
lanoffice new docx "2026年度合作框架协议"
lanoffice new pdf "评审文档"

# Lightweight Artifacts Studio (pure Go, zero dependencies)
lanoffice new whiteboard "系统架构头脑风暴"
lanoffice new design "移动端首页原型"
lanoffice new sheet "Q3预算与排期测算"
lanoffice new slide "技术方案评审"
lanoffice new doc "项目需求文档"
```

### Emit visible AI Agent cursor & action badge into a live LAN room
When you edit or review a file that teammates have open in their browser, announce your action so everyone sees your calm purple `✦ AI Agent` trajectory badge:

```bash
lanoffice agent-act --room office-<id> --actor "✦ AI 法务助手" --phase act --summary "正在核对违约金条款"
```

### List active files and online teammates
```bash
lanoffice list
```

## 4. Privacy & Compliance Rules
- All files remain strictly on the host machine's disk (`workspace/`). Nothing is uploaded to external clouds.
- Every save to a strict Office file archives the previous revision under `workspace/.lanoffice/history/<id>/` before atomically overwriting the file, and broadcasts a live `office_doc_updated` notification to all LAN collaborators.
- Users install and run this skill independently under the Apache-2.0 license.
