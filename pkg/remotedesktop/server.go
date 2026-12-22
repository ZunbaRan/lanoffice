package remotedesktop

import (
	"bytes"
	"context"
	"crypto/subtle"
	_ "embed"
	"encoding/binary"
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

	"github.com/ZunbaRan/lanoffice/pkg/lanhub"
	"github.com/pion/ice/v4"
	"github.com/pion/interceptor"
	"github.com/pion/rtcp"
	"github.com/pion/webrtc/v4"
	"github.com/pion/webrtc/v4/pkg/media"
	"github.com/pion/webrtc/v4/pkg/media/h264reader"
)

const (
	EngineVersion       = "0.7.0"
	defaultStreamWidth  = 1440
	defaultStreamHeight = 810
	defaultStreamFPS    = 30
)

//go:embed ui.html
var embeddedUIHTML []byte

// ScreenOption describes a selectable display source (e.g. macOS physical vs virtual display).
type ScreenOption struct {
	Index     int    `json:"index"`
	AVDevice  int    `json:"av_device"`
	Label     string `json:"label"`
	OriginX   int    `json:"origin_x,omitempty"`
	OriginY   int    `json:"origin_y,omitempty"`
	WidthPts  int    `json:"width_pts,omitempty"`
	HeightPts int    `json:"height_pts,omitempty"`
}

// SessionStatus reports live health and telemetry of the host WebRTC H.264 Remote Desktop console.
type SessionStatus struct {
	Hostname       string         `json:"hostname"`
	OS             string         `json:"os"`
	Mode           string         `json:"mode"` // "native_xorg" | "headless_x11" | "macos_screen" | "standby" | "idle"
	DesktopEnv     string         `json:"desktop_env,omitempty"`
	Display        string         `json:"display,omitempty"`
	Running        bool           `json:"running"`
	Width          int            `json:"width"`
	Height         int            `json:"height"`
	CaptureWidth   int            `json:"capture_width,omitempty"`
	CaptureHeight  int            `json:"capture_height,omitempty"`
	FPS            int            `json:"fps"`
	Encoder        string         `json:"encoder,omitempty"`
	FramesSent     uint64         `json:"frames_sent"`
	PeerCount      int32          `json:"peer_count"`
	WebRTCPort     int            `json:"webrtc_port"`
	TCPAvailable   bool           `json:"tcp_available"`
	SelectedScreen int            `json:"selected_screen"`
	Screens        []ScreenOption `json:"screens,omitempty"`
	CaptureNote    string         `json:"capture_note,omitempty"`
}

// Config configures the hidden on-demand WebRTC + H.264 Host Remote Desktop Engine.
type Config struct {
	StateDir       string
	AuthFile       string        // Optional explicit path to preset auth.json
	WebRTCPort     int           // Single-port ICE-UDP + ICE-TCP media port (default 7893)
	AuthSecret     string        // Shared secret required on loopback /api/v1/rdp/* CLI management routes
	PublicIP       string        // Optional external 1:1 NAT IPv4 for cloud UAT hosts
	IdleShutdown   time.Duration // Optional auto-shutdown timeout when 0 peers are connected (e.g. 30m)
	OnShutdown     func()        // Invoked when operator clicks "Stop Service" or IdleShutdown fires
	ForceSynthetic bool          // Used in headless unit tests to stream lavfi H.264 immediately
}

// Engine manages the host machine's direct-control WebRTC + H.264 console (attaching to native Ubuntu Xorg
// or booting a persistent real-$HOME Ubuntu desktop on headless servers, or capturing macOS VideoToolbox).
type Engine struct {
	cfg         Config
	auth        *AuthManager
	api         *webrtc.API
	udpConn     net.PacketConn
	tcpLn       *net.TCPListener
	webrtcPort  int
	hostname    string
	macScreens  []ScreenOption
	cjkFontNote string

	mu           sync.Mutex
	hostSession  *HostDesktopSession
	closed       bool
	shutdownOnce sync.Once
	startedAt    time.Time
	stopCh       chan struct{}
}

