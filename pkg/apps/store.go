package apps

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
)

type calendarFile struct {
	Events []*CalendarEvent `json:"events"`
}

type subscriptionsFile struct {
	Subscriptions []*Subscription `json:"subscriptions"`
	Articles      []*FeedArticle  `json:"articles"`
}

type dispatchesFile struct {
	Dispatches []*DispatchRecord `json:"dispatches"`
}

type vaultState struct {
	Meta          VaultMeta
	Events        []*CalendarEvent
	Subscriptions []*Subscription
	Articles      []*FeedArticle
	Dispatches    []*DispatchRecord
	MigratedFrom  map[string]bool
}

type sseClient struct {
	ch chan map[string]any
}

// Store manages per-Owner vaults on disk under <ownersRoot>/<vault_key>/
// and fans out live Server-Sent Events (SSE) to open personal App tabs.
type Store struct {
	root       string
	mu         sync.RWMutex
	vaults     map[string]*vaultState // vaultKey -> state
	byToken    map[string]string      // accessToken -> vaultKey
	subs       map[string][]*sseClient
}

func NewStore(ownersRoot string) (*Store, error) {
	if strings.TrimSpace(ownersRoot) == "" {
		return nil, errors.New("owners root directory is required")
	}
	if err := os.MkdirAll(ownersRoot, 0o755); err != nil {
		return nil, err
	}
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

func BuiltinApps(accessToken string) []BuiltinAppInfo {
	return []BuiltinAppInfo{
		{
			ID:          AppCalendar,
			TitleEN:     "Calendar",
			TitleZH:     "日程管理",
			SummaryEN:   "Visual Month/Week/Agenda schedule manager synced per Owner across channels.",
			SummaryZH:   "按归属人跨渠道共用的月/周/日程视图与期限冲突管理。",
			Immutable:   true,
			RelativeURL: fmt.Sprintf("/app/%s/calendar", accessToken),
		},
		{
			ID:          AppSubscriptions,
			TitleEN:     "Subscriptions",
			TitleZH:     "订阅中心",
			SummaryEN:   "Prompt & URL scheduled monitors powered by Lawrence with an RSS-style evidence reader.",
			SummaryZH:   "通过提示词与网址发起 Lawrence 定时监控，以 RSS 卡片阅读证据汇总文章。",
			Immutable:   true,
			RelativeURL: fmt.Sprintf("/app/%s/subscriptions", accessToken),
		},
	}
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
		metaBytes, err := os.ReadFile(filepath.Join(dir, "vault.json"))
		if err != nil {
			continue
		}
		var meta VaultMeta
		if err := json.Unmarshal(metaBytes, &meta); err != nil || meta.VaultKey == "" {
			continue
		}
		meta.Apps = []string{AppCalendar, AppSubscriptions}
		if meta.AccessToken == "" {
			meta.AccessToken = randomTokenHex(24)
		}
		vs := &vaultState{
			Meta:         meta,
			MigratedFrom: map[string]bool{},
		}
		var cf calendarFile
		if b, err := os.ReadFile(filepath.Join(dir, "calendar.json")); err == nil {
			_ = json.Unmarshal(b, &cf)
		}
		vs.Events = cf.Events
		if vs.Events == nil {
			vs.Events = []*CalendarEvent{}
		}

		var sf subscriptionsFile
		if b, err := os.ReadFile(filepath.Join(dir, "subscriptions.json")); err == nil {
			_ = json.Unmarshal(b, &sf)
		}
		vs.Subscriptions = sf.Subscriptions
		if vs.Subscriptions == nil {
			vs.Subscriptions = []*Subscription{}
		}
		vs.Articles = sf.Articles
		if vs.Articles == nil {
			vs.Articles = []*FeedArticle{}
		}

		var df dispatchesFile
		if b, err := os.ReadFile(filepath.Join(dir, "dispatches.json")); err == nil {
			_ = json.Unmarshal(b, &df)
		}
		vs.Dispatches = df.Dispatches
		if vs.Dispatches == nil {
			vs.Dispatches = []*DispatchRecord{}
		}

		s.recountArticlesLocked(vs)
		s.vaults[meta.VaultKey] = vs
		s.byToken[meta.AccessToken] = meta.VaultKey
	}
}

