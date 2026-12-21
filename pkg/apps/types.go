package apps

// Built-in immutable App identifiers. Every Owner Vault provisions exactly these two
// default personal apps; custom app mutation is intentionally disallowed.
const (
	AppCalendar      = "calendar"
	AppSubscriptions = "subscriptions"
)

// BuiltinAppInfo describes one of the fixed default personal apps in an Owner Vault.
type BuiltinAppInfo struct {
	ID          string `json:"id"`
	TitleEN     string `json:"title_en"`
	TitleZH     string `json:"title_zh"`
	SummaryEN   string `json:"summary_en"`
	SummaryZH   string `json:"summary_zh"`
	Immutable   bool   `json:"immutable"`
	RelativeURL string `json:"relative_url"`
}

// CallerContext captures the runtime identity passed by the CLI (from Lawrence shell-env or host CLI).
type CallerContext struct {
	ExplicitVault string `json:"explicit_vault,omitempty"`
	ExplicitOwner string `json:"explicit_owner,omitempty"`
	ContactID     int    `json:"contact_id,omitempty"`
	ThreadID      string `json:"thread_id,omitempty"`
	WorkspaceID   string `json:"workspace_id,omitempty"`
	WorkspaceDir  string `json:"workspace_dir,omitempty"`
	SessionID     string `json:"session_id,omitempty"`
}

// SessionBinding records the latest Lawrence / OpenCode conversation bound to an Owner Vault
// so interactive browser submissions route straight back to the user's active session.
type SessionBinding struct {
	ThreadID      string `json:"thread_id,omitempty"`
	ContactID     int    `json:"contact_id,omitempty"`
	Channel       string `json:"channel,omitempty"`
	WorkspaceID   string `json:"workspace_id,omitempty"`
	WorkspaceName string `json:"workspace_name,omitempty"`
	WorkspaceDir  string `json:"workspace_dir,omitempty"`
	SessionID     string `json:"session_id,omitempty"`
	UpdatedAtMs   int64  `json:"updated_at_ms"`
}

// ResolvedIdentity represents the canonical Owner Vault target resolved from Lawrence whitelist & thread APIs.
type ResolvedIdentity struct {
	VaultKey              string         `json:"vault_key"`
	Kind                  string         `json:"kind"` // "owner" | "contact" | "thread" | "host"
	OwnerName             string         `json:"owner_name,omitempty"`
	DisplayName           string         `json:"display_name"`
	LegacyContactVaultKey string         `json:"legacy_contact_vault_key,omitempty"`
	Binding               SessionBinding `json:"binding"`
}

// VaultMeta is persisted to ~/.lanoffice/owners/<vault_key>/vault.json.
type VaultMeta struct {
	VaultKey       string         `json:"vault_key"`
	Kind           string         `json:"kind"`
	OwnerName      string         `json:"owner_name,omitempty"`
	DisplayName    string         `json:"display_name"`
	AccessToken    string         `json:"access_token"`
	LinkedContacts []int          `json:"linked_contacts,omitempty"`
	ActiveBinding  SessionBinding `json:"active_binding"`
	Apps           []string       `json:"apps"`
	CreatedAtMs    int64          `json:"created_at_ms"`
	UpdatedAtMs    int64          `json:"updated_at_ms"`
}

// CalendarEvent represents a personal schedule item in the built-in Calendar app.
type CalendarEvent struct {
	ID              string `json:"id"`
	Title           string `json:"title"`
	StartAt         string `json:"start_at"` // RFC3339 / ISO-8601 timestamp
	EndAt           string `json:"end_at"`   // RFC3339 / ISO-8601 timestamp
	AllDay          bool   `json:"all_day"`
	Category        string `json:"category"` // "meeting" | "deadline" | "hearing" | "focus" | "personal"
	Color           string `json:"color,omitempty"`
	Location        string `json:"location,omitempty"`
	Description     string `json:"description,omitempty"`
	ReminderMinutes int    `json:"reminder_minutes,omitempty"`
	Status          string `json:"status"` // "scheduled" | "completed" | "cancelled"
	Source          string `json:"source"` // "manual" | "lawrence"
	CreatedAtMs     int64  `json:"created_at_ms"`
	UpdatedAtMs     int64  `json:"updated_at_ms"`
}

