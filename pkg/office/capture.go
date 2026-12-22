package office

import (
	"bufio"
	"context"
	"crypto/rand"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
	"time"
)

// CaptureOptions configures headless Chrome/Chromium CDP screenshot capture.
type CaptureOptions struct {
	URL         string
	OutPath     string
	Width       int
	Height      int
	Scale       float64
	WaitMs      int
	FullPage    bool
	TimeoutSec  int
	BrowserPath string
}

// CaptureResult describes the saved PNG screenshot.
type CaptureResult struct {
	OutPath string `json:"out_path"`
	Bytes   int    `json:"bytes"`
	Width   int    `json:"width"`
	Height  int    `json:"height"`
	URL     string `json:"url"`
}

// FindBrowserBinary locates a local Chrome/Chromium/Edge binary for headless CDP screenshots.
func FindBrowserBinary(override string) (string, error) {
	if p := strings.TrimSpace(override); p != "" {
		if _, err := os.Stat(p); err == nil {
			return p, nil
		}
		if lp, err := exec.LookPath(p); err == nil {
			return lp, nil
		}
		return "", fmt.Errorf("browser binary not found: %s", p)
	}
	if env := strings.TrimSpace(os.Getenv("LANOFFICE_CHROME")); env != "" {
		if _, err := os.Stat(env); err == nil {
			return env, nil
		}
	}
	var candidates []string
	switch runtime.GOOS {
	case "darwin":
		candidates = []string{
			"/Applications/Google Chrome.app/Contents/MacOS/Google Chrome",
			"/Applications/Chromium.app/Contents/MacOS/Chromium",
			"/Applications/Microsoft Edge.app/Contents/MacOS/Microsoft Edge",
			"/Applications/Brave Browser.app/Contents/MacOS/Brave Browser",
			"/Applications/Google Chrome Canary.app/Contents/MacOS/Google Chrome Canary",
		}
	case "windows":
		candidates = []string{
			filepath.Join(os.Getenv("ProgramFiles"), "Google", "Chrome", "Application", "chrome.exe"),
			filepath.Join(os.Getenv("ProgramFiles(x86)"), "Google", "Chrome", "Application", "chrome.exe"),
			filepath.Join(os.Getenv("LocalAppData"), "Google", "Chrome", "Application", "chrome.exe"),
			filepath.Join(os.Getenv("ProgramFiles(x86)"), "Microsoft", "Edge", "Application", "msedge.exe"),
			filepath.Join(os.Getenv("ProgramFiles"), "Microsoft", "Edge", "Application", "msedge.exe"),
		}
	default:
		candidates = []string{
			"google-chrome",
			"google-chrome-stable",
			"chromium",
			"chromium-browser",
			"microsoft-edge",
			"brave-browser",
			"/usr/bin/google-chrome",
			"/usr/bin/google-chrome-stable",
			"/usr/bin/chromium",
			"/usr/bin/chromium-browser",
			"/snap/bin/chromium",
		}
		if home, err := os.UserHomeDir(); err == nil && home != "" {
			if matches, _ := filepath.Glob(filepath.Join(home, ".cache", "ms-playwright", "chromium-*", "chrome-linux*", "chrome")); len(matches) > 0 {
				candidates = append(candidates, matches...)
			}
		}
	}
	for _, c := range candidates {
		if c == "" {
			continue
		}
		if filepath.IsAbs(c) {
			if st, err := os.Stat(c); err == nil && !st.IsDir() {
				return c, nil
			}
		} else if lp, err := exec.LookPath(c); err == nil {
			return lp, nil
		}
	}
	return "", errors.New("no Chrome/Chromium/Edge binary found (set LANOFFICE_CHROME or install Google Chrome)")
}

var devToolsListenRE = regexp.MustCompile(`DevTools listening on (ws://[^\s]+)`)

