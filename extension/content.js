/* 页面动作录制（content script）。
 * 逻辑与平台内置录制脚本一致，但通过 chrome.runtime.sendMessage 上报给
 * background，再由 background 批量 POST 到采集平台。录到的动作结构和
 * 平台内部的 Action 完全一致，后台生成任务时无需特殊处理。
 */
(function () {
  'use strict';
  if (window.__recExtInstalled) return;
  window.__recExtInstalled = true;

  // enabled=null 表示「状态未知」：此时录制的事件先缓冲，
  // 等 background 返回真实状态后再决定是丢弃还是补发，避免开头几步丢失。
  let enabled = null;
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

  // framePath 计算当前文档所在的 iframe 选择器路径（供平台回放时逐层进入）。
  // 跨域 iframe 无法读取父文档，此时返回空（回放时靠自动 iframe 探测兜底）。
  function framePath() {
    try {
      const parts = [];
      let win = window;
      while (win !== win.top) {
        let fe = null;
        try { fe = win.frameElement; } catch (e) { return ''; }
        if (!fe) return '';
        let sel = '';
        if (fe.id) sel = '#' + CSS.escape(fe.id);
        else if (fe.name) sel = 'iframe[name="' + String(fe.name).replace(/"/g, '\\"') + '"]';
        else {
          const p = fe.parentElement;
          const same = p ? Array.prototype.filter.call(p.children, (c) => c.tagName === 'IFRAME') : [];
          const idx = same.indexOf(fe) + 1;
          sel = 'iframe:nth-of-type(' + (idx || 1) + ')';
        }
        parts.unshift(sel);
        win = win.parent;
      }
      return parts.join(' >> ');
    } catch (e) { return ''; }
  }

  function info(el) {
    const txt = ((el.innerText || el.value || el.getAttribute('aria-label') || '') + '').trim().slice(0, 80);
    const o = { selector: cpath(el), text: txt, url: location.href, at: Date.now() };
    const fp = framePath();
    if (fp) o.frame = fp;
    return o;
  }

  function send(o) {
    chrome.runtime.sendMessage({ type: 'rec-action', action: o }).catch(() => {});
  }

  function push(o) {
    if (enabled === false) return;      // 明确关闭：丢弃
    if (enabled === null) {             // 状态未知：先缓冲
      if (buffer.length < 300) buffer.push(o);
      return;
    }
    send(o);
  }

  // 状态确定后：开启则补发缓冲，关闭则清空
  function applyEnabled(v) {
    const next = !!v;
    if (enabled === next) return;
    enabled = next;
    if (next) {
      for (const o of buffer) send(o);
      buffer.length = 0;
    } else {
      buffer.length = 0;
    }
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
    if (enabled === false) return;
    let el = ev.target;
    if (!el || el.nodeType !== 1) return;
    if (suppressEl && Date.now() < suppressUntil && (el === suppressEl || suppressEl.contains(el))) return;
    if (textInputLike(el)) return;
    el = el.closest('button,a,[role=button],[role=option],input,select,textarea,label,li,dd,option,td,th,img,span,i') || el;
    const o = info(el);
    o.type = 'click';
    // 坐标取整：服务端字段是 int64（float64 亦可，但取整更稳）
    o.x = Math.round(ev.clientX || 0);
    o.y = Math.round(ev.clientY || 0);
    push(o);
  }, true);

  document.addEventListener('mousedown', (ev) => {
    if (enabled === false) return;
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
    if (enabled === false) return;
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
    if (enabled === false) return;
    const el = ev.target;
    if (!el || !el.tagName) return;
    const tag = el.tagName.toLowerCase();
    const ty = (el.type || '').toLowerCase();
    const o = info(el);
    if (tag === 'select') { o.type = 'select'; o.value = el.value; push(o); return; }
    if (ty === 'checkbox' || ty === 'radio') { o.type = 'input'; o.value = el.checked ? 'true' : 'false'; push(o); }
  }, true);

  document.addEventListener('keydown', (ev) => {
    if (enabled === false) return;
    if (ev.key === 'Enter' || ev.key === 'Tab') {
      const o = info(ev.target);
      o.type = 'press'; o.key = ev.key;
      push(o);
    }
  }, true);

  // ---- 接收主世界 hook 的捕获结果 ----
  // 主世界脚本（hook_main.js）能真正拦截页面 fetch/XHR 并读取响应体，
  // 通过 window.postMessage 发过来；这里校验来源后转给 background。
  window.addEventListener('message', (ev) => {
    if (ev.source !== window) return;
    const d = ev.data;
    if (!d || !d.__recCapture || !d.request) return;
    if (enabled !== true) return;
    chrome.runtime.sendMessage({ type: 'rec-fetch', request: d.request }).catch(() => {});
  }, false);

  // 接收 background / popup 的开关控制
  chrome.runtime.onMessage.addListener((msg, sender, sendResponse) => {
    if (msg && msg.type === 'rec-state') {
      applyEnabled(msg.enabled);
      if (sendResponse) sendResponse({ ok: true });
    }
    if (msg && msg.type === 'get-state') {
      sendResponse({ enabled: !!enabled, buffered: buffer.length });
      return;
    }
    return true;
  });

  // 主动向 background 查询当前状态（拿到后补发缓冲）
  chrome.runtime.sendMessage({ type: 'get-state' })
    .then((r) => { if (r && typeof r.enabled === 'boolean') applyEnabled(r.enabled); })
    .catch(() => { applyEnabled(false); });
})();
