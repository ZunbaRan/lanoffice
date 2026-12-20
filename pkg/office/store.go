package office

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/ZunbaRan/lanoffice/pkg/lanhub"
)

// Kind identifies which strict-Office editor handles a document.
type Kind string

const (
	KindDocs   Kind = "docs"
	KindPDF    Kind = "pdf"
	KindSlides Kind = "slides"
	KindSheets Kind = "sheets"
)

// FileRecord describes a managed strict-Office file in the LAN workspace.
type FileRecord struct {
	ID          string `json:"id"`
	Name        string `json:"name"`
	Kind        Kind   `json:"kind"`
	Path        string `json:"path"`
	Size        int64  `json:"size"`
	SHA256      string `json:"sha256"`
	Version     int    `json:"version"`
	UpdatedAtMs int64  `json:"updated_at_ms"`
	UpdatedBy   string `json:"updated_by,omitempty"`
	RoomID      string `json:"room_id"`
	PeerCount   int    `json:"peer_count"`
}

// Comment represents a LAN review comment attached to a strict-Office file.
type Comment struct {
	ID          string `json:"id"`
	Author      string `json:"author"`
	AuthorKind  string `json:"author_kind"` // "human" | "agent"
	Anchor      string `json:"anchor,omitempty"`
	Body        string `json:"body"`
	Resolved    bool   `json:"resolved"`
	CreatedAtMs int64  `json:"created_at_ms"`
}

// RevisionEntry describes an archived snapshot created before a save overwrites disk.
type RevisionEntry struct {
	Version   int    `json:"version"`
	SHA256    string `json:"sha256"`
	Size      int64  `json:"size"`
	SavedBy   string `json:"saved_by,omitempty"`
	SavedAtMs int64  `json:"saved_at_ms"`
	FileName  string `json:"file_name"`
}

type metaState struct {
	Versions map[string]int       `json:"versions"`
	Authors  map[string]string    `json:"authors"`
	Comments map[string][]Comment `json:"comments"`
}

// Store manages strict-Office files (.docx/.pdf/.pptx/.xlsx) under a workspace directory
// and wires each document to a live lanhub collaborative room.
type Store struct {
	mu          sync.RWMutex
	rootDir     string
	officeDir   string
	metaDir     string
	historyDir  string
	hub         *lanhub.Hub
	hostName    string
	files       map[string]*FileRecord
	meta        metaState
}

func NewStore(workspaceDir string, hub *lanhub.Hub, hostName string) (*Store, error) {
	if strings.TrimSpace(workspaceDir) == "" {
		workspaceDir = "./workspace"
	}
	absRoot, err := filepath.Abs(workspaceDir)
	if err != nil {
		return nil, err
	}
	officeDir := filepath.Join(absRoot, "office")
	metaDir := filepath.Join(absRoot, ".lanoffice")
	historyDir := filepath.Join(metaDir, "history")
	for _, d := range []string{officeDir, metaDir, historyDir} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			return nil, err
		}
	}
	if strings.TrimSpace(hostName) == "" {
		hostName = "LanOffice Host"
	}
	s := &Store{
		rootDir:    absRoot,
		officeDir:  officeDir,
		metaDir:    metaDir,
		historyDir: historyDir,
		hub:        hub,
		hostName:   hostName,
		files:      map[string]*FileRecord{},
		meta: metaState{
			Versions: map[string]int{},
			Authors:  map[string]string{},
			Comments: map[string][]Comment{},
		},
	}
	s.loadMetaLocked()
	if err := s.Rescan(); err != nil {
		return nil, err
	}
	return s, nil
}

func (s *Store) OfficeDir() string { return s.officeDir }

func KindFromExt(name string) (Kind, bool) {
	switch strings.ToLower(filepath.Ext(name)) {
	case ".docx":
		return KindDocs, true
	case ".pdf":
		return KindPDF, true
	case ".pptx":
		return KindSlides, true
	case ".xlsx":
		return KindSheets, true
	default:
		return "", false
	}
}

func stableIDForName(name string) string {
	sum := sha256.Sum256([]byte(strings.ToLower(strings.TrimSpace(name))))
	return hex.EncodeToString(sum[:8])
}

