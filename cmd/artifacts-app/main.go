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
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/ZunbaRan/lanoffice/pkg/apps"
	"github.com/ZunbaRan/lanoffice/pkg/daemon"
	"github.com/ZunbaRan/lanoffice/pkg/lanhub"
	"github.com/ZunbaRan/lanoffice/pkg/office"
)

const Version = "0.4.0"

func main() {
	if len(os.Args) < 2 {
		usage()
		os.Exit(0)
	}
	sub := os.Args[1]
	switch sub {
	case "ensure":
		runEnsure(os.Args[2:])
	case "serve":
		runStandaloneServe(os.Args[2:])
	case "open", "url":
		runOpen(os.Args[2:])
	case "owner", "whoami":
		runOwner(os.Args[2:])
	case "calendar", "cal", "schedule":
		runCalendar(os.Args[2:])
	case "sub", "subs", "subscriptions", "feed":
		runSub(os.Args[2:])
	case "capture", "screenshot":
		runCapture(os.Args[2:])
	case "version", "--version", "-v":
		fmt.Printf("artifacts-app %s\n", Version)
	case "help", "-h", "--help":
		usage()
	default:
		fmt.Fprintf(os.Stderr, "unknown command %q\n\n", sub)
		usage()
		os.Exit(1)
	}
}

func usage() {
	fmt.Printf(`artifacts-app %s — Personal Owner-Scoped Interactive Apps Skill CLI (Apache-2.0)

Built-in Immutable Default Apps (per Owner Vault):
  1. calendar       Visual Month/Week/Agenda schedule manager with conflict detection
  2. subscriptions  Prompt & URL scheduled monitors powered by Lawrence + RSS evidence reader

Usage:
  artifacts-app ensure                          Ensure the host singleton server is running (shared with lanoffice)
  artifacts-app open [calendar|subscriptions]   Resolve Owner Vault, bind active Lawrence session, and print personal App URLs
  artifacts-app owner                           Show resolved Owner Vault identity, linked contacts, and active session binding
  artifacts-app calendar list [flags]           List scheduled events (and detected conflicts) in the Owner's Calendar
  artifacts-app calendar add [flags]            Add an event to the Owner's Calendar
  artifacts-app calendar update <id> [flags]    Update or complete an existing Calendar event
  artifacts-app calendar delete <id> [flags]    Delete a Calendar event
  artifacts-app calendar conflicts [flags]      Detect overlapping timed events in the Owner's Calendar
  artifacts-app sub list [flags]                List monitored Subscriptions in the Owner's Vault
  artifacts-app sub add [flags]                 Create a Subscription target (use --dispatch to notify Lawrence immediately)
  artifacts-app sub update <id> [flags]         Update Subscription status, schedule recipe ID, or schedule rule
  artifacts-app sub delete <id> [flags]         Remove a Subscription target
  artifacts-app sub publish [flags]             Publish a synthesized Markdown evidence article into a Subscription's RSS feed
  artifacts-app sub articles [flags]            List or search published RSS articles in the Owner's Vault
  artifacts-app capture [calendar|subscriptions] [--out preview.png]  Render a Retina 2x PNG preview for channel delivery
  artifacts-app version                         Print version

Common Identity Flags (auto-detected from LAWRENCE_CONTACT_ID / LAWRENCE_THREAD_ID when omitted):
  --vault <vault_key>     Target a specific vault key directly (recommended inside background cron jobs)
  --owner <owner_label>   Target an explicit whitelist owner name
`, Version)
}

type commonFlags struct {
	server    *string
	vault     *string
	owner     *string
	contactID *int
	threadID  *string
	dir       *string
	sessionID *string
	asJSON    *bool
}

func bindCommonFlags(fs *flag.FlagSet) commonFlags {
	defContact := 0
	if raw := strings.TrimSpace(os.Getenv("LAWRENCE_CONTACT_ID")); raw != "" {
		if n, err := strconv.Atoi(raw); err == nil {
			defContact = n
		}
	}
	defThread := strings.TrimSpace(os.Getenv("LAWRENCE_THREAD_ID"))
	defDir := strings.TrimSpace(os.Getenv("LAWRENCE_WORKSPACE_CWD"))
	if defDir == "" {
		defDir, _ = os.Getwd()
	}
	return commonFlags{
		server:    fs.String("server", "", "Singleton server URL (auto-discovered from ~/.lanoffice/daemon.json)"),
		vault:     fs.String("vault", "", "Explicit vault key (e.g. owner-luhuanyu)"),
		owner:     fs.String("owner", "", "Explicit Lawrence whitelist owner label"),
		contactID: fs.Int("contact-id", defContact, "Channel contact ID (defaults to $LAWRENCE_CONTACT_ID)"),
		threadID:  fs.String("thread-id", defThread, "Channel thread ID (defaults to $LAWRENCE_THREAD_ID)"),
		dir:       fs.String("dir", defDir, "Workspace directory (defaults to $LAWRENCE_WORKSPACE_CWD or cwd)"),
		sessionID: fs.String("session-id", "", "Explicit OpenCode session ID"),
		asJSON:    fs.Bool("json", false, "Output raw JSON"),
	}
}

