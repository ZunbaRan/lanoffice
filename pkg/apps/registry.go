package apps

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"sync"
)

var validAppIDRe = regexp.MustCompile(`^[a-z0-9][a-z0-9_-]{0,47}$`)

// Registry discovers and serves independent App Skill UIs without hardcoding domain logic
// into the Go base. It automatically scans:
//  1. Explicit registered apps under <lanofficeHome>/apps/<app-id>/
//  2. Installed Lawrence skills (~/.lawrence/user-skills/*) containing app.json + ui/index.html
//  3. Installed generic agent skills (~/.agents/skills/*) containing app.json + ui/index.html
//  4. Local source repo skills (<repo>/skills/*) containing app.json + ui/index.html
type Registry struct {
	regRoot    string
	searchDirs []string
	mu         sync.RWMutex
	apps       map[string]AppManifest
}

func NewRegistry(lanofficeHome string, extraSearchDirs ...string) (*Registry, error) {
	regRoot := filepath.Join(lanofficeHome, "apps")
	if err := os.MkdirAll(regRoot, 0o755); err != nil {
		return nil, err
	}
	var dirs []string
	seen := map[string]bool{}
	addDir := func(d string) {
		d = strings.TrimSpace(d)
		if d == "" {
			return
		}
		if abs, err := filepath.Abs(d); err == nil {
			d = abs
		}
		if !seen[d] {
			seen[d] = true
			dirs = append(dirs, d)
		}
	}

	// Highest precedence: explicitly registered apps dir, then installed skill roots, then source repo
	addDir(regRoot)
	if home, err := os.UserHomeDir(); err == nil && home != "" {
		addDir(filepath.Join(home, ".lawrence", "user-skills"))
		addDir(filepath.Join(home, ".agents", "skills"))
		addDir(filepath.Join(home, ".lanoffice-src", "skills"))
	}
	if exe, err := os.Executable(); err == nil {
		realExe := exe
		if resolved, err := filepath.EvalSymlinks(exe); err == nil {
			realExe = resolved
		}
		addDir(filepath.Join(filepath.Dir(realExe), "..", "skills"))
	}
	if cwd, err := os.Getwd(); err == nil {
		addDir(filepath.Join(cwd, "skills"))
	}
	for _, d := range extraSearchDirs {
		addDir(d)
	}

	r := &Registry{
		regRoot:    regRoot,
		searchDirs: dirs,
		apps:       map[string]AppManifest{},
	}
	r.Refresh()
	return r, nil
}

// Refresh rescans all skill & app roots so newly installed App Skills appear immediately
// with zero daemon restart or Go recompilation.
func (r *Registry) Refresh() {
	discovered := map[string]AppManifest{}
	// Iterate reverse so earlier searchDirs win precedence
	for i := len(r.searchDirs) - 1; i >= 0; i-- {
		root := r.searchDirs[i]
		entries, err := os.ReadDir(root)
		if err != nil {
			continue
		}
		for _, e := range entries {
			if !e.IsDir() && e.Type()&os.ModeSymlink == 0 {
				continue
			}
			cand := filepath.Join(root, e.Name())
			if m, ok := loadManifestFromDir(cand); ok {
				discovered[m.ID] = m
			}
		}
	}
	r.mu.Lock()
	r.apps = discovered
	r.mu.Unlock()
}

