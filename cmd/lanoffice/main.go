package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/ZunbaRan/lanoffice/pkg/apps"
	"github.com/ZunbaRan/lanoffice/pkg/artifacts"
	"github.com/ZunbaRan/lanoffice/pkg/artifacts/canvascore"
	"github.com/ZunbaRan/lanoffice/pkg/daemon"
	"github.com/ZunbaRan/lanoffice/pkg/lanhub"
	"github.com/ZunbaRan/lanoffice/pkg/office"
	"github.com/ZunbaRan/lanoffice/web/hub"
)

const Version = "0.9.10"

func main() {
	if len(os.Args) < 2 {
		usage()
		os.Exit(0)
	}
	sub := os.Args[1]
	switch sub {
	case "serve":
		runServe(os.Args[2:])
	case "ensure":
		runEnsure(os.Args[2:])
	case "stop":
		runStop(os.Args[2:])
	case "open":
		runOpen(os.Args[2:])
	case "unmount":
		runUnmount(os.Args[2:])
	case "new":
		runNew(os.Args[2:])
	case "list":
		runList(os.Args[2:])
	case "status":
		runStatus(os.Args[2:])
	case "check":
		runCheck(os.Args[2:])
	case "delta":
		runDelta(os.Args[2:])
	case "inspect":
		runInspect(os.Args[2:])
	case "capture", "screenshot":
		runCapture(os.Args[2:])
	case "canvas":
		runCanvas(os.Args[2:])
	case "agent-act":
		runAgentAct(os.Args[2:])
	case "update", "upgrade":
		runUpdate(os.Args[2:])
	case "version", "--version", "-v":
		fmt.Printf("lanoffice %s\n", Version)
	case "help", "-h", "--help":
		usage()
	default:
		fmt.Fprintf(os.Stderr, "unknown command %q\n\n", sub)
		usage()
		os.Exit(1)
	}
}

func usage() {
	fmt.Printf(`LanOffice %s — Open-source LAN Collaborative Office & Artifacts Workspace (Apache-2.0)

Usage:
  lanoffice ensure [flags]         Idempotently ensure the host singleton server is running (safe for multi-workspace Skills)
  lanoffice serve [flags]          Start the singleton LAN server in foreground (refuses if already running)
  lanoffice stop                   Stop the running host singleton server cleanly
  lanoffice open <file>            Mount a local .docx/.pdf/.pptx/.xlsx in-place (grouped by workspace) and print LAN link
  lanoffice unmount <file-or-id>   Remove a file or Studio artifact from the Hub without deleting it from disk
  lanoffice new <kind> <title>     Create a new Office doc or Studio artifact (use --dir to place inside a case workspace)
  lanoffice list                   List workspaces, Office files & Artifacts in the running Hub
  lanoffice status                 Show singleton daemon health, LAN IP, and loaded editors
  lanoffice check <target>         Lightweight change beacon (CLEAN vs DIRTY) without dumping full text
  lanoffice delta <target>         Read only changed comments, native .docx annotations, or edited paragraphs/files
  lanoffice inspect <target>       Targeted lookup by keyword, paragraph range, or comments
  lanoffice capture <target>       Render a crisp PNG preview of any Office doc, Studio artifact, or URL (for channel visual delivery)
  lanoffice canvas <op> <target>   Agent-native Velvet Canvas ops: summary | layout | briefing | timeline | lint | export-svg
  lanoffice agent-act [flags]      Broadcast a visible AI Agent cursor/activity badge into a LAN room
  lanoffice update [flags]         Pull latest release/commits, rebuild binaries, sync installed skills, and hot-restart daemon
  lanoffice version                Print version

Run 'lanoffice serve -h' or 'lanoffice ensure -h' for flags.
`, Version)
}

func detectLANIP() string {
	ip := lanhub.PrimaryLANIPv4()
	if ip != "" {
		return ip
	}
	return "127.0.0.1"
}

func isLoopbackRequest(r *http.Request) bool {
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		host = r.RemoteAddr
	}
	ip := net.ParseIP(strings.Trim(host, "[]"))
	return ip != nil && ip.IsLoopback()
}

func defaultOfficeDist() string {
	if env := strings.TrimSpace(os.Getenv("LANOFFICE_OFFICE_DIST")); env != "" {
		return env
	}
	if exe, err := os.Executable(); err == nil {
		cand := filepath.Join(filepath.Dir(exe), "web", "office-dist")
		if _, err := os.Stat(cand); err == nil {
			return cand
		}
		cand2 := filepath.Join(filepath.Dir(exe), "..", "web", "office-dist")
		if _, err := os.Stat(cand2); err == nil {
			return cand2
		}
	}
	if cwd, err := os.Getwd(); err == nil {
		cand := filepath.Join(cwd, "web", "office-dist")
		if _, err := os.Stat(cand); err == nil {
			return cand
		}
	}
	return filepath.Join(daemon.HomeDir(), "office-dist")
}

// runEnsure guarantees exactly ONE host-level LanOffice singleton daemon is running.
// If already running, returns its JSON manifest immediately without starting a second server.
func runEnsure(args []string) {
	fs := flag.NewFlagSet("ensure", flag.ExitOnError)
	port := fs.Int("port", 7890, "Preferred listen port when starting fresh")
	dir := fs.String("dir", daemon.DefaultHubDir(), "Global hub directory (default ~/.lanoffice/hub)")
	hostName := fs.String("name", "Host", "Host display name in LAN rooms")
	agentAdapter := fs.String("agent-adapter", "auto", "Agent bridge adapter: auto | opencode | none")
	opencodeURL := fs.String("opencode-url", "http://127.0.0.1:4096", "Running OpenCode server URL")
	agentName := fs.String("agent-name", "Lawrence", "Display name of the bridged Agent")
	agentAllowLAN := fs.Bool("agent-allow-lan", true, "Allow LAN colleagues to directly trigger Agent runs")
	seed := fs.Bool("seed", false, "Seed starter sample documents when Hub is completely empty")
	_ = fs.Parse(reorderFlagsFirst(args, map[string]bool{"agent-allow-lan": true, "seed": true}))

	if info, ok := daemon.CheckRunning(); ok {
		out := map[string]any{
			"ok":              true,
			"already_running": true,
			"pid":             info.PID,
			"port":            info.Port,
			"local_url":       info.LocalURL,
			"lan_url":         info.LANURL,
			"workspace_dir":   info.WorkspaceDir,
			"version":         info.Version,
		}
		b, _ := json.MarshalIndent(out, "", "  ")
		fmt.Println(string(b))
		return
	}

	exe, err := os.Executable()
	if err != nil {
		log.Fatalf("resolve executable: %v", err)
	}
	_ = os.MkdirAll(daemon.HomeDir(), 0o755)
	logPath := filepath.Join(daemon.HomeDir(), "daemon.log")
	logFile, err := os.OpenFile(logPath, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o644)
	if err != nil {
		log.Fatalf("open daemon log: %v", err)
	}

	cmdArgs := []string{
		"serve",
		"--port", fmt.Sprintf("%d", *port),
		"--dir", *dir,
		"--name", *hostName,
		"--agent-adapter", *agentAdapter,
		"--opencode-url", *opencodeURL,
		"--agent-name", *agentName,
		fmt.Sprintf("--agent-allow-lan=%v", *agentAllowLAN),
		fmt.Sprintf("--seed=%v", *seed),
	}
	cmd := exec.Command(exe, cmdArgs...)
	cmd.Stdout = logFile
	cmd.Stderr = logFile
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	if err := cmd.Start(); err != nil {
		_ = logFile.Close()
		log.Fatalf("spawn singleton daemon: %v", err)
	}
	_ = logFile.Close()

	// Wait up to 6s for singleton daemon to become healthy
	deadline := time.Now().Add(6 * time.Second)
	for time.Now().Before(deadline) {
		if info, ok := daemon.CheckRunning(); ok {
			out := map[string]any{
				"ok":              true,
				"already_running": false,
				"pid":             info.PID,
				"port":            info.Port,
				"local_url":       info.LocalURL,
				"lan_url":         info.LANURL,
				"workspace_dir":   info.WorkspaceDir,
				"version":         info.Version,
				"log":             logPath,
			}
			b, _ := json.MarshalIndent(out, "", "  ")
			fmt.Println(string(b))
			return
		}
		time.Sleep(150 * time.Millisecond)
	}
	log.Fatalf("lanoffice daemon did not become ready within 6s (see %s)", logPath)
}

func runStop(args []string) {
	if b, err := os.ReadFile(filepath.Join(daemon.HomeDir(), "remote-desktop.pid")); err == nil {
		if pid, err := strconv.Atoi(strings.TrimSpace(string(b))); err == nil && pid > 1 {
			if proc, err := os.FindProcess(pid); err == nil {
				_ = proc.Signal(syscall.SIGTERM)
			}
		}
		_ = os.Remove(filepath.Join(daemon.HomeDir(), "remote-desktop.pid"))
	}
	info, err := daemon.StopRunning()
	if err != nil {
		fmt.Fprintf(os.Stderr, "%v\n", err)
		os.Exit(1)
	}
	fmt.Printf("Stopped LanOffice daemon (PID %d, %s)\n", info.PID, info.LocalURL)
}