func NewEngine(cfg Config) (*Engine, error) {
	if strings.TrimSpace(cfg.StateDir) == "" {
		if d := strings.TrimSpace(os.Getenv("LANOFFICE_HOME")); d != "" {
			cfg.StateDir = d
		} else {
			home, _ := os.UserHomeDir()
			cfg.StateDir = filepath.Join(home, ".lanoffice")
		}
	}
	_ = os.MkdirAll(cfg.StateDir, 0o700)
	if strings.TrimSpace(cfg.PublicIP) == "" {
		cfg.PublicIP = strings.TrimSpace(os.Getenv("LANOFFICE_RDP_PUBLIC_IP"))
	}

	me := &webrtc.MediaEngine{}
	fb := []webrtc.RTCPFeedback{
		{Type: "nack"},
		{Type: "nack", Parameter: "pli"},
		{Type: "ccm", Parameter: "fir"},
		{Type: "goog-remb"},
	}
	if err := me.RegisterCodec(webrtc.RTPCodecParameters{
		RTPCodecCapability: webrtc.RTPCodecCapability{
			MimeType:     webrtc.MimeTypeH264,
			ClockRate:    90000,
			Channels:     0,
			SDPFmtpLine:  "level-asymmetry-allowed=1;packetization-mode=1;profile-level-id=42e028",
			RTCPFeedback: fb,
		},
		PayloadType: 102,
	}, webrtc.RTPCodecTypeVideo); err != nil {
		return nil, err
	}

	ir := &interceptor.Registry{}
	if err := webrtc.RegisterDefaultInterceptors(me, ir); err != nil {
		return nil, err
	}

	se := webrtc.SettingEngine{}
	se.SetNetworkTypes([]webrtc.NetworkType{
		webrtc.NetworkTypeUDP4,
		webrtc.NetworkTypeTCP4,
	})
	se.SetIncludeLoopbackCandidate(true)
	se.SetICEMulticastDNSMode(ice.MulticastDNSModeDisabled)
	se.SetICETimeouts(6*time.Second, 18*time.Second, 2*time.Second)

	allowedIPs := map[string]bool{"127.0.0.1": true}
	for _, ipStr := range lanhub.DetectLANIPv4s() {
		allowedIPs[ipStr] = true
	}
	if len(allowedIPs) > 1 {
		se.SetIPFilter(func(ip net.IP) bool {
			ip4 := ip.To4()
			if ip4 == nil {
				return false
			}
			if ip4.IsLoopback() {
				return true
			}
			return allowedIPs[ip4.String()]
		})
	}
	if cfg.PublicIP != "" {
		if parsed := net.ParseIP(cfg.PublicIP); parsed != nil {
			if !allowedIPs[parsed.String()] {
				se.SetNAT1To1IPs([]string{parsed.String()}, webrtc.ICECandidateTypeHost)
			}
		}
	}

	preferred := cfg.WebRTCPort
	if preferred < 0 {
		preferred = 0
	}
	udpConn, err := net.ListenUDP("udp4", &net.UDPAddr{Port: preferred})
	if err != nil {
		return nil, fmt.Errorf("bind webrtc UDP port %d: %w", preferred, err)
	}
	actualPort := udpConn.LocalAddr().(*net.UDPAddr).Port
	se.SetICEUDPMux(webrtc.NewICEUDPMux(nil, udpConn))

	var tcpLn *net.TCPListener
	if ln, tErr := net.ListenTCP("tcp4", &net.TCPAddr{Port: actualPort}); tErr == nil {
		tcpLn = ln
		se.SetICETCPMux(webrtc.NewICETCPMux(nil, ln, 64))
	} else if preferred > 0 {
		_ = udpConn.Close()
		return nil, fmt.Errorf("bind webrtc ICE-TCP port %d: %w", actualPort, tErr)
	}

	var macScreens []ScreenOption
	if runtime.GOOS == "darwin" && !cfg.ForceSynthetic {
		macScreens = discoverMacScreens()
	}
	var cjkNote string
	if runtime.GOOS == "linux" && !cfg.ForceSynthetic {
		cjkNote = detectLinuxCJKFontWarning()
	}
	hostName, _ := os.Hostname()
	if hostName == "" {
		hostName = runtime.GOOS
	}

	e := &Engine{
		cfg:         cfg,
		auth:        NewAuthManager(cfg.StateDir, cfg.AuthFile),
		api:         webrtc.NewAPI(webrtc.WithMediaEngine(me), webrtc.WithSettingEngine(se), webrtc.WithInterceptorRegistry(ir)),
		udpConn:     udpConn,
		tcpLn:       tcpLn,
		webrtcPort:  actualPort,
		hostname:    hostName,
		macScreens:  macScreens,
		cjkFontNote: cjkNote,
		startedAt:   time.Now(),
		stopCh:      make(chan struct{}),
	}
	go e.idleReaperLoop()
	return e, nil
}

func (e *Engine) WebRTCPort() int {
	return e.webrtcPort
}

func (e *Engine) RequestShutdown() {
	e.shutdownOnce.Do(func() {
		if e.cfg.OnShutdown != nil {
			go func() {
				time.Sleep(120 * time.Millisecond)
				e.cfg.OnShutdown()
			}()
		}
	})
}

func (e *Engine) Close() {
	e.mu.Lock()
	if e.closed {
		e.mu.Unlock()
		return
	}
	e.closed = true
	close(e.stopCh)
	sess := e.hostSession
	e.hostSession = nil
	e.mu.Unlock()

	if sess != nil {
		sess.Stop()
	}
	if e.tcpLn != nil {
		_ = e.tcpLn.Close()
	}
	if e.udpConn != nil {
		_ = e.udpConn.Close()
	}
}

func (e *Engine) idleReaperLoop() {
	tk := time.NewTicker(30 * time.Second)
	defer tk.Stop()
	for {
		select {
		case <-e.stopCh:
			return
		case <-tk.C:
			now := time.Now()
			e.mu.Lock()
			sess := e.hostSession
			e.mu.Unlock()

			if sess != nil {
				if atomic.LoadInt32(&sess.peerCount) <= 0 {
					// Pause ffmpeg H.264 capture after 60s without connected viewers so background CPU drops to 0%
					if now.Sub(sess.lastActive()) > 60*time.Second {
						sess.stopCaptureOnly()
					}
					if e.cfg.IdleShutdown > 0 && now.Sub(sess.lastActive()) > e.cfg.IdleShutdown {
						e.RequestShutdown()
						return
					}
				}
			} else if e.cfg.IdleShutdown > 0 && now.Sub(e.startedAt) > e.cfg.IdleShutdown {
				e.RequestShutdown()
				return
			}
		}
	}
}

func (e *Engine) StatusReadOnly() SessionStatus {
	e.mu.Lock()
	sess := e.hostSession
	e.mu.Unlock()
	if sess != nil {
		return sess.Status()
	}
	screens := append([]ScreenOption(nil), e.macScreens...)
	sel := 0
	if len(screens) > 1 {
		sel = screens[len(screens)-1].Index
	}
	return SessionStatus{
		Hostname:       e.hostname,
		OS:             runtime.GOOS,
		Mode:           "idle",
		Running:        false,
		Width:          defaultStreamWidth,
		Height:         defaultStreamHeight,
		FPS:            defaultStreamFPS,
		WebRTCPort:     e.webrtcPort,
		TCPAvailable:   e.tcpLn != nil,
		SelectedScreen: sel,
		Screens:        screens,
		CaptureNote:    e.cjkFontNote,
	}
}

