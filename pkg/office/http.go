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
	"strings"
)

var cspMetaRe = regexp.MustCompile(`(?is)<meta[^>]+http-equiv\s*=\s*["']Content-Security-Policy["'][^>]*>`)

// Service serves both the Strict-Office REST API (/api/office/...) and the
// GenOffice web renderers (/office/{docs,pdf,slides,sheets}/...) with
// browser bridges and LAN collaboration overlay injected dynamically.
type Service struct {
	Store       *Store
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

func (svc *Service) handleFilesRoot(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]any{"error": "method not allowed"})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"files":        svc.Store.List(),
		"availability": svc.AppAvailability(),
		"rpc_bridge":   svc.RPCUpstream != "",
	})
}

func (svc *Service) handleCreate(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]any{"error": "method not allowed"})
		return
	}
	var req struct {
		Kind   string `json:"kind"`
		Title  string `json:"title"`
		Author string `json:"author"`
	}
	if err := json.NewDecoder(io.LimitReader(r.Body, 1<<20)).Decode(&req); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": err.Error()})
		return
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
			w.Header().Set("Content-Disposition", fmt.Sprintf("inline; filename=%q", rec.Name))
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
	case "comments":
		switch r.Method {
		case http.MethodGet:
			writeJSON(w, http.StatusOK, map[string]any{"comments": svc.Store.ListComments(id)})
		case http.MethodPost:
			var req struct {
				Author     string `json:"author"`
				AuthorKind string `json:"author_kind"`
				Anchor     string `json:"anchor"`
				Body       string `json:"body"`
			}
			if err := json.NewDecoder(io.LimitReader(r.Body, 1<<20)).Decode(&req); err != nil {
				writeJSON(w, http.StatusBadRequest, map[string]any{"error": err.Error()})
				return
			}
			c, err := svc.Store.AddComment(id, req.Author, req.AuthorKind, req.Anchor, req.Body)
			if err != nil {
				writeJSON(w, http.StatusBadRequest, map[string]any{"error": err.Error()})
				return
			}
			writeJSON(w, http.StatusCreated, c)
		default:
			writeJSON(w, http.StatusMethodNotAllowed, map[string]any{"error": "method not allowed"})
		}
	default:
		writeJSON(w, http.StatusNotFound, map[string]any{"error": "unknown subroute"})
	}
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
			`<script src="/office/bridge/lan-polyfills.js"></script><script>window.__LANOFFICE_APP__=%q;</script><script src="/_lan/collab-overlay.js"></script><script src="/office/bridge/%s"></script><script src="/office/bridge/lan-collab.js"></script>`,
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
