# LanOffice & Artifacts App

**Zero-cloud, Apache-2.0 Local & LAN Workspace Suite for AI Agents — structured as a multi-skill repository.**

This repository provides two independent AI Agent Skills powered by a single pure-Go host daemon (~10 MB, zero cloud, zero Docker, zero Electron):

| Skill ID | Skill Path | CLI Binary | Purpose |
| :--- | :--- | :--- | :--- |
| **`lanoffice`** | [`skills/lanoffice/SKILL.md`](skills/lanoffice/SKILL.md) | `lanoffice` | **LAN Collaborative Office & Visual Artifacts**: Strict `.docx`/`.pdf`/`.pptx`/`.xlsx` via GenOffice pure-web renderers + 7 lightweight pure-Go Studio editors (`doc`, `sheet`, `slide`, `design`, `whiteboard`, `design-system`, `verify`) with 30Hz named LAN cursors, `@Lawrence` comments, progressive delta sync, and Retina PNG capture. |
| **`artifacts-app`** | [`skills/artifacts-app/SKILL.md`](skills/artifacts-app/SKILL.md) | `artifacts-app` | **Personal Owner-Scoped Interactive Web Apps**: Two immutable built-in personal apps (**Calendar** & **Subscriptions RSS Reader**) unified per Lawrence whitelist `owner` across channels, with direct browser-to-session callbacks into the user's active Lawrence conversation. |

> **Bilingual Web UI**: All repository documentation, `SKILL.md` specifications, CLI interfaces, and architecture notes are written in English. The interactive Web UIs support English by default with an instant `EN | 中文` toggle.

---

## Repository Layout

```text
.
├── cmd/
│   ├── lanoffice/        # CLI & shared host-level singleton daemon (:7890)
│   └── artifacts-app/    # Standalone CLI for Owner-scoped personal Apps
├── pkg/
│   ├── apps/             # Per-Owner Vault store, Lawrence whitelist resolver, session bridge & bilingual Calendar/Subscriptions SPA
│   ├── office/           # Strict Office file store, OOXML delta sync, CDP Retina PNG capture & OpenCode/Lawrence comment bridge
│   ├── artifacts/        # 7 pure-Go lightweight Studio editors & collaborative theme bridge
│   ├── lanhub/           # 30Hz LAN WebSocket room hub, cursor presence & UDP discovery
│   └── daemon/           # OS flock singleton lock (~/.lanoffice/daemon.lock) & discovery manifest
├── skills/
│   ├── lanoffice/        # Independent Skill 1: LAN Collaborative Office & Visual Artifacts
│   └── artifacts-app/    # Independent Skill 2: Personal Owner-Scoped Interactive Apps
├── web/                  # Hub landing page, collab overlay SDK & static GenOffice dist
└── docs/                 # Architecture, roadmap & strict Office engine benchmark records
```

---

## Installing Skills

### 1. Lawrence Skill Manager (Install Either or Both Independently)

```bash
# Install Skill 1: LAN Collaborative Office & Visual Artifacts
lawrence skill install ZunbaRan/lanoffice --skillId lanoffice --scope global --force
lawrence skill global enable lanoffice

# Install Skill 2: Personal Owner-Scoped Interactive Apps (Calendar & Subscriptions)
lawrence skill install ZunbaRan/lanoffice --skillId artifacts-app --scope global --force
lawrence skill global enable artifacts-app
```

### 2. Generic Skills CLI (`Claude Code`, `Codex`, `OpenCode`, `Antigravity`, `Agent Lite`)

```bash
npx skills add ZunbaRan/lanoffice --skill lanoffice
npx skills add ZunbaRan/lanoffice --skill artifacts-app
```

### 3. Build Local Binaries From Source (macOS / Linux)

> **Prerequisites**: `git`, `go >= 1.25`, and `node >= 22` (Node is required only once at build time to bundle the static GenOffice web renderers; the runtime server requires **zero Node, zero Electron, and zero Docker**).

```bash
git clone https://github.com/ZunbaRan/lanoffice.git ~/.lanoffice-src
cd ~/.lanoffice-src

# 1. Run Go tests and compile both single-binary CLIs (bin/lanoffice & bin/artifacts-app)
./scripts/build.sh

# 2. Bundle static GenOffice web renderers (only needed for lanoffice strict Office rendering)
./scripts/build-office.sh

# 3. Link binaries into PATH
mkdir -p ~/.local/bin ~/.lanoffice
ln -sf ~/.lanoffice-src/bin/lanoffice ~/.local/bin/lanoffice
ln -sf ~/.lanoffice-src/bin/artifacts-app ~/.local/bin/artifacts-app
rm -rf ~/.lanoffice/office-dist && ln -sf ~/.lanoffice-src/web/office-dist ~/.lanoffice/office-dist
```

