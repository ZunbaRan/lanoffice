package apps

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"time"
)

// DeskDocSummary represents a mounted workspace Office document or Studio visual artifact
// belonging to an Owner's active workspace, displayed as a card on Lawrence's Desk.
type DeskDocSummary struct {
	ID          string `json:"id"`
	Title       string `json:"title"`
	Kind        string `json:"kind"`   // "docs" | "pdf" | "slides" | "sheets" | "whiteboard" | "design" | ...
	Family      string `json:"family"` // "office" | "studio"
	OpenURL     string `json:"open_url"`
	UpdatedAtMs int64  `json:"updated_at_ms,omitempty"`
}

// DeskMoment captures one concise, human-language milestone (never raw console logs).
type DeskMoment struct {
	AtMs   int64  `json:"at_ms"`
	Phase  string `json:"phase"`
	TextEN string `json:"text_en"`
	TextZH string `json:"text_zh"`
}

// DeskPresenceState describes what an Owner's Lawrence instance is currently doing in human language.
type DeskPresenceState struct {
	Phase         string       `json:"phase"` // "idle" | "thinking" | "browsing" | "reading" | "writing" | "searching"
	Busy          bool         `json:"busy"`
	StatusEN      string       `json:"status_en"`
	StatusZH      string       `json:"status_zh"`
	DetailEN      string       `json:"detail_en,omitempty"`
	DetailZH      string       `json:"detail_zh,omitempty"`
	ActiveBrowser bool         `json:"active_browser"`
	BrowserAction string       `json:"browser_action,omitempty"`
	UpdatedAtMs   int64        `json:"updated_at_ms"`
	RecentMoments []DeskMoment `json:"recent_moments,omitempty"`
}

func defaultIdlePresence() DeskPresenceState {
	return DeskPresenceState{
		Phase:    "idle",
		Busy:     false,
		StatusEN: "At the desk — all caught up and ready whenever you need.",
		StatusZH: "案头一切就绪，随时待命。",
	}
}

type contactVaultCacheEntry struct {
	vaultKey  string
	expiresAt time.Time
}

// DeskPresenceMonitor subscribes to OpenCode's live event stream (:4096/event), maps each
// session strictly to its Owner Vault via Lawrence Daemon (:19020) & Whitelist (:19000),
// and translates tool calls into warm, console-free human status updates.
type DeskPresenceMonitor struct {
	store    *Store
	resolver *OwnerResolver

	mu               sync.RWMutex
	states           map[string]*DeskPresenceState // vaultKey -> live presence
	sessionToVault   map[string]string             // opencode sessionID -> vaultKey
	dirToVault       map[string]string             // workspaceDir -> vaultKey (only when uniquely owned)
	contactCache     map[int]contactVaultCacheEntry
	lastRouteRefresh time.Time
	started          bool
	stopCh           chan struct{}
}

func NewDeskPresenceMonitor(store *Store, resolver *OwnerResolver) *DeskPresenceMonitor {
	return &DeskPresenceMonitor{
		store:          store,
		resolver:       resolver,
		states:         map[string]*DeskPresenceState{},
		sessionToVault: map[string]string{},
		dirToVault:     map[string]string{},
		contactCache:   map[int]contactVaultCacheEntry{},
		stopCh:         make(chan struct{}),
	}
}

func (m *DeskPresenceMonitor) Start() {
	m.mu.Lock()
	if m.started {
		m.mu.Unlock()
		return
	}
	m.started = true
	m.mu.Unlock()

	go m.sseLoop()
	go m.idleDecayLoop()
}

func (m *DeskPresenceMonitor) Stop() {
	m.mu.Lock()
	if !m.started {
		m.mu.Unlock()
		return
	}
	m.started = false
	close(m.stopCh)
	m.mu.Unlock()
}

