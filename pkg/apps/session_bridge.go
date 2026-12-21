package apps

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"strings"
	"time"
)

// SessionBridge delivers interactive Artifacts App actions (Calendar conflict sync,
// Subscription schedule provisioning, and on-demand feed runs) directly into the
// Owner's bound Lawrence session (via Lawrence Daemon :19020 turn-gated API, with
// standalone OpenCode CLI fallback).
type SessionBridge struct {
	Store    *Store
	Resolver *OwnerResolver
}

func NewSessionBridge(store *Store, resolver *OwnerResolver) *SessionBridge {
	return &SessionBridge{
		Store:    store,
		Resolver: resolver,
	}
}

// DispatchSubscriptionCreate notifies Lawrence that the user added or updated a Subscription
// in the Subscriptions App, instructing Lawrence to provision a native `lawrence schedule`
// recipe and immediately collect + publish the inaugural RSS evidence article.
func (b *SessionBridge) DispatchSubscriptionCreate(meta VaultMeta, sub Subscription, appURL string) (DispatchRecord, error) {
	srcText := "None specified (research authoritative sources matching the topic/prompt)"
	if len(sub.Sources) > 0 {
		srcText = strings.Join(sub.Sources, ", ")
	}
	var prompt strings.Builder
	if meta.ActiveBinding.ThreadID != "" {
		prompt.WriteString(fmt.Sprintf("[Gateway Thread %s]\n", meta.ActiveBinding.ThreadID))
	}
	prompt.WriteString(fmt.Sprintf("[Artifacts App · Subscriptions] Track %q in the Subscriptions App.\n\n", sub.Title))
	prompt.WriteString("Subscription Details (already saved in the Owner's Subscriptions Vault):\n")
	prompt.WriteString(fmt.Sprintf("- Vault Key: `%s`\n", meta.VaultKey))
	prompt.WriteString(fmt.Sprintf("- Subscription ID: `%s`\n", sub.ID))
	prompt.WriteString(fmt.Sprintf("- Title: %s\n", sub.Title))
	prompt.WriteString(fmt.Sprintf("- Monitoring Prompt / Topic: %s\n", sub.Prompt))
	prompt.WriteString(fmt.Sprintf("- Target URLs / Sources: %s\n", srcText))
	prompt.WriteString(fmt.Sprintf("- Schedule Rule: `%s` (Timezone: `%s`, %s)\n", sub.CronExpr, sub.Timezone, sub.HumanSchedule))
	if appURL != "" {
		prompt.WriteString(fmt.Sprintf("- Subscriptions App URL: %s\n", appURL))
	}
	prompt.WriteString("\nRequired Actions:\n")
	if sub.LawrenceScheduleID != "" {
		prompt.WriteString(fmt.Sprintf("1. Update existing Lawrence schedule recipe `%s` via `lawrence schedule edit %s --cron %q --cron-timezone %q -t %q -b <recipe-body>` (or recreate if missing).\n",
			sub.LawrenceScheduleID, sub.LawrenceScheduleID, sub.CronExpr, sub.Timezone, "[Subscription] "+sub.Title))
	} else {
		schedFlags := fmt.Sprintf(`--cron %q --cron-timezone %q`, sub.CronExpr, sub.Timezone)
		if meta.ActiveBinding.ThreadID != "" {
			schedFlags += fmt.Sprintf(" --thread %s", meta.ActiveBinding.ThreadID)
		}
		if meta.ActiveBinding.ContactID > 0 {
			schedFlags += fmt.Sprintf(" --gateway-contact-id %d", meta.ActiveBinding.ContactID)
		}
		prompt.WriteString(fmt.Sprintf("1. Create a recurring Lawrence schedule recipe via `lawrence schedule create -t %q %s -b <recipe-body> --json`, where `<recipe-body>` describes the per-fire research task and runs `artifacts-app sub publish --vault %s --sub %s --title \"<Headline>\" --summary \"<2-sentence digest>\" --content-file <markdown-path> --sources '<json-array>'`.\n",
			"[Subscription] "+sub.Title, schedFlags, meta.VaultKey, sub.ID))
		prompt.WriteString(fmt.Sprintf("2. Link the returned schedule recipe ID back to this subscription: `artifacts-app sub update %s --vault %s --schedule-id <recipe-id> --status active`.\n",
			sub.ID, meta.VaultKey))
	}
	prompt.WriteString(fmt.Sprintf("3. Gather fresh evidence now for %q, write a well-structured Markdown synthesis article with cited sources, and publish the inaugural issue immediately via `artifacts-app sub publish --vault %s --sub %s ...` so it appears in the RSS feed right away.\n",
		sub.Title, meta.VaultKey, sub.ID))
	if meta.ActiveBinding.ThreadID != "" {
		prompt.WriteString(fmt.Sprintf("4. Send a brief confirmation (including the schedule summary and Subscriptions App link) to the user via `lawrence gateway send --thread %s -t \"...\"`.\n", meta.ActiveBinding.ThreadID))
	}

	rec, err := b.Store.AddDispatch(meta.VaultKey, DispatchRecord{
		AppID:    AppSubscriptions,
		Action:   "subscription_create",
		TargetID: sub.ID,
		Title:    fmt.Sprintf("Track %q (%s)", sub.Title, sub.HumanSchedule),
		Prompt:   prompt.String(),
		ThreadID: meta.ActiveBinding.ThreadID,
		Status:   "queued",
	})
	if err != nil {
		return DispatchRecord{}, err
	}
	go b.executeAsync(meta, rec)
	return rec, nil
}

