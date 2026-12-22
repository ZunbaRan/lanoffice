package apps

import (
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"net/http/httputil"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"
)

// RemoteDesktopProxy lazily starts and reverse-proxies requests to the optional standalone
// `remote-desktop` WebRTC + H.264 daemon (127.0.0.1:7892), keeping `pion/webrtc` completely
// out of the core `lanoffice` and `artifacts-app` binaries while authenticating via 0600 host.secret.
type RemoteDesktopProxy struct {
	upstreamURL string
	port        int
	webrtcPort  int
	mu          sync.Mutex
	healthyExp  time.Time
	proxy       *httputil.ReverseProxy
}

func NewRemoteDesktopProxy() *RemoteDesktopProxy {
	u := strings.TrimSpace(os.Getenv("LANOFFICE_RDP_URL"))
	if u == "" {
		u = "http://127.0.0.1:7892"
	}
	parsed, err := url.Parse(u)
	if err != nil || parsed.Host == "" {
		parsed, _ = url.Parse("http://127.0.0.1:7892")
	}
	port := 7892
	if _, pStr, err := net.SplitHostPort(parsed.Host); err == nil {
		if n, err := strconv.Atoi(pStr); err == nil && n > 0 {
			port = n
		}
	}
	rp := httputil.NewSingleHostReverseProxy(parsed)
	return &RemoteDesktopProxy{
		upstreamURL: strings.TrimRight(parsed.String(), "/"),
		port:        port,
		webrtcPort:  7893,
		proxy:       rp,
	}
}

func discoverRemoteDesktopBinary() string {
	if exe, err := os.Executable(); err == nil {
		if realExe, err := filepath.EvalSymlinks(exe); err == nil {
			cand := filepath.Join(filepath.Dir(realExe), "remote-desktop")
			if st, err := os.Stat(cand); err == nil && !st.IsDir() {
				return cand
			}
		}
		cand := filepath.Join(filepath.Dir(exe), "remote-desktop")
		if st, err := os.Stat(cand); err == nil && !st.IsDir() {
			return cand
		}
	}
	home, _ := os.UserHomeDir()
	for _, c := range []string{
		filepath.Join(home, ".local", "bin", "remote-desktop"),
		filepath.Join(home, ".lawrence", "bin", "remote-desktop"),
	} {
		if st, err := os.Stat(c); err == nil && !st.IsDir() {
			return c
		}
	}
	if p, err := exec.LookPath("remote-desktop"); err == nil {
		return p
	}
	return ""
}

func (p *RemoteDesktopProxy) BinaryAvailable() bool {
	return discoverRemoteDesktopBinary() != ""
}

func (p *RemoteDesktopProxy) probeHealth() (ok bool, versionMatch bool) {
	c := &http.Client{Timeout: 700 * time.Millisecond}
	resp, err := c.Get(p.upstreamURL + "/health")
	if err != nil {
		return false, false
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return false, false
	}
	var payload struct {
		OK      bool   `json:"ok"`
		Version string `json:"version"`
	}
	if json.NewDecoder(resp.Body).Decode(&payload) != nil || !payload.OK {
		return false, false
	}
	return true, payload.Version == RuntimeVersion
}

func stopStaleRDPDaemon(stateDir string) {
	pidPath := filepath.Join(stateDir, "remote-desktop.pid")
	if b, err := os.ReadFile(pidPath); err == nil {
		if pid, err := strconv.Atoi(strings.TrimSpace(string(b))); err == nil && pid > 1 {
			if proc, err := os.FindProcess(pid); err == nil {
				_ = proc.Signal(syscall.SIGTERM)
				time.Sleep(250 * time.Millisecond)
			}
		}
	}
}