// EnsureVault loads or initializes the Owner Vault for an identity, updates its latest
// Lawrence session binding, and merges any pre-owner legacy contact-<id> data automatically.
func (s *Store) EnsureVault(id ResolvedIdentity) VaultMeta {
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
			Apps:        []string{AppCalendar, AppSubscriptions},
			CreatedAtMs: now,
			UpdatedAtMs: now,
		}
		vs = &vaultState{
			Meta:          meta,
			Events:        []*CalendarEvent{},
			Subscriptions: []*Subscription{},
			Articles:      []*FeedArticle{},
			Dispatches:    []*DispatchRecord{},
			MigratedFrom:  map[string]bool{},
		}
		s.vaults[id.VaultKey] = vs
		s.byToken[meta.AccessToken] = id.VaultKey
	}

	// Keep metadata & session binding fresh (only overwrite non-empty binding fields so explicit
	// background cron calls with --vault don't wipe out the owner's interactive session binding!).
	if id.Kind != "" && id.Kind != "explicit" {
		vs.Meta.Kind = id.Kind
	}
	if id.OwnerName != "" {
		vs.Meta.OwnerName = id.OwnerName
	}
	if id.DisplayName != "" && id.Kind != "explicit" {
		vs.Meta.DisplayName = id.DisplayName
	}
	vs.Meta.Apps = []string{AppCalendar, AppSubscriptions}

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
		if legacy, ok := s.vaults[legacyKey]; ok {
			mergedAny := false
			existingEv := map[string]bool{}
			for _, ev := range vs.Events {
				existingEv[ev.ID] = true
			}
			for _, ev := range legacy.Events {
				if !existingEv[ev.ID] {
					cp := *ev
					vs.Events = append(vs.Events, &cp)
					mergedAny = true
				}
			}
			existingSub := map[string]bool{}
			for _, sub := range vs.Subscriptions {
				existingSub[sub.ID] = true
			}
			for _, sub := range legacy.Subscriptions {
				if !existingSub[sub.ID] {
					cp := *sub
					vs.Subscriptions = append(vs.Subscriptions, &cp)
					mergedAny = true
				}
			}
			existingArt := map[string]bool{}
			for _, art := range vs.Articles {
				existingArt[art.ID] = true
			}
			for _, art := range legacy.Articles {
				if !existingArt[art.ID] {
					cp := *art
					vs.Articles = append(vs.Articles, &cp)
					mergedAny = true
				}
			}
			vs.MigratedFrom[legacyKey] = true
			if mergedAny {
				s.recountArticlesLocked(vs)
				_ = s.saveCalendarLocked(vs)
				_ = s.saveSubscriptionsLocked(vs)
			}
		}
	}

	_ = s.saveMetaLocked(vs)
	if !exists {
		_ = s.saveCalendarLocked(vs)
		_ = s.saveSubscriptionsLocked(vs)
		_ = s.saveDispatchesLocked(vs)
	}
	return vs.Meta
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

// ── Calendar Operations ──

func DefaultCategoryColor(category string) string {
	switch strings.ToLower(strings.TrimSpace(category)) {
	case "deadline":
		return "#e11d48" // Rose / Crimson
	case "hearing":
		return "#d97706" // Amber
	case "focus":
		return "#059669" // Emerald
	case "personal":
		return "#7c3aed" // Violet
	default:
		return "#2563eb" // Cobalt Blue (meeting)
	}
}

func (s *Store) ListEvents(vaultKey, fromISO, toISO, category, status string) ([]CalendarEvent, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	vs, ok := s.vaults[vaultKey]
	if !ok {
		return nil, fmt.Errorf("vault %q not found", vaultKey)
	}
	var fromT, toT time.Time
	hasFrom, hasTo := false, false
	if strings.TrimSpace(fromISO) != "" {
		if t, err := parseFlexibleTime(fromISO); err == nil {
			fromT, hasFrom = t, true
		}
	}
	if strings.TrimSpace(toISO) != "" {
		if t, err := parseFlexibleTime(toISO); err == nil {
			toT, hasTo = t, true
		}
	}
	catFilter := strings.ToLower(strings.TrimSpace(category))
	stFilter := strings.ToLower(strings.TrimSpace(status))

	out := make([]CalendarEvent, 0, len(vs.Events))
	for _, ev := range vs.Events {
		if catFilter != "" && strings.ToLower(ev.Category) != catFilter {
			continue
		}
		if stFilter != "" && strings.ToLower(ev.Status) != stFilter {
			continue
		}
		st, err1 := parseFlexibleTime(ev.StartAt)
		et, err2 := parseFlexibleTime(ev.EndAt)
		if err1 == nil && err2 == nil {
			if hasFrom && et.Before(fromT) {
				continue
			}
			if hasTo && st.After(toT) {
				continue
			}
		}
		out = append(out, *ev)
	}
	sort.Slice(out, func(i, j int) bool {
		ti, _ := parseFlexibleTime(out[i].StartAt)
		tj, _ := parseFlexibleTime(out[j].StartAt)
		if !ti.Equal(tj) {
			return ti.Before(tj)
		}
		return out[i].CreatedAtMs < out[j].CreatedAtMs
	})
	return out, nil
}

