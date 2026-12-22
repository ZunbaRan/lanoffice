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
	"os"
	"os/exec"
	"regexp"
	"strings"
	"sync"
	"sync/atomic"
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
	CommentID       string   `json:"comment_id,omitempty"`
	ReplyToID       string   `json:"reply_to_id,omitempty"`
	TriggerKind     string   `json:"trigger_kind,omitempty"` // "comment" | "batch_comments" | "summarize_revisions" | "direct"
	Author          string   `json:"author"`
	Prompt          string   `json:"prompt"`
	Selection       string   `json:"selection,omitempty"`
	Mode            string   `json:"mode"` // "fork" (silent default)
	SessionID       string   `json:"session_id,omitempty"`
	ParentSessionID string   `json:"parent_session_id,omitempty"`
	Status          string   `json:"status"` // "pending_approval" | "running" | "done" | "error" | "rejected"
	Steps           []string `json:"steps,omitempty"`
	Reply           string   `json:"reply,omitempty"`
	Error           string   `json:"error,omitempty"`
	DocUpdated      bool     `json:"doc_updated,omitempty"`
	DocVersion      int      `json:"doc_version,omitempty"`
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

type targetQueueLock struct {
	mu      sync.Mutex
	pending int32
}

// AgentBridge manages OpenCode / Lawrence execution with silent default --fork session routing,
// per-file / per-artifact FIFO serial queuing, live progress streaming into LAN comment threads,
// and automatic reply writeback.
type AgentBridge struct {
	cfg            AgentConfig
	store          *Store
	binPath        string
	mentionRe      *regexp.Regexp
	stripRe        *regexp.Regexp
	mu             sync.RWMutex
	history        map[string][]*AgentTurn // fileID -> turns
	runs           map[string]*AgentTurn   // runID -> turn
	subs           map[string][]*runSubscriber
	studioSessions map[string]string       // studio artifactID -> opencode sessionID
	targetLocksMu  sync.Mutex
	targetLocks    map[string]*targetQueueLock // "office:<fileID>" | "studio:<artifactID>" -> FIFO lock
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
	escaped := regexp.QuoteMeta(cfg.AgentName)
	pat := fmt.Sprintf(`(?i)@(?:%s|lawrence|ai|agent|助手)(?:\b|[\s，,。：:！？!\?\p{Han}]|$)`, escaped)
	stripPat := fmt.Sprintf(`(?i)@(?:%s|lawrence|ai|agent|助手)\s*`, escaped)
	return &AgentBridge{
		cfg:       cfg,
		store:     store,
		binPath:   binPath,
		mentionRe:      regexp.MustCompile(pat),
		stripRe:        regexp.MustCompile(stripPat),
		history:        map[string][]*AgentTurn{},
		runs:           map[string]*AgentTurn{},
		subs:           map[string][]*runSubscriber{},
		studioSessions: map[string]string{},
		targetLocks:    map[string]*targetQueueLock{},
	}
}

// acquireTargetLock serializes concurrent Agent runs targeting the same Office file or Studio artifact
// while allowing independent files/artifacts to execute in parallel.
func (b *AgentBridge) acquireTargetLock(targetKey string, onWait func(ahead int)) func() {
	b.targetLocksMu.Lock()
	if b.targetLocks == nil {
		b.targetLocks = map[string]*targetQueueLock{}
	}
	entry, ok := b.targetLocks[targetKey]
	if !ok {
		entry = &targetQueueLock{}
		b.targetLocks[targetKey] = entry
	}
	b.targetLocksMu.Unlock()

	ahead := int(atomic.AddInt32(&entry.pending, 1) - 1)
	if ahead > 0 && onWait != nil {
		onWait(ahead)
	}
	entry.mu.Lock()
	return func() {
		entry.mu.Unlock()
		atomic.AddInt32(&entry.pending, -1)
	}
}

func (b *AgentBridge) AgentName() string {
	return b.cfg.AgentName
}

