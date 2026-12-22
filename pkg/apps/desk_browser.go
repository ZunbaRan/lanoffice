package apps

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/ZunbaRan/lanoffice/pkg/lanhub"
)

var safeSessionNameRe = regexp.MustCompile(`[^a-zA-Z0-9_-]+`)

// DeskBrowserStatus describes the live state of an Owner's isolated `agent-browser` instance.
type DeskBrowserStatus struct {
	Available     bool   `json:"available"`
	Active        bool   `json:"active"`
	Screencasting bool   `json:"screencasting"`
	SessionName   string `json:"session_name"`
	StreamPort    int    `json:"stream_port,omitempty"`
	URL           string `json:"url,omitempty"`
	Title         string `json:"title,omitempty"`
}

// DeskControlLease tracks exclusive human Take Over ownership for an Owner's live browser
// so two tabs cannot collide and Lawrence's CLI wrapper pauses mutating actions during sign-in.
type DeskControlLease struct {
	Active      bool   `json:"active"`
	HolderID    string `json:"holder_id,omitempty"`
	UpdatedAtMs int64  `json:"updated_at_ms,omitempty"`
	ExpiresAtMs int64  `json:"expires_at_ms,omitempty"`
}

type cachedBrowserStatus struct {
	status    DeskBrowserStatus
	expiresAt time.Time
}

// BrowserSessionForVault maps an Owner Vault key (e.g. "owner-luhuanyu") to its isolated
// `agent-browser --session <name>` identifier across macOS and Linux UAT.
func BrowserSessionForVault(vaultKey string) string {
	clean := safeSessionNameRe.ReplaceAllString(strings.TrimSpace(vaultKey), "-")
	clean = strings.Trim(clean, "-")
	if clean == "" {
		return "owner-default"
	}
	return clean
}

// DeskBrowserManager coordinates per-Owner isolated `agent-browser` instances (`--session <vault_key>`),
// enforces SSRF loopback blocking, manages human Take Over leases, reaps idle headless browsers, and
// proxies the live viewport over `/app/<token>/desk/api/desk/browser/ws`.
type DeskBrowserManager struct {
	store   *Store
	binPath string

	mu            sync.Mutex
	listCond      *sync.Cond
	listFetching  bool
	cachedList    map[string]bool
	cachedListExp time.Time
	statusCache   map[string]cachedBrowserStatus
	vaultLocks    map[string]*sync.Mutex
	leases        map[string]*DeskControlLease
	viewerCounts  map[string]int32
	lastTouch     map[string]time.Time
	stopCh        chan struct{}
	stopped       bool
	connSeq       atomic.Uint64
}

func NewDeskBrowserManager(store *Store) *DeskBrowserManager {
	m := &DeskBrowserManager{
		store:        store,
		binPath:      discoverAgentBrowserBinary(),
		cachedList:   map[string]bool{},
		statusCache:  map[string]cachedBrowserStatus{},
		vaultLocks:   map[string]*sync.Mutex{},
		leases:       map[string]*DeskControlLease{},
		viewerCounts: map[string]int32{},
		lastTouch:    map[string]time.Time{},
		stopCh:       make(chan struct{}),
	}
	m.listCond = sync.NewCond(&m.mu)
	go m.idleReaperLoop()
	return m
}

func (m *DeskBrowserManager) Stop() {
	m.mu.Lock()
	if !m.stopped {
		m.stopped = true
		close(m.stopCh)
	}
	m.mu.Unlock()
}

func discoverAgentBrowserBinary() string {
	if p, err := exec.LookPath("agent-browser"); err == nil && p != "" {
		return p
	}
	home, _ := os.UserHomeDir()
	candidates := []string{
		filepath.Join(home, ".local", "bin", "agent-browser"),
		filepath.Join(home, ".lawrence", "bin", "agent-browser"),
		"/usr/local/bin/agent-browser",
		"/opt/homebrew/bin/agent-browser",
		"/usr/bin/agent-browser",
	}
	if home != "" {
		if matches, err := filepath.Glob(filepath.Join(home, ".nvm", "versions", "node", "*", "bin", "agent-browser")); err == nil && len(matches) > 0 {
			sort.Strings(matches)
			candidates = append([]string{matches[len(matches)-1]}, candidates...)
		}
	}
	for _, c := range candidates {
		if st, err := os.Stat(c); err == nil && !st.IsDir() {
			return c
		}
	}
	return ""
}

