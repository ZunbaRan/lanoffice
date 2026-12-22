package remotedesktop

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/pion/webrtc/v4"
	"github.com/pion/webrtc/v4/pkg/media"
	"github.com/pion/webrtc/v4/pkg/media/h264reader"
)

// ScreenOption describes a selectable display source (e.g. macOS physical vs Yomado virtual display).
type ScreenOption struct {
	Index    int    `json:"index"`
	AVDevice int    `json:"av_device"`
	Label    string `json:"label"`
}

// SessionStatus reports the live health and telemetry of an Owner's WebRTC H.264 desktop session.
type SessionStatus struct {
	VaultKey       string         `json:"vault_key"`
	OwnerName      string         `json:"owner_name"`
	OS             string         `json:"os"`
	Mode           string         `json:"mode"` // "xvfb" | "macos_screen" | "standby" | "isolated_standby"
	Running        bool           `json:"running"`
	Display        string         `json:"display,omitempty"`
	HomeDir        string         `json:"home_dir,omitempty"`
	Width          int            `json:"width"`
	Height         int            `json:"height"`
	FPS            int            `json:"fps"`
	Encoder        string         `json:"encoder,omitempty"`
	FramesSent     uint64         `json:"frames_sent"`
	PeerCount      int32          `json:"peer_count"`
	WebRTCPort     int            `json:"webrtc_port"`
	SelectedScreen int            `json:"selected_screen"`
	Screens        []ScreenOption `json:"screens,omitempty"`
	CaptureNote    string         `json:"capture_note,omitempty"`
}

// Config configures the WebRTC + H.264 Remote Desktop Engine.
type Config struct {
	OwnersDir    string
	WebRTCPort   int
	ForceSynthetic bool // used in headless unit tests to stream lavfi H.264 immediately
}

// Engine manages per-Owner isolated virtual desktops (Xvfb on Linux UAT, Yomado/AVFoundation on macOS)
// and streams low-latency H.264 video + DataChannel input over single-port multiplexed WebRTC (UDP + ICE-TCP).
type Engine struct {
	cfg        Config
	api        *webrtc.API
	udpConn    net.PacketConn
	tcpLn      *net.TCPListener
	webrtcPort int

	mu       sync.Mutex
	sessions map[string]*OwnerDesktopSession
	closed   bool
	stopCh   chan struct{}
}

func NewEngine(cfg Config) (*Engine, error) {
	if strings.TrimSpace(cfg.OwnersDir) == "" {
		home, _ := os.UserHomeDir()
		cfg.OwnersDir = filepath.Join(home, ".lanoffice", "owners")
	}
	_ = os.MkdirAll(cfg.OwnersDir, 0o755)

	me := &webrtc.MediaEngine{}
	if err := me.RegisterCodec(webrtc.RTPCodecParameters{
		RTPCodecCapability: webrtc.RTPCodecCapability{
			MimeType:     webrtc.MimeTypeH264,
			ClockRate:    90000,
			Channels:     0,
			SDPFmtpLine:  "level-asymmetry-allowed=1;packetization-mode=1;profile-level-id=42e01f",
			RTCPFeedback: nil,
		},
		PayloadType: 102,
	}, webrtc.RTPCodecTypeVideo); err != nil {
		return nil, err
	}

	se := webrtc.SettingEngine{}
	se.SetNetworkTypes([]webrtc.NetworkType{
		webrtc.NetworkTypeUDP4,
		webrtc.NetworkTypeTCP4,
	})

	// Bind single-port ICE-UDP + passive ICE-TCP mux so corporate UAT firewalls blocking UDP fall back to TCP cleanly.
	preferred := cfg.WebRTCPort
	if preferred < 0 {
		preferred = 0
	}
	udpConn, err := net.ListenUDP("udp4", &net.UDPAddr{Port: preferred})
	if err != nil && preferred > 0 {
		udpConn, err = net.ListenUDP("udp4", &net.UDPAddr{Port: 0})
	}
	if err != nil {
		return nil, fmt.Errorf("bind webrtc UDP mux: %w", err)
	}
	actualPort := udpConn.LocalAddr().(*net.UDPAddr).Port
	se.SetICEUDPMux(webrtc.NewICEUDPMux(nil, udpConn))

	var tcpLn *net.TCPListener
	if ln, tErr := net.ListenTCP("tcp4", &net.TCPAddr{Port: actualPort}); tErr == nil {
		tcpLn = ln
		se.SetICETCPMux(webrtc.NewICETCPMux(nil, ln, 32))
	}

	e := &Engine{
		cfg:        cfg,
		api:        webrtc.NewAPI(webrtc.WithMediaEngine(me), webrtc.WithSettingEngine(se)),
		udpConn:    udpConn,
		tcpLn:      tcpLn,
		webrtcPort: actualPort,
		sessions:   map[string]*OwnerDesktopSession{},
		stopCh:     make(chan struct{}),
	}
	go e.idleReaperLoop()
	return e, nil
}

