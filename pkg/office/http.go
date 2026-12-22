package office

import (
	"encoding/json"
	"fmt"
	"io"
	"mime"
	"net/http"
	"net/http/httputil"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
)

var cspMetaRe = regexp.MustCompile(`(?is)<meta[^>]+http-equiv\s*=\s*["']Content-Security-Policy["'][^>]*>`)

// Service serves both the Strict-Office REST API (/api/office/...) and the
// GenOffice web renderers (/office/{docs,pdf,slides,sheets}/...) with
// browser bridges and LAN collaboration overlay injected dynamically.
type Service struct {
	Store       *Store
	AgentBridge *AgentBridge
	OfficeDist  string // directory containing built docs/, pdf/, slides/, sheets/ SPAs
	RPCUpstream string // optional headless office-bridge URL for slides/sheets RPC (e.g. http://127.0.0.1:7891)
	rpcProxy    *httputil.ReverseProxy
}

func NewService(store *Store, officeDist string, rpcUpstream string) *Service {
	svc := &Service{
		Store:       store,
		OfficeDist:  officeDist,
		RPCUpstream: strings.TrimRight(strings.TrimSpace(rpcUpstream), "/"),
	}
	if svc.RPCUpstream != "" {
		if u, err := url.Parse(svc.RPCUpstream); err == nil {
			svc.rpcProxy = httputil.NewSingleHostReverseProxy(u)
		}
	}
	return svc
}

// AppAvailability reports which GenOffice SPAs are built and available on disk.
func (svc *Service) AppAvailability() map[string]bool {
	out := map[string]bool{}
	for _, app := range []string{"docs", "pdf", "slides", "sheets"} {
		idx := filepath.Join(svc.OfficeDist, app, "index.html")
		_, err := os.Stat(idx)
		out[app] = err == nil
	}
	return out
}

func (svc *Service) RegisterRoutes(mux *http.ServeMux) {
	mux.HandleFunc("/api/office/files", svc.handleFilesRoot)
	mux.HandleFunc("/api/office/files/upload", svc.handleUpload)
	mux.HandleFunc("/api/office/files/create", svc.handleCreate)
	mux.HandleFunc("/api/office/files/import", svc.handleImport)
	mux.HandleFunc("/api/office/resolve", svc.handleResolve)
	mux.HandleFunc("/api/office/files/", svc.handleFileSubroute)
	mux.HandleFunc("/api/office/rpc/", svc.handleRPCProxy)
	mux.HandleFunc("/office/bridge/", svc.handleBridgeJS)
	mux.HandleFunc("/office/", svc.handleOfficeSPA)
}

func writeJSON(w http.ResponseWriter, code int, v any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(code)
	_ = json.NewEncoder(w).Encode(v)
}

func parseIntQuery(r *http.Request, key string, def int) int {
	raw := strings.TrimSpace(r.URL.Query().Get(key))
	if raw == "" {
		return def
	}
	v, err := strconv.Atoi(raw)
	if err != nil {
		return def
	}
	return v
}

func parseBoolQuery(r *http.Request, key string) bool {
	raw := strings.ToLower(strings.TrimSpace(r.URL.Query().Get(key)))
	return raw == "1" || raw == "true" || raw == "yes"
}

// AuthorizeHubScope enforces Option B case-level LAN isolation:
// - Loopback host (127.0.0.1 / localhost): full access to all workspaces (optional ?ws= filter).
// - LAN guests (non-loopback): require valid ?ws=<ws_id>&t=<ws_token> to view ONLY that workspace;
//   bare LAN requests without a valid token are restricted (zero unrelated cases leaked).
func AuthorizeHubScope(r *http.Request, store *Store) (isHost bool, allowedWS string, authorized bool) {
	if isLoopbackReq(r) {
		return true, strings.TrimSpace(r.URL.Query().Get("ws")), true
	}
	ws := strings.TrimSpace(r.URL.Query().Get("ws"))
	tok := strings.TrimSpace(r.URL.Query().Get("t"))
	if ws != "" && tok != "" && store.ValidateWorkspaceToken(ws, tok) {
		return false, ws, true
	}
	return false, "", false
}

