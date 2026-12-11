package browser

import (
	"strings"
	"testing"
	"time"

	"collect/internal/model"
)

// 元素延迟 800ms 才出现，配置最长等待 3000ms → 应在约 0.8~2s 内返回成功。
const lateElementHTML = `<!doctype html><html><body>
<div id="box"></div>
<script>
setTimeout(function () {
  const d = document.createElement('div');
  d.id = 'late';
  d.textContent = 'ready';
  document.getElementById('box').appendChild(d);
}, 800);
</script>
</body></html>`

func TestWaitForCustomTimeoutSucceeds(t *testing.T) {
	page, cleanup := testBrowser(t)
	defer cleanup()
	srv := serveHTML(t, map[string]string{"/": lateElementHTML})
	if err := page.Navigate(srv.URL); err != nil {
		t.Fatalf("打开页面失败: %v", err)
	}
	_ = page.WaitLoad()

	rep := NewReplayer(page, 256, nil)
	start := time.Now()
	err := rep.Do(model.UIStep{Action: "wait_for", Selector: "#late", Ms: 3000})
	took := time.Since(start)
	if err != nil {
		t.Fatalf("wait_for 失败: %v", err)
	}
	if took < 500*time.Millisecond || took > 2500*time.Millisecond {
		t.Fatalf("等待时长异常: %s（应在 0.5~2.5s）", took.Round(100*time.Millisecond))
	}
}

// 元素始终不出现，配置最长等待 1200ms → 应在约 1.2~2s 内报错，
// 而不是等满默认 25s。
func TestWaitForCustomTimeoutFailsFast(t *testing.T) {
	page, cleanup := testBrowser(t)
	defer cleanup()
	srv := serveHTML(t, map[string]string{"/": `<!doctype html><html><body><div>nothing</div></body></html>`})
	if err := page.Navigate(srv.URL); err != nil {
		t.Fatalf("打开页面失败: %v", err)
	}
	_ = page.WaitLoad()

	rep := NewReplayer(page, 256, nil)
	start := time.Now()
	err := rep.Do(model.UIStep{Action: "wait_for", Selector: "#never", Ms: 1200})
	took := time.Since(start)
	if err == nil {
		t.Fatal("元素不存在时应返回错误")
	}
	if !strings.Contains(err.Error(), "等待元素超时") {
		t.Fatalf("错误信息应说明超时，实际: %v", err)
	}
	if took > 4*time.Second {
		t.Fatalf("自定义超时未生效，耗时 %s（应约 1.2s）", took.Round(time.Second))
	}
}

// Ms=0 时沿用默认超时（不在这里等满 25s 验证，仅确认元素存在时立即返回）
func TestWaitForDefaultTimeoutStillWorks(t *testing.T) {
	page, cleanup := testBrowser(t)
	defer cleanup()
	srv := serveHTML(t, map[string]string{"/": `<!doctype html><html><body><div id="here">hi</div></body></html>`})
	if err := page.Navigate(srv.URL); err != nil {
		t.Fatalf("打开页面失败: %v", err)
	}
	_ = page.WaitLoad()

	rep := NewReplayer(page, 256, nil)
	start := time.Now()
	if err := rep.Do(model.UIStep{Action: "wait_for", Selector: "#here"}); err != nil {
		t.Fatalf("wait_for 失败: %v", err)
	}
	if d := time.Since(start); d > 3*time.Second {
		t.Fatalf("元素已存在却等待过久: %s", d)
	}
}
