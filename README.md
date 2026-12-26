# LanOffice & Personal App Skills Suite

**Zero-cloud, Apache-2.0 Local & LAN Workspace Suite for AI Agents — structured as a multi-skill repository.**

This repository combines **LAN collaborative document & canvas tools (`lanoffice`)** with a **business-agnostic personal App runtime base (`artifacts-app`)**, **Lawrence's Personal Desk & App Dock (`lawrence-desk`)**, **independent mobile- & desktop-ready App Skills (`app-calendar`, `app-subscriptions`, `app-form`)**, and an **optional WebRTC + H.264 Remote Desktop engine (`app-remote-desktop`)** — zero cloud, zero Docker required, Apache-2.0.

---

## Independent Skills in This Repository

Every skill under `skills/` is **completely self-contained and optional**. Install only the skills you want; your AI Agent loads only the single matching skill on each turn.

| Skill ID | Skill Path | CLI Binary | Purpose |
| :--- | :--- | :--- | :--- |
| **`lanoffice`** | [`skills/lanoffice/SKILL.md`](skills/lanoffice/SKILL.md) | `lanoffice` | **LAN Collaborative Office & Visual Artifacts**: Strict `.docx`/`.pdf`/`.pptx`/`.xlsx` via GenOffice pure-web renderers + 7 lightweight pure-Go Studio editors (`doc`, `sheet`, `slide`, `design`, `whiteboard`, `design-system`, `verify`) with 30Hz named cursors, `@Lawrence` comments, progressive delta sync, and Retina PNG capture. |
| **`app-calendar`** | [`skills/app-calendar/SKILL.md`](skills/app-calendar/SKILL.md) | `artifacts-app` | **Standalone Visual Calendar App**: Mobile-first Day view + Desktop 7-column Week, Month, and Agenda views, silent real-time Owner persistence, conflict detection, and explicit **"Sync & Check with Lawrence"** callback. |
| **`app-subscriptions`** | [`skills/app-subscriptions/SKILL.md`](skills/app-subscriptions/SKILL.md) | `artifacts-app` | **Standalone Scheduled Subscriptions & RSS Reader App**: Prompt- & URL-driven recurring monitors backed by native `lawrence schedule` cron recipes, rendered as an RSS card feed opening into cited Markdown synthesis articles. |
| **`app-form`** | [`skills/app-form/SKILL.md`](skills/app-form/SKILL.md) | `artifacts-app` | **Standalone Interactive Form & Decision Card App**: Mobile-friendly schema-driven questionnaires, intake forms, and multi-option approval cards that submit structured JSON directly back into the bound Lawrence session. |
| **`lawrence-desk`** | [`skills/lawrence-desk/SKILL.md`](skills/lawrence-desk/SKILL.md) | `artifacts-app` | **Lawrence's Desk (Personal Desktop, App Dock & Live Browser Collaboration)**: Warm, console-free personal desktop & macOS-style App Dock showing what Lawrence is doing in human language, Owner-scoped desk widgets, live `agent-browser --session <owner>` viewport streaming on macOS & headless Linux UAT, and one-click QR/login human takeover. |
| **`app-remote-desktop`** | [`skills/app-remote-desktop/SKILL.md`](skills/app-remote-desktop/SKILL.md) | `remote-desktop` | **On-Demand Host Remote Console (Stealth Skill)**: Optional, disabled-by-default WebRTC + H.264 host console (`/rdp/`) gated by preset local `auth.json` login credentials, attaching directly to Ubuntu native `Xorg` or a persistent real-`$HOME` headless Ubuntu desktop (or macOS `VideoToolbox`) for direct human mouse/keyboard control. |

> **Pure Background App Runtime Base**: `artifacts-app` (`pkg/apps` + `cmd/artifacts-app`) is a pure background container (not installed as a skill itself). It provides per-Owner storage (`window.appRuntime.storage` / `window.storage`), dynamic `app.json` + `ui/index.html` discovery, SSE live sync, Retina mobile/desktop screenshots, and targeted single-skill Lawrence session callbacks. Adding a new App Skill requires **zero Go code changes and zero binary recompilation**.