// CalendarConflict pairs two active timed events whose intervals overlap.
type CalendarConflict struct {
	EventA         *CalendarEvent `json:"event_a"`
	EventB         *CalendarEvent `json:"event_b"`
	OverlapStartAt string         `json:"overlap_start_at"`
	OverlapEndAt   string         `json:"overlap_end_at"`
	OverlapMinutes int            `json:"overlap_minutes"`
}

// Subscription represents a user-defined prompt/domain/URL monitoring rule in the Subscriptions app.
type Subscription struct {
	ID                 string   `json:"id"`
	Title              string   `json:"title"`
	Icon               string   `json:"icon"` // emoji or short icon token
	Color              string   `json:"color,omitempty"`
	Prompt             string   `json:"prompt"`
	Sources            []string `json:"sources,omitempty"`
	Frequency          string   `json:"frequency"` // "daily" | "weekdays" | "weekly" | "every_6h" | "every_12h" | "cron"
	TimeOfDay          string   `json:"time_of_day,omitempty"` // "HH:MM", e.g. "08:30"
	Weekday            int      `json:"weekday,omitempty"`     // 0=Sun..6=Sat (for weekly)
	CronExpr           string   `json:"cron_expr"`
	Timezone           string   `json:"timezone"`
	HumanSchedule      string   `json:"human_schedule"`
	LawrenceScheduleID string   `json:"lawrence_schedule_id,omitempty"`
	Status             string   `json:"status"` // "provisioning" | "active" | "paused"
	ArticleCount       int      `json:"article_count"`
	UnreadCount        int      `json:"unread_count"`
	LastRunAtMs        int64    `json:"last_run_at_ms,omitempty"`
	CreatedAtMs        int64    `json:"created_at_ms"`
	UpdatedAtMs        int64    `json:"updated_at_ms"`
}

// EvidenceSource represents a verified reference link or citation collected by Lawrence for a feed article.
type EvidenceSource struct {
	Title   string `json:"title"`
	URL     string `json:"url,omitempty"`
	Snippet string `json:"snippet,omitempty"`
	Domain  string `json:"domain,omitempty"`
}

// FeedArticle is an RSS-style synthesized intelligence digest published by Lawrence under a Subscription.
type FeedArticle struct {
	ID                string           `json:"id"`
	SubscriptionID    string           `json:"subscription_id"`
	SubscriptionTitle string           `json:"subscription_title"`
	SubscriptionIcon  string           `json:"subscription_icon"`
	SubscriptionColor string           `json:"subscription_color,omitempty"`
	Title             string           `json:"title"`
	Summary           string           `json:"summary"`
	ContentMarkdown   string           `json:"content_markdown"`
	KeyTakeaways      []string         `json:"key_takeaways,omitempty"`
	Sources           []EvidenceSource `json:"sources,omitempty"`
	Read              bool             `json:"read"`
	Starred           bool             `json:"starred"`
	PublishedAtMs     int64            `json:"published_at_ms"`
}

// DispatchRecord tracks an outbound request sent from an Artifacts App UI into a Lawrence session.
type DispatchRecord struct {
	ID           string `json:"id"`
	AppID        string `json:"app_id"` // "calendar" | "subscriptions"
	Action       string `json:"action"` // "calendar_sync" | "subscription_create" | "subscription_run" | "subscription_toggle"
	TargetID     string `json:"target_id,omitempty"`
	Title        string `json:"title"`
	Prompt       string `json:"prompt"`
	SessionID    string `json:"session_id,omitempty"`
	ThreadID     string `json:"thread_id,omitempty"`
	Status       string `json:"status"` // "queued" | "running" | "done" | "error"
	Reply        string `json:"reply,omitempty"`
	Error        string `json:"error,omitempty"`
	CreatedAtMs  int64  `json:"created_at_ms"`
	FinishedAtMs int64  `json:"finished_at_ms,omitempty"`
}