func (m *DeskBrowserManager) Available() bool {
	if m.binPath == "" {
		m.binPath = discoverAgentBrowserBinary()
	}
	return m.binPath != ""
}

func (m *DeskBrowserManager) BinaryPath() string {
	_ = m.Available()
	return m.binPath
}

func (m *DeskBrowserManager) vaultLock(vaultKey string) *sync.Mutex {
	m.mu.Lock()
	defer m.mu.Unlock()
	lk, ok := m.vaultLocks[vaultKey]
	if !ok {
		lk = &sync.Mutex{}
		m.vaultLocks[vaultKey] = lk
	}
	return lk
}

func (m *DeskBrowserManager) touchVault(vaultKey string) {
	m.mu.Lock()
	m.lastTouch[vaultKey] = time.Now()
	m.mu.Unlock()
}

func (m *DeskBrowserManager) invalidateStatusCache(vaultKey string) {
	m.mu.Lock()
	delete(m.statusCache, vaultKey)
	m.mu.Unlock()
}

// activeSessions queries `agent-browser session list --json` with single-flight coalescing.
func (m *DeskBrowserManager) activeSessions(force bool) map[string]bool {
	if !m.Available() {
		return nil
	}
	m.mu.Lock()
	for m.listFetching {
		m.listCond.Wait()
	}
	if !force && time.Now().Before(m.cachedListExp) {
		cp := make(map[string]bool, len(m.cachedList))
		for k, v := range m.cachedList {
			cp[k] = v
		}
		m.mu.Unlock()
		return cp
	}
	m.listFetching = true
	m.mu.Unlock()

	ctx, cancel := context.WithTimeout(context.Background(), 1500*time.Millisecond)
	out, err := exec.CommandContext(ctx, m.binPath, "session", "list", "--json").Output()
	cancel()

	found := map[string]bool{}
	if err == nil {
		var parsed struct {
			Success bool `json:"success"`
			Data    struct {
				Sessions []string `json:"sessions"`
			} `json:"data"`
		}
		if json.Unmarshal(out, &parsed) == nil {
			for _, s := range parsed.Data.Sessions {
				if strings.TrimSpace(s) != "" {
					found[strings.TrimSpace(s)] = true
				}
			}
		}
	}

	m.mu.Lock()
	m.cachedList = found
	m.cachedListExp = time.Now().Add(2 * time.Second)
	m.listFetching = false
	m.listCond.Broadcast()
	m.mu.Unlock()
	return found
}

// resolveTargetSession strictly binds each Owner Vault to `BrowserSessionForVault(vaultKey)`.
func (m *DeskBrowserManager) resolveTargetSession(vaultKey string, forceRefresh bool) (sessionName string, active bool) {
	canonical := BrowserSessionForVault(vaultKey)
	sessions := m.activeSessions(forceRefresh)
	if sessions[canonical] {
		return canonical, true
	}
	return canonical, false
}

func (m *DeskBrowserManager) quickReadString(sessionName string, args ...string) string {
	if !m.Available() {
		return ""
	}
	ctx, cancel := context.WithTimeout(context.Background(), 1200*time.Millisecond)
	defer cancel()
	cmdArgs := append([]string{"--session", sessionName}, args...)
	out, err := exec.CommandContext(ctx, m.binPath, cmdArgs...).Output()
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(out))
}

