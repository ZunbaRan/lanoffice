package office

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os/exec"
	"strings"
	"sync"
	"time"

	"github.com/ZunbaRan/lanoffice/pkg/lanhub"
)

// AgentConfig configures how LanOffice bridges editor requests to a local Agent runtime (e.g. OpenCode / Lawrence).
type AgentConfig struct {
	Adapter     string // "auto" | "opencode" | "none"
	OpenCodeURL string // e.g. "http://127.0.0.1:4096"
	AgentName   string // display name in UI & LAN cursor (e.g. "Lawrence" or "AI Agent")
	AllowLAN    bool   // if false, only loopback host can execute directly; LAN peers queue for approval
}

// AgentTurn represents one completed or in-progress Agent interaction for a document.
type AgentTurn struct {
	ID              string   `json:"id"`
	FileID          string   `json:"file_id"`
	Author          string   `json:"author"`
	Prompt          string   `json:"prompt"`
	Selection       string   `json:"selection,omitempty"`
	Mode            string   `json:"mode"` // "doc" | "fork"
	SessionID       string   `json:"session_id,omitempty"`
	ParentSessionID string   `json:"parent_session_id,omitempty"`
	Status          string   `json:"status"` // "pending_approval" | "running" | "done" | "error" | "rejected"
	Steps           []string `json:"steps,omitempty"`
	Reply           string   `json:"reply,omitempty"`
	Error           string   `json:"error,omitempty"`
	DocUpdated      bool     `json:"doc_updated,omitempty"`
	CreatedAtMs     int64    `json:"created_at_ms"`
	FinishedAtMs    int64    `json:"finished_at_ms,omitempty"`
}

// SessionInfo is a lightweight summary returned by `opencode session list --format json`.
type SessionInfo struct {
	ID        string `json:"id"`
	Title     string `json:"title"`
	UpdatedAt any    `json:"updated,omitempty"`
	Directory string `json:"directory,omitempty"`
}

type runSubscriber struct {
	ch chan map[string]any
}

// AgentBridge manages OpenCode / Lawrence execution, live SSE progress streaming,
// session persistence (independent doc session by default, optional --fork from case session),
// and LAN permission gating.
type AgentBridge struct {
	cfg      AgentConfig
	store    *Store
	binPath  string
	mu       sync.RWMutex
	history  map[string][]*AgentTurn // fileID -> turns
	runs     map[string]*AgentTurn   // runID -> turn
	subs     map[string][]*runSubscriber
}

func NewAgentBridge(cfg AgentConfig, store *Store) *AgentBridge {
	if strings.TrimSpace(cfg.OpenCodeURL) == "" {
		cfg.OpenCodeURL = "http://127.0.0.1:4096"
	}
	if strings.TrimSpace(cfg.AgentName) == "" {
		cfg.AgentName = "Lawrence"
	}
	if strings.TrimSpace(cfg.Adapter) == "" {
		cfg.Adapter = "auto"
	}
	binPath, _ := exec.LookPath("opencode")
	return &AgentBridge{
		cfg:     cfg,
		store:   store,
		binPath: binPath,
		history: map[string][]*AgentTurn{},
		runs:    map[string]*AgentTurn{},
		subs:    map[string][]*runSubscriber{},
	}
}

func (b *AgentBridge) Enabled() bool {
	if b.cfg.Adapter == "none" {
		return false
	}
	return b.binPath != ""
}

func (b *AgentBridge) ServerReachable() bool {
	if !b.Enabled() {
		return false
	}
	c := &http.Client{Timeout: 800 * time.Millisecond}
	resp, err := c.Get(strings.TrimRight(b.cfg.OpenCodeURL, "/") + "/")
	if err != nil {
		return false
	}
	_ = resp.Body.Close()
	return true
}

func (b *AgentBridge) RegisterRoutes(mux *http.ServeMux) {
	mux.HandleFunc("/api/v1/agent/status", b.handleStatus)
	mux.HandleFunc("/api/v1/agent/sessions", b.handleSessions)
	mux.HandleFunc("/api/v1/agent/history", b.handleHistory)
	mux.HandleFunc("/api/v1/agent/ask", b.handleAsk)
	mux.HandleFunc("/api/v1/agent/approve", b.handleApprove)
	mux.HandleFunc("/api/v1/agent/runs/", b.handleRunStream)
}

