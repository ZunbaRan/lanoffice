---
name: artifacts-app
description: "Personal owner-scoped interactive Web Apps for Lawrence (Calendar schedule manager + prompt-driven scheduled Subscriptions with an RSS evidence reader). Automatically unifies data per Lawrence whitelist owner across channels, and routes browser submissions directly back to the user's active Lawrence session."
license: Apache-2.0
---

# Artifacts App — Personal Owner-Scoped Interactive Apps Skill

`artifacts-app` extends Lawrence with **two built-in, immutable personal Web Apps** hosted locally over HTTP/SSE (`artifacts-app` CLI sharing the host-level singleton daemon with `lanoffice`):

1. **Calendar (`calendar`)**: Feishu-inspired Month, Week, and Agenda visual schedule manager with manual event CRUD, automatic overlap/conflict detection, silent real-time persistence, and an explicit **"Sync & Check with Lawrence"** session callback button.
2. **Subscriptions (`subscriptions`)**: Prompt- and URL-driven recurring intelligence tracker backed by native Lawrence scheduled recipes (`lawrence schedule`), presented as a clean **RSS card feed** (left icon, headline, concise digest) that opens into **evidence-backed Markdown synthesis articles** with cited sources.

> **Immutability & Privacy Rule**: Every Owner Vault provisions **only** these two default personal apps (`calendar` and `subscriptions`). Custom app creation/mutation and multi-user public LAN sharing are intentionally disabled. Web UI defaults to English with an instant `EN | 中文` toggle.

---

## 1. Self-Install Procedure (For AI Agents)

Check whether `artifacts-app` is already available (`command -v artifacts-app || test -x ~/.local/bin/artifacts-app`). If missing, build and link from source:

```bash
git clone https://github.com/ZunbaRan/lanoffice.git ~/.lanoffice-src
cd ~/.lanoffice-src
./scripts/build.sh
mkdir -p ~/.local/bin ~/.lanoffice
ln -sf ~/.lanoffice-src/bin/artifacts-app ~/.local/bin/artifacts-app
ln -sf ~/.lanoffice-src/bin/lanoffice ~/.local/bin/lanoffice
~/.local/bin/artifacts-app version
```

---

## 2. Host Singleton & Per-Owner Vault Isolation

Always ensure the shared singleton daemon is running before calling app commands (`artifacts-app open`, `calendar`, `sub`, `capture` also auto-ensure it):

```bash
artifacts-app ensure
```

### Automatic Lawrence Whitelist `owner` Unification
- In Lawrence channel turns, `LAWRENCE_CONTACT_ID` and `LAWRENCE_THREAD_ID` are automatically present in the environment.
- `artifacts-app` queries the local Lawrence whitelist service (`127.0.0.1:19000/api/whitelist/contacts/<id>`) over loopback to resolve `lawrence_owner`:
  - **Same `owner` across multiple channels** (e.g., Feishu + WhatsApp contacts both assigned `owner = "alice"`): automatically share one unified vault (`~/.lanoffice/owners/owner-alice/`). Events and RSS feeds stay in sync across every channel belonging to that person.
  - **Unassigned 1:1 contact**: isolated in `contact-<id>` (and automatically merged into `owner-<name>` if an operator assigns `lawrence_owner` later).
  - **Desktop / Host Console**: stored in `host-default` (or pass `--owner <name>`).

---

## 3. Built-in App 1: Calendar (`calendar`)

Use `artifacts-app calendar` whenever the user wants to view, manage, or check conflicts in their visual schedule, or when the user clicks **"Sync & Check with Lawrence"** in the Calendar UI.