// Snapshot returns the current human-readable presence state for a specific Owner Vault.
func (m *DeskPresenceMonitor) Snapshot(meta VaultMeta) DeskPresenceState {
	m.ensureRoutingFresh(false)
	m.mu.RLock()
	st, ok := m.states[meta.VaultKey]
	var cp DeskPresenceState
	if ok && st != nil {
		cp = *st
		cp.RecentMoments = append([]DeskMoment(nil), st.RecentMoments...)
	}
	m.mu.RUnlock()

	if !ok {
		cp = defaultIdlePresence()
		if moments := m.seedRecentMomentsFromSession(meta.ActiveBinding.SessionID); len(moments) > 0 {
			cp.RecentMoments = moments
			m.mu.Lock()
			if _, exists := m.states[meta.VaultKey]; !exists {
				initCopy := cp
				m.states[meta.VaultKey] = &initCopy
			}
			m.mu.Unlock()
		}
	}
	return cp
}

func (m *DeskPresenceMonitor) idleDecayLoop() {
	tk := time.NewTicker(4 * time.Second)
	defer tk.Stop()
	for {
		select {
		case <-m.stopCh:
			return
		case <-tk.C:
			now := time.Now().UnixMilli()
			var decayed []string
			m.mu.Lock()
			for vk, st := range m.states {
				if st != nil && st.Busy && now-st.UpdatedAtMs > 28000 {
					idle := defaultIdlePresence()
					st.Phase = idle.Phase
					st.Busy = false
					st.StatusEN = idle.StatusEN
					st.StatusZH = idle.StatusZH
					st.DetailEN = ""
					st.DetailZH = ""
					st.ActiveBrowser = false
					st.BrowserAction = ""
					st.UpdatedAtMs = now
					decayed = append(decayed, vk)
				}
			}
			m.mu.Unlock()
			for _, vk := range decayed {
				m.broadcastPresence(vk)
			}
		}
	}
}

func (m *DeskPresenceMonitor) sseLoop() {
	if m.resolver == nil || strings.TrimSpace(m.resolver.OpenCodeURL) == "" {
		return
	}
	streamURL := strings.TrimRight(m.resolver.OpenCodeURL, "/") + "/event"
	for {
		select {
		case <-m.stopCh:
			return
		default:
		}
		m.consumeOpenCodeSSE(streamURL)
		select {
		case <-m.stopCh:
			return
		case <-time.After(3 * time.Second):
		}
	}
}

func (m *DeskPresenceMonitor) consumeOpenCodeSSE(streamURL string) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go func() {
		select {
		case <-m.stopCh:
			cancel()
		case <-ctx.Done():
		}
	}()

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, streamURL, nil)
	if err != nil {
		return
	}
	req.Header.Set("Accept", "text/event-stream")
	client := &http.Client{Timeout: 0}
	resp, err := client.Do(req)
	if err != nil {
		return
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return
	}

	sc := bufio.NewScanner(resp.Body)
	sc.Buffer(make([]byte, 64*1024), 2*1024*1024)
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		if !strings.HasPrefix(line, "data:") {
			continue
		}
		raw := strings.TrimSpace(strings.TrimPrefix(line, "data:"))
		if raw == "" || !strings.HasPrefix(raw, "{") {
			continue
		}
		m.handleRawEvent([]byte(raw))
	}
}

