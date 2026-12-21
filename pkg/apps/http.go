package apps

import (
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"strings"
	"time"
)

// Service exposes both the loopback management API (/api/v1/apps/...) used by the
// `artifacts-app` CLI and the personal tokenized browser surface (/app/<token>/...).
type Service struct {
	Store     *Store
	Resolver  *OwnerResolver
	Bridge    *SessionBridge
	LocalBase string
	LANBase   string
}

func NewService(store *Store, resolver *OwnerResolver, localBase, lanBase string) *Service {
	return &Service{
		Store:     store,
		Resolver:  resolver,
		Bridge:    NewSessionBridge(store, resolver),
		LocalBase: strings.TrimRight(localBase, "/"),
		LANBase:   strings.TrimRight(lanBase, "/"),
	}
}

func (svc *Service) RegisterRoutes(mux *http.ServeMux) {
	// Host-only CLI management endpoints
	mux.HandleFunc("/api/v1/apps/resolve", svc.handleResolve)
	mux.HandleFunc("/api/v1/apps/vaults", svc.handleListVaults)
	mux.HandleFunc("/api/v1/apps/vault/", svc.handleVaultMgmt)

	// Personal tokenized browser surface (single-user per Owner Vault, no multi-user share chrome)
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
	return json.NewDecoder(io.LimitReader(r.Body, 4<<20)).Decode(dst)
}

// ── Host-Only CLI Management Handlers ──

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
	// If ExplicitVault matches an already-created vault key directly, keep its identity intact
	if ev := strings.TrimSpace(ctx.ExplicitVault); ev != "" {
		if existing, ok := svc.Store.VaultByKey(ev); ok {
			writeJSON(w, http.StatusOK, svc.buildVaultEnvelope(existing))
			return
		}
	}
	resolved := svc.Resolver.Resolve(ctx)
	meta := svc.Store.EnsureVault(resolved)
	writeJSON(w, http.StatusOK, svc.buildVaultEnvelope(meta))
}