func loadManifestFromDir(dir string) (AppManifest, bool) {
	manifestPath := filepath.Join(dir, "app.json")
	raw, err := os.ReadFile(manifestPath)
	if err != nil {
		return AppManifest{}, false
	}
	var m AppManifest
	if err := json.Unmarshal(raw, &m); err != nil {
		return AppManifest{}, false
	}
	m.ID = strings.ToLower(strings.TrimSpace(m.ID))
	if !validAppIDRe.MatchString(m.ID) {
		return AppManifest{}, false
	}
	if strings.TrimSpace(m.SkillID) == "" {
		if m.ID == "desk" {
			m.SkillID = "lawrence-desk"
		} else {
			m.SkillID = "app-" + m.ID
		}
	} else if strings.EqualFold(strings.TrimSpace(m.SkillID), "app-desk") {
		m.SkillID = "lawrence-desk"
	}
	if strings.TrimSpace(m.TitleEN) == "" {
		m.TitleEN = m.ID
	}
	if strings.TrimSpace(m.TitleZH) == "" {
		m.TitleZH = m.TitleEN
	}
	if strings.TrimSpace(m.Icon) == "" {
		m.Icon = "🧩"
	}
	if strings.TrimSpace(m.Accent) == "" {
		m.Accent = "#2563eb"
	}
	uiRel := strings.TrimSpace(m.UIFile)
	if uiRel == "" {
		uiRel = filepath.Join("ui", "index.html")
	}
	uiFull := filepath.Join(dir, uiRel)
	if st, err := os.Stat(uiFull); err != nil || st.IsDir() {
		return AppManifest{}, false
	}
	m.SourceDir = dir
	m.UIFile = uiFull
	return m, true
}

// CanonicalAppID normalizes App / Skill IDs and product aliases (e.g. "lawrence-desk" -> "desk", "feed" -> "subscriptions", "schedule" -> "calendar").
func CanonicalAppID(appOrSkillID string) string {
	key := strings.ToLower(strings.TrimSpace(appOrSkillID))
	switch key {
	case "lawrence-desk", "app-desk", "desk":
		return "desk"
	}
	key = strings.TrimPrefix(key, "app-")
	switch key {
	case "feed", "feeds":
		return "subscriptions"
	case "schedule":
		return "calendar"
	default:
		return key
	}
}

// Get returns the AppManifest for appID (or skillID / alias like "app-calendar", "feed" -> "subscriptions").
func (r *Registry) Get(appOrSkillID string) (AppManifest, bool) {
	key := CanonicalAppID(appOrSkillID)
	r.mu.RLock()
	m, ok := r.apps[key]
	r.mu.RUnlock()
	if ok {
		if _, err := os.Stat(m.UIFile); err == nil {
			return m, true
		}
	}
	// Rescan dynamically in case the user just installed a new App Skill!
	r.Refresh()
	r.mu.RLock()
	defer r.mu.RUnlock()
	m, ok = r.apps[key]
	return m, ok
}

func (r *Registry) List() []AppManifest {
	r.Refresh()
	r.mu.RLock()
	defer r.mu.RUnlock()
	out := make([]AppManifest, 0, len(r.apps))
	for _, m := range r.apps {
		out = append(out, m)
	}
	sort.Slice(out, func(i, j int) bool {
		return out[i].ID < out[j].ID
	})
	return out
}

// RegisterFromDir copies an App Skill's `app.json` and `ui/` directory into <lanofficeHome>/apps/<id>/
// so standalone or custom App directories can be registered explicitly via CLI.
func (r *Registry) RegisterFromDir(srcDir string) (AppManifest, error) {
	absSrc, err := filepath.Abs(strings.TrimSpace(srcDir))
	if err != nil {
		return AppManifest{}, err
	}
	m, ok := loadManifestFromDir(absSrc)
	if !ok {
		return AppManifest{}, errors.New("directory must contain valid app.json and ui/index.html")
	}
	destDir := filepath.Join(r.regRoot, m.ID)
	if absSrc != destDir {
		if err := os.RemoveAll(destDir); err != nil {
			return AppManifest{}, err
		}
		if err := os.MkdirAll(filepath.Join(destDir, "ui"), 0o755); err != nil {
			return AppManifest{}, err
		}
		if err := copyFile(filepath.Join(absSrc, "app.json"), filepath.Join(destDir, "app.json")); err != nil {
			return AppManifest{}, err
		}
		if err := copyFile(m.UIFile, filepath.Join(destDir, "ui", "index.html")); err != nil {
			return AppManifest{}, err
		}
	}
	r.Refresh()
	reg, ok := r.Get(m.ID)
	if !ok {
		return AppManifest{}, fmt.Errorf("failed to reload registered app %q", m.ID)
	}
	return reg, nil
}

func copyFile(src, dst string) error {
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer in.Close()
	if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
		return err
	}
	out, err := os.Create(dst)
	if err != nil {
		return err
	}
	defer out.Close()
	_, err = io.Copy(out, in)
	return err
}