func (s *Store) UpsertEvent(vaultKey string, in CalendarEvent) (CalendarEvent, error) {
	title := strings.TrimSpace(in.Title)
	if title == "" {
		return CalendarEvent{}, errors.New("event title is required")
	}
	startT, err := parseFlexibleTime(in.StartAt)
	if err != nil {
		return CalendarEvent{}, fmt.Errorf("invalid start_at %q: %w", in.StartAt, err)
	}
	var endT time.Time
	if strings.TrimSpace(in.EndAt) == "" {
		if in.AllDay {
			endT = startT.Add(24*time.Hour - time.Second)
		} else {
			endT = startT.Add(time.Hour)
		}
	} else {
		endT, err = parseFlexibleTime(in.EndAt)
		if err != nil {
			return CalendarEvent{}, fmt.Errorf("invalid end_at %q: %w", in.EndAt, err)
		}
	}
	if endT.Before(startT) {
		endT = startT.Add(30 * time.Minute)
	}
	cat := strings.ToLower(strings.TrimSpace(in.Category))
	if cat == "" {
		cat = "meeting"
	}
	color := strings.TrimSpace(in.Color)
	if color == "" {
		color = DefaultCategoryColor(cat)
	}
	status := strings.ToLower(strings.TrimSpace(in.Status))
	if status == "" {
		status = "scheduled"
	}
	source := strings.ToLower(strings.TrimSpace(in.Source))
	if source == "" {
		source = "manual"
	}

	s.mu.Lock()
	vs, ok := s.vaults[vaultKey]
	if !ok {
		s.mu.Unlock()
		return CalendarEvent{}, fmt.Errorf("vault %q not found", vaultKey)
	}
	now := time.Now().UnixMilli()
	var saved *CalendarEvent
	if strings.TrimSpace(in.ID) != "" {
		for _, existing := range vs.Events {
			if existing.ID == strings.TrimSpace(in.ID) {
				existing.Title = title
				existing.StartAt = startT.Format(time.RFC3339)
				existing.EndAt = endT.Format(time.RFC3339)
				existing.AllDay = in.AllDay
				existing.Category = cat
				existing.Color = color
				existing.Location = strings.TrimSpace(in.Location)
				existing.Description = strings.TrimSpace(in.Description)
				existing.ReminderMinutes = in.ReminderMinutes
				existing.Status = status
				if strings.TrimSpace(in.Source) != "" {
					existing.Source = source
				}
				existing.UpdatedAtMs = now
				saved = existing
				break
			}
		}
	}
	if saved == nil {
		id := strings.TrimSpace(in.ID)
		if id == "" {
			id = "evt_" + randomTokenHex(6)
		}
		saved = &CalendarEvent{
			ID:              id,
			Title:           title,
			StartAt:         startT.Format(time.RFC3339),
			EndAt:           endT.Format(time.RFC3339),
			AllDay:          in.AllDay,
			Category:        cat,
			Color:           color,
			Location:        strings.TrimSpace(in.Location),
			Description:     strings.TrimSpace(in.Description),
			ReminderMinutes: in.ReminderMinutes,
			Status:          status,
			Source:          source,
			CreatedAtMs:     now,
			UpdatedAtMs:     now,
		}
		vs.Events = append(vs.Events, saved)
	}
	vs.Meta.UpdatedAtMs = now
	_ = s.saveCalendarLocked(vs)
	_ = s.saveMetaLocked(vs)
	out := *saved
	s.mu.Unlock()

	s.Broadcast(vaultKey, map[string]any{
		"type":  "calendar_updated",
		"event": out,
	})
	return out, nil
}

func (s *Store) DeleteEvent(vaultKey, eventID string) error {
	s.mu.Lock()
	vs, ok := s.vaults[vaultKey]
	if !ok {
		s.mu.Unlock()
		return fmt.Errorf("vault %q not found", vaultKey)
	}
	idx := -1
	for i, ev := range vs.Events {
		if ev.ID == strings.TrimSpace(eventID) {
			idx = i
			break
		}
	}
	if idx < 0 {
		s.mu.Unlock()
		return fmt.Errorf("event %q not found", eventID)
	}
	vs.Events = append(vs.Events[:idx], vs.Events[idx+1:]...)
	vs.Meta.UpdatedAtMs = time.Now().UnixMilli()
	_ = s.saveCalendarLocked(vs)
	_ = s.saveMetaLocked(vs)
	s.mu.Unlock()

	s.Broadcast(vaultKey, map[string]any{
		"type":     "calendar_updated",
		"deleted":  eventID,
	})
	return nil
}

