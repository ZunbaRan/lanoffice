// LanOffice LAN Real-Time Collaboration Overlay + Unified Agent & Comments Drawer
// Cleanly hides native Genspark AI chrome and connects directly to the user's Agent (OpenCode / Lawrence).
(function () {
  'use strict';
  if (window.__LANOFFICE_COLLAB_MOUNTED__) return;
  window.__LANOFFICE_COLLAB_MOUNTED__ = true;

  // Immediately inject CSS to hide native Genspark sidebar & ribbon AI buttons before first paint
  const earlyHide = document.createElement('style');
  earlyHide.id = '__lanoffice_hide_genspark__';
  earlyHide.textContent = `
    .ai-dock, aside.ai-panel, .ai-panel-resizer,
    .ribbon-group:has(.ai-entry), .rb-big.ai-entry,
    .ribbon-group:has([data-tip*="Genspark"]), button[aria-label*="Genspark"] {
      display: none !important;
    }
  `;
  (document.head || document.documentElement).appendChild(earlyHide);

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

  function escHtml(s) {
    return String(s || '').replace(/&/g, '&amp;').replace(/</g, '&lt;').replace(/>/g, '&gt;');
  }

  function buildWSUrl(roomId) {
    const proto = location.protocol === 'https:' ? 'wss:' : 'ws:';
    const u = encodeURIComponent(getUserName());
    return `${proto}//${location.host}/rooms/${encodeURIComponent(roomId)}/ws?name=${u}&role=editor`;
  }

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

  let latestSelection = '';
  document.addEventListener('selectionchange', () => {
    try {
      const sel = window.getSelection();
      if (!sel || sel.isCollapsed) return;
      const anchorNode = sel.anchorNode;
      if (anchorNode && anchorNode.parentElement && anchorNode.parentElement.closest('#__lanoffice_drawer__, #__lanoffice_bar__')) {
        return;
      }
      const txt = sel.toString().trim();
      if (txt.length >= 2) {
        latestSelection = txt.slice(0, 1200);
        if (window.__LANOFFICE_SYNC_SEL_HINT__) window.__LANOFFICE_SYNC_SEL_HINT__();
      }
    } catch (_) {}
  });

  function injectUI(fileMeta, agentStatus) {
    if (document.getElementById('__lanoffice_bar__')) return;
    const agentName = (agentStatus && agentStatus.agent_name) || 'Lawrence';

    const style = document.createElement('style');
    style.textContent = `
      #__lanoffice_bar__ {
        position: fixed; right: 16px; bottom: 34px; z-index: 99990;
        display: flex; align-items: center; gap: 7px;
        background: rgba(255, 255, 255, 0.95); color: #1A1C21;
        border: 1px solid rgba(26, 28, 33, 0.12); border-radius: 999px;
        padding: 6px 10px 6px 12px; font: 500 12.5px/1.2 -apple-system, BlinkMacSystemFont, "PingFang SC", sans-serif;
        box-shadow: 0 8px 28px rgba(15, 23, 42, 0.14); backdrop-filter: blur(12px);
      }
      #__lanoffice_bar__ button, #__lanoffice_bar__ a {
        border: 0; background: #F1F4F9; color: #1A1C21; border-radius: 999px;
        padding: 5px 11px; font-size: 12px; font-weight: 500; cursor: pointer;
        text-decoration: none; display: inline-flex; align-items: center; gap: 4px;
      }
      #__lanoffice_bar__ button:hover, #__lanoffice_bar__ a:hover { background: #E3E9F4; }
      #__lanoffice_bar__ .lo-agent { background: #6D5A9E; color: #fff; }
      #__lanoffice_bar__ .lo-agent:hover { background: #5B4989; }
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

      #__lanoffice_drawer__ {
        position: fixed; top: 44px; right: 14px; bottom: 82px; width: 390px; z-index: 99995;
        background: #FFFFFF; color: #181B22;
        border: 1px solid rgba(24, 27, 34, 0.13); border-radius: 18px;
        box-shadow: 0 18px 48px rgba(15, 23, 42, 0.18);
        display: none; flex-direction: column; overflow: hidden;
        font: 400 13px/1.5 -apple-system, BlinkMacSystemFont, "PingFang SC", sans-serif;
      }
      #__lanoffice_drawer__ .d-hdr {
        padding: 12px 14px; border-bottom: 1px solid #EEF1F6;
        display: flex; align-items: center; justify-content: space-between; gap: 8px; background: #FAFBFD;
      }
      #__lanoffice_drawer__ .tabs { display: flex; gap: 6px; }
      #__lanoffice_drawer__ .tab-btn {
        border: 0; background: transparent; color: #5F6675; padding: 5px 11px; border-radius: 999px;
        font-size: 12.5px; font-weight: 600; cursor: pointer;
      }
      #__lanoffice_drawer__ .tab-btn.active { background: #F1EDFA; color: #5B4591; }
      #__lanoffice_drawer__ .tab-btn.active.cmt { background: #EBF1FF; color: #2B50C7; }
      #__lanoffice_drawer__ .close-x { border: 0; background: transparent; font-size: 16px; color: #64748B; cursor: pointer; padding: 2px 6px; }

      #__lanoffice_drawer__ .mode-bar {
        padding: 10px 14px; border-bottom: 1px solid #F0F2F7; background: #FCFDFE;
        display: flex; flex-direction: column; gap: 8px; font-size: 12px;
      }
      #__lanoffice_drawer__ .seg { display: flex; gap: 6px; }
      #__lanoffice_drawer__ .seg button {
        flex: 1; border: 1px solid #E2E7F0; background: #fff; color: #475569;
        border-radius: 10px; padding: 6px 8px; font-size: 12px; font-weight: 500; cursor: pointer;
      }
      #__lanoffice_drawer__ .seg button.active {
        border-color: #6D5A9E; background: #F4F0FC; color: #4E3B7B; font-weight: 600;
      }
      #__lanoffice_drawer__ .fork-row { display: none; gap: 6px; align-items: center; }
      #__lanoffice_drawer__ .fork-row select {
        flex: 1; border: 1px solid #D5DCE6; border-radius: 8px; padding: 5px 8px; font-size: 12px; background: #fff;
      }
      #__lanoffice_drawer__ .mini-btn {
        border: 1px solid #D5DCE6; background: #fff; color: #334155; border-radius: 8px; padding: 4px 8px; font-size: 11.5px; cursor: pointer;
      }

      #__lanoffice_drawer__ .feed {
        flex: 1; overflow-y: auto; padding: 12px 14px; display: flex; flex-direction: column; gap: 10px;
      }
      #__lanoffice_drawer__ .turn {
        border: 1px solid #E9EDF5; border-radius: 12px; padding: 10px 12px; background: #FAFBFD;
        display: flex; flex-direction: column; gap: 7px;
      }
      #__lanoffice_drawer__ .turn-meta { font-size: 11px; color: #64748B; display: flex; justify-content: space-between; }
      #__lanoffice_drawer__ .turn-q { font-weight: 600; color: #181B22; white-space: pre-wrap; }
      #__lanoffice_drawer__ .turn-sel {
        font-size: 11.5px; color: #475569; background: #EEF2F8; border-left: 3px solid #6D5A9E;
        padding: 5px 8px; border-radius: 6px; max-height: 68px; overflow: hidden;
      }
      #__lanoffice_drawer__ .turn-steps { font-size: 11.5px; color: #6D5A9E; display: flex; flex-direction: column; gap: 2px; }
      #__lanoffice_drawer__ .turn-a {
        background: #fff; border: 1px solid #EAEFF7; border-radius: 10px; padding: 9px 10px;
        color: #1E2430; white-space: pre-wrap; word-break: break-word; font-size: 12.5px;
      }
      #__lanoffice_drawer__ .turn-err { color: #B91C1C; background: #FEF2F2; border-radius: 8px; padding: 7px 9px; font-size: 12px; }
      #__lanoffice_drawer__ .turn-reload {
        border: 0; background: #299764; color: #fff; border-radius: 8px; padding: 6px 10px; font-size: 12px; font-weight: 600; cursor: pointer; align-self: flex-start;
      }
      #__lanoffice_drawer__ .approval-row { display: flex; gap: 8px; }
      #__lanoffice_drawer__ .approval-row button { border: 0; border-radius: 8px; padding: 5px 11px; font-size: 12px; cursor: pointer; font-weight: 600; }

      #__lanoffice_drawer__ .sel-chip {
        display: none; margin: 0 12px 6px; padding: 6px 10px; border-radius: 10px;
        background: #F4F0FC; border: 1px solid rgba(109, 90, 158, 0.25); color: #4E3B7B;
        font-size: 11.5px; align-items: center; justify-content: space-between; gap: 8px;
      }
      #__lanoffice_drawer__ .composer {
        padding: 10px 12px 12px; border-top: 1px solid #EEF1F6; display: flex; flex-direction: column; gap: 8px; background: #fff;
      }
      #__lanoffice_drawer__ textarea {
        width: 100%; min-height: 66px; max-height: 150px; resize: vertical;
        border: 1px solid #D5DCE6; border-radius: 11px; padding: 8px 10px; font: inherit; font-size: 12.5px;
        box-sizing: border-box;
      }
      #__lanoffice_drawer__ .c-foot { display: flex; align-items: center; justify-content: space-between; gap: 8px; }
      #__lanoffice_drawer__ .send-btn {
        border: 0; background: #6D5A9E; color: #fff; border-radius: 10px; padding: 7px 14px; font-size: 12.5px; font-weight: 600; cursor: pointer;
      }
      #__lanoffice_drawer__ .send-btn:disabled { opacity: 0.55; cursor: not-allowed; }
      #__lanoffice_drawer__ .cmt-item { background: #F6F8FC; border-radius: 10px; padding: 8px 10px; }
    `;
    document.head.appendChild(style);

    const bar = document.createElement('div');
    bar.id = '__lanoffice_bar__';
    bar.innerHTML = `
      <span class="lo-dot" title="局域网协作已连接"></span>
      <span id="__lo_title__" style="max-width:155px;overflow:hidden;text-overflow:ellipsis;white-space:nowrap;">${escHtml((fileMeta && fileMeta.name) || 'LanOffice')}</span>
      <button id="__lo_name_btn__" title="修改我在局域网中的昵称">${escHtml(getUserName())}</button>
      <button id="__lo_agent_btn__" class="lo-agent">✦ 呼叫 ${escHtml(agentName)}</button>
      <button id="__lo_cmt_btn__">局域网批注</button>
      <button id="__lo_share_btn__" class="lo-primary">复制局域网链接</button>
      <a href="/" title="返回 LanOffice 工作台">工作台</a>
    `;
    document.body.appendChild(bar);

    const toast = document.createElement('div');
    toast.id = '__lanoffice_toast__';
    document.body.appendChild(toast);

    const drawer = document.createElement('div');
    drawer.id = '__lanoffice_drawer__';
    drawer.innerHTML = `
      <div class="d-hdr">
        <div class="tabs">
          <button class="tab-btn active" id="__lo_tab_agent__">✦ ${escHtml(agentName)}</button>
          <button class="tab-btn cmt" id="__lo_tab_cmt__">💬 局域网批注</button>
        </div>
        <button class="close-x" id="__lo_drawer_close__">✕</button>
      </div>

      <div id="__lo_pane_agent__" style="display:flex;flex-direction:column;flex:1;min-height:0;">
        <div class="mode-bar">
          <div style="display:flex;justify-content:space-between;align-items:center;color:#5F6675;">
            <span id="__lo_agent_conn__">${agentStatus && agentStatus.enabled ? (agentStatus.reachable ? '● OpenCode 已直连' : '● OpenCode CLI 就绪') : '○ 未检测到 opencode CLI'}</span>
            <span id="__lo_sid_badge__" style="font-family:ui-monospace,monospace;font-size:11px;"></span>
          </div>
          <div class="seg">
            <button id="__lo_mode_doc__" class="active" title="在当前文档目录新建/续接轻量文档会话（快、省 Token）">仅当前文档（快）</button>
            <button id="__lo_mode_fork__" title="从当前案件目录的 OpenCode 会话分叉继承上下文（不触发外部渠道发送）">继承本案会话（Fork）</button>
          </div>
          <div class="fork-row" id="__lo_fork_row__">
            <select id="__lo_fork_sel__"><option value="">自动分叉当前目录最近案件会话</option></select>
            <button class="mini-btn" id="__lo_refork_btn__" title="从原案件会话重新分叉最新上下文">重同步</button>
          </div>
        </div>
        <div class="feed" id="__lo_agent_feed__"></div>
        <div class="sel-chip" id="__lo_sel_chip__">
          <span id="__lo_sel_text__" style="overflow:hidden;text-overflow:ellipsis;white-space:nowrap;"></span>
          <button id="__lo_sel_clear__" style="border:0;background:transparent;color:#5B4591;cursor:pointer;font-weight:700;">✕</button>
        </div>
        <div class="composer">
          <textarea id="__lo_agent_input__" placeholder="输入修改或审阅指令（例如：按买方立场修改第 1.2 条并保留红线修订）…"></textarea>
          <div class="c-foot">
            <button class="mini-btn" id="__lo_grab_sel__">引用当前划选原文</button>
            <button class="send-btn" id="__lo_agent_send__">发给 ${escHtml(agentName)} (⌘↵)</button>
          </div>
        </div>
      </div>

      <div id="__lo_pane_cmt__" style="display:none;flex-direction:column;flex:1;min-height:0;">
        <div class="feed" id="__lo_cmt_list__"></div>
        <div class="composer">
          <div style="display:flex;gap:6px;">
            <input id="__lo_cmt_input__" placeholder="输入批注，所有局域网成员实时可见…" style="flex:1;border:1px solid #D5DCE6;border-radius:9px;padding:7px 10px;font-size:12.5px;" />
            <button id="__lo_cmt_send__" style="border:0;background:#3E63DD;color:#fff;border-radius:9px;padding:7px 13px;cursor:pointer;font-size:12.5px;font-weight:600;">发送</button>
          </div>
        </div>
      </div>
    `;
    document.body.appendChild(drawer);

    let activeTab = 'agent';
    let sessionMode = 'doc'; // Default: "仅当前文档（快）"
    let pinnedSelection = '';
    let forceResetNext = false;
    let isHostViewer = !!(agentStatus && agentStatus.is_host);

    window.__LANOFFICE_TOAST__ = function (msg, showReload) {
      toast.innerHTML = `<span>${escHtml(msg)}</span>` + (showReload ? `<button id="__lo_reload_btn__">刷新最新版</button>` : '');
      toast.style.display = 'flex';
      if (showReload) {
        const rb = document.getElementById('__lo_reload_btn__');
        if (rb) rb.onclick = () => location.reload();
      } else {
        clearTimeout(toast._t);
        toast._t = setTimeout(() => { toast.style.display = 'none'; }, 3400);
      }
    };

    function syncSelChip() {
      const chip = document.getElementById('__lo_sel_chip__');
      const txt = pinnedSelection || latestSelection;
      if (txt) {
        document.getElementById('__lo_sel_text__').textContent = '已引用选区：' + txt.slice(0, 60) + (txt.length > 60 ? '…' : '');
        chip.style.display = 'flex';
      } else {
        chip.style.display = 'none';
      }
    }
    window.__LANOFFICE_SYNC_SEL_HINT__ = syncSelChip;

    document.getElementById('__lo_grab_sel__').onclick = () => {
      const live = (window.getSelection && window.getSelection().toString().trim()) || latestSelection;
      if (!live) {
        window.__LANOFFICE_TOAST__('请先在右侧文档正文里划选一段文字', false);
        return;
      }
      pinnedSelection = live.slice(0, 1200);
      syncSelChip();
    };
    document.getElementById('__lo_sel_clear__').onclick = () => {
      pinnedSelection = '';
      latestSelection = '';
      syncSelChip();
    };

    function switchTab(tab) {
      activeTab = tab;
      document.getElementById('__lo_tab_agent__').classList.toggle('active', tab === 'agent');
      document.getElementById('__lo_tab_cmt__').classList.toggle('active', tab === 'cmt');
      document.getElementById('__lo_pane_agent__').style.display = tab === 'agent' ? 'flex' : 'none';
      document.getElementById('__lo_pane_cmt__').style.display = tab === 'cmt' ? 'flex' : 'none';
      if (tab === 'agent') loadAgentHistory();
      else loadComments();
    }

    function openDrawer(tab) {
      drawer.style.display = 'flex';
      switchTab(tab);
      syncSelChip();
    }

    document.getElementById('__lo_agent_btn__').onclick = () => {
      if (drawer.style.display === 'flex' && activeTab === 'agent') drawer.style.display = 'none';
      else openDrawer('agent');
    };
    document.getElementById('__lo_cmt_btn__').onclick = () => {
      if (drawer.style.display === 'flex' && activeTab === 'cmt') drawer.style.display = 'none';
      else openDrawer('cmt');
    };
    document.getElementById('__lo_tab_agent__').onclick = () => switchTab('agent');
    document.getElementById('__lo_tab_cmt__').onclick = () => switchTab('cmt');
    document.getElementById('__lo_drawer_close__').onclick = () => { drawer.style.display = 'none'; };

    async function loadSessionsList() {
      if (!fileId) return;
      const sel = document.getElementById('__lo_fork_sel__');
      const res = await fetch(`/api/v1/agent/sessions?file_id=${encodeURIComponent(fileId)}`).then(r => r.json()).catch(() => ({ sessions: [] }));
      const items = res.sessions || [];
      sel.innerHTML = `<option value="">自动分叉当前目录最近案件会话（${items.length} 条可用）</option>` +
        items.map(s => `<option value="${escHtml(s.id)}">${escHtml((s.title || s.id).slice(0, 36))} (${escHtml(s.id.slice(0, 10))})</option>`).join('');
    }

    document.getElementById('__lo_mode_doc__').onclick = () => {
      sessionMode = 'doc';
      document.getElementById('__lo_mode_doc__').classList.add('active');
      document.getElementById('__lo_mode_fork__').classList.remove('active');
      document.getElementById('__lo_fork_row__').style.display = 'none';
    };
    document.getElementById('__lo_mode_fork__').onclick = () => {
      sessionMode = 'fork';
      document.getElementById('__lo_mode_fork__').classList.add('active');
      document.getElementById('__lo_mode_doc__').classList.remove('active');
      document.getElementById('__lo_fork_row__').style.display = 'flex';
      loadSessionsList();
    };
    document.getElementById('__lo_refork_btn__').onclick = () => {
      forceResetNext = true;
      window.__LANOFFICE_TOAST__('下次发送将从所选案件会话重新分叉最新上下文', false);
    };

    function renderTurns(turns) {
      const feed = document.getElementById('__lo_agent_feed__');
      if (!turns || !turns.length) {
        feed.innerHTML = `<div style="color:#64748B;text-align:center;padding:28px 12px;font-size:12.5px;">
          在文档里划选任意条款，或直接输入要求呼叫 <b>${escHtml(agentName)}</b>。<br/>
          <span style="font-size:11.5px;color:#94A3B8;">回复仅在此侧栏显示，绝不误发给外部群聊或客户。</span>
        </div>`;
        return;
      }
      const lastSid = [...turns].reverse().find(t => t.session_id)?.session_id || '';
      document.getElementById('__lo_sid_badge__').textContent = lastSid ? ('会话 ' + lastSid.slice(0, 12)) : '';

      feed.innerHTML = turns.map(t => {
        const modeTag = t.mode === 'fork' ? 'Fork 本案' : '独立文档';
        const statusTag = {
          running: '⏳ 执行中…',
          pending_approval: '⏸ 等待主办人放行',
          done: '✓ 已完成',
          error: '✕ 失败',
          rejected: '已拒绝',
        }[t.status] || t.status;
        const stepsHtml = (t.steps && t.steps.length)
          ? `<div class="turn-steps">${t.steps.map(st => `<div>• ${escHtml(st)}</div>`).join('')}</div>`
          : '';
        const approveHtml = (t.status === 'pending_approval' && isHostViewer)
          ? `<div class="approval-row">
              <button style="background:#299764;color:#fff;" onclick="window.__LO_APPROVE__('${escHtml(t.id)}', true)">批准执行</button>
              <button style="background:#EEF1F6;color:#334155;" onclick="window.__LO_APPROVE__('${escHtml(t.id)}', false)">拒绝</button>
            </div>`
          : '';
        return `
          <div class="turn" id="turn_${escHtml(t.id)}">
            <div class="turn-meta"><span>${escHtml(t.author)} · ${modeTag}</span><span>${statusTag}</span></div>
            ${t.selection ? `<div class="turn-sel">${escHtml(t.selection.slice(0, 220))}${t.selection.length > 220 ? '…' : ''}</div>` : ''}
            <div class="turn-q">${escHtml(t.prompt)}</div>
            ${stepsHtml}
            ${t.reply ? `<div class="turn-a">${escHtml(t.reply)}</div>` : ''}
            ${t.error ? `<div class="turn-err">${escHtml(t.error)}</div>` : ''}
            ${t.doc_updated ? `<button class="turn-reload" onclick="location.reload()">📄 原件已更新 · 点击加载最新版</button>` : ''}
            ${approveHtml}
          </div>
        `;
      }).join('');
      feed.scrollTop = feed.scrollHeight;
    }

    async function loadAgentHistory() {
      if (!fileId) return;
      const res = await fetch(`/api/v1/agent/history?file_id=${encodeURIComponent(fileId)}`).then(r => r.json()).catch(() => ({ turns: [] }));
      if (typeof res.is_host === 'boolean') isHostViewer = res.is_host;
      renderTurns(res.turns || []);
    }
    window.__LANOFFICE_REFRESH_AGENT__ = loadAgentHistory;

    function watchRunSSE(runId) {
      try {
        const es = new EventSource(`/api/v1/agent/runs/${encodeURIComponent(runId)}/stream`);
        es.onmessage = (ev) => {
          try {
            const msg = JSON.parse(ev.data);
            loadAgentHistory();
            if (msg.type === 'done' || msg.type === 'error') {
              es.close();
              if (msg.turn && msg.turn.doc_updated) {
                window.__LANOFFICE_TOAST__(`✦ ${agentName} 已修改原件，点击刷新查看最新版`, true);
              }
            }
          } catch (_) {}
        };
        es.onerror = () => { es.close(); setTimeout(loadAgentHistory, 1200); };
      } catch (_) {
        setTimeout(loadAgentHistory, 2000);
      }
    }

    window.__LO_APPROVE__ = async (runId, approve) => {
      const res = await fetch('/api/v1/agent/approve', {
        method: 'POST',
        headers: { 'Content-Type': 'application/json' },
        body: JSON.stringify({ run_id: runId, approve }),
      }).then(r => r.json()).catch(() => null);
      await loadAgentHistory();
      if (approve && res && res.id) watchRunSSE(res.id);
    };

    async function sendAgentPrompt() {
      const inp = document.getElementById('__lo_agent_input__');
      const btn = document.getElementById('__lo_agent_send__');
      const prompt = inp.value.trim();
      if (!prompt || !fileId) return;
      const selText = pinnedSelection || latestSelection || '';
      const parentSid = sessionMode === 'fork' ? (document.getElementById('__lo_fork_sel__').value || '') : '';
      const resetFlag = forceResetNext;
      forceResetNext = false;
      inp.value = '';
      pinnedSelection = '';
      latestSelection = '';
      syncSelChip();
      btn.disabled = true;
      try {
        const res = await fetch('/api/v1/agent/ask', {
          method: 'POST',
          headers: { 'Content-Type': 'application/json' },
          body: JSON.stringify({
            file_id: fileId,
            prompt,
            selection: selText,
            author: getUserName(),
            mode: sessionMode,
            parent_session_id: parentSid,
            reset_session: resetFlag,
          }),
        });
        const turn = await res.json();
        if (!res.ok) {
          window.__LANOFFICE_TOAST__('发送失败：' + (turn.error || res.status), false);
          return;
        }
        await loadAgentHistory();
        if (turn.status === 'running') watchRunSSE(turn.id);
        else if (turn.status === 'pending_approval') {
          window.__LANOFFICE_TOAST__('已提交至待办，等待主办人放行执行', false);
        }
      } finally {
        btn.disabled = false;
      }
    }

    document.getElementById('__lo_agent_send__').onclick = sendAgentPrompt;
    document.getElementById('__lo_agent_input__').addEventListener('keydown', (e) => {
      if ((e.metaKey || e.ctrlKey) && e.key === 'Enter') {
        e.preventDefault();
        sendAgentPrompt();
      }
    });

    document.getElementById('__lo_name_btn__').onclick = () => {
      const next = prompt('请输入你在局域网协作中显示的名字：', getUserName());
      if (next && next.trim()) {
        localStorage.setItem('lanoffice_user_name', next.trim());
        location.reload();
      }
    };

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
        <div class="cmt-item">
          <div style="font-size:11px;color:#64748B;margin-bottom:3px;">${c.author_kind === 'agent' ? '✦ ' : ''}${escHtml(c.author)} · ${new Date(c.created_at_ms).toLocaleTimeString()}</div>
          <div>${escHtml(c.body)}</div>
        </div>
      `).join('') : '<div style="color:#94A3B8;text-align:center;padding:24px 0;">暂无局域网批注</div>';
      list.scrollTop = list.scrollHeight;
    }
    window.__LANOFFICE_REFRESH_COMMENTS__ = loadComments;

    async function triggerAgentFromHook({ prompt, selection, source, targetCommentText, postToLanComments, keepDrawerClosed }) {
      const cleanPrompt = String(prompt || '').trim();
      if (!cleanPrompt || !fileId) return;
      if (!keepDrawerClosed) openDrawer('agent');
      window.__LANOFFICE_TOAST__(`✦ ${agentName} 收到${source || '指令'}，正在审阅回复…`, false);
      const res = await fetch('/api/v1/agent/ask', {
        method: 'POST',
        headers: { 'Content-Type': 'application/json' },
        body: JSON.stringify({
          file_id: fileId,
          prompt: cleanPrompt,
          selection: String(selection || '').trim().slice(0, 1200),
          author: getUserName(),
          mode: sessionMode,
          parent_session_id: sessionMode === 'fork' ? (document.getElementById('__lo_fork_sel__')?.value || '') : '',
        }),
      });
      const turn = await res.json().catch(() => null);
      if (!res.ok || !turn) {
        window.__LANOFFICE_TOAST__('触发失败：' + ((turn && turn.error) || res.status), false);
        return;
      }
      await loadAgentHistory();
      if (turn.status !== 'running') {
        if (turn.status === 'pending_approval') {
          window.__LANOFFICE_TOAST__('已提交至待办，等待主办人放行执行', false);
        }
        return;
      }
      try {
        const es = new EventSource(`/api/v1/agent/runs/${encodeURIComponent(turn.id)}/stream`);
        es.onmessage = async (ev) => {
          try {
            const msg = JSON.parse(ev.data);
            loadAgentHistory();
            if (msg.type === 'done' && msg.turn) {
              es.close();
              const reply = String(msg.turn.reply || '').trim();
              if (reply && targetCommentText) {
                tryReplyIntoNativeWordComment(targetCommentText, `【${agentName}】${reply}`);
              }
              if (reply && postToLanComments) {
                await fetch(`/api/office/files/${encodeURIComponent(fileId)}/comments`, {
                  method: 'POST',
                  headers: { 'Content-Type': 'application/json' },
                  body: JSON.stringify({ author: agentName, author_kind: 'agent', body: reply }),
                });
                await loadComments();
              }
              if (msg.turn.doc_updated) {
                window.__LANOFFICE_TOAST__(`✦ ${agentName} 已更新原件，点击刷新查看最新版`, true);
              } else {
                window.__LANOFFICE_TOAST__(`✦ ${agentName} 已回复你的批注`, false);
              }
            } else if (msg.type === 'error') {
              es.close();
            }
          } catch (_) {}
        };
        es.onerror = () => { es.close(); setTimeout(loadAgentHistory, 1200); };
      } catch (_) {}
    }

    function setReactNativeValue(el, value) {
      const proto = el.tagName === 'TEXTAREA' ? window.HTMLTextAreaElement.prototype : window.HTMLInputElement.prototype;
      const setter = Object.getOwnPropertyDescriptor(proto, 'value')?.set;
      if (setter) setter.call(el, value);
      else el.value = value;
      el.dispatchEvent(new Event('input', { bubbles: true }));
      el.dispatchEvent(new Event('change', { bubbles: true }));
    }

    function tryReplyIntoNativeWordComment(matchCommentText, replyBody) {
      try {
        const needle = matchCommentText.trim().slice(0, 48);
        if (!needle) return false;
        const pane = document.querySelector('.comments-pane') || document;
        const cards = [...pane.querySelectorAll('.comment-card, .comment-thread')];
        const card = cards.find((c) => (c.innerText || '').includes(needle));
        if (!card) return false;
        card.scrollIntoView({ block: 'center' });
        const box = card.querySelector('.comment-reply-input, .comment-reply-compose textarea, .comment-reply-compose input, input[placeholder*="回复"], textarea[placeholder*="回复"]');
        if (!box) return false;
        box.focus();
        setReactNativeValue(box, replyBody.slice(0, 1800));
        setTimeout(() => {
          try {
            const submitBtn = [...card.querySelectorAll('.comment-reply-compose button, button')].find((b) => {
              const t = (b.innerText || b.getAttribute('aria-label') || '').trim();
              return (/^(回复|发送|提交|Reply|Send|Post)$/i.test(t)) && !b.disabled;
            });
            if (submitBtn) {
              submitBtn.click();
            } else {
              box.dispatchEvent(new KeyboardEvent('keydown', { key: 'Enter', code: 'Enter', keyCode: 13, which: 13, bubbles: true, cancelable: true }));
              box.dispatchEvent(new KeyboardEvent('keyup', { key: 'Enter', code: 'Enter', keyCode: 13, which: 13, bubbles: true }));
            }
          } catch (_) {}
        }, 160);
        return true;
      } catch (_) {
        return false;
      }
    }

    function mentionsAgent(text) {
      const raw = String(text || '');
      const escaped = agentName.replace(/[.*+?^${}()|[\]\\]/g, '\\$&');
      const re = new RegExp(`@(?:${escaped}|lawrence|ai|agent|助手)\\b|@(?:${escaped}|lawrence|ai|agent|助手)(?=[\\s，,。：:！？!\\?\\u4e00-\\u9fa5]|$)`, 'i');
      return re.test(raw);
    }

    function stripMention(text) {
      const escaped = agentName.replace(/[.*+?^${}()|[\]\\]/g, '\\$&');
      const re = new RegExp(`@(?:${escaped}|lawrence|ai|agent|助手)\\s*`, 'ig');
      return String(text || '').replace(re, '').trim() || String(text || '').trim();
    }

    // Hook 1: Intercept GenOffice inline AI modification popover (.ai-ask-pop -> .ai-ask-confirm / Enter)
    let lastInlineSubmitAt = 0;
    function handleInlineAskPopover(pop) {
      if (!pop) return;
      const now = Date.now();
      if (now - lastInlineSubmitAt < 600) return;
      const input = pop.querySelector('.ai-ask-pop-input, input, textarea');
      const sub = pop.querySelector('.ai-ask-pop-sub');
      const promptText = (input && input.value ? input.value : '').trim();
      const quoteText = (sub && sub.innerText ? sub.innerText : latestSelection || '').trim();
      if (!promptText) return;
      lastInlineSubmitAt = now;
      triggerAgentFromHook({
        prompt: promptText,
        selection: quoteText,
        source: '划选修改意见',
      });
    }

    // Hook 2: Intercept GenOffice native Word comments (.comment-compose / .comment-reply-compose) mentioning @Lawrence
    let lastCommentMentionAt = 0;
    function handleNativeCommentSubmit(container) {
      if (!container) return;
      const now = Date.now();
      if (now - lastCommentMentionAt < 600) return;
      const input = container.querySelector('textarea, input[type="text"], .comment-reply-input');
      const text = (input && input.value ? input.value : '').trim();
      if (!text || !mentionsAgent(text)) return;
      lastCommentMentionAt = now;
      const card = container.closest('.comment-card, .comment-thread');
      const anchorEl = card ? card.querySelector('.comment-anchor') : null;
      const parentTxtEl = card ? card.querySelector('.comment-text') : null;
      const selection = (anchorEl && anchorEl.innerText ? anchorEl.innerText.trim() : '') || latestSelection || '';
      const parentContext = parentTxtEl && parentTxtEl.innerText ? `\n（原批注上下文：${parentTxtEl.innerText.trim()}）` : '';
      triggerAgentFromHook({
        prompt: stripMention(text) + parentContext,
        selection,
        source: 'Word 批注 @' + agentName,
        targetCommentText: text,
        keepDrawerClosed: true,
      });
    }

    document.addEventListener('click', (e) => {
      const btn = e.target && e.target.closest ? e.target.closest('button') : null;
      if (!btn || btn.closest('#__lanoffice_drawer__, #__lanoffice_bar__')) return;
      // Inline instruction popover confirm ("更新" / "添加" / "提交")
      if (btn.classList.contains('ai-ask-confirm') || (btn.closest('.ai-ask-pop') && /更新|添加|提交|确认|发送|Apply|Update|Add|Send/i.test((btn.innerText || '').trim()))) {
        handleInlineAskPopover(btn.closest('.ai-ask-pop'));
        return;
      }
      // Native Word comment compose or reply submit ("批注" / "回复" / "发送")
      const cmtWrap = btn.closest('.comment-compose, .comment-reply-compose');
      if (cmtWrap && /批注|回复|提交|发送|Comment|Reply|Post/i.test((btn.innerText || '').trim())) {
        handleNativeCommentSubmit(cmtWrap);
      }
    }, true);

    document.addEventListener('keydown', (e) => {
      if (e.key !== 'Enter') return;
      const target = e.target;
      if (!target || !target.closest || target.closest('#__lanoffice_drawer__, #__lanoffice_bar__')) return;
      // Enter in .ai-ask-pop-input
      if (target.closest('.ai-ask-pop') && !e.shiftKey) {
        handleInlineAskPopover(target.closest('.ai-ask-pop'));
        return;
      }
      // Cmd/Ctrl+Enter in Word comment composer
      const cmtWrap = target.closest('.comment-compose, .comment-reply-compose');
      if (cmtWrap && (e.metaKey || e.ctrlKey)) {
        handleNativeCommentSubmit(cmtWrap);
      }
    }, true);

    // Hook 3: Also support @Lawrence inside LanOffice's own LAN comments tab!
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
      if (mentionsAgent(body)) {
        triggerAgentFromHook({
          prompt: stripMention(body),
          selection: latestSelection || '',
          source: '局域网批注 @' + agentName,
          postToLanComments: true,
        });
      }
    };
  }

  async function boot() {
    let fileMeta = null;
    let agentStatus = null;
    try {
      const [fm, as] = await Promise.all([
        fileId ? fetch(`/api/office/files/${encodeURIComponent(fileId)}`).then(r => r.ok ? r.json() : null).catch(() => null) : null,
        fetch(`/api/v1/agent/status?file_id=${encodeURIComponent(fileId)}`).then(r => r.ok ? r.json() : null).catch(() => null),
      ]);
      fileMeta = fm;
      agentStatus = as;
    } catch (_) {}

    const ready = () => {
      injectUI(fileMeta, agentStatus);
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
            } else if (ev.kind === 'agent_approval_needed') {
              window.__LANOFFICE_REFRESH_AGENT__ && window.__LANOFFICE_REFRESH_AGENT__();
              window.__LANOFFICE_TOAST__ && window.__LANOFFICE_TOAST__(ev.text || '收到新的局域网 Agent 协作请求', false);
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
