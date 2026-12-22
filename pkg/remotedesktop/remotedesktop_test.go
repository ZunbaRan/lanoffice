package remotedesktop

import (
	"os/exec"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/pion/webrtc/v4"
)

func TestWebRTCH264EndToEndStream(t *testing.T) {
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

	// Build a client PeerConnection matching a browser viewer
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

	var rtpPackets atomic.Int32
	gotVideo := make(chan struct{})
	clientPC.OnTrack(func(track *webrtc.TrackRemote, _ *webrtc.RTPReceiver) {
		if !strings.EqualFold(track.Codec().MimeType, webrtc.MimeTypeH264) {
			t.Errorf("expected H264 track, got %s", track.Codec().MimeType)
			return
		}
		for {
			_, _, readErr := track.ReadRTP()
			if readErr != nil {
				return
			}
			if rtpPackets.Add(1) == 5 {
				close(gotVideo)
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
	if !st.Running || st.VaultKey != "owner-luhuanyu" {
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
	case <-time.After(6 * time.Second):
		t.Fatalf("timed out waiting for H.264 RTP video packets (received %d)", rtpPackets.Load())
	}
}