func (s *Store) DetectConflicts(vaultKey, fromISO, toISO string) ([]CalendarConflict, error) {
	events, err := s.ListEvents(vaultKey, fromISO, toISO, "", "scheduled")
	if err != nil {
		return nil, err
	}
	timed := make([]CalendarEvent, 0, len(events))
	for _, ev := range events {
		if !ev.AllDay && ev.Status == "scheduled" {
			timed = append(timed, ev)
		}
	}
	conflicts := []CalendarConflict{}
	for i := 0; i < len(timed); i++ {
		sA, e1 := parseFlexibleTime(timed[i].StartAt)
		eA, e2 := parseFlexibleTime(timed[i].EndAt)
		if e1 != nil || e2 != nil || !eA.After(sA) {
			continue
		}
		for j := i + 1; j < len(timed); j++ {
			sB, e3 := parseFlexibleTime(timed[j].StartAt)
			eB, e4 := parseFlexibleTime(timed[j].EndAt)
			if e3 != nil || e4 != nil || !eB.After(sB) {
				continue
			}
			if !sB.Before(eA) {
				break
			}
			ovStart := sA
			if sB.After(ovStart) {
				ovStart = sB
			}
			ovEnd := eA
			if eB.Before(ovEnd) {
				ovEnd = eB
			}
			if ovEnd.After(ovStart) {
				aCopy := timed[i]
				bCopy := timed[j]
				conflicts = append(conflicts, CalendarConflict{
					EventA:         &aCopy,
					EventB:         &bCopy,
					OverlapStartAt: ovStart.Format(time.RFC3339),
					OverlapEndAt:   ovEnd.Format(time.RFC3339),
					OverlapMinutes: int(ovEnd.Sub(ovStart).Minutes()),
				})
			}
		}
	}
	return conflicts, nil
}

// ── Subscriptions & RSS Articles Operations ──

// CompileSchedule converts a user-friendly frequency + time-of-day into a standard 5-field cron expression.
func CompileSchedule(freq, timeOfDay string, weekday int, rawCron, tz string) (cronExpr string, normalizedTime string, human string, err error) {
	if strings.TrimSpace(tz) == "" {
		tz = "Asia/Shanghai"
	}
	freq = strings.ToLower(strings.TrimSpace(freq))
	if freq == "" {
		freq = "daily"
	}
	if freq == "cron" {
		c := strings.TrimSpace(rawCron)
		fields := strings.Fields(c)
		if len(fields) != 5 {
			return "", "", "", fmt.Errorf("custom cron expression %q must have 5 fields (e.g. \"30 8 * * *\")", c)
		}
		return strings.Join(fields, " "), "", fmt.Sprintf("Cron (%s · %s)", strings.Join(fields, " "), tz), nil
	}
	if freq == "every_6h" {
		return "0 */6 * * *", "", fmt.Sprintf("Every 6 hours (%s)", tz), nil
	}
	if freq == "every_12h" {
		return "0 */12 * * *", "", fmt.Sprintf("Every 12 hours (%s)", tz), nil
	}

	tod := strings.TrimSpace(timeOfDay)
	if tod == "" {
		tod = "08:30"
	}
	hh, mm := 8, 30
	parts := strings.Split(tod, ":")
	if len(parts) != 2 {
		return "", "", "", fmt.Errorf("time_of_day %q must be HH:MM", tod)
	}
	hVal, errH := strconv.Atoi(strings.TrimSpace(parts[0]))
	mVal, errM := strconv.Atoi(strings.TrimSpace(parts[1]))
	if errH != nil || errM != nil || hVal < 0 || hVal > 23 || mVal < 0 || mVal > 59 {
		return "", "", "", fmt.Errorf("invalid time_of_day %q", tod)
	}
	hh, mm = hVal, mVal
	normTOD := fmt.Sprintf("%02d:%02d", hh, mm)

	switch freq {
	case "weekdays":
		return fmt.Sprintf("%d %d * * 1-5", mm, hh), normTOD, fmt.Sprintf("Weekdays at %s (%s)", normTOD, tz), nil
	case "weekly":
		if weekday < 0 || weekday > 6 {
			weekday = 1
		}
		dayNames := []string{"Sun", "Mon", "Tue", "Wed", "Thu", "Fri", "Sat"}
		return fmt.Sprintf("%d %d * * %d", mm, hh, weekday), normTOD, fmt.Sprintf("Weekly %s at %s (%s)", dayNames[weekday], normTOD, tz), nil
	default: // "daily"
		return fmt.Sprintf("%d %d * * *", mm, hh), normTOD, fmt.Sprintf("Daily at %s (%s)", normTOD, tz), nil
	}
}

