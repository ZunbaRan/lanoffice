package remotedesktop

import (
	"bytes"
	"encoding/binary"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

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