func (svc *Service) buildVaultEnvelope(meta VaultMeta) map[string]any {
	tok := meta.AccessToken
	calPath := fmt.Sprintf("/app/%s/calendar", tok)
	subPath := fmt.Sprintf("/app/%s/subscriptions", tok)
	return map[string]any{
		"ok":                    true,
		"vault":                 meta,
		"apps":                  BuiltinApps(tok),
		"calendar_url":          svc.LocalBase + calPath,
		"calendar_lan_url":      svc.LANBase + calPath,
		"subscriptions_url":     svc.LocalBase + subPath,
		"subscriptions_lan_url": svc.LANBase + subPath,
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

func (svc *Service) handleVaultMgmt(w http.ResponseWriter, r *http.Request) {
	if !isLoopback(r) {
		writeJSON(w, http.StatusForbidden, map[string]any{"error": "host loopback only"})
		return
	}
	rest := strings.Trim(strings.TrimPrefix(r.URL.Path, "/api/v1/apps/vault/"), "/")
	parts := strings.Split(rest, "/")
	if len(parts) < 2 {
		writeJSON(w, http.StatusNotFound, map[string]any{"error": "expected /api/v1/apps/vault/<vault_key>/<resource>"})
		return
	}
	vaultKey := parts[0]
	meta, ok := svc.Store.VaultByKey(vaultKey)
	if !ok {
		// Auto-initialize if explicit vault key requested by CLI
		meta = svc.Store.EnsureVault(ResolvedIdentity{
			VaultKey:    vaultKey,
			Kind:        "owner",
			DisplayName: vaultKey,
		})
	}
	svc.serveVaultResource(w, r, meta, parts[1:], true)
}

// ── Personal Tokenized Browser Handlers (/app/<token>/...) ──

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
		_, _ = w.Write([]byte("Invalid or expired Artifacts App token."))
		return
	}

	if len(parts) == 1 {
		http.Redirect(w, r, fmt.Sprintf("/app/%s/calendar", token), http.StatusFound)
		return
	}

	switch parts[1] {
	case AppCalendar, AppSubscriptions:
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.Header().Set("Cache-Control", "no-store")
		_, _ = w.Write([]byte(RenderAppHTML(parts[1], token)))
		return

	case "api":
		if len(parts) < 3 {
			writeJSON(w, http.StatusNotFound, map[string]any{"error": "missing api action"})
			return
		}
		if parts[2] == "bootstrap" && r.Method == http.MethodGet {
			events, _ := svc.Store.ListEvents(meta.VaultKey, "", "", "", "")
			conflicts, _ := svc.Store.DetectConflicts(meta.VaultKey, "", "")
			subs, _ := svc.Store.ListSubscriptions(meta.VaultKey)
			articles, _ := svc.Store.ListArticles(meta.VaultKey, "", false, false, "")
			dispatches := svc.Store.ListDispatches(meta.VaultKey, 15)
			writeJSON(w, http.StatusOK, map[string]any{
				"ok": true,
				"vault": map[string]any{
					"vault_key":        meta.VaultKey,
					"kind":             meta.Kind,
					"owner_name":       meta.OwnerName,
					"display_name":     meta.DisplayName,
					"linked_contacts":  meta.LinkedContacts,
					"bound_thread_id":  meta.ActiveBinding.ThreadID,
					"bound_channel":    meta.ActiveBinding.Channel,
					"bound_session_id": meta.ActiveBinding.SessionID,
					"workspace_name":   meta.ActiveBinding.WorkspaceName,
				},
				"apps":          BuiltinApps(token),
				"events":        events,
				"conflicts":     conflicts,
				"subscriptions": subs,
				"articles":      articles,
				"dispatches":    dispatches,
			})
			return
		}
		if parts[2] == "events" && r.Method == http.MethodGet {
			svc.handleSSE(w, r, meta.VaultKey)
			return
		}
		if parts[2] == "apps" {
			writeJSON(w, http.StatusForbidden, map[string]any{
				"error": "Built-in default apps (calendar, subscriptions) are immutable and cannot be modified.",
			})
			return
		}
		svc.serveVaultResource(w, r, meta, parts[2:], false)
		return

	default:
		http.NotFound(w, r)
	}
}

