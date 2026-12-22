// LanOffice Office-Native Docked Comments Pane + Universal Selection Quick-Comment +
// Real-Time Auto-Save (1.2s) + Scroll-Preserving Seamless Hot-Reload.
// Strictly separates:
//   - Native Office 「批注」(inside .docx/.pdf/.xlsx/.pptx, locked to contextual paper balloons in Word, NO @Lawrence)
//   - Universal LAN 「评论」(right-hand Office docked pane across Docs/PDF/Slides/Sheets, supports @Lawrence closed loop)
(function () {
  'use strict';
  if (window.__LANOFFICE_COLLAB_MOUNTED__) return;
  window.__LANOFFICE_COLLAB_MOUNTED__ = true;

  const params = new URLSearchParams(location.search);
  const fileId = params.get('doc') || '';
  const appKind = window.__LANOFFICE_APP__ || 'docs';

  // Inject early CSS before first paint:
  // 1) Hide native Genspark AI panels & entry buttons
  // 2) Lock Word native 「批注」 strictly to contextual paper balloons (hide 「列表」 dropdown caret & .comments-pane)
  // 3) Restyle floating selection pill (.ai-ask-trigger) into crisp Office-native 「评论」 pill
  const earlyStyle = document.createElement('style');
  earlyStyle.id = '__lanoffice_office_theme__';
  earlyStyle.textContent = `
    .ai-dock, aside.ai-panel, .ai-panel-resizer,
    .ribbon-group:has(.ai-entry), .rb-big.ai-entry,
    .ribbon-group:has([data-tip*="Genspark"]), button[aria-label*="Genspark"],
    .ai-ask-pop {
      display: none !important;
    }

    /* Word native 「批注」 locked exclusively to contextual balloons ("上下文"); list slot belongs to 「评论」 */
    .ribbon-mode-split > .mode-menu-wrap {
      display: none !important;
    }
    .ribbon-mode-split > .ribbon-mode-btn:first-child {
      border-radius: 6px !important;
      border-right: 1px solid var(--border, #D0D5DD) !important;
    }
    .comments-pane {
      display: none !important;
    }

    /* Transform floating selection trigger (.ai-ask-trigger) into clean Office-native 「评论」 button */
    button.ai-ask-trigger {
      background: #FFFFFF !important;
      color: #1F2329 !important;
      border: 1px solid #D0D5DD !important;
      border-radius: 6px !important;
      padding: 5px 10px !important;
      font: 500 12.5px/1.2 -apple-system, BlinkMacSystemFont, "PingFang SC", "Segoe UI", sans-serif !important;
      box-shadow: 0 4px 14px rgba(15, 23, 42, 0.12) !important;
      display: inline-flex !important;
      align-items: center !important;
      gap: 5px !important;
      transition: background 0.12s ease, border-color 0.12s ease !important;
    }
    button.ai-ask-trigger:hover {
      background: #F3F6FA !important;
      border-color: #98A2B3 !important;
    }
    button.ai-ask-trigger svg {
      color: #2563EB !important;
    }

    /* Push editor workspace left when docked Office 「评论」 pane is open so contextual balloons stay fully visible */
    body.lo-comments-open .editor-area {
      margin-right: var(--lo-pane-w, 340px) !important;
      transition: margin-right 0.14s ease;
    }
    body.lo-resizing, body.lo-resizing * {
      user-select: none !important;
      cursor: col-resize !important;
    }
    body.lo-resizing .editor-area, body.lo-resizing #__lanoffice_comments_pane__ {
      transition: none !important;
    }
    body.lo-comments-open #__lanoffice_status_chip__:not(.in-ribbon) {
      right: calc(var(--lo-pane-w, 340px) + 16px) !important;
    }
    #__lanoffice_status_chip__.in-ribbon {
      position: static !important;
      height: 26px !important;
      padding: 0 6px 0 8px !important;
      margin-right: 8px !important;
      box-shadow: none !important;
      background: rgba(248, 250, 252, 0.9) !important;
      border-color: #E2E8F0 !important;
    }
  `;
  (document.head || document.documentElement).appendChild(earlyStyle);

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
    return String(s || '')
      .replace(/&/g, '&amp;')
      .replace(/</g, '&lt;')
      .replace(/>/g, '&gt;')
      .replace(/"/g, '&quot;');
  }

  function formatRelTime(ts) {
    if (!ts) return '';
    const diffSec = Math.max(0, Math.floor((Date.now() - ts) / 1000));
    if (diffSec < 15) return '刚刚';
    if (diffSec < 60) return `${diffSec} 秒前`;
    const min = Math.floor(diffSec / 60);
    if (min < 60) return `${min} 分钟前`;
    const hr = Math.floor(min / 60);
    if (hr < 24) return `${hr} 小时前`;
    return new Date(ts).toLocaleDateString();
  }

  function avatarInitials(name, isAgent) {
    if (isAgent) return '✦';
    const clean = String(name || 'U').trim();
    if (/[\u4e00-\u9fa5]/.test(clean)) return clean.slice(0, 1);
    return clean.slice(0, 2).toUpperCase();
  }

  function avatarColor(name, isAgent) {
    if (isAgent) return '#2563EB';
    const palette = ['#0F766E', '#1D4ED8', '#B45309', '#7C3AED', '#BE123C', '#0369A1', '#4338CA'];
    let h = 0;
    for (let i = 0; i < name.length; i++) h = (h * 31 + name.charCodeAt(i)) | 0;
    return palette[Math.abs(h) % palette.length];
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

  // Capture live selection & surrounding paragraph context cleanly
  let latestSelection = { quote: '', context: '', page: 0, cellRef: '' };

  function readSelectionSnapshot() {
    try {
      const sel = window.getSelection();
      if (!sel || sel.isCollapsed) return null;
      const anchorNode = sel.anchorNode;
      const el = anchorNode ? (anchorNode.nodeType === 1 ? anchorNode : anchorNode.parentElement) : null;
      if (el && el.closest('#__lanoffice_comments_pane__, #__lanoffice_status_chip__, #__lo_sel_cmt_btn__')) {
        return null;
      }
      const txt = sel.toString().trim();
      if (txt.length < 1) return null;
      let context = '';
      let page = 0;
      if (el) {
        const para = el.closest('p, li, td, th, .doc-paragraph, [data-para-index]');
        if (para) context = (para.innerText || para.textContent || '').trim().slice(0, 320);
        const pageEl = el.closest('[data-page-number], .pdf-page, .page');
        if (pageEl) {
          const pNum = parseInt(pageEl.getAttribute('data-page-number') || pageEl.getAttribute('data-page') || '0', 10);
          if (pNum > 0) page = pNum;
        }
      }
      return { quote: txt.slice(0, 1200), context, page, cellRef: '' };
    } catch (_) {
      return null;
    }
  }

  document.addEventListener('selectionchange', () => {
    const snap = readSelectionSnapshot();
    if (snap && snap.quote.length >= 2) {
      latestSelection = snap;
    }
  });

  // Scroll & briefly highlight a quoted excerpt inside the active Word / PDF page
  function jumpToQuoteInDocument(quote) {
    const needle = String(quote || '').trim().slice(0, 64);
    if (!needle || needle.startsWith('文档级任务')) return;
    try {
      const roots = [
        document.querySelector('main.editor-scroll .ProseMirror'),
        document.querySelector('main.editor-scroll'),
        document.querySelector('.pdf-viewport, .pdf-scroll'),
        document.body,
      ].filter(Boolean);
      const root = roots[0];
      if (!root) return;
      const candidates = root.querySelectorAll('p, li, td, th, h1, h2, h3, h4, span');
      const needleLower = needle.toLowerCase();
      for (const el of candidates) {
        if (el.closest('#__lanoffice_comments_pane__, #__lanoffice_status_chip__')) continue;
        const txt = (el.innerText || el.textContent || '');
        if (txt.length >= needle.length && txt.toLowerCase().includes(needleLower)) {
          el.scrollIntoView({ behavior: 'smooth', block: 'center' });
          const prevBg = el.style.backgroundColor;
          const prevTrans = el.style.transition;
          el.style.transition = 'background-color 0.25s ease';
          el.style.backgroundColor = 'rgba(250, 204, 21, 0.35)';
          setTimeout(() => {
            el.style.backgroundColor = prevBg || '';
            setTimeout(() => { el.style.transition = prevTrans || ''; }, 300);
          }, 1600);
          return;
        }
      }
    } catch (_) {}
  }

  // Real-time 1.2s debounced auto-save for GenOffice Docs (body + native contextual comments)
  function startRealTimeAutoSave() {
    if (appKind !== 'docs' || !fileId) return;
    let isComposing = false;
    let debounceTimer = null;
    let autoSaveEnabledChecked = false;

    document.addEventListener('compositionstart', () => { isComposing = true; }, true);
    document.addEventListener('compositionend', () => {
      isComposing = false;
      scheduleAutoSave();
    }, true);

    function ensureNativeAutoSaveToggleOn() {
      if (autoSaveEnabledChecked) return;
      const cb = document.querySelector('label.autosave-toggle input[type="checkbox"]');
      if (cb) {
        autoSaveEnabledChecked = true;
        if (!cb.checked) {
          cb.click();
        }
      }
    }

    function scheduleAutoSave() {
      clearTimeout(debounceTimer);
      debounceTimer = setTimeout(() => {
        if (isComposing) {
          scheduleAutoSave();
          return;
        }
        const saveBtn = document.querySelector('button.qa-btn[aria-label*="保存"], button.qa-btn[data-tip*="保存"]');
        if (saveBtn && !saveBtn.disabled) {
          window.__LANOFFICE_SILENT_SAVE_NEXT__ = true;
          saveBtn.click();
        }
      }, 1200);
    }

    let observedBtn = null;
    let btnObserver = null;
    function attachSaveBtnObserver() {
      ensureNativeAutoSaveToggleOn();
      const saveBtn = document.querySelector('button.qa-btn[aria-label*="保存"], button.qa-btn[data-tip*="保存"]');
      if (!saveBtn || saveBtn === observedBtn) return;
      observedBtn = saveBtn;
      if (btnObserver) btnObserver.disconnect();
      btnObserver = new MutationObserver(() => {
        if (!saveBtn.disabled) {
          scheduleAutoSave();
        }
      });
      btnObserver.observe(saveBtn, { attributes: true, attributeFilter: ['disabled'] });
    }

    const rootObs = new MutationObserver(attachSaveBtnObserver);
    rootObs.observe(document.documentElement, { childList: true, subtree: true });
    setTimeout(attachSaveBtnObserver, 800);
    setTimeout(attachSaveBtnObserver, 2500);
  }

  function injectUI(fileMeta, agentStatus) {
    if (document.getElementById('__lanoffice_comments_pane__')) return;
    const agentName = (agentStatus && agentStatus.agent_name) || 'Lawrence';
    let isHostViewer = !!(agentStatus && agentStatus.is_host);
    let currentFilter = 'open'; // 'open' | 'all'
    let commentsCache = [];
    let roomPeers = [];
    let pinnedAnchor = { quote: '', context: '', page: 0, cellRef: '' };
    let paneOpen = false;
    let syncStateText = '已同步';

    // Persist pane width (280..680px) & collapsed card IDs cleanly
    const savedWidth = parseInt(localStorage.getItem('lanoffice_comments_width') || '340', 10);
    let paneWidth = Number.isFinite(savedWidth) ? Math.min(680, Math.max(280, savedWidth)) : 340;
    document.documentElement.style.setProperty('--lo-pane-w', paneWidth + 'px');

    const collapseStoreKey = 'lanoffice_collapsed_' + (fileId || 'default');
    const collapsedIds = new Set();
    try {
      const savedCollapsed = JSON.parse(sessionStorage.getItem(collapseStoreKey) || '[]');
      if (Array.isArray(savedCollapsed)) savedCollapsed.forEach((id) => collapsedIds.add(id));
    } catch (_) {}
    function persistCollapsed() {
      try { sessionStorage.setItem(collapseStoreKey, JSON.stringify([...collapsedIds])); } catch (_) {}
    }

    // Active nested ("楼中楼") reply targets: commentId -> { replyToId, replyToAuthor, replyToExcerpt }
    const replyTargets = new Map();

    const COMMENT_SVG = `<svg width="14" height="14" viewBox="0 0 16 16" fill="none" stroke="currentColor" stroke-width="1.45" stroke-linecap="round" stroke-linejoin="round"><path d="M2.5 3.5A1.5 1.5 0 0 1 4 2h8a1.5 1.5 0 0 1 1.5 1.5v6A1.5 1.5 0 0 1 12 11H6.5L3.5 13.5V11H4A1.5 1.5 0 0 1 2.5 9.5v-6Z"/></svg>`;

    const style = document.createElement('style');
    style.textContent = `
      /* Office-native docked right-hand 「评论」 pane */
      #__lanoffice_comments_pane__ {
        position: fixed;
        top: var(--lo-pane-top, 114px);
        right: 0;
        bottom: var(--lo-pane-bottom, 24px);
        width: var(--lo-pane-w, 340px);
        z-index: 99985;
        background: #FFFFFF;
        color: #1F2329;
        border-left: 1px solid #E5E7EB;
        display: none;
        flex-direction: column;
        font: 400 13px/1.5 -apple-system, BlinkMacSystemFont, "PingFang SC", "Segoe UI", sans-serif;
        box-sizing: border-box;
      }
      #__lanoffice_comments_pane__ * { box-sizing: border-box; }
      #__lanoffice_comments_pane__.open { display: flex; }

      .lo-pane-resizer {
        position: absolute;
        top: 0;
        left: -4px;
        bottom: 0;
        width: 8px;
        cursor: col-resize;
        z-index: 10;
      }
      .lo-pane-resizer::after {
        content: '';
        position: absolute;
        top: 0;
        bottom: 0;
        left: 3px;
        width: 2px;
        background: transparent;
        transition: background 0.12s ease;
      }
      .lo-pane-resizer:hover::after,
      body.lo-resizing .lo-pane-resizer::after {
        background: #2563EB;
      }

      .lo-pane-hdr {
        height: 42px;
        padding: 0 12px 0 14px;
        border-bottom: 1px solid #E5E7EB;
        background: #FAFAFB;
        display: flex;
        align-items: center;
        justify-content: space-between;
        flex-shrink: 0;
      }
      .lo-pane-title {
        display: inline-flex;
        align-items: center;
        gap: 6px;
        font-size: 13px;
        font-weight: 600;
        color: #1F2329;
      }
      .lo-pane-badge {
        font-size: 11px;
        font-weight: 600;
        color: #475467;
        background: #ECEFF4;
        border-radius: 999px;
        padding: 1px 7px;
      }
      .lo-pane-actions {
        display: inline-flex;
        align-items: center;
        gap: 4px;
      }
      .lo-filter-seg {
        display: inline-flex;
        background: #F1F3F7;
        border-radius: 6px;
        padding: 2px;
        margin-right: 4px;
      }
      .lo-filter-seg button {
        border: 0;
        background: transparent;
        color: #646A73;
        font-size: 11.5px;
        font-weight: 500;
        padding: 2px 7px;
        border-radius: 4px;
        cursor: pointer;
      }
      .lo-filter-seg button.active {
        background: #FFFFFF;
        color: #1F2329;
        box-shadow: 0 1px 2px rgba(0, 0, 0, 0.06);
      }
      .lo-icon-btn {
        width: 26px;
        height: 26px;
        border: 0;
        background: transparent;
        color: #646A73;
        border-radius: 5px;
        cursor: pointer;
        display: inline-flex;
        align-items: center;
        justify-content: center;
        font-size: 14px;
      }
      .lo-icon-btn:hover { background: #ECEFF4; color: #1F2329; }

      /* Composer at top of docked pane (Microsoft Word / Office 365 style) */
      .lo-composer {
        padding: 10px 12px;
        border-bottom: 1px solid #E5E7EB;
        background: #FFFFFF;
        flex-shrink: 0;
      }
      .lo-quote-box {
        display: none;
        align-items: flex-start;
        justify-content: space-between;
        gap: 8px;
        margin-bottom: 8px;
        padding: 5px 8px;
        border-left: 3px solid #2563EB;
        background: #F8FAFC;
        border-radius: 0 4px 4px 0;
        font-size: 12px;
        color: #475467;
      }
      .lo-quote-box.show { display: flex; }
      .lo-quote-text {
        overflow: hidden;
        display: -webkit-box;
        -webkit-line-clamp: 2;
        -webkit-box-orient: vertical;
        word-break: break-word;
      }
      .lo-composer textarea {
        width: 100%;
        min-height: 60px;
        max-height: 140px;
        resize: vertical;
        border: 1px solid #D0D5DD;
        border-radius: 6px;
        padding: 7px 9px;
        font: inherit;
        font-size: 12.5px;
        color: #1F2329;
        outline: none;
      }
      .lo-composer textarea:focus {
        border-color: #2563EB;
        box-shadow: 0 0 0 2px rgba(37, 99, 235, 0.12);
      }
      .lo-composer-foot {
        margin-top: 7px;
        display: flex;
        align-items: center;
        justify-content: space-between;
        gap: 6px;
      }
      .lo-mention-pill {
        border: 1px solid #D0D5DD;
        background: #FFFFFF;
        color: #2563EB;
        border-radius: 5px;
        padding: 3px 8px;
        font-size: 11.5px;
        font-weight: 600;
        cursor: pointer;
      }
      .lo-mention-pill:hover { background: #EFF6FF; border-color: #93C5FD; }
      .lo-post-btn {
        border: 0;
        background: #2563EB;
        color: #FFFFFF;
        border-radius: 5px;
        padding: 4px 12px;
        font-size: 12px;
        font-weight: 500;
        cursor: pointer;
      }
      .lo-post-btn:hover { background: #1D4ED8; }
      .lo-post-btn:disabled { opacity: 0.55; cursor: not-allowed; }

      /* Comment thread list */
      .lo-thread-list {
        flex: 1;
        overflow-y: auto;
        padding: 10px 12px 18px;
        display: flex;
        flex-direction: column;
        gap: 10px;
        background: #F7F8FA;
      }
      .lo-empty {
        text-align: center;
        color: #8F959E;
        font-size: 12px;
        padding: 34px 16px;
        line-height: 1.7;
      }
      .lo-card {
        background: #FFFFFF;
        border: 1px solid #E5E7EB;
        border-radius: 8px;
        padding: 10px 11px;
        transition: border-color 0.12s ease;
      }
      .lo-card:hover { border-color: #CBD5E1; }
      .lo-card.resolved { opacity: 0.72; background: #FAFBFD; }
      .lo-card.collapsed .lo-card-body.lo-root-body {
        display: -webkit-box;
        -webkit-line-clamp: 2;
        -webkit-box-orient: vertical;
        overflow: hidden;
        text-overflow: ellipsis;
      }
      .lo-card.collapsed .lo-replies,
      .lo-card.collapsed .lo-reply-compose,
      .lo-card.collapsed .lo-reply-target-bar,
      .lo-card.collapsed .lo-ai-progress,
      .lo-card.collapsed .lo-ai-error {
        display: none !important;
      }
      .lo-collapsed-summary {
        display: none;
        margin-top: 7px;
        padding-top: 6px;
        border-top: 1px dashed #ECEFF4;
        font-size: 11.5px;
        color: #646A73;
        align-items: center;
        justify-content: space-between;
        cursor: pointer;
      }
      .lo-collapsed-summary:hover { color: #2563EB; }
      .lo-card.collapsed .lo-collapsed-summary { display: flex; }

      .lo-reply-quote-chip {
        margin-bottom: 4px;
        padding: 2px 6px;
        border-left: 2px solid #94A3B8;
        background: rgba(148, 163, 184, 0.10);
        border-radius: 0 4px 4px 0;
        font-size: 11px;
        color: #646A73;
        overflow: hidden;
        white-space: nowrap;
        text-overflow: ellipsis;
        cursor: pointer;
      }
      .lo-reply-quote-chip:hover { color: #1F2329; background: rgba(148, 163, 184, 0.18); }
      .lo-reply.flash {
        box-shadow: 0 0 0 2px rgba(37, 99, 235, 0.35);
      }
      .lo-reply-act-btn {
        border: 0;
        background: transparent;
        color: #646A73;
        font-size: 11px;
        padding: 1px 5px;
        border-radius: 4px;
        cursor: pointer;
      }
      .lo-reply-act-btn:hover { background: #E2E8F0; color: #1D4ED8; }
      .lo-reply-target-bar {
        margin-top: 7px;
        padding: 4px 8px;
        border-radius: 5px;
        background: #F1F5F9;
        border-left: 2.5px solid #2563EB;
        font-size: 11.5px;
        color: #475467;
        display: flex;
        align-items: center;
        justify-content: space-between;
        gap: 6px;
      }
      .lo-reply-target-bar span {
        overflow: hidden;
        white-space: nowrap;
        text-overflow: ellipsis;
      }
      .lo-reply-target-bar button {
        border: 0;
        background: transparent;
        color: #646A73;
        cursor: pointer;
        font-size: 12px;
        padding: 0 3px;
      }

      /* @ Mention autocomplete dropdown */
      #__lo_mention_popup__ {
        position: fixed;
        z-index: 100005;
        display: none;
        min-width: 210px;
        max-width: 290px;
        max-height: 220px;
        overflow-y: auto;
        background: #FFFFFF;
        border: 1px solid #D0D5DD;
        border-radius: 8px;
        box-shadow: 0 10px 28px rgba(15, 23, 42, 0.16);
        padding: 4px;
        font: 400 12.5px/1.4 -apple-system, BlinkMacSystemFont, "PingFang SC", "Segoe UI", sans-serif;
      }
      .lo-m-item {
        display: flex;
        align-items: center;
        justify-content: space-between;
        gap: 8px;
        padding: 6px 8px;
        border-radius: 6px;
        cursor: pointer;
        color: #1F2329;
      }
      .lo-m-item:hover, .lo-m-item.active {
        background: #EFF6FF;
        color: #1D4ED8;
      }
      .lo-m-left {
        display: inline-flex;
        align-items: center;
        gap: 7px;
        min-width: 0;
      }
      .lo-m-name {
        font-weight: 600;
        overflow: hidden;
        text-overflow: ellipsis;
        white-space: nowrap;
      }
      .lo-m-sub {
        font-size: 10.5px;
        color: #646A73;
        flex-shrink: 0;
      }
      .lo-m-item.active .lo-m-sub { color: #2563EB; }
      .lo-mention-tag.human {
        color: #0F766E;
        background: #F0FDFA;
      }
      .lo-card-hdr {
        display: flex;
        align-items: center;
        justify-content: space-between;
        gap: 6px;
        margin-bottom: 6px;
      }
      .lo-author-row {
        display: inline-flex;
        align-items: center;
        gap: 7px;
        min-width: 0;
      }
      .lo-avatar {
        width: 22px;
        height: 22px;
        border-radius: 50%;
        color: #FFFFFF;
        font-size: 10.5px;
        font-weight: 600;
        display: inline-flex;
        align-items: center;
        justify-content: center;
        flex-shrink: 0;
      }
      .lo-author-name {
        font-size: 12.5px;
        font-weight: 600;
        color: #1F2329;
        overflow: hidden;
        text-overflow: ellipsis;
        white-space: nowrap;
      }
      .lo-time { font-size: 11px; color: #8F959E; }
      .lo-card-tools { display: inline-flex; align-items: center; gap: 3px; flex-shrink: 0; }
      .lo-card-tools button {
        border: 0;
        background: transparent;
        color: #646A73;
        border-radius: 5px;
        min-width: 24px;
        height: 24px;
        padding: 0 5px;
        font-size: 13px;
        display: inline-flex;
        align-items: center;
        justify-content: center;
        cursor: pointer;
      }
      .lo-card-tools button:hover { background: #F1F3F7; color: #1F2329; }
      .lo-card-tools .lo-collapse-btn {
        min-width: 28px;
        height: 24px;
        color: #475467;
        background: #F5F7FA;
        margin-right: 5px;
      }
      .lo-card-tools .lo-collapse-btn:hover {
        background: #E8EEF7;
        color: #1D4ED8;
      }
      .lo-card-tools .lo-tools-sep {
        width: 1px;
        height: 14px;
        background: #E5E7EB;
        margin-right: 4px;
      }
      .lo-card-quote {
        margin-bottom: 7px;
        padding: 4px 8px;
        border-left: 2.5px solid #D97706;
        background: #FFFBEB;
        color: #646A73;
        font-size: 11.5px;
        border-radius: 0 4px 4px 0;
        cursor: pointer;
        overflow: hidden;
        display: -webkit-box;
        -webkit-line-clamp: 2;
        -webkit-box-orient: vertical;
        word-break: break-word;
      }
      .lo-card-quote:hover { background: #FEF3C7; color: #1F2329; }
      .lo-card-body {
        font-size: 12.5px;
        color: #1F2329;
        white-space: pre-wrap;
        word-break: break-word;
      }
      .lo-mention-tag {
        color: #1D4ED8;
        background: #EFF6FF;
        border-radius: 4px;
        padding: 0 4px;
        font-weight: 600;
      }

      /* Live AI progress inside card */
      .lo-ai-progress {
        margin-top: 8px;
        padding: 7px 9px;
        border-radius: 6px;
        background: #F0F6FF;
        border: 1px solid #DBEAFE;
        font-size: 11.5px;
        color: #1E40AF;
        display: flex;
        flex-direction: column;
        gap: 3px;
      }
      .lo-ai-error {
        margin-top: 8px;
        padding: 6px 8px;
        border-radius: 6px;
        background: #FEF2F2;
        border: 1px solid #FECACA;
        font-size: 11.5px;
        color: #B91C1C;
      }
      .lo-approve-row {
        margin-top: 7px;
        display: flex;
        gap: 6px;
      }
      .lo-approve-row button {
        border: 0;
        border-radius: 5px;
        padding: 4px 10px;
        font-size: 11.5px;
        font-weight: 600;
        cursor: pointer;
      }

      /* Replies */
      .lo-replies {
        margin-top: 8px;
        padding-top: 8px;
        border-top: 1px solid #F0F2F5;
        display: flex;
        flex-direction: column;
        gap: 7px;
      }
      .lo-reply {
        padding: 6px 8px;
        border-radius: 6px;
        background: #F8FAFC;
        border: 1px solid #EEF2F6;
      }
      .lo-reply.agent {
        background: #F4F8FF;
        border-color: #DBEAFE;
        border-left: 2.5px solid #2563EB;
      }
      .lo-reply-hdr {
        display: flex;
        align-items: center;
        justify-content: space-between;
        gap: 6px;
        margin-bottom: 3px;
        font-size: 11.5px;
      }
      .lo-doc-sync-tag {
        display: inline-flex;
        align-items: center;
        gap: 3px;
        font-size: 10.5px;
        font-weight: 600;
        color: #047857;
        background: #ECFDF5;
        border: 1px solid #A7F3D0;
        border-radius: 999px;
        padding: 0 6px;
      }
      .lo-reply-compose {
        margin-top: 8px;
        display: flex;
        gap: 5px;
      }
      .lo-reply-compose input {
        flex: 1;
        border: 1px solid #D0D5DD;
        border-radius: 5px;
        padding: 5px 8px;
        font: inherit;
        font-size: 12px;
        outline: none;
      }
      .lo-reply-compose input:focus { border-color: #2563EB; }
      .lo-reply-compose button {
        border: 1px solid #D0D5DD;
        background: #FFFFFF;
        color: #1F2329;
        border-radius: 5px;
        padding: 4px 9px;
        font-size: 11.5px;
        font-weight: 500;
        cursor: pointer;
      }
      .lo-reply-compose button:hover { background: #F3F6FA; }

      /* Slim Office-native LAN presence strip (bottom-right) */
      #__lanoffice_status_chip__ {
        position: fixed;
        right: 16px;
        bottom: 30px;
        z-index: 99980;
        display: inline-flex;
        align-items: center;
        gap: 6px;
        height: 30px;
        padding: 0 8px 0 10px;
        background: rgba(255, 255, 255, 0.96);
        border: 1px solid #D0D5DD;
        border-radius: 7px;
        box-shadow: 0 2px 10px rgba(15, 23, 42, 0.08);
        font: 500 12px/1 -apple-system, BlinkMacSystemFont, "PingFang SC", "Segoe UI", sans-serif;
        color: #344054;
        transition: right 0.16s ease;
      }
      #__lanoffice_status_chip__ .lo-dot {
        width: 7px;
        height: 7px;
        border-radius: 50%;
        background: #16A34A;
        display: inline-block;
      }
      #__lanoffice_status_chip__ .lo-sync-state {
        font-size: 11px;
        color: #646A73;
        padding-right: 4px;
        border-right: 1px solid #E5E7EB;
      }
      #__lanoffice_status_chip__ button,
      #__lanoffice_status_chip__ a {
        border: 0;
        background: transparent;
        color: #344054;
        border-radius: 5px;
        padding: 4px 7px;
        font-size: 11.5px;
        font-weight: 500;
        cursor: pointer;
        text-decoration: none;
        display: inline-flex;
        align-items: center;
        gap: 4px;
      }
      #__lanoffice_status_chip__ button:hover,
      #__lanoffice_status_chip__ a:hover { background: #F1F4F9; color: #1F2329; }
      #__lanoffice_status_chip__ .lo-share-link { color: #2563EB; }

      /* Non-docs floating top-right 「评论」 button (PDF / Slides / Sheets) */
      #__lo_universal_cmt_btn__ {
        position: fixed;
        top: 10px;
        right: 16px;
        z-index: 99988;
        height: 30px;
        padding: 0 11px;
        border: 1px solid #D0D5DD;
        border-radius: 6px;
        background: #FFFFFF;
        color: #1F2329;
        font: 500 12px/1 -apple-system, BlinkMacSystemFont, "PingFang SC", "Segoe UI", sans-serif;
        display: inline-flex;
        align-items: center;
        gap: 6px;
        cursor: pointer;
        box-shadow: 0 2px 8px rgba(15, 23, 42, 0.08);
      }
      #__lo_universal_cmt_btn__.on,
      #__lo_universal_cmt_btn__:hover {
        background: #EFF6FF;
        border-color: #93C5FD;
        color: #1D4ED8;
      }

      /* Universal floating selection 「评论」 pill for PDF / Slides / Sheets */
      #__lo_sel_cmt_btn__ {
        position: fixed;
        z-index: 99992;
        display: none;
        align-items: center;
        gap: 5px;
        padding: 5px 10px;
        background: #FFFFFF;
        color: #1F2329;
        border: 1px solid #D0D5DD;
        border-radius: 6px;
        box-shadow: 0 4px 14px rgba(15, 23, 42, 0.14);
        font: 500 12.5px/1.2 -apple-system, BlinkMacSystemFont, "PingFang SC", sans-serif;
        cursor: pointer;
      }
      #__lo_sel_cmt_btn__:hover { background: #F3F6FA; }

      /* Subtle Office notification toast */
      #__lanoffice_toast__ {
        position: fixed;
        top: 52px;
        left: 50%;
        transform: translateX(-50%);
        z-index: 100000;
        background: #1F2329;
        color: #FFFFFF;
        padding: 8px 14px;
        border-radius: 8px;
        font: 500 12.5px/1.4 -apple-system, "PingFang SC", sans-serif;
        box-shadow: 0 8px 24px rgba(0, 0, 0, 0.2);
        display: none;
        align-items: center;
        gap: 10px;
      }
      #__lanoffice_toast__ button {
        border: 0;
        background: #2563EB;
        color: #FFFFFF;
        border-radius: 5px;
        padding: 3px 9px;
        cursor: pointer;
        font-size: 11.5px;
      }
    `;
    document.head.appendChild(style);

    // 1. Toast
    const toast = document.createElement('div');
    toast.id = '__lanoffice_toast__';
    document.body.appendChild(toast);

    window.__LANOFFICE_TOAST__ = function (msg, showReload) {
      toast.innerHTML = `<span>${escHtml(msg)}</span>` + (showReload ? `<button id="__lo_reload_btn__">立即同步</button>` : '');
      toast.style.display = 'flex';
      if (showReload) {
        const rb = document.getElementById('__lo_reload_btn__');
        if (rb) {
          rb.onclick = () => {
            toast.style.display = 'none';
            if (window.__LANOFFICE_RELOAD_INPLACE__) window.__LANOFFICE_RELOAD_INPLACE__();
            else location.reload();
          };
        }
      } else {
        clearTimeout(toast._t);
        toast._t = setTimeout(() => { toast.style.display = 'none'; }, 3200);
      }
    };

    // 2. Slim LAN presence & auto-save status chip
    const chip = document.createElement('div');
    chip.id = '__lanoffice_status_chip__';
    const wsBackHref = (() => {
      const ws = params.get('ws');
      const t = params.get('t');
      if (ws && t) return `/?ws=${encodeURIComponent(ws)}&t=${encodeURIComponent(t)}`;
      return isHostViewer ? '/' : '';
    })();
    chip.innerHTML = `
      <span class="lo-dot" title="局域网协作已连接"></span>
      <span class="lo-sync-state" id="__lo_sync_state__">${escHtml(syncStateText)}</span>
      <button id="__lo_name_btn__" title="修改我在局域网中的显示名称">${escHtml(getUserName())}</button>
      ${fileId ? `<button id="__lo_download_btn__" title="保存最新修改并下载原文件到本地">下载</button>` : ''}
      <button id="__lo_share_btn__" class="lo-share-link" title="复制局域网直达链接">分享链接</button>
      ${wsBackHref ? `<a href="${escHtml(wsBackHref)}" title="返回 LanOffice 工作台">工作台</a>` : ''}
    `;
    document.body.appendChild(chip);

    window.__LANOFFICE_SYNC_STATE__ = function (state, ver) {
      const el = document.getElementById('__lo_sync_state__');
      if (!el) return;
      if (state === 'saving') el.textContent = '保存中…';
      else if (state === 'saved') el.textContent = ver ? `已保存 v${ver}` : '已保存';
      else if (state === 'error') el.textContent = '保存失败';
      else el.textContent = '已同步';
    };

    document.getElementById('__lo_name_btn__').onclick = () => {
      const next = prompt('请输入你在局域网协作中显示的名字：', getUserName());
      if (next && next.trim()) {
        localStorage.setItem('lanoffice_user_name', next.trim());
        location.reload();
      }
    };

    const dlBtn = document.getElementById('__lo_download_btn__');
    if (dlBtn) {
      dlBtn.onclick = async () => {
        if (!fileId) return;
        dlBtn.disabled = true;
        try {
          if (typeof window.__LANOFFICE_FLUSH_SAVE__ === 'function') {
            try { await window.__LANOFFICE_FLUSH_SAVE__(); } catch (_) {}
          }
          const a = document.createElement('a');
          a.href = `/api/office/files/${encodeURIComponent(fileId)}/raw?download=1&t=${Date.now()}`;
          if (fileMeta && fileMeta.name) a.download = fileMeta.name;
          document.body.appendChild(a);
          a.click();
          a.remove();
          window.__LANOFFICE_TOAST__('正在下载最新原件…', false);
        } finally {
          setTimeout(() => { dlBtn.disabled = false; }, 600);
        }
      };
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
        window.__LANOFFICE_TOAST__('已复制局域网链接：' + shareUrl, false);
      } catch (_) {
        window.__LANOFFICE_TOAST__('局域网链接：' + location.href, false);
      }
    };

    // 3. Office-native right-hand docked 「评论」 pane (with left drag-resize handle + fold-all control)
    const pane = document.createElement('aside');
    pane.id = '__lanoffice_comments_pane__';
    pane.innerHTML = `
      <div class="lo-pane-resizer" id="__lo_pane_resizer__" title="左右拖动调节评论栏宽度"></div>
      <div class="lo-pane-hdr">
        <div class="lo-pane-title">
          ${COMMENT_SVG}
          <span>评论</span>
          <span class="lo-pane-badge" id="__lo_cmt_open_badge__">0</span>
        </div>
        <div class="lo-pane-actions">
          <div class="lo-filter-seg">
            <button id="__lo_flt_open__" class="active">未解决</button>
            <button id="__lo_flt_all__">全部</button>
          </div>
          <button class="lo-icon-btn" id="__lo_toggle_collapse_all__" title="全部折叠 / 全部展开">⊟</button>
          <button class="lo-icon-btn" id="__lo_reset_ctx__" title="开启新的 AI 文档上下文">↺</button>
          <button class="lo-icon-btn" id="__lo_pane_close__" title="关闭评论栏">✕</button>
        </div>
      </div>

      <div class="lo-composer">
        <div class="lo-quote-box" id="__lo_quote_box__">
          <span class="lo-quote-text" id="__lo_quote_text__"></span>
          <button class="lo-icon-btn" id="__lo_quote_clear__" style="width:20px;height:20px;font-size:12px;" title="取消引用">✕</button>
        </div>
        <textarea id="__lo_cmt_textarea__" placeholder="输入评论，键入 @ 可选 ${escHtml(agentName)} 或局域网成员…"></textarea>
        <div class="lo-composer-foot">
          <button class="lo-mention-pill" id="__lo_insert_at__">@${escHtml(agentName)}</button>
          <button class="lo-post-btn" id="__lo_cmt_post__">发布</button>
        </div>
      </div>

      <div class="lo-thread-list" id="__lo_thread_list__"></div>
    `;
    document.body.appendChild(pane);

    // Floating @ mention autocomplete dropdown
    const mentionPopup = document.createElement('div');
    mentionPopup.id = '__lo_mention_popup__';
    document.body.appendChild(mentionPopup);

    // Left-edge drag-resize logic (280px..680px, persisted in localStorage)
    const resizerEl = document.getElementById('__lo_pane_resizer__');
    if (resizerEl) {
      resizerEl.addEventListener('mousedown', (e) => {
        e.preventDefault();
        const startX = e.clientX;
        const startW = paneWidth;
        document.body.classList.add('lo-resizing');
        const onMove = (ev) => {
          const nextW = Math.min(680, Math.max(280, Math.round(startW + (startX - ev.clientX))));
          paneWidth = nextW;
          document.documentElement.style.setProperty('--lo-pane-w', nextW + 'px');
        };
        const onUp = () => {
          document.body.classList.remove('lo-resizing');
          try { localStorage.setItem('lanoffice_comments_width', String(paneWidth)); } catch (_) {}
          window.removeEventListener('mousemove', onMove);
          window.removeEventListener('mouseup', onUp);
        };
        window.addEventListener('mousemove', onMove);
        window.addEventListener('mouseup', onUp);
      });
    }

    // @ Mention autocomplete state & helpers (shared by top composer + every card's reply input)
    let mentionState = { open: false, inputEl: null, startIdx: -1, items: [], activeIdx: 0 };

    function getMentionCandidates(query) {
      const q = String(query || '').trim().toLowerCase();
      const me = getUserName();
      const list = [];
      const agentAliases = [agentName.toLowerCase(), 'lawrence', 'ai', 'agent', '助手'];
      if (!q || agentAliases.some((a) => a.includes(q))) {
        list.push({ name: agentName, kind: 'agent', sub: 'AI 助手' });
      }
      const seen = new Set([agentName.toLowerCase(), me.toLowerCase()]);
      const addHuman = (name, sub) => {
        const clean = String(name || '').trim();
        if (!clean || seen.has(clean.toLowerCase())) return;
        seen.add(clean.toLowerCase());
        if (!q || clean.toLowerCase().includes(q)) {
          list.push({ name: clean, kind: 'human', sub: sub || '局域网成员' });
        }
      };
      (roomPeers || []).forEach((p) => addHuman(p, '在线'));
      (commentsCache || []).forEach((c) => {
        if (c.author_kind !== 'agent') addHuman(c.author, '协作成员');
        (c.replies || []).forEach((r) => {
          if (r.author_kind !== 'agent') addHuman(r.author, '协作成员');
        });
      });
      return list.slice(0, 8);
    }

    function closeMentionPopup() {
      mentionState.open = false;
      mentionState.inputEl = null;
      mentionPopup.style.display = 'none';
    }

    function applyMentionSelection(idx) {
      if (!mentionState.open || !mentionState.inputEl) return;
      const item = mentionState.items[idx];
      if (!item) return;
      const el = mentionState.inputEl;
      const pos = typeof el.selectionStart === 'number' ? el.selectionStart : el.value.length;
      const before = el.value.slice(0, mentionState.startIdx);
      const after = el.value.slice(pos);
      const inserted = `@${item.name} `;
      el.value = before + inserted + after;
      const nextCaret = before.length + inserted.length;
      el.focus();
      try { el.setSelectionRange(nextCaret, nextCaret); } catch (_) {}
      closeMentionPopup();
    }

    function renderMentionPopup() {
      if (!mentionState.open || !mentionState.items.length || !mentionState.inputEl) {
        closeMentionPopup();
        return;
      }
      mentionPopup.innerHTML = mentionState.items.map((it, i) => `
        <div class="lo-m-item ${i === mentionState.activeIdx ? 'active' : ''}" data-m-idx="${i}">
          <span class="lo-m-left">
            <span class="lo-avatar" style="width:19px;height:19px;font-size:10px;background:${avatarColor(it.name, it.kind === 'agent')};">${escHtml(avatarInitials(it.name, it.kind === 'agent'))}</span>
            <span class="lo-m-name">${it.kind === 'agent' ? '✦ ' : ''}${escHtml(it.name)}</span>
          </span>
          <span class="lo-m-sub">${escHtml(it.sub)}</span>
        </div>
      `).join('');
      const rect = mentionState.inputEl.getBoundingClientRect();
      mentionPopup.style.display = 'block';
      const popH = mentionPopup.offsetHeight || 120;
      const spaceAbove = rect.top;
      const topPx = spaceAbove > popH + 14 ? (rect.top - popH - 6) : Math.min(window.innerHeight - popH - 8, rect.bottom + 6);
      const leftPx = Math.min(window.innerWidth - 230, Math.max(8, rect.left));
      mentionPopup.style.top = Math.max(8, topPx) + 'px';
      mentionPopup.style.left = leftPx + 'px';
    }

    function updateMentionForInput(el) {
      if (!el || typeof el.value !== 'string') {
        closeMentionPopup();
        return;
      }
      const pos = typeof el.selectionStart === 'number' ? el.selectionStart : el.value.length;
      const head = el.value.slice(0, pos);
      const m = head.match(/(^|[\s，,。：:(（])@([^\s@]{0,24})$/);
      if (!m) {
        closeMentionPopup();
        return;
      }
      const atPos = head.length - m[2].length - 1;
      const items = getMentionCandidates(m[2]);
      if (!items.length) {
        closeMentionPopup();
        return;
      }
      mentionState = { open: true, inputEl: el, startIdx: atPos, items, activeIdx: 0 };
      renderMentionPopup();
    }

    mentionPopup.addEventListener('mousedown', (e) => {
      e.preventDefault();
      const row = e.target.closest('[data-m-idx]');
      if (row) applyMentionSelection(parseInt(row.dataset.mIdx, 10));
    });
    mentionPopup.addEventListener('mousemove', (e) => {
      const row = e.target.closest('[data-m-idx]');
      if (!row) return;
      const idx = parseInt(row.dataset.mIdx, 10);
      if (idx !== mentionState.activeIdx) {
        mentionState.activeIdx = idx;
        renderMentionPopup();
      }
    });
    document.addEventListener('mousedown', (e) => {
      if (mentionState.open && !e.target.closest('#__lo_mention_popup__') && e.target !== mentionState.inputEl) {
        closeMentionPopup();
      }
    });

    function handleMentionKeydown(e) {
      if (!mentionState.open || e.target !== mentionState.inputEl) return false;
      if (e.key === 'ArrowDown') {
        e.preventDefault();
        mentionState.activeIdx = (mentionState.activeIdx + 1) % mentionState.items.length;
        renderMentionPopup();
        return true;
      }
      if (e.key === 'ArrowUp') {
        e.preventDefault();
        mentionState.activeIdx = (mentionState.activeIdx - 1 + mentionState.items.length) % mentionState.items.length;
        renderMentionPopup();
        return true;
      }
      if (e.key === 'Enter' || e.key === 'Tab') {
        e.preventDefault();
        e.stopImmediatePropagation();
        applyMentionSelection(mentionState.activeIdx);
        return true;
      }
      if (e.key === 'Escape') {
        e.preventDefault();
        closeMentionPopup();
        return true;
      }
      return false;
    }

    // Measure exact top/bottom dock offset in Docs so pane aligns flush beneath the Ribbon
    function syncDockGeometry() {
      if (appKind === 'docs') {
        const ribbon = document.querySelector('.ribbon, .ribbon-wrap, header');
        const statusBar = document.querySelector('.status-bar, .statusbar');
        const topPx = ribbon ? Math.max(76, Math.round(ribbon.getBoundingClientRect().bottom)) : 114;
        const bottomPx = statusBar ? Math.max(20, Math.round(statusBar.getBoundingClientRect().height)) : 24;
        document.documentElement.style.setProperty('--lo-pane-top', topPx + 'px');
        document.documentElement.style.setProperty('--lo-pane-bottom', bottomPx + 'px');
      } else {
        document.documentElement.style.setProperty('--lo-pane-top', '48px');
        document.documentElement.style.setProperty('--lo-pane-bottom', '0px');
      }
    }
    window.addEventListener('resize', syncDockGeometry);
    setTimeout(syncDockGeometry, 300);
    setTimeout(syncDockGeometry, 1200);

    function syncQuoteBox() {
      const box = document.getElementById('__lo_quote_box__');
      const txtEl = document.getElementById('__lo_quote_text__');
      if (pinnedAnchor.quote) {
        const prefix = pinnedAnchor.page ? `第 ${pinnedAnchor.page} 页 · ` : (pinnedAnchor.cellRef ? `${pinnedAnchor.cellRef} · ` : '');
        txtEl.textContent = prefix + pinnedAnchor.quote;
        box.classList.add('show');
      } else {
        box.classList.remove('show');
      }
    }

    function updateToggleButtonBadges(openCount) {
      const badge = document.getElementById('__lo_cmt_open_badge__');
      if (badge) badge.textContent = String(openCount);
      const ribbonBtn = document.getElementById('__lo_ribbon_cmt_btn__');
      if (ribbonBtn) {
        const lbl = ribbonBtn.querySelector('.lo-ribbon-cmt-label');
        if (lbl) lbl.textContent = openCount > 0 ? `评论 (${openCount})` : '评论';
        ribbonBtn.classList.toggle('on', paneOpen);
      }
      const univBtn = document.getElementById('__lo_universal_cmt_btn__');
      if (univBtn) {
        univBtn.innerHTML = `${COMMENT_SVG}<span>${openCount > 0 ? `评论 (${openCount})` : '评论'}</span>`;
        univBtn.classList.toggle('on', paneOpen);
      }
    }

    function setPaneOpen(open, anchorSnap, focusInput) {
      paneOpen = !!open;
      syncDockGeometry();
      pane.classList.toggle('open', paneOpen);
      document.body.classList.toggle('lo-comments-open', paneOpen);
      if (anchorSnap && anchorSnap.quote) {
        pinnedAnchor = { ...anchorSnap };
        syncQuoteBox();
      }
      const openCount = commentsCache.filter(c => !c.resolved).length;
      updateToggleButtonBadges(openCount);
      if (paneOpen) {
        loadComments();
        if (focusInput) {
          setTimeout(() => {
            const ta = document.getElementById('__lo_cmt_textarea__');
            if (ta) ta.focus();
          }, 40);
        }
      }
    }

    // 4. Mount top-right Office-native 「评论」 toggle button
    function mountTopRightCommentToggle() {
      if (appKind === 'docs') {
        const cluster = document.querySelector('.ribbon-mode-cluster');
        if (!cluster) return;
        // Dock the slim presence/share chip directly inside the top tab bar (left of mode cluster) so it NEVER covers paper balloons
        const chipEl = document.getElementById('__lanoffice_status_chip__');
        if (chipEl && !chipEl.classList.contains('in-ribbon')) {
          chipEl.classList.add('in-ribbon');
          cluster.insertBefore(chipEl, cluster.firstChild);
        }
        if (document.getElementById('__lo_ribbon_cmt_btn__')) return;
        const btn = document.createElement('button');
        btn.id = '__lo_ribbon_cmt_btn__';
        btn.type = 'button';
        btn.className = 'ribbon-mode-btn';
        btn.setAttribute('data-tip', '内部协作评论（支持 @' + agentName + '，不写入文档原件）');
        btn.innerHTML = `${COMMENT_SVG}<span class="ribbon-mode-text lo-ribbon-cmt-label">评论</span>`;
        btn.onclick = () => setPaneOpen(!paneOpen, null, !paneOpen);
        // Insert right after .ribbon-mode-split ("显示批注") and before "编辑"
        const split = cluster.querySelector('.ribbon-mode-split');
        if (split && split.nextSibling) cluster.insertBefore(btn, split.nextSibling);
        else cluster.appendChild(btn);
        updateToggleButtonBadges(commentsCache.filter(c => !c.resolved).length);
      } else if (!document.getElementById('__lo_universal_cmt_btn__')) {
        const btn = document.createElement('button');
        btn.id = '__lo_universal_cmt_btn__';
        btn.type = 'button';
        btn.innerHTML = `${COMMENT_SVG}<span>评论</span>`;
        btn.onclick = () => setPaneOpen(!paneOpen, null, !paneOpen);
        document.body.appendChild(btn);
        updateToggleButtonBadges(commentsCache.filter(c => !c.resolved).length);
      }
    }

    // 5. Rewrite GenOffice Docs' floating selection trigger (.ai-ask-trigger) label to 「评论」
    function relabelFloatingTriggers() {
      document.querySelectorAll('button.ai-ask-trigger').forEach((btn) => {
        if (btn.dataset.loRelabeled === '1') return;
        btn.dataset.loRelabeled = '1';
        btn.innerHTML = `${COMMENT_SVG}<span>评论</span>`;
        btn.setAttribute('title', '针对所选内容添加评论');
      });
    }

    const domObserver = new MutationObserver(() => {
      mountTopRightCommentToggle();
      relabelFloatingTriggers();
    });
    domObserver.observe(document.documentElement, { childList: true, subtree: true });
    setTimeout(mountTopRightCommentToggle, 400);
    setTimeout(mountTopRightCommentToggle, 1400);

    // Non-docs universal floating selection 「评论」 pill (PDF / Slides / Sheets)
    let selFloatBtn = null;
    if (appKind !== 'docs') {
      selFloatBtn = document.createElement('button');
      selFloatBtn.id = '__lo_sel_cmt_btn__';
      selFloatBtn.type = 'button';
      selFloatBtn.innerHTML = `${COMMENT_SVG}<span>评论</span>`;
      selFloatBtn.onmousedown = (e) => { e.preventDefault(); e.stopPropagation(); };
      selFloatBtn.onclick = (e) => {
        e.preventDefault();
        e.stopPropagation();
        selFloatBtn.style.display = 'none';
        const snap = readSelectionSnapshot() || latestSelection;
        setPaneOpen(true, snap, true);
      };
      document.body.appendChild(selFloatBtn);

      document.addEventListener('mouseup', () => {
        setTimeout(() => {
          const snap = readSelectionSnapshot();
          if (!snap || snap.quote.length < 2) {
            selFloatBtn.style.display = 'none';
            return;
          }
          const sel = window.getSelection();
          if (!sel || sel.rangeCount === 0) return;
          const rect = sel.getRangeAt(0).getBoundingClientRect();
          if (rect.width < 4 && rect.height < 4) return;
          selFloatBtn.style.left = Math.min(window.innerWidth - 110, Math.max(12, rect.right - 20)) + 'px';
          selFloatBtn.style.top = Math.min(window.innerHeight - 48, rect.bottom + 8) + 'px';
          selFloatBtn.style.display = 'inline-flex';
        }, 30);
      });
    }

    // Intercept Docs floating .ai-ask-trigger & top Ribbon 「AI 处理批注」 / 「AI 总结修订」
    document.addEventListener('mousedown', (e) => {
      const trigger = e.target && e.target.closest ? e.target.closest('button.ai-ask-trigger') : null;
      if (trigger) {
        e.preventDefault();
        e.stopImmediatePropagation();
        const snap = readSelectionSnapshot() || latestSelection;
        setPaneOpen(true, snap, true);
      }
    }, true);

    document.addEventListener('click', async (e) => {
      const btn = e.target && e.target.closest ? e.target.closest('button') : null;
      if (!btn || btn.closest('#__lanoffice_comments_pane__, #__lanoffice_status_chip__')) return;

      // 1) Floating selection pill 「评论」
      if (btn.classList.contains('ai-ask-trigger')) {
        e.preventDefault();
        e.stopImmediatePropagation();
        const snap = readSelectionSnapshot() || latestSelection;
        setPaneOpen(true, snap, true);
        return;
      }

      // 2) Top Review ribbon 「AI 处理批注」 or 「AI 总结修订」
      if (btn.classList.contains('rb-big')) {
        const tip = btn.getAttribute('data-tip') || '';
        const text = (btn.innerText || '').trim();
        let action = '';
        if (tip.includes('AI 逐条处理') || text.includes('AI 处理批注')) {
          action = 'process_comments';
        } else if (tip.includes('AI 通读') || text.includes('AI 总结修订')) {
          action = 'summarize_revisions';
        }
        if (action && fileId) {
          e.preventDefault();
          e.stopImmediatePropagation();
          if (window.__LANOFFICE_FLUSH_SAVE__) {
            await window.__LANOFFICE_FLUSH_SAVE__();
          }
          setPaneOpen(true, null, false);
          window.__LANOFFICE_TOAST__(`正在交由 ${agentName} 处理…`, false);
          try {
            const res = await fetch(`/api/office/files/${encodeURIComponent(fileId)}/process-docx-comments`, {
              method: 'POST',
              headers: { 'Content-Type': 'application/json' },
              body: JSON.stringify({ action, author: getUserName() }),
            });
            const data = await res.json().catch(() => ({}));
            if (!res.ok) {
              window.__LANOFFICE_TOAST__(data.error || '无法发起批注处理', false);
            } else {
              await loadComments();
            }
          } catch (err) {
            window.__LANOFFICE_TOAST__('请求失败：' + String(err), false);
          }
        }
      }
    }, true);

    // Pane header & composer actions
    document.getElementById('__lo_pane_close__').onclick = () => setPaneOpen(false);
    document.getElementById('__lo_quote_clear__').onclick = () => {
      pinnedAnchor = { quote: '', context: '', page: 0, cellRef: '' };
      syncQuoteBox();
    };
    document.getElementById('__lo_flt_open__').onclick = () => {
      currentFilter = 'open';
      document.getElementById('__lo_flt_open__').classList.add('active');
      document.getElementById('__lo_flt_all__').classList.remove('active');
      renderComments(commentsCache);
    };
    document.getElementById('__lo_flt_all__').onclick = () => {
      currentFilter = 'all';
      document.getElementById('__lo_flt_all__').classList.add('active');
      document.getElementById('__lo_flt_open__').classList.remove('active');
      renderComments(commentsCache);
    };
    document.getElementById('__lo_toggle_collapse_all__').onclick = () => {
      const visible = currentFilter === 'open' ? commentsCache.filter(c => !c.resolved) : commentsCache;
      if (!visible.length) return;
      const allCollapsed = visible.every(c => collapsedIds.has(c.id));
      if (allCollapsed) {
        visible.forEach(c => collapsedIds.delete(c.id));
      } else {
        visible.forEach(c => collapsedIds.add(c.id));
      }
      persistCollapsed();
      renderComments(commentsCache);
    };
    document.getElementById('__lo_reset_ctx__').onclick = async () => {
      if (!fileId) return;
      await fetch('/api/v1/agent/reset', {
        method: 'POST',
        headers: { 'Content-Type': 'application/json' },
        body: JSON.stringify({ file_id: fileId }),
      }).catch(() => {});
      window.__LANOFFICE_TOAST__(`已重置本文件的 ${agentName} 对话上下文`, false);
    };
    document.getElementById('__lo_insert_at__').onclick = () => {
      const ta = document.getElementById('__lo_cmt_textarea__');
      if (!ta) return;
      const prefix = `@${agentName} `;
      if (!ta.value.includes(`@${agentName}`)) {
        ta.value = prefix + ta.value;
      }
      ta.focus();
      ta.setSelectionRange(ta.value.length, ta.value.length);
    };

    function formatInlineMd(raw) {
      const safeName = agentName.replace(/[.*+?^${}()|[\]\\]/g, '\\$&');
      const agentRe = new RegExp(`(@(?:${safeName}|lawrence|ai|agent|助手))`, 'gi');
      let out = escHtml(raw);
      out = out.replace(/`([^`]+)`/g, '<code style="font-family:ui-monospace,Menlo,monospace;font-size:11.5px;padding:1px 4px;border-radius:4px;background:#F1F5F9;">$1</code>');
      out = out.replace(/\*\*([^*]+)\*\*/g, '<strong>$1</strong>');
      out = out.replace(/\*([^*\n]+)\*/g, '<em>$1</em>');
      out = out.replace(agentRe, '<span class="lo-mention-tag">$1</span>');
      out = out.replace(/(^|[\s，,。：:])(@[^\s@<>&]{1,20})/g, (m, pre, tag) => {
        if (tag.toLowerCase() === '@' + agentName.toLowerCase()) return m;
        return `${pre}<span class="lo-mention-tag human">${tag}</span>`;
      });
      return out;
    }

    function formatBodyHtml(text) {
      let src = String(text || '').replace(/\r\n/g, '\n');
      src = src.replace(/\|\s*\|\s*(?=-{2,}|[^\n|]+\|)/g, '|\n|');
      src = src.replace(/([^\n|])\s*(\|[^\n]+\|\n\|[\s:\-|]+\|)/g, '$1\n$2');
      const blocks = [];
      src = src.replace(/```([^\n]*)\n([\s\S]*?)```/g, (_, _lang, code) => {
        const idx = blocks.length;
        blocks.push(`<pre style="margin:6px 0;padding:8px;border-radius:6px;overflow-x:auto;background:#F8FAFC;border:1px solid #E2E8F0;font-size:11.5px;"><code>${escHtml(code.replace(/\n$/, ''))}</code></pre>`);
        return `\n@@CB_${idx}@@\n`;
      });
      const lines = src.split('\n');
      const html = [];
      let i = 0;
      while (i < lines.length) {
        const ln = lines[i];
        if (!ln.trim()) { i++; continue; }
        const cb = ln.trim().match(/^@@CB_(\d+)@@$/);
        if (cb) { html.push(blocks[parseInt(cb[1], 10)]); i++; continue; }
        if (/^\s*\|.*\|\s*$/.test(ln)) {
          const rows = [];
          let j = i;
          while (j < lines.length && /^\s*\|.*\|\s*$/.test(lines[j])) {
            rows.push(lines[j].trim().replace(/^\||\|$/g, '').split('|').map(c => c.trim()));
            j++;
          }
          if (rows.length >= 2 && rows[1].every(c => /^:?-{2,}:?$/.test(c))) {
            const thead = `<thead><tr>${rows[0].map(c => `<th style="padding:4px 7px;border-bottom:1px solid #E2E8F0;background:#F8FAFC;text-align:left;font-weight:600;white-space:nowrap;">${formatInlineMd(c)}</th>`).join('')}</tr></thead>`;
            const tbody = `<tbody>${rows.slice(2).map(r => `<tr>${r.map(c => `<td style="padding:4px 7px;border-bottom:1px solid #F1F5F9;vertical-align:top;">${formatInlineMd(c)}</td>`).join('')}</tr>`).join('')}</tbody>`;
            html.push(`<div style="margin:6px 0;overflow-x:auto;border:1px solid #E2E8F0;border-radius:6px;"><table style="width:100%;border-collapse:collapse;font-size:11.5px;line-height:1.45;">${thead}${tbody}</table></div>`);
            i = j;
            continue;
          }
        }
        const hm = ln.match(/^(#{1,4})\s+(.+)$/);
        if (hm) { html.push(`<div style="font-weight:600;margin:6px 0 3px;">${formatInlineMd(hm[2])}</div>`); i++; continue; }
        if (/^\s*>\s?/.test(ln)) {
          const bq = [];
          while (i < lines.length && /^\s*>\s?/.test(lines[i])) { bq.push(formatInlineMd(lines[i].replace(/^\s*>\s?/, ''))); i++; }
          html.push(`<blockquote style="margin:5px 0;padding:4px 9px;border-left:3px solid #2563EB;background:#F8FAFC;color:#475569;border-radius:0 5px 5px 0;">${bq.join('<br/>')}</blockquote>`);
          continue;
        }
        if (/^\s*[-*•]\s+/.test(ln)) {
          const ul = [];
          while (i < lines.length && /^\s*[-*•]\s+/.test(lines[i])) { ul.push(`<li>${formatInlineMd(lines[i].replace(/^\s*[-*•]\s+/, ''))}</li>`); i++; }
          html.push(`<ul style="margin:4px 0 6px;padding-left:18px;">${ul.join('')}</ul>`);
          continue;
        }
        if (/^\s*\d+\.\s+/.test(ln)) {
          const ol = [];
          while (i < lines.length && /^\s*\d+\.\s+/.test(lines[i])) { ol.push(`<li>${formatInlineMd(lines[i].replace(/^\s*\d+\.\s+/, ''))}</li>`); i++; }
          html.push(`<ol style="margin:4px 0 6px;padding-left:18px;">${ol.join('')}</ol>`);
          continue;
        }
        const pl = [];
        while (i < lines.length && lines[i].trim() && !/^\s*\|.*\|\s*$/.test(lines[i]) && !/^(#{1,4})\s+/.test(lines[i]) && !/^\s*>\s?/.test(lines[i]) && !/^\s*[-*•]\s+/.test(lines[i]) && !/^\s*\d+\.\s+/.test(lines[i]) && !/^@@CB_\d+@@$/.test(lines[i].trim())) {
          pl.push(formatInlineMd(lines[i]));
          i++;
        }
        html.push(`<p style="margin:0 0 5px;">${pl.join('<br/>')}</p>`);
      }
      return html.join('');
    }

    function renderComments(items) {
      commentsCache = Array.isArray(items) ? items : [];
      const openCount = commentsCache.filter(c => !c.resolved).length;
      updateToggleButtonBadges(openCount);

      const listEl = document.getElementById('__lo_thread_list__');
      if (!listEl) return;

      const filtered = currentFilter === 'open' ? commentsCache.filter(c => !c.resolved) : commentsCache;
      const toggleAllBtn = document.getElementById('__lo_toggle_collapse_all__');
      if (toggleAllBtn) {
        const allFolded = filtered.length > 0 && filtered.every(c => collapsedIds.has(c.id));
        toggleAllBtn.textContent = allFolded ? '⊞' : '⊟';
        toggleAllBtn.title = allFolded ? '全部展开' : '全部折叠收起';
      }

      if (!filtered.length) {
        listEl.innerHTML = `<div class="lo-empty">
          ${currentFilter === 'open' ? '暂无未解决评论' : '暂无评论'}<br/>
          划选正文点击「评论」，或键入 <b>@${escHtml(agentName)}</b> 发起审阅讨论。<br/>
          评论仅保存在局域网工作区，不会污染对外发送的原件。
        </div>`;
        return;
      }

      // Preserve active reply input focus/value across live refreshes
      const activeEl = document.activeElement;
      const activeReplyCid = activeEl && activeEl.dataset ? activeEl.dataset.replyFor : '';
      const activeReplyVal = activeReplyCid ? activeEl.value : '';
      const activeSelStart = activeReplyCid && typeof activeEl.selectionStart === 'number' ? activeEl.selectionStart : -1;

      const ordered = [...filtered].reverse();
      listEl.innerHTML = ordered.map((c) => {
        const isAgent = c.author_kind === 'agent';
        const isCollapsed = collapsedIds.has(c.id);
        const quote = (c.locator && c.locator.quote) || c.anchor || '';
        const pagePrefix = c.locator && c.locator.page ? `P${c.locator.page} · ` : (c.locator && c.locator.cell_ref ? `${c.locator.cell_ref} · ` : '');
        const quoteHtml = quote
          ? `<div class="lo-card-quote" data-jump-quote="${escHtml(quote)}" title="点击定位原文">${escHtml(pagePrefix + quote)}</div>`
          : '';

        let aiHtml = '';
        if (c.ai_status === 'running') {
          const lastStep = (c.ai_steps && c.ai_steps.length) ? c.ai_steps[c.ai_steps.length - 1] : `正在连接 ${agentName}…`;
          aiHtml = `<div class="lo-ai-progress"><div>✦ ${escHtml(agentName)} 处理中…</div><div style="color:#3B82F6;">${escHtml(lastStep)}</div></div>`;
        } else if (c.ai_status === 'pending_approval') {
          aiHtml = `<div class="lo-ai-progress"><div>⏸ 等待主办人放行 @${escHtml(agentName)}</div>${
            isHostViewer && c.ai_run_id
              ? `<div class="lo-approve-row">
                  <button style="background:#16A34A;color:#fff;" data-approve-run="${escHtml(c.ai_run_id)}" data-approve-val="1">批准执行</button>
                  <button style="background:#E5E7EB;color:#374151;" data-approve-run="${escHtml(c.ai_run_id)}" data-approve-val="0">拒绝</button>
                </div>`
              : ''
          }</div>`;
        } else if (c.ai_status === 'error' && c.ai_error) {
          aiHtml = `<div class="lo-ai-error">执行异常：${escHtml(c.ai_error)}</div>`;
        }

        const replies = c.replies || [];
        const repliesHtml = replies.length
          ? `<div class="lo-replies">${replies.map((r) => {
              const rAgent = r.author_kind === 'agent';
              const syncTag = r.doc_updated
                ? `<span class="lo-doc-sync-tag">✓ 已同步正文/批注${r.doc_version ? ` · v${r.doc_version}` : ''}</span>`
                : '';
              const nestedRefHtml = r.reply_to_author
                ? `<div class="lo-reply-quote-chip" data-jump-reply="${escHtml(r.reply_to_id || '')}" title="点击定位所回复的发言">↪ 回复 ${escHtml(r.reply_to_author)}${r.reply_to_excerpt ? '：' + escHtml(r.reply_to_excerpt) : ''}</div>`
                : '';
              return `<div class="lo-reply ${rAgent ? 'agent' : ''}" data-rid="${escHtml(r.id)}">
                <div class="lo-reply-hdr">
                  <span style="font-weight:600;color:${rAgent ? '#1D4ED8' : '#1F2329'};">${rAgent ? '✦ ' : ''}${escHtml(r.author)}</span>
                  <span style="display:inline-flex;align-items:center;gap:5px;">
                    ${syncTag}
                    <span class="lo-time">${formatRelTime(r.created_at_ms)}</span>
                    <button type="button" class="lo-reply-act-btn" data-reply-to-cid="${escHtml(c.id)}" data-reply-to-rid="${escHtml(r.id)}" data-reply-to-author="${escHtml(r.author)}" data-reply-to-agent="${rAgent ? '1' : '0'}" data-reply-to-excerpt="${escHtml(String(r.body || '').slice(0, 80))}">回复</button>
                  </span>
                </div>
                ${nestedRefHtml}
                <div class="lo-card-body">${formatBodyHtml(r.body)}</div>
              </div>`;
            }).join('')}</div>`
          : '';

        const target = replyTargets.get(c.id);
        const replyTargetHtml = target
          ? `<div class="lo-reply-target-bar">
              <span>↪ 回复 ${escHtml(target.replyToAuthor)}${target.replyToExcerpt ? '：“' + escHtml(target.replyToExcerpt) + '”' : ''}</span>
              <button type="button" data-clear-reply-target="${escHtml(c.id)}" title="取消引用回复">✕</button>
            </div>`
          : '';

        const hasAgentReply = replies.some(r => r.author_kind === 'agent');
        const summaryLeft = c.ai_status === 'running'
          ? `✦ ${escHtml(agentName)} 处理中…`
          : (replies.length > 0
              ? `▸ ${replies.length} 条回复${hasAgentReply ? `（含 ✦ ${escHtml(agentName)}）` : ''}`
              : '▸ 点击展开回复');
        const collapsedSummaryHtml = `<div class="lo-collapsed-summary" data-toggle-collapse="${escHtml(c.id)}"><span>${summaryLeft}</span><span>展开</span></div>`;

        const chevronSvg = isCollapsed
          ? `<svg width="15" height="15" viewBox="0 0 16 16" fill="none" stroke="currentColor" stroke-width="1.8" stroke-linecap="round" stroke-linejoin="round"><path d="M4 6l4 4 4-4"/></svg>`
          : `<svg width="15" height="15" viewBox="0 0 16 16" fill="none" stroke="currentColor" stroke-width="1.8" stroke-linecap="round" stroke-linejoin="round"><path d="M4 10l4-4 4 4"/></svg>`;

        return `<div class="lo-card ${c.resolved ? 'resolved' : ''} ${isCollapsed ? 'collapsed' : ''}" data-cid="${escHtml(c.id)}">
          <div class="lo-card-hdr">
            <div class="lo-author-row">
              <span class="lo-avatar" style="background:${avatarColor(c.author, isAgent)};">${escHtml(avatarInitials(c.author, isAgent))}</span>
              <span class="lo-author-name">${escHtml(c.author)}</span>
              <span class="lo-time">${formatRelTime(c.created_at_ms)}</span>
            </div>
            <div class="lo-card-tools">
              <button class="lo-collapse-btn" data-toggle-collapse="${escHtml(c.id)}" title="${isCollapsed ? '展开评论' : '折叠收起'}">${chevronSvg}</button>
              <span class="lo-tools-sep"></span>
              <button data-toggle-resolve="${escHtml(c.id)}" data-resolved="${c.resolved ? '1' : '0'}" title="${c.resolved ? '重新打开' : '标记已解决'}">${c.resolved ? '↺' : '✓'}</button>
              <button data-del-cid="${escHtml(c.id)}" title="删除评论">✕</button>
            </div>
          </div>
          ${quoteHtml}
          <div class="lo-card-body lo-root-body">${formatBodyHtml(c.body)}</div>
          ${collapsedSummaryHtml}
          ${aiHtml}
          ${repliesHtml}
          ${replyTargetHtml}
          <div class="lo-reply-compose">
            <input type="text" data-reply-for="${escHtml(c.id)}" placeholder="${target ? `回复 ${escHtml(target.replyToAuthor)}（键入 @ 可选成员或 ${escHtml(agentName)}）…` : `回复…（键入 @ 可选 ${escHtml(agentName)} 或成员）`}" />
            <button type="button" data-send-reply="${escHtml(c.id)}">回复</button>
          </div>
        </div>`;
      }).join('');

      if (activeReplyCid) {
        const nextInp = listEl.querySelector(`input[data-reply-for="${CSS.escape(activeReplyCid)}"]`);
        if (nextInp) {
          nextInp.value = activeReplyVal;
          nextInp.focus();
          if (activeSelStart >= 0) {
            try { nextInp.setSelectionRange(activeSelStart, activeSelStart); } catch (_) {}
          }
        }
      }
    }

    async function loadComments() {
      if (!fileId) return;
      const res = await fetch(`/api/office/files/${encodeURIComponent(fileId)}/comments?t=${Date.now()}`).then(r => r.ok ? r.json() : null).catch(() => null);
      if (!res) return;
      if (typeof res.is_host === 'boolean') isHostViewer = res.is_host;
      if (Array.isArray(res.peers)) roomPeers = res.peers;
      renderComments(res.comments || []);
      // Belt-and-suspenders hot-reload check: if backend file_version advanced beyond local loaded version
      const localVer = typeof window.__LANOFFICE_LAST_SAVED_VER__ === 'function' ? window.__LANOFFICE_LAST_SAVED_VER__() : 0;
      if (res.file_version && localVer && res.file_version > localVer) {
        const isDirty = typeof window.__LANOFFICE_IS_DIRTY__ === 'function' && window.__LANOFFICE_IS_DIRTY__();
        if (!isDirty && typeof window.__LANOFFICE_RELOAD_INPLACE__ === 'function') {
          window.__LANOFFICE_RELOAD_INPLACE__();
        }
      }
    }
    window.__LANOFFICE_REFRESH_COMMENTS__ = loadComments;

    async function submitNewComment() {
      const ta = document.getElementById('__lo_cmt_textarea__');
      const btn = document.getElementById('__lo_cmt_post__');
      const body = (ta.value || '').trim();
      if (!body || !fileId) return;
      btn.disabled = true;
      try {
        // Flush any dirty browser edits to disk BEFORE dispatching @Lawrence so disk .docx is 100% fresh!
        if (/@/.test(body) && window.__LANOFFICE_FLUSH_SAVE__) {
          await window.__LANOFFICE_FLUSH_SAVE__();
        }
        const loc = {
          surface: appKind,
          quote: pinnedAnchor.quote || '',
          context: pinnedAnchor.context || '',
          page: pinnedAnchor.page || 0,
          cell_ref: pinnedAnchor.cellRef || '',
        };
        const res = await fetch(`/api/office/files/${encodeURIComponent(fileId)}/comments`, {
          method: 'POST',
          headers: { 'Content-Type': 'application/json' },
          body: JSON.stringify({
            author: getUserName(),
            author_kind: 'human',
            anchor: loc.quote,
            locator: loc,
            body,
          }),
        });
        if (!res.ok) {
          const err = await res.json().catch(() => ({}));
          window.__LANOFFICE_TOAST__('发布失败：' + (err.error || res.status), false);
          return;
        }
        ta.value = '';
        pinnedAnchor = { quote: '', context: '', page: 0, cellRef: '' };
        syncQuoteBox();
        await loadComments();
      } finally {
        btn.disabled = false;
      }
    }

    document.getElementById('__lo_cmt_post__').onclick = submitNewComment;
    const topTextarea = document.getElementById('__lo_cmt_textarea__');
    topTextarea.addEventListener('input', () => updateMentionForInput(topTextarea));
    topTextarea.addEventListener('click', () => updateMentionForInput(topTextarea));
    topTextarea.addEventListener('keydown', (e) => {
      if (handleMentionKeydown(e)) return;
      if ((e.metaKey || e.ctrlKey) && e.key === 'Enter') {
        e.preventDefault();
        submitNewComment();
      }
    });

    async function sendThreadReply(cid, inpEl) {
      const body = (inpEl && inpEl.value ? inpEl.value : '').trim();
      if (!body || !fileId || !cid) return;
      closeMentionPopup();
      inpEl.disabled = true;
      const target = replyTargets.get(cid) || null;
      try {
        if (/@/.test(body) && window.__LANOFFICE_FLUSH_SAVE__) {
          await window.__LANOFFICE_FLUSH_SAVE__();
        }
        const payload = { author: getUserName(), author_kind: 'human', body };
        if (target) {
          payload.reply_to_id = target.replyToId;
          payload.reply_to_author = target.replyToAuthor;
          payload.reply_to_excerpt = target.replyToExcerpt;
        }
        const res = await fetch(`/api/office/files/${encodeURIComponent(fileId)}/comments/${encodeURIComponent(cid)}/replies`, {
          method: 'POST',
          headers: { 'Content-Type': 'application/json' },
          body: JSON.stringify(payload),
        });
        if (res.ok) {
          inpEl.value = '';
          replyTargets.delete(cid);
          collapsedIds.delete(cid);
          persistCollapsed();
          await loadComments();
        }
      } finally {
        inpEl.disabled = false;
      }
    }

    // Delegated clicks, input (@ autocomplete) & Enter inside thread list
    const listContainer = document.getElementById('__lo_thread_list__');
    listContainer.addEventListener('input', (e) => {
      if (e.target.matches('input[data-reply-for]')) {
        updateMentionForInput(e.target);
      }
    });
    listContainer.addEventListener('click', async (e) => {
      const toggleCollapseEl = e.target.closest('[data-toggle-collapse]');
      if (toggleCollapseEl) {
        const cid = toggleCollapseEl.dataset.toggleCollapse;
        if (collapsedIds.has(cid)) collapsedIds.delete(cid);
        else collapsedIds.add(cid);
        persistCollapsed();
        renderComments(commentsCache);
        return;
      }
      const replyToBtn = e.target.closest('[data-reply-to-rid]');
      if (replyToBtn) {
        const cid = replyToBtn.dataset.replyToCid;
        const rid = replyToBtn.dataset.replyToRid;
        const rAuthor = replyToBtn.dataset.replyToAuthor || '';
        const rExcerpt = replyToBtn.dataset.replyToExcerpt || '';
        const rIsAgent = replyToBtn.dataset.replyToAgent === '1';
        replyTargets.set(cid, { replyToId: rid, replyToAuthor: rAuthor, replyToExcerpt: rExcerpt });
        collapsedIds.delete(cid);
        persistCollapsed();
        renderComments(commentsCache);
        const inp = listContainer.querySelector(`input[data-reply-for="${CSS.escape(cid)}"]`);
        if (inp) {
          if (rIsAgent && !inp.value.includes('@' + agentName)) {
            inp.value = `@${agentName} ` + inp.value;
          }
          inp.focus();
          try { inp.setSelectionRange(inp.value.length, inp.value.length); } catch (_) {}
        }
        return;
      }
      const clearTargetBtn = e.target.closest('[data-clear-reply-target]');
      if (clearTargetBtn) {
        replyTargets.delete(clearTargetBtn.dataset.clearReplyTarget);
        renderComments(commentsCache);
        return;
      }
      const jumpReplyEl = e.target.closest('[data-jump-reply]');
      if (jumpReplyEl && jumpReplyEl.dataset.jumpReply) {
        const targetNode = listContainer.querySelector(`.lo-reply[data-rid="${CSS.escape(jumpReplyEl.dataset.jumpReply)}"]`);
        if (targetNode) {
          targetNode.scrollIntoView({ behavior: 'smooth', block: 'nearest' });
          targetNode.classList.add('flash');
          setTimeout(() => targetNode.classList.remove('flash'), 1200);
        }
        return;
      }
      const quoteEl = e.target.closest('[data-jump-quote]');
      if (quoteEl) {
        jumpToQuoteInDocument(quoteEl.dataset.jumpQuote);
        return;
      }
      const resBtn = e.target.closest('[data-toggle-resolve]');
      if (resBtn) {
        const cid = resBtn.dataset.toggleResolve;
        const nextResolved = resBtn.dataset.resolved !== '1';
        await fetch(`/api/office/files/${encodeURIComponent(fileId)}/comments/${encodeURIComponent(cid)}`, {
          method: 'PATCH',
          headers: { 'Content-Type': 'application/json' },
          body: JSON.stringify({ resolved: nextResolved, actor: getUserName() }),
        });
        await loadComments();
        return;
      }
      const delBtn = e.target.closest('[data-del-cid]');
      if (delBtn) {
        const cid = delBtn.dataset.delCid;
        replyTargets.delete(cid);
        collapsedIds.delete(cid);
        persistCollapsed();
        await fetch(`/api/office/files/${encodeURIComponent(fileId)}/comments/${encodeURIComponent(cid)}`, {
          method: 'DELETE',
        });
        await loadComments();
        return;
      }
      const sendRepBtn = e.target.closest('[data-send-reply]');
      if (sendRepBtn) {
        const cid = sendRepBtn.dataset.sendReply;
        const inp = listContainer.querySelector(`input[data-reply-for="${CSS.escape(cid)}"]`);
        await sendThreadReply(cid, inp);
        return;
      }
      const approveBtn = e.target.closest('[data-approve-run]');
      if (approveBtn) {
        await fetch('/api/v1/agent/approve', {
          method: 'POST',
          headers: { 'Content-Type': 'application/json' },
          body: JSON.stringify({
            run_id: approveBtn.dataset.approveRun,
            approve: approveBtn.dataset.approveVal === '1',
          }),
        });
        await loadComments();
      }
    });

    listContainer.addEventListener('keydown', (e) => {
      if (handleMentionKeydown(e)) return;
      if (e.key === 'Enter' && !e.shiftKey && e.target.matches('input[data-reply-for]')) {
        e.preventDefault();
        sendThreadReply(e.target.dataset.replyFor, e.target);
      }
    });

    // Initial background count load + periodic fallback refresh while any AI job is running
    loadComments();
    setInterval(() => {
      if (commentsCache.some(c => c.ai_status === 'running')) {
        loadComments();
      }
    }, 2500);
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
      startRealTimeAutoSave();

      if (fileMeta && fileMeta.room_id && window.AgentLiteCollab && window.AgentLiteCollab.mountCollabOverlay) {
        window.AgentLiteCollab.mountCollabOverlay({
          wsUrl: buildWSUrl(fileMeta.room_id),
          surface: appKind,
          onEvent(ev) {
            if (!ev || !ev.kind) return;
            if (ev.kind === 'office_doc_updated') {
              const localVer = typeof window.__LANOFFICE_LAST_SAVED_VER__ === 'function' ? window.__LANOFFICE_LAST_SAVED_VER__() : 0;
              if (ev.count && localVer && ev.count <= localVer) return;
              const isDirty = typeof window.__LANOFFICE_IS_DIRTY__ === 'function' && window.__LANOFFICE_IS_DIRTY__();
              if (!isDirty && typeof window.__LANOFFICE_RELOAD_INPLACE__ === 'function') {
                window.__LANOFFICE_RELOAD_INPLACE__();
                window.__LANOFFICE_TOAST__ && window.__LANOFFICE_TOAST__(`${ev.actor_name || '协作成员'} 已更新文档 (v${ev.count || '?'})`, false);
              } else {
                window.__LANOFFICE_TOAST__ && window.__LANOFFICE_TOAST__(`${ev.actor_name || '协作成员'} 保存了新版 v${ev.count || '?'}`, true);
              }
            } else if (ev.kind === 'office_comment_added' || ev.kind === 'office_comment_updated') {
              window.__LANOFFICE_REFRESH_COMMENTS__ && window.__LANOFFICE_REFRESH_COMMENTS__();
              if (ev.kind === 'office_comment_added' && ev.actor_name !== getUserName()) {
                window.__LANOFFICE_TOAST__ && window.__LANOFFICE_TOAST__(`${ev.actor_name} 发表了新评论`, false);
              }
            } else if (ev.kind === 'agent_approval_needed') {
              window.__LANOFFICE_REFRESH_COMMENTS__ && window.__LANOFFICE_REFRESH_COMMENTS__();
              window.__LANOFFICE_TOAST__ && window.__LANOFFICE_TOAST__(ev.text || '评论区有待批准的 AI 请求', false);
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