func (c commonFlags) callerContext() apps.CallerContext {
	return apps.CallerContext{
		ExplicitVault: strings.TrimSpace(*c.vault),
		ExplicitOwner: strings.TrimSpace(*c.owner),
		ContactID:     *c.contactID,
		ThreadID:      strings.TrimSpace(*c.threadID),
		WorkspaceID:   strings.TrimSpace(os.Getenv("LAWRENCE_WORKSPACE_ID")),
		WorkspaceDir:  strings.TrimSpace(*c.dir),
		SessionID:     strings.TrimSpace(*c.sessionID),
	}
}

func ensureDaemonReady(explicitServer string) string {
	if s := strings.TrimSpace(explicitServer); s != "" {
		return strings.TrimRight(s, "/")
	}
	if info, ok := daemon.CheckRunning(); ok && info.LocalURL != "" {
		if daemonHasApps(info.LocalURL) {
			return strings.TrimRight(info.LocalURL, "/")
		}
		// Running daemon predates v0.4.0 apps routes: restart cleanly with updated binary.
		_, _ = daemon.StopRunning()
	}
	spawnDaemon(7890)
	return daemon.DiscoverServerURL("")
}

func daemonHasApps(baseURL string) bool {
	c := &http.Client{Timeout: 800 * time.Millisecond}
	resp, err := c.Get(strings.TrimRight(baseURL, "/") + "/api/v1/status")
	if err != nil {
		return false
	}
	defer resp.Body.Close()
	var st map[string]any
	if json.NewDecoder(resp.Body).Decode(&st) != nil {
		return false
	}
	enabled, _ := st["apps_enabled"].(bool)
	return enabled
}

func spawnDaemon(port int) *daemon.Info {
	exe, err := os.Executable()
	if err != nil {
		log.Fatalf("resolve executable: %v", err)
	}
	// Prefer sibling `lanoffice` binary so the shared host singleton serves both Office/Studio and Artifacts Apps.
	binToRun := ""
	sibling := filepath.Join(filepath.Dir(exe), "lanoffice")
	if st, err := os.Stat(sibling); err == nil && !st.IsDir() {
		binToRun = sibling
	} else if lp, err := exec.LookPath("lanoffice"); err == nil {
		binToRun = lp
	}

	_ = os.MkdirAll(daemon.HomeDir(), 0o755)
	logPath := filepath.Join(daemon.HomeDir(), "daemon.log")
	logFile, err := os.OpenFile(logPath, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o644)
	if err != nil {
		log.Fatalf("open daemon log: %v", err)
	}

	var cmd *exec.Cmd
	if binToRun != "" {
		cmd = exec.Command(binToRun, "serve", "--port", fmt.Sprintf("%d", port), "--agent-allow-lan=true", "--seed=false")
	} else {
		cmd = exec.Command(exe, "serve", "--port", fmt.Sprintf("%d", port))
	}
	cmd.Stdout = logFile
	cmd.Stderr = logFile
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	if err := cmd.Start(); err != nil {
		_ = logFile.Close()
		log.Fatalf("spawn daemon: %v", err)
	}
	_ = logFile.Close()

	deadline := time.Now().Add(6 * time.Second)
	for time.Now().Before(deadline) {
		if info, ok := daemon.CheckRunning(); ok && daemonHasApps(info.LocalURL) {
			return info
		}
		time.Sleep(150 * time.Millisecond)
	}
	log.Fatalf("singleton daemon did not become ready within 6s (see %s)", logPath)
	return nil
}

