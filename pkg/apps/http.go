package apps

import (
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"
)

// Service exposes both the loopback management API (/api/v1/apps/...) used by the
// `artifacts-app` CLI and the standalone single-app browser surface (/app/<token>/<app_id>/...).
type Service struct {
	Store             *Store
	Registry          *Registry
	Resolver          *OwnerResolver
	Bridge            *SessionBridge
	Presence          *DeskPresenceMonitor
	DeskBrowser       *DeskBrowserManager
	RDPProxy          *RemoteDesktopProxy
	WorkspaceDocsFunc func(workspaceDir string) []DeskDocSummary
	LocalBase         string
	LANBase           string
}

func NewService(store *Store, registry *Registry, resolver *OwnerResolver, localBase, lanBase string) *Service {
	presence := NewDeskPresenceMonitor(store, resolver)
	presence.Start()
	return &Service{
		Store:       store,
		Registry:    registry,
		Resolver:    resolver,
		Bridge:      NewSessionBridge(store, resolver),
		Presence:    presence,
		DeskBrowser: NewDeskBrowserManager(store),
		RDPProxy:    NewRemoteDesktopProxy(),
		LocalBase:   strings.TrimRight(localBase, "/"),
		LANBase:     strings.TrimRight(lanBase, "/"),
	}
}

func (svc *Service) RegisterRoutes(mux *http.ServeMux) {
	// Loopback host CLI management routes
	mux.HandleFunc("/api/v1/apps/resolve", svc.handleResolve)
	mux.HandleFunc("/api/v1/apps/vaults", svc.handleListVaults)
	mux.HandleFunc("/api/v1/apps/registry", svc.handleRegistry)
	mux.HandleFunc("/api/v1/apps/vault/", svc.handleVaultMgmt)

	// Personal tokenized single-app browser surface (/app/<token>/<app_id>/...)
	mux.HandleFunc("/app/", svc.handlePersonalApp)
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

// ── Loopback Host CLI Handlers ──

func (svc *Service) handleResolve(w http.ResponseWriter, r *http.Request) {
	if !isLoopback(r) {
		writeJSON(w, http.StatusForbidden, map[string]any{"error": "host loopback only"})
		return
	}
	if r.Method != http.MethodPost {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]any{"error": "POST required"})
		return
	}
	var ctx CallerContext
	if err := decodeJSON(r, &ctx); err != nil && err != io.EOF {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": err.Error()})
		return
	}
	if ev := strings.TrimSpace(ctx.ExplicitVault); ev != "" {
		meta := svc.resolveExplicitVault(ev, ctx)
		writeJSON(w, http.StatusOK, svc.buildVaultEnvelope(meta))
		return
	}
	resolved := svc.Resolver.Resolve(ctx)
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
				_ = os.RemoveAll(filepath.Join(svc.Store.RootDir(), vk))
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
		urls[m.ID] = map[string]string{
			"local_url": svc.LocalBase + p,
			"lan_url":   svc.LANBase + p,
			"skill_id":  m.SkillID,
		}
	}
	return map[string]any{
		"ok":         true,
		"vault":      meta,
		"apps":       manifests,
		"app_urls":   urls,
		"base_local": fmt.Sprintf("%s/app/%s", svc.LocalBase, tok),
		"base_lan":   fmt.Sprintf("%s/app/%s", svc.LANBase, tok),
	}
}

func (svc *Service) handleListVaults(w http.ResponseWriter, r *http.Request) {
	if !isLoopback(r) {
		writeJSON(w, http.StatusForbidden, map[string]any{"error": "host loopback only"})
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
	if !isLoopback(r) {
		writeJSON(w, http.StatusForbidden, map[string]any{"error": "host loopback only"})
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
			writeJSON(w, http.StatusBadRequest, map[string]any{"error": err.Error()})
			return
		}
		m, err := svc.Registry.RegisterFromDir(req.Dir)
		if err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]any{"error": err.Error()})
			return
		}
		writeJSON(w, http.StatusCreated, map[string]any{"ok": true, "app": m})
	default:
		writeJSON(w, http.StatusMethodNotAllowed, map[string]any{"error": "GET or POST required"})
	}
}

