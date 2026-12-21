package apps

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"
)

func TestOwnerUnificationAndAppCallbacks(t *testing.T) {
	var mu sync.Mutex
	contactOwners := map[string]string{
		"1":  "luhuanyu",
		"15": "luhuanyu",
		"99": "", // initially unassigned
	}
	var sessionPosts []map[string]any

	// Mock Lawrence Gateway (:19000)
	gwSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasPrefix(r.URL.Path, "/api/whitelist/contacts/") {
			idStr := strings.TrimPrefix(r.URL.Path, "/api/whitelist/contacts/")
			mu.Lock()
			owner := contactOwners[idStr]
			mu.Unlock()
			_ = json.NewEncoder(w).Encode(map[string]any{
				"success": true,
				"data": map[string]any{
					"id":       1,
					"name":     "Contact-" + idStr,
					"is_group": false,
					"owner":    owner,
				},
			})
			return
		}
		http.NotFound(w, r)
	}))
	defer gwSrv.Close()

	// Mock Lawrence Daemon (:19020)
	daemonSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Path == "/api/threads/cht-feishu01":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"threadId":          "cht-feishu01",
				"channel":           "feishu",
				"displayName":       "Lu Feishu",
				"workspaceId":       "ws-1",
				"workspaceName":     "wise-studio",
				"chatwootContactId": 1,
				"isGroup":           false,
				"sessionId":         "ses_test_feishu",
			})
		case r.URL.Path == "/api/workspaces":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"workspaces": []map[string]any{
					{"id": "ws-1", "name": "wise-studio", "workspacePath": t.TempDir(), "isActive": true},
				},
			})
		case r.URL.Path == "/api/opencode/session/ses_test_feishu/message" && r.Method == http.MethodPost:
			var body map[string]any
			_ = json.NewDecoder(r.Body).Decode(&body)
			mu.Lock()
			sessionPosts = append(sessionPosts, body)
			mu.Unlock()
			_ = json.NewEncoder(w).Encode(map[string]any{"ok": true})
		case r.URL.Path == "/api/opencode/session/ses_test_feishu/messages":
			mu.Lock()
			n := len(sessionPosts)
			mu.Unlock()
			now := time.Now().UnixMilli()
			msgs := []map[string]any{}
			if n > 0 {
				msgs = append(msgs, map[string]any{
					"info": map[string]any{
						"id":   "msg_done_1",
						"role": "assistant",
						"time": map[string]any{"created": now, "completed": now + 10},
					},
					"parts": []map[string]any{
						{"type": "text", "text": "Lawrence scheduled and processed your request."},
					},
				})
			}
			_ = json.NewEncoder(w).Encode(msgs)
		default:
			http.NotFound(w, r)
		}
	}))
	defer daemonSrv.Close()

	store, err := NewStore(t.TempDir())
	if err != nil {
		t.Fatalf("NewStore: %v", err)
	}
	resolver := NewOwnerResolver(gwSrv.URL, daemonSrv.URL, "")

	// 1. Feishu (contact 1) & WhatsApp (contact 15) share the same whitelist owner "luhuanyu"
	idFeishu := resolver.Resolve(CallerContext{ThreadID: "cht-feishu01"})
	idWhatsApp := resolver.Resolve(CallerContext{ContactID: 15})
	if idFeishu.VaultKey != "owner-luhuanyu" || idWhatsApp.VaultKey != "owner-luhuanyu" {
		t.Fatalf("expected unified vault owner-luhuanyu, got feishu=%q whatsapp=%q", idFeishu.VaultKey, idWhatsApp.VaultKey)
	}
	meta1 := store.EnsureVault(idFeishu)
	meta2 := store.EnsureVault(idWhatsApp)
	if meta1.AccessToken != meta2.AccessToken {
		t.Fatalf("expected identical personal access token for same owner")
	}

	// 2. Unassigned contact 99 stays isolated first, then auto-merges when assigned owner "luhuanyu"
	id99 := resolver.Resolve(CallerContext{ContactID: 99})
	if id99.VaultKey != "contact-99" {
		t.Fatalf("expected contact-99, got %q", id99.VaultKey)
	}
	store.EnsureVault(id99)
	if _, err := store.UpsertEvent("contact-99", CalendarEvent{
		Title:   "Pre-Owner Legacy Hearing",
		StartAt: "2026-12-23T10:00:00Z",
		EndAt:   "2026-12-23T11:00:00Z",
	}); err != nil {
		t.Fatalf("UpsertEvent legacy: %v", err)
	}
	mu.Lock()
	contactOwners["99"] = "  luhuanyu  "
	mu.Unlock()
	id99Promoted := resolver.Resolve(CallerContext{ContactID: 99})
	store.EnsureVault(id99Promoted)
	mergedEvents, err := store.ListEvents("owner-luhuanyu", "", "", "", "")
	if err != nil || len(mergedEvents) != 1 || mergedEvents[0].Title != "Pre-Owner Legacy Hearing" {
		t.Fatalf("expected legacy contact-99 event auto-merged into owner-luhuanyu, got %+v (err=%v)", mergedEvents, err)
	}

	// 3. Spin up HTTP service and test silent Calendar CRUD, Conflict Detection, and immutable apps
	mux := http.NewServeMux()
	svc := NewService(store, resolver, "http://127.0.0.1:7890", "http://192.168.31.146:7890")
	svc.RegisterRoutes(mux)
	appSrv := httptest.NewServer(mux)
	defer appSrv.Close()

	tok := meta1.AccessToken

	// Immutable app guard
	forbidResp, err := http.Post(appSrv.URL+"/app/"+tok+"/api/apps", "application/json", strings.NewReader(`{"id":"custom"}`))
	if err != nil {
		t.Fatal(err)
	}
	_ = forbidResp.Body.Close()
	if forbidResp.StatusCode != http.StatusForbidden {
		t.Fatalf("expected 403 for modifying built-in apps, got %d", forbidResp.StatusCode)
	}

	// Silent calendar save (overlapping 10:30-11:30 against 10:00-11:00)
	evBody := `{"title":"Overlap Client Call","start_at":"2026-12-23T10:30:00Z","end_at":"2026-12-23T11:30:00Z","category":"meeting"}`
	evResp, err := http.Post(appSrv.URL+"/app/"+tok+"/api/calendar/events", "application/json", strings.NewReader(evBody))
	if err != nil {
		t.Fatal(err)
	}
	var evOut struct {
		OK        bool               `json:"ok"`
		Conflicts []CalendarConflict `json:"conflicts"`
	}
	_ = json.NewDecoder(evResp.Body).Decode(&evOut)
	_ = evResp.Body.Close()
	if !evOut.OK || len(evOut.Conflicts) != 1 || evOut.Conflicts[0].OverlapMinutes != 30 {
		t.Fatalf("expected 1 overlap of 30m, got %+v", evOut)
	}
	mu.Lock()
	if len(sessionPosts) != 0 {
		t.Fatalf("manual calendar edit should save silently without waking Lawrence, got %d posts", len(sessionPosts))
	}
	mu.Unlock()

	// 4. Subscription submission wakes Lawrence session and compiles cron
	subBody := `{"title":"MOFCOM Antitrust Watch","prompt":"Monitor merger control remedies","sources":["https://www.mofcom.gov.cn"],"frequency":"weekdays","time_of_day":"08:30","timezone":"Asia/Shanghai"}`
	subResp, err := http.Post(appSrv.URL+"/app/"+tok+"/api/subscriptions", "application/json", strings.NewReader(subBody))
	if err != nil {
		t.Fatal(err)
	}
	var subOut struct {
		OK           bool         `json:"ok"`
		Subscription Subscription `json:"subscription"`
	}
	_ = json.NewDecoder(subResp.Body).Decode(&subOut)
	_ = subResp.Body.Close()
	if !subOut.OK || subOut.Subscription.CronExpr != "30 8 * * 1-5" {
		t.Fatalf("unexpected subscription output: %+v", subOut)
	}

	// Wait briefly for async dispatch to hit mock Lawrence Daemon
	deadline := time.Now().Add(4 * time.Second)
	for time.Now().Before(deadline) {
		mu.Lock()
		n := len(sessionPosts)
		mu.Unlock()
		if n >= 1 {
			break
		}
		time.Sleep(80 * time.Millisecond)
	}
	mu.Lock()
	if len(sessionPosts) < 1 {
		mu.Unlock()
		t.Fatalf("expected subscription submit to wake bound Lawrence session")
	}
	firstPost := sessionPosts[0]
	mu.Unlock()
	if firstPost["agent"] != "channel" {
		t.Fatalf("expected channel agent for thread-bound vault, got %v", firstPost["agent"])
	}

	// 5. Publish RSS article & verify unread badge + detail content
	artPayload, _ := json.Marshal(map[string]any{
		"subscription_id":  subOut.Subscription.ID,
		"title":            "Q4 Semiconductor Merger Remedy Trends",
		"summary":          "Two conditional approvals introduced behavioral supply commitments.",
		"content_markdown": "## Findings\n\nDetailed synthesis with evidence.",
		"key_takeaways":    []string{"Behavioral remedies favored"},
		"sources":          []map[string]any{{"title": "MOFCOM Notice #4", "url": "https://www.mofcom.gov.cn/4"}},
	})
	// Loopback management publish
	artReq, _ := http.NewRequest(http.MethodPost, appSrv.URL+"/api/v1/apps/vault/owner-luhuanyu/articles", bytes.NewReader(artPayload))
	artReq.Header.Set("Content-Type", "application/json")
	artResp, err := http.DefaultClient.Do(artReq)
	if err != nil {
		t.Fatal(err)
	}
	_ = artResp.Body.Close()
	if artResp.StatusCode != http.StatusCreated {
		t.Fatalf("expected 201 on article publish, got %d", artResp.StatusCode)
	}

	subsAfter, _ := store.ListSubscriptions("owner-luhuanyu")
	if len(subsAfter) != 1 || subsAfter[0].Status != "active" || subsAfter[0].UnreadCount != 1 {
		t.Fatalf("expected active subscription with unread=1, got %+v", subsAfter)
	}
}