func (m *DeskBrowserManager) readStreamPort(sessionName string, autoEnable bool) (int, bool) {
	if !m.Available() {
		return 0, false
	}
	query := func() (int, bool, bool) {
		ctx, cancel := context.WithTimeout(context.Background(), 1500*time.Millisecond)
		defer cancel()
		out, err := exec.CommandContext(ctx, m.binPath, "--session", sessionName, "stream", "status", "--json").Output()
		if err != nil {
			return 0, false, false
		}
		var parsed struct {
			Success bool `json:"success"`
			Data    struct {
				Enabled       bool `json:"enabled"`
				Port          int  `json:"port"`
				Screencasting bool `json:"screencasting"`
			} `json:"data"`
		}
		if json.Unmarshal(out, &parsed) != nil || !parsed.Success {
			return 0, false, false
		}
		return parsed.Data.Port, parsed.Data.Enabled, parsed.Data.Screencasting
	}

	port, enabled, casting := query()
	if (!enabled || port <= 0) && autoEnable {
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		_ = exec.CommandContext(ctx, m.binPath, "--session", sessionName, "stream", "enable").Run()
		cancel()
		port, _, casting = query()
	}
	return port, casting
}

// Status inspects the Owner's isolated browser session (cached for 2.5s and side-effect-free on GET)
// while neutralizing any redirect onto restricted loopback/management ports.
func (m *DeskBrowserManager) Status(vaultKey string) DeskBrowserStatus {
	canonical := BrowserSessionForVault(vaultKey)
	if !m.Available() {
		return DeskBrowserStatus{Available: false, SessionName: canonical}
	}

	m.mu.Lock()
	if ent, ok := m.statusCache[vaultKey]; ok && time.Now().Before(ent.expiresAt) {
		m.mu.Unlock()
		return ent.status
	}
	m.mu.Unlock()

	sess, active := m.resolveTargetSession(vaultKey, false)
	if !active {
		st := DeskBrowserStatus{Available: true, Active: false, SessionName: canonical}
		m.cacheStatus(vaultKey, st, 2*time.Second)
		return st
	}

	curURL := m.quickReadString(sess, "get", "url")
	if IsUnsafeInternalURL(curURL) {
		// Neutralize mid-navigation redirect or link click onto internal loopback ports
		ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		_ = exec.CommandContext(ctx, m.binPath, "--session", sess, "open", "about:blank").Run()
		cancel()
		curURL = "about:blank"
	}
	if curURL == "" || curURL == "about:blank" {
		st := DeskBrowserStatus{Available: true, Active: false, SessionName: sess}
		m.cacheStatus(vaultKey, st, 2*time.Second)
		return st
	}

	title := m.quickReadString(sess, "get", "title")
	port, casting := m.readStreamPort(sess, false)
	st := DeskBrowserStatus{
		Available:     true,
		Active:        port > 0,
		Screencasting: casting,
		SessionName:   sess,
		StreamPort:    port,
		URL:           curURL,
		Title:         title,
	}
	m.cacheStatus(vaultKey, st, 2500*time.Millisecond)
	return st
}

func (m *DeskBrowserManager) cacheStatus(vaultKey string, st DeskBrowserStatus, ttl time.Duration) {
	m.mu.Lock()
	m.statusCache[vaultKey] = cachedBrowserStatus{
		status:    st,
		expiresAt: time.Now().Add(ttl),
	}
	m.mu.Unlock()
}

