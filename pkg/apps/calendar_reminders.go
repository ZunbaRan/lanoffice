package apps

import (
	"container/heap"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
)

// ReminderEntry represents a single scheduled advance or on-time alert in the min-heap.
type ReminderEntry struct {
	FireAtMs    int64  `json:"fire_at_ms"`
	AnchorMs    int64  `json:"anchor_ms"`
	AnchorISO   string `json:"anchor_iso"`
	OffsetMin   int    `json:"offset_min"`
	VaultKey    string `json:"vault_key"`
	ItemID      string `json:"item_id"`
	Kind        string `json:"kind"` // "event" | "task"
	Title       string `json:"title"`
	Category    string `json:"category"`
	Priority    string `json:"priority"`
	Location    string `json:"location"`
	Description string `json:"description"`
	DedupKey    string `json:"dedup_key"`
	index       int
}

type reminderMinHeap []*ReminderEntry

func (h reminderMinHeap) Len() int           { return len(h) }
func (h reminderMinHeap) Less(i, j int) bool { return h[i].FireAtMs < h[j].FireAtMs }
func (h reminderMinHeap) Swap(i, j int) {
	h[i], h[j] = h[j], h[i]
	h[i].index = i
	h[j].index = j
}
func (h *reminderMinHeap) Push(x any) {
	n := len(*h)
	item := x.(*ReminderEntry)
	item.index = n
	*h = append(*h, item)
}
func (h *reminderMinHeap) Pop() any {
	old := *h
	n := len(old)
	item := old[n-1]
	old[n-1] = nil
	item.index = -1
	*h = old[0 : n-1]
	return item
}

// CalendarReminderScheduler manages advance and due-time reminders for all Owner Vaults
// using a single in-memory min-heap + one `time.Timer` (zero idle CPU polling, zero LLM token cost).
// Any schedule or task edit/completion from either the Web UI or CLI updates the heap immediately.
type CalendarReminderScheduler struct {
	store    *Store
	resolver *OwnerResolver
	lanBase  func() string

	mu          sync.Mutex
	pq          reminderMinHeap
	byVault     map[string][]*ReminderEntry
	fired       map[string]map[string]int64 // vaultKey -> dedupKey -> firedAtMs
	startedAtMs int64
	wakeCh      chan struct{}
	stopCh      chan struct{}
	stopOnce    sync.Once

	// DeliverFunc allows unit tests to intercept reminder deliveries deterministically.
	DeliverFunc func(meta VaultMeta, entry ReminderEntry, text string) error
}

const (
	reminderFiredLedgerKey = "reminder_fired"
	reminderMaxLatenessMs  = 15 * 60 * 1000 // skip reminders older than 15m (e.g. after long host sleep)
	reminderLedgerRetainMs = 45 * 24 * 3600 * 1000
)

func NewCalendarReminderScheduler(store *Store, resolver *OwnerResolver, lanBase func() string) *CalendarReminderScheduler {
	s := &CalendarReminderScheduler{
		store:       store,
		resolver:    resolver,
		lanBase:     lanBase,
		pq:          reminderMinHeap{},
		byVault:     map[string][]*ReminderEntry{},
		fired:       map[string]map[string]int64{},
		startedAtMs: time.Now().UnixMilli(),
		wakeCh:      make(chan struct{}, 1),
		stopCh:      make(chan struct{}),
	}
	heap.Init(&s.pq)
	return s
}

func (s *CalendarReminderScheduler) Start() {
	if s.store == nil {
		return
	}
	s.ReloadAllVaults()
	s.store.AddObserver(func(vaultKey, appID string, payload map[string]any) {
		if appID != "calendar" {
			return
		}
		typ, _ := payload["type"].(string)
		if typ == "collection_updated" {
			if col, _ := payload["collection"].(string); col == "events" {
				s.RefreshVault(vaultKey)
			}
		} else if typ == "storage_updated" {
			if k, _ := payload["key"].(string); k == "events" {
				s.RefreshVault(vaultKey)
			}
		}
	})
	go s.runLoop()
}

func (s *CalendarReminderScheduler) Stop() {
	s.stopOnce.Do(func() {
		close(s.stopCh)
	})
}

