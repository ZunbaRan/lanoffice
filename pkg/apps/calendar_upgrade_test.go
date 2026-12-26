package apps

import (
	"bytes"
	"crypto/tls"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

func TestEnsureLocalTLSCertAndHTTPSServer(t *testing.T) {
	home := t.TempDir()
	certFile, keyFile, err := EnsureLocalTLSCert(home, []string{"192.168.1.88"})
	if err != nil {
		t.Fatalf("EnsureLocalTLSCert: %v", err)
	}
	if !certCoversIPs(certFile, keyFile, collectCertIPs([]string{"127.0.0.1", "192.168.1.88"})) {
		t.Fatalf("generated cert did not cover required LAN IPs")
	}

	mux := http.NewServeMux()
	mux.HandleFunc("/ping", func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte("secure-ok"))
	})
	srv, port, err := StartCompanionTLSServer("127.0.0.1", 18991, mux, certFile, keyFile)
	if err != nil {
		t.Fatalf("StartCompanionTLSServer: %v", err)
	}
	defer srv.Close()

	client := &http.Client{
		Timeout: 3 * time.Second,
		Transport: &http.Transport{
			TLSClientConfig: &tls.Config{InsecureSkipVerify: true},
		},
	}
	resp, err := client.Get(fmt.Sprintf("https://127.0.0.1:%d/ping", port))
	if err != nil {
		t.Fatalf("HTTPS GET failed: %v", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("unexpected HTTPS status %d", resp.StatusCode)
	}
}

func TestCalendarReminderSchedulerMinHeapAndCompletionCancel(t *testing.T) {
	root := filepath.Join(t.TempDir(), "owners")
	store, err := NewStore(root)
	if err != nil {
		t.Fatalf("NewStore: %v", err)
	}
	meta := store.EnsureVault(ResolvedIdentity{
		VaultKey:    "owner-test",
		Kind:        "owner",
		OwnerName:   "tester",
		DisplayName: "Tester",
		Binding:     SessionBinding{ThreadID: "cht-test123"},
	})

	var mu sync.Mutex
	var fired []ReminderEntry
	sched := NewCalendarReminderScheduler(store, nil, func() string { return "http://192.168.1.10:7890" })
	sched.DeliverFunc = func(_ VaultMeta, entry ReminderEntry, _ string) error {
		mu.Lock()
		fired = append(fired, entry)
		mu.Unlock()
		return nil
	}
	sched.Start()
	defer sched.Stop()

	// 1. Insert a task due in 180ms with [0] reminder -> should fire once
	dueSoon := time.Now().Add(180 * time.Millisecond).Format(time.RFC3339Nano)
	_, err = store.UpsertCollectionItem(meta.VaultKey, "calendar", "events", map[string]any{
		"id":                 "tsk_due1",
		"kind":               "task",
		"title":              "Submit Evidence List",
		"due_at":             dueSoon,
		"remind_before_mins": []int{0},
		"status":             "scheduled",
	}, true)
	if err != nil {
		t.Fatalf("Upsert task 1: %v", err)
	}

	// 2. Insert a second task due in 450ms, then immediately mark it completed -> must NOT fire!
	dueCancelled := time.Now().Add(450 * time.Millisecond).Format(time.RFC3339Nano)
	_, _ = store.UpsertCollectionItem(meta.VaultKey, "calendar", "events", map[string]any{
		"id":                 "tsk_done2",
		"kind":               "task",
		"title":              "Already Completed Task",
		"due_at":             dueCancelled,
		"remind_before_mins": []int{0},
		"status":             "scheduled",
	}, true)
	_, _ = store.PatchCollectionItem(meta.VaultKey, "calendar", "events", "tsk_done2", map[string]any{
		"status":    "completed",
		"completed": true,
	})

	time.Sleep(650 * time.Millisecond)

	mu.Lock()
	defer mu.Unlock()
	if len(fired) != 1 {
		t.Fatalf("expected exactly 1 reminder to fire (completed task cancelled), got %d: %+v", len(fired), fired)
	}
	if fired[0].ItemID != "tsk_due1" {
		t.Fatalf("expected tsk_due1 to fire, got %s", fired[0].ItemID)
	}
}

