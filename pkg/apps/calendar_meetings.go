package apps

import (
	"archive/tar"
	"bytes"
	"compress/bzip2"
	"context"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"mime"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode"
)

// TranscriptSegment represents one recognized speech segment with audio timestamps.
type TranscriptSegment struct {
	Seq       int     `json:"seq"`
	StartSec  float64 `json:"start_sec"`
	EndSec    float64 `json:"end_sec"`
	Text      string  `json:"text"`
	CreatedMs int64   `json:"created_ms"`
}

// MeetingActionItem represents a structured to-do extracted by Lawrence from a meeting.
type MeetingActionItem struct {
	ID       string `json:"id"`
	Title    string `json:"title"`
	DueAt    string `json:"due_at,omitempty"`
	Priority string `json:"priority,omitempty"`
	Assignee string `json:"assignee,omitempty"`
	Added    bool   `json:"added,omitempty"`
}

// MeetingQAItem represents an interactive Q&A turn on a meeting's minutes & transcript.
type MeetingQAItem struct {
	ID          string   `json:"id"`
	Question    string   `json:"question"`
	Answer      string   `json:"answer,omitempty"`
	Status      string   `json:"status"` // "pending" | "done" | "error"
	Error       string   `json:"error,omitempty"`
	Citations   []string `json:"citations,omitempty"`
	DispatchID  string   `json:"dispatch_id,omitempty"`
	CreatedAtMs int64    `json:"created_at_ms"`
	UpdatedAtMs int64    `json:"updated_at_ms"`
}

type meetingStreamMeta struct {
	LastSeq            int     `json:"last_seq"`
	ChunksReceived     int     `json:"chunks_received"`
	BytesWritten       int64   `json:"bytes_written"`
	AudioFile          string  `json:"audio_file"`
	MimeType           string  `json:"mime_type"`
	TranscribedUpToSec float64 `json:"transcribed_up_to_sec"`
	TotalDurationSec   float64 `json:"total_duration_sec"`
	RecordingEnded     bool    `json:"recording_ended"`
	SummarizeRequested bool    `json:"summarize_requested"`
	SummarizeTriggered bool    `json:"summarize_triggered"`
}

// ASRStatus reports the readiness and on-demand installation progress of local SenseVoiceSmall INT8.
type ASRStatus struct {
	Ready       bool   `json:"ready"`
	Installing  bool   `json:"installing"`
	Stage       string `json:"stage"`
	ProgressPct int    `json:"progress_pct"`
	Model       string `json:"model"`
	FFmpegReady bool   `json:"ffmpeg_ready"`
	Error       string `json:"error,omitempty"`
}

// CalendarMeetingManager handles chunked meeting audio uploads, low-CPU single-worker
// incremental SenseVoiceSmall INT8 transcription, automatic post-meeting Lawrence minutes
// generation, and BM25-optimized in-page minutes Q&A.
type CalendarMeetingManager struct {
	homeDir  string
	store    *Store
	registry *Registry
	bridge   *SessionBridge
	lanBase  func() string

	fileMu sync.Mutex // guards per-meeting stream meta & disk append operations

	asrMu         sync.Mutex
	asrInstalling bool
	asrStage      string
	asrProgress   int
	asrErr        string

	queueMu    sync.Mutex
	queue      []string
	pendingSet map[string]bool
	queueWake  chan struct{}
	stopCh     chan struct{}
	stopOnce   sync.Once

	// CustomTranscribeFunc allows unit tests to stub speech recognition deterministically.
	CustomTranscribeFunc func(wavPath string) (string, error)
}

const (
	sherpaVersionTag   = "v2.0.4"
	senseVoiceArchive  = "https://github.com/k2-fsa/sherpa-onnx/releases/download/asr-models/sherpa-onnx-sense-voice-zh-en-ja-ko-yue-int8-2024-07-17.tar.bz2"
	sileroVADURL       = "https://github.com/k2-fsa/sherpa-onnx/releases/download/asr-models/silero_vad.onnx"
	asrWindowMaxSec    = 22.0
	asrThreadsPerChunk = 2
)

func NewCalendarMeetingManager(homeDir string, store *Store, registry *Registry, bridge *SessionBridge, lanBase func() string) *CalendarMeetingManager {
	m := &CalendarMeetingManager{
		homeDir:    homeDir,
		store:      store,
		registry:   registry,
		bridge:     bridge,
		lanBase:    lanBase,
		pendingSet: map[string]bool{},
		queueWake:  make(chan struct{}, 1),
		stopCh:     make(chan struct{}),
	}
	go m.workerLoop()
	return m
}

func (m *CalendarMeetingManager) Stop() {
	m.stopOnce.Do(func() {
		close(m.stopCh)
	})
}

func (m *CalendarMeetingManager) meetingDir(vaultKey, meetingID string) string {
	return filepath.Join(m.store.RootDir(), vaultKey, "apps", "calendar", "meetings", meetingID)
}

func validateMeetingID(id string) error {
	s := strings.TrimSpace(id)
	if s == "" || len(s) > 80 {
		return errors.New("invalid meeting id")
	}
	for _, r := range s {
		if !(unicode.IsLetter(r) || unicode.IsDigit(r) || r == '_' || r == '-') {
			return fmt.Errorf("invalid meeting id %q", id)
		}
	}
	return nil
}

// ── ASR Readiness & On-Demand Auto-Installer ──

func (m *CalendarMeetingManager) asrRootDir() string {
	return filepath.Join(m.homeDir, "asr")
}

func (m *CalendarMeetingManager) resolveASRPaths() (binPath, libDir, modelPath, tokensPath string, ok bool) {
	if m.CustomTranscribeFunc != nil {
		return "custom", "", "custom", "custom", true
	}
	root := m.asrRootDir()
	modelDir := filepath.Join(root, "models", "sense-voice-int8")
	modelPath = filepath.Join(modelDir, "model.int8.onnx")
	if _, err := os.Stat(modelPath); err != nil {
		alt := filepath.Join(modelDir, "model.onnx")
		if _, err2 := os.Stat(alt); err2 == nil {
			modelPath = alt
		} else {
			return "", "", "", "", false
		}
	}
	tokensPath = filepath.Join(modelDir, "tokens.txt")
	if _, err := os.Stat(tokensPath); err != nil {
		return "", "", "", "", false
	}

	localBin := filepath.Join(root, "runtime", "bin", "sherpa-onnx-offline")
	localLib := filepath.Join(root, "runtime", "lib")
	if st, err := os.Stat(localBin); err == nil && !st.IsDir() {
		return localBin, localLib, modelPath, tokensPath, true
	}
	if lp, err := exec.LookPath("sherpa-onnx-offline"); err == nil && lp != "" {
		return lp, "", modelPath, tokensPath, true
	}
	return "", "", "", "", false
}

func findFFmpegBinary() string {
	if lp, err := exec.LookPath("ffmpeg"); err == nil && lp != "" {
		return lp
	}
	for _, c := range []string{"/opt/homebrew/bin/ffmpeg", "/usr/local/bin/ffmpeg", "/usr/bin/ffmpeg"} {
		if st, err := os.Stat(c); err == nil && !st.IsDir() {
			return c
		}
	}
	return ""
}

func (m *CalendarMeetingManager) GetASRStatus() ASRStatus {
	_, _, _, _, ready := m.resolveASRPaths()
	ffReady := findFFmpegBinary() != ""
	m.asrMu.Lock()
	defer m.asrMu.Unlock()
	stage := m.asrStage
	pct := m.asrProgress
	if ready {
		stage = "ready"
		pct = 100
	} else if stage == "" {
		stage = "not_installed"
	}
	return ASRStatus{
		Ready:       ready && ffReady && !m.asrInstalling,
		Installing:  m.asrInstalling,
		Stage:       stage,
		ProgressPct: pct,
		Model:       "SenseVoiceSmall-INT8 (zh/en/yue/ja/ko)",
		FFmpegReady: ffReady,
		Error:       m.asrErr,
	}
}

func (m *CalendarMeetingManager) EnsureLocalASRAsync() {
	if _, _, _, _, ready := m.resolveASRPaths(); ready {
		return
	}
	m.asrMu.Lock()
	if m.asrInstalling {
		m.asrMu.Unlock()
		return
	}
	m.asrInstalling = true
	m.asrStage = "preparing"
	m.asrProgress = 2
	m.asrErr = ""
	m.asrMu.Unlock()

	go func() {
		err := m.installLocalASRSync()
		m.asrMu.Lock()
		m.asrInstalling = false
		if err != nil {
			m.asrErr = err.Error()
			m.asrStage = "error"
		} else {
			m.asrErr = ""
			m.asrStage = "ready"
			m.asrProgress = 100
		}
		m.asrMu.Unlock()
		if err == nil {
			m.wakeWorker()
		}
	}()
}

func (m *CalendarMeetingManager) setASRProgress(stage string, pct int) {
	m.asrMu.Lock()
	m.asrStage = stage
	m.asrProgress = pct
	m.asrMu.Unlock()
}

