package apps

import (
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"
)

const RuntimeVersion = "0.8.0"

// Service exposes both the authenticated loopback management API (/api/v1/apps/...) used by the
// `artifacts-app` CLI and the standalone single-app browser surface (/app/<token>/<app_id>/...).
type Service struct {
	Store             *Store
	Registry          *Registry
	Resolver          *OwnerResolver
	Bridge            *SessionBridge
	Presence          *DeskPresenceMonitor
	DeskBrowser       *DeskBrowserManager
	HiddenRDP         *HiddenConsoleProxy
	Reminders         *CalendarReminderScheduler
	Meetings          *CalendarMeetingManager
	WorkspaceDocsFunc func(workspaceDir string) []DeskDocSummary
	WorkbenchURLFunc  func(workspaceDir string, isHost bool) string
	LocalBase         string
	LANBase           string
	HTTPSLANBase      string
}

func NewService(store *Store, registry *Registry, resolver *OwnerResolver, localBase, lanBase string) *Service {
	_, _ = EnsureHostSecret()
	publicBase := ResolvePublicBaseURL(lanBase)
	presence := NewDeskPresenceMonitor(store, resolver)
	presence.Start()
	browserMgr := NewDeskBrowserManager(store)
	bridge := NewSessionBridge(store, resolver)
	homeDir := filepath.Dir(store.RootDir())
	svc := &Service{
		Store:       store,
		Registry:    registry,
		Resolver:    resolver,
		Bridge:      bridge,
		Presence:    presence,
		DeskBrowser: browserMgr,
		HiddenRDP:   NewHiddenConsoleProxy(),
		LocalBase:   strings.TrimRight(localBase, "/"),
		LANBase:     publicBase,
	}
	svc.Reminders = NewCalendarReminderScheduler(store, resolver, func() string { return svc.LANBase })
	svc.Reminders.Start()
	svc.Meetings = NewCalendarMeetingManager(homeDir, store, registry, bridge, func() string { return svc.LANBase })
	return svc
}

func (svc *Service) Close() {
	if svc.Reminders != nil {
		svc.Reminders.Stop()
	}
	if svc.Meetings != nil {
		svc.Meetings.Stop()
	}
	if svc.Presence != nil {
		svc.Presence.Stop()
	}
	if svc.DeskBrowser != nil {
		svc.DeskBrowser.Stop()
	}
}

func (svc *Service) RegisterRoutes(mux *http.ServeMux) {
	// Authenticated host CLI management routes (requires unproxied loopback + 0600 host.secret)
	mux.HandleFunc("/api/v1/apps/resolve", svc.handleResolve)
	mux.HandleFunc("/api/v1/apps/vaults", svc.handleListVaults)
	mux.HandleFunc("/api/v1/apps/registry", svc.handleRegistry)
	mux.HandleFunc("/api/v1/apps/vault/", svc.handleVaultMgmt)

	// Personal tokenized single-app browser surface (/app/<token>/<app_id>/...)
	mux.HandleFunc("/app/", svc.handlePersonalApp)

	// Hidden on-demand Remote Desktop proxy (/rdp/* -> plain 404 unless `remote-desktop start` is running)
	if svc.HiddenRDP != nil {
		mux.Handle("/rdp", svc.HiddenRDP)
		mux.Handle("/rdp/", svc.HiddenRDP)
	}
}

func isLoopback(r *http.Request) bool {
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		host = r.RemoteAddr
	}
	ip := net.ParseIP(strings.Trim(host, "[]"))
	return ip != nil && ip.IsLoopback()
}

func writeJSON(w http.ResponseWriter, code int, v any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(code)
	_ = json.NewEncoder(w).Encode(v)
}

func decodeJSON(r *http.Request, dst any) error {
	return json.NewDecoder(io.LimitReader(r.Body, 16<<20)).Decode(dst)
}

// ── Authenticated Host CLI Handlers ──