func runEnsure(args []string) {
	fs := flag.NewFlagSet("ensure", flag.ExitOnError)
	port := fs.Int("port", 7890, "Preferred listen port when starting fresh")
	_ = fs.Parse(reorderFlagsFirst(args, nil))

	if info, ok := daemon.CheckRunning(); ok && daemonHasApps(info.LocalURL) {
		out := map[string]any{
			"ok":              true,
			"already_running": true,
			"pid":             info.PID,
			"port":            info.Port,
			"local_url":       info.LocalURL,
			"lan_url":         info.LANURL,
			"version":         info.Version,
			"apps_enabled":    true,
		}
		b, _ := json.MarshalIndent(out, "", "  ")
		fmt.Println(string(b))
		return
	}
	if _, ok := daemon.CheckRunning(); ok {
		_, _ = daemon.StopRunning()
	}
	info := spawnDaemon(*port)
	out := map[string]any{
		"ok":              true,
		"already_running": false,
		"pid":             info.PID,
		"port":            info.Port,
		"local_url":       info.LocalURL,
		"lan_url":         info.LANURL,
		"version":         info.Version,
		"apps_enabled":    true,
	}
	b, _ := json.MarshalIndent(out, "", "  ")
	fmt.Println(string(b))
}

// runStandaloneServe provides a lightweight standalone server when `artifacts-app` is installed without `lanoffice`.
func runStandaloneServe(args []string) {
	fs := flag.NewFlagSet("serve", flag.ExitOnError)
	port := fs.Int("port", 7890, "HTTP listen port")
	host := fs.String("host", "0.0.0.0", "Listen host")
	opencodeURL := fs.String("opencode-url", "http://127.0.0.1:4096", "OpenCode server URL")
	_ = fs.Parse(reorderFlagsFirst(args, nil))

	lock, existing, err := daemon.Acquire()
	if err != nil {
		if errors.Is(err, daemon.ErrAlreadyRunning) {
			if existing != nil {
				fmt.Fprintf(os.Stderr, "Singleton daemon already running (PID %d at %s)\n", existing.PID, existing.LocalURL)
			}
			os.Exit(2)
		}
		log.Fatalf("acquire lock: %v", err)
	}
	defer lock.Release()

	ln, err := net.Listen("tcp", fmt.Sprintf("%s:%d", *host, *port))
	if err != nil {
		log.Fatalf("listen: %v", err)
	}
	actualPort := ln.Addr().(*net.TCPAddr).Port
	lanIP := lanhub.PrimaryLANIPv4()
	if lanIP == "" {
		lanIP = "127.0.0.1"
	}
	localBase := fmt.Sprintf("http://127.0.0.1:%d", actualPort)
	lanBase := fmt.Sprintf("http://%s:%d", lanIP, actualPort)

	ownersRoot := filepath.Join(daemon.HomeDir(), "owners")
	store, err := apps.NewStore(ownersRoot)
	if err != nil {
		log.Fatalf("init store: %v", err)
	}
	resolver := apps.NewOwnerResolver("", "", *opencodeURL)
	svc := apps.NewService(store, resolver, localBase, lanBase)

	mux := http.NewServeMux()
	svc.RegisterRoutes(mux)
	mux.HandleFunc("/api/v1/status", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json; charset=utf-8")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"ok":           true,
			"version":      Version,
			"local_url":    localBase,
			"lan_url":      lanBase,
			"port":         actualPort,
			"apps_enabled": true,
		})
	})

	_ = daemon.WriteInfo(daemon.Info{
		PID:          os.Getpid(),
		Port:         actualPort,
		LocalURL:     localBase,
		LANURL:       lanBase,
		WorkspaceDir: ownersRoot,
		Version:      Version,
		StartedAtMs:  time.Now().UnixMilli(),
	})

	srv := &http.Server{Handler: mux}
	sigCh := make(chan os.Signal, 1)
	signal.Notify(sigCh, syscall.SIGINT, syscall.SIGTERM)
	go func() {
		<-sigCh
		ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer cancel()
		_ = srv.Shutdown(ctx)
	}()
	if err := srv.Serve(ln); err != nil && !errors.Is(err, http.ErrServerClosed) {
		log.Fatalf("serve: %v", err)
	}
}

func resolveVault(srvURL string, cf commonFlags) map[string]any {
	return postJSON(srvURL+"/api/v1/apps/resolve", cf.callerContext())
}