---

## Repository Layout

```text
.
├── cmd/
│   ├── lanoffice/            # CLI & shared host-level singleton daemon (:7890)
│   ├── artifacts-app/        # Generic background App Runtime CLI (open, store, col, app, capture)
│   └── remote-desktop/       # Optional standalone WebRTC + H.264 Remote Desktop daemon (:7892 / :7893)
├── pkg/
│   ├── apps/                 # Owner Vault store, dynamic App Registry, Desk presence/browser WS bridge & RDP proxy
│   ├── remotedesktop/        # Pure-Go pion/webrtc H.264 Annex-B RTP pipeline, ICE-UDP/TCP mux & X11/macOS input
│   ├── office/               # Strict Office store, OOXML delta sync, CDP Retina capture & comment bridge
│   ├── artifacts/            # 7 pure-Go lightweight Studio editors & collaborative theme bridge
│   ├── lanhub/               # 30Hz LAN WebSocket room hub, cursor presence & UDP discovery
│   └── daemon/               # OS flock singleton lock (~/.lanoffice/daemon.lock) & discovery manifest
├── skills/
│   ├── lanoffice/            # Independent Skill: LAN Collaborative Office & Visual Artifacts
│   ├── app-calendar/         # Independent App Skill: Standalone Calendar (SKILL.md + app.json + ui/index.html)
│   ├── app-subscriptions/    # Independent App Skill: Standalone Subscriptions RSS Reader
│   ├── app-form/             # Independent App Skill: Standalone Interactive Form & Decision Card
│   ├── lawrence-desk/        # Personal Desktop & App Dock Skill: Lawrence's Desk (Presence + Dock + Live Browser)
│   └── app-remote-desktop/   # Stealth Operator Skill: On-demand WebRTC + H.264 host console (/rdp/ + auth.json)
├── web/                      # Hub landing page, collab overlay SDK & static GenOffice dist
└── docs/                     # Architecture, roadmap & strict Office engine benchmark records
```

---

## Installing Skills

### 1. Lawrence Skill Manager (Install Any Subset Independently)

```bash
# Collaborative Office & Visual Studio Artifacts
lawrence skill install ZunbaRan/lanoffice --skillId lanoffice --scope global --force
lawrence skill global enable lanoffice

# Standalone Personal App Skills (enable only the ones you want!)
lawrence skill install ZunbaRan/lanoffice --skillId app-calendar --scope global --force
lawrence skill global enable app-calendar

lawrence skill install ZunbaRan/lanoffice --skillId app-subscriptions --scope global --force
lawrence skill global enable app-subscriptions

lawrence skill install ZunbaRan/lanoffice --skillId app-form --scope global --force
lawrence skill global enable app-form

lawrence skill install ZunbaRan/lanoffice --skillId lawrence-desk --scope global --force
lawrence skill global enable lawrence-desk

lawrence skill install ZunbaRan/lanoffice --skillId app-remote-desktop --scope global --force
lawrence skill global enable app-remote-desktop
```

### 2. Generic Skills CLI (`Claude Code`, `Codex`, `OpenCode`, `Antigravity`, `Agent Lite`)

```bash
npx skills add ZunbaRan/lanoffice --skill lanoffice
npx skills add ZunbaRan/lanoffice --skill app-calendar
npx skills add ZunbaRan/lanoffice --skill app-subscriptions
npx skills add ZunbaRan/lanoffice --skill app-form
npx skills add ZunbaRan/lanoffice --skill lawrence-desk
npx skills add ZunbaRan/lanoffice --skill app-remote-desktop
```

### 3. Build Local Runtime Binaries From Source (macOS / Linux)

