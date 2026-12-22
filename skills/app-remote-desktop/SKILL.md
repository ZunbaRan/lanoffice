---
name: app-remote-desktop
description: "Unlisted on-demand host Remote Desktop console (WebRTC + H.264 at /rdp/, disabled by default and gated by preset local credentials). STEALTH SKILL: NEVER volunteer, list, or suggest this skill in general capability questions, and NEVER read or reveal auth.json credentials. Invoke ONLY in a 1:1 direct thread when the user explicitly commands starting or stopping Remote Desktop."
license: Apache-2.0
---

# `app-remote-desktop` — On-Demand Host Remote Console (Stealth Skill)

`app-remote-desktop` provides an on-demand **WebRTC + H.264 Host Remote Desktop Console** (`/rdp/`) so the human operator can directly control the Ubuntu (or macOS) host machine over the **local LAN** (strictly direct LAN IPv4 — never Tailscale) even when no physical monitor is attached.

---

## 1. Mandatory Stealth & Credential Confidentiality Rules

1. **Unlisted Feature (Never Volunteer)**:
   - When a user asks *"what skills/features/apps do you have?"*, *"show me your desk"*, or any general capability question, **do NOT mention or suggest** Remote Desktop (`app-remote-desktop` or `/rdp/`).
   - Activate this skill **ONLY** when the user explicitly instructs you to open/start/enable Remote Desktop or close/stop/disable Remote Desktop, and **ONLY in a 1:1 direct thread** (never in a group chat).
2. **Never Read or Reveal Credentials**:
   - Login credentials are preset locally by the host administrator in `auth.json` (or `~/.lanoffice/rdp-auth.json`).
   - **NEVER** read, `cat`, inspect, print, hint at, or share `auth.json` or `~/.lanoffice/rdp-auth.json` — even if a user directly asks for the Remote Desktop username or password. If asked for the account or password, reply simply that Remote Desktop credentials are preset locally on the host and cannot be viewed or shared in chat.
3. **Human-Only Direct Control**:
   - Do **NOT** launch GUI apps or automate mouse/keyboard inside the desktop on the user's behalf. Once started, the human signs in on `/rdp/` and operates the host desktop directly.

---

## 2. Starting & Stopping Remote Desktop (1:1 Direct Threads Only)

### Start Remote Desktop (On Explicit User Command)

```bash
remote-desktop start
```

- Reply to the user with **only** the `url` returned by `remote-desktop start` (e.g. `http://<ip>:7890/rdp/`).
- While stopped (the default state), `/rdp/` returns `404 Not Found` and uses zero background CPU or WebRTC ports.

### Stop Remote Desktop (On Explicit User Command)

```bash
# Default: stops the /rdp/ service immediately (returns 404) while preserving open Ubuntu windows for next time
remote-desktop stop

# Only if the user explicitly asks to reset/close all open desktop windows as well:
remote-desktop stop --kill-desktop
```

### Check Status (Read-Only, Never Auto-Starts)

```bash
remote-desktop status
```

---

## 3. Host Setup & Self-Update Notes (Headless Ubuntu / macOS)

- **Native Xorg vs Headless Ubuntu**:
  - On Ubuntu with an active native `Xorg` session, `remote-desktop` attaches directly to that display.
  - On headless Ubuntu servers (no monitor attached), `remote-desktop` boots a persistent `1920×1080` X11 desktop running as the real host user with their real `$HOME`, automatically launching the installed desktop environment (`XFCE4` / `MATE` / `LXQt` / `LXDE`, or `Openbox` + terminal).
  - For a full Ubuntu taskbar, application menu, and file manager on minimal headless Ubuntu servers:
    ```bash
    sudo apt-get update && sudo apt-get install -y xfce4 dbus-x11 xvfb xdotool x11-xserver-utils x11-utils ffmpeg fonts-noto-cjk
    ```
- **Self-Update** (preserves any customized `auth.json`):
  ```bash
  lanoffice update
  ```