func (b *AgentBridge) MentionsAgent(text string) bool {
	if b == nil || b.mentionRe == nil {
		return false
	}
	return b.mentionRe.MatchString(text)
}

func (b *AgentBridge) StripAgentMention(text string) string {
	if b == nil || b.stripRe == nil {
		return strings.TrimSpace(text)
	}
	cleaned := strings.TrimSpace(b.stripRe.ReplaceAllString(text, ""))
	if cleaned == "" {
		return strings.TrimSpace(text)
	}
	return cleaned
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
	mux.HandleFunc("/api/v1/agent/reset", b.handleReset)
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
				"file_id":        rec.ID,
				"work_dir":       rec.WorkDir,
				"in_place":       rec.InPlace,
				"doc_session_id": rec.DocSessionID,
				"session_mode":   "fork",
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

func (b *AgentBridge) handleReset(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]any{"error": "method not allowed"})
		return
	}
	var req struct {
		FileID string `json:"file_id"`
	}
	if err := json.NewDecoder(io.LimitReader(r.Body, 1<<20)).Decode(&req); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": err.Error()})
		return
	}
	if req.FileID == "" {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": "file_id is required"})
		return
	}
	b.store.ResetDocSession(req.FileID)
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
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
		CommentID       string `json:"comment_id"`
		Prompt          string `json:"prompt"`
		Selection       string `json:"selection"`
		Author          string `json:"author"`
		ParentSessionID string `json:"parent_session_id"`
		ResetSession    bool   `json:"reset_session"`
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
	turn := b.enqueueTurn(rec, &AgentTurn{
		FileID:          rec.ID,
		CommentID:       strings.TrimSpace(req.CommentID),
		TriggerKind:     "direct",
		Author:          strings.TrimSpace(req.Author),
		Prompt:          req.Prompt,
		Selection:       strings.TrimSpace(req.Selection),
		Mode:            "fork",
		ParentSessionID: strings.TrimSpace(req.ParentSessionID),
	}, isLoopbackReq(r), req.ResetSession, "")
	writeJSON(w, http.StatusAccepted, turn)
}

// DispatchFromComment launches an asynchronous OpenCode/Lawrence run bound to a specific internal comment thread.
// Passes the full discussion chain (root comment + all LAN colleagues' nested replies + reply-to targets)
// so Lawrence sees the complete context before replying back into that same thread.
func (b *AgentBridge) DispatchFromComment(rec FileRecord, thread Comment, latestMessage, author string, isHost bool, triggerReplyIDs ...string) (*AgentTurn, error) {
	if b == nil || !b.Enabled() {
		return nil, errors.New("opencode CLI not found or agent adapter disabled")
	}
	triggerReplyID := ""
	if len(triggerReplyIDs) > 0 {
		triggerReplyID = strings.TrimSpace(triggerReplyIDs[0])
	}
	var ctxBuf strings.Builder
	if len(thread.Replies) > 0 {
		ctxBuf.WriteString("该条划线评论下的完整多人讨论记录（按时间顺序，包含楼中楼回复关系）：\n")
		ctxBuf.WriteString(fmt.Sprintf("1. [发起人 %s] %s\n", thread.Author, thread.Body))
		stepNum := 2
		var latestReplyObj *CommentReply
		for i := range thread.Replies {
			r := thread.Replies[i]
			if triggerReplyID != "" && r.ID == triggerReplyID {
				cp := r
				latestReplyObj = &cp
				continue
			}
			roleTag := r.Author
			if r.AuthorKind == "agent" {
				roleTag = "✦ " + r.Author + " (AI)"
			}
			if r.ReplyToAuthor != "" {
				ctxBuf.WriteString(fmt.Sprintf("%d. [%s 回复 %s（引用：“%s”）] %s\n", stepNum, roleTag, r.ReplyToAuthor, truncateRunes(r.ReplyToExcerpt, 60), r.Body))
			} else {
				ctxBuf.WriteString(fmt.Sprintf("%d. [%s] %s\n", stepNum, roleTag, r.Body))
			}
			stepNum++
		}
		ctxBuf.WriteString("\n最新追问 / 触发指令")
		if latestReplyObj != nil && latestReplyObj.ReplyToAuthor != "" {
			ctxBuf.WriteString(fmt.Sprintf("（%s 针对 %s 的发言“%s”追问）", author, latestReplyObj.ReplyToAuthor, truncateRunes(latestReplyObj.ReplyToExcerpt, 60)))
		}
		ctxBuf.WriteString("：\n")
	}
	cleanInstr := b.StripAgentMention(latestMessage)
	ctxBuf.WriteString(cleanInstr)

	quote := thread.Locator.Quote
	if quote == "" {
		quote = thread.Anchor
	}
	var locHint strings.Builder
	if thread.Locator.Page > 0 {
		locHint.WriteString(fmt.Sprintf("（第 %d 页）", thread.Locator.Page))
	}
	if thread.Locator.CellRef != "" {
		locHint.WriteString(fmt.Sprintf("（单元格 %s）", thread.Locator.CellRef))
	}
	if thread.Locator.Context != "" && thread.Locator.Context != quote {
		locHint.WriteString("\n上下文段落：" + truncateRunes(thread.Locator.Context, 280))
	}

	turn := b.enqueueTurn(rec, &AgentTurn{
		FileID:      rec.ID,
		CommentID:   thread.ID,
		ReplyToID:   triggerReplyID,
		TriggerKind: "comment",
		Author:      author,
		Prompt:      ctxBuf.String(),
		Selection:   strings.TrimSpace(quote + locHint.String()),
		Mode:        "fork",
	}, isHost, false, "")
	return turn, nil
}