func runOpen(args []string) {
	fs := flag.NewFlagSet("open", flag.ExitOnError)
	cf := bindCommonFlags(fs)
	_ = fs.Parse(reorderFlagsFirst(args, map[string]bool{"json": true}))

	targetApp := "all"
	if fs.NArg() >= 1 {
		arg := strings.ToLower(strings.TrimSpace(fs.Arg(0)))
		switch arg {
		case "calendar", "cal", "schedule":
			targetApp = apps.AppCalendar
		case "subscriptions", "sub", "subs", "feed", "rss":
			targetApp = apps.AppSubscriptions
		case "all":
			targetApp = "all"
		default:
			log.Fatalf("unknown built-in app %q (expected 'calendar' or 'subscriptions'; built-in apps are immutable)", arg)
		}
	}

	srvURL := ensureDaemonReady(*cf.server)
	env := resolveVault(srvURL, cf)
	if *cf.asJSON {
		printJSON(env)
		return
	}
	vault, _ := env["vault"].(map[string]any)
	vk, _ := vault["vault_key"].(string)
	disp, _ := vault["display_name"].(string)
	ownerName, _ := vault["owner_name"].(string)
	if ownerName == "" {
		ownerName = "(unassigned — isolated per contact/host)"
	}
	fmt.Printf("Vault Key     : %s\n", vk)
	fmt.Printf("Owner         : %s (%s)\n", ownerName, disp)
	if targetApp == "all" || targetApp == apps.AppCalendar {
		fmt.Printf("Calendar Local: %v\n", env["calendar_url"])
		fmt.Printf("Calendar LAN  : %v\n", env["calendar_lan_url"])
	}
	if targetApp == "all" || targetApp == apps.AppSubscriptions {
		fmt.Printf("Subs Local    : %v\n", env["subscriptions_url"])
		fmt.Printf("Subs LAN      : %v\n", env["subscriptions_lan_url"])
	}
}

func runOwner(args []string) {
	fs := flag.NewFlagSet("owner", flag.ExitOnError)
	cf := bindCommonFlags(fs)
	_ = fs.Parse(reorderFlagsFirst(args, map[string]bool{"json": true}))
	srvURL := ensureDaemonReady(*cf.server)
	env := resolveVault(srvURL, cf)
	printJSON(env)
}