func (s *CalendarReminderScheduler) ReloadAllVaults() {
	vaults := s.store.ListVaults()
	s.mu.Lock()
	s.byVault = map[string][]*ReminderEntry{}
	for _, v := range vaults {
		s.loadFiredLedgerLocked(v.VaultKey)
		s.byVault[v.VaultKey] = s.computeVaultEntriesLocked(v.VaultKey)
	}
	s.rebuildHeapLocked()
	s.mu.Unlock()
	s.signalWake()
}

func (s *CalendarReminderScheduler) RefreshVault(vaultKey string) {
	vk := strings.TrimSpace(vaultKey)
	if vk == "" {
		return
	}
	s.mu.Lock()
	if _, ok := s.fired[vk]; !ok {
		s.loadFiredLedgerLocked(vk)
	}
	s.byVault[vk] = s.computeVaultEntriesLocked(vk)
	s.rebuildHeapLocked()
	s.mu.Unlock()
	s.signalWake()
}

func (s *CalendarReminderScheduler) PendingCount() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return len(s.pq)
}

func (s *CalendarReminderScheduler) signalWake() {
	select {
	case s.wakeCh <- struct{}{}:
	default:
	}
}

func (s *CalendarReminderScheduler) loadFiredLedgerLocked(vaultKey string) {
	m := map[string]int64{}
	raw, exists, err := s.store.GetData(vaultKey, "calendar", reminderFiredLedgerKey)
	if err == nil && exists && len(raw) > 0 {
		_ = json.Unmarshal(raw, &m)
	}
	cutoff := time.Now().UnixMilli() - reminderLedgerRetainMs
	for k, ts := range m {
		if ts < cutoff {
			delete(m, k)
		}
	}
	s.fired[vaultKey] = m
}

func (s *CalendarReminderScheduler) persistFiredLedgerLocked(vaultKey string) {
	m := s.fired[vaultKey]
	if m == nil {
		return
	}
	b, err := json.Marshal(m)
	if err != nil {
		return
	}
	p := filepath.Join(s.store.RootDir(), vaultKey, "apps", "calendar", "data", reminderFiredLedgerKey+".json")
	_ = writeRawAtomic(p, b)
}

func (s *CalendarReminderScheduler) rebuildHeapLocked() {
	next := make(reminderMinHeap, 0, 32)
	for _, list := range s.byVault {
		for _, entry := range list {
			cp := *entry
			next = append(next, &cp)
		}
	}
	heap.Init(&next)
	s.pq = next
}