```bash
# Resolve Owner Vault, bind current Lawrence session, and get personal Calendar links
artifacts-app open calendar

# List scheduled events and detected time overlaps
artifacts-app calendar list
artifacts-app calendar conflicts

# Add, update, complete, or delete events
artifacts-app calendar add \
  --title "Antitrust Filing Deadline" \
  --start "2026-12-24T17:00:00+08:00" \
  --end "2026-12-24T18:00:00+08:00" \
  --category deadline \
  --location "MOFCOM Portal" \
  --notes "Submit final redlined Exhibits A-C"

artifacts-app calendar update evt_xxxxxx --status completed
artifacts-app calendar delete evt_xxxxxx

# Capture a Retina 2x PNG preview inside the current workspace for visual channel replies
artifacts-app capture calendar --out "$(pwd)/calendar_preview.png"
```

When delivering the Calendar in a messaging channel (Feishu, WhatsApp, Email), you can attach `calendar_preview.png` alongside the personal `Calendar LAN` URL so off-LAN mobile users see an instant snapshot while on-LAN users can click straight in to interact.

---

## 4. Built-in App 2: Subscriptions (`subscriptions`) & Native Lawrence Schedule Integration

Users can add monitoring targets (topics, prompts, target URLs, and reminder times) either directly inside the **Subscriptions Web UI** or by asking you in chat.

### Workflow When Handling a Subscription Request (`[Artifacts App · Subscriptions] Track ...`)

When the user submits a Subscription from the Web UI (or asks you in chat to track a topic in Subscriptions):

1. **Ensure the Subscription record exists** (if submitted from the Web UI, it already exists with a `sub_xxxxxx` ID and `vault_key`; if requested in chat, create it first via `artifacts-app sub add --title "..." --prompt "..." --sources "..." --freq daily --time 08:30`).
2. **Create (or update) a native Lawrence schedule recipe** so monitoring runs reliably on schedule:
   ```bash
   # In a channel session ($LAWRENCE_THREAD_ID set), pass --thread and --gateway-contact-id:
   lawrence schedule create \
     -t "[Subscription] <Topic Title>" \
     --cron "<5-field-cron>" \
     --cron-timezone "<IANA-TZ>" \
     --thread "$LAWRENCE_THREAD_ID" \
     --gateway-contact-id "$LAWRENCE_CONTACT_ID" \
     -b "<Per-fire Markdown instructions — MUST include --vault <vault_key> and --sub <sub_id>>" \
     --json
   ```
   > **Critical Rule for Schedule Recipe Body (`-b`)**: Background scheduled runs execute inside fresh issue workers where `$LAWRENCE_CONTACT_ID` may not be set. Always hard-code `--vault <vault_key> --sub <sub_id>` inside the recipe body's `artifacts-app sub publish` command so every scheduled fire publishes into the exact Owner Vault!
3. **Link the schedule recipe ID and activate the subscription**:
   ```bash
   artifacts-app sub update <sub_id> --vault <vault_key> --schedule-id <schedule_id> --status active
   ```
4. **Collect evidence and publish an inaugural RSS article immediately** (so the user sees a populated RSS card and full evidence synthesis right away without waiting for tomorrow's cron):
   - Research the topic and target URLs, write a thorough, well-structured Markdown synthesis report (e.g., `$(pwd)/.tmp_digest.md`), and publish it:
   ```bash
   artifacts-app sub publish \
     --vault <vault_key> \
     --sub <sub_id> \
     --title "<Clear Informative Headline>" \
     --summary "<Concise 1-2 sentence digest shown on the RSS card>" \
     --content-file "$(pwd)/.tmp_digest.md" \
     --takeaways '["Key finding 1", "Key finding 2", "Actionable implication"]' \
     --sources '[{"title":"Official Notice","url":"https://example.com/post","snippet":"Exact supporting evidence quote"}]'
   ```
5. **Confirm to the user**: If triggered from a channel thread (`$LAWRENCE_THREAD_ID`), send a concise confirmation with the schedule summary, inaugural headline, optional `artifacts-app capture subscriptions --out "$(pwd)/subscriptions_preview.png"`, and the personal `Subs LAN` URL via `lawrence gateway send --thread "$LAWRENCE_THREAD_ID" ...`.
