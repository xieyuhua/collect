/* 后台：抓取网络请求 + 批量上报到采集平台。
 *
 * 配置（popup 里填）存 chrome.storage.local：
 *   { server: 'http://1.2.3.4:8686', sessionId: '<平台创建的会话 id>', enabled: true }
 *
 * 上报协议：
 *   POST {server}/api/studio/sessions/{sessionId}/ingest
 *   body: { actions: [...], requests: [...], diag: [] }
 */
'use strict';

const pendingActions = [];
const pendingRequests = [];
let flushTimer = null;

function getCfg() {
  return new Promise((resolve) => {
    chrome.storage.local.get(['server', 'sessionId', 'enabled'], (c) => resolve(c || {}));
  });
}

async function flush() {
  const cfg = await getCfg();
  if (!cfg.enabled || !cfg.server || !cfg.sessionId) return;
  if (!pendingActions.length && !pendingRequests.length) return;
  const body = {
    actions: pendingActions.splice(0, pendingActions.length),
    requests: pendingRequests.splice(0, pendingRequests.length),
    diag: [],
  };
  const url = cfg.server.replace(/\/$/, '') + '/api/studio/sessions/' + cfg.sessionId + '/ingest';
  try {
    await fetch(url, {
      method: 'POST',
      headers: { 'Content-Type': 'application/json' },
      body: JSON.stringify(body),
    });
  } catch (e) {
    // 上报失败：放回缓冲，下次再试（最多保留 500 条，防止无限增长）
    pendingActions.unshift(...body.actions);
    pendingRequests.unshift(...body.requests);
    if (pendingActions.length > 500) pendingActions.splice(0, pendingActions.length - 500);
    if (pendingRequests.length > 500) pendingRequests.splice(0, pendingRequests.length - 500);
  }
}

function scheduleFlush() {
  if (flushTimer) return;
  flushTimer = setTimeout(async () => {
    flushTimer = null;
    await flush();
  }, 800);
}

// ---- 网络请求抓取（webRequest）----
// 记录每个请求的详情，等响应完成后再取响应体。
const reqIndex = new Map();
let seq = 0;

chrome.webRequest.onBeforeRequest.addListener(
  (d) => {
    const cfgEnabled = cfgCache.enabled;
    if (!cfgEnabled) return;
    // 只关心 GET/POST 的接口类请求，跳过静态资源
    const type = (d.type || '').toLowerCase();
    if (['image', 'stylesheet', 'font', 'media', 'script', 'other'].includes(type)) {
      if (type === 'other' || type === 'script') return;
    }
    let bodyText = '';
    if (d.requestBody) {
      if (d.requestBody.raw && d.requestBody.raw[0] && d.requestBody.raw[0].bytes) {
        try { bodyText = new TextDecoder().decode(d.requestBody.raw[0].bytes); } catch (e) {}
      } else if (d.requestBody.formData) {
        bodyText = new URLSearchParams(
          Object.entries(d.requestBody.formData).map(([k, v]) => [k, (v || []).join(',')])
        ).toString();
      }
    }
    seq++;
    reqIndex.set(d.requestId, {
      id: d.requestId, seq, method: d.method, url: d.url,
      resource_type: type, req_headers: [], req_body: bodyText,
      started_at: new Date(d.timeStamp || Date.now()).toISOString(),
      status: 0, resp_headers: {}, resp_body: '', is_json: false, size: 0,
    });
  },
  { urls: ['<all_urls>'] },
  []
);

chrome.webRequest.onSendHeaders.addListener(
  (d) => {
    const r = reqIndex.get(d.requestId);
    if (!r) return;
    r.req_headers = (d.requestHeaders || []).reduce((o, h) => {
      o[h.name] = h.value || ''; return o;
    }, {});
  },
  { urls: ['<all_urls>'] },
  ['requestHeaders', 'extraHeaders']
);

