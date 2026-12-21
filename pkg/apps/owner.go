package apps

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"regexp"
	"strings"
	"time"
	"unicode/utf8"
)

var (
	wsCollapseRe = regexp.MustCompile(`\s+`)
	safeSlugRe   = regexp.MustCompile(`^[a-zA-Z0-9._-]+$`)
)

// NormalizeOwnerName mirrors Lawrence's whitelist `normalizeOwnerName` contract:
// collapse whitespace runs to a single space, trim, keep case, 1..64 Unicode code points.
func NormalizeOwnerName(raw string) string {
	cleaned := strings.TrimSpace(wsCollapseRe.ReplaceAllString(raw, " "))
	if cleaned == "" {
		return ""
	}
	if utf8.RuneCountInString(cleaned) > 64 {
		return ""
	}
	return cleaned
}

// OwnerVaultKey builds a filesystem-safe, collision-free vault key for an owner name.
func OwnerVaultKey(normalizedOwner string) string {
	if safeSlugRe.MatchString(normalizedOwner) && len(normalizedOwner) <= 40 {
		return "owner-" + normalizedOwner
	}
	sum := sha256.Sum256([]byte(normalizedOwner))
	prefix := strings.Map(func(r rune) rune {
		if (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') {
			return r
		}
		return -1
	}, normalizedOwner)
	if len(prefix) > 16 {
		prefix = prefix[:16]
	}
	if prefix != "" {
		return fmt.Sprintf("owner-%s-%s", prefix, hex.EncodeToString(sum[:6]))
	}
	return "owner-" + hex.EncodeToString(sum[:8])
}

// OwnerResolver queries local Lawrence Gateway (:19000) and Lawrence Daemon (:19020)
// over loopback to map channel contacts and threads to their unified whitelist owner vault.
type OwnerResolver struct {
	GatewayURL  string
	DaemonURL   string
	OpenCodeURL string
	HTTPClient  *http.Client
}

func NewOwnerResolver(gatewayURL, daemonURL, opencodeURL string) *OwnerResolver {
	if strings.TrimSpace(gatewayURL) == "" {
		gatewayURL = strings.TrimSpace(os.Getenv("LAWRENCE_GATEWAY_URL"))
		if gatewayURL == "" {
			gatewayURL = "http://127.0.0.1:19000"
		}
	}
	if strings.TrimSpace(daemonURL) == "" {
		daemonURL = strings.TrimSpace(os.Getenv("LAWRENCE_API_URL"))
		if daemonURL == "" {
			daemonURL = "http://127.0.0.1:19020"
		}
	}
	if strings.TrimSpace(opencodeURL) == "" {
		opencodeURL = "http://127.0.0.1:4096"
	}
	return &OwnerResolver{
		GatewayURL:  strings.TrimRight(gatewayURL, "/"),
		DaemonURL:   strings.TrimRight(daemonURL, "/"),
		OpenCodeURL: strings.TrimRight(opencodeURL, "/"),
		HTTPClient:  &http.Client{Timeout: 1500 * time.Millisecond},
	}
}

type daemonThreadResp struct {
	ThreadID          string `json:"threadId"`
	Channel           string `json:"channel"`
	DisplayName       string `json:"displayName"`
	WorkspaceID       string `json:"workspaceId"`
	WorkspaceName     string `json:"workspaceName"`
	ChatwootContactID *int   `json:"chatwootContactId"`
	IsGroup           bool   `json:"isGroup"`
	SessionID         string `json:"sessionId"`
}

type gatewayContactResp struct {
	Success bool `json:"success"`
	Data    struct {
		ID               int               `json:"id"`
		Name             string            `json:"name"`
		ChannelName      string            `json:"channel_name"`
		IsGroup          bool              `json:"is_group"`
		Owner            string            `json:"owner"`
		CustomAttributes map[string]any    `json:"custom_attributes"`
	} `json:"data"`
}