func runUpdate(args []string) {
	var scriptPath string
	if exe, err := os.Executable(); err == nil {
		if realExe, err := filepath.EvalSymlinks(exe); err == nil {
			cand := filepath.Clean(filepath.Join(filepath.Dir(realExe), "..", "scripts", "update.sh"))
			if st, err := os.Stat(cand); err == nil && !st.IsDir() {
				scriptPath = cand
			}
		}
	}
	if scriptPath == "" {
		if home, err := os.UserHomeDir(); err == nil {
			cand := filepath.Join(home, ".lanoffice-src", "scripts", "update.sh")
			if st, err := os.Stat(cand); err == nil && !st.IsDir() {
				scriptPath = cand
			}
		}
	}
	if scriptPath != "" {
		cmdArgs := append([]string{scriptPath}, args...)
		cmd := exec.Command("bash", cmdArgs...)
		cmd.Stdout = os.Stdout
		cmd.Stderr = os.Stderr
		cmd.Stdin = os.Stdin
		if err := cmd.Run(); err != nil {
			os.Exit(1)
		}
		return
	}

	repo := strings.TrimSpace(os.Getenv("LANOFFICE_REPO"))
	if repo == "" {
		repo = "ZunbaRan/lanoffice"
	}
	rawURL := fmt.Sprintf("https://raw.githubusercontent.com/%s/main/scripts/update.sh", repo)
	c := &http.Client{Timeout: 20 * time.Second}
	resp, err := c.Get(rawURL)
	if err != nil || resp.StatusCode != http.StatusOK {
		if resp != nil {
			_ = resp.Body.Close()
		}
		log.Fatalf("download update script (%s): %v", rawURL, err)
	}
	scriptBytes, err := io.ReadAll(io.LimitReader(resp.Body, 2<<20))
	_ = resp.Body.Close()
	if err != nil {
		log.Fatalf("read update script: %v", err)
	}
	tmp, err := os.CreateTemp("", "lanoffice-update-*.sh")
	if err != nil {
		log.Fatalf("temp update script: %v", err)
	}
	tmpPath := tmp.Name()
	defer os.Remove(tmpPath)
	if _, err := tmp.Write(scriptBytes); err != nil {
		_ = tmp.Close()
		log.Fatalf("write update script: %v", err)
	}
	_ = tmp.Close()

	cmdArgs := append([]string{tmpPath}, args...)
	cmd := exec.Command("bash", cmdArgs...)
	cmd.Stdout = os.Stdout
	cmd.Stderr = os.Stderr
	cmd.Stdin = os.Stdin
	if err := cmd.Run(); err != nil {
		os.Exit(1)
	}
}