func (svc *Service) handleResolve(w http.ResponseWriter, r *http.Request) {
	ref := r.URL.Query().Get("ref")
	rec, ok := svc.Store.ResolveFileRef(ref)
	if !ok {
		writeJSON(w, http.StatusNotFound, map[string]any{"error": "file not found"})
		return
	}
	writeJSON(w, http.StatusOK, rec)
}

func (svc *Service) handleFilesRoot(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]any{"error": "method not allowed"})
		return
	}
	isHost, allowedWS, ok := AuthorizeHubScope(r, svc.Store)
	if !ok {
		writeJSON(w, http.StatusOK, map[string]any{
			"files":          []FileRecord{},
			"availability":   svc.AppAvailability(),
			"rpc_bridge":     svc.RPCUpstream != "",
			"is_host":        false,
			"lan_restricted": true,
		})
		return
	}
	all := svc.Store.List()
	out := make([]FileRecord, 0, len(all))
	for _, f := range all {
		if allowedWS != "" && f.WorkspaceID != allowedWS {
			continue
		}
		out = append(out, f)
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"files":          out,
		"availability":   svc.AppAvailability(),
		"rpc_bridge":     svc.RPCUpstream != "",
		"is_host":        isHost,
		"lan_restricted": false,
		"workspace_id":   allowedWS,
	})
}

func (svc *Service) handleCreate(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]any{"error": "method not allowed"})
		return
	}
	if _, _, ok := AuthorizeHubScope(r, svc.Store); !ok {
		writeJSON(w, http.StatusForbidden, map[string]any{"error": "workspace share token required on LAN"})
		return
	}
	var req struct {
		Kind    string `json:"kind"`
		Title   string `json:"title"`
		Author  string `json:"author"`
		WorkDir string `json:"work_dir"`
	}
	if err := json.NewDecoder(io.LimitReader(r.Body, 1<<20)).Decode(&req); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": err.Error()})
		return
	}
	// If work_dir is provided (e.g. from a case workspace), create the file in-place inside that case dir!
	if wd := strings.TrimSpace(req.WorkDir); wd != "" && wd != svc.Store.OfficeDir() {
		if absWD, err := filepath.Abs(wd); err == nil {
			kind := Kind(strings.ToLower(strings.TrimSpace(req.Kind)))
			extMap := map[Kind]string{KindDocs: ".docx", KindPDF: ".pdf", KindSlides: ".pptx", KindSheets: ".xlsx"}
			if ext, ok := extMap[kind]; ok {
				title := strings.TrimSpace(req.Title)
				if title == "" {
					title = "新建文档"
				}
				fname := sanitizeFileName(title)
				if !strings.HasSuffix(strings.ToLower(fname), ext) {
					fname += ext
				}
				var data []byte
				var bErr error
				switch kind {
				case KindDocs:
					data, bErr = NewBlankDOCX(title)
				case KindPDF:
					data, bErr = NewBlankPDF(title)
				case KindSlides:
					data, bErr = NewBlankPPTX(title)
				case KindSheets:
					data, bErr = NewBlankXLSX(title)
				}
				if bErr == nil {
					_ = os.MkdirAll(absWD, 0o755)
					targetPath := filepath.Join(absWD, fname)
					if err := os.WriteFile(targetPath, data, 0o644); err == nil {
						rec, err := svc.Store.MountLocalPath(targetPath, absWD, "", req.Author)
						if err == nil {
							writeJSON(w, http.StatusCreated, rec)
							return
						}
					}
				}
			}
		}
	}
	rec, err := svc.Store.CreateNew(Kind(strings.ToLower(strings.TrimSpace(req.Kind))), req.Title, req.Author)
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": err.Error()})
		return
	}
	writeJSON(w, http.StatusCreated, rec)
}

