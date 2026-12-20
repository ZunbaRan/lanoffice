// LanOffice LAN Real-Time Collaboration Overlay for Strict Office Editors (Docs / PDF / Slides / Sheets)
(function () {
  'use strict';
  if (window.__LANOFFICE_COLLAB_MOUNTED__) return;
  window.__LANOFFICE_COLLAB_MOUNTED__ = true;

  const params = new URLSearchParams(location.search);
  const fileId = params.get('doc') || '';
  const appKind = window.__LANOFFICE_APP__ || 'docs';

  function getUserName() {
    let name = params.get('user') || localStorage.getItem('lanoffice_user_name') || '';
    if (!name) {
      const hostTag = location.hostname === '127.0.0.1' || location.hostname === 'localhost' ? '本机作者' : '局域网成员';
      name = hostTag + '-' + Math.random().toString(36).slice(2, 5).toUpperCase();
      localStorage.setItem('lanoffice_user_name', name);
    }
    return name;
  }

  window.__LANOFFICE_USER__ = getUserName;

  function buildWSUrl(roomId) {
    const proto = location.protocol === 'https:' ? 'wss:' : 'ws:';
    const u = encodeURIComponent(getUserName());
    return `${proto}//${location.host}/rooms/${encodeURIComponent(roomId)}/ws?name=${u}&role=editor`;
  }

  function injectBar(fileMeta) {
    if (document.getElementById('__lanoffice_bar__')) return;
    const style = document.createElement('style');
    style.textContent = `
      #__lanoffice_bar__ {
        position: fixed; right: 16px; bottom: 34px; z-index: 99999;
        display: flex; align-items: center; gap: 8px;
        background: rgba(255, 255, 255, 0.94); color: #1A1C21;
        border: 1px solid rgba(26, 28, 33, 0.12); border-radius: 999px;
        padding: 6px 10px 6px 12px; font: 500 12.5px/1.2 -apple-system, BlinkMacSystemFont, "PingFang SC", sans-serif;
        box-shadow: 0 8px 28px rgba(15, 23, 42, 0.14); backdrop-filter: blur(12px);
      }
      #__lanoffice_bar__ button, #__lanoffice_bar__ a {
        border: 0; background: #F1F4F9; color: #1A1C21; border-radius: 999px;
        padding: 5px 10px; font-size: 12px; font-weight: 500; cursor: pointer;
        text-decoration: none; display: inline-flex; align-items: center; gap: 4px;
      }
      #__lanoffice_bar__ button:hover, #__lanoffice_bar__ a:hover { background: #E3E9F4; }
      #__lanoffice_bar__ .lo-primary { background: #3E63DD; color: #fff; }
      #__lanoffice_bar__ .lo-primary:hover { background: #3354C4; }
      #__lanoffice_bar__ .lo-dot { width: 8px; height: 8px; border-radius: 50%; background: #299764; display: inline-block; }
      #__lanoffice_toast__ {
        position: fixed; top: 54px; left: 50%; transform: translateX(-50%); z-index: 100000;
        background: #1E2430; color: #fff; padding: 10px 16px; border-radius: 12px;
        font: 500 13px/1.4 -apple-system, "PingFang SC", sans-serif;
        box-shadow: 0 12px 32px rgba(0,0,0,0.25); display: none; align-items: center; gap: 12px;
      }
      #__lanoffice_toast__ button {
        border: 0; background: #3E63DD; color: #fff; border-radius: 8px; padding: 4px 10px; cursor: pointer; font-size: 12px;
      }
      #__lanoffice_comments__ {
        position: fixed; right: 16px; bottom: 84px; width: 320px; max-height: 420px; z-index: 99999;
        background: #fff; border: 1px solid rgba(26,28,33,0.12); border-radius: 16px;
        box-shadow: 0 16px 40px rgba(15,23,42,0.18); display: none; flex-direction: column; overflow: hidden;
        font: 400 13px/1.45 -apple-system, "PingFang SC", sans-serif;
      }
      #__lanoffice_comments__ .hdr { padding: 11px 14px; font-weight: 600; border-bottom: 1px solid #EEF1F6; display: flex; justify-content: space-between; align-items: center; }
      #__lanoffice_comments__ .list { padding: 10px 14px; overflow-y: auto; flex: 1; display: flex; flex-direction: column; gap: 8px; max-height: 260px; }
      #__lanoffice_comments__ .item { background: #F6F8FC; border-radius: 10px; padding: 8px 10px; }
      #__lanoffice_comments__ .meta { font-size: 11px; color: #64748B; margin-bottom: 3px; }
      #__lanoffice_comments__ .composer { display: flex; gap: 6px; padding: 10px; border-top: 1px solid #EEF1F6; }
      #__lanoffice_comments__ input { flex: 1; border: 1px solid #D5DCE6; border-radius: 8px; padding: 6px 9px; font-size: 12.5px; }
    `;
    document.head.appendChild(style);

    const bar = document.createElement('div');
    bar.id = '__lanoffice_bar__';
    bar.innerHTML = `
      <span class="lo-dot" title="局域网协作已连接"></span>
      <span id="__lo_title__" style="max-width:160px;overflow:hidden;text-overflow:ellipsis;white-space:nowrap;">${(fileMeta && fileMeta.name) || 'LanOffice'}</span>
      <button id="__lo_name_btn__" title="修改我在局域网中的昵称">${getUserName()}</button>
      <button id="__lo_cmt_btn__">局域网批注</button>
      <button id="__lo_share_btn__" class="lo-primary">复制局域网链接</button>
      <a href="/" title="返回 LanOffice 工作台">工作台</a>
    `;
    document.body.appendChild(bar);

    const toast = document.createElement('div');
    toast.id = '__lanoffice_toast__';
    document.body.appendChild(toast);

    const panel = document.createElement('div');
    panel.id = '__lanoffice_comments__';
    panel.innerHTML = `
      <div class="hdr"><span>局域网实时批注</span><button id="__lo_cmt_close__" style="border:0;background:transparent;cursor:pointer;font-size:15px;">✕</button></div>
      <div class="list" id="__lo_cmt_list__"></div>
      <div class="composer">
        <input id="__lo_cmt_input__" placeholder="输入批注，所有局域网成员实时可见…" />
        <button id="__lo_cmt_send__" style="border:0;background:#3E63DD;color:#fff;border-radius:8px;padding:6px 12px;cursor:pointer;font-size:12px;">发送</button>
      </div>
    `;
    document.body.appendChild(panel);

    window.__LANOFFICE_TOAST__ = function (msg, showReload) {
      toast.innerHTML = `<span>${msg}</span>` + (showReload ? `<button id="__lo_reload_btn__">刷新最新版</button>` : '');
      toast.style.display = 'flex';
      if (showReload) {
        const rb = document.getElementById('__lo_reload_btn__');
        if (rb) rb.onclick = () => location.reload();
      } else {
        clearTimeout(toast._t);
        toast._t = setTimeout(() => { toast.style.display = 'none'; }, 3200);
      }
    };

    document.getElementById('__lo_name_btn__').onclick = () => {
      const next = prompt('请输入你在局域网协作中显示的名字：', getUserName());
      if (next && next.trim()) {
        localStorage.setItem('lanoffice_user_name', next.trim());
        location.reload();
      }
    };

    function fallbackCopy(text) {
      const ta = document.createElement('textarea');
      ta.value = text;
      ta.style.position = 'fixed';
      ta.style.opacity = '0';
      document.body.appendChild(ta);
      ta.select();
      let ok = false;
      try { ok = document.execCommand('copy'); } catch (_) {}
      ta.remove();
      return ok;
    }

    document.getElementById('__lo_share_btn__').onclick = async () => {
      try {
        const st = await fetch('/api/v1/status').then(r => r.json());
        const base = st.lan_url || location.origin;
        const shareUrl = `${base}${location.pathname}${location.search}`;
        if (navigator.clipboard && navigator.clipboard.writeText) {
          await navigator.clipboard.writeText(shareUrl);
        } else if (!fallbackCopy(shareUrl)) {
          prompt('请复制局域网协作链接：', shareUrl);
        }
        window.__LANOFFICE_TOAST__('已复制局域网协作链接：' + shareUrl, false);
      } catch (_) {
        window.__LANOFFICE_TOAST__('局域网链接：' + location.href, false);
      }
    };

    async function loadComments() {
      if (!fileId) return;
      const res = await fetch(`/api/office/files/${encodeURIComponent(fileId)}/comments`).then(r => r.json()).catch(() => ({ comments: [] }));
      const list = document.getElementById('__lo_cmt_list__');
      const items = res.comments || [];
      list.innerHTML = items.length ? items.map(c => `
        <div class="item">
          <div class="meta">${c.author_kind === 'agent' ? '✦ ' : ''}${c.author} · ${new Date(c.created_at_ms).toLocaleTimeString()}</div>
          <div>${c.body.replace(/</g, '&lt;')}</div>
        </div>
      `).join('') : '<div style="color:#94A3B8;text-align:center;padding:18px 0;">暂无局域网批注</div>';
      list.scrollTop = list.scrollHeight;
    }
    window.__LANOFFICE_REFRESH_COMMENTS__ = loadComments;

    document.getElementById('__lo_cmt_btn__').onclick = () => {
      panel.style.display = panel.style.display === 'flex' ? 'none' : 'flex';
      if (panel.style.display === 'flex') loadComments();
    };
    document.getElementById('__lo_cmt_close__').onclick = () => { panel.style.display = 'none'; };
    document.getElementById('__lo_cmt_send__').onclick = async () => {
      const inp = document.getElementById('__lo_cmt_input__');
      const body = inp.value.trim();
      if (!body || !fileId) return;
      inp.value = '';
      await fetch(`/api/office/files/${encodeURIComponent(fileId)}/comments`, {
        method: 'POST',
        headers: { 'Content-Type': 'application/json' },
        body: JSON.stringify({ author: getUserName(), body }),
      });
      await loadComments();
    };
  }

  async function boot() {
    let fileMeta = null;
    if (fileId) {
      try {
        fileMeta = await fetch(`/api/office/files/${encodeURIComponent(fileId)}`).then(r => r.ok ? r.json() : null);
      } catch (_) {}
    }
    const ready = () => {
      injectBar(fileMeta);
      if (fileMeta && fileMeta.room_id && window.AgentLiteCollab && window.AgentLiteCollab.mountCollabOverlay) {
        window.AgentLiteCollab.mountCollabOverlay({
          wsUrl: buildWSUrl(fileMeta.room_id),
          surface: appKind,
          onEvent(ev) {
            if (!ev || !ev.kind) return;
            if (ev.kind === 'office_doc_updated' && ev.actor_name !== getUserName()) {
              window.__LANOFFICE_TOAST__ && window.__LANOFFICE_TOAST__(`${ev.actor_name || '同事'} 刚刚保存了第 v${ev.count || '?'} 版`, true);
            } else if (ev.kind === 'office_comment_added') {
              window.__LANOFFICE_REFRESH_COMMENTS__ && window.__LANOFFICE_REFRESH_COMMENTS__();
              if (ev.actor_name !== getUserName()) {
                window.__LANOFFICE_TOAST__ && window.__LANOFFICE_TOAST__(`${ev.actor_name} 添加了新批注`, false);
              }
            }
          },
        });
      }
    };
    if (document.readyState === 'loading') document.addEventListener('DOMContentLoaded', ready);
    else ready();
  }

  boot();
})();