// /api/v1/apps/vault/<vault_key>/app/<app_id>/...
func (svc *Service) handleVaultMgmt(w http.ResponseWriter, r *http.Request) {
	if !isLoopback(r) {
		writeJSON(w, http.StatusForbidden, map[string]any{"error": "host loopback only"})
		return
	}
	rest := strings.Trim(strings.TrimPrefix(r.URL.Path, "/api/v1/apps/vault/"), "/")
	parts := strings.Split(rest, "/")
	if len(parts) < 4 || parts[1] != "app" {
		writeJSON(w, http.StatusNotFound, map[string]any{"error": "expected /api/v1/apps/vault/<vault_key>/app/<app_id>/<action>"})
		return
	}
	vaultKey := parts[0]
	appID := parts[2]
	meta := svc.resolveExplicitVault(vaultKey, CallerContext{})
	manifest, ok := svc.Registry.Get(appID)
	if !ok {
		// Allow headless CLI writes into an app namespace even before UI is registered
		manifest = AppManifest{ID: strings.ToLower(appID), SkillID: "app-" + strings.ToLower(appID), TitleEN: appID}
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
	if !ok {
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
		_, _ = w.Write([]byte(BuildRuntimeJS(meta, manifest, dispatches)))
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

	case "desk":
		svc.handleDeskAPI(w, r, meta, segs[1:])
		return

	case "rdp":
		svc.handleRDPAPI(w, r, meta, segs[1:])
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
		case msg, open := <-ch:
			if !open {
				return
			}
			raw, err := json.Marshal(msg)
			if err != nil {
				continue
			}
			_, _ = fmt.Fprintf(w, "data: %s\n\n", string(raw))
			flusher.Flush()
		}
	}
}

func (svc *Service) isPrimaryHostOwner(meta VaultMeta) bool {
	if meta.VaultKey == "host-default" {
		return true
	}
	for _, cid := range meta.LinkedContacts {
		if cid == 1 {
			return true
		}
	}
	if meta.ActiveBinding.ContactID == 1 {
		return true
	}
	vaults := svc.Store.ListVaults()
	return len(vaults) == 1 && vaults[0].VaultKey == meta.VaultKey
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
		if svc.DeskBrowser != nil {
			browserSt = svc.DeskBrowser.Status(meta.VaultKey)
		}

		// Gather strictly this Owner's personal desk items
		calEvents, _ := svc.Store.ListCollection(meta.VaultKey, "calendar", "events")
		subArticles, _ := svc.Store.ListCollection(meta.VaultKey, "subscriptions", "articles")
		formsList, _ := svc.Store.ListCollection(meta.VaultKey, "form", "forms")

		var wsDocs []DeskDocSummary
		if svc.WorkspaceDocsFunc != nil {
			wsDocs = svc.WorkspaceDocsFunc(meta.ActiveBinding.WorkspaceDir)
		}
		if wsDocs == nil {
			wsDocs = []DeskDocSummary{}
		}

		installedApps := map[string]string{}
		for _, m := range svc.Registry.List() {
			installedApps[m.ID] = fmt.Sprintf("/app/%s/%s", meta.AccessToken, m.ID)
		}
		_, rdpSkillInstalled := installedApps["remote-desktop"]

		writeJSON(w, http.StatusOK, map[string]any{
			"ok":       true,
			"owner":    meta,
			"presence": presence,
			"browser":  browserSt,
			"desk_items": map[string]any{
				"events":         limitMaps(calEvents, 4),
				"articles":       limitMaps(subArticles, 3),
				"forms":          limitMaps(formsList, 3),
				"workspace_docs": wsDocs,
			},
			"app_links": installedApps,
			"remote_desktop": map[string]any{
				"installed":        rdpSkillInstalled,
				"binary_available": svc.RDPProxy != nil && svc.RDPProxy.BinaryAvailable(),
				"url":              installedApps["remote-desktop"],
			},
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
			writeJSON(w, http.StatusOK, map[string]any{"ok": true, "browser": svc.DeskBrowser.Status(meta.VaultKey)})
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

	writeJSON(w, http.StatusNotFound, map[string]any{"error": "unknown desk endpoint"})
}

func (svc *Service) handleRDPAPI(w http.ResponseWriter, r *http.Request, meta VaultMeta, segs []string) {
	if svc.RDPProxy == nil {
		writeJSON(w, http.StatusServiceUnavailable, map[string]any{"error": "remote desktop proxy not configured"})
		return
	}
	svc.RDPProxy.ServeHTTP(w, r, meta, svc.Store.RootDir(), svc.isPrimaryHostOwner(meta), strings.Join(segs, "/"))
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