func (svc *Service) handleUpload(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]any{"error": "method not allowed"})
		return
	}
	if _, _, ok := AuthorizeHubScope(r, svc.Store); !ok {
		writeJSON(w, http.StatusForbidden, map[string]any{"error": "workspace share token required on LAN"})
		return
	}
	if err := r.ParseMultipartForm(128 << 20); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": err.Error()})
		return
	}
	file, header, err := r.FormFile("file")
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": "missing file field"})
		return
	}
	defer file.Close()
	data, err := io.ReadAll(io.LimitReader(file, 128<<20))
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]any{"error": err.Error()})
		return
	}
	author := r.FormValue("author")
	workDir := strings.TrimSpace(r.FormValue("work_dir"))
	if workDir != "" && workDir != svc.Store.OfficeDir() {
		if absWD, err := filepath.Abs(workDir); err == nil {
			if _, ok := KindFromExt(header.Filename); ok {
				_ = os.MkdirAll(absWD, 0o755)
				targetPath := filepath.Join(absWD, sanitizeFileName(header.Filename))
				if err := os.WriteFile(targetPath, data, 0o644); err == nil {
					if rec, err := svc.Store.MountLocalPath(targetPath, absWD, "", author); err == nil {
						writeJSON(w, http.StatusCreated, rec)
						return
					}
				}
			}
		}
	}
	rec, err := svc.Store.PutFile(header.Filename, data, author)
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": err.Error()})
		return
	}
	writeJSON(w, http.StatusCreated, rec)
}

func (svc *Service) handleImport(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]any{"error": "method not allowed"})
		return
	}
	if !isLoopbackReq(r) {
		writeJSON(w, http.StatusForbidden, map[string]any{"error": "local path import is host-only"})
		return
	}
	var req struct {
		Path            string `json:"path"`
		Author          string `json:"author"`
		InPlace         bool   `json:"in_place"`
		WorkDir         string `json:"work_dir"`
		ParentSessionID string `json:"parent_session_id"`
	}
	if err := json.NewDecoder(io.LimitReader(r.Body, 1<<20)).Decode(&req); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": err.Error()})
		return
	}
	var (
		rec FileRecord
		err error
	)
	if req.InPlace {
		rec, err = svc.Store.MountLocalPath(req.Path, req.WorkDir, req.ParentSessionID, req.Author)
	} else {
		rec, err = svc.Store.ImportLocalPath(req.Path, req.Author)
	}
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": err.Error()})
		return
	}
	writeJSON(w, http.StatusCreated, rec)
}

