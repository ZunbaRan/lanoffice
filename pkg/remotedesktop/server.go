package remotedesktop

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/subtle"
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
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/ZunbaRan/lanoffice/pkg/apps"
	"github.com/ZunbaRan/lanoffice/pkg/lanhub"
	"github.com/pion/ice/v4"
	"github.com/pion/interceptor"
	"github.com/pion/rtcp"
	"github.com/pion/webrtc/v4"
	"github.com/pion/webrtc/v4/pkg/media"
	"github.com/pion/webrtc/v4/pkg/media/h264reader"
)

const EngineVersion = "0.6.2"

// ScreenOption describes a selectable display source (e.g. macOS physical vs Yomado virtual display).
type ScreenOption struct {
	Index     int    `json:"index"`
	AVDevice  int    `json:"av_device"`
	Label     string `json:"label"`
	OriginX   int    `json:"origin_x,omitempty"`
	OriginY   int    `json:"origin_y,omitempty"`
	WidthPts  int    `json:"width_pts,omitempty"`
	HeightPts int    `json:"height_pts,omitempty"`
}

// SessionStatus reports the browser-safe live health and telemetry of an Owner's WebRTC H.264 desktop session.
type SessionStatus struct {
	VaultKey       string         `json:"vault_key"`
	OwnerName      string         `json:"owner_name"`
	OS             string         `json:"os"`
	Mode           string         `json:"mode"` // "xvfb" | "macos_screen" | "standby" | "isolated_standby"
	Running        bool           `json:"running"`
	Width          int            `json:"width"`
	Height         int            `json:"height"`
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

// Config configures the WebRTC + H.264 Remote Desktop Engine.
type Config struct {
	OwnersDir      string
	WebRTCPort     int
	AuthSecret     string // Shared secret required on /api/v1/rdp/* HTTP routes when non-empty
	PublicIP       string // Optional NAT 1:1 public/Tailscale IPv4 for UAT cloud hosts
	ForceSynthetic bool   // Used in headless unit tests to stream lavfi H.264 immediately
}

// Engine manages per-Owner isolated virtual desktops (Xvfb on Linux UAT, Yomado/AVFoundation on macOS)
// and streams low-latency H.264 video + DataChannel input over single-port multiplexed WebRTC (UDP + ICE-TCP).
type Engine struct {
	cfg        Config
	api        *webrtc.API
	udpConn    net.PacketConn
	tcpLn      *net.TCPListener
	webrtcPort int
	macScreens []ScreenOption
	cjkFontNote string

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
	_ = os.MkdirAll(cfg.OwnersDir, 0o700)
	_ = os.Chmod(cfg.OwnersDir, 0o700)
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
			SDPFmtpLine:  "level-asymmetry-allowed=1;packetization-mode=1;profile-level-id=42e01f",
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
			// Only override host ICE candidates via NAT1To1 when PublicIP is an external NAT address
			// NOT already present on a local NIC (e.g. AWS Elastic IP). If PublicIP is a local Tailscale
			// interface IP (100.64.0.0/10), keep BOTH physical LAN (10.x / 192.168.x) and Tailscale host
			// candidates so same-LAN devices automatically take the direct < 2ms physical LAN path!
			if !allowedIPs[parsed.String()] {
				se.SetNAT1To1IPs([]string{parsed.String()}, webrtc.ICECandidateTypeHost)
			}
		}
	}

	// Bind single-port ICE-UDP + passive ICE-TCP mux on the exact requested port (or OS-assigned when 0).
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

	e := &Engine{
		cfg:         cfg,
		api:         webrtc.NewAPI(webrtc.WithMediaEngine(me), webrtc.WithSettingEngine(se), webrtc.WithInterceptorRegistry(ir)),
		udpConn:     udpConn,
		tcpLn:       tcpLn,
		webrtcPort:  actualPort,
		macScreens:  macScreens,
		cjkFontNote: cjkNote,
		sessions:    map[string]*OwnerDesktopSession{},
		stopCh:      make(chan struct{}),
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
			var candidates []*OwnerDesktopSession
			e.mu.Lock()
			for _, s := range e.sessions {
				if atomic.LoadInt32(&s.peerCount) <= 0 && now.Sub(s.lastActive()) > 12*time.Minute {
					candidates = append(candidates, s)
				}
			}
			e.mu.Unlock()

			for _, s := range candidates {
				// Do not destroy an Owner's Xvfb desktop while Lawrence still has live GUI windows open inside it!
				if s.hasActiveX11Clients() {
					s.touch()
					continue
				}
				e.mu.Lock()
				if atomic.LoadInt32(&s.peerCount) <= 0 && time.Since(s.lastActive()) > 12*time.Minute {
					delete(e.sessions, s.vaultKey)
					e.mu.Unlock()
					s.Stop()
				} else {
					e.mu.Unlock()
				}
			}
		}
	}
}