func sanitizeFileName(name string) string {
	base := filepath.Base(strings.TrimSpace(name))
	base = strings.ReplaceAll(base, "..", "_")
	base = strings.ReplaceAll(base, "/", "_")
	base = strings.ReplaceAll(base, "\\", "_")
	if base == "" || base == "." {
		base = "untitled.docx"
	}
	return base
}

func (s *Store) metaPath() string { return filepath.Join(s.metaDir, "office_meta.json") }

func (s *Store) loadMetaLocked() {
	raw, err := os.ReadFile(s.metaPath())
	if err != nil {
		return
	}
	var m metaState
	if json.Unmarshal(raw, &m) == nil {
		if m.Versions == nil {
			m.Versions = map[string]int{}
		}
		if m.Authors == nil {
			m.Authors = map[string]string{}
		}
		if m.Comments == nil {
			m.Comments = map[string][]Comment{}
		}
		s.meta = m
	}
}

func (s *Store) saveMetaLocked() {
	b, err := json.MarshalIndent(s.meta, "", "  ")
	if err != nil {
		return
	}
	_ = os.WriteFile(s.metaPath(), b, 0o644)
}

func (s *Store) ensureRoomLocked(rec *FileRecord) {
	if s.hub == nil || rec == nil {
		return
	}
	if s.hub.GetRoom(rec.RoomID) != nil {
		return
	}
	_, _ = s.hub.CreateRoom(lanhub.RoomSpec{
		RoomID:      rec.RoomID,
		ModuleID:    "lanoffice-" + string(rec.Kind),
		Kind:        "collab",
		Name:        rec.Name,
		HostID:      "host",
		HostName:    s.hostName,
		TickHz:      30,
		DefaultRole: "editor",
	}, false)
}

// Rescan discovers all supported strict-Office files inside workspace/office.
func (s *Store) Rescan() error {
	s.mu.Lock()
	defer s.mu.Unlock()

	entries, err := os.ReadDir(s.officeDir)
	if err != nil {
		return err
	}
	seen := map[string]bool{}
	for _, entry := range entries {
		if entry.IsDir() || strings.HasPrefix(entry.Name(), ".") || strings.HasPrefix(entry.Name(), "~$") {
			continue
		}
		kind, ok := KindFromExt(entry.Name())
		if !ok {
			continue
		}
		fullPath := filepath.Join(s.officeDir, entry.Name())
		rec, err := s.indexFileLocked(fullPath, entry.Name(), kind)
		if err != nil {
			continue
		}
		seen[rec.ID] = true
	}
	for id := range s.files {
		if !seen[id] {
			delete(s.files, id)
		}
	}
	return nil
}

func (s *Store) indexFileLocked(fullPath, name string, kind Kind) (*FileRecord, error) {
	info, err := os.Stat(fullPath)
	if err != nil {
		return nil, err
	}
	raw, err := os.ReadFile(fullPath)
	if err != nil {
		return nil, err
	}
	sum := sha256.Sum256(raw)
	hashHex := hex.EncodeToString(sum[:])
	id := stableIDForName(name)
	ver := s.meta.Versions[id]
	if ver <= 0 {
		ver = 1
		s.meta.Versions[id] = ver
	}
	rec := &FileRecord{
		ID:          id,
		Name:        name,
		Kind:        kind,
		Path:        fullPath,
		Size:        info.Size(),
		SHA256:      hashHex,
		Version:     ver,
		UpdatedAtMs: info.ModTime().UnixMilli(),
		UpdatedBy:   s.meta.Authors[id],
		RoomID:      "office-" + id,
	}
	s.files[id] = rec
	s.ensureRoomLocked(rec)
	return rec, nil
}

// List returns all managed strict-Office files sorted by most recently updated first.
func (s *Store) List() []FileRecord {
	_ = s.Rescan()
	s.mu.RLock()
	defer s.mu.RUnlock()
	out := make([]FileRecord, 0, len(s.files))
	for _, rec := range s.files {
		cp := *rec
		if s.hub != nil {
			if rm := s.hub.GetRoom(cp.RoomID); rm != nil {
				cp.PeerCount = rm.Summary().PeerCount
			}
		}
		out = append(out, cp)
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].UpdatedAtMs != out[j].UpdatedAtMs {
			return out[i].UpdatedAtMs > out[j].UpdatedAtMs
		}
		return out[i].Name < out[j].Name
	})
	return out
}

