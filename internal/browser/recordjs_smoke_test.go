package browser

import (
	"strings"
	"testing"
	"time"
)

// recordJS 是注入到目标页面的字符串，Go 编译器无法检查其语法与标识符引用。
// 这里在真实浏览器里执行一次，捕获注入期的 ReferenceError/TypeError，
// 防止再次出现「引用了已删除函数导致整个录制脚本失效」这类问题。
func TestRecordJSInjectsWithoutRuntimeError(t *testing.T) {
	page, cleanup := testBrowser(t)
	defer cleanup()
	if err := page.Navigate("about:blank"); err != nil {
		t.Fatalf("打开页面失败: %v", err)
	}

	// 先安装一个错误收集器，再注入录制脚本
	res, err := page.Eval(`(src) => {
		const errors = [];
		window.__errs = errors;
		window.addEventListener('error', (e) => errors.push(String(e.message || e.error)));
		try {
			// 与 inject() 一致：以 IIFE 形式执行
			window.eval('(' + src + ')()');
		} catch (e) {
			errors.push('sync: ' + String(e));
		}
		return JSON.stringify(errors);
	}`, recordJS)
	if err != nil {
		t.Fatalf("注入失败: %v", err)
	}
	if got := res.Value.Str(); got != "[]" {
		t.Fatalf("注入 recordJS 出现运行时错误: %s", got)
	}

	// 冒烟：触发一次点击 + 一次 mousedown，确认处理器可执行且不抛错
	if _, err := page.Eval(`() => {
		const d = document.createElement('div');
		d.id = 'smoke';
		d.textContent = 'x';
		document.body.appendChild(d);
		d.dispatchEvent(new MouseEvent('mousedown', {bubbles: true}));
		d.dispatchEvent(new MouseEvent('click', {bubbles: true}));
		return true;
	}`); err != nil {
		t.Fatalf("派发事件失败: %v", err)
	}
	time.Sleep(300 * time.Millisecond)

	got, err := page.Eval(`() => {
		const errs = window.__errs || [];
		const rec = window.__rec || [];
		return JSON.stringify({ errors: errs, actions: rec.length });
	}`)
	if err != nil {
		t.Fatalf("读取结果失败: %v", err)
	}
	s := got.Value.Str()
	if !strings.Contains(s, `"errors":[]`) {
		t.Fatalf("事件处理期间出现运行时错误: %s", s)
	}
	if !strings.Contains(s, `"actions":`) || strings.Contains(s, `"actions":0`) {
		t.Fatalf("点击事件未被录制（recordJS 处理链可能失效）: %s", s)
	}
}