// CaptureURL renders URL in an ephemeral headless browser via Chrome DevTools Protocol
// and saves a Retina PNG to opts.OutPath. It waits cleanly for SPA/GenOffice hydration
// without hanging on persistent SSE or WebSocket streams.
func CaptureURL(ctx context.Context, opts CaptureOptions) (*CaptureResult, error) {
	if strings.TrimSpace(opts.URL) == "" {
		return nil, errors.New("capture url is required")
	}
	if strings.TrimSpace(opts.OutPath) == "" {
		return nil, errors.New("capture out path is required")
	}
	if opts.Width <= 0 {
		opts.Width = 1440
	}
	if opts.Height <= 0 {
		opts.Height = 960
	}
	if opts.Scale <= 0 {
		opts.Scale = 2.0
	}
	if opts.WaitMs <= 0 {
		opts.WaitMs = 900
	}
	if opts.TimeoutSec <= 0 {
		opts.TimeoutSec = 25
	}

	chromeBin, err := FindBrowserBinary(opts.BrowserPath)
	if err != nil {
		return nil, err
	}

	ctx, cancel := context.WithTimeout(ctx, time.Duration(opts.TimeoutSec)*time.Second)
	defer cancel()

	tmpProfile, err := os.MkdirTemp("", "lanoffice-cdp-*")
	if err != nil {
		return nil, err
	}
	defer os.RemoveAll(tmpProfile)

	cmd := exec.CommandContext(ctx, chromeBin,
		"--headless=new",
		"--disable-gpu",
		"--no-sandbox",
		"--disable-dev-shm-usage",
		"--no-first-run",
		"--no-default-browser-check",
		"--disable-background-networking",
		"--disable-extensions",
		"--hide-scrollbars",
		"--remote-debugging-port=0",
		fmt.Sprintf("--window-size=%d,%d", opts.Width, opts.Height),
		"--user-data-dir="+tmpProfile,
		"about:blank",
	)
	stderrPipe, err := cmd.StderrPipe()
	if err != nil {
		return nil, err
	}
	if err := cmd.Start(); err != nil {
		return nil, fmt.Errorf("launch browser: %w", err)
	}
	defer func() {
		if cmd.Process != nil {
			_ = cmd.Process.Kill()
		}
		_ = cmd.Wait()
	}()

	wsBrowserURLCh := make(chan string, 1)
	go func() {
		sc := bufio.NewScanner(stderrPipe)
		for sc.Scan() {
			line := sc.Text()
			if m := devToolsListenRE.FindStringSubmatch(line); len(m) == 2 {
				select {
				case wsBrowserURLCh <- m[1]:
				default:
				}
				return
			}
		}
	}()

	var wsBrowserURL string
	select {
	case wsBrowserURL = <-wsBrowserURLCh:
	case <-ctx.Done():
		return nil, fmt.Errorf("timed out waiting for headless browser DevTools port: %w", ctx.Err())
	}

	u, err := url.Parse(wsBrowserURL)
	if err != nil {
		return nil, err
	}
	debugBase := "http://" + u.Host

	pageWSURL, err := discoverCDPPageWS(ctx, debugBase)
	if err != nil {
		return nil, err
	}

	cdp, err := dialCDP(ctx, pageWSURL)
	if err != nil {
		return nil, err
	}
	defer cdp.Close()

	if _, err := cdp.Call(ctx, "Page.enable", nil); err != nil {
		return nil, err
	}
	if _, err := cdp.Call(ctx, "Runtime.enable", nil); err != nil {
		return nil, err
	}
	if _, err := cdp.Call(ctx, "Emulation.setDeviceMetricsOverride", map[string]any{
		"width":             opts.Width,
		"height":            opts.Height,
		"deviceScaleFactor": opts.Scale,
		"mobile":            false,
	}); err != nil {
		return nil, err
	}

	if _, err := cdp.Call(ctx, "Page.navigate", map[string]any{"url": opts.URL}); err != nil {
		return nil, err
	}

	isOffice := strings.Contains(opts.URL, "/office/")
	waitReadyDeadline := time.Now().Add(14 * time.Second)
	for time.Now().Before(waitReadyDeadline) {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		ready, err := evalBool(ctx, cdp, `(() => {
			if (!document || !document.body) return false;
			if (document.readyState !== 'complete') return false;
			const txt = (document.body.innerText || '').trim();
			if (txt.includes('正在打开...') || txt.includes('正在加载...')) return false;
			return true;
		})()`)
		if err == nil && ready {
			if !isOffice {
				break
			}
			// For GenOffice SPAs, also ensure canvas or document body rendered after initial shell
			rendered, _ := evalBool(ctx, cdp, `(() => {
				const canvases = document.querySelectorAll('canvas');
				for (const c of canvases) {
					const r = c.getBoundingClientRect();
					if (r.width > 120 && r.height > 120) return true;
				}
				const pages = document.querySelectorAll('.page, .doc-page, [data-page-number], .ProseMirror, .docx-wrapper, .slide-canvas, .sheet-canvas');
				if (pages.length > 0) return true;
				return false;
			})()`)
			if rendered {
				break
			}
		}
		time.Sleep(220 * time.Millisecond)
	}

	// Wait for web fonts & final layout paint
	_, _ = cdp.Call(ctx, "Runtime.evaluate", map[string]any{
		"expression":    `document.fonts ? document.fonts.ready.then(() => true) : Promise.resolve(true)`,
		"awaitPromise":  true,
		"returnByValue": true,
	})
	time.Sleep(time.Duration(opts.WaitMs) * time.Millisecond)

	finalWidth := opts.Width
	finalHeight := opts.Height
	if opts.FullPage {
		if h, err := evalInt(ctx, cdp, `(() => {
			const h = Math.max(
				document.documentElement ? document.documentElement.scrollHeight : 0,
				document.body ? document.body.scrollHeight : 0
			);
			return Math.min(Math.max(h, 400), 8000);
		})()`); err == nil && h > 0 {
			finalHeight = h
			_, _ = cdp.Call(ctx, "Emulation.setDeviceMetricsOverride", map[string]any{
				"width":             finalWidth,
				"height":            finalHeight,
				"deviceScaleFactor": opts.Scale,
				"mobile":            false,
			})
			time.Sleep(180 * time.Millisecond)
		}
	}

	raw, err := cdp.Call(ctx, "Page.captureScreenshot", map[string]any{
		"format":      "png",
		"fromSurface": true,
	})
	if err != nil {
		return nil, fmt.Errorf("capture screenshot: %w", err)
	}
	var shot struct {
		Data string `json:"data"`
	}
	if err := json.Unmarshal(raw, &shot); err != nil || shot.Data == "" {
		return nil, errors.New("empty screenshot data returned by browser")
	}
	pngBytes, err := base64.StdEncoding.DecodeString(shot.Data)
	if err != nil {
		return nil, fmt.Errorf("decode screenshot png: %w", err)
	}
	absOut, err := filepath.Abs(opts.OutPath)
	if err != nil {
		absOut = opts.OutPath
	}
	if err := os.MkdirAll(filepath.Dir(absOut), 0o755); err != nil {
		return nil, err
	}
	tmpOut := absOut + ".tmp"
	if err := os.WriteFile(tmpOut, pngBytes, 0o644); err != nil {
		return nil, err
	}
	if err := os.Rename(tmpOut, absOut); err != nil {
		_ = os.Remove(tmpOut)
		return nil, err
	}
	return &CaptureResult{
		OutPath: absOut,
		Bytes:   len(pngBytes),
		Width:   finalWidth,
		Height:  finalHeight,
		URL:     opts.URL,
	}, nil
}

