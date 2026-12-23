package main

import (
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/ZunbaRan/lanoffice/pkg/apps"
	"github.com/ZunbaRan/lanoffice/pkg/lanhub"
	"github.com/ZunbaRan/lanoffice/pkg/remotedesktop"
)

const Version = remotedesktop.EngineVersion

func main() {
	if len(os.Args) < 2 {
		usage()
		os.Exit(0)
	}
	switch os.Args[1] {
	case "start", "open", "enable", "ensure":
		runStart(os.Args[2:])
	case "stop", "close", "disable":
		runStop(os.Args[2:])
	case "status":
		runStatus(os.Args[2:])
	case "serve":
		runServe(os.Args[2:])
	case "version", "--version", "-v":
		fmt.Printf("remote-desktop %s\n", Version)
	case "help", "--help", "-h":
		usage()
	default:
		fmt.Fprintf(os.Stderr, "unknown command %q\n\n", os.Args[1])
		usage()
		os.Exit(1)
	}
}

func usage() {
	fmt.Printf(`remote-desktop %s — On-Demand Host WebRTC + H.264 Remote Console (Apache-2.0)

Usage:
  remote-desktop start [--port 7892] [--webrtc-port 7893]
                       Enable the on-demand host Remote Console at /rdp/ (requires preset login)
  remote-desktop stop [--kill-desktop]
                       Stop the Remote Console service immediately (/rdp/ returns 404; open Ubuntu apps persist unless --kill-desktop is set)
  remote-desktop status
                       Read-only check whether the Remote Console service is currently enabled or stopped
  remote-desktop serve [--port 7892] [--webrtc-port 7893] [--idle-timeout 30m]
                       Run the loopback signaling + single-port WebRTC (UDP + ICE-TCP) H.264 server in foreground
  remote-desktop version
                       Print version
`, Version)
}

func defaultStateDir() string {
	if d := strings.TrimSpace(os.Getenv("LANOFFICE_HOME")); d != "" {
		return d
	}
	home, _ := os.UserHomeDir()
	return filepath.Join(home, ".lanoffice")
}

func resolvePublicRDPURL() (lanURL, localURL string) {
	ip := lanhub.PrimaryLANIPv4()
	if ip == "" {
		ip = "127.0.0.1"
	}
	base := apps.ResolvePublicBaseURL(fmt.Sprintf("http://%s:7890", ip))
	return strings.TrimRight(base, "/") + "/rdp/", "http://127.0.0.1:7890/rdp/"
}

func ensureLanOfficeProxyRunning() {
	conn, err := net.DialTimeout("tcp", "127.0.0.1:7890", 250*time.Millisecond)
	if err == nil {
		_ = conn.Close()
		return
	}

	var candidates []string
	if exe, eErr := os.Executable(); eErr == nil {
		realExe := exe
		if resolved, rErr := filepath.EvalSymlinks(exe); rErr == nil && resolved != "" {
			realExe = resolved
		}
		candidates = append(candidates,
			filepath.Join(filepath.Dir(exe), "lanoffice"),
			filepath.Join(filepath.Dir(realExe), "lanoffice"),
		)
	}
	if p, lErr := exec.LookPath("lanoffice"); lErr == nil {
		candidates = append(candidates, p)
	}
	if home, hErr := os.UserHomeDir(); hErr == nil && home != "" {
		candidates = append(candidates,
			filepath.Join(home, ".local", "bin", "lanoffice"),
			filepath.Join(home, ".lawrence", "bin", "lanoffice"),
		)
	}

	for _, bin := range candidates {
		if st, sErr := os.Stat(bin); sErr == nil && !st.IsDir() {
			cmd := exec.Command(bin, "ensure")
			cmd.Stdout = io.Discard
			cmd.Stderr = io.Discard
			if cmd.Run() == nil {
				return
			}
		}
	}
}

