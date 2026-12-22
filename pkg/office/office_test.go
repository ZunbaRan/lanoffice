package office

import (
	"archive/zip"
	"bytes"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/ZunbaRan/lanoffice/pkg/lanhub"
)

func TestBlankOfficeTemplatesAndStoreLifecycle(t *testing.T) {
	hub := lanhub.NewHub()
	defer hub.Close()

	ws := t.TempDir()
	store, err := NewStore(ws, hub, "TestHost")
	if err != nil {
		t.Fatalf("NewStore: %v", err)
	}

	for _, tc := range []struct {
		kind Kind
		zip  bool
	}{
		{KindDocs, true},
		{KindSlides, true},
		{KindSheets, true},
		{KindPDF, false},
	} {
		rec, err := store.CreateNew(tc.kind, "测试文档-"+string(tc.kind), "Alice")
		if err != nil {
			t.Fatalf("CreateNew(%s): %v", tc.kind, err)
		}
		raw, _, err := store.ReadBytes(rec.ID)
		if err != nil {
			t.Fatalf("ReadBytes(%s): %v", tc.kind, err)
		}
		if tc.zip {
			if _, err := zip.NewReader(bytes.NewReader(raw), int64(len(raw))); err != nil {
				t.Fatalf("%s is not a valid zip OOXML archive: %v", tc.kind, err)
			}
		} else if !bytes.HasPrefix(raw, []byte("%PDF-1.4")) {
			t.Fatalf("pdf missing %%PDF-1.4 header")
		}
		if hub.GetRoom(rec.RoomID) == nil {
			t.Fatalf("expected lanhub room %s to exist", rec.RoomID)
		}
	}

	files := store.List()
	if len(files) != 4 {
		t.Fatalf("expected 4 files, got %d", len(files))
	}

	// Test SaveBytes creates history snapshot and bumps version
	target := files[0]
	updated, err := store.SaveBytes(target.ID, []byte("%PDF-1.4\n%%EOF\n"), "Bob")
	if err != nil {
		t.Fatalf("SaveBytes: %v", err)
	}
	if updated.Version != target.Version+1 {
		t.Fatalf("version = %d, want %d", updated.Version, target.Version+1)
	}
	if updated.UpdatedBy != "Bob" {
		t.Fatalf("updated_by = %q, want Bob", updated.UpdatedBy)
	}

	// Test In-Place Mount + External Disk Change Detection
	extDir := t.TempDir()
	extDoc, err := NewBlankDOCX("原地挂载测试")
	if err != nil {
		t.Fatal(err)
	}
	extPath := filepath.Join(extDir, "case_contract.docx")
	if err := os.WriteFile(extPath, extDoc, 0o644); err != nil {
		t.Fatal(err)
	}
	mounted, err := store.MountLocalPath(extPath, extDir, "ses_case_001", "Lawrence")
	if err != nil {
		t.Fatalf("MountLocalPath: %v", err)
	}
	if !mounted.InPlace || mounted.Path != extPath || mounted.WorkDir != extDir {
		t.Fatalf("unexpected mounted record: %+v", mounted)
	}
	// Simulate OpenCode modifying the file externally on disk
	extDoc2, _ := NewBlankDOCX("原地挂载测试-修订后")
	if err := os.WriteFile(extPath, extDoc2, 0o644); err != nil {
		t.Fatal(err)
	}
	updatedMount, changed := store.CheckDiskChange(mounted.ID, "✦ Lawrence")
	if !changed || updatedMount.Version != mounted.Version+1 {
		t.Fatalf("expected CheckDiskChange to detect external edit, changed=%v ver=%d", changed, updatedMount.Version)
	}

	// Test Comments & nested ("楼中楼") replies
	c, err := store.AddComment(target.ID, "Bob", "human", "", "请核对第三条金额")
	if err != nil {
		t.Fatalf("AddComment: %v", err)
	}
	if c.Author != "Bob" || len(store.ListComments(target.ID)) != 1 {
		t.Fatalf("unexpected comments state")
	}
	r1, _, err := store.AddCommentReply(target.ID, c.ID, "Carol", "human", "第三条金额写的是 285 万美元", false, 0)
	if err != nil {
		t.Fatalf("AddCommentReply r1: %v", err)
	}
	r2, updatedThread, err := store.AddCommentReply(target.ID, c.ID, "Bob", "human", "@Lawrence 请核实是否含税", false, 0, ReplyTarget{ReplyToID: r1.ID})
	if err != nil {
		t.Fatalf("AddCommentReply r2: %v", err)
	}
	if r2.ReplyToAuthor != "Carol" || !strings.Contains(r2.ReplyToExcerpt, "285") || len(updatedThread.Replies) != 2 {
		t.Fatalf("expected auto-resolved nested reply target, got %+v", r2)
	}
}

