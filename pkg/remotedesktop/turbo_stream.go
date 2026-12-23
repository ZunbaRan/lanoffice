package remotedesktop

import (
	"encoding/binary"
	"encoding/json"
	"fmt"
	"math"
	"net/http"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/ZunbaRan/lanoffice/pkg/lanhub"
)

// ServeTurboWS upgrades an authenticated `/rdp/api/ws` request into the ultra-low-latency
// Turbo Lossless 4:4:4 RGB Tile streaming session:
//   - Direct native X11 wire protocol capture (XGetImage + XDamage dirty rects + XFixes native cursor)
//   - Zero ffmpeg, zero yuv420p chroma subsampling, zero WebRTC jitter buffer
//   - 64x64 parallel QOI-RGB lossless tiles (~20:1-60:1 on desktop UI/text) with automatic
//     JPEG burst -> 140ms lossless QOI refinement for full-screen video/photo motion
//   - Compact 5-7 byte binary mouse/wheel input over TCP_NODELAY WS + X11 XTEST (~20 µs)
func (e *Engine) ServeTurboWS(w http.ResponseWriter, r *http.Request) {
	sess, err := e.getOrCreateHostSession()
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	sess.EnsureDesktopAttached()

	ws, err := lanhub.UpgradeWS(w, r)
	if err != nil {
		return
	}
	defer ws.Close()

	// Track active viewer so idleReaperLoop keeps the daemon alive while connected
	atomic.AddInt32(&sess.peerCount, 1)
	sess.touch()
	defer func() {
		atomic.AddInt32(&sess.peerCount, -1)
		sess.touch()
	}()

	sendMeta := func(extra map[string]any) {
		st := sess.Status()
		msg := map[string]any{
			"type":            "meta",
			"engine_version":  EngineVersion,
			"transport":       "turbo-qoi-rgb",
			"turbo_supported": e.cfg.ForceSynthetic || ((strings.HasPrefix(st.Display, "unix:") || runtime.GOOS == "linux") && (st.Mode == "native_xorg" || st.Mode == "headless_x11")),
			"status":          st,
		}
		for k, v := range extra {
			msg[k] = v
		}
		raw, _ := json.Marshal(msg)
		pkt := make([]byte, 1+len(raw))
		pkt[0] = 0x04
		copy(pkt[1:], raw)
		_ = ws.SendBinary(pkt)
	}

	st := sess.Status()
	hasX11Sock := st.Display != "" && (strings.HasPrefix(st.Display, "unix:") || runtime.GOOS == "linux")
	turboSupported := e.cfg.ForceSynthetic || (hasX11Sock && (st.Mode == "native_xorg" || st.Mode == "headless_x11"))
	if !turboSupported {
		sendMeta(map[string]any{"fallback": "webrtc"})
		return
	}

	// Flow-control credit state: allow up to 3 frames in flight so TCP buffers NEVER accumulate lag
	var (
		frameSeq      uint32
		ackedSeq      atomic.Uint32
		lastInputNano atomic.Int64
		forceKeyCh    = make(chan struct{}, 1)
		ackWakeCh     = make(chan struct{}, 1)
		inputWakeCh   = make(chan struct{}, 1)
		stopCh        = make(chan struct{})
		stopOnce      sync.Once
		triggerStop   = func() { stopOnce.Do(func() { close(stopCh) }) }
	)
	noteUserInput := func(immediateWake bool) {
		lastInputNano.Store(time.Now().UnixNano())
		if immediateWake {
			select {
			case inputWakeCh <- struct{}{}:
			default:
			}
		}
	}
	defer triggerStop()

	// Inbound reader loop (compact binary mouse/wheel/ping/ack + JSON keyboard/control)
	go func() {
		defer triggerStop()
		for {
			isBin, payload, rErr := ws.ReadMessageTyped()
			if rErr != nil {
				return
			}
			sess.touch()
			if isBin && len(payload) > 0 {
				sess.mu.Lock()
				cw, ch := sess.captureWidth, sess.captureHeight
				if cw <= 0 {
					cw = sess.width
				}
				if ch <= 0 {
					ch = sess.height
				}
				sess.mu.Unlock()
				fw := float64(maxInt(1, cw-1))
				fh := float64(maxInt(1, ch-1))

				switch payload[0] {
				case 0x10: // MouseMove: [0x10, x(u16), y(u16)]
					if len(payload) >= 5 {
						x := int(binary.LittleEndian.Uint16(payload[1:3]))
						y := int(binary.LittleEndian.Uint16(payload[3:5]))
						sess.EnqueueInput(InputEvent{
							Type:  "mousemove",
							NormX: clamp01(float64(x) / fw),
							NormY: clamp01(float64(y) / fh),
						})
						noteUserInput(false)
					}
				case 0x11, 0x12: // MouseDown / MouseUp: [0x11/0x12, btn(u8), x(u16), y(u16)]
					if len(payload) >= 6 {
						evType := "mousedown"
						if payload[0] == 0x12 {
							evType = "mouseup"
						}
						btn := int(payload[1])
						x := int(binary.LittleEndian.Uint16(payload[2:4]))
						y := int(binary.LittleEndian.Uint16(payload[4:6]))
						sess.EnqueueInput(InputEvent{
							Type:   evType,
							Button: btn,
							NormX:  clamp01(float64(x) / fw),
							NormY:  clamp01(float64(y) / fh),
						})
						noteUserInput(true)
					}
				case 0x13: // Wheel: [0x13, x(u16), y(u16), dy(i16)]
					if len(payload) >= 7 {
						x := int(binary.LittleEndian.Uint16(payload[1:3]))
						y := int(binary.LittleEndian.Uint16(payload[3:5]))
						dy := int16(binary.LittleEndian.Uint16(payload[5:7]))
						sess.EnqueueInput(InputEvent{
							Type:   "wheel",
							NormX:  clamp01(float64(x) / fw),
							NormY:  clamp01(float64(y) / fh),
							DeltaY: float64(dy),
						})
						noteUserInput(true)
					}
				case 0x14: // Ping: [0x14, clientTs(8)] -> immediate Pong [0x03, clientTs(8)]
					if len(payload) >= 9 {
						pong := make([]byte, 9)
						pong[0] = 0x03
						copy(pong[1:9], payload[1:9])
						_ = ws.SendBinary(pong)
					}
				case 0x15: // Frame Ack: [0x15, seq(u32)]
					if len(payload) >= 5 {
						seq := binary.LittleEndian.Uint32(payload[1:5])
						ackedSeq.Store(seq)
						select {
						case ackWakeCh <- struct{}{}:
						default:
						}
					}
				}
				continue
			}

			// Text JSON command (keyboard, type/paste, keyframe request)
			var cmd struct {
				Type   string `json:"type"`
				Key    string `json:"key"`
				Text   string `json:"text"`
				Ctrl   bool   `json:"ctrl"`
				Alt    bool   `json:"alt"`
				Shift  bool   `json:"shift"`
				Meta   bool   `json:"meta"`
				Width  int    `json:"width"`
				Height int    `json:"height"`
			}
			if json.Unmarshal(payload, &cmd) != nil {
				continue
			}
			switch cmd.Type {
			case "keydown", "keyup", "type":
				sess.EnqueueInput(InputEvent{
					Type:  cmd.Type,
					Key:   cmd.Key,
					Text:  cmd.Text,
					Ctrl:  cmd.Ctrl,
					Alt:   cmd.Alt,
					Shift: cmd.Shift,
					Meta:  cmd.Meta,
				})
				noteUserInput(true)
			case "keyframe":
				select {
				case forceKeyCh <- struct{}{}:
				default:
				}
			}
		}
	}()

	// Synthetic mode (headless Go tests on macOS/Linux without X11)
	if e.cfg.ForceSynthetic {
		sendMeta(map[string]any{"encoder": "turbo-qoi-rgb (synthetic)"})
		enc := &turboFrameEncoder{}
		w, h := 1280, 720
		pix := make([]byte, w*h*4)
		tk := time.NewTicker(33 * time.Millisecond)
		defer tk.Stop()
		tick := 0
		for {
			select {
			case <-stopCh:
				return
			case <-tk.C:
				renderSyntheticDesktop(pix, w, h, tick)
				tick++
				frameSeq++
				pkt, _, _ := enc.EncodeDiff(pix, w, h, false, 0, 0, w, h, tick == 1, false, frameSeq, uint64(time.Now().UnixMilli()))
				if len(pkt) > 0 {
					atomic.AddUint64(&sess.framesSent, 1)
					if err := ws.SendBinary(pkt); err != nil {
						return
					}
				}
			}
		}
	}

	// Real Linux X11 Capture + XDamage + XFixes Hardware Cursor loop
	sess.mu.Lock()
	disp := sess.display
	xauth := sess.xauthPath
	sess.mu.Unlock()

	capClient, err := dialX11CaptureClient(disp, xauth)
	if err != nil {
		sendMeta(map[string]any{"turbo_supported": false, "fallback": "webrtc", "error": err.Error()})
		return
	}
	defer capClient.Close()

	capW, capH := capClient.Size()
	sess.mu.Lock()
	sess.captureWidth = capW
	sess.captureHeight = capH
	sess.width = capW
	sess.height = capH
	sess.encoder = fmt.Sprintf("turbo-qoi-rgb 4:4:4 (%s %s %dx%d)", sess.mode, disp, capW, capH)
	sess.mu.Unlock()

	sendMeta(map[string]any{
		"has_damage": capClient.HasDamage(),
		"has_xfixes": capClient.hasXFixes,
	})

	sendCursor := func(force bool) {
		pngBytes, xhot, yhot, cErr := capClient.FetchCursorPNG(force)
		if cErr != nil || len(pngBytes) == 0 {
			return
		}
		pkt := make([]byte, 5+len(pngBytes))
		pkt[0] = 0x02
		binary.LittleEndian.PutUint16(pkt[1:3], xhot)
		binary.LittleEndian.PutUint16(pkt[3:5], yhot)
		copy(pkt[5:], pngBytes)
		_ = ws.SendBinary(pkt)
	}

	enc := &turboFrameEncoder{}

	// Immediately grab and ship initial 100% lossless full frame + native cursor,
	// then clear the initial full-screen XDamage region so delta notifications re-arm cleanly.
	if fullPix, gErr := capClient.GrabRect(0, 0, capW, capH); gErr == nil {
		capClient.ResetDamage()
		frameSeq++
		pkt, _, _ := enc.EncodeDiff(fullPix, capW, capH, true, 0, 0, capW, capH, true, true, frameSeq, uint64(time.Now().UnixMilli()))
		if len(pkt) > 0 {
			atomic.AddUint64(&sess.framesSent, 1)
			if ws.SendBinary(pkt) != nil {
				return
			}
		}
	}
	sendCursor(true)

	// Hybrid Event-Driven + Compositor-Safe Tile-Diff Pacing Loop:
	//   1. XDamage events wake immediately (up to ~70fps) and grab ONLY the tile-aligned dirty rect.
	//   2. User input (click, wheel, key, hover) triggers an immediate 18ms post-input grab + 1.5s 30fps
	//      active-interaction window so composited WMs (XFCE4 xfwm4 / Mutter / GLX / XComposite Overlay Window)
	//      that draw outside rootWindow XDamage still refresh instantaneously on every click!
	//   3. A lightweight 100ms (10fps) background diff check catches autonomous animations/logs on composited
	//      desktops (takes <1ms CPU and sends 0 bytes over WebSocket when 0 pixels changed).
	const minFrameInterval = 14 * time.Millisecond // ~70fps ceiling on LAN
	var (
		lastSendAt    = time.Now()
		lastFullScan  = time.Now()
		lastMotionAt  = time.Now()
		scanTk        = time.NewTicker(33 * time.Millisecond)
		refineTimer   = time.NewTimer(time.Hour)
		refineArmed   = false
		pendingDirty  = false
		pendingX      int
		pendingY      int
		pendingX1     int
		pendingY1     int
		pendingFull   = false
	)
	defer scanTk.Stop()
	if !refineTimer.Stop() {
		select {
		case <-refineTimer.C:
		default:
		}
	}
	defer refineTimer.Stop()

	paceTimer := time.NewTimer(time.Hour)
	if !paceTimer.Stop() {
		select {
		case <-paceTimer.C:
		default:
		}
	}
	defer paceTimer.Stop()
	paceArmed := false

	mergeDirty := func(x, y, w, h int) {
		if w <= 0 || h <= 0 {
			return
		}
		if !pendingDirty {
			pendingX, pendingY, pendingX1, pendingY1 = x, y, x+w, y+h
			pendingDirty = true
		} else {
			if x < pendingX {
				pendingX = x
			}
			if y < pendingY {
				pendingY = y
			}
			if x+w > pendingX1 {
				pendingX1 = x + w
			}
			if y+h > pendingY1 {
				pendingY1 = y + h
			}
		}
	}

	var armPaceDelay func(d time.Duration)

	flushFrame := func(forceLossless bool) bool {
		if capClient.CursorDirty() {
			sendCursor(false)
		}
		// Always drain fresh XDamage rects first so nothing stays un-subtracted in X11
		if dx, dy, dw, dh, ok := capClient.ConsumeDirty(); ok {
			mergeDirty(dx, dy, dw, dh)
		}

		// Respect 3-frame in-flight credit window so slow links never queue up stale frames;
		// re-arm paceTimer so pendingDirty is guaranteed to flush once Ack or 120ms arrives.
		inFlight := int(frameSeq - ackedSeq.Load())
		if !forceLossless && inFlight >= 3 && time.Since(lastSendAt) < 120*time.Millisecond {
			if pendingDirty || pendingFull {
				armPaceDelay(20 * time.Millisecond)
			}
			return true
		}

		var rx, ry, rw, rh int
		forceFull := pendingFull
		if forceFull {
			rx, ry, rw, rh = 0, 0, capW, capH
			pendingFull = false
			pendingDirty = false
		} else if forceLossless && !pendingDirty {
			if !enc.HasPendingRefinement() {
				return true
			}
			rx, ry, rw, rh = 0, 0, capW, capH
		} else if pendingDirty {
			rx, ry, rw, rh = pendingX, pendingY, pendingX1-pendingX, pendingY1-pendingY
			pendingDirty = false
		} else {
			return true
		}

		pix, gErr := capClient.GrabRect(rx, ry, rw, rh)
		if gErr != nil {
			return false
		}
		if rx == 0 && ry == 0 && rw == capW && rh == capH {
			lastFullScan = time.Now()
		}
		nextSeq := frameSeq + 1
		pkt, changed, hadLossy := enc.EncodeDiff(pix, capW, capH, true, rx, ry, rw, rh, forceFull, forceLossless, nextSeq, uint64(time.Now().UnixMilli()))
		if changed == 0 || len(pkt) == 0 {
			return true
		}
		frameSeq = nextSeq
		lastSendAt = time.Now()
		if hadLossy {
			lastMotionAt = lastSendAt
			if !refineArmed {
				refineTimer.Reset(150 * time.Millisecond)
				refineArmed = true
			}
		}
		atomic.AddUint64(&sess.framesSent, 1)
		return ws.SendBinary(pkt) == nil
	}

	armPaceDelay = func(d time.Duration) {
		if paceArmed {
			return
		}
		if d < time.Millisecond {
			d = time.Millisecond
		}
		paceTimer.Reset(d)
		paceArmed = true
	}

	armPace := func() {
		armPaceDelay(minFrameInterval - time.Since(lastSendAt))
	}

	for {
		select {
		case <-stopCh:
			return
		case <-capClient.WakeCh():
			if capClient.CursorDirty() {
				sendCursor(false)
			}
			if dx, dy, dw, dh, ok := capClient.ConsumeDirty(); ok {
				mergeDirty(dx, dy, dw, dh)
				if time.Since(lastSendAt) >= minFrameInterval {
					if !flushFrame(false) {
						return
					}
				} else {
					armPace()
				}
			}
		case <-paceTimer.C:
			paceArmed = false
			if !flushFrame(false) {
				return
			}
		case <-ackWakeCh:
			if pendingDirty || pendingFull {
				if !flushFrame(false) {
					return
				}
			}
		case <-refineTimer.C:
			refineArmed = false
			if time.Since(lastMotionAt) >= 130*time.Millisecond && enc.HasPendingRefinement() {
				if !flushFrame(true) {
					return
				}
			} else if enc.HasPendingRefinement() {
				refineTimer.Reset(120 * time.Millisecond)
				refineArmed = true
			}
		case <-inputWakeCh:
			// Give the clicked X11 app ~18ms to repaint its button/menu/window, then scan
			mergeDirty(0, 0, capW, capH)
			armPaceDelay(18 * time.Millisecond)
		case <-forceKeyCh:
			pendingFull = true
			if !flushFrame(true) {
				return
			}
			sendCursor(true)
		case <-scanTk.C:
			if capClient.CursorDirty() {
				sendCursor(false)
			}
			now := time.Now()
			inNano := lastInputNano.Load()
			activeInput := inNano > 0 && now.Sub(time.Unix(0, inNano)) <= 1500*time.Millisecond
			needFullPoll := !capClient.HasDamage() || activeInput || now.Sub(lastFullScan) >= 100*time.Millisecond
			if needFullPoll {
				mergeDirty(0, 0, capW, capH)
				if !flushFrame(false) {
					return
				}
			} else if pendingDirty || pendingFull {
				if !flushFrame(false) {
					return
				}
			}
		}
	}
}

