package apps

import (
	"encoding/json"
	"fmt"
	"strings"
)

// InjectRuntimeScript injects `<script src="/app/<token>/<appID>/runtime.js"></script>` into an App Skill's HTML.
func InjectRuntimeScript(htmlContent, token, appID string) string {
	tag := fmt.Sprintf(`<script src="/app/%s/%s/runtime.js"></script>`, token, appID)
	lower := strings.ToLower(htmlContent)
	if idx := strings.Index(lower, "<head>"); idx >= 0 {
		pos := idx + len("<head>")
		return htmlContent[:pos] + "\n" + tag + htmlContent[pos:]
	}
	if idx := strings.Index(lower, "<head "); idx >= 0 {
		if end := strings.Index(htmlContent[idx:], ">"); end >= 0 {
			pos := idx + end + 1
			return htmlContent[:pos] + "\n" + tag + htmlContent[pos:]
		}
	}
	return tag + "\n" + htmlContent
}

// BuildRuntimeJS generates the dynamic browser SDK (`window.appRuntime` + Claude-compatible `window.storage`)
// scoped strictly to `(vault, appManifest)`.
func BuildRuntimeJS(meta VaultMeta, manifest AppManifest, dispatches []DispatchRecord, httpsLANBase ...string) string {
	httpsBase := ""
	if len(httpsLANBase) > 0 {
		httpsBase = strings.TrimRight(strings.TrimSpace(httpsLANBase[0]), "/")
	}
	boot := map[string]any{
		"token":        meta.AccessToken,
		"appId":        manifest.ID,
		"skillId":      manifest.SkillID,
		"manifest":     manifest,
		"httpsLanBase": httpsBase,
		"owner": map[string]any{
			"vault_key":        meta.VaultKey,
			"kind":             meta.Kind,
			"owner_name":       meta.OwnerName,
			"display_name":     meta.DisplayName,
			"bound_channel":    meta.ActiveBinding.Channel,
			"bound_thread_id":  meta.ActiveBinding.ThreadID,
			"bound_session_id": meta.ActiveBinding.SessionID,
		},
		"dispatches": dispatches,
	}
	bootBytes, _ := json.Marshal(boot)
	return fmt.Sprintf("window.__APP_BOOT__ = %s;\n%s", string(bootBytes), runtimeJSBody)
}