func (svc *Service) handleFileSubroute(w http.ResponseWriter, r *http.Request) {
	rest := strings.TrimPrefix(r.URL.Path, "/api/office/files/")
	parts := strings.Split(strings.Trim(rest, "/"), "/")
	if len(parts) == 0 || parts[0] == "" {
		writeJSON(w, http.StatusNotFound, map[string]any{"error": "missing file id"})
		return
	}
	id := parts[0]
	sub := ""
	if len(parts) >= 2 {
		sub = parts[1]
	}

	switch sub {
	case "":
		rec, ok := svc.Store.Get(id)
		if !ok {
			writeJSON(w, http.StatusNotFound, map[string]any{"error": "file not found"})
			return
		}
		writeJSON(w, http.StatusOK, rec)

	case "raw":
		switch r.Method {
		case http.MethodGet:
			data, rec, err := svc.Store.ReadBytes(id)
			if err != nil {
				writeJSON(w, http.StatusNotFound, map[string]any{"error": err.Error()})
				return
			}
			ct := mime.TypeByExtension(filepath.Ext(rec.Name))
			if ct == "" {
				ct = "application/octet-stream"
			}
			w.Header().Set("Content-Type", ct)
			w.Header().Set("Cache-Control", "no-store")
			w.Header().Set("X-LanOffice-Version", fmt.Sprintf("%d", rec.Version))
			disp := "inline"
			if r.URL.Query().Get("download") == "1" {
				disp = "attachment"
			}
			w.Header().Set("Content-Disposition", fmt.Sprintf("%s; filename=%q; filename*=UTF-8''%s", disp, rec.Name, url.PathEscape(rec.Name)))
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write(data)
		case http.MethodPut:
			data, err := io.ReadAll(io.LimitReader(r.Body, 128<<20))
			if err != nil {
				writeJSON(w, http.StatusBadRequest, map[string]any{"error": err.Error()})
				return
			}
			author, _ := url.QueryUnescape(r.Header.Get("X-LanOffice-Author"))
			rec, err := svc.Store.SaveBytes(id, data, author)
			if err != nil {
				writeJSON(w, http.StatusBadRequest, map[string]any{"error": err.Error()})
				return
			}
			writeJSON(w, http.StatusOK, rec)
		default:
			writeJSON(w, http.StatusMethodNotAllowed, map[string]any{"error": "method not allowed"})
		}

	case "unmount":
		if r.Method != http.MethodPost && r.Method != http.MethodDelete {
			writeJSON(w, http.StatusMethodNotAllowed, map[string]any{"error": "method not allowed"})
			return
		}
		if !isLoopbackReq(r) {
			writeJSON(w, http.StatusForbidden, map[string]any{"error": "unmount is host-only"})
			return
		}
		if err := svc.Store.UnmountFile(id); err != nil {
			writeJSON(w, http.StatusNotFound, map[string]any{"error": err.Error()})
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"ok": true})

	case "comments":
		svc.handleCommentsSubroute(w, r, id, parts[2:])

	case "process-docx-comments":
		if r.Method != http.MethodPost {
			writeJSON(w, http.StatusMethodNotAllowed, map[string]any{"error": "method not allowed"})
			return
		}
		if svc.AgentBridge == nil || !svc.AgentBridge.Enabled() {
			writeJSON(w, http.StatusServiceUnavailable, map[string]any{"error": "opencode CLI not found or agent adapter disabled"})
			return
		}
		rec, ok := svc.Store.Get(id)
		if !ok {
			writeJSON(w, http.StatusNotFound, map[string]any{"error": "file not found"})
			return
		}
		var req struct {
			Action string `json:"action"` // "process_comments" | "summarize_revisions"
			Author string `json:"author"`
		}
		_ = json.NewDecoder(io.LimitReader(r.Body, 1<<20)).Decode(&req)
		thread, turn, err := svc.AgentBridge.DispatchBatchDocxComments(rec, req.Action, req.Author, isLoopbackReq(r))
		if err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]any{"error": err.Error()})
			return
		}
		writeJSON(w, http.StatusAccepted, map[string]any{"comment": thread, "turn": turn})

	case "check":
		if r.Method != http.MethodGet {
			writeJSON(w, http.StatusMethodNotAllowed, map[string]any{"error": "method not allowed"})
			return
		}
		sinceVer := parseIntQuery(r, "since", -1)
		sinceCSeq := parseIntQuery(r, "comment_since", -1)
		readerID := r.URL.Query().Get("reader")
		res, err := CheckFileChanges(svc.Store, id, sinceVer, sinceCSeq, readerID)
		if err != nil {
			writeJSON(w, http.StatusNotFound, map[string]any{"error": err.Error()})
			return
		}
		writeJSON(w, http.StatusOK, res)

	case "delta":
		if r.Method != http.MethodGet {
			writeJSON(w, http.StatusMethodNotAllowed, map[string]any{"error": "method not allowed"})
			return
		}
		sinceVer := parseIntQuery(r, "since", -1)
		sinceCSeq := parseIntQuery(r, "comment_since", -1)
		readerID := r.URL.Query().Get("reader")
		scope := r.URL.Query().Get("scope")
		markRead := parseBoolQuery(r, "mark_read")
		res, err := BuildFileDelta(svc.Store, id, sinceVer, sinceCSeq, readerID, scope, markRead)
		if err != nil {
			writeJSON(w, http.StatusNotFound, map[string]any{"error": err.Error()})
			return
		}
		writeJSON(w, http.StatusOK, res)

	case "inspect":
		if r.Method != http.MethodGet {
			writeJSON(w, http.StatusMethodNotAllowed, map[string]any{"error": "method not allowed"})
			return
		}
		query := r.URL.Query().Get("query")
		paraStart, paraEnd := parseParaRange(r.URL.Query().Get("para"))
		incDocx := parseBoolQuery(r, "docx_comments")
		incCmt := parseBoolQuery(r, "comments")
		res, err := InspectFile(svc.Store, id, query, paraStart, paraEnd, incDocx, incCmt)
		if err != nil {
			writeJSON(w, http.StatusNotFound, map[string]any{"error": err.Error()})
			return
		}
		writeJSON(w, http.StatusOK, res)

	default:
		writeJSON(w, http.StatusNotFound, map[string]any{"error": "unknown subroute"})
	}
}