func (svc *Service) handleResolve(w http.ResponseWriter, r *http.Request) {
	if !IsAuthorizedHostManagement(r) {
		writeJSON(w, http.StatusForbidden, map[string]any{"ok": false, "error": "host management secret required"})
		return
	}
	if r.Method != http.MethodPost {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]any{"ok": false, "error": "POST required"})
		return
	}
	var ctx CallerContext
	if err := decodeJSON(r, &ctx); err != nil && err != io.EOF {
		writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": err.Error()})
		return
	}
	if strings.TrimSpace(os.Getenv("LAWRENCE_IS_GROUP")) == "1" {
		writeJSON(w, http.StatusForbidden, map[string]any{
			"ok":    false,
			"error": "personal Artifacts App links are per-Owner and cannot be opened in group chats; use a 1:1 direct thread",
		})
		return
	}
	if ev := strings.TrimSpace(ctx.ExplicitVault); ev != "" {
		if err := ValidateVaultKey(ev); err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": err.Error()})
			return
		}
		if strings.HasPrefix(ev, "thread-") {
			writeJSON(w, http.StatusForbidden, map[string]any{
				"ok":    false,
				"error": "group thread vaults cannot open personal Owner Artifacts Apps",
			})
			return
		}
		meta := svc.resolveExplicitVault(ev, ctx)
		writeJSON(w, http.StatusOK, svc.buildVaultEnvelope(meta))
		return
	}
	resolved := svc.Resolver.Resolve(ctx)
	if resolved.Kind == "thread" {
		writeJSON(w, http.StatusForbidden, map[string]any{
			"ok":    false,
			"error": "personal Artifacts App links carry an Owner capability token and are not supported in group chats; use a 1:1 direct thread",
		})
		return
	}
	meta := svc.Store.EnsureVault(resolved)
	writeJSON(w, http.StatusOK, svc.buildVaultEnvelope(meta))
}

// resolveExplicitVault ensures that if a caller passes a legacy `contact-<id>` vault key
// after that contact has been assigned a whitelist `lawrence_owner`, it transparently
// redirects and merges into `owner-<name>` instead of resurrecting a duplicate `contact-<id>` directory.
func (svc *Service) resolveExplicitVault(vaultKey string, ctx CallerContext) VaultMeta {
	vk := strings.TrimSpace(vaultKey)
	if strings.HasPrefix(vk, "contact-") {
		if cid, err := strconv.Atoi(strings.TrimPrefix(vk, "contact-")); err == nil && cid > 0 {
			c := ctx
			c.ExplicitVault = ""
			c.ExplicitOwner = ""
			c.ContactID = cid
			res := svc.Resolver.Resolve(c)
			if res.Kind == "owner" && res.VaultKey != vk {
				meta := svc.Store.EnsureVault(res)
				_ = os.RemoveAll(filepath.Join(svc.Store.RootDir(), fmt.Sprintf("contact-%d", cid)))
				return meta
			}
		}
	}
	if existing, ok := svc.Store.VaultByKey(vk); ok {
		return existing
	}
	return svc.Store.EnsureVault(ResolvedIdentity{
		VaultKey:    vk,
		Kind:        "owner",
		DisplayName: vk,
		Binding: SessionBinding{
			ThreadID:     ctx.ThreadID,
			ContactID:    ctx.ContactID,
			WorkspaceDir: ctx.WorkspaceDir,
			SessionID:    ctx.SessionID,
		},
	})
}

func (svc *Service) buildVaultEnvelope(meta VaultMeta) map[string]any {
	tok := meta.AccessToken
	manifests := svc.Registry.List()
	urls := map[string]map[string]string{}
	for _, m := range manifests {
		p := fmt.Sprintf("/app/%s/%s", tok, m.ID)
		entry := map[string]string{
			"local_url": svc.LocalBase + p,
			"lan_url":   svc.LANBase + p,
			"skill_id":  m.SkillID,
		}
		if svc.HTTPSLANBase != "" {
			entry["https_lan_url"] = strings.TrimRight(svc.HTTPSLANBase, "/") + p
		}
		urls[m.ID] = entry
		if m.ID == "subscriptions" {
			urls["feed"] = urls[m.ID]
		} else if m.ID == "calendar" {
			urls["schedule"] = urls[m.ID]
		}
	}
	env := map[string]any{
		"ok":         true,
		"vault":      meta,
		"apps":       manifests,
		"app_urls":   urls,
		"base_local": fmt.Sprintf("%s/app/%s", svc.LocalBase, tok),
		"base_lan":   fmt.Sprintf("%s/app/%s", svc.LANBase, tok),
	}
	if svc.HTTPSLANBase != "" {
		env["base_https_lan"] = fmt.Sprintf("%s/app/%s", strings.TrimRight(svc.HTTPSLANBase, "/"), tok)
	}
	return env
}

func (svc *Service) handleListVaults(w http.ResponseWriter, r *http.Request) {
	if !IsAuthorizedHostManagement(r) {
		writeJSON(w, http.StatusForbidden, map[string]any{"ok": false, "error": "host management secret required"})
		return
	}
	vaults := svc.Store.ListVaults()
	items := make([]map[string]any, 0, len(vaults))
	for _, v := range vaults {
		items = append(items, svc.buildVaultEnvelope(v))
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "vaults": items})
}