func runServe(args []string) {
	fs := flag.NewFlagSet("serve", flag.ExitOnError)
	port := fs.Int("port", 7890, "HTTP/WebSocket listen port")
	host := fs.String("host", "0.0.0.0", "Listen host (0.0.0.0 exposes to LAN)")
	dir := fs.String("dir", daemon.DefaultHubDir(), "Global hub directory (default ~/.lanoffice/hub)")
	officeDist := fs.String("office-dist", defaultOfficeDist(), "Directory holding built GenOffice web renderers (docs, pdf, slides, sheets)")
	rpcBridge := fs.String("rpc-bridge", "", "Optional headless office-bridge URL for stateful Slides/Sheets RPC (e.g. http://127.0.0.1:7891)")
	hostName := fs.String("name", "Host", "Host display name in LAN rooms")
	seed := fs.Bool("seed", true, "Seed starter sample documents when workspace is empty")
	agentAdapter := fs.String("agent-adapter", "auto", "Agent bridge adapter: auto | opencode | none")
	opencodeURL := fs.String("opencode-url", "http://127.0.0.1:4096", "Running OpenCode server URL to attach to (e.g. Lawrence's opencode serve)")
	agentName := fs.String("agent-name", "Lawrence", "Display name of the bridged Agent in UI & LAN cursors")
	agentAllowLAN := fs.Bool("agent-allow-lan", true, "Allow LAN colleagues to directly trigger Agent runs")
	_ = fs.Parse(reorderFlagsFirst(args, map[string]bool{"seed": true, "agent-allow-lan": true}))

	// Enforce host-level singleton via OS advisory flock (~/.lanoffice/daemon.lock)
	lock, existing, err := daemon.Acquire()
	if err != nil {
		if errors.Is(err, daemon.ErrAlreadyRunning) {
			if existing != nil && existing.LocalURL != "" {
				fmt.Fprintf(os.Stderr, "LanOffice singleton is already running (PID %d)\n  Local : %s\n  LAN   : %s\nUse 'lanoffice ensure' to reuse it safely, or 'lanoffice stop' first.\n", existing.PID, existing.LocalURL, existing.LANURL)
			} else {
				fmt.Fprintf(os.Stderr, "LanOffice singleton is already running (lock held at %s). Use 'lanoffice ensure' or 'lanoffice stop'.\n", daemon.LockPath())
			}
			os.Exit(2)
		}
		log.Fatalf("acquire singleton lock: %v", err)
	}
	defer lock.Release()

	absWS, err := filepath.Abs(*dir)
	if err != nil {
		log.Fatalf("resolve workspace dir: %v", err)
	}
	studioRoot := filepath.Join(absWS, "studio")
	downloadsDir := filepath.Join(absWS, "downloads")
	for _, d := range []string{absWS, studioRoot, downloadsDir} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			log.Fatalf("mkdir %s: %v", d, err)
		}
	}

	studioSrv := artifacts.NewServer(nil, downloadsDir, nil)
	studioSrv.SetDefaultLANShare(true, artifacts.RoleEditor)
	if err := studioSrv.Start(); err != nil {
		log.Fatalf("start artifacts studio: %v", err)
	}
	defer studioSrv.Close()

	lanHub := studioSrv.LANHub()
	officeStore, err := office.NewStore(absWS, lanHub, *hostName)
	if err != nil {
		log.Fatalf("init office store: %v", err)
	}
	watchStop := make(chan struct{})
	defer close(watchStop)
	officeStore.StartWatchLoop(watchStop)

	officeSvc := office.NewService(officeStore, *officeDist, *rpcBridge)
	agentBridge := office.NewAgentBridge(office.AgentConfig{
		Adapter:     *agentAdapter,
		OpenCodeURL: *opencodeURL,
		AgentName:   *agentName,
		AllowLAN:    *agentAllowLAN,
	}, officeStore)
	officeSvc.AgentBridge = agentBridge

	studioSrv.SetAgentName(*agentName)
	studioSrv.SetWatermarksPath(filepath.Join(absWS, ".lanoffice", "studio_watermarks.json"))
	studioSrv.SetWakeHandler(func(ev artifacts.WakeEvent) {
		if !agentBridge.Enabled() {
			return
		}
		studioSrv.EmitAgentStep(ev.ArtifactID, *agentName, "start", fmt.Sprintf("Processing comment from %s…", ev.SenderName))
		reply, _, err := agentBridge.RunStudioPrompt(ev.ArtifactID, ev.Root, ev.Prompt, func(step string) {
			studioSrv.EmitAgentStep(ev.ArtifactID, *agentName, "act", step)
		})
		if err != nil {
			if ev.ThreadID != "" {
				_ = studioSrv.ReplyFromAgent(ev.ArtifactID, ev.ThreadID, *agentName, "Execution error: "+err.Error(), false)
			}
			studioSrv.EmitAgentStep(ev.ArtifactID, *agentName, "done", "Failed")
			return
		}
		if ev.ThreadID != "" {
			_ = studioSrv.ReplyFromAgent(ev.ArtifactID, ev.ThreadID, *agentName, reply, false)
		} else {
			studioSrv.EmitAgentStep(ev.ArtifactID, *agentName, "done", "Completed")
		}
	})

	// Pick preferred port (or auto-fallback if preferred port is occupied by another unrelated app)
	addr := fmt.Sprintf("%s:%d", *host, *port)
	ln, err := net.Listen("tcp", addr)
	if err != nil {
		// Try next few ports cleanly
		for p := *port + 1; p <= *port+20; p++ {
			if l2, e2 := net.Listen("tcp", fmt.Sprintf("%s:%d", *host, p)); e2 == nil {
				ln = l2
				*port = p
				err = nil
				break
			}
		}
		if err != nil {
			log.Fatalf("listen %s: %v", addr, err)
		}
	}
	actualPort := ln.Addr().(*net.TCPAddr).Port
	studioSrv.SetExternalLANPort(actualPort)

	// Open both hub-managed studio artifacts and persisted case-workspace in-place studio mounts
	openExistingStudioArtifacts(studioSrv, officeStore, studioRoot)

	if *seed && len(officeStore.List()) == 0 {
		seedStarterWorkspace(officeStore, studioSrv, studioRoot)
	}
	lanIP := detectLANIP()
	localBase := fmt.Sprintf("http://127.0.0.1:%d", actualPort)
	lanBase := apps.ResolvePublicBaseURL(fmt.Sprintf("http://%s:%d", lanIP, actualPort))

	_ = daemon.WriteInfo(daemon.Info{
		PID:          os.Getpid(),
		Port:         actualPort,
		LocalURL:     localBase,
		LANURL:       lanBase,
		WorkspaceDir: absWS,
		Version:      Version,
		StartedAtMs:  time.Now().UnixMilli(),
	})

	mux := http.NewServeMux()

	// 1. Unified Hub UI at "/" (Option B isolation enforced via backend APIs)
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/" || r.URL.Path == "/index.html" {
			w.Header().Set("Content-Type", "text/html; charset=utf-8")
			w.Header().Set("Cache-Control", "no-store")
			_, _ = w.Write([]byte(hub.IndexHTML))
			return
		}
		if isLoopbackRequest(r) {
			studioSrv.LoopbackHandler(actualPort).ServeHTTP(w, r)
			return
		}
		studioSrv.LANHandler(actualPort).ServeHTTP(w, r)
	})

	// 2. Shared lanhub WebSocket & Collab Overlay SDK
	lanHandler := lanHub.Handler()
	mux.Handle("/_lan/", lanHandler)
	mux.Handle("/rooms", lanHandler)
	mux.Handle("/rooms/", lanHandler)

	// 3. GenOffice Strict Office SPAs + REST API + OpenCode/Lawrence Agent Bridge
	officeSvc.RegisterRoutes(mux)
	agentBridge.RegisterRoutes(mux)

	// 3b. Personal Artifacts App Runtime Base (per-Owner Vaults + dynamic App Skill Registry)
	ownersRoot := filepath.Join(daemon.HomeDir(), "owners")
	appsStore, err := apps.NewStore(ownersRoot)
	if err != nil {
		log.Fatalf("init owner apps store: %v", err)
	}
	appsRegistry, err := apps.NewRegistry(daemon.HomeDir())
	if err != nil {
		log.Fatalf("init apps registry: %v", err)
	}
	appsResolver := apps.NewOwnerResolver("", "", *opencodeURL)
	appsSvc := apps.NewService(appsStore, appsRegistry, appsResolver, localBase, lanBase)
	defer appsSvc.Close()
	appsSvc.WorkspaceDocsFunc = func(workspaceDir string) []apps.DeskDocSummary {
		openExistingStudioArtifacts(studioSrv, officeStore, studioRoot)
		cleanDir := strings.TrimSpace(workspaceDir)
		var absDir, targetWSID string
		if cleanDir != "" {
			if resolved, err := filepath.Abs(cleanDir); err == nil {
				absDir = resolved
			} else {
				absDir = cleanDir
			}
			targetWSID = office.ResolveWorkspaceInfo(absDir, officeStore.OfficeDir()).ID
		}
		var out []apps.DeskDocSummary
		for _, rec := range officeStore.List() {
			match := false
			if absDir != "" {
				match = rec.WorkspacePath == absDir || rec.WorkDir == absDir || (targetWSID != "" && rec.WorkspaceID == targetWSID)
			} else {
				match = rec.WorkspaceID == office.DefaultWorkspaceID
			}
			if !match {
				continue
			}
			wsID := rec.WorkspaceID
			if wsID == "" {
				wsID = office.DefaultWorkspaceID
			}
			wsTok := officeStore.EnsureWorkspaceToken(wsID)
			out = append(out, apps.DeskDocSummary{
				ID:          rec.ID,
				Title:       rec.Name,
				Kind:        string(rec.Kind),
				Family:      "office",
				OpenURL:     fmt.Sprintf("/office/%s/?doc=%s&ws=%s&t=%s", rec.Kind, url.QueryEscape(rec.ID), url.QueryEscape(wsID), url.QueryEscape(wsTok)),
				UpdatedAtMs: rec.UpdatedAtMs,
			})
		}
		for _, it := range studioSrv.ListOpen() {
			wsInfo := office.ResolveWorkspaceInfo(it.Root, officeStore.OfficeDir())
			match := false
			if absDir != "" {
				match = wsInfo.Path == absDir || (targetWSID != "" && wsInfo.ID == targetWSID)
			} else {
				match = wsInfo.ID == office.DefaultWorkspaceID
			}
			if !match {
				continue
			}
			openPath := fmt.Sprintf("/%s/%s/", it.Type, it.Token)
			shareInfo, err := studioSrv.GetLANShare(it.Root)
			if err != nil || !shareInfo.Enabled || shareInfo.Token == "" {
				shareInfo, _ = studioSrv.SetLANShare(it.Root, true, "editor", false)
			}
			if shareInfo.Token != "" {
				openPath = fmt.Sprintf("/s/%s", shareInfo.Token)
			}
			out = append(out, apps.DeskDocSummary{
				ID:      it.ID,
				Title:   it.Title,
				Kind:    it.Type,
				Family:  "studio",
				OpenURL: openPath,
			})
		}
		if len(out) > 6 {
			out = out[:6]
		}
		return out
	}
	appsSvc.WorkbenchURLFunc = func(workspaceDir string, isHost bool) string {
		if isHost {
			return "/"
		}
		openExistingStudioArtifacts(studioSrv, officeStore, studioRoot)
		cleanDir := strings.TrimSpace(workspaceDir)
		wsID := ""
		if cleanDir != "" {
			absDir := cleanDir
			if resolved, err := filepath.Abs(cleanDir); err == nil {
				absDir = resolved
			}
			wsID = office.ResolveWorkspaceInfo(absDir, officeStore.OfficeDir()).ID
		}
		if wsID == "" {
			if files := officeStore.List(); len(files) > 0 && files[0].WorkspaceID != "" {
				wsID = files[0].WorkspaceID
			} else if items := studioSrv.ListOpen(); len(items) > 0 {
				wsID = office.ResolveWorkspaceInfo(items[0].Root, officeStore.OfficeDir()).ID
			}
		}
		if wsID == "" {
			wsID = office.DefaultWorkspaceID
		}
		wsTok := officeStore.EnsureWorkspaceToken(wsID)
		return fmt.Sprintf("/?ws=%s&t=%s", url.QueryEscape(wsID), url.QueryEscape(wsTok))
	}
	appsSvc.RegisterRoutes(mux)

	// 4. Unified Workspace Control API (/api/v1/...) with Option B Case-Level LAN Isolation
	mux.HandleFunc("/api/v1/status", func(w http.ResponseWriter, r *http.Request) {
		isHost, allowedWS, ok := office.AuthorizeHubScope(r, officeStore)
		resp := map[string]any{
			"ok":             true,
			"version":        Version,
			"local_url":      localBase,
			"lan_url":        lanBase,
			"https_lan_url":  appsSvc.HTTPSLANBase,
			"port":           actualPort,
			"office_apps":    officeSvc.AppAvailability(),
			"apps_enabled":   true,
			"is_host":        isHost,
			"lan_restricted": !ok,
			"workspace_id":   allowedWS,
		}
		if isHost {
			resp["workspace"] = absWS
			resp["owners_dir"] = ownersRoot
			resp["owner_vaults"] = len(appsStore.ListVaults())
			resp["lan_ips"] = lanhub.DetectLANIPv4s()
			resp["office_count"] = len(officeStore.List())
			resp["studio_count"] = len(studioSrv.ListOpen())
			resp["rooms"] = lanHub.ListRooms("")
		}
		writeJSON(w, http.StatusOK, resp)
	})

	// Grouped workspace summary endpoint (Option B: host sees all; LAN guest with valid ?ws=&t= sees ONLY that workspace)
	mux.HandleFunc("/api/v1/workspaces", func(w http.ResponseWriter, r *http.Request) {
		openExistingStudioArtifacts(studioSrv, officeStore, studioRoot)
		isHost, allowedWS, ok := office.AuthorizeHubScope(r, officeStore)
		if !ok {
			writeJSON(w, http.StatusOK, map[string]any{
				"workspaces":     []any{},
				"is_host":        false,
				"lan_restricted": true,
			})
			return
		}
		type wsSummary struct {
			ID          string `json:"id"`
			Name        string `json:"name"`
			Path        string `json:"path,omitempty"`
			OfficeCount int    `json:"office_count"`
			StudioCount int    `json:"studio_count"`
			PeerCount   int    `json:"peer_count"`
			ShareURL    string `json:"share_url,omitempty"`
		}
		wsMap := map[string]*wsSummary{}
		ensureWS := func(wsID, wsName, wsPath string) *wsSummary {
			if wsID == "" {
				wsID = office.DefaultWorkspaceID
				wsName = office.DefaultWorkspaceName
			}
			item, exists := wsMap[wsID]
			if !exists {
				item = &wsSummary{ID: wsID, Name: wsName}
				if isHost {
					item.Path = wsPath
					tok := officeStore.EnsureWorkspaceToken(wsID)
					item.ShareURL = fmt.Sprintf("%s/?ws=%s&t=%s", lanBase, url.QueryEscape(wsID), url.QueryEscape(tok))
				}
				wsMap[wsID] = item
			}
			return item
		}

		for _, f := range officeStore.List() {
			if allowedWS != "" && f.WorkspaceID != allowedWS {
				continue
			}
			wsu := ensureWS(f.WorkspaceID, f.WorkspaceName, f.WorkspacePath)
			wsu.OfficeCount++
			wsu.PeerCount += f.PeerCount
		}
		for _, it := range studioSrv.ListOpen() {
			wsInfo := office.ResolveWorkspaceInfo(it.Root, officeStore.OfficeDir())
			if allowedWS != "" && wsInfo.ID != allowedWS {
				continue
			}
			wsu := ensureWS(wsInfo.ID, wsInfo.Name, wsInfo.Path)
			wsu.StudioCount++
		}
		// Always show default workspace on host when empty so user can create/upload immediately
		if isHost && len(wsMap) == 0 {
			ensureWS(office.DefaultWorkspaceID, office.DefaultWorkspaceName, absWS)
		}

		list := make([]*wsSummary, 0, len(wsMap))
		for _, v := range wsMap {
			list = append(list, v)
		}
		sort.Slice(list, func(i, j int) bool {
			if list[i].ID == office.DefaultWorkspaceID && list[j].ID != office.DefaultWorkspaceID {
				return false
			}
			if list[j].ID == office.DefaultWorkspaceID && list[i].ID != office.DefaultWorkspaceID {
				return true
			}
			return list[i].Name < list[j].Name
		})
		writeJSON(w, http.StatusOK, map[string]any{
			"workspaces":     list,
			"is_host":        isHost,
			"lan_restricted": false,
			"workspace_id":   allowedWS,
		})
	})

	mux.HandleFunc("/api/v1/studio/resolve", func(w http.ResponseWriter, r *http.Request) {
		openExistingStudioArtifacts(studioSrv, officeStore, studioRoot)
		ref := r.URL.Query().Get("ref")
		art, ok := studioSrv.ResolveRef(ref)
		if !ok {
			writeJSON(w, http.StatusNotFound, map[string]any{"error": "studio artifact not found"})
			return
		}
		wsInfo := office.ResolveWorkspaceInfo(art.Root, officeStore.OfficeDir())
		writeJSON(w, http.StatusOK, map[string]any{
			"id":             art.ID,
			"token":          art.Token,
			"type":           art.Type,
			"title":          artifacts.ReadIndexTitle(art.Root, art.Type),
			"root":           art.Root,
			"workspace_id":   wsInfo.ID,
			"workspace_name": wsInfo.Name,
		})
	})

	mux.HandleFunc("/api/v1/studio/items/", func(w http.ResponseWriter, r *http.Request) {
		openExistingStudioArtifacts(studioSrv, officeStore, studioRoot)
		rest := strings.TrimPrefix(r.URL.Path, "/api/v1/studio/items/")
		parts := strings.Split(strings.Trim(rest, "/"), "/")
		if len(parts) < 2 {
			writeJSON(w, http.StatusNotFound, map[string]any{"error": "missing studio id or action"})
			return
		}
		art, ok := studioSrv.ResolveRef(parts[0])
		if !ok {
			writeJSON(w, http.StatusNotFound, map[string]any{"error": "studio artifact not found"})
			return
		}
		switch parts[1] {
		case "check":
			reader := r.URL.Query().Get("reader")
			writeJSON(w, http.StatusOK, studioSrv.CheckStudioChanges(art, reader))
		case "delta":
			reader := r.URL.Query().Get("reader")
			scope := r.URL.Query().Get("scope")
			mr := strings.ToLower(strings.TrimSpace(r.URL.Query().Get("mark_read")))
			markRead := mr == "1" || mr == "true" || mr == "yes"
			writeJSON(w, http.StatusOK, studioSrv.BuildStudioDelta(art, reader, scope, markRead))
		case "inspect":
			query := r.URL.Query().Get("query")
			cm := strings.ToLower(strings.TrimSpace(r.URL.Query().Get("comments")))
			incCmt := cm == "1" || cm == "true" || cm == "yes"
			writeJSON(w, http.StatusOK, studioSrv.InspectStudio(art, query, incCmt))
		case "unmount":
			if !isLoopbackRequest(r) {
				writeJSON(w, http.StatusForbidden, map[string]any{"error": "unmount is host-only"})
				return
			}
			officeStore.RemoveStudioMount(art.Root)
			_ = studioSrv.CloseArtifact(art.Root)
			writeJSON(w, http.StatusOK, map[string]any{"ok": true})
		default:
			writeJSON(w, http.StatusNotFound, map[string]any{"error": "unknown studio action"})
		}
	})

	mux.HandleFunc("/api/v1/studio/list", func(w http.ResponseWriter, r *http.Request) {
		openExistingStudioArtifacts(studioSrv, officeStore, studioRoot)
		isHost, allowedWS, ok := office.AuthorizeHubScope(r, officeStore)
		if !ok {
			writeJSON(w, http.StatusOK, map[string]any{
				"artifacts":      []any{},
				"is_host":        false,
				"lan_restricted": true,
			})
			return
		}
		items := studioSrv.ListOpen()
		out := make([]map[string]any, 0, len(items))
		for _, it := range items {
			wsInfo := office.ResolveWorkspaceInfo(it.Root, officeStore.OfficeDir())
			if allowedWS != "" && wsInfo.ID != allowedWS {
				continue
			}
			openPath := fmt.Sprintf("/%s/%s/", it.Type, it.Token)
			shareInfo, _ := studioSrv.GetLANShare(it.Root)
			if !shareInfo.Enabled {
				shareInfo, _ = studioSrv.SetLANShare(it.Root, true, "editor", false)
			}
			lanLink := fmt.Sprintf("%s%s", lanBase, openPath)
			if shareInfo.Token != "" {
				lanLink = fmt.Sprintf("%s/s/%s", lanBase, shareInfo.Token)
			}
			entry := map[string]any{
				"id":             it.Token,
				"artifact_id":    it.ID,
				"type":           it.Type,
				"title":          it.Title,
				"workspace_id":   wsInfo.ID,
				"workspace_name": wsInfo.Name,
				"open_path":      openPath,
				"url":            localBase + openPath,
				"lan_url":        lanLink,
			}
			openCmts, awaitingAgent, updatedAtMs := studioSrv.HubSignals(it.ID)
			entry["open_comment_count"] = openCmts
			entry["agent_pending_count"] = awaitingAgent
			entry["updated_at_ms"] = updatedAtMs
			if isHost {
				entry["root"] = it.Root
				entry["workspace_path"] = wsInfo.Path
			}
			out = append(out, entry)
		}
		writeJSON(w, http.StatusOK, map[string]any{
			"artifacts":      out,
			"is_host":        isHost,
			"lan_restricted": false,
			"workspace_id":   allowedWS,
		})
	})

	mux.HandleFunc("/api/v1/studio/create", func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			writeJSON(w, http.StatusMethodNotAllowed, map[string]any{"error": "method not allowed"})
			return
		}
		if _, _, ok := office.AuthorizeHubScope(r, officeStore); !ok {
			writeJSON(w, http.StatusForbidden, map[string]any{"error": "workspace share token required on LAN"})
			return
		}
		var req struct {
			Type    string `json:"type"`
			Title   string `json:"title"`
			WorkDir string `json:"work_dir"`
		}
		if err := json.NewDecoder(io.LimitReader(r.Body, 1<<20)).Decode(&req); err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]any{"error": err.Error()})
			return
		}
		typ := strings.ToLower(strings.TrimSpace(req.Type))
		if typ == "" {
			typ = artifacts.TypeDocs
		}
		title := strings.TrimSpace(req.Title)
		if title == "" {
			title = fmt.Sprintf("%s-%s", typ, time.Now().Format("150405"))
		}
		slug := fmt.Sprintf("%s-%d", typ, time.Now().Unix())
		artDir := filepath.Join(studioRoot, slug)
		wsPath := absWS
		if wd := strings.TrimSpace(req.WorkDir); wd != "" && wd != absWS && wd != officeStore.OfficeDir() {
			if absWD, err := filepath.Abs(wd); err == nil {
				wsPath = absWD
				artDir = filepath.Join(absWD, ".lanoffice-studio", slug)
			}
		}
		res, err := studioSrv.Open(artifacts.OpenRequest{
			Root:      artDir,
			Type:      typ,
			Title:     title,
			SessionID: "lanoffice",
			Create:    true,
		})
		if err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]any{"error": err.Error()})
			return
		}
		wsInfo := office.ResolveWorkspaceInfo(wsPath, officeStore.OfficeDir())
		if wsPath != absWS {
			officeStore.RegisterStudioMount(office.StudioMount{
				Root:          res.Root,
				Type:          res.Type,
				Title:         res.Title,
				WorkspacePath: wsPath,
			})
		}
		shareInfo, _ := studioSrv.SetLANShare(artDir, true, "editor", false)
		openPath := fmt.Sprintf("/%s/%s/", res.Type, res.Token)
		lanLink := lanBase + openPath
		if shareInfo.Token != "" {
			lanLink = fmt.Sprintf("%s/s/%s", lanBase, shareInfo.Token)
		}
		wsTok := officeStore.EnsureWorkspaceToken(wsInfo.ID)
		writeJSON(w, http.StatusCreated, map[string]any{
			"id":                  res.Token,
			"artifact_id":         res.ID,
			"type":                res.Type,
			"title":               res.Title,
			"root":                res.Root,
			"workspace_id":        wsInfo.ID,
			"workspace_name":      wsInfo.Name,
			"workspace_share_url": fmt.Sprintf("%s/?ws=%s&t=%s", lanBase, url.QueryEscape(wsInfo.ID), url.QueryEscape(wsTok)),
			"open_path":           openPath,
			"url":                 localBase + openPath,
			"lan_url":             lanLink,
		})
	})

	mux.HandleFunc("/api/v1/rooms/agent-act", func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			writeJSON(w, http.StatusMethodNotAllowed, map[string]any{"error": "method not allowed"})
			return
		}
		var req struct {
			RoomID     string  `json:"room_id"`
			ActorName  string  `json:"actor_name"`
			Phase      string  `json:"phase"`
			ActionKind string  `json:"action_kind"`
			Summary    string  `json:"summary"`
			NormX      float64 `json:"nx"`
			NormY      float64 `json:"ny"`
		}
		if err := json.NewDecoder(io.LimitReader(r.Body, 1<<20)).Decode(&req); err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]any{"error": err.Error()})
			return
		}
		rm := lanHub.GetRoom(req.RoomID)
		if rm == nil {
			writeJSON(w, http.StatusNotFound, map[string]any{"error": "room not found"})
			return
		}
		if req.ActorName == "" {
			req.ActorName = "✦ AI Agent"
		}
		if req.Phase == "" {
			req.Phase = "act"
		}
		if req.ActionKind == "" {
			req.ActionKind = "edit_file"
		}
		if req.NormX == 0 && req.NormY == 0 {
			req.NormX, req.NormY = 0.5, 0.38
		}
		rm.EmitAgentActivity(lanhub.AgentTrajectoryEvent{
			ID:          fmt.Sprintf("ag-%d", time.Now().UnixNano()),
			ActorID:     "agent-cli",
			ActorName:   req.ActorName,
			Color:       lanhub.AgentAccentColor,
			Phase:       req.Phase,
			ActionKind:  req.ActionKind,
			Summary:     req.Summary,
			NormX:       req.NormX,
			NormY:       req.NormY,
			TimestampMs: time.Now().UnixMilli(),
		})
		writeJSON(w, http.StatusOK, map[string]any{"ok": true})
	})

	var tlsSrv *http.Server
	var httpsPort int
	var httpsLANBase string
	if certFile, keyFile, tlsErr := apps.EnsureLocalTLSCert(daemon.HomeDir(), lanhub.DetectLANIPv4s()); tlsErr == nil {
		if ts, hp, sErr := apps.StartCompanionTLSServer(*host, actualPort+1, mux, certFile, keyFile); sErr == nil && hp > 0 {
			tlsSrv = ts
			httpsPort = hp
			httpsHost := lanIP
			if parsed, pErr := url.Parse(lanBase); pErr == nil && parsed.Hostname() != "" {
				httpsHost = parsed.Hostname()
			}
			httpsLANBase = fmt.Sprintf("https://%s:%d", httpsHost, httpsPort)
			appsSvc.HTTPSLANBase = httpsLANBase
		}
	}
	_ = daemon.WriteInfo(daemon.Info{
		PID:          os.Getpid(),
		Port:         actualPort,
		HTTPSPort:    httpsPort,
		LocalURL:     localBase,
		LANURL:       lanBase,
		HTTPSLANURL:  httpsLANBase,
		WorkspaceDir: absWS,
		Version:      Version,
		StartedAtMs:  time.Now().UnixMilli(),
	})

	fmt.Printf("\n  LanOffice %s is running! (Singleton PID %d)\n", Version, os.Getpid())
	fmt.Printf("  ───────────────────────────────────────────────\n")
	fmt.Printf("  Local Workspace : %s\n", localBase)
	fmt.Printf("  LAN Share URL   : %s (Option B: Case-Isolated)\n", lanBase)
	if httpsLANBase != "" {
		fmt.Printf("  LAN HTTPS Mic   : %s (Secure Context Audio)\n", httpsLANBase)
	}
	fmt.Printf("  Hub State Dir   : %s\n", absWS)
	fmt.Printf("  GenOffice Dist  : %s (%v)\n", *officeDist, officeSvc.AppAvailability())
	fmt.Printf("  Agent Bridge    : %s (%s -> %s, allow-lan=%v)\n", *agentName, *agentAdapter, *opencodeURL, *agentAllowLAN)
	fmt.Printf("  ───────────────────────────────────────────────\n\n")

	srv := &http.Server{Handler: mux, ReadHeaderTimeout: 10 * time.Second}
	sigCh := make(chan os.Signal, 1)
	signal.Notify(sigCh, syscall.SIGINT, syscall.SIGTERM)
	go func() {
		<-sigCh
		ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer cancel()
		if tlsSrv != nil {
			_ = tlsSrv.Shutdown(ctx)
		}
		_ = srv.Shutdown(ctx)
	}()

	if err := srv.Serve(ln); err != nil && !errors.Is(err, http.ErrServerClosed) {
		log.Fatalf("serve: %v", err)
	}
}