func parseParaRange(raw string) (int, int) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return 0, 0
	}
	if strings.Contains(raw, "-") {
		ps := strings.SplitN(raw, "-", 2)
		a, _ := strconv.Atoi(strings.TrimSpace(ps[0]))
		b, _ := strconv.Atoi(strings.TrimSpace(ps[1]))
		if a > 0 && b < a {
			b = a
		}
		return a, b
	}
	v, _ := strconv.Atoi(raw)
	return v, v
}

func (svc *Service) handleCommentsSubroute(w http.ResponseWriter, r *http.Request, fileID string, tail []string) {
	// /api/office/files/{id}/comments
	if len(tail) == 0 {
		switch r.Method {
		case http.MethodGet:
			rec, _ := svc.Store.Get(fileID)
			comments := svc.Store.ListComments(fileID)
			openCnt := 0
			for _, c := range comments {
				if !c.Resolved {
					openCnt++
				}
			}
			var peers []string
			if svc.Store.Hub() != nil && rec.RoomID != "" {
				if rm := svc.Store.Hub().GetRoom(rec.RoomID); rm != nil {
					for _, p := range rm.Peers() {
						if strings.TrimSpace(p.Name) != "" {
							peers = append(peers, p.Name)
						}
					}
				}
			}
			writeJSON(w, http.StatusOK, map[string]any{
				"comments":     comments,
				"comment_seq":  svc.Store.CommentSeq(fileID),
				"file_version": rec.Version,
				"open_count":   openCnt,
				"peers":        peers,
				"is_host":      isLoopbackReq(r),
			})
		case http.MethodPost:
			var req struct {
				Author       string         `json:"author"`
				AuthorKind   string         `json:"author_kind"`
				Anchor       string         `json:"anchor"`
				Locator      CommentLocator `json:"locator"`
				Body         string         `json:"body"`
				TriggerAgent bool           `json:"trigger_agent"`
			}
			if err := json.NewDecoder(io.LimitReader(r.Body, 1<<20)).Decode(&req); err != nil {
				writeJSON(w, http.StatusBadRequest, map[string]any{"error": err.Error()})
				return
			}
			if req.Locator.Quote == "" && strings.TrimSpace(req.Anchor) != "" {
				req.Locator.Quote = strings.TrimSpace(req.Anchor)
			}
			c, err := svc.Store.AddCommentThread(fileID, req.Author, req.AuthorKind, req.Locator, req.Body)
			if err != nil {
				writeJSON(w, http.StatusBadRequest, map[string]any{"error": err.Error()})
				return
			}
			// Server-side @Lawrence closed-loop dispatch (survives browser reloads)
			if svc.AgentBridge != nil && req.AuthorKind != "agent" && (req.TriggerAgent || svc.AgentBridge.MentionsAgent(req.Body)) {
				if rec, ok := svc.Store.Get(fileID); ok {
					if _, err := svc.AgentBridge.DispatchFromComment(rec, c, req.Body, c.Author, isLoopbackReq(r)); err == nil {
						if fresh, ok := svc.Store.GetComment(fileID, c.ID); ok {
							c = fresh
						}
					} else {
						if fresh, ok := svc.Store.UpdateCommentAIState(fileID, c.ID, "error", "", nil, err.Error()); ok {
							c = fresh
						}
					}
				}
			}
			writeJSON(w, http.StatusCreated, c)
		default:
			writeJSON(w, http.StatusMethodNotAllowed, map[string]any{"error": "method not allowed"})
		}
		return
	}

	commentID := tail[0]

	// /api/office/files/{id}/comments/{cid}
	if len(tail) == 1 {
		switch r.Method {
		case http.MethodPatch:
			var req struct {
				Resolved bool   `json:"resolved"`
				Actor    string `json:"actor"`
			}
			if err := json.NewDecoder(io.LimitReader(r.Body, 1<<20)).Decode(&req); err != nil {
				writeJSON(w, http.StatusBadRequest, map[string]any{"error": err.Error()})
				return
			}
			updated, err := svc.Store.SetCommentResolved(fileID, commentID, req.Resolved, req.Actor)
			if err != nil {
				writeJSON(w, http.StatusNotFound, map[string]any{"error": err.Error()})
				return
			}
			writeJSON(w, http.StatusOK, updated)
		case http.MethodDelete:
			if err := svc.Store.DeleteComment(fileID, commentID); err != nil {
				writeJSON(w, http.StatusNotFound, map[string]any{"error": err.Error()})
				return
			}
			writeJSON(w, http.StatusOK, map[string]any{"ok": true})
		default:
			writeJSON(w, http.StatusMethodNotAllowed, map[string]any{"error": "method not allowed"})
		}
		return
	}

	// /api/office/files/{id}/comments/{cid}/replies
	if len(tail) == 2 && tail[1] == "replies" {
		if r.Method != http.MethodPost {
			writeJSON(w, http.StatusMethodNotAllowed, map[string]any{"error": "method not allowed"})
			return
		}
		var req struct {
			Author         string `json:"author"`
			AuthorKind     string `json:"author_kind"`
			Body           string `json:"body"`
			ReplyToID      string `json:"reply_to_id"`
			ReplyToAuthor  string `json:"reply_to_author"`
			ReplyToExcerpt string `json:"reply_to_excerpt"`
			TriggerAgent   bool   `json:"trigger_agent"`
		}
		if err := json.NewDecoder(io.LimitReader(r.Body, 1<<20)).Decode(&req); err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]any{"error": err.Error()})
			return
		}
		rep, updatedThread, err := svc.Store.AddCommentReply(fileID, commentID, req.Author, req.AuthorKind, req.Body, false, 0, ReplyTarget{
			ReplyToID:      req.ReplyToID,
			ReplyToAuthor:  req.ReplyToAuthor,
			ReplyToExcerpt: req.ReplyToExcerpt,
		})
		if err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]any{"error": err.Error()})
			return
		}
		if svc.AgentBridge != nil && req.AuthorKind != "agent" && (req.TriggerAgent || svc.AgentBridge.MentionsAgent(req.Body)) {
			if rec, ok := svc.Store.Get(fileID); ok {
				if _, err := svc.AgentBridge.DispatchFromComment(rec, updatedThread, req.Body, rep.Author, isLoopbackReq(r), rep.ID); err == nil {
					if fresh, ok := svc.Store.GetComment(fileID, commentID); ok {
						updatedThread = fresh
					}
				} else {
					if fresh, ok := svc.Store.UpdateCommentAIState(fileID, commentID, "error", "", nil, err.Error()); ok {
						updatedThread = fresh
					}
				}
			}
		}
		writeJSON(w, http.StatusCreated, updatedThread)
		return
	}

	writeJSON(w, http.StatusNotFound, map[string]any{"error": "unknown comments subroute"})
}

