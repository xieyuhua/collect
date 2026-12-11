#!/bin/sh
# 容器入口：按需启动虚拟显示 + VNC，再启动采集平台。
#
# 目的：让「录制工作台」在纯命令行的 Linux 服务器上也能用——
# 容器内起一个持久的 Xvfb 虚拟显示（:99），有头 Chromium 渲染到它上面，
# x11vnc + noVNC 把该显示通过网页暴露出来（默认 http://IP:6080/vnc.html）。
# 录制时在网页里看到并操作浏览器即可，录完生成任务在本平台运行。
#
# 可通过环境变量控制：
#   ENABLE_VNC=0        关闭 VNC（默认开启）
#   VNC_DISPLAY=:99     Xvfb 显示号
#   VNC_PASSWORD=xxx    访问密码（留空 = 无密码，仅内网使用）
#   VNC_GEOMETRY=1440x960x24
set -eu

DISPLAY_NUM="${VNC_DISPLAY:-:99}"
GEOMETRY="${VNC_GEOMETRY:-1440x960x24}"
ENABLE_VNC="${ENABLE_VNC:-1}"
VNC_PASSWORD="${VNC_PASSWORD:-}"
NOVNC_PORT="${NOVNC_PORT:-6080}"

if [ "$ENABLE_VNC" = "1" ]; then
  export DISPLAY="$DISPLAY_NUM"
  num="${DISPLAY_NUM#:}"

  # 1) 虚拟显示
  Xvfb "$DISPLAY_NUM" -screen 0 "$GEOMETRY" -nolisten tcp -ac >/tmp/xvfb.log 2>&1 &
  sleep 0.5

  # 1.1) 轻量窗口管理器：没有 WM 时 Chromium 有头窗口能创建但不绘制（黑屏）。
  #      必须后台运行，否则会阻塞后续的 VNC 与平台启动。
  jwm >/tmp/jwm.log 2>&1 &
  sleep 0.3

  # 2) x11vnc（监听本地，由 noVNC 转发）
  if [ -n "$VNC_PASSWORD" ]; then
    mkdir -p /root/.vnc
    x11vnc -storepasswd "$VNC_PASSWORD" /root/.vnc/passwd >/dev/null 2>&1 || true
    x11vnc -display "$DISPLAY_NUM" -rfbauth /root/.vnc/passwd -forever -shared -rfbport 5900 -localhost -bg -o /tmp/x11vnc.log || true
  else
    x11vnc -display "$DISPLAY_NUM" -nopw -forever -shared -rfbport 5900 -localhost -bg -o /tmp/x11vnc.log || true
  fi

  # 3) noVNC 网页（自动连本机 5900）
  websockify --web /usr/share/novnc "$NOVNC_PORT" "localhost:5900" >/tmp/novnc.log 2>&1 &
  echo "[vnc] 录制工作台网页: http://<服务器IP>:${NOVNC_PORT}/vnc.html?autoconnect=1&resize=scale"
else
  echo "[vnc] 已通过 ENABLE_VNC=0 关闭虚拟显示，录制工作台将使用无头模式"
fi

# 4) 启动平台本体（交给 entrypoint 参数）
exec /app/collect "$@"