func discoverCDPPageWS(ctx context.Context, debugBase string) (string, error) {
	client := &http.Client{Timeout: 3 * time.Second}
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		req, _ := http.NewRequestWithContext(ctx, http.MethodGet, debugBase+"/json/list", nil)
		resp, err := client.Do(req)
		if err == nil {
			var targets []struct {
				Type                 string `json:"type"`
				WebSocketDebuggerURL string `json:"webSocketDebuggerUrl"`
			}
			_ = json.NewDecoder(resp.Body).Decode(&targets)
			resp.Body.Close()
			for _, t := range targets {
				if t.Type == "page" && t.WebSocketDebuggerURL != "" {
					return t.WebSocketDebuggerURL, nil
				}
			}
		}
		time.Sleep(120 * time.Millisecond)
	}
	return "", errors.New("could not discover CDP page target")
}

func evalBool(ctx context.Context, cdp *cdpClient, expr string) (bool, error) {
	raw, err := cdp.Call(ctx, "Runtime.evaluate", map[string]any{
		"expression":    expr,
		"returnByValue": true,
	})
	if err != nil {
		return false, err
	}
	var out struct {
		Result struct {
			Value any `json:"value"`
		} `json:"result"`
	}
	if err := json.Unmarshal(raw, &out); err != nil {
		return false, err
	}
	b, _ := out.Result.Value.(bool)
	return b, nil
}

func evalInt(ctx context.Context, cdp *cdpClient, expr string) (int, error) {
	raw, err := cdp.Call(ctx, "Runtime.evaluate", map[string]any{
		"expression":    expr,
		"returnByValue": true,
	})
	if err != nil {
		return 0, err
	}
	var out struct {
		Result struct {
			Value float64 `json:"value"`
		} `json:"result"`
	}
	if err := json.Unmarshal(raw, &out); err != nil {
		return 0, err
	}
	return int(out.Result.Value), nil
}

// --- Zero-dependency RFC 6455 loopback WebSocket client for Chrome DevTools Protocol ---

type cdpClient struct {
	conn   net.Conn
	br     *bufio.Reader
	nextID int
}