// DispatchSubscriptionRunNow triggers an immediate on-demand evidence collection & article synthesis for a Subscription.
func (b *SessionBridge) DispatchSubscriptionRunNow(meta VaultMeta, sub Subscription, appURL string) (DispatchRecord, error) {
	srcText := "None specified"
	if len(sub.Sources) > 0 {
		srcText = strings.Join(sub.Sources, ", ")
	}
	var prompt strings.Builder
	if meta.ActiveBinding.ThreadID != "" {
		prompt.WriteString(fmt.Sprintf("[Gateway Thread %s]\n", meta.ActiveBinding.ThreadID))
	}
	prompt.WriteString(fmt.Sprintf("[Artifacts App · Subscriptions] Run an immediate intelligence update for subscription %q (`%s`).\n\n", sub.Title, sub.ID))
	prompt.WriteString(fmt.Sprintf("- Vault Key: `%s`\n", meta.VaultKey))
	prompt.WriteString(fmt.Sprintf("- Monitoring Prompt: %s\n", sub.Prompt))
	prompt.WriteString(fmt.Sprintf("- Target URLs / Sources: %s\n", srcText))
	prompt.WriteString(fmt.Sprintf("\nPlease research the latest developments and evidence, synthesize a comprehensive Markdown article with citations, and publish it into the feed using:\n`artifacts-app sub publish --vault %s --sub %s --title \"<Headline>\" --summary \"<2-sentence summary>\" --content-file <report.md> --sources '<json>'`\n", meta.VaultKey, sub.ID))
	if meta.ActiveBinding.ThreadID != "" {
		prompt.WriteString(fmt.Sprintf("When published, notify the user briefly via `lawrence gateway send --thread %s -t \"...\"` (include %s).\n", meta.ActiveBinding.ThreadID, appURL))
	}

	rec, err := b.Store.AddDispatch(meta.VaultKey, DispatchRecord{
		AppID:    AppSubscriptions,
		Action:   "subscription_run",
		TargetID: sub.ID,
		Title:    fmt.Sprintf("Collect latest issue for %q", sub.Title),
		Prompt:   prompt.String(),
		ThreadID: meta.ActiveBinding.ThreadID,
		Status:   "queued",
	})
	if err != nil {
		return DispatchRecord{}, err
	}
	go b.executeAsync(meta, rec)
	return rec, nil
}

