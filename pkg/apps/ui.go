package apps

import (
	_ "embed"
	"strings"
)

//go:embed app_ui.html
var appHTMLTemplate string

// RenderAppHTML returns the self-contained single-user Artifacts App HTML SPA
// (English default with instant EN | 中文 toggle, zero external CDN dependencies).
func RenderAppHTML(initialTab, accessToken string) string {
	tab := AppCalendar
	if strings.EqualFold(strings.TrimSpace(initialTab), AppSubscriptions) {
		tab = AppSubscriptions
	}
	replacer := strings.NewReplacer(
		"__INITIAL_TAB__", tab,
		"__ACCESS_TOKEN__", accessToken,
	)
	return replacer.Replace(appHTMLTemplate)
}
