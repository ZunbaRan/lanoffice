package remotedesktop

import (
	"crypto/rand"
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
	"errors"
	"math"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"
)

const (
	SessionCookieName = "rdp_sid"
	sessionTTL        = 12 * time.Hour
	maxFailedAttempts = 5
	failWindow        = 5 * time.Minute
	lockoutDuration   = 60 * time.Second
)

var (
	ErrInvalidCredentials = errors.New("invalid username or password")
	ErrRateLimited        = errors.New("too many failed sign-in attempts")
)

// Credentials holds the plain-text preset login credentials stored in the skill's auth.json
// (or overridden in ~/.lanoffice/rdp-auth.json).
type Credentials struct {
	Username string `json:"username"`
	Password string `json:"password"`
}

type sessionEntry struct {
	username  string
	expiresAt time.Time
}

type ipRateEntry struct {
	fails       int
	firstFail   time.Time
	lockedUntil time.Time
}

// AuthManager enforces preset username/password authentication, per-IP rate limiting,
// and HttpOnly session cookies for `/rdp/*`.
type AuthManager struct {
	explicitFile string
	stateDir     string

	mu       sync.Mutex
	sessions map[string]sessionEntry
	attempts map[string]*ipRateEntry
}

func NewAuthManager(stateDir, explicitAuthFile string) *AuthManager {
	return &AuthManager{
		explicitFile: strings.TrimSpace(explicitAuthFile),
		stateDir:     strings.TrimSpace(stateDir),
		sessions:     map[string]sessionEntry{},
		attempts:     map[string]*ipRateEntry{},
	}
}

// LoadCredentials resolves preset credentials dynamically so local edits to auth.json
// take effect immediately without restarting the daemon.
func (m *AuthManager) LoadCredentials() Credentials {
	var candidates []string
	if m.explicitFile != "" {
		candidates = append(candidates, m.explicitFile)
	}
	if envFile := strings.TrimSpace(os.Getenv("LANOFFICE_RDP_AUTH_FILE")); envFile != "" {
		candidates = append(candidates, envFile)
	}
	if m.stateDir != "" {
		candidates = append(candidates, filepath.Join(m.stateDir, "rdp-auth.json"))
	}
	if home, err := os.UserHomeDir(); err == nil && home != "" {
		candidates = append(candidates,
			filepath.Join(home, ".lawrence", "user-skills", "app-remote-desktop", "auth.json"),
			filepath.Join(home, ".agents", "skills", "app-remote-desktop", "auth.json"),
			filepath.Join(home, ".lanoffice-src", "skills", "app-remote-desktop", "auth.json"),
		)
	}
	if exe, err := os.Executable(); err == nil && exe != "" {
		realExe := exe
		if resolved, err := filepath.EvalSymlinks(exe); err == nil && resolved != "" {
			realExe = resolved
		}
		candidates = append(candidates,
			filepath.Clean(filepath.Join(filepath.Dir(realExe), "..", "skills", "app-remote-desktop", "auth.json")),
		)
	}

	for _, p := range candidates {
		raw, err := os.ReadFile(p)
		if err != nil {
			continue
		}
		var c Credentials
		if json.Unmarshal(raw, &c) == nil {
			u := strings.TrimSpace(c.Username)
			pw := strings.TrimSpace(c.Password)
			if u != "" && pw != "" {
				return Credentials{Username: u, Password: pw}
			}
		}
	}

	return Credentials{
		Username: "lawrence",
		Password: "lawrence-rdp-2026",
	}
}

// ClientIP extracts the caller IP, honoring X-LanOffice-Client-IP only when forwarded by the local :7890 proxy.
func ClientIP(r *http.Request) string {
	remoteHost := r.RemoteAddr
	if h, _, err := net.SplitHostPort(r.RemoteAddr); err == nil && h != "" {
		remoteHost = h
	}
	remoteHost = strings.Trim(remoteHost, "[]")
	if ip := net.ParseIP(remoteHost); ip != nil && ip.IsLoopback() {
		if fwd := strings.TrimSpace(r.Header.Get("X-LanOffice-Client-IP")); fwd != "" {
			return fwd
		}
	}
	if remoteHost == "" {
		return "unknown"
	}
	return remoteHost
}

