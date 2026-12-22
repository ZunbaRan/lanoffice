package apps

import (
	"net"
	"net/http"
	"net/http/httputil"
	"net/url"
	"os"
	"strings"
	"time"
)

// HiddenConsoleProxy passively forwards `/rdp` and `/rdp/*` on the shared :7890 port to `127.0.0.1:7892`
// ONLY while the operator has explicitly started `remote-desktop start`.
// When `remote-desktop` is stopped (the default state), `/rdp/*` returns a plain 404 Not Found
// and NEVER auto-spawns the daemon.
type HiddenConsoleProxy struct {
	upstreamAddr string
	proxy        *httputil.ReverseProxy
}

func NewHiddenConsoleProxy() *HiddenConsoleProxy {
	u := strings.TrimSpace(os.Getenv("LANOFFICE_RDP_URL"))
	if u == "" {
		u = "http://127.0.0.1:7892"
	}
	parsed, err := url.Parse(u)
	if err != nil || parsed.Host == "" {
		parsed, _ = url.Parse("http://127.0.0.1:7892")
	}
	rp := httputil.NewSingleHostReverseProxy(parsed)
	origDirector := rp.Director
	rp.Director = func(req *http.Request) {
		clientIP := req.RemoteAddr
		if h, _, splitErr := net.SplitHostPort(req.RemoteAddr); splitErr == nil && h != "" {
			clientIP = h
		}
		origDirector(req)
		req.Header.Set("X-LanOffice-Client-IP", strings.Trim(clientIP, "[]"))
	}
	rp.ErrorHandler = func(w http.ResponseWriter, r *http.Request, _ error) {
		http.NotFound(w, r)
	}
	return &HiddenConsoleProxy{
		upstreamAddr: parsed.Host,
		proxy:        rp,
	}
}

func (p *HiddenConsoleProxy) isRunning() bool {
	conn, err := net.DialTimeout("tcp", p.upstreamAddr, 180*time.Millisecond)
	if err != nil {
		return false
	}
	_ = conn.Close()
	return true
}

func (p *HiddenConsoleProxy) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if !p.isRunning() {
		http.NotFound(w, r)
		return
	}
	p.proxy.ServeHTTP(w, r)
}
