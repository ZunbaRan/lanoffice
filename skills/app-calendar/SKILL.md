---
name: app-calendar
description: "PROACTIVE Personal Schedule, Tasks/To-Dos & Meeting Minutes App (Day/Week/Month/Agenda views, Tasks checklist, automatic channel reminders & advance reminders, chunked meeting audio recording, local SenseVoiceSmall ASR, auto-minutes & interactive Q&A). PROACTIVE TRIGGER: Whenever this skill is installed and the user mentions ANY concrete future meeting, appointment, hearing, filing/case deadline, milestone, follow-up action, task, or to-do in everyday conversation — EVEN WITHOUT explicitly asking to add it to the calendar — load this skill and record the event or task with advance reminders alongside your normal reply. Also use whenever the user asks to view/edit their schedule, tasks, or meetings, or when handling meeting_minutes / meeting_qa callbacks."
license: Apache-2.0
---

# `app-calendar` — Proactive Schedule, Tasks & Meeting Minutes Skill

`app-calendar` provides the Owner's personal visual **Schedule, Tasks & Meetings Web App** (`/app/<token>/calendar`) running on the shared `artifacts-app` background runtime.

- **Per-Owner Storage Unification**: Events, tasks, and meeting archives live under `~/.lanoffice/owners/<vault_key>/apps/calendar/`, unified across all messaging channels belonging to the same Lawrence whitelist `lawrence_owner`.
- **Zero-Token Built-In Reminder Engine**: The `lanoffice` daemon runs an in-memory min-heap reminder scheduler that pushes advance and due-time alerts directly to the Owner's bound chat channel via `lawrence gateway` — any reschedule, completion checkbox toggle, or deletion in either chat or Web UI updates reminders immediately with zero stale alerts.
- **Visual Conflict Highlighting (User-Controlled)**: Overlapping time slots are highlighted directly in the Calendar UI for the user to inspect and adjust themselves (do not create conflict-resolution callbacks).
- **In-App Meeting Recorder, Local ASR, Auto-Minutes & Q&A**: Supports crash-safe 10-second chunked audio recording (over companion LAN HTTPS port `:7891` or file upload), low-CPU 2-thread incremental transcription with local `SenseVoiceSmall` INT8, automatic structured meeting minutes by Lawrence, and BM25-optimized in-page Q&A.

---

## 1. Proactive Capture Rule (Everyday Conversations)

Whenever `app-calendar` is installed, stay proactive during normal conversations:

1. **What to Capture Automatically**:
   - **Meetings & Appointments (`--kind event --category meeting`)**: Client calls, internal syncs, negotiations, visits.
   - **Hearings, Case Dates & Filing Deadlines (`--kind event --category hearing` or `deadline`)**: Court dates, limitation periods, evidence exchange deadlines, regulatory filing cutoffs.
   - **Tasks & To-Dos (`--kind task`)**: Follow-ups, drafting tasks, document checks, reminders, or casual to-dos mentioned by the user (with `--due <RFC3339>` if a deadline/time is mentioned, or omitting `--due` for backlog tasks).
2. **Deduplication Check**:
   - Before adding, run `artifacts-app schedule list` if there is any chance the item was already recorded, so you update (`col patch`) rather than duplicate.
3. **Default Advance Reminders (`--remind`)**:
   - Critical deadlines & hearings: `--remind "1440,60,0"` (1 day before, 1 hour before, and on time).
   - Meetings & timed tasks: `--remind "30,0"` (30 minutes before and on time), or match whatever lead time the user asked for (e.g. `"提前一天和提前半小时提醒我"` -> `--remind "1440,30,0"`).
4. **Non-Intrusive Confirmation**:
   - Answer the user's primary question/task first, then append a concise 1-line note at the end of your reply (e.g. `📅 已自动记入待办：周四 17:00 前向客户发送补充证据清单（提前 1 天、30 分钟提醒）`).

---

## 2. Quick CLI Commands (`artifacts-app`)

### A. Open Schedule / Tasks / Meetings Web App

```bash
# Resolve Owner Vault, bind active channel thread for reminders, and print URLs
artifacts-app open calendar
```

- Calendar view: `<LAN_URL>`
- Tasks view: `<LAN_URL>?tab=tasks`
- Meetings & Live Recorder (use `HTTPS Mic` URL on LAN devices for browser microphone access): `<HTTPS_MIC_URL>?tab=meetings`

### B. Proactive & Chat-Driven Schedule / Task Operations

