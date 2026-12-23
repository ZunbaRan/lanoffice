---
name: app-calendar
description: "Personal visual Schedule / Calendar Web App (Day, Week, Month, Agenda views, mobile & desktop responsive, automatic conflict detection) backed by the per-Owner artifacts-app runtime. Use whenever the user asks in chat to add, create, modify, reschedule, complete, delete, view, or check conflicts in their personal schedule/calendar (e.g. '给我加个日程', '改一下周五的安排', '打开我的日程表'), or when handling app-calendar Web UI callbacks."
license: Apache-2.0
---

# `app-calendar` — Personal Visual Calendar App Skill

`app-calendar` provides a standalone, mobile- and desktop-responsive visual **Calendar Web App** (`/app/<token>/calendar`) running on the shared `artifacts-app` background runtime.

- **Per-Owner Storage Unification**: Events live in `~/.lanoffice/owners/<vault_key>/apps/calendar/data/events.json`, automatically unified across all messaging channels belonging to the same Lawrence whitelist `lawrence_owner`.
- **Silent Edits + Explicit Session Sync**: Manual edits in the Web UI save silently without consuming LLM tokens. Tapping **"Sync & Check with Lawrence"** wakes the bound Lawrence session with upcoming events and detected overlaps.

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

To **update** `app-calendar` and the `artifacts-app` runtime to the latest version (preserving all `~/.lanoffice/owners/` Calendar data and hot-restarting the `:7890` daemon):

```bash
artifacts-app update
```

---

## 2. Opening the User's Personal Calendar App

Always run `artifacts-app open calendar` to ensure the singleton daemon is up, bind the active Lawrence session, and retrieve the user's private tokenized Calendar URL:

```bash
artifacts-app open calendar
```

- On **mobile** (`<= 768px`, e.g., opened inside Feishu or WhatsApp on iPhone/Android), the UI automatically opens in a thumb-friendly **Day View** with a 7-day week date strip, bottom-sheet editors, and a sticky bottom `+ New Event` bar.
- On **desktop**, it opens in a 7-column **Week View** with mini-month navigation and side-by-side overlap blocks.
- Optional visual snapshot for chat channels:
  ```bash
  artifacts-app capture calendar --mobile --out "$(pwd)/calendar_mobile.png"
  artifacts-app capture calendar --out "$(pwd)/calendar_desktop.png"
  ```

---

## 3. Event Schema & CLI Operations (`--app calendar --col events`)

Each event item in the `events` collection follows this JSON schema:

```json
{
  "id": "evt_closing01",
  "title": "Antitrust Remedy Filing Deadline",
  "start_at": "2026-12-24T15:00:00+08:00",
  "end_at": "2026-12-24T16:30:00+08:00",
  "all_day": false,
  "category": "deadline",
  "location": "MOFCOM Portal",
  "description": "Upload signed Exhibits A-C",
  "status": "scheduled"
}
```

- Valid `category` values: `meeting` | `deadline` | `hearing` | `focus` | `personal`
- Valid `status` values: `scheduled` | `completed`

### Common Commands & Chat-Driven Schedule CRUD

Lawrence has full programmatic control over the Owner's Schedule directly from chat (every mutation broadcasts a real-time SSE update to any open `Schedule` or `Lawrence's Desk` browser tab):

```bash
# 0. Ensure daemon is up and resolve the Owner's tokenized Schedule URL (also accepts alias `schedule`)
artifacts-app open calendar

# 1. List all events in the Owner's Schedule (always list first before editing/deleting by user description)
artifacts-app col list --app calendar --col events

# 2. Add or upsert an event when the user says e.g. "给我加个明天下午两点半的日程"
artifacts-app col upsert --app calendar --col events --json '{
  "title": "Partner Case Review",
  "start_at": "2026-12-23T14:30:00+08:00",
  "end_at": "2026-12-23T15:30:00+08:00",
  "category": "meeting",
  "location": "Room 402"
}'

# 3. Edit, reschedule, or mark an event completed
artifacts-app col patch --app calendar --col events --id evt_xxxxxx --json '{
  "start_at": "2026-12-23T16:00:00+08:00",
  "end_at": "2026-12-23T17:00:00+08:00"
}'

# 4. Delete / cancel an event
artifacts-app col remove --app calendar --col events --id evt_xxxxxx
```

> **Note on `--vault`**: When handling a `[Artifacts App Callback · Skill: app-calendar]` prompt that specifies `--vault <vault_key>`, always pass `--vault <vault_key>` to every `artifacts-app` command.
