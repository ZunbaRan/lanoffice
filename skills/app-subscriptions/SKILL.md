---
name: app-subscriptions
description: "Personal scheduled Feed ('动态' / Feed) & evidence-backed reader Web App (mobile & desktop responsive), powered by native Lawrence scheduled tasks and per-Owner storage. Use whenever the user asks in chat to follow/watch/track/subscribe to a topic or website, edit update schedules, pause/resume/unfollow a followed topic, or open their Feed (e.g. '我要关注 xxx', '帮我每天跟踪 xxx 动态', '修改/取消关注 xxx'), or when handling app-subscriptions Web UI callbacks."
license: Apache-2.0
---

# `app-subscriptions` — Personal Scheduled Feed (`动态`) & Evidence Reader Skill

`app-subscriptions` (display name **`Feed`** / **`动态`**, CLI/URL alias `feed` -> `subscriptions`) provides a standalone, mobile- and desktop-responsive **Feed & Evidence Reader Web App** (`/app/<token>/feed` or `/app/<token>/subscriptions`) running on the shared `artifacts-app` background runtime.

- Users can follow topics either in the Web UI (topic name, what to follow + optional inline URLs, and visual schedule selector) **or directly by telling Lawrence in chat** (e.g., *"我要关注半导体出口管制新规，每个工作日早上八点半更新"*).
- Following a topic provisions a native `lawrence schedule` cron recipe and publishes synthesized, evidence-backed Markdown articles into the Owner's Feed.
- Data is isolated under `~/.lanoffice/owners/<vault_key>/apps/subscriptions/data/{subscriptions,articles}.json`, automatically shared across channels belonging to the same Lawrence whitelist `lawrence_owner`.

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

To **update** `app-subscriptions` and the `artifacts-app` runtime to the latest version (preserving all `~/.lanoffice/owners/` Subscriptions & RSS articles and hot-restarting the `:7890` daemon):

```bash
artifacts-app update
```

---

## 2. Opening the User's Feed App

```bash
artifacts-app open feed
# (alias for `artifacts-app open subscriptions`)
```

- On **mobile** (`<= 768px`), topics appear as horizontally scrollable filter chips at the top, RSS cards adapt to touch targets, and Markdown tables inside articles scroll horizontally without overflowing the screen.
- Optional visual snapshot for chat channels:
  ```bash
  artifacts-app capture subscriptions --mobile --out "$(pwd)/subs_mobile.png"
  artifacts-app capture subscriptions --out "$(pwd)/subs_desktop.png"
  ```

---

## 3. Handling New Subscription Tracking (`subscription_track`)

When the user submits a Subscription in the Web UI (`[Artifacts App Callback · Skill: app-subscriptions · Action: subscription_track]`) or asks in chat to monitor a topic on a recurring schedule:

### Step 1 — Ensure the Followed Topic Exists (`--col subscriptions`)
If submitted from the Web UI, the item already exists with `id` (`sub_xxxxxx`) and `vault_key`. If the user asks in chat (e.g. *"我要关注 xxx"*), resolve their vault first (`artifacts-app open feed`) and create the topic item:

```bash
artifacts-app col upsert --app subscriptions --col subscriptions --prepend --json '{
  "id": "sub_export01",
  "title": "Semiconductor Export Controls Watch",
  "icon": "⚖️",
  "prompt": "Track new export control notices and licensing rules from https://www.mofcom.gov.cn and https://www.bis.gov with primary citations.",
  "sources": ["https://www.mofcom.gov.cn", "https://www.bis.gov"],
  "frequency": "weekdays",
  "time_of_day": "08:30",
  "cron_expr": "30 8 * * 1-5",
  "timezone": "Asia/Shanghai",
  "human_schedule": "工作日 08:30",
  "status": "provisioning"
}'
```

### Step 2 — Create (or Update) the Native Lawrence Schedule Recipe
Run `lawrence schedule create` (include `--thread "$LAWRENCE_THREAD_ID"` and `--gateway-contact-id "$LAWRENCE_CONTACT_ID"` when running in a channel session):

```bash
lawrence schedule create \
  -t "[Subscription] <Title>" \
  --cron "<cron_expr>" \
  --cron-timezone "<timezone>" \
  --thread "$LAWRENCE_THREAD_ID" \
  --gateway-contact-id "$LAWRENCE_CONTACT_ID" \
  -b "<Per-fire Markdown instructions — MUST hard-code --vault <vault_key> and subscription_id <sub_id>>" \
  --json
```