func sherpaRuntimeArchiveURL() (string, error) {
	base := fmt.Sprintf("https://github.com/k2-fsa/sherpa-onnx/releases/download/%s/", sherpaVersionTag)
	switch runtime.GOOS + "/" + runtime.GOARCH {
	case "darwin/arm64":
		return base + fmt.Sprintf("sherpa-onnx-%s-osx-arm64-shared-no-tts.tar.bz2", sherpaVersionTag), nil
	case "darwin/amd64":
		return base + fmt.Sprintf("sherpa-onnx-%s-osx-x64-shared-no-tts.tar.bz2", sherpaVersionTag), nil
	case "linux/amd64":
		return base + fmt.Sprintf("sherpa-onnx-%s-linux-x64-shared-no-tts.tar.bz2", sherpaVersionTag), nil
	case "linux/arm64":
		return base + fmt.Sprintf("sherpa-onnx-%s-linux-aarch64-shared-cpu.tar.bz2", sherpaVersionTag), nil
	default:
		return "", fmt.Errorf("unsupported OS/arch for prebuilt sherpa-onnx: %s/%s", runtime.GOOS, runtime.GOARCH)
	}
}

func (m *CalendarMeetingManager) installLocalASRSync() error {
	root := m.asrRootDir()
	runtimeDir := filepath.Join(root, "runtime")
	modelsDir := filepath.Join(root, "models")
	senseDir := filepath.Join(modelsDir, "sense-voice-int8")
	if err := os.MkdirAll(filepath.Join(runtimeDir, "bin"), 0o755); err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Join(runtimeDir, "lib"), 0o755); err != nil {
		return err
	}
	if err := os.MkdirAll(senseDir, 0o755); err != nil {
		return err
	}

	// 1. Download & extract compact sherpa-onnx runtime (~29-41 MB) if binary is missing
	binPath := filepath.Join(runtimeDir, "bin", "sherpa-onnx-offline")
	if _, err := os.Stat(binPath); err != nil {
		if lp, lookErr := exec.LookPath("sherpa-onnx-offline"); lookErr != nil || lp == "" {
			rtURL, err := sherpaRuntimeArchiveURL()
			if err != nil {
				return err
			}
			m.setASRProgress("downloading_runtime", 8)
			tmpArchive := filepath.Join(root, "runtime.tar.bz2.tmp")
			defer os.Remove(tmpArchive)
			if err := downloadWithProgress(rtURL, tmpArchive, func(pct int) {
				m.setASRProgress("downloading_runtime", 8+(pct*20)/100)
			}); err != nil {
				return fmt.Errorf("download sherpa-onnx runtime: %w", err)
			}
			m.setASRProgress("extracting_runtime", 30)
			if err := extractTarBz2Filtered(tmpArchive, func(relPath string) (dstPath string, keep bool) {
				parts := strings.Split(filepath.ToSlash(strings.Trim(relPath, "/")), "/")
				if len(parts) < 3 {
					return "", false
				}
				subDir := parts[1]
				baseName := parts[len(parts)-1]
				if subDir == "bin" {
					if baseName == "sherpa-onnx-offline" || baseName == "sherpa-onnx-vad-with-offline-asr" {
						return filepath.Join(runtimeDir, "bin", baseName), true
					}
					return "", false
				}
				if subDir == "lib" {
					return filepath.Join(runtimeDir, "lib", baseName), true
				}
				return "", false
			}); err != nil {
				return fmt.Errorf("extract sherpa-onnx runtime: %w", err)
			}
			_ = os.Chmod(binPath, 0o755)
		}
	}

	// 2. Download & extract SenseVoiceSmall INT8 model (~158 MB) if missing
	modelFile := filepath.Join(senseDir, "model.int8.onnx")
	tokensFile := filepath.Join(senseDir, "tokens.txt")
	if _, err := os.Stat(modelFile); err != nil {
		m.setASRProgress("downloading_model", 35)
		tmpModel := filepath.Join(root, "sense-voice-int8.tar.bz2.tmp")
		defer os.Remove(tmpModel)
		if err := downloadWithProgress(senseVoiceArchive, tmpModel, func(pct int) {
			m.setASRProgress("downloading_model", 35+(pct*55)/100)
		}); err != nil {
			return fmt.Errorf("download SenseVoiceSmall INT8 model: %w", err)
		}
		m.setASRProgress("extracting_model", 92)
		if err := extractTarBz2Filtered(tmpModel, func(relPath string) (string, bool) {
			base := filepath.Base(relPath)
			if base == "model.int8.onnx" || base == "model.onnx" || base == "tokens.txt" {
				return filepath.Join(senseDir, base), true
			}
			return "", false
		}); err != nil {
			return fmt.Errorf("extract SenseVoiceSmall model: %w", err)
		}
	}
	if _, err := os.Stat(tokensFile); err != nil {
		return errors.New("SenseVoiceSmall tokens.txt missing after extraction")
	}

	// 3. Download lightweight Silero VAD model (~0.6 MB) best-effort
	vadFile := filepath.Join(modelsDir, "silero_vad.onnx")
	if _, err := os.Stat(vadFile); err != nil {
		m.setASRProgress("downloading_vad", 97)
		_ = downloadWithProgress(sileroVADURL, vadFile, nil)
	}
	return nil
}

func downloadWithProgress(rawURL, dstPath string, onPct func(int)) error {
	urls := []string{rawURL}
	if mirror := strings.TrimRight(strings.TrimSpace(os.Getenv("LANOFFICE_GH_PROXY")), "/"); mirror != "" && strings.HasPrefix(rawURL, "https://github.com/") {
		urls = append([]string{mirror + "/" + rawURL}, urls...)
	}

	var lastErr error
	for _, u := range urls {
		client := &http.Client{Timeout: 20 * time.Minute}
		resp, err := client.Get(u)
		if err != nil {
			lastErr = err
			continue
		}
		if resp.StatusCode != http.StatusOK {
			_ = resp.Body.Close()
			lastErr = fmt.Errorf("HTTP %d from %s", resp.StatusCode, u)
			continue
		}
		if err := os.MkdirAll(filepath.Dir(dstPath), 0o755); err != nil {
			_ = resp.Body.Close()
			return err
		}
		tmp := dstPath + ".part"
		f, err := os.OpenFile(tmp, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o644)
		if err != nil {
			_ = resp.Body.Close()
			return err
		}
		total := resp.ContentLength
		var written int64
		buf := make([]byte, 128<<10)
		lastReported := -1
		var copyErr error
		for {
			n, rErr := resp.Body.Read(buf)
			if n > 0 {
				if _, wErr := f.Write(buf[:n]); wErr != nil {
					copyErr = wErr
					break
				}
				written += int64(n)
				if total > 0 && onPct != nil {
					pct := int((written * 100) / total)
					if pct > 100 {
						pct = 100
					}
					if pct != lastReported {
						lastReported = pct
						onPct(pct)
					}
				}
			}
			if rErr == io.EOF {
				break
			}
			if rErr != nil {
				copyErr = rErr
				break
			}
		}
		_ = f.Close()
		_ = resp.Body.Close()
		if copyErr != nil {
			_ = os.Remove(tmp)
			lastErr = copyErr
			continue
		}
		if err := os.Rename(tmp, dstPath); err != nil {
			_ = os.Remove(tmp)
			return err
		}
		return nil
	}
	return lastErr
}

func extractTarBz2Filtered(archivePath string, mapper func(relPath string) (dstPath string, keep bool)) error {
	f, err := os.Open(archivePath)
	if err != nil {
		return err
	}
	defer f.Close()

	tr := tar.NewReader(bzip2.NewReader(f))
	for {
		hdr, err := tr.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			return err
		}
		if hdr.Typeflag != tar.TypeReg && hdr.Typeflag != tar.TypeSymlink {
			continue
		}
		dst, keep := mapper(hdr.Name)
		if !keep || dst == "" {
			continue
		}
		if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
			return err
		}
		if hdr.Typeflag == tar.TypeSymlink {
			_ = os.Remove(dst)
			_ = os.Symlink(filepath.Base(hdr.Linkname), dst)
			continue
		}
		mode := os.FileMode(hdr.Mode) & 0o777
		if mode == 0 {
			mode = 0o644
		}
		tmpDst := dst + ".extract.tmp"
		out, err := os.OpenFile(tmpDst, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, mode)
		if err != nil {
			return err
		}
		if _, err := io.Copy(out, tr); err != nil {
			_ = out.Close()
			_ = os.Remove(tmpDst)
			return err
		}
		_ = out.Close()
		if err := os.Rename(tmpDst, dst); err != nil {
			_ = os.Remove(tmpDst)
			return err
		}
	}
	return nil
}

// ── HTTP API Handler for /app/<token>/calendar/api/meetings/... ──

