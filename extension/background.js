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

// 配置缓存必须在最前面声明：webRequest 监听器可能在任何时刻触发，
// 提前定义避免暂时性死区，也保证首轮请求能读到开关状态。
let cfgCache = { enabled: false };
let lastError = ''; // 最近一次上报失败原因，供 popup / 诊断查看
let flushCount = 0;
let lastFlush = null;

function getCfg() {
  return new Promise((resolve) => {
    chrome.storage.local.get(['server', 'sessionId', 'enabled'], (c) => resolve(c || {}));
  });
}

async function flush() {
  const cfg = await getCfg();
  try { chrome.storage.local.set({ __flushEnter: { at: Date.now(), cfg: cfg, cached: cfgCache } }); } catch (e) {}
  // storage 读取可能滞后于 onChanged 缓存，且部分环境 storage 回调慢；
  // 用 cfgCache 兜底，避免「配置明明有值却不发」。
  const effective = {
    enabled: cfg.enabled !== undefined ? cfg.enabled : cfgCache.enabled,
    server: cfg.server || cfgCache.server,
    sessionId: cfg.sessionId || cfgCache.sessionId,
  };
  if (!effective.enabled || !effective.server || !effective.sessionId) return;
  cfg.server = effective.server;
  cfg.sessionId = effective.sessionId;
  if (!pendingActions.length && !pendingRequests.length) return;
  const body = {
    actions: pendingActions.splice(0, pendingActions.length),
    requests: pendingRequests.splice(0, pendingRequests.length),
    diag: [],
  };
  const url = cfg.server.replace(/\/$/, '') + '/api/studio/sessions/' + cfg.sessionId + '/ingest';
  try {
    const resp = await fetch(url, {
      method: 'POST',
      headers: { 'Content-Type': 'application/json' },
      body: JSON.stringify(body),
    });
    const respText = await resp.text().catch(() => '');
    // 服务端业务错误也返回 HTTP 200 + {code:1}，必须解析 body 判断，
    // 否则会把失败当成功、清空缓冲导致数据丢失。
    let ok = resp.ok;
    let errMsg = '';
    try {
      const j = JSON.parse(respText);
      if (j && typeof j.code === 'number' && j.code !== 0) {
        ok = false;
        errMsg = j.msg || ('code ' + j.code);
      }
    } catch (e) { /* 非 JSON：按 HTTP 状态判断 */ }
    if (!ok) {
      lastError = 'HTTP ' + resp.status + ': ' + (errMsg || respText.slice(0, 200));
      // 数据格式错（4xx/业务错）不要无限重试：丢弃这批，记录原因
      if (resp.status >= 400 || errMsg) {
        try { chrome.storage.local.set({ __lastResp: { status: resp.status, body: respText.slice(0, 200) } }); } catch (e) {}
        return;
      }
      throw new Error(lastError);
    }
    lastError = '';
    try { chrome.storage.local.set({ __lastResp: { status: resp.status, body: respText.slice(0, 160) } }); } catch (e) {}
  } catch (e) {
    lastError = '网络错误: ' + (e && e.message ? e.message : String(e));
    // 上报失败：放回缓冲，下次再试（最多保留 500 条，防止无限增长）
    pendingActions.unshift(...body.actions);
    pendingRequests.unshift(...body.requests);
    if (pendingActions.length > 500) pendingActions.splice(0, pendingActions.length - 500);
    if (pendingRequests.length > 500) pendingRequests.splice(0, pendingRequests.length - 500);
  }
  flushCount++;
  lastFlush = { at: Date.now(), url: url, sent: body.actions.length + body.requests.length, error: lastError };
  // 持久化「上次上报结果」，service worker 重启后仍可诊断
  try { chrome.storage.local.set({ __lastFlush: lastFlush }); } catch (e) {}
}

// ---- 兜底注入 ----
// 某些 Chromium/Edge 版本对 manifest 里静态声明的 content_scripts 有兼容问题
// （尤其是本地 http + 带端口）。这里在页面加载完成后用 chrome.scripting
// 主动补注入一次 content.js，保证录制脚本一定能运行。
const injectedTabs = new Set();
async function ensureInjected(tabId) {
  if (injectedTabs.has(tabId)) return;
  try {
    // 1) 录制动作：隔离世界（content.js）
    await chrome.scripting.executeScript({
      target: { tabId, allFrames: true },
      files: ['content.js'],
    });
    // 2) 捕获响应体：必须注入到页面主世界（MAIN world）。
    //    隔离世界替换 window.fetch 不会影响页面自己的 fetch，因此拿不到 body。
    await chrome.scripting.executeScript({
      target: { tabId, allFrames: true },
      world: 'MAIN',
      files: ['hook_main.js'],
    });
    injectedTabs.add(tabId);
  } catch (e) {
    // 页面未就绪 / 受限页面（chrome:// 等）会失败，忽略
  }
}