func (e *Engine) WebRTCPort() int {
	return e.webrtcPort
}

func (e *Engine) Close() {
	e.mu.Lock()
	if e.closed {
		e.mu.Unlock()
		return
	}
	e.closed = true
	close(e.stopCh)
	list := make([]*OwnerDesktopSession, 0, len(e.sessions))
	for _, s := range e.sessions {
		list = append(list, s)
	}
	e.sessions = map[string]*OwnerDesktopSession{}
	e.mu.Unlock()

	for _, s := range list {
		s.Stop()
	}
	if e.tcpLn != nil {
		_ = e.tcpLn.Close()
	}
	if e.udpConn != nil {
		_ = e.udpConn.Close()
	}
}

func (e *Engine) idleReaperLoop() {
	tk := time.NewTicker(45 * time.Second)
	defer tk.Stop()
	for {
		select {
		case <-e.stopCh:
			return
		case <-tk.C:
			now := time.Now()
			var stale []*OwnerDesktopSession
			e.mu.Lock()
			for k, s := range e.sessions {
				if atomic.LoadInt32(&s.peerCount) <= 0 && now.Sub(s.lastActive()) > 12*time.Minute {
					stale = append(stale, s)
					delete(e.sessions, k)
				}
			}
			e.mu.Unlock()
			for _, s := range stale {
				s.Stop()
			}
		}
	}
}

func (e *Engine) getOrCreateSession(vaultKey, ownerName string, isPrimaryOwner bool) (*OwnerDesktopSession, error) {
	vaultKey = sanitizeVaultKey(vaultKey)
	if vaultKey == "" {
		return nil, errors.New("missing vault key")
	}
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.closed {
		return nil, errors.New("engine closed")
	}
	if s, ok := e.sessions[vaultKey]; ok {
		s.touch()
		return s, nil
	}
	track, err := webrtc.NewTrackLocalStaticSample(
		webrtc.RTPCodecCapability{MimeType: webrtc.MimeTypeH264},
		"video",
		"lawrence-desktop-"+vaultKey,
	)
	if err != nil {
		return nil, err
	}
	homeDir := filepath.Join(e.cfg.OwnersDir, vaultKey, "desktop-home")
	_ = os.MkdirAll(homeDir, 0o755)

	screens := []ScreenOption{}
	selectedScreen := 0
	if runtime.GOOS == "darwin" && !e.cfg.ForceSynthetic {
		screens = discoverMacScreens()
		// Prefer secondary / Yomado virtual display if present so host main screen stays untouched!
		if len(screens) > 1 {
			selectedScreen = screens[len(screens)-1].Index
		}
	}

	s := &OwnerDesktopSession{
		engine:         e,
		vaultKey:       vaultKey,
		ownerName:      ownerName,
		isPrimaryOwner: isPrimaryOwner,
		homeDir:        homeDir,
		width:          1280,
		height:         800,
		fps:            24,
		videoTrack:     track,
		screens:        screens,
		selectedScreen: selectedScreen,
		lastActiveAt:   time.Now(),
	}
	e.sessions[vaultKey] = s
	return s, nil
}