func (svc *Service) serveVaultResource(w http.ResponseWriter, r *http.Request, meta VaultMeta, segs []string, fromCLI bool) {
	vk := meta.VaultKey
	switch segs[0] {
	case "calendar":
		if len(segs) == 1 || (len(segs) == 2 && segs[1] == "events" && r.Method == http.MethodGet) {
			q := r.URL.Query()
			events, err := svc.Store.ListEvents(vk, q.Get("from"), q.Get("to"), q.Get("category"), q.Get("status"))
			if err != nil {
				writeJSON(w, http.StatusBadRequest, map[string]any{"error": err.Error()})
				return
			}
			conflicts, _ := svc.Store.DetectConflicts(vk, q.Get("from"), q.Get("to"))
			writeJSON(w, http.StatusOK, map[string]any{"ok": true, "events": events, "conflicts": conflicts})
			return
		}
		if len(segs) == 2 && segs[1] == "conflicts" && r.Method == http.MethodGet {
			q := r.URL.Query()
			conflicts, err := svc.Store.DetectConflicts(vk, q.Get("from"), q.Get("to"))
			if err != nil {
				writeJSON(w, http.StatusBadRequest, map[string]any{"error": err.Error()})
				return
			}
			writeJSON(w, http.StatusOK, map[string]any{"ok": true, "conflicts": conflicts, "count": len(conflicts)})
			return
		}
		if len(segs) == 2 && segs[1] == "sync" && r.Method == http.MethodPost {
			var req struct {
				Note string `json:"note"`
				From string `json:"from"`
				To   string `json:"to"`
			}
			_ = decodeJSON(r, &req)
			calURL := fmt.Sprintf("%s/app/%s/calendar", svc.LANBase, meta.AccessToken)
			rec, err := svc.Bridge.DispatchCalendarSync(meta, req.Note, req.From, req.To, calURL)
			if err != nil {
				writeJSON(w, http.StatusInternalServerError, map[string]any{"error": err.Error()})
				return
			}
			writeJSON(w, http.StatusAccepted, map[string]any{"ok": true, "dispatch": rec})
			return
		}
		if len(segs) >= 2 && segs[1] == "events" {
			if len(segs) == 2 && r.Method == http.MethodPost {
				var in CalendarEvent
				if err := decodeJSON(r, &in); err != nil {
					writeJSON(w, http.StatusBadRequest, map[string]any{"error": err.Error()})
					return
				}
				if fromCLI && in.Source == "" {
					in.Source = "lawrence"
				}
				ev, err := svc.Store.UpsertEvent(vk, in)
				if err != nil {
					writeJSON(w, http.StatusBadRequest, map[string]any{"error": err.Error()})
					return
				}
				conflicts, _ := svc.Store.DetectConflicts(vk, "", "")
				writeJSON(w, http.StatusCreated, map[string]any{"ok": true, "event": ev, "conflicts": conflicts})
				return
			}
			if len(segs) == 3 {
				evID := segs[2]
				switch r.Method {
				case http.MethodPut, http.MethodPatch:
					var in CalendarEvent
					if err := decodeJSON(r, &in); err != nil {
						writeJSON(w, http.StatusBadRequest, map[string]any{"error": err.Error()})
						return
					}
					in.ID = evID
					ev, err := svc.Store.UpsertEvent(vk, in)
					if err != nil {
						writeJSON(w, http.StatusBadRequest, map[string]any{"error": err.Error()})
						return
					}
					conflicts, _ := svc.Store.DetectConflicts(vk, "", "")
					writeJSON(w, http.StatusOK, map[string]any{"ok": true, "event": ev, "conflicts": conflicts})
					return
				case http.MethodDelete:
					if err := svc.Store.DeleteEvent(vk, evID); err != nil {
						writeJSON(w, http.StatusNotFound, map[string]any{"error": err.Error()})
						return
					}
					conflicts, _ := svc.Store.DetectConflicts(vk, "", "")
					writeJSON(w, http.StatusOK, map[string]any{"ok": true, "deleted": evID, "conflicts": conflicts})
					return
				}
			}
		}

	case "subscriptions":
		if len(segs) == 1 {
			switch r.Method {
			case http.MethodGet:
				subs, err := svc.Store.ListSubscriptions(vk)
				if err != nil {
					writeJSON(w, http.StatusBadRequest, map[string]any{"error": err.Error()})
					return
				}
				writeJSON(w, http.StatusOK, map[string]any{"ok": true, "subscriptions": subs})
				return
			case http.MethodPost:
				var req struct {
					Subscription
					Dispatch *bool `json:"dispatch,omitempty"`
				}
				if err := decodeJSON(r, &req); err != nil {
					writeJSON(w, http.StatusBadRequest, map[string]any{"error": err.Error()})
					return
				}
				saved, err := svc.Store.UpsertSubscription(vk, req.Subscription)
				if err != nil {
					writeJSON(w, http.StatusBadRequest, map[string]any{"error": err.Error()})
					return
				}
				// Browser submissions default to dispatching to Lawrence immediately; CLI defaults to false unless asked.
				shouldDispatch := !fromCLI
				if req.Dispatch != nil {
					shouldDispatch = *req.Dispatch
				}
				var disp *DispatchRecord
				if shouldDispatch {
					appURL := fmt.Sprintf("%s/app/%s/subscriptions", svc.LANBase, meta.AccessToken)
					if d, dErr := svc.Bridge.DispatchSubscriptionCreate(meta, saved, appURL); dErr == nil {
						disp = &d
					}
				}
				writeJSON(w, http.StatusCreated, map[string]any{
					"ok":           true,
					"subscription": saved,
					"dispatch":     disp,
				})
				return
			}
		}
		if len(segs) >= 2 {
			subID := segs[1]
			if len(segs) == 3 && segs[2] == "run" && r.Method == http.MethodPost {
				sub, ok := svc.Store.GetSubscription(vk, subID)
				if !ok {
					writeJSON(w, http.StatusNotFound, map[string]any{"error": "subscription not found"})
					return
				}
				appURL := fmt.Sprintf("%s/app/%s/subscriptions", svc.LANBase, meta.AccessToken)
				d, err := svc.Bridge.DispatchSubscriptionRunNow(meta, sub, appURL)
				if err != nil {
					writeJSON(w, http.StatusInternalServerError, map[string]any{"error": err.Error()})
					return
				}
				writeJSON(w, http.StatusAccepted, map[string]any{"ok": true, "dispatch": d})
				return
			}
			switch r.Method {
			case http.MethodPatch, http.MethodPut:
				var body struct {
					Title              *string   `json:"title,omitempty"`
					Icon               *string   `json:"icon,omitempty"`
					Color              *string   `json:"color,omitempty"`
					Prompt             *string   `json:"prompt,omitempty"`
					Sources            *[]string `json:"sources,omitempty"`
					Frequency          *string   `json:"frequency,omitempty"`
					TimeOfDay          *string   `json:"time_of_day,omitempty"`
					Weekday            *int      `json:"weekday,omitempty"`
					CronExpr           *string   `json:"cron_expr,omitempty"`
					Timezone           *string   `json:"timezone,omitempty"`
					Status             string    `json:"status,omitempty"`
					LawrenceScheduleID string    `json:"lawrence_schedule_id,omitempty"`
					Dispatch           *bool     `json:"dispatch,omitempty"`
				}
				if err := decodeJSON(r, &body); err != nil {
					writeJSON(w, http.StatusBadRequest, map[string]any{"error": err.Error()})
					return
				}
				// Lightweight status / schedule_id patch (commonly called by Lawrence CLI after `lawrence schedule create`)
				if body.Title == nil && body.Prompt == nil && body.Frequency == nil && body.CronExpr == nil {
					prev, _ := svc.Store.GetSubscription(vk, subID)
					updated, err := svc.Store.PatchSubscriptionMeta(vk, subID, body.Status, body.LawrenceScheduleID)
					if err != nil {
						writeJSON(w, http.StatusNotFound, map[string]any{"error": err.Error()})
						return
					}
					if !fromCLI && prev.LawrenceScheduleID != "" && prev.Status != updated.Status {
						if updated.Status == "paused" {
							_, _ = svc.Bridge.DispatchSubscriptionStatusChange(meta, updated, "disable")
						} else if updated.Status == "active" {
							_, _ = svc.Bridge.DispatchSubscriptionStatusChange(meta, updated, "enable")
						}
					}
					writeJSON(w, http.StatusOK, map[string]any{"ok": true, "subscription": updated})
					return
				}
				cur, ok := svc.Store.GetSubscription(vk, subID)
				if !ok {
					writeJSON(w, http.StatusNotFound, map[string]any{"error": "subscription not found"})
					return
				}
				if body.Title != nil {
					cur.Title = *body.Title
				}
				if body.Icon != nil {
					cur.Icon = *body.Icon
				}
				if body.Color != nil {
					cur.Color = *body.Color
				}
				if body.Prompt != nil {
					cur.Prompt = *body.Prompt
				}
				if body.Sources != nil {
					cur.Sources = *body.Sources
				}
				if body.Frequency != nil {
					cur.Frequency = *body.Frequency
				}
				if body.TimeOfDay != nil {
					cur.TimeOfDay = *body.TimeOfDay
				}
				if body.Weekday != nil {
					cur.Weekday = *body.Weekday
				}
				if body.CronExpr != nil {
					cur.CronExpr = *body.CronExpr
				}
				if body.Timezone != nil {
					cur.Timezone = *body.Timezone
				}
				if body.Status != "" {
					cur.Status = body.Status
				}
				if body.LawrenceScheduleID != "" {
					cur.LawrenceScheduleID = body.LawrenceScheduleID
				}
				saved, err := svc.Store.UpsertSubscription(vk, cur)
				if err != nil {
					writeJSON(w, http.StatusBadRequest, map[string]any{"error": err.Error()})
					return
				}
				shouldDispatch := !fromCLI
				if body.Dispatch != nil {
					shouldDispatch = *body.Dispatch
				}
				var disp *DispatchRecord
				if shouldDispatch {
					appURL := fmt.Sprintf("%s/app/%s/subscriptions", svc.LANBase, meta.AccessToken)
					if d, dErr := svc.Bridge.DispatchSubscriptionCreate(meta, saved, appURL); dErr == nil {
						disp = &d
					}
				}
				writeJSON(w, http.StatusOK, map[string]any{"ok": true, "subscription": saved, "dispatch": disp})
				return

			case http.MethodDelete:
				delArt := r.URL.Query().Get("delete_articles") != "false"
				removed, err := svc.Store.DeleteSubscription(vk, subID, delArt)
				if err != nil {
					writeJSON(w, http.StatusNotFound, map[string]any{"error": err.Error()})
					return
				}
				if !fromCLI && removed.LawrenceScheduleID != "" {
					_, _ = svc.Bridge.DispatchSubscriptionStatusChange(meta, removed, "remove")
				}
				writeJSON(w, http.StatusOK, map[string]any{"ok": true, "deleted": subID})
				return
			}
		}

	case "articles":
		if len(segs) == 1 {
			switch r.Method {
			case http.MethodGet:
				q := r.URL.Query()
				starred := q.Get("starred") == "1" || q.Get("starred") == "true"
				unread := q.Get("unread") == "1" || q.Get("unread") == "true"
				list, err := svc.Store.ListArticles(vk, q.Get("sub"), starred, unread, q.Get("q"))
				if err != nil {
					writeJSON(w, http.StatusBadRequest, map[string]any{"error": err.Error()})
					return
				}
				writeJSON(w, http.StatusOK, map[string]any{"ok": true, "articles": list})
				return
			case http.MethodPost:
				var in FeedArticle
				if err := decodeJSON(r, &in); err != nil {
					writeJSON(w, http.StatusBadRequest, map[string]any{"error": err.Error()})
					return
				}
				art, err := svc.Store.PublishArticle(vk, in)
				if err != nil {
					writeJSON(w, http.StatusBadRequest, map[string]any{"error": err.Error()})
					return
				}
				writeJSON(w, http.StatusCreated, map[string]any{"ok": true, "article": art})
				return
			}
		}
		if len(segs) == 2 && (r.Method == http.MethodPatch || r.Method == http.MethodPut) {
			var body struct {
				Read    *bool `json:"read,omitempty"`
				Starred *bool `json:"starred,omitempty"`
			}
			if err := decodeJSON(r, &body); err != nil {
				writeJSON(w, http.StatusBadRequest, map[string]any{"error": err.Error()})
				return
			}
			art, err := svc.Store.UpdateArticleFlags(vk, segs[1], body.Read, body.Starred)
			if err != nil {
				writeJSON(w, http.StatusNotFound, map[string]any{"error": err.Error()})
				return
			}
			writeJSON(w, http.StatusOK, map[string]any{"ok": true, "article": art})
			return
		}

	case "dispatches":
		if r.Method == http.MethodGet {
			writeJSON(w, http.StatusOK, map[string]any{"ok": true, "dispatches": svc.Store.ListDispatches(vk, 20)})
			return
		}
	}

	writeJSON(w, http.StatusNotFound, map[string]any{"error": "unknown app endpoint"})
}

func (svc *Service) handleSSE(w http.ResponseWriter, r *http.Request, vaultKey string) {
	flusher, ok := w.(http.Flusher)
	if !ok {
		http.Error(w, "streaming unsupported", http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "text/event-stream; charset=utf-8")
	w.Header().Set("Cache-Control", "no-cache")
	w.Header().Set("Connection", "keep-alive")
	w.Header().Set("X-Accel-Buffering", "no")

	ch, unsub := svc.Store.Subscribe(vaultKey)
	defer unsub()

	_, _ = fmt.Fprintf(w, "data: {\"type\":\"connected\",\"vault_key\":%q}\n\n", vaultKey)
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
