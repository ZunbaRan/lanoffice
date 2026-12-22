package remotedesktop

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"
)

type headlessDesktopRecord struct {
	PID        int    `json:"pid"`
	WMPID      int    `json:"wm_pid,omitempty"`
	Display    string `json:"display"`
	XAuthority string `json:"xauthority"`
	Width      int    `json:"width"`
	Height     int    `json:"height"`
	DesktopEnv string `json:"desktop_env"`
}

func headlessRecordPath(stateDir string) string {
	return filepath.Join(stateDir, "rdp-headless.json")
}

func loadHeadlessRecord(stateDir string) (headlessDesktopRecord, bool) {
	b, err := os.ReadFile(headlessRecordPath(stateDir))
	if err != nil {
		return headlessDesktopRecord{}, false
	}
	var rec headlessDesktopRecord
	if json.Unmarshal(b, &rec) != nil || rec.PID <= 1 || rec.Display == "" {
		return headlessDesktopRecord{}, false
	}
	return rec, true
}

func saveHeadlessRecord(stateDir string, rec headlessDesktopRecord) {
	raw, err := json.MarshalIndent(rec, "", "  ")
	if err != nil {
		return
	}
	_ = os.MkdirAll(stateDir, 0o700)
	_ = os.WriteFile(headlessRecordPath(stateDir), raw, 0o600)
}

func isProcessAlive(pid int) bool {
	if pid <= 1 {
		return false
	}
	return syscall.Kill(pid, 0) == nil
}

// StopPersistentHeadlessDesktop terminates the persistent headless Xvfb Ubuntu desktop session
// when the operator explicitly passes `remote-desktop stop --kill-desktop`.
func StopPersistentHeadlessDesktop(stateDir string) bool {
	rec, ok := loadHeadlessRecord(stateDir)
	if !ok {
		return false
	}
	stopped := false
	if rec.WMPID > 1 && isProcessAlive(rec.WMPID) {
		_ = syscall.Kill(-rec.WMPID, syscall.SIGTERM)
		_ = syscall.Kill(rec.WMPID, syscall.SIGTERM)
		stopped = true
	}
	if rec.PID > 1 && isProcessAlive(rec.PID) {
		_ = syscall.Kill(rec.PID, syscall.SIGTERM)
		stopped = true
	}
	_ = os.Remove(headlessRecordPath(stateDir))
	return stopped
}

// buildRealUbuntuEnv prepares a clean X11 environment running as the real host user with their real $HOME.
func buildRealUbuntuEnv(realHome, disp, xauth string) []string {
	pathVal := os.Getenv("PATH")
	extraPaths := []string{
		filepath.Join(realHome, ".local", "bin"),
		"/usr/local/sbin", "/usr/local/bin", "/usr/sbin", "/usr/bin", "/sbin", "/bin", "/snap/bin",
	}
	for _, ep := range extraPaths {
		if !strings.Contains(":"+pathVal+":", ":"+ep+":") {
			if pathVal == "" {
				pathVal = ep
			} else {
				pathVal = pathVal + ":" + ep
			}
		}
	}

	userVal := strings.TrimSpace(os.Getenv("USER"))
	if userVal == "" {
		userVal = filepath.Base(realHome)
	}
	shellVal := strings.TrimSpace(os.Getenv("SHELL"))
	if shellVal == "" {
		shellVal = "/bin/bash"
	}
	langVal := strings.TrimSpace(os.Getenv("LANG"))
	if langVal == "" || !strings.Contains(strings.ToUpper(langVal), "UTF") {
		langVal = "en_US.UTF-8"
	}

	env := []string{
		"PATH=" + pathVal,
		"HOME=" + realHome,
		"USER=" + userVal,
		"LOGNAME=" + userVal,
		"SHELL=" + shellVal,
		"LANG=" + langVal,
		"LC_CTYPE=" + langVal,
		"GDK_BACKEND=x11",
		"QT_QPA_PLATFORM=xcb",
		"XDG_SESSION_TYPE=x11",
	}
	runtimeDir := fmt.Sprintf("/run/user/%d", os.Getuid())
	if st, err := os.Stat(runtimeDir); err == nil && st.IsDir() {
		env = append(env, "XDG_RUNTIME_DIR="+runtimeDir)
	}
	if disp != "" {
		env = append(env, "DISPLAY="+disp)
	}
	if xauth != "" {
		env = append(env, "XAUTHORITY="+xauth)
	}
	return env
}