func (s *Store) Get(id string) (FileRecord, bool) {
	s.mu.RLock()
	rec, ok := s.files[id]
	s.mu.RUnlock()
	if !ok {
		_ = s.Rescan()
		s.mu.RLock()
		rec, ok = s.files[id]
		s.mu.RUnlock()
	}
	if !ok || rec == nil {
		return FileRecord{}, false
	}
	cp := *rec
	if s.hub != nil {
		if rm := s.hub.GetRoom(cp.RoomID); rm != nil {
			cp.PeerCount = rm.Summary().PeerCount
		}
	}
	return cp, true
}

func (s *Store) ReadBytes(id string) ([]byte, FileRecord, error) {
	rec, ok := s.Get(id)
	if !ok {
		return nil, FileRecord{}, os.ErrNotExist
	}
	raw, err := os.ReadFile(rec.Path)
	if err != nil {
		return nil, FileRecord{}, err
	}
	return raw, rec, nil
}

// CreateNew creates a fresh valid .docx/.pdf/.pptx/.xlsx file in workspace/office.
func (s *Store) CreateNew(kind Kind, title string, author string) (FileRecord, error) {
	title = strings.TrimSpace(title)
	if title == "" {
		title = fmt.Sprintf("新建文档-%s", time.Now().Format("150405"))
	}
	extMap := map[Kind]string{
		KindDocs:   ".docx",
		KindPDF:    ".pdf",
		KindSlides: ".pptx",
		KindSheets: ".xlsx",
	}
	ext, ok := extMap[kind]
	if !ok {
		return FileRecord{}, fmt.Errorf("unsupported office kind %q", kind)
	}
	fileName := sanitizeFileName(title)
	if !strings.HasSuffix(strings.ToLower(fileName), ext) {
		fileName += ext
	}
	var (
		data []byte
		err  error
	)
	switch kind {
	case KindDocs:
		data, err = NewBlankDOCX(title)
	case KindPDF:
		data, err = NewBlankPDF(title)
	case KindSlides:
		data, err = NewBlankPPTX(title)
	case KindSheets:
		data, err = NewBlankXLSX(title)
	}
	if err != nil {
		return FileRecord{}, err
	}
	return s.PutFile(fileName, data, author)
}

// PutFile writes or imports a named Office file into workspace/office and indexes it.
func (s *Store) PutFile(fileName string, data []byte, author string) (FileRecord, error) {
	clean := sanitizeFileName(fileName)
	kind, ok := KindFromExt(clean)
	if !ok {
		return FileRecord{}, errors.New("only .docx, .pdf, .pptx, and .xlsx files are supported")
	}
	if len(data) == 0 {
		return FileRecord{}, errors.New("empty file payload")
	}

	s.mu.Lock()
	defer s.mu.Unlock()

	fullPath := filepath.Join(s.officeDir, clean)
	tmpPath := fullPath + ".tmp"
	if err := os.WriteFile(tmpPath, data, 0o644); err != nil {
		return FileRecord{}, err
	}
	if err := os.Rename(tmpPath, fullPath); err != nil {
		_ = os.Remove(tmpPath)
		return FileRecord{}, err
	}
	id := stableIDForName(clean)
	if s.meta.Versions[id] <= 0 {
		s.meta.Versions[id] = 1
	} else {
		s.meta.Versions[id]++
	}
	if strings.TrimSpace(author) != "" {
		s.meta.Authors[id] = strings.TrimSpace(author)
	}
	s.saveMetaLocked()
	rec, err := s.indexFileLocked(fullPath, clean, kind)
	if err != nil {
		return FileRecord{}, err
	}
	return *rec, nil
}