func isLoopbackReq(r *http.Request) bool {
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		host = r.RemoteAddr
	}
	ip := net.ParseIP(strings.Trim(host, "[]"))
	return ip != nil && ip.IsLoopback()
}

func (b *AgentBridge) handleStatus(w http.ResponseWriter, r *http.Request) {
	fileID := r.URL.Query().Get("file_id")
	var fileInfo any
	if fileID != "" {
		if rec, ok := b.store.Get(fileID); ok {
			fileInfo = map[string]any{
				"file_id":           rec.ID,
				"work_dir":          rec.WorkDir,
				"in_place":          rec.InPlace,
				"doc_session_id":    rec.DocSessionID,
				"parent_session_id": rec.ParentSessionID,
				"session_mode":      rec.SessionMode,
			}
		}
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"enabled":      b.Enabled(),
		"reachable":    b.ServerReachable(),
		"adapter":      b.cfg.Adapter,
		"agent_name":   b.cfg.AgentName,
		"opencode_url": b.cfg.OpenCodeURL,
		"allow_lan":    b.cfg.AllowLAN,
		"is_host":      isLoopbackReq(r),
		"file":         fileInfo,
	})
}

func (b *AgentBridge) handleSessions(w http.ResponseWriter, r *http.Request) {
	if !b.Enabled() {
		writeJSON(w, http.StatusOK, map[string]any{"sessions": []SessionInfo{}, "enabled": false})
		return
	}
	fileID := r.URL.Query().Get("file_id")
	workDir := b.store.OfficeDir()
	if fileID != "" {
		if rec, ok := b.store.Get(fileID); ok && rec.WorkDir != "" {
			workDir = rec.WorkDir
		}
	}
	ctx, cancel := context.WithTimeout(r.Context(), 8*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, b.binPath, "session", "list", "--format", "json", "-n", "12")
	cmd.Dir = workDir
	out, err := cmd.Output()
	if err != nil || len(strings.TrimSpace(string(out))) == 0 {
		writeJSON(w, http.StatusOK, map[string]any{"sessions": []SessionInfo{}, "work_dir": workDir})
		return
	}
	var rawList []map[string]any
	if err := json.Unmarshal(out, &rawList); err != nil {
		writeJSON(w, http.StatusOK, map[string]any{"sessions": []SessionInfo{}, "work_dir": workDir})
		return
	}
	sessions := make([]SessionInfo, 0, len(rawList))
	for _, item := range rawList {
		id, _ := item["id"].(string)
		if id == "" {
			continue
		}
		title, _ := item["title"].(string)
		if title == "" {
			title = id
		}
		dir, _ := item["directory"].(string)
		sessions = append(sessions, SessionInfo{
			ID:        id,
			Title:     title,
			UpdatedAt: item["updated"],
			Directory: dir,
		})
	}
	writeJSON(w, http.StatusOK, map[string]any{"sessions": sessions, "work_dir": workDir})
}

func (b *AgentBridge) handleHistory(w http.ResponseWriter, r *http.Request) {
	fileID := r.URL.Query().Get("file_id")
	b.mu.RLock()
	turns := b.history[fileID]
	out := make([]*AgentTurn, len(turns))
	copy(out, turns)
	b.mu.RUnlock()
	writeJSON(w, http.StatusOK, map[string]any{"turns": out, "is_host": isLoopbackReq(r)})
}