func (s *CalendarReminderScheduler) computeVaultEntriesLocked(vaultKey string) []*ReminderEntry {
	items, err := s.store.ListCollection(vaultKey, "calendar", "events")
	if err != nil || len(items) == 0 {
		return nil
	}
	nowMs := time.Now().UnixMilli()
	firedMap := s.fired[vaultKey]
	var out []*ReminderEntry

	for _, item := range items {
		idStr := strings.TrimSpace(asString(item["id"]))
		title := strings.TrimSpace(asString(item["title"]))
		if idStr == "" || title == "" {
			continue
		}
		status := strings.ToLower(strings.TrimSpace(asString(item["status"])))
		if status == "completed" || status == "done" || status == "cancelled" || asBool(item["completed"]) {
			continue
		}

		kind := strings.ToLower(strings.TrimSpace(asString(item["kind"])))
		category := strings.ToLower(strings.TrimSpace(asString(item["category"])))
		if kind != "task" {
			if category == "task" || category == "todo" {
				kind = "task"
			} else {
				kind = "event"
			}
		}

		allDay := asBool(item["all_day"])
		anchorRaw := ""
		if kind == "task" {
			anchorRaw = strings.TrimSpace(asString(item["due_at"]))
			if anchorRaw == "" {
				anchorRaw = strings.TrimSpace(asString(item["start_at"]))
			}
		} else {
			anchorRaw = strings.TrimSpace(asString(item["start_at"]))
			if anchorRaw == "" {
				anchorRaw = strings.TrimSpace(asString(item["due_at"]))
			}
		}
		if anchorRaw == "" {
			continue
		}
		anchorTime, ok := parseFlexibleScheduleTime(anchorRaw, allDay)
		if !ok {
			continue
		}
		anchorMs := anchorTime.UnixMilli()
		anchorISO := anchorTime.Format(time.RFC3339)

		offsets, explicit := extractReminderOffsets(item["remind_before_mins"])
		if !explicit {
			// Apply sensible defaults for future items created via chat/CLI when remind_before_mins was omitted
			createdMs := asInt64(item["created_at_ms"])
			if anchorMs < nowMs && (createdMs == 0 || createdMs < s.startedAtMs-3600*1000) {
				continue
			}
			if category == "deadline" || category == "hearing" {
				offsets = []int{1440, 60, 0}
			} else {
				offsets = []int{30, 0}
			}
		}
		if len(offsets) == 0 {
			continue
		}

		priority := strings.ToLower(strings.TrimSpace(asString(item["priority"])))
		location := strings.TrimSpace(asString(item["location"]))
		desc := strings.TrimSpace(asString(item["description"]))

		for _, off := range offsets {
			if off < 0 {
				continue
			}
			fireAtMs := anchorMs - int64(off)*60*1000
			if fireAtMs < nowMs-reminderMaxLatenessMs {
				continue
			}
			dedup := fmt.Sprintf("%s|%s|%d", idStr, anchorISO, off)
			if firedMap != nil {
				if _, already := firedMap[dedup]; already {
					continue
				}
			}
			out = append(out, &ReminderEntry{
				FireAtMs:    fireAtMs,
				AnchorMs:    anchorMs,
				AnchorISO:   anchorISO,
				OffsetMin:   off,
				VaultKey:    vaultKey,
				ItemID:      idStr,
				Kind:        kind,
				Title:       title,
				Category:    category,
				Priority:    priority,
				Location:    location,
				Description: desc,
				DedupKey:    dedup,
			})
		}
	}
	return out
}

func (s *CalendarReminderScheduler) runLoop() {
	var timer *time.Timer
	stopTimer := func() {
		if timer != nil {
			if !timer.Stop() {
				select {
				case <-timer.C:
				default:
				}
			}
		}
	}
	defer stopTimer()

	for {
		due, nextWait := s.popDueAndNextDelay()
		for _, entry := range due {
			s.dispatchEntry(entry)
		}
		if len(due) > 0 {
			continue
		}

		stopTimer()
		var timerCh <-chan time.Time
		if nextWait >= 0 {
			timer = time.NewTimer(nextWait)
			timerCh = timer.C
		}

		select {
		case <-s.stopCh:
			return
		case <-s.wakeCh:
			continue
		case <-timerCh:
			continue
		}
	}
}

func (s *CalendarReminderScheduler) popDueAndNextDelay() ([]ReminderEntry, time.Duration) {
	s.mu.Lock()
	defer s.mu.Unlock()

	nowMs := time.Now().UnixMilli()
	var due []ReminderEntry
	touchedVaults := map[string]bool{}

	for len(s.pq) > 0 {
		top := s.pq[0]
		if top.FireAtMs > nowMs {
			break
		}
		entry := heap.Pop(&s.pq).(*ReminderEntry)
		if s.fired[entry.VaultKey] == nil {
			s.fired[entry.VaultKey] = map[string]int64{}
		}
		if _, already := s.fired[entry.VaultKey][entry.DedupKey]; already {
			continue
		}
		s.fired[entry.VaultKey][entry.DedupKey] = nowMs
		touchedVaults[entry.VaultKey] = true
		if nowMs-entry.FireAtMs <= reminderMaxLatenessMs {
			due = append(due, *entry)
		}
	}

	for vk := range touchedVaults {
		s.persistFiredLedgerLocked(vk)
	}

	if len(s.pq) == 0 {
		return due, -1
	}
	waitMs := s.pq[0].FireAtMs - time.Now().UnixMilli()
	if waitMs < 20 {
		waitMs = 20
	}
	return due, time.Duration(waitMs) * time.Millisecond
}