func TestHTTPBridgeInjection(t *testing.T) {
	hub := lanhub.NewHub()
	defer hub.Close()
	ws := t.TempDir()
	store, err := NewStore(ws, hub, "Host")
	if err != nil {
		t.Fatal(err)
	}
	dist := t.TempDir()
	docsDir := filepath.Join(dist, "docs")
	_ = os.MkdirAll(docsDir, 0o755)
	_ = os.WriteFile(filepath.Join(docsDir, "index.html"), []byte(`<!doctype html><html><head><meta http-equiv="Content-Security-Policy" content="default-src 'self'"></head><body><div id="root"></div></body></html>`), 0o644)

	svc := NewService(store, dist, "")
	mux := http.NewServeMux()
	svc.RegisterRoutes(mux)

	req := httptest.NewRequest(http.MethodGet, "/office/docs/?doc=abc", nil)
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /office/docs/ = %d", rec.Code)
	}
	body := rec.Body.String()
	if strings.Contains(body, "Content-Security-Policy") {
		t.Fatalf("expected restrictive Electron CSP meta tag to be stripped")
	}
	for _, want := range []string{`/_lan/collab-overlay.js`, `/_lan/lo-comments.css`, `/_lan/lo-comments.js`, `/office/bridge/docs-bridge.js`, `/office/bridge/lan-collab.js`} {
		if !strings.Contains(body, want) {
			t.Fatalf("missing injected script %q", want)
		}
	}
}

func TestAgentBridgePerTargetSerialQueue(t *testing.T) {
	hub := lanhub.NewHub()
	defer hub.Close()
	store, err := NewStore(t.TempDir(), hub, "Host")
	if err != nil {
		t.Fatal(err)
	}
	bridge := NewAgentBridge(AgentConfig{Adapter: "none"}, store)

	var activeSame int32
	var maxOverlapSame int32
	var waitNotified int32
	var order []int
	var orderMu sync.Mutex

	firstHeld := make(chan struct{})
	releaseFirst := make(chan struct{})
	var wg sync.WaitGroup
	wg.Add(2)

	go func() {
		defer wg.Done()
		rel := bridge.acquireTargetLock("office:doc_1", func(ahead int) {
			atomic.AddInt32(&waitNotified, int32(ahead))
		})
		defer rel()
		cur := atomic.AddInt32(&activeSame, 1)
		if cur > 1 {
			atomic.StoreInt32(&maxOverlapSame, cur)
		}
		orderMu.Lock()
		order = append(order, 1)
		orderMu.Unlock()
		close(firstHeld)
		<-releaseFirst
		atomic.AddInt32(&activeSame, -1)
	}()

	<-firstHeld
	secondQueued := make(chan struct{})
	go func() {
		defer wg.Done()
		rel := bridge.acquireTargetLock("office:doc_1", func(ahead int) {
			atomic.AddInt32(&waitNotified, int32(ahead))
			close(secondQueued)
		})
		defer rel()
		cur := atomic.AddInt32(&activeSame, 1)
		if cur > 1 {
			atomic.StoreInt32(&maxOverlapSame, cur)
		}
		orderMu.Lock()
		order = append(order, 2)
		orderMu.Unlock()
		atomic.AddInt32(&activeSame, -1)
	}()

	<-secondQueued
	// Meanwhile, a different document ("office:doc_2") must NOT be blocked by doc_1!
	otherDone := make(chan struct{})
	go func() {
		rel := bridge.acquireTargetLock("office:doc_2", nil)
		rel()
		close(otherDone)
	}()
	select {
	case <-otherDone:
	case <-time.After(500 * time.Millisecond):
		t.Fatal("independent file office:doc_2 was unexpectedly blocked by office:doc_1")
	}

	close(releaseFirst)
	wg.Wait()

	if maxOverlapSame != 0 {
		t.Fatalf("expected zero concurrent overlap on same file, got %d", maxOverlapSame)
	}
	if atomic.LoadInt32(&waitNotified) != 1 {
		t.Fatalf("expected queued turn to observe 1 turn ahead, got %d", waitNotified)
	}
	if len(order) != 2 || order[0] != 1 || order[1] != 2 {
		t.Fatalf("expected strict FIFO execution [1, 2], got %v", order)
	}
}
