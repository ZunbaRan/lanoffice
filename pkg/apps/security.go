package apps

import (
	"crypto/rand"
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"strconv"
	"strings"
	"sync"

	"github.com/ZunbaRan/lanoffice/pkg/lanhub"
)

const HostSecretHeader = "X-LanOffice-Host-Secret"

var (
	// validVaultKeyRe strictly forbids dots ('.'), slashes, and control characters to eliminate path traversal.
	validVaultKeyRe = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_-]{0,79}$`)

	hostSecretMu     sync.Mutex
	cachedHostSecret string
)

// ValidateVaultKey enforces a strict, dot-free identifier for all Owner Vault directory names.
func ValidateVaultKey(vk string) error {
	vk = strings.TrimSpace(vk)
	if !validVaultKeyRe.MatchString(vk) {
		return fmt.Errorf("invalid vault key %q (must match ^[A-Za-z0-9][A-Za-z0-9_-]{0,79}$)", vk)
	}
	return nil
}

func defaultStateDir() string {
	if d := strings.TrimSpace(os.Getenv("LANOFFICE_HOME")); d != "" {
		return d
	}
	home, err := os.UserHomeDir()
	if err != nil || home == "" {
		return filepath.Join(os.TempDir(), "lanoffice")
	}
	return filepath.Join(home, ".lanoffice")
}

// HostSecretPath returns the path to the 0600 host-local management secret (~/.lanoffice/host.secret).
func HostSecretPath() string {
	if p := strings.TrimSpace(os.Getenv("LANOFFICE_HOST_SECRET_FILE")); p != "" {
		return p
	}
	return filepath.Join(defaultStateDir(), "host.secret")
}

// EnsureHostSecret loads or atomically creates the 32-byte (256-bit) host management secret with 0600 permissions.
func EnsureHostSecret() (string, error) {
	if envSec := strings.TrimSpace(os.Getenv("LANOFFICE_HOST_SECRET")); len(envSec) >= 32 {
		return envSec, nil
	}
	hostSecretMu.Lock()
	defer hostSecretMu.Unlock()

	p := HostSecretPath()
	if b, err := os.ReadFile(p); err == nil {
		if s := strings.TrimSpace(string(b)); len(s) >= 32 {
			_ = os.Chmod(p, 0o600)
			cachedHostSecret = s
			return s, nil
		}
	}
	if cachedHostSecret != "" {
		return cachedHostSecret, nil
	}

	dir := filepath.Dir(p)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return "", err
	}
	raw := make([]byte, 32)
	if _, err := rand.Read(raw); err != nil {
		return "", fmt.Errorf("crypto/rand failed: %w", err)
	}
	sec := hex.EncodeToString(raw)
	tmp := fmt.Sprintf("%s.%d.tmp", p, os.Getpid())
	if err := os.WriteFile(tmp, []byte(sec+"\n"), 0o600); err != nil {
		return "", err
	}
	if err := os.Rename(tmp, p); err != nil {
		_ = os.Remove(tmp)
		return "", err
	}
	_ = os.Chmod(p, 0o600)
	cachedHostSecret = sec
	return sec, nil
}

// VerifyHostSecret checks X-LanOffice-Host-Secret or Authorization: Bearer <secret> in constant time.
func VerifyHostSecret(r *http.Request) bool {
	expected, err := EnsureHostSecret()
	if err != nil || expected == "" {
		return false
	}
	cand := strings.TrimSpace(r.Header.Get(HostSecretHeader))
	if cand == "" {
		auth := strings.TrimSpace(r.Header.Get("Authorization"))
		if strings.HasPrefix(strings.ToLower(auth), "bearer ") {
			cand = strings.TrimSpace(auth[7:])
		}
	}
	if len(cand) != len(expected) {
		return false
	}
	return subtle.ConstantTimeCompare([]byte(cand), []byte(expected)) == 1
}

// HasProxyForwardHeaders reports whether a reverse proxy forwarded an external request over loopback.
func HasProxyForwardHeaders(r *http.Request) bool {
	for _, h := range []string{"Forwarded", "X-Forwarded-For", "X-Forwarded-Host", "X-Real-IP", "Cf-Connecting-Ip"} {
		if strings.TrimSpace(r.Header.Get(h)) != "" {
			return true
		}
	}
	return false
}

// IsAuthorizedHostManagement verifies both unproxied loopback origin and the 0600 host bearer secret,
// preventing browser SSRF, cross-user loopback snooping on Linux UAT, and reverse-proxy spoofing.
func IsAuthorizedHostManagement(r *http.Request) bool {
	if !isLoopback(r) || HasProxyForwardHeaders(r) {
		return false
	}
	if !isAllowedLoopbackHostHeader(r.Host) {
		return false
	}
	return VerifyHostSecret(r)
}

func isAllowedLoopbackHostHeader(hostport string) bool {
	h := strings.TrimSpace(hostport)
	if h == "" {
		return false
	}
	if parsedHost, _, err := net.SplitHostPort(h); err == nil {
		h = parsedHost
	}
	h = strings.Trim(h, "[]")
	if strings.EqualFold(h, "localhost") {
		return true
	}
	ip := net.ParseIP(h)
	return ip != nil && ip.IsLoopback()
}

// ResolvePublicBaseURL lets intranet reverse-proxy deployments override the auto-detected LAN IP,
// while strictly rejecting Tailscale/CGNAT addresses (100.64.0.0/10 and *.ts.net) so links always stay on LAN.
func ResolvePublicBaseURL(fallbackLANBase string) string {
	for _, envName := range []string{"LANOFFICE_PUBLIC_URL", "LANOFFICE_BASE_URL"} {
		if v := strings.TrimSpace(os.Getenv(envName)); v != "" {
			if !lanhub.IsTailscaleOrCGNATURL(v) {
				return strings.TrimRight(v, "/")
			}
		}
	}
	cfgPath := filepath.Join(defaultStateDir(), "config.json")
	if b, err := os.ReadFile(cfgPath); err == nil {
		var cfg struct {
			PublicURL string `json:"public_url"`
		}
		if json.Unmarshal(b, &cfg) == nil {
			v := strings.TrimSpace(cfg.PublicURL)
			if v != "" && !lanhub.IsTailscaleOrCGNATURL(v) {
				return strings.TrimRight(v, "/")
			}
		}
	}
	return strings.TrimRight(fallbackLANBase, "/")
}

// ConfiguredPrimaryOwner reads an explicit primary_owner vault key (e.g. "owner-luhuanyu") from
// LANOFFICE_PRIMARY_OWNER or ~/.lanoffice/config.json.
func ConfiguredPrimaryOwner() string {
	if v := strings.TrimSpace(os.Getenv("LANOFFICE_PRIMARY_OWNER")); v != "" {
		if strings.HasPrefix(v, "owner-") || v == "host-default" {
			return v
		}
		return OwnerVaultKey(NormalizeOwnerName(v))
	}
	cfgPath := filepath.Join(defaultStateDir(), "config.json")
	if b, err := os.ReadFile(cfgPath); err == nil {
		var cfg struct {
			PrimaryOwner string `json:"primary_owner"`
		}
		if json.Unmarshal(b, &cfg) == nil && strings.TrimSpace(cfg.PrimaryOwner) != "" {
			v := strings.TrimSpace(cfg.PrimaryOwner)
			if strings.HasPrefix(v, "owner-") || v == "host-default" {
				return v
			}
			return OwnerVaultKey(NormalizeOwnerName(v))
		}
	}
	return ""
}

// IsPrimaryHostOwner determines whether a vault is allowed to access the native macOS screen.
// On Linux UAT every Owner gets their own Xvfb virtual display, so host screen access never applies.
func IsPrimaryHostOwner(meta VaultMeta, allVaults []VaultMeta) bool {
	if meta.VaultKey == "host-default" {
		return true
	}
	if explicit := ConfiguredPrimaryOwner(); explicit != "" {
		return meta.VaultKey == explicit
	}
	if runtime.GOOS != "darwin" {
		return false
	}
	if meta.Kind != "owner" {
		return false
	}
	// On a single-user local Mac without explicit config, allow only if there is a single registered
	// whitelist Owner vault on this Mac (or its normalized name matches the macOS login username).
	sysUser := strings.ToLower(strings.TrimSpace(os.Getenv("USER")))
	if sysUser != "" && strings.HasPrefix(strings.ToLower(meta.OwnerName), sysUser) {
		return true
	}
	ownerCount := 0
	onlyKey := ""
	for _, v := range allVaults {
		if v.Kind == "owner" {
			ownerCount++
			onlyKey = v.VaultKey
		}
	}
	return ownerCount == 1 && onlyKey == meta.VaultKey
}

var blockedInternalPorts = map[int]bool{
	4096:  true, // OpenCode server
	7890:  true, // LanOffice singleton daemon
	7892:  true, // Remote Desktop signaling daemon
	7893:  true, // Remote Desktop WebRTC mux
	19000: true, // Lawrence Gateway
	19020: true, // Lawrence Daemon
}

// ValidateSafeExternalURL blocks loopback, link-local, unspecified IPs, and internal host management ports
// so an Owner cannot use their Desk browser for SSRF against 127.0.0.1 services.
func ValidateSafeExternalURL(rawURL string) (string, error) {
	target := strings.TrimSpace(rawURL)
	if target == "" {
		return "", errors.New("url is required")
	}
	if !strings.Contains(target, "://") {
		target = "https://" + target
	}
	parsed, err := url.Parse(target)
	if err != nil || (parsed.Scheme != "http" && parsed.Scheme != "https") {
		return "", errors.New("only http:// and https:// URLs are allowed")
	}
	host := strings.Trim(strings.ToLower(parsed.Hostname()), "[]")
	if host == "" {
		return "", errors.New("url hostname is required")
	}
	if host == "localhost" || strings.HasSuffix(host, ".localhost") || host == "ip6-localhost" {
		return "", errors.New("loopback and internal host URLs are blocked in Desk Browser")
	}
	if portStr := parsed.Port(); portStr != "" {
		if p, err := strconv.Atoi(portStr); err == nil && blockedInternalPorts[p] {
			return "", fmt.Errorf("internal management port %d is blocked in Desk Browser", p)
		}
	}
	if ip := net.ParseIP(host); ip != nil {
		if isForbiddenBrowserIP(ip) {
			return "", errors.New("loopback, link-local, and metadata IPs are blocked in Desk Browser")
		}
		return parsed.String(), nil
	}
	ips, lookupErr := net.LookupIP(host)
	if lookupErr == nil {
		for _, ip := range ips {
			if isForbiddenBrowserIP(ip) {
				return "", fmt.Errorf("hostname %q resolves to restricted loopback/link-local address", host)
			}
		}
	}
	return parsed.String(), nil
}

// IsUnsafeInternalURL checks an already-loaded browser URL (e.g. after HTTP redirect or manual link click)
// and returns true if it landed on loopback, link-local, or a protected management port.
func IsUnsafeInternalURL(curURL string) bool {
	curURL = strings.TrimSpace(curURL)
	if curURL == "" || curURL == "about:blank" {
		return false
	}
	parsed, err := url.Parse(curURL)
	if err != nil {
		return false
	}
	if parsed.Scheme == "file" {
		return true
	}
	host := strings.Trim(strings.ToLower(parsed.Hostname()), "[]")
	if host == "localhost" || strings.HasSuffix(host, ".localhost") {
		return true
	}
	if portStr := parsed.Port(); portStr != "" {
		if p, err := strconv.Atoi(portStr); err == nil && blockedInternalPorts[p] {
			return true
		}
	}
	if ip := net.ParseIP(host); ip != nil && isForbiddenBrowserIP(ip) {
		return true
	}
	return false
}

func isForbiddenBrowserIP(ip net.IP) bool {
	return ip.IsLoopback() || ip.IsUnspecified() || ip.IsLinkLocalUnicast() || ip.IsLinkLocalMulticast()
}