func (m *CalendarMeetingManager) ServeHTTP(w http.ResponseWriter, r *http.Request, meta VaultMeta, segs []string) {
	vk := meta.VaultKey

	// GET or POST /meetings
	if len(segs) == 0 {
		switch r.Method {
		case http.MethodGet:
			items, err := m.store.ListCollection(vk, "calendar", "meetings")
			if err != nil {
				writeJSON(w, http.StatusBadRequest, map[string]any{"error": err.Error()})
				return
			}
			sort.SliceStable(items, func(i, j int) bool {
				return asInt64(items[i]["created_at_ms"]) > asInt64(items[j]["created_at_ms"])
			})
			writeJSON(w, http.StatusOK, map[string]any{
				"ok":       true,
				"meetings": items,
				"asr":      m.GetASRStatus(),
			})
			return

		case http.MethodPost:
			var req struct {
				ID           string `json:"id"`
				Title        string `json:"title"`
				EventID      string `json:"event_id"`
				Participants string `json:"participants"`
				Location     string `json:"location"`
				MimeType     string `json:"mime_type"`
				Mode         string `json:"mode"` // "recording" | "upload"
			}
			if err := decodeJSON(r, &req); err != nil && err != io.EOF {
				writeJSON(w, http.StatusBadRequest, map[string]any{"error": err.Error()})
				return
			}
			now := time.Now()
			mtgID := strings.TrimSpace(req.ID)
			if mtgID == "" {
				mtgID = "mtg_" + randomTokenHex(6)
			}
			if err := validateMeetingID(mtgID); err != nil {
				writeJSON(w, http.StatusBadRequest, map[string]any{"error": err.Error()})
				return
			}
			title := strings.TrimSpace(req.Title)
			if title == "" {
				title = fmt.Sprintf("会议记录 %s", now.Format("01-02 15:04"))
			}
			status := "recording"
			if req.Mode == "upload" {
				status = "uploading"
			}
			item := map[string]any{
				"id":              mtgID,
				"title":           title,
				"event_id":        strings.TrimSpace(req.EventID),
				"participants":    strings.TrimSpace(req.Participants),
				"location":        strings.TrimSpace(req.Location),
				"status":          status,
				"started_at":      now.Format(time.RFC3339),
				"duration_sec":    0,
				"transcribed_sec": 0,
				"segment_count":   0,
				"chunks_received": 0,
				"bytes_recorded":  0,
				"minutes_md":      "",
				"action_items":    []MeetingActionItem{},
				"qa_count":        0,
				"created_at_ms":   now.UnixMilli(),
				"updated_at_ms":   now.UnixMilli(),
			}
			dir := m.meetingDir(vk, mtgID)
			if err := os.MkdirAll(dir, 0o700); err != nil {
				writeJSON(w, http.StatusInternalServerError, map[string]any{"error": err.Error()})
				return
			}
			ext := audioExtForMime(req.MimeType, "")
			sMeta := meetingStreamMeta{
				LastSeq:   -1,
				AudioFile: "recording" + ext,
				MimeType:  req.MimeType,
			}
			_ = m.saveStreamMeta(vk, mtgID, sMeta)

			saved, err := m.store.UpsertCollectionItem(vk, "calendar", "meetings", item, true)
			if err != nil {
				writeJSON(w, http.StatusInternalServerError, map[string]any{"error": err.Error()})
				return
			}
			// Warm/install local SenseVoiceSmall INT8 automatically on first meeting creation
			m.EnsureLocalASRAsync()

			writeJSON(w, http.StatusCreated, map[string]any{
				"ok":      true,
				"meeting": saved,
				"asr":     m.GetASRStatus(),
			})
			return
		}
		writeJSON(w, http.StatusMethodNotAllowed, map[string]any{"error": "GET or POST required"})
		return
	}

	// /meetings/asr-status and /meetings/asr-prepare
	if segs[0] == "asr-status" && r.Method == http.MethodGet {
		writeJSON(w, http.StatusOK, map[string]any{"ok": true, "asr": m.GetASRStatus()})
		return
	}
	if segs[0] == "asr-prepare" && r.Method == http.MethodPost {
		m.EnsureLocalASRAsync()
		writeJSON(w, http.StatusAccepted, map[string]any{"ok": true, "asr": m.GetASRStatus()})
		return
	}

	mtgID := strings.TrimSpace(segs[0])
	if err := validateMeetingID(mtgID); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": err.Error()})
		return
	}

	// /meetings/<id>
	if len(segs) == 1 {
		switch r.Method {
		case http.MethodGet:
			detail, err := m.GetMeetingDetail(vk, mtgID)
			if err != nil {
				writeJSON(w, http.StatusNotFound, map[string]any{"error": err.Error()})
				return
			}
			detail["ok"] = true
			detail["asr"] = m.GetASRStatus()
			writeJSON(w, http.StatusOK, detail)
			return

		case http.MethodPatch, http.MethodPut:
			var patch map[string]any
			if err := decodeJSON(r, &patch); err != nil {
				writeJSON(w, http.StatusBadRequest, map[string]any{"error": err.Error()})
				return
			}
			saved, err := m.store.PatchCollectionItem(vk, "calendar", "meetings", mtgID, patch)
			if err != nil {
				writeJSON(w, http.StatusNotFound, map[string]any{"error": err.Error()})
				return
			}
			writeJSON(w, http.StatusOK, map[string]any{"ok": true, "meeting": saved})
			return

		case http.MethodDelete:
			_ = m.store.RemoveCollectionItem(vk, "calendar", "meetings", mtgID)
			_ = os.RemoveAll(m.meetingDir(vk, mtgID))
			writeJSON(w, http.StatusOK, map[string]any{"ok": true, "deleted": mtgID})
			return
		}
		writeJSON(w, http.StatusMethodNotAllowed, map[string]any{"error": "method not allowed"})
		return
	}

	sub := segs[1]
	switch sub {
	case "chunk":
		if r.Method != http.MethodPost {
			writeJSON(w, http.StatusMethodNotAllowed, map[string]any{"error": "POST required"})
			return
		}
		m.handleChunkUpload(w, r, vk, mtgID)
		return

	case "upload":
		if r.Method != http.MethodPost {
			writeJSON(w, http.StatusMethodNotAllowed, map[string]any{"error": "POST required"})
			return
		}
		m.handleFileUpload(w, r, vk, mtgID)
		return

	case "finish":
		if r.Method != http.MethodPost {
			writeJSON(w, http.StatusMethodNotAllowed, map[string]any{"error": "POST required"})
			return
		}
		m.handleFinishMeeting(w, r, meta, mtgID)
		return

	case "audio":
		if r.Method != http.MethodGet && r.Method != http.MethodHead {
			writeJSON(w, http.StatusMethodNotAllowed, map[string]any{"error": "GET required"})
			return
		}
		m.handleServeAudio(w, r, vk, mtgID)
		return

	case "qa":
		if len(segs) == 2 && r.Method == http.MethodGet {
			writeJSON(w, http.StatusOK, map[string]any{"ok": true, "qa": m.loadQA(vk, mtgID)})
			return
		}
		if len(segs) == 2 && r.Method == http.MethodPost {
			m.handleAskQuestion(w, r, meta, mtgID)
			return
		}
		if len(segs) == 4 && segs[3] == "reply" && r.Method == http.MethodPost {
			m.handleSaveQAReply(w, r, vk, mtgID, segs[2])
			return
		}
	}

	writeJSON(w, http.StatusNotFound, map[string]any{"error": "unknown meeting endpoint"})
}

func (m *CalendarMeetingManager) GetMeetingDetail(vaultKey, meetingID string) (map[string]any, error) {
	items, err := m.store.ListCollection(vaultKey, "calendar", "meetings")
	if err != nil {
		return nil, err
	}
	var found map[string]any
	for _, it := range items {
		if asString(it["id"]) == meetingID {
			found = it
			break
		}
	}
	if found == nil {
		return nil, fmt.Errorf("meeting %q not found", meetingID)
	}
	segs := m.loadSegments(vaultKey, meetingID)
	qa := m.loadQA(vaultKey, meetingID)
	mdBytes, _ := os.ReadFile(filepath.Join(m.meetingDir(vaultKey, meetingID), "transcript.md"))
	sMeta := m.loadStreamMeta(vaultKey, meetingID)
	hasAudio := false
	if sMeta.AudioFile != "" {
		if st, err := os.Stat(filepath.Join(m.meetingDir(vaultKey, meetingID), sMeta.AudioFile)); err == nil && st.Size() > 0 {
			hasAudio = true
		}
	}
	return map[string]any{
		"meeting":       found,
		"segments":      segs,
		"transcript_md": string(mdBytes),
		"qa":            qa,
		"has_audio":     hasAudio,
	}, nil
}

