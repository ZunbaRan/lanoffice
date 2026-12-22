package remotedesktop

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"runtime"
	"strconv"
	"strings"
	"time"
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
}

// DispatchInput injects remote mouse/keyboard events into the Owner's isolated virtual desktop
// (Linux X11 `DISPLAY=:<n>` via `xdotool`, or macOS host via `cliclick` / `osascript` for primary owner).
func (s *OwnerDesktopSession) DispatchInput(ev InputEvent) {
	s.mu.Lock()
	mode := s.mode
	disp := s.display
	w, h := s.width, s.height
	isPrimary := s.isPrimaryOwner
	s.mu.Unlock()

	px := int(clamp01(ev.NormX) * float64(maxInt(1, w-1)))
	py := int(clamp01(ev.NormY) * float64(maxInt(1, h-1)))

	if runtime.GOOS == "linux" && mode == "xvfb" && disp != "" {
		s.dispatchLinuxX11(disp, ev, px, py)
		return
	}
	if runtime.GOOS == "darwin" && mode == "macos_screen" && isPrimary {
		s.dispatchMacOS(ev, px, py)
	}
}

func (s *OwnerDesktopSession) dispatchLinuxX11(disp string, ev InputEvent, x, y int) {
	xdo, err := exec.LookPath("xdotool")
	if err != nil {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 800*time.Millisecond)
	defer cancel()

	btn := "1"
	if ev.Button == 1 {
		btn = "2"
	} else if ev.Button == 2 {
		btn = "3"
	}

	var args []string
	switch ev.Type {
	case "mousemove":
		args = []string{"mousemove", strconv.Itoa(x), strconv.Itoa(y)}
	case "mousedown":
		args = []string{"mousemove", strconv.Itoa(x), strconv.Itoa(y), "mousedown", btn}
	case "mouseup":
		args = []string{"mousemove", strconv.Itoa(x), strconv.Itoa(y), "mouseup", btn}
	case "wheel":
		wheelBtn := "5"
		if ev.DeltaY < 0 {
			wheelBtn = "4"
		}
		args = []string{"mousemove", strconv.Itoa(x), strconv.Itoa(y), "click", wheelBtn}
	case "type":
		if ev.Text != "" {
			args = []string{"type", "--clearmodifiers", "--delay", "5", ev.Text}
		}
	case "keydown":
		if k := mapX11Key(ev.Key); k != "" {
			args = []string{"key", "--clearmodifiers", k}
		}
	}
	if len(args) == 0 {
		return
	}
	cmd := exec.CommandContext(ctx, xdo, args...)
	cmd.Env = append(os.Environ(), "DISPLAY="+disp, "HOME="+s.homeDir)
	_ = cmd.Run()
}

func (s *OwnerDesktopSession) dispatchMacOS(ev InputEvent, x, y int) {
	if cliclick, err := exec.LookPath("cliclick"); err == nil {
		ctx, cancel := context.WithTimeout(context.Background(), 800*time.Millisecond)
		defer cancel()
		switch ev.Type {
		case "mousedown":
			act := "c"
			if ev.Button == 2 {
				act = "rc"
			}
			_ = exec.CommandContext(ctx, cliclick, fmt.Sprintf("%s:%d,%d", act, x, y)).Run()
		case "type":
			if ev.Text != "" {
				_ = exec.CommandContext(ctx, cliclick, "t:"+ev.Text).Run()
			}
		}
		return
	}
	if ev.Type == "type" && ev.Text != "" {
		ctx, cancel := context.WithTimeout(context.Background(), 1200*time.Millisecond)
		defer cancel()
		escaped := strings.ReplaceAll(strings.ReplaceAll(ev.Text, `\`, `\\`), `"`, `\"`)
		_ = exec.CommandContext(ctx, "osascript", "-e", fmt.Sprintf(`tell application "System Events" to keystroke "%s"`, escaped)).Run()
	}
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
	case " ":
		return "space"
	}
	if len(jsKey) == 1 {
		return jsKey
	}
	return ""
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