func (s *CalendarReminderScheduler) dispatchEntry(entry ReminderEntry) {
	nowMs := time.Now().UnixMilli()
	s.store.Broadcast(entry.VaultKey, "calendar", map[string]any{
		"type":        "reminder_fired",
		"app_id":      "calendar",
		"item_id":     entry.ItemID,
		"kind":        entry.Kind,
		"title":       entry.Title,
		"offset_min":  entry.OffsetMin,
		"anchor_iso":  entry.AnchorISO,
		"fired_at_ms": nowMs,
	})

	meta, ok := s.store.VaultByKey(entry.VaultKey)
	if !ok {
		return
	}
	msg := s.formatReminderMessage(meta, entry)
	if s.DeliverFunc != nil {
		_ = s.DeliverFunc(meta, entry, msg)
		return
	}
	_ = s.deliverViaLawrenceGateway(meta, msg)
}

func (s *CalendarReminderScheduler) formatReminderMessage(meta VaultMeta, entry ReminderEntry) string {
	var b strings.Builder
	kindLabel := "日程"
	if entry.Kind == "task" {
		kindLabel = "待办"
	} else if entry.Category == "deadline" {
		kindLabel = "期限"
	} else if entry.Category == "hearing" {
		kindLabel = "庭审/节点"
	}

	lead := ""
	switch {
	case entry.OffsetMin == 0:
		if entry.Kind == "task" {
			lead = fmt.Sprintf("⏰ 待办到期提醒｜%s", entry.Title)
		} else {
			lead = fmt.Sprintf("⏰ %s开始提醒｜%s", kindLabel, entry.Title)
		}
	case entry.OffsetMin >= 1440 && entry.OffsetMin%1440 == 0:
		lead = fmt.Sprintf("⏰ 提前 %d 天%s提醒｜%s", entry.OffsetMin/1440, kindLabel, entry.Title)
	case entry.OffsetMin >= 60 && entry.OffsetMin%60 == 0:
		lead = fmt.Sprintf("⏰ 提前 %d 小时%s提醒｜%s", entry.OffsetMin/60, kindLabel, entry.Title)
	default:
		lead = fmt.Sprintf("⏰ 提前 %d 分钟%s提醒｜%s", entry.OffsetMin, kindLabel, entry.Title)
	}
	b.WriteString(lead)
	b.WriteString("\n")

	if t, err := time.Parse(time.RFC3339, entry.AnchorISO); err == nil {
		timeLabel := "时间"
		if entry.Kind == "task" {
			timeLabel = "截止"
		}
		b.WriteString(fmt.Sprintf("• %s：%s\n", timeLabel, t.Local().Format("2006-01-02 15:04")))
	}
	if entry.Location != "" {
		b.WriteString(fmt.Sprintf("• 地点：%s\n", entry.Location))
	}
	if entry.Description != "" {
		desc := entry.Description
		if len([]rune(desc)) > 120 {
			r := []rune(desc)
			desc = string(r[:120]) + "…"
		}
		b.WriteString(fmt.Sprintf("• 备注：%s\n", desc))
	}
	if s.lanBase != nil && meta.AccessToken != "" {
		base := strings.TrimRight(s.lanBase(), "/")
		if base != "" {
			b.WriteString(fmt.Sprintf("• 查看与处理：%s/app/%s/calendar", base, meta.AccessToken))
		}
	}
	return strings.TrimSpace(b.String())
}

func (s *CalendarReminderScheduler) deliverViaLawrenceGateway(meta VaultMeta, text string) error {
	bin := findLawrenceBinary()
	if bin == "" {
		return fmt.Errorf("lawrence CLI not found")
	}

	threadID := strings.TrimSpace(meta.ActiveBinding.ThreadID)
	contactID := meta.ActiveBinding.ContactID
	if contactID <= 0 && len(meta.LinkedContacts) > 0 {
		contactID = meta.LinkedContacts[0]
	}

	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()

	if threadID != "" {
		tmp, err := os.CreateTemp("", "lanoffice-reminder-*.md")
		if err == nil {
			tmpPath := tmp.Name()
			_, _ = tmp.WriteString(text)
			_ = tmp.Close()
			defer os.Remove(tmpPath)

			args := []string{"gateway", "send", "--thread", threadID, "--text-file", tmpPath}
			if wsID := strings.TrimSpace(meta.ActiveBinding.WorkspaceID); wsID != "" {
				args = append(args, "--workspace-id", wsID)
			}
			cmd := exec.CommandContext(ctx, bin, args...)
			if err := cmd.Run(); err == nil {
				return nil
			}
		}
	}

	if contactID > 0 {
		cmd := exec.CommandContext(ctx, bin, "gateway", "message", "--to", strconv.Itoa(contactID), "-t", text)
		return cmd.Run()
	}
	return nil
}