func (svc *Service) handleRegistry(w http.ResponseWriter, r *http.Request) {
	if !IsAuthorizedHostManagement(r) {
		writeJSON(w, http.StatusForbidden, map[string]any{"ok": false, "error": "host management secret required"})
		return
	}
	switch r.Method {
	case http.MethodGet:
		writeJSON(w, http.StatusOK, map[string]any{"ok": true, "apps": svc.Registry.List()})
	case http.MethodPost:
		var req struct {
			Dir string `json:"dir"`
		}
		if err := decodeJSON(r, &req); err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": err.Error()})
			return
		}
		m, err := svc.Registry.RegisterFromDir(req.Dir)
		if err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": err.Error()})
			return
		}
		writeJSON(w, http.StatusCreated, map[string]any{"ok": true, "app": m})
	default:
		writeJSON(w, http.StatusMethodNotAllowed, map[string]any{"ok": false, "error": "GET or POST required"})
	}
}

// /api/v1/apps/vault/<vault_key>/app/<app_id>/...
func (svc *Service) handleVaultMgmt(w http.ResponseWriter, r *http.Request) {
	if !IsAuthorizedHostManagement(r) {
		writeJSON(w, http.StatusForbidden, map[string]any{"ok": false, "error": "host management secret required"})
		return
	}
	rest := strings.Trim(strings.TrimPrefix(r.URL.Path, "/api/v1/apps/vault/"), "/")
	parts := strings.Split(rest, "/")
	if len(parts) < 4 || parts[1] != "app" {
		writeJSON(w, http.StatusNotFound, map[string]any{"ok": false, "error": "expected /api/v1/apps/vault/<vault_key>/app/<app_id>/<action>"})
		return
	}
	vaultKey := strings.TrimSpace(parts[0])
	if err := ValidateVaultKey(vaultKey); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": err.Error()})
		return
	}
	appID := CanonicalAppID(parts[2])
	meta := svc.resolveExplicitVault(vaultKey, CallerContext{})
	manifest, ok := svc.Registry.Get(appID)
	if !ok {
		// Allow headless CLI writes into an app data namespace even before UI is registered
		manifest = AppManifest{ID: appID, SkillID: "app-" + appID, TitleEN: appID}
	}
	svc.serveAppAPI(w, r, meta, manifest, parts[3:])
}

// ── Personal Tokenized Single-App Browser Handlers (/app/<token>/<app_id>/...) ──

func (svc *Service) handlePersonalApp(w http.ResponseWriter, r *http.Request) {
	rest := strings.Trim(strings.TrimPrefix(r.URL.Path, "/app/"), "/")
	if rest == "" {
		http.NotFound(w, r)
		return
	}
	parts := strings.Split(rest, "/")
	token := strings.TrimSpace(parts[0])
	meta, ok := svc.Store.VaultByToken(token)
	if !ok || meta.Kind == "thread" {
		w.Header().Set("Content-Type", "text/plain; charset=utf-8")
		w.WriteHeader(http.StatusNotFound)
		_, _ = w.Write([]byte("Invalid or expired Owner Vault access token."))
		return
	}
	if len(parts) < 2 {
		w.Header().Set("Content-Type", "text/plain; charset=utf-8")
		w.WriteHeader(http.StatusNotFound)
		_, _ = w.Write([]byte("Missing <app_id> in /app/<token>/<app_id>."))
		return
	}

	appSlug := strings.ToLower(strings.TrimSpace(parts[1]))
	manifest, ok := svc.Registry.Get(appSlug)
	if !ok {
		w.Header().Set("Content-Type", "text/plain; charset=utf-8")
		w.WriteHeader(http.StatusNotFound)
		_, _ = fmt.Fprintf(w, "App %q is not installed in the runtime registry.", appSlug)
		return
	}

	// Render standalone App UI HTML
	if len(parts) == 2 {
		rawHTML, err := os.ReadFile(manifest.UIFile)
		if err != nil {
			http.Error(w, "Failed to read App UI bundle", http.StatusInternalServerError)
			return
		}
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.Header().Set("Cache-Control", "no-store")
		_, _ = w.Write([]byte(InjectRuntimeScript(string(rawHTML), token, manifest.ID)))
		return
	}

	// Dynamic runtime.js SDK for this (Owner, App)
	if len(parts) == 3 && parts[2] == "runtime.js" {
		dispatches := svc.Store.ListDispatches(meta.VaultKey, manifest.ID, 15)
		w.Header().Set("Content-Type", "application/javascript; charset=utf-8")
		w.Header().Set("Cache-Control", "no-store")
		_, _ = w.Write([]byte(BuildRuntimeJS(meta, manifest, dispatches, svc.HTTPSLANBase)))
		return
	}

	if parts[2] == "api" && len(parts) >= 4 {
		svc.serveAppAPI(w, r, meta, manifest, parts[3:])
		return
	}

	http.NotFound(w, r)
}