chrome.webRequest.onCompleted.addListener(
  (d) => {
    const r = reqIndex.get(d.requestId);
    if (!r) return;
    r.status = d.statusCode;
    r.resp_headers = (d.responseHeaders || []).reduce((o, h) => {
      const k = h.name.toLowerCase();
      if (k === 'content-type') r.mime_type = h.value || '';
      o[h.name] = h.value || ''; return o;
    }, {});
    const ct = (r.mime_type || '').toLowerCase();
    r.is_json = ct.includes('json') || ct.includes('text');
    if (r.duration_ms === undefined && r.started_at) {
      r.duration_ms = (d.timeStamp || Date.now()) - Date.parse(r.started_at);
    }
    finishRequest(d.requestId);
  },
  { urls: ['<all_urls>'] },
  ['responseHeaders', 'extraHeaders']
);

chrome.webRequest.onErrorOccurred.addListener(
  (d) => {
    const r = reqIndex.get(d.requestId);
    if (!r) return;
    r.failed = true;
    r.error = d.error || '';
    finishRequest(d.requestId);
  },
  { urls: ['<all_urls>'] }
);

function finishRequest(id) {
  const r = reqIndex.get(id);
  if (!r) return;
  reqIndex.delete(id);
  // 只上报 JSON / 文本类响应（接口），忽略图片/脚本等
  if (!r.is_json && r.status && r.status >= 400) {
    // 出错接口也报，方便排查
  } else if (!r.is_json) {
    // 非 JSON（HTML/静态）一般不是数据接口，但也可能是 HTML 片段；保留体积小的
    if ((r.size || 0) > 200000) return;
  }
  pendingRequests.push(r);
  if (pendingRequests.length > 500) pendingRequests.splice(0, pendingRequests.length - 500);
  scheduleFlush();
}

// 用 tabs API 获取响应体需要 devtools 协议，webRequest 拿不到 body。
// 这里用 chrome.debugger 太重，改为：对 JSON 接口用 fetch 重放不合适。
// 折中：使用 scripting + performance 无法拿 body。
// 实际做法：content script 里对 fetch/XHR 打补丁拿 body（见 content.js 的 hookFetch）。
// 这里只上报请求元信息与状态，响应体由 content script 注入的 hook 提供。

// ---- 配置缓存 + 动作上报 ----
let cfgCache = { enabled: false };
function refreshCfg() {
  chrome.storage.local.get(['enabled', 'server', 'sessionId'], (c) => {
    cfgCache = c || {};
    // 同步开关给所有标签页
    chrome.tabs.query({}, (tabs) => {
      (tabs || []).forEach((t) => {
        chrome.tabs.sendMessage(t.id, { type: 'rec-state', enabled: !!cfgCache.enabled }).catch(() => {});
      });
    });
  });
}
chrome.storage.onChanged.addListener(refreshCfg);
refreshCfg();

chrome.runtime.onMessage.addListener((msg, sender, sendResponse) => {
  if (!msg) return;
  if (msg.type === 'rec-action') {
    if (!cfgCache.enabled) return;
    const a = msg.action;
    if (sender && sender.tab && sender.frameId && sender.frameId > 0) {
      a.frame = 'iframe';
    }
    pendingActions.push(a);
    if (pendingActions.length > 500) pendingActions.splice(0, pendingActions.length - 500);
    scheduleFlush();
    sendResponse({ ok: true });
    return true;
  }
  if (msg.type === 'rec-fetch') {
    // content script 上报的接口响应体（含 body），直接转为一条 request
    if (!cfgCache.enabled) return;
    pendingRequests.push(msg.request);
    if (pendingRequests.length > 500) pendingRequests.splice(0, pendingRequests.length - 500);
    scheduleFlush();
    sendResponse({ ok: true });
    return true;
  }
  if (msg.type === 'flush-now') {
    flush().then(() => sendResponse({ ok: true })).catch(() => sendResponse({ ok: false }));
    return true;
  }
  if (msg.type === 'get-state') {
    sendResponse({ enabled: !!cfgCache.enabled });
    return true;
  }
});