func openExistingStudioArtifacts(studioSrv *artifacts.Server, officeStore *office.Store, studioRoot string) {
	openDir := func(full, title string) {
		if _, already := studioSrv.GetByRoot(full); already {
			return
		}
		typ := artifacts.DetectType(full)
		if typ == "" {
			return
		}
		if title == "" {
			title = filepath.Base(full)
		}
		if _, err := studioSrv.Open(artifacts.OpenRequest{
			Root:      full,
			Type:      typ,
			Title:     title,
			SessionID: "lanoffice",
			Create:    false,
		}); err == nil {
			_, _ = studioSrv.SetLANShare(full, true, "editor", false)
		}
	}

	if entries, err := os.ReadDir(studioRoot); err == nil {
		for _, entry := range entries {
			if !entry.IsDir() || strings.HasPrefix(entry.Name(), ".") {
				continue
			}
			openDir(filepath.Join(studioRoot, entry.Name()), entry.Name())
		}
	}
	if officeStore != nil {
		for _, m := range officeStore.ListStudioMounts() {
			openDir(m.Root, m.Title)
		}
	}
}

func seedStarterWorkspace(officeStore *office.Store, studioSrv *artifacts.Server, studioRoot string) {
	if cwd, err := os.Getwd(); err == nil {
		benchDoc := filepath.Join(cwd, "docs", "benchmark", "strict-word", "complex_torture_test.docx")
		if _, err := os.Stat(benchDoc); err == nil {
			_, _ = officeStore.ImportLocalPath(benchDoc, "LanOffice Sample")
		}
	}
	if len(officeStore.List()) == 0 {
		_, _ = officeStore.CreateNew(office.KindDocs, "Team Weekly Report Template", "LanOffice")
	}
	_, _ = officeStore.CreateNew(office.KindPDF, "LanOffice_PDF_Review_Sample", "LanOffice")
	wbDir := filepath.Join(studioRoot, "welcome-whiteboard")
	if _, err := os.Stat(wbDir); os.IsNotExist(err) {
		if _, err := studioSrv.Open(artifacts.OpenRequest{
			Root:      wbDir,
			Type:      artifacts.TypeWhiteboard,
			Title:     "LAN Brainstorming Whiteboard",
			SessionID: "lanoffice",
			Create:    true,
		}); err == nil {
			_, _ = studioSrv.SetLANShare(wbDir, true, "editor", false)
		}
	}
}