func (m *AuthManager) pruneLocked(now time.Time) {
	for sid, ent := range m.sessions {
		if !now.Before(ent.expiresAt) {
			delete(m.sessions, sid)
		}
	}
	for ip, att := range m.attempts {
		if !now.Before(att.lockedUntil) && now.Sub(att.firstFail) > failWindow {
			delete(m.attempts, ip)
		}
	}
}

// Authenticate verifies username + password in constant time with per-IP cooldown after 5 failed attempts.
func (m *AuthManager) Authenticate(clientIP, username, password string) (sid string, authedUser string, retryAfterSec int, err error) {
	now := time.Now()
	if clientIP == "" {
		clientIP = "unknown"
	}

	m.mu.Lock()
	defer m.mu.Unlock()
	m.pruneLocked(now)

	if att, exists := m.attempts[clientIP]; exists && now.Before(att.lockedUntil) {
		wait := int(math.Ceil(att.lockedUntil.Sub(now).Seconds()))
		if wait < 1 {
			wait = 1
		}
		return "", "", wait, ErrRateLimited
	}

	creds := m.LoadCredentials()
	uBytes := []byte(strings.TrimSpace(username))
	pBytes := []byte(password)
	cuBytes := []byte(creds.Username)
	cpBytes := []byte(creds.Password)

	uOK := len(uBytes) == len(cuBytes) && subtle.ConstantTimeCompare(uBytes, cuBytes) == 1
	pOK := len(pBytes) == len(cpBytes) && subtle.ConstantTimeCompare(pBytes, cpBytes) == 1

	if !uOK || !pOK {
		att, exists := m.attempts[clientIP]
		if !exists || now.Sub(att.firstFail) > failWindow {
			att = &ipRateEntry{firstFail: now}
			m.attempts[clientIP] = att
		}
		att.fails++
		if att.fails >= maxFailedAttempts {
			att.lockedUntil = now.Add(lockoutDuration)
			att.fails = 0
			return "", "", int(lockoutDuration.Seconds()), ErrRateLimited
		}
		return "", "", 0, ErrInvalidCredentials
	}

	delete(m.attempts, clientIP)

	rawToken := make([]byte, 32)
	if _, rErr := rand.Read(rawToken); rErr != nil {
		return "", "", 0, rErr
	}
	sid = hex.EncodeToString(rawToken)
	m.sessions[sid] = sessionEntry{
		username:  creds.Username,
		expiresAt: now.Add(sessionTTL),
	}
	return sid, creds.Username, 0, nil
}

// CheckRequest validates the `rdp_sid` session cookie on incoming HTTP requests.
func (m *AuthManager) CheckRequest(r *http.Request) (string, bool) {
	c, err := r.Cookie(SessionCookieName)
	if err != nil || strings.TrimSpace(c.Value) == "" {
		return "", false
	}
	sid := strings.TrimSpace(c.Value)
	now := time.Now()

	m.mu.Lock()
	defer m.mu.Unlock()
	ent, ok := m.sessions[sid]
	if !ok {
		return "", false
	}
	if !now.Before(ent.expiresAt) {
		delete(m.sessions, sid)
		return "", false
	}
	return ent.username, true
}

func (m *AuthManager) SetSessionCookie(w http.ResponseWriter, sid string) {
	http.SetCookie(w, &http.Cookie{
		Name:     SessionCookieName,
		Value:    sid,
		Path:     "/rdp",
		MaxAge:   int(sessionTTL.Seconds()),
		HttpOnly: true,
		SameSite: http.SameSiteStrictMode,
	})
}

func (m *AuthManager) Logout(w http.ResponseWriter, r *http.Request) {
	if c, err := r.Cookie(SessionCookieName); err == nil && c.Value != "" {
		m.mu.Lock()
		delete(m.sessions, strings.TrimSpace(c.Value))
		m.mu.Unlock()
	}
	http.SetCookie(w, &http.Cookie{
		Name:     SessionCookieName,
		Value:    "",
		Path:     "/rdp",
		MaxAge:   -1,
		HttpOnly: true,
		SameSite: http.SameSiteStrictMode,
	})
}