// DispatchBatchDocxComments handles top-ribbon "AI 处理批注" and "AI 总结修订" buttons:
// parses unresolved native word/comments.xml entries (or revisions), creates a tracking comment thread,
// and dispatches the structured batch job to OpenCode/Lawrence.
func (b *AgentBridge) DispatchBatchDocxComments(rec FileRecord, action, author string, isHost bool) (Comment, *AgentTurn, error) {
	if b == nil || !b.Enabled() {
		return Comment{}, nil, errors.New("opencode CLI not found or agent adapter disabled")
	}
	if strings.TrimSpace(author) == "" {
		author = "主办人"
	}
	action = strings.ToLower(strings.TrimSpace(action))
	if action == "" {
		action = "process_comments"
	}

	raw, _, err := b.store.ReadBytes(rec.ID)
	if err != nil {
		return Comment{}, nil, err
	}
	snap, err := ParseDocxSnapshot(raw)
	if err != nil {
		return Comment{}, nil, fmt.Errorf("failed to parse docx: %w", err)
	}

	var (
		threadBody   string
		extraContext strings.Builder
		triggerKind  = "batch_comments"
	)

	if action == "summarize_revisions" {
		triggerKind = "summarize_revisions"
		insCount, delCount := 0, 0
		extraContext.WriteString("以下是从原件提取的红线修订与未解决原生批注摘要（请仅总结回复在评论里，不要修改原件）：\n")
		for _, p := range snap.Paragraphs {
			if len(p.Ins) == 0 && len(p.Del) == 0 {
				continue
			}
			insCount += len(p.Ins)
			delCount += len(p.Del)
			if extraContext.Len() < 8000 {
				extraContext.WriteString(fmt.Sprintf("\n[第 %d 段] %s\n", p.Index, truncateRunes(p.Text, 180)))
				for _, r := range p.Ins {
					extraContext.WriteString(fmt.Sprintf("  + 新增(%s): %s\n", r.Author, truncateRunes(r.Text, 160)))
				}
				for _, r := range p.Del {
					extraContext.WriteString(fmt.Sprintf("  - 删除(%s): %s\n", r.Author, truncateRunes(r.Text, 160)))
				}
			}
		}
		openCmt := 0
		for _, c := range snap.Comments {
			if !c.Resolved {
				openCmt++
				if extraContext.Len() < 11000 {
					extraContext.WriteString(fmt.Sprintf("  [原生批注 #%s · %s] 锚定「%s」: %s\n", c.ID, c.Author, truncateRunes(c.AnchorQuote, 80), truncateRunes(c.Text, 200)))
				}
			}
		}
		threadBody = fmt.Sprintf("@%s 请汇总当前文档的修订与批注要点（共 %d 处新增、%d 处删除、%d 条未解决批注）", b.cfg.AgentName, insCount, delCount, openCmt)
	} else {
		var openComments []DocxComment
		for _, c := range snap.Comments {
			if !c.Resolved {
				openComments = append(openComments, c)
			}
		}
		if len(openComments) == 0 {
			return Comment{}, nil, errors.New("当前文档没有未解决的原生批注需要处理")
		}
		threadBody = fmt.Sprintf("@%s 请逐条处理文档中 %d 条未解决的原生批注，在原件中写入红线修订或纸面批注，并在本评论回复处理摘要。", b.cfg.AgentName, len(openComments))
		extraContext.WriteString(fmt.Sprintf("当前 .docx 共检测到 %d 条未解决原生批注（来自 word/comments.xml）：\n", len(openComments)))
		for i, c := range openComments {
			if i >= 45 {
				extraContext.WriteString(fmt.Sprintf("...（其余 %d 条请直接读取原件 word/comments.xml）\n", len(openComments)-i))
				break
			}
			extraContext.WriteString(fmt.Sprintf("%d. [批注 #%s | 作者: %s | 第 %d 段] 锚定原文：「%s」\n   批注内容：%s\n",
				i+1, c.ID, c.Author, c.ParaIndex, truncateRunes(c.AnchorQuote, 120), truncateRunes(c.Text, 300)))
		}
	}

	thread, err := b.store.AddCommentThread(rec.ID, author, "human", CommentLocator{
		Surface: string(rec.Kind),
		Quote:   fmt.Sprintf("文档级任务 · %s", rec.Name),
	}, threadBody)
	if err != nil {
		return Comment{}, nil, err
	}

	turn := b.enqueueTurn(rec, &AgentTurn{
		FileID:      rec.ID,
		CommentID:   thread.ID,
		TriggerKind: triggerKind,
		Author:      author,
		Prompt:      b.StripAgentMention(threadBody),
		Mode:        "fork",
	}, isHost, false, extraContext.String())
	return thread, turn, nil
}