func (m *DeskPresenceMonitor) handleRawEvent(raw []byte) {
	var ev struct {
		Type       string          `json:"type"`
		Properties json.RawMessage `json:"properties"`
	}
	if json.Unmarshal(raw, &ev) != nil || ev.Type == "" {
		return
	}

	switch ev.Type {
	case "session.idle":
		var p struct {
			SessionID string `json:"sessionID"`
		}
		if json.Unmarshal(ev.Properties, &p) == nil && p.SessionID != "" {
			if vk := m.vaultForSession(p.SessionID); vk != "" {
				m.markIdle(vk)
			}
		}

	case "session.status":
		var p struct {
			SessionID string `json:"sessionID"`
			Status    struct {
				Type string `json:"type"`
			} `json:"status"`
		}
		if json.Unmarshal(ev.Properties, &p) == nil && p.SessionID != "" {
			if vk := m.vaultForSession(p.SessionID); vk != "" {
				if p.Status.Type == "idle" {
					m.markIdle(vk)
				} else if p.Status.Type == "busy" {
					m.recordActivity(vk, "thinking", "Thinking through your request…", "正在梳理思路与处理你的请求…", "", "", false, "", false)
				}
			}
		}

	case "message.part.updated":
		var p struct {
			Part struct {
				SessionID string         `json:"sessionID"`
				Type      string         `json:"type"`
				Tool      string         `json:"tool"`
				Text      string         `json:"text"`
				State     map[string]any `json:"state"`
			} `json:"part"`
		}
		if json.Unmarshal(ev.Properties, &p) != nil || p.Part.SessionID == "" {
			return
		}
		vk := m.vaultForSession(p.Part.SessionID)
		if vk == "" {
			return
		}
		switch p.Part.Type {
		case "reasoning":
			m.recordActivity(vk, "thinking", "Thinking and weighing details…", "正在思考与研判细节…", "", "", false, "", false)
		case "tool":
			statusStr, _ := p.Part.State["status"].(string)
			titleStr, _ := p.Part.State["title"].(string)
			inp, _ := p.Part.State["input"].(map[string]any)
			tr := TranslateHumanToolActivity(p.Part.Tool, titleStr, inp)
			addMoment := statusStr == "completed" || statusStr == "running"
			m.recordActivity(vk, tr.Phase, tr.StatusEN, tr.StatusZH, tr.DetailEN, tr.DetailZH, tr.ActiveBrowser, tr.BrowserAction, addMoment)
		case "text":
			if strings.TrimSpace(p.Part.Text) != "" {
				m.recordActivity(vk, "writing", "Composing reply…", "正在整理答复…", "", "", false, "", false)
			}
		}
	}
}

func (m *DeskPresenceMonitor) markIdle(vk string) {
	now := time.Now().UnixMilli()
	idle := defaultIdlePresence()
	m.mu.Lock()
	st, ok := m.states[vk]
	if !ok || st == nil {
		st = &DeskPresenceState{}
		m.states[vk] = st
	}
	st.Phase = idle.Phase
	st.Busy = false
	st.StatusEN = idle.StatusEN
	st.StatusZH = idle.StatusZH
	st.DetailEN = ""
	st.DetailZH = ""
	st.ActiveBrowser = false
	st.BrowserAction = ""
	st.UpdatedAtMs = now
	m.mu.Unlock()
	m.broadcastPresence(vk)
}

func (m *DeskPresenceMonitor) recordActivity(vk, phase, statusEN, statusZH, detailEN, detailZH string, activeBrowser bool, browserAct string, logMoment bool) {
	now := time.Now().UnixMilli()
	m.mu.Lock()
	st, ok := m.states[vk]
	if !ok || st == nil {
		st = &DeskPresenceState{}
		m.states[vk] = st
	}
	st.Phase = phase
	st.Busy = true
	st.StatusEN = statusEN
	st.StatusZH = statusZH
	st.DetailEN = detailEN
	st.DetailZH = detailZH
	st.ActiveBrowser = activeBrowser
	st.BrowserAction = browserAct
	st.UpdatedAtMs = now

	if logMoment && statusEN != "" {
		cleanEN := strings.TrimSuffix(statusEN, "…")
		cleanZH := strings.TrimSuffix(statusZH, "…")
		dup := false
		for i := 0; i < len(st.RecentMoments) && i < 3; i++ {
			if st.RecentMoments[i].TextEN == cleanEN && now-st.RecentMoments[i].AtMs < 60000 {
				dup = true
				break
			}
		}
		if !dup {
			moment := DeskMoment{
				AtMs:   now,
				Phase:  phase,
				TextEN: cleanEN,
				TextZH: cleanZH,
			}
			st.RecentMoments = append([]DeskMoment{moment}, st.RecentMoments...)
			if len(st.RecentMoments) > 6 {
				st.RecentMoments = st.RecentMoments[:6]
			}
		}
	}
	m.mu.Unlock()
	m.broadcastPresence(vk)
}