func (s *Store) ListSubscriptions(vaultKey string) ([]Subscription, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	vs, ok := s.vaults[vaultKey]
	if !ok {
		return nil, fmt.Errorf("vault %q not found", vaultKey)
	}
	out := make([]Subscription, 0, len(vs.Subscriptions))
	for _, sub := range vs.Subscriptions {
		out = append(out, *sub)
	}
	sort.Slice(out, func(i, j int) bool {
		return out[i].CreatedAtMs > out[j].CreatedAtMs
	})
	return out, nil
}

func (s *Store) GetSubscription(vaultKey, subID string) (Subscription, bool) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	vs, ok := s.vaults[vaultKey]
	if !ok {
		return Subscription{}, false
	}
	for _, sub := range vs.Subscriptions {
		if sub.ID == strings.TrimSpace(subID) {
			return *sub, true
		}
	}
	return Subscription{}, false
}

func (s *Store) UpsertSubscription(vaultKey string, in Subscription) (Subscription, error) {
	title := strings.TrimSpace(in.Title)
	prompt := strings.TrimSpace(in.Prompt)
	if title == "" && prompt != "" {
		r := []rune(prompt)
		if len(r) > 36 {
			title = string(r[:36]) + "…"
		} else {
			title = prompt
		}
	}
	if title == "" {
		return Subscription{}, errors.New("subscription title or prompt is required")
	}
	if prompt == "" {
		prompt = title
	}
	tz := strings.TrimSpace(in.Timezone)
	if tz == "" {
		tz = "Asia/Shanghai"
	}
	cronExpr, normTOD, human, err := CompileSchedule(in.Frequency, in.TimeOfDay, in.Weekday, in.CronExpr, tz)
	if err != nil {
		return Subscription{}, err
	}
	icon := strings.TrimSpace(in.Icon)
	if icon == "" {
		icon = "📡"
	}
	color := strings.TrimSpace(in.Color)
	if color == "" {
		color = "#2563eb"
	}
	cleanSources := []string{}
	for _, raw := range in.Sources {
		for _, part := range strings.FieldsFunc(raw, func(r rune) bool { return r == '\n' || r == ',' }) {
			trimmed := strings.TrimSpace(part)
			if trimmed != "" {
				cleanSources = append(cleanSources, trimmed)
			}
		}
	}

	s.mu.Lock()
	vs, ok := s.vaults[vaultKey]
	if !ok {
		s.mu.Unlock()
		return Subscription{}, fmt.Errorf("vault %q not found", vaultKey)
	}
	now := time.Now().UnixMilli()
	var saved *Subscription
	if strings.TrimSpace(in.ID) != "" {
		for _, existing := range vs.Subscriptions {
			if existing.ID == strings.TrimSpace(in.ID) {
				existing.Title = title
				existing.Icon = icon
				existing.Color = color
				existing.Prompt = prompt
				existing.Sources = cleanSources
				existing.Frequency = strings.ToLower(strings.TrimSpace(in.Frequency))
				if existing.Frequency == "" {
					existing.Frequency = "daily"
				}
				existing.TimeOfDay = normTOD
				existing.Weekday = in.Weekday
				existing.CronExpr = cronExpr
				existing.Timezone = tz
				existing.HumanSchedule = human
				if strings.TrimSpace(in.LawrenceScheduleID) != "" {
					existing.LawrenceScheduleID = strings.TrimSpace(in.LawrenceScheduleID)
				}
				if strings.TrimSpace(in.Status) != "" {
					existing.Status = strings.ToLower(strings.TrimSpace(in.Status))
				}
				existing.UpdatedAtMs = now
				saved = existing
				break
			}
		}
	}
	if saved == nil {
		id := strings.TrimSpace(in.ID)
		if id == "" {
			id = "sub_" + randomTokenHex(6)
		}
		freq := strings.ToLower(strings.TrimSpace(in.Frequency))
		if freq == "" {
			freq = "daily"
		}
		status := strings.ToLower(strings.TrimSpace(in.Status))
		if status == "" {
			status = "provisioning"
		}
		saved = &Subscription{
			ID:                 id,
			Title:              title,
			Icon:               icon,
			Color:              color,
			Prompt:             prompt,
			Sources:            cleanSources,
			Frequency:          freq,
			TimeOfDay:          normTOD,
			Weekday:            in.Weekday,
			CronExpr:           cronExpr,
			Timezone:           tz,
			HumanSchedule:      human,
			LawrenceScheduleID: strings.TrimSpace(in.LawrenceScheduleID),
			Status:             status,
			CreatedAtMs:        now,
			UpdatedAtMs:        now,
		}
		vs.Subscriptions = append(vs.Subscriptions, saved)
	}
	s.recountArticlesLocked(vs)
	vs.Meta.UpdatedAtMs = now
	_ = s.saveSubscriptionsLocked(vs)
	_ = s.saveMetaLocked(vs)
	out := *saved
	s.mu.Unlock()

	s.Broadcast(vaultKey, map[string]any{
		"type":         "subscriptions_updated",
		"subscription": out,
	})
	return out, nil
}