// OwnerDesktopSession encapsulates one Owner's isolated virtual display + H.264 encoder + WebRTC peers.
type OwnerDesktopSession struct {
	engine         *Engine
	vaultKey       string
	ownerName      string
	isPrimaryOwner bool
	homeDir        string
	width          int
	height         int
	fps            int
	videoTrack     *webrtc.TrackLocalStaticSample

	mu             sync.Mutex
	running        bool
	mode           string
	display        string
	encoder        string
	captureNote    string
	screens        []ScreenOption
	selectedScreen int
	xvfbCmd        *exec.Cmd
	wmCmd          *exec.Cmd
	captureCancel  context.CancelFunc
	captureDone    chan struct{}
	lastActiveAt   time.Time

	framesSent uint64
	peerCount  int32
}

func (s *OwnerDesktopSession) touch() {
	s.mu.Lock()
	s.lastActiveAt = time.Now()
	s.mu.Unlock()
}

func (s *OwnerDesktopSession) lastActive() time.Time {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.lastActiveAt
}

func (s *OwnerDesktopSession) Status() SessionStatus {
	s.mu.Lock()
	defer s.mu.Unlock()
	return SessionStatus{
		VaultKey:       s.vaultKey,
		OwnerName:      s.ownerName,
		OS:             runtime.GOOS,
		Mode:           s.mode,
		Running:        s.running,
		Display:        s.display,
		HomeDir:        s.homeDir,
		Width:          s.width,
		Height:         s.height,
		FPS:            s.fps,
		Encoder:        s.encoder,
		FramesSent:     atomic.LoadUint64(&s.framesSent),
		PeerCount:      atomic.LoadInt32(&s.peerCount),
		WebRTCPort:     s.engine.webrtcPort,
		SelectedScreen: s.selectedScreen,
		Screens:        append([]ScreenOption(nil), s.screens...),
		CaptureNote:    s.captureNote,
	}
}

func (s *OwnerDesktopSession) EnsureStarted() error {
	s.mu.Lock()
	if s.running {
		s.lastActiveAt = time.Now()
		s.mu.Unlock()
		return nil
	}
	if _, err := exec.LookPath("ffmpeg"); err != nil {
		s.mu.Unlock()
		return errors.New("ffmpeg is required for H.264 remote desktop encoding")
	}

	if runtime.GOOS == "linux" && !s.engine.cfg.ForceSynthetic {
		s.startLinuxXvfbLocked()
	} else if runtime.GOOS == "darwin" && !s.engine.cfg.ForceSynthetic {
		if !s.isPrimaryOwner {
			s.mode = "isolated_standby"
			s.captureNote = "macOS native screen is restricted to the primary host owner; non-primary owners require Linux UAT Xvfb isolation."
		} else {
			s.mode = "macos_screen"
		}
	} else {
		s.mode = "standby"
	}

	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	s.captureCancel = cancel
	s.captureDone = done
	s.running = true
	s.lastActiveAt = time.Now()
	s.mu.Unlock()

	go s.captureLoop(ctx, done)
	return nil
}

func (s *OwnerDesktopSession) startLinuxXvfbLocked() {
	xvfbBin, err := exec.LookPath("Xvfb")
	if err != nil {
		s.mode = "standby"
		s.captureNote = "Xvfb not installed yet on Linux host (install 'xvfb openbox xdotool ffmpeg' for full virtual X11 apps); streaming standby canvas."
		return
	}
	dispNum := allocateFreeX11Display()
	disp := fmt.Sprintf(":%d", dispNum)
	xvfb := exec.Command(xvfbBin, disp, "-screen", "0", fmt.Sprintf("%dx%dx24", s.width, s.height), "-ac", "-nolisten", "tcp")
	xvfb.Env = append(os.Environ(), "HOME="+s.homeDir)
	if err := xvfb.Start(); err != nil {
		s.mode = "standby"
		s.captureNote = "Failed to start Xvfb: " + err.Error()
		return
	}
	s.xvfbCmd = xvfb
	s.display = disp
	s.mode = "xvfb"
	time.Sleep(250 * time.Millisecond)

	env := append(os.Environ(), "DISPLAY="+disp, "HOME="+s.homeDir)
	if xset, err := exec.LookPath("xsetroot"); err == nil {
		_ = exec.Command(xset, "-display", disp, "-solid", "#1E2430").Start()
	}
	for _, wm := range []string{"openbox", "fluxbox", "xfwm4"} {
		if wmBin, err := exec.LookPath(wm); err == nil {
			cmd := exec.Command(wmBin)
			cmd.Env = env
			if cmd.Start() == nil {
				s.wmCmd = cmd
				break
			}
		}
	}
}