func (m *CalendarMeetingManager) handleChunkUpload(w http.ResponseWriter, r *http.Request, vaultKey, meetingID string) {
	seq, err := strconv.Atoi(strings.TrimSpace(r.URL.Query().Get("seq")))
	if err != nil || seq < 0 {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": "valid non-negative ?seq= query param required"})
		return
	}
	isFinal := r.URL.Query().Get("final") == "1" || r.URL.Query().Get("final") == "true"
	mimeType := strings.TrimSpace(r.URL.Query().Get("mime"))
	if mimeType == "" {
		mimeType = strings.TrimSpace(r.Header.Get("Content-Type"))
	}
	durEst, _ := strconv.ParseFloat(strings.TrimSpace(r.URL.Query().Get("duration_sec")), 64)

	chunkBytes, err := io.ReadAll(io.LimitReader(r.Body, 32<<20))
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": err.Error()})
		return
	}

	m.fileMu.Lock()
	dir := m.meetingDir(vaultKey, meetingID)
	_ = os.MkdirAll(dir, 0o700)
	sMeta := m.loadStreamMeta(vaultKey, meetingID)
	if seq <= sMeta.LastSeq && !isFinal {
		m.fileMu.Unlock()
		writeJSON(w, http.StatusOK, map[string]any{
			"ok":              true,
			"dedup":           true,
			"seq":             seq,
			"chunks_received": sMeta.ChunksReceived,
			"bytes_written":   sMeta.BytesWritten,
		})
		return
	}

	if sMeta.AudioFile == "" || (sMeta.BytesWritten == 0 && mimeType != "") {
		ext := audioExtForMime(mimeType, "")
		sMeta.AudioFile = "recording" + ext
		sMeta.MimeType = mimeType
	}
	audioPath := filepath.Join(dir, sMeta.AudioFile)
	if len(chunkBytes) > 0 && seq > sMeta.LastSeq {
		f, openErr := os.OpenFile(audioPath, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
		if openErr != nil {
			m.fileMu.Unlock()
			writeJSON(w, http.StatusInternalServerError, map[string]any{"error": openErr.Error()})
			return
		}
		n, wErr := f.Write(chunkBytes)
		_ = f.Close()
		if wErr != nil {
			m.fileMu.Unlock()
			writeJSON(w, http.StatusInternalServerError, map[string]any{"error": wErr.Error()})
			return
		}
		sMeta.LastSeq = seq
		sMeta.ChunksReceived++
		sMeta.BytesWritten += int64(n)
	}
	if durEst > sMeta.TotalDurationSec {
		sMeta.TotalDurationSec = durEst
	}
	if isFinal {
		sMeta.RecordingEnded = true
		sMeta.SummarizeRequested = true
	}
	_ = m.saveStreamMeta(vaultKey, meetingID, sMeta)
	m.fileMu.Unlock()

	patch := map[string]any{
		"chunks_received": sMeta.ChunksReceived,
		"bytes_recorded":  sMeta.BytesWritten,
	}
	if sMeta.TotalDurationSec > 0 {
		patch["duration_sec"] = math.Round(sMeta.TotalDurationSec*10) / 10
	}
	if isFinal {
		patch["status"] = "transcribing"
		patch["ended_at"] = time.Now().Format(time.RFC3339)
	}
	_, _ = m.store.PatchCollectionItem(vaultKey, "calendar", "meetings", meetingID, patch)

	m.EnsureLocalASRAsync()
	m.enqueueMeeting(vaultKey, meetingID)

	writeJSON(w, http.StatusOK, map[string]any{
		"ok":              true,
		"seq":             seq,
		"chunks_received": sMeta.ChunksReceived,
		"bytes_written":   sMeta.BytesWritten,
	})
}

func (m *CalendarMeetingManager) handleFileUpload(w http.ResponseWriter, r *http.Request, vaultKey, meetingID string) {
	dir := m.meetingDir(vaultKey, meetingID)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]any{"error": err.Error()})
		return
	}

	ct := r.Header.Get("Content-Type")
	var src io.Reader
	var fileName, mimeType string

	if strings.HasPrefix(strings.ToLower(ct), "multipart/form-data") {
		if err := r.ParseMultipartForm(32 << 20); err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]any{"error": "parse multipart: " + err.Error()})
			return
		}
		file, hdr, err := r.FormFile("audio")
		if err != nil {
			file, hdr, err = r.FormFile("file")
		}
		if err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]any{"error": "missing 'audio' or 'file' multipart field"})
			return
		}
		defer file.Close()
		src = io.LimitReader(file, 256<<20)
		fileName = hdr.Filename
		mimeType = hdr.Header.Get("Content-Type")
	} else {
		src = io.LimitReader(r.Body, 256<<20)
		fileName = r.URL.Query().Get("filename")
		mimeType = ct
	}

	ext := audioExtForMime(mimeType, fileName)
	dstName := "recording" + ext
	dstPath := filepath.Join(dir, dstName)
	out, err := os.OpenFile(dstPath, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o600)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]any{"error": err.Error()})
		return
	}
	written, copyErr := io.Copy(out, src)
	_ = out.Close()
	if copyErr != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]any{"error": copyErr.Error()})
		return
	}

	m.fileMu.Lock()
	sMeta := meetingStreamMeta{
		LastSeq:            1,
		ChunksReceived:     1,
		BytesWritten:       written,
		AudioFile:          dstName,
		MimeType:           mimeType,
		TranscribedUpToSec: 0,
		RecordingEnded:     true,
		SummarizeRequested: true,
	}
	_ = m.saveStreamMeta(vaultKey, meetingID, sMeta)
	m.fileMu.Unlock()

	nowISO := time.Now().Format(time.RFC3339)
	saved, _ := m.store.PatchCollectionItem(vaultKey, "calendar", "meetings", meetingID, map[string]any{
		"status":          "transcribing",
		"chunks_received": 1,
		"bytes_recorded":  written,
		"ended_at":        nowISO,
	})

	m.EnsureLocalASRAsync()
	m.enqueueMeeting(vaultKey, meetingID)

	writeJSON(w, http.StatusOK, map[string]any{
		"ok":            true,
		"bytes_written": written,
		"meeting":       saved,
	})
}

func (m *CalendarMeetingManager) handleFinishMeeting(w http.ResponseWriter, r *http.Request, meta VaultMeta, meetingID string) {
	vk := meta.VaultKey
	regen := r.URL.Query().Get("regenerate") == "1" || r.URL.Query().Get("regenerate") == "true"

	m.fileMu.Lock()
	sMeta := m.loadStreamMeta(vk, meetingID)
	sMeta.RecordingEnded = true
	sMeta.SummarizeRequested = true
	if regen {
		sMeta.SummarizeTriggered = false
	}
	_ = m.saveStreamMeta(vk, meetingID, sMeta)
	m.fileMu.Unlock()

	patch := map[string]any{
		"status": "transcribing",
	}
	if !regen {
		patch["ended_at"] = time.Now().Format(time.RFC3339)
	}
	saved, err := m.store.PatchCollectionItem(vk, "calendar", "meetings", meetingID, patch)
	if err != nil {
		writeJSON(w, http.StatusNotFound, map[string]any{"error": err.Error()})
		return
	}

	m.EnsureLocalASRAsync()
	m.enqueueMeeting(vk, meetingID)

	writeJSON(w, http.StatusAccepted, map[string]any{
		"ok":      true,
		"meeting": saved,
	})
}

func (m *CalendarMeetingManager) handleServeAudio(w http.ResponseWriter, r *http.Request, vaultKey, meetingID string) {
	sMeta := m.loadStreamMeta(vaultKey, meetingID)
	if sMeta.AudioFile == "" {
		http.NotFound(w, r)
		return
	}
	p := filepath.Join(m.meetingDir(vaultKey, meetingID), sMeta.AudioFile)
	f, err := os.Open(p)
	if err != nil {
		http.NotFound(w, r)
		return
	}
	defer f.Close()
	st, err := f.Stat()
	if err != nil {
		http.NotFound(w, r)
		return
	}
	if ct := mime.TypeByExtension(filepath.Ext(sMeta.AudioFile)); ct != "" {
		w.Header().Set("Content-Type", ct)
	} else if sMeta.MimeType != "" {
		w.Header().Set("Content-Type", sMeta.MimeType)
	}
	http.ServeContent(w, r, sMeta.AudioFile, st.ModTime(), f)
}

// ── Single-Worker Throttled Incremental ASR Loop ──

func (m *CalendarMeetingManager) enqueueMeeting(vaultKey, meetingID string) {
	key := vaultKey + "/" + meetingID
	m.queueMu.Lock()
	if !m.pendingSet[key] {
		m.pendingSet[key] = true
		m.queue = append(m.queue, key)
	}
	m.queueMu.Unlock()
	m.wakeWorker()
}

func (m *CalendarMeetingManager) wakeWorker() {
	select {
	case m.queueWake <- struct{}{}:
	default:
	}
}

func (m *CalendarMeetingManager) workerLoop() {
	retryTick := time.NewTicker(4 * time.Second)
	defer retryTick.Stop()

	for {
		key := m.popQueue()
		if key != "" {
			parts := strings.SplitN(key, "/", 2)
			if len(parts) == 2 {
				m.processMeetingAudio(parts[0], parts[1])
			}
			continue
		}

		select {
		case <-m.stopCh:
			return
		case <-m.queueWake:
		case <-retryTick.C:
		}
	}
}

func (m *CalendarMeetingManager) popQueue() string {
	m.queueMu.Lock()
	defer m.queueMu.Unlock()
	if len(m.queue) == 0 {
		return ""
	}
	key := m.queue[0]
	m.queue = m.queue[1:]
	delete(m.pendingSet, key)
	return key
}

