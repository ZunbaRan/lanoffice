package apps

import (
	"fmt"
	"net/http"
	"net/http/httputil"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"time"
)

// RemoteDesktopProxy lazily starts and reverse-proxies requests to the optional standalone
// `remote-desktop` WebRTC + H.264 daemon (127.0.0.1:7892), keeping `pion/webrtc` completely
// out of the core `lanoffice` and `artifacts-app` binaries while sharing the same Owner Token auth.
type RemoteDesktopProxy struct {
	upstreamURL string
	webrtcPort  int
	mu          sync.Mutex
	proxy       *httputil.ReverseProxy
}

func NewRemoteDesktopProxy() *RemoteDesktopProxy {
	u := strings.TrimSpace(os.Getenv("LANOFFICE_RDP_URL"))
	if u == "" {
		u = "http://127.0.0.1:7892"
	}
	parsed, err := url.Parse(u)
	if err != nil {
		parsed, _ = url.Parse("http://127.0.0.1:7892")
	}
	rp := httputil.NewSingleHostReverseProxy(parsed)
	return &RemoteDesktopProxy{
		upstreamURL: strings.TrimRight(parsed.String(), "/"),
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

func (p *RemoteDesktopProxy) healthy() bool {
	c := &http.Client{Timeout: 700 * time.Millisecond}
	resp, err := c.Get(p.upstreamURL + "/health")
	if err != nil {
		return false
	}
	_ = resp.Body.Close()
	return resp.StatusCode == http.StatusOK
}

func (p *RemoteDesktopProxy) EnsureDaemon(ownersRoot string) error {
	if p.healthy() {
		return nil
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.healthy() {
		return nil
	}
	bin := discoverRemoteDesktopBinary()
	if bin == "" {
		return fmt.Errorf("remote-desktop binary is not built or installed yet (run './scripts/build.sh' or 'lanoffice update')")
	}
	home, _ := os.UserHomeDir()
	stateDir := filepath.Join(home, ".lanoffice")
	_ = os.MkdirAll(stateDir, 0o755)
	logFile, err := os.OpenFile(filepath.Join(stateDir, "remote-desktop.log"), os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o644)
	if err != nil {
		return err
	}
	cmd := exec.Command(
		bin, "serve",
		"--port", "7892",
		"--webrtc-port", fmt.Sprintf("%d", p.webrtcPort),
		"--owners-dir", ownersRoot,
	)
	cmd.Stdout = logFile
	cmd.Stderr = logFile
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	if err := cmd.Start(); err != nil {
		_ = logFile.Close()
		return err
	}
	_ = logFile.Close()

	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		if p.healthy() {
			return nil
		}
		time.Sleep(120 * time.Millisecond)
	}
	return fmt.Errorf("remote-desktop daemon did not become healthy within 10s (check ~/.lanoffice/remote-desktop.log)")
}

// ServeHTTP proxies `/app/<token>/remote-desktop/api/rdp/<subpath>` to `127.0.0.1:7892/api/v1/rdp/<subpath>`
// with Owner Vault identity headers sealed by the host runtime.
func (p *RemoteDesktopProxy) ServeHTTP(w http.ResponseWriter, r *http.Request, meta VaultMeta, ownersRoot string, isPrimaryOwner bool, subPath string) {
	if err := p.EnsureDaemon(ownersRoot); err != nil {
		writeJSON(w, http.StatusServiceUnavailable, map[string]any{
			"ok":    false,
			"error": err.Error(),
		})
		return
	}
	clone := r.Clone(r.Context())
	clone.URL.Path = "/api/v1/rdp/" + strings.TrimLeft(subPath, "/")
	clone.Header.Set("X-LanOffice-Vault-Key", meta.VaultKey)
	clone.Header.Set("X-LanOffice-Owner-Name", meta.DisplayName)
	if isPrimaryOwner {
		clone.Header.Set("X-LanOffice-Primary-Owner", "1")
	} else {
		clone.Header.Set("X-LanOffice-Primary-Owner", "0")
	}
	p.proxy.ServeHTTP(w, clone)
}