// Resolve maps a CallerContext into a canonical ResolvedIdentity + active SessionBinding.
func (r *OwnerResolver) Resolve(ctx CallerContext) ResolvedIdentity {
	now := time.Now().UnixMilli()
	binding := SessionBinding{
		ThreadID:     strings.TrimSpace(ctx.ThreadID),
		ContactID:    ctx.ContactID,
		WorkspaceID:  strings.TrimSpace(ctx.WorkspaceID),
		WorkspaceDir: strings.TrimSpace(ctx.WorkspaceDir),
		SessionID:    strings.TrimSpace(ctx.SessionID),
		UpdatedAtMs:  now,
	}

	var isGroup bool
	var threadDisplayName string

	// 1. Enrich from Lawrence Daemon /api/threads/<threadId> when a channel thread is present.
	if binding.ThreadID != "" {
		if td, ok := r.fetchThread(binding.ThreadID); ok {
			isGroup = td.IsGroup
			threadDisplayName = strings.TrimSpace(td.DisplayName)
			if td.Channel != "" {
				binding.Channel = td.Channel
			}
			if binding.ContactID <= 0 && !td.IsGroup && td.ChatwootContactID != nil && *td.ChatwootContactID > 0 {
				binding.ContactID = *td.ChatwootContactID
			}
			if binding.SessionID == "" && strings.TrimSpace(td.SessionID) != "" {
				binding.SessionID = strings.TrimSpace(td.SessionID)
			}
			if binding.WorkspaceID == "" && strings.TrimSpace(td.WorkspaceID) != "" {
				binding.WorkspaceID = strings.TrimSpace(td.WorkspaceID)
			}
			if binding.WorkspaceName == "" && strings.TrimSpace(td.WorkspaceName) != "" {
				binding.WorkspaceName = strings.TrimSpace(td.WorkspaceName)
			}
		}
	}

	// 2. Resolve WorkspaceDir from Daemon /api/workspaces if only WorkspaceID is known.
	if binding.WorkspaceDir == "" && binding.WorkspaceID != "" {
		if dir, name := r.fetchWorkspacePath(binding.WorkspaceID); dir != "" {
			binding.WorkspaceDir = dir
			if binding.WorkspaceName == "" {
				binding.WorkspaceName = name
			}
		}
	}

	// 3. For Desktop/Web console runs (no ThreadID), discover latest OpenCode session for WorkspaceDir.
	if binding.SessionID == "" && binding.ThreadID == "" && binding.WorkspaceDir != "" {
		if sid := r.fetchLatestOpenCodeSession(binding.WorkspaceDir); sid != "" {
			binding.SessionID = sid
		}
	}

	// 4. Explicit vault key override (used by scheduled background runs to target the exact vault).
	if ev := strings.TrimSpace(ctx.ExplicitVault); ev != "" {
		return ResolvedIdentity{
			VaultKey:    ev,
			Kind:        "explicit",
			DisplayName: ev,
			Binding:     binding,
		}
	}

	// 5. Explicit --owner override (useful for host CLI inspection or testing).
	if eo := NormalizeOwnerName(ctx.ExplicitOwner); eo != "" {
		return ResolvedIdentity{
			VaultKey:    OwnerVaultKey(eo),
			Kind:        "owner",
			OwnerName:   eo,
			DisplayName: eo,
			Binding:     binding,
		}
	}

	// 6. Individual channel contact -> check Lawrence whitelist `owner` (`lawrence_owner`).
	if binding.ContactID > 0 && !isGroup {
		ownerLabel, contactName, contactIsGroup := r.fetchContactOwner(binding.ContactID)
		if !contactIsGroup {
			if norm := NormalizeOwnerName(ownerLabel); norm != "" {
				return ResolvedIdentity{
					VaultKey:              OwnerVaultKey(norm),
					Kind:                  "owner",
					OwnerName:             norm,
					DisplayName:           norm,
					LegacyContactVaultKey: fmt.Sprintf("contact-%d", binding.ContactID),
					Binding:               binding,
				}
			}
			disp := strings.TrimSpace(contactName)
			if disp == "" {
				disp = threadDisplayName
			}
			if disp == "" {
				disp = fmt.Sprintf("Contact #%d", binding.ContactID)
			}
			return ResolvedIdentity{
				VaultKey:    fmt.Sprintf("contact-%d", binding.ContactID),
				Kind:        "contact",
				DisplayName: disp,
				Binding:     binding,
			}
		}
		isGroup = true
	}

	// 7. Group thread (Lawrence explicitly excludes group contacts from personal owner labels).
	if isGroup && binding.ThreadID != "" {
		disp := threadDisplayName
		if disp == "" {
			disp = binding.ThreadID
		}
		return ResolvedIdentity{
			VaultKey:    "thread-" + sanitizeKey(binding.ThreadID),
			Kind:        "thread",
			DisplayName: disp,
			Binding:     binding,
		}
	}

	// 8. Host Desktop / CLI default operator vault.
	return ResolvedIdentity{
		VaultKey:    "host-default",
		Kind:        "host",
		DisplayName: "Personal Vault",
		Binding:     binding,
	}
}

