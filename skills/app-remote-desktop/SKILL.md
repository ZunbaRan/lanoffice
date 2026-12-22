---
name: app-remote-desktop
description: "Per-Owner WebRTC + H.264 full graphical Remote Desktop Web App (single-port ICE-UDP/TCP mux + DataChannel keyboard/mouse takeover, isolated Xvfb virtual desktops per Owner on Linux UAT, and VideoToolbox hardware H.264 on macOS). Use in 1:1 direct threads ONLY when the user explicitly asks for a full Remote Desktop or when Lawrence needs to run graphical desktop software inside an Owner's Linux virtual display."
license: Apache-2.0
---

# `app-remote-desktop` — WebRTC + H.264 Full Remote Desktop Skill

`app-remote-desktop` provides a low-latency **WebRTC + H.264 Remote Desktop** (`/app/<owner_token>/remote-desktop`) powered by the standalone `remote-desktop` engine (`pion/webrtc` + single-slice H.264 + NACK/PLI recovery + WebRTC `DataChannel` input):

- **Linux UAT (Per-Owner X11 Virtual Displays)**: Spawns an isolated virtual X11 display (`Xvfb -displayfd -auth ~/.lanoffice/owners/<vault_key>/desktop-home/.Xauthority`), locked-down `openbox` window manager, and private `HOME` per Owner; streams `1280×720` H.264 video; and hibernates after 12 idle minutes once no viewers or GUI client windows remain.
- **macOS Local Host (Primary Host Owner Only)**: Encodes the primary Owner's virtual (`minami-yomado`) or physical display via Apple Silicon `VideoToolbox` hardware H.264. Configure `"primary_owner": "owner-<name>"` in `~/.lanoffice/config.json` (or `LANOFFICE_PRIMARY_OWNER`) to pin the macOS host Owner explicitly.
- **Single-Port ICE-UDP + ICE-TCP Mux (`:7893`)**: Multiplexes UDP and passive TCP media on port `:7893` for direct LAN / Tailscale / port-forwarded UAT access. On cloud UAT hosts behind a 1:1 NAT / Elastic IP, set `LANOFFICE_RDP_PUBLIC_IP="<public_or_tailscale_ip>"` and `LANOFFICE_PUBLIC_URL="http://<ip>:7890"` (ensure `:7893/udp` or `:7893/tcp` is reachable).
- **Read-Only Default + One-Click Takeover**: Viewers watch in read-only mode until tapping **"Take Over" ("我来操作一下")**, then tap **"Hand Back to Lawrence" ("交还给 Lawrence")** when done.

---

## 1. Prerequisites, Self-Install & Self-Update

Verify `artifacts-app`, `remote-desktop`, and `ffmpeg` are installed (plus `xvfb openbox xdotool x11-xserver-utils x11-utils fonts-noto-cjk` on Linux UAT, or optional `cliclick` on macOS):

```bash
git clone https://github.com/ZunbaRan/lanoffice.git ~/.lanoffice-src
cd ~/.lanoffice-src && ./scripts/build.sh
mkdir -p ~/.local/bin ~/.lanoffice
ln -sf ~/.lanoffice-src/bin/lanoffice ~/.local/bin/lanoffice
ln -sf ~/.lanoffice-src/bin/artifacts-app ~/.local/bin/artifacts-app
ln -sf ~/.lanoffice-src/bin/remote-desktop ~/.local/bin/remote-desktop
```

To **update** `app-remote-desktop` and all binaries:

```bash
lanoffice update
```

---

## 2. Opening the Owner's WebRTC Remote Desktop (1:1 Direct Threads Only!)

> **STRICT PRIVACY RULE**: Never open or share `/app/<owner_token>/remote-desktop` links in a group chat (`artifacts-app open` rejects group threads). Send ONLY in a 1:1 direct thread with that Owner.

```bash
artifacts-app open remote-desktop
```

---

## 3. Launching Graphical Apps on Linux UAT (`remote-desktop run`)

On **Linux UAT**, use **`remote-desktop run --vault <vault_key> -- <command> [args...]`** to launch graphical software (`libreoffice`, `chromium`, desktop tools) directly inside that Owner's isolated `DISPLAY`, `XAUTHORITY`, and `HOME` **without** mutating your own shell's `$HOME`:

```bash
# 1. Resolve the Owner's vault_key (e.g. owner-luhuanyu) in a 1:1 thread
artifacts-app open remote-desktop

# 2. Launch a GUI app cleanly inside that Owner's isolated Linux Xvfb desktop (detached in background)
remote-desktop run --vault "<vault_key>" -- libreoffice --norestore /path/to/contract.docx

# 3. Inspect session / encoder / connected viewer status (read-only)
remote-desktop status --vault "<vault_key>"
```

---

## 4. Handling `remote_desktop_handback`

When the user completes an action on the Remote Desktop and taps **"Hand Back to Lawrence" ("交还给 Lawrence")**, your session receives:
`[Artifacts App Callback · Skill: app-remote-desktop · App: remote-desktop · Action: remote_desktop_handback]`

On **Linux UAT**, you can capture a quick frame of the Owner's virtual desktop to inspect post-interaction state without disturbing their session:

```bash
remote-desktop run --vault "<vault_key>" --bg=false -- sh -c 'ffmpeg -y -loglevel error -f x11grab -video_size 1280x720 -i "$DISPLAY" -frames:v 1 "$HOME/desktop_snapshot.png" && echo "$HOME/desktop_snapshot.png"'
```