func (s *OwnerDesktopSession) SetScreenIndex(idx int) error {
	s.mu.Lock()
	if idx < 0 || idx >= len(s.screens) {
		s.mu.Unlock()
		return errors.New("invalid screen index")
	}
	if s.selectedScreen == idx && s.running {
		s.mu.Unlock()
		return nil
	}
	s.selectedScreen = idx
	cancel := s.captureCancel
	done := s.captureDone
	s.running = false
	s.mu.Unlock()

	if cancel != nil {
		cancel()
	}
	if done != nil {
		select {
		case <-done:
		case <-time.After(2 * time.Second):
		}
	}
	return s.EnsureStarted()
}

func (s *OwnerDesktopSession) Stop() {
	s.mu.Lock()
	cancel := s.captureCancel
	done := s.captureDone
	xvfb := s.xvfbCmd
	wm := s.wmCmd
	s.captureCancel = nil
	s.captureDone = nil
	s.xvfbCmd = nil
	s.wmCmd = nil
	s.running = false
	s.mu.Unlock()

	if cancel != nil {
		cancel()
	}
	if done != nil {
		select {
		case <-done:
		case <-time.After(2 * time.Second):
		}
	}
	if wm != nil && wm.Process != nil {
		_ = wm.Process.Kill()
		_, _ = wm.Process.Wait()
	}
	if xvfb != nil && xvfb.Process != nil {
		_ = xvfb.Process.Kill()
		_, _ = xvfb.Process.Wait()
	}
}

func (s *OwnerDesktopSession) captureLoop(ctx context.Context, done chan struct{}) {
	defer close(done)
	forceStandby := false

	for {
		select {
		case <-ctx.Done():
			return
		default:
		}

		args, encName, isRealScreen := s.buildFFmpegArgs(forceStandby)
		s.mu.Lock()
		s.encoder = encName
		s.mu.Unlock()

		gotFrames, err := s.runOneFFmpegStream(ctx, args)
		if ctx.Err() != nil {
			return
		}
		if isRealScreen && !gotFrames {
			// ScreenCapture / TCC permission unavailable in headless background daemon -> fall back cleanly to standby H.264 stream
			forceStandby = true
			s.mu.Lock()
			s.mode = "standby"
			if err != nil {
				s.captureNote = "Live screen capture unavailable (" + err.Error() + "); streaming standby H.264 canvas."
			} else {
				s.captureNote = "Grant Screen Recording permission (or use Linux UAT Xvfb) for OS window capture; streaming standby H.264 canvas."
			}
			s.mu.Unlock()
			continue
		}

		select {
		case <-ctx.Done():
			return
		case <-time.After(800 * time.Millisecond):
		}
	}
}

