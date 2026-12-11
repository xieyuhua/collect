/* 页面动作录制（content script）。
 * 逻辑与平台内置录制脚本一致，但通过 chrome.runtime.sendMessage 上报给
 * background，再由 background 批量 POST 到采集平台。录到的动作结构和
 * 平台内部的 Action 完全一致，后台生成任务时无需特殊处理。
 */
(function () {
  'use strict';
  if (window.__recExtInstalled) return;
  window.__recExtInstalled = true;

  let enabled = false;
  const buffer = [];

  // 元素选择器：与平台录制器 cpath 保持一致
  function cpath(el) {
    if (!el || el.nodeType !== 1) return '';
    try {
      if (el.id) return '#' + CSS.escape(el.id);
      const tid = el.getAttribute('data-testid') || el.getAttribute('data-test');
      if (tid) return '[data-testid="' + String(tid).replace(/"/g, '\\"') + '"]';
      const nm = el.getAttribute('name');
      if (nm) return el.tagName.toLowerCase() + '[name="' + String(nm).replace(/"/g, '\\"') + '"]';
      const parts = [];
      let cur = el, depth = 0;
      while (cur && cur.nodeType === 1 && depth < 6) {
        let part = cur.tagName.toLowerCase();
        const parent = cur.parentElement;
        if (parent) {
          const same = Array.prototype.filter.call(parent.children, (c) => c.tagName === cur.tagName);
          if (same.length > 1) part += ':nth-of-type(' + (same.indexOf(cur) + 1) + ')';
        }
        parts.unshift(part);
        if (cur.id) { parts[0] = '#' + CSS.escape(cur.id); break; }
        cur = parent; depth++;
      }
      return parts.join(' > ');
    } catch (e) { return ''; }
  }

  function info(el) {
    const txt = ((el.innerText || el.value || el.getAttribute('aria-label') || '') + '').trim().slice(0, 80);
    return { selector: cpath(el), text: txt, url: location.href, at: Date.now(), frame: self !== top ? 'iframe' : '' };
  }

  function push(o) {
    if (!enabled) return;
    buffer.push(o);
    chrome.runtime.sendMessage({ type: 'rec-action', action: o }).catch(() => {});
  }

  function textInputLike(el) {
    const tag = (el.tagName || '').toLowerCase();
    if (tag === 'textarea') return true;
    if (tag !== 'input') return false;
    const ty = (el.type || '').toLowerCase();
    return ['', 'text', 'password', 'number', 'search', 'email', 'tel', 'url', 'checkbox', 'radio', 'file', 'range'].includes(ty);
  }

  function optionLooksLike(el) {
    const tag = (el.tagName || '').toLowerCase();
    const role = (el.getAttribute('role') || '').toLowerCase();
    if (['data-value', 'data-v', 'data-val'].some((a) => el.getAttribute(a))) return true;
    if (['option', 'menuitem', 'treeitem'].includes(role)) return true;
    const cls = String(el.className || '');
    return /el-select-dropdown__item|ant-select-item-option|dropdown-item/i.test(cls) || tag === 'option';
  }

  let suppressEl = null, suppressUntil = 0;

  document.addEventListener('click', (ev) => {
    if (!enabled) return;
    let el = ev.target;
    if (!el || el.nodeType !== 1) return;
    if (suppressEl && Date.now() < suppressUntil && (el === suppressEl || suppressEl.contains(el))) return;
    if (textInputLike(el)) return;
    el = el.closest('button,a,[role=button],[role=option],input,select,textarea,label,li,dd,option,td,th,img,span,i') || el;
    const o = info(el);
    o.type = 'click'; o.x = ev.clientX; o.y = ev.clientY;
    push(o);
  }, true);

  document.addEventListener('mousedown', (ev) => {
    if (!enabled) return;
    const el = ev.target;
    if (!el || el.nodeType !== 1) return;
    if (!optionLooksLike(el)) return;
    // 是否在浮层里
    let layer = null, cur = el;
    while (cur && cur !== document.body) {
      const cs = getComputedStyle(cur);
      if (cs.position === 'absolute' || cs.position === 'fixed') { layer = cur; break; }
      cur = cur.parentElement;
    }
    if (!layer) return;
    const o = info(el);
    o.type = 'select';
    const attrs = ['data-value', 'data-val', 'data-v', 'data-key', 'data-id', 'value'];
    let val = '';
    for (const a of attrs) { const v = el.getAttribute(a); if (v) { val = v; break; } }
    o.value = val || (el.innerText || '').trim();
    suppressEl = el; suppressUntil = Date.now() + 900;
    push(o);
  }, true);

  let timer = null;
  document.addEventListener('input', (ev) => {
    if (!enabled) return;
    const el = ev.target;
    if (!el || !el.tagName) return;
    const tag = el.tagName.toLowerCase();
    if (tag !== 'input' && tag !== 'textarea') return;
    const ty = (el.type || 'text').toLowerCase();
    if (['checkbox', 'radio', 'file', 'range'].includes(ty)) return;
    clearTimeout(timer);
    timer = setTimeout(() => { const o = info(el); o.type = 'input'; o.value = el.value; push(o); }, 350);
  }, true);

  document.addEventListener('change', (ev) => {
    if (!enabled) return;
    const el = ev.target;
    if (!el || !el.tagName) return;
    const tag = el.tagName.toLowerCase();
    const ty = (el.type || '').toLowerCase();
    const o = info(el);
    if (tag === 'select') { o.type = 'select'; o.value = el.value; push(o); return; }
    if (ty === 'checkbox' || ty === 'radio') { o.type = 'input'; o.value = el.checked ? 'true' : 'false'; push(o); }
  }, true);

  document.addEventListener('keydown', (ev) => {
    if (!enabled) return;
    if (ev.key === 'Enter' || ev.key === 'Tab') {
      const o = info(ev.target);
      o.type = 'press'; o.key = ev.key;
      push(o);
    }
  }, true);

  // ---- Hook fetch / XHR 以拿到响应体（webRequest 无法读取 body）----
  const origFetch = window.fetch;
  if (origFetch) {
    window.fetch = async function (...args) {
      const res = await origFetch.apply(this, args);
      try {
        if (enabled && res && res.clone) {
          const ct = (res.headers.get('content-type') || '').toLowerCase();
          if (ct.includes('json')) {
            const clone = res.clone();
            clone.text().then((body) => {
              if (!body || body.length > 2_000_000) return;
              const req = (args[0] && typeof args[0] === 'object' && args[0].url) ? args[0] : { url: args[0] };
              chrome.runtime.sendMessage({
                type: 'rec-fetch',
                request: {
                  id: 'f' + Date.now() + Math.random().toString(36).slice(2, 7),
                  seq: 0, method: (req.method || 'GET').toUpperCase(), url: String(req.url || ''),
                  resource_type: 'fetch', req_headers: [], req_body: typeof args[1] === 'object' && args[1] && args[1].body ? String(args[1].body) : '',
                  started_at: new Date().toISOString(), status: res.status, resp_headers: {},
                  resp_body: body, is_json: true, size: body.length, mime_type: ct,
                },
              }).catch(() => {});
            }).catch(() => {});
          }
        }
      } catch (e) {}
      return res;
    };
  }

  const OrigXHR = window.XMLHttpRequest;
  if (OrigXHR) {
    const open = OrigXHR.prototype.open;
    const send = OrigXHR.prototype.send;
    OrigXHR.prototype.open = function (method, url) {
      this.__rec = { method: String(method || 'GET').toUpperCase(), url: String(url || '') };
      return open.apply(this, arguments);
    };
    OrigXHR.prototype.send = function (body) {
      if (enabled && this.__rec) {
        this.addEventListener('load', () => {
          try {
            const ct = (this.getResponseHeader('content-type') || '').toLowerCase();
            if (!ct.includes('json')) return;
            const text = this.responseText || '';
            if (!text || text.length > 2_000_000) return;
            chrome.runtime.sendMessage({
              type: 'rec-fetch',
              request: {
                id: 'x' + Date.now() + Math.random().toString(36).slice(2, 7),
                seq: 0, method: this.__rec.method, url: this.__rec.url,
                resource_type: 'xhr', req_headers: [], req_body: body ? String(body) : '',
                started_at: new Date().toISOString(), status: this.status, resp_headers: {},
                resp_body: text, is_json: true, size: text.length, mime_type: ct,
              },
            }).catch(() => {});
          } catch (e) {}
        });
      }
      return send.apply(this, arguments);
    };
  }

  // 接收 background / popup 的开关控制
  chrome.runtime.onMessage.addListener((msg, sender, sendResponse) => {
    if (msg && msg.type === 'rec-state') { enabled = !!msg.enabled; if (sendResponse) sendResponse({ ok: true }); }
    if (msg && msg.type === 'get-state') { sendResponse({ enabled, buffered: buffer.length }); }
    return true;
  });

  // 主动向 background 查询当前状态
  chrome.runtime.sendMessage({ type: 'get-state' }).then((r) => {
    if (r && r.enabled) enabled = true;
  }).catch(() => {});
})();