func (b *AgentBridge) enqueueTurn(rec FileRecord, turn *AgentTurn, isHost bool, resetSession bool, extraPromptContext string) *AgentTurn {
	if strings.TrimSpace(turn.Author) == "" {
		turn.Author = "协作成员"
	}
	turn.ID = fmt.Sprintf("run-%d", time.Now().UnixNano())
	turn.Mode = "fork"
	turn.CreatedAtMs = time.Now().UnixMilli()

	canExecuteNow := isHost || b.cfg.AllowLAN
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

	if turn.CommentID != "" {
		initStep := []string{"正在连接 " + b.cfg.AgentName + "…"}
		if !canExecuteNow {
			initStep = []string{"等待主办人批准执行"}
		}
		b.store.UpdateCommentAIState(rec.ID, turn.CommentID, turn.Status, turn.ID, initStep, "")
	}

	if canExecuteNow {
		go b.executeTurn(turn, rec, resetSession, extraPromptContext)
	} else {
		b.broadcastRoomEvent(rec, "agent_approval_needed", turn.Author, fmt.Sprintf("%s 在评论中 @%s：%s", turn.Author, b.cfg.AgentName, truncateRunes(turn.Prompt, 36)))
	}
	return turn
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
		if turn.CommentID != "" {
			b.store.UpdateCommentAIState(turn.FileID, turn.CommentID, "rejected", turn.ID, nil, "主办人未批准本次执行")
		}
		writeJSON(w, http.StatusOK, turn)
		return
	}
	turn.Status = "running"
	b.mu.Unlock()

	if turn.CommentID != "" {
		b.store.UpdateCommentAIState(turn.FileID, turn.CommentID, "running", turn.ID, []string{"主办人已批准，正在处理…"}, "")
	}
	rec, ok := b.store.Get(turn.FileID)
	if !ok {
		writeJSON(w, http.StatusNotFound, map[string]any{"error": "file not found"})
		return
	}
	go b.executeTurn(turn, rec, false, "")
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