func (b *AgentBridge) handleAsk(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]any{"error": "method not allowed"})
		return
	}
	if !b.Enabled() {
		writeJSON(w, http.StatusServiceUnavailable, map[string]any{"error": "opencode CLI not found or agent adapter disabled"})
		return
	}
	var req struct {
		FileID          string `json:"file_id"`
		Prompt          string `json:"prompt"`
		Selection       string `json:"selection"`
		Author          string `json:"author"`
		Mode            string `json:"mode"`              // "doc" (default) | "fork"
		ParentSessionID string `json:"parent_session_id"` // optional explicit ses_xxx to fork
		ResetSession    bool   `json:"reset_session"`     // force fresh session / re-fork
	}
	if err := json.NewDecoder(io.LimitReader(r.Body, 1<<20)).Decode(&req); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": err.Error()})
		return
	}
	req.Prompt = strings.TrimSpace(req.Prompt)
	if req.FileID == "" || req.Prompt == "" {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": "file_id and prompt are required"})
		return
	}
	rec, ok := b.store.Get(req.FileID)
	if !ok {
		writeJSON(w, http.StatusNotFound, map[string]any{"error": "file not found"})
		return
	}
	mode := strings.ToLower(strings.TrimSpace(req.Mode))
	if mode != "fork" {
		mode = "doc"
	}
	if strings.TrimSpace(req.Author) == "" {
		req.Author = "协作成员"
	}

	turn := &AgentTurn{
		ID:              fmt.Sprintf("run-%d", time.Now().UnixNano()),
		FileID:          rec.ID,
		Author:          strings.TrimSpace(req.Author),
		Prompt:          req.Prompt,
		Selection:       strings.TrimSpace(req.Selection),
		Mode:            mode,
		ParentSessionID: strings.TrimSpace(req.ParentSessionID),
		CreatedAtMs:     time.Now().UnixMilli(),
	}

	canExecuteNow := isLoopbackReq(r) || b.cfg.AllowLAN
	if canExecuteNow {
		turn.Status = "running"
	} else {
		turn.Status = "pending_approval"
	}

	b.mu.Lock()
	b.history[rec.ID] = append(b.history[rec.ID], turn)
	if len(b.history[rec.ID]) > 40 {
		b.history[rec.ID] = b.history[rec.ID][len(b.history[rec.ID])-40:]
	}
	b.runs[turn.ID] = turn
	b.mu.Unlock()

	if canExecuteNow {
		go b.executeTurn(turn, rec, req.ResetSession)
	} else {
		b.broadcastRoomEvent(rec, "agent_approval_needed", turn.Author, fmt.Sprintf("%s 请求呼叫 %s：%s", turn.Author, b.cfg.AgentName, truncateRunes(turn.Prompt, 36)))
	}

	writeJSON(w, http.StatusAccepted, turn)
}

func (b *AgentBridge) handleApprove(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]any{"error": "method not allowed"})
		return
	}
	if !isLoopbackReq(r) && !b.cfg.AllowLAN {
		writeJSON(w, http.StatusForbidden, map[string]any{"error": "only the host machine may approve LAN agent requests"})
		return
	}
	var req struct {
		RunID   string `json:"run_id"`
		Approve bool   `json:"approve"`
	}
	if err := json.NewDecoder(io.LimitReader(r.Body, 1<<20)).Decode(&req); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": err.Error()})
		return
	}
	b.mu.Lock()
	turn, ok := b.runs[req.RunID]
	if !ok || turn.Status != "pending_approval" {
		b.mu.Unlock()
		writeJSON(w, http.StatusNotFound, map[string]any{"error": "pending run not found"})
		return
	}
	if !req.Approve {
		turn.Status = "rejected"
		turn.FinishedAtMs = time.Now().UnixMilli()
		b.mu.Unlock()
		writeJSON(w, http.StatusOK, turn)
		return
	}
	turn.Status = "running"
	b.mu.Unlock()

	rec, ok := b.store.Get(turn.FileID)
	if !ok {
		writeJSON(w, http.StatusNotFound, map[string]any{"error": "file not found"})
		return
	}
	go b.executeTurn(turn, rec, false)
	writeJSON(w, http.StatusOK, turn)
}