func (m *DeskPresenceMonitor) broadcastPresence(vk string) {
	if m.store == nil {
		return
	}
	m.mu.RLock()
	st, ok := m.states[vk]
	var cp DeskPresenceState
	if ok && st != nil {
		cp = *st
		cp.RecentMoments = append([]DeskMoment(nil), st.RecentMoments...)
	}
	m.mu.RUnlock()
	if !ok {
		return
	}
	m.store.Broadcast(vk, "desk", map[string]any{
		"type":     "desk_presence",
		"app_id":   "desk",
		"presence": cp,
	})
}

func (m *DeskPresenceMonitor) vaultForSession(sessionID string) string {
	sessionID = strings.TrimSpace(sessionID)
	if sessionID == "" {
		return ""
	}
	m.mu.RLock()
	vk := m.sessionToVault[sessionID]
	m.mu.RUnlock()
	if vk != "" {
		return vk
	}
	m.ensureRoutingFresh(true)
	m.mu.RLock()
	vk = m.sessionToVault[sessionID]
	m.mu.RUnlock()
	return vk
}

func (m *DeskPresenceMonitor) ensureRoutingFresh(force bool) {
	m.mu.RLock()
	fresh := !force && time.Since(m.lastRouteRefresh) < 6*time.Second
	m.mu.RUnlock()
	if fresh {
		return
	}

	s2v := map[string]string{}
	dirOwners := map[string]string{}
	dirAmbiguous := map[string]bool{}

	recordDir := func(dir, vk string) {
		dir = strings.TrimSpace(dir)
		if dir == "" || vk == "" || dirAmbiguous[dir] {
			return
		}
		if prev, exists := dirOwners[dir]; exists && prev != vk {
			delete(dirOwners, dir)
			dirAmbiguous[dir] = true
			return
		}
		dirOwners[dir] = vk
	}

	// 1. Seed from existing Owner Vault bindings
	if m.store != nil {
		for _, v := range m.store.ListVaults() {
			if sid := strings.TrimSpace(v.ActiveBinding.SessionID); sid != "" {
				s2v[sid] = v.VaultKey
			}
			recordDir(v.ActiveBinding.WorkspaceDir, v.VaultKey)
		}
	}

	// 2. Query Lawrence Daemon /api/threads to map all active channel threads to their Owner Vaults
	if m.resolver != nil && m.resolver.DaemonURL != "" {
		u := m.resolver.DaemonURL + "/api/threads?limit=80"
		if resp, err := m.resolver.HTTPClient.Get(u); err == nil {
			var payload struct {
				Threads []struct {
					ThreadID    string `json:"threadId"`
					ContactID   int    `json:"contactId"`
					IsGroup     bool   `json:"isGroup"`
					SessionID   string `json:"sessionId"`
					WorkspaceID string `json:"workspaceId"`
				} `json:"threads"`
			}
			_ = json.NewDecoder(io.LimitReader(resp.Body, 4<<20)).Decode(&payload)
			_ = resp.Body.Close()

			for _, th := range payload.Threads {
				if th.IsGroup || th.SessionID == "" || th.ContactID <= 0 {
					continue
				}
				vk := m.cachedVaultForContact(th.ContactID, th.ThreadID)
				if vk != "" {
					s2v[th.SessionID] = vk
				}
			}
		}
	}

	// 3. Query OpenCode /session to propagate Owner Vault attribution to --fork child sessions
	if m.resolver != nil && m.resolver.OpenCodeURL != "" {
		u := m.resolver.OpenCodeURL + "/session"
		if resp, err := m.resolver.HTTPClient.Get(u); err == nil {
			var list []struct {
				ID        string `json:"id"`
				ParentID  string `json:"parentID"`
				Directory string `json:"directory"`
			}
			_ = json.NewDecoder(io.LimitReader(resp.Body, 4<<20)).Decode(&list)
			_ = resp.Body.Close()
			for _, s := range list {
				if s.ID == "" || s2v[s.ID] != "" {
					continue
				}
				if s.ParentID != "" && s2v[s.ParentID] != "" {
					s2v[s.ID] = s2v[s.ParentID]
				} else if dir := strings.TrimSpace(s.Directory); dir != "" && dirOwners[dir] != "" {
					s2v[s.ID] = dirOwners[dir]
				}
			}
		}
	}

	m.mu.Lock()
	for k, v := range s2v {
		m.sessionToVault[k] = v
	}
	m.dirToVault = dirOwners
	m.lastRouteRefresh = time.Now()
	m.mu.Unlock()
}