func (p *RemoteDesktopProxy) EnsureDaemon(ownersRoot string) error {
	p.mu.Lock()
	if time.Now().Before(p.healthyExp) {
		p.mu.Unlock()
		return nil
	}
	defer p.mu.Unlock()

	ok, verMatch := p.probeHealth()
	if ok && verMatch {
		p.healthyExp = time.Now().Add(2500 * time.Millisecond)
		return nil
	}

	stateDir := defaultStateDir()
	_ = os.MkdirAll(stateDir, 0o700)
	if ok && !verMatch {
		stopStaleRDPDaemon(stateDir)
	}

	bin := discoverRemoteDesktopBinary()
	if bin == "" {
		return fmt.Errorf("remote-desktop binary is not built or installed yet (run './scripts/build.sh' or 'lanoffice update')")
	}
	secret, err := EnsureHostSecret()
	if err != nil {
		return err
	}

	logFile, err := os.OpenFile(filepath.Join(stateDir, "remote-desktop.log"), os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
	if err != nil {
		return err
	}
	cmd := exec.Command(
		bin, "serve",
		"--port", strconv.Itoa(p.port),
		"--webrtc-port", strconv.Itoa(p.webrtcPort),
		"--owners-dir", ownersRoot,
	)
	// Pass a clean environment + host secret file path rather than leaking arbitrary daemon env vars.
	cmd.Env = []string{
		"PATH=" + os.Getenv("PATH"),
		"HOME=" + os.Getenv("HOME"),
		"USER=" + os.Getenv("USER"),
		"LANG=en_US.UTF-8",
		"LANOFFICE_HOME=" + stateDir,
		"LANOFFICE_HOST_SECRET=" + secret,
		"LANOFFICE_RDP_PUBLIC_IP=" + os.Getenv("LANOFFICE_RDP_PUBLIC_IP"),
	}
	cmd.Stdout = logFile
	cmd.Stderr = logFile
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	if err := cmd.Start(); err != nil {
		_ = logFile.Close()
		return err
	}
	_ = logFile.Close()
	_ = os.WriteFile(filepath.Join(stateDir, "remote-desktop.pid"), []byte(fmt.Sprintf("%d\n", cmd.Process.Pid)), 0o600)

	// Reap child process in background so crashed daemons never stay zombies
	go func() {
		_ = cmd.Wait()
	}()

	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		if hOK, _ := p.probeHealth(); hOK {
			p.healthyExp = time.Now().Add(2500 * time.Millisecond)
			return nil
		}
		time.Sleep(120 * time.Millisecond)
	}
	return fmt.Errorf("remote-desktop daemon did not become healthy within 10s (check ~/.lanoffice/remote-desktop.log)")
}

// ServeHTTP proxies `/app/<token>/remote-desktop/api/rdp/<subpath>` to `127.0.0.1:7892/api/v1/rdp/<subpath>`
// with Owner Vault identity headers sealed and authenticated by the host runtime secret.
func (p *RemoteDesktopProxy) ServeHTTP(w http.ResponseWriter, r *http.Request, meta VaultMeta, ownersRoot string, isPrimaryOwner bool, subPath string) {
	if err := p.EnsureDaemon(ownersRoot); err != nil {
		writeJSON(w, http.StatusServiceUnavailable, map[string]any{
			"ok":    false,
			"error": err.Error(),
		})
		return
	}
	secret, _ := EnsureHostSecret()
	clone := r.Clone(r.Context())
	clone.URL.Path = "/api/v1/rdp/" + strings.TrimLeft(subPath, "/")
	clone.Host = fmt.Sprintf("127.0.0.1:%d", p.port)
	clone.Header.Set("X-LanOffice-Auth", secret)
	clone.Header.Set("X-LanOffice-Vault-Key", meta.VaultKey)
	// URL-escape display name so Unicode/special characters never trigger net/http invalid header errors.
	clone.Header.Set("X-LanOffice-Owner-Name", url.QueryEscape(meta.DisplayName))
	if isPrimaryOwner {
		clone.Header.Set("X-LanOffice-Primary-Owner", "1")
	} else {
		clone.Header.Set("X-LanOffice-Primary-Owner", "0")
	}
	p.proxy.ServeHTTP(w, clone)
}