func buildStructuredPrompt(rec FileRecord, turn *AgentTurn, agentName string, extraContext string) string {
	var sb strings.Builder
	sb.WriteString("[LanOffice 内网文档评论协作模式 · 严格闭环与安全规则]\n")
	sb.WriteString("1. 你正在响应 LanOffice 文档右侧「评论」栏中的 @ 协作请求。你的文本回复会自动贴回当前「评论」线程。\n")
	sb.WriteString("2. 严禁调用任何外部消息发送工具（如 lawrence send / dm、飞书、微信、邮件外发接口），所有答复仅以本会话文本返回。\n")
	sb.WriteString("3. 请严格区分「评论」与「批注 / 修订」：\n")
	sb.WriteString("   - 若用户只是提问、要求解释条款、翻译或总结：请勿修改磁盘上的 Office 原件，直接用简洁清晰的中文回答即可。\n")
	sb.WriteString("   - 若用户要求修改条款、增删正文或添加正式批注：请直接原地编辑下方的绝对路径文件（对于 .docx，务必保留原有样式与编号，优先用 Python 标准库 zipfile/xml 原地修改，无需额外 pip 安装依赖；正文改动使用 Word 红线修订 <w:ins>/<w:del> 且作者标注为 `" + agentName + " (AI)`，必要时写入 `word/comments.xml` 正式批注，使修改与批注直接呈现在文档纸面上供用户微调）；修改完成后，在本会话文本中简明回复「已修改/已批注完成」及具体改动点。\n\n")
	sb.WriteString("目标文件名称: " + rec.Name + "\n")
	sb.WriteString("目标文件类型: " + string(rec.Kind) + "\n")
	sb.WriteString("目标文件绝对路径: " + rec.Path + "\n")
	sb.WriteString("发起成员: " + turn.Author + "\n")
	if turn.Selection != "" {
		sb.WriteString("\n评论锚定的原文片段/位置:\n```\n" + turn.Selection + "\n```\n")
	}
	if strings.TrimSpace(extraContext) != "" {
		sb.WriteString("\n附：已提取的文档结构信息:\n" + extraContext + "\n")
	}
	sb.WriteString("\n成员指令:\n" + turn.Prompt + "\n")
	return sb.String()
}

