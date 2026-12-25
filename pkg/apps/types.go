package apps

import "encoding/json"

// AppManifest describes an independent App Skill's web frontend registered on the Base runtime.
// The Base runtime itself holds zero domain/business schemas; each App Skill owns its own UI and storage keys.
type AppManifest struct {
	ID            string `json:"id"`             // URL slug & storage namespace, e.g. "calendar", "subscriptions", "form"
	SkillID       string `json:"skill_id"`       // Independent Skill ID, e.g. "app-calendar", "app-subscriptions", "app-form"
	TitleEN       string `json:"title_en"`       // Display title in English
	TitleZH       string `json:"title_zh"`       // Display title in Chinese
	DescriptionEN string `json:"description_en"` // Short summary in English
	DescriptionZH string `json:"description_zh"` // Short summary in Chinese
	Icon          string `json:"icon"`           // Emoji or short icon glyph
	Accent        string `json:"accent"`         // Brand hex color
	SourceDir     string `json:"source_dir,omitempty"`
	UIFile        string `json:"ui_file,omitempty"`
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
	CreatedAtMs    int64          `json:"created_at_ms"`
	UpdatedAtMs    int64          `json:"updated_at_ms"`
}

// DispatchRequest is sent by any App's browser UI via `window.appRuntime.sendToLawrence(...)`
// (or via CLI) to wake the bound Lawrence session with targeted Skill instructions.
type DispatchRequest struct {
	InstanceID        string          `json:"instance_id,omitempty"`
	Action            string          `json:"action"`
	TargetID          string          `json:"target_id,omitempty"`
	Title             string          `json:"title"`
	Prompt            string          `json:"prompt"`
	Payload           json.RawMessage `json:"payload,omitempty"`
	SkipChannelNotify bool            `json:"skip_channel_notify,omitempty"`
}

// DispatchRecord tracks an outbound request sent from an App UI into a Lawrence session.
type DispatchRecord struct {
	ID           string `json:"id"`
	AppID        string `json:"app_id"`
	SkillID      string `json:"skill_id"`
	InstanceID   string `json:"instance_id,omitempty"`
	Action       string `json:"action"`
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