// reorderFlagsFirst allows POSIX-style flag placement anywhere in args (before or after positional args).
func reorderFlagsFirst(args []string, boolFlags map[string]bool) []string {
	var flags, pos []string
	for i := 0; i < len(args); i++ {
		a := args[i]
		if a == "--" {
			pos = append(pos, args[i:]...)
			break
		}
		if strings.HasPrefix(a, "-") && len(a) > 1 {
			flags = append(flags, a)
			name := strings.TrimLeft(a, "-")
			if eq := strings.IndexByte(name, '='); eq >= 0 {
				continue
			}
			if !boolFlags[name] && i+1 < len(args) {
				i++
				flags = append(flags, args[i])
			}
		} else {
			pos = append(pos, a)
		}
	}
	return append(flags, pos...)
}

func runOpen(args []string) {
	fs := flag.NewFlagSet("open", flag.ExitOnError)
	server := fs.String("server", "", "Running LanOffice server URL (auto-discovered from ~/.lanoffice/daemon.json)")
	author := fs.String("author", "CLI", "Author name")
	inPlace := fs.Bool("in-place", true, "Mount file in-place inside its workspace directory (default true)")
	copyMode := fs.Bool("copy", false, "Copy file into LanOffice default hub instead of mounting in-place")
	workDir := fs.String("dir", "", "Workspace directory bound to this file (defaults to cwd if parent of file, else file's dir)")
	parentSession := fs.String("session", "", "Optional OpenCode case session ID (ses_xxx) available for --fork")
	_ = fs.Parse(reorderFlagsFirst(args, map[string]bool{"in-place": true, "copy": true}))
	if fs.NArg() < 1 {
		fmt.Fprintln(os.Stderr, "usage: lanoffice open [--dir DIR] [--session SES_ID] [--copy] [--server URL] <file.docx|pdf|pptx|xlsx>")
		os.Exit(1)
	}
	srvURL := daemon.DiscoverServerURL(*server)
	abs, err := filepath.Abs(fs.Arg(0))
	if err != nil {
		log.Fatal(err)
	}
	wd := strings.TrimSpace(*workDir)
	if wd != "" {
		if absWD, err := filepath.Abs(wd); err == nil {
			wd = absWD
		}
	} else {
		if cwd, err := os.Getwd(); err == nil && strings.HasPrefix(abs, cwd+string(os.PathSeparator)) {
			wd = cwd
		} else {
			wd = filepath.Dir(abs)
		}
	}
	useInPlace := *inPlace && !*copyMode
	rec := postJSON(srvURL+"/api/office/files/import", map[string]any{
		"path":              abs,
		"author":            *author,
		"in_place":          useInPlace,
		"work_dir":          wd,
		"parent_session_id": strings.TrimSpace(*parentSession),
	})
	st := getJSON(srvURL + "/api/v1/status")
	lanBase, _ := st["lan_url"].(string)
	if lanBase == "" {
		lanBase = srvURL
	}
	kind, _ := rec["kind"].(string)
	id, _ := rec["id"].(string)
	wsID, _ := rec["workspace_id"].(string)
	wsName, _ := rec["workspace_name"].(string)
	wsShare := ""
	if wsList := getJSON(srvURL + "/api/v1/workspaces"); wsList != nil {
		if items, ok := wsList["workspaces"].([]any); ok {
			for _, raw := range items {
				if m, ok := raw.(map[string]any); ok && m["id"] == wsID {
					wsShare, _ = m["share_url"].(string)
				}
			}
		}
	}
	path := fmt.Sprintf("/office/%s/?doc=%s", kind, id)
	fmt.Printf("Opened    : %v (in_place=%v)\nWorkspace : %s (%s)\nPath      : %v\nLocal     : %s%s\nLAN Doc   : %s%s\n", rec["name"], rec["in_place"], wsName, wsID, rec["path"], srvURL, path, lanBase, path)
	if wsShare != "" {
		fmt.Printf("LAN WS    : %s\n", wsShare)
	}
	fmt.Printf("RoomID    : %v\n", rec["room_id"])
}