func TestChunkedMeetingUploadTranscriptionAndBM25(t *testing.T) {
	if findFFmpegBinary() == "" {
		t.Skip("ffmpeg not installed")
	}

	home := t.TempDir()
	store, err := NewStore(filepath.Join(home, "owners"))
	if err != nil {
		t.Fatalf("NewStore: %v", err)
	}
	reg, _ := NewRegistry(home)
	svc := NewService(store, reg, nil, "http://127.0.0.1:7890", "http://192.168.1.10:7890")
	defer svc.Close()

	svc.Meetings.CustomTranscribeFunc = func(_ string) (string, error) {
		return "<|zh|><|NEUTRAL|><|Speech|>周五下午三点提交反垄断申报材料。", nil
	}

	meta := store.EnsureVault(ResolvedIdentity{
		VaultKey:    "owner-mtg",
		Kind:        "owner",
		OwnerName:   "mtg",
		DisplayName: "Mtg Tester",
	})

	mux := http.NewServeMux()
	svc.RegisterRoutes(mux)
	ts := httptest.NewServer(mux)
	defer ts.Close()

	apiBase := fmt.Sprintf("%s/app/%s/calendar/api", ts.URL, meta.AccessToken)

	// Create meeting
	resp, err := http.Post(apiBase+"/meetings", "application/json", strings.NewReader(`{"title":"反垄断项目周会","mime_type":"audio/webm"}`))
	if err != nil {
		t.Fatalf("create meeting: %v", err)
	}
	var createOut struct {
		OK      bool           `json:"ok"`
		Meeting map[string]any `json:"meeting"`
	}
	_ = json.NewDecoder(resp.Body).Decode(&createOut)
	_ = resp.Body.Close()
	mtgID := asString(createOut.Meeting["id"])
	if mtgID == "" {
		t.Fatalf("expected non-empty meeting id")
	}

	// Synthesize 4.2s 440Hz tone in WebM Opus via ffmpeg so hasActiveSpeech16k passes
	sampleWebm := filepath.Join(home, "sample.webm")
	ffCmd := exec.Command(findFFmpegBinary(),
		"-v", "error", "-nostdin", "-y",
		"-f", "lavfi", "-i", "sine=frequency=440:duration=4.2",
		"-c:a", "libopus", "-b:a", "28k", sampleWebm,
	)
	if out, err := ffCmd.CombinedOutput(); err != nil {
		t.Fatalf("generate sample webm: %v (%s)", err, string(out))
	}
	rawWebm, err := os.ReadFile(sampleWebm)
	if err != nil {
		t.Fatalf("read sample webm: %v", err)
	}
	mid := len(rawWebm) / 2
	chunk0 := rawWebm[:mid]
	chunk1 := rawWebm[mid:]

	// Upload chunk 0, duplicate chunk 0 (test idempotency), then chunk 1 with final=1
	for _, step := range []struct {
		seq   int
		final int
		data  []byte
	}{
		{0, 0, chunk0},
		{0, 0, chunk0}, // retry dedup!
		{1, 1, chunk1},
	} {
		u := fmt.Sprintf("%s/meetings/%s/chunk?seq=%d&final=%d&mime=audio/webm", apiBase, mtgID, step.seq, step.final)
		r, err := http.Post(u, "audio/webm", bytes.NewReader(step.data))
		if err != nil || r.StatusCode != http.StatusOK {
			t.Fatalf("chunk upload seq=%d failed: %v", step.seq, err)
		}
		_ = r.Body.Close()
	}

	// Wait for single-worker ASR queue to finish transcribing
	deadline := time.Now().Add(8 * time.Second)
	var segCount int
	for time.Now().Before(deadline) {
		det, err := svc.Meetings.GetMeetingDetail(meta.VaultKey, mtgID)
		if err == nil {
			segs, _ := det["segments"].([]TranscriptSegment)
			segCount = len(segs)
			if segCount > 0 {
				if !strings.Contains(segs[0].Text, "反垄断申报材料") {
					t.Fatalf("unexpected cleaned text: %q", segs[0].Text)
				}
				break
			}
		}
		time.Sleep(100 * time.Millisecond)
	}
	if segCount == 0 {
		t.Fatalf("expected incremental ASR worker to produce transcript segments")
	}

	// Verify BM25 Chinese + English retrieval
	mockSegs := make([]TranscriptSegment, 30)
	for i := 0; i < 30; i++ {
		mockSegs[i] = TranscriptSegment{
			Seq:      i + 1,
			StartSec: float64(i * 10),
			EndSec:   float64((i + 1) * 10),
			Text:     fmt.Sprintf("常规项目进度同步第 %d 段。", i+1),
		}
	}
	mockSegs[17].Text = "对方同意将违约金上限调整为合同总额的 15%，周五前签署补充协议。"
	excerpts, cites := retrieveRelevantSegmentsBM25("违约金上限是多少？什么时候签补充协议？", mockSegs, 3)
	if !strings.Contains(excerpts, "15%") || len(cites) == 0 {
		t.Fatalf("BM25 failed to retrieve target segment: excerpts=%q cites=%v", excerpts, cites)
	}
}