func (svc *Service) serveAppAPI(w http.ResponseWriter, r *http.Request, meta VaultMeta, manifest AppManifest, segs []string) {
	vk := meta.VaultKey
	appID := manifest.ID

	switch segs[0] {
	case "events":
		if r.Method == http.MethodGet {
			svc.handleSSE(w, r, vk, appID)
			return
		}

	case "keys":
		if r.Method == http.MethodGet {
			keys, err := svc.Store.ListKeys(vk, appID, r.URL.Query().Get("prefix"))
			if err != nil {
				writeJSON(w, http.StatusBadRequest, map[string]any{"error": err.Error()})
				return
			}
			writeJSON(w, http.StatusOK, map[string]any{"ok": true, "keys": keys})
			return
		}

	case "storage":
		if len(segs) == 2 {
			key := segs[1]
			switch r.Method {
			case http.MethodGet:
				val, exists, err := svc.Store.GetData(vk, appID, key)
				if err != nil {
					writeJSON(w, http.StatusBadRequest, map[string]any{"error": err.Error()})
					return
				}
				writeJSON(w, http.StatusOK, map[string]any{"ok": true, "key": key, "exists": exists, "value": val})
				return
			case http.MethodPut, http.MethodPost:
				raw, err := io.ReadAll(io.LimitReader(r.Body, 16<<20))
				if err != nil {
					writeJSON(w, http.StatusBadRequest, map[string]any{"error": err.Error()})
					return
				}
				if err := svc.Store.SetData(vk, appID, key, json.RawMessage(raw)); err != nil {
					writeJSON(w, http.StatusBadRequest, map[string]any{"error": err.Error()})
					return
				}
				writeJSON(w, http.StatusOK, map[string]any{"ok": true, "key": key})
				return
			case http.MethodPatch:
				var patch map[string]any
				if err := decodeJSON(r, &patch); err != nil {
					writeJSON(w, http.StatusBadRequest, map[string]any{"error": err.Error()})
					return
				}
				merged, err := svc.Store.PatchData(vk, appID, key, patch)
				if err != nil {
					writeJSON(w, http.StatusBadRequest, map[string]any{"error": err.Error()})
					return
				}
				writeJSON(w, http.StatusOK, map[string]any{"ok": true, "key": key, "value": merged})
				return
			case http.MethodDelete:
				if err := svc.Store.DeleteData(vk, appID, key); err != nil {
					writeJSON(w, http.StatusBadRequest, map[string]any{"error": err.Error()})
					return
				}
				writeJSON(w, http.StatusOK, map[string]any{"ok": true, "deleted": key})
				return
			}
		}

	case "collection":
		if len(segs) == 2 {
			col := segs[1]
			switch r.Method {
			case http.MethodGet:
				items, err := svc.Store.ListCollection(vk, appID, col)
				if err != nil {
					writeJSON(w, http.StatusBadRequest, map[string]any{"error": err.Error()})
					return
				}
				writeJSON(w, http.StatusOK, map[string]any{"ok": true, "collection": col, "items": items})
				return
			case http.MethodPost:
				var item map[string]any
				if err := decodeJSON(r, &item); err != nil {
					writeJSON(w, http.StatusBadRequest, map[string]any{"error": err.Error()})
					return
				}
				prepend := r.URL.Query().Get("prepend") == "1" || r.URL.Query().Get("prepend") == "true"
				saved, err := svc.Store.UpsertCollectionItem(vk, appID, col, item, prepend)
				if err != nil {
					writeJSON(w, http.StatusBadRequest, map[string]any{"error": err.Error()})
					return
				}
				writeJSON(w, http.StatusCreated, map[string]any{"ok": true, "item": saved})
				return
			}
		}
		if len(segs) == 3 {
			col, itemID := segs[1], segs[2]
			switch r.Method {
			case http.MethodPatch, http.MethodPut:
				var patch map[string]any
				if err := decodeJSON(r, &patch); err != nil {
					writeJSON(w, http.StatusBadRequest, map[string]any{"error": err.Error()})
					return
				}
				saved, err := svc.Store.PatchCollectionItem(vk, appID, col, itemID, patch)
				if err != nil {
					writeJSON(w, http.StatusNotFound, map[string]any{"error": err.Error()})
					return
				}
				writeJSON(w, http.StatusOK, map[string]any{"ok": true, "item": saved})
				return
			case http.MethodDelete:
				if err := svc.Store.RemoveCollectionItem(vk, appID, col, itemID); err != nil {
					writeJSON(w, http.StatusNotFound, map[string]any{"error": err.Error()})
					return
				}
				writeJSON(w, http.StatusOK, map[string]any{"ok": true, "deleted": itemID})
				return
			}
		}

	case "dispatch":
		switch r.Method {
		case http.MethodGet:
			writeJSON(w, http.StatusOK, map[string]any{"ok": true, "dispatches": svc.Store.ListDispatches(vk, appID, 20)})
			return
		case http.MethodPost:
			var req DispatchRequest
			if err := decodeJSON(r, &req); err != nil {
				writeJSON(w, http.StatusBadRequest, map[string]any{"error": err.Error()})
				return
			}
			// Automatically release any human Take Over control lease upon explicit Hand Back!
			if req.Action == "desk_browser_handback" && svc.DeskBrowser != nil {
				svc.DeskBrowser.ForceReleaseControl(vk)
			}
			appURL := fmt.Sprintf("%s/app/%s/%s", svc.LANBase, meta.AccessToken, appID)
			if strings.TrimSpace(req.InstanceID) != "" {
				appURL += "?id=" + strings.TrimSpace(req.InstanceID)
			}
			rec, err := svc.Bridge.Dispatch(meta, manifest, req, appURL)
			if err != nil {
				writeJSON(w, http.StatusInternalServerError, map[string]any{"error": err.Error()})
				return
			}
			writeJSON(w, http.StatusAccepted, map[string]any{"ok": true, "dispatch": rec})
			return
		}

	case "meetings":
		if appID != "calendar" || svc.Meetings == nil {
			writeJSON(w, http.StatusNotFound, map[string]any{"error": "meetings endpoint is scoped to app-calendar"})
			return
		}
		svc.Meetings.ServeHTTP(w, r, meta, segs[1:])
		return

	case "desk":
		if appID != "desk" || meta.Kind == "thread" {
			writeJSON(w, http.StatusNotFound, map[string]any{"error": "desk API is scoped strictly to lawrence-desk"})
			return
		}
		svc.handleDeskAPI(w, r, meta, segs[1:])
		return
	}

	writeJSON(w, http.StatusNotFound, map[string]any{"error": "unknown app runtime endpoint"})
}

