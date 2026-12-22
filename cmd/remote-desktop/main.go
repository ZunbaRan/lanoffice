package main

import (
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"log"
	"net/http"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/ZunbaRan/lanoffice/pkg/apps"
	"github.com/ZunbaRan/lanoffice/pkg/remotedesktop"
)

const Version = "0.6.1"

func main() {
	if len(os.Args) < 2 {
		usage()
		os.Exit(0)
	}
	switch os.Args[1] {
	case "serve":
		runServe(os.Args[2:])
	case "ensure":
		runEnsure(os.Args[2:], false)
	case "status":
		runStatus(os.Args[2:])
	case "env":
		runEnv(os.Args[2:])
	case "run", "exec":
		runExecInDesktop(os.Args[2:])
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
	fmt.Printf(`remote-desktop %s — Per-Owner WebRTC + H.264 Remote Desktop Engine (Apache-2.0)

Usage:
  remote-desktop serve [--port 7892] [--webrtc-port 7893] [--owners-dir ~/.lanoffice/owners]
                       Start the authenticated loopback signaling + single-port WebRTC (UDP + ICE-TCP) H.264 server
  remote-desktop ensure
                       Idempotently ensure the background remote-desktop daemon is running
  remote-desktop status [--vault <vault_key>]
                       Read-only inspection of an Owner's remote desktop session & encoder status
  remote-desktop run --vault <vault_key> [--bg] -- <command> [args...]
                       Launch a GUI application inside that Owner's isolated Linux Xvfb desktop without mutating caller HOME
  remote-desktop env [--vault <vault_key>] [--json]
                       Start/resolve an Owner's isolated Linux Xvfb display & print scoped DISPLAY / XAUTHORITY / HOME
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

func defaultOwnersDir() string {
	return filepath.Join(defaultStateDir(), "owners")
}

func runServe(args []string) {
	fs := flag.NewFlagSet("serve", flag.ExitOnError)
	port := fs.Int("port", 7892, "Loopback HTTP signaling port")
	webrtcPort := fs.Int("webrtc-port", 7893, "Single-port WebRTC ICE-UDP + ICE-TCP media port")
	ownersDir := fs.String("owners-dir", defaultOwnersDir(), "Owner Vaults root directory")
	_ = fs.Parse(args)

	secret, err := apps.EnsureHostSecret()
	if err != nil {
		log.Fatalf("init host secret: %v", err)
	}

	eng, err := remotedesktop.NewEngine(remotedesktop.Config{
		OwnersDir:  *ownersDir,
		WebRTCPort: *webrtcPort,
		AuthSecret: secret,
	})
	if err != nil {
		log.Fatalf("init remote-desktop engine: %v", err)
	}
	defer eng.Close()

	stateDir := defaultStateDir()
	_ = os.MkdirAll(stateDir, 0o700)
	pidPath := filepath.Join(stateDir, "remote-desktop.pid")
	_ = os.WriteFile(pidPath, []byte(fmt.Sprintf("%d\n", os.Getpid())), 0o600)
	defer os.Remove(pidPath)

	mux := http.NewServeMux()
	eng.RegisterRoutes(mux)

	addr := fmt.Sprintf("127.0.0.1:%d", *port)
	srv := &http.Server{
		Addr:              addr,
		Handler:           mux,
		ReadHeaderTimeout: 10 * time.Second,
	}

	sigCh := make(chan os.Signal, 2)
	signal.Notify(sigCh, syscall.SIGINT, syscall.SIGTERM)
	go func() {
		<-sigCh
		eng.Close()
		_ = srv.Close()
	}()

	log.Printf("[remote-desktop %s] signaling on http://%s | WebRTC H.264 UDP+TCP mux on :%d", Version, addr, eng.WebRTCPort())
	if err := srv.ListenAndServe(); err != nil && err != http.ErrServerClosed {
		log.Fatalf("listen %s: %v", addr, err)
	}
}

func checkHealthy(port int) bool {
	c := &http.Client{Timeout: 700 * time.Millisecond}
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

func runEnsure(args []string, silent bool) {
	fs := flag.NewFlagSet("ensure", flag.ExitOnError)
	port := fs.Int("port", 7892, "Loopback signaling port")
	webrtcPort := fs.Int("webrtc-port", 7893, "WebRTC media port")
	ownersDir := fs.String("owners-dir", defaultOwnersDir(), "Owners root directory")
	_ = fs.Parse(args)

	if checkHealthy(*port) {
		if !silent {
			out, _ := json.MarshalIndent(map[string]any{
				"ok":              true,
				"already_running": true,
				"version":         Version,
				"signaling_url":   fmt.Sprintf("http://127.0.0.1:%d", *port),
				"webrtc_port":     *webrtcPort,
			}, "", "  ")
			fmt.Println(string(out))
		}
		return
	}

	stateDir := defaultStateDir()
	_ = os.MkdirAll(stateDir, 0o700)
	if b, err := os.ReadFile(filepath.Join(stateDir, "remote-desktop.pid")); err == nil {
		if pid, err := strconv.Atoi(strings.TrimSpace(string(b))); err == nil && pid > 1 {
			if proc, err := os.FindProcess(pid); err == nil {
				_ = proc.Signal(syscall.SIGTERM)
				time.Sleep(250 * time.Millisecond)
			}
		}
	}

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
		"--owners-dir", *ownersDir,
	)
	cmd.Env = []string{
		"PATH=" + os.Getenv("PATH"),
		"HOME=" + os.Getenv("HOME"),
		"USER=" + os.Getenv("USER"),
		"LANG=en_US.UTF-8",
		"LANOFFICE_HOME=" + stateDir,
		"LANOFFICE_HOST_SECRET=" + secret,
		"LANOFFICE_RDP_PUBLIC_IP=" + os.Getenv("LANOFFICE_RDP_PUBLIC_IP"),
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
	for time.Now().Before(deadline) {
		if checkHealthy(*port) {
			if !silent {
				out, _ := json.MarshalIndent(map[string]any{
					"ok":              true,
					"already_running": false,
					"version":         Version,
					"pid":             cmd.Process.Pid,
					"signaling_url":   fmt.Sprintf("http://127.0.0.1:%d", *port),
					"webrtc_port":     *webrtcPort,
					"log":             logPath,
				}, "", "  ")
				fmt.Println(string(out))
			}
			return
		}
		time.Sleep(120 * time.Millisecond)
	}
	log.Fatalf("remote-desktop did not start within 10s (see %s)", logPath)
}

func doAuthedRDPRequest(method string, port int, vaultKey string, subPath string) []byte {
	if err := apps.ValidateVaultKey(vaultKey); err != nil {
		log.Fatalf("invalid --vault: %v", err)
	}
	secret, err := apps.EnsureHostSecret()
	if err != nil {
		log.Fatalf("host secret: %v", err)
	}
	u := fmt.Sprintf("http://127.0.0.1:%d/api/v1/rdp/%s", port, strings.TrimLeft(subPath, "/"))
	req, err := http.NewRequest(method, u, nil)
	if err != nil {
		log.Fatal(err)
	}
	req.Header.Set("X-LanOffice-Auth", secret)
	req.Header.Set("X-LanOffice-Vault-Key", vaultKey)
	if vaultKey == "host-default" || apps.ConfiguredPrimaryOwner() == vaultKey {
		req.Header.Set("X-LanOffice-Primary-Owner", "1")
	} else {
		req.Header.Set("X-LanOffice-Primary-Owner", "0")
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		log.Fatalf("%s %s: %v", method, u, err)
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(resp.Body)
	if resp.StatusCode >= 400 {
		log.Fatalf("rdp %s failed (%d): %s", subPath, resp.StatusCode, strings.TrimSpace(string(raw)))
	}
	return raw
}

func runStatus(args []string) {
	fs := flag.NewFlagSet("status", flag.ExitOnError)
	port := fs.Int("port", 7892, "Signaling port")
	vault := fs.String("vault", "host-default", "Owner Vault key")
	_ = fs.Parse(args)

	if !checkHealthy(*port) {
		runEnsure([]string{"--port", fmt.Sprintf("%d", *port)}, true)
	}
	raw := doAuthedRDPRequest(http.MethodGet, *port, strings.TrimSpace(*vault), "status")
	fmt.Println(strings.TrimSpace(string(raw)))
}

type rdpEnvPayload struct {
	OK         bool   `json:"ok"`
	Display    string `json:"display"`
	HomeDir    string `json:"home_dir"`
	XAuthority string `json:"xauthority"`
	Mode       string `json:"mode"`
}

func fetchDesktopEnv(port int, vaultKey string) rdpEnvPayload {
	if !checkHealthy(port) {
		runEnsure([]string{"--port", fmt.Sprintf("%d", port)}, true)
	}
	raw := doAuthedRDPRequest(http.MethodPost, port, strings.TrimSpace(vaultKey), "env")
	var parsed rdpEnvPayload
	if err := json.Unmarshal(raw, &parsed); err != nil {
		log.Fatalf("parse env response: %v", err)
	}
	return parsed
}

func runEnv(args []string) {
	fs := flag.NewFlagSet("env", flag.ExitOnError)
	port := fs.Int("port", 7892, "Signaling port")
	vault := fs.String("vault", "host-default", "Owner Vault key")
	asJSON := fs.Bool("json", false, "Print JSON instead of shell exports")
	_ = fs.Parse(args)

	if runtime.GOOS != "linux" && !*asJSON {
		log.Fatal("remote-desktop env is for Linux Xvfb virtual desktops only; use 'remote-desktop run --vault <key> -- <cmd>' on Linux")
	}

	if !checkHealthy(*port) {
		runEnsure([]string{"--port", fmt.Sprintf("%d", *port)}, true)
	}
	raw := doAuthedRDPRequest(http.MethodPost, *port, strings.TrimSpace(*vault), "env")
	if *asJSON {
		fmt.Println(strings.TrimSpace(string(raw)))
		return
	}
	var parsed rdpEnvPayload
	_ = json.Unmarshal(raw, &parsed)
	if parsed.Display != "" {
		fmt.Printf("DISPLAY=%q ", parsed.Display)
	}
	if parsed.XAuthority != "" {
		fmt.Printf("XAUTHORITY=%q ", parsed.XAuthority)
	}
	if parsed.HomeDir != "" {
		fmt.Printf("HOME=%q\n", parsed.HomeDir)
	}
}

// runExecInDesktop launches a GUI application directly inside the Owner's isolated Linux Xvfb desktop
// without mutating or polluting the calling agent shell's $HOME.
func runExecInDesktop(args []string) {
	var flagPart, cmdPart []string
	splitAt := -1
	for i, a := range args {
		if a == "--" {
			splitAt = i
			break
		}
	}
	if splitAt >= 0 {
		flagPart = args[:splitAt]
		cmdPart = args[splitAt+1:]
	} else {
		flagPart = args
	}

	fs := flag.NewFlagSet("run", flag.ExitOnError)
	port := fs.Int("port", 7892, "Signaling port")
	vault := fs.String("vault", "", "Owner Vault key (required, e.g. owner-luhuanyu)")
	bg := fs.Bool("bg", true, "Run GUI application detached in background")
	_ = fs.Parse(flagPart)
	if len(cmdPart) == 0 {
		cmdPart = fs.Args()
	}
	if strings.TrimSpace(*vault) == "" || len(cmdPart) == 0 {
		log.Fatal("usage: remote-desktop run --vault <vault_key> [--bg=true] -- <command> [args...]")
	}
	if runtime.GOOS != "linux" {
		log.Fatal("remote-desktop run launches apps into per-Owner Linux Xvfb virtual desktops (Linux only)")
	}

	envInfo := fetchDesktopEnv(*port, strings.TrimSpace(*vault))
	if envInfo.Display == "" {
		log.Fatalf("Xvfb virtual display is unavailable for vault %s (mode=%s); ensure 'xvfb' is installed", *vault, envInfo.Mode)
	}

	child := exec.Command(cmdPart[0], cmdPart[1:]...)
	child.Env = []string{
		"PATH=" + os.Getenv("PATH"),
		"HOME=" + envInfo.HomeDir,
		"DISPLAY=" + envInfo.Display,
		"XAUTHORITY=" + envInfo.XAuthority,
		"LANG=en_US.UTF-8",
		"LC_CTYPE=en_US.UTF-8",
	}
	if *bg {
		logFile, err := os.OpenFile(filepath.Join(envInfo.HomeDir, "gui-app.log"), os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
		if err == nil {
			child.Stdout = logFile
			child.Stderr = logFile
		}
		child.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
		if err := child.Start(); err != nil {
			if logFile != nil {
				_ = logFile.Close()
			}
			log.Fatalf("launch %s: %v", cmdPart[0], err)
		}
		if logFile != nil {
			_ = logFile.Close()
		}
		out, _ := json.MarshalIndent(map[string]any{
			"ok":      true,
			"pid":     child.Process.Pid,
			"vault":   *vault,
			"display": envInfo.Display,
			"command": cmdPart,
		}, "", "  ")
		fmt.Println(string(out))
		return
	}
	child.Stdout = os.Stdout
	child.Stderr = os.Stderr
	child.Stdin = os.Stdin
	if err := child.Run(); err != nil {
		log.Fatalf("command failed: %v", err)
	}
}