func (s *Store) PatchSubscriptionMeta(vaultKey, subID, status, lawrenceScheduleID string) (Subscription, error) {
	s.mu.Lock()
	vs, ok := s.vaults[vaultKey]
	if !ok {
		s.mu.Unlock()
		return Subscription{}, fmt.Errorf("vault %q not found", vaultKey)
	}
	var target *Subscription
	for _, sub := range vs.Subscriptions {
		if sub.ID == strings.TrimSpace(subID) {
			target = sub
			break
		}
	}
	if target == nil {
		s.mu.Unlock()
		return Subscription{}, fmt.Errorf("subscription %q not found", subID)
	}
	if st := strings.ToLower(strings.TrimSpace(status)); st != "" {
		target.Status = st
	}
	if sid := strings.TrimSpace(lawrenceScheduleID); sid != "" {
		target.LawrenceScheduleID = sid
	}
	target.UpdatedAtMs = time.Now().UnixMilli()
	_ = s.saveSubscriptionsLocked(vs)
	out := *target
	s.mu.Unlock()

	s.Broadcast(vaultKey, map[string]any{
		"type":         "subscriptions_updated",
		"subscription": out,
	})
	return out, nil
}

func (s *Store) DeleteSubscription(vaultKey, subID string, deleteArticles bool) (Subscription, error) {
	s.mu.Lock()
	vs, ok := s.vaults[vaultKey]
	if !ok {
		s.mu.Unlock()
		return Subscription{}, fmt.Errorf("vault %q not found", vaultKey)
	}
	idx := -1
	var removed Subscription
	for i, sub := range vs.Subscriptions {
		if sub.ID == strings.TrimSpace(subID) {
			idx = i
			removed = *sub
			break
		}
	}
	if idx < 0 {
		s.mu.Unlock()
		return Subscription{}, fmt.Errorf("subscription %q not found", subID)
	}
	vs.Subscriptions = append(vs.Subscriptions[:idx], vs.Subscriptions[idx+1:]...)
	if deleteArticles {
		kept := make([]*FeedArticle, 0, len(vs.Articles))
		for _, a := range vs.Articles {
			if a.SubscriptionID != removed.ID {
				kept = append(kept, a)
			}
		}
		vs.Articles = kept
	}
	s.recountArticlesLocked(vs)
	vs.Meta.UpdatedAtMs = time.Now().UnixMilli()
	_ = s.saveSubscriptionsLocked(vs)
	_ = s.saveMetaLocked(vs)
	s.mu.Unlock()

	s.Broadcast(vaultKey, map[string]any{
		"type":    "subscriptions_updated",
		"deleted": removed.ID,
	})
	return removed, nil
}

