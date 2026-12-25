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