// discoverNativeXorgDisplay checks whether the Ubuntu machine already has a live physical/native Xorg
// session (:0..:9, skipping Xwayland and virtual Xvfb servers) accessible to the current OS user.
func discoverNativeXorgDisplay(stateDir, realHome string) (disp, xauth string, rootW, rootH int, ok bool) {
	var skipDisp string
	if rec, exists := loadHeadlessRecord(stateDir); exists {
		skipDisp = rec.Display
	}

	uid := os.Getuid()
	userVal := strings.TrimSpace(os.Getenv("USER"))

	for n := 0; n <= 9; n++ {
		candDisp := fmt.Sprintf(":%d", n)
		if candDisp == skipDisp {
			continue
		}
		sockPath := fmt.Sprintf("/tmp/.X11-unix/X%d", n)
		if _, err := os.Stat(sockPath); err != nil {
			continue
		}

		// Inspect /tmp/.X<n>-lock -> /proc/<pid>/comm so we NEVER attach to Xwayland (which grabs black in x11grab)
		lockPath := fmt.Sprintf("/tmp/.X%d-lock", n)
		if lockBytes, err := os.ReadFile(lockPath); err == nil {
			if pid, pErr := strconv.Atoi(strings.TrimSpace(string(lockBytes))); pErr == nil && pid > 1 {
				if commBytes, cErr := os.ReadFile(fmt.Sprintf("/proc/%d/comm", pid)); cErr == nil {
					comm := strings.ToLower(strings.TrimSpace(string(commBytes)))
					if strings.Contains(comm, "xwayland") || strings.Contains(comm, "xvfb") || strings.Contains(comm, "xephyr") || strings.Contains(comm, "xvnc") {
						continue
					}
				}
			}
		}

		var authCandidates []string
		seenAuth := map[string]bool{}
		addAuth := func(p string) {
			p = strings.TrimSpace(p)
			if p == "" || seenAuth[p] {
				return
			}
			if st, err := os.Stat(p); err == nil && !st.IsDir() {
				seenAuth[p] = true
				authCandidates = append(authCandidates, p)
			}
		}

		addAuth(os.Getenv("XAUTHORITY"))
		addAuth(filepath.Join(realHome, ".Xauthority"))
		addAuth(fmt.Sprintf("/run/user/%d/gdm/Xauthority", uid))
		if matches, err := filepath.Glob(fmt.Sprintf("/run/user/%d/xauth_*", uid)); err == nil {
			for _, m := range matches {
				addAuth(m)
			}
		}
		if userVal != "" {
			addAuth(fmt.Sprintf("/var/run/lightdm/%s/:%d", userVal, n))
		}
		// Final fallback: local socket auth without cookie (e.g. xhost +SI:localuser:<user>)
		authCandidates = append(authCandidates, "")

		for _, ca := range authCandidates {
			cl, err := dialX11TestClient(candDisp, ca)
			if err == nil {
				w, h := cl.rootWidth, cl.rootHeight
				cl.Close()
				if w < 320 || h < 240 {
					w, h = defaultStreamWidth, defaultStreamHeight
				}
				return candDisp, ca, w, h, true
			}
		}
	}
	return "", "", 0, 0, false
}