// Open launches or navigates the Owner's isolated `agent-browser --session <vault_key>` instance
// after strict SSRF validation and enables its live screencast stream.
func (m *DeskBrowserManager) Open(vaultKey, rawURL string) (DeskBrowserStatus, error) {
	if !m.Available() {
		return DeskBrowserStatus{}, errors.New("agent-browser CLI is not installed on this host")
	}
	safeTarget, err := ValidateSafeExternalURL(rawURL)
	if err != nil {
		return DeskBrowserStatus{}, err
	}

	lk := m.vaultLock(vaultKey)
	lk.Lock()
	defer lk.Unlock()

	m.touchVault(vaultKey)
	sess := BrowserSessionForVault(vaultKey)

	vpCtx, vpCancel := context.WithTimeout(context.Background(), 5*time.Second)
	_ = exec.CommandContext(vpCtx, m.binPath, "--session", sess, "set", "viewport", "1280", "800").Run()
	vpCancel()

	openCtx, openCancel := context.WithTimeout(context.Background(), 20*time.Second)
	_, openErr := exec.CommandContext(openCtx, m.binPath, "--session", sess, "open", safeTarget).CombinedOutput()
	openCancel()
	if openErr != nil {
		return DeskBrowserStatus{}, errors.New("failed to open target URL in isolated browser session")
	}

	// Verify final post-redirect URL did not land on an internal loopback endpoint
	if finalURL := m.quickReadString(sess, "get", "url"); IsUnsafeInternalURL(finalURL) {
		bCtx, bCancel := context.WithTimeout(context.Background(), 3*time.Second)
		_ = exec.CommandContext(bCtx, m.binPath, "--session", sess, "open", "about:blank").Run()
		bCancel()
		return DeskBrowserStatus{}, errors.New("redirect to internal loopback/management endpoint was blocked")
	}

	stCtx, stCancel := context.WithTimeout(context.Background(), 3*time.Second)
	_ = exec.CommandContext(stCtx, m.binPath, "--session", sess, "stream", "enable").Run()
	stCancel()

	m.invalidateStatusCache(vaultKey)
	m.activeSessions(true)
	st := m.Status(vaultKey)
	m.broadcastBrowserState(vaultKey, st)
	return st, nil
}

// Close shuts down the Owner's isolated browser session cleanly.
func (m *DeskBrowserManager) Close(vaultKey string) error {
	if !m.Available() {
		return nil
	}
	lk := m.vaultLock(vaultKey)
	lk.Lock()
	defer lk.Unlock()

	m.ForceReleaseControl(vaultKey)
	sess, active := m.resolveTargetSession(vaultKey, true)
	if active {
		ctx, cancel := context.WithTimeout(context.Background(), 4*time.Second)
		_ = exec.CommandContext(ctx, m.binPath, "--session", sess, "close").Run()
		cancel()
	}
	m.invalidateStatusCache(vaultKey)
	m.activeSessions(true)
	st := DeskBrowserStatus{Available: true, Active: false, SessionName: BrowserSessionForVault(vaultKey)}
	m.broadcastBrowserState(vaultKey, st)
	return nil
}

// ControlState returns the active human Take Over lease for `vaultKey` (expiring stale leases automatically).
func (m *DeskBrowserManager) ControlState(vaultKey string) DeskControlLease {
	now := time.Now().UnixMilli()
	m.mu.Lock()
	defer m.mu.Unlock()
	ls := m.leases[vaultKey]
	if ls == nil || !ls.Active {
		return DeskControlLease{Active: false}
	}
	if ls.ExpiresAtMs > 0 && now > ls.ExpiresAtMs {
		delete(m.leases, vaultKey)
		return DeskControlLease{Active: false}
	}
	return *ls
}

func (m *DeskBrowserManager) acquireControl(vaultKey, connID string) (DeskControlLease, bool) {
	now := time.Now().UnixMilli()
	m.mu.Lock()
	ls := m.leases[vaultKey]
	if ls != nil && ls.Active && ls.HolderID != connID && now <= ls.ExpiresAtMs {
		cp := *ls
		m.mu.Unlock()
		return cp, false
	}
	next := &DeskControlLease{
		Active:      true,
		HolderID:    connID,
		UpdatedAtMs: now,
		ExpiresAtMs: now + int64(10*time.Minute/time.Millisecond),
	}
	m.leases[vaultKey] = next
	m.lastTouch[vaultKey] = time.Now()
	cp := *next
	m.mu.Unlock()
	m.broadcastControlLease(vaultKey, cp)
	return cp, true
}

func (m *DeskBrowserManager) refreshControl(vaultKey, connID string) bool {
	now := time.Now().UnixMilli()
	m.mu.Lock()
	defer m.mu.Unlock()
	ls := m.leases[vaultKey]
	if ls == nil || !ls.Active || ls.HolderID != connID || now > ls.ExpiresAtMs {
		return false
	}
	ls.UpdatedAtMs = now
	ls.ExpiresAtMs = now + int64(10*time.Minute/time.Millisecond)
	m.lastTouch[vaultKey] = time.Now()
	return true
}