func (m *CalendarMeetingManager) processMeetingAudio(vaultKey, meetingID string) {
	m.fileMu.Lock()
	sMeta := m.loadStreamMeta(vaultKey, meetingID)
	m.fileMu.Unlock()

	dir := m.meetingDir(vaultKey, meetingID)
	audioPath := filepath.Join(dir, sMeta.AudioFile)
	st, err := os.Stat(audioPath)
	if err != nil || st.Size() == 0 {
		if sMeta.RecordingEnded && sMeta.SummarizeRequested && !sMeta.SummarizeTriggered {
			m.triggerAutoMinutes(vaultKey, meetingID)
		}
		return
	}

	_, _, _, _, asrReady := m.resolveASRPaths()
	ffmpegBin := findFFmpegBinary()
	if !asrReady || ffmpegBin == "" {
		asrSt := m.GetASRStatus()
		if asrSt.Installing {
			// Re-enqueue cleanly while on-demand model download finishes
			time.AfterFunc(2500*time.Millisecond, func() {
				m.enqueueMeeting(vaultKey, meetingID)
			})
			return
		}
		if sMeta.RecordingEnded {
			errMsg := asrSt.Error
			if !asrSt.FFmpegReady {
				errMsg = "主机未检测到 ffmpeg，无法解码音频。"
			} else if errMsg == "" {
				errMsg = "本地语音模型尚未就绪。"
			}
			_, _ = m.store.PatchCollectionItem(vaultKey, "calendar", "meetings", meetingID, map[string]any{
				"status":    "error",
				"asr_error": errMsg,
			})
		}
		return
	}

	// Process newly arrived audio in bounded ~22-second slices so memory stays tiny
	// and live SSE transcript paragraphs stream progressively even for large uploaded files.
	for {
		select {
		case <-m.stopCh:
			return
		default:
		}

		m.fileMu.Lock()
		sMeta = m.loadStreamMeta(vaultKey, meetingID)
		offsetSec := sMeta.TranscribedUpToSec
		isEnded := sMeta.RecordingEnded
		m.fileMu.Unlock()

		sliceWav, pcmSamples, err := decodeAudioWindow16kMono(ffmpegBin, audioPath, offsetSec, asrWindowMaxSec)
		if err != nil || len(pcmSamples) < 1600 { // < 0.10s of new audio
			if sliceWav != "" {
				_ = os.Remove(sliceWav)
			}
			break
		}

		rawDurSec := float64(len(pcmSamples)) / 16000.0
		// Wait for at least ~3s of buffered speech while live-recording unless meeting has ended
		if !isEnded && rawDurSec < 3.0 {
			_ = os.Remove(sliceWav)
			break
		}

		// Snap cut boundary to the quietest natural speech pause near the end of the window
		// so words spanning 10s/22s chunk boundaries are never chopped in half!
		useSamples := len(pcmSamples)
		hitWindowCap := rawDurSec >= asrWindowMaxSec-0.25
		if !isEnded || hitWindowCap {
			useSamples = findNaturalPauseCutSample(pcmSamples)
			if useSamples < len(pcmSamples) {
				_ = rewriteWAVSampleLength(sliceWav, pcmSamples[:useSamples])
			}
		}
		usedDurSec := float64(useSamples) / 16000.0

		// Ultra-fast pure-Go RMS silence gate (< 0.2 ms): skip spawning ASR on silent slices
		text := ""
		if hasActiveSpeech16k(pcmSamples[:useSamples]) {
			recognized, recErr := m.transcribeWAV16k(sliceWav)
			if recErr != nil {
				_ = os.Remove(sliceWav)
				_, _ = m.store.PatchCollectionItem(vaultKey, "calendar", "meetings", meetingID, map[string]any{
					"asr_error": recErr.Error(),
				})
				return
			}
			text = cleanSenseVoiceText(recognized)
		}
		_ = os.Remove(sliceWav)

		newOffset := offsetSec + usedDurSec
		segs := m.loadSegments(vaultKey, meetingID)
		if text != "" {
			seg := TranscriptSegment{
				Seq:       len(segs) + 1,
				StartSec:  math.Round(offsetSec*10) / 10,
				EndSec:    math.Round(newOffset*10) / 10,
				Text:      text,
				CreatedMs: time.Now().UnixMilli(),
			}
			segs = append(segs, seg)
			m.saveSegmentsAndMarkdown(vaultKey, meetingID, segs)
		}

		m.fileMu.Lock()
		sMeta = m.loadStreamMeta(vaultKey, meetingID)
		if newOffset > sMeta.TranscribedUpToSec {
			sMeta.TranscribedUpToSec = newOffset
		}
		if newOffset > sMeta.TotalDurationSec {
			sMeta.TotalDurationSec = newOffset
		}
		_ = m.saveStreamMeta(vaultKey, meetingID, sMeta)
		m.fileMu.Unlock()

		patch := map[string]any{
			"transcribed_sec": math.Round(newOffset*10) / 10,
			"duration_sec":    math.Round(sMeta.TotalDurationSec*10) / 10,
			"segment_count":   len(segs),
		}
		if text != "" {
			patch["latest_segment"] = text
		}
		_, _ = m.store.PatchCollectionItem(vaultKey, "calendar", "meetings", meetingID, patch)
		m.store.Broadcast(vaultKey, "calendar", map[string]any{
			"type":            "meeting_transcript_updated",
			"app_id":          "calendar",
			"meeting_id":      meetingID,
			"transcribed_sec": math.Round(newOffset*10) / 10,
			"segment_count":   len(segs),
			"latest_text":     text,
		})

		if !hitWindowCap {
			break
		}
	}

	// Re-check if meeting recording ended and auto-minutes should now trigger
	m.fileMu.Lock()
	sMeta = m.loadStreamMeta(vaultKey, meetingID)
	shouldSummarize := sMeta.RecordingEnded && sMeta.SummarizeRequested && !sMeta.SummarizeTriggered
	if shouldSummarize {
		sMeta.SummarizeTriggered = true
		_ = m.saveStreamMeta(vaultKey, meetingID, sMeta)
	}
	m.fileMu.Unlock()

	if shouldSummarize {
		m.triggerAutoMinutes(vaultKey, meetingID)
	}
}

func decodeAudioWindow16kMono(ffmpegBin, inputPath string, startSec, maxDurSec float64) (wavPath string, samples []int16, err error) {
	tmp, err := os.CreateTemp("", "lanoffice-asr-*.wav")
	if err != nil {
		return "", nil, err
	}
	wavPath = tmp.Name()
	_ = tmp.Close()

	ctx, cancel := context.WithTimeout(context.Background(), 45*time.Second)
	defer cancel()

	args := []string{
		"-v", "error",
		"-nostdin",
		"-y",
		"-ss", fmt.Sprintf("%.3f", startSec),
		"-t", fmt.Sprintf("%.3f", maxDurSec),
		"-i", inputPath,
		"-vn",
		"-ar", "16000",
		"-ac", "1",
		"-c:a", "pcm_s16le",
		"-f", "wav",
		wavPath,
	}
	cmd := exec.CommandContext(ctx, ffmpegBin, args...)
	if out, runErr := cmd.CombinedOutput(); runErr != nil {
		_ = os.Remove(wavPath)
		return "", nil, fmt.Errorf("ffmpeg decode: %w (%s)", runErr, strings.TrimSpace(string(out)))
	}

	raw, err := os.ReadFile(wavPath)
	if err != nil {
		_ = os.Remove(wavPath)
		return "", nil, err
	}
	pcmOffset := findWAVDataChunkOffset(raw)
	if pcmOffset < 0 || pcmOffset >= len(raw) {
		_ = os.Remove(wavPath)
		return "", nil, errors.New("no PCM data chunk in decoded WAV")
	}
	pcm := raw[pcmOffset:]
	nSamples := len(pcm) / 2
	samples = make([]int16, nSamples)
	for i := 0; i < nSamples; i++ {
		samples[i] = int16(binary.LittleEndian.Uint16(pcm[i*2 : i*2+2]))
	}
	return wavPath, samples, nil
}

func findWAVDataChunkOffset(wav []byte) int {
	if len(wav) < 44 || string(wav[0:4]) != "RIFF" || string(wav[8:12]) != "WAVE" {
		return -1
	}
	pos := 12
	for pos+8 <= len(wav) {
		chunkID := string(wav[pos : pos+4])
		chunkSize := int(binary.LittleEndian.Uint32(wav[pos+4 : pos+8]))
		if chunkID == "data" {
			return pos + 8
		}
		pos += 8 + chunkSize
		if chunkSize%2 == 1 {
			pos++
		}
	}
	return 44
}