func (s *Store) PublishArticle(vaultKey string, in FeedArticle) (FeedArticle, error) {
	title := strings.TrimSpace(in.Title)
	content := strings.TrimSpace(in.ContentMarkdown)
	if title == "" {
		return FeedArticle{}, errors.New("article title is required")
	}
	if content == "" {
		return FeedArticle{}, errors.New("article markdown content is required")
	}
	summary := strings.TrimSpace(in.Summary)
	if summary == "" {
		plain := stripMarkdownPreview(content)
		r := []rune(plain)
		if len(r) > 160 {
			summary = string(r[:160]) + "…"
		} else {
			summary = plain
		}
	}

	s.mu.Lock()
	vs, ok := s.vaults[vaultKey]
	if !ok {
		s.mu.Unlock()
		return FeedArticle{}, fmt.Errorf("vault %q not found", vaultKey)
	}
	now := time.Now().UnixMilli()
	subID := strings.TrimSpace(in.SubscriptionID)
	subTitle := strings.TrimSpace(in.SubscriptionTitle)
	subIcon := strings.TrimSpace(in.SubscriptionIcon)
	subColor := strings.TrimSpace(in.SubscriptionColor)

	for _, sub := range vs.Subscriptions {
		if sub.ID == subID {
			subTitle = sub.Title
			subIcon = sub.Icon
			subColor = sub.Color
			sub.LastRunAtMs = now
			if sub.Status == "provisioning" {
				sub.Status = "active"
			}
			sub.UpdatedAtMs = now
			break
		}
	}
	if subTitle == "" {
		subTitle = "Intelligence Digest"
	}
	if subIcon == "" {
		subIcon = "📡"
	}
	if subColor == "" {
		subColor = "#2563eb"
	}

	artID := strings.TrimSpace(in.ID)
	if artID == "" {
		artID = "art_" + randomTokenHex(6)
	}
	pubAt := in.PublishedAtMs
	if pubAt <= 0 {
		pubAt = now
	}
	art := &FeedArticle{
		ID:                artID,
		SubscriptionID:    subID,
		SubscriptionTitle: subTitle,
		SubscriptionIcon:  subIcon,
		SubscriptionColor: subColor,
		Title:             title,
		Summary:           summary,
		ContentMarkdown:   content,
		KeyTakeaways:      in.KeyTakeaways,
		Sources:           in.Sources,
		Read:              false,
		Starred:           false,
		PublishedAtMs:     pubAt,
	}
	// Prepend newest-first
	vs.Articles = append([]*FeedArticle{art}, vs.Articles...)
	s.recountArticlesLocked(vs)
	vs.Meta.UpdatedAtMs = now
	_ = s.saveSubscriptionsLocked(vs)
	_ = s.saveMetaLocked(vs)
	out := *art
	s.mu.Unlock()

	s.Broadcast(vaultKey, map[string]any{
		"type":    "article_published",
		"article": out,
	})
	return out, nil
}

func (s *Store) ListArticles(vaultKey, subID string, starredOnly, unreadOnly bool, query string) ([]FeedArticle, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	vs, ok := s.vaults[vaultKey]
	if !ok {
		return nil, fmt.Errorf("vault %q not found", vaultKey)
	}
	q := strings.ToLower(strings.TrimSpace(query))
	sid := strings.TrimSpace(subID)
	out := make([]FeedArticle, 0, len(vs.Articles))
	for _, a := range vs.Articles {
		if sid != "" && a.SubscriptionID != sid {
			continue
		}
		if starredOnly && !a.Starred {
			continue
		}
		if unreadOnly && a.Read {
			continue
		}
		if q != "" {
			hay := strings.ToLower(a.Title + "\n" + a.Summary + "\n" + a.ContentMarkdown + "\n" + a.SubscriptionTitle)
			if !strings.Contains(hay, q) {
				continue
			}
		}
		out = append(out, *a)
	}
	sort.Slice(out, func(i, j int) bool {
		return out[i].PublishedAtMs > out[j].PublishedAtMs
	})
	return out, nil
}

func (s *Store) UpdateArticleFlags(vaultKey, articleID string, read *bool, starred *bool) (FeedArticle, error) {
	s.mu.Lock()
	vs, ok := s.vaults[vaultKey]
	if !ok {
		s.mu.Unlock()
		return FeedArticle{}, fmt.Errorf("vault %q not found", vaultKey)
	}
	var target *FeedArticle
	for _, a := range vs.Articles {
		if a.ID == strings.TrimSpace(articleID) {
			target = a
			break
		}
	}
	if target == nil {
		s.mu.Unlock()
		return FeedArticle{}, fmt.Errorf("article %q not found", articleID)
	}
	if read != nil {
		target.Read = *read
	}
	if starred != nil {
		target.Starred = *starred
	}
	s.recountArticlesLocked(vs)
	_ = s.saveSubscriptionsLocked(vs)
	out := *target
	s.mu.Unlock()

	s.Broadcast(vaultKey, map[string]any{
		"type":    "article_updated",
		"article": out,
	})
	return out, nil
}

