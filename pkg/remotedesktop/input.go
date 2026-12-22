package remotedesktop

import (
	"context"
	"fmt"
	"math"
	"os/exec"
	"runtime"
	"strings"
	"time"
	"unicode"
)

// InputEvent is sent over the WebRTC "input" DataChannel by an authenticated operator session.
type InputEvent struct {
	Type   string  `json:"type"` // "mousemove" | "mousedown" | "mouseup" | "wheel" | "keydown" | "keyup" | "type"
	NormX  float64 `json:"nx,omitempty"`
	NormY  float64 `json:"ny,omitempty"`
	Button int     `json:"button,omitempty"` // 0=left, 1=middle, 2=right
	DeltaY float64 `json:"dy,omitempty"`
	Key    string  `json:"key,omitempty"`
	Text   string  `json:"text,omitempty"`
	Ctrl   bool    `json:"ctrl,omitempty"`
	Alt    bool    `json:"alt,omitempty"`
	Shift  bool    `json:"shift,omitempty"`
	Meta   bool    `json:"meta,omitempty"`
}

// EnqueueInput schedules a remote input event asynchronously without blocking Pion's SCTP callback.
// High-rate `mousemove` events coalesce into a single latest-position slot.
func (s *HostDesktopSession) EnqueueInput(ev InputEvent) {
	if ev.Type == "mousemove" {
		s.inputMu.Lock()
		cp := ev
		s.pendingMove = &cp
		s.inputMu.Unlock()
		select {
		case s.inputWakeCh <- struct{}{}:
		default:
		}
		return
	}
	if ev.Type == "keydown" || ev.Type == "keyup" || ev.Type == "type" {
		select {
		case s.keyQueue <- ev:
		default:
		}
		return
	}
	select {
	case s.inputQueue <- ev:
		select {
		case s.inputWakeCh <- struct{}{}:
		default:
		}
	default:
	}
}

func (s *HostDesktopSession) keyWorkerLoop() {
	var x11Client *x11TestClient
	var x11Disp string
	closeX11 := func() {
		if x11Client != nil {
			x11Client.Close()
			x11Client = nil
		}
		x11Disp = ""
	}
	defer closeX11()

	getX11Client := func(disp, xauth string) *x11TestClient {
		if x11Client != nil && x11Disp == disp {
			return x11Client
		}
		closeX11()
		cl, err := dialX11TestClient(disp, xauth)
		if err != nil {
			return nil
		}
		x11Client = cl
		x11Disp = disp
		return x11Client
	}

	for {
		select {
		case <-s.inputStopCh:
			return
		case ev := <-s.keyQueue:
			s.processInputEvent(ev, getX11Client, closeX11)
		}
	}
}

func (s *HostDesktopSession) inputWorkerLoop() {
	var x11Client *x11TestClient
	var x11Disp string

	closeX11 := func() {
		if x11Client != nil {
			x11Client.Close()
			x11Client = nil
		}
		x11Disp = ""
	}
	defer closeX11()

	getX11Client := func(disp, xauth string) *x11TestClient {
		if x11Client != nil && x11Disp == disp {
			return x11Client
		}
		closeX11()
		cl, err := dialX11TestClient(disp, xauth)
		if err != nil {
			return nil
		}
		x11Client = cl
		x11Disp = disp
		return x11Client
	}

	for {
		select {
		case <-s.inputStopCh:
			return
		case <-s.inputWakeCh:
			for {
				s.inputMu.Lock()
				mv := s.pendingMove
				s.pendingMove = nil
				s.inputMu.Unlock()
				if mv != nil {
					s.processInputEvent(*mv, getX11Client, closeX11)
				}

				select {
				case ev := <-s.inputQueue:
					s.processInputEvent(ev, getX11Client, closeX11)
				default:
					goto drained
				}
			}
		drained:
		}
	}
}

