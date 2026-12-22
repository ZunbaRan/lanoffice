---
name: app-desk
description: "Personal 'Lawrence's Desk' Web App (per-Owner isolated live browser viewport with one-click QR/login human takeover, console-free human presence status, and personal desk items) running on macOS and headless Linux UAT. Use when the user wants to see what Lawrence is doing, watch live browser actions, or sign in / scan a QR code inside Lawrence's browser."
license: Apache-2.0
---

# `app-desk` — Lawrence's Desk (Live Presence & Browser Collaboration Skill)

`app-desk` gives each Lawrence whitelist Owner their own private, warm **"Lawrence's Desk"** link (`/app/<owner_token>/desk`), working identically on **macOS** and **headless Linux UAT** servers with zero developer console clutter:

- **Warm Presence (Zero Console)**: Translates background tool work into a single human-language status sentence (*"Reading contract.docx…"*, *"Opening webpage · www.gov.cn…"*) alongside recent milestones and the Owner's personal desk cards (upcoming schedule, latest intelligence briefings, active workspace documents, and pending forms).
- **Per-Owner Isolated Live Browser Stage**: Whenever Lawrence uses `agent-browser --session <vault_key>`, a live browser window automatically unfolds in the center of **that Owner's** Desk (`ack`-paced WebSocket screencast over `:7890`), strictly isolated from every other Owner's cookies, tabs, and login state.
- **One-Click Human Takeover for QR / 2FA Login**: Watching is read-only by default. When Lawrence hits a login wall, QR code, or verification gate, the user taps **"Take Over" ("我来操作一下")** on mobile or desktop to click/type/scan directly in the live browser, then taps **"Hand Back to Lawrence" ("交还给 Lawrence")** to wake the active Lawrence conversation and continue.

---

## 1. Prerequisites, Self-Install & Self-Update

Verify `artifacts-app` is installed (`command -v artifacts-app || test -x ~/.local/bin/artifacts-app`). If missing:

```bash
git clone https://github.com/ZunbaRan/lanoffice.git ~/.lanoffice-src
cd ~/.lanoffice-src && ./scripts/build.sh
mkdir -p ~/.local/bin ~/.lanoffice
ln -sf ~/.lanoffice-src/bin/artifacts-app ~/.local/bin/artifacts-app
ln -sf ~/.lanoffice-src/bin/lanoffice ~/.local/bin/lanoffice
```

To **update** `app-desk` and the runtime to the latest version:

```bash
artifacts-app update
```

---

## 2. Opening the Owner's Personal Desk

Always run `artifacts-app open desk` first to resolve the calling user's `vault_key` (e.g. `owner-luhuanyu`), bind the active Lawrence session, and obtain their private Desk URL:

```bash
artifacts-app open desk
```

Share the returned `lan_url` (and optional `artifacts-app capture desk --out "$(pwd)/desk_preview.png"` snapshot) with the user.

---

## 3. Mandatory Per-Owner Browser Isolation Rule (`--session <vault_key>`)

Whenever you browse websites for a user with `agent-browser`, **ALWAYS pass `--session <vault_key>`** (using the `vault.vault_key` returned by `artifacts-app open desk`, e.g. `owner-luhuanyu`) and enable streaming so the live browser stage automatically unfolds on that Owner's Desk and never shares cookies or tabs with other Owners:

```bash
# 1. Resolve Owner Vault key (e.g. VAULT_KEY="owner-luhuanyu")
artifacts-app open desk

# 2. Launch/navigate inside this Owner's isolated browser session (streaming is on by default; ensure enabled idempotently)
agent-browser --session "<vault_key>" set viewport 1280 800
agent-browser --session "<vault_key>" open "https://example.com"
agent-browser --session "<vault_key>" stream enable 2>/dev/null || true

# 3. Inspect & interact as usual — every navigation, scroll, fill, and click streams live to the Owner's Desk!
agent-browser --session "<vault_key>" snapshot -i
agent-browser --session "<vault_key>" click @e1

# 4. Close the browser window when the web task is completely finished (optional; keep open if user is watching or signed in)
agent-browser --session "<vault_key>" close
```

---

## 4. Handling QR Code / Sign-In Human Takeover (`desk_browser_handback`)

1. If you encounter a login page, QR code, or verification step that requires the user's personal credentials, **do NOT close the browser**. Leave `agent-browser --session "<vault_key>"` open on that page, send the user their Desk `lan_url`, and invite them to tap **"Take Over" ("我来操作一下")** to complete sign-in.
2. When the user taps **"Hand Back to Lawrence" ("交还给 Lawrence")**, your session automatically receives:
   `[Artifacts App Callback · Skill: app-desk · Action: desk_browser_handback]`
3. Immediately inspect the post-login page in that same Owner session and continue the task:
   ```bash
   agent-browser --session "<vault_key>" get url
   agent-browser --session "<vault_key>" snapshot -i
   ```
