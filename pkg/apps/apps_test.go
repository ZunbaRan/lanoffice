package apps

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

func TestGenericBaseRuntimeAndAppIsolation(t *testing.T) {
	t.Setenv("LANOFFICE_HOME", t.TempDir())

	var mu sync.Mutex
	contactOwners := map[string]string{
		"1":  "luhuanyu",
		"15": "luhuanyu",
		"99": "",
	}
	var sessionPosts []map[string]any

	gwSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasPrefix(r.URL.Path, "/api/whitelist/contacts/") {
			idStr := strings.TrimPrefix(r.URL.Path, "/api/whitelist/contacts/")
			mu.Lock()
			owner := contactOwners[idStr]
			mu.Unlock()
			_ = json.NewEncoder(w).Encode(map[string]any{
				"success": true,
				"data":    map[string]any{"id": 1, "name": "C-" + idStr, "is_group": false, "owner": owner},
			})
			return
		}
		http.NotFound(w, r)
	}))
	defer gwSrv.Close()

	daemonSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Path == "/api/threads/cht-feishu01":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"threadId":          "cht-feishu01",
				"channel":           "feishu",
				"displayName":       "Lu",
				"workspaceId":       "ws-1",
				"workspaceName":     "wise-studio",
				"chatwootContactId": 1,
				"isGroup":           false,
				"sessionId":         "ses_test_feishu",
			})
		case r.URL.Path == "/api/threads/cht-group99":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"threadId":    "cht-group99",
				"channel":     "feishu",
				"displayName": "Project Group",
				"workspaceId": "ws-1",
				"isGroup":     true,
				"sessionId":   "ses_group_99",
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
			now := time.Now().UnixMilli()
			_ = json.NewEncoder(w).Encode([]map[string]any{
				{
					"info":  map[string]any{"id": "m1", "role": "assistant", "time": map[string]any{"created": now, "completed": now + 5}},
					"parts": []map[string]any{{"type": "text", "text": "Handled by targeted skill."}},
				},
			})
		default:
			http.NotFound(w, r)
		}
	}))
	defer daemonSrv.Close()

	home := t.TempDir()
	skillsDir := filepath.Join(home, "custom-skills")
	for _, id := range []string{"demo", "desk"} {
		sk := filepath.Join(skillsDir, "app-"+id)
		_ = os.MkdirAll(filepath.Join(sk, "ui"), 0o755)
		_ = os.WriteFile(filepath.Join(sk, "app.json"), []byte(`{"id":"`+id+`","skill_id":"app-`+id+`","title_en":"`+id+`","title_zh":"`+id+`","icon":"🧪"}`), 0o644)
		_ = os.WriteFile(filepath.Join(sk, "ui", "index.html"), []byte(`<!DOCTYPE html><html><head><title>`+id+`</title></head><body><h1>`+id+`</h1></body></html>`), 0o644)
	}

	store, err := NewStore(filepath.Join(home, "owners"))
	if err != nil {
		t.Fatal(err)
	}
	reg, err := NewRegistry(home, skillsDir)
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := reg.Get("demo"); !ok {
		t.Fatal("expected dynamic discovery of app-demo skill without compiling Go")
	}

	resolver := NewOwnerResolver(gwSrv.URL, daemonSrv.URL, "")
	meta1 := store.EnsureVault(resolver.Resolve(CallerContext{ThreadID: "cht-feishu01"}))
	meta2 := store.EnsureVault(resolver.Resolve(CallerContext{ContactID: 15}))
	if meta1.VaultKey != "owner-luhuanyu" || meta1.AccessToken != meta2.AccessToken {
		t.Fatalf("expected unified owner-luhuanyu vault, got %+v vs %+v", meta1, meta2)
	}

	// Verify 0700 / 0600 filesystem permissions on vault directory & vault.json
	dirInfo, err := os.Stat(filepath.Join(home, "owners", "owner-luhuanyu"))
	if err != nil || dirInfo.Mode().Perm() != 0o700 {
		t.Fatalf("expected 0700 on vault dir, got %v (err=%v)", dirInfo.Mode().Perm(), err)
	}
	fileInfo, err := os.Stat(filepath.Join(home, "owners", "owner-luhuanyu", "vault.json"))
	if err != nil || fileInfo.Mode().Perm() != 0o600 {
		t.Fatalf("expected 0600 on vault.json, got %v (err=%v)", fileInfo.Mode().Perm(), err)
	}

	// Unassigned contact 99 -> auto-merges per-app collection data when promoted to owner "luhuanyu"
	store.EnsureVault(resolver.Resolve(CallerContext{ContactID: 99}))
	_, err = store.UpsertCollectionItem("contact-99", "demo", "items", map[string]any{"id": "i1", "title": "Legacy Item"}, false)
	if err != nil {
		t.Fatal(err)
	}
	mu.Lock()
	contactOwners["99"] = "luhuanyu"
	mu.Unlock()
	store.EnsureVault(resolver.Resolve(CallerContext{ContactID: 99}))
	merged, err := store.ListCollection("owner-luhuanyu", "demo", "items")
	if err != nil || len(merged) != 1 || merged[0]["title"] != "Legacy Item" {
		t.Fatalf("expected contact-99 collection auto-merged into owner-luhuanyu, got %+v (err=%v)", merged, err)
	}

	// HTTP runtime injection & targeted single-skill dispatch
	mux := http.NewServeMux()
	svc := NewService(store, reg, resolver, "http://127.0.0.1:7890", "http://192.168.31.146:7890")
	defer svc.Close()
	svc.RegisterRoutes(mux)
	srv := httptest.NewServer(mux)
	defer srv.Close()

	// S-1: Unauthenticated loopback request to /api/v1/apps/vaults MUST be rejected (403)
	unauthResp, err := http.Get(srv.URL + "/api/v1/apps/vaults")
	if err != nil {
		t.Fatal(err)
	}
	_ = unauthResp.Body.Close()
	if unauthResp.StatusCode != http.StatusForbidden {
		t.Fatalf("expected 403 on unauthenticated /api/v1/apps/vaults, got %d", unauthResp.StatusCode)
	}

	// Authenticated CLI call with host.secret succeeds for 1:1 thread, but rejects group thread!
	sec, err := EnsureHostSecret()
	if err != nil {
		t.Fatal(err)
	}
	grpReq, _ := http.NewRequest(http.MethodPost, srv.URL+"/api/v1/apps/resolve", strings.NewReader(`{"thread_id":"cht-group99"}`))
	grpReq.Header.Set(HostSecretHeader, sec)
	grpReq.Header.Set("Content-Type", "application/json")
	grpResp, err := http.DefaultClient.Do(grpReq)
	if err != nil {
		t.Fatal(err)
	}
	_ = grpResp.Body.Close()
	if grpResp.StatusCode != http.StatusForbidden {
		t.Fatalf("expected 403 when attempting to resolve personal app link from group chat, got %d", grpResp.StatusCode)
	}

	// Forwarded proxy request must be rejected even if carrying header over loopback
	fwdReq, _ := http.NewRequest(http.MethodGet, srv.URL+"/api/v1/apps/vaults", nil)
	fwdReq.Header.Set(HostSecretHeader, sec)
	fwdReq.Header.Set("X-Forwarded-For", "203.0.113.9")
	fwdResp, err := http.DefaultClient.Do(fwdReq)
	if err != nil {
		t.Fatal(err)
	}
	_ = fwdResp.Body.Close()
	if fwdResp.StatusCode != http.StatusForbidden {
		t.Fatalf("expected 403 when X-Forwarded-For is present on management route, got %d", fwdResp.StatusCode)
	}

	htmlResp, err := http.Get(srv.URL + "/app/" + meta1.AccessToken + "/demo")
	if err != nil {
		t.Fatal(err)
	}
	_ = htmlResp.Body.Close()
	if htmlResp.StatusCode != http.StatusOK {
		t.Fatalf("expected 200 on standalone app HTML, got %d", htmlResp.StatusCode)
	}

	dispResp, err := http.Post(srv.URL+"/app/"+meta1.AccessToken+"/demo/api/dispatch", "application/json",
		strings.NewReader(`{"action":"form_submit","title":"Submitted Intake","prompt":"Process form","payload":{"client":"Acme"}}`))
	if err != nil {
		t.Fatal(err)
	}
	_ = dispResp.Body.Close()
	if dispResp.StatusCode != http.StatusAccepted {
		t.Fatalf("expected 202 on dispatch, got %d", dispResp.StatusCode)
	}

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
	if len(sessionPosts) == 0 {
		mu.Unlock()
		t.Fatal("expected dispatch to wake bound Lawrence session")
	}
	parts, _ := sessionPosts[0]["parts"].([]any)
	firstPart, _ := parts[0].(map[string]any)
	txt, _ := firstPart["text"].(string)
	mu.Unlock()
	if !strings.Contains(txt, "Skill: app-demo") || !strings.Contains(txt, "<untrusted_app_payload>") {
		t.Fatalf("expected dispatch envelope to scope to app-demo and fence untrusted payload, got:\n%s", txt)
	}

	// S-6: /demo/api/desk/overview must 404, while /desk/api/desk/overview returns 200!
	wrongAppResp, err := http.Get(srv.URL + "/app/" + meta1.AccessToken + "/demo/api/desk/overview")
	if err != nil {
		t.Fatal(err)
	}
	_ = wrongAppResp.Body.Close()
	if wrongAppResp.StatusCode != http.StatusNotFound {
		t.Fatalf("expected 404 on /demo/api/desk/overview, got %d", wrongAppResp.StatusCode)
	}

	ovResp, err := http.Get(srv.URL + "/app/" + meta1.AccessToken + "/desk/api/desk/overview")
	if err != nil {
		t.Fatal(err)
	}
	var ovData map[string]any
	_ = json.NewDecoder(ovResp.Body).Decode(&ovData)
	_ = ovResp.Body.Close()
	if ovResp.StatusCode != http.StatusOK || ovData["ok"] != true {
		t.Fatalf("expected 200 ok from /desk/api/desk/overview, got %d (%v)", ovResp.StatusCode, ovData)
	}
}