// DispatchSubscriptionStatusChange notifies Lawrence to pause/enable/remove the underlying `lawrence schedule` recipe.
func (b *SessionBridge) DispatchSubscriptionStatusChange(meta VaultMeta, sub Subscription, operation string) (DispatchRecord, error) {
	if strings.TrimSpace(sub.LawrenceScheduleID) == "" {
		return DispatchRecord{}, nil
	}
	var prompt strings.Builder
	if meta.ActiveBinding.ThreadID != "" {
		prompt.WriteString(fmt.Sprintf("[Gateway Thread %s]\n", meta.ActiveBinding.ThreadID))
	}
	cmdHint := fmt.Sprintf("lawrence schedule %s %s", operation, sub.LawrenceScheduleID)
	prompt.WriteString(fmt.Sprintf("[Artifacts App · Subscriptions] The user updated subscription %q (`%s`) in the Subscriptions App: action `%s`.\nPlease run `%s` so the Lawrence background schedule stays in sync.\n",
		sub.Title, sub.ID, operation, cmdHint))

	rec, err := b.Store.AddDispatch(meta.VaultKey, DispatchRecord{
		AppID:    AppSubscriptions,
		Action:   "subscription_toggle",
		TargetID: sub.ID,
		Title:    fmt.Sprintf("Sync schedule (%s) for %q", operation, sub.Title),
		Prompt:   prompt.String(),
		ThreadID: meta.ActiveBinding.ThreadID,
		Status:   "queued",
	})
	if err != nil {
		return DispatchRecord{}, err
	}
	go b.executeAsync(meta, rec)
	return rec, nil
}

// DispatchCalendarSync sends the Owner's explicit "Sync & Check Conflicts" request from the Calendar UI to Lawrence.
func (b *SessionBridge) DispatchCalendarSync(meta VaultMeta, note string, fromISO, toISO, appURL string) (DispatchRecord, error) {
	events, _ := b.Store.ListEvents(meta.VaultKey, fromISO, toISO, "", "scheduled")
	conflicts, _ := b.Store.DetectConflicts(meta.VaultKey, fromISO, toISO)

	var prompt strings.Builder
	if meta.ActiveBinding.ThreadID != "" {
		prompt.WriteString(fmt.Sprintf("[Gateway Thread %s]\n", meta.ActiveBinding.ThreadID))
	}
	prompt.WriteString("[Artifacts App · Calendar] The user clicked \"Sync & Check with Lawrence\" in their personal Calendar App.\n\n")
	prompt.WriteString(fmt.Sprintf("- Vault Key: `%s`\n", meta.VaultKey))
	if appURL != "" {
		prompt.WriteString(fmt.Sprintf("- Calendar App URL: %s\n", appURL))
	}
	if strings.TrimSpace(note) != "" {
		prompt.WriteString(fmt.Sprintf("- User Request / Note: %s\n", strings.TrimSpace(note)))
	} else {
		prompt.WriteString("- User Request / Note: Review upcoming schedule, highlight any conflicts or tight deadlines, and suggest adjustments.\n")
	}
	prompt.WriteString(fmt.Sprintf("- Active Scheduled Events in Window: %d (Detected Overlaps: %d)\n", len(events), len(conflicts)))
	if len(conflicts) > 0 {
		prompt.WriteString("\nDetected Time Conflicts:\n")
		for i, c := range conflicts {
			if i >= 10 {
				break
			}
			prompt.WriteString(fmt.Sprintf("  %d. %q (%s – %s) overlaps %q (%s – %s) by %d min\n",
				i+1, c.EventA.Title, c.EventA.StartAt, c.EventA.EndAt, c.EventB.Title, c.EventB.StartAt, c.EventB.EndAt, c.OverlapMinutes))
		}
	}
	if len(events) > 0 {
		prompt.WriteString("\nUpcoming Events Snapshot:\n")
		for i, ev := range events {
			if i >= 20 {
				prompt.WriteString(fmt.Sprintf("  ... (+%d more; run `artifacts-app calendar list --vault %s` to inspect all)\n", len(events)-i, meta.VaultKey))
				break
			}
			prompt.WriteString(fmt.Sprintf("  - [%s] %s | %s -> %s (%s)\n", ev.ID, ev.Title, ev.StartAt, ev.EndAt, ev.Category))
		}
	}
	prompt.WriteString(fmt.Sprintf("\nIf the user asked to add, reschedule, or clean up events, execute `artifacts-app calendar add|update|delete --vault %s ...` directly. ", meta.VaultKey))
	if meta.ActiveBinding.ThreadID != "" {
		prompt.WriteString(fmt.Sprintf("Also send your concise schedule review / confirmation to the user via `lawrence gateway send --thread %s -t \"...\"`.\n", meta.ActiveBinding.ThreadID))
	} else {
		prompt.WriteString("Reply concisely with your conflict review and actions taken.\n")
	}

	title := "Sync Calendar & Check Conflicts"
	if strings.TrimSpace(note) != "" {
		r := []rune(strings.TrimSpace(note))
		if len(r) > 42 {
			title = string(r[:42]) + "…"
		} else {
			title = string(r)
		}
	}
	rec, err := b.Store.AddDispatch(meta.VaultKey, DispatchRecord{
		AppID:    AppCalendar,
		Action:   "calendar_sync",
		Title:    title,
		Prompt:   prompt.String(),
		ThreadID: meta.ActiveBinding.ThreadID,
		Status:   "queued",
	})
	if err != nil {
		return DispatchRecord{}, err
	}
	go b.executeAsync(meta, rec)
	return rec, nil
}