func (s *OwnerDesktopSession) buildFFmpegArgs(forceStandby bool) (args []string, encoder string, isRealScreen bool) {
	s.mu.Lock()
	mode := s.mode
	disp := s.display
	screens := append([]ScreenOption(nil), s.screens...)
	sel := s.selectedScreen
	w, h, fps := s.width, s.height, s.fps
	s.mu.Unlock()

	if !forceStandby && mode == "xvfb" && disp != "" {
		return []string{
			"-hide_banner", "-loglevel", "error",
			"-f", "x11grab",
			"-framerate", strconv.Itoa(fps),
			"-video_size", fmt.Sprintf("%dx%d", w, h),
			"-draw_mouse", "1",
			"-i", disp + ".0",
			"-c:v", "libx264",
			"-preset", "ultrafast",
			"-tune", "zerolatency",
			"-profile:v", "baseline",
			"-level", "3.1",
			"-pix_fmt", "yuv420p",
			"-bf", "0",
			"-g", "15",
			"-b:v", "2400k",
			"-maxrate", "3000k",
			"-bufsize", "1500k",
			"-r", strconv.Itoa(fps),
			"-f", "h264", "pipe:1",
		}, "libx264 (x11grab)", true
	}

	if !forceStandby && mode == "macos_screen" && len(screens) > 0 {
		if sel < 0 || sel >= len(screens) {
			sel = 0
		}
		avDev := screens[sel].AVDevice
		// Prefer Apple Silicon VideoToolbox hardware H.264 encoder (< 2% CPU)
		return []string{
			"-hide_banner", "-loglevel", "error",
			"-f", "avfoundation",
			"-capture_cursor", "1",
			"-framerate", strconv.Itoa(fps),
			"-i", fmt.Sprintf("%d:none", avDev),
			"-vf", fmt.Sprintf("scale=%d:-2,format=yuv420p", w),
			"-r", strconv.Itoa(fps),
			"-c:v", "h264_videotoolbox",
			"-realtime", "true",
			"-allow_sw", "1",
			"-profile:v", "baseline",
			"-bf", "0",
			"-g", "15",
			"-b:v", "2800k",
			"-f", "h264", "pipe:1",
		}, fmt.Sprintf("h264_videotoolbox (%s)", screens[sel].Label), true
	}

	// Cross-platform zero-permission synthetic H.264 stream (used in tests & standby mode)
	return []string{
		"-hide_banner", "-loglevel", "error",
		"-re",
		"-f", "lavfi",
		"-i", fmt.Sprintf("testsrc2=size=%dx%d:rate=%d", 960, 540, 15),
		"-c:v", "libx264",
		"-preset", "ultrafast",
		"-tune", "zerolatency",
		"-profile:v", "baseline",
		"-level", "3.1",
		"-pix_fmt", "yuv420p",
		"-bf", "0",
		"-g", "15",
		"-b:v", "900k",
		"-f", "h264", "pipe:1",
	}, "libx264 (lavfi-standby)", false
}

var annexBStartCode = []byte{0x00, 0x00, 0x00, 0x01}

func (s *OwnerDesktopSession) runOneFFmpegStream(ctx context.Context, args []string) (bool, error) {
	streamCtx, cancel := context.WithCancel(ctx)
	defer cancel()

	cmd := exec.CommandContext(streamCtx, "ffmpeg", args...)
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return false, err
	}
	var errBuf bytes.Buffer
	cmd.Stderr = &errBuf
	if err := cmd.Start(); err != nil {
		return false, err
	}

	var firstFrame atomic.Bool
	// Guard against AVFoundation / X11 hanging silently without producing H.264 NALs
	go func() {
		select {
		case <-streamCtx.Done():
			return
		case <-time.After(3500 * time.Millisecond):
			if !firstFrame.Load() {
				cancel()
			}
		}
	}()

	reader, err := h264reader.NewReader(stdout)
	if err != nil {
		cancel()
		_ = cmd.Wait()
		return false, err
	}

	frameDur := time.Second / time.Duration(maxInt(1, s.fps))
	var cachedSPS, cachedPPS []byte

	nalCh := make(chan *h264reader.NAL, 48)
	go func() {
		defer close(nalCh)
		for {
			nal, rErr := reader.NextNAL()
			if rErr != nil {
				return
			}
			if nal == nil || len(nal.Data) == 0 {
				continue
			}
			select {
			case nalCh <- nal:
			case <-streamCtx.Done():
				return
			}
		}
	}()

	var frameBuf bytes.Buffer
	hasSlice := false
	lastFlush := time.Now()
	flushTimer := time.NewTimer(time.Hour)
	if !flushTimer.Stop() {
		select {
		case <-flushTimer.C:
		default:
		}
	}
	defer flushTimer.Stop()

	flushFrame := func() {
		if !hasSlice {
			return
		}
		now := time.Now()
		dur := now.Sub(lastFlush)
		if !firstFrame.Load() || dur < frameDur/3 || dur > frameDur*6 {
			dur = frameDur
		}
		lastFlush = now
		firstFrame.Store(true)
		atomic.AddUint64(&s.framesSent, 1)
		payload := append([]byte(nil), frameBuf.Bytes()...)
		frameBuf.Reset()
		hasSlice = false
		_ = s.videoTrack.WriteSample(media.Sample{
			Data:     payload,
			Duration: dur,
		})
	}

	armFlush := func() {
		if !flushTimer.Stop() {
			select {
			case <-flushTimer.C:
			default:
			}
		}
		flushTimer.Reset(1500 * time.Microsecond)
	}

	loopOpen := true
	for loopOpen {
		select {
		case <-streamCtx.Done():
			loopOpen = false
		case <-flushTimer.C:
			flushFrame()
		case nal, ok := <-nalCh:
			if !ok {
				flushFrame()
				loopOpen = false
				break
			}
			switch nal.UnitType {
			case h264reader.NalUnitTypeSPS:
				cachedSPS = append([]byte(nil), nal.Data...)
			case h264reader.NalUnitTypePPS:
				cachedPPS = append([]byte(nil), nal.Data...)
			case h264reader.NalUnitType(9): // Access Unit Delimiter (AUD)
				if hasSlice {
					flushFrame()
				}
			case h264reader.NalUnitTypeCodedSliceIdr, h264reader.NalUnitTypeCodedSliceNonIdr:
				// In H.264 slice_header(), first_mb_in_slice is the first ue(v) bitfield; MSB == 1 means first_mb_in_slice == 0 (start of a new frame).
				isFirstSlice := len(nal.Data) > 1 && (nal.Data[1]&0x80) != 0
				if hasSlice && isFirstSlice {
					flushFrame()
				}
				if !hasSlice && nal.UnitType == h264reader.NalUnitTypeCodedSliceIdr {
					if len(cachedSPS) > 0 {
						frameBuf.Write(annexBStartCode)
						frameBuf.Write(cachedSPS)
					}
					if len(cachedPPS) > 0 {
						frameBuf.Write(annexBStartCode)
						frameBuf.Write(cachedPPS)
					}
				}
				frameBuf.Write(annexBStartCode)
				frameBuf.Write(nal.Data)
				hasSlice = true
				armFlush()
			}
		}
	}

	wErr := cmd.Wait()
	if errMsg := strings.TrimSpace(errBuf.String()); errMsg != "" && wErr != nil {
		return firstFrame.Load(), errors.New(errMsg)
	}
	return firstFrame.Load(), wErr
}

