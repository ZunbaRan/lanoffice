package apps

import (
	"bufio"
	"bytes"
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
	"sync/atomic"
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

type presenceBroadcastThrottle struct {
	sig    string
	sentMs int64
}

// DeskPresenceMonitor subscribes to OpenCode's live event stream (:4096/event), maps each
// 1:1 session strictly to its Owner Vault via Lawrence Daemon (:19020) & Whitelist (:19000),
// ignores group-thread sessions via O(1) negative caching, and translates tool calls into
// warm, console-free human status updates.
type DeskPresenceMonitor struct {
	store    *Store
	resolver *OwnerResolver

	mu               sync.RWMutex
	states           map[string]*DeskPresenceState  // vaultKey -> live presence
	busySessions     map[string]map[string]int64    // vaultKey -> (sessionID -> lastEventAtMs)
	lastBroadcast    map[string]presenceBroadcastThrottle
	seedAttempted    map[string]time.Time           // vaultKey -> last seed check
	sessionToVault   map[string]string              // opencode sessionID -> vaultKey
	unmappedSessions map[string]time.Time           // negative cache (e.g. group threads) -> retryAt
	dirToVault       map[string]string              // workspaceDir -> vaultKey (only when uniquely 1:1 owned)
	contactCache     map[int]contactVaultCacheEntry
	lastRouteRefresh time.Time
	refreshInFlight  atomic.Bool
	started          bool
	stopCh           chan struct{}
}

func NewDeskPresenceMonitor(store *Store, resolver *OwnerResolver) *DeskPresenceMonitor {
	return &DeskPresenceMonitor{
		store:            store,
		resolver:         resolver,
		states:           map[string]*DeskPresenceState{},
		busySessions:     map[string]map[string]int64{},
		lastBroadcast:    map[string]presenceBroadcastThrottle{},
		seedAttempted:    map[string]time.Time{},
		sessionToVault:   map[string]string{},
		unmappedSessions: map[string]time.Time{},
		dirToVault:       map[string]string{},
		contactCache:     map[int]contactVaultCacheEntry{},
		stopCh:           make(chan struct{}),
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
	m.triggerRoutingRefreshAsync(false)

	m.mu.RLock()
	st, ok := m.states[meta.VaultKey]
	var cp DeskPresenceState
	if ok && st != nil {
		cp = *st
		cp.RecentMoments = append([]DeskMoment(nil), st.RecentMoments...)
	}
	lastSeed := m.seedAttempted[meta.VaultKey]
	m.mu.RUnlock()

	if !ok {
		cp = defaultIdlePresence()
		if time.Since(lastSeed) > 30*time.Second {
			m.mu.Lock()
			m.seedAttempted[meta.VaultKey] = time.Now()
			m.mu.Unlock()

			moments := m.seedRecentMomentsFromSession(meta.ActiveBinding.SessionID)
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

// idleDecayLoop clears stale busy sessions only after 3 minutes of total silence (protecting against
// dropped OpenCode SSE idle events without prematurely marking long builds/downloads as idle).
func (m *DeskPresenceMonitor) idleDecayLoop() {
	tk := time.NewTicker(10 * time.Second)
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
				if st == nil || !st.Busy {
					continue
				}
				bs := m.busySessions[vk]
				for sid, ts := range bs {
					if now-ts > 180000 {
						delete(bs, sid)
					}
				}
				if len(bs) == 0 && now-st.UpdatedAtMs > 180000 {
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
				m.broadcastPresence(vk, true)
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

	var lastReadNano atomic.Int64
	lastReadNano.Store(time.Now().UnixNano())

	// Watchdog cancels half-open connections if OpenCode sends neither events nor heartbeats for 75s.
	go func() {
		tk := time.NewTicker(15 * time.Second)
		defer tk.Stop()
		for {
			select {
			case <-m.stopCh:
				cancel()
				return
			case <-ctx.Done():
				return
			case <-tk.C:
				if time.Since(time.Unix(0, lastReadNano.Load())) > 75*time.Second {
					cancel()
					return
				}
			}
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

	br := bufio.NewReaderSize(resp.Body, 64*1024)
	for {
		line, isPrefix, rErr := br.ReadLine()
		if rErr != nil {
			return
		}
		lastReadNano.Store(time.Now().UnixNano())

		// Assemble lines up to 4 MB; safely discard oversized tool-output lines without dropping the stream.
		var full []byte
		if !isPrefix {
			full = line
		} else {
			var buf bytes.Buffer
			buf.Write(line)
			oversized := false
			for isPrefix {
				var more []byte
				more, isPrefix, rErr = br.ReadLine()
				if rErr != nil {
					return
				}
				if !oversized {
					if buf.Len()+len(more) > 4<<20 {
						oversized = true
						buf.Reset()
					} else {
						buf.Write(more)
					}
				}
			}
			if oversized {
				continue
			}
			full = buf.Bytes()
		}

		trimmed := bytes.TrimSpace(full)
		if !bytes.HasPrefix(trimmed, []byte("data:")) {
			continue
		}
		raw := bytes.TrimSpace(bytes.TrimPrefix(trimmed, []byte("data:")))
		if len(raw) == 0 || raw[0] != '{' {
			continue
		}
		m.handleRawEvent(raw)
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
				m.markSessionIdle(vk, p.SessionID)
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
					m.markSessionIdle(vk, p.SessionID)
				} else if p.Status.Type == "busy" {
					m.recordActivity(vk, p.SessionID, "thinking", "Thinking through your request…", "正在梳理思路与处理你的请求…", "", "", false, "", false)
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
			m.recordActivity(vk, p.Part.SessionID, "thinking", "Thinking and weighing details…", "正在思考与研判细节…", "", "", false, "", false)
		case "tool":
			statusStr, _ := p.Part.State["status"].(string)
			titleStr, _ := p.Part.State["title"].(string)
			inp, _ := p.Part.State["input"].(map[string]any)
			tr := TranslateHumanToolActivity(p.Part.Tool, titleStr, inp)
			// Only record a milestone chip once tool input is populated (skip empty "pending" placeholders).
			hasInput := len(inp) > 0 || strings.TrimSpace(titleStr) != ""
			addMoment := hasInput && (statusStr == "completed" || statusStr == "running")
			m.recordActivity(vk, p.Part.SessionID, tr.Phase, tr.StatusEN, tr.StatusZH, tr.DetailEN, tr.DetailZH, tr.ActiveBrowser, tr.BrowserAction, addMoment)
		case "text":
			if strings.TrimSpace(p.Part.Text) != "" {
				m.recordActivity(vk, p.Part.SessionID, "writing", "Composing reply…", "正在整理答复…", "", "", false, "", false)
			}
		}
	}
}

func (m *DeskPresenceMonitor) markSessionIdle(vk, sessionID string) {
	now := time.Now().UnixMilli()
	m.mu.Lock()
	if bs := m.busySessions[vk]; bs != nil {
		delete(bs, sessionID)
		if len(bs) > 0 {
			// Parent or sibling session for this Owner is still working; keep busy state!
			m.mu.Unlock()
			return
		}
	}
	st, ok := m.states[vk]
	if !ok || st == nil {
		st = &DeskPresenceState{}
		m.states[vk] = st
	}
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
	m.mu.Unlock()
	m.broadcastPresence(vk, true)
}

func (m *DeskPresenceMonitor) recordActivity(vk, sessionID, phase, statusEN, statusZH, detailEN, detailZH string, activeBrowser bool, browserAct string, logMoment bool) {
	now := time.Now().UnixMilli()
	momentAdded := false

	m.mu.Lock()
	if m.busySessions[vk] == nil {
		m.busySessions[vk] = map[string]int64{}
	}
	if sessionID != "" {
		m.busySessions[vk][sessionID] = now
	}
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
		for i := 0; i < len(st.RecentMoments) && i < 4; i++ {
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
			momentAdded = true
		}
	}
	m.mu.Unlock()
	m.broadcastPresence(vk, momentAdded)
}

func (m *DeskPresenceMonitor) broadcastPresence(vk string, force bool) {
	if m.store == nil {
		return
	}
	now := time.Now().UnixMilli()
	m.mu.Lock()
	st, ok := m.states[vk]
	if !ok || st == nil {
		m.mu.Unlock()
		return
	}
	sig := fmt.Sprintf("%s|%t|%s|%t|%s", st.Phase, st.Busy, st.StatusEN, st.ActiveBrowser, st.BrowserAction)
	prev := m.lastBroadcast[vk]
	if !force && prev.sig == sig && now-prev.sentMs < 1500 {
		m.mu.Unlock()
		return
	}
	m.lastBroadcast[vk] = presenceBroadcastThrottle{sig: sig, sentMs: now}
	cp := *st
	cp.RecentMoments = append([]DeskMoment(nil), st.RecentMoments...)
	m.mu.Unlock()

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
	now := time.Now()
	m.mu.RLock()
	vk := m.sessionToVault[sessionID]
	negExp, isNeg := m.unmappedSessions[sessionID]
	m.mu.RUnlock()
	if vk != "" {
		return vk
	}
	if isNeg && now.Before(negExp) {
		return ""
	}

	// Negative-cache tentatively for 15s and trigger a single background refresh so group-thread
	// streamed tokens never block the SSE reader or cause an HTTP refresh storm!
	m.mu.Lock()
	m.unmappedSessions[sessionID] = now.Add(15 * time.Second)
	m.mu.Unlock()
	m.triggerRoutingRefreshAsync(true)
	return ""
}

func (m *DeskPresenceMonitor) triggerRoutingRefreshAsync(force bool) {
	m.mu.RLock()
	fresh := !force && time.Since(m.lastRouteRefresh) < 8*time.Second
	m.mu.RUnlock()
	if fresh {
		return
	}
	if !m.refreshInFlight.CompareAndSwap(false, true) {
		return
	}
	go func() {
		defer m.refreshInFlight.Store(false)
		m.refreshRoutingTable()
	}()
}

func (m *DeskPresenceMonitor) refreshRoutingTable() {
	s2v := map[string]string{}
	groupSessions := map[string]bool{}
	dirOwners := map[string]string{}
	dirAmbiguous := map[string]bool{}
	wsIDToDir := map[string]string{}

	markAmbiguousDir := func(dir string) {
		dir = strings.TrimSpace(dir)
		if dir == "" {
			return
		}
		delete(dirOwners, dir)
		dirAmbiguous[dir] = true
	}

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

	// 0. Load workspaceId -> workspacePath map so group threads mark shared directories ambiguous.
	if m.resolver != nil && m.resolver.DaemonURL != "" {
		if resp, err := m.resolver.HTTPClient.Get(m.resolver.DaemonURL + "/api/workspaces"); err == nil {
			var out struct {
				Workspaces []struct {
					ID            string `json:"id"`
					WorkspacePath string `json:"workspacePath"`
				} `json:"workspaces"`
			}
			_ = json.NewDecoder(io.LimitReader(resp.Body, 2<<20)).Decode(&out)
			_ = resp.Body.Close()
			for _, ws := range out.Workspaces {
				if ws.ID != "" && ws.WorkspacePath != "" {
					wsIDToDir[ws.ID] = strings.TrimSpace(ws.WorkspacePath)
				}
			}
		}
	}

	// 1. Seed from existing Owner Vault bindings
	if m.store != nil {
		for _, v := range m.store.ListVaults() {
			if v.Kind == "thread" {
				markAmbiguousDir(v.ActiveBinding.WorkspaceDir)
				continue
			}
			if sid := strings.TrimSpace(v.ActiveBinding.SessionID); sid != "" {
				s2v[sid] = v.VaultKey
			}
			recordDir(v.ActiveBinding.WorkspaceDir, v.VaultKey)
		}
	}

	// 2. Query Lawrence Daemon /api/threads to map 1:1 channel threads and isolate group threads
	if m.resolver != nil && m.resolver.DaemonURL != "" {
		u := m.resolver.DaemonURL + "/api/threads?limit=100"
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
				if th.IsGroup {
					if th.SessionID != "" {
						groupSessions[th.SessionID] = true
						delete(s2v, th.SessionID)
					}
					if d := wsIDToDir[th.WorkspaceID]; d != "" {
						markAmbiguousDir(d)
					}
					continue
				}
				if th.SessionID == "" || th.ContactID <= 0 {
					continue
				}
				vk := m.cachedVaultForContact(th.ContactID, th.ThreadID)
				if vk != "" && !strings.HasPrefix(vk, "thread-") {
					s2v[th.SessionID] = vk
					if d := wsIDToDir[th.WorkspaceID]; d != "" {
						recordDir(d, vk)
					}
				}
			}
		}
	}

	// 3. Query OpenCode /session and propagate attribution multi-hop across --fork children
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

			// Multi-pass propagation handles grandchildren regardless of slice ordering
			for pass := 0; pass < 4; pass++ {
				changed := false
				for _, s := range list {
					if s.ID == "" {
						continue
					}
					if s.ParentID != "" && groupSessions[s.ParentID] && !groupSessions[s.ID] {
						groupSessions[s.ID] = true
						delete(s2v, s.ID)
						changed = true
						continue
					}
					if groupSessions[s.ID] || s2v[s.ID] != "" {
						continue
					}
					if s.ParentID != "" && s2v[s.ParentID] != "" {
						s2v[s.ID] = s2v[s.ParentID]
						changed = true
					}
				}
				if !changed {
					break
				}
			}
			for _, s := range list {
				if s.ID == "" || groupSessions[s.ID] || s2v[s.ID] != "" || s.ParentID != "" {
					continue
				}
				if dir := strings.TrimSpace(s.Directory); dir != "" && dirOwners[dir] != "" {
					s2v[s.ID] = dirOwners[dir]
				}
			}
		}
	}

	now := time.Now()
	m.mu.Lock()
	m.sessionToVault = s2v
	for sid := range s2v {
		delete(m.unmappedSessions, sid)
	}
	for sid := range groupSessions {
		m.unmappedSessions[sid] = now.Add(60 * time.Second)
	}
	// Prune expired negative cache entries so the map stays bounded
	for sid, exp := range m.unmappedSessions {
		if now.After(exp) {
			delete(m.unmappedSessions, sid)
		}
	}
	m.dirToVault = dirOwners
	m.lastRouteRefresh = now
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
		expiresAt: now.Add(45 * time.Second),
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
			if len(inp) == 0 && strings.TrimSpace(titleStr) == "" {
				continue
			}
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

var (
	urlExtractRe  = regexp.MustCompile(`https?://[^\s"'<>]+`)
	shellSplitRe  = regexp.MustCompile(`[;&|\n]+`)
	tokenSplitRe  = regexp.MustCompile(`\s+`)
)

func extractCommandTokens(cmdStr string) []string {
	var all []string
	for _, seg := range shellSplitRe.Split(cmdStr, -1) {
		for _, tok := range tokenSplitRe.Split(strings.TrimSpace(seg), -1) {
			t := strings.Trim(tok, `"'`)
			if t != "" {
				all = append(all, t)
			}
		}
	}
	return all
}

func hasCmdBinary(tokens []string, binName string) (int, bool) {
	for i, tok := range tokens {
		base := strings.ToLower(filepath.Base(tok))
		if base == binName {
			return i, true
		}
	}
	return -1, false
}

func hasTokenAfter(tokens []string, idx int, candidates ...string) bool {
	want := make(map[string]bool, len(candidates))
	for _, c := range candidates {
		want[strings.ToLower(c)] = true
	}
	for i := idx + 1; i < len(tokens); i++ {
		if want[strings.ToLower(tokens[i])] {
			return true
		}
	}
	return false
}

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
		tokens := extractCommandTokens(cmdStr)
		lc := strings.ToLower(cmdStr)

		if idx, ok := hasCmdBinary(tokens, "agent-browser"); ok {
			return translateBrowserSubcommand(tokens, idx, domain)
		}
		if idx, ok := hasCmdBinary(tokens, "artifacts-app"); ok {
			if hasTokenAfter(tokens, idx, "browser") {
				return translateBrowserSubcommand(tokens, idx, domain)
			}
			switch {
			case hasTokenAfter(tokens, idx, "calendar", "app-calendar", "schedule", "app-schedule"):
				return HumanActivityTranslation{
					Phase:    "writing",
					StatusEN: "Updating your schedule…",
					StatusZH: "正在核对与更新你的日程表…",
				}
			case hasTokenAfter(tokens, idx, "subscriptions", "app-subscriptions", "feed", "app-feed"):
				return HumanActivityTranslation{
					Phase:    "writing",
					StatusEN: "Updating your Feed…",
					StatusZH: "正在整理与更新你的动态…",
				}
			case hasTokenAfter(tokens, idx, "form", "app-form"):
				return HumanActivityTranslation{
					Phase:    "writing",
					StatusEN: "Preparing an interactive form card…",
					StatusZH: "正在准备交互表单卡片…",
				}
			case hasTokenAfter(tokens, idx, "desk", "lawrence-desk", "app-desk"):
				return HumanActivityTranslation{
					Phase:    "writing",
					StatusEN: "Preparing Lawrence's Desk…",
					StatusZH: "正在准备书桌工作空间…",
				}
			default:
				return HumanActivityTranslation{
					Phase:    "writing",
					StatusEN: "Syncing personal workspace items…",
					StatusZH: "正在同步你的个人工作台数据…",
				}
			}
		}
		if idx, ok := hasCmdBinary(tokens, "lanoffice"); ok {
			switch {
			case hasTokenAfter(tokens, idx, "check", "delta", "inspect"):
				return HumanActivityTranslation{
					Phase:    "reading",
					StatusEN: "Reviewing latest document comments & edits…",
					StatusZH: "正在查看文档的最新批注与修订…",
				}
			case hasTokenAfter(tokens, idx, "capture", "screenshot"):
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
		}
		if idx, ok := hasCmdBinary(tokens, "lawrence"); ok && hasTokenAfter(tokens, idx, "schedule") {
			return HumanActivityTranslation{
				Phase:    "writing",
				StatusEN: "Setting up recurring scheduled reminder…",
				StatusZH: "正在配置定时追踪任务…",
			}
		}
		if strings.Contains(lc, ".docx") || strings.Contains(lc, "redline") {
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
				StatusZH: "正在翻阅 " + formatChineseFileTitle(base) + "…",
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
				StatusZH: "正在起草与修订 " + formatChineseFileTitle(base) + "…",
			}
		}
		return HumanActivityTranslation{
			Phase:    "writing",
			StatusEN: "Drafting document updates…",
			StatusZH: "正在起草与更新文稿…",
		}

	case tn == "glob" || tn == "grep" || strings.Contains(tn, "search") || strings.Contains(tn, "webfetch"):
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

	case strings.HasPrefix(tn, "mcp") || strings.Contains(tn, "wl-mcp"):
		if strings.Contains(tn, "send") || strings.Contains(tn, "create") || strings.Contains(tn, "update") || strings.Contains(tn, "write") {
			return HumanActivityTranslation{
				Phase:    "writing",
				StatusEN: "Syncing external service updates…",
				StatusZH: "正在同步外部服务数据…",
			}
		}
		return HumanActivityTranslation{
			Phase:    "searching",
			StatusEN: "Consulting connected knowledge service…",
			StatusZH: "正在查询关联业务系统与知识库…",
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

func translateBrowserSubcommand(tokens []string, idx int, domain string) HumanActivityTranslation {
	switch {
	case hasTokenAfter(tokens, idx, "open", "goto", "navigate"):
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
	case hasTokenAfter(tokens, idx, "fill", "type"):
		return HumanActivityTranslation{
			Phase: "browsing", ActiveBrowser: true, BrowserAction: "type",
			StatusEN: "Filling in form fields on webpage…",
			StatusZH: "正在网页中输入内容…",
		}
	case hasTokenAfter(tokens, idx, "click", "select", "press"):
		return HumanActivityTranslation{
			Phase: "browsing", ActiveBrowser: true, BrowserAction: "click",
			StatusEN: "Navigating and clicking on webpage…",
			StatusZH: "正在点击浏览网页内容…",
		}
	case hasTokenAfter(tokens, idx, "scroll"):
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
}

func formatChineseFileTitle(base string) string {
	ext := strings.ToLower(filepath.Ext(base))
	switch ext {
	case ".docx", ".doc", ".pdf", ".pptx", ".xlsx", ".md", ".txt":
		return "《" + base + "》"
	default:
		return base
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
	h := u.Hostname()
	if h == "127.0.0.1" || h == "localhost" {
		return ""
	}
	return h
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
	return b
}