func (b *AgentBridge) executeTurn(turn *AgentTurn, rec FileRecord, resetSession bool, extraPromptContext string) {
	release := b.acquireTargetLock("office:"+rec.ID, func(ahead int) {
		b.appendStep(turn, rec, fmt.Sprintf("前方有 %d 条任务正在处理，排队等待上一条完成…", ahead))
	})
	defer release()

	// Re-fetch latest FileRecord after acquiring the per-file lock so this turn inherits
	// any DocSessionID created or on-disk version/hash written by the preceding queued turn.
	if freshRec, ok := b.store.Get(rec.ID); ok {
		rec = freshRec
	}

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
	defer cancel()

	b.emitAgentCursor(rec, "start", fmt.Sprintf("收到 %s 的评论指令，正在处理…", turn.Author))
	b.appendStep(turn, rec, "正在连接 "+b.cfg.AgentName+"…")

	// Snapshot initial file hash & version BEFORE running Agent so WatchLoop cannot swallow DocUpdated detection
	startHash := rec.SHA256
	startVer := rec.Version

	workDir := rec.WorkDir
	if strings.TrimSpace(workDir) == "" {
		workDir = b.store.OfficeDir()
	}

	args := []string{"run"}
	if b.ServerReachable() {
		args = append(args, "--attach", b.cfg.OpenCodeURL)
	}
	args = append(args, "--dir", workDir, "--format", "json")

	// Silent default "fork" session routing:
	// - Continue existing DocSessionID for this document if present and not reset.
	// - On first turn (or reset), silently fork from ParentSessionID or `--continue --fork` in workDir.
	// - If no prior session exists in workDir, transparently fall back to a fresh session without error.
	existingDocSID := rec.DocSessionID
	if resetSession {
		existingDocSID = ""
	}
	usedFork := false
	if existingDocSID != "" {
		args = append(args, "--session", existingDocSID)
	} else {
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

	promptText := buildStructuredPrompt(rec, turn, b.cfg.AgentName, extraPromptContext)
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
							b.appendStep(turn, rec, st)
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
	if err != nil && usedFork {
		// Silently fall back to a fresh session in workDir when no prior session exists to fork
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
		errShort := truncateRunes(msg, 400)
		b.mu.Lock()
		turn.Status = "error"
		turn.Error = errShort
		turn.FinishedAtMs = time.Now().UnixMilli()
		b.mu.Unlock()
		if turn.CommentID != "" {
			b.store.UpdateCommentAIState(rec.ID, turn.CommentID, "error", turn.ID, turn.Steps, errShort)
		}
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
			Mode:            "fork",
		})
		steps, replyText = b.exportLatestAssistant(sid)
	}
	if strings.TrimSpace(replyText) == "" {
		replyText = "已完成处理。"
	}

	// Immediately detect if the Agent modified the Office file on disk (Track Changes / native word/comments.xml)
	updatedRec, diskChanged := b.store.CheckDiskChange(rec.ID, "✦ "+b.cfg.AgentName)
	latestRec, hasLatest := b.store.Get(rec.ID)
	changed := diskChanged || (hasLatest && (latestRec.SHA256 != startHash || latestRec.Version > startVer))
	docVer := rec.Version
	if hasLatest && latestRec.Version > docVer {
		docVer = latestRec.Version
	}
	if diskChanged && updatedRec.Version > docVer {
		docVer = updatedRec.Version
	}

	b.mu.Lock()
	turn.SessionID = sid
	if len(steps) > len(turn.Steps) {
		turn.Steps = steps
	}
	turn.Reply = replyText
	turn.DocUpdated = changed
	turn.DocVersion = docVer
	turn.Status = "done"
	turn.FinishedAtMs = time.Now().UnixMilli()
	snap := *turn
	b.mu.Unlock()

	// Closed-loop writeback into the originating internal comment thread (referencing the triggering reply if any)
	if turn.CommentID != "" {
		var tgt ReplyTarget
		if turn.ReplyToID != "" {
			tgt = ReplyTarget{ReplyToID: turn.ReplyToID}
		}
		_, _, _ = b.store.AddCommentReply(rec.ID, turn.CommentID, b.cfg.AgentName, "agent", replyText, changed, docVer, tgt)
		b.store.UpdateCommentAIState(rec.ID, turn.CommentID, "done", turn.ID, turn.Steps, "")
	}

	doneMsg := "已在评论中回复"
	if changed {
		doneMsg = fmt.Sprintf("已更新原件与批注 (v%d)", docVer)
	}
	b.emitAgentCursor(rec, "done", doneMsg)
	b.publishRunEvent(turn.ID, map[string]any{"type": "done", "turn": snap})
}