// SaveBytes atomically updates an existing managed file, archives the previous revision,
// and broadcasts a real-time LAN sync event to all peers in the file's lanhub room.
func (s *Store) SaveBytes(id string, data []byte, author string) (FileRecord, error) {
	if len(data) == 0 {
		return FileRecord{}, errors.New("empty save payload")
	}
	s.mu.Lock()
	rec, ok := s.files[id]
	if !ok {
		s.mu.Unlock()
		return FileRecord{}, os.ErrNotExist
	}
	// Snapshot previous version before overwriting
	if prevBytes, err := os.ReadFile(rec.Path); err == nil && len(prevBytes) > 0 {
		revDir := filepath.Join(s.historyDir, id)
		_ = os.MkdirAll(revDir, 0o755)
		snapName := fmt.Sprintf("v%04d_%d%s", rec.Version, time.Now().Unix(), filepath.Ext(rec.Name))
		_ = os.WriteFile(filepath.Join(revDir, snapName), prevBytes, 0o644)
	}

	tmpPath := rec.Path + ".tmp"
	if err := os.WriteFile(tmpPath, data, 0o644); err != nil {
		s.mu.Unlock()
		return FileRecord{}, err
	}
	if err := os.Rename(tmpPath, rec.Path); err != nil {
		_ = os.Remove(tmpPath)
		s.mu.Unlock()
		return FileRecord{}, err
	}
	s.meta.Versions[id]++
	if strings.TrimSpace(author) != "" {
		s.meta.Authors[id] = strings.TrimSpace(author)
	}
	s.saveMetaLocked()
	updated, err := s.indexFileLocked(rec.Path, rec.Name, rec.Kind)
	s.mu.Unlock()
	if err != nil {
		return FileRecord{}, err
	}

	// Broadcast live LAN sync event so all connected browsers see the fresh save immediately!
	if s.hub != nil {
		if rm := s.hub.GetRoom(updated.RoomID); rm != nil {
			actorName := updated.UpdatedBy
			if actorName == "" {
				actorName = s.hostName
			}
			rm.EmitRoomEvent(lanhub.Participant{
				ID:   "office-save",
				Name: actorName,
				Kind: "human",
			}, lanhub.RoomEvent{
				Kind:      "office_doc_updated",
				ActorName: actorName,
				TargetID:  updated.ID,
				Text:      updated.Name,
				Count:     updated.Version,
			})
		}
	}
	return *updated, nil
}

// ImportLocalPath copies any local .docx/.pdf/.pptx/.xlsx file into workspace/office.
func (s *Store) ImportLocalPath(srcPath string, author string) (FileRecord, error) {
	raw, err := os.ReadFile(srcPath)
	if err != nil {
		return FileRecord{}, err
	}
	return s.PutFile(filepath.Base(srcPath), raw, author)
}

func (s *Store) ListComments(id string) []Comment {
	s.mu.RLock()
	defer s.mu.RUnlock()
	src := s.meta.Comments[id]
	out := make([]Comment, len(src))
	copy(out, src)
	return out
}

func (s *Store) AddComment(id, author, authorKind, anchor, body string) (Comment, error) {
	body = strings.TrimSpace(body)
	if body == "" {
		return Comment{}, errors.New("comment body is empty")
	}
	if strings.TrimSpace(author) == "" {
		author = "局域网成员"
	}
	if authorKind != "agent" {
		authorKind = "human"
	}
	c := Comment{
		ID:          fmt.Sprintf("c-%d", time.Now().UnixNano()),
		Author:      strings.TrimSpace(author),
		AuthorKind:  authorKind,
		Anchor:      strings.TrimSpace(anchor),
		Body:        body,
		CreatedAtMs: time.Now().UnixMilli(),
	}
	s.mu.Lock()
	s.meta.Comments[id] = append(s.meta.Comments[id], c)
	s.saveMetaLocked()
	rec := s.files[id]
	s.mu.Unlock()

	if s.hub != nil && rec != nil {
		if rm := s.hub.GetRoom(rec.RoomID); rm != nil {
			rm.EmitRoomEvent(lanhub.Participant{
				ID:   c.ID,
				Name: c.Author,
				Kind: c.AuthorKind,
			}, lanhub.RoomEvent{
				Kind:      "office_comment_added",
				ActorName: c.Author,
				ActorKind: c.AuthorKind,
				TargetID:  id,
				Text:      c.Body,
			})
		}
	}
	return c, nil
}