> **CRITICAL**: Scheduled background workers run without `$LAWRENCE_CONTACT_ID`. Always hard-code `--vault <vault_key>` and `"subscription_id": "<sub_id>"` inside the recipe body (`-b`) so every cron execution writes into the exact Owner Vault!

### Step 3 — Link the Schedule ID Back & Activate the Subscription

```bash
artifacts-app col patch \
  --app subscriptions \
  --col subscriptions \
  --vault <vault_key> \
  --id <sub_id> \
  --json '{"lawrence_schedule_id":"<is-xxxxxxxx>","status":"active"}'
```

### Step 4 — Publish an Inaugural Evidence-Backed Article Immediately (`--col articles`)
Gather fresh verified sources right away, write a clean JSON file (e.g., `$(pwd)/.tmp_article.json`), and prepend it to `articles` so the user can tap the RSS card and read the synthesis immediately:

```json
{
  "id": "art_20261222_01",
  "subscription_id": "<sub_id>",
  "subscription_title": "<Subscription Title>",
  "subscription_icon": "⚖️",
  "title": "<Clear Informative Headline>",
  "summary": "<Concise 1-2 sentence digest displayed on the RSS list card>",
  "key_takeaways": [
    "First verified takeaway with concrete numbers/dates",
    "Second takeaway",
    "Actionable implication"
  ],
  "content_markdown": "## Overview\n\nFull synthesized Markdown report with tables, quotes, and inline links...",
  "sources": [
    {
      "title": "Primary Official Notice",
      "domain": "mofcom.gov.cn",
      "url": "https://www.mofcom.gov.cn/...",
      "snippet": "Exact supporting fact or excerpt collected"
    }
  ],
  "images": [
    {
      "url": "https://www.example.org/media/cover-photo.jpg",
      "caption": "Short caption describing what the photo shows",
      "source_url": "https://www.example.org/news/original-article"
    }
  ],
  "read": false,
  "starred": false,
  "published_at_ms": 1797897600000
}
```

```bash
artifacts-app col upsert --app subscriptions --col articles --prepend --vault <vault_key> --file "$(pwd)/.tmp_article.json"
rm -f "$(pwd)/.tmp_article.json"
```

**Images (optional `images` array — powers the Feed's rounded photo gallery strip & lightbox):**
- Whenever the source articles provide them, collect **2–4 verified image URLs** per article: the page's cover / `og:image` / `twitter:image`, or editorial photos and charts embedded in the article body. Each entry is `{"url", "caption", "source_url"}` — `url` is the direct `https://` image file, `caption` is one short factual line, `source_url` is the article page the image came from (shown as the lightbox source link). A bare URL string is also accepted.
- Only use image URLs you actually saw in a fetched source page. Never guess, construct, or hot-link search-result thumbnails, and skip logos, favicons, avatars, ad banners, and tracking pixels.
- Images are **optional**. For text-only notices (regulatory bulletins, changelogs, filings with no imagery) omit `images` or pass `[]` — the Feed simply collapses the gallery. Never add placeholder or unrelated stock images just to fill the strip.
- The UI also falls back to `cover_image`, `thumbnail`, and `sources[].image` when present, and silently drops any image that fails to load.

---

## 5. Chat-Driven Edit, Reschedule, Pause/Resume & Delete

Lawrence can list, edit, reschedule, pause/resume, or delete any followed Feed topic directly from chat (all Web UI tabs refresh live via SSE):

```bash
# 1. List all followed Feed topics to find the target `id` and `lawrence_schedule_id`
artifacts-app col list --app subscriptions --col subscriptions

# 2. Edit what to follow or change the update schedule (update BOTH the Feed item and the Lawrence schedule!)
artifacts-app col patch --app subscriptions --col subscriptions --id sub_xxxxxx --json '{
  "prompt": "Updated focus areas and reference URLs...",
  "frequency": "weekly",
  "weekdays": [1, 4],
  "time_of_day": "09:00",
  "cron_expr": "0 9 * * 1,4",
  "human_schedule": "每周一、周四 09:00"
}'
lawrence schedule update <lawrence_schedule_id> --cron "0 9 * * 1,4"

# 3. Pause or resume a followed topic
artifacts-app col patch --app subscriptions --col subscriptions --id sub_xxxxxx --json '{"status":"paused"}'
lawrence schedule disable <lawrence_schedule_id>
# (to resume: status -> "active" + `lawrence schedule enable <lawrence_schedule_id>`)

# 4. Unfollow / delete a topic
artifacts-app col remove --app subscriptions --col subscriptions --id sub_xxxxxx
lawrence schedule remove <lawrence_schedule_id>
```