func (b *AgentBridge) appendStep(turn *AgentTurn, rec FileRecord, step string) {
	step = strings.TrimSpace(step)
	if step == "" {
		return
	}
	b.mu.Lock()
	turn.Steps = append(turn.Steps, step)
	stepsCopy := append([]string(nil), turn.Steps...)
	b.mu.Unlock()
	if turn.CommentID != "" {
		b.store.UpdateCommentAIState(rec.ID, turn.CommentID, "running", turn.ID, stepsCopy, "")
	}
	b.publishRunEvent(turn.ID, map[string]any{"type": "step", "step": step})
}

type ocMessage struct {
	Info struct {
		Role string `json:"role"`
	} `json:"info"`
	Parts []struct {
		Type  string         `json:"type"`
		Text  string         `json:"text"`
		Tool  string         `json:"tool"`
		State map[string]any `json:"state"`
	} `json:"parts"`
}

func (b *AgentBridge) fetchSessionMessages(sessionID string) []ocMessage {
	// 1. Fast path: direct HTTP query to opencode serve (zero subprocess spawn, zero 128KB pipe truncation!)
	if b.ServerReachable() {
		u := fmt.Sprintf("%s/session/%s/message?limit=24", strings.TrimRight(b.cfg.OpenCodeURL, "/"), sessionID)
		c := &http.Client{Timeout: 6 * time.Second}
		if resp, err := c.Get(u); err == nil {
			defer resp.Body.Close()
			if resp.StatusCode == http.StatusOK {
				raw, err := io.ReadAll(io.LimitReader(resp.Body, 16<<20))
				if err == nil && len(raw) > 0 {
					var msgs []ocMessage
					if json.Unmarshal(raw, &msgs) == nil && len(msgs) > 0 {
						return msgs
					}
				}
			}
		}
	}

	// 2. Fallback: write `opencode export` to a regular temp file (avoids Node/Bun 128KB stdout pipe truncation!)
	tmp, err := os.CreateTemp("", "lanoffice-oc-export-*.json")
	if err != nil {
		return nil
	}
	tmpPath := tmp.Name()
	defer os.Remove(tmpPath)

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, b.binPath, "export", sessionID)
	cmd.Stdout = tmp
	err = cmd.Run()
	_ = tmp.Close()
	if err != nil {
		return nil
	}
	out, err := os.ReadFile(tmpPath)
	if err != nil || len(out) == 0 {
		return nil
	}
	var doc struct {
		Messages []ocMessage `json:"messages"`
	}
	if json.Unmarshal(out, &doc) != nil {
		return nil
	}
	return doc.Messages
}

func (b *AgentBridge) exportLatestAssistant(sessionID string) ([]string, string) {
	messages := b.fetchSessionMessages(sessionID)
	if len(messages) == 0 {
		return nil, ""
	}
	// Collect all assistant messages belonging to the latest turn (back until the last user message)
	startIdx := len(messages) - 1
	for startIdx >= 0 && messages[startIdx].Info.Role != "user" {
		startIdx--
	}
	startIdx++
	var steps []string
	var lastTexts []string
	for i := startIdx; i < len(messages); i++ {
		m := messages[i]
		if m.Info.Role != "assistant" {
			continue
		}
		var msgTexts []string
		for _, p := range m.Parts {
			switch p.Type {
			case "text":
				if t := strings.TrimSpace(p.Text); t != "" {
					msgTexts = append(msgTexts, t)
				}
			case "tool":
				label := p.Tool
				if title, _ := p.State["title"].(string); title != "" {
					label = fmt.Sprintf("%s: %s", p.Tool, truncateRunes(title, 44))
				} else if inp, ok := p.State["input"].(map[string]any); ok {
					if desc, _ := inp["description"].(string); desc != "" {
						label = fmt.Sprintf("%s: %s", p.Tool, truncateRunes(desc, 44))
					}
				}
				if label != "" {
					steps = append(steps, "调用工具 · "+label)
				}
			}
		}
		if len(msgTexts) > 0 {
			lastTexts = msgTexts
		}
	}
	return steps, strings.Join(lastTexts, "\n\n")
}

