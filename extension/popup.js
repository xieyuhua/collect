'use strict';

const $server = document.getElementById('server');
const $sid = document.getElementById('sessionId');
const $status = document.getElementById('status');
const $connect = document.getElementById('connect');
const $stop = document.getElementById('stop');

function setStatus(text, cls) {
  $status.textContent = text;
  $status.className = 'st ' + (cls || 'off');
}

function load() {
  chrome.storage.local.get(['server', 'sessionId', 'enabled'], (c) => {
    if (c.server) $server.value = c.server;
    if (c.sessionId) $sid.value = c.sessionId;
    if (c.enabled && c.server && c.sessionId) {
      setStatus('录制中 → ' + c.sessionId.slice(0, 8) + '…', 'on');
    } else {
      setStatus('未连接', 'off');
    }
  });
}

async function start() {
  const server = ($server.value || '').trim().replace(/\/$/, '');
  const sid = ($sid.value || '').trim();
  if (!/^https?:\/\//.test(server)) { setStatus('平台地址需以 http(s):// 开头', 'err'); return; }
  if (!sid) { setStatus('请填写会话 ID', 'err'); return; }
  // 校验会话是否存在 + 可上报
  try {
    const r = await fetch(server + '/api/studio/sessions/' + sid, { method: 'GET' });
    if (!r.ok) { setStatus('会话不存在或平台不可达', 'err'); return; }
  } catch (e) {
    setStatus('无法连接平台: ' + e.message, 'err');
    return;
  }
  chrome.storage.local.set({ server, sessionId: sid, enabled: true }, () => {
    setStatus('录制中 → ' + sid.slice(0, 8) + '…', 'on');
  });
}

function stop() {
  chrome.storage.local.set({ enabled: false }, () => {
    // 强制把剩余数据推上去
    chrome.runtime.sendMessage({ type: 'flush-now' }).catch(() => {});
    setStatus('已停止（数据已提交）', 'off');
  });
}

$connect.addEventListener('click', start);
$stop.addEventListener('click', stop);
load();