// findNaturalPauseCutSample inspects the trailing 2.4s of a speech slice (>= 6.5s) and returns
// the quietest 40ms valley so words across chunk boundaries remain whole.
func findNaturalPauseCutSample(samples []int16) int {
	n := len(samples)
	if n < 16000*6 {
		return n
	}
	const frameSamples = 640 // 40ms at 16 kHz
	tailFrames := 60         // 2.4s lookback
	endFrame := n / frameSamples
	startFrame := endFrame - tailFrames
	if startFrame < (16000*4)/frameSamples {
		startFrame = (16000 * 4) / frameSamples
	}
	// Check if the very last 120ms is already quiet; if so, keep the full slice!
	lastRMS := frameRMS(samples[n-frameSamples*3 : n])
	if lastRMS < 240 {
		return n
	}
	bestFrame := endFrame
	bestRMS := math.MaxFloat64
	for f := startFrame; f < endFrame; f++ {
		rms := frameRMS(samples[f*frameSamples : (f+1)*frameSamples])
		if rms <= bestRMS {
			bestRMS = rms
			bestFrame = f
		}
	}
	if bestRMS < lastRMS*0.55 && bestFrame*frameSamples >= 16000*4 {
		return bestFrame*frameSamples + frameSamples/2
	}
	return n
}

func frameRMS(s []int16) float64 {
	if len(s) == 0 {
		return 0
	}
	var sum float64
	for _, v := range s {
		fv := float64(v)
		sum += fv * fv
	}
	return math.Sqrt(sum / float64(len(s)))
}

func hasActiveSpeech16k(samples []int16) bool {
	const frame = 320 // 20ms at 16kHz
	active := 0
	for off := 0; off+frame <= len(samples); off += frame {
		if frameRMS(samples[off:off+frame]) > 185 {
			active++
			if active >= 6 { // >= 120ms of audible voice energy
				return true
			}
		}
	}
	return false
}

func rewriteWAVSampleLength(wavPath string, samples []int16) error {
	dataBytes := len(samples) * 2
	buf := make([]byte, 44+dataBytes)
	copy(buf[0:4], "RIFF")
	binary.LittleEndian.PutUint32(buf[4:8], uint32(36+dataBytes))
	copy(buf[8:12], "WAVE")
	copy(buf[12:16], "fmt ")
	binary.LittleEndian.PutUint32(buf[16:20], 16)
	binary.LittleEndian.PutUint16(buf[20:22], 1)     // PCM
	binary.LittleEndian.PutUint16(buf[22:24], 1)     // Mono
	binary.LittleEndian.PutUint32(buf[24:28], 16000) // 16 kHz
	binary.LittleEndian.PutUint32(buf[28:32], 32000) // ByteRate
	binary.LittleEndian.PutUint16(buf[32:34], 2)     // BlockAlign
	binary.LittleEndian.PutUint16(buf[34:36], 16)    // BitsPerSample
	copy(buf[36:40], "data")
	binary.LittleEndian.PutUint32(buf[40:44], uint32(dataBytes))
	for i, v := range samples {
		binary.LittleEndian.PutUint16(buf[44+i*2:44+i*2+2], uint16(v))
	}
	return os.WriteFile(wavPath, buf, 0o600)
}

func (m *CalendarMeetingManager) transcribeWAV16k(wavPath string) (string, error) {
	if m.CustomTranscribeFunc != nil {
		return m.CustomTranscribeFunc(wavPath)
	}
	binPath, libDir, modelPath, tokensPath, ok := m.resolveASRPaths()
	if !ok {
		return "", errors.New("local SenseVoiceSmall ASR not installed")
	}

	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()

	args := []string{
		"--tokens=" + tokensPath,
		"--sense-voice-model=" + modelPath,
		"--sense-voice-use-itn=1",
		fmt.Sprintf("--num-threads=%d", asrThreadsPerChunk),
		wavPath,
	}
	cmd := exec.CommandContext(ctx, binPath, args...)
	if libDir != "" {
		env := os.Environ()
		env = append(env,
			"LD_LIBRARY_PATH="+libDir+":"+os.Getenv("LD_LIBRARY_PATH"),
			"DYLD_LIBRARY_PATH="+libDir+":"+os.Getenv("DYLD_LIBRARY_PATH"),
		)
		cmd.Env = env
	}
	out, err := cmd.CombinedOutput()
	parsed := parseSherpaOfflineOutput(string(out))
	if err != nil && parsed == "" {
		return "", fmt.Errorf("sherpa-onnx-offline failed: %w (%s)", err, strings.TrimSpace(string(out)))
	}
	return parsed, nil
}

func parseSherpaOfflineOutput(output string) string {
	var parts []string
	for _, line := range strings.Split(output, "\n") {
		line = strings.TrimSpace(line)
		idx := strings.Index(line, "{")
		rIdx := strings.LastIndex(line, "}")
		if idx >= 0 && rIdx > idx {
			cand := line[idx : rIdx+1]
			var obj struct {
				Text string `json:"text"`
			}
			if json.Unmarshal([]byte(cand), &obj) == nil && strings.TrimSpace(obj.Text) != "" {
				parts = append(parts, strings.TrimSpace(obj.Text))
			}
		}
	}
	return strings.Join(parts, " ")
}

func cleanSenseVoiceText(raw string) string {
	s := strings.TrimSpace(raw)
	for strings.HasPrefix(s, "<|") {
		end := strings.Index(s, "|>")
		if end < 0 {
			break
		}
		s = strings.TrimSpace(s[end+2:])
	}
	return s
}

// ── Automatic Meeting Minutes Dispatch & BM25-Optimized In-Page Q&A ──

func (m *CalendarMeetingManager) triggerAutoMinutes(vaultKey, meetingID string) {
	meta, ok := m.store.VaultByKey(vaultKey)
	if !ok {
		return
	}
	detail, err := m.GetMeetingDetail(vaultKey, meetingID)
	if err != nil {
		return
	}
	mtg, _ := detail["meeting"].(map[string]any)
	title := strings.TrimSpace(asString(mtg["title"]))
	transcriptMD, _ := detail["transcript_md"].(string)
	transcriptMD = strings.TrimSpace(transcriptMD)

	if transcriptMD == "" {
		_, _ = m.store.PatchCollectionItem(vaultKey, "calendar", "meetings", meetingID, map[string]any{
			"status":     "ready",
			"minutes_md": "_本次录音未检测到有效人声发言。你可以重新上传录音文件或开启新会议。_",
		})
		return
	}

	_, _ = m.store.PatchCollectionItem(vaultKey, "calendar", "meetings", meetingID, map[string]any{
		"status": "summarizing",
	})

	if m.bridge == nil {
		return
	}

	manifest := m.calendarManifest()
	lanURL := ""
	if m.lanBase != nil && meta.AccessToken != "" {
		lanURL = fmt.Sprintf("%s/app/%s/calendar?tab=meetings&meeting=%s", strings.TrimRight(m.lanBase(), "/"), meta.AccessToken, meetingID)
	}

	inlinePreview := transcriptMD
	truncated := false
	if runes := []rune(inlinePreview); len(runes) > 24000 {
		inlinePreview = string(runes[:24000]) + fmt.Sprintf("\n...(长会议后续逐字稿可通过 `artifacts-app meeting transcript --vault %s --id %s --offset 24000` 读取)", vaultKey, meetingID)
		truncated = true
	}

	var instruction strings.Builder
	instruction.WriteString(fmt.Sprintf("会议「%s」（ID: `%s`）已结束录音并完成本地语音转写（是否截断：%v）。\n", title, meetingID, truncated))
	instruction.WriteString("注意：请勿直接读写工作区目录以外的磁盘路径（如 `/tmp` 或 `~/.lanoffice`），统一通过 `artifacts-app` 命令或标准输入完成操作。\n\n")
	instruction.WriteString("请立即生成高质量中文结构化会议纪要，包含：\n")
	instruction.WriteString("1. `## 核心摘要`（3~5 句点明会议背景与核心结论）\n")
	instruction.WriteString("2. `## 关键决议与讨论要点`（分点列出核心共识、具体数字与时间节点，可附 `[00:00]` 时间戳）\n")
	instruction.WriteString("3. `## 行动项与后续安排`（明确具体事项、参与方与截止时间）\n\n")
	instruction.WriteString("完成后请通过单条命令（使用 `--minutes-stdin` 单引号 heredoc，无需临时文件）保存纪要与提取的待办项：\n")
	instruction.WriteString(fmt.Sprintf("```bash\nartifacts-app meeting save-minutes --vault %s --id %s --actions-json '[{\"title\":\"...\",\"due_at\":\"YYYY-MM-DDTHH:MM:00+08:00\",\"priority\":\"high\"}]' --minutes-stdin <<'EOF'\n## 核心摘要\n...\nEOF\n```\n", vaultKey, meetingID))
	instruction.WriteString("（若会议中明确约定了具体日期的跟进事项或下次会议，也可顺手运行 `artifacts-app schedule add --vault " + vaultKey + " --source meeting_minutes ...` 主动记入日程/待办。）")

	payload, _ := json.Marshal(map[string]any{
		"meeting_id": meetingID,
		"title":      title,
		"truncated":  truncated,
		"transcript": inlinePreview,
	})

	req := DispatchRequest{
		InstanceID: meetingID,
		Action:     "meeting_minutes",
		TargetID:   meetingID,
		Title:      "生成会议纪要 · " + title,
		Prompt:     instruction.String(),
		Payload:    payload,
	}

	_, _ = m.bridge.DispatchWithCallback(meta, manifest, req, lanURL, func(_ VaultMeta, rec DispatchRecord) {
		// Fallback safety: if Lawrence output Markdown directly in reply without calling `meeting save-minutes`,
		// persist rec.Reply automatically so the UI never stays stuck in "summarizing"!
		cur, dErr := m.GetMeetingDetail(vaultKey, meetingID)
		if dErr != nil {
			return
		}
		curMtg, _ := cur["meeting"].(map[string]any)
		curMin := strings.TrimSpace(asString(curMtg["minutes_md"]))
		curSt := strings.TrimSpace(asString(curMtg["status"]))
		if rec.Status == "error" && curMin == "" {
			_, _ = m.store.PatchCollectionItem(vaultKey, "calendar", "meetings", meetingID, map[string]any{
				"status":    "error",
				"asr_error": "生成纪要失败: " + rec.Error,
			})
			return
		}
		replyTxt := strings.TrimSpace(rec.Reply)
		if curMin == "" && replyTxt != "" && replyTxt != "Lawrence processed the request." && !strings.HasPrefix(replyTxt, "Submitted to Lawrence session") {
			_, _ = m.store.PatchCollectionItem(vaultKey, "calendar", "meetings", meetingID, map[string]any{
				"status":     "ready",
				"minutes_md": replyTxt,
			})
		} else if curSt == "summarizing" && curMin != "" {
			_, _ = m.store.PatchCollectionItem(vaultKey, "calendar", "meetings", meetingID, map[string]any{
				"status": "ready",
			})
		}
	})
}