func (s *HostDesktopSession) processInputEvent(
	ev InputEvent,
	getX11 func(disp, xauth string) *x11TestClient,
	resetX11 func(),
) {
	s.mu.Lock()
	mode := s.mode
	disp := s.display
	xauth := s.xauthPath
	streamW, streamH := s.width, s.height
	capW, capH := s.captureWidth, s.captureHeight
	sel := s.selectedScreen
	screens := append([]ScreenOption(nil), s.screens...)
	s.mu.Unlock()

	nx := clamp01(ev.NormX)
	ny := clamp01(ev.NormY)

	if runtime.GOOS == "linux" && (mode == "native_xorg" || mode == "headless_x11") && disp != "" {
		px, py := mapScaledCoords(nx, ny, streamW, streamH, capW, capH)
		s.dispatchLinuxX11(disp, xauth, ev, px, py, getX11, resetX11)
		return
	}
	if runtime.GOOS == "darwin" && mode == "macos_screen" {
		gx, gy := mapMacGlobalCoords(nx, ny, streamW, streamH, sel, screens)
		s.dispatchMacOS(ev, gx, gy)
	}
}

func mapScaledCoords(nx, ny float64, streamW, streamH, targetW, targetH int) (int, int) {
	if targetW <= 0 || targetH <= 0 {
		return int(nx * float64(maxInt(1, streamW-1))), int(ny * float64(maxInt(1, streamH-1)))
	}
	if streamW == targetW && streamH == targetH {
		return int(nx * float64(maxInt(1, targetW-1))), int(ny * float64(maxInt(1, targetH-1)))
	}
	scale := math.Min(float64(streamW)/float64(targetW), float64(streamH)/float64(targetH))
	drawnW := float64(targetW) * scale
	drawnH := float64(targetH) * scale
	padX := (float64(streamW) - drawnW) / 2.0
	padY := (float64(streamH) - drawnH) / 2.0

	relX := clamp01((nx*float64(streamW) - padX) / math.Max(1, drawnW))
	relY := clamp01((ny*float64(streamH) - padY) / math.Max(1, drawnH))
	return int(relX * float64(maxInt(1, targetW-1))), int(relY * float64(maxInt(1, targetH-1)))
}

func mapMacGlobalCoords(nx, ny float64, vidW, vidH, sel int, screens []ScreenOption) (int, int) {
	if sel >= 0 && sel < len(screens) && screens[sel].WidthPts > 0 && screens[sel].HeightPts > 0 {
		sc := screens[sel]
		px, py := mapScaledCoords(nx, ny, vidW, vidH, sc.WidthPts, sc.HeightPts)
		return sc.OriginX + px, sc.OriginY + py
	}
	return int(nx * float64(maxInt(1, vidW-1))), int(ny * float64(maxInt(1, vidH-1)))
}

