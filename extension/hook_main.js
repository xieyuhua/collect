/* 主世界 hook：捕获 fetch / XHR 的 JSON 响应体。
 *
 * 为什么需要单独一个主世界脚本：content script 运行在隔离世界，
 * 它替换的 window.fetch 不影响页面自己调用的 fetch，因此拿不到响应体。
 * 主世界脚本能真正拦截页面的请求，拿到 body 后通过 window.postMessage
 * 发给隔离世界的 content.js，再由 content.js 转给 background 上报。
 */
(function () {
  'use strict';
  if (window.__recHookInstalled) return;
  window.__recHookInstalled = true;

  const MAX = 2_000_000;
  function report(req) {
    try { window.postMessage({ __recCapture: true, request: req }, '*'); } catch (e) {}
  }
  function isJsonCT(ct) { return (ct || '').toLowerCase().includes('json'); }

  // ---- fetch ----
  const origFetch = window.fetch;
  if (origFetch) {
    window.fetch = async function (input, init) {
      const url = (typeof input === 'string') ? input
        : (input && input.url) ? input.url : String(input || '');
      const method = ((init && init.method) || (input && input.method) || 'GET').toUpperCase();
      const body = (init && init.body) ? String(init.body)
        : (input && input.body) ? String(input.body) : '';
      const started = Date.now();
      const res = await origFetch.apply(this, arguments);
      try {
        const ct = res.headers.get('content-type') || '';
        if (isJsonCT(ct) && res.clone) {
          res.clone().text().then((text) => {
            if (!text || text.length > MAX) return;
            report({
              id: 'f' + Date.now() + Math.random().toString(36).slice(2, 8),
              seq: 0, method, url, resource_type: 'fetch',
              req_headers: {}, req_body: body,
              started_at: new Date(started).toISOString(),
              status: res.status, resp_headers: {}, resp_body: text,
              is_json: true, size: text.length, mime_type: ct,
              duration_ms: Date.now() - started,
            });
          }).catch(() => {});
        }
      } catch (e) {}
      return res;
    };
  }

  // ---- XMLHttpRequest ----
  const XHR = window.XMLHttpRequest;
  if (XHR) {
    const open = XHR.prototype.open;
    const send = XHR.prototype.send;
    XHR.prototype.open = function (method, url) {
      this.__rec = { method: String(method || 'GET').toUpperCase(), url: String(url || ''), started: 0 };
      return open.apply(this, arguments);
    };
    XHR.prototype.send = function (body) {
      const self = this;
      if (self.__rec) {
        self.__rec.started = Date.now();
        self.__rec.reqBody = body ? String(body) : '';
        self.addEventListener('load', () => {
          try {
            const ct = self.getResponseHeader('content-type') || '';
            if (!isJsonCT(ct)) return;
            const text = self.responseText || '';
            if (!text || text.length > MAX) return;
            report({
              id: 'x' + Date.now() + Math.random().toString(36).slice(2, 8),
              seq: 0, method: self.__rec.method, url: self.__rec.url, resource_type: 'xhr',
              req_headers: {}, req_body: self.__rec.reqBody,
              started_at: new Date(self.__rec.started).toISOString(),
              status: self.status, resp_headers: {}, resp_body: text,
              is_json: true, size: text.length, mime_type: ct,
              duration_ms: Date.now() - self.__rec.started,
            });
          } catch (e) {}
        });
      }
      return send.apply(this, arguments);
    };
  }
})();