func (e *Engine) getSessionReadOnly(vaultKey, ownerName string, isPrimaryOwner bool) (SessionStatus, error) {
	if err := apps.ValidateVaultKey(vaultKey); err != nil {
		return SessionStatus{}, err
	}
	e.mu.Lock()
	s, ok := e.sessions[vaultKey]
	e.mu.Unlock()
	if ok && s != nil {
		s.UpdatePrimary(isPrimaryOwner)
		return s.Status(), nil
	}

	screens := append([]ScreenOption(nil), e.macScreens...)
	sel := 0
	if len(screens) > 1 {
		sel = screens[len(screens)-1].Index
	}
	note := e.cjkFontNote
	mode := "idle"
	if runtime.GOOS == "darwin" && !isPrimaryOwner && !e.cfg.ForceSynthetic {
		mode = "isolated_standby"
		note = "macOS native screen is restricted to the primary host owner; non-primary owners require Linux UAT Xvfb isolation."
	}
	return SessionStatus{
		VaultKey:       vaultKey,
		OwnerName:      ownerName,
		OS:             runtime.GOOS,
		Mode:           mode,
		Running:        false,
		Width:          1280,
		Height:         720,
		FPS:            30,
		WebRTCPort:     e.webrtcPort,
		TCPAvailable:   e.tcpLn != nil,
		SelectedScreen: sel,
		Screens:        screens,
		CaptureNote:    note,
	}, nil
}