// HandleOffer completes a non-trickle WebRTC SDP Offer/Answer handshake for this Owner's desktop stream.
func (e *Engine) HandleOffer(vaultKey, ownerName string, isPrimaryOwner bool, offerSDP string, screenIdx int) (string, SessionStatus, error) {
	sess, err := e.getOrCreateSession(vaultKey, ownerName, isPrimaryOwner)
	if err != nil {
		return "", SessionStatus{}, err
	}
	if screenIdx >= 0 {
		_ = sess.SetScreenIndex(screenIdx)
	}
	if err := sess.EnsureStarted(); err != nil {
		return "", SessionStatus{}, err
	}

	pc, err := e.api.NewPeerConnection(webrtc.Configuration{})
	if err != nil {
		return "", SessionStatus{}, err
	}

	rtpSender, err := pc.AddTrack(sess.videoTrack)
	if err != nil {
		_ = pc.Close()
		return "", SessionStatus{}, err
	}
	// Drain incoming RTCP feedback packets (PLI/NACK/RR)
	go func() {
		rtcpBuf := make([]byte, 1500)
		for {
			if _, _, rtcpErr := rtpSender.Read(rtcpBuf); rtcpErr != nil {
				return
			}
		}
	}()

	var counted atomic.Bool
	incOnce := func() {
		if counted.CompareAndSwap(false, true) {
			atomic.AddInt32(&sess.peerCount, 1)
			sess.touch()
		}
	}
	decOnce := func() {
		if counted.CompareAndSwap(true, false) {
			atomic.AddInt32(&sess.peerCount, -1)
			sess.touch()
		}
	}

	pc.OnConnectionStateChange(func(st webrtc.PeerConnectionState) {
		switch st {
		case webrtc.PeerConnectionStateConnected:
			incOnce()
		case webrtc.PeerConnectionStateDisconnected, webrtc.PeerConnectionStateFailed, webrtc.PeerConnectionStateClosed:
			decOnce()
			if st == webrtc.PeerConnectionStateFailed {
				_ = pc.Close()
			}
		}
	})

	// DataChannel for low-latency remote mouse/keyboard/wheel control (gated by explicit Take Over)
	pc.OnDataChannel(func(dc *webrtc.DataChannel) {
		var takeover atomic.Bool
		dc.OnMessage(func(msg webrtc.DataChannelMessage) {
			sess.touch()
			var ev InputEvent
			if json.Unmarshal(msg.Data, &ev) != nil {
				return
			}
			if ev.Type == "takeover" {
				takeover.Store(ev.Enabled)
				resp, _ := json.Marshal(map[string]any{"type": "takeover_state", "enabled": ev.Enabled})
				_ = dc.SendText(string(resp))
				return
			}
			if !takeover.Load() {
				return
			}
			sess.DispatchInput(ev)
		})
	})

	if err := pc.SetRemoteDescription(webrtc.SessionDescription{
		Type: webrtc.SDPTypeOffer,
		SDP:  offerSDP,
	}); err != nil {
		_ = pc.Close()
		return "", SessionStatus{}, fmt.Errorf("set remote description: %w", err)
	}

	answer, err := pc.CreateAnswer(nil)
	if err != nil {
		_ = pc.Close()
		return "", SessionStatus{}, fmt.Errorf("create answer: %w", err)
	}
	gatherDone := webrtc.GatheringCompletePromise(pc)
	if err := pc.SetLocalDescription(answer); err != nil {
		_ = pc.Close()
		return "", SessionStatus{}, fmt.Errorf("set local description: %w", err)
	}
	select {
	case <-gatherDone:
	case <-time.After(3 * time.Second):
	}

	localDesc := pc.LocalDescription()
	if localDesc == nil {
		_ = pc.Close()
		return "", SessionStatus{}, errors.New("missing local SDP description")
	}
	incOnce()
	return localDesc.SDP, sess.Status(), nil
}