func runUnmount(args []string) {
	fs := flag.NewFlagSet("unmount", flag.ExitOnError)
	server := fs.String("server", "", "Running LanOffice server URL (auto-discovered)")
	_ = fs.Parse(reorderFlagsFirst(args, nil))
	if fs.NArg() < 1 {
		fmt.Fprintln(os.Stderr, "usage: lanoffice unmount <file-or-studio-id>")
		os.Exit(1)
	}
	srvURL := daemon.DiscoverServerURL(*server)
	kind, id := resolveRemoteTarget(srvURL, fs.Arg(0))
	if kind == "studio" {
		_ = postJSON(fmt.Sprintf("%s/api/v1/studio/items/%s/unmount", srvURL, id), map[string]any{})
	} else {
		_ = postJSON(fmt.Sprintf("%s/api/office/files/%s/unmount", srvURL, id), map[string]any{})
	}
	fmt.Printf("Unmounted %s (%s)\n", id, kind)
}

func runNew(args []string) {
	fs := flag.NewFlagSet("new", flag.ExitOnError)
	server := fs.String("server", "", "Running LanOffice server URL (auto-discovered)")
	workDir := fs.String("dir", "", "Optional case workspace directory to create the file/artifact inside")
	_ = fs.Parse(reorderFlagsFirst(args, nil))
	if fs.NArg() < 2 {
		fmt.Fprintln(os.Stderr, "usage: lanoffice new [--dir DIR] <docx|pdf|pptx|xlsx|doc|sheet|slide|design|whiteboard|canvas|design-system> <title>")
		os.Exit(1)
	}
	srvURL := daemon.DiscoverServerURL(*server)
	kind := strings.ToLower(fs.Arg(0))
	title := strings.Join(fs.Args()[1:], " ")
	wd := strings.TrimSpace(*workDir)
	if wd != "" {
		if absWD, err := filepath.Abs(wd); err == nil {
			wd = absWD
		}
	}
	st := getJSON(srvURL + "/api/v1/status")
	lanBase, _ := st["lan_url"].(string)
	if lanBase == "" {
		lanBase = srvURL
	}
	lookupWS := func(wsID string) string {
		if wsID == "" {
			return ""
		}
		wss := getJSON(srvURL + "/api/v1/workspaces")
		if arr, ok := wss["workspaces"].([]any); ok {
			for _, raw := range arr {
				if m, ok := raw.(map[string]any); ok {
					if idStr, _ := m["id"].(string); idStr == wsID {
						s, _ := m["share_url"].(string)
						return s
					}
				}
			}
		}
		return ""
	}
	printOfficeCreated := func(appPath string, rec map[string]any) {
		wsID, _ := rec["workspace_id"].(string)
		fmt.Printf("Created   : %v\nID        : %v\nWorkspace : %v (%v)\nPath      : %v\nLAN Doc   : %s/office/%s/?doc=%v\n",
			rec["name"], rec["id"], rec["workspace_name"], wsID, rec["path"], lanBase, appPath, rec["id"])
		if wsShare := lookupWS(wsID); wsShare != "" {
			fmt.Printf("LAN WS    : %s\n", wsShare)
		}
	}
	switch kind {
	case "docx", "word":
		rec := postJSON(srvURL+"/api/office/files/create", map[string]any{"kind": "docs", "title": title, "work_dir": wd})
		printOfficeCreated("docs", rec)
	case "pdf":
		rec := postJSON(srvURL+"/api/office/files/create", map[string]any{"kind": "pdf", "title": title, "work_dir": wd})
		printOfficeCreated("pdf", rec)
	case "pptx", "ppt":
		rec := postJSON(srvURL+"/api/office/files/create", map[string]any{"kind": "slides", "title": title, "work_dir": wd})
		printOfficeCreated("slides", rec)
	case "xlsx", "excel":
		rec := postJSON(srvURL+"/api/office/files/create", map[string]any{"kind": "sheets", "title": title, "work_dir": wd})
		printOfficeCreated("sheets", rec)
	default:
		mapType := map[string]string{"doc": "docs", "docs": "docs", "sheet": "sheets", "sheets": "sheets", "slide": "slides", "slides": "slides", "design": "design", "whiteboard": "whiteboard", "wb": "whiteboard", "canvas": "canvas", "velvet": "canvas", "design-system": "design-system"}
		t := mapType[kind]
		if t == "" {
			log.Fatalf("unknown kind %q", kind)
		}
		rec := postJSON(srvURL+"/api/v1/studio/create", map[string]any{"type": t, "title": title, "work_dir": wd})
		fmt.Printf("Created   : %v (%s)\nID        : %v\nWorkspace : %v (%v)\nRoot      : %v\nLAN URL   : %v\n", rec["title"], t, rec["id"], rec["workspace_name"], rec["workspace_id"], rec["root"], rec["lan_url"])
		if wsURL, _ := rec["workspace_share_url"].(string); wsURL != "" {
			fmt.Printf("LAN WS    : %s\n", wsURL)
		}
	}
}

func runList(args []string) {
	fs := flag.NewFlagSet("list", flag.ExitOnError)
	server := fs.String("server", "", "Running LanOffice server URL (auto-discovered)")
	_ = fs.Parse(reorderFlagsFirst(args, nil))
	srvURL := daemon.DiscoverServerURL(*server)
	wss := getJSON(srvURL + "/api/v1/workspaces")
	off := getJSON(srvURL + "/api/office/files")
	stu := getJSON(srvURL + "/api/v1/studio/list")
	b, _ := json.MarshalIndent(map[string]any{
		"workspaces": wss["workspaces"],
		"office":     off["files"],
		"studio":     stu["artifacts"],
	}, "", "  ")
	fmt.Println(string(b))
}

func runStatus(args []string) {
	fs := flag.NewFlagSet("status", flag.ExitOnError)
	server := fs.String("server", "", "Running LanOffice server URL (auto-discovered)")
	_ = fs.Parse(reorderFlagsFirst(args, nil))
	srvURL := daemon.DiscoverServerURL(*server)
	st := getJSON(srvURL + "/api/v1/status")
	b, _ := json.MarshalIndent(st, "", "  ")
	fmt.Println(string(b))
}