func (b *SessionBridge) executeAsync(meta VaultMeta, rec DispatchRecord) {
	sessionID, workDir, isChannel := b.resolveTargetSession(meta.ActiveBinding)
	b.Store.UpdateDispatch(meta.VaultKey, rec.ID, "running", sessionID, "", "")

	// Primary path: Lawrence Daemon turn-gated session endpoint (:19020/api/opencode/session/:id/message)
	if sessionID != "" && workDir != "" && b.Resolver != nil && b.Resolver.DaemonURL != "" {
		reply, err := b.postToLawrenceSession(sessionID, workDir, rec.Prompt, isChannel)
		if err == nil {
			b.Store.UpdateDispatch(meta.VaultKey, rec.ID, "done", sessionID, reply, "")
			return
		}
		// Fall through to standalone OpenCode CLI fallback if Lawrence daemon returned an error
	}

	// Fallback path: Standalone `opencode run --attach`
	reply, sid, err := b.runStandaloneOpenCode(workDir, sessionID, rec.Prompt)
	if err != nil {
		b.Store.UpdateDispatch(meta.VaultKey, rec.ID, "error", sessionID, "", err.Error())
		return
	}
	if sid != "" {
		sessionID = sid
	}
	b.Store.UpdateDispatch(meta.VaultKey, rec.ID, "done", sessionID, reply, "")
}

func (b *SessionBridge) resolveTargetSession(binding SessionBinding) (sessionID string, workDir string, isChannel bool) {
	sessionID = strings.TrimSpace(binding.SessionID)
	workDir = strings.TrimSpace(binding.WorkspaceDir)
	threadID := strings.TrimSpace(binding.ThreadID)

	if b.Resolver != nil {
		if threadID != "" {
			isChannel = true
			if td, ok := b.Resolver.fetchThread(threadID); ok {
				if strings.TrimSpace(td.SessionID) != "" {
					sessionID = strings.TrimSpace(td.SessionID)
				}
				if workDir == "" && strings.TrimSpace(td.WorkspaceID) != "" {
					dir, _ := b.Resolver.fetchWorkspacePath(strings.TrimSpace(td.WorkspaceID))
					workDir = dir
				}
			}
		}
		if workDir == "" && binding.WorkspaceID != "" {
			dir, _ := b.Resolver.fetchWorkspacePath(binding.WorkspaceID)
			workDir = dir
		}
		if workDir == "" {
			// Fall back to active workspace on Lawrence daemon if available
			workDir = b.fetchDefaultWorkspaceDir()
		}
		if sessionID == "" && workDir != "" {
			sessionID = b.Resolver.fetchLatestOpenCodeSession(workDir)
			if sessionID == "" {
				sessionID = b.createOpenCodeSession(workDir, "Artifacts App Session")
			}
		}
	}
	if workDir == "" {
		if cwd, err := os.Getwd(); err == nil {
			workDir = cwd
		}
	}
	return sessionID, workDir, isChannel
}