func runCalendar(args []string) {
	if len(args) == 0 {
		args = []string{"list"}
	}
	action := strings.ToLower(args[0])
	rest := args[1:]

	switch action {
	case "list", "ls":
		fs := flag.NewFlagSet("calendar list", flag.ExitOnError)
		cf := bindCommonFlags(fs)
		from := fs.String("from", "", "Filter events ending on/after RFC3339 or YYYY-MM-DD")
		to := fs.String("to", "", "Filter events starting on/before RFC3339 or YYYY-MM-DD")
		cat := fs.String("category", "", "Filter category: meeting|deadline|hearing|focus|personal")
		status := fs.String("status", "", "Filter status: scheduled|completed")
		_ = fs.Parse(reorderFlagsFirst(rest, map[string]bool{"json": true}))
		srvURL := ensureDaemonReady(*cf.server)
		env := resolveVault(srvURL, cf)
		vk := vaultKeyOf(env)
		q := url.Values{}
		if *from != "" {
			q.Set("from", *from)
		}
		if *to != "" {
			q.Set("to", *to)
		}
		if *cat != "" {
			q.Set("category", *cat)
		}
		if *status != "" {
			q.Set("status", *status)
		}
		res := getJSON(fmt.Sprintf("%s/api/v1/apps/vault/%s/calendar/events?%s", srvURL, url.PathEscape(vk), q.Encode()))
		res["vault_key"] = vk
		res["calendar_lan_url"] = env["calendar_lan_url"]
		printJSON(res)

	case "add", "create":
		fs := flag.NewFlagSet("calendar add", flag.ExitOnError)
		cf := bindCommonFlags(fs)
		title := fs.String("title", "", "Event title (required)")
		start := fs.String("start", "", "Start time in RFC3339 or 'YYYY-MM-DD HH:MM' (required)")
		end := fs.String("end", "", "End time in RFC3339 or 'YYYY-MM-DD HH:MM' (defaults to +1h)")
		allDay := fs.Bool("all-day", false, "Mark as all-day event")
		cat := fs.String("category", "meeting", "Category: meeting|deadline|hearing|focus|personal")
		loc := fs.String("location", "", "Location or meeting link")
		notes := fs.String("notes", "", "Description / agenda notes")
		_ = fs.Parse(reorderFlagsFirst(rest, map[string]bool{"json": true, "all-day": true}))
		if strings.TrimSpace(*title) == "" || strings.TrimSpace(*start) == "" {
			log.Fatal("usage: artifacts-app calendar add --title \"...\" --start \"2026-12-23T14:00:00+08:00\" [--end ...] [--category meeting|deadline|hearing|focus|personal]")
		}
		srvURL := ensureDaemonReady(*cf.server)
		env := resolveVault(srvURL, cf)
		vk := vaultKeyOf(env)
		res := postJSON(fmt.Sprintf("%s/api/v1/apps/vault/%s/calendar/events", srvURL, url.PathEscape(vk)), map[string]any{
			"title":       *title,
			"start_at":    *start,
			"end_at":      *end,
			"all_day":     *allDay,
			"category":    *cat,
			"location":    *loc,
			"description": *notes,
			"source":      "lawrence",
		})
		res["vault_key"] = vk
		res["calendar_lan_url"] = env["calendar_lan_url"]
		printJSON(res)

	case "update", "edit":
		fs := flag.NewFlagSet("calendar update", flag.ExitOnError)
		cf := bindCommonFlags(fs)
		title := fs.String("title", "", "Updated title")
		start := fs.String("start", "", "Updated start time")
		end := fs.String("end", "", "Updated end time")
		allDay := fs.Bool("all-day", false, "All-day flag")
		cat := fs.String("category", "", "Updated category")
		loc := fs.String("location", "", "Updated location")
		notes := fs.String("notes", "", "Updated description")
		status := fs.String("status", "", "Updated status: scheduled|completed")
		_ = fs.Parse(reorderFlagsFirst(rest, map[string]bool{"json": true, "all-day": true}))
		if fs.NArg() < 1 {
			log.Fatal("usage: artifacts-app calendar update <event-id> [--title ...] [--start ...] [--end ...] [--status completed]")
		}
		evID := strings.TrimSpace(fs.Arg(0))
		srvURL := ensureDaemonReady(*cf.server)
		env := resolveVault(srvURL, cf)
		vk := vaultKeyOf(env)
		listRes := getJSON(fmt.Sprintf("%s/api/v1/apps/vault/%s/calendar/events", srvURL, url.PathEscape(vk)))
		var cur map[string]any
		if arr, ok := listRes["events"].([]any); ok {
			for _, raw := range arr {
				if m, ok := raw.(map[string]any); ok && m["id"] == evID {
					cur = m
					break
				}
			}
		}
		if cur == nil {
			log.Fatalf("event %q not found in vault %s", evID, vk)
		}
		fs.Visit(func(f *flag.Flag) {
			switch f.Name {
			case "title":
				cur["title"] = *title
			case "start":
				cur["start_at"] = *start
			case "end":
				cur["end_at"] = *end
			case "all-day":
				cur["all_day"] = *allDay
			case "category":
				cur["category"] = *cat
				cur["color"] = ""
			case "location":
				cur["location"] = *loc
			case "notes":
				cur["description"] = *notes
			case "status":
				cur["status"] = *status
			}
		})
		res := requestJSON(http.MethodPut, fmt.Sprintf("%s/api/v1/apps/vault/%s/calendar/events/%s", srvURL, url.PathEscape(vk), url.PathEscape(evID)), cur)
		printJSON(res)

	case "delete", "rm":
		fs := flag.NewFlagSet("calendar delete", flag.ExitOnError)
		cf := bindCommonFlags(fs)
		_ = fs.Parse(reorderFlagsFirst(rest, map[string]bool{"json": true}))
		if fs.NArg() < 1 {
			log.Fatal("usage: artifacts-app calendar delete <event-id>")
		}
		evID := strings.TrimSpace(fs.Arg(0))
		srvURL := ensureDaemonReady(*cf.server)
		env := resolveVault(srvURL, cf)
		vk := vaultKeyOf(env)
		res := requestJSON(http.MethodDelete, fmt.Sprintf("%s/api/v1/apps/vault/%s/calendar/events/%s", srvURL, url.PathEscape(vk), url.PathEscape(evID)), nil)
		printJSON(res)

	case "conflicts":
		fs := flag.NewFlagSet("calendar conflicts", flag.ExitOnError)
		cf := bindCommonFlags(fs)
		from := fs.String("from", "", "Start window")
		to := fs.String("to", "", "End window")
		_ = fs.Parse(reorderFlagsFirst(rest, map[string]bool{"json": true}))
		srvURL := ensureDaemonReady(*cf.server)
		env := resolveVault(srvURL, cf)
		vk := vaultKeyOf(env)
		q := url.Values{}
		if *from != "" {
			q.Set("from", *from)
		}
		if *to != "" {
			q.Set("to", *to)
		}
		res := getJSON(fmt.Sprintf("%s/api/v1/apps/vault/%s/calendar/conflicts?%s", srvURL, url.PathEscape(vk), q.Encode()))
		res["vault_key"] = vk
		printJSON(res)

	default:
		log.Fatalf("unknown calendar subcommand %q (expected list|add|update|delete|conflicts)", action)
	}
}

