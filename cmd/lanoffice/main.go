package main

import (
	"bytes"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/ZunbaRan/lanoffice/pkg/artifacts"
	"github.com/ZunbaRan/lanoffice/pkg/lanhub"
	"github.com/ZunbaRan/lanoffice/pkg/office"
	"github.com/ZunbaRan/lanoffice/web/hub"
)

const Version = "0.2.0"

func main() {
	if len(os.Args) < 2 {
		usage()
		os.Exit(0)
	}
	sub := os.Args[1]
	switch sub {
	case "serve":
		runServe(os.Args[2:])
	case "open":
		runOpen(os.Args[2:])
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
	case "agent-act":
		runAgentAct(os.Args[2:])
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
  lanoffice serve [flags]          Start the unified LAN server (GenOffice + Artifacts 7-in-1 + 30Hz LAN Collab)
  lanoffice open <file>            Import a local .docx/.pdf/.pptx/.xlsx into the running server and print LAN link
  lanoffice new <kind> <title>     Create a new Office doc (docx|pdf|pptx|xlsx) or Studio artifact (doc|sheet|slide|design|whiteboard)
  lanoffice list                   List all Office files & Artifacts in the running workspace
  lanoffice status                 Show server health, LAN IP, and loaded editors
  lanoffice check <file-or-id>     Lightweight change beacon (CLEAN vs DIRTY) without dumping full text
  lanoffice delta <file-or-id>     Read only changed comments, native .docx annotations, or edited paragraphs
  lanoffice inspect <file-or-id>   Targeted lookup by keyword, paragraph range, or comments
  lanoffice agent-act [flags]      Broadcast a visible AI Agent cursor/activity badge into a LAN room
  lanoffice version                Print version

Run 'lanoffice serve -h' for server flags.
`, Version)
}

func detectLANIP() string {
	ip := lanhub.PrimaryLANIPv4()
	if ip != "" {
		return ip
	}
	return "127.0.0.1"
}

func defaultOfficeDist() string {
	if env := strings.TrimSpace(os.Getenv("LANOFFICE_OFFICE_DIST")); env != "" {
		return env
	}
	// Check relative to executable first, then current working directory, then ~/.lanoffice/office-dist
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
	if home, err := os.UserHomeDir(); err == nil {
		return filepath.Join(home, ".lanoffice", "office-dist")
	}
	return "./web/office-dist"
}

func runServe(args []string) {
	fs := flag.NewFlagSet("serve", flag.ExitOnError)
	port := fs.Int("port", 7890, "HTTP/WebSocket listen port")
	host := fs.String("host", "0.0.0.0", "Listen host (0.0.0.0 exposes to LAN)")
	dir := fs.String("dir", "./workspace", "Workspace directory for Office files & Artifacts")
	officeDist := fs.String("office-dist", defaultOfficeDist(), "Directory holding built GenOffice web renderers (docs, pdf, slides, sheets)")
	rpcBridge := fs.String("rpc-bridge", "", "Optional headless office-bridge URL for stateful Slides/Sheets RPC (e.g. http://127.0.0.1:7891)")
	hostName := fs.String("name", "LanOffice Host", "Host display name in LAN rooms")
	seed := fs.Bool("seed", true, "Seed starter sample documents when workspace is empty")
	agentAdapter := fs.String("agent-adapter", "auto", "Agent bridge adapter: auto | opencode | none")
	opencodeURL := fs.String("opencode-url", "http://127.0.0.1:4096", "Running OpenCode server URL to attach to (e.g. Lawrence's opencode serve)")
	agentName := fs.String("agent-name", "Lawrence", "Display name of the bridged Agent in UI & LAN cursors")
	agentAllowLAN := fs.Bool("agent-allow-lan", false, "Allow LAN colleagues to directly trigger Agent runs (default: host approves)")
	_ = fs.Parse(args)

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

	// Start Artifacts Studio server (also initializes shared lanhub.Hub!)
	studioSrv := artifacts.NewServer(nil, downloadsDir, nil)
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

	// Connect all 7 self-owned Artifacts Studio editors directly to the same OpenCode/Lawrence AgentBridge
	studioSrv.SetAgentName(*agentName)
	studioSrv.SetWatermarksPath(filepath.Join(absWS, ".lanoffice", "studio_watermarks.json"))
	studioSrv.SetWakeHandler(func(ev artifacts.WakeEvent) {
		if !agentBridge.Enabled() {
			return
		}
		studioSrv.EmitAgentStep(ev.ArtifactID, *agentName, "start", fmt.Sprintf("收到 %s 的评论指令，正在处理…", ev.SenderName))
		reply, _, err := agentBridge.RunStudioPrompt(ev.ArtifactID, ev.Root, ev.Prompt, func(step string) {
			studioSrv.EmitAgentStep(ev.ArtifactID, *agentName, "act", step)
		})
		if err != nil {
			if ev.ThreadID != "" {
				_ = studioSrv.ReplyFromAgent(ev.ArtifactID, ev.ThreadID, *agentName, "执行异常："+err.Error(), false)
			}
			studioSrv.EmitAgentStep(ev.ArtifactID, *agentName, "done", "执行失败")
			return
		}
		if ev.ThreadID != "" {
			_ = studioSrv.ReplyFromAgent(ev.ArtifactID, ev.ThreadID, *agentName, reply, false)
		} else {
			studioSrv.EmitAgentStep(ev.ArtifactID, *agentName, "done", "已完成处理")
		}
	})

	// Auto-open existing studio artifacts on disk
	openExistingStudioArtifacts(studioSrv, studioRoot)

	// Optional starter seed when workspace is completely empty
	if *seed && len(officeStore.List()) == 0 {
		seedStarterWorkspace(officeStore, studioSrv, studioRoot)
	}

	lanIP := detectLANIP()
	localBase := fmt.Sprintf("http://127.0.0.1:%d", *port)
	lanBase := fmt.Sprintf("http://%s:%d", lanIP, *port)

	mux := http.NewServeMux()

	// 1. Unified Hub UI at "/"
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/" || r.URL.Path == "/index.html" {
			w.Header().Set("Content-Type", "text/html; charset=utf-8")
			w.Header().Set("Cache-Control", "no-store")
			_, _ = w.Write([]byte(hub.IndexHTML))
			return
		}
		// Delegate studio artifact paths: loopback host uses LoopbackHandler (owner); LAN guests use LANHandler (/s/<token>)
		hostOnly := r.Host
		if h, _, err := net.SplitHostPort(r.Host); err == nil {
			hostOnly = h
		}
		if hostOnly == "127.0.0.1" || hostOnly == "localhost" || hostOnly == "::1" {
			studioSrv.LoopbackHandler(*port).ServeHTTP(w, r)
			return
		}
		studioSrv.LANHandler(*port).ServeHTTP(w, r)
	})

	// 2. Shared lanhub WebSocket & Collab Overlay SDK
	lanHandler := lanHub.Handler()
	mux.Handle("/_lan/", lanHandler)
	mux.Handle("/rooms", lanHandler)
	mux.Handle("/rooms/", lanHandler)

	// 3. GenOffice Strict Office SPAs + REST API + optional RPC proxy + OpenCode/Lawrence Agent Bridge
	officeSvc.RegisterRoutes(mux)
	agentBridge.RegisterRoutes(mux)

	// 4. Unified Workspace Control API (/api/v1/...) for Hub UI, CLI & AI Agents
	mux.HandleFunc("/api/v1/status", func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, http.StatusOK, map[string]any{
			"ok":           true,
			"version":      Version,
			"workspace":    absWS,
			"local_url":    localBase,
			"lan_url":      lanBase,
			"lan_ips":      lanhub.DetectLANIPv4s(),
			"port":         *port,
			"office_apps":  officeSvc.AppAvailability(),
			"office_count": len(officeStore.List()),
			"studio_count": len(studioSrv.ListOpen()),
			"rooms":        lanHub.ListRooms(""),
		})
	})

	mux.HandleFunc("/api/v1/studio/resolve", func(w http.ResponseWriter, r *http.Request) {
		openExistingStudioArtifacts(studioSrv, studioRoot)
		ref := r.URL.Query().Get("ref")
		art, ok := studioSrv.ResolveRef(ref)
		if !ok {
			writeJSON(w, http.StatusNotFound, map[string]any{"error": "studio artifact not found"})
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{
			"id":    art.ID,
			"token": art.Token,
			"type":  art.Type,
			"title": artifacts.ReadIndexTitle(art.Root, art.Type),
			"root":  art.Root,
		})
	})

	mux.HandleFunc("/api/v1/studio/items/", func(w http.ResponseWriter, r *http.Request) {
		openExistingStudioArtifacts(studioSrv, studioRoot)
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
		default:
			writeJSON(w, http.StatusNotFound, map[string]any{"error": "unknown studio action"})
		}
	})

	mux.HandleFunc("/api/v1/studio/list", func(w http.ResponseWriter, r *http.Request) {
		openExistingStudioArtifacts(studioSrv, studioRoot)
		items := studioSrv.ListOpen()
		out := make([]map[string]any, 0, len(items))
		for _, it := range items {
			openPath := fmt.Sprintf("/%s/%s/", it.Type, it.Token)
			shareInfo, _ := studioSrv.GetLANShare(it.Root)
			if !shareInfo.Enabled {
				shareInfo, _ = studioSrv.SetLANShare(it.Root, true, "editor", false)
			}
			lanLink := fmt.Sprintf("%s%s", lanBase, openPath)
			if shareInfo.Token != "" {
				lanLink = fmt.Sprintf("%s/s/%s", lanBase, shareInfo.Token)
			}
			rel, _ := filepath.Rel(absWS, it.Root)
			out = append(out, map[string]any{
				"id":        it.Token,
				"type":      it.Type,
				"title":     it.Title,
				"root":      it.Root,
				"root_rel":  rel,
				"open_path": openPath,
				"url":       localBase + openPath,
				"lan_url":   lanLink,
			})
		}
		writeJSON(w, http.StatusOK, map[string]any{"artifacts": out})
	})

	mux.HandleFunc("/api/v1/studio/create", func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			writeJSON(w, http.StatusMethodNotAllowed, map[string]any{"error": "method not allowed"})
			return
		}
		var req struct {
			Type  string `json:"type"`
			Title string `json:"title"`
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
		shareInfo, _ := studioSrv.SetLANShare(artDir, true, "editor", false)
		openPath := fmt.Sprintf("/%s/%s/", res.Type, res.Token)
		lanLink := lanBase + openPath
		if shareInfo.Token != "" {
			lanLink = fmt.Sprintf("%s/s/%s", lanBase, shareInfo.Token)
		}
		writeJSON(w, http.StatusCreated, map[string]any{
			"id":        res.Token,
			"type":      res.Type,
			"title":     res.Title,
			"root":      res.Root,
			"open_path": openPath,
			"url":       localBase + openPath,
			"lan_url":   lanLink,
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

	addr := fmt.Sprintf("%s:%d", *host, *port)
	ln, err := net.Listen("tcp", addr)
	if err != nil {
		log.Fatalf("listen %s: %v", addr, err)
	}
	fmt.Printf("\n  LanOffice %s is running!\n", Version)
	fmt.Printf("  ───────────────────────────────────────────────\n")
	fmt.Printf("  Local Workspace : %s\n", localBase)
	fmt.Printf("  LAN Share URL   : %s\n", lanBase)
	fmt.Printf("  Workspace Dir   : %s\n", absWS)
	fmt.Printf("  GenOffice Dist  : %s (%v)\n", *officeDist, officeSvc.AppAvailability())
	fmt.Printf("  Agent Bridge    : %s (%s -> %s, allow-lan=%v)\n", *agentName, *agentAdapter, *opencodeURL, *agentAllowLAN)
	fmt.Printf("  ───────────────────────────────────────────────\n\n")

	srv := &http.Server{Handler: mux}
	log.Fatal(srv.Serve(ln))
}

func openExistingStudioArtifacts(studioSrv *artifacts.Server, studioRoot string) {
	entries, err := os.ReadDir(studioRoot)
	if err != nil {
		return
	}
	for _, entry := range entries {
		if !entry.IsDir() || strings.HasPrefix(entry.Name(), ".") {
			continue
		}
		full := filepath.Join(studioRoot, entry.Name())
		if _, already := studioSrv.GetByRoot(full); already {
			continue
		}
		typ := artifacts.DetectType(full)
		if typ == "" {
			continue
		}
		if _, err := studioSrv.Open(artifacts.OpenRequest{
			Root:      full,
			Type:      typ,
			Title:     entry.Name(),
			SessionID: "lanoffice",
			Create:    false,
		}); err == nil {
			_, _ = studioSrv.SetLANShare(full, true, "editor", false)
		}
	}
}

func seedStarterWorkspace(officeStore *office.Store, studioSrv *artifacts.Server, studioRoot string) {
	// If the repo benchmark complex_torture_test.docx is nearby, copy it in as a showcase!
	if cwd, err := os.Getwd(); err == nil {
		benchDoc := filepath.Join(cwd, "docs", "benchmark", "strict-word", "complex_torture_test.docx")
		if _, err := os.Stat(benchDoc); err == nil {
			_, _ = officeStore.ImportLocalPath(benchDoc, "LanOffice 示例")
		}
	}
	if len(officeStore.List()) == 0 {
		_, _ = officeStore.CreateNew(office.KindDocs, "团队协作周报模板", "LanOffice")
	}
	_, _ = officeStore.CreateNew(office.KindPDF, "LanOffice_PDF_审阅示例", "LanOffice")
	// Also seed one lightweight Whiteboard artifact
	wbDir := filepath.Join(studioRoot, "welcome-whiteboard")
	if _, err := os.Stat(wbDir); os.IsNotExist(err) {
		if _, err := studioSrv.Open(artifacts.OpenRequest{
			Root:      wbDir,
			Type:      artifacts.TypeWhiteboard,
			Title:     "局域网头脑风暴白板",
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
	server := fs.String("server", "http://127.0.0.1:7890", "Running LanOffice server URL")
	author := fs.String("author", "CLI", "Author name")
	inPlace := fs.Bool("in-place", false, "Mount file in-place without copying out of its workspace directory (ideal for Lawrence thread workspaces)")
	workDir := fs.String("dir", "", "Optional working directory bound to this document for OpenCode sessions (defaults to file's parent dir)")
	parentSession := fs.String("session", "", "Optional OpenCode case session ID (ses_xxx) available for --fork")
	_ = fs.Parse(reorderFlagsFirst(args, map[string]bool{"in-place": true}))
	if fs.NArg() < 1 {
		fmt.Fprintln(os.Stderr, "usage: lanoffice open [--in-place] [--dir DIR] [--session SES_ID] [--server URL] <file.docx|pdf|pptx|xlsx>")
		os.Exit(1)
	}
	abs, err := filepath.Abs(fs.Arg(0))
	if err != nil {
		log.Fatal(err)
	}
	wd := strings.TrimSpace(*workDir)
	if wd != "" {
		if absWD, err := filepath.Abs(wd); err == nil {
			wd = absWD
		}
	}
	rec := postJSON(*server+"/api/office/files/import", map[string]any{
		"path":              abs,
		"author":            *author,
		"in_place":          *inPlace,
		"work_dir":          wd,
		"parent_session_id": strings.TrimSpace(*parentSession),
	})
	st := getJSON(*server + "/api/v1/status")
	lanBase, _ := st["lan_url"].(string)
	if lanBase == "" {
		lanBase = *server
	}
	kind, _ := rec["kind"].(string)
	id, _ := rec["id"].(string)
	path := fmt.Sprintf("/office/%s/?doc=%s", kind, id)
	fmt.Printf("Opened : %v (in_place=%v)\nPath   : %v\nLocal  : %s%s\nLAN    : %s%s\nRoomID : %v\n", rec["name"], rec["in_place"], rec["path"], *server, path, lanBase, path, rec["room_id"])
}

func runNew(args []string) {
	fs := flag.NewFlagSet("new", flag.ExitOnError)
	server := fs.String("server", "http://127.0.0.1:7890", "Running LanOffice server URL")
	_ = fs.Parse(args)
	if fs.NArg() < 2 {
		fmt.Fprintln(os.Stderr, "usage: lanoffice new <docx|pdf|pptx|xlsx|doc|sheet|slide|design|whiteboard> <title>")
		os.Exit(1)
	}
	kind := strings.ToLower(fs.Arg(0))
	title := strings.Join(fs.Args()[1:], " ")
	st := getJSON(*server + "/api/v1/status")
	lanBase, _ := st["lan_url"].(string)
	if lanBase == "" {
		lanBase = *server
	}
	switch kind {
	case "docx", "word":
		rec := postJSON(*server+"/api/office/files/create", map[string]any{"kind": "docs", "title": title})
		fmt.Printf("Created: %v\nLAN URL: %s/office/docs/?doc=%v\n", rec["name"], lanBase, rec["id"])
	case "pdf":
		rec := postJSON(*server+"/api/office/files/create", map[string]any{"kind": "pdf", "title": title})
		fmt.Printf("Created: %v\nLAN URL: %s/office/pdf/?doc=%v\n", rec["name"], lanBase, rec["id"])
	case "pptx", "ppt":
		rec := postJSON(*server+"/api/office/files/create", map[string]any{"kind": "slides", "title": title})
		fmt.Printf("Created: %v\nLAN URL: %s/office/slides/?doc=%v\n", rec["name"], lanBase, rec["id"])
	case "xlsx", "excel":
		rec := postJSON(*server+"/api/office/files/create", map[string]any{"kind": "sheets", "title": title})
		fmt.Printf("Created: %v\nLAN URL: %s/office/sheets/?doc=%v\n", rec["name"], lanBase, rec["id"])
	default:
		mapType := map[string]string{"doc": "docs", "docs": "docs", "sheet": "sheets", "sheets": "sheets", "slide": "slides", "slides": "slides", "design": "design", "whiteboard": "whiteboard", "wb": "whiteboard", "design-system": "design-system"}
		t := mapType[kind]
		if t == "" {
			log.Fatalf("unknown kind %q", kind)
		}
		rec := postJSON(*server+"/api/v1/studio/create", map[string]any{"type": t, "title": title})
		fmt.Printf("Created: %v (%s)\nLAN URL: %v\n", rec["title"], t, rec["lan_url"])
	}
}

func runList(args []string) {
	fs := flag.NewFlagSet("list", flag.ExitOnError)
	server := fs.String("server", "http://127.0.0.1:7890", "Running LanOffice server URL")
	_ = fs.Parse(args)
	off := getJSON(*server + "/api/office/files")
	stu := getJSON(*server + "/api/v1/studio/list")
	b, _ := json.MarshalIndent(map[string]any{"office": off["files"], "studio": stu["artifacts"]}, "", "  ")
	fmt.Println(string(b))
}

func runStatus(args []string) {
	fs := flag.NewFlagSet("status", flag.ExitOnError)
	server := fs.String("server", "http://127.0.0.1:7890", "Running LanOffice server URL")
	_ = fs.Parse(args)
	st := getJSON(*server + "/api/v1/status")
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
	// 1. Try Strict Office file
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
	// 2. Fallback to Artifacts Studio project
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
	server := fs.String("server", "http://127.0.0.1:7890", "Running LanOffice server URL")
	since := fs.Int("since", -1, "Compare against specific file version (defaults to reader watermark or v1)")
	commentSince := fs.Int("comment-since", -1, "Compare against specific comment sequence")
	reader := fs.String("reader", "", "Reader/session identifier for independent change watermarks")
	asJSON := fs.Bool("json", false, "Output structured JSON")
	_ = fs.Parse(reorderFlagsFirst(args, map[string]bool{"json": true}))
	if fs.NArg() < 1 {
		fmt.Fprintln(os.Stderr, "usage: lanoffice check [--reader SESSION_ID] [--since VER] [--json] <file-or-studio-id>")
		os.Exit(1)
	}
	kind, id := resolveRemoteTarget(*server, fs.Arg(0))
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
	base := strings.TrimRight(*server, "/")
	u := fmt.Sprintf("%s/api/office/files/%s/check?%s", base, id, q.Encode())
	if kind == "studio" {
		u = fmt.Sprintf("%s/api/v1/studio/items/%s/check?%s", base, id, q.Encode())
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
	server := fs.String("server", "http://127.0.0.1:7890", "Running LanOffice server URL")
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
	kind, id := resolveRemoteTarget(*server, fs.Arg(0))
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
	base := strings.TrimRight(*server, "/")
	u := fmt.Sprintf("%s/api/office/files/%s/delta?%s", base, id, q.Encode())
	if kind == "studio" {
		u = fmt.Sprintf("%s/api/v1/studio/items/%s/delta?%s", base, id, q.Encode())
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
	server := fs.String("server", "http://127.0.0.1:7890", "Running LanOffice server URL")
	query := fs.String("query", "", "Keyword or clause number to search (returns matching paragraphs ±1 context)")
	para := fs.String("para", "", "1-based paragraph index or range (e.g. 12 or 10-20)")
	docxComments := fs.Bool("docx-comments", false, "Include native Word word/comments.xml entries")
	comments := fs.Bool("comments", false, "Include internal LAN collaborative comments")
	_ = fs.Parse(reorderFlagsFirst(args, map[string]bool{"docx-comments": true, "comments": true}))
	if fs.NArg() < 1 {
		fmt.Fprintln(os.Stderr, "usage: lanoffice inspect [--query KEYWORD] [--para START-END] [--docx-comments] [--comments] <file-or-studio-id>")
		os.Exit(1)
	}
	kind, id := resolveRemoteTarget(*server, fs.Arg(0))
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
	base := strings.TrimRight(*server, "/")
	u := fmt.Sprintf("%s/api/office/files/%s/inspect?%s", base, id, q.Encode())
	if kind == "studio" {
		u = fmt.Sprintf("%s/api/v1/studio/items/%s/inspect?%s", base, id, q.Encode())
	}
	res := getJSON(u)
	b, _ := json.MarshalIndent(res, "", "  ")
	fmt.Println(string(b))
}

func runAgentAct(args []string) {
	fs := flag.NewFlagSet("agent-act", flag.ExitOnError)
	server := fs.String("server", "http://127.0.0.1:7890", "Running LanOffice server URL")
	roomID := fs.String("room", "", "Target LAN room ID (e.g. office-<id>)")
	actor := fs.String("actor", "✦ AI Agent", "Agent display name")
	phase := fs.String("phase", "act", "start | move | act | done")
	summary := fs.String("summary", "正在审阅文档", "Action badge text")
	_ = fs.Parse(args)
	if *roomID == "" {
		log.Fatal("--room is required")
	}
	res := postJSON(*server+"/api/v1/rooms/agent-act", map[string]any{
		"room_id":    *roomID,
		"actor_name": *actor,
		"phase":      *phase,
		"summary":    *summary,
	})
	b, _ := json.Marshal(res)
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