// RegisterRoutes mounts the loopback HTTP signaling & session control endpoints.
func (e *Engine) RegisterRoutes(mux *http.ServeMux) {
	mux.HandleFunc("/health", func(w http.ResponseWriter, r *http.Request) {
		writeRDPJSON(w, http.StatusOK, map[string]any{"ok": true, "webrtc_port": e.webrtcPort})
	})

	mux.HandleFunc("/api/v1/rdp/", func(w http.ResponseWriter, r *http.Request) {
		sub := strings.Trim(strings.TrimPrefix(r.URL.Path, "/api/v1/rdp/"), "/")
		vk := strings.TrimSpace(r.Header.Get("X-LanOffice-Vault-Key"))
		if vk == "" {
			vk = strings.TrimSpace(r.URL.Query().Get("vault"))
		}
		if vk == "" {
			vk = "host-default"
		}
		ownerName := strings.TrimSpace(r.Header.Get("X-LanOffice-Owner-Name"))
		if ownerName == "" {
			ownerName = vk
		}
		primaryHdr := strings.TrimSpace(r.Header.Get("X-LanOffice-Primary-Owner"))
		isPrimary := primaryHdr == "" || primaryHdr == "1" || primaryHdr == "true"

		switch sub {
		case "status":
			sess, err := e.getOrCreateSession(vk, ownerName, isPrimary)
			if err != nil {
				writeRDPJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": err.Error()})
				return
			}
			writeRDPJSON(w, http.StatusOK, map[string]any{"ok": true, "status": sess.Status()})

		case "env":
			sess, err := e.getOrCreateSession(vk, ownerName, isPrimary)
			if err != nil {
				writeRDPJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": err.Error()})
				return
			}
			if err := sess.EnsureStarted(); err != nil {
				writeRDPJSON(w, http.StatusInternalServerError, map[string]any{"ok": false, "error": err.Error()})
				return
			}
			st := sess.Status()
			writeRDPJSON(w, http.StatusOK, map[string]any{
				"ok":       true,
				"vault":    st.VaultKey,
				"os":       st.OS,
				"mode":     st.Mode,
				"display":  st.Display,
				"home_dir": st.HomeDir,
			})

		case "offer":
			if r.Method != http.MethodPost {
				writeRDPJSON(w, http.StatusMethodNotAllowed, map[string]any{"error": "POST required"})
				return
			}
			var req struct {
				SDP         string `json:"sdp"`
				Type        string `json:"type"`
				ScreenIndex *int   `json:"screen_index"`
			}
			if err := json.NewDecoder(io.LimitReader(r.Body, 2<<20)).Decode(&req); err != nil {
				writeRDPJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": err.Error()})
				return
			}
			sIdx := -1
			if req.ScreenIndex != nil {
				sIdx = *req.ScreenIndex
			}
			ansSDP, st, err := e.HandleOffer(vk, ownerName, isPrimary, req.SDP, sIdx)
			if err != nil {
				writeRDPJSON(w, http.StatusInternalServerError, map[string]any{"ok": false, "error": err.Error()})
				return
			}
			writeRDPJSON(w, http.StatusOK, map[string]any{
				"ok":     true,
				"type":   "answer",
				"sdp":    ansSDP,
				"status": st,
			})

		case "screen":
			if r.Method != http.MethodPost {
				writeRDPJSON(w, http.StatusMethodNotAllowed, map[string]any{"error": "POST required"})
				return
			}
			var req struct {
				ScreenIndex int `json:"screen_index"`
			}
			if err := json.NewDecoder(io.LimitReader(r.Body, 1<<20)).Decode(&req); err != nil {
				writeRDPJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": err.Error()})
				return
			}
			sess, err := e.getOrCreateSession(vk, ownerName, isPrimary)
			if err != nil {
				writeRDPJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": err.Error()})
				return
			}
			if err := sess.SetScreenIndex(req.ScreenIndex); err != nil {
				writeRDPJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": err.Error()})
				return
			}
			writeRDPJSON(w, http.StatusOK, map[string]any{"ok": true, "status": sess.Status()})

		case "stop":
			if r.Method != http.MethodPost {
				writeRDPJSON(w, http.StatusMethodNotAllowed, map[string]any{"error": "POST required"})
				return
			}
			e.mu.Lock()
			sess, ok := e.sessions[sanitizeVaultKey(vk)]
			e.mu.Unlock()
			if ok && sess != nil {
				sess.Stop()
			}
			writeRDPJSON(w, http.StatusOK, map[string]any{"ok": true})

		default:
			writeRDPJSON(w, http.StatusNotFound, map[string]any{"error": "unknown rdp endpoint"})
		}
	})
}