func (m *DeskBrowserManager) releaseControl(vaultKey, connID string) {
	m.mu.Lock()
	ls := m.leases[vaultKey]
	if ls == nil || !ls.Active || (connID != "" && ls.HolderID != connID) {
		m.mu.Unlock()
		return
	}
	delete(m.leases, vaultKey)
	m.mu.Unlock()
	m.broadcastControlLease(vaultKey, DeskControlLease{Active: false, UpdatedAtMs: time.Now().UnixMilli()})
}

// ForceReleaseControl clears any active Take Over lease (used on Hand Back or browser Close).
func (m *DeskBrowserManager) ForceReleaseControl(vaultKey string) {
	m.releaseControl(vaultKey, "")
}

func (m *DeskBrowserManager) broadcastControlLease(vaultKey string, ls DeskControlLease) {
	if m.store == nil {
		return
	}
	m.store.Broadcast(vaultKey, "desk", map[string]any{
		"type":    "desk_browser_control",
		"app_id":  "desk",
		"control": ls,
	})
}

func (m *DeskBrowserManager) broadcastBrowserState(vaultKey string, st DeskBrowserStatus) {
	if m.store == nil {
		return
	}
	m.store.Broadcast(vaultKey, "desk", map[string]any{
		"type":    "desk_browser",
		"app_id":  "desk",
		"browser": st,
	})
}

// idleReaperLoop reaps forgotten headless Chromium instances after 25 minutes with no open Desk viewer,
// no active human Take Over lease, and no recent navigation activity.
func (m *DeskBrowserManager) idleReaperLoop() {
	tk := time.NewTicker(90 * time.Second)
	defer tk.Stop()
	for {
		select {
		case <-m.stopCh:
			return
		case <-tk.C:
			if !m.Available() || m.store == nil {
				continue
			}
			now := time.Now()
			sessions := m.activeSessions(false)
			for _, v := range m.store.ListVaults() {
				sess := BrowserSessionForVault(v.VaultKey)
				if !sessions[sess] {
					continue
				}
				m.mu.Lock()
				viewers := m.viewerCounts[v.VaultKey]
				ls := m.leases[v.VaultKey]
				hasLease := ls != nil && ls.Active && now.UnixMilli() <= ls.ExpiresAtMs
				lt, seen := m.lastTouch[v.VaultKey]
				if !seen {
					m.lastTouch[v.VaultKey] = now
					lt = now
				}
				m.mu.Unlock()

				if viewers <= 0 && !hasLease && now.Sub(lt) > 25*time.Minute {
					_ = m.Close(v.VaultKey)
				}
			}
		}
	}
}