func (s *HostDesktopSession) dispatchLinuxX11(
	disp, xauth string,
	ev InputEvent,
	x, y int,
	getX11 func(disp, xauth string) *x11TestClient,
	resetX11 func(),
) {
	btn := byte(1)
	if ev.Button == 1 {
		btn = 2
	} else if ev.Button == 2 {
		btn = 3
	}

	// Fast path: direct native X11 XTEST wire protocol (~20 microseconds, zero stdio buffering)
	switch ev.Type {
	case "mousemove":
		if cl := getX11(disp, xauth); cl != nil {
			if cl.FakeMotion(x, y) == nil {
				return
			}
			resetX11()
		}
		s.runXdotoolOnce(disp, xauth, "mousemove", fmt.Sprintf("%d", x), fmt.Sprintf("%d", y))
		return

	case "mousedown":
		if cl := getX11(disp, xauth); cl != nil {
			if cl.FakeMotion(x, y) == nil && cl.FakeButton(btn, true) == nil {
				return
			}
			resetX11()
		}
		s.runXdotoolOnce(disp, xauth, "mousemove", fmt.Sprintf("%d", x), fmt.Sprintf("%d", y), "mousedown", fmt.Sprintf("%d", btn))
		return

	case "mouseup":
		if cl := getX11(disp, xauth); cl != nil {
			if cl.FakeMotion(x, y) == nil && cl.FakeButton(btn, false) == nil {
				return
			}
			resetX11()
		}
		s.runXdotoolOnce(disp, xauth, "mousemove", fmt.Sprintf("%d", x), fmt.Sprintf("%d", y), "mouseup", fmt.Sprintf("%d", btn))
		return

	case "wheel":
		wheelBtn := byte(5)
		if ev.DeltaY < 0 {
			wheelBtn = 4
		}
		ticks := int(math.Min(6, math.Max(1, math.Round(math.Abs(ev.DeltaY)/40.0))))
		if cl := getX11(disp, xauth); cl != nil {
			if cl.FakeMotion(x, y) == nil {
				ok := true
				for i := 0; i < ticks; i++ {
					if cl.FakeButton(wheelBtn, true) != nil || cl.FakeButton(wheelBtn, false) != nil {
						ok = false
						break
					}
				}
				if ok {
					return
				}
			}
			resetX11()
		}
		s.runXdotoolOnce(disp, xauth, "mousemove", fmt.Sprintf("%d", x), fmt.Sprintf("%d", y), "click", "--repeat", fmt.Sprintf("%d", ticks), fmt.Sprintf("%d", wheelBtn))
		return

	case "keydown":
		if cl := getX11(disp, xauth); cl != nil {
			if handled, err := cl.FakeKeyCombo(ev); handled {
				if err != nil {
					resetX11()
				}
				return
			}
		}
		if combo := formatX11KeyCombo(ev); combo != "" {
			s.runXdotoolOnce(disp, xauth, "key", "--clearmodifiers", combo)
		}
		return

	case "type":
		clean := sanitizeTypedText(ev.Text, 1024)
		if clean != "" {
			if cl := getX11(disp, xauth); cl != nil {
				if handled, err := cl.FakeTypeASCII(clean); handled {
					if err != nil {
						resetX11()
					}
					return
				}
			}
			s.runXdotoolOnce(disp, xauth, "type", "--clearmodifiers", "--delay", "2", "--", clean)
		}
		return
	}
}

func (s *HostDesktopSession) runXdotoolOnce(disp, xauth string, args ...string) {
	xdoBin, err := exec.LookPath("xdotool")
	if err != nil {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 1800*time.Millisecond)
	defer cancel()
	cmd := exec.CommandContext(ctx, xdoBin, args...)
	cmd.Env = buildRealUbuntuEnv(s.realHome, disp, xauth)
	_ = cmd.Run()
}

func (s *HostDesktopSession) dispatchMacOS(ev InputEvent, gx, gy int) {
	switch ev.Type {
	case "mousemove":
		if cliclick, err := exec.LookPath("cliclick"); err == nil {
			ctx, cancel := context.WithTimeout(context.Background(), 400*time.Millisecond)
			_ = exec.CommandContext(ctx, cliclick, fmt.Sprintf("m:%d,%d", gx, gy)).Run()
			cancel()
		}
	case "mousedown":
		if cliclick, err := exec.LookPath("cliclick"); err == nil {
			ctx, cancel := context.WithTimeout(context.Background(), 800*time.Millisecond)
			act := "c"
			if ev.Button == 2 {
				act = "rc"
			}
			_ = exec.CommandContext(ctx, cliclick, fmt.Sprintf("%s:%d,%d", act, gx, gy)).Run()
			cancel()
		}
	case "keydown":
		code, ok := mapMacKeyCode(ev.Key)
		if ok {
			ctx, cancel := context.WithTimeout(context.Background(), 900*time.Millisecond)
			_ = exec.CommandContext(ctx, "osascript", "-e", fmt.Sprintf(`tell application "System Events" to key code %d`, code)).Run()
			cancel()
			return
		}
		if (ev.Meta || ev.Ctrl) && len(ev.Key) == 1 && unicode.IsLetter(rune(ev.Key[0])) {
			ch := strings.ToLower(ev.Key)
			mod := "command down"
			if ev.Ctrl && !ev.Meta {
				mod = "control down"
			}
			ctx, cancel := context.WithTimeout(context.Background(), 900*time.Millisecond)
			_ = exec.CommandContext(ctx, "osascript",
				"-e", "on run argv",
				"-e", fmt.Sprintf(`tell application "System Events" to keystroke (item 1 of argv) using {%s}`, mod),
				"-e", "end run", "--", ch).Run()
			cancel()
		}
	case "type":
		clean := sanitizeTypedText(ev.Text, 1024)
		if clean == "" {
			return
		}
		ctx, cancel := context.WithTimeout(context.Background(), 2500*time.Millisecond)
		defer cancel()
		_ = exec.CommandContext(ctx, "osascript",
			"-e", "on run argv",
			"-e", `tell application "System Events" to keystroke (item 1 of argv)`,
			"-e", "end run", "--", clean).Run()
	}
}