const runtimeJSBody = `
(() => {
  const boot = window.__APP_BOOT__ || {};
  const API = "/app/" + boot.token + "/" + boot.appId + "/api";
  const params = new URLSearchParams(window.location.search);
  const instanceId = params.get("id") || params.get("instance") || "";

  let currentLang = params.get("lang") || localStorage.getItem("artifacts_app_lang") || "en";
  if (currentLang !== "zh") currentLang = "en";
  document.documentElement.lang = currentLang;

  const langListeners = new Set();
  const eventListeners = new Set();
  let dispatches = Array.isArray(boot.dispatches) ? boot.dispatches : [];

  async function reqJSON(path, opts = {}) {
    const res = await fetch(API + path, {
      headers: { "Content-Type": "application/json" },
      ...opts
    });
    const data = await res.json().catch(() => ({}));
    if (!res.ok) throw new Error(data.error || ("HTTP " + res.status));
    return data;
  }

  const storage = {
    async get(key, fallback = null) {
      const res = await reqJSON("/storage/" + encodeURIComponent(key));
      return res.exists ? res.value : fallback;
    },
    async set(key, value) {
      await reqJSON("/storage/" + encodeURIComponent(key), {
        method: "PUT",
        body: JSON.stringify(value)
      });
      return value;
    },
    async patch(key, partial) {
      const res = await reqJSON("/storage/" + encodeURIComponent(key), {
        method: "PATCH",
        body: JSON.stringify(partial || {})
      });
      return res.value;
    },
    async delete(key) {
      await reqJSON("/storage/" + encodeURIComponent(key), { method: "DELETE" });
      return true;
    },
    async list(prefix = "") {
      const q = prefix ? ("?prefix=" + encodeURIComponent(prefix)) : "";
      const res = await reqJSON("/keys" + q);
      return res.keys || [];
    },
    async listCollection(col) {
      const res = await reqJSON("/collection/" + encodeURIComponent(col));
      return res.items || [];
    },
    async upsertItem(col, item, opts = {}) {
      const q = opts.prepend ? "?prepend=1" : "";
      const res = await reqJSON("/collection/" + encodeURIComponent(col) + q, {
        method: "POST",
        body: JSON.stringify(item || {})
      });
      return res.item;
    },
    async patchItem(col, id, patch) {
      const res = await reqJSON("/collection/" + encodeURIComponent(col) + "/" + encodeURIComponent(id), {
        method: "PATCH",
        body: JSON.stringify(patch || {})
      });
      return res.item;
    },
    async removeItem(col, id) {
      await reqJSON("/collection/" + encodeURIComponent(col) + "/" + encodeURIComponent(id), {
        method: "DELETE"
      });
      return true;
    }
  };

  // Expose Claude Artifacts compatible window.storage facade as well
  window.storage = {
    async get(key) {
      const val = await storage.get(key, undefined);
      return val === undefined ? null : { key, value: typeof val === "string" ? val : JSON.stringify(val) };
    },
    async set(key, value) {
      let parsed = value;
      if (typeof value === "string") {
        try { parsed = JSON.parse(value); } catch (_) { parsed = value; }
      }
      await storage.set(key, parsed);
      return { key, value };
    },
    async delete(key) {
      await storage.delete(key);
      return { key, deleted: true };
    },
    async list(prefix = "") {
      const keys = await storage.list(prefix);
      return { keys };
    }
  };

  const runtime = {
    token: boot.token,
    appId: boot.appId,
    skillId: boot.skillId,
    instanceId,
    httpsLanBase: boot.httpsLanBase || "",
    getSecureAppUrl(extraQuery = "") {
      if (window.isSecureContext) return window.location.href;
      const base = boot.httpsLanBase || "";
      if (!base) return "";
      const path = window.location.pathname;
      const cur = new URLSearchParams(window.location.search);
      if (extraQuery) {
        const add = new URLSearchParams(extraQuery);
        add.forEach((v, k) => cur.set(k, v));
      }
      const qs = cur.toString();
      return base + path + (qs ? ("?" + qs) : "");
    },
    manifest: boot.manifest || {},
    owner: boot.owner || {},
    storage,
    getLang() { return currentLang; },
    setLang(lang) {
      currentLang = lang === "zh" ? "zh" : "en";
      localStorage.setItem("artifacts_app_lang", currentLang);
      document.documentElement.lang = currentLang;
      langListeners.forEach(fn => { try { fn(currentLang); } catch (_) {} });
    },
    onLangChange(fn) {
      langListeners.add(fn);
      return () => langListeners.delete(fn);
    },
    getDispatches() { return dispatches.slice(); },
    async sendToLawrence({ action, title, prompt, payload, targetId, instanceId: inst } = {}) {
      const res = await reqJSON("/dispatch", {
        method: "POST",
        body: JSON.stringify({
          action: action || "submit",
          title: title || "",
          prompt: prompt || "",
          payload: payload !== undefined ? payload : null,
          target_id: targetId || "",
          instance_id: inst || instanceId || ""
        })
      });
      if (res.dispatch) {
        const idx = dispatches.findIndex(d => d.id === res.dispatch.id);
        if (idx >= 0) dispatches[idx] = res.dispatch;
        else dispatches.unshift(res.dispatch);
        eventListeners.forEach(fn => { try { fn({ type: "dispatch_updated", dispatch: res.dispatch }); } catch (_) {} });
      }
      return res.dispatch;
    },
    onEvent(fn) {
      eventListeners.add(fn);
      return () => eventListeners.delete(fn);
    }
  };

  // Connect live SSE stream automatically
  try {
    const es = new EventSource(API + "/events");
    es.onmessage = (e) => {
      try {
        const msg = JSON.parse(e.data);
        if (msg.type === "dispatch_updated" && msg.dispatch) {
          const idx = dispatches.findIndex(d => d.id === msg.dispatch.id);
          if (idx >= 0) dispatches[idx] = msg.dispatch;
          else dispatches.unshift(msg.dispatch);
        }
        eventListeners.forEach(fn => { try { fn(msg); } catch (_) {} });
      } catch (_) {}
    };
  } catch (_) {}

  window.appRuntime = runtime;
})();
`