func (b *AgentBridge) handleRunStream(w http.ResponseWriter, r *http.Request) {
	rest := strings.TrimPrefix(r.URL.Path, "/api/v1/agent/runs/")
	parts := strings.Split(strings.Trim(rest, "/"), "/")
	if len(parts) < 1 || parts[0] == "" {
		http.NotFound(w, r)
		return
	}
	runID := parts[0]
	b.mu.RLock()
	turn, ok := b.runs[runID]
	b.mu.RUnlock()
	if !ok {
		writeJSON(w, http.StatusNotFound, map[string]any{"error": "run not found"})
		return
	}

	flusher, ok := w.(http.Flusher)
	if !ok {
		writeJSON(w, http.StatusOK, turn)
		return
	}
	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-cache")
	w.Header().Set("Connection", "keep-alive")

	sub := &runSubscriber{ch: make(chan map[string]any, 32)}
	b.mu.Lock()
	b.subs[runID] = append(b.subs[runID], sub)
	snap := *turn
	b.mu.Unlock()

	defer func() {
		b.mu.Lock()
		list := b.subs[runID]
		for i, s := range list {
			if s == sub {
				b.subs[runID] = append(list[:i], list[i+1:]...)
				break
			}
		}
		b.mu.Unlock()
	}()

	writeSSE := func(payload map[string]any) {
		raw, _ := json.Marshal(payload)
		_, _ = fmt.Fprintf(w, "data: %s\n\n", string(raw))
		flusher.Flush()
	}
	writeSSE(map[string]any{"type": "snapshot", "turn": snap})
	if snap.Status == "done" || snap.Status == "error" || snap.Status == "rejected" {
		return
	}

	for {
		select {
		case <-r.Context().Done():
			return
		case ev := <-sub.ch:
			writeSSE(ev)
			if t, _ := ev["type"].(string); t == "done" || t == "error" {
				return
			}
		}
	}
}

func (b *AgentBridge) publishRunEvent(runID string, ev map[string]any) {
	b.mu.RLock()
	subs := append([]*runSubscriber(nil), b.subs[runID]...)
	b.mu.RUnlock()
	for _, s := range subs {
		select {
		case s.ch <- ev:
		default:
		}
	}
}

func (b *AgentBridge) emitAgentCursor(rec FileRecord, phase, summary string) {
	hub := b.store.Hub()
	if hub == nil {
		return
	}
	rm := hub.GetRoom(rec.RoomID)
	if rm == nil {
		return
	}
	rm.EmitAgentActivity(lanhub.AgentTrajectoryEvent{
		ID:          fmt.Sprintf("ag-%d", time.Now().UnixNano()),
		ActorID:     "opencode-agent",
		ActorName:   "✦ " + b.cfg.AgentName,
		Color:       lanhub.AgentAccentColor,
		Phase:       phase,
		ActionKind:  "edit_file",
		Surface:     string(rec.Kind),
		TargetLabel: rec.Name,
		Summary:     summary,
		NormX:       0.52,
		NormY:       0.38,
		TimestampMs: time.Now().UnixMilli(),
	})
}

func (b *AgentBridge) broadcastRoomEvent(rec FileRecord, kind, actor, text string) {
	hub := b.store.Hub()
	if hub == nil {
		return
	}
	if rm := hub.GetRoom(rec.RoomID); rm != nil {
		rm.EmitRoomEvent(lanhub.Participant{ID: "agent-bridge", Name: actor, Kind: "human"}, lanhub.RoomEvent{
			Kind:      kind,
			ActorName: actor,
			TargetID:  rec.ID,
			Text:      text,
		})
	}
}

func buildStructuredPrompt(rec FileRecord, turn *AgentTurn, agentName string) string {
	var sb strings.Builder
	sb.WriteString("[LanOffice 内网文档协同模式 · 严格安全规则]\n")
	sb.WriteString("1. 你当前正在 LanOffice 局域网文档协同会话中响应在线成员的草稿修改/审阅请求。\n")
	sb.WriteString("2. 严禁调用任何外部消息发送工具（如 lawrence send / dm、飞书、微信、邮件外发接口），所有答复仅以本会话文本返回。\n")
	sb.WriteString("3. 如需修改目标文档，请直接原地编辑下方的绝对路径文件，尽可能保留原有格式、红线修订（Track Changes，作者标注为 `" + agentName + " (AI)`）与批注，不要移动文件位置。\n\n")
	sb.WriteString("目标文件名称: " + rec.Name + "\n")
	sb.WriteString("目标文件绝对路径: " + rec.Path + "\n")
	sb.WriteString("发起成员: " + turn.Author + "\n")
	if turn.Selection != "" {
		sb.WriteString("\n用户在文档中划选的原文片段:\n```\n" + turn.Selection + "\n```\n")
	}
	sb.WriteString("\n用户指令:\n" + turn.Prompt + "\n")
	return sb.String()
}