func (m *DeskPresenceMonitor) cachedVaultForContact(contactID int, threadID string) string {
	now := time.Now()
	m.mu.RLock()
	if ent, ok := m.contactCache[contactID]; ok && now.Before(ent.expiresAt) {
		m.mu.RUnlock()
		return ent.vaultKey
	}
	m.mu.RUnlock()

	res := m.resolver.Resolve(CallerContext{ContactID: contactID, ThreadID: threadID})
	vk := res.VaultKey
	m.mu.Lock()
	m.contactCache[contactID] = contactVaultCacheEntry{
		vaultKey:  vk,
		expiresAt: now.Add(30 * time.Second),
	}
	m.mu.Unlock()
	return vk
}

func (m *DeskPresenceMonitor) seedRecentMomentsFromSession(sessionID string) []DeskMoment {
	sessionID = strings.TrimSpace(sessionID)
	if sessionID == "" || m.resolver == nil || m.resolver.OpenCodeURL == "" {
		return nil
	}
	u := fmt.Sprintf("%s/session/%s/message?limit=4", strings.TrimRight(m.resolver.OpenCodeURL, "/"), url.PathEscape(sessionID))
	resp, err := m.resolver.HTTPClient.Get(u)
	if err != nil {
		return nil
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil
	}
	var msgs []struct {
		Info struct {
			Time struct {
				Created int64 `json:"created"`
			} `json:"time"`
		} `json:"info"`
		Parts []struct {
			Type  string         `json:"type"`
			Tool  string         `json:"tool"`
			State map[string]any `json:"state"`
		} `json:"parts"`
	}
	if json.NewDecoder(io.LimitReader(resp.Body, 2<<20)).Decode(&msgs) != nil {
		return nil
	}
	var moments []DeskMoment
	for i := len(msgs) - 1; i >= 0 && len(moments) < 4; i-- {
		ts := msgs[i].Info.Time.Created
		if ts <= 0 {
			ts = time.Now().UnixMilli()
		}
		for j := len(msgs[i].Parts) - 1; j >= 0 && len(moments) < 4; j-- {
			pt := msgs[i].Parts[j]
			if pt.Type != "tool" {
				continue
			}
			titleStr, _ := pt.State["title"].(string)
			inp, _ := pt.State["input"].(map[string]any)
			tr := TranslateHumanToolActivity(pt.Tool, titleStr, inp)
			txtEN := strings.TrimSuffix(tr.StatusEN, "…")
			txtZH := strings.TrimSuffix(tr.StatusZH, "…")
			if len(moments) > 0 && moments[len(moments)-1].TextEN == txtEN {
				continue
			}
			moments = append(moments, DeskMoment{
				AtMs:   ts,
				Phase:  tr.Phase,
				TextEN: txtEN,
				TextZH: txtZH,
			})
		}
	}
	return moments
}

// HumanActivityTranslation is the clean, console-free output of TranslateHumanToolActivity.
type HumanActivityTranslation struct {
	Phase         string
	StatusEN      string
	StatusZH      string
	DetailEN      string
	DetailZH      string
	ActiveBrowser bool
	BrowserAction string
}

var urlExtractRe = regexp.MustCompile(`https?://[^\s"'<>]+`)