func findLawrenceBinary() string {
	if lp, err := exec.LookPath("lawrence"); err == nil && lp != "" {
		return lp
	}
	var cands []string
	if home, err := os.UserHomeDir(); err == nil && home != "" {
		cands = append(cands,
			filepath.Join(home, ".local", "bin", "lawrence"),
			filepath.Join(home, ".npm-global", "bin", "lawrence"),
		)
	}
	cands = append(cands, "/opt/homebrew/bin/lawrence", "/usr/local/bin/lawrence", "/usr/bin/lawrence")
	for _, c := range cands {
		if st, err := os.Stat(c); err == nil && !st.IsDir() {
			return c
		}
	}
	return ""
}

func parseFlexibleScheduleTime(raw string, allDay bool) (time.Time, bool) {
	s := strings.TrimSpace(raw)
	if s == "" {
		return time.Time{}, false
	}
	for _, layout := range []string{
		time.RFC3339,
		time.RFC3339Nano,
		"2006-01-02T15:04:05",
		"2006-01-02T15:04",
		"2006-01-02 15:04:05",
		"2006-01-02 15:04",
	} {
		if layout == time.RFC3339 || layout == time.RFC3339Nano {
			if t, err := time.Parse(layout, s); err == nil {
				return t, true
			}
		} else {
			if t, err := time.ParseInLocation(layout, s, time.Local); err == nil {
				return t, true
			}
		}
	}
	if len(s) >= 10 {
		if d, err := time.ParseInLocation("2006-01-02", s[:10], time.Local); err == nil {
			if allDay {
				return time.Date(d.Year(), d.Month(), d.Day(), 9, 0, 0, 0, time.Local), true
			}
			return d, true
		}
	}
	return time.Time{}, false
}

func extractReminderOffsets(raw any) ([]int, bool) {
	if raw == nil {
		return nil, false
	}
	seen := map[int]bool{}
	var out []int
	add := func(v int) {
		if v >= 0 && v <= 60*24*30 && !seen[v] {
			seen[v] = true
			out = append(out, v)
		}
	}
	switch val := raw.(type) {
	case []int:
		for _, n := range val {
			add(n)
		}
	case []any:
		for _, elem := range val {
			switch x := elem.(type) {
			case float64:
				add(int(x))
			case int:
				add(x)
			case int64:
				add(int(x))
			case json.Number:
				if n, err := x.Int64(); err == nil {
					add(int(n))
				}
			case string:
				if n, err := strconv.Atoi(strings.TrimSpace(x)); err == nil {
					add(n)
				}
			}
		}
	case float64:
		add(int(val))
	case int:
		add(val)
	case string:
		s := strings.TrimSpace(val)
		if s == "" || s == "none" {
			return []int{}, true
		}
		for _, p := range strings.Split(s, ",") {
			if n, err := strconv.Atoi(strings.TrimSpace(p)); err == nil {
				add(n)
			}
		}
	default:
		return nil, false
	}
	sort.Sort(sort.Reverse(sort.IntSlice(out)))
	return out, true
}

func asString(v any) string {
	switch x := v.(type) {
	case string:
		return x
	case fmt.Stringer:
		return x.String()
	default:
		return ""
	}
}

func asBool(v any) bool {
	switch x := v.(type) {
	case bool:
		return x
	case string:
		s := strings.ToLower(strings.TrimSpace(x))
		return s == "true" || s == "1" || s == "yes"
	case float64:
		return x != 0
	default:
		return false
	}
}

func asInt64(v any) int64 {
	switch x := v.(type) {
	case int64:
		return x
	case int:
		return int64(x)
	case float64:
		return int64(x)
	case json.Number:
		n, _ := x.Int64()
		return n
	default:
		return 0
	}
}