func sanitizeTypedText(s string, maxRunes int) string {
	var b strings.Builder
	count := 0
	for _, r := range s {
		if count >= maxRunes {
			break
		}
		if r == '\n' || r == '\t' || !unicode.IsControl(r) {
			b.WriteRune(r)
			count++
		}
	}
	return b.String()
}

func formatX11KeyCombo(ev InputEvent) string {
	base := mapX11Key(ev.Key)
	if base == "" {
		return ""
	}
	var parts []string
	if ev.Ctrl {
		parts = append(parts, "ctrl")
	}
	if ev.Alt {
		parts = append(parts, "alt")
	}
	if ev.Meta {
		parts = append(parts, "super")
	}
	if ev.Shift && len(base) > 1 {
		parts = append(parts, "shift")
	}
	parts = append(parts, base)
	return strings.Join(parts, "+")
}

func mapX11Key(jsKey string) string {
	switch jsKey {
	case "Enter":
		return "Return"
	case "Backspace":
		return "BackSpace"
	case "Tab":
		return "Tab"
	case "Escape":
		return "Escape"
	case "ArrowUp":
		return "Up"
	case "ArrowDown":
		return "Down"
	case "ArrowLeft":
		return "Left"
	case "ArrowRight":
		return "Right"
	case "Delete":
		return "Delete"
	case "Insert":
		return "Insert"
	case "Home":
		return "Home"
	case "End":
		return "End"
	case "PageUp":
		return "Page_Up"
	case "PageDown":
		return "Page_Down"
	case "F1", "F2", "F3", "F4", "F5", "F6", "F7", "F8", "F9", "F10", "F11", "F12":
		return jsKey
	case " ":
		return "space"
	}
	runes := []rune(jsKey)
	if len(runes) == 1 {
		r := runes[0]
		if (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') {
			return string(r)
		}
		switch r {
		case '-':
			return "minus"
		case '=':
			return "equal"
		case '[':
			return "bracketleft"
		case ']':
			return "bracketright"
		case ';':
			return "semicolon"
		case '\'':
			return "apostrophe"
		case ',':
			return "comma"
		case '.':
			return "period"
		case '/':
			return "slash"
		case '\\':
			return "backslash"
		case '`':
			return "grave"
		}
	}
	return ""
}

func mapMacKeyCode(jsKey string) (int, bool) {
	switch jsKey {
	case "Enter":
		return 36, true
	case "Tab":
		return 48, true
	case " ":
		return 49, true
	case "Backspace":
		return 51, true
	case "Escape":
		return 53, true
	case "Delete":
		return 117, true
	case "ArrowLeft":
		return 123, true
	case "ArrowRight":
		return 124, true
	case "ArrowDown":
		return 125, true
	case "ArrowUp":
		return 126, true
	}
	return 0, false
}

func clamp01(v float64) float64 {
	if v < 0 {
		return 0
	}
	if v > 1 {
		return 1
	}
	return v
}