---

## Skill 1: `lanoffice` Quick Reference

```bash
# Idempotently ensure the host singleton server is running (~5ms reuse if already up)
lanoffice ensure

# Mount an existing Office file in-place inside its case workspace
lanoffice open /path/to/contract.docx --dir "$(pwd)" --author "Lawrence"

# Create a new strict Office document or lightweight visual Artifact
lanoffice new docx "Master Supply Agreement" --dir "$(pwd)"
lanoffice new design "Cross-Border M&A Timeline" --dir "$(pwd)"
lanoffice new whiteboard "Case Entity Relationship Map" --dir "$(pwd)"

# Progressive 3-layer change sync (avoids re-reading full documents into LLM context)
lanoffice check /path/to/contract.docx --reader main
lanoffice delta /path/to/contract.docx --reader main --scope all --mark-read
lanoffice inspect /path/to/contract.docx --query "1.2"

# Capture a crisp Retina 2x PNG preview for off-LAN chat channels
lanoffice capture <id-or-file> --out "$(pwd)/preview.png"
```

---

## Skill 2: `artifacts-app` Quick Reference

`artifacts-app` provisions **two fixed, immutable personal apps** per Owner Vault (`~/.lanoffice/owners/<vault_key>/`):

1. **Calendar (`/app/<token>/calendar`)**:
   - Month, Week (24-hour time grid with overlap layout & live current-time line), and Agenda views.
   - Manual event creation/editing saves silently in real time without consuming LLM tokens.
   - Clicking **"Sync & Check with Lawrence"** sends the upcoming schedule and detected overlaps directly to the user's bound Lawrence session.
2. **Subscriptions (`/app/<token>/subscriptions`)**:
   - Users add monitoring targets (topic title, monitoring prompt, optional target URLs, and reminder schedule).
   - Submitting a target dispatches `"Track <Title> in the Subscriptions App"` into the bound Lawrence session so Lawrence creates a native `lawrence schedule` recipe and collects an inaugural digest.
   - Feed view renders an **RSS-style card list** (left icon badge, headline, concise digest, source count). Clicking any card opens the **Reader Detail View** containing Lawrence's synthesized Markdown report, key takeaways, and verified evidence citations.

### Per-Owner Storage Unification
When invoked from a Lawrence channel turn (`$LAWRENCE_CONTACT_ID` / `$LAWRENCE_THREAD_ID`), the daemon queries the local Lawrence whitelist API (`127.0.0.1:19000/api/whitelist/contacts/<id>`) over loopback:
- Multiple channel contacts (e.g., Feishu + WhatsApp + Email) assigned the **same `lawrence_owner`** automatically read and write the **same Owner Vault** (`owner-<name>`).
- Unassigned 1:1 contacts remain isolated under `contact-<id>` (and seamlessly auto-merge if an `owner` label is assigned later).

```bash
# Ensure singleton daemon is up and print personal Calendar & Subscriptions URLs
artifacts-app ensure
artifacts-app open

# Inspect resolved Owner Vault & active Lawrence session binding
artifacts-app owner

# Manage Calendar events from CLI
artifacts-app calendar list
artifacts-app calendar add --title "Merger Filing Deadline" --start "2026-12-24T17:00:00+08:00" --category deadline
artifacts-app calendar conflicts

# Manage Subscriptions & publish synthesized RSS evidence articles
artifacts-app sub list
artifacts-app sub publish \
  --vault owner-alice \
  --sub sub_xxxxxx \
  --title "Weekly Export Control Digest" \
  --summary "Two new regulatory notices published this week affecting dual-use items." \
  --content-file ./digest.md \
  --sources '[{"title":"Notice #12","url":"https://example.com/notice-12","snippet":"Effective January 1..."}]'

# Capture Retina 2x PNG previews of Calendar or Subscriptions feed
artifacts-app capture calendar --out "$(pwd)/calendar.png"
artifacts-app capture subscriptions --out "$(pwd)/subscriptions.png"
```

---

## Documentation

- [`docs/ARCHITECTURE.md`](docs/ARCHITECTURE.md) — Multi-skill architecture, singleton daemon lock, Owner Vault resolution, and Lawrence session callback protocol.
- [`docs/ENGINE_BENCHMARK.md`](docs/ENGINE_BENCHMARK.md) — Strict `.docx` open-source rendering engine evaluation matrix and periodic re-testing rubric.
- [`docs/TODO.md`](docs/TODO.md) — Engineering roadmap.

## License

Licensed under the **Apache License, Version 2.0** ([`LICENSE`](LICENSE)). Third-party Apache-2.0 attributions (including GenOffice) are listed in [`NOTICE`](NOTICE).
