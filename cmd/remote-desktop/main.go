package main

import (
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"log"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"github.com/ZunbaRan/lanoffice/pkg/remotedesktop"
)

const Version = "0.6.0"

func main() {
	if len(os.Args) < 2 {
		usage()
		os.Exit(0)
	}
	switch os.Args[1] {
	case "serve":
		runServe(os.Args[2:])
	case "ensure":
		runEnsure(os.Args[2:])
	case "status":
		runStatus(os.Args[2:])
	case "env":
		runEnv(os.Args[2:])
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
                       Start the loopback signaling + single-port WebRTC (UDP + ICE-TCP) H.264 server
  remote-desktop ensure
                       Idempotently ensure the background remote-desktop daemon is running
  remote-desktop status [--vault <vault_key>]
                       Inspect an Owner's active remote desktop session & encoder status
  remote-desktop env [--vault <vault_key>] [--json]
                       Start/resolve an Owner's isolated Linux Xvfb display & print shell exports (DISPLAY / HOME)
  remote-desktop version
                       Print version
`, Version)
}

func defaultOwnersDir() string {
	home, _ := os.UserHomeDir()
	return filepath.Join(home, ".lanoffice", "owners")
}

func runServe(args []string) {
	fs := flag.NewFlagSet("serve", flag.ExitOnError)
	port := fs.Int("port", 7892, "Loopback HTTP signaling port")
	webrtcPort := fs.Int("webrtc-port", 7893, "Single-port WebRTC ICE-UDP + ICE-TCP media port")
	ownersDir := fs.String("owners-dir", defaultOwnersDir(), "Owner Vaults root directory")
	_ = fs.Parse(args)

	eng, err := remotedesktop.NewEngine(remotedesktop.Config{
		OwnersDir:  *ownersDir,
		WebRTCPort: *webrtcPort,
	})
	if err != nil {
		log.Fatalf("init remote-desktop engine: %v", err)
	}
	defer eng.Close()

	mux := http.NewServeMux()
	eng.RegisterRoutes(mux)

	addr := fmt.Sprintf("127.0.0.1:%d", *port)
	srv := &http.Server{
		Addr:    addr,
		Handler: mux,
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
	_ = resp.Body.Close()
	return resp.StatusCode == http.StatusOK
}

func runEnsure(args []string) {
	fs := flag.NewFlagSet("ensure", flag.ExitOnError)
	port := fs.Int("port", 7892, "Loopback signaling port")
	webrtcPort := fs.Int("webrtc-port", 7893, "WebRTC media port")
	ownersDir := fs.String("owners-dir", defaultOwnersDir(), "Owners root directory")
	_ = fs.Parse(args)

	if checkHealthy(*port) {
		out, _ := json.MarshalIndent(map[string]any{
			"ok":              true,
			"already_running": true,
			"signaling_url":   fmt.Sprintf("http://127.0.0.1:%d", *port),
			"webrtc_port":     *webrtcPort,
		}, "", "  ")
		fmt.Println(string(out))
		return
	}

	exe, err := os.Executable()
	if err != nil {
		log.Fatalf("executable: %v", err)
	}
	home, _ := os.UserHomeDir()
	logPath := filepath.Join(home, ".lanoffice", "remote-desktop.log")
	_ = os.MkdirAll(filepath.Dir(logPath), 0o755)
	lf, err := os.OpenFile(logPath, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o644)
	if err != nil {
		log.Fatalf("open log: %v", err)
	}
	cmd := exec.Command(exe, "serve",
		"--port", fmt.Sprintf("%d", *port),
		"--webrtc-port", fmt.Sprintf("%d", *webrtcPort),
		"--owners-dir", *ownersDir,
	)
	cmd.Stdout = lf
	cmd.Stderr = lf
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	if err := cmd.Start(); err != nil {
		_ = lf.Close()
		log.Fatalf("spawn remote-desktop: %v", err)
	}
	_ = lf.Close()

	deadline := time.Now().Add(4 * time.Second)
	for time.Now().Before(deadline) {
		if checkHealthy(*port) {
			out, _ := json.MarshalIndent(map[string]any{
				"ok":              true,
				"already_running": false,
				"pid":             cmd.Process.Pid,
				"signaling_url":   fmt.Sprintf("http://127.0.0.1:%d", *port),
				"webrtc_port":     *webrtcPort,
				"log":             logPath,
			}, "", "  ")
			fmt.Println(string(out))
			return
		}
		time.Sleep(120 * time.Millisecond)
	}
	log.Fatalf("remote-desktop did not start within 4s (see %s)", logPath)
}

func runStatus(args []string) {
	fs := flag.NewFlagSet("status", flag.ExitOnError)
	port := fs.Int("port", 7892, "Signaling port")
	vault := fs.String("vault", "host-default", "Owner Vault key")
	_ = fs.Parse(args)

	if !checkHealthy(*port) {
		runEnsure([]string{"--port", fmt.Sprintf("%d", *port)})
	}
	resp, err := http.Get(fmt.Sprintf("http://127.0.0.1:%d/api/v1/rdp/status?vault=%s", *port, url.QueryEscape(*vault)))
	if err != nil {
		log.Fatalf("status request: %v", err)
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(resp.Body)
	fmt.Println(strings.TrimSpace(string(raw)))
}

func runEnv(args []string) {
	fs := flag.NewFlagSet("env", flag.ExitOnError)
	port := fs.Int("port", 7892, "Signaling port")
	vault := fs.String("vault", "host-default", "Owner Vault key")
	asJSON := fs.Bool("json", false, "Print JSON instead of shell exports")
	_ = fs.Parse(args)

	if !checkHealthy(*port) {
		if exe, err := os.Executable(); err == nil {
			_ = exec.Command(exe, "ensure", "--port", fmt.Sprintf("%d", *port)).Run()
		}
	}
	resp, err := http.Get(fmt.Sprintf("http://127.0.0.1:%d/api/v1/rdp/env?vault=%s", *port, url.QueryEscape(*vault)))
	if err != nil {
		log.Fatalf("env request: %v", err)
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(resp.Body)
	if *asJSON {
		fmt.Println(strings.TrimSpace(string(raw)))
		return
	}
	var parsed struct {
		Display string `json:"display"`
		HomeDir string `json:"home_dir"`
	}
	_ = json.Unmarshal(raw, &parsed)
	if parsed.Display != "" {
		fmt.Printf("export DISPLAY=%q\n", parsed.Display)
	}
	if parsed.HomeDir != "" {
		fmt.Printf("export HOME=%q\n", parsed.HomeDir)
	}
}
