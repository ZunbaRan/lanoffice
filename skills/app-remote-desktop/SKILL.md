---
name: app-remote-desktop
description: "Per-Owner WebRTC + H.264 full graphical Remote Desktop Web App (single-port ICE-UDP/TCP mux + DataChannel keyboard/mouse takeover, isolated Xvfb virtual desktops per Owner on Linux UAT, and VideoToolbox hardware H.264 on macOS). Use ONLY when the user explicitly asks for a full Remote Desktop or when Lawrence needs to run graphical desktop software inside an Owner's isolated virtual display."
license: Apache-2.0
---

# `app-remote-desktop` — WebRTC + H.264 Full Remote Desktop Skill

`app-remote-desktop` provides a low-latency **WebRTC + H.264 Remote Desktop** (`/app/<owner_token>/remote-desktop`) powered by the standalone `remote-desktop` engine (`pion/webrtc` + H.264 RTP + WebRTC `DataChannel` input):

- **Linux UAT (True Multi-Owner Desktop Isolation)**: Automatically spawns an isolated virtual X11 display (`Xvfb :101`, `:102`, …) and private `HOME` (`~/.lanoffice/owners/<vault_key>/desktop-home/`) per Owner, encodes live H.264 video, and auto-hibernates after 12 minutes of inactivity.
- **macOS Local Host**: Encodes the host's virtual (`minami-yomado`) or physical display using Apple Silicon `VideoToolbox` hardware H.264 (`< 2%` CPU), strictly restricted to the primary host Owner so non-primary Owners can never view the host macOS account.
- **Firewall-Proof Single-Port WebRTC**: Multiplexes both **ICE-UDP** and **ICE-TCP** on a single port (`:7893`), falling back to TCP automatically behind restrictive UAT firewalls without requiring an external TURN server.
- **Read-Only Default + One-Click Takeover**: Viewers watch safely in read-only mode until tapping **"Take Over" ("我来操作一下")** to control mouse/keyboard over WebRTC `DataChannel`, then tap **"Hand Back to Lawrence" ("交还给 Lawrence")** to notify the active session.

---

## 1. Prerequisites, Self-Install & Self-Update

Verify both `artifacts-app` and `remote-desktop` are installed (`command -v remote-desktop || test -x ~/.local/bin/remote-desktop`), plus `ffmpeg` (and `xvfb openbox xdotool` on Linux UAT):

```bash
git clone https://github.com/ZunbaRan/lanoffice.git ~/.lanoffice-src
cd ~/.lanoffice-src && ./scripts/build.sh
mkdir -p ~/.local/bin ~/.lanoffice
ln -sf ~/.lanoffice-src/bin/lanoffice ~/.local/bin/lanoffice
ln -sf ~/.lanoffice-src/bin/artifacts-app ~/.local/bin/artifacts-app
ln -sf ~/.lanoffice-src/bin/remote-desktop ~/.local/bin/remote-desktop
```

To **update** `app-remote-desktop` and all binaries to the latest version:

```bash
lanoffice update
```

---

## 2. Opening the Owner's WebRTC Remote Desktop

Run `artifacts-app open remote-desktop` to resolve the user's `vault_key`, bind the active Lawrence session, and retrieve their private WebRTC Remote Desktop URL:

```bash
artifacts-app open remote-desktop
```

Share the returned `lan_url` with the user. When the user opens the link, the `lanoffice` `:7890` gateway automatically wakes the `remote-desktop` daemon on loopback (`127.0.0.1:7892`) and completes the WebRTC H.264 handshake.

---

## 3. Launching Graphical Apps Inside an Owner's Linux Virtual Desktop

On **Linux UAT**, use `remote-desktop env --vault <vault_key>` to start (or attach to) that Owner's dedicated `Xvfb` display (`DISPLAY=:101`, isolated `HOME`) before launching graphical software (`libreoffice`, `chromium`, desktop business apps):

```bash
# 1. Resolve the Owner's vault_key (e.g. owner-luhuanyu)
artifacts-app open remote-desktop

# 2. Export the Owner's isolated DISPLAY and HOME, then launch any GUI application into their Remote Desktop
eval "$(remote-desktop env --vault <vault_key>)"
libreoffice --norestore /path/to/contract.docx >/dev/null 2>&1 &
```

To check active encoder / resolution / connected WebRTC peer count:

```bash
remote-desktop status --vault <vault_key>
```