func (m *CalendarMeetingManager) handleAskQuestion(w http.ResponseWriter, r *http.Request, meta VaultMeta, meetingID string) {
	var req struct {
		Question string `json:"question"`
	}
	if err := decodeJSON(r, &req); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": err.Error()})
		return
	}
	q := strings.TrimSpace(req.Question)
	if q == "" {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": "question is required"})
		return
	}

	vk := meta.VaultKey
	detail, err := m.GetMeetingDetail(vk, meetingID)
	if err != nil {
		writeJSON(w, http.StatusNotFound, map[string]any{"error": err.Error()})
		return
	}
	mtg, _ := detail["meeting"].(map[string]any)
	segs, _ := detail["segments"].([]TranscriptSegment)
	transcriptMD, _ := detail["transcript_md"].(string)
	minutesMD := strings.TrimSpace(asString(mtg["minutes_md"]))
	title := strings.TrimSpace(asString(mtg["title"]))

	nowMs := time.Now().UnixMilli()
	qaItem := MeetingQAItem{
		ID:          "qa_" + randomTokenHex(5),
		Question:    q,
		Status:      "pending",
		CreatedAtMs: nowMs,
		UpdatedAtMs: nowMs,
	}

	// Select top BM25-relevant transcript excerpts for long meetings to save context tokens
	excerpts, citations := retrieveRelevantSegmentsBM25(q, segs, 8)
	qaItem.Citations = citations

	qaList := m.loadQA(vk, meetingID)
	// Gather up to last 4 completed Q&A turns for conversational continuity
	var history []map[string]string
	for i := maxInt(0, len(qaList)-4); i < len(qaList); i++ {
		if qaList[i].Status == "done" && qaList[i].Answer != "" {
			history = append(history, map[string]string{
				"question": qaList[i].Question,
				"answer":   qaList[i].Answer,
			})
		}
	}

	qaList = append(qaList, qaItem)
	m.saveQA(vk, meetingID, qaList)
	_, _ = m.store.PatchCollectionItem(vk, "calendar", "meetings", meetingID, map[string]any{
		"qa_count": len(qaList),
	})
	m.store.Broadcast(vk, "calendar", map[string]any{
		"type":       "meeting_qa_updated",
		"app_id":     "calendar",
		"meeting_id": meetingID,
		"qa_item":    qaItem,
	})

	if m.bridge == nil {
		writeJSON(w, http.StatusServiceUnavailable, map[string]any{"error": "session bridge unavailable"})
		return
	}

	contextTranscript := excerpts
	if len([]rune(transcriptMD)) <= 12000 {
		contextTranscript = transcriptMD
	}

	var prompt strings.Builder
	prompt.WriteString(fmt.Sprintf("用户在会议「%s」（ID: `%s`）的纪要页面发起了提问。\n", title, meetingID))
	prompt.WriteString("请直接根据下方提供的会议纪要与原始发言片段，在本轮文本回复中简洁、准确地输出中文 Markdown 回答（可附 `[00:00]` 时间戳供用户点击回听）。\n")
	prompt.WriteString(fmt.Sprintf("注意：请勿访问工作区以外的文件目录；仅当下方片段完全未覆盖用户所问细节时，才运行 `artifacts-app meeting transcript --vault %s --id %s` 读取完整逐字稿。不要向外部聊天渠道重复发送消息。\n", vk, meetingID))

	payload, _ := json.Marshal(map[string]any{
		"meeting_id":          meetingID,
		"qa_id":               qaItem.ID,
		"question":            q,
		"minutes_md":          minutesMD,
		"transcript_excerpts": contextTranscript,
		"recent_qa_history":   history,
	})

	manifest := m.calendarManifest()
	lanURL := ""
	if m.lanBase != nil && meta.AccessToken != "" {
		lanURL = fmt.Sprintf("%s/app/%s/calendar?tab=meetings&meeting=%s", strings.TrimRight(m.lanBase(), "/"), meta.AccessToken, meetingID)
	}

	rec, err := m.bridge.DispatchWithCallback(meta, manifest, DispatchRequest{
		InstanceID:        meetingID,
		Action:            "meeting_qa",
		TargetID:          qaItem.ID,
		Title:             "会议纪要提问 · " + title,
		Prompt:            prompt.String(),
		Payload:           payload,
		SkipChannelNotify: true,
	}, lanURL, func(_ VaultMeta, fin DispatchRecord) {
		m.completeQAFromDispatch(vk, meetingID, qaItem.ID, fin)
	})
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]any{"error": err.Error()})
		return
	}

	writeJSON(w, http.StatusAccepted, map[string]any{
		"ok":       true,
		"qa_item":  qaItem,
		"dispatch": rec,
	})
}

func (m *CalendarMeetingManager) handleSaveQAReply(w http.ResponseWriter, r *http.Request, vaultKey, meetingID, qaID string) {
	var req struct {
		Answer string `json:"answer"`
	}
	if err := decodeJSON(r, &req); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": err.Error()})
		return
	}
	ans := strings.TrimSpace(req.Answer)
	updated, ok := m.updateQAAnswer(vaultKey, meetingID, qaID, "done", ans, "")
	if !ok {
		writeJSON(w, http.StatusNotFound, map[string]any{"error": "qa item not found"})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "qa_item": updated})
}

func (m *CalendarMeetingManager) completeQAFromDispatch(vaultKey, meetingID, qaID string, rec DispatchRecord) {
	m.fileMu.Lock()
	list := m.loadQAUnsafe(vaultKey, meetingID)
	var existing *MeetingQAItem
	for i := range list {
		if list[i].ID == qaID {
			existing = &list[i]
			break
		}
	}
	m.fileMu.Unlock()
	if existing == nil || (existing.Status == "done" && strings.TrimSpace(existing.Answer) != "") {
		return
	}
	if rec.Status == "error" {
		m.updateQAAnswer(vaultKey, meetingID, qaID, "error", "", rec.Error)
		return
	}
	ans := strings.TrimSpace(rec.Reply)
	if ans == "" {
		ans = "已完成处理。"
	}
	m.updateQAAnswer(vaultKey, meetingID, qaID, "done", ans, "")
}

func (m *CalendarMeetingManager) updateQAAnswer(vaultKey, meetingID, qaID, status, answer, errMsg string) (MeetingQAItem, bool) {
	m.fileMu.Lock()
	list := m.loadQAUnsafe(vaultKey, meetingID)
	var out MeetingQAItem
	found := false
	nowMs := time.Now().UnixMilli()
	for i := range list {
		if list[i].ID == qaID {
			list[i].Status = status
			if answer != "" {
				list[i].Answer = answer
			}
			list[i].Error = errMsg
			list[i].UpdatedAtMs = nowMs
			out = list[i]
			found = true
			break
		}
	}
	if found {
		m.saveQAUnsafe(vaultKey, meetingID, list)
	}
	m.fileMu.Unlock()

	if found {
		m.store.Broadcast(vaultKey, "calendar", map[string]any{
			"type":       "meeting_qa_updated",
			"app_id":     "calendar",
			"meeting_id": meetingID,
			"qa_item":    out,
		})
	}
	return out, found
}

