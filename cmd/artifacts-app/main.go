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

const Version = "0.9.10"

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
	case "browser":
		runBrowserWrapper(os.Args[2:])
	case "owner", "whoami":
		runOwner(os.Args[2:])
	case "app", "apps":
		runAppRegistry(os.Args[2:])
	case "store", "kv":
		runStore(os.Args[2:])
	case "col", "collection":
		runCollection(os.Args[2:])
	case "schedule", "calendar", "task", "tasks":
		runScheduleHelper(os.Args[2:])
	case "meeting", "meetings":
		runMeetingHelper(os.Args[2:])
	case "dispatch":
		runDispatch(os.Args[2:])
	case "capture", "screenshot":
		runCapture(os.Args[2:])
	case "update", "upgrade":
		runUpdate(os.Args[2:])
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
	tmp, err := os.CreateTemp("", "artifacts-app-update-*.sh")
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

func usage() {
	fmt.Printf(`artifacts-app %s — Generic Per-Owner Interactive App Runtime Base CLI (Apache-2.0)

Usage:
  artifacts-app ensure                                  Ensure the shared host singleton daemon is running
  artifacts-app open <app-id> [--instance <id>]         Resolve Owner Vault, bind active Lawrence session, and print App URLs (1:1 threads only)
  artifacts-app browser [--] <agent-browser-args...>    Per-Owner isolated browser wrapper (auto-injects --session <vault_key>, blocks SSRF, respects human Take Over)
  artifacts-app owner                                   Show resolved Owner Vault identity, linked contacts, and session binding
  artifacts-app app list                                List all discovered & registered independent App Skills
  artifacts-app app register --dir <skill-dir>          Register or update an App Skill folder (containing app.json + ui/index.html)
  artifacts-app store get --app <id> --key <k>          Read a JSON key from the Owner's namespace for <app-id>
  artifacts-app store set --app <id> --key <k> [--json '...' | --file p.json]
                                                        Write a JSON key atomically and push SSE update to open tabs
  artifacts-app store patch --app <id> --key <k> --json '{...}'
                                                        Shallow-merge JSON object fields into <key>
  artifacts-app store delete --app <id> --key <k>       Delete a key from <app-id>'s namespace
  artifacts-app store keys --app <id> [--prefix pfx]    List keys stored under <app-id>
  artifacts-app col list --app <id> --col <name>        List JSON array items in collection <name> under <app-id>
  artifacts-app col upsert --app <id> --col <name> [--prepend] [--json '{...}' | --file item.json]
                                                        Atomically insert or update an item (by "id") in collection <name>
  artifacts-app col patch --app <id> --col <name> --id <item-id> --json '{...}'
                                                        Atomically patch fields on a single collection item
  artifacts-app col remove --app <id> --col <name> --id <item-id>
                                                        Remove an item by "id" from collection <name>
  artifacts-app schedule <add|list|done|remove> ...     Ergonomic Schedule & Task helper (auto-binds session & sets advance reminders)
  artifacts-app meeting <list|show|save-minutes|reply-qa|prepare-asr> ...
                                                        Meeting transcript, structured minutes & Q&A helper
  artifacts-app capture <app-id> [--instance <id>] [--mobile] [--out preview.png]
                                                        Render a Retina 2x PNG preview (desktop 1440x900 or mobile 390x844)
  artifacts-app update [flags]                          Pull latest release/commits, rebuild binaries, sync installed skills, and hot-restart daemon
  artifacts-app version                                 Print version

Identity Flags (auto-detected from LAWRENCE_CONTACT_ID / LAWRENCE_THREAD_ID when omitted):
  --vault <vault_key>     Target a specific vault key directly (required inside background scheduled cron jobs)
  --owner <owner_label>   Target an explicit Lawrence whitelist owner name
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
	if defDir == "" && (defContact > 0 || defThread != "") {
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
		asJSON:    fs.Bool("json-out", false, "Force raw JSON output"),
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
		if daemonVersionReady(info.LocalURL) {
			return strings.TrimRight(info.LocalURL, "/")
		}
		_, _ = daemon.StopRunning()
	}
	spawnDaemon(7890)
	return daemon.DiscoverServerURL("")
}

func daemonVersionReady(baseURL string) bool {
	c := &http.Client{Timeout: 800 * time.Millisecond}
	req, err := http.NewRequest(http.MethodGet, strings.TrimRight(baseURL, "/")+"/api/v1/apps/registry", nil)
	if err != nil {
		return false
	}
	if sec, err := apps.EnsureHostSecret(); err == nil && sec != "" {
		req.Header.Set(apps.HostSecretHeader, sec)
	}
	resp, err := c.Do(req)
	if err != nil {
		return false
	}
	_ = resp.Body.Close()
	return resp.StatusCode == http.StatusOK
}

func spawnDaemon(port int) *daemon.Info {
	exe, err := os.Executable()
	if err != nil {
		log.Fatalf("resolve executable: %v", err)
	}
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
		if info, ok := daemon.CheckRunning(); ok && daemonVersionReady(info.LocalURL) {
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

	if info, ok := daemon.CheckRunning(); ok && daemonVersionReady(info.LocalURL) {
		printJSON(map[string]any{
			"ok":              true,
			"already_running": true,
			"pid":             info.PID,
			"port":            info.Port,
			"local_url":       info.LocalURL,
			"lan_url":         info.LANURL,
			"version":         info.Version,
		})
		return
	}
	if _, ok := daemon.CheckRunning(); ok {
		_, _ = daemon.StopRunning()
	}
	info := spawnDaemon(*port)
	printJSON(map[string]any{
		"ok":              true,
		"already_running": false,
		"pid":             info.PID,
		"port":            info.Port,
		"local_url":       info.LocalURL,
		"lan_url":         info.LANURL,
		"version":         info.Version,
	})
}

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
	lanBase := apps.ResolvePublicBaseURL(fmt.Sprintf("http://%s:%d", lanIP, actualPort))

	ownersRoot := filepath.Join(daemon.HomeDir(), "owners")
	store, err := apps.NewStore(ownersRoot)
	if err != nil {
		log.Fatalf("init store: %v", err)
	}
	reg, err := apps.NewRegistry(daemon.HomeDir())
	if err != nil {
		log.Fatalf("init registry: %v", err)
	}
	resolver := apps.NewOwnerResolver("", "", *opencodeURL)
	svc := apps.NewService(store, reg, resolver, localBase, lanBase)
	defer svc.Close()

	mux := http.NewServeMux()
	svc.RegisterRoutes(mux)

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
			svc.HTTPSLANBase = httpsLANBase
		}
	}

	mux.HandleFunc("/api/v1/status", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json; charset=utf-8")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"ok":            true,
			"version":       Version,
			"local_url":     localBase,
			"lan_url":       lanBase,
			"https_lan_url": httpsLANBase,
			"port":          actualPort,
			"https_port":    httpsPort,
			"apps_enabled":  true,
		})
	})

	_ = daemon.WriteInfo(daemon.Info{
		PID:          os.Getpid(),
		Port:         actualPort,
		HTTPSPort:    httpsPort,
		LocalURL:     localBase,
		LANURL:       lanBase,
		HTTPSLANURL:  httpsLANBase,
		WorkspaceDir: ownersRoot,
		Version:      Version,
		StartedAtMs:  time.Now().UnixMilli(),
	})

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

func resolveVault(srvURL string, cf commonFlags) map[string]any {
	return postJSON(srvURL+"/api/v1/apps/resolve", cf.callerContext())
}

func normalizeAppID(raw string) string {
	return apps.CanonicalAppID(raw)
}

func runOpen(args []string) {
	fs := flag.NewFlagSet("open", flag.ExitOnError)
	cf := bindCommonFlags(fs)
	instance := fs.String("instance", "", "Optional instance ID (appended as ?id=<instance>, e.g. frm_xxx)")
	_ = fs.Parse(reorderFlagsFirst(args, map[string]bool{"json-out": true}))
	if fs.NArg() < 1 {
		log.Fatal("usage: artifacts-app open <app-id> [--instance <id>]")
	}
	appID := normalizeAppID(fs.Arg(0))
	srvURL := ensureDaemonReady(*cf.server)
	env := resolveVault(srvURL, cf)
	baseLocal, _ := env["base_local"].(string)
	baseLAN, _ := env["base_lan"].(string)
	baseHTTPS, _ := env["base_https_lan"].(string)

	suffix := "/" + appID
	if inst := strings.TrimSpace(*instance); inst != "" {
		suffix += "?id=" + url.QueryEscape(inst)
	}
	localURL := baseLocal + suffix
	lanURL := baseLAN + suffix
	httpsLANURL := ""
	if baseHTTPS != "" {
		httpsLANURL = baseHTTPS + suffix
	}

	vault, _ := env["vault"].(map[string]any)
	vk, _ := vault["vault_key"].(string)
	ownerName, _ := vault["owner_name"].(string)
	disp, _ := vault["display_name"].(string)

	if *cf.asJSON {
		printJSON(map[string]any{
			"ok":            true,
			"app_id":        appID,
			"instance":      strings.TrimSpace(*instance),
			"vault_key":     vk,
			"owner_name":    ownerName,
			"local_url":     localURL,
			"lan_url":       lanURL,
			"https_lan_url": httpsLANURL,
		})
		return
	}
	ownerText := ownerName
	if ownerText == "" {
		ownerText = fmt.Sprintf("(unassigned · %s)", disp)
	}
	fmt.Printf("App ID    : %s\n", appID)
	if strings.TrimSpace(*instance) != "" {
		fmt.Printf("Instance  : %s\n", strings.TrimSpace(*instance))
	}
	fmt.Printf("Vault Key : %s\n", vk)
	fmt.Printf("Owner     : %s\n", ownerText)
	fmt.Printf("Local URL : %s\n", localURL)
	fmt.Printf("LAN URL   : %s\n", lanURL)
	if httpsLANURL != "" {
		fmt.Printf("HTTPS Mic : %s\n", httpsLANURL)
	}
}

func runOwner(args []string) {
	fs := flag.NewFlagSet("owner", flag.ExitOnError)
	cf := bindCommonFlags(fs)
	_ = fs.Parse(reorderFlagsFirst(args, map[string]bool{"json-out": true}))
	srvURL := ensureDaemonReady(*cf.server)
	printJSON(resolveVault(srvURL, cf))
}

func runAppRegistry(args []string) {
	if len(args) == 0 {
		args = []string{"list"}
	}
	action := strings.ToLower(args[0])
	rest := args[1:]
	switch action {
	case "list", "ls":
		fs := flag.NewFlagSet("app list", flag.ExitOnError)
		server := fs.String("server", "", "Server URL")
		_ = fs.Parse(reorderFlagsFirst(rest, nil))
		srvURL := ensureDaemonReady(*server)
		printJSON(getJSON(srvURL + "/api/v1/apps/registry"))
	case "register", "install":
		fs := flag.NewFlagSet("app register", flag.ExitOnError)
		server := fs.String("server", "", "Server URL")
		dir := fs.String("dir", "", "Path to App Skill directory containing app.json and ui/index.html")
		_ = fs.Parse(reorderFlagsFirst(rest, nil))
		target := strings.TrimSpace(*dir)
		if target == "" && fs.NArg() >= 1 {
			target = fs.Arg(0)
		}
		if target == "" {
			log.Fatal("usage: artifacts-app app register --dir <skill-dir>")
		}
		abs, err := filepath.Abs(target)
		if err != nil {
			log.Fatal(err)
		}
		srvURL := ensureDaemonReady(*server)
		printJSON(postJSON(srvURL+"/api/v1/apps/registry", map[string]any{"dir": abs}))
	default:
		log.Fatalf("unknown app subcommand %q (expected list|register)", action)
	}
}

func readJSONPayload(inlineJSON, filePath string) json.RawMessage {
	if strings.TrimSpace(filePath) != "" {
		b, err := os.ReadFile(strings.TrimSpace(filePath))
		if err != nil {
			log.Fatalf("read --file %s: %v", filePath, err)
		}
		if !json.Valid(b) {
			log.Fatalf("--file %s does not contain valid JSON", filePath)
		}
		return json.RawMessage(b)
	}
	s := strings.TrimSpace(inlineJSON)
	if s == "" {
		log.Fatal("either --json '<json>' or --file <path.json> is required")
	}
	if !json.Valid([]byte(s)) {
		log.Fatalf("--json value is not valid JSON: %s", s)
	}
	return json.RawMessage(s)
}

func runStore(args []string) {
	if len(args) == 0 {
		log.Fatal("usage: artifacts-app store <get|set|patch|delete|keys> --app <app-id> ...")
	}
	action := strings.ToLower(args[0])
	rest := args[1:]

	fs := flag.NewFlagSet("store "+action, flag.ExitOnError)
	cf := bindCommonFlags(fs)
	appFlag := fs.String("app", "", "Target App ID (e.g. calendar, subscriptions, form)")
	keyFlag := fs.String("key", "", "Storage key")
	prefixFlag := fs.String("prefix", "", "Key prefix for 'keys'")
	jsonFlag := fs.String("json", "", "Inline JSON payload")
	fileFlag := fs.String("file", "", "Path to JSON file payload")
	_ = fs.Parse(reorderFlagsFirst(rest, map[string]bool{"json-out": true}))

	appID := normalizeAppID(*appFlag)
	if appID == "" {
		log.Fatal("--app <app-id> is required")
	}
	srvURL := ensureDaemonReady(*cf.server)
	env := resolveVault(srvURL, cf)
	vk := vaultKeyOf(env)

	switch action {
	case "keys", "ls":
		q := ""
		if strings.TrimSpace(*prefixFlag) != "" {
			q = "?prefix=" + url.QueryEscape(strings.TrimSpace(*prefixFlag))
		}
		res := getJSON(fmt.Sprintf("%s/api/v1/apps/vault/%s/app/%s/keys%s", srvURL, url.PathEscape(vk), url.PathEscape(appID), q))
		res["vault_key"] = vk
		printJSON(res)

	case "get":
		if strings.TrimSpace(*keyFlag) == "" {
			log.Fatal("--key <key> is required")
		}
		res := getJSON(fmt.Sprintf("%s/api/v1/apps/vault/%s/app/%s/storage/%s",
			srvURL, url.PathEscape(vk), url.PathEscape(appID), url.PathEscape(strings.TrimSpace(*keyFlag))))
		res["vault_key"] = vk
		printJSON(res)

	case "set":
		if strings.TrimSpace(*keyFlag) == "" {
			log.Fatal("--key <key> is required")
		}
		payload := readJSONPayload(*jsonFlag, *fileFlag)
		res := requestRawJSON(http.MethodPut, fmt.Sprintf("%s/api/v1/apps/vault/%s/app/%s/storage/%s",
			srvURL, url.PathEscape(vk), url.PathEscape(appID), url.PathEscape(strings.TrimSpace(*keyFlag))), payload)
		res["vault_key"] = vk
		printJSON(res)

	case "patch":
		if strings.TrimSpace(*keyFlag) == "" {
			log.Fatal("--key <key> is required")
		}
		payload := readJSONPayload(*jsonFlag, *fileFlag)
		res := requestRawJSON(http.MethodPatch, fmt.Sprintf("%s/api/v1/apps/vault/%s/app/%s/storage/%s",
			srvURL, url.PathEscape(vk), url.PathEscape(appID), url.PathEscape(strings.TrimSpace(*keyFlag))), payload)
		res["vault_key"] = vk
		printJSON(res)

	case "delete", "rm":
		if strings.TrimSpace(*keyFlag) == "" {
			log.Fatal("--key <key> is required")
		}
		res := requestRawJSON(http.MethodDelete, fmt.Sprintf("%s/api/v1/apps/vault/%s/app/%s/storage/%s",
			srvURL, url.PathEscape(vk), url.PathEscape(appID), url.PathEscape(strings.TrimSpace(*keyFlag))), nil)
		res["vault_key"] = vk
		printJSON(res)

	default:
		log.Fatalf("unknown store subcommand %q (expected get|set|patch|delete|keys)", action)
	}
}

func runCollection(args []string) {
	if len(args) == 0 {
		log.Fatal("usage: artifacts-app col <list|upsert|patch|remove> --app <app-id> --col <name> ...")
	}
	action := strings.ToLower(args[0])
	rest := args[1:]

	fs := flag.NewFlagSet("col "+action, flag.ExitOnError)
	cf := bindCommonFlags(fs)
	appFlag := fs.String("app", "", "Target App ID (e.g. calendar, subscriptions, form)")
	colFlag := fs.String("col", "", "Collection name (e.g. events, subscriptions, articles, forms)")
	idFlag := fs.String("id", "", "Target item ID (for patch / remove)")
	prepend := fs.Bool("prepend", false, "Prepend newly inserted item to the top of the collection")
	jsonFlag := fs.String("json", "", "Inline JSON object")
	fileFlag := fs.String("file", "", "Path to JSON file containing the object")
	_ = fs.Parse(reorderFlagsFirst(rest, map[string]bool{"json-out": true, "prepend": true}))

	appID := normalizeAppID(*appFlag)
	colName := strings.TrimSpace(*colFlag)
	if appID == "" || colName == "" {
		log.Fatal("--app <app-id> and --col <collection-name> are required")
	}

	srvURL := ensureDaemonReady(*cf.server)
	env := resolveVault(srvURL, cf)
	vk := vaultKeyOf(env)

	switch action {
	case "list", "ls":
		res := getJSON(fmt.Sprintf("%s/api/v1/apps/vault/%s/app/%s/collection/%s",
			srvURL, url.PathEscape(vk), url.PathEscape(appID), url.PathEscape(colName)))
		res["vault_key"] = vk
		printJSON(res)

	case "upsert", "add", "put":
		payload := readJSONPayload(*jsonFlag, *fileFlag)
		q := ""
		if *prepend {
			q = "?prepend=1"
		}
		res := requestRawJSON(http.MethodPost, fmt.Sprintf("%s/api/v1/apps/vault/%s/app/%s/collection/%s%s",
			srvURL, url.PathEscape(vk), url.PathEscape(appID), url.PathEscape(colName), q), payload)
		res["vault_key"] = vk
		printJSON(res)

	case "patch", "update":
		itemID := strings.TrimSpace(*idFlag)
		if itemID == "" && fs.NArg() >= 1 {
			itemID = strings.TrimSpace(fs.Arg(0))
		}
		if itemID == "" {
			log.Fatal("--id <item-id> is required for col patch")
		}
		payload := readJSONPayload(*jsonFlag, *fileFlag)
		res := requestRawJSON(http.MethodPatch, fmt.Sprintf("%s/api/v1/apps/vault/%s/app/%s/collection/%s/%s",
			srvURL, url.PathEscape(vk), url.PathEscape(appID), url.PathEscape(colName), url.PathEscape(itemID)), payload)
		res["vault_key"] = vk
		printJSON(res)

	case "remove", "delete", "rm":
		itemID := strings.TrimSpace(*idFlag)
		if itemID == "" && fs.NArg() >= 1 {
			itemID = strings.TrimSpace(fs.Arg(0))
		}
		if itemID == "" {
			log.Fatal("--id <item-id> is required for col remove")
		}
		res := requestRawJSON(http.MethodDelete, fmt.Sprintf("%s/api/v1/apps/vault/%s/app/%s/collection/%s/%s",
			srvURL, url.PathEscape(vk), url.PathEscape(appID), url.PathEscape(colName), url.PathEscape(itemID)), nil)
		res["vault_key"] = vk
		printJSON(res)

	default:
		log.Fatalf("unknown col subcommand %q (expected list|upsert|patch|remove)", action)
	}
}

func runDispatch(args []string) {
	fs := flag.NewFlagSet("dispatch", flag.ExitOnError)
	cf := bindCommonFlags(fs)
	appFlag := fs.String("app", "", "App ID")
	action := fs.String("action", "cli_trigger", "Action label")
	title := fs.String("title", "", "Summary title")
	prompt := fs.String("prompt", "", "Instruction text")
	_ = fs.Parse(reorderFlagsFirst(args, map[string]bool{"json-out": true}))
	appID := normalizeAppID(*appFlag)
	if appID == "" || strings.TrimSpace(*prompt) == "" {
		log.Fatal("usage: artifacts-app dispatch --app <app-id> --prompt \"...\" [--title \"...\"]")
	}
	srvURL := ensureDaemonReady(*cf.server)
	env := resolveVault(srvURL, cf)
	vk := vaultKeyOf(env)
	res := postJSON(fmt.Sprintf("%s/api/v1/apps/vault/%s/app/%s/dispatch",
		srvURL, url.PathEscape(vk), url.PathEscape(appID)), map[string]any{
		"action": *action,
		"title":  *title,
		"prompt": *prompt,
	})
	printJSON(res)
}

func runCapture(args []string) {
	fs := flag.NewFlagSet("capture", flag.ExitOnError)
	cf := bindCommonFlags(fs)
	instance := fs.String("instance", "", "Optional instance ID (?id=...)")
	outPath := fs.String("out", "", "Output PNG path (defaults to ./<app>_preview.png)")
	mobile := fs.Bool("mobile", false, "Capture in mobile viewport (390x844)")
	width := fs.Int("width", 1440, "Viewport width in CSS pixels")
	height := fs.Int("height", 920, "Viewport height in CSS pixels")
	lang := fs.String("lang", "", "Optional UI language override: en | zh")
	_ = fs.Parse(reorderFlagsFirst(args, map[string]bool{"json-out": true, "mobile": true}))
	if fs.NArg() < 1 {
		log.Fatal("usage: artifacts-app capture <app-id|url> [--instance <id>] [--mobile] [--out preview.png]")
	}

	w, h := *width, *height
	if *mobile {
		w, h = 390, 844
	}

	srvURL := ensureDaemonReady(*cf.server)
	env := resolveVault(srvURL, cf)
	arg := strings.TrimSpace(fs.Arg(0))
	targetURL := ""
	appID := "app"
	if strings.HasPrefix(arg, "http://") || strings.HasPrefix(arg, "https://") {
		targetURL = arg
	} else {
		appID = normalizeAppID(arg)
		baseLocal, _ := env["base_local"].(string)
		q := url.Values{}
		if strings.TrimSpace(*instance) != "" {
			q.Set("id", strings.TrimSpace(*instance))
		}
		if strings.TrimSpace(*lang) != "" {
			q.Set("lang", strings.TrimSpace(*lang))
		}
		targetURL = baseLocal + "/" + appID
		if len(q) > 0 {
			targetURL += "?" + q.Encode()
		}
	}

	dest := strings.TrimSpace(*outPath)
	if dest == "" {
		cwd, _ := os.Getwd()
		dest = filepath.Join(cwd, appID+"_preview.png")
	}
	res, err := office.CaptureURL(context.Background(), office.CaptureOptions{
		URL:        targetURL,
		OutPath:    dest,
		Width:      w,
		Height:     h,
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
	return requestRawJSON(http.MethodGet, u, nil)
}

func postJSON(u string, body any) map[string]any {
	raw, _ := json.Marshal(body)
	return requestRawJSON(http.MethodPost, u, raw)
}

func requestRawJSON(method, u string, raw []byte) map[string]any {
	var rdr io.Reader
	if len(raw) > 0 {
		rdr = bytes.NewReader(raw)
	}
	req, err := http.NewRequest(method, u, rdr)
	if err != nil {
		log.Fatalf("request %s %s: %v", method, u, err)
	}
	if len(raw) > 0 {
		req.Header.Set("Content-Type", "application/json")
	}
	if sec, err := apps.EnsureHostSecret(); err == nil && sec != "" {
		req.Header.Set(apps.HostSecretHeader, sec)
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

func runScheduleHelper(args []string) {
	if len(args) == 0 {
		args = []string{"list"}
	}
	action := strings.ToLower(args[0])
	rest := args[1:]

	fs := flag.NewFlagSet("schedule "+action, flag.ExitOnError)
	cf := bindCommonFlags(fs)
	idFlag := fs.String("id", "", "Item ID (optional for add, required for done/remove)")
	kindFlag := fs.String("kind", "event", "Item kind: event | task")
	titleFlag := fs.String("title", "", "Event or Task title")
	startFlag := fs.String("start", "", "Start time in RFC3339 ISO8601 (e.g. 2026-12-26T15:00:00+08:00)")
	endFlag := fs.String("end", "", "End time in RFC3339 ISO8601 (defaults to start + 1h for events)")
	dueFlag := fs.String("due", "", "Due time in RFC3339 ISO8601 (for tasks)")
	allDayFlag := fs.Bool("all-day", false, "All-day item")
	catFlag := fs.String("category", "", "Category: meeting | deadline | hearing | task | focus | personal")
	prioFlag := fs.String("priority", "medium", "Priority: high | medium | low")
	remindFlag := fs.String("remind", "", "Comma-separated advance reminder minutes, e.g. '1440,30,0' (use 'none' to disable)")
	locFlag := fs.String("location", "", "Location or meeting link")
	descFlag := fs.String("desc", "", "Notes or description")
	srcFlag := fs.String("source", "proactive_chat", "Source tag: proactive_chat | manual | meeting_minutes")
	statusFlag := fs.String("status", "", "Filter status for list: scheduled | completed")
	_ = fs.Parse(reorderFlagsFirst(rest, map[string]bool{"json-out": true, "all-day": true}))

	srvURL := ensureDaemonReady(*cf.server)
	env := resolveVault(srvURL, cf)
	vk := vaultKeyOf(env)

	switch action {
	case "list", "ls":
		res := getJSON(fmt.Sprintf("%s/api/v1/apps/vault/%s/app/calendar/collection/events", srvURL, url.PathEscape(vk)))
		if *statusFlag != "" || strings.TrimSpace(*kindFlag) != "" && hasExplicitFlag(rest, "kind") {
			rawItems, _ := res["items"].([]any)
			var filtered []any
			for _, it := range rawItems {
				m, ok := it.(map[string]any)
				if !ok {
					continue
				}
				if *statusFlag != "" && fmt.Sprint(m["status"]) != *statusFlag {
					continue
				}
				if hasExplicitFlag(rest, "kind") {
					k := fmt.Sprint(m["kind"])
					if k == "" || k == "<nil>" {
						k = "event"
					}
					if k != *kindFlag {
						continue
					}
				}
				filtered = append(filtered, m)
			}
			res["items"] = filtered
		}
		res["vault_key"] = vk
		printJSON(res)

	case "add", "upsert":
		title := strings.TrimSpace(*titleFlag)
		if title == "" {
			log.Fatal("--title \"...\" is required for schedule add")
		}
		kind := strings.ToLower(strings.TrimSpace(*kindFlag))
		if kind == "todo" {
			kind = "task"
		}
		if kind != "task" {
			kind = "event"
		}
		cat := strings.ToLower(strings.TrimSpace(*catFlag))
		if cat == "" {
			if kind == "task" {
				cat = "task"
			} else {
				cat = "meeting"
			}
		}
		startISO := strings.TrimSpace(*startFlag)
		endISO := strings.TrimSpace(*endFlag)
		dueISO := strings.TrimSpace(*dueFlag)
		if kind == "task" {
			if dueISO == "" && startISO != "" {
				dueISO = startISO
			}
			if startISO == "" && dueISO != "" {
				startISO = dueISO
			}
			if endISO == "" && dueISO != "" {
				if t, err := time.Parse(time.RFC3339, dueISO); err == nil {
					endISO = t.Add(30 * time.Minute).Format(time.RFC3339)
				}
			}
		} else {
			if startISO == "" && dueISO != "" {
				startISO = dueISO
			}
			if endISO == "" && startISO != "" {
				if t, err := time.Parse(time.RFC3339, startISO); err == nil {
					endISO = t.Add(1 * time.Hour).Format(time.RFC3339)
				}
			}
		}

		var rems []int
		remRaw := strings.TrimSpace(*remindFlag)
		if remRaw == "none" || remRaw == "[]" {
			rems = []int{}
		} else if remRaw != "" {
			for _, p := range strings.Split(remRaw, ",") {
				if n, err := strconv.Atoi(strings.TrimSpace(p)); err == nil && n >= 0 {
					rems = append(rems, n)
				}
			}
		} else {
			if cat == "deadline" || cat == "hearing" {
				rems = []int{1440, 60, 0}
			} else if startISO != "" || dueISO != "" {
				rems = []int{30, 0}
			} else {
				rems = []int{}
			}
		}

		item := map[string]any{
			"kind":               kind,
			"title":              title,
			"start_at":           startISO,
			"end_at":             endISO,
			"due_at":             dueISO,
			"all_day":            *allDayFlag,
			"category":           cat,
			"priority":           strings.ToLower(strings.TrimSpace(*prioFlag)),
			"remind_before_mins": rems,
			"location":           strings.TrimSpace(*locFlag),
			"description":        strings.TrimSpace(*descFlag),
			"source":             strings.TrimSpace(*srcFlag),
			"status":             "scheduled",
		}
		if strings.TrimSpace(*idFlag) != "" {
			item["id"] = strings.TrimSpace(*idFlag)
		} else if kind == "task" {
			item["id"] = fmt.Sprintf("tsk_%d", time.Now().UnixNano()%100000000)
		}
		res := postJSON(fmt.Sprintf("%s/api/v1/apps/vault/%s/app/calendar/collection/events?prepend=1",
			srvURL, url.PathEscape(vk)), item)
		res["vault_key"] = vk
		printJSON(res)

	case "done", "complete":
		itemID := strings.TrimSpace(*idFlag)
		if itemID == "" && fs.NArg() >= 1 {
			itemID = strings.TrimSpace(fs.Arg(0))
		}
		if itemID == "" {
			log.Fatal("--id <item-id> is required")
		}
		raw, _ := json.Marshal(map[string]any{"status": "completed", "completed": true})
		res := requestRawJSON(http.MethodPatch, fmt.Sprintf("%s/api/v1/apps/vault/%s/app/calendar/collection/events/%s",
			srvURL, url.PathEscape(vk), url.PathEscape(itemID)), raw)
		res["vault_key"] = vk
		printJSON(res)

	case "remove", "delete", "rm":
		itemID := strings.TrimSpace(*idFlag)
		if itemID == "" && fs.NArg() >= 1 {
			itemID = strings.TrimSpace(fs.Arg(0))
		}
		if itemID == "" {
			log.Fatal("--id <item-id> is required")
		}
		res := requestRawJSON(http.MethodDelete, fmt.Sprintf("%s/api/v1/apps/vault/%s/app/calendar/collection/events/%s",
			srvURL, url.PathEscape(vk), url.PathEscape(itemID)), nil)
		res["vault_key"] = vk
		printJSON(res)

	default:
		log.Fatalf("unknown schedule subcommand %q (expected add|list|done|remove)", action)
	}
}

func hasExplicitFlag(args []string, name string) bool {
	for _, a := range args {
		if a == "-"+name || a == "--"+name || strings.HasPrefix(a, "-"+name+"=") || strings.HasPrefix(a, "--"+name+"=") {
			return true
		}
	}
	return false
}

func runMeetingHelper(args []string) {
	if len(args) == 0 {
		args = []string{"list"}
	}
	action := strings.ToLower(args[0])
	rest := args[1:]

	fs := flag.NewFlagSet("meeting "+action, flag.ExitOnError)
	cf := bindCommonFlags(fs)
	idFlag := fs.String("id", "", "Meeting ID (mtg_...)")
	qaIDFlag := fs.String("qa-id", "", "Q&A item ID (qa_...)")
	minutesFlag := fs.String("minutes", "", "Inline Markdown meeting minutes")
	minutesFileFlag := fs.String("minutes-file", "", "Path to Markdown file containing meeting minutes")
	minutesStdinFlag := fs.Bool("minutes-stdin", false, "Read Markdown meeting minutes from stdin")
	actionsJSONFlag := fs.String("actions-json", "", "JSON array of action items: [{\"title\":\"...\",\"due_at\":\"...\",\"priority\":\"high\"}]")
	answerFlag := fs.String("answer", "", "Inline Markdown answer for meeting Q&A")
	answerFileFlag := fs.String("answer-file", "", "Path to Markdown file containing answer for meeting Q&A")
	answerStdinFlag := fs.Bool("answer-stdin", false, "Read Markdown Q&A answer from stdin")
	offsetFlag := fs.Int("offset", 0, "Character offset for meeting transcript")
	limitFlag := fs.Int("limit", 20000, "Character limit for meeting transcript")
	_ = fs.Parse(reorderFlagsFirst(rest, map[string]bool{"json-out": true, "minutes-stdin": true, "answer-stdin": true}))

	srvURL := ensureDaemonReady(*cf.server)
	env := resolveVault(srvURL, cf)
	vk := vaultKeyOf(env)

	switch action {
	case "list", "ls":
		res := getJSON(fmt.Sprintf("%s/api/v1/apps/vault/%s/app/calendar/meetings", srvURL, url.PathEscape(vk)))
		res["vault_key"] = vk
		printJSON(res)

	case "show", "get":
		mtgID := strings.TrimSpace(*idFlag)
		if mtgID == "" && fs.NArg() >= 1 {
			mtgID = strings.TrimSpace(fs.Arg(0))
		}
		if mtgID == "" {
			log.Fatal("--id <meeting-id> is required")
		}
		res := getJSON(fmt.Sprintf("%s/api/v1/apps/vault/%s/app/calendar/meetings/%s",
			srvURL, url.PathEscape(vk), url.PathEscape(mtgID)))
		res["vault_key"] = vk
		printJSON(res)

	case "transcript":
		mtgID := strings.TrimSpace(*idFlag)
		if mtgID == "" && fs.NArg() >= 1 {
			mtgID = strings.TrimSpace(fs.Arg(0))
		}
		if mtgID == "" {
			log.Fatal("--id <meeting-id> is required")
		}
		res := getJSON(fmt.Sprintf("%s/api/v1/apps/vault/%s/app/calendar/meetings/%s",
			srvURL, url.PathEscape(vk), url.PathEscape(mtgID)))
		txt, _ := res["transcript_md"].(string)
		runes := []rune(txt)
		off := *offsetFlag
		if off < 0 {
			off = 0
		}
		if off > len(runes) {
			off = len(runes)
		}
		end := off + *limitFlag
		if *limitFlag <= 0 || end > len(runes) {
			end = len(runes)
		}
		fmt.Println(string(runes[off:end]))

	case "save-minutes":
		mtgID := strings.TrimSpace(*idFlag)
		if mtgID == "" {
			log.Fatal("--id <meeting-id> is required")
		}
		md := strings.TrimSpace(*minutesFlag)
		if *minutesStdinFlag {
			b, err := io.ReadAll(io.LimitReader(os.Stdin, 4<<20))
			if err != nil {
				log.Fatalf("read stdin: %v", err)
			}
			md = strings.TrimSpace(string(b))
		} else if strings.TrimSpace(*minutesFileFlag) != "" {
			b, err := os.ReadFile(strings.TrimSpace(*minutesFileFlag))
			if err != nil {
				log.Fatalf("read --minutes-file: %v", err)
			}
			md = strings.TrimSpace(string(b))
		}
		if md == "" {
			log.Fatal("provide --minutes-stdin, --minutes-file <path.md>, or --minutes \"...\"")
		}
		patch := map[string]any{
			"minutes_md": md,
			"status":     "ready",
		}
		if strings.TrimSpace(*actionsJSONFlag) != "" {
			var actions []map[string]any
			if err := json.Unmarshal([]byte(strings.TrimSpace(*actionsJSONFlag)), &actions); err != nil {
				log.Fatalf("invalid --actions-json: %v", err)
			}
			patch["action_items"] = actions
		}
		raw, _ := json.Marshal(patch)
		res := requestRawJSON(http.MethodPatch, fmt.Sprintf("%s/api/v1/apps/vault/%s/app/calendar/meetings/%s",
			srvURL, url.PathEscape(vk), url.PathEscape(mtgID)), raw)
		res["vault_key"] = vk
		printJSON(res)

	case "reply-qa":
		mtgID := strings.TrimSpace(*idFlag)
		qaID := strings.TrimSpace(*qaIDFlag)
		if mtgID == "" || qaID == "" {
			log.Fatal("--id <meeting-id> and --qa-id <qa-id> are required")
		}
		ans := strings.TrimSpace(*answerFlag)
		if *answerStdinFlag {
			b, err := io.ReadAll(io.LimitReader(os.Stdin, 2<<20))
			if err != nil {
				log.Fatalf("read stdin: %v", err)
			}
			ans = strings.TrimSpace(string(b))
		} else if strings.TrimSpace(*answerFileFlag) != "" {
			b, err := os.ReadFile(strings.TrimSpace(*answerFileFlag))
			if err != nil {
				log.Fatalf("read --answer-file: %v", err)
			}
			ans = strings.TrimSpace(string(b))
		}
		if ans == "" {
			log.Fatal("provide --answer-stdin, --answer-file <path.md>, or --answer \"...\"")
		}
		res := postJSON(fmt.Sprintf("%s/api/v1/apps/vault/%s/app/calendar/meetings/%s/qa/%s/reply",
			srvURL, url.PathEscape(vk), url.PathEscape(mtgID), url.PathEscape(qaID)), map[string]any{
			"answer": ans,
		})
		res["vault_key"] = vk
		printJSON(res)

	case "prepare-asr", "asr":
		res := postJSON(fmt.Sprintf("%s/api/v1/apps/vault/%s/app/calendar/meetings/asr-prepare",
			srvURL, url.PathEscape(vk)), map[string]any{})
		printJSON(res)

	default:
		log.Fatalf("unknown meeting subcommand %q (expected list|show|save-minutes|reply-qa|prepare-asr)", action)
	}
}

func runBrowserWrapper(args []string) {
	// Split optional identity flags (--vault / --owner / --thread-id / --contact-id / --server) before "--" or first subcommand
	var wrapperFlags, browserArgs []string
	knownValueFlags := map[string]bool{
		"server": true, "vault": true, "owner": true,
		"contact-id": true, "thread-id": true, "dir": true, "session-id": true,
	}
	for i := 0; i < len(args); i++ {
		a := args[i]
		if a == "--" {
			browserArgs = append(browserArgs, args[i+1:]...)
			break
		}
		if strings.HasPrefix(a, "-") {
			name := strings.TrimLeft(a, "-")
			if eq := strings.IndexByte(name, '='); eq >= 0 {
				key := name[:eq]
				if knownValueFlags[key] {
					wrapperFlags = append(wrapperFlags, a)
					continue
				}
			} else if knownValueFlags[name] && i+1 < len(args) {
				wrapperFlags = append(wrapperFlags, a, args[i+1])
				i++
				continue
			}
		}
		browserArgs = append(browserArgs, args[i:]...)
		break
	}

	if len(browserArgs) == 0 {
		log.Fatal("usage: artifacts-app browser [--vault <vault_key>] [--] <open|snapshot|click|fill|get|close> [args...]")
	}

	fs := flag.NewFlagSet("browser", flag.ExitOnError)
	cf := bindCommonFlags(fs)
	_ = fs.Parse(wrapperFlags)

	srvURL := ensureDaemonReady(*cf.server)
	env := resolveVault(srvURL, cf)
	vk := vaultKeyOf(env)
	sess := apps.BrowserSessionForVault(vk)

	sub := strings.ToLower(strings.TrimSpace(browserArgs[0]))
	mutating := map[string]bool{
		"open": true, "goto": true, "navigate": true, "click": true,
		"fill": true, "type": true, "press": true, "select": true,
		"reload": true, "back": true, "forward": true, "close": true,
	}
	if mutating[sub] {
		ctrlRes := getJSON(fmt.Sprintf("%s/api/v1/apps/vault/%s/app/desk/desk/browser/control", srvURL, url.PathEscape(vk)))
		if ctrl, ok := ctrlRes["control"].(map[string]any); ok {
			if active, _ := ctrl["active"].(bool); active {
				fmt.Fprintf(os.Stderr, "PAUSED_FOR_HUMAN_TAKEOVER: The Owner is currently operating the live browser on Lawrence's Desk (Take Over lease active). Do NOT run mutating browser commands right now — wait for the user's 'Hand Back to Lawrence' callback.\n")
				os.Exit(75)
			}
		}
	}

	if (sub == "open" || sub == "goto" || sub == "navigate") && len(browserArgs) >= 2 {
		safeURL, err := apps.ValidateSafeExternalURL(browserArgs[1])
		if err != nil {
			log.Fatalf("blocked unsafe browser URL: %v", err)
		}
		browserArgs[1] = safeURL
	}

	mgr := apps.NewDeskBrowserManager(nil)
	bin := mgr.BinaryPath()
	if bin == "" {
		log.Fatal("agent-browser CLI is not installed on this host")
	}

	if sub == "open" || sub == "goto" || sub == "navigate" {
		vpCtx, vpCancel := context.WithTimeout(context.Background(), 5*time.Second)
		_ = exec.CommandContext(vpCtx, bin, "--session", sess, "set", "viewport", "1280", "800").Run()
		vpCancel()
	}

	finalArgs := append([]string{"--session", sess}, browserArgs...)
	cmd := exec.Command(bin, finalArgs...)
	cmd.Stdout = os.Stdout
	cmd.Stderr = os.Stderr
	cmd.Stdin = os.Stdin
	runErr := cmd.Run()

	if sub == "open" || sub == "goto" || sub == "navigate" {
		stCtx, stCancel := context.WithTimeout(context.Background(), 3*time.Second)
		_ = exec.CommandContext(stCtx, bin, "--session", sess, "stream", "enable").Run()
		stCancel()
	}

	if runErr != nil {
		if exitErr, ok := runErr.(*exec.ExitError); ok {
			os.Exit(exitErr.ExitCode())
		}
		os.Exit(1)
	}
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