func runSub(args []string) {
	if len(args) == 0 {
		args = []string{"list"}
	}
	action := strings.ToLower(args[0])
	rest := args[1:]

	switch action {
	case "list", "ls":
		fs := flag.NewFlagSet("sub list", flag.ExitOnError)
		cf := bindCommonFlags(fs)
		_ = fs.Parse(reorderFlagsFirst(rest, map[string]bool{"json": true}))
		srvURL := ensureDaemonReady(*cf.server)
		env := resolveVault(srvURL, cf)
		vk := vaultKeyOf(env)
		res := getJSON(fmt.Sprintf("%s/api/v1/apps/vault/%s/subscriptions", srvURL, url.PathEscape(vk)))
		res["vault_key"] = vk
		res["subscriptions_lan_url"] = env["subscriptions_lan_url"]
		printJSON(res)

	case "add", "create":
		fs := flag.NewFlagSet("sub add", flag.ExitOnError)
		cf := bindCommonFlags(fs)
		title := fs.String("title", "", "Subscription topic title (required)")
		prompt := fs.String("prompt", "", "Monitoring prompt / synthesis instructions (required)")
		icon := fs.String("icon", "📡", "Feed icon emoji")
		sources := fs.String("sources", "", "Comma-separated target URLs")
		freq := fs.String("freq", "daily", "Schedule frequency: daily|weekdays|weekly|every_6h|every_12h|cron")
		tod := fs.String("time", "08:30", "Time of day HH:MM")
		weekday := fs.Int("weekday", 1, "Day of week 0=Sun..6=Sat for weekly")
		cronExpr := fs.String("cron", "", "5-field cron expression when --freq=cron")
		tz := fs.String("tz", "Asia/Shanghai", "IANA timezone")
		schedID := fs.String("schedule-id", "", "Linked Lawrence schedule recipe ID")
		status := fs.String("status", "active", "Initial status: active|provisioning|paused")
		dispatch := fs.Bool("dispatch", false, "Also wake Lawrence session asynchronously")
		_ = fs.Parse(reorderFlagsFirst(rest, map[string]bool{"json": true, "dispatch": true}))
		if strings.TrimSpace(*title) == "" && strings.TrimSpace(*prompt) == "" {
			log.Fatal("usage: artifacts-app sub add --title \"...\" --prompt \"...\" [--sources url1,url2] [--freq daily] [--time 08:30]")
		}
		var srcArr []string
		if strings.TrimSpace(*sources) != "" {
			srcArr = strings.Split(*sources, ",")
		}
		srvURL := ensureDaemonReady(*cf.server)
		env := resolveVault(srvURL, cf)
		vk := vaultKeyOf(env)
		res := postJSON(fmt.Sprintf("%s/api/v1/apps/vault/%s/subscriptions", srvURL, url.PathEscape(vk)), map[string]any{
			"title":                *title,
			"prompt":               *prompt,
			"icon":                 *icon,
			"sources":              srcArr,
			"frequency":            *freq,
			"time_of_day":          *tod,
			"weekday":              *weekday,
			"cron_expr":            *cronExpr,
			"timezone":             *tz,
			"lawrence_schedule_id": *schedID,
			"status":               *status,
			"dispatch":             *dispatch,
		})
		res["vault_key"] = vk
		res["subscriptions_lan_url"] = env["subscriptions_lan_url"]
		printJSON(res)

	case "update", "bind-schedule":
		fs := flag.NewFlagSet("sub update", flag.ExitOnError)
		cf := bindCommonFlags(fs)
		status := fs.String("status", "", "Status: active|paused|provisioning")
		schedID := fs.String("schedule-id", "", "Linked Lawrence schedule recipe ID")
		title := fs.String("title", "", "Updated title")
		prompt := fs.String("prompt", "", "Updated prompt")
		freq := fs.String("freq", "", "Updated frequency")
		tod := fs.String("time", "", "Updated HH:MM")
		cronExpr := fs.String("cron", "", "Updated cron expression")
		tz := fs.String("tz", "", "Updated timezone")
		_ = fs.Parse(reorderFlagsFirst(rest, map[string]bool{"json": true}))
		if fs.NArg() < 1 {
			log.Fatal("usage: artifacts-app sub update <sub-id> [--schedule-id <id>] [--status active|paused]")
		}
		subID := strings.TrimSpace(fs.Arg(0))
		srvURL := ensureDaemonReady(*cf.server)
		env := resolveVault(srvURL, cf)
		vk := vaultKeyOf(env)
		payload := map[string]any{}
		if *status != "" {
			payload["status"] = *status
		}
		if *schedID != "" {
			payload["lawrence_schedule_id"] = *schedID
		}
		fs.Visit(func(f *flag.Flag) {
			switch f.Name {
			case "title":
				payload["title"] = *title
			case "prompt":
				payload["prompt"] = *prompt
			case "freq":
				payload["frequency"] = *freq
			case "time":
				payload["time_of_day"] = *tod
			case "cron":
				payload["cron_expr"] = *cronExpr
			case "tz":
				payload["timezone"] = *tz
			}
		})
		res := requestJSON(http.MethodPatch, fmt.Sprintf("%s/api/v1/apps/vault/%s/subscriptions/%s", srvURL, url.PathEscape(vk), url.PathEscape(subID)), payload)
		printJSON(res)

	case "delete", "rm":
		fs := flag.NewFlagSet("sub delete", flag.ExitOnError)
		cf := bindCommonFlags(fs)
		_ = fs.Parse(reorderFlagsFirst(rest, map[string]bool{"json": true}))
		if fs.NArg() < 1 {
			log.Fatal("usage: artifacts-app sub delete <sub-id>")
		}
		subID := strings.TrimSpace(fs.Arg(0))
		srvURL := ensureDaemonReady(*cf.server)
		env := resolveVault(srvURL, cf)
		vk := vaultKeyOf(env)
		res := requestJSON(http.MethodDelete, fmt.Sprintf("%s/api/v1/apps/vault/%s/subscriptions/%s", srvURL, url.PathEscape(vk), url.PathEscape(subID)), nil)
		printJSON(res)

	case "publish":
		fs := flag.NewFlagSet("sub publish", flag.ExitOnError)
		cf := bindCommonFlags(fs)
		subID := fs.String("sub", "", "Target subscription ID (sub_xxx, required)")
		title := fs.String("title", "", "Synthesized article headline (required)")
		summary := fs.String("summary", "", "Concise 1-2 sentence card summary")
		content := fs.String("content", "", "Article Markdown body")
		contentFile := fs.String("content-file", "", "Path to Markdown file containing the article body")
		takeawaysJSON := fs.String("takeaways", "", "Optional JSON string array of key takeaway bullets")
		sourcesJSON := fs.String("sources", "", "Optional JSON array of evidence objects: [{\"title\":\"...\",\"url\":\"...\",\"snippet\":\"...\"}]")
		sourcesFile := fs.String("sources-file", "", "Optional path to JSON file containing evidence sources array")
		_ = fs.Parse(reorderFlagsFirst(rest, map[string]bool{"json": true}))

		mdBody := strings.TrimSpace(*content)
		if strings.TrimSpace(*contentFile) != "" {
			b, err := os.ReadFile(strings.TrimSpace(*contentFile))
			if err != nil {
				log.Fatalf("read --content-file: %v", err)
			}
			mdBody = strings.TrimSpace(string(b))
		}
		if strings.TrimSpace(*subID) == "" || strings.TrimSpace(*title) == "" || mdBody == "" {
			log.Fatal("usage: artifacts-app sub publish --sub <sub_id> --title \"...\" [--summary \"...\"] (--content \"...\" | --content-file report.md) [--sources '[{\"title\":\"...\",\"url\":\"...\"}]']")
		}
		var takeaways []string
		if strings.TrimSpace(*takeawaysJSON) != "" {
			if err := json.Unmarshal([]byte(*takeawaysJSON), &takeaways); err != nil {
				log.Fatalf("invalid --takeaways JSON array: %v", err)
			}
		}
		var sources []apps.EvidenceSource
		rawSrc := strings.TrimSpace(*sourcesJSON)
		if strings.TrimSpace(*sourcesFile) != "" {
			b, err := os.ReadFile(strings.TrimSpace(*sourcesFile))
			if err != nil {
				log.Fatalf("read --sources-file: %v", err)
			}
			rawSrc = strings.TrimSpace(string(b))
		}
		if rawSrc != "" {
			if err := json.Unmarshal([]byte(rawSrc), &sources); err != nil {
				log.Fatalf("invalid --sources JSON array: %v", err)
			}
		}

		srvURL := ensureDaemonReady(*cf.server)
		env := resolveVault(srvURL, cf)
		vk := vaultKeyOf(env)
		res := postJSON(fmt.Sprintf("%s/api/v1/apps/vault/%s/articles", srvURL, url.PathEscape(vk)), map[string]any{
			"subscription_id":  strings.TrimSpace(*subID),
			"title":            strings.TrimSpace(*title),
			"summary":          strings.TrimSpace(*summary),
			"content_markdown": mdBody,
			"key_takeaways":    takeaways,
			"sources":          sources,
		})
		res["vault_key"] = vk
		res["subscriptions_lan_url"] = env["subscriptions_lan_url"]
		printJSON(res)

	case "articles", "feed":
		fs := flag.NewFlagSet("sub articles", flag.ExitOnError)
		cf := bindCommonFlags(fs)
		subID := fs.String("sub", "", "Filter by subscription ID")
		unread := fs.Bool("unread", false, "Only unread articles")
		starred := fs.Bool("starred", false, "Only starred articles")
		query := fs.String("query", "", "Search keyword")
		_ = fs.Parse(reorderFlagsFirst(rest, map[string]bool{"json": true, "unread": true, "starred": true}))
		srvURL := ensureDaemonReady(*cf.server)
		env := resolveVault(srvURL, cf)
		vk := vaultKeyOf(env)
		q := url.Values{}
		if *subID != "" {
			q.Set("sub", *subID)
		}
		if *unread {
			q.Set("unread", "1")
		}
		if *starred {
			q.Set("starred", "1")
		}
		if *query != "" {
			q.Set("q", *query)
		}
		res := getJSON(fmt.Sprintf("%s/api/v1/apps/vault/%s/articles?%s", srvURL, url.PathEscape(vk), q.Encode()))
		res["vault_key"] = vk
		printJSON(res)

	default:
		log.Fatalf("unknown sub subcommand %q (expected list|add|update|delete|publish|articles)", action)
	}
}

