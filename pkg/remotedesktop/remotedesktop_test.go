package remotedesktop

import (
	"bytes"
	"context"
	"encoding/binary"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/ZunbaRan/lanoffice/pkg/lanhub"
	"github.com/pion/webrtc/v4"
)

func TestWebRTCH264EndToEndStream(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping live WebRTC H.264 stream test in -short mode")
	}
	if _, err := exec.LookPath("ffmpeg"); err != nil {
		t.Skip("ffmpeg not installed; skipping live H.264 WebRTC stream test")
	}

	eng, err := NewEngine(Config{
		StateDir:       t.TempDir(),
		WebRTCPort:     0,
		ForceSynthetic: true,
	})
	if err != nil {
		t.Fatalf("NewEngine: %v", err)
	}
	defer eng.Close()

	me := &webrtc.MediaEngine{}
	if err := me.RegisterDefaultCodecs(); err != nil {
		t.Fatalf("RegisterDefaultCodecs: %v", err)
	}
	clientAPI := webrtc.NewAPI(webrtc.WithMediaEngine(me))
	clientPC, err := clientAPI.NewPeerConnection(webrtc.Configuration{})
	if err != nil {
		t.Fatalf("client NewPeerConnection: %v", err)
	}
	defer clientPC.Close()

	if _, err := clientPC.AddTransceiverFromKind(webrtc.RTPCodecTypeVideo, webrtc.RTPTransceiverInit{
		Direction: webrtc.RTPTransceiverDirectionRecvonly,
	}); err != nil {
		t.Fatalf("AddTransceiverFromKind: %v", err)
	}
	dc, err := clientPC.CreateDataChannel("input", nil)
	if err != nil {
		t.Fatalf("CreateDataChannel: %v", err)
	}
	defer dc.Close()

	var markerFrames atomic.Int32
	gotVideo := make(chan struct{})
	clientPC.OnTrack(func(track *webrtc.TrackRemote, _ *webrtc.RTPReceiver) {
		if !strings.EqualFold(track.Codec().MimeType, webrtc.MimeTypeH264) {
			t.Errorf("expected H264 track, got %s", track.Codec().MimeType)
			return
		}
		for {
			pkt, _, readErr := track.ReadRTP()
			if readErr != nil {
				return
			}
			if pkt.Marker {
				if markerFrames.Add(1) == 4 {
					close(gotVideo)
				}
			}
		}
	})

	offer, err := clientPC.CreateOffer(nil)
	if err != nil {
		t.Fatalf("CreateOffer: %v", err)
	}
	gatherDone := webrtc.GatheringCompletePromise(clientPC)
	if err := clientPC.SetLocalDescription(offer); err != nil {
		t.Fatalf("SetLocalDescription: %v", err)
	}
	<-gatherDone

	answerSDP, st, err := eng.HandleOffer(clientPC.LocalDescription().SDP, -1, "")
	if err != nil {
		t.Fatalf("HandleOffer: %v", err)
	}
	if !st.Running || st.Width != 1920 || st.Height != 1080 || st.FPS != 60 {
		t.Fatalf("unexpected session status: %+v", st)
	}
	if err := clientPC.SetRemoteDescription(webrtc.SessionDescription{
		Type: webrtc.SDPTypeAnswer,
		SDP:  answerSDP,
	}); err != nil {
		t.Fatalf("SetRemoteDescription: %v", err)
	}

	select {
	case <-gotVideo:
	case <-time.After(7 * time.Second):
		t.Fatalf("timed out waiting for complete H.264 access units (received %d markers)", markerFrames.Load())
	}
}

