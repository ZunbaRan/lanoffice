# Architecture Overview

This repository houses two independent AI Agent Skills — **`lanoffice`** and **`artifacts-app`** — backed by a single host-level pure-Go daemon.

---

## 1. Host-Level Singleton Daemon (`pkg/daemon`)

When a skill is installed globally in multi-workspace agent runtimes such as Lawrence, the skill files are mirrored across every workspace. Spawning one server per workspace would cause port collisions and fragmented state.

To prevent this:
- Both `lanoffice ensure` and `artifacts-app ensure` acquire a non-blocking OS advisory `flock` on `~/.lanoffice/daemon.lock` and publish runtime metadata to `~/.lanoffice/daemon.json`.
- If a healthy daemon is already listening (default `:7890`), `ensure` returns its URLs in ~5 ms (`"already_running": true`).

---

## 2. Multi-Skill Separation of Concerns

### Skill A: `lanoffice` (`skills/lanoffice`, `pkg/office`, `pkg/artifacts`, `pkg/lanhub`)
- **Audience & Mode**: Multi-user LAN document collaboration and rich visual canvas presentation, grouped by **Case / Project Workspace** (`project.toml`).
- **Option B LAN Isolation**: Bare LAN requests to `http://<lan-ip>:7890/` are locked. Guests only access explicitly shared documents or single-workspace tokenized links (`/?ws=<id>&t=<token>`).
- **Two-Track Review**: Native Office annotations (`word/comments.xml`) stay inside the file for formal external delivery; internal LAN discussion threads stay in room metadata and support `@Lawrence` callbacks.

### Skill B: `artifacts-app` (`skills/artifacts-app`, `pkg/apps`)
- **Audience & Mode**: **Single-user personal interactive Web Apps**, grouped by **Owner** rather than by workspace, with zero document-commenting or LAN cursor chrome.
- **Immutable Built-in App Set**: Every Owner Vault exposes strictly two default apps:
  1. `calendar` (`/app/<access_token>/calendar`)
  2. `subscriptions` (`/app/<access_token>/subscriptions`)
- **Access Control**: Each Owner Vault mints a 192-bit random `access_token`. Personal apps are never listed on the workspace Hub `/` and have no public LAN sharing UI.

---

## 3. Per-Owner Vault Resolution (`pkg/apps/owner.go`)

Lawrence allows operators to assign the same `lawrence_owner` label to contacts across different messaging channels (e.g., Feishu, WhatsApp, Email) in **Settings → Gateway → Whitelist**, while keeping `guardWorkspacePermissions` strict across individual contact workspace directories.

`pkg/apps` bridges this cleanly without modifying Lawrence core:
1. During any channel turn, `lawrence-plugin`'s `shell-env` hook injects `LAWRENCE_CONTACT_ID` and `LAWRENCE_THREAD_ID` into the CLI environment.
2. `artifacts-app` forwards these identifiers over loopback to `POST 127.0.0.1:7890/api/v1/apps/resolve`.
3. The daemon queries `GET 127.0.0.1:19020/api/threads/<threadId>` and `GET 127.0.0.1:19000/api/whitelist/contacts/<contactId>`:
   - **Assigned `owner`**: Normalized with NFC/whitespace rules matching Lawrence (`NormalizeOwnerName`) and mapped to `~/.lanoffice/owners/owner-<name>/`. All channels belonging to that natural person share one live Calendar and Subscriptions store.
   - **Unassigned 1:1 contact**: Isolated in `~/.lanoffice/owners/contact-<id>/`. If the operator assigns `lawrence_owner` later, `EnsureVault` automatically merges pre-existing events, subscriptions, and articles into `owner-<name>` on first access.
   - **Desktop / Host Console**: Mapped to `~/.lanoffice/owners/host-default/` (or `--owner <label>`).

---

## 4. Browser-to-Lawrence Session Callback Protocol (`pkg/apps/session_bridge.go`)

1. **Silent Persistence vs Explicit Wake-Up**:
   - Manual edits in **Calendar** save silently to `calendar.json` in real time without waking the LLM. Clicking **"Sync & Check with Lawrence"** explicitly wakes the bound Lawrence session with upcoming events and detected overlaps.
   - Submitting a new monitoring target in **Subscriptions** saves the target (`status: "provisioning"`) and immediately dispatches `"Track <Title> in the Subscriptions App"` to the bound Lawrence session.
2. **Turn-Gated Delivery**:
   - For channel-bound vaults (`cht-...`), `SessionBridge` resolves the latest `sessionId` via `:19020/api/threads/<threadId>`, prepends `[Gateway Thread <threadId>]` so `lawrence-plugin` binds channel environment variables automatically, and posts to `POST 127.0.0.1:19020/api/opencode/session/<sessionId>/message` (`agent: "channel"`), which serializes safely through Lawrence Daemon's directory turn lock (`watchWebTurn`).
   - For desktop console vaults, `SessionBridge` posts to the workspace's active OpenCode session (`chief` agent) through the same turn-gated endpoint, falling back to `opencode run --attach` when running outside Lawrence.
3. **Live Feedback**:
   - `SessionBridge` tracks completion and broadcasts `dispatch_updated`, `subscriptions_updated`, and `article_published` events over `/app/<token>/api/events` (SSE) so the open browser tab updates live.