// TranslateHumanToolActivity translates a raw OpenCode tool invocation into natural assistant language,
// intentionally stripping all bash commands, CLI flags, tokens, and filesystem paths.
func TranslateHumanToolActivity(toolName, title string, input map[string]any) HumanActivityTranslation {
	tn := strings.ToLower(strings.TrimSpace(toolName))
	cmdStr, _ := input["command"].(string)
	filePath, _ := input["filePath"].(string)
	if filePath == "" {
		filePath, _ = input["path"].(string)
	}
	rawURL, _ := input["url"].(string)
	if rawURL == "" && cmdStr != "" {
		rawURL = urlExtractRe.FindString(cmdStr)
	}
	domain := cleanDomainLabel(rawURL)

	if tn == "bash" || strings.HasSuffix(tn, "bash") || strings.Contains(tn, "shell") {
		lc := strings.ToLower(cmdStr)
		switch {
		case strings.Contains(lc, "agent-browser"):
			switch {
			case strings.Contains(lc, " open ") || strings.Contains(lc, " goto ") || strings.Contains(lc, " navigate "):
				if domain != "" {
					return HumanActivityTranslation{
						Phase: "browsing", ActiveBrowser: true, BrowserAction: "open",
						StatusEN: "Opening webpage · " + domain + "…",
						StatusZH: "正在打开网页 · " + domain + "…",
					}
				}
				return HumanActivityTranslation{
					Phase: "browsing", ActiveBrowser: true, BrowserAction: "open",
					StatusEN: "Opening browser page…",
					StatusZH: "正在打开浏览器页面…",
				}
			case strings.Contains(lc, " fill ") || strings.Contains(lc, " type "):
				return HumanActivityTranslation{
					Phase: "browsing", ActiveBrowser: true, BrowserAction: "type",
					StatusEN: "Filling in form fields on webpage…",
					StatusZH: "正在网页中输入内容…",
				}
			case strings.Contains(lc, " click ") || strings.Contains(lc, " select "):
				return HumanActivityTranslation{
					Phase: "browsing", ActiveBrowser: true, BrowserAction: "click",
					StatusEN: "Navigating and clicking on webpage…",
					StatusZH: "正在点击浏览网页内容…",
				}
			case strings.Contains(lc, " scroll"):
				return HumanActivityTranslation{
					Phase: "browsing", ActiveBrowser: true, BrowserAction: "scroll",
					StatusEN: "Scrolling through webpage…",
					StatusZH: "正在翻阅浏览网页页面…",
				}
			default:
				return HumanActivityTranslation{
					Phase: "browsing", ActiveBrowser: true, BrowserAction: "read",
					StatusEN: "Reading webpage information…",
					StatusZH: "正在提取网页上的信息…",
				}
			}

		case strings.Contains(lc, "lanoffice"):
			switch {
			case strings.Contains(lc, " check ") || strings.Contains(lc, " delta ") || strings.Contains(lc, " inspect "):
				return HumanActivityTranslation{
					Phase:    "reading",
					StatusEN: "Reviewing latest document comments & edits…",
					StatusZH: "正在查看文档的最新批注与修订…",
				}
			case strings.Contains(lc, " capture ") || strings.Contains(lc, " screenshot "):
				return HumanActivityTranslation{
					Phase:    "writing",
					StatusEN: "Preparing a visual preview snapshot…",
					StatusZH: "正在生成高清预览图…",
				}
			default:
				return HumanActivityTranslation{
					Phase:    "writing",
					StatusEN: "Organizing collaborative document workspace…",
					StatusZH: "正在准备协作文档与画布…",
				}
			}

		case strings.Contains(lc, "artifacts-app"):
			switch {
			case strings.Contains(lc, "calendar"):
				return HumanActivityTranslation{
					Phase:    "writing",
					StatusEN: "Updating your calendar schedule…",
					StatusZH: "正在核对与更新你的日程表…",
				}
			case strings.Contains(lc, "subscriptions"):
				return HumanActivityTranslation{
					Phase:    "writing",
					StatusEN: "Compiling subscription intelligence briefing…",
					StatusZH: "正在整理订阅追踪简报…",
				}
			case strings.Contains(lc, "form"):
				return HumanActivityTranslation{
					Phase:    "writing",
					StatusEN: "Preparing an interactive form card…",
					StatusZH: "正在准备交互表单卡片…",
				}
			default:
				return HumanActivityTranslation{
					Phase:    "writing",
					StatusEN: "Syncing personal workspace items…",
					StatusZH: "正在同步你的个人工作台数据…",
				}
			}

		case strings.Contains(lc, "lawrence schedule"):
			return HumanActivityTranslation{
				Phase:    "writing",
				StatusEN: "Setting up recurring scheduled reminder…",
				StatusZH: "正在配置定时追踪任务…",
			}

		case strings.Contains(lc, ".docx") || strings.Contains(lc, "redline"):
			return HumanActivityTranslation{
				Phase:    "writing",
				StatusEN: "Reviewing and redlining Word document…",
				StatusZH: "正在审校与修订 Word 文书…",
			}
		}

		return HumanActivityTranslation{
			Phase:    "thinking",
			StatusEN: "Working through materials in the workspace…",
			StatusZH: "正在案头整理与核对材料…",
		}
	}

	switch {
	case tn == "read" || strings.HasSuffix(tn, "read_file"):
		base := cleanFileBase(filePath)
		if base != "" {
			return HumanActivityTranslation{
				Phase:    "reading",
				StatusEN: "Reading " + base + "…",
				StatusZH: "正在翻阅《" + base + "》…",
			}
		}
		return HumanActivityTranslation{
			Phase:    "reading",
			StatusEN: "Reading reference document…",
			StatusZH: "正在翻阅案头参考文件…",
		}

	case tn == "edit" || tn == "write" || strings.Contains(tn, "patch"):
		base := cleanFileBase(filePath)
		if base != "" {
			return HumanActivityTranslation{
				Phase:    "writing",
				StatusEN: "Drafting & updating " + base + "…",
				StatusZH: "正在起草与修订《" + base + "》…",
			}
		}
		return HumanActivityTranslation{
			Phase:    "writing",
			StatusEN: "Drafting document updates…",
			StatusZH: "正在起草与更新文稿…",
		}

	case tn == "glob" || tn == "grep" || strings.Contains(tn, "search") || strings.Contains(tn, "webfetch") || strings.HasPrefix(tn, "mcp") || strings.Contains(tn, "wl-mcp"):
		if domain != "" {
			return HumanActivityTranslation{
				Phase:    "searching",
				StatusEN: "Looking up reference on " + domain + "…",
				StatusZH: "正在查阅外部资料 · " + domain + "…",
			}
		}
		return HumanActivityTranslation{
			Phase:    "searching",
			StatusEN: "Searching references and precedents…",
			StatusZH: "正在检索相关资料与依据…",
		}

	case tn == "skill":
		return HumanActivityTranslation{
			Phase:    "thinking",
			StatusEN: "Consulting domain playbook…",
			StatusZH: "正在调阅专业作业规范…",
		}
	}

	return HumanActivityTranslation{
		Phase:    "thinking",
		StatusEN: "Working on your request…",
		StatusZH: "正在处理你的事项…",
	}
}

func cleanDomainLabel(raw string) string {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return ""
	}
	u, err := url.Parse(raw)
	if err != nil || u.Host == "" {
		return ""
	}
	return u.Hostname()
}

func cleanFileBase(p string) string {
	p = strings.TrimSpace(p)
	if p == "" {
		return ""
	}
	b := filepath.Base(p)
	if b == "." || b == "/" || strings.HasPrefix(b, ".") {
		return ""
	}
	if len([]rune(b)) > 36 {
		r := []rune(b)
		return string(r[:34]) + "…"
	}
	return b
}