func dialCDP(ctx context.Context, wsURL string) (*cdpClient, error) {
	u, err := url.Parse(wsURL)
	if err != nil {
		return nil, err
	}
	var d net.Dialer
	conn, err := d.DialContext(ctx, "tcp", u.Host)
	if err != nil {
		return nil, err
	}
	keyRaw := make([]byte, 16)
	_, _ = rand.Read(keyRaw)
	wsKey := base64.StdEncoding.EncodeToString(keyRaw)
	path := u.RequestURI()
	if path == "" {
		path = "/"
	}
	reqStr := fmt.Sprintf("GET %s HTTP/1.1\r\nHost: %s\r\nUpgrade: websocket\r\nConnection: Upgrade\r\nSec-WebSocket-Key: %s\r\nSec-WebSocket-Version: 13\r\n\r\n",
		path, u.Host, wsKey)
	if _, err := io.WriteString(conn, reqStr); err != nil {
		conn.Close()
		return nil, err
	}
	br := bufio.NewReaderSize(conn, 64*1024)
	statusLine, err := br.ReadString('\n')
	if err != nil || !strings.Contains(statusLine, "101") {
		conn.Close()
		return nil, fmt.Errorf("cdp websocket upgrade failed: %q (%v)", strings.TrimSpace(statusLine), err)
	}
	for {
		line, err := br.ReadString('\n')
		if err != nil {
			conn.Close()
			return nil, err
		}
		if line == "\r\n" || line == "\n" {
			break
		}
	}
	return &cdpClient{conn: conn, br: br}, nil
}

func (c *cdpClient) Close() {
	if c.conn != nil {
		_ = c.conn.Close()
	}
}

func (c *cdpClient) Call(ctx context.Context, method string, params map[string]any) (json.RawMessage, error) {
	c.nextID++
	id := c.nextID
	payload := map[string]any{"id": id, "method": method}
	if params != nil {
		payload["params"] = params
	}
	b, err := json.Marshal(payload)
	if err != nil {
		return nil, err
	}
	if dl, ok := ctx.Deadline(); ok {
		_ = c.conn.SetDeadline(dl)
	}
	if err := c.writeTextFrame(b); err != nil {
		return nil, err
	}
	for {
		msg, err := c.readTextMessage()
		if err != nil {
			return nil, err
		}
		var env struct {
			ID     int             `json:"id"`
			Result json.RawMessage `json:"result"`
			Error  *struct {
				Code    int    `json:"code"`
				Message string `json:"message"`
			} `json:"error"`
		}
		if err := json.Unmarshal(msg, &env); err != nil {
			continue
		}
		if env.ID != id {
			continue // ignore async CDP events
		}
		if env.Error != nil {
			return nil, fmt.Errorf("cdp %s error %d: %s", method, env.Error.Code, env.Error.Message)
		}
		return env.Result, nil
	}
}

func (c *cdpClient) writeTextFrame(payload []byte) error {
	return c.writeFrame(0x1, payload)
}

func (c *cdpClient) writeFrame(opcode byte, payload []byte) error {
	var hdr []byte
	hdr = append(hdr, 0x80|opcode)
	n := len(payload)
	switch {
	case n < 126:
		hdr = append(hdr, 0x80|byte(n))
	case n <= 65535:
		hdr = append(hdr, 0x80|126, byte(n>>8), byte(n))
	default:
		hdr = append(hdr, 0x80|127, 0, 0, 0, 0, 0, 0, 0, 0)
		binary.BigEndian.PutUint64(hdr[len(hdr)-8:], uint64(n))
	}
	var mask [4]byte
	_, _ = rand.Read(mask[:])
	hdr = append(hdr, mask[:]...)
	masked := make([]byte, n)
	for i := 0; i < n; i++ {
		masked[i] = payload[i] ^ mask[i%4]
	}
	if _, err := c.conn.Write(hdr); err != nil {
		return err
	}
	_, err := c.conn.Write(masked)
	return err
}

func (c *cdpClient) readTextMessage() ([]byte, error) {
	var assembled []byte
	for {
		b0, err := c.br.ReadByte()
		if err != nil {
			return nil, err
		}
		b1, err := c.br.ReadByte()
		if err != nil {
			return nil, err
		}
		fin := (b0 & 0x80) != 0
		opcode := b0 & 0x0f
		masked := (b1 & 0x80) != 0
		length := uint64(b1 & 0x7f)
		switch length {
		case 126:
			var ext [2]byte
			if _, err := io.ReadFull(c.br, ext[:]); err != nil {
				return nil, err
			}
			length = uint64(binary.BigEndian.Uint16(ext[:]))
		case 127:
			var ext [8]byte
			if _, err := io.ReadFull(c.br, ext[:]); err != nil {
				return nil, err
			}
			length = binary.BigEndian.Uint64(ext[:])
		}
		var maskKey [4]byte
		if masked {
			if _, err := io.ReadFull(c.br, maskKey[:]); err != nil {
				return nil, err
			}
		}
		data := make([]byte, length)
		if _, err := io.ReadFull(c.br, data); err != nil {
			return nil, err
		}
		if masked {
			for i := range data {
				data[i] ^= maskKey[i%4]
			}
		}
		switch opcode {
		case 0x8:
			return nil, io.EOF
		case 0x9: // ping -> pong
			_ = c.writeFrame(0xA, data)
			continue
		case 0xA: // pong
			continue
		case 0x1, 0x2, 0x0:
			assembled = append(assembled, data...)
			if fin {
				return assembled, nil
			}
		}
	}
}