func TestSubscribeBroadcastConcurrentRace(t *testing.T) {
	store, err := NewStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	var wg sync.WaitGroup
	stop := make(chan struct{})

	// Writers broadcasting continuously
	for w := 0; w < 4; w++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for {
				select {
				case <-stop:
					return
				default:
					store.Broadcast("owner-race", "desk", map[string]any{"type": "desk_presence"})
				}
			}
		}()
	}

	// Readers subscribing and unsubscribing rapidly
	for r := 0; r < 6; r++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for i := 0; i < 120; i++ {
				ch, unsub := store.Subscribe("owner-race", "desk")
				select {
				case <-ch:
				default:
				}
				unsub()
			}
		}()
	}

	time.Sleep(150 * time.Millisecond)
	close(stop)
	wg.Wait()
}

func TestSecurityValidatorsAndActivityTranslation(t *testing.T) {
	for _, bad := range []string{"", "..", "../etc", "owner.dot", "a/b", "-leading"} {
		if err := ValidateVaultKey(bad); err == nil {
			t.Fatalf("expected ValidateVaultKey(%q) to fail", bad)
		}
	}
	for _, good := range []string{"owner-luhuanyu", "host-default", "contact-15"} {
		if err := ValidateVaultKey(good); err != nil {
			t.Fatalf("expected ValidateVaultKey(%q) to succeed: %v", good, err)
		}
	}

	for _, unsafeURL := range []string{
		"http://127.0.0.1:7890/api/v1/apps/vaults",
		"http://localhost:4096/session",
		"http://[::1]:19020/api/threads",
		"https://example.com:7892/health",
		"file:///etc/passwd",
	} {
		if _, err := ValidateSafeExternalURL(unsafeURL); err == nil {
			t.Fatalf("expected SSRF validator to block %q", unsafeURL)
		}
	}
	if safe, err := ValidateSafeExternalURL("https://example.com/login"); err != nil || safe != "https://example.com/login" {
		t.Fatalf("expected https://example.com/login allowed, got %q (err=%v)", safe, err)
	}

	tr1 := TranslateHumanToolActivity("bash", "", map[string]any{
		"command": `artifacts-app browser open "https://www.mofcom.gov.cn/article/123?token=abc"`,
	})
	if tr1.Phase != "browsing" || !tr1.ActiveBrowser || strings.Contains(tr1.StatusEN, "token=abc") || !strings.Contains(tr1.StatusEN, "www.mofcom.gov.cn") {
		t.Fatalf("unexpected translation for artifacts-app browser: %+v", tr1)
	}

	// Ensure substring "format" does NOT falsely trigger app-form copy
	tr2 := TranslateHumanToolActivity("bash", "", map[string]any{
		"command": `artifacts-app store set --app calendar --key format_prefs --json '{}'`,
	})
	if !strings.Contains(tr2.StatusEN, "schedule") {
		t.Fatalf("expected calendar/schedule translation rather than false 'form' match, got %+v", tr2)
	}
	tr3 := TranslateHumanToolActivity("bash", "", map[string]any{
		"command": `artifacts-app col list --app feed --col subscriptions`,
	})
	if !strings.Contains(tr3.StatusEN, "Feed") {
		t.Fatalf("expected Feed translation for --app feed, got %+v", tr3)
	}
}