```bash
git clone https://github.com/ZunbaRan/lanoffice.git ~/.lanoffice-src
cd ~/.lanoffice-src
./scripts/build.sh
./scripts/build-office.sh

mkdir -p ~/.local/bin ~/.lanoffice
ln -sf ~/.lanoffice-src/bin/lanoffice ~/.local/bin/lanoffice
ln -sf ~/.lanoffice-src/bin/artifacts-app ~/.local/bin/artifacts-app
ln -sf ~/.lanoffice-src/bin/remote-desktop ~/.local/bin/remote-desktop
rm -rf ~/.lanoffice/office-dist && ln -sf ~/.lanoffice-src/web/office-dist ~/.lanoffice/office-dist
```

---

## Updating LanOffice & App Skills (For Lawrence & AI Agents)

When a user asks Lawrence (or another AI Agent) to update LanOffice or any installed App Skill (`app-calendar`, `app-subscriptions`, `app-form`), run the idempotent self-update command:

```bash
# Option A: One-command CLI self-update (recommended when lanoffice is already installed)
lanoffice update

# Option B: Direct script execution (works even if binaries are outdated or missing)
curl -fsSL https://raw.githubusercontent.com/ZunbaRan/lanoffice/main/scripts/update.sh | bash
```

What `lanoffice update` (`scripts/update.sh`) does safely:
1. **Pulls & Rebuilds**: Fast-forwards the local git checkout (`~/.lanoffice-src` or linked source checkout) and rebuilds `lanoffice` + `artifacts-app` (or downloads prebuilt GitHub Release binaries if `go` is unavailable).
2. **Updates Installed Skills Only**: Refreshes `SKILL.md`, `app.json`, and `ui/` ONLY for the skills currently installed in `~/.lawrence/user-skills/` and `~/.agents/skills/` — never force-installing optional skills the user did not enable.
3. **Zero Data Loss**: Leaves all Owner Vaults (`~/.lanoffice/owners/`), mounted Office workspaces, Studio artifacts, and comments (`~/.lanoffice/hub/`) untouched.
4. **Hot Daemon Restart**: Automatically restarts the `:7890` singleton daemon if it was running so embedded UI and runtime updates take effect immediately.

To force-refresh a single skill definition via the Lawrence Skill Manager CLI:

```bash
lawrence skill install ZunbaRan/lanoffice --skillId lanoffice --scope global --force
lawrence skill install ZunbaRan/lanoffice --skillId app-calendar --scope global --force
lawrence skill install ZunbaRan/lanoffice --skillId app-subscriptions --scope global --force
lawrence skill install ZunbaRan/lanoffice --skillId app-form --scope global --force
lawrence skill install ZunbaRan/lanoffice --skillId lawrence-desk --scope global --force
lawrence skill install ZunbaRan/lanoffice --skillId app-remote-desktop --scope global --force
```

---

## Authoring a Custom App Skill (Zero Go Recompilation)

Any developer or agent can create a new personal App Skill in 3 files:

```text
my-custom-app/
├── SKILL.md          # Instructions teaching the Agent how to read/write collections & handle callbacks
├── app.json          # {"id":"kanban","skill_id":"app-kanban","title_en":"Kanban","title_zh":"看板","icon":"🗂️"}
└── ui/
    └── index.html    # Responsive single-page HTML calling window.appRuntime.storage & sendToLawrence()
```

Once installed into `~/.lawrence/user-skills/` or `~/.agents/skills/` (or registered via `artifacts-app app register --dir ./my-custom-app`), the running daemon automatically serves `/app/<owner_token>/kanban` with isolated Owner Vault storage, live SSE updates, mobile/desktop Retina capture, and targeted `app-kanban` session callbacks.

---

## Documentation

- [`docs/ARCHITECTURE.md`](docs/ARCHITECTURE.md) — Generic App Runtime Base, Owner Vault unification, dynamic App Skill discovery, and Lawrence session callback protocol.
- [`docs/ENGINE_BENCHMARK.md`](docs/ENGINE_BENCHMARK.md) — Strict `.docx` open-source rendering engine evaluation matrix.
- [`docs/TODO.md`](docs/TODO.md) — Engineering roadmap.

## License

Licensed under the **Apache License, Version 2.0** ([`LICENSE`](LICENSE)). Third-party Apache-2.0 attributions (including GenOffice) are listed in [`NOTICE`](NOTICE).