chrome.tabs.onUpdated.addListener((tabId, info, tab) => {
  if (info.status === 'complete' && tab && /^https?:/.test(tab.url || '')) {
    ensureInjected(tabId);
  }
});

chrome.tabs.onRemoved.addListener((tabId) => injectedTabs.delete(tabId));

// 收到数据后尽快上报。MV3 的 service worker 可能因空闲被回收（定时器随之丢失），
// 所以不做长时间节流：只在极短窗口内合并（150ms），并保证本次消息处理完就触发。
function scheduleFlush() {
  if (flushTimer) return;
  flushTimer = setTimeout(async () => {
    flushTimer = null;
    try { await flush(); } catch (e) { lastError = 'flush 异常: ' + (e && e.message ? e.message : e); }
  }, 150);
}

// ---- 网络请求抓取（webRequest）----
// 记录每个请求的详情，等响应完成后再取响应体。
const reqIndex = new Map();
let seq = 0;

chrome.webRequest.onBeforeRequest.addListener(
  (d) => {
    const cfgEnabled = cfgCache.enabled;
    if (!cfgEnabled) return;
    // 跳过明显的静态资源；保留 xmlhttprequest / fetch（type=other 也可能是接口）
    const type = (d.type || '').toLowerCase();
    if (['image', 'stylesheet', 'font', 'media', 'script', 'ping', 'csp_report', 'websocket'].includes(type)) {
      return;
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
      resource_type: type, req_headers: {}, req_body: bodyText,
      started_at: new Date(d.timeStamp || Date.now()).toISOString(),
      _ts: d.timeStamp || Date.now(),
      status: 0, resp_headers: {}, resp_body: '', is_json: false, size: 0,
      mime_type: '',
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
      if (k === 'content-length') r.size = parseInt(h.value || '0', 10) || 0;
      o[h.name] = h.value || ''; return o;
    }, {});
    const ct = (r.mime_type || '').toLowerCase();
    // 只把 JSON / 文本类当数据接口候选；HTML 等页面响应不算
    r.is_json = ct.includes('json');
    if (r.duration_ms === undefined && r._ts) {
      // 时间戳可能带小数：Go 侧是 int64，必须取整，否则整批上报被拒绝
      r.duration_ms = Math.round((d.timeStamp || Date.now()) - r._ts);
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
  delete r._ts;
  // 只上报「可能是数据接口」的请求：
  //   - JSON 响应
  //   - 出错的请求（便于排查）
  //   - HTML / 文本响应（可能是 HTML 片段或非标准接口），体积过大才丢弃
  // 图片/样式/字体/脚本在 onBeforeRequest 已过滤，不会进入这里。
  const isError = r.failed || (r.status && r.status >= 400);
  if (!r.is_json && !isError) {
    const ct = (r.mime_type || '').toLowerCase();
    const maybeText = ct.includes('text') || ct.includes('html') || ct.includes('xml') || ct === '';
    if (!maybeText) return;
    if ((r.size || 0) > 300000) return;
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

const msgStats = { recAction: 0, recActionSkipped: 0, recFetch: 0, recFetchSkipped: 0, other: 0 };

chrome.runtime.onMessage.addListener((msg, sender, sendResponse) => {
  if (!msg) return;
  if (msg.type === 'rec-action') {
    msgStats.recAction++;
    if (!cfgCache.enabled) { msgStats.recActionSkipped++; return; }
    // frame 由 content script 自己算好了（真实 iframe 选择器），这里不再覆盖。
    pendingActions.push(msg.action);
    if (pendingActions.length > 500) pendingActions.splice(0, pendingActions.length - 500);
    scheduleFlush();
    // 同步响应即可，不要 return true（否则 Chrome 认为还有异步响应而挂起该消息）
    return;
  }
  if (msg.type === 'rec-fetch') {
    msgStats.recFetch++;
    // content script 上报的接口响应体（含 body），直接转为一条 request
    if (!cfgCache.enabled) { msgStats.recFetchSkipped++; return; }
    pendingRequests.push(msg.request);
    if (pendingRequests.length > 500) pendingRequests.splice(0, pendingRequests.length - 500);
    scheduleFlush();
    return;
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
