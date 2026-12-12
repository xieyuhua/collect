package api

import (
	"fmt"
	"net/http"
	"os"
	"strings"

	"collect/internal/browser"
	"collect/internal/studio"

	"github.com/gin-gonic/gin"
)

func (s *Server) studioStart(c *gin.Context) {
	var req struct {
		URL  string `json:"url"`
		Mode string `json:"mode"`
	}
	if err := c.ShouldBindJSON(&req); err != nil {
		failMsg(c, "参数错误: "+err.Error())
		return
	}
	sess, err := s.Studio.Start(req.URL, req.Mode)
	if err != nil {
		fail(c, err)
		return
	}
	ok(c, sess.Info())
}

// studioStartExternal 创建「浏览器插件上报」会话（服务器不启动浏览器）。
func (s *Server) studioStartExternal(c *gin.Context) {
	var req struct {
		URL  string `json:"url"`
		Mode string `json:"mode"`
	}
	if err := c.ShouldBindJSON(&req); err != nil {
		failMsg(c, "参数错误: "+err.Error())
		return
	}
	sess, err := s.Studio.StartExternal(req.URL, req.Mode)
	if err != nil {
		fail(c, err)
		return
	}
	ok(c, sess.Info())
}

// studioIngest 接收浏览器插件实时上报的动作 / 请求。
func (s *Server) studioIngest(c *gin.Context) {
	var in struct {
		Actions  []browser.Action     `json:"actions"`
		Requests []browser.CapRequest `json:"requests"`
		Diag     []browser.DiagItem   `json:"diag"`
	}
	if err := c.ShouldBindJSON(&in); err != nil {
		// 返回 400：客户端据此判定上报失败，而不是被当作成功清空缓冲。
		c.JSON(http.StatusBadRequest, gin.H{"code": 1, "msg": "上报数据格式错误: " + err.Error()})
		return
	}
	na, nr, err := s.Studio.Ingest(c.Param("id"), studio.ExternalIngest{
		Actions: in.Actions, Requests: in.Requests, Diag: in.Diag,
	})
	if err != nil {
		fail(c, err)
		return
	}
	ok(c, gin.H{"actions": na, "requests": nr})
}

func (s *Server) studioList(c *gin.Context) {
	ok(c, s.Studio.List())
}

// studioGet 返回单个会话信息（插件 popup 用它校验会话可用）。
func (s *Server) studioGet(c *gin.Context) {
	sess := s.Studio.Get(c.Param("id"))
	if sess == nil {
		failMsg(c, "会话不存在")
		return
	}
	ok(c, sess.Info())
}

// studioVNC 返回录制桌面（网页 VNC）是否可用及访问地址。
// 容器内由 docker-entrypoint.sh 启动 Xvfb+x11vnc+noVNC，并通过环境变量
// VNC_PORT 告知平台；前端据此在「录制工作台」内嵌 iframe，用户无需另开页面。
func (s *Server) studioVNC(c *gin.Context) {
	enabled := strings.TrimSpace(os.Getenv("ENABLE_VNC")) != "0" && strings.TrimSpace(os.Getenv("DISPLAY")) != ""
	port := strings.TrimSpace(os.Getenv("VNC_PORT"))
	if port == "" {
		port = "6080"
	}
	url := ""
	if enabled {
		// 用当前请求的 host 拼 noVNC 地址，端口取 VNC_PORT。
		// autoconnect + resize 让页面打开即连、跟随窗口缩放。
		host := c.Request.Host
		if i := strings.LastIndex(host, ":"); i > 0 {
			host = host[:i]
		}
		url = fmt.Sprintf("%s://%s:%s/vnc.html?autoconnect=1&resize=scale&reconnect=1", schemeOf(c), host, port)
	}
	ok(c, gin.H{"enabled": enabled, "url": url})
}

func schemeOf(c *gin.Context) string {
	if c.Request.TLS != nil {
		return "https"
	}
	if p := c.GetHeader("X-Forwarded-Proto"); p != "" {
		return p
	}
	return "http"
}

func (s *Server) studioCapture(c *gin.Context) {
	data, err := s.Studio.Capture(c.Param("id"))
	if err != nil {
		fail(c, err)
		return
	}
	ok(c, data)
}

func (s *Server) studioRequest(c *gin.Context) {
	req, err := s.Studio.RequestDetail(c.Param("id"), c.Param("reqId"))
	if err != nil {
		fail(c, err)
		return
	}
	ok(c, req)
}

func (s *Server) studioStop(c *gin.Context) {
	if err := s.Studio.Stop(c.Param("id")); err != nil {
		fail(c, err)
		return
	}
	okMsg(c, "会话已停止", nil)
}

func (s *Server) studioRemove(c *gin.Context) {
	s.Studio.Remove(c.Param("id"))
	okMsg(c, "已删除会话", nil)
}

func (s *Server) studioDraft(c *gin.Context) {
	var req studio.DraftRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		failMsg(c, "参数错误: "+err.Error())
		return
	}
	draft, err := s.Studio.BuildDraft(c.Param("id"), req)
	if err != nil {
		fail(c, err)
		return
	}
	ok(c, draft)
}
