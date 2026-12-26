# Architecture Overview

This repository separates **collaborative workspace tools (`lanoffice`)**, a **business-agnostic personal App Runtime Base (`artifacts-app`)**, and **independent single-purpose App Skills (`app-calendar`, `app-subscriptions`, `app-form`)** — all served by one host-level singleton daemon.

---

## 1. Host-Level Singleton Daemon (`pkg/daemon`)

Both `lanoffice ensure` and `artifacts-app ensure` coordinate through an OS advisory `flock` on `~/.lanoffice/daemon.lock` and runtime manifest `~/.lanoffice/daemon.json`. Multiple workspaces and multiple installed skills reuse the single listening server (`:7890`) in ~5 ms without spawning duplicate processes.

---

## 2. Two-Layer Personal App Architecture ("1 Generic Base + N Independent App Skills")

Inspired by **Claude Artifacts (`window.storage`)** and **MCP Apps (`ui://` + progressive Skill loading)**, personal interactive apps are strictly decoupled into two layers:

### Layer 1: Pure Background Runtime Base (`pkg/apps` + `cmd/artifacts-app`)
The Go base holds **zero domain schemas** (no calendar or RSS structs in Go) and is **not** installed as a user-facing Skill in Lawrence. It provides five platform primitives:

1. **Per-Owner Vault Unification (`pkg/apps/owner.go`)**:
   - Reads `$LAWRENCE_CONTACT_ID` / `$LAWRENCE_THREAD_ID` injected by `lawrence-plugin`'s `shell-env` hook.
   - Queries local Lawrence Gateway (`127.0.0.1:19000/api/whitelist/contacts/<id>`) for `lawrence_owner`.
   - Contacts across Feishu, WhatsApp, or Email sharing the same `owner` automatically map to `~/.lanoffice/owners/owner-<name>/`. Unassigned 1:1 contacts isolate under `contact-<id>` and auto-merge into `owner-<name>` once an owner label is assigned.
2. **Scoped JSON Key-Value & Atomic Collection Store (`pkg/apps/store.go`)**:
   - Data for each app is strictly namespaced under `~/.lanoffice/owners/<vault_key>/apps/<app_id>/data/<key>.json`.
   - Exposes `window.appRuntime.storage` (plus a Claude-compatible `window.storage` facade) in the browser and `artifacts-app store` / `artifacts-app col` on the CLI, with real-time scoped SSE (`storage_updated`, `collection_updated`).
3. **Dynamic Zero-Compile App Registry (`pkg/apps/registry.go`)**:
   - Automatically discovers any folder containing `app.json` + `ui/index.html` inside `~/.lanoffice/apps/`, `~/.lawrence/user-skills/`, `~/.agents/skills/`, or `<repo>/skills/`.
   - Installing a new App Skill mounts `/app/<access_token>/<app_id>` immediately with zero Go recompilation.
4. **Pure Single-App Container & Mobile/Desktop Runtime Injection (`pkg/apps/runtime_sdk.go`)**:
   - Opening `/app/<access_token>/<app_id>` renders **only** that single App's standalone UI (never bundling unrelated app tabs into the header) and injects `<script src="/app/<token>/<app_id>/runtime.js"></script>`.
5. **Targeted Single-Skill Session Callback (`pkg/apps/session_bridge.go`)**:
   - Calling `window.appRuntime.sendToLawrence(...)` prepends `[Gateway Thread <threadId>]` (for channel sessions) and `[Artifacts App Callback · Skill: <skill_id> · App: <app_id>]`, instructing Lawrence through its turn-gated `:19020/api/opencode/session/<id>/message` API to handle the payload using **only** `<skill_id>`.

### Layer 2: Independent Mobile- & Desktop-Responsive App Skills (`skills/app-*`)
- **`skills/app-calendar`** (`app-calendar`): Day (mobile default with 7-day strip), Week (desktop 7-column overlap grid), Month, and Agenda views; silent local persistence; explicit Lawrence conflict check.
- **`skills/app-subscriptions`** (`app-subscriptions`): Prompt/URL recurring tracker integrated with `lawrence schedule create`; mobile topic filter chips; RSS card list + Markdown evidence reader.
- **`skills/app-form`** (`app-form`): Schema-driven mobile/desktop questionnaires and multi-option decision cards with sticky mobile submit bar and live Lawrence receipt streaming.
- **`skills/lawrence-desk`** (`lawrence-desk`): Console-free **"Lawrence's Desk"** personal desktop & App Dock combining OpenCode human-language presence translation (`pkg/apps/desk_presence.go`), per-Owner isolated `agent-browser --session <vault_key>` live WebSocket screencast streaming + QR/2FA human takeover (`pkg/apps/desk_browser.go`), and Owner-scoped desktop widgets across macOS and headless Linux UAT.
- **`skills/app-remote-desktop`** (`app-remote-desktop` + optional standalone `cmd/remote-desktop` binary): Full graphical **WebRTC + H.264 Remote Desktop** (`pkg/remotedesktop`) built on `pion/webrtc/v4` with single-port `ICE-UDP` + `ICE-TCP` firewall traversal, WebRTC `DataChannel` mouse/keyboard takeover, per-Owner isolated `Xvfb` virtual displays on Linux UAT, and `VideoToolbox` hardware H.264 encoding on macOS (kept in a separate binary so `lanoffice` and `artifacts-app` gain zero WebRTC dependency weight).