// ensureHeadlessUbuntuDesktop attaches to or boots a persistent real-$HOME Ubuntu X11 desktop (1920x1080x24)
// for headless Ubuntu servers without a physical monitor plugged in.
func ensureHeadlessUbuntuDesktop(stateDir, realHome string, width, height int) (disp, xauth, desktopEnv string, outW, outH int, note string) {
	if rec, exists := loadHeadlessRecord(stateDir); exists && isProcessAlive(rec.PID) {
		if cl, err := dialX11TestClient(rec.Display, rec.XAuthority); err == nil {
			w, h := cl.rootWidth, cl.rootHeight
			cl.Close()
			if w < 320 || h < 240 {
				w, h = rec.Width, rec.Height
			}
			if w < 320 || h < 240 {
				w, h = width, height
			}
			deName := rec.DesktopEnv
			if rec.WMPID <= 1 || !isProcessAlive(rec.WMPID) {
				wmPID, launchedDE, deNote := launchUbuntuDesktopSession(stateDir, realHome, rec.Display, rec.XAuthority)
				rec.WMPID = wmPID
				rec.DesktopEnv = launchedDE
				deName = launchedDE
				note = deNote
				saveHeadlessRecord(stateDir, rec)
			}
			return rec.Display, rec.XAuthority, deName, w, h, note
		}
	}

	xvfbBin, err := exec.LookPath("Xvfb")
	if err != nil {
		return "", "", "", width, height, "Xvfb is not installed on Linux host (install: sudo apt-get install -y xvfb xfce4 dbus-x11 xdotool ffmpeg fonts-noto-cjk)."
	}

	_ = os.MkdirAll(stateDir, 0o700)
	xauthPath := filepath.Join(stateDir, "rdp.Xauthority")
	cookie := make([]byte, 16)
	if _, err := rand.Read(cookie); err != nil {
		return "", "", "", width, height, "Failed to generate X11 auth cookie: " + err.Error()
	}
	if err := writeXAuthorityCookie(xauthPath, "", cookie); err != nil {
		return "", "", "", width, height, "Failed to write rdp.Xauthority: " + err.Error()
	}

	pr, pw, pErr := os.Pipe()
	if pErr != nil {
		return "", "", "", width, height, "Failed to allocate displayfd pipe: " + pErr.Error()
	}

	geom := fmt.Sprintf("%dx%dx24", width, height)
	xvfb := exec.Command(
		xvfbBin,
		"-displayfd", "3",
		"-screen", "0", geom,
		"-dpi", strconv.Itoa(computeDesktopDPI(width, height)),
		"+extension", "RANDR",
		"+extension", "DAMAGE",
		"+extension", "XFIXES",
		"+extension", "MIT-SHM",
		"-auth", xauthPath,
		"-nolisten", "tcp",
	)
	xvfb.Dir = realHome
	xvfb.Env = buildRealUbuntuEnv(realHome, "", xauthPath)
	xvfb.ExtraFiles = []*os.File{pw}
	xvfb.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	if lf, lErr := os.OpenFile(filepath.Join(stateDir, "rdp-xvfb.log"), os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600); lErr == nil {
		xvfb.Stdout = lf
		xvfb.Stderr = lf
		defer lf.Close()
	}

	if err := xvfb.Start(); err != nil {
		_ = pw.Close()
		_ = pr.Close()
		return "", "", "", width, height, "Failed to start Xvfb: " + err.Error()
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
		return "", "", "", width, height, "Xvfb did not report a display number via -displayfd."
	}

	go func(cmd *exec.Cmd) { _ = cmd.Wait() }(xvfb)

	_ = writeXAuthorityCookie(xauthPath, dispNumStr, cookie)
	allocatedDisp := ":" + dispNumStr
	env := buildRealUbuntuEnv(realHome, allocatedDisp, xauthPath)

	if xset, err := exec.LookPath("xsetroot"); err == nil {
		xCtx, xCancel := context.WithTimeout(context.Background(), 1500*time.Millisecond)
		setCmd := exec.CommandContext(xCtx, xset, "-display", allocatedDisp, "-solid", "#1E293B")
		setCmd.Env = env
		_ = setCmd.Run()
		xCancel()
	}

	wmPID, deName, deNote := launchUbuntuDesktopSession(stateDir, realHome, allocatedDisp, xauthPath)
	saveHeadlessRecord(stateDir, headlessDesktopRecord{
		PID:        xvfb.Process.Pid,
		WMPID:      wmPID,
		Display:    allocatedDisp,
		XAuthority: xauthPath,
		Width:      width,
		Height:     height,
		DesktopEnv: deName,
	})

	return allocatedDisp, xauthPath, deName, width, height, deNote
}