func runCapture(args []string) {
	fs := flag.NewFlagSet("capture", flag.ExitOnError)
	cf := bindCommonFlags(fs)
	outPath := fs.String("out", "", "Output PNG path (defaults to ./artifacts_app_preview.png)")
	width := fs.Int("width", 1440, "Viewport width in CSS pixels")
	height := fs.Int("height", 920, "Viewport height in CSS pixels")
	lang := fs.String("lang", "en", "UI language to capture: en | zh")
	_ = fs.Parse(reorderFlagsFirst(args, map[string]bool{"json": true}))

	srvURL := ensureDaemonReady(*cf.server)
	env := resolveVault(srvURL, cf)
	targetURL := ""
	arg := "calendar"
	if fs.NArg() >= 1 {
		arg = strings.TrimSpace(fs.Arg(0))
	}
	if strings.HasPrefix(arg, "http://") || strings.HasPrefix(arg, "https://") {
		targetURL = arg
	} else if strings.HasPrefix(strings.ToLower(arg), "sub") || strings.EqualFold(arg, "feed") {
		targetURL, _ = env["subscriptions_url"].(string)
	} else {
		targetURL, _ = env["calendar_url"].(string)
	}
	if strings.EqualFold(strings.TrimSpace(*lang), "zh") {
		// Pass nothing special needed if default EN; for zh we still capture cleanly
		_ = lang
	}
	dest := strings.TrimSpace(*outPath)
	if dest == "" {
		cwd, _ := os.Getwd()
		dest = filepath.Join(cwd, "artifacts_app_preview.png")
	}
	res, err := office.CaptureURL(context.Background(), office.CaptureOptions{
		URL:        targetURL,
		OutPath:    dest,
		Width:      *width,
		Height:     *height,
		WaitMs:     700,
		FullPage:   false,
		TimeoutSec: 25,
	})
	if err != nil {
		log.Fatalf("capture failed: %v", err)
	}
	fmt.Printf("Captured  : %s (%dx%d, %.1f KB)\nSource    : %s\n", res.OutPath, res.Width, res.Height, float64(res.Bytes)/1024.0, res.URL)
}