func (svc *Service) handleRPCProxy(w http.ResponseWriter, r *http.Request) {
	if svc.rpcProxy == nil {
		writeJSON(w, http.StatusServiceUnavailable, map[string]any{
			"error":   "office-bridge sidecar is not running",
			"hint":    "Start optional office-bridge for full stateful Slides/Sheets RPC, or use built-in pure-Go Artifacts Slides/Sheets Studio.",
			"offline": true,
		})
		return
	}
	svc.rpcProxy.ServeHTTP(w, r)
}

func (svc *Service) handleBridgeJS(w http.ResponseWriter, r *http.Request) {
	name := filepath.Base(strings.TrimPrefix(r.URL.Path, "/office/bridge/"))
	raw, err := embeddedBridgesFS.ReadFile("bridges/" + name)
	if err != nil {
		http.NotFound(w, r)
		return
	}
	w.Header().Set("Content-Type", "text/javascript; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(raw)
}

func (svc *Service) handleOfficeSPA(w http.ResponseWriter, r *http.Request) {
	rest := strings.TrimPrefix(r.URL.Path, "/office/")
	parts := strings.SplitN(rest, "/", 2)
	app := parts[0]
	if app != "docs" && app != "pdf" && app != "slides" && app != "sheets" {
		http.NotFound(w, r)
		return
	}
	subPath := ""
	if len(parts) == 2 {
		subPath = parts[1]
	}
	appDir := filepath.Join(svc.OfficeDist, app)
	if _, err := os.Stat(filepath.Join(appDir, "index.html")); err != nil {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.WriteHeader(http.StatusServiceUnavailable)
		fmt.Fprintf(w, `<!doctype html><html lang="zh-CN"><head><meta charset="utf-8"><title>LanOffice · %s 未构建</title></head>
<body style="font-family:-apple-system,sans-serif;max-width:640px;margin:64px auto;line-height:1.65;color:#1A1C21;">
<h2>GenOffice %s 前端资源尚未构建</h2>
<p>当前未在 <code>%s</code> 找到已构建的静态文件。</p>
<p>请在项目根目录运行 <code>./scripts/build-office.sh</code>（从上游 Apache-2.0 的 <code>genspark-ai/genoffice</code> 一键构建纯浏览器静态产物），然后刷新本页。</p>
<p><a href="/">← 返回 LanOffice 工作台</a></p>
</body></html>`, app, app, appDir)
		return
	}

	if subPath == "" || subPath == "index.html" {
		raw, err := os.ReadFile(filepath.Join(appDir, "index.html"))
		if err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
		html := cspMetaRe.ReplaceAllString(string(raw), "")
		bridgeScript := "docs-bridge.js"
		switch app {
		case "pdf":
			bridgeScript = "pdf-bridge.js"
		case "slides", "sheets":
			bridgeScript = "rpc-bridge.js"
		}
		inject := fmt.Sprintf(
			`<script src="/office/bridge/lan-polyfills.js"></script><script>window.__LANOFFICE_APP__=%q;</script><script src="/_lan/collab-overlay.js"></script><link rel="stylesheet" href="/_lan/lo-comments.css"><script src="/_lan/lo-comments.js"></script><script src="/office/bridge/%s"></script><script src="/office/bridge/lan-collab.js"></script>`,
			app, bridgeScript,
		)
		if idx := strings.Index(html, `<head>`); idx >= 0 {
			pos := idx + len(`<head>`)
			html = html[:pos] + "\n    " + inject + html[pos:]
		} else if idx := strings.Index(html, `<div id="root"></div>`); idx >= 0 {
			pos := idx + len(`<div id="root"></div>`)
			html = html[:pos] + "\n    " + inject + html[pos:]
		} else {
			html = inject + html
		}
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.Header().Set("Cache-Control", "no-store")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(html))
		return
	}

	// Serve static assets (JS/CSS/fonts/WASM) cleanly with path traversal guard
	cleanSub := filepath.Clean("/" + subPath)
	fullPath := filepath.Join(appDir, strings.TrimPrefix(cleanSub, "/"))
	if !strings.HasPrefix(fullPath, appDir) {
		http.Error(w, "forbidden", http.StatusForbidden)
		return
	}
	http.ServeFile(w, r, fullPath)
}
