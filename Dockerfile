# 采集平台 Docker 镜像（内含 Chromium + 虚拟显示 + 网页 VNC 录制）
#
# 快速开始：
#   docker build -t collect .
#   docker run -d -p 8686:8686 -p 6080:6080 -v collect-data:/app/data collect
#
# 访问：
#   - 平台界面      http://<服务器IP>:8686
#   - 录制桌面(VNC) http://<服务器IP>:6080/vnc.html?autoconnect=1&resize=scale
#     在「录制工作台」点「启动浏览器并开始录制」，弹出的有头 Chromium 会显示在此网页内，
#     直接在网页里操作完成录制；录完停止会话、生成任务即可。
#
# 录制相关环境变量：
#   ENABLE_VNC=0        关闭虚拟显示与 VNC（录制工作台退回无头模式）
#   VNC_PASSWORD=xxx    给 VNC 设访问密码（默认无密码，仅内网使用）
#   VNC_GEOMETRY=1440x960x24
#
# 国内网络可用镜像源构建（deploy/docker-run.sh 会自动处理）：
#   docker build --build-arg REGISTRY=docker.m.daocloud.io/library -t collect .
# 构建参数：
#   REGISTRY  Docker Hub 镜像源前缀（默认为空 = 官方源）
#   GOPROXY   Go 模块代理（默认为空 = 官方 proxy.golang.org）
ARG REGISTRY=""
ARG GOPROXY=""

FROM ${REGISTRY:+$REGISTRY/}golang:1.26-alpine AS build
ARG GOPROXY
WORKDIR /src
COPY . .
ENV CGO_ENABLED=0
RUN [ -n "$GOPROXY" ] && go env -w GOPROXY="$GOPROXY" || true
RUN go build -trimpath -ldflags "-s -w" -o /out/collect .

FROM ${REGISTRY:+$REGISTRY/}alpine:3.20
RUN apk add --no-cache \
      chromium tzdata ca-certificates fontconfig freetype \
      xvfb x11vnc novnc websockify jwm \
      ttf-dejavu font-noto-cjk
ENV TZ=Asia/Shanghai \
    DISPLAY=:99
WORKDIR /app
COPY --from=build /out/collect /app/collect
COPY docker-entrypoint.sh /app/docker-entrypoint.sh
RUN chmod +x /app/docker-entrypoint.sh
# 显式写入容器专用配置，避免继承任何外部/旧 config：
#   headless=false  → 录制工作台的有头浏览器渲染到 Xvfb（网页 VNC 可见）
#   no_sandbox=true → 容器内必需
# 数据目录 /app/data 由 docker 卷挂载，首次启动时若 data/config.json 不存在，
# 平台会以这份作为基础；已有 data/config.json 时以数据卷里的为准。
RUN printf '%s\n' \
    '{' \
    '  "addr": "0.0.0.0:8686",' \
    '  "data_dir": "/app/data",' \
    '  "browser": {' \
    '    "headless": false,' \
    '    "no_sandbox": true,' \
    '    "session_mode": "isolated",' \
    '    "width": 1440,' \
    '    "height": 960' \
    '  },' \
    '  "max_body_kb": 256,' \
    '  "timeout_sec": 60,' \
    '  "run_workers": 2' \
    '}' > /app/config.json
VOLUME ["/app/data"]
EXPOSE 8686 6080
ENTRYPOINT ["/app/docker-entrypoint.sh", "-addr", "0.0.0.0:8686", "-open=false"]