func vaultKeyOf(env map[string]any) string {
	if v, ok := env["vault"].(map[string]any); ok {
		if k, _ := v["vault_key"].(string); k != "" {
			return k
		}
	}
	log.Fatal("failed to resolve vault_key from daemon")
	return ""
}

func printJSON(v any) {
	b, _ := json.MarshalIndent(v, "", "  ")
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
	if resp.StatusCode >= 400 {
		log.Fatalf("GET %s failed (%d): %v", u, resp.StatusCode, out)
	}
	return out
}

func postJSON(u string, body any) map[string]any {
	return requestJSON(http.MethodPost, u, body)
}

func requestJSON(method, u string, body any) map[string]any {
	var rdr io.Reader
	if body != nil {
		raw, _ := json.Marshal(body)
		rdr = bytes.NewReader(raw)
	}
	req, err := http.NewRequest(method, u, rdr)
	if err != nil {
		log.Fatalf("request %s %s: %v", method, u, err)
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		log.Fatalf("%s %s: %v", method, u, err)
	}
	defer resp.Body.Close()
	var out map[string]any
	_ = json.NewDecoder(resp.Body).Decode(&out)
	if resp.StatusCode >= 400 {
		log.Fatalf("%s %s failed (%d): %v", method, u, resp.StatusCode, out)
	}
	return out
}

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