func (e *Engine) getOrCreateSession(vaultKey, ownerName string, isPrimaryOwner bool) (*OwnerDesktopSession, error) {
	if err := apps.ValidateVaultKey(vaultKey); err != nil {
		return nil, err
	}
	e.mu.Lock()
	if e.closed {
		e.mu.Unlock()
		return nil, errors.New("engine closed")
	}
	if s, ok := e.sessions[vaultKey]; ok {
		e.mu.Unlock()
		s.UpdatePrimary(isPrimaryOwner)
		s.touch()
		return s, nil
	}

	track, err := webrtc.NewTrackLocalStaticSample(
		webrtc.RTPCodecCapability{MimeType: webrtc.MimeTypeH264},
		"video",
		"lawrence-desktop-"+vaultKey,
	)
	if err != nil {
		e.mu.Unlock()
		return nil, err
	}
	vaultDir := filepath.Join(e.cfg.OwnersDir, vaultKey)
	homeDir := filepath.Join(vaultDir, "desktop-home")
	_ = os.MkdirAll(homeDir, 0o700)
	_ = os.Chmod(vaultDir, 0o700)
	_ = os.Chmod(homeDir, 0o700)

	screens := append([]ScreenOption(nil), e.macScreens...)
	selectedScreen := 0
	if len(screens) > 1 {
		selectedScreen = screens[len(screens)-1].Index
	}

	s := &OwnerDesktopSession{
		engine:         e,
		vaultKey:       vaultKey,
		ownerName:      ownerName,
		isPrimaryOwner: isPrimaryOwner,
		homeDir:        homeDir,
		width:          1280,
		height:         720, // 3600 macroblocks: 100% H.264 Level 3.1 hardware-decoder compliant
		fps:            30,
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
	e.sessions[vaultKey] = s
	e.mu.Unlock()
	return s, nil
}

// OwnerDesktopSession encapsulates one Owner's isolated virtual display + H.264 encoder + WebRTC peers.
type OwnerDesktopSession struct {
	engine         *Engine
	vaultKey       string
	ownerName      string
	isPrimaryOwner bool
	homeDir        string
	xauthPath      string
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
	peers          map[*webrtc.PeerConnection]struct{}
	lastIDR        []byte
	pliRequested   atomic.Bool
	lastActiveAt   time.Time

	inputMu        sync.Mutex
	pendingMove    *InputEvent
	inputQueue     chan InputEvent
	inputWakeCh    chan struct{}
	inputStopCh    chan struct{}
	inputStopped   bool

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

// UpdatePrimary re-evaluates primary-owner host-screen authorization on every request so a prior
// unprivileged call can never leave macOS host screen capture enabled for a non-primary Owner.
func (s *OwnerDesktopSession) UpdatePrimary(isPrimary bool) {
	s.mu.Lock()
	prev := s.isPrimaryOwner
	s.isPrimaryOwner = isPrimary
	needRestart := prev && !isPrimary && runtime.GOOS == "darwin" && s.mode == "macos_screen" && s.running
	s.mu.Unlock()

	if needRestart {
		s.stopCaptureOnly()
		_ = s.EnsureStarted()
	}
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
		Width:          s.width,
		Height:         s.height,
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

func (s *OwnerDesktopSession) EnvInfo() (display, homeDir, xauth string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.display, s.homeDir, s.xauthPath
}

func (s *OwnerDesktopSession) cleanX11Env(disp, xauth string) []string {
	env := []string{
		"PATH=" + os.Getenv("PATH"),
		"HOME=" + s.homeDir,
		"LANG=en_US.UTF-8",
		"LC_CTYPE=en_US.UTF-8",
	}
	if disp != "" {
		env = append(env, "DISPLAY="+disp)
	}
	if xauth != "" {
		env = append(env, "XAUTHORITY="+xauth)
	}
	return env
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

	s.captureNote = s.engine.cjkFontNote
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

// startLinuxXvfbLocked launches an isolated Xvfb using atomic `-displayfd` allocation,
// a per-Owner 0600 MIT-MAGIC-COOKIE-1 `.Xauthority` file (NO `-ac`!), and a locked-down
// window manager config without a root-menu shell escape.
func (s *OwnerDesktopSession) startLinuxXvfbLocked() {
	xvfbBin, err := exec.LookPath("Xvfb")
	if err != nil {
		s.mode = "standby"
		s.captureNote = "Xvfb not installed yet on Linux host (install 'xvfb openbox xdotool ffmpeg fonts-noto-cjk'); streaming standby canvas."
		return
	}

	xauth := filepath.Join(s.homeDir, ".Xauthority")
	cookie := make([]byte, 16)
	if _, err := rand.Read(cookie); err != nil {
		s.mode = "standby"
		s.captureNote = "Failed to generate X11 auth cookie: " + err.Error()
		return
	}
	if err := writeXAuthorityCookie(xauth, "", cookie); err != nil {
		s.mode = "standby"
		s.captureNote = "Failed to write .Xauthority: " + err.Error()
		return
	}

	pr, pw, pErr := os.Pipe()
	if pErr != nil {
		s.mode = "standby"
		s.captureNote = "Failed to allocate displayfd pipe: " + pErr.Error()
		return
	}

	geom := fmt.Sprintf("%dx%dx24", s.width, s.height)
	xvfb := exec.Command(xvfbBin, "-displayfd", "3", "-screen", "0", geom, "-auth", xauth, "-nolisten", "tcp")
	xvfb.Env = s.cleanX11Env("", xauth)
	xvfb.ExtraFiles = []*os.File{pw}
	if err := xvfb.Start(); err != nil {
		_ = pw.Close()
		_ = pr.Close()
		s.mode = "standby"
		s.captureNote = "Failed to start Xvfb: " + err.Error()
		return
	}
	_ = pw.Close()

	dispCh := make(chan string, 1)
	go func() {
		defer pr.Close()
		buf := make([]byte, 64)
		n, _ := pr.Read(buf)
		dispCh <- strings.TrimSpace(string(buf[:n]))
	}()

	var dispNumStr string
	select {
	case dispNumStr = <-dispCh:
	case <-time.After(3 * time.Second):
	}
	if dispNumStr == "" {
		_ = xvfb.Process.Kill()
		_, _ = xvfb.Process.Wait()
		s.mode = "standby"
		s.captureNote = "Xvfb did not report a display number via -displayfd."
		return
	}

	// Re-write .Xauthority keyed specifically to the allocated display number
	_ = writeXAuthorityCookie(xauth, dispNumStr, cookie)
	disp := ":" + dispNumStr
	s.xvfbCmd = xvfb
	s.display = disp
	s.xauthPath = xauth
	s.mode = "xvfb"

	// Supervise Xvfb process so zombies never accumulate and unexpected exits reset state cleanly
	go func(cmd *exec.Cmd, expectedDisp string) {
		_ = cmd.Wait()
		s.mu.Lock()
		if s.xvfbCmd == cmd {
			s.xvfbCmd = nil
			if s.display == expectedDisp {
				s.display = ""
			}
		}
		s.mu.Unlock()
	}(xvfb, disp)

	env := s.cleanX11Env(disp, xauth)
	if xset, err := exec.LookPath("xsetroot"); err == nil {
		xCtx, xCancel := context.WithTimeout(context.Background(), 1500*time.Millisecond)
		setCmd := exec.CommandContext(xCtx, xset, "-display", disp, "-solid", "#1E2430")
		setCmd.Env = env
		_ = setCmd.Run()
		xCancel()
	}

	// Write locked-down Openbox menu & single-desktop rc.xml (prevents scroll-wheel switching to empty black Desktop 2/3/4!)
	obDir := filepath.Join(s.homeDir, ".config", "openbox")
	_ = os.MkdirAll(obDir, 0o700)
	lockedMenu := `<?xml version="1.0" encoding="UTF-8"?>
<openbox_menu xmlns="http://openbox.org/3.4/menu">
  <menu id="root-menu" label="Lawrence Workspace">
    <separator label="Lawrence Virtual Desktop" />
  </menu>
</openbox_menu>
`
	singleDesktopRC := `<?xml version="1.0" encoding="UTF-8"?>
<openbox_config xmlns="http://openbox.org/3.4/rc">
  <desktops>
    <number>1</number>
    <firstdesk>1</firstdesk>
    <names><name>Lawrence Desktop</name></names>
  </desktops>
</openbox_config>
`
	_ = os.WriteFile(filepath.Join(obDir, "menu.xml"), []byte(lockedMenu), 0o600)
	_ = os.WriteFile(filepath.Join(obDir, "rc.xml"), []byte(singleDesktopRC), 0o600)

	for _, wm := range []string{"openbox", "fluxbox", "xfwm4"} {
		if wmBin, err := exec.LookPath(wm); err == nil {
			var cmd *exec.Cmd
			if wm == "openbox" {
				cmd = exec.Command(wmBin, "--sm-disable")
			} else {
				cmd = exec.Command(wmBin)
			}
			cmd.Env = env
			if cmd.Start() == nil {
				s.wmCmd = cmd
				go func(c *exec.Cmd) { _ = c.Wait() }(cmd)
				break
			}
		}
	}
}

// hasActiveX11Clients checks whether Lawrence currently has GUI client windows open inside this Xvfb display.
func (s *OwnerDesktopSession) hasActiveX11Clients() bool {
	if runtime.GOOS != "linux" {
		return false
	}
	s.mu.Lock()
	mode, disp, xauth := s.mode, s.display, s.xauthPath
	s.mu.Unlock()
	if mode != "xvfb" || disp == "" {
		return false
	}
	if xls, err := exec.LookPath("xlsclients"); err == nil {
		ctx, cancel := context.WithTimeout(context.Background(), 1200*time.Millisecond)
		defer cancel()
		cmd := exec.CommandContext(ctx, xls, "-display", disp)
		cmd.Env = s.cleanX11Env(disp, xauth)
		if out, err := cmd.Output(); err == nil && strings.TrimSpace(string(out)) != "" {
			return true
		}
	}
	if xdo, err := exec.LookPath("xdotool"); err == nil {
		ctx, cancel := context.WithTimeout(context.Background(), 1200*time.Millisecond)
		defer cancel()
		cmd := exec.CommandContext(ctx, xdo, "search", "--name", ".")
		cmd.Env = s.cleanX11Env(disp, xauth)
		if out, err := cmd.Output(); err == nil {
			lines := strings.Fields(string(out))
			if len(lines) > 1 {
				return true
			}
		}
	}
	return false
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
	s.mu.Unlock()

	s.stopCaptureOnly()
	return s.EnsureStarted()
}

func (s *OwnerDesktopSession) stopCaptureOnly() {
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

func (s *OwnerDesktopSession) Stop() {
	s.stopCaptureOnly()

	s.mu.Lock()
	xvfb := s.xvfbCmd
	wm := s.wmCmd
	s.xvfbCmd = nil
	s.wmCmd = nil
	s.display = ""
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
	if wm != nil && wm.Process != nil {
		_ = wm.Process.Signal(syscall.SIGTERM)
	}
	if xvfb != nil && xvfb.Process != nil {
		_ = xvfb.Process.Signal(syscall.SIGTERM)
	}
}

func (s *OwnerDesktopSession) captureLoop(ctx context.Context, done chan struct{}) {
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
			// Fall back to standby for 20s (giving macOS operator time to grant Screen Recording TCC), then retry!
			standbyUntil = time.Now().Add(20 * time.Second)
			s.mu.Lock()
			s.mode = "standby"
			if err != nil {
				s.captureNote = "Live screen capture unavailable (" + err.Error() + "); retrying automatically in 20s."
			} else {
				s.captureNote = "Grant Screen Recording permission (or use Linux UAT Xvfb); retrying live capture in 20s."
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

func (s *OwnerDesktopSession) buildFFmpegArgs(forceStandby bool) (args []string, env []string, encoder string, isRealScreen bool) {
	s.mu.Lock()
	mode := s.mode
	disp := s.display
	xauth := s.xauthPath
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
			"-r", strconv.Itoa(fps),
			"-c:v", "libx264",
			"-preset", "ultrafast",
			"-tune", "zerolatency",
			"-profile:v", "baseline",
			"-level", "3.1",
			"-pix_fmt", "yuv420p",
			"-bf", "0",
			"-g", "60",
			"-x264-params", "aud=1:sliced-threads=0:rc-lookahead=0:sync-lookahead=0:bframes=0",
			"-b:v", "2500k",
			"-maxrate", "3000k",
			"-bufsize", "400k",
			"-fflags", "nobuffer",
			"-flags", "low_delay",
			"-flush_packets", "1",
			"-f", "h264", "pipe:1",
		}, s.cleanX11Env(disp, xauth), "libx264 (x11grab)", true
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
			"-b:v", "2800k",
			"-bsf:v", "h264_metadata=aud=insert",
			"-f", "h264", "pipe:1",
		}, os.Environ(), fmt.Sprintf("h264_videotoolbox (%s)", screens[sel].Label), true
	}

	// Calm slate standby canvas (single-slice AUD-delimited H.264) instead of jarring color bars
	return []string{
		"-hide_banner", "-loglevel", "error",
		"-re",
		"-f", "lavfi",
		"-i", fmt.Sprintf("color=c=#171A23:s=%dx%d:r=12", 960, 540),
		"-c:v", "libx264",
		"-preset", "ultrafast",
		"-tune", "zerolatency",
		"-profile:v", "baseline",
		"-level", "3.1",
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

func (s *OwnerDesktopSession) runOneFFmpegStream(ctx context.Context, args []string, env []string) (bool, error) {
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

	// Low-latency Annex-B scanner: unlike h264reader.NextNAL() (which holds frame K inside its buffer
	// until frame K+1's start code arrives 33ms later), this scanner splits Annex-B NAL units as bytes
	// arrive from ffmpeg stdout and flushes single-slice frames within <1.2ms of the pipe read boundary!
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
			// If no more pipe chunks are immediately queued, arm a 1ms micro-timer to flush the trailing NAL of this frame immediately!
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

	sess.mu.Lock()
	activePeers := len(sess.peers)
	sess.mu.Unlock()
	if activePeers >= 6 {
		return "", SessionStatus{}, errors.New("maximum concurrent remote desktop viewers reached for this owner")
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

	// Read incoming RTCP packets so NACK interceptors run and PLI/FIR immediately triggers keyframe replay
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

	// Close abandoned PeerConnections that fail to reach Connected within 20s so resources never leak
	go func() {
		time.Sleep(20 * time.Second)
		if !connectedOnce.Load() {
			removePeer()
			_ = pc.Close()
		}
	}()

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

// RegisterRoutes mounts the authenticated loopback HTTP signaling & session control endpoints.
func (e *Engine) RegisterRoutes(mux *http.ServeMux) {
	mux.HandleFunc("/health", func(w http.ResponseWriter, r *http.Request) {
		writeRDPJSON(w, http.StatusOK, map[string]any{
			"ok":            true,
			"version":       EngineVersion,
			"webrtc_port":   e.webrtcPort,
			"tcp_available": e.tcpLn != nil,
		})
	})

	mux.HandleFunc("/api/v1/rdp/", func(w http.ResponseWriter, r *http.Request) {
		if !e.verifyLoopbackAuth(r) {
			writeRDPJSON(w, http.StatusForbidden, map[string]any{"ok": false, "error": "unauthorized loopback caller"})
			return
		}

		sub := strings.Trim(strings.TrimPrefix(r.URL.Path, "/api/v1/rdp/"), "/")
		vk := strings.TrimSpace(r.Header.Get("X-LanOffice-Vault-Key"))
		if err := apps.ValidateVaultKey(vk); err != nil {
			writeRDPJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": "valid X-LanOffice-Vault-Key header is required"})
			return
		}
		ownerName := strings.TrimSpace(r.Header.Get("X-LanOffice-Owner-Name"))
		if decoded, err := url.QueryUnescape(ownerName); err == nil && decoded != "" {
			ownerName = decoded
		}
		if ownerName == "" {
			ownerName = vk
		}
		// Default-deny primary host access unless explicitly asserted as "1" by the authenticated host proxy!
		isPrimary := strings.TrimSpace(r.Header.Get("X-LanOffice-Primary-Owner")) == "1"

		switch sub {
		case "status":
			st, err := e.getSessionReadOnly(vk, ownerName, isPrimary)
			if err != nil {
				writeRDPJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": err.Error()})
				return
			}
			writeRDPJSON(w, http.StatusOK, map[string]any{"ok": true, "status": st})

		case "env":
			if r.Method != http.MethodPost {
				writeRDPJSON(w, http.StatusMethodNotAllowed, map[string]any{"ok": false, "error": "POST required"})
				return
			}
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
			disp, homeDir, xauth := sess.EnvInfo()
			writeRDPJSON(w, http.StatusOK, map[string]any{
				"ok":         true,
				"vault":      st.VaultKey,
				"os":         st.OS,
				"mode":       st.Mode,
				"display":    disp,
				"home_dir":   homeDir,
				"xauthority": xauth,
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
			sess, ok := e.sessions[vk]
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

// writeXAuthorityCookie writes a binary X11 `.Xauthority` file (mode 0600) with MIT-MAGIC-COOKIE-1
// records so `Xvfb -auth` enforces true per-Owner X11 socket authentication without needing `xauth` CLI.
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
	// FamilyWild (65535) during -displayfd startup or local unix socket auth + FamilyLocal (256)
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

	// Query global NSScreen coordinate bounds via JXA so multi-monitor clicks map to the exact display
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