// ResizeHostDesktop switches the headless Ubuntu Xvfb desktop to an exact target resolution
// (e.g. 1920x1080 or 2560x1440) with matching DPI so the browser renders 1:1 razor-sharp pixels.
func (s *HostDesktopSession) ResizeHostDesktop(width, height int) (SessionStatus, error) {
	w := maxInt(800, minInt(3840, (width/2)*2))
	h := maxInt(600, minInt(2160, (height/2)*2))

	s.mu.Lock()
	mode := s.mode
	stateDir := s.stateDir
	realHome := s.realHome
	wasRunning := s.running
	s.mu.Unlock()

	if runtime.GOOS != "linux" || mode == "native_xorg" {
		s.mu.Lock()
		s.width = w
		s.height = h
		s.mu.Unlock()
		return s.Status(), nil
	}

	if wasRunning {
		s.stopCaptureOnly()
	}
	StopPersistentHeadlessDesktop(stateDir)

	disp, xauth, deName, cw, ch, deNote := ensureHeadlessUbuntuDesktop(stateDir, realHome, w, h)
	s.mu.Lock()
	s.width = cw
	s.height = ch
	s.captureWidth = cw
	s.captureHeight = ch
	if disp != "" {
		s.mode = "headless_x11"
		s.desktopEnv = deName
		s.display = disp
		s.xauthPath = xauth
		s.desktopReady = true
		s.captureNote = joinNotes(s.engine.cjkFontNote, deNote)
	}
	s.mu.Unlock()

	if wasRunning {
		_ = s.EnsureStarted()
	}
	return s.Status(), nil
}

func computeDesktopDPI(w, h int) int {
	if w >= 2400 || h >= 1350 {
		return 128 // Crisp HiDPI scaling on 2K/1440p so desktop text is sharp and comfortably readable
	}
	return 96
}

func renderSyntheticDesktop(pix []byte, w, h, tick int) {
	// Crisp dark slate background with a moving blue accent block for synthetic QOI tile testing
	bgR, bgG, bgB := byte(20), byte(24), byte(34)
	for i := 0; i < w*h; i++ {
		o := i * 4
		pix[o] = bgR
		pix[o+1] = bgG
		pix[o+2] = bgB
		pix[o+3] = 255
	}
	bx := int(math.Mod(float64(tick*24), float64(maxInt(1, w-160))))
	by := 120 + (tick%5)*20
	for y := by; y < minInt(h, by+96); y++ {
		for x := bx; x < minInt(w, bx+160); x++ {
			o := (y*w + x) * 4
			pix[o] = 59
			pix[o+1] = 130
			pix[o+2] = 246
			pix[o+3] = 255
		}
	}
}