// ServeStreamWS upgrades an Owner-authenticated browser connection and bridges it to the Owner's
// localhost `agent-browser` screencast WebSocket with `ack` frame pacing and vault-level Take Over lease gating.
func (m *DeskBrowserManager) ServeStreamWS(w http.ResponseWriter, r *http.Request, meta VaultMeta) {
	if !m.Available() {
		http.Error(w, "agent-browser not available", http.StatusServiceUnavailable)
		return
	}
	sess, active := m.resolveTargetSession(meta.VaultKey, true)
	if !active {
		http.Error(w, "no active browser session for this owner", http.StatusNotFound)
		return
	}
	port, _ := m.readStreamPort(sess, true)
	if port <= 0 {
		http.Error(w, "browser stream port unavailable", http.StatusBadGateway)
		return
	}

	clientWS, err := lanhub.UpgradeWS(w, r)
	if err != nil {
		return
	}
	defer clientWS.Close()

	dialCtx, cancel := context.WithTimeout(r.Context(), 5*time.Second)
	upstreamURL := fmt.Sprintf("ws://127.0.0.1:%d/?pacing=ack&maxFps=14", port)
	upstreamWS, err := lanhub.DialWS(dialCtx, upstreamURL, map[string]string{
		"Origin": fmt.Sprintf("http://127.0.0.1:%d", port),
	})
	cancel()
	if err != nil {
		_ = clientWS.SendReliable(map[string]any{
			"type":  "error",
			"error": "failed to attach to browser stream",
		})
		return
	}
	defer upstreamWS.Close()

	connID := fmt.Sprintf("viewer-%d", m.connSeq.Add(1))
	m.mu.Lock()
	m.viewerCounts[meta.VaultKey]++
	m.lastTouch[meta.VaultKey] = time.Now()
	m.mu.Unlock()
	defer func() {
		m.releaseControl(meta.VaultKey, connID)
		m.mu.Lock()
		m.viewerCounts[meta.VaultKey]--
		if m.viewerCounts[meta.VaultKey] < 0 {
			m.viewerCounts[meta.VaultKey] = 0
		}
		m.lastTouch[meta.VaultKey] = time.Now()
		m.mu.Unlock()
	}()

	curLease := m.ControlState(meta.VaultKey)
	_ = clientWS.SendReliable(map[string]any{
		"type":         "takeover_state",
		"enabled":      false,
		"locked_other": curLease.Active && curLease.HolderID != connID,
		"session_name": sess,
	})

	done := make(chan struct{})
	var once sync.Once
	finish := func() { once.Do(func() { close(done) }) }

	// Keepalive ping to detect half-open mobile/Wi-Fi sockets promptly
	go func() {
		tk := time.NewTicker(25 * time.Second)
		defer tk.Stop()
		for {
			select {
			case <-done:
				return
			case <-tk.C:
				if err := clientWS.SendReliable(map[string]any{"type": "ping"}); err != nil {
					finish()
					return
				}
			}
		}
	}()

	// Upstream (agent-browser) -> Client (LAN/UAT Desk viewer)
	go func() {
		defer finish()
		for {
			raw, err := upstreamWS.ReadMessage()
			if err != nil {
				return
			}
			var head struct {
				Type string `json:"type"`
				URL  string `json:"url"`
			}
			_ = json.Unmarshal(raw, &head)
			if head.URL != "" && IsUnsafeInternalURL(head.URL) {
				bCtx, bCancel := context.WithTimeout(context.Background(), 3*time.Second)
				_ = exec.CommandContext(bCtx, m.binPath, "--session", sess, "open", "about:blank").Run()
				bCancel()
				continue
			}
			switch head.Type {
			case "frame":
				// Self-contained JPEG frames can safely overwrite older queued frames on slow Wi-Fi
				clientWS.SendUnreliableTickRaw(raw)
			default:
				// H.264 delta chunks and status messages must never drop intermediate packets
				if err := clientWS.SendReliableRaw(raw); err != nil {
					return
				}
			}
		}
	}()

	// Client (LAN/UAT Desk viewer) -> Upstream (agent-browser)
	go func() {
		defer finish()
		for {
			raw, err := clientWS.ReadMessage()
			if err != nil {
				return
			}
			var msg struct {
				Type    string `json:"type"`
				Enabled bool   `json:"enabled"`
			}
			if json.Unmarshal(raw, &msg) != nil || msg.Type == "" {
				continue
			}
			switch msg.Type {
			case "pong", "ping":
				continue
			case "ack", "config":
				_ = upstreamWS.SendReliableRaw(raw)
			case "takeover":
				if msg.Enabled {
					ls, ok := m.acquireControl(meta.VaultKey, connID)
					_ = clientWS.SendReliable(map[string]any{
						"type":         "takeover_state",
						"enabled":      ok,
						"locked_other": !ok && ls.Active,
						"session_name": sess,
					})
				} else {
					m.releaseControl(meta.VaultKey, connID)
					_ = clientWS.SendReliable(map[string]any{
						"type":         "takeover_state",
						"enabled":      false,
						"locked_other": false,
						"session_name": sess,
					})
				}
			case "input_mouse", "input_keyboard", "input_touch":
				// Strictly block input unless THIS connection holds the active Take Over lease!
				if m.refreshControl(meta.VaultKey, connID) {
					_ = upstreamWS.SendReliableRaw(raw)
				}
			}
		}
	}()

	<-done
}