func (b *AgentBridge) executeTurn(turn *AgentTurn, rec FileRecord, resetSession bool) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
	defer cancel()

	b.emitAgentCursor(rec, "start", fmt.Sprintf("收到 %s 的指令，正在分析文档…", turn.Author))
	b.publishRunEvent(turn.ID, map[string]any{"type": "step", "step": "正在连接 OpenCode 引擎…"})

	workDir := rec.WorkDir
	if strings.TrimSpace(workDir) == "" {
		workDir = b.store.OfficeDir()
	}

	args := []string{"run"}
	if b.ServerReachable() {
		args = append(args, "--attach", b.cfg.OpenCodeURL)
	}
	args = append(args, "--dir", workDir, "--format", "json")

	// Session routing logic:
	// - Default mode = "doc": create/continue a dedicated lightweight document session.
	// - Explicit mode = "fork": fork from ParentSessionID (or --continue in workDir) on first turn/reset,
	//   then continue the forked doc session on subsequent turns!
	existingDocSID := rec.DocSessionID
	if resetSession || (turn.Mode == "fork" && rec.SessionMode != "fork") || (turn.Mode == "doc" && rec.SessionMode == "fork") {
		existingDocSID = ""
	}
	usedFork := false
	if existingDocSID != "" {
		args = append(args, "--session", existingDocSID)
	} else if turn.Mode == "fork" {
		parentSID := turn.ParentSessionID
		if parentSID == "" {
			parentSID = rec.ParentSessionID
		}
		if parentSID != "" {
			args = append(args, "--session", parentSID, "--fork")
			usedFork = true
		} else {
			args = append(args, "--continue", "--fork")
			usedFork = true
		}
	}

	promptText := buildStructuredPrompt(rec, turn, b.cfg.AgentName)
	args = append(args, promptText)

	runCmd := func(cmdArgs []string) (string, string, error) {
		cmd := exec.CommandContext(ctx, b.binPath, cmdArgs...)
		cmd.Dir = workDir
		stdout, err := cmd.StdoutPipe()
		if err != nil {
			return "", "", err
		}
		stderr, err := cmd.StderrPipe()
		if err != nil {
			return "", "", err
		}
		if err := cmd.Start(); err != nil {
			return "", "", err
		}

		var errBuf strings.Builder
		var wg sync.WaitGroup
		wg.Add(1)
		go func() {
			defer wg.Done()
			_, _ = io.Copy(&errBuf, stderr)
		}()

		var sid string
		var sidMu sync.Mutex
		pollDone := make(chan struct{})
		// Background progress poller via `opencode export <sid>` while command runs
		go func() {
			tk := time.NewTicker(1500 * time.Millisecond)
			defer tk.Stop()
			lastStepCount := 0
			for {
				select {
				case <-pollDone:
					return
				case <-tk.C:
					sidMu.Lock()
					curSID := sid
					sidMu.Unlock()
					if curSID == "" {
						continue
					}
					steps, _ := b.exportLatestAssistant(curSID)
					if len(steps) > lastStepCount {
						for _, st := range steps[lastStepCount:] {
							b.appendStep(turn, st)
							b.emitAgentCursor(rec, "act", st)
						}
						lastStepCount = len(steps)
					}
				}
			}
		}()

		sc := bufio.NewScanner(stdout)
		sc.Buffer(make([]byte, 64*1024), 4*1024*1024)
		for sc.Scan() {
			line := strings.TrimSpace(sc.Text())
			if line == "" || !strings.HasPrefix(line, "{") {
				continue
			}
			var ev map[string]any
			if json.Unmarshal([]byte(line), &ev) != nil {
				continue
			}
			if s, _ := ev["sessionID"].(string); s != "" {
				sidMu.Lock()
				sid = s
				sidMu.Unlock()
				b.mu.Lock()
				turn.SessionID = s
				b.mu.Unlock()
			}
		}
		wg.Wait()
		waitErr := cmd.Wait()
		close(pollDone)

		sidMu.Lock()
		finalSID := sid
		sidMu.Unlock()
		return finalSID, strings.TrimSpace(errBuf.String()), waitErr
	}

	sid, errText, err := runCmd(args)
	// If --continue --fork failed because no prior session exists in workDir, cleanly fall back to a fresh doc session!
	if err != nil && usedFork {
		b.appendStep(turn, "当前目录暂无可分叉的历史案件会话，自动切换为独立文档会话…")
		fallbackArgs := []string{"run"}
		if b.ServerReachable() {
			fallbackArgs = append(fallbackArgs, "--attach", b.cfg.OpenCodeURL)
		}
		fallbackArgs = append(fallbackArgs, "--dir", workDir, "--format", "json", promptText)
		sid, errText, err = runCmd(fallbackArgs)
	}

	if err != nil {
		msg := err.Error()
		if errText != "" {
			msg = errText
		}
		b.mu.Lock()
		turn.Status = "error"
		turn.Error = truncateRunes(msg, 400)
		turn.FinishedAtMs = time.Now().UnixMilli()
		b.mu.Unlock()
		b.emitAgentCursor(rec, "done", "执行失败")
		b.publishRunEvent(turn.ID, map[string]any{"type": "error", "turn": *turn})
		return
	}

	var replyText string
	var steps []string
	if sid != "" {
		b.store.SetSessionBinding(rec.ID, SessionBinding{
			DocSessionID:    sid,
			ParentSessionID: turn.ParentSessionID,
			Mode:            turn.Mode,
		})
		steps, replyText = b.exportLatestAssistant(sid)
	}
	if strings.TrimSpace(replyText) == "" {
		replyText = "已完成处理（请查看文档或点击刷新查看最新修改）。"
	}

	// Immediately detect if the Agent modified the .docx/.pdf on disk!
	_, changed := b.store.CheckDiskChange(rec.ID, "✦ "+b.cfg.AgentName)

	b.mu.Lock()
	turn.SessionID = sid
	if len(steps) > len(turn.Steps) {
		turn.Steps = steps
	}
	turn.Reply = replyText
	turn.DocUpdated = changed
	turn.Status = "done"
	turn.FinishedAtMs = time.Now().UnixMilli()
	snap := *turn
	b.mu.Unlock()

	doneMsg := "已完成审阅回复"
	if changed {
		doneMsg = "已更新文档原件，可点击刷新查看"
	}
	b.emitAgentCursor(rec, "done", doneMsg)
	b.publishRunEvent(turn.ID, map[string]any{"type": "done", "turn": snap})
}

