package remotedesktop

import (
	"encoding/json"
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
		OwnersDir:      t.TempDir(),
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

	answerSDP, st, err := eng.HandleOffer("owner-luhuanyu", "luhuanyu", true, clientPC.LocalDescription().SDP, -1)
	if err != nil {
		t.Fatalf("HandleOffer: %v", err)
	}
	if !st.Running || st.VaultKey != "owner-luhuanyu" || st.Width != 1280 || st.Height != 720 {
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

func TestRDPLoopbackSecretAndXAuthority(t *testing.T) {
	tmp := t.TempDir()
	xauthPath := filepath.Join(tmp, ".Xauthority")
	if err := writeXAuthorityCookie(xauthPath, "101", []byte("0123456789abcdef")); err != nil {
		t.Fatalf("writeXAuthorityCookie: %v", err)
	}
	st, err := os.Stat(xauthPath)
	if err != nil || st.Mode().Perm() != 0o600 || st.Size() < 32 {
		t.Fatalf("expected 0600 non-empty .Xauthority file, got mode=%v size=%d err=%v", st.Mode().Perm(), st.Size(), err)
	}
	if parsedCookie := readFirstMITCookie(xauthPath); string(parsedCookie) != "0123456789abcdef" {
		t.Fatalf("readFirstMITCookie = %q, want 0123456789abcdef", string(parsedCookie))
	}

	secret := "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"
	eng, err := NewEngine(Config{
		OwnersDir:      tmp,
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

	// 1. Missing X-LanOffice-Auth secret -> 403 Forbidden
	r1, err := http.Get(srv.URL + "/api/v1/rdp/status")
	if err != nil {
		t.Fatal(err)
	}
	_ = r1.Body.Close()
	if r1.StatusCode != http.StatusForbidden {
		t.Fatalf("expected 403 without X-LanOffice-Auth, got %d", r1.StatusCode)
	}

	// 2. Path traversal vault key -> 400 Bad Request
	reqBad, _ := http.NewRequest(http.MethodGet, srv.URL+"/api/v1/rdp/status", nil)
	reqBad.Header.Set("X-LanOffice-Auth", secret)
	reqBad.Header.Set("X-LanOffice-Vault-Key", "../escape")
	r2, err := http.DefaultClient.Do(reqBad)
	if err != nil {
		t.Fatal(err)
	}
	_ = r2.Body.Close()
	if r2.StatusCode != http.StatusBadRequest {
		t.Fatalf("expected 400 on traversal vault key, got %d", r2.StatusCode)
	}

	// 3. Valid auth + read-only status does NOT start a session
	reqOK, _ := http.NewRequest(http.MethodGet, srv.URL+"/api/v1/rdp/status", nil)
	reqOK.Header.Set("X-LanOffice-Auth", secret)
	reqOK.Header.Set("X-LanOffice-Vault-Key", "owner-bob")
	r3, err := http.DefaultClient.Do(reqOK)
	if err != nil {
		t.Fatal(err)
	}
	var body struct {
		OK     bool          `json:"ok"`
		Status SessionStatus `json:"status"`
	}
	_ = json.NewDecoder(r3.Body).Decode(&body)
	_ = r3.Body.Close()
	if r3.StatusCode != http.StatusOK || !body.OK || body.Status.Running {
		t.Fatalf("expected read-only idle status, got code=%d body=%+v", r3.StatusCode, body)
	}
}