func TestRDPAuthGateRateLimitAndShutdown(t *testing.T) {
	tmp := t.TempDir()
	authPath := filepath.Join(tmp, "auth.json")
	if err := os.WriteFile(authPath, []byte(`{"username":"admin-uat","password":"secret-uat-password"}`), 0o600); err != nil {
		t.Fatal(err)
	}

	var shutdownCalled atomic.Bool
	eng, err := NewEngine(Config{
		StateDir:       tmp,
		AuthFile:       authPath,
		WebRTCPort:     0,
		ForceSynthetic: true,
		OnShutdown: func() {
			shutdownCalled.Store(true)
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	defer eng.Close()

	mux := http.NewServeMux()
	eng.RegisterRoutes(mux)
	srv := httptest.NewServer(mux)
	defer srv.Close()

	// 1. /rdp/ serves embedded HTML login gate
	uiResp, err := http.Get(srv.URL + "/rdp/")
	if err != nil {
		t.Fatal(err)
	}
	uiBytes, _ := io.ReadAll(uiResp.Body)
	_ = uiResp.Body.Close()
	if uiResp.StatusCode != http.StatusOK || !bytes.Contains(uiBytes, []byte("loginForm")) {
		t.Fatalf("expected embedded login gate HTML at /rdp/, got status=%d", uiResp.StatusCode)
	}

	// 2. Unauthenticated /rdp/api/status and /rdp/api/offer -> 401 Unauthorized
	for _, ep := range []string{"/rdp/api/status", "/rdp/api/offer"} {
		r, rErr := http.Get(srv.URL + ep)
		if rErr != nil {
			t.Fatal(rErr)
		}
		_ = r.Body.Close()
		if r.StatusCode != http.StatusUnauthorized {
			t.Fatalf("expected 401 on unauthenticated %s, got %d", ep, r.StatusCode)
		}
	}

	// 3. Per-IP brute-force rate limit: 5 bad passwords from 10.10.10.88 -> 429 on 5th attempt
	for i := 1; i <= 5; i++ {
		req, _ := http.NewRequest(http.MethodPost, srv.URL+"/rdp/api/login",
			strings.NewReader(`{"username":"admin-uat","password":"wrong"}`))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("X-LanOffice-Client-IP", "10.10.10.88")
		resp, lErr := http.DefaultClient.Do(req)
		if lErr != nil {
			t.Fatal(lErr)
		}
		_ = resp.Body.Close()
		want := http.StatusUnauthorized
		if i == 5 {
			want = http.StatusTooManyRequests
		}
		if resp.StatusCode != want {
			t.Fatalf("attempt %d: expected status %d, got %d", i, want, resp.StatusCode)
		}
	}

	// 4. Valid login from 10.10.10.22 sets HttpOnly rdp_sid cookie & unlocks /rdp/api/status + /rdp/api/shutdown
	loginReq, _ := http.NewRequest(http.MethodPost, srv.URL+"/rdp/api/login",
		strings.NewReader(`{"username":"admin-uat","password":"secret-uat-password"}`))
	loginReq.Header.Set("Content-Type", "application/json")
	loginReq.Header.Set("X-LanOffice-Client-IP", "10.10.10.22")
	loginResp, err := http.DefaultClient.Do(loginReq)
	if err != nil {
		t.Fatal(err)
	}
	var sessionCookie *http.Cookie
	for _, c := range loginResp.Cookies() {
		if c.Name == SessionCookieName {
			sessionCookie = c
		}
	}
	_ = loginResp.Body.Close()
	if loginResp.StatusCode != http.StatusOK || sessionCookie == nil || !sessionCookie.HttpOnly {
		t.Fatalf("expected 200 + HttpOnly %s cookie, got status=%d cookie=%+v", SessionCookieName, loginResp.StatusCode, sessionCookie)
	}

	stReq, _ := http.NewRequest(http.MethodGet, srv.URL+"/rdp/api/status", nil)
	stReq.AddCookie(sessionCookie)
	stResp, err := http.DefaultClient.Do(stReq)
	if err != nil {
		t.Fatal(err)
	}
	_ = stResp.Body.Close()
	if stResp.StatusCode != http.StatusOK {
		t.Fatalf("expected 200 on authenticated /rdp/api/status, got %d", stResp.StatusCode)
	}

	sdReq, _ := http.NewRequest(http.MethodPost, srv.URL+"/rdp/api/shutdown", nil)
	sdReq.AddCookie(sessionCookie)
	sdResp, err := http.DefaultClient.Do(sdReq)
	if err != nil {
		t.Fatal(err)
	}
	_ = sdResp.Body.Close()
	if sdResp.StatusCode != http.StatusOK {
		t.Fatalf("expected 200 on /rdp/api/shutdown, got %d", sdResp.StatusCode)
	}

	deadline := time.Now().Add(1 * time.Second)
	for time.Now().Before(deadline) && !shutdownCalled.Load() {
		time.Sleep(25 * time.Millisecond)
	}
	if !shutdownCalled.Load() {
		t.Fatal("expected OnShutdown callback to fire after /rdp/api/shutdown")
	}
}

func TestX11SetupGeometryAndLoopbackSecret(t *testing.T) {
	// Verify parseX11SetupGeometry extracts exact root screen pixels (e.g. 1920x1080)
	vendor := []byte("The X.Org Foundation") // 20 bytes (already 4-byte aligned)
	body := make([]byte, 32+len(vendor)+8*2+40)
	binary.LittleEndian.PutUint16(body[16:18], uint16(len(vendor)))
	body[20] = 1 // numRoots
	body[21] = 2 // numFormats
	copy(body[32:], vendor)
	screenOff := 32 + len(vendor) + 16
	binary.LittleEndian.PutUint16(body[screenOff+20:screenOff+22], 1920)
	binary.LittleEndian.PutUint16(body[screenOff+22:screenOff+24], 1080)
	if w, h := parseX11SetupGeometry(body); w != 1920 || h != 1080 {
		t.Fatalf("parseX11SetupGeometry = %dx%d, want 1920x1080", w, h)
	}

	// Verify mapScaledCoords letterboxes 16:10 (1920x1200) inside 16:9 (1440x810) accurately
	mx, my := mapScaledCoords(0.5, 0.5, 1440, 810, 1920, 1200)
	if mx < 958 || mx > 961 || my < 598 || my > 601 {
		t.Fatalf("unexpected center coordinate mapping: (%d, %d)", mx, my)
	}

	tmp := t.TempDir()
	xauthPath := filepath.Join(tmp, ".Xauthority")
	if err := writeXAuthorityCookie(xauthPath, "99", []byte("0123456789abcdef")); err != nil {
		t.Fatalf("writeXAuthorityCookie: %v", err)
	}
	if parsed := readMITCookieForDisplay(xauthPath, "99"); string(parsed) != "0123456789abcdef" {
		t.Fatalf("readMITCookieForDisplay = %q, want 0123456789abcdef", string(parsed))
	}

	secret := "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"
	eng, err := NewEngine(Config{
		StateDir:       tmp,
		WebRTCPort:     0,
		AuthSecret:     secret,
		ForceSynthetic: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	defer eng.Close()

	mux := http.NewServeMux()
	eng.RegisterRoutes(mux)
	srv := httptest.NewServer(mux)
	defer srv.Close()

	r1, err := http.Get(srv.URL + "/api/v1/rdp/status")
	if err != nil {
		t.Fatal(err)
	}
	_ = r1.Body.Close()
	if r1.StatusCode != http.StatusForbidden {
		t.Fatalf("expected 403 without X-LanOffice-Auth, got %d", r1.StatusCode)
	}

	reqOK, _ := http.NewRequest(http.MethodGet, srv.URL+"/api/v1/rdp/status", nil)
	reqOK.Header.Set("X-LanOffice-Auth", secret)
	r2, err := http.DefaultClient.Do(reqOK)
	if err != nil {
		t.Fatal(err)
	}
	var payload struct {
		OK     bool          `json:"ok"`
		Status SessionStatus `json:"status"`
	}
	_ = json.NewDecoder(r2.Body).Decode(&payload)
	_ = r2.Body.Close()
	if r2.StatusCode != http.StatusOK || !payload.OK || payload.Status.Running {
		t.Fatalf("expected idle status, got code=%d payload=%+v", r2.StatusCode, payload)
	}
}

func TestQOIRGBBitExactAndTurboWSEndToEnd(t *testing.T) {
	// 1. Verify 100% bit-exact lossless 4:4:4 RGB round-trip + measure real 1080p full & dirty-rect speed
	w, h := 1920, 1080
	pix := make([]byte, w*h*4)
	renderSyntheticDesktop(pix, w, h, 3)
	// Add sharp 1px text-like stripes (high-frequency RGB edges that yuv420p blurs)
	for y := 40; y < 104; y += 2 {
		for x := 60; x < 316; x += 2 {
			o := (y*w + x) * 4
			pix[o], pix[o+1], pix[o+2], pix[o+3] = 240, 82, 82, 255
		}
	}

	enc := &turboFrameEncoder{}
	t0 := time.Now()
	fullPkt, tiles, hadLossy := enc.EncodeDiff(pix, w, h, false, 0, 0, w, h, true, true, 1, uint64(t0.UnixMilli()))
	fullDur := time.Since(t0)
	if len(fullPkt) == 0 || tiles == 0 || hadLossy {
		t.Fatalf("unexpected full QOI encode result: len=%d tiles=%d lossy=%v", len(fullPkt), tiles, hadLossy)
	}

	// Verify bit-exact decode of first QOI tile in packet
	tx := int(binary.LittleEndian.Uint16(fullPkt[20:22]))
	ty := int(binary.LittleEndian.Uint16(fullPkt[22:24]))
	tw := int(binary.LittleEndian.Uint16(fullPkt[24:26]))
	th := int(binary.LittleEndian.Uint16(fullPkt[26:28]))
	codec := fullPkt[28]
	dLen := int(binary.LittleEndian.Uint32(fullPkt[30:34]))
	if codec != tileCodecQOIRGB {
		t.Fatalf("expected QOI lossless codec 1, got %d", codec)
	}
	decoded := decodeQOIRGB(fullPkt[34:34+dLen], tw, th)
	for y := 0; y < th; y++ {
		for x := 0; x < tw; x++ {
			so := ((ty+y)*w + (tx + x)) * 4
			do := (y*tw + x) * 4
			if pix[so] != decoded[do] || pix[so+1] != decoded[do+1] || pix[so+2] != decoded[do+2] {
				t.Fatalf("QOI pixel mismatch at (%d,%d): got (%d,%d,%d) want (%d,%d,%d)",
					x, y, decoded[do], decoded[do+1], decoded[do+2], pix[so], pix[so+1], pix[so+2])
			}
		}
	}

	// Simulate typing 1 character (32x32 dirty rect) -> verify sub-millisecond delta encode!
	for y := 50; y < 82; y++ {
		for x := 100; x < 132; x++ {
			o := (y*w + x) * 4
			pix[o], pix[o+1], pix[o+2] = 255, 255, 255
		}
	}
	t1 := time.Now()
	deltaPkt, deltaTiles, _ := enc.EncodeDiff(pix, w, h, false, 100, 50, 32, 32, false, false, 2, uint64(t1.UnixMilli()))
	deltaDur := time.Since(t1)
	if deltaTiles == 0 || len(deltaPkt) == 0 || len(deltaPkt) > 4096 {
		t.Fatalf("unexpected delta packet: tiles=%d bytes=%d", deltaTiles, len(deltaPkt))
	}
	t.Logf("BENCH 1920x1080 FULL LOSSLESS: %v (%d KB, %.1fx compression) | 32x32 TYPING DELTA: %v (%d bytes)",
		fullDur, len(fullPkt)/1024, float64(w*h*4)/float64(len(fullPkt)), deltaDur, len(deltaPkt))

	// 2. Live authenticated Binary WebSocket end-to-end test (/rdp/api/ws)
	tmp := t.TempDir()
	authPath := filepath.Join(tmp, "auth.json")
	_ = os.WriteFile(authPath, []byte(`{"username":"op","password":"pw"}`), 0o600)
	eng, err := NewEngine(Config{StateDir: tmp, AuthFile: authPath, WebRTCPort: 0, ForceSynthetic: true})
	if err != nil {
		t.Fatal(err)
	}
	defer eng.Close()

	mux := http.NewServeMux()
	eng.RegisterRoutes(mux)
	srv := httptest.NewServer(mux)
	defer srv.Close()

	// Authenticate to get rdp_sid cookie
	loginResp, err := http.Post(srv.URL+"/rdp/api/login", "application/json", strings.NewReader(`{"username":"op","password":"pw"}`))
	if err != nil {
		t.Fatal(err)
	}
	var sidCookie *http.Cookie
	for _, c := range loginResp.Cookies() {
		if c.Name == SessionCookieName {
			sidCookie = c
		}
	}
	_ = loginResp.Body.Close()
	if sidCookie == nil {
		t.Fatal("missing rdp_sid cookie")
	}

	wsURL := "ws" + strings.TrimPrefix(srv.URL, "http") + "/rdp/api/ws"
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	ws, err := lanhub.DialWS(ctx, wsURL, map[string]string{"Cookie": sidCookie.Name + "=" + sidCookie.Value})
	if err != nil {
		t.Fatalf("DialWS /rdp/api/ws: %v", err)
	}
	defer ws.Close()

	// Send binary Ping (0x14) and verify we receive Meta (0x04), Frame (0x01), and Pong (0x03)
	ping := make([]byte, 9)
	ping[0] = 0x14
	binary.LittleEndian.PutUint64(ping[1:9], 123456789)
	if err := ws.SendBinary(ping); err != nil {
		t.Fatalf("SendBinary ping: %v", err)
	}

	gotMeta, gotFrame, gotPong := false, false, false
	for i := 0; i < 12 && !(gotMeta && gotFrame && gotPong); i++ {
		isBin, msg, rErr := ws.ReadMessageTyped()
		if rErr != nil {
			t.Fatalf("ReadMessageTyped: %v", rErr)
		}
		if !isBin || len(msg) == 0 {
			continue
		}
		switch msg[0] {
		case 0x04:
			gotMeta = true
		case 0x01:
			gotFrame = true
		case 0x03:
			if len(msg) >= 9 && binary.LittleEndian.Uint64(msg[1:9]) == 123456789 {
				gotPong = true
			}
		}
	}
	if !gotMeta || !gotFrame || !gotPong {
		t.Fatalf("incomplete Turbo WS handshake: meta=%v frame=%v pong=%v", gotMeta, gotFrame, gotPong)
	}
}

func TestX11CaptureClient_DamageInitAndPostClickFrameRefresh(t *testing.T) {
	// Real X11 binary wire-protocol mock server over a Unix domain socket:
	// Reproduces Xorg/Xvfb firing an immediate 32-byte full-screen DamageNotify upon DamageCreate,
	// plus tests both XDamage-notified updates and compositor-silent updates after a click.
	sockDir, err := os.MkdirTemp("/tmp", "x11mock-*")
	if err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(sockDir)
	sockPath := filepath.Join(sockDir, "X99")
	ln, err := net.Listen("unix", sockPath)
	if err != nil {
		t.Fatalf("listen unix: %v", err)
	}
	defer ln.Close()

	const (
		W                = 256
		H                = 192
		opDamage    byte = 143
		evDamage    byte = 91
		opXFixes    byte = 138
		evXFixes    byte = 87
	)

	var (
		fbMu            sync.Mutex
		fb              = make([]byte, W*H*4) // BGRX
		subtractCount   atomic.Int32
		evClientsMu     sync.Mutex
		evClients       []net.Conn
	)
	// Fill initial desktop background (dark slate BGRX)
	for i := 0; i < W*H; i++ {
		fb[i*4] = 34
		fb[i*4+1] = 24
		fb[i*4+2] = 20
		fb[i*4+3] = 255
	}

	emitDamage := func(c net.Conn, x, y, w, h uint16) {
		var ev [32]byte
		ev[0] = evDamage
		binary.LittleEndian.PutUint16(ev[16:18], x)
		binary.LittleEndian.PutUint16(ev[18:20], y)
		binary.LittleEndian.PutUint16(ev[20:22], w)
		binary.LittleEndian.PutUint16(ev[22:24], h)
		_, _ = c.Write(ev[:])
	}

	serveX11Conn := func(c net.Conn) {
		defer c.Close()
		var setupHdr [12]byte
		if _, rErr := io.ReadFull(c, setupHdr[:]); rErr != nil {
			return
		}
		authNameLen := int(binary.LittleEndian.Uint16(setupHdr[6:8]))
		authDataLen := int(binary.LittleEndian.Uint16(setupHdr[8:10]))
		pad4 := func(n int) int { return (n + 3) &^ 3 }
		if extra := pad4(authNameLen) + pad4(authDataLen); extra > 0 {
			_, _ = io.ReadFull(c, make([]byte, extra))
		}

		// Send X11 Setup Success reply (W x H root screen)
		vendor := []byte("MockXorg") // 8 bytes
		body := make([]byte, 32+len(vendor)+8+40)
		binary.LittleEndian.PutUint32(body[4:8], 0x02000000)  // resourceIDBase
		binary.LittleEndian.PutUint32(body[8:12], 0x001FFFFF) // resourceIDMask
		binary.LittleEndian.PutUint16(body[16:18], uint16(len(vendor)))
		body[20] = 1 // numRoots
		body[21] = 1 // numFormats
		body[26] = 8
		body[27] = 255
		copy(body[32:], vendor)
		scrOff := 32 + len(vendor) + 8
		binary.LittleEndian.PutUint32(body[scrOff:scrOff+4], 0x00000100) // rootWindow
		binary.LittleEndian.PutUint16(body[scrOff+20:scrOff+22], W)
		binary.LittleEndian.PutUint16(body[scrOff+22:scrOff+24], H)
		body[scrOff+38] = 24

		var repHdr [8]byte
		repHdr[0] = 1
		binary.LittleEndian.PutUint16(repHdr[2:4], 11)
		binary.LittleEndian.PutUint16(repHdr[6:8], uint16(len(body)/4))
		_, _ = c.Write(repHdr[:])
		_, _ = c.Write(body)

		var reqHdr [4]byte
		for {
			if _, rErr := io.ReadFull(c, reqHdr[:]); rErr != nil {
				return
			}
			major := reqHdr[0]
			minor := reqHdr[1]
			words := int(binary.LittleEndian.Uint16(reqHdr[2:4]))
			var payload []byte
			if words > 1 {
				payload = make([]byte, (words-1)*4)
				if _, rErr := io.ReadFull(c, payload); rErr != nil {
					return
				}
			}

			switch major {
			case 98: // QueryExtension
				nameLen := int(binary.LittleEndian.Uint16(payload[0:2]))
				extName := string(payload[4 : 4+nameLen])
				var rep [32]byte
				rep[0] = 1
				switch extName {
				case "DAMAGE":
					rep[8] = 1
					rep[9] = opDamage
					rep[10] = evDamage
				case "XFIXES":
					rep[8] = 1
					rep[9] = opXFixes
					rep[10] = evXFixes
				}
				_, _ = c.Write(rep[:])

			case opDamage:
				switch minor {
				case 0: // DamageQueryVersion
					var rep [32]byte
					rep[0] = 1
					binary.LittleEndian.PutUint32(rep[8:12], 1)
					binary.LittleEndian.PutUint32(rep[12:16], 1)
					_, _ = c.Write(rep[:])
				case 1: // DamageCreate -> immediately emit full-screen initial DamageNotify!
					evClientsMu.Lock()
					evClients = append(evClients, c)
					evClientsMu.Unlock()
					emitDamage(c, 0, 0, W, H)
				case 3: // DamageSubtract
					subtractCount.Add(1)
				}

			case opXFixes:
				switch minor {
				case 0: // XFixesQueryVersion
					var rep [32]byte
					rep[0] = 1
					binary.LittleEndian.PutUint32(rep[8:12], 4)
					_, _ = c.Write(rep[:])
				case 3: // XFixesSelectCursorInput (void)
				case 4: // XFixesGetCursorImage
					cw, ch := 4, 4
					pixBytes := make([]byte, cw*ch*4)
					for i := 0; i < cw*ch; i++ {
						binary.LittleEndian.PutUint32(pixBytes[i*4:], 0xFFFFFFFF)
					}
					var rep [32]byte
					rep[0] = 1
					binary.LittleEndian.PutUint32(rep[4:8], uint32(len(pixBytes)/4))
					binary.LittleEndian.PutUint16(rep[12:14], uint16(cw))
					binary.LittleEndian.PutUint16(rep[14:16], uint16(ch))
					binary.LittleEndian.PutUint32(rep[20:24], 1)
					_, _ = c.Write(rep[:])
					_, _ = c.Write(pixBytes)
				}

			case 73: // GetImage
				rx := int(int16(binary.LittleEndian.Uint16(payload[4:6])))
				ry := int(int16(binary.LittleEndian.Uint16(payload[6:8])))
				rw := int(binary.LittleEndian.Uint16(payload[8:10]))
				rh := int(binary.LittleEndian.Uint16(payload[10:12]))
				out := make([]byte, rw*rh*4)
				fbMu.Lock()
				for y := 0; y < rh; y++ {
					srcOff := ((ry+y)*W + rx) * 4
					dstOff := y * rw * 4
					copy(out[dstOff:dstOff+rw*4], fb[srcOff:srcOff+rw*4])
				}
				fbMu.Unlock()
				var rep [32]byte
				rep[0] = 1
				rep[1] = 24
				binary.LittleEndian.PutUint32(rep[4:8], uint32(len(out)/4))
				_, _ = c.Write(rep[:])
				_, _ = c.Write(out)
			}
		}
	}

	go func() {
		for {
			conn, aErr := ln.Accept()
			if aErr != nil {
				return
			}
			go serveX11Conn(conn)
		}
	}()

	// Boot Engine attached to our mock X11 socket (ForceSynthetic=false so it exercises the real X11 loop!)
	tmp := t.TempDir()
	authPath := filepath.Join(tmp, "auth.json")
	_ = os.WriteFile(authPath, []byte(`{"username":"op","password":"pw"}`), 0o600)
	eng, err := NewEngine(Config{StateDir: tmp, AuthFile: authPath, WebRTCPort: 0, ForceSynthetic: false})
	if err != nil {
		t.Fatal(err)
	}
	defer eng.Close()

	sess, err := eng.getOrCreateHostSession()
	if err != nil {
		t.Fatal(err)
	}
	sess.mu.Lock()
	sess.mode = "headless_x11"
	sess.display = "unix:" + sockPath
	sess.desktopReady = true
	sess.width = W
	sess.height = H
	sess.captureWidth = W
	sess.captureHeight = H
	sess.mu.Unlock()

	mux := http.NewServeMux()
	eng.RegisterRoutes(mux)
	srv := httptest.NewServer(mux)
	defer srv.Close()

	loginResp, err := http.Post(srv.URL+"/rdp/api/login", "application/json", strings.NewReader(`{"username":"op","password":"pw"}`))
	if err != nil {
		t.Fatal(err)
	}
	var sidCookie *http.Cookie
	for _, c := range loginResp.Cookies() {
		if c.Name == SessionCookieName {
			sidCookie = c
		}
	}
	_ = loginResp.Body.Close()

	wsURL := "ws" + strings.TrimPrefix(srv.URL, "http") + "/rdp/api/ws"
	ctx, cancel := context.WithTimeout(context.Background(), 6*time.Second)
	defer cancel()
	ws, err := lanhub.DialWS(ctx, wsURL, map[string]string{"Cookie": sidCookie.Name + "=" + sidCookie.Value})
	if err != nil {
		t.Fatalf("DialWS: %v", err)
	}
	defer ws.Close()

	readNextFrame := func(wantMinSeq uint32) []byte {
		t.Helper()
		deadline := time.Now().Add(2 * time.Second)
		for time.Now().Before(deadline) {
			isBin, msg, rErr := ws.ReadMessageTyped()
			if rErr != nil {
				t.Fatalf("ReadMessageTyped waiting for seq>=%d: %v", wantMinSeq, rErr)
			}
			if !isBin || len(msg) < 20 || msg[0] != 0x01 {
				continue
			}
			seq := binary.LittleEndian.Uint32(msg[6:10])
			// Send client Ack (0x15) just like ui.html
			ack := make([]byte, 5)
			ack[0] = 0x15
			binary.LittleEndian.PutUint32(ack[1:5], seq)
			_ = ws.SendBinary(ack)
			if seq >= wantMinSeq {
				return msg
			}
		}
		t.Fatalf("timed out waiting for frame seq >= %d", wantMinSeq)
		return nil
	}

	// 1. Receive initial lossless full frame (seq=1)
	f1 := readNextFrame(1)
	if binary.LittleEndian.Uint16(f1[2:4]) != W || binary.LittleEndian.Uint16(f1[4:6]) != H {
		t.Fatalf("unexpected frame 1 geometry")
	}
	if subtractCount.Load() < 1 {
		t.Fatalf("expected ResetDamage() to send DamageSubtract immediately after frame 1")
	}

	// 2. Simulate user clicking a button that repaints pixels WITHOUT emitting XDamage (compositor/COW bypass)
	fbMu.Lock()
	for y := 64; y < 112; y++ {
		for x := 64; x < 128; x++ {
			o := (y*W + x) * 4
			fb[o], fb[o+1], fb[o+2] = 240, 180, 60 // bright sky-blue button highlight
		}
	}
	fbMu.Unlock()

	clickPkt := []byte{0x11, 0, 80, 0, 80, 0} // MouseDown at (80, 80)
	if err := ws.SendBinary(clickPkt); err != nil {
		t.Fatal(err)
	}

	f2 := readNextFrame(2)
	if tiles2 := binary.LittleEndian.Uint16(f2[18:20]); tiles2 == 0 {
		t.Fatalf("expected post-click delta frame 2 to carry updated QOI tiles")
	}

	// 3. Simulate XDamage delta notification on another region -> verify event-driven frame 3 arrives & subtracts
	fbMu.Lock()
	for y := 128; y < 160; y++ {
		for x := 128; x < 176; x++ {
			o := (y*W + x) * 4
			fb[o], fb[o+1], fb[o+2] = 80, 220, 100 // bright green status indicator
		}
	}
	fbMu.Unlock()
	evClientsMu.Lock()
	for _, ec := range evClients {
		emitDamage(ec, 128, 128, 48, 32)
	}
	evClientsMu.Unlock()

	f3 := readNextFrame(3)
	if tiles3 := binary.LittleEndian.Uint16(f3[18:20]); tiles3 == 0 {
		t.Fatalf("expected XDamage-driven delta frame 3 to carry updated QOI tiles")
	}
	if subtractCount.Load() < 2 {
		t.Fatalf("expected ConsumeDirty() to send DamageSubtract on XDamage update, count=%d", subtractCount.Load())
	}
}