func (b *AgentBridge) appendStep(turn *AgentTurn, step string) {
	step = strings.TrimSpace(step)
	if step == "" {
		return
	}
	b.mu.Lock()
	turn.Steps = append(turn.Steps, step)
	b.mu.Unlock()
	b.publishRunEvent(turn.ID, map[string]any{"type": "step", "step": step})
}

func (b *AgentBridge) exportLatestAssistant(sessionID string) ([]string, string) {
	ctx, cancel := context.WithTimeout(context.Background(), 8*time.Second)
	defer cancel()
	out, err := exec.CommandContext(ctx, b.binPath, "export", sessionID).Output()
	if err != nil || len(out) == 0 {
		return nil, ""
	}
	var doc struct {
		Messages []struct {
			Info struct {
				Role string `json:"role"`
			} `json:"info"`
			Parts []struct {
				Type  string         `json:"type"`
				Text  string         `json:"text"`
				Tool  string         `json:"tool"`
				State map[string]any `json:"state"`
			} `json:"parts"`
		} `json:"messages"`
	}
	if json.Unmarshal(out, &doc) != nil {
		return nil, ""
	}
	// Find the last assistant message
	for i := len(doc.Messages) - 1; i >= 0; i-- {
		m := doc.Messages[i]
		if m.Info.Role != "assistant" {
			continue
		}
		var steps []string
		var texts []string
		for _, p := range m.Parts {
			switch p.Type {
			case "text":
				if t := strings.TrimSpace(p.Text); t != "" {
					texts = append(texts, t)
				}
			case "tool":
				label := p.Tool
				if title, _ := p.State["title"].(string); title != "" {
					label = fmt.Sprintf("%s: %s", p.Tool, truncateRunes(title, 48))
				}
				if label != "" {
					steps = append(steps, "调用工具 · "+label)
				}
			}
		}
		return steps, strings.Join(texts, "\n\n")
	}
	return nil, ""
}

func truncateRunes(s string, max int) string {
	r := []rune(s)
	if len(r) <= max {
		return s
	}
	return string(r[:max]) + "…"
}

var _ = errors.New
