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
	sampleSkill := filepath.Join(skillsDir, "app-demo")
	_ = os.MkdirAll(filepath.Join(sampleSkill, "ui"), 0o755)
	_ = os.WriteFile(filepath.Join(sampleSkill, "app.json"), []byte(`{"id":"demo","skill_id":"app-demo","title_en":"Demo App","title_zh":"演示应用","icon":"🧪"}`), 0o644)
	_ = os.WriteFile(filepath.Join(sampleSkill, "ui", "index.html"), []byte(`<!DOCTYPE html><html><head><title>Demo</title></head><body><h1>Demo</h1></body></html>`), 0o644)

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

	// Namespace isolation: app "demo" keys do not leak into app "other"
	keysOther, _ := store.ListKeys("owner-luhuanyu", "other", "")
	if len(keysOther) != 0 {
		t.Fatalf("expected strict per-app namespace isolation, got %v", keysOther)
	}

	// HTTP runtime injection & targeted single-skill dispatch
	mux := http.NewServeMux()
	svc := NewService(store, reg, resolver, "http://127.0.0.1:7890", "http://192.168.31.146:7890")
	svc.RegisterRoutes(mux)
	srv := httptest.NewServer(mux)
	defer srv.Close()

	htmlResp, err := http.Get(srv.URL + "/app/" + meta1.AccessToken + "/demo")
	if err != nil {
		t.Fatal(err)
	}
	var buf strings.Builder
	var b [1024]byte
	for {
		n, e := htmlResp.Body.Read(b[:])
		if n > 0 {
			buf.Write(b[:n])
		}
		if e != nil {
			break
		}
	}
	_ = htmlResp.Body.Close()
	if !strings.Contains(buf.String(), `/runtime.js"></script>`) {
		t.Fatalf("expected runtime.js injected into standalone app HTML, got %s", buf.String())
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
	defer mu.Unlock()
	if len(sessionPosts) == 0 {
		t.Fatal("expected dispatch to wake bound Lawrence session")
	}
	parts, _ := sessionPosts[0]["parts"].([]any)
	firstPart, _ := parts[0].(map[string]any)
	txt, _ := firstPart["text"].(string)
	if !strings.Contains(txt, "Skill: app-demo") || !strings.Contains(txt, "ONLY the `app-demo` skill") {
		t.Fatalf("expected dispatch envelope to target ONLY app-demo skill, got:\n%s", txt)
	}

	// Verify Desk overview endpoint & zero-console human activity translation
	ovResp, err := http.Get(srv.URL + "/app/" + meta1.AccessToken + "/demo/api/desk/overview")
	if err != nil {
		t.Fatal(err)
	}
	var ovData map[string]any
	_ = json.NewDecoder(ovResp.Body).Decode(&ovData)
	_ = ovResp.Body.Close()
	if ovResp.StatusCode != http.StatusOK || ovData["ok"] != true {
		t.Fatalf("expected 200 ok from /desk/overview, got %d (%v)", ovResp.StatusCode, ovData)
	}

	tr := TranslateHumanToolActivity("bash", "", map[string]any{
		"command": `agent-browser --session owner-luhuanyu open "https://www.mofcom.gov.cn/article/123?secret=xyz"`,
	})
	if tr.Phase != "browsing" || !tr.ActiveBrowser || strings.Contains(tr.StatusEN, "secret=xyz") || !strings.Contains(tr.StatusEN, "www.mofcom.gov.cn") {
		t.Fatalf("unexpected human translation for agent-browser: %+v", tr)
	}
	if gotSess := BrowserSessionForVault("owner-luhuanyu"); gotSess != "owner-luhuanyu" {
		t.Fatalf("BrowserSessionForVault = %q, want owner-luhuanyu", gotSess)
	}
}