var avScreenLineRe = regexp.MustCompile(`\[(\d+)\]\s+(Capture screen\s+\d+)`)

func discoverMacScreens() []ScreenOption {
	ctx, cancel := context.WithTimeout(context.Background(), 2500*time.Millisecond)
	defer cancel()
	out, _ := exec.CommandContext(ctx, "ffmpeg", "-hide_banner", "-f", "avfoundation", "-list_devices", "true", "-i", "").CombinedOutput()
	matches := avScreenLineRe.FindAllStringSubmatch(string(out), -1)
	screens := make([]ScreenOption, 0, len(matches))
	for i, m := range matches {
		avIdx, err := strconv.Atoi(m[1])
		if err != nil {
			continue
		}
		lbl := m[2]
		if i > 0 {
			lbl += " (Extended / Virtual)"
		} else {
			lbl += " (Main)"
		}
		screens = append(screens, ScreenOption{
			Index:    i,
			AVDevice: avIdx,
			Label:    lbl,
		})
	}
	return screens
}

func allocateFreeX11Display() int {
	for d := 101; d < 260; d++ {
		sock := fmt.Sprintf("/tmp/.X11-unix/X%d", d)
		lock := fmt.Sprintf("/tmp/.X%d-lock", d)
		if _, err1 := os.Stat(sock); os.IsNotExist(err1) {
			if _, err2 := os.Stat(lock); os.IsNotExist(err2) {
				return d
			}
		}
	}
	return 101
}

var unsafeVaultChars = regexp.MustCompile(`[^a-zA-Z0-9._-]+`)

func sanitizeVaultKey(vk string) string {
	return strings.Trim(unsafeVaultChars.ReplaceAllString(strings.TrimSpace(vk), "-"), "-")
}

func maxInt(a, b int) int {
	if a > b {
		return a
	}
	return b
}

func writeRDPJSON(w http.ResponseWriter, code int, v any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(code)
	_ = json.NewEncoder(w).Encode(v)
}
