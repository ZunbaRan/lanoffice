package apps

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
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
// enables on-demand localhost screencast streaming, and proxies the live viewport + takeover input
// over a single-port authenticated WebSocket (`/app/<token>/desk/api/desk/browser/ws`).
type DeskBrowserManager struct {
	store   *Store
	binPath string

	mu            sync.Mutex
	cachedList    map[string]bool
	cachedListExp time.Time
}

func NewDeskBrowserManager(store *Store) *DeskBrowserManager {
	return &DeskBrowserManager{
		store:      store,
		binPath:    discoverAgentBrowserBinary(),
		cachedList: map[string]bool{},
	}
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

func (m *DeskBrowserManager) activeSessions(force bool) map[string]bool {
	if !m.Available() {
		return nil
	}
	m.mu.Lock()
	if !force && time.Now().Before(m.cachedListExp) {
		cp := make(map[string]bool, len(m.cachedList))
		for k, v := range m.cachedList {
			cp[k] = v
		}
		m.mu.Unlock()
		return cp
	}
	m.mu.Unlock()

	ctx, cancel := context.WithTimeout(context.Background(), 1500*time.Millisecond)
	defer cancel()
	out, err := exec.CommandContext(ctx, m.binPath, "session", "list", "--json").Output()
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
	m.cachedListExp = time.Now().Add(1500 * time.Millisecond)
	m.mu.Unlock()
	return found
}

// resolveTargetSession picks the Owner's isolated `agent-browser` session (`owner-<name>`).
// On a single-Owner machine only (`len(ListVaults()) <= 1`), if Lawrence invoked bare `agent-browser`
// ("default") without `--session`, it safely attaches "default"; on multi-Owner machines it is
// strictly locked to `BrowserSessionForVault(vaultKey)`.
func (m *DeskBrowserManager) resolveTargetSession(vaultKey string, forceRefresh bool) (sessionName string, active bool) {
	canonical := BrowserSessionForVault(vaultKey)
	sessions := m.activeSessions(forceRefresh)
	if sessions[canonical] {
		return canonical, true
	}
	if m.store != nil && len(m.store.ListVaults()) <= 1 && sessions["default"] {
		u := m.quickReadString("default", "get", "url")
		if u != "" && u != "about:blank" {
			return "default", true
		}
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

// Status inspects the Owner's isolated browser session without launching Chrome when idle.
func (m *DeskBrowserManager) Status(vaultKey string) DeskBrowserStatus {
	canonical := BrowserSessionForVault(vaultKey)
	if !m.Available() {
		return DeskBrowserStatus{Available: false, SessionName: canonical}
	}
	sess, active := m.resolveTargetSession(vaultKey, false)
	if !active {
		return DeskBrowserStatus{
			Available:   true,
			Active:      false,
			SessionName: canonical,
		}
	}
	curURL := m.quickReadString(sess, "get", "url")
	if curURL == "" || curURL == "about:blank" {
		return DeskBrowserStatus{
			Available:   true,
			Active:      false,
			SessionName: sess,
		}
	}
	title := m.quickReadString(sess, "get", "title")
	port, casting := m.readStreamPort(sess, true)
	return DeskBrowserStatus{
		Available:     true,
		Active:        port > 0,
		Screencasting: casting,
		SessionName:   sess,
		StreamPort:    port,
		URL:           curURL,
		Title:         title,
	}
}

// Open launches or navigates the Owner's isolated `agent-browser --session <vault_key>` instance
// and enables its live screencast stream.
func (m *DeskBrowserManager) Open(vaultKey, rawURL string) (DeskBrowserStatus, error) {
	if !m.Available() {
		return DeskBrowserStatus{}, errors.New("agent-browser CLI is not installed on this host")
	}
	target := strings.TrimSpace(rawURL)
	if target == "" {
		return DeskBrowserStatus{}, errors.New("url is required")
	}
	if !strings.Contains(target, "://") {
		target = "https://" + target
	}
	parsed, err := url.Parse(target)
	if err != nil || (parsed.Scheme != "http" && parsed.Scheme != "https") {
		return DeskBrowserStatus{}, errors.New("only http:// and https:// URLs are allowed")
	}

	sess := BrowserSessionForVault(vaultKey)
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()

	_ = exec.CommandContext(ctx, m.binPath, "--session", sess, "set", "viewport", "1280", "800").Run()
	if out, err := exec.CommandContext(ctx, m.binPath, "--session", sess, "open", target).CombinedOutput(); err != nil {
		return DeskBrowserStatus{}, fmt.Errorf("agent-browser open failed: %s", strings.TrimSpace(string(out)))
	}
	_ = exec.CommandContext(ctx, m.binPath, "--session", sess, "stream", "enable").Run()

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
	sess, active := m.resolveTargetSession(vaultKey, true)
	if active {
		ctx, cancel := context.WithTimeout(context.Background(), 4*time.Second)
		_ = exec.CommandContext(ctx, m.binPath, "--session", sess, "close").Run()
		cancel()
	}
	m.activeSessions(true)
	st := DeskBrowserStatus{Available: true, Active: false, SessionName: BrowserSessionForVault(vaultKey)}
	m.broadcastBrowserState(vaultKey, st)
	return nil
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

// ServeStreamWS upgrades an Owner-authenticated browser connection and bridges it to the Owner's
// localhost `agent-browser` screencast WebSocket with `ack` frame pacing and server-enforced
// read-only vs. human-takeover input gating.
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
		"Origin": "http://127.0.0.1",
	})
	cancel()
	if err != nil {
		_ = clientWS.SendReliable(map[string]any{
			"type":  "error",
			"error": "failed to attach to browser stream: " + err.Error(),
		})
		return
	}
	defer upstreamWS.Close()

	var takeover atomic.Bool
	_ = clientWS.SendReliable(map[string]any{
		"type":         "takeover_state",
		"enabled":      false,
		"session_name": sess,
	})

	done := make(chan struct{})
	var once sync.Once
	finish := func() { once.Do(func() { close(done) }) }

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
			}
			_ = json.Unmarshal(raw, &head)
			switch head.Type {
			case "frame", "h264_chunk":
				// Latest frame always wins on constrained Wi-Fi / mobile links
				clientWS.SendUnreliableTickRaw(raw)
			default:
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
			case "ack", "config":
				_ = upstreamWS.SendReliableRaw(raw)
			case "takeover":
				takeover.Store(msg.Enabled)
				_ = clientWS.SendReliable(map[string]any{
					"type":         "takeover_state",
					"enabled":      msg.Enabled,
					"session_name": sess,
				})
			case "input_mouse", "input_keyboard", "input_touch":
				// Strictly block accidental clicks/typing unless user explicitly turned on Take Over!
				if takeover.Load() {
					_ = upstreamWS.SendReliableRaw(raw)
				}
			}
		}
	}()

	<-done
}