func (r *OwnerResolver) fetchThread(threadID string) (*daemonThreadResp, bool) {
	if r == nil || r.DaemonURL == "" {
		return nil, false
	}
	u := fmt.Sprintf("%s/api/threads/%s", r.DaemonURL, url.PathEscape(threadID))
	resp, err := r.HTTPClient.Get(u)
	if err != nil {
		return nil, false
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, false
	}
	var out daemonThreadResp
	if err := json.NewDecoder(resp.Body).Decode(&out); err != nil {
		return nil, false
	}
	return &out, out.ThreadID != ""
}

func (r *OwnerResolver) fetchContactOwner(contactID int) (owner string, name string, isGroup bool) {
	if r == nil || r.GatewayURL == "" || contactID <= 0 {
		return "", "", false
	}
	u := fmt.Sprintf("%s/api/whitelist/contacts/%d", r.GatewayURL, contactID)
	resp, err := r.HTTPClient.Get(u)
	if err != nil {
		return "", "", false
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return "", "", false
	}
	var out gatewayContactResp
	if err := json.NewDecoder(resp.Body).Decode(&out); err != nil || !out.Success {
		return "", "", false
	}
	owner = strings.TrimSpace(out.Data.Owner)
	if owner == "" && out.Data.CustomAttributes != nil {
		if raw, ok := out.Data.CustomAttributes["lawrence_owner"].(string); ok {
			owner = strings.TrimSpace(raw)
		}
	}
	return owner, strings.TrimSpace(out.Data.Name), out.Data.IsGroup
}

func (r *OwnerResolver) fetchWorkspacePath(workspaceID string) (dir string, name string) {
	if r == nil || r.DaemonURL == "" || workspaceID == "" {
		return "", ""
	}
	resp, err := r.HTTPClient.Get(r.DaemonURL + "/api/workspaces")
	if err != nil {
		return "", ""
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return "", ""
	}
	var out struct {
		Workspaces []struct {
			ID            string `json:"id"`
			Name          string `json:"name"`
			WorkspacePath string `json:"workspacePath"`
		} `json:"workspaces"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&out); err != nil {
		return "", ""
	}
	for _, ws := range out.Workspaces {
		if ws.ID == workspaceID {
			return strings.TrimSpace(ws.WorkspacePath), strings.TrimSpace(ws.Name)
		}
	}
	return "", ""
}

func (r *OwnerResolver) fetchLatestOpenCodeSession(directory string) string {
	if r == nil || r.DaemonURL == "" || directory == "" {
		return ""
	}
	u := fmt.Sprintf("%s/api/opencode/session?directory=%s", r.DaemonURL, url.QueryEscape(directory))
	resp, err := r.HTTPClient.Get(u)
	if err != nil {
		return ""
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return ""
	}
	var list []struct {
		ID       string `json:"id"`
		ParentID string `json:"parentID"`
		Time     struct {
			Updated int64 `json:"updated"`
			Created int64 `json:"created"`
		} `json:"time"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&list); err != nil || len(list) == 0 {
		return ""
	}
	bestID := ""
	var bestTime int64 = -1
	for _, s := range list {
		if s.ID == "" || s.ParentID != "" {
			continue
		}
		ts := s.Time.Updated
		if ts == 0 {
			ts = s.Time.Created
		}
		if ts >= bestTime {
			bestTime = ts
			bestID = s.ID
		}
	}
	if bestID == "" {
		bestID = list[0].ID
	}
	return bestID
}

func sanitizeKey(s string) string {
	var b strings.Builder
	for _, r := range s {
		if (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') || r == '-' || r == '_' {
			b.WriteRune(r)
		} else {
			b.WriteByte('_')
		}
	}
	return b.String()
}
