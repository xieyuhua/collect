package browser

import (
	"testing"
	"time"

	"collect/internal/model"
)

// 还原线上失败场景：
//   - 页面主体在 iframe #listfrm 内，分页触发器 "#pagination-page-list > a" 也在 iframe 里
//   - 触发器里的文字放在 <span> 里，<a> 本身尺寸为 0（rod 的可见性判断会失败）
//   - 下拉弹层与选项挂在 iframe 内部的 body 下
//   - 录制得到的步骤：Frame 为空、trigger 指向 iframe 内元素、selector 是弹层里的 li
const selectInFrameOuter = `<!doctype html><html><body>
<iframe id="listfrm" src="/pg-inner.html" style="width:100%;height:400px;border:0"></iframe>
</body></html>`

const selectInFrameInner = `<!doctype html><html><head><style>
#pagination-page-list a { display: inline-block; }
.pop { position:absolute; z-index:9; background:#fff; border:1px solid #ccc; display:none; list-style:none; margin:0; padding:0; }
.pop.on { display:block; }
.pop li { padding:4px 14px; cursor:pointer; }
</style></head><body>
<div id="pagination-page-list"><a href="javascript:void(0)"><span>200条/页</span></a></div>
<ul class="pop" id="pop"><li>100</li><li>200</li><li>500</li></ul>
<div id="out">none</div>
<script>
var pop = document.getElementById('pop');
document.querySelector('#pagination-page-list a').addEventListener('click', function (e) {
  e.preventDefault();
  pop.classList.toggle('on');
});
Array.prototype.forEach.call(pop.querySelectorAll('li'), function (li) {
  li.addEventListener('mousedown', function (e) {
    e.preventDefault();
    document.getElementById('out').textContent = 'picked ' + li.textContent;
    pop.classList.remove('on');
  });
});
</script>
</body></html>`

func TestSelectTriggerInsideIframe(t *testing.T) {
	page, cleanup := testBrowser(t)
	defer cleanup()
	srv := serveHTML(t, map[string]string{
		"/":              selectInFrameOuter,
		"/pg-inner.html": selectInFrameInner,
	})
	if err := page.Navigate(srv.URL); err != nil {
		t.Fatalf("打开页面失败: %v", err)
	}
	_ = page.WaitLoad()

	rep := NewReplayer(page, 256, nil)
	// 与线上任务一致的字段：Frame 为空，trigger 在 iframe 内，选项在弹层里
	step := model.UIStep{
		Action:   "select",
		Trigger:  "#pagination-page-list > a",
		Selector: "html > body > ul > li:nth-of-type(2)",
		Text:     "200",
		Value:    "200",
	}
	start := time.Now()
	if err := rep.Do(step); err != nil {
		t.Fatalf("回放失败（耗时 %s）: %v", time.Since(start).Round(time.Second), err)
	}
	if d := time.Since(start); d > 15*time.Second {
		t.Fatalf("回放耗时过长（%s），说明走了超时等待", d.Round(time.Second))
	}

	fp, err := PageForFrame(page, "#listfrm", 5*time.Second)
	if err != nil {
		t.Fatalf("进入 iframe 失败: %v", err)
	}
	got, _ := fp.Eval(`() => document.getElementById('out').textContent`)
	if got.Value.Str() != "picked 200" {
		t.Fatalf("选择未生效，out=%s", got.Value.Str())
	}
}