func runServe(args []string) {
	fs := flag.NewFlagSet("serve", flag.ExitOnError)
	port := fs.Int("port", 7892, "Loopback HTTP signaling port")
	webrtcPort := fs.Int("webrtc-port", 7893, "Single-port WebRTC ICE-UDP + ICE-TCP media port")
	authFile := fs.String("auth-file", "", "Optional explicit path to preset auth.json")
	idleTimeout := fs.Duration("idle-timeout", 30*time.Minute, "Auto-shutdown daemon after idle duration with 0 connected viewers (0 disables)")
	_ = fs.Parse(args)

	secret, err := apps.EnsureHostSecret()
	if err != nil {
		log.Fatalf("init host secret: %v", err)
	}

	stateDir := defaultStateDir()
	_ = os.MkdirAll(stateDir, 0o700)
	pidPath := filepath.Join(stateDir, "remote-desktop.pid")

	var srv *http.Server
	var eng *remotedesktop.Engine
	eng, err = remotedesktop.NewEngine(remotedesktop.Config{
		StateDir:     stateDir,
		AuthFile:     strings.TrimSpace(*authFile),
		WebRTCPort:   *webrtcPort,
		AuthSecret:   secret,
		IdleShutdown: *idleTimeout,
		OnShutdown: func() {
			_ = os.Remove(pidPath)
			if eng != nil {
				eng.Close()
			}
			if srv != nil {
				_ = srv.Close()
			}
		},
	})
	if err != nil {
		log.Fatalf("init remote-desktop engine: %v", err)
	}
	defer eng.Close()

	_ = os.WriteFile(pidPath, []byte(fmt.Sprintf("%d\n", os.Getpid())), 0o600)
	defer os.Remove(pidPath)

	mux := http.NewServeMux()
	eng.RegisterRoutes(mux)

	addr := fmt.Sprintf("127.0.0.1:%d", *port)
	srv = &http.Server{
		Addr:              addr,
		Handler:           mux,
		ReadHeaderTimeout: 10 * time.Second,
	}

	sigCh := make(chan os.Signal, 2)
	signal.Notify(sigCh, syscall.SIGINT, syscall.SIGTERM)
	go func() {
		<-sigCh
		_ = os.Remove(pidPath)
		eng.Close()
		_ = srv.Close()
	}()

	log.Printf("[remote-desktop %s] console on http://%s/rdp/ | WebRTC H.264 UDP+TCP mux on :%d", Version, addr, eng.WebRTCPort())
	if err := srv.ListenAndServe(); err != nil && err != http.ErrServerClosed {
		log.Fatalf("listen %s: %v", addr, err)
	}
}

func checkHealthy(port int) bool {
	c := &http.Client{Timeout: 600 * time.Millisecond}
	resp, err := c.Get(fmt.Sprintf("http://127.0.0.1:%d/health", port))
	if err != nil {
		return false
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return false
	}
	var payload struct {
		OK      bool   `json:"ok"`
		Version string `json:"version"`
	}
	if json.NewDecoder(resp.Body).Decode(&payload) != nil || !payload.OK {
		return false
	}
	return payload.Version == Version
}

