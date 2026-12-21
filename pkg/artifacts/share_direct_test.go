package artifacts

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
)

func TestLANShareDirectEntryAndInPageRename(t *testing.T) {
	root := filepath.Join(t.TempDir(), "wb-direct")
	srv := NewServer(nil, "", nil)
	openRes, err := srv.Open(OpenRequest{
		Root:      root,
		Type:      TypeWhiteboard,
		Title:     "直进免拦截白板",
		SessionID: "test",
		Create:    true,
	})
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	shareInfo, err := srv.SetLANShare(root, true, RoleEditor, false)
	if err != nil {
		t.Fatalf("SetLANShare: %v", err)
	}

	h := srv.LANHandler(7890)

	// 1. First GET /s/<shareToken> must redirect directly into the editor (no interstitial nickname form)
	req := httptest.NewRequest(http.MethodGet, "http://192.168.31.146:7890/s/"+shareInfo.Token, nil)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)

	if rec.Code != http.StatusSeeOther {
		t.Fatalf("expected 303 direct redirect on GET /s/<token>, got %d: %s", rec.Code, rec.Body.String())
	}
	loc := rec.Header().Get("Location")
	if !strings.HasPrefix(loc, "/whiteboard/"+openRes.Token+"/") {
		t.Fatalf("unexpected redirect location: %q", loc)
	}
	cookies := rec.Result().Cookies()
	if len(cookies) == 0 {
		t.Fatalf("expected auto-issued guest cookie on direct GET /s/<token>")
	}

	// 2. Session endpoint works immediately with auto-generated guest name
	sessReq := httptest.NewRequest(http.MethodGet, "http://192.168.31.146:7890/whiteboard/"+openRes.Token+"/_api/session", nil)
	for _, c := range cookies {
		sessReq.AddCookie(c)
	}
	sessRec := httptest.NewRecorder()
	h.ServeHTTP(sessRec, sessReq)
	if sessRec.Code != http.StatusOK {
		t.Fatalf("session failed (%d): %s", sessRec.Code, sessRec.Body.String())
	}
	var sess struct {
		Viewer Viewer `json:"viewer"`
	}
	if err := json.Unmarshal(sessRec.Body.Bytes(), &sess); err != nil {
		t.Fatalf("decode session: %v", err)
	}
	if !strings.HasPrefix(sess.Viewer.Name, "局域网成员-") {
		t.Fatalf("expected auto guest name prefix, got %q", sess.Viewer.Name)
	}

	// 3. In-page rename updates persisted guest name and sets shared display-name cookie
	renBody := bytes.NewBufferString(`{"name":"陈律师"}`)
	renReq := httptest.NewRequest(http.MethodPost, "http://192.168.31.146:7890/whiteboard/"+openRes.Token+"/_api/viewer/rename", renBody)
	renReq.Header.Set("Content-Type", "application/json")
	renReq.Header.Set("Origin", "http://192.168.31.146:7890")
	for _, c := range cookies {
		renReq.AddCookie(c)
	}
	renRec := httptest.NewRecorder()
	h.ServeHTTP(renRec, renReq)
	if renRec.Code != http.StatusOK {
		t.Fatalf("rename failed (%d): %s", renRec.Code, renRec.Body.String())
	}

	// Verify session now reports "陈律师"
	sessReq2 := httptest.NewRequest(http.MethodGet, "http://192.168.31.146:7890/whiteboard/"+openRes.Token+"/_api/session", nil)
	for _, c := range cookies {
		sessReq2.AddCookie(c)
	}
	sessRec2 := httptest.NewRecorder()
	h.ServeHTTP(sessRec2, sessReq2)
	var sess2 struct {
		Viewer Viewer `json:"viewer"`
	}
	_ = json.Unmarshal(sessRec2.Body.Bytes(), &sess2)
	if sess2.Viewer.Name != "陈律师" {
		t.Fatalf("expected renamed viewer '陈律师', got %q", sess2.Viewer.Name)
	}
}
