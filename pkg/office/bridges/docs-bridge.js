// Pure-Browser window.desktop bridge for GenOffice Docs inside LanOffice (zero Electron)
(function () {
  'use strict';
  if (window.desktop) return;
  window.__LANOFFICE_APP__ = 'docs';

  const params = new URLSearchParams(location.search);
  const fileId = params.get('doc') || '';
  let pendingConsumed = false;
  let currentFileMeta = null;
  const noopUnsub = () => () => {};

  function getAuthor() {
    return (typeof window.__LANOFFICE_USER__ === 'function' ? window.__LANOFFICE_USER__() : localStorage.getItem('lanoffice_user_name')) || '局域网作者';
  }

  async function resolveMeta() {
    if (currentFileMeta) return currentFileMeta;
    if (fileId) {
      const r = await fetch(`/api/office/files/${encodeURIComponent(fileId)}`);
      if (r.ok) {
        currentFileMeta = await r.json();
        return currentFileMeta;
      }
    }
    return null;
  }

  function triggerDownload(name, buf) {
    const blob = new Blob([buf], { type: 'application/vnd.openxmlformats-officedocument.wordprocessingml.document' });
    const url = URL.createObjectURL(blob);
    const a = document.createElement('a');
    a.href = url;
    a.download = name.endsWith('.docx') ? name : name + '.docx';
    a.click();
    setTimeout(() => URL.revokeObjectURL(url), 4000);
  }

  const base = {
    getLanguage: async () => 'zh',
    getTheme: async () => 'light',
    getDocumentTheme: async () => 'follow',
    onThemeChanged: noopUnsub,
    onDocumentThemeChanged: noopUnsub,
    getMeasurementUnit: async () => 'cm',
    setMeasurementUnit: async () => {},
    onMeasurementUnitChanged: noopUnsub,
    getAiPanelPrefs: async () => ({ open: false }),
    onAiPanelPrefsChanged: noopUnsub,
    getAuthorName: async () => getAuthor(),
    onAuthorNameChanged: noopUnsub,
    consumePendingOpenDocx: async () => {
      if (pendingConsumed || !fileId) return null;
      pendingConsumed = true;
      const meta = await resolveMeta();
      if (!meta) return null;
      return {
        path: `/api/office/files/${meta.id}/raw`,
        name: meta.name,
        dataUrl: `/api/office/files/${meta.id}/raw?t=${Date.now()}`,
        hash: meta.sha256 || ('lan-' + meta.id),
      };
    },
    consumeNewBlankDoc: async () => !fileId,
    consumeAiDocContent: async () => null,
    consumeHeadlessExport: async () => null,
    headlessExportDone: () => {},
    saveDocx: async (_path, arrayBuffer, auto) => {
      if (!fileId) return { ok: false, error: 'no file id' };
      try {
        const res = await fetch(`/api/office/files/${encodeURIComponent(fileId)}/raw`, {
          method: 'PUT',
          headers: {
            'Content-Type': 'application/vnd.openxmlformats-officedocument.wordprocessingml.document',
            'X-LanOffice-Author': encodeURIComponent(getAuthor()),
          },
          body: arrayBuffer,
        });
        if (!res.ok) return { ok: false, error: 'HTTP ' + res.status };
        const updated = await res.json();
        currentFileMeta = updated;
        if (!auto && window.__LANOFFICE_TOAST__) {
          window.__LANOFFICE_TOAST__(`已无损保存至局域网工作区（v${updated.version}）`, false);
        }
        return { ok: true, path: `/api/office/files/${updated.id}/raw` };
      } catch (e) {
        return { ok: false, error: String(e) };
      }
    },
    saveDocxNew: async (defaultName, arrayBuffer) => {
      const name = defaultName || '新建文档.docx';
      const fd = new FormData();
      fd.append('file', new Blob([arrayBuffer]), name.endsWith('.docx') ? name : name + '.docx');
      fd.append('author', getAuthor());
      const res = await fetch('/api/office/files/upload', { method: 'POST', body: fd });
      if (!res.ok) return { ok: false, error: 'HTTP ' + res.status };
      const created = await res.json();
      history.replaceState(null, '', `/office/docs/?doc=${encodeURIComponent(created.id)}`);
      window.__LANOFFICE_TOAST__ && window.__LANOFFICE_TOAST__('已保存到工作区：' + created.name, false);
      return { ok: true, path: `/api/office/files/${created.id}/raw` };
    },
    saveDocxAs: async (defaultName, arrayBuffer) => {
      triggerDownload(defaultName || (currentFileMeta && currentFileMeta.name) || 'document.docx', arrayBuffer);
      return { ok: true, path: defaultName || 'document.docx' };
    },
    writeRecoveryCopy: async () => ({ ok: true }),
    getRecentFiles: async () => [],
    getSystemLocale: async () => 'zh-CN',
    listTemplates: async () => [],
    listThemes: async () => [],
    listDocsTabs: async () => [],
    listPrinters: async () => [],
    keyCatalog: async () => [],
    getKeyOverrides: async () => ({}),
    skillsList: async () => [],
    kbList: async () => [],
    getAiSettings: async () => ({}),
    aiGskStatus: async () => ({ loggedIn: false }),
    fontMetrics: async () => null,
    fontAliases: async () => ({}),
    spellLanguages: async () => ({ enabled: false, languages: [] }),
    spellIsMisspelled: () => false,
    spellSuggestions: () => [],
    docPasswordIntentRevision: () => 0,
    armContextMenu: () => {},
    claimContextMenu: () => {},
    reportCloseCheck: () => {},
    reportCloseSaveResult: () => {},
    reportCommandState: () => {},
    reportMcpResult: () => {},
    signalMcpReady: () => {},
    offerLinkSource: () => {},
    setDocumentKeyOverrides: () => {},
    getPathForFile: (f) => (f && f.name) || '',
    exportHtml: async (name, html) => {
      const blob = new Blob([html], { type: 'text/html;charset=utf-8' });
      const url = URL.createObjectURL(blob);
      const a = document.createElement('a');
      a.href = url; a.download = (name || 'document') + '.html'; a.click();
      return { ok: true };
    },
    exportMarkdown: async (name, md) => {
      const blob = new Blob([md], { type: 'text/markdown;charset=utf-8' });
      const url = URL.createObjectURL(blob);
      const a = document.createElement('a');
      a.href = url; a.download = (name || 'document') + '.md'; a.click();
      return { ok: true };
    },
  };

  window.desktop = new Proxy(base, {
    get(target, prop) {
      if (prop in target) return target[prop];
      if (typeof prop === 'string' && prop.startsWith('on')) return noopUnsub;
      return async () => null;
    },
  });
})();