func (e *Engine) getOrCreateHostSession() (*HostDesktopSession, error) {
	e.mu.Lock()
	if e.closed {
		e.mu.Unlock()
		return nil, errors.New("engine closed")
	}
	if e.hostSession != nil {
		s := e.hostSession
		e.mu.Unlock()
		s.touch()
		return s, nil
	}

	track, err := webrtc.NewTrackLocalStaticSample(
		webrtc.RTPCodecCapability{MimeType: webrtc.MimeTypeH264},
		"video",
		"host-remote-console",
	)
	if err != nil {
		e.mu.Unlock()
		return nil, err
	}
	realHome, _ := os.UserHomeDir()
	if realHome == "" {
		realHome = e.cfg.StateDir
	}

	screens := append([]ScreenOption(nil), e.macScreens...)
	selectedScreen := 0
	if len(screens) > 1 {
		selectedScreen = screens[len(screens)-1].Index
	}

	s := &HostDesktopSession{
		engine:         e,
		stateDir:       e.cfg.StateDir,
		realHome:       realHome,
		width:          defaultStreamWidth,
		height:         defaultStreamHeight,
		captureWidth:   defaultStreamWidth,
		captureHeight:  defaultStreamHeight,
		fps:            defaultStreamFPS,
		videoTrack:     track,
		screens:        screens,
		selectedScreen: selectedScreen,
		peers:          map[*webrtc.PeerConnection]struct{}{},
		lastActiveAt:   time.Now(),
		inputStopCh:    make(chan struct{}),
		inputWakeCh:    make(chan struct{}, 1),
		inputQueue:     make(chan InputEvent, 64),
	}
	go s.inputWorkerLoop()
	e.hostSession = s
	e.mu.Unlock()
	return s, nil
}

// HostDesktopSession encapsulates the host machine's real X11/macOS desktop + H.264 encoder + WebRTC peers.
type HostDesktopSession struct {
	engine     *Engine
	stateDir   string
	realHome   string
	width      int
	height     int
	fps        int
	videoTrack *webrtc.TrackLocalStaticSample

	mu             sync.Mutex
	desktopReady   bool
	running        bool
	mode           string
	desktopEnv     string
	display        string
	xauthPath      string
	captureWidth   int
	captureHeight  int
	encoder        string
	captureNote    string
	screens        []ScreenOption
	selectedScreen int
	captureCancel  context.CancelFunc
	captureDone    chan struct{}
	peers          map[*webrtc.PeerConnection]struct{}
	lastIDR        []byte
	pliRequested   atomic.Bool
	lastActiveAt   time.Time

	inputMu      sync.Mutex
	pendingMove  *InputEvent
	inputQueue   chan InputEvent
	inputWakeCh  chan struct{}
	inputStopCh  chan struct{}
	inputStopped bool

	framesSent uint64
	peerCount  int32
}

func (s *HostDesktopSession) touch() {
	s.mu.Lock()
	s.lastActiveAt = time.Now()
	s.mu.Unlock()
}

func (s *HostDesktopSession) lastActive() time.Time {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.lastActiveAt
}

func (s *HostDesktopSession) Status() SessionStatus {
	s.mu.Lock()
	defer s.mu.Unlock()
	return SessionStatus{
		Hostname:       s.engine.hostname,
		OS:             runtime.GOOS,
		Mode:           s.mode,
		DesktopEnv:     s.desktopEnv,
		Display:        s.display,
		Running:        s.running,
		Width:          s.width,
		Height:         s.height,
		CaptureWidth:   s.captureWidth,
		CaptureHeight:  s.captureHeight,
		FPS:            s.fps,
		Encoder:        s.encoder,
		FramesSent:     atomic.LoadUint64(&s.framesSent),
		PeerCount:      atomic.LoadInt32(&s.peerCount),
		WebRTCPort:     s.engine.webrtcPort,
		TCPAvailable:   s.engine.tcpLn != nil,
		SelectedScreen: s.selectedScreen,
		Screens:        append([]ScreenOption(nil), s.screens...),
		CaptureNote:    s.captureNote,
	}
}

// EnsureDesktopAttached prepares the target display (attaching to native Ubuntu Xorg or booting
// the persistent real-$HOME headless Ubuntu desktop) without starting ffmpeg until a viewer connects.
func (s *HostDesktopSession) EnsureDesktopAttached() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.attachDesktopLocked()
}

func (s *HostDesktopSession) attachDesktopLocked() {
	if s.engine.cfg.ForceSynthetic {
		s.mode = "standby"
		s.desktopReady = true
		return
	}
	if runtime.GOOS == "linux" {
		// If already attached to a live X11 display, verify socket still responds
		if s.desktopReady && s.display != "" {
			if cl, err := dialX11TestClient(s.display, s.xauthPath); err == nil {
				cl.Close()
				return
			}
		}
		if disp, xauth, rw, rh, ok := discoverNativeXorgDisplay(s.stateDir, s.realHome); ok {
			s.mode = "native_xorg"
			s.desktopEnv = "xorg"
			s.display = disp
			s.xauthPath = xauth
			s.captureWidth = rw
			s.captureHeight = rh
			s.captureNote = s.engine.cjkFontNote
			s.desktopReady = true
			return
		}
		disp, xauth, deName, cw, ch, deNote := ensureHeadlessUbuntuDesktop(s.stateDir, s.realHome, s.width, s.height)
		if disp != "" {
			s.mode = "headless_x11"
			s.desktopEnv = deName
			s.display = disp
			s.xauthPath = xauth
			s.captureWidth = cw
			s.captureHeight = ch
			s.captureNote = joinNotes(s.engine.cjkFontNote, deNote)
			s.desktopReady = true
			return
		}
		s.mode = "standby"
		s.captureNote = joinNotes(s.engine.cjkFontNote, deNote)
		s.desktopReady = false
		return
	}

	if runtime.GOOS == "darwin" {
		s.mode = "macos_screen"
		s.desktopEnv = "macos"
		if s.selectedScreen >= 0 && s.selectedScreen < len(s.screens) {
			sc := s.screens[s.selectedScreen]
			if sc.WidthPts > 0 && sc.HeightPts > 0 {
				s.captureWidth = sc.WidthPts
				s.captureHeight = sc.HeightPts
			}
		}
		s.desktopReady = true
		return
	}

	s.mode = "standby"
	s.desktopReady = true
}

