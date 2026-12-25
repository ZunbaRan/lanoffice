package apps

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"sync"
	"time"
)

var validDataKeyRe = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9._-]{0,95}$`)

type dispatchesFile struct {
	Dispatches []*DispatchRecord `json:"dispatches"`
}

type vaultState struct {
	Meta         VaultMeta
	Dispatches   []*DispatchRecord
	MigratedFrom map[string]bool
}

type sseClient struct {
	appID string // "" = all apps in vault, otherwise filtered to appID
	ch    chan map[string]any
}

// Store is the business-agnostic per-Owner, per-App JSON storage engine (modeled on
// Claude `window.storage` + atomic JSON collections) stored under:
//
//	<ownersRoot>/<vault_key>/vault.json
//	<ownersRoot>/<vault_key>/dispatches.json
//	<ownersRoot>/<vault_key>/apps/<app_id>/data/<key>.json
type Store struct {
	root      string
	mu        sync.RWMutex
	vaults    map[string]*vaultState // vaultKey -> state
	byToken   map[string]string      // accessToken -> vaultKey
	subs      map[string][]*sseClient
	observers []func(vaultKey, appID string, payload map[string]any)
}

func NewStore(ownersRoot string) (*Store, error) {
	if strings.TrimSpace(ownersRoot) == "" {
		return nil, errors.New("owners root directory is required")
	}
	if err := os.MkdirAll(ownersRoot, 0o700); err != nil {
		return nil, err
	}
	_ = os.Chmod(ownersRoot, 0o700)
	s := &Store{
		root:    ownersRoot,
		vaults:  map[string]*vaultState{},
		byToken: map[string]string{},
		subs:    map[string][]*sseClient{},
	}
	s.loadExisting()
	return s, nil
}

func (s *Store) RootDir() string {
	return s.root
}

func (s *Store) loadExisting() {
	entries, err := os.ReadDir(s.root)
	if err != nil {
		return
	}
	for _, e := range entries {
		if !e.IsDir() {
			continue
		}
		dir := filepath.Join(s.root, e.Name())
		_ = os.Chmod(dir, 0o700)
		vaultPath := filepath.Join(dir, "vault.json")
		metaBytes, err := os.ReadFile(vaultPath)
		if err != nil {
			continue
		}
		_ = os.Chmod(vaultPath, 0o600)
		var meta VaultMeta
		if err := json.Unmarshal(metaBytes, &meta); err != nil || meta.VaultKey == "" || ValidateVaultKey(meta.VaultKey) != nil {
			continue
		}
		if meta.AccessToken == "" {
			meta.AccessToken = randomTokenHex(24)
		}
		vs := &vaultState{
			Meta:         meta,
			MigratedFrom: map[string]bool{},
		}
		var df dispatchesFile
		if b, err := os.ReadFile(filepath.Join(dir, "dispatches.json")); err == nil {
			_ = json.Unmarshal(b, &df)
		}
		vs.Dispatches = df.Dispatches
		if vs.Dispatches == nil {
			vs.Dispatches = []*DispatchRecord{}
		}
		s.migrateLegacyRootFiles(dir)
		s.vaults[meta.VaultKey] = vs
		s.byToken[meta.AccessToken] = meta.VaultKey
	}
}

// migrateLegacyRootFiles upgrades any v0.4.0 root-level calendar.json / subscriptions.json
// into the clean per-app namespace apps/calendar/data/ and apps/subscriptions/data/.
func (s *Store) migrateLegacyRootFiles(vaultDir string) {
	legacyCal := filepath.Join(vaultDir, "calendar.json")
	if b, err := os.ReadFile(legacyCal); err == nil {
		var parsed struct {
			Events json.RawMessage `json:"events"`
		}
		if json.Unmarshal(b, &parsed) == nil && len(parsed.Events) > 0 {
			dst := filepath.Join(vaultDir, "apps", "calendar", "data", "events.json")
			if _, err := os.Stat(dst); os.IsNotExist(err) {
				_ = writeRawAtomic(dst, parsed.Events)
			}
		}
		_ = os.Remove(legacyCal)
	}
	legacySub := filepath.Join(vaultDir, "subscriptions.json")
	if b, err := os.ReadFile(legacySub); err == nil {
		var parsed struct {
			Subscriptions json.RawMessage `json:"subscriptions"`
			Articles      json.RawMessage `json:"articles"`
		}
		if json.Unmarshal(b, &parsed) == nil {
			if len(parsed.Subscriptions) > 0 {
				dst := filepath.Join(vaultDir, "apps", "subscriptions", "data", "subscriptions.json")
				if _, err := os.Stat(dst); os.IsNotExist(err) {
					_ = writeRawAtomic(dst, parsed.Subscriptions)
				}
			}
			if len(parsed.Articles) > 0 {
				dst := filepath.Join(vaultDir, "apps", "subscriptions", "data", "articles.json")
				if _, err := os.Stat(dst); os.IsNotExist(err) {
					_ = writeRawAtomic(dst, parsed.Articles)
				}
			}
		}
		_ = os.Remove(legacySub)
	}
}

// EnsureVault loads or initializes the Owner Vault for an identity, updates its latest
// Lawrence session binding, and merges any pre-owner legacy contact-<id> app data automatically.
func (s *Store) EnsureVault(id ResolvedIdentity) VaultMeta {
	if ValidateVaultKey(id.VaultKey) != nil {
		id.VaultKey = "host-default"
		if id.Kind == "" {
			id.Kind = "host"
		}
	}
	s.mu.Lock()
	defer s.mu.Unlock()

	now := time.Now().UnixMilli()
	vs, exists := s.vaults[id.VaultKey]
	if !exists {
		meta := VaultMeta{
			VaultKey:    id.VaultKey,
			Kind:        id.Kind,
			OwnerName:   id.OwnerName,
			DisplayName: id.DisplayName,
			AccessToken: randomTokenHex(24),
			CreatedAtMs: now,
			UpdatedAtMs: now,
		}
		vs = &vaultState{
			Meta:         meta,
			Dispatches:   []*DispatchRecord{},
			MigratedFrom: map[string]bool{},
		}
		s.vaults[id.VaultKey] = vs
		s.byToken[meta.AccessToken] = id.VaultKey
	}

	if id.Kind != "" && id.Kind != "explicit" {
		vs.Meta.Kind = id.Kind
	}
	if id.OwnerName != "" {
		vs.Meta.OwnerName = id.OwnerName
	}
	if id.DisplayName != "" && id.Kind != "explicit" {
		vs.Meta.DisplayName = id.DisplayName
	}

	b := id.Binding
	if b.ContactID > 0 {
		found := false
		for _, cid := range vs.Meta.LinkedContacts {
			if cid == b.ContactID {
				found = true
				break
			}
		}
		if !found {
			vs.Meta.LinkedContacts = append(vs.Meta.LinkedContacts, b.ContactID)
		}
	}
	if b.ThreadID != "" || b.SessionID != "" || b.WorkspaceDir != "" || b.ContactID > 0 {
		cur := vs.Meta.ActiveBinding
		if b.ThreadID != "" {
			cur.ThreadID = b.ThreadID
		}
		if b.ContactID > 0 {
			cur.ContactID = b.ContactID
		}
		if b.Channel != "" {
			cur.Channel = b.Channel
		}
		if b.WorkspaceID != "" {
			cur.WorkspaceID = b.WorkspaceID
		}
		if b.WorkspaceName != "" {
			cur.WorkspaceName = b.WorkspaceName
		}
		if b.WorkspaceDir != "" {
			cur.WorkspaceDir = b.WorkspaceDir
		}
		if b.SessionID != "" {
			cur.SessionID = b.SessionID
		}
		cur.UpdatedAtMs = now
		vs.Meta.ActiveBinding = cur
	}
	vs.Meta.UpdatedAtMs = now

	// Auto-merge legacy contact-<id> vault when a contact is newly assigned a whitelist `lawrence_owner`.
	if legacyKey := id.LegacyContactVaultKey; legacyKey != "" && legacyKey != id.VaultKey && !vs.MigratedFrom[legacyKey] {
		s.mergeVaultAppFilesLocked(legacyKey, id.VaultKey)
		vs.MigratedFrom[legacyKey] = true
	}

	_ = s.saveMetaLocked(vs)
	if !exists {
		_ = s.saveDispatchesLocked(vs)
	}
	return vs.Meta
}

func (s *Store) mergeVaultAppFilesLocked(srcVaultKey, dstVaultKey string) {
	srcAppsDir := filepath.Join(s.vaultDir(srcVaultKey), "apps")
	appEntries, err := os.ReadDir(srcAppsDir)
	if err != nil {
		return
	}
	for _, ae := range appEntries {
		if !ae.IsDir() {
			continue
		}
		appID := ae.Name()
		srcDataDir := filepath.Join(srcAppsDir, appID, "data")
		files, err := os.ReadDir(srcDataDir)
		if err != nil {
			continue
		}
		for _, fe := range files {
			if fe.IsDir() || !strings.HasSuffix(fe.Name(), ".json") {
				continue
			}
			srcFile := filepath.Join(srcDataDir, fe.Name())
			dstFile := filepath.Join(s.vaultDir(dstVaultKey), "apps", appID, "data", fe.Name())
			srcBytes, err := os.ReadFile(srcFile)
			if err != nil {
				continue
			}
			dstBytes, dstErr := os.ReadFile(dstFile)
			if dstErr != nil {
				_ = writeRawAtomic(dstFile, srcBytes)
				continue
			}
			// If both are JSON arrays of objects with "id", union them by "id"!
			var srcArr, dstArr []map[string]any
			if json.Unmarshal(srcBytes, &srcArr) == nil && json.Unmarshal(dstBytes, &dstArr) == nil {
				existing := map[string]bool{}
				for _, item := range dstArr {
					if idStr, _ := item["id"].(string); idStr != "" {
						existing[idStr] = true
					}
				}
				changed := false
				for _, item := range srcArr {
					idStr, _ := item["id"].(string)
					if idStr == "" || !existing[idStr] {
						dstArr = append(dstArr, item)
						changed = true
					}
				}
				if changed {
					_ = writeAtomicJSON(dstFile, dstArr)
				}
			}
		}
	}
}

func (s *Store) VaultByToken(token string) (VaultMeta, bool) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	vk, ok := s.byToken[strings.TrimSpace(token)]
	if !ok {
		return VaultMeta{}, false
	}
	vs, ok := s.vaults[vk]
	if !ok {
		return VaultMeta{}, false
	}
	return vs.Meta, true
}

func (s *Store) VaultByKey(vaultKey string) (VaultMeta, bool) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	vs, ok := s.vaults[strings.TrimSpace(vaultKey)]
	if !ok {
		return VaultMeta{}, false
	}
	return vs.Meta, true
}

func (s *Store) ListVaults() []VaultMeta {
	s.mu.RLock()
	defer s.mu.RUnlock()
	out := make([]VaultMeta, 0, len(s.vaults))
	for _, vs := range s.vaults {
		out = append(out, vs.Meta)
	}
	sort.Slice(out, func(i, j int) bool {
		return out[i].UpdatedAtMs > out[j].UpdatedAtMs
	})
	return out
}

// ── Generic Per-App JSON Key-Value Storage (Claude `window.storage` compatible) ──

func validateAppAndKey(appID, key string) (string, string, error) {
	a := strings.ToLower(strings.TrimSpace(appID))
	if !validAppIDRe.MatchString(a) {
		return "", "", fmt.Errorf("invalid app_id %q", appID)
	}
	k := strings.TrimSpace(key)
	if !validDataKeyRe.MatchString(k) {
		return "", "", fmt.Errorf("invalid storage key %q (use letters, digits, '.', '_', '-')", key)
	}
	return a, k, nil
}

func (s *Store) dataFilePath(vaultKey, appID, key string) string {
	return filepath.Join(s.vaultDir(vaultKey), "apps", appID, "data", key+".json")
}

func (s *Store) GetData(vaultKey, appID, key string) (json.RawMessage, bool, error) {
	a, k, err := validateAppAndKey(appID, key)
	if err != nil {
		return nil, false, err
	}
	s.mu.RLock()
	_, ok := s.vaults[vaultKey]
	if !ok {
		s.mu.RUnlock()
		return nil, false, fmt.Errorf("vault %q not found", vaultKey)
	}
	raw, readErr := os.ReadFile(s.dataFilePath(vaultKey, a, k))
	s.mu.RUnlock()
	if os.IsNotExist(readErr) {
		return json.RawMessage("null"), false, nil
	}
	if readErr != nil {
		return nil, false, readErr
	}
	return json.RawMessage(raw), true, nil
}

func (s *Store) SetData(vaultKey, appID, key string, value json.RawMessage) error {
	a, k, err := validateAppAndKey(appID, key)
	if err != nil {
		return err
	}
	trimmed := strings.TrimSpace(string(value))
	if trimmed == "" || !json.Valid([]byte(trimmed)) {
		return errors.New("value must be valid JSON")
	}
	if len(trimmed) > 16<<20 {
		return errors.New("value exceeds 16 MB per-key limit")
	}
	s.mu.Lock()
	vs, ok := s.vaults[vaultKey]
	if !ok {
		s.mu.Unlock()
		return fmt.Errorf("vault %q not found", vaultKey)
	}
	if err := writeRawAtomic(s.dataFilePath(vaultKey, a, k), []byte(trimmed)); err != nil {
		s.mu.Unlock()
		return err
	}
	vs.Meta.UpdatedAtMs = time.Now().UnixMilli()
	_ = s.saveMetaLocked(vs)
	s.mu.Unlock()

	s.Broadcast(vaultKey, a, map[string]any{
		"type":   "storage_updated",
		"app_id": a,
		"key":    k,
	})
	return nil
}

func (s *Store) PatchData(vaultKey, appID, key string, patch map[string]any) (map[string]any, error) {
	a, k, err := validateAppAndKey(appID, key)
	if err != nil {
		return nil, err
	}
	s.mu.Lock()
	vs, ok := s.vaults[vaultKey]
	if !ok {
		s.mu.Unlock()
		return nil, fmt.Errorf("vault %q not found", vaultKey)
	}
	p := s.dataFilePath(vaultKey, a, k)
	cur := map[string]any{}
	if b, readErr := os.ReadFile(p); readErr == nil {
		_ = json.Unmarshal(b, &cur)
	}
	for pk, pv := range patch {
		cur[pk] = pv
	}
	if err := writeAtomicJSON(p, cur); err != nil {
		s.mu.Unlock()
		return nil, err
	}
	vs.Meta.UpdatedAtMs = time.Now().UnixMilli()
	_ = s.saveMetaLocked(vs)
	s.mu.Unlock()

	s.Broadcast(vaultKey, a, map[string]any{
		"type":   "storage_updated",
		"app_id": a,
		"key":    k,
	})
	return cur, nil
}

func (s *Store) DeleteData(vaultKey, appID, key string) error {
	a, k, err := validateAppAndKey(appID, key)
	if err != nil {
		return err
	}
	s.mu.Lock()
	vs, ok := s.vaults[vaultKey]
	if !ok {
		s.mu.Unlock()
		return fmt.Errorf("vault %q not found", vaultKey)
	}
	_ = os.Remove(s.dataFilePath(vaultKey, a, k))
	vs.Meta.UpdatedAtMs = time.Now().UnixMilli()
	_ = s.saveMetaLocked(vs)
	s.mu.Unlock()

	s.Broadcast(vaultKey, a, map[string]any{
		"type":    "storage_updated",
		"app_id":  a,
		"key":     k,
		"deleted": true,
	})
	return nil
}

func (s *Store) ListKeys(vaultKey, appID, prefix string) ([]string, error) {
	a := strings.ToLower(strings.TrimSpace(appID))
	if !validAppIDRe.MatchString(a) {
		return nil, fmt.Errorf("invalid app_id %q", appID)
	}
	s.mu.RLock()
	_, ok := s.vaults[vaultKey]
	if !ok {
		s.mu.RUnlock()
		return nil, fmt.Errorf("vault %q not found", vaultKey)
	}
	dir := filepath.Join(s.vaultDir(vaultKey), "apps", a, "data")
	entries, err := os.ReadDir(dir)
	s.mu.RUnlock()
	if os.IsNotExist(err) {
		return []string{}, nil
	}
	if err != nil {
		return nil, err
	}
	pfx := strings.TrimSpace(prefix)
	keys := []string{}
	for _, e := range entries {
		if e.IsDir() || !strings.HasSuffix(e.Name(), ".json") {
			continue
		}
		k := strings.TrimSuffix(e.Name(), ".json")
		if pfx == "" || strings.HasPrefix(k, pfx) {
			keys = append(keys, k)
		}
	}
	sort.Strings(keys)
	return keys, nil
}

// ── Atomic JSON Array Collection Operations ──

func (s *Store) ListCollection(vaultKey, appID, col string) ([]map[string]any, error) {
	a, k, err := validateAppAndKey(appID, col)
	if err != nil {
		return nil, err
	}
	s.mu.RLock()
	_, ok := s.vaults[vaultKey]
	if !ok {
		s.mu.RUnlock()
		return nil, fmt.Errorf("vault %q not found", vaultKey)
	}
	raw, readErr := os.ReadFile(s.dataFilePath(vaultKey, a, k))
	s.mu.RUnlock()
	if os.IsNotExist(readErr) {
		return []map[string]any{}, nil
	}
	if readErr != nil {
		return nil, readErr
	}
	var items []map[string]any
	if err := json.Unmarshal(raw, &items); err != nil {
		return nil, fmt.Errorf("collection %q is not a JSON array: %w", col, err)
	}
	if items == nil {
		items = []map[string]any{}
	}
	return items, nil
}

func (s *Store) UpsertCollectionItem(vaultKey, appID, col string, item map[string]any, prepend bool) (map[string]any, error) {
	a, k, err := validateAppAndKey(appID, col)
	if err != nil {
		return nil, err
	}
	if item == nil {
		return nil, errors.New("item object is required")
	}

	s.mu.Lock()
	vs, ok := s.vaults[vaultKey]
	if !ok {
		s.mu.Unlock()
		return nil, fmt.Errorf("vault %q not found", vaultKey)
	}
	p := s.dataFilePath(vaultKey, a, k)
	var items []map[string]any
	if raw, readErr := os.ReadFile(p); readErr == nil {
		_ = json.Unmarshal(raw, &items)
	}
	now := time.Now().UnixMilli()
	idStr, _ := item["id"].(string)
	idStr = strings.TrimSpace(idStr)
	if idStr == "" {
		idStr = "itm_" + randomTokenHex(6)
		item["id"] = idStr
	}
	if _, hasCreated := item["created_at_ms"]; !hasCreated {
		item["created_at_ms"] = now
	}
	item["updated_at_ms"] = now

	replaced := false
	for i, existing := range items {
		if eid, _ := existing["id"].(string); eid == idStr {
			if cAt, ok := existing["created_at_ms"]; ok {
				item["created_at_ms"] = cAt
			}
			items[i] = item
			replaced = true
			break
		}
	}
	if !replaced {
		if prepend {
			items = append([]map[string]any{item}, items...)
		} else {
			items = append(items, item)
		}
	}
	if err := writeAtomicJSON(p, items); err != nil {
		s.mu.Unlock()
		return nil, err
	}
	vs.Meta.UpdatedAtMs = now
	_ = s.saveMetaLocked(vs)
	s.mu.Unlock()

	s.Broadcast(vaultKey, a, map[string]any{
		"type":       "collection_updated",
		"app_id":     a,
		"collection": k,
		"item":       item,
	})
	return item, nil
}

func (s *Store) PatchCollectionItem(vaultKey, appID, col, itemID string, patch map[string]any) (map[string]any, error) {
	a, k, err := validateAppAndKey(appID, col)
	if err != nil {
		return nil, err
	}
	targetID := strings.TrimSpace(itemID)
	if targetID == "" {
		return nil, errors.New("item id is required")
	}

	s.mu.Lock()
	vs, ok := s.vaults[vaultKey]
	if !ok {
		s.mu.Unlock()
		return nil, fmt.Errorf("vault %q not found", vaultKey)
	}
	p := s.dataFilePath(vaultKey, a, k)
	var items []map[string]any
	if raw, readErr := os.ReadFile(p); readErr == nil {
		_ = json.Unmarshal(raw, &items)
	}
	var updated map[string]any
	now := time.Now().UnixMilli()
	for i, existing := range items {
		if eid, _ := existing["id"].(string); eid == targetID {
			for pk, pv := range patch {
				if pk == "id" {
					continue
				}
				existing[pk] = pv
			}
			existing["updated_at_ms"] = now
			items[i] = existing
			updated = existing
			break
		}
	}
	if updated == nil {
		s.mu.Unlock()
		return nil, fmt.Errorf("item %q not found in %s/%s", targetID, a, k)
	}
	if err := writeAtomicJSON(p, items); err != nil {
		s.mu.Unlock()
		return nil, err
	}
	vs.Meta.UpdatedAtMs = now
	_ = s.saveMetaLocked(vs)
	s.mu.Unlock()

	s.Broadcast(vaultKey, a, map[string]any{
		"type":       "collection_updated",
		"app_id":     a,
		"collection": k,
		"item":       updated,
	})
	return updated, nil
}

func (s *Store) RemoveCollectionItem(vaultKey, appID, col, itemID string) error {
	a, k, err := validateAppAndKey(appID, col)
	if err != nil {
		return err
	}
	targetID := strings.TrimSpace(itemID)
	s.mu.Lock()
	vs, ok := s.vaults[vaultKey]
	if !ok {
		s.mu.Unlock()
		return fmt.Errorf("vault %q not found", vaultKey)
	}
	p := s.dataFilePath(vaultKey, a, k)
	var items []map[string]any
	if raw, readErr := os.ReadFile(p); readErr == nil {
		_ = json.Unmarshal(raw, &items)
	}
	idx := -1
	for i, existing := range items {
		if eid, _ := existing["id"].(string); eid == targetID {
			idx = i
			break
		}
	}
	if idx < 0 {
		s.mu.Unlock()
		return fmt.Errorf("item %q not found in %s/%s", targetID, a, k)
	}
	items = append(items[:idx], items[idx+1:]...)
	if err := writeAtomicJSON(p, items); err != nil {
		s.mu.Unlock()
		return err
	}
	vs.Meta.UpdatedAtMs = time.Now().UnixMilli()
	_ = s.saveMetaLocked(vs)
	s.mu.Unlock()

	s.Broadcast(vaultKey, a, map[string]any{
		"type":       "collection_updated",
		"app_id":     a,
		"collection": k,
		"deleted":    targetID,
	})
	return nil
}

// ── Dispatches & Scoped SSE ──

func (s *Store) AddDispatch(vaultKey string, rec DispatchRecord) (DispatchRecord, error) {
	s.mu.Lock()
	vs, ok := s.vaults[vaultKey]
	if !ok {
		s.mu.Unlock()
		return DispatchRecord{}, fmt.Errorf("vault %q not found", vaultKey)
	}
	if rec.ID == "" {
		rec.ID = "dsp_" + randomTokenHex(6)
	}
	if rec.CreatedAtMs == 0 {
		rec.CreatedAtMs = time.Now().UnixMilli()
	}
	cp := rec
	vs.Dispatches = append([]*DispatchRecord{&cp}, vs.Dispatches...)
	if len(vs.Dispatches) > 50 {
		vs.Dispatches = vs.Dispatches[:50]
	}
	_ = s.saveDispatchesLocked(vs)
	s.mu.Unlock()

	s.Broadcast(vaultKey, cp.AppID, map[string]any{
		"type":     "dispatch_updated",
		"app_id":   cp.AppID,
		"dispatch": cp,
	})
	return cp, nil
}

func (s *Store) UpdateDispatch(vaultKey, dispatchID, status, sessionID, reply, errStr string) (DispatchRecord, bool) {
	s.mu.Lock()
	vs, ok := s.vaults[vaultKey]
	if !ok {
		s.mu.Unlock()
		return DispatchRecord{}, false
	}
	var target *DispatchRecord
	for _, d := range vs.Dispatches {
		if d.ID == dispatchID {
			target = d
			break
		}
	}
	if target == nil {
		s.mu.Unlock()
		return DispatchRecord{}, false
	}
	if status != "" {
		target.Status = status
	}
	if sessionID != "" {
		target.SessionID = sessionID
	}
	if reply != "" {
		target.Reply = reply
	}
	target.Error = errStr
	if status == "done" || status == "error" {
		target.FinishedAtMs = time.Now().UnixMilli()
	}
	_ = s.saveDispatchesLocked(vs)
	out := *target
	s.mu.Unlock()

	s.Broadcast(vaultKey, out.AppID, map[string]any{
		"type":     "dispatch_updated",
		"app_id":   out.AppID,
		"dispatch": out,
	})
	return out, true
}

func (s *Store) ListDispatches(vaultKey, appID string, limit int) []DispatchRecord {
	s.mu.RLock()
	defer s.mu.RUnlock()
	vs, ok := s.vaults[vaultKey]
	if !ok {
		return nil
	}
	filterApp := strings.ToLower(strings.TrimSpace(appID))
	out := []DispatchRecord{}
	for _, d := range vs.Dispatches {
		if filterApp != "" && d.AppID != filterApp {
			continue
		}
		out = append(out, *d)
		if limit > 0 && len(out) >= limit {
			break
		}
	}
	return out
}

func (s *Store) Subscribe(vaultKey, appID string) (<-chan map[string]any, func()) {
	c := &sseClient{
		appID: strings.ToLower(strings.TrimSpace(appID)),
		ch:    make(chan map[string]any, 24),
	}
	s.mu.Lock()
	s.subs[vaultKey] = append(s.subs[vaultKey], c)
	s.mu.Unlock()
	unsub := func() {
		s.mu.Lock()
		defer s.mu.Unlock()
		arr := s.subs[vaultKey]
		for i, it := range arr {
			if it == c {
				// Do NOT close(c.ch): HTTP SSE handlers exit via r.Context().Done(), and leaving c.ch open
				// guarantees concurrent Broadcast() sends never panic on a closed channel.
				s.subs[vaultKey] = append(arr[:i:i], arr[i+1:]...)
				break
			}
		}
		if len(s.subs[vaultKey]) == 0 {
			delete(s.subs, vaultKey)
		}
	}
	return c.ch, unsub
}

func (s *Store) AddObserver(fn func(vaultKey, appID string, payload map[string]any)) {
	if fn == nil {
		return
	}
	s.mu.Lock()
	s.observers = append(s.observers, fn)
	s.mu.Unlock()
}

func (s *Store) Broadcast(vaultKey, appID string, payload map[string]any) {
	s.mu.RLock()
	clients := append([]*sseClient(nil), s.subs[vaultKey]...)
	observers := make([]func(string, string, map[string]any), len(s.observers))
	copy(observers, s.observers)
	s.mu.RUnlock()
	a := strings.ToLower(strings.TrimSpace(appID))
	for _, c := range clients {
		if c.appID != "" && a != "" && c.appID != a {
			continue
		}
		select {
		case c.ch <- payload:
		default:
		}
	}
	for _, obs := range observers {
		obs(vaultKey, a, payload)
	}
}

func (s *Store) vaultDir(vaultKey string) string {
	return filepath.Join(s.root, vaultKey)
}

func (s *Store) saveMetaLocked(vs *vaultState) error {
	return writeAtomicJSON(filepath.Join(s.vaultDir(vs.Meta.VaultKey), "vault.json"), vs.Meta)
}

func (s *Store) saveDispatchesLocked(vs *vaultState) error {
	return writeAtomicJSON(filepath.Join(s.vaultDir(vs.Meta.VaultKey), "dispatches.json"), dispatchesFile{
		Dispatches: vs.Dispatches,
	})
}

func writeAtomicJSON(path string, v any) error {
	b, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		return err
	}
	return writeRawAtomic(path, b)
}

func writeRawAtomic(path string, b []byte) error {
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	tmp := fmt.Sprintf("%s.%s.tmp", path, randomTokenHex(6))
	if err := os.WriteFile(tmp, b, 0o600); err != nil {
		return err
	}
	if err := os.Rename(tmp, path); err != nil {
		_ = os.Remove(tmp)
		return err
	}
	return nil
}

func randomTokenHex(nBytes int) string {
	b := make([]byte, nBytes)
	if _, err := rand.Read(b); err != nil {
		panic("crypto/rand unavailable: " + err.Error())
	}
	return hex.EncodeToString(b)
}