// launchUbuntuDesktopSession starts the fullest installed Ubuntu desktop environment (XFCE4 / MATE / LXQt /
// LXDE / GNOME Flashback) in the user's real $HOME, or falls back to Openbox with an auto-generated
// right-click launcher menu + panel + initial interactive terminal window.
func launchUbuntuDesktopSession(stateDir, realHome, disp, xauth string) (wmPID int, desktopEnv string, note string) {
	env := buildRealUbuntuEnv(realHome, disp, xauth)
	logFile, _ := os.OpenFile(filepath.Join(stateDir, "rdp-desktop.log"), os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
	startDetached := func(bin string, args ...string) int {
		var cmd *exec.Cmd
		if dbusBin, dErr := exec.LookPath("dbus-run-session"); dErr == nil {
			dbusArgs := append([]string{"--", bin}, args...)
			cmd = exec.Command(dbusBin, dbusArgs...)
		} else {
			cmd = exec.Command(bin, args...)
		}
		cmd.Dir = realHome
		cmd.Env = env
		cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
		if logFile != nil {
			cmd.Stdout = logFile
			cmd.Stderr = logFile
		}
		if err := cmd.Start(); err != nil {
			return 0
		}
		pid := cmd.Process.Pid
		go func(c *exec.Cmd) { _ = c.Wait() }(cmd)
		return pid
	}

	type deCandidate struct {
		label string
		bins  []string
		args  []string
	}
	fullDEs := []deCandidate{
		{label: "xfce4", bins: []string{"startxfce4", "xfce4-session"}},
		{label: "mate", bins: []string{"mate-session"}},
		{label: "lxqt", bins: []string{"startlxqt", "lxqt-session"}},
		{label: "lxde", bins: []string{"startlxde", "lxsession"}},
		{label: "gnome-flashback", bins: []string{"gnome-session-flashback"}},
	}
	for _, cand := range fullDEs {
		for _, b := range cand.bins {
			if fullPath, err := exec.LookPath(b); err == nil {
				if pid := startDetached(fullPath, cand.args...); pid > 0 {
					if logFile != nil {
						_ = logFile.Close()
					}
					return pid, cand.label, ""
				}
			}
		}
	}

	// Fallback: lightweight window manager (without touching user's ~/.config/openbox!) + optional panel + terminal
	if obBin, err := exec.LookPath("openbox"); err == nil {
		rcPath := writeOpenboxHostConfigs(stateDir, realHome)
		cmd := exec.Command(obBin, "--sm-disable", "--config-file", rcPath)
		cmd.Dir = realHome
		cmd.Env = env
		cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
		if logFile != nil {
			cmd.Stdout = logFile
			cmd.Stderr = logFile
		}
		if cmd.Start() == nil {
			wmPID = cmd.Process.Pid
			go func(c *exec.Cmd) { _ = c.Wait() }(cmd)
		}
		desktopEnv = "openbox"
	} else {
		for _, wm := range []string{"xfwm4", "marco", "fluxbox", "metacity"} {
			if wmBin, wErr := exec.LookPath(wm); wErr == nil {
				cmd := exec.Command(wmBin)
				cmd.Dir = realHome
				cmd.Env = env
				cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
				if cmd.Start() == nil {
					wmPID = cmd.Process.Pid
					desktopEnv = wm
					go func(c *exec.Cmd) { _ = c.Wait() }(cmd)
					break
				}
			}
		}
	}

	// Start any installed taskbar panel if present
	hasPanel := false
	for _, panel := range []string{"xfce4-panel", "tint2", "lxpanel", "mate-panel"} {
		if pBin, pErr := exec.LookPath(panel); pErr == nil {
			pCmd := exec.Command(pBin)
			pCmd.Dir = realHome
			pCmd.Env = env
			pCmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
			if pCmd.Start() == nil {
				hasPanel = true
				go func(c *exec.Cmd) { _ = c.Wait() }(pCmd)
				break
			}
		}
	}

	// Launch an initial interactive terminal window in $HOME if no other GUI window is open yet,
	// so headless minimal Ubuntu servers never greet the operator with an empty dark screen.
	if !x11DisplayHasWindows(disp, env) {
		launchInitialTerminal(realHome, env)
	}

	if logFile != nil {
		_ = logFile.Close()
	}
	if !hasPanel {
		note = "Right-click the desktop background to open apps, or install 'xfce4 dbus-x11' on Ubuntu for a full taskbar & desktop environment."
	}
	if desktopEnv == "" {
		desktopEnv = "x11"
	}
	return wmPID, desktopEnv, note
}

func x11DisplayHasWindows(disp string, env []string) bool {
	if xls, err := exec.LookPath("xlsclients"); err == nil {
		ctx, cancel := context.WithTimeout(context.Background(), 900*time.Millisecond)
		defer cancel()
		cmd := exec.CommandContext(ctx, xls, "-display", disp)
		cmd.Env = env
		if out, err := cmd.Output(); err == nil && strings.TrimSpace(string(out)) != "" {
			return true
		}
	}
	return false
}

func detectTerminalCommand() (string, []string) {
	candidates := []struct {
		bin  string
		args []string
	}{
		{"xfce4-terminal", nil},
		{"mate-terminal", nil},
		{"lxterminal", nil},
		{"tilix", nil},
		{"konsole", nil},
		{"kitty", nil},
		{"alacritty", nil},
		{"gnome-terminal", nil},
		{"x-terminal-emulator", nil},
		{"xterm", []string{"-fa", "Monospace", "-fs", "11", "-bg", "#14171F", "-fg", "#E5E9F0", "-geometry", "108x30+90+60"}},
	}
	for _, c := range candidates {
		if p, err := exec.LookPath(c.bin); err == nil {
			return p, c.args
		}
	}
	return "", nil
}

func launchInitialTerminal(realHome string, env []string) {
	bin, args := detectTerminalCommand()
	if bin == "" {
		return
	}
	cmd := exec.Command(bin, args...)
	cmd.Dir = realHome
	cmd.Env = env
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	if cmd.Start() == nil {
		go func(c *exec.Cmd) { _ = c.Wait() }(cmd)
	}
}

func writeOpenboxHostConfigs(stateDir, realHome string) string {
	menuPath := filepath.Join(stateDir, "rdp-openbox-menu.xml")
	rcPath := filepath.Join(stateDir, "rdp-openbox-rc.xml")

	var items strings.Builder
	addItem := func(label, command string) {
		items.WriteString(fmt.Sprintf(`    <item label=%q><action name="Execute"><command>%s</command></action></item>`+"\n", label, command))
	}

	if termBin, termArgs := detectTerminalCommand(); termBin != "" {
		full := termBin
		if len(termArgs) > 0 {
			full += " " + strings.Join(termArgs, " ")
		}
		addItem("Open Terminal", full)
	}
	for _, br := range []string{"google-chrome", "chromium", "chromium-browser", "firefox", "brave-browser"} {
		if p, err := exec.LookPath(br); err == nil {
			addItem("Web Browser ("+br+")", p)
			break
		}
	}
	for _, fm := range []string{"thunar", "pcmanfm", "nautilus", "caja", "nemo", "dolphin"} {
		if p, err := exec.LookPath(fm); err == nil {
			addItem("File Manager", p+" "+realHome)
			break
		}
	}
	for _, ed := range []string{"libreoffice", "code", "gedit", "mousepad"} {
		if p, err := exec.LookPath(ed); err == nil {
			addItem("Launch "+ed, p)
		}
	}
	if items.Len() == 0 {
		addItem("Shell (sh)", "/bin/sh")
	}

	menuXML := fmt.Sprintf(`<?xml version="1.0" encoding="UTF-8"?>
<openbox_menu xmlns="http://openbox.org/3.4/menu">
  <menu id="root-menu" label="Ubuntu Host Console">
    <separator label="Host Applications" />
%s  </menu>
</openbox_menu>
`, items.String())

	termShortcutCmd := "xterm"
	if tb, ta := detectTerminalCommand(); tb != "" {
		termShortcutCmd = tb
		if len(ta) > 0 {
			termShortcutCmd += " " + strings.Join(ta, " ")
		}
	}

	rcXML := fmt.Sprintf(`<?xml version="1.0" encoding="UTF-8"?>
<openbox_config xmlns="http://openbox.org/3.4/rc">
  <desktops>
    <number>1</number>
    <firstdesk>1</firstdesk>
    <names><name>Ubuntu Console</name></names>
  </desktops>
  <keyboard>
    <keybind key="C-A-t">
      <action name="Execute"><command>%s</command></action>
    </keybind>
  </keyboard>
  <menu>
    <file>%s</file>
  </menu>
</openbox_config>
`, termShortcutCmd, menuPath)

	_ = os.WriteFile(menuPath, []byte(menuXML), 0o600)
	_ = os.WriteFile(rcPath, []byte(rcXML), 0o600)
	return rcPath
}