```bash
# 1. Record a Meeting or Case Hearing/Deadline (auto-binds channel thread + sets reminders)
artifacts-app schedule add \
  --kind event \
  --category hearing \
  --title "第三法庭庭前会议" \
  --start "2026-12-28T09:30:00+08:00" \
  --end "2026-12-28T11:00:00+08:00" \
  --location "第三法庭" \
  --remind "1440,60,0" \
  --source proactive_chat

# 2. Record a Task / To-Do (with optional due time & priority)
artifacts-app schedule add \
  --kind task \
  --title "核对并发送补充证据清单" \
  --due "2026-12-26T17:00:00+08:00" \
  --priority high \
  --remind "1440,30,0" \
  --source proactive_chat

# 3. List existing events & tasks (always check before modifying/completing)
artifacts-app schedule list
artifacts-app schedule list --kind task --status scheduled

# 4. Mark an event or task completed (immediately cancels pending reminders)
artifacts-app schedule done --id tsk_xxxxxx

# 5. Patch fields (reschedule, update reminders, edit notes)
artifacts-app col patch --app calendar --col events --id evt_xxxxxx --json '{
  "start_at": "2026-12-28T14:00:00+08:00",
  "end_at": "2026-12-28T15:30:00+08:00",
  "remind_before_mins": [1440, 30, 0]
}'

# 6. Delete / cancel an item
artifacts-app schedule remove --id evt_xxxxxx
```

---

## 3. Handling Meeting Minutes & In-Page Q&A Callbacks

> **Workspace Sandbox Rule**: Do **not** read or write files outside the current workspace directory (such as `/tmp/...` or `~/.lanoffice/...`), which can trigger external-directory permission prompts. Always use `artifacts-app meeting ...` over loopback HTTP (`--minutes-stdin`, `--answer-stdin`, and `meeting transcript`).

### A. `Action: meeting_minutes` (Automatic Post-Meeting Summary)

Triggered automatically when a user ends a meeting recording or uploads an audio file in the Meetings tab:

1. Read `transcript` from the callback payload. If `truncated: true`, read additional segments via `artifacts-app meeting transcript --vault <vault_key> --id <meeting_id> --offset 24000`.
2. Generate structured Markdown meeting minutes (matching the user's spoken language, typically Chinese) covering:
   - `## 核心摘要` (3–5 sentences on purpose & final outcome)
   - `## 关键结论与讨论要点` (bulleted decisions, numbers, positions, and cited `[MM:SS]` timestamps)
   - `## 行动项与后续安排` (concrete next steps, owners, and target dates)
3. Save the minutes and structured action items via `--minutes-stdin` (zero temporary files needed):
   ```bash
   artifacts-app meeting save-minutes \
     --vault <vault_key> \
     --id <meeting_id> \
     --actions-json '[{"title":"整理补充协议修订稿","due_at":"2026-12-27T17:00:00+08:00","priority":"high"}]' \
     --minutes-stdin <<'EOF'
   ## 核心摘要
   ...
   EOF
   ```
4. Proactively record any unambiguous high-certainty deadlines or scheduled follow-up meetings mentioned in the meeting via `artifacts-app schedule add --vault <vault_key> --source meeting_minutes ...`.
5. If a bound channel thread exists, send a brief channel notification via `lawrence gateway send --thread <thread_id> -t "..."` letting the Owner know the meeting minutes are ready along with the App URL.

### B. `Action: meeting_qa` (Interactive In-Page Minutes Q&A)

Triggered when the Owner asks a question inside the Meeting detail page:

1. Inspect `minutes_md` and `transcript_excerpts` in the callback payload. Only run `artifacts-app meeting transcript --vault <vault_key> --id <meeting_id>` if the provided excerpts lack a specific detail asked by the user.
2. Cite exact `[MM:SS]` timestamps from the transcript where helpful so the user can click to play that exact moment in the audio bar.
3. Output your concise Markdown answer directly in your assistant reply (the runtime automatically captures your reply and streams it to the Meeting Q&A panel via SSE; do **not** send duplicate messages to external chat channels during in-page Q&A).

---

## 4. Prerequisites & Self-Update

If `artifacts-app` is missing:

```bash
git clone https://github.com/ZunbaRan/lanoffice.git ~/.lanoffice-src
cd ~/.lanoffice-src && ./scripts/build.sh
mkdir -p ~/.local/bin ~/.lanoffice
ln -sf ~/.lanoffice-src/bin/artifacts-app ~/.local/bin/artifacts-app
ln -sf ~/.lanoffice-src/bin/lanoffice ~/.local/bin/lanoffice
```

To update `app-calendar` and the runtime daemon while preserving all Owner data:

```bash
artifacts-app update
```
