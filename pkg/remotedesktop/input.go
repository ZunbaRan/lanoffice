package remotedesktop

import (
	"context"
	"fmt"
	"io"
	"math"
	"os/exec"
	"runtime"
	"strings"
	"time"
	"unicode"
)

// InputEvent is sent over the WebRTC "input" DataChannel when the user activates Take Over.
type InputEvent struct {
	Type    string  `json:"type"` // "takeover" | "mousemove" | "mousedown" | "mouseup" | "wheel" | "keydown" | "keyup" | "type"
	Enabled bool    `json:"enabled,omitempty"`
	NormX   float64 `json:"nx,omitempty"` // normalized 0..1 within video frame
	NormY   float64 `json:"ny,omitempty"`
	Button  int     `json:"button,omitempty"` // 0=left, 1=middle, 2=right
	DeltaY  float64 `json:"dy,omitempty"`
	Key     string  `json:"key,omitempty"`
	Text    string  `json:"text,omitempty"`
	Ctrl    bool    `json:"ctrl,omitempty"`
	Alt     bool    `json:"alt,omitempty"`
	Shift   bool    `json:"shift,omitempty"`
	Meta    bool    `json:"meta,omitempty"`
}

// EnqueueInput schedules a remote input event asynchronously without ever blocking Pion's SCTP callback.
// High-rate `mousemove` events coalesce into a single latest-position slot.
func (s *OwnerDesktopSession) EnqueueInput(ev InputEvent) {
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
	select {
	case s.inputQueue <- ev:
		select {
		case s.inputWakeCh <- struct{}{}:
		default:
		}
	default:
	}
}

func (s *OwnerDesktopSession) inputWorkerLoop() {
	var xdoStdin io.WriteCloser
	var xdoCmd *exec.Cmd
	var xdoDisp string

	closeXdo := func() {
		if xdoStdin != nil {
			_ = xdoStdin.Close()
			xdoStdin = nil
		}
		if xdoCmd != nil && xdoCmd.Process != nil {
			_ = xdoCmd.Process.Kill()
			_, _ = xdoCmd.Process.Wait()
			xdoCmd = nil
		}
		xdoDisp = ""
	}
	defer closeXdo()

	ensureXdoPipe := func(disp, xauth string) io.WriteCloser {
		if xdoStdin != nil && xdoDisp == disp {
			return xdoStdin
		}
		closeXdo()
		xdoBin, err := exec.LookPath("xdotool")
		if err != nil {
			return nil
		}
		cmd := exec.Command(xdoBin, "-")
		cmd.Env = s.cleanX11Env(disp, xauth)
		stdin, err := cmd.StdinPipe()
		if err != nil {
			return nil
		}
		if err := cmd.Start(); err != nil {
			_ = stdin.Close()
			return nil
		}
		xdoCmd = cmd
		xdoStdin = stdin
		xdoDisp = disp
		return xdoStdin
	}

	writeXdoLine := func(disp, xauth, line string) bool {
		pipe := ensureXdoPipe(disp, xauth)
		if pipe == nil {
			return false
		}
		if _, err := io.WriteString(pipe, line+"\n"); err != nil {
			closeXdo()
			return false
		}
		return true
	}

	for {
		select {
		case <-s.inputStopCh:
			return
		case <-s.inputWakeCh:
			for {
				// 1. Drain latest coalesced mousemove first
				s.inputMu.Lock()
				mv := s.pendingMove
				s.pendingMove = nil
				s.inputMu.Unlock()
				if mv != nil {
					s.processInputEvent(*mv, writeXdoLine)
				}

				// 2. Drain one discrete click/key/type event in FIFO order
				select {
				case ev := <-s.inputQueue:
					s.processInputEvent(ev, writeXdoLine)
				default:
					goto drained
				}
			}
		drained:
		}
	}
}

func (s *OwnerDesktopSession) processInputEvent(ev InputEvent, writeXdoLine func(disp, xauth, line string) bool) {
	s.mu.Lock()
	mode := s.mode
	disp := s.display
	xauth := s.xauthPath
	w, h := s.width, s.height
	isPrimary := s.isPrimaryOwner
	sel := s.selectedScreen
	screens := append([]ScreenOption(nil), s.screens...)
	s.mu.Unlock()

	nx := clamp01(ev.NormX)
	ny := clamp01(ev.NormY)

	if runtime.GOOS == "linux" && mode == "xvfb" && disp != "" {
		px := int(nx * float64(maxInt(1, w-1)))
		py := int(ny * float64(maxInt(1, h-1)))
		s.dispatchLinuxX11(disp, xauth, ev, px, py, writeXdoLine)
		return
	}
	if runtime.GOOS == "darwin" && mode == "macos_screen" && isPrimary {
		gx, gy := mapMacGlobalCoords(nx, ny, w, h, sel, screens)
		s.dispatchMacOS(ev, gx, gy)
	}
}