func (b *SessionBridge) fetchDefaultWorkspaceDir() string {
	if b.Resolver == nil || b.Resolver.DaemonURL == "" {
		return ""
	}
	resp, err := b.Resolver.HTTPClient.Get(b.Resolver.DaemonURL + "/api/workspaces")
	if err != nil {
		return ""
	}
	defer resp.Body.Close()
	var out struct {
		Workspaces []struct {
			WorkspacePath string `json:"workspacePath"`
			IsActive      bool   `json:"isActive"`
			IsDefault     bool   `json:"isDefault"`
		} `json:"workspaces"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&out); err != nil {
		return ""
	}
	for _, ws := range out.Workspaces {
		if ws.IsActive && ws.WorkspacePath != "" {
			return ws.WorkspacePath
		}
	}
	for _, ws := range out.Workspaces {
		if ws.IsDefault && ws.WorkspacePath != "" {
			return ws.WorkspacePath
		}
	}
	if len(out.Workspaces) > 0 {
		return out.Workspaces[0].WorkspacePath
	}
	return ""
}

func (b *SessionBridge) createOpenCodeSession(workDir, title string) string {
	if b.Resolver == nil || b.Resolver.DaemonURL == "" || workDir == "" {
		return ""
	}
	body, _ := json.Marshal(map[string]any{
		"directory": workDir,
		"title":     title,
	})
	resp, err := b.Resolver.HTTPClient.Post(b.Resolver.DaemonURL+"/api/opencode/session", "application/json", bytes.NewReader(body))
	if err != nil {
		return ""
	}
	defer resp.Body.Close()
	var out struct {
		ID string `json:"id"`
	}
	_ = json.NewDecoder(resp.Body).Decode(&out)
	return strings.TrimSpace(out.ID)
}

func (b *SessionBridge) postToLawrenceSession(sessionID, workDir, prompt string, isChannel bool) (string, error) {
	daemonURL := b.Resolver.DaemonURL
	beforeCount, lastMsgID := b.readSessionTail(daemonURL, sessionID, workDir)
	sentAtMs := time.Now().UnixMilli()

	payload := map[string]any{
		"directory": workDir,
		"parts": []map[string]any{
			{"type": "text", "text": prompt},
		},
	}
	if isChannel {
		payload["agent"] = "channel"
	}
	raw, _ := json.Marshal(payload)

	client := &http.Client{Timeout: 30 * time.Second}
	u := fmt.Sprintf("%s/api/opencode/session/%s/message", daemonURL, url.PathEscape(sessionID))
	resp, err := client.Post(u, "application/json", bytes.NewReader(raw))
	if err != nil {
		return "", err
	}
	respBytes, _ := io.ReadAll(io.LimitReader(resp.Body, 64<<10))
	_ = resp.Body.Close()
	if resp.StatusCode >= 400 {
		return "", fmt.Errorf("lawrence session post returned %d: %s", resp.StatusCode, strings.TrimSpace(string(respBytes)))
	}

	// Poll session messages until the new assistant message completes (all tool parts finished + text or finish time set).
	deadline := time.Now().Add(4 * time.Minute)
	for time.Now().Before(deadline) {
		time.Sleep(1800 * time.Millisecond)
		done, reply, errMsg := b.checkAssistantCompletion(daemonURL, sessionID, workDir, beforeCount, lastMsgID, sentAtMs)
		if errMsg != "" {
			return "", errors.New(errMsg)
		}
		if done {
			if strings.TrimSpace(reply) == "" {
				reply = "Lawrence processed the request."
			}
			return reply, nil
		}
	}
	return "Submitted to Lawrence session (continuing in background).", nil
}

type ocSessionMsg struct {
	Info struct {
		ID   string `json:"id"`
		Role string `json:"role"`
		Time struct {
			Created   int64 `json:"created"`
			Completed int64 `json:"completed"`
		} `json:"time"`
		Error *struct {
			Name string `json:"name"`
			Data struct {
				Message string `json:"message"`
			} `json:"data"`
		} `json:"error"`
	} `json:"info"`
	Parts []struct {
		Type  string `json:"type"`
		Text  string `json:"text"`
		State *struct {
			Status string `json:"status"`
		} `json:"state"`
	} `json:"parts"`
}

func (b *SessionBridge) readSessionTail(daemonURL, sessionID, workDir string) (count int, lastID string) {
	msgs, err := b.fetchSessionMessages(daemonURL, sessionID, workDir, 20)
	if err != nil || len(msgs) == 0 {
		return 0, ""
	}
	return len(msgs), msgs[len(msgs)-1].Info.ID
}

func (b *SessionBridge) fetchSessionMessages(daemonURL, sessionID, workDir string, limit int) ([]ocSessionMsg, error) {
	u := fmt.Sprintf("%s/api/opencode/session/%s/messages?directory=%s&limit=%d",
		daemonURL, url.PathEscape(sessionID), url.QueryEscape(workDir), limit)
	c := &http.Client{Timeout: 5 * time.Second}
	resp, err := c.Get(u)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("status %d", resp.StatusCode)
	}
	var msgs []ocSessionMsg
	if err := json.NewDecoder(resp.Body).Decode(&msgs); err != nil {
		return nil, err
	}
	return msgs, nil
}

func (b *SessionBridge) checkAssistantCompletion(daemonURL, sessionID, workDir string, beforeCount int, lastID string, sentAtMs int64) (done bool, reply string, errMsg string) {
	msgs, err := b.fetchSessionMessages(daemonURL, sessionID, workDir, 15)
	if err != nil || len(msgs) == 0 {
		return false, "", ""
	}
	for i := len(msgs) - 1; i >= 0; i-- {
		m := msgs[i]
		if m.Info.ID == lastID {
			break
		}
		if m.Info.Role != "assistant" {
			continue
		}
		if m.Info.Time.Created > 0 && m.Info.Time.Created < sentAtMs-2000 && len(msgs) <= beforeCount {
			continue
		}
		if m.Info.Error != nil {
			msg := strings.TrimSpace(m.Info.Error.Data.Message)
			if msg == "" {
				msg = m.Info.Error.Name
			}
			if msg != "" {
				return true, "", msg
			}
		}
		runningTool := false
		var textParts []string
		for _, p := range m.Parts {
			if p.Type == "tool" && p.State != nil {
				if p.State.Status == "running" || p.State.Status == "pending" {
					runningTool = true
				}
			}
			if p.Type == "text" && strings.TrimSpace(p.Text) != "" {
				textParts = append(textParts, strings.TrimSpace(p.Text))
			}
		}
		if !runningTool && m.Info.Time.Completed > 0 {
			return true, strings.Join(textParts, "\n"), ""
		}
	}
	return false, "", ""
}

func (b *SessionBridge) runStandaloneOpenCode(workDir, sessionID, prompt string) (reply string, outSessionID string, err error) {
	binPath, lookErr := exec.LookPath("opencode")
	if lookErr != nil {
		return "", "", errors.New("neither Lawrence daemon (:19020) nor opencode CLI is reachable")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 4*time.Minute)
	defer cancel()

	args := []string{"run", "--format", "json"}
	if b.Resolver != nil && b.Resolver.OpenCodeURL != "" {
		c := &http.Client{Timeout: 700 * time.Millisecond}
		if resp, e := c.Get(b.Resolver.OpenCodeURL + "/"); e == nil {
			_ = resp.Body.Close()
			args = append(args, "--attach", b.Resolver.OpenCodeURL)
		}
	}
	if workDir != "" {
		args = append(args, "--dir", workDir)
	}
	if sessionID != "" {
		args = append(args, "--session", sessionID)
	}
	args = append(args, prompt)

	cmd := exec.CommandContext(ctx, binPath, args...)
	if workDir != "" {
		cmd.Dir = workDir
	}
	out, runErr := cmd.CombinedOutput()
	lines := strings.Split(string(out), "\n")
	var texts []string
	for _, ln := range lines {
		ln = strings.TrimSpace(ln)
		if !strings.HasPrefix(ln, "{") {
			continue
		}
		var ev map[string]any
		if json.Unmarshal([]byte(ln), &ev) != nil {
			continue
		}
		if sid, ok := ev["sessionID"].(string); ok && sid != "" {
			outSessionID = sid
		}
		if ev["type"] == "text" {
			if part, ok := ev["part"].(map[string]any); ok {
				if t, ok := part["text"].(string); ok && t != "" {
					texts = append(texts, t)
				}
			}
		}
	}
	if runErr != nil && len(texts) == 0 {
		return "", outSessionID, fmt.Errorf("opencode run failed: %w", runErr)
	}
	return strings.TrimSpace(strings.Join(texts, "")), outSessionID, nil
}
