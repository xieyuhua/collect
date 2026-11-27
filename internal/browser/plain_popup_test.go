package browser

import (
	"testing"
	"time"
)

// 弹层既没有 dropdown 类语义、也不是 body 直接子级（嵌在页面深处），
// 只能靠「点击后由隐藏变可见」来识别。这是 previous "opened" 分支
// 从未生效的场景（seen 早于 lastClickAt）。
const plainPopupHTML = `<!doctype html><html lang="zh"><head><meta charset="utf-8"><title>无类名弹层</title>
<style>
.box { position: relative; display: inline-block; }
.hidden-layer { position: absolute; top: 100%; left: 0; display: none; background: #fff; border: 1px solid #ccc; }
.hidden-layer.on { display: block; }
.hidden-layer .cell { padding: 5px 16px; cursor: pointer; }
</style></head>
<body>
<div style="padding:20px"><div style="position:relative">
  <div class="box" id="box">
    <span id="trig">每页 20 条</span>
    <div class="hidden-layer" id="layer">
      <div class="cell">每页 10 条</div>
      <div class="cell">每页 20 条</div>
      <div class="cell">每页 50 条</div>
    </div>
  </div>
</div></div>
<div id="state">20</div>
<script>
var box = document.getElementById('box');
var layer = document.getElementById('layer');
document.getElementById('trig').addEventListener('click', function (e) {
  e.stopPropagation();
  layer.classList.toggle('on');
});
Array.prototype.forEach.call(layer.querySelectorAll('.cell'), function (cell) {
  cell.addEventListener('mousedown', function (e) {
    e.preventDefault();
    document.getElementById('state').textContent = (cell.textContent.match(/\d+/) || ['20'])[0];
    layer.classList.remove('on');
  });
});
</script>
</body></html>`

func TestRecorderCapturesPopupIdentifiedByVisibilityChange(t *testing.T) {
	page, cleanup := testBrowser(t)
	defer cleanup()
	srv := serveHTML(t, map[string]string{"/": plainPopupHTML})

	rec := NewRecorder(page, 256)
	if err := rec.Start(); err != nil {
		t.Fatalf("启动录制失败: %v", err)
	}
	defer rec.Stop()
	if err := page.Navigate(srv.URL); err != nil {
		t.Fatalf("打开页面失败: %v", err)
	}
	_ = page.WaitLoad()
	time.Sleep(500 * time.Millisecond)

	if _, err := page.Eval(`() => {
		const fire = (el, types) => {
			const r = el.getBoundingClientRect();
			const opt = {bubbles:true, cancelable:true, clientX:r.left+r.width/2, clientY:r.top+r.height/2};
			types.forEach(t => el.dispatchEvent(new MouseEvent(t, opt)));
		};
		fire(document.getElementById('trig'), ['mousedown','mouseup','click']);
		const cell = document.querySelectorAll('#layer .cell')[2];
		fire(cell, ['mousedown','mouseup']);
		return true;
	}`); err != nil {
		t.Fatalf("模拟操作失败: %v", err)
	}
	time.Sleep(1400 * time.Millisecond)

	sel := findAction(rec, "select")
	if sel == nil {
		t.Fatalf("无类名弹层未录到 select，动作: %+v; 诊断: %+v", rec.Actions(), rec.Diagnostics())
	}
	if sel.Text != "每页 50 条" {
		t.Fatalf("选项文字错误: %q", sel.Text)
	}
}