// mapMacGlobalCoords maps normalized video coordinates (within the letterboxed 1280x720 frame)
// onto the selected macOS display's real CoreGraphics global point rectangle.
func mapMacGlobalCoords(nx, ny float64, vidW, vidH, sel int, screens []ScreenOption) (int, int) {
	if sel >= 0 && sel < len(screens) && screens[sel].WidthPts > 0 && screens[sel].HeightPts > 0 {
		sc := screens[sel]
		// Account for force_original_aspect_ratio=decrease + centered pad in buildFFmpegArgs
		scale := math.Min(float64(vidW)/float64(sc.WidthPts), float64(vidH)/float64(sc.HeightPts))
		drawnW := float64(sc.WidthPts) * scale
		drawnH := float64(sc.HeightPts) * scale
		padX := (float64(vidW) - drawnW) / 2.0
		padY := (float64(vidH) - drawnH) / 2.0

		relX := clamp01((nx*float64(vidW) - padX) / math.Max(1, drawnW))
		relY := clamp01((ny*float64(vidH) - padY) / math.Max(1, drawnH))
		return sc.OriginX + int(relX*float64(sc.WidthPts-1)), sc.OriginY + int(relY*float64(sc.HeightPts-1))
	}
	return int(nx * float64(maxInt(1, vidW-1))), int(ny * float64(maxInt(1, vidH-1)))
}

func (s *OwnerDesktopSession) dispatchLinuxX11(disp, xauth string, ev InputEvent, x, y int, writeXdoLine func(disp, xauth, line string) bool) {
	btn := "1"
	if ev.Button == 1 {
		btn = "2"
	} else if ev.Button == 2 {
		btn = "3"
	}

	switch ev.Type {
	case "mousemove":
		_ = writeXdoLine(disp, xauth, fmt.Sprintf("mousemove %d %d", x, y))
	case "mousedown":
		_ = writeXdoLine(disp, xauth, fmt.Sprintf("mousemove %d %d mousedown %s", x, y, btn))
	case "mouseup":
		_ = writeXdoLine(disp, xauth, fmt.Sprintf("mousemove %d %d mouseup %s", x, y, btn))
	case "wheel":
		wheelBtn := "5"
		if ev.DeltaY < 0 {
			wheelBtn = "4"
		}
		ticks := int(math.Min(6, math.Max(1, math.Round(math.Abs(ev.DeltaY)/40.0))))
		_ = writeXdoLine(disp, xauth, fmt.Sprintf("mousemove %d %d click --repeat %d --delay 8 %s", x, y, ticks, wheelBtn))
	case "keydown":
		if combo := formatX11KeyCombo(ev); combo != "" {
			_ = writeXdoLine(disp, xauth, fmt.Sprintf("key %s", combo))
		}
	case "type":
		clean := sanitizeTypedText(ev.Text, 512)
		if clean == "" {
			return
		}
		xdoBin, err := exec.LookPath("xdotool")
		if err != nil {
			return
		}
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		// CRITICAL: "--" prevents xdotool getopt from parsing user text starting with "--file=..."!
		cmd := exec.CommandContext(ctx, xdoBin, "type", "--clearmodifiers", "--delay", "4", "--", clean)
		cmd.Env = s.cleanX11Env(disp, xauth)
		_ = cmd.Run()
	}
}

func (s *OwnerDesktopSession) dispatchMacOS(ev InputEvent, gx, gy int) {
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
		clean := sanitizeTypedText(ev.Text, 512)
		if clean == "" {
			return
		}
		ctx, cancel := context.WithTimeout(context.Background(), 2500*time.Millisecond)
		defer cancel()
		// Pass text via argv (never string interpolation) to prevent any AppleScript injection.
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
	case "Home":
		return "Home"
	case "End":
		return "End"
	case "PageUp":
		return "Page_Up"
	case "PageDown":
		return "Page_Down"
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