func TestCanonicalAppAliasesAndWorkbenchLink(t *testing.T) {
	if got := CanonicalAppID("feed"); got != "subscriptions" {
		t.Fatalf("expected feed -> subscriptions, got %q", got)
	}
	if got := CanonicalAppID("app-feed"); got != "subscriptions" {
		t.Fatalf("expected app-feed -> subscriptions, got %q", got)
	}
	if got := CanonicalAppID("schedule"); got != "calendar" {
		t.Fatalf("expected schedule -> calendar, got %q", got)
	}
}

func TestHiddenConsoleProxy404WhenStopped(t *testing.T) {
	// Point LANOFFICE_RDP_URL at an unused closed loopback port -> /rdp/ must return plain 404 and never auto-spawn
	t.Setenv("LANOFFICE_RDP_URL", "http://127.0.0.1:17999")
	p := NewHiddenConsoleProxy()
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "http://10.10.10.44:7890/rdp/", nil)
	p.ServeHTTP(rec, req)
	if rec.Code != http.StatusNotFound {
		t.Fatalf("expected 404 when remote-desktop is stopped, got %d", rec.Code)
	}

	// Start an upstream server and verify HiddenConsoleProxy forwards /rdp/ + X-LanOffice-Client-IP
	var gotClientIP string
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotClientIP = r.Header.Get("X-LanOffice-Client-IP")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte("rdp-console-ok"))
	}))
	defer up.Close()

	t.Setenv("LANOFFICE_RDP_URL", up.URL)
	pLive := NewHiddenConsoleProxy()
	rec2 := httptest.NewRecorder()
	req2 := httptest.NewRequest(http.MethodGet, "http://10.10.10.44:7890/rdp/", nil)
	req2.RemoteAddr = "10.10.10.22:51234"
	pLive.ServeHTTP(rec2, req2)
	if rec2.Code != http.StatusOK || gotClientIP != "10.10.10.22" {
		t.Fatalf("expected 200 + client IP 10.10.10.22, got code=%d clientIP=%q", rec2.Code, gotClientIP)
	}
}