// retrieveRelevantSegmentsBM25 scores transcript segments against the user's question using
// CJK character bigrams + alphanumeric word tokens (BM25 k1=1.5, b=0.75) and expands ±1 neighbor
// around top matches so long meetings stay fast and token-efficient.
func retrieveRelevantSegmentsBM25(query string, segs []TranscriptSegment, topK int) (excerptText string, citations []string) {
	if len(segs) == 0 {
		return "", nil
	}
	qTokens := tokenizeBM25(query)
	if len(qTokens) == 0 || len(segs) <= topK*2 {
		var b strings.Builder
		for _, s := range segs {
			fmt.Fprintf(&b, "[%s - %s] %s\n", formatMMSS(s.StartSec), formatMMSS(s.EndSec), s.Text)
		}
		return strings.TrimSpace(b.String()), nil
	}

	docTokens := make([]map[string]int, len(segs))
	docLens := make([]int, len(segs))
	df := map[string]int{}
	totalLen := 0
	for i, s := range segs {
		toks := tokenizeBM25(s.Text)
		tf := map[string]int{}
		for _, t := range toks {
			tf[t]++
		}
		for t := range tf {
			df[t]++
		}
		docTokens[i] = tf
		docLens[i] = maxInt(1, len(toks))
		totalLen += docLens[i]
	}
	avgDL := float64(totalLen) / float64(len(segs))
	const k1, bParam = 1.5, 0.75
	type scored struct {
		idx   int
		score float64
	}
	scores := make([]scored, len(segs))
	nDocs := float64(len(segs))
	for i := range segs {
		var sc float64
		tfMap := docTokens[i]
		dl := float64(docLens[i])
		for _, qt := range qTokens {
			tf := float64(tfMap[qt])
			if tf == 0 {
				continue
			}
			docFreq := float64(df[qt])
			idf := math.Log(1.0 + (nDocs-docFreq+0.5)/(docFreq+0.5))
			sc += idf * (tf * (k1 + 1.0)) / (tf + k1*(1.0-bParam+bParam*(dl/avgDL)))
		}
		scores[i] = scored{idx: i, score: sc}
	}
	sort.Slice(scores, func(i, j int) bool {
		return scores[i].score > scores[j].score
	})

	selected := map[int]bool{}
	hits := 0
	for _, sc := range scores {
		if sc.score <= 0 || hits >= topK {
			break
		}
		hits++
		for nb := maxInt(0, sc.idx-1); nb <= minInt(len(segs)-1, sc.idx+1); nb++ {
			selected[nb] = true
		}
		citations = append(citations, formatMMSS(segs[sc.idx].StartSec))
	}
	if len(selected) == 0 {
		// Fallback to head + tail segments when query contains only generic summary words
		for i := 0; i < minInt(len(segs), topK); i++ {
			selected[i] = true
		}
		for i := maxInt(0, len(segs)-4); i < len(segs); i++ {
			selected[i] = true
		}
	}

	var indices []int
	for idx := range selected {
		indices = append(indices, idx)
	}
	sort.Ints(indices)

	var out bytes.Buffer
	prev := -2
	for _, idx := range indices {
		if prev >= 0 && idx > prev+1 {
			out.WriteString("...\n")
		}
		s := segs[idx]
		fmt.Fprintf(&out, "[%s - %s] %s\n", formatMMSS(s.StartSec), formatMMSS(s.EndSec), s.Text)
		prev = idx
	}
	return strings.TrimSpace(out.String()), citations
}

func tokenizeBM25(s string) []string {
	lower := strings.ToLower(s)
	var out []string
	var cjkRun []rune
	var wordRun []rune

	flushCJK := func() {
		if len(cjkRun) == 1 {
			out = append(out, string(cjkRun))
		} else if len(cjkRun) >= 2 {
			for i := 0; i < len(cjkRun)-1; i++ {
				out = append(out, string(cjkRun[i:i+2]))
			}
		}
		cjkRun = cjkRun[:0]
	}
	flushWord := func() {
		if len(wordRun) > 0 {
			out = append(out, string(wordRun))
			wordRun = wordRun[:0]
		}
	}

	for _, r := range lower {
		switch {
		case unicode.Is(unicode.Han, r):
			flushWord()
			cjkRun = append(cjkRun, r)
		case unicode.IsLetter(r) || unicode.IsDigit(r):
			flushCJK()
			wordRun = append(wordRun, r)
		default:
			flushWord()
			flushCJK()
		}
	}
	flushWord()
	flushCJK()
	return out
}

// ── File Persistence Helpers ──

func (m *CalendarMeetingManager) calendarManifest() AppManifest {
	if m.registry != nil {
		if man, ok := m.registry.Get("calendar"); ok {
			return man
		}
	}
	return AppManifest{
		ID:      "calendar",
		SkillID: "app-calendar",
		TitleEN: "Schedule",
		TitleZH: "日程与会议",
	}
}

func (m *CalendarMeetingManager) loadStreamMeta(vaultKey, meetingID string) meetingStreamMeta {
	p := filepath.Join(m.meetingDir(vaultKey, meetingID), "stream.meta.json")
	var out meetingStreamMeta
	out.LastSeq = -1
	if b, err := os.ReadFile(p); err == nil {
		_ = json.Unmarshal(b, &out)
	}
	return out
}

func (m *CalendarMeetingManager) saveStreamMeta(vaultKey, meetingID string, sMeta meetingStreamMeta) error {
	p := filepath.Join(m.meetingDir(vaultKey, meetingID), "stream.meta.json")
	return writeAtomicJSON(p, sMeta)
}

func (m *CalendarMeetingManager) loadSegments(vaultKey, meetingID string) []TranscriptSegment {
	m.fileMu.Lock()
	defer m.fileMu.Unlock()
	p := filepath.Join(m.meetingDir(vaultKey, meetingID), "transcript.json")
	var segs []TranscriptSegment
	if b, err := os.ReadFile(p); err == nil {
		_ = json.Unmarshal(b, &segs)
	}
	if segs == nil {
		segs = []TranscriptSegment{}
	}
	return segs
}

func (m *CalendarMeetingManager) saveSegmentsAndMarkdown(vaultKey, meetingID string, segs []TranscriptSegment) {
	m.fileMu.Lock()
	defer m.fileMu.Unlock()
	dir := m.meetingDir(vaultKey, meetingID)
	_ = writeAtomicJSON(filepath.Join(dir, "transcript.json"), segs)

	var md strings.Builder
	for _, s := range segs {
		fmt.Fprintf(&md, "[%s - %s] %s\n\n", formatMMSS(s.StartSec), formatMMSS(s.EndSec), s.Text)
	}
	_ = writeRawAtomic(filepath.Join(dir, "transcript.md"), []byte(strings.TrimSpace(md.String())+"\n"))
}

func (m *CalendarMeetingManager) loadQA(vaultKey, meetingID string) []MeetingQAItem {
	m.fileMu.Lock()
	defer m.fileMu.Unlock()
	return m.loadQAUnsafe(vaultKey, meetingID)
}

func (m *CalendarMeetingManager) loadQAUnsafe(vaultKey, meetingID string) []MeetingQAItem {
	p := filepath.Join(m.meetingDir(vaultKey, meetingID), "qa.json")
	var list []MeetingQAItem
	if b, err := os.ReadFile(p); err == nil {
		_ = json.Unmarshal(b, &list)
	}
	if list == nil {
		list = []MeetingQAItem{}
	}
	return list
}

func (m *CalendarMeetingManager) saveQA(vaultKey, meetingID string, list []MeetingQAItem) {
	m.fileMu.Lock()
	defer m.fileMu.Unlock()
	m.saveQAUnsafe(vaultKey, meetingID, list)
}

func (m *CalendarMeetingManager) saveQAUnsafe(vaultKey, meetingID string, list []MeetingQAItem) {
	p := filepath.Join(m.meetingDir(vaultKey, meetingID), "qa.json")
	_ = writeAtomicJSON(p, list)
}

func formatMMSS(sec float64) string {
	total := int(math.Max(0, math.Round(sec)))
	h := total / 3600
	m := (total % 3600) / 60
	s := total % 60
	if h > 0 {
		return fmt.Sprintf("%02d:%02d:%02d", h, m, s)
	}
	return fmt.Sprintf("%02d:%02d", m, s)
}

func audioExtForMime(mimeType, fileName string) string {
	if ext := strings.ToLower(filepath.Ext(strings.TrimSpace(fileName))); ext != "" && len(ext) <= 6 {
		return ext
	}
	mt := strings.ToLower(strings.TrimSpace(mimeType))
	switch {
	case strings.Contains(mt, "webm"):
		return ".webm"
	case strings.Contains(mt, "mp4") || strings.Contains(mt, "m4a") || strings.Contains(mt, "aac"):
		return ".m4a"
	case strings.Contains(mt, "ogg") || strings.Contains(mt, "opus"):
		return ".ogg"
	case strings.Contains(mt, "mpeg") || strings.Contains(mt, "mp3"):
		return ".mp3"
	case strings.Contains(mt, "wav"):
		return ".wav"
	default:
		return ".webm"
	}
}

func maxInt(a, b int) int {
	if a > b {
		return a
	}
	return b
}

func minInt(a, b int) int {
	if a < b {
		return a
	}
	return b
}