func doLoopbackMgmt(method string, port int, subPath string) ([]byte, error) {
	secret, err := apps.EnsureHostSecret()
	if err != nil {
		return nil, err
	}
	u := fmt.Sprintf("http://127.0.0.1:%d/api/v1/rdp/%s", port, strings.TrimLeft(subPath, "/"))
	req, err := http.NewRequest(method, u, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("X-LanOffice-Auth", secret)
	c := &http.Client{Timeout: 6 * time.Second}
	resp, err := c.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(resp.Body)
	if resp.StatusCode >= 400 {
		return nil, fmt.Errorf("HTTP %d: %s", resp.StatusCode, strings.TrimSpace(string(raw)))
	}
	return raw, nil
}

func isAnyDaemonListening(port int) bool {
	conn, err := net.DialTimeout("tcp", fmt.Sprintf("127.0.0.1:%d", port), 150*time.Millisecond)
	if err != nil {
		return false
	}
	_ = conn.Close()
	return true
}

func stopAnyRunningDaemon(stateDir string, port int) bool {
	wasRunning := false
	if isAnyDaemonListening(port) {
		wasRunning = true
		_, _ = doLoopbackMgmt(http.MethodPost, port, "shutdown")
	}
	pidFile := filepath.Join(stateDir, "remote-desktop.pid")
	if b, err := os.ReadFile(pidFile); err == nil {
		if pid, err := strconv.Atoi(strings.TrimSpace(string(b))); err == nil && pid > 1 {
			if proc, err := os.FindProcess(pid); err == nil {
				if proc.Signal(syscall.SIGTERM) == nil {
					wasRunning = true
				}
			}
		}
		_ = os.Remove(pidFile)
	}

	// Wait up to 800ms for clean exit; if a legacy pre-0.7.0 daemon without .pid/shutdown is still bound, terminate it by uid + command pattern
	for i := 0; i < 8; i++ {
		if !isAnyDaemonListening(port) {
			return wasRunning
		}
		time.Sleep(100 * time.Millisecond)
	}
	if pkillBin, err := exec.LookPath("pkill"); err == nil {
		uidStr := strconv.Itoa(os.Getuid())
		_ = exec.Command(pkillBin, "-TERM", "-u", uidStr, "-f", "remote-desktop serve").Run()
		wasRunning = true
		for i := 0; i < 12; i++ {
			if !isAnyDaemonListening(port) {
				return wasRunning
			}
			time.Sleep(100 * time.Millisecond)
		}
		_ = exec.Command(pkillBin, "-KILL", "-u", uidStr, "-f", "remote-desktop serve").Run()
	}
	deadline := time.Now().Add(1500 * time.Millisecond)
	for time.Now().Before(deadline) {
		if !isAnyDaemonListening(port) {
			break
		}
		time.Sleep(80 * time.Millisecond)
	}
	return wasRunning
}

func runStart(args []string) {
	if strings.TrimSpace(os.Getenv("LAWRENCE_IS_GROUP")) == "1" {
		log.Fatal("remote-desktop cannot be started from a group chat; use a 1:1 direct thread")
	}

	fs := flag.NewFlagSet("start", flag.ExitOnError)
	port := fs.Int("port", 7892, "Loopback signaling port")
	webrtcPort := fs.Int("webrtc-port", 7893, "WebRTC media port")
	idleTimeout := fs.Duration("idle-timeout", 30*time.Minute, "Auto-shutdown idle timeout")
	_ = fs.Parse(args)

	ensureLanOfficeProxyRunning()
	lanURL, localURL := resolvePublicRDPURL()

	alreadyRunning := checkHealthy(*port)
	if !alreadyRunning {
		stateDir := defaultStateDir()
		_ = os.MkdirAll(stateDir, 0o700)
		stopAnyRunningDaemon(stateDir, *port)

		exe, err := os.Executable()
		if err != nil {
			log.Fatalf("executable: %v", err)
		}
		secret, err := apps.EnsureHostSecret()
		if err != nil {
			log.Fatalf("host secret: %v", err)
		}
		logPath := filepath.Join(stateDir, "remote-desktop.log")
		lf, err := os.OpenFile(logPath, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
		if err != nil {
			log.Fatalf("open log: %v", err)
		}
		cmd := exec.Command(exe, "serve",
			"--port", fmt.Sprintf("%d", *port),
			"--webrtc-port", fmt.Sprintf("%d", *webrtcPort),
			"--idle-timeout", idleTimeout.String(),
		)
		cmd.Env = []string{
			"PATH=" + os.Getenv("PATH"),
			"HOME=" + os.Getenv("HOME"),
			"USER=" + os.Getenv("USER"),
			"SHELL=" + os.Getenv("SHELL"),
			"LANG=" + os.Getenv("LANG"),
			"DISPLAY=" + os.Getenv("DISPLAY"),
			"XAUTHORITY=" + os.Getenv("XAUTHORITY"),
			"LANOFFICE_HOME=" + stateDir,
			"LANOFFICE_HOST_SECRET=" + secret,
			"LANOFFICE_RDP_PUBLIC_IP=" + os.Getenv("LANOFFICE_RDP_PUBLIC_IP"),
			"LANOFFICE_RDP_AUTH_FILE=" + os.Getenv("LANOFFICE_RDP_AUTH_FILE"),
		}
		cmd.Stdout = lf
		cmd.Stderr = lf
		cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
		if err := cmd.Start(); err != nil {
			_ = lf.Close()
			log.Fatalf("spawn remote-desktop: %v", err)
		}
		_ = lf.Close()

		deadline := time.Now().Add(10 * time.Second)
		ready := false
		for time.Now().Before(deadline) {
			if checkHealthy(*port) {
				ready = true
				break
			}
			time.Sleep(120 * time.Millisecond)
		}
		if !ready {
			log.Fatalf("remote-desktop did not start within 10s (see %s)", logPath)
		}
	}

	var status remotedesktop.SessionStatus
	if raw, err := doLoopbackMgmt(http.MethodPost, *port, "warmup"); err == nil {
		var env struct {
			Status remotedesktop.SessionStatus `json:"status"`
		}
		if json.Unmarshal(raw, &env) == nil {
			status = env.Status
		}
	}

	// Intentionally omit any credential fields so CLI stdout never exposes auth.json
	out, _ := json.MarshalIndent(map[string]any{
		"ok":              true,
		"enabled":         true,
		"already_running": alreadyRunning,
		"version":         Version,
		"url":             lanURL,
		"local_url":       localURL,
		"mode":            status.Mode,
		"desktop_env":     status.DesktopEnv,
		"display":         status.Display,
		"webrtc_port":     *webrtcPort,
	}, "", "  ")
	fmt.Println(string(out))
}

func runStop(args []string) {
	fs := flag.NewFlagSet("stop", flag.ExitOnError)
	port := fs.Int("port", 7892, "Loopback signaling port")
	killDesktop := fs.Bool("kill-desktop", false, "Also terminate any persistent headless X11 Ubuntu desktop windows")
	_ = fs.Parse(args)

	stateDir := defaultStateDir()
	wasRunning := stopAnyRunningDaemon(stateDir, *port)

	desktopStopped := false
	if *killDesktop {
		desktopStopped = remotedesktop.StopPersistentHeadlessDesktop(stateDir)
	}

	out, _ := json.MarshalIndent(map[string]any{
		"ok":                true,
		"enabled":           false,
		"was_running":       wasRunning,
		"desktop_preserved": !*killDesktop,
		"desktop_killed":    desktopStopped,
	}, "", "  ")
	fmt.Println(string(out))
}

func runStatus(args []string) {
	fs := flag.NewFlagSet("status", flag.ExitOnError)
	port := fs.Int("port", 7892, "Signaling port")
	_ = fs.Parse(args)

	if !checkHealthy(*port) {
		out, _ := json.MarshalIndent(map[string]any{
			"ok":      true,
			"enabled": false,
			"version": Version,
		}, "", "  ")
		fmt.Println(string(out))
		return
	}

	lanURL, localURL := resolvePublicRDPURL()
	raw, err := doLoopbackMgmt(http.MethodGet, *port, "status")
	if err != nil {
		log.Fatalf("status query failed: %v", err)
	}
	var env struct {
		Status remotedesktop.SessionStatus `json:"status"`
	}
	_ = json.Unmarshal(raw, &env)

	out, _ := json.MarshalIndent(map[string]any{
		"ok":        true,
		"enabled":   true,
		"version":   Version,
		"url":       lanURL,
		"local_url": localURL,
		"status":    env.Status,
	}, "", "  ")
	fmt.Println(string(out))
}