func joinNotes(a, b string) string {
	a = strings.TrimSpace(a)
	b = strings.TrimSpace(b)
	if a != "" && b != "" {
		return a + " " + b
	}
	if a != "" {
		return a
	}
	return b
}

func (s *HostDesktopSession) EnsureStarted() error {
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

	s.attachDesktopLocked()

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

func (s *HostDesktopSession) SetScreenIndex(idx int) error {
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
	sc := s.screens[idx]
	if sc.WidthPts > 0 && sc.HeightPts > 0 {
		s.captureWidth = sc.WidthPts
		s.captureHeight = sc.HeightPts
	}
	s.mu.Unlock()

	s.stopCaptureOnly()
	return s.EnsureStarted()
}

func (s *HostDesktopSession) stopCaptureOnly() {
	s.mu.Lock()
	cancel := s.captureCancel
	done := s.captureDone
	s.captureCancel = nil
	s.captureDone = nil
	s.running = false
	s.mu.Unlock()

	if cancel != nil {
		cancel()
	}
	if done != nil {
		select {
		case <-done:
		case <-time.After(4 * time.Second):
		}
	}
}

// Stop shuts down active ffmpeg encoding and WebRTC peer connections while preserving
// any persistent headless Ubuntu desktop session so running user windows survive cleanly.
func (s *HostDesktopSession) Stop() {
	s.stopCaptureOnly()

	s.mu.Lock()
	peers := make([]*webrtc.PeerConnection, 0, len(s.peers))
	for pc := range s.peers {
		peers = append(peers, pc)
	}
	s.peers = map[*webrtc.PeerConnection]struct{}{}
	atomic.StoreInt32(&s.peerCount, 0)
	s.mu.Unlock()

	s.inputMu.Lock()
	if !s.inputStopped {
		s.inputStopped = true
		close(s.inputStopCh)
	}
	s.inputMu.Unlock()

	for _, pc := range peers {
		_ = pc.Close()
	}
}

func (s *HostDesktopSession) captureLoop(ctx context.Context, done chan struct{}) {
	defer close(done)
	standbyUntil := time.Time{}
	consecutiveStandbyFailures := 0

	for {
		select {
		case <-ctx.Done():
			return
		default:
		}

		useStandby := time.Now().Before(standbyUntil)
		if !useStandby && runtime.GOOS == "linux" && !s.engine.cfg.ForceSynthetic {
			s.mu.Lock()
			s.attachDesktopLocked()
			s.mu.Unlock()
		}

		args, env, encName, isRealScreen := s.buildFFmpegArgs(useStandby)
		s.mu.Lock()
		s.encoder = encName
		if !useStandby && isRealScreen && runtime.GOOS == "darwin" {
			s.mode = "macos_screen"
		}
		s.mu.Unlock()

		gotFrames, err := s.runOneFFmpegStream(ctx, args, env)
		if ctx.Err() != nil {
			return
		}
		if isRealScreen && !gotFrames {
			standbyUntil = time.Now().Add(15 * time.Second)
			s.mu.Lock()
			s.desktopReady = false
			if err != nil {
				s.captureNote = "Live screen capture unavailable (" + err.Error() + "); retrying in 15s."
			} else {
				s.captureNote = "Screen capture unavailable (check macOS Screen Recording permission or X11 display); retrying in 15s."
			}
			s.mu.Unlock()
			continue
		}

		backoff := 800 * time.Millisecond
		if !gotFrames {
			consecutiveStandbyFailures++
			if consecutiveStandbyFailures > 5 {
				backoff = 5 * time.Second
			}
		} else {
			consecutiveStandbyFailures = 0
		}

		select {
		case <-ctx.Done():
			return
		case <-time.After(backoff):
		}
	}
}

func (s *HostDesktopSession) buildFFmpegArgs(forceStandby bool) (args []string, env []string, encoder string, isRealScreen bool) {
	s.mu.Lock()
	mode := s.mode
	disp := s.display
	xauth := s.xauthPath
	screens := append([]ScreenOption(nil), s.screens...)
	sel := s.selectedScreen
	w, h, fps := s.width, s.height, s.fps
	capW, capH := s.captureWidth, s.captureHeight
	s.mu.Unlock()

	if capW <= 0 || capH <= 0 {
		capW, capH = w, h
	}

	if !forceStandby && (mode == "native_xorg" || mode == "headless_x11") && disp != "" {
		ffArgs := []string{
			"-hide_banner", "-loglevel", "error",
			"-f", "x11grab",
			"-framerate", strconv.Itoa(fps),
			"-video_size", fmt.Sprintf("%dx%d", capW, capH),
			"-draw_mouse", "1",
			"-i", disp + ".0",
		}
		if capW != w || capH != h {
			ffArgs = append(ffArgs,
				"-vf", fmt.Sprintf("scale=%d:%d:force_original_aspect_ratio=decrease:flags=fast_bilinear,pad=%d:%d:(ow-iw)/2:(oh-ih)/2:color=#10131A,format=yuv420p", w, h, w, h),
			)
		}
		ffArgs = append(ffArgs,
			"-r", strconv.Itoa(fps),
			"-c:v", "libx264",
			"-preset", "ultrafast",
			"-tune", "zerolatency",
			"-profile:v", "baseline",
			"-level", "4.0",
			"-pix_fmt", "yuv420p",
			"-bf", "0",
			"-g", "60",
			"-x264-params", "aud=1:sliced-threads=0:rc-lookahead=0:sync-lookahead=0:bframes=0",
			"-b:v", "3000k",
			"-maxrate", "3600k",
			"-bufsize", "500k",
			"-fflags", "nobuffer",
			"-flags", "low_delay",
			"-flush_packets", "1",
			"-f", "h264", "pipe:1",
		)
		return ffArgs, buildRealUbuntuEnv(s.realHome, disp, xauth), fmt.Sprintf("libx264 (%s %s)", mode, disp), true
	}

	if !forceStandby && mode == "macos_screen" && len(screens) > 0 {
		if sel < 0 || sel >= len(screens) {
			sel = 0
		}
		avDev := screens[sel].AVDevice
		return []string{
			"-hide_banner", "-loglevel", "error",
			"-f", "avfoundation",
			"-capture_cursor", "1",
			"-framerate", strconv.Itoa(fps),
			"-i", fmt.Sprintf("%d:none", avDev),
			"-vf", fmt.Sprintf("scale=%d:%d:force_original_aspect_ratio=decrease,pad=%d:%d:(ow-iw)/2:(oh-ih)/2:color=#10131A,format=yuv420p", w, h, w, h),
			"-r", strconv.Itoa(fps),
			"-c:v", "h264_videotoolbox",
			"-realtime", "true",
			"-allow_sw", "1",
			"-profile:v", "baseline",
			"-bf", "0",
			"-g", "48",
			"-b:v", "3200k",
			"-bsf:v", "h264_metadata=aud=insert",
			"-f", "h264", "pipe:1",
		}, os.Environ(), fmt.Sprintf("h264_videotoolbox (%s)", screens[sel].Label), true
	}

	return []string{
		"-hide_banner", "-loglevel", "error",
		"-re",
		"-f", "lavfi",
		"-i", fmt.Sprintf("color=c=#171A23:s=%dx%d:r=12", 960, 540),
		"-c:v", "libx264",
		"-preset", "ultrafast",
		"-tune", "zerolatency",
		"-profile:v", "baseline",
		"-level", "4.0",
		"-pix_fmt", "yuv420p",
		"-bf", "0",
		"-g", "24",
		"-x264-params", "aud=1:sliced-threads=0",
		"-b:v", "450k",
		"-f", "h264", "pipe:1",
	}, os.Environ(), "libx264 (standby)", false
}

var annexBStartCode = []byte{0x00, 0x00, 0x00, 0x01}

type cappedBuffer struct {
	buf bytes.Buffer
	max int
}

func (c *cappedBuffer) Write(p []byte) (int, error) {
	origLen := len(p)
	if c.buf.Len() < c.max {
		rem := c.max - c.buf.Len()
		if len(p) > rem {
			p = p[:rem]
		}
		_, _ = c.buf.Write(p)
	}
	return origLen, nil
}

func (c *cappedBuffer) String() string {
	return c.buf.String()
}

func (s *HostDesktopSession) runOneFFmpegStream(ctx context.Context, args []string, env []string) (bool, error) {
	streamCtx, cancel := context.WithCancel(ctx)
	defer cancel()

	cmd := exec.CommandContext(streamCtx, "ffmpeg", args...)
	if len(env) > 0 {
		cmd.Env = env
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return false, err
	}
	errBuf := &cappedBuffer{max: 8192}
	cmd.Stderr = errBuf
	if err := cmd.Start(); err != nil {
		return false, err
	}

	var firstFrame atomic.Bool
	go func() {
		select {
		case <-streamCtx.Done():
			return
		case <-time.After(4 * time.Second):
			if !firstFrame.Load() {
				cancel()
			}
		}
	}()

	frameDur := time.Second / time.Duration(maxInt(1, s.fps))
	var cachedSPS, cachedPPS []byte
	var frameBuf bytes.Buffer
	hasSlice := false
	isIDRFrame := false

	flushAccessUnit := func() {
		if !hasSlice {
			return
		}
		payload := append([]byte(nil), frameBuf.Bytes()...)
		frameBuf.Reset()
		hasSlice = false

		if isIDRFrame {
			s.mu.Lock()
			s.lastIDR = payload
			s.mu.Unlock()
			s.pliRequested.Store(false)
		} else if s.pliRequested.Swap(false) {
			s.mu.Lock()
			idr := s.lastIDR
			s.mu.Unlock()
			if len(idr) > 0 {
				_ = s.videoTrack.WriteSample(media.Sample{
					Data:     idr,
					Duration: time.Millisecond,
				})
			}
		}
		isIDRFrame = false
		firstFrame.Store(true)
		atomic.AddUint64(&s.framesSent, 1)
		_ = s.videoTrack.WriteSample(media.Sample{
			Data:     payload,
			Duration: frameDur,
		})
	}

	chunkCh := make(chan []byte, 32)
	go func() {
		defer close(chunkCh)
		buf := make([]byte, 64*1024)
		for {
			n, rErr := stdout.Read(buf)
			if n > 0 {
				cp := make([]byte, n)
				copy(cp, buf[:n])
				select {
				case chunkCh <- cp:
				case <-streamCtx.Done():
					return
				}
			}
			if rErr != nil {
				return
			}
		}
	}()

	processCompleteNAL := func(nalData []byte) {
		if len(nalData) == 0 {
			return
		}
		unitType := h264reader.NalUnitType(nalData[0] & 0x1F)
		switch unitType {
		case h264reader.NalUnitType(9): // AUD
			flushAccessUnit()
		case h264reader.NalUnitTypeSPS:
			cachedSPS = append([]byte(nil), nalData...)
		case h264reader.NalUnitTypePPS:
			cachedPPS = append([]byte(nil), nalData...)
		case h264reader.NalUnitTypeCodedSliceIdr, h264reader.NalUnitTypeCodedSliceNonIdr:
			isFirstSlice := len(nalData) > 1 && (nalData[1]&0x80) != 0
			if hasSlice && isFirstSlice {
				flushAccessUnit()
			}
			if !hasSlice && unitType == h264reader.NalUnitTypeCodedSliceIdr {
				isIDRFrame = true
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
			frameBuf.Write(nalData)
			hasSlice = true
		}
	}

	var rawAcc []byte
	drainStartCodes := func(flushTrailing bool) {
		for {
			scIdx, scLen := findAnnexBStartCode(rawAcc, 0)
			if scIdx < 0 {
				if flushTrailing {
					rawAcc = rawAcc[:0]
				}
				return
			}
			nextIdx, _ := findAnnexBStartCode(rawAcc, scIdx+scLen)
			if nextIdx < 0 {
				if flushTrailing {
					nal := rawAcc[scIdx+scLen:]
					rawAcc = rawAcc[:0]
					processCompleteNAL(nal)
					flushAccessUnit()
				} else if scIdx > 0 {
					rawAcc = rawAcc[scIdx:]
				}
				return
			}
			nal := rawAcc[scIdx+scLen : nextIdx]
			rawAcc = rawAcc[nextIdx:]
			processCompleteNAL(nal)
		}
	}

	idleFlush := time.NewTimer(time.Hour)
	if !idleFlush.Stop() {
		select {
		case <-idleFlush.C:
		default:
		}
	}
	defer idleFlush.Stop()

	loopActive := true
	for loopActive {
		select {
		case <-streamCtx.Done():
			loopActive = false
		case chunk, ok := <-chunkCh:
			if !ok {
				drainStartCodes(true)
				loopActive = false
				break
			}
			rawAcc = append(rawAcc, chunk...)
			drainStartCodes(false)
			if len(chunkCh) == 0 && len(rawAcc) > 4 {
				if !idleFlush.Stop() {
					select {
					case <-idleFlush.C:
					default:
					}
				}
				idleFlush.Reset(1100 * time.Microsecond)
			}
		case <-idleFlush.C:
			if len(chunkCh) == 0 && len(rawAcc) > 0 {
				drainStartCodes(true)
			}
		}
	}

	wErr := cmd.Wait()
	if errMsg := strings.TrimSpace(errBuf.String()); errMsg != "" && wErr != nil {
		return firstFrame.Load(), errors.New(errMsg)
	}
	return firstFrame.Load(), wErr
}

// HandleOffer completes a non-trickle WebRTC SDP Offer/Answer handshake for an authenticated human operator.
func (e *Engine) HandleOffer(offerSDP string, screenIdx int) (string, SessionStatus, error) {
	sess, err := e.getOrCreateHostSession()
	if err != nil {
		return "", SessionStatus{}, err
	}
	if screenIdx >= 0 {
		_ = sess.SetScreenIndex(screenIdx)
	}
	if err := sess.EnsureStarted(); err != nil {
		return "", SessionStatus{}, err
	}

	sess.mu.Lock()
	activePeers := len(sess.peers)
	sess.mu.Unlock()
	if activePeers >= 4 {
		return "", SessionStatus{}, errors.New("maximum concurrent remote console sessions reached")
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

	go func() {
		for {
			pkts, _, rtcpErr := rtpSender.ReadRTCP()
			if rtcpErr != nil {
				return
			}
			for _, pkt := range pkts {
				switch pkt.(type) {
				case *rtcp.PictureLossIndication, *rtcp.FullIntraRequest:
					sess.pliRequested.Store(true)
				}
			}
		}
	}()

	sess.mu.Lock()
	sess.peers[pc] = struct{}{}
	sess.mu.Unlock()

	var counted atomic.Bool
	var connectedOnce atomic.Bool
	removePeer := func() {
		sess.mu.Lock()
		delete(sess.peers, pc)
		sess.mu.Unlock()
		if counted.CompareAndSwap(true, false) {
			atomic.AddInt32(&sess.peerCount, -1)
			sess.touch()
		}
	}

	pc.OnConnectionStateChange(func(st webrtc.PeerConnectionState) {
		switch st {
		case webrtc.PeerConnectionStateConnected:
			connectedOnce.Store(true)
			if counted.CompareAndSwap(false, true) {
				atomic.AddInt32(&sess.peerCount, 1)
				sess.touch()
			}
			sess.pliRequested.Store(true)
		case webrtc.PeerConnectionStateDisconnected:
			if counted.CompareAndSwap(true, false) {
				atomic.AddInt32(&sess.peerCount, -1)
				sess.touch()
			}
		case webrtc.PeerConnectionStateFailed, webrtc.PeerConnectionStateClosed:
			removePeer()
			if st == webrtc.PeerConnectionStateFailed {
				_ = pc.Close()
			}
		}
	})

	go func() {
		time.Sleep(20 * time.Second)
		if !connectedOnce.Load() {
			removePeer()
			_ = pc.Close()
		}
	}()

	// Direct human mouse/keyboard control over WebRTC DataChannel (peer already authenticated via rdp_sid)
	pc.OnDataChannel(func(dc *webrtc.DataChannel) {
		dc.OnMessage(func(msg webrtc.DataChannelMessage) {
			sess.touch()
			var ev InputEvent
			if json.Unmarshal(msg.Data, &ev) != nil {
				return
			}
			sess.EnqueueInput(ev)
		})
	})

	if err := pc.SetRemoteDescription(webrtc.SessionDescription{
		Type: webrtc.SDPTypeOffer,
		SDP:  offerSDP,
	}); err != nil {
		removePeer()
		_ = pc.Close()
		return "", SessionStatus{}, fmt.Errorf("set remote description: %w", err)
	}

	answer, err := pc.CreateAnswer(nil)
	if err != nil {
		removePeer()
		_ = pc.Close()
		return "", SessionStatus{}, fmt.Errorf("create answer: %w", err)
	}
	gatherDone := webrtc.GatheringCompletePromise(pc)
	if err := pc.SetLocalDescription(answer); err != nil {
		removePeer()
		_ = pc.Close()
		return "", SessionStatus{}, fmt.Errorf("set local description: %w", err)
	}
	select {
	case <-gatherDone:
	case <-time.After(3 * time.Second):
	}

	localDesc := pc.LocalDescription()
	if localDesc == nil {
		removePeer()
		_ = pc.Close()
		return "", SessionStatus{}, errors.New("missing local SDP description")
	}
	return localDesc.SDP, sess.Status(), nil
}

func (e *Engine) verifyLoopbackAuth(r *http.Request) bool {
	if e.cfg.AuthSecret == "" {
		return true
	}
	h := strings.TrimSpace(r.Host)
	if parsedHost, _, err := net.SplitHostPort(h); err == nil {
		h = parsedHost
	}
	h = strings.Trim(h, "[]")
	if !strings.EqualFold(h, "localhost") {
		ip := net.ParseIP(h)
		if ip == nil || !ip.IsLoopback() {
			return false
		}
	}
	got := strings.TrimSpace(r.Header.Get("X-LanOffice-Auth"))
	if len(got) != len(e.cfg.AuthSecret) {
		return false
	}
	return subtle.ConstantTimeCompare([]byte(got), []byte(e.cfg.AuthSecret)) == 1
}

// RegisterRoutes mounts both the preset-credential-gated `/rdp/*` web console routes
// (reverse-proxied from :7890 while enabled) and the loopback `/api/v1/rdp/*` CLI management routes.
func (e *Engine) RegisterRoutes(mux *http.ServeMux) {
	mux.HandleFunc("/health", func(w http.ResponseWriter, r *http.Request) {
		writeRDPJSON(w, http.StatusOK, map[string]any{
			"ok":            true,
			"version":       EngineVersion,
			"webrtc_port":   e.webrtcPort,
			"tcp_available": e.tcpLn != nil,
		})
	})

	mux.HandleFunc("/rdp", func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, "/rdp/", http.StatusFound)
	})

	mux.HandleFunc("/rdp/", func(w http.ResponseWriter, r *http.Request) {
		sub := strings.Trim(strings.TrimPrefix(r.URL.Path, "/rdp/"), "/")
		if sub == "" {
			if r.Method != http.MethodGet && r.Method != http.MethodHead {
				http.Error(w, "GET required", http.StatusMethodNotAllowed)
				return
			}
			w.Header().Set("Content-Type", "text/html; charset=utf-8")
			w.Header().Set("Cache-Control", "no-store")
			w.Header().Set("X-Frame-Options", "DENY")
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write(embeddedUIHTML)
			return
		}

		if !strings.HasPrefix(sub, "api/") {
			http.NotFound(w, r)
			return
		}
		apiAction := strings.TrimPrefix(sub, "api/")

		switch apiAction {
		case "auth":
			user, ok := e.auth.CheckRequest(r)
			writeRDPJSON(w, http.StatusOK, map[string]any{
				"ok":            true,
				"authenticated": ok,
				"username":      user,
			})
			return

		case "login":
			if r.Method != http.MethodPost {
				writeRDPJSON(w, http.StatusMethodNotAllowed, map[string]any{"ok": false, "error": "POST required"})
				return
			}
			var req struct {
				Username string `json:"username"`
				Password string `json:"password"`
			}
			if err := json.NewDecoder(io.LimitReader(r.Body, 32*1024)).Decode(&req); err != nil {
				writeRDPJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": "invalid JSON request"})
				return
			}
			sid, authedUser, retryAfter, err := e.auth.Authenticate(ClientIP(r), req.Username, req.Password)
			if err != nil {
				if errors.Is(err, ErrRateLimited) {
					w.Header().Set("Retry-After", strconv.Itoa(retryAfter))
					writeRDPJSON(w, http.StatusTooManyRequests, map[string]any{
						"ok":          false,
						"error":       fmt.Sprintf("Too many failed attempts. Please wait %ds.", retryAfter),
						"retry_after": retryAfter,
					})
					return
				}
				writeRDPJSON(w, http.StatusUnauthorized, map[string]any{
					"ok":    false,
					"error": "Invalid username or password.",
				})
				return
			}
			e.auth.SetSessionCookie(w, sid)
			writeRDPJSON(w, http.StatusOK, map[string]any{
				"ok":       true,
				"username": authedUser,
			})
			return

		case "logout":
			if r.Method != http.MethodPost {
				writeRDPJSON(w, http.StatusMethodNotAllowed, map[string]any{"ok": false, "error": "POST required"})
				return
			}
			e.auth.Logout(w, r)
			writeRDPJSON(w, http.StatusOK, map[string]any{"ok": true})
			return
		}

		// All remaining /rdp/api/* routes strictly require a valid session cookie
		if _, ok := e.auth.CheckRequest(r); !ok {
			writeRDPJSON(w, http.StatusUnauthorized, map[string]any{
				"ok":    false,
				"error": "authentication required",
			})
			return
		}

		switch apiAction {
		case "status":
			writeRDPJSON(w, http.StatusOK, map[string]any{"ok": true, "status": e.StatusReadOnly()})

		case "offer":
			if r.Method != http.MethodPost {
				writeRDPJSON(w, http.StatusMethodNotAllowed, map[string]any{"ok": false, "error": "POST required"})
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
			ansSDP, st, err := e.HandleOffer(req.SDP, sIdx)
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
				writeRDPJSON(w, http.StatusMethodNotAllowed, map[string]any{"ok": false, "error": "POST required"})
				return
			}
			var req struct {
				ScreenIndex int `json:"screen_index"`
			}
			if err := json.NewDecoder(io.LimitReader(r.Body, 1<<20)).Decode(&req); err != nil {
				writeRDPJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": err.Error()})
				return
			}
			sess, err := e.getOrCreateHostSession()
			if err != nil {
				writeRDPJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": err.Error()})
				return
			}
			if err := sess.SetScreenIndex(req.ScreenIndex); err != nil {
				writeRDPJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": err.Error()})
				return
			}
			writeRDPJSON(w, http.StatusOK, map[string]any{"ok": true, "status": sess.Status()})

		case "shutdown":
			if r.Method != http.MethodPost {
				writeRDPJSON(w, http.StatusMethodNotAllowed, map[string]any{"ok": false, "error": "POST required"})
				return
			}
			e.auth.Logout(w, r)
			writeRDPJSON(w, http.StatusOK, map[string]any{"ok": true, "shutting_down": true})
			e.RequestShutdown()

		default:
			writeRDPJSON(w, http.StatusNotFound, map[string]any{"ok": false, "error": "unknown rdp api endpoint"})
		}
	})

	// Loopback CLI management endpoints (authenticated with 0600 host.secret)
	mux.HandleFunc("/api/v1/rdp/", func(w http.ResponseWriter, r *http.Request) {
		if !e.verifyLoopbackAuth(r) {
			writeRDPJSON(w, http.StatusForbidden, map[string]any{"ok": false, "error": "unauthorized loopback caller"})
			return
		}
		sub := strings.Trim(strings.TrimPrefix(r.URL.Path, "/api/v1/rdp/"), "/")
		switch sub {
		case "status":
			writeRDPJSON(w, http.StatusOK, map[string]any{"ok": true, "status": e.StatusReadOnly()})

		case "warmup":
			if r.Method != http.MethodPost {
				writeRDPJSON(w, http.StatusMethodNotAllowed, map[string]any{"ok": false, "error": "POST required"})
				return
			}
			sess, err := e.getOrCreateHostSession()
			if err != nil {
				writeRDPJSON(w, http.StatusInternalServerError, map[string]any{"ok": false, "error": err.Error()})
				return
			}
			sess.EnsureDesktopAttached()
			writeRDPJSON(w, http.StatusOK, map[string]any{"ok": true, "status": sess.Status()})

		case "shutdown":
			if r.Method != http.MethodPost {
				writeRDPJSON(w, http.StatusMethodNotAllowed, map[string]any{"ok": false, "error": "POST required"})
				return
			}
			writeRDPJSON(w, http.StatusOK, map[string]any{"ok": true, "shutting_down": true})
			e.RequestShutdown()

		default:
			writeRDPJSON(w, http.StatusNotFound, map[string]any{"ok": false, "error": "unknown rdp management endpoint"})
		}
	})
}

// writeXAuthorityCookie writes a binary X11 `.Xauthority` file (mode 0600) with MIT-MAGIC-COOKIE-1 records.
func writeXAuthorityCookie(path, displayNum string, cookie []byte) error {
	var buf bytes.Buffer
	writeField := func(b []byte) {
		_ = binary.Write(&buf, binary.BigEndian, uint16(len(b)))
		buf.Write(b)
	}
	host, _ := os.Hostname()
	writeRecord := func(family uint16, addr string, disp string) {
		_ = binary.Write(&buf, binary.BigEndian, family)
		writeField([]byte(addr))
		writeField([]byte(disp))
		writeField([]byte("MIT-MAGIC-COOKIE-1"))
		writeField(cookie)
	}
	writeRecord(65535, "", displayNum)
	if host != "" {
		writeRecord(256, host, displayNum)
	}
	return os.WriteFile(path, buf.Bytes(), 0o600)
}

func detectLinuxCJKFontWarning() string {
	fc, err := exec.LookPath("fc-list")
	if err != nil {
		return ""
	}
	ctx, cancel := context.WithTimeout(context.Background(), 1500*time.Millisecond)
	defer cancel()
	out, err := exec.CommandContext(ctx, fc, ":lang=zh").Output()
	if err == nil && strings.TrimSpace(string(out)) == "" {
		return "CJK fonts not detected on Linux host; install 'fonts-noto-cjk' so Chinese characters render cleanly."
	}
	return ""
}

var avScreenLineRe = regexp.MustCompile(`\[(\d+)\]\s+(Capture screen\s+\d+)`)

func discoverMacScreens() []ScreenOption {
	ctx, cancel := context.WithTimeout(context.Background(), 2500*time.Millisecond)
	defer cancel()
	out, _ := exec.CommandContext(ctx, "ffmpeg", "-hide_banner", "-f", "avfoundation", "-list_devices", "true", "-i", "").CombinedOutput()
	matches := avScreenLineRe.FindAllStringSubmatch(string(out), -1)
	bounds := queryMacDisplayBounds()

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
		opt := ScreenOption{
			Index:    i,
			AVDevice: avIdx,
			Label:    lbl,
		}
		if i < len(bounds) {
			opt.OriginX = bounds[i].OriginX
			opt.OriginY = bounds[i].OriginY
			opt.WidthPts = bounds[i].WidthPts
			opt.HeightPts = bounds[i].HeightPts
		}
		screens = append(screens, opt)
	}
	return screens
}