func TestDeskWidgetScheduleSortAndQuickTasks(t *testing.T) {
	tmp := t.TempDir()
	store, err := NewStore(filepath.Join(tmp, "owners"))
	if err != nil {
		t.Fatalf("NewStore: %v", err)
	}
	reg, err := NewRegistry(filepath.Join(tmp, "apps"), filepath.Join("..", "..", "skills"))
	if err != nil {
		t.Fatalf("NewRegistry: %v", err)
	}
	if CanonicalAppID("lawrence-desk") != "desk" || CanonicalAppID("app-desk") != "desk" {
		t.Fatalf("expected lawrence-desk and legacy app-desk to canonicalize to desk")
	}
	if m, ok := reg.Get("lawrence-desk"); !ok || m.ID != "desk" || m.SkillID != "lawrence-desk" {
		t.Fatalf("expected registry to resolve lawrence-desk manifest, got ok=%v m=%+v", ok, m)
	}
	svc := NewService(store, reg, nil, "http://127.0.0.1:0", "http://127.0.0.1:0")
	defer svc.Close()

	mux := http.NewServeMux()
	svc.RegisterRoutes(mux)
	ts := httptest.NewServer(mux)
	defer ts.Close()

	meta := store.EnsureVault(ResolvedIdentity{
		VaultKey:    "owner-desk-widgets",
		Kind:        "owner",
		OwnerName:   "deskuser",
		DisplayName: "Desk User",
	})

	now := time.Now()
	yesterday := now.Add(-36 * time.Hour)
	todayLater := time.Date(now.Year(), now.Month(), now.Day(), 20, 0, 0, 0, now.Location())
	if todayLater.Before(now) {
		todayLater = now.Add(20 * time.Minute)
	}
	nextWeek := now.Add(5 * 24 * time.Hour)

	// Seed 1 stale event (yesterday), 1 future event (next week), and 1 today event
	_, _ = store.UpsertCollectionItem(meta.VaultKey, "calendar", "events", map[string]any{
		"id":       "ev_past",
		"kind":     "event",
		"title":    "昨日已结束会议",
		"start_at": yesterday.Format(time.RFC3339),
		"end_at":   yesterday.Add(1 * time.Hour).Format(time.RFC3339),
		"status":   "scheduled",
	}, false)
	_, _ = store.UpsertCollectionItem(meta.VaultKey, "calendar", "events", map[string]any{
		"id":       "ev_future",
		"kind":     "event",
		"title":    "下周客户路演",
		"start_at": nextWeek.Format(time.RFC3339),
		"end_at":   nextWeek.Add(1 * time.Hour).Format(time.RFC3339),
		"status":   "scheduled",
	}, false)
	_, _ = store.UpsertCollectionItem(meta.VaultKey, "calendar", "events", map[string]any{
		"id":       "ev_today",
		"kind":     "event",
		"title":    "今日并购条款核对",
		"start_at": todayLater.Format(time.RFC3339),
		"end_at":   todayLater.Add(45 * time.Minute).Format(time.RFC3339),
		"status":   "scheduled",
	}, false)

	// Quick-add an open task directly via Desk Widget API
	addBody := strings.NewReader(`{"title":"核查补充协议违约金上限","priority":"high"}`)
	resp, err := http.Post(fmt.Sprintf("%s/app/%s/desk/api/desk/tasks", ts.URL, meta.AccessToken), "application/json", addBody)
	if err != nil {
		t.Fatalf("POST /desk/tasks: %v", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("expected 201 from POST /desk/tasks, got %d", resp.StatusCode)
	}
	var addOut struct {
		OK   bool           `json:"ok"`
		Item map[string]any `json:"item"`
	}
	_ = json.NewDecoder(resp.Body).Decode(&addOut)
	taskID := asString(addOut.Item["id"])
	if !addOut.OK || taskID == "" {
		t.Fatalf("unexpected task response: %+v", addOut)
	}

	// Verify /desk/overview excludes ev_past and orders: ev_today (bucket 0) -> quick task (bucket 1) -> ev_future (bucket 2)
	ovResp, err := http.Get(fmt.Sprintf("%s/app/%s/desk/api/desk/overview", ts.URL, meta.AccessToken))
	if err != nil {
		t.Fatalf("GET /desk/overview: %v", err)
	}
	defer ovResp.Body.Close()
	var ov struct {
		OK        bool           `json:"ok"`
		Counts    map[string]any `json:"counts"`
		DeskItems struct {
			Events []map[string]any `json:"events"`
		} `json:"desk_items"`
	}
	_ = json.NewDecoder(ovResp.Body).Decode(&ov)
	if len(ov.DeskItems.Events) != 3 {
		t.Fatalf("expected 3 active items (ev_past excluded), got %d: %+v", len(ov.DeskItems.Events), ov.DeskItems.Events)
	}
	if asString(ov.DeskItems.Events[0]["id"]) != "ev_today" ||
		asString(ov.DeskItems.Events[1]["id"]) != taskID ||
		asString(ov.DeskItems.Events[2]["id"]) != "ev_future" {
		t.Fatalf("unexpected desk schedule sort order: %+v", ov.DeskItems.Events)
	}

	// Complete the task from Desk Widget API and confirm open tasks count drops to 0
	patchReq, _ := http.NewRequest(http.MethodPatch,
		fmt.Sprintf("%s/app/%s/desk/api/desk/tasks/%s", ts.URL, meta.AccessToken, taskID),
		strings.NewReader(`{"completed":true}`))
	patchReq.Header.Set("Content-Type", "application/json")
	pResp, err := http.DefaultClient.Do(patchReq)
	if err != nil {
		t.Fatalf("PATCH /desk/tasks/%s: %v", taskID, err)
	}
	pResp.Body.Close()
	if pResp.StatusCode != http.StatusOK {
		t.Fatalf("expected 200 from PATCH /desk/tasks, got %d", pResp.StatusCode)
	}

	ovResp2, err := http.Get(fmt.Sprintf("%s/app/%s/desk/api/desk/overview", ts.URL, meta.AccessToken))
	if err != nil {
		t.Fatalf("GET /desk/overview after complete: %v", err)
	}
	defer ovResp2.Body.Close()
	var ov2 struct {
		Counts map[string]any `json:"counts"`
	}
	_ = json.NewDecoder(ovResp2.Body).Decode(&ov2)
	if int(asInt64(ov2.Counts["tasks"])) != 0 {
		t.Fatalf("expected counts.tasks == 0 after completion, got %v", ov2.Counts["tasks"])
	}
}