func (svc *Service) handleSSE(w http.ResponseWriter, r *http.Request, vaultKey, appID string) {
	flusher, ok := w.(http.Flusher)
	if !ok {
		http.Error(w, "streaming unsupported", http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "text/event-stream; charset=utf-8")
	w.Header().Set("Cache-Control", "no-cache")
	w.Header().Set("Connection", "keep-alive")
	w.Header().Set("X-Accel-Buffering", "no")

	subApp := appID
	if r.URL.Query().Get("scope") == "vault" {
		subApp = ""
	}
	ch, unsub := svc.Store.Subscribe(vaultKey, subApp)
	defer unsub()

	_, _ = fmt.Fprintf(w, "data: {\"type\":\"connected\",\"vault_key\":%q,\"app_id\":%q}\n\n", vaultKey, appID)
	flusher.Flush()

	keepalive := time.NewTicker(20 * time.Second)
	defer keepalive.Stop()

	ctx := r.Context()
	for {
		select {
		case <-ctx.Done():
			return
		case <-keepalive.C:
			_, _ = w.Write([]byte(": ping\n\n"))
			flusher.Flush()
		case msg := <-ch:
			raw, err := json.Marshal(msg)
			if err != nil {
				continue
			}
			_, _ = fmt.Fprintf(w, "data: %s\n\n", string(raw))
			flusher.Flush()
		}
	}
}

func (svc *Service) handleDeskAPI(w http.ResponseWriter, r *http.Request, meta VaultMeta, segs []string) {
	if len(segs) == 0 || segs[0] == "overview" {
		if r.Method != http.MethodGet {
			writeJSON(w, http.StatusMethodNotAllowed, map[string]any{"error": "GET required"})
			return
		}
		presence := defaultIdlePresence()
		if svc.Presence != nil {
			presence = svc.Presence.Snapshot(meta)
		}
		browserSt := DeskBrowserStatus{SessionName: BrowserSessionForVault(meta.VaultKey)}
		var controlSt DeskControlLease
		if svc.DeskBrowser != nil {
			browserSt = svc.DeskBrowser.Status(meta.VaultKey)
			controlSt = svc.DeskBrowser.ControlState(meta.VaultKey)
		}

		// Gather strictly this Owner's personal desk items (today & upcoming schedule + pending tasks prioritized, stale past events excluded)
		rawCalEvents, _ := svc.Store.ListCollection(meta.VaultKey, "calendar", "events")
		calEvents, openEventsCount, todayEventsCount, openTasksCount := sortAndFilterDeskSchedule(rawCalEvents, time.Now())

		meetingsList, _ := svc.Store.ListCollection(meta.VaultKey, "calendar", "meetings")
		sort.SliceStable(meetingsList, func(i, j int) bool {
			return asInt64(meetingsList[i]["created_at_ms"]) > asInt64(meetingsList[j]["created_at_ms"])
		})
		recordingActive := false
		for _, mtg := range meetingsList {
			if strings.ToLower(strings.TrimSpace(asString(mtg["status"]))) == "recording" {
				recordingActive = true
				break
			}
		}

		subArticles, _ := svc.Store.ListCollection(meta.VaultKey, "subscriptions", "articles")
		sort.SliceStable(subArticles, func(i, j int) bool {
			ti := articleSortTimestampMs(subArticles[i])
			tj := articleSortTimestampMs(subArticles[j])
			return ti > tj
		})
		formsList, _ := svc.Store.ListCollection(meta.VaultKey, "form", "forms")
		pendingFormsCount := 0
		for _, f := range formsList {
			if strings.ToLower(strings.TrimSpace(asString(f["status"]))) != "submitted" {
				pendingFormsCount++
			}
		}

		var wsDocs []DeskDocSummary
		if svc.WorkspaceDocsFunc != nil {
			wsDocs = svc.WorkspaceDocsFunc(meta.ActiveBinding.WorkspaceDir)
		}
		if wsDocs == nil {
			wsDocs = []DeskDocSummary{}
		}

		installedApps := map[string]string{}
		var dockManifests []AppManifest
		for _, m := range svc.Registry.List() {
			if m.ID == "remote-desktop" {
				continue
			}
			installedApps[m.ID] = fmt.Sprintf("/app/%s/%s", meta.AccessToken, m.ID)
			if m.ID == "subscriptions" {
				installedApps["feed"] = installedApps[m.ID]
			} else if m.ID == "calendar" {
				installedApps["schedule"] = installedApps[m.ID]
			}
			if m.ID != "desk" {
				dockManifests = append(dockManifests, m)
			}
		}
		if svc.WorkbenchURLFunc != nil {
			if wb := strings.TrimSpace(svc.WorkbenchURLFunc(meta.ActiveBinding.WorkspaceDir, isLoopback(r))); wb != "" {
				installedApps["workbench"] = wb
			}
		} else {
			installedApps["workbench"] = "/"
		}

		writeJSON(w, http.StatusOK, map[string]any{
			"ok":              true,
			"owner":           meta,
			"presence":        presence,
			"browser":         browserSt,
			"browser_control": controlSt,
			"https_lan_base":  svc.HTTPSLANBase,
			"app_manifests":   dockManifests,
			"counts": map[string]any{
				"events":           openEventsCount,
				"today_events":     todayEventsCount,
				"tasks":            openTasksCount,
				"meetings":         len(meetingsList),
				"recording_active": recordingActive,
				"articles":         len(subArticles),
				"pending_forms":    pendingFormsCount,
				"docs":             len(wsDocs),
			},
			"desk_items": map[string]any{
				"events":         limitMaps(calEvents, 5),
				"meetings":       limitMaps(meetingsList, 2),
				"articles":       limitMaps(subArticles, 3),
				"forms":          limitMaps(formsList, 3),
				"workspace_docs": wsDocs,
			},
			"app_links": installedApps,
		})
		return
	}

	if segs[0] == "browser" && len(segs) >= 2 {
		if svc.DeskBrowser == nil {
			writeJSON(w, http.StatusServiceUnavailable, map[string]any{"error": "browser manager unavailable"})
			return
		}
		switch segs[1] {
		case "status":
			writeJSON(w, http.StatusOK, map[string]any{
				"ok":      true,
				"browser": svc.DeskBrowser.Status(meta.VaultKey),
				"control": svc.DeskBrowser.ControlState(meta.VaultKey),
			})
			return
		case "control":
			if r.Method == http.MethodDelete || r.Method == http.MethodPost {
				svc.DeskBrowser.ForceReleaseControl(meta.VaultKey)
			}
			writeJSON(w, http.StatusOK, map[string]any{
				"ok":      true,
				"control": svc.DeskBrowser.ControlState(meta.VaultKey),
			})
			return
		case "open":
			if r.Method != http.MethodPost {
				writeJSON(w, http.StatusMethodNotAllowed, map[string]any{"error": "POST required"})
				return
			}
			var req struct {
				URL string `json:"url"`
			}
			if err := decodeJSON(r, &req); err != nil {
				writeJSON(w, http.StatusBadRequest, map[string]any{"error": err.Error()})
				return
			}
			st, err := svc.DeskBrowser.Open(meta.VaultKey, req.URL)
			if err != nil {
				writeJSON(w, http.StatusBadRequest, map[string]any{"error": err.Error()})
				return
			}
			writeJSON(w, http.StatusOK, map[string]any{"ok": true, "browser": st})
			return
		case "close":
			if r.Method != http.MethodPost {
				writeJSON(w, http.StatusMethodNotAllowed, map[string]any{"error": "POST required"})
				return
			}
			_ = svc.DeskBrowser.Close(meta.VaultKey)
			writeJSON(w, http.StatusOK, map[string]any{"ok": true, "browser": svc.DeskBrowser.Status(meta.VaultKey)})
			return
		case "ws":
			svc.DeskBrowser.ServeStreamWS(w, r, meta)
			return
		}
	}

	if segs[0] == "tasks" {
		if len(segs) == 1 && r.Method == http.MethodPost {
			var req struct {
				Title    string `json:"title"`
				DueAt    string `json:"due_at"`
				Priority string `json:"priority"`
			}
			if err := decodeJSON(r, &req); err != nil {
				writeJSON(w, http.StatusBadRequest, map[string]any{"error": err.Error()})
				return
			}
			title := strings.TrimSpace(req.Title)
			if title == "" {
				writeJSON(w, http.StatusBadRequest, map[string]any{"error": "title is required"})
				return
			}
			if runes := []rune(title); len(runes) > 300 {
				title = string(runes[:300])
			}
			prio := strings.ToLower(strings.TrimSpace(req.Priority))
			if prio != "high" && prio != "low" {
				prio = "medium"
			}
			dueISO := strings.TrimSpace(req.DueAt)
			endISO := ""
			rems := []int{}
			if dueISO != "" {
				if t, ok := parseFlexibleScheduleTime(dueISO, false); ok {
					dueISO = t.Format(time.RFC3339)
					endISO = t.Add(30 * time.Minute).Format(time.RFC3339)
					rems = []int{30, 0}
				}
			}
			nowMs := time.Now().UnixMilli()
			item := map[string]any{
				"id":                 fmt.Sprintf("tsk_%d", time.Now().UnixNano()%100000000),
				"kind":               "task",
				"title":              title,
				"start_at":           dueISO,
				"end_at":             endISO,
				"due_at":             dueISO,
				"all_day":            false,
				"category":           "task",
				"priority":           prio,
				"remind_before_mins": rems,
				"source":             "desk_widget",
				"status":             "scheduled",
				"completed":          false,
				"created_at_ms":      nowMs,
				"updated_at_ms":      nowMs,
			}
			saved, err := svc.Store.UpsertCollectionItem(meta.VaultKey, "calendar", "events", item, true)
			if err != nil {
				writeJSON(w, http.StatusBadRequest, map[string]any{"error": err.Error()})
				return
			}
			writeJSON(w, http.StatusCreated, map[string]any{"ok": true, "item": saved})
			return
		}

		if len(segs) == 2 && (r.Method == http.MethodPatch || r.Method == http.MethodPost) {
			itemID := strings.TrimSpace(segs[1])
			if itemID == "" {
				writeJSON(w, http.StatusBadRequest, map[string]any{"error": "task id is required"})
				return
			}
			var req struct {
				Completed bool `json:"completed"`
			}
			if err := decodeJSON(r, &req); err != nil {
				writeJSON(w, http.StatusBadRequest, map[string]any{"error": err.Error()})
				return
			}
			status := "scheduled"
			if req.Completed {
				status = "completed"
			}
			patch := map[string]any{
				"completed":     req.Completed,
				"status":        status,
				"updated_at_ms": time.Now().UnixMilli(),
			}
			saved, err := svc.Store.PatchCollectionItem(meta.VaultKey, "calendar", "events", itemID, patch)
			if err != nil {
				writeJSON(w, http.StatusNotFound, map[string]any{"error": err.Error()})
				return
			}
			writeJSON(w, http.StatusOK, map[string]any{"ok": true, "item": saved})
			return
		}
	}

	writeJSON(w, http.StatusNotFound, map[string]any{"error": "unknown desk endpoint"})
}

func sortAndFilterDeskSchedule(raw []map[string]any, now time.Time) ([]map[string]any, int, int, int) {
	loc := now.Location()
	startOfToday := time.Date(now.Year(), now.Month(), now.Day(), 0, 0, 0, 0, loc)
	endOfToday := startOfToday.Add(24 * time.Hour)

	type scoredItem struct {
		item      map[string]any
		bucket    int // 0: today's events & due-today/overdue tasks, 1: open tasks, 2: upcoming future events
		hasAnchor bool
		anchorMs  int64
		recencyMs int64
	}

	var scored []scoredItem
	openEvents := 0
	todayEvents := 0
	openTasks := 0

	for _, item := range raw {
		st := strings.ToLower(strings.TrimSpace(asString(item["status"])))
		if st == "completed" || st == "done" || st == "cancelled" || asBool(item["completed"]) {
			continue
		}
		kind := strings.ToLower(strings.TrimSpace(asString(item["kind"])))
		cat := strings.ToLower(strings.TrimSpace(asString(item["category"])))
		isTask := kind == "task" || cat == "task" || cat == "todo"
		allDay := asBool(item["all_day"])
		recMs := asInt64(item["updated_at_ms"])
		if recMs == 0 {
			recMs = asInt64(item["created_at_ms"])
		}

		if isTask {
			openTasks++
			dueRaw := strings.TrimSpace(asString(item["due_at"]))
			if dueRaw == "" {
				dueRaw = strings.TrimSpace(asString(item["start_at"]))
			}
			if dueRaw != "" {
				if dueT, ok := parseFlexibleScheduleTime(dueRaw, allDay); ok {
					bucket := 1
					if dueT.Before(endOfToday) {
						bucket = 0
					}
					scored = append(scored, scoredItem{
						item:      item,
						bucket:    bucket,
						hasAnchor: true,
						anchorMs:  dueT.UnixMilli(),
						recencyMs: recMs,
					})
					continue
				}
			}
			scored = append(scored, scoredItem{
				item:      item,
				bucket:    1,
				hasAnchor: false,
				recencyMs: recMs,
			})
			continue
		}

		// Calendar event: exclude events whose end time is already before today 00:00 local time
		startRaw := strings.TrimSpace(asString(item["start_at"]))
		if startRaw == "" {
			startRaw = strings.TrimSpace(asString(item["due_at"]))
		}
		endRaw := strings.TrimSpace(asString(item["end_at"]))
		if startRaw == "" {
			openEvents++
			scored = append(scored, scoredItem{item: item, bucket: 2, recencyMs: recMs})
			continue
		}
		startT, ok := parseFlexibleScheduleTime(startRaw, allDay)
		if !ok {
			openEvents++
			scored = append(scored, scoredItem{item: item, bucket: 2, recencyMs: recMs})
			continue
		}
		endT := startT.Add(1 * time.Hour)
		if allDay {
			endT = time.Date(startT.Year(), startT.Month(), startT.Day(), 23, 59, 59, 0, loc)
		}
		if endRaw != "" {
			if parsedEnd, okEnd := parseFlexibleScheduleTime(endRaw, allDay); okEnd && parsedEnd.After(startT) {
				endT = parsedEnd
			}
		}
		if endT.Before(startOfToday) {
			continue
		}

		openEvents++
		isToday := startT.Before(endOfToday) && !endT.Before(startOfToday)
		bucket := 2
		if isToday {
			todayEvents++
			bucket = 0
		}
		scored = append(scored, scoredItem{
			item:      item,
			bucket:    bucket,
			hasAnchor: true,
			anchorMs:  startT.UnixMilli(),
			recencyMs: recMs,
		})
	}

	sort.SliceStable(scored, func(i, j int) bool {
		a, b := scored[i], scored[j]
		if a.bucket != b.bucket {
			return a.bucket < b.bucket
		}
		if a.hasAnchor != b.hasAnchor {
			return a.hasAnchor
		}
		if a.hasAnchor && b.hasAnchor && a.anchorMs != b.anchorMs {
			return a.anchorMs < b.anchorMs
		}
		return a.recencyMs > b.recencyMs
	})

	out := make([]map[string]any, 0, len(scored))
	for _, s := range scored {
		out = append(out, s.item)
	}
	return out, openEvents, todayEvents, openTasks
}

func articleSortTimestampMs(m map[string]any) int64 {
	if m == nil {
		return 0
	}
	for _, k := range []string{"published_at_ms", "updated_at_ms", "created_at_ms"} {
		if v := asInt64(m[k]); v > 0 {
			return v
		}
	}
	for _, k := range []string{"published_at", "created_at"} {
		if raw := strings.TrimSpace(asString(m[k])); raw != "" {
			if t, ok := parseFlexibleScheduleTime(raw, false); ok {
				return t.UnixMilli()
			}
		}
	}
	return 0
}

func limitMaps(in []map[string]any, n int) []map[string]any {
	if len(in) == 0 {
		return []map[string]any{}
	}
	if len(in) <= n {
		return in
	}
	return in[:n]
}