type macDisplayRect struct {
	OriginX   int `json:"x"`
	OriginY   int `json:"y"`
	WidthPts  int `json:"w"`
	HeightPts int `json:"h"`
}

func queryMacDisplayBounds() []macDisplayRect {
	if runtime.GOOS != "darwin" {
		return nil
	}
	ctx, cancel := context.WithTimeout(context.Background(), 1800*time.Millisecond)
	defer cancel()
	jxa := `ObjC.import('AppKit');
var scr = $.NSScreen.screens;
var n = scr.count;
var primaryH = n > 0 ? scr.objectAtIndex(0).frame.size.height : 0;
var res = [];
for (var i = 0; i < n; i++) {
  var f = scr.objectAtIndex(i).frame;
  var cgY = primaryH - (f.origin.y + f.size.height);
  res.push({x: Math.round(f.origin.x), y: Math.round(cgY), w: Math.round(f.size.width), h: Math.round(f.size.height)});
}
JSON.stringify(res);`
	out, err := exec.CommandContext(ctx, "osascript", "-l", "JavaScript", "-e", jxa).Output()
	if err != nil {
		return nil
	}
	var rects []macDisplayRect
	_ = json.Unmarshal(bytes.TrimSpace(out), &rects)
	return rects
}

func findAnnexBStartCode(b []byte, from int) (idx int, scLen int) {
	n := len(b)
	for i := from; i+2 < n; i++ {
		if b[i] != 0 || b[i+1] != 0 {
			continue
		}
		if b[i+2] == 1 {
			if i > from && b[i-1] == 0 {
				return i - 1, 4
			}
			return i, 3
		}
		if i+3 < n && b[i+2] == 0 && b[i+3] == 1 {
			return i, 4
		}
	}
	return -1, 0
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
