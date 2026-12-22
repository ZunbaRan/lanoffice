---
name: app-form
description: "Standalone mobile- and desktop-responsive Interactive Form & Decision Card App backed by per-Owner storage. Use when you need to collect structured questionnaire answers, client intake fields, or multi-option strategy approvals from the user (especially in Feishu/WhatsApp/Email channels where inline ui.render is unavailable) and receive submissions directly back in the Lawrence session."
license: Apache-2.0
---

# `app-form` — Interactive Form & Decision Card App Skill

`app-form` lets Lawrence generate clean, mobile-first **Interactive Forms, Client Intake Sheets, and Multi-Option Decision Cards** (`/app/<token>/form?id=<form_id>`) that users can fill out on their phone or desktop and submit straight back into the active Lawrence conversation.

> **Why use `app-form` in messaging channels?** Built-in inline `ui.render` cards only work in Desktop/Web chat and are disabled whenever `$LAWRENCE_THREAD_ID` is set (Feishu, WhatsApp, Email). `app-form` gives every channel a fast, thumb-friendly mobile & desktop form surface with instant session write-back.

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

To **update** `app-form` and the `artifacts-app` runtime to the latest version (preserving all `~/.lanoffice/owners/` form definitions & submissions and hot-restarting the `:7890` daemon):

```bash
artifacts-app update
```

---

## 2. Creating and Sending an Interactive Form

1. Write a JSON schema definition for the form and upsert it into the `forms` collection (`--app form --col forms`):

```json
{
  "id": "frm_deal_intake",
  "title": "Cross-Border Supply Agreement Review Preferences",
  "description": "Confirm our commercial stance and risk caps before Lawrence drafts the redline package.",
  "icon": "📋",
  "submit_label": "Confirm & Start Redline",
  "context_instruction": "Proceed with redlining the supply agreement according to these confirmed parameters.",
  "status": "pending",
  "fields": [
    {
      "id": "party_role",
      "type": "radio",
      "label": "Represented Party",
      "required": true,
      "options": [
        { "value": "buyer", "label": "Buyer / Customer", "description": "Enforce strict acceptance milestones and liquidated damages" },
        { "value": "supplier", "label": "Supplier / Vendor", "description": "Cap aggregate liability at 100% of contract price" }
      ]
    },
    {
      "id": "focus_areas",
      "type": "multiselect",
      "label": "Priority Review Clauses",
      "options": ["IP & Embedded Firmware", "Export Control & Sanctions", "Warranty & SLA", "Governing Law & Arbitration"]
    },
    {
      "id": "liability_cap_pct",
      "type": "number",
      "label": "Target Liability Cap (% of Contract Value)",
      "placeholder": "100",
      "default": 100
    },
    {
      "id": "target_sign_date",
      "type": "date",
      "label": "Target Signing Date",
      "required": true
    },
    {
      "id": "require_bilingual",
      "type": "switch",
      "label": "Deliver Bilingual (EN / ZH) Redline Summary",
      "default": true
    },
    {
      "id": "notes",
      "type": "textarea",
      "label": "Additional Commercial Instructions",
      "placeholder": "Any non-negotiable business constraints..."
    }
  ]
}
```

### Supported Field Types
- `text`: Single-line text input
- `textarea`: Multi-line notes
- `number`: Numeric input
- `date` / `datetime`: Native mobile/desktop date & time pickers
- `select`: Dropdown selector (`options`: string array or `{ value, label }[]`)
- `radio`: Touch-friendly single-choice cards (`options`: string array or `{ value, label, description }[]` — ideal for multi-option Decision / Approval Cards)
- `multiselect` (or `checkbox`): Touch-friendly multi-choice cards
- `switch`: Boolean toggle row

2. Save the form and generate its direct personal link:

```bash
# Omit --vault in normal chat turns so artifacts-app automatically resolves the user's unified whitelist owner vault!
artifacts-app col upsert --app form --col forms --prepend --file "$(pwd)/.tmp_form.json"
rm -f "$(pwd)/.tmp_form.json"

# Bind the current Lawrence session and print Local + LAN URLs for this exact form instance
artifacts-app open form --instance frm_deal_intake
```

3. Optional mobile/desktop preview image for chat channels:

```bash
artifacts-app capture form --instance frm_deal_intake --mobile --out "$(pwd)/form_preview.png"
```

---

## 3. Handling Form Submissions (`form_submit`)

When the user fills out the form on their phone or browser and taps **Submit**, `artifacts-app` automatically:
1. Saves the answers in `--app form --col submissions` and patches the form's `status` to `"submitted"`.
2. Wakes your bound Lawrence session with `[Artifacts App Callback · Skill: app-form · Action: form_submit]` containing the full JSON `answers` payload and `context_instruction`.

Upon receiving a `form_submit` callback:
- Immediately execute the next workflow step requested by `context_instruction` using the submitted JSON answers (do **not** re-ask questions the user already answered in the form).
- Your concise completion summary is streamed back to the user's open Form receipt screen over SSE automatically; if running in a channel thread (`$LAWRENCE_THREAD_ID`), also send your deliverable or confirmation via `lawrence gateway send --thread "$LAWRENCE_THREAD_ID" -t "..."`.