// resolveRemoteTarget resolves <file-or-id> against Strict Office files first, then Artifacts Studio projects.
func resolveRemoteTarget(server, ref string) (kind string, id string) {
	ref = strings.TrimSpace(ref)
	if ref == "" {
		log.Fatal("missing <file-or-id> argument")
	}
	if _, err := os.Stat(ref); err == nil {
		if abs, err := filepath.Abs(ref); err == nil {
			ref = abs
		}
	}
	base := strings.TrimRight(server, "/")
	if resp, err := http.Get(fmt.Sprintf("%s/api/office/resolve?ref=%s", base, url.QueryEscape(ref))); err == nil {
		defer resp.Body.Close()
		var out map[string]any
		_ = json.NewDecoder(resp.Body).Decode(&out)
		if resp.StatusCode < 400 {
			if fid, _ := out["id"].(string); fid != "" {
				return "office", fid
			}
		}
	}
	if resp, err := http.Get(fmt.Sprintf("%s/api/v1/studio/resolve?ref=%s", base, url.QueryEscape(ref))); err == nil {
		defer resp.Body.Close()
		var out map[string]any
		_ = json.NewDecoder(resp.Body).Decode(&out)
		if resp.StatusCode < 400 {
			if sid, _ := out["id"].(string); sid != "" {
				return "studio", sid
			}
		}
	}
	log.Fatalf("target %q not found in running LanOffice server (%s)", ref, server)
	return "", ""
}

func runCheck(args []string) {
	fs := flag.NewFlagSet("check", flag.ExitOnError)
	server := fs.String("server", "", "Running LanOffice server URL (auto-discovered)")
	since := fs.Int("since", -1, "Compare against specific file version (defaults to reader watermark or v1)")
	commentSince := fs.Int("comment-since", -1, "Compare against specific comment sequence")
	reader := fs.String("reader", "", "Reader/session identifier for independent change watermarks")
	asJSON := fs.Bool("json", false, "Output structured JSON")
	_ = fs.Parse(reorderFlagsFirst(args, map[string]bool{"json": true}))
	if fs.NArg() < 1 {
		fmt.Fprintln(os.Stderr, "usage: lanoffice check [--reader SESSION_ID] [--since VER] [--json] <file-or-studio-id>")
		os.Exit(1)
	}
	srvURL := daemon.DiscoverServerURL(*server)
	kind, id := resolveRemoteTarget(srvURL, fs.Arg(0))
	q := url.Values{}
	if *since >= 0 {
		q.Set("since", fmt.Sprintf("%d", *since))
	}
	if *commentSince >= 0 {
		q.Set("comment_since", fmt.Sprintf("%d", *commentSince))
	}
	if strings.TrimSpace(*reader) != "" {
		q.Set("reader", strings.TrimSpace(*reader))
	}
	u := fmt.Sprintf("%s/api/office/files/%s/check?%s", srvURL, id, q.Encode())
	if kind == "studio" {
		u = fmt.Sprintf("%s/api/v1/studio/items/%s/check?%s", srvURL, id, q.Encode())
	}
	res := getJSON(u)
	if *asJSON {
		b, _ := json.MarshalIndent(res, "", "  ")
		fmt.Println(string(b))
		return
	}
	if line, _ := res["summary_line"].(string); line != "" {
		fmt.Println(line)
		return
	}
	b, _ := json.MarshalIndent(res, "", "  ")
	fmt.Println(string(b))
}

func runDelta(args []string) {
	fs := flag.NewFlagSet("delta", flag.ExitOnError)
	server := fs.String("server", "", "Running LanOffice server URL (auto-discovered)")
	since := fs.Int("since", -1, "Compare against specific file version")
	commentSince := fs.Int("comment-since", -1, "Compare against specific comment sequence")
	reader := fs.String("reader", "", "Reader/session identifier for independent change watermarks")
	scope := fs.String("scope", "all", "Delta scope: all | comments | docx-comments | body")
	markRead := fs.Bool("mark-read", false, "Advance the reader's watermark to the latest version and comment sequence")
	asJSON := fs.Bool("json", false, "Output structured JSON")
	_ = fs.Parse(reorderFlagsFirst(args, map[string]bool{"mark-read": true, "json": true}))
	if fs.NArg() < 1 {
		fmt.Fprintln(os.Stderr, "usage: lanoffice delta [--reader SESSION_ID] [--scope all|comments|docx-comments|body] [--mark-read] [--json] <file-or-studio-id>")
		os.Exit(1)
	}
	srvURL := daemon.DiscoverServerURL(*server)
	kind, id := resolveRemoteTarget(srvURL, fs.Arg(0))
	q := url.Values{}
	if *since >= 0 {
		q.Set("since", fmt.Sprintf("%d", *since))
	}
	if *commentSince >= 0 {
		q.Set("comment_since", fmt.Sprintf("%d", *commentSince))
	}
	if strings.TrimSpace(*reader) != "" {
		q.Set("reader", strings.TrimSpace(*reader))
	}
	if strings.TrimSpace(*scope) != "" {
		q.Set("scope", strings.TrimSpace(*scope))
	}
	if *markRead {
		q.Set("mark_read", "1")
	}
	u := fmt.Sprintf("%s/api/office/files/%s/delta?%s", srvURL, id, q.Encode())
	if kind == "studio" {
		u = fmt.Sprintf("%s/api/v1/studio/items/%s/delta?%s", srvURL, id, q.Encode())
	}
	res := getJSON(u)
	if *asJSON {
		b, _ := json.MarshalIndent(res, "", "  ")
		fmt.Println(string(b))
		return
	}
	b, _ := json.MarshalIndent(res, "", "  ")
	fmt.Println(string(b))
}

func runInspect(args []string) {
	fs := flag.NewFlagSet("inspect", flag.ExitOnError)
	server := fs.String("server", "", "Running LanOffice server URL (auto-discovered)")
	query := fs.String("query", "", "Keyword or clause number to search (returns matching paragraphs ±1 context)")
	para := fs.String("para", "", "1-based paragraph index or range (e.g. 12 or 10-20)")
	docxComments := fs.Bool("docx-comments", false, "Include native Word word/comments.xml entries")
	comments := fs.Bool("comments", false, "Include internal LAN collaborative comments")
	_ = fs.Parse(reorderFlagsFirst(args, map[string]bool{"docx-comments": true, "comments": true}))
	if fs.NArg() < 1 {
		fmt.Fprintln(os.Stderr, "usage: lanoffice inspect [--query KEYWORD] [--para START-END] [--docx-comments] [--comments] <file-or-studio-id>")
		os.Exit(1)
	}
	srvURL := daemon.DiscoverServerURL(*server)
	kind, id := resolveRemoteTarget(srvURL, fs.Arg(0))
	q := url.Values{}
	if strings.TrimSpace(*query) != "" {
		q.Set("query", strings.TrimSpace(*query))
	}
	if strings.TrimSpace(*para) != "" {
		q.Set("para", strings.TrimSpace(*para))
	}
	if *docxComments {
		q.Set("docx_comments", "1")
	}
	if *comments {
		q.Set("comments", "1")
	}
	u := fmt.Sprintf("%s/api/office/files/%s/inspect?%s", srvURL, id, q.Encode())
	if kind == "studio" {
		u = fmt.Sprintf("%s/api/v1/studio/items/%s/inspect?%s", srvURL, id, q.Encode())
	}
	res := getJSON(u)
	b, _ := json.MarshalIndent(res, "", "  ")
	fmt.Println(string(b))
}

func runAgentAct(args []string) {
	fs := flag.NewFlagSet("agent-act", flag.ExitOnError)
	server := fs.String("server", "", "Running LanOffice server URL (auto-discovered)")
	roomID := fs.String("room", "", "Target LAN room ID (e.g. office-<id>)")
	actor := fs.String("actor", "✦ AI Agent", "Agent display name")
	phase := fs.String("phase", "act", "start | move | act | done")
	summary := fs.String("summary", "Reviewing document", "Action badge text")
	_ = fs.Parse(reorderFlagsFirst(args, nil))
	if *roomID == "" {
		log.Fatal("--room is required")
	}
	srvURL := daemon.DiscoverServerURL(*server)
	res := postJSON(srvURL+"/api/v1/rooms/agent-act", map[string]any{
		"room_id":    *roomID,
		"actor_name": *actor,
		"phase":      *phase,
		"summary":    *summary,
	})
	b, _ := json.Marshal(res)
	fmt.Println(string(b))
}