// ── Dispatches & SSE ──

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
	if len(vs.Dispatches) > 40 {
		vs.Dispatches = vs.Dispatches[:40]
	}
	_ = s.saveDispatchesLocked(vs)
	s.mu.Unlock()

	s.Broadcast(vaultKey, map[string]any{
		"type":     "dispatch_updated",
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

	s.Broadcast(vaultKey, map[string]any{
		"type":     "dispatch_updated",
		"dispatch": out,
	})
	return out, true
}

func (s *Store) ListDispatches(vaultKey string, limit int) []DispatchRecord {
	s.mu.RLock()
	defer s.mu.RUnlock()
	vs, ok := s.vaults[vaultKey]
	if !ok {
		return nil
	}
	if limit <= 0 || limit > len(vs.Dispatches) {
		limit = len(vs.Dispatches)
	}
	out := make([]DispatchRecord, 0, limit)
	for i := 0; i < limit; i++ {
		out = append(out, *vs.Dispatches[i])
	}
	return out
}

func (s *Store) Subscribe(vaultKey string) (<-chan map[string]any, func()) {
	c := &sseClient{ch: make(chan map[string]any, 24)}
	s.mu.Lock()
	s.subs[vaultKey] = append(s.subs[vaultKey], c)
	s.mu.Unlock()
	unsub := func() {
		s.mu.Lock()
		defer s.mu.Unlock()
		arr := s.subs[vaultKey]
		for i, it := range arr {
			if it == c {
				s.subs[vaultKey] = append(arr[:i], arr[i+1:]...)
				close(c.ch)
				break
			}
		}
	}
	return c.ch, unsub
}

func (s *Store) Broadcast(vaultKey string, payload map[string]any) {
	s.mu.RLock()
	clients := append([]*sseClient(nil), s.subs[vaultKey]...)
	s.mu.RUnlock()
	for _, c := range clients {
		select {
		case c.ch <- payload:
		default:
		}
	}
}

// ── Persistence Helpers ──

func (s *Store) recountArticlesLocked(vs *vaultState) {
	totalBySub := map[string]int{}
	unreadBySub := map[string]int{}
	for _, a := range vs.Articles {
		totalBySub[a.SubscriptionID]++
		if !a.Read {
			unreadBySub[a.SubscriptionID]++
		}
	}
	for _, sub := range vs.Subscriptions {
		sub.ArticleCount = totalBySub[sub.ID]
		sub.UnreadCount = unreadBySub[sub.ID]
	}
}

func (s *Store) vaultDir(vaultKey string) string {
	return filepath.Join(s.root, vaultKey)
}

func (s *Store) saveMetaLocked(vs *vaultState) error {
	return writeAtomicJSON(filepath.Join(s.vaultDir(vs.Meta.VaultKey), "vault.json"), vs.Meta)
}

func (s *Store) saveCalendarLocked(vs *vaultState) error {
	return writeAtomicJSON(filepath.Join(s.vaultDir(vs.Meta.VaultKey), "calendar.json"), calendarFile{Events: vs.Events})
}

func (s *Store) saveSubscriptionsLocked(vs *vaultState) error {
	return writeAtomicJSON(filepath.Join(s.vaultDir(vs.Meta.VaultKey), "subscriptions.json"), subscriptionsFile{
		Subscriptions: vs.Subscriptions,
		Articles:      vs.Articles,
	})
}

func (s *Store) saveDispatchesLocked(vs *vaultState) error {
	return writeAtomicJSON(filepath.Join(s.vaultDir(vs.Meta.VaultKey), "dispatches.json"), dispatchesFile{
		Dispatches: vs.Dispatches,
	})
}

func writeAtomicJSON(path string, v any) error {
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	b, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		return err
	}
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, b, 0o644); err != nil {
		return err
	}
	return os.Rename(tmp, path)
}

func randomTokenHex(nBytes int) string {
	b := make([]byte, nBytes)
	if _, err := rand.Read(b); err != nil {
		return fmt.Sprintf("%x", time.Now().UnixNano())
	}
	return hex.EncodeToString(b)
}

func parseFlexibleTime(raw string) (time.Time, error) {
	s := strings.TrimSpace(raw)
	layouts := []string{
		time.RFC3339,
		time.RFC3339Nano,
		"2006-01-02T15:04:05",
		"2006-01-02T15:04",
		"2006-01-02 15:04:05",
		"2006-01-02 15:04",
		"2006-01-02",
	}
	for _, layout := range layouts {
		if layout == time.RFC3339 || layout == time.RFC3339Nano {
			if t, err := time.Parse(layout, s); err == nil {
				return t, nil
			}
		} else {
			if t, err := time.ParseInLocation(layout, s, time.Local); err == nil {
				return t, nil
			}
		}
	}
	return time.Time{}, fmt.Errorf("unrecognized timestamp %q", raw)
}

func stripMarkdownPreview(md string) string {
	lines := strings.Split(md, "\n")
	var parts []string
	for _, ln := range lines {
		t := strings.TrimSpace(ln)
		if t == "" || strings.HasPrefix(t, "```") || strings.HasPrefix(t, "---") {
			continue
		}
		t = strings.TrimLeft(t, "#>-*+ ")
		t = strings.ReplaceAll(t, "**", "")
		t = strings.ReplaceAll(t, "`", "")
		t = strings.TrimSpace(t)
		if t != "" {
			parts = append(parts, t)
		}
		if len(parts) >= 3 {
			break
		}
	}
	return strings.Join(parts, " ")
}