// RunStudioPrompt executes an OpenCode/Lawrence turn for any of the 7 Artifacts Studio editors
// using silent default --fork (reusing the artifact's forked session across follow-up turns)
// and streams live tool progress via onStep.
func (b *AgentBridge) RunStudioPrompt(artifactID, workDir, prompt string, onStep func(string)) (string, string, error) {
	if b == nil || !b.Enabled() {
		return "", "", errors.New("opencode CLI not found or agent adapter disabled")
	}
	if strings.TrimSpace(workDir) == "" {
		workDir = b.store.OfficeDir()
	}

	lockKey := "studio:" + strings.TrimSpace(artifactID)
	if lockKey == "studio:" {
		lockKey = "studio-dir:" + workDir
	}
	release := b.acquireTargetLock(lockKey, func(ahead int) {
		if onStep != nil {
			onStep(fmt.Sprintf("前方有 %d 条任务正在处理，排队等待上一条完成…", ahead))
		}
	})
	defer release()

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
	defer cancel()

	var sb strings.Builder
	sb.WriteString("[LanOffice 自研轻协作工坊 · 评论协同与安全规则]\n")
	sb.WriteString("1. 你正在响应 LanOffice 轻协作工坊（Docs/Sheets/Slides/Design/Whiteboard/DesignSystem/Verify）中的评论协同请求。\n")
	sb.WriteString("2. 严禁调用任何外部消息发送工具（如 lawrence send / dm、飞书、微信、邮件外发接口），所有答复仅以本会话文本返回，LanOffice 会自动把你的回复贴回该条评论线程。\n")
	sb.WriteString("3. 若用户仅提问或咨询，请勿改动磁盘文件；若用户要求修改内容/设计/表格/幻灯片/白板，请直接原地编辑目标产物目录中的文件（LanOffice 文件监听会自动实时刷新所有在线成员的浏览器），随后用简洁中文说明改动点。\n\n")
	sb.WriteString(prompt)
	fullPrompt := sb.String()

	b.mu.RLock()
	existingSID := b.studioSessions[artifactID]
	b.mu.RUnlock()

	args := []string{"run"}
	if b.ServerReachable() {
		args = append(args, "--attach", b.cfg.OpenCodeURL)
	}
	args = append(args, "--dir", workDir, "--format", "json")
	usedFork := false
	if existingSID != "" {
		args = append(args, "--session", existingSID)
	} else {
		args = append(args, "--continue", "--fork")
		usedFork = true
	}
	args = append(args, fullPrompt)

	runOne := func(cmdArgs []string) (string, string, error) {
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
		go func() {
			tk := time.NewTicker(1500 * time.Millisecond)
			defer tk.Stop()
			lastCnt := 0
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
					if len(steps) > lastCnt {
						for _, st := range steps[lastCnt:] {
							if onStep != nil {
								onStep(st)
							}
						}
						lastCnt = len(steps)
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

	sid, errText, err := runOne(args)
	if err != nil && usedFork {
		fallbackArgs := []string{"run"}
		if b.ServerReachable() {
			fallbackArgs = append(fallbackArgs, "--attach", b.cfg.OpenCodeURL)
		}
		fallbackArgs = append(fallbackArgs, "--dir", workDir, "--format", "json", fullPrompt)
		sid, errText, err = runOne(fallbackArgs)
	}
	if err != nil {
		msg := err.Error()
		if errText != "" {
			msg = errText
		}
		return "", sid, errors.New(truncateRunes(msg, 400))
	}

	var reply string
	if sid != "" {
		b.mu.Lock()
		b.studioSessions[artifactID] = sid
		b.mu.Unlock()
		_, reply = b.exportLatestAssistant(sid)
	}
	if strings.TrimSpace(reply) == "" {
		reply = "已完成处理。"
	}
	return reply, sid, nil
}

func truncateRunes(s string, max int) string {
	r := []rune(s)
	if len(r) <= max {
		return s
	}
	return string(r[:max]) + "…"
}