func runCapture(args []string) {
	fs := flag.NewFlagSet("capture", flag.ExitOnError)
	server := fs.String("server", "", "Running LanOffice server URL (auto-discovered)")
	outPath := fs.String("out", "", "Output PNG file path (defaults to ./lanoffice_preview.png in cwd)")
	width := fs.Int("width", 1440, "Viewport width in CSS pixels")
	height := fs.Int("height", 960, "Viewport height in CSS pixels")
	waitMs := fs.Int("wait", 900, "Extra settle delay in ms after load")
	fullPage := fs.Bool("full-page", false, "Capture full scroll height (auto-enabled for Design artboards and HTML files)")
	editorMode := fs.Bool("editor", false, "For Design artifacts, capture the full Studio editor UI instead of the clean artboard HTML")
	artboard := fs.String("artboard", "Main.html", "Artboard filename under project/ when capturing a Design artifact")
	timeoutSec := fs.Int("timeout", 25, "Max seconds to wait for render and screenshot")
	_ = fs.Parse(reorderFlagsFirst(args, map[string]bool{"full-page": true, "editor": true}))
	if fs.NArg() < 1 {
		fmt.Fprintln(os.Stderr, "usage: lanoffice capture [--out path.png] [--width 1440] [--height 960] [--full-page] [--editor] [--artboard Main.html] <file|id|url>")
		os.Exit(1)
	}
	explicitFullPage := false
	fs.Visit(func(f *flag.Flag) {
		if f.Name == "full-page" {
			explicitFullPage = true
		}
	})

	ref := strings.TrimSpace(fs.Arg(0))
	targetURL := ""
	autoFullPage := false

	switch {
	case strings.HasPrefix(ref, "http://"), strings.HasPrefix(ref, "https://"), strings.HasPrefix(ref, "file://"):
		targetURL = ref
	default:
		if st, err := os.Stat(ref); err == nil && !st.IsDir() {
			ext := strings.ToLower(filepath.Ext(ref))
			if ext == ".html" || ext == ".htm" {
				if abs, err := filepath.Abs(ref); err == nil {
					targetURL = (&url.URL{Scheme: "file", Path: abs}).String()
					autoFullPage = true
				}
			}
		}
	}

	if targetURL == "" {
		srvURL := daemon.DiscoverServerURL(*server)
		kind, id := resolveRemoteTarget(srvURL, ref)
		if kind == "office" {
			off := getJSON(srvURL + "/api/office/files")
			if arr, ok := off["files"].([]any); ok {
				for _, raw := range arr {
					if m, ok := raw.(map[string]any); ok {
						if mid, _ := m["id"].(string); mid == id {
							appKind, _ := m["kind"].(string)
							if appKind == "" {
								appKind = "docs"
							}
							targetURL = fmt.Sprintf("%s/office/%s/?doc=%s", srvURL, appKind, id)
							break
						}
					}
				}
			}
		} else {
			stu := getJSON(srvURL + "/api/v1/studio/list")
			if arr, ok := stu["artifacts"].([]any); ok {
				for _, raw := range arr {
					if m, ok := raw.(map[string]any); ok {
						mid, _ := m["id"].(string)
						aid, _ := m["artifact_id"].(string)
						if mid == id || aid == id {
							typ, _ := m["type"].(string)
							root, _ := m["root"].(string)
							if typ == "design" && !*editorMode && root != "" {
								ab := filepath.Join(root, "project", filepath.Base(*artboard))
								if st, err := os.Stat(ab); err == nil && !st.IsDir() {
									targetURL = (&url.URL{Scheme: "file", Path: ab}).String()
									autoFullPage = true
								}
							}
							if targetURL == "" {
								if u, _ := m["url"].(string); u != "" {
									targetURL = u
								} else if op, _ := m["open_path"].(string); op != "" {
									targetURL = srvURL + op
								}
							}
							if typ == "canvas" && !*editorMode && targetURL != "" {
								if strings.Contains(targetURL, "?") {
									targetURL += "&capture=1"
								} else {
									targetURL += "?capture=1"
								}
							}
							break
						}
					}
				}
			}
		}
	}
	if targetURL == "" {
		log.Fatalf("could not resolve capture target %q", ref)
	}

	dest := strings.TrimSpace(*outPath)
	if dest == "" {
		cwd, _ := os.Getwd()
		dest = filepath.Join(cwd, "lanoffice_preview.png")
	}
	useFullPage := *fullPage
	if !explicitFullPage && autoFullPage {
		useFullPage = true
	}

	res, err := office.CaptureURL(context.Background(), office.CaptureOptions{
		URL:        targetURL,
		OutPath:    dest,
		Width:      *width,
		Height:     *height,
		WaitMs:     *waitMs,
		FullPage:   useFullPage,
		TimeoutSec: *timeoutSec,
	})
	if err != nil {
		log.Fatalf("capture failed: %v", err)
	}
	fmt.Printf("Captured  : %s (%dx%d, %.1f KB)\nSource    : %s\n", res.OutPath, res.Width, res.Height, float64(res.Bytes)/1024.0, res.URL)
}

func resolveCanvasRoot(serverFlag, ref string) string {
	ref = strings.TrimSpace(ref)
	if ref == "" {
		log.Fatal("missing <canvas-dir-or-id> argument")
	}
	if st, err := os.Stat(ref); err == nil && st.IsDir() {
		abs, _ := filepath.Abs(ref)
		if canvascore.IsCanvasFolder(abs) {
			return abs
		}
	}
	srvURL := daemon.DiscoverServerURL(serverFlag)
	stu := getJSON(srvURL + "/api/v1/studio/list")
	if arr, ok := stu["artifacts"].([]any); ok {
		for _, raw := range arr {
			if m, ok := raw.(map[string]any); ok {
				mid, _ := m["id"].(string)
				aid, _ := m["artifact_id"].(string)
				root, _ := m["root"].(string)
				if (mid == ref || aid == ref || filepath.Base(root) == ref) && root != "" {
					return root
				}
			}
		}
	}
	log.Fatalf("canvas target %q not found (pass artifact ID or folder path containing db/canvas/meta.json)", ref)
	return ""
}

func runCanvas(args []string) {
	if len(args) < 1 {
		fmt.Fprintln(os.Stderr, "usage: lanoffice canvas <summary|layout|briefing|timeline|lint|export-svg> [--replace] [--fix] [--out file.svg] <canvas-id-or-dir> [spec-json]")
		os.Exit(1)
	}
	op := strings.ToLower(strings.TrimSpace(args[0]))
	fs := flag.NewFlagSet("canvas "+op, flag.ExitOnError)
	server := fs.String("server", "", "Running LanOffice server URL")
	replace := fs.Bool("replace", false, "Replace existing canvas shapes instead of appending")
	fix := fs.Bool("fix", false, "Auto-fix layout overlaps during lint")
	outPath := fs.String("out", "", "Output path for export-svg")
	_ = fs.Parse(reorderFlagsFirst(args[1:], map[string]bool{"replace": true, "fix": true}))
	if fs.NArg() < 1 {
		fmt.Fprintf(os.Stderr, "usage: lanoffice canvas %s [--replace] [--fix] <canvas-id-or-dir> [spec-json]\n", op)
		os.Exit(1)
	}
	root := resolveCanvasRoot(*server, fs.Arg(0))

	readSpec := func() []byte {
		if fs.NArg() >= 2 {
			arg := strings.TrimSpace(fs.Arg(1))
			if strings.HasPrefix(arg, "@") {
				b, err := os.ReadFile(strings.TrimPrefix(arg, "@"))
				if err != nil {
					log.Fatal(err)
				}
				return b
			}
			return []byte(arg)
		}
		b, err := io.ReadAll(os.Stdin)
		if err != nil || len(bytes.TrimSpace(b)) == 0 {
			log.Fatalf("lanoffice canvas %s requires a JSON spec argument or stdin", op)
		}
		return b
	}

	var res any
	var err error
	switch op {
	case "summary":
		res, err = canvascore.Summarize(root)
	case "layout":
		res, err = canvascore.ApplyLayout(root, readSpec(), *replace)
	case "briefing":
		res, err = canvascore.ApplyBriefing(root, readSpec(), *replace)
	case "timeline":
		res, err = canvascore.ApplyTimeline(root, readSpec(), *replace)
	case "lint":
		res, err = canvascore.LintAndFix(root, *fix)
	case "export-svg", "svg":
		db := artifacts.NewCanvasDbStore(artifacts.NewProjectStore(root))
		svgBytes, serr := canvascore.ExportSVG(db.ReadAllText())
		if serr != nil {
			log.Fatal(serr)
		}
		if strings.TrimSpace(*outPath) != "" {
			if werr := os.WriteFile(strings.TrimSpace(*outPath), svgBytes, 0o644); werr != nil {
				log.Fatal(werr)
			}
			res = map[string]any{"ok": true, "savedTo": *outPath, "bytes": len(svgBytes)}
		} else {
			fmt.Print(string(svgBytes))
			return
		}
	default:
		log.Fatalf("unknown canvas subcommand %q (expected summary, layout, briefing, timeline, lint, or export-svg)", op)
	}
	if err != nil {
		log.Fatal(err)
	}
	b, _ := json.MarshalIndent(res, "", "  ")
	fmt.Println(string(b))
}

func getJSON(u string) map[string]any {
	resp, err := http.Get(u)
	if err != nil {
		log.Fatalf("GET %s: %v", u, err)
	}
	defer resp.Body.Close()
	var out map[string]any
	_ = json.NewDecoder(resp.Body).Decode(&out)
	return out
}

func postJSON(u string, body any) map[string]any {
	raw, _ := json.Marshal(body)
	resp, err := http.Post(u, "application/json", bytes.NewReader(raw))
	if err != nil {
		log.Fatalf("POST %s: %v", u, err)
	}
	defer resp.Body.Close()
	var out map[string]any
	_ = json.NewDecoder(resp.Body).Decode(&out)
	if resp.StatusCode >= 400 {
		log.Fatalf("POST %s failed (%d): %v", u, resp.StatusCode, out)
	}
	return out
}

func writeJSON(w http.ResponseWriter, code int, v any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(code)
	_ = json.NewEncoder(w).Encode(v)
}
