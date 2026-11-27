package browser

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"os"
	"strings"
	"sync"
	"time"

	"github.com/go-rod/rod"
	"github.com/go-rod/rod/lib/proto"
)

// CapRequest 录制/回放期间捕获的一个网络请求
type CapRequest struct {
	ID            string            `json:"id"`
	Seq           int               `json:"seq"`
	Method        string            `json:"method"`
	URL           string            `json:"url"`
	ResourceType  string            `json:"resource_type"`
	ReqHeaders    map[string]string `json:"req_headers"`
	ReqBody       string            `json:"req_body"`
	Status        int               `json:"status"`
	RespHeaders   map[string]string `json:"resp_headers"`
	RespBody      string            `json:"resp_body"`
	MimeType      string            `json:"mime_type"`
	StartedAt     time.Time         `json:"started_at"`
	DurationMs    int64             `json:"duration_ms"`
	Failed        bool              `json:"failed"`
	Error         string            `json:"error"`
	BodyTruncated bool              `json:"body_truncated"`
	IsJSON        bool              `json:"is_json"`
	Size          int               `json:"size"`
}

// Action 录制到的页面动作
type Action struct {
	Type     string  `json:"type"`
	Selector string  `json:"selector"`
	Text     string  `json:"text"`
	Value    string  `json:"value"`
	Key      string  `json:"key"`
	X        float64 `json:"x"`
	Y        float64 `json:"y"`
	URL      string  `json:"url"`
	At       int64   `json:"at"`
	// Frame 该动作发生在哪个 iframe（CSS 选择器，可能是 "a >> b" 嵌套）；空 = 主页面
	Frame string `json:"frame,omitempty"`
	// Trigger 自定义下拉的触发器选择器（组件库下拉在 mousedown 时才提交选择，
	// 选项本身在回放时还不存在，需要先点触发器把弹层打开）
	Trigger     string `json:"trigger,omitempty"`
	TriggerText string `json:"trigger_text,omitempty"`
}

// debugDrain 打开后会把 iframe 动作抓取的诊断信息打到 stderr（COLLECT_DEBUG_DRAIN=1）
var debugDrain = os.Getenv("COLLECT_DEBUG_DRAIN") != ""

// DiagItem 录制诊断：记录每次点击/按下事件及其处理结果，用于排查「点了却没录到」
type DiagItem struct {
	At      int64  `json:"at"`
	Ev      string `json:"ev"`            // click | mousedown
	Tag     string `json:"tag"`           // 原始目标标签
	Text    string `json:"text"`          // 原始目标文字
	Rec     string `json:"rec,omitempty"` // 录制成的动作类型（空=未录）
	Sel     string `json:"sel,omitempty"`
	Trigger string `json:"trigger,omitempty"`
	Skip    string `json:"skip,omitempty"` // 跳过原因
	Frame   string `json:"frame,omitempty"`
}

type Recorder struct {
	page    *rod.Page
	maxBody int

	// OnRequest 在捕获到新的网络请求（RequestWillBeSent）时回调，
	// 用于让调用方按真实请求发起时间分配步骤序号
	OnRequest func(CapRequest)

	mu       sync.Mutex
	reqs     []*CapRequest
	index    map[string]*CapRequest
	seq      int
	actions  []Action
	diag     []DiagItem
	navURL   string
	stopOnce sync.Once
	stopCh   chan struct{}
	stopFn   func()
	cancel   context.CancelFunc
	wg       sync.WaitGroup
	started  bool

	// SkipActions 为 true 时只采集网络请求，不录页面动作
	// （回放采集场景用：动作是脚本给定的，没必要再往页面注入录制脚本，
	//  也避免录制轮询与回放抢同一页面求值锁拖慢步骤）
	SkipActions bool
}

func NewRecorder(page *rod.Page, maxBodyKB int) *Recorder {
	if maxBodyKB <= 0 {
		maxBodyKB = 256
	}
	return &Recorder{page: page, maxBody: maxBodyKB * 1024, index: map[string]*CapRequest{}, stopCh: make(chan struct{})}
}

func headerMap(h proto.NetworkHeaders) map[string]string {
	out := make(map[string]string, len(h))
	for k, v := range h {
		s := strings.Trim(v.String(), `"`)
		if s == "" {
			s = fmt.Sprint(v)
		}
		out[k] = s
	}
	return out
}

func (r *Recorder) Start() error {
	if r.started {
		return nil
	}
	r.started = true
	// 保留较大的响应缓存，便于取回响应体
	total, res := 200<<20, 50<<20
	_ = proto.NetworkEnable{MaxTotalBufferSize: &total, MaxResourceBufferSize: &res}.Call(r.page)
	_ = proto.PageEnable{}.Call(r.page)
	// 对所有新文档（含后续动态创建的 iframe）自动注入录制脚本，
	// 这样 iframe 内嵌的登录框 / 列表页也能录到动作。
	if !r.SkipActions {
		evalLocked(r.page, 10*time.Second, func(p *rod.Page) {
			_, _ = p.EvalOnNewDocument("(" + recordJS + ")()")
		})
	}
	// rod 的 EachEvent 返回的是阻塞的事件分发循环，必须放到独立协程里运行，
	// 否则录制期间事件不会分发（会一直积压到 Stop）。
	ctx, cancel := context.WithCancel(r.page.GetContext())
	r.cancel = cancel
	r.stopFn = r.page.Context(ctx).EachEvent(
		func(e *proto.NetworkRequestWillBeSent) {
			if e.Request == nil {
				return
			}
			typ := string(e.Type)
			req := &CapRequest{
				ID:           string(e.RequestID),
				Method:       e.Request.Method,
				URL:          e.Request.URL,
				ResourceType: typ,
				ReqHeaders:   headerMap(e.Request.Headers),
				ReqBody:      e.Request.PostData,
				StartedAt:    time.Now(),
			}
			if e.RedirectResponse != nil {
				req.Status = e.RedirectResponse.Status
			}
			r.mu.Lock()
			isNew := false
			if old, ok := r.index[req.ID]; ok {
				old.URL = req.URL
				old.Method = req.Method
				old.ReqHeaders = req.ReqHeaders
				old.ReqBody = req.ReqBody
				old.ResourceType = typ
			} else {
				r.seq++
				req.Seq = r.seq
				r.reqs = append(r.reqs, req)
				r.index[req.ID] = req
				isNew = true
			}
			cb := r.OnRequest
			var snapshot CapRequest
			if isNew {
				snapshot = *req
			}
			r.mu.Unlock()
			if isNew && cb != nil {
				cb(snapshot)
			}
		},
		func(e *proto.NetworkResponseReceived) {
			if e.Response == nil {
				return
			}
			r.mu.Lock()
			req, ok := r.index[string(e.RequestID)]
			r.mu.Unlock()
			if !ok {
				return
			}
			r.mu.Lock()
			req.Status = e.Response.Status
			req.RespHeaders = headerMap(e.Response.Headers)
			req.MimeType = e.Response.MIMEType
			req.ResourceType = string(e.Type)
			if !req.StartedAt.IsZero() {
				req.DurationMs = time.Since(req.StartedAt).Milliseconds()
			}
			isText := strings.Contains(strings.ToLower(req.MimeType), "json") ||
				strings.Contains(strings.ToLower(req.MimeType), "text") ||
				strings.Contains(strings.ToLower(req.MimeType), "javascript") ||
				strings.Contains(strings.ToLower(req.MimeType), "xml") ||
				strings.HasPrefix(strings.TrimSpace(req.RespBody), "{") ||
				strings.HasPrefix(strings.TrimSpace(req.RespBody), "[")
			r.mu.Unlock()
			if isText {
				r.fetchBody(string(e.RequestID))
			}
		},
		func(e *proto.NetworkLoadingFinished) {
			r.mu.Lock()
			req, ok := r.index[string(e.RequestID)]
			var typ string
			if ok {
				typ = req.ResourceType
				if req.DurationMs == 0 && !req.StartedAt.IsZero() {
					req.DurationMs = time.Since(req.StartedAt).Milliseconds()
				}
			}
			r.mu.Unlock()
			if !ok {
				return
			}
			switch strings.ToLower(typ) {
			case "image", "stylesheet", "font", "media", "script", "other":
				if !strings.Contains(strings.ToLower(req.MimeType), "json") {
					return
				}
			}
			r.fetchBody(string(e.RequestID))
		},
		func(e *proto.NetworkLoadingFailed) {
			r.mu.Lock()
			if req, ok := r.index[string(e.RequestID)]; ok {
				req.Failed = true
				req.Error = e.ErrorText
			}
			r.mu.Unlock()
		},
		func(e *proto.PageFrameNavigated) {
			if e.Frame == nil {
				return
			}
			if e.Frame.ParentID != "" {
				// 子 iframe 导航/新建：重新注入录制脚本（轮询每轮都会重新扫描 iframe）
				go r.inject()
				return
			}
			url := e.Frame.URL
			r.mu.Lock()
			if url != "" && url != r.navURL && url != "about:blank" {
				r.navURL = url
				r.actions = append(r.actions, Action{Type: "navigate", URL: url, At: time.Now().UnixMilli()})
			}
			r.mu.Unlock()
			go r.inject()
		},
		func(e *proto.PageLoadEventFired) {
			go r.inject()
		},
	)
	go r.stopFn()
	if !r.SkipActions {
		r.inject()
		go r.poll()
	}
	return nil
}

func (r *Recorder) fetchBody(id string) {
	r.mu.Lock()
	req, ok := r.index[id]
	if !ok || req.RespBody != "" {
		r.mu.Unlock()
		return
	}
	r.mu.Unlock()
	r.wg.Add(1)
	go func() {
		defer r.wg.Done()
		res, err := proto.NetworkGetResponseBody{RequestID: proto.NetworkRequestID(id)}.
			Call(r.page.Timeout(8 * time.Second))
		if err != nil || res == nil {
			return
		}
		body := res.Body
		if res.Base64Encoded {
			if b, err := base64.StdEncoding.DecodeString(body); err == nil {
				body = string(b)
			}
		}
		truncated := false
		if len(body) > r.maxBody {
			body = body[:r.maxBody]
			truncated = true
		}
		r.mu.Lock()
		req.RespBody = body
		req.BodyTruncated = truncated
		req.Size = len(body)
		trim := strings.TrimSpace(body)
		req.IsJSON = strings.HasPrefix(trim, "{") || strings.HasPrefix(trim, "[")
		if req.DurationMs == 0 && !req.StartedAt.IsZero() {
			req.DurationMs = time.Since(req.StartedAt).Milliseconds()
		}
		r.mu.Unlock()
	}()
}

func (r *Recorder) poll() {
	t := time.NewTicker(350 * time.Millisecond)
	defer t.Stop()
	for {
		select {
		case <-r.stopCh:
			return
		case <-t.C:
			// 轮询抢不到页面求值锁（回放正在操作页面）就跳过本轮，
			// 动作都缓存在页面里的 window.__rec，下一轮再取不会丢。
			r.drainActions(0)
		}
	}
}

// evalLocked 拿到页面求值锁后执行 fn；wait 内抢不到锁返回 false（调用方跳过本次即可）。
func evalLocked(page *rod.Page, wait time.Duration, fn func(p *rod.Page)) bool {
	l := tryEvalLock(page, wait)
	if l == nil {
		return false
	}
	defer l.Unlock()
	fn(page)
	return true
}

// framePages 返回需要采集动作的页面（主页面 + 各 iframe），带选择器标注。
// 每次都重新扫描：iframe 导航后旧 Page 的 jsCtxID 会失效（读到的是加载前的空窗口），
// 缓存复用会导致 iframe 里的动作一直录不到，所以宁可贵一点也要拿新的。
func (r *Recorder) framePages(wait time.Duration) []frameRef {
	var frames []frameRef
	evalLocked(r.page, wait, func(p *rod.Page) {
		frames = walkFrames(p, 1200*time.Millisecond, 5)
	})
	return frames
}

// drainActions 把主页面与所有 iframe 里累计的录制动作取出来。
// wait>0 时会在该时长内等待页面求值锁（Stop 收尾用），否则抢不到就放弃本轮。
// 注意：每个页面单独抢锁，取完立刻释放，避免长时间阻塞回放。
func (r *Recorder) drainActions(wait time.Duration) {
	pages := append([]frameRef{{Sel: "", Page: r.page}}, r.framePages(wait)...)
	if debugDrain {
		fmt.Fprintf(os.Stderr, "[drain] pages=%d\n", len(pages))
	}
	for _, f := range pages {
		var raw string
		var evalErr error
		got := false
		evalLocked(f.Page, wait, func(p *rod.Page) {
			res, err := p.Timeout(4 * time.Second).Eval(`() => {
				const out = { actions: [], diag: [] };
				if (window.__rec) { out.actions = window.__rec; window.__rec = []; }
				if (window.__diag) { out.diag = window.__diag; window.__diag = []; }
				// 只清顶层文档的持久化存储：同源 iframe 与父页面共享 sessionStorage，
				// 在 iframe 里清空会把父页面尚未取走的动作一起删掉。
				let isTop = false;
				try { isTop = window.top === window; } catch (e) { isTop = false; }
				if (isTop) {
					try { sessionStorage.setItem('__collect_actions', '[]'); sessionStorage.setItem('__collect_diag', '[]'); } catch (e) {}
				}
				return JSON.stringify(out);
			}`)
			if err != nil || res == nil {
				evalErr = err
				return
			}
			raw, got = res.Value.Str(), true
		})
		if !got {
			if debugDrain {
				fmt.Fprintf(os.Stderr, "[drain] frame=%q eval 未成功: %v\n", f.Sel, evalErr)
			}
			continue
		}
		if debugDrain && strings.TrimSpace(raw) != "{}" {
			fmt.Fprintf(os.Stderr, "[drain] frame=%q raw=%s\n", f.Sel, raw)
		}
		var payload struct {
			Actions []Action   `json:"actions"`
			Diag    []DiagItem `json:"diag"`
		}
		if json.Unmarshal([]byte(raw), &payload) != nil {
			continue
		}
		// 累积诊断（带上来源 frame）
		if len(payload.Diag) > 0 {
			r.mu.Lock()
			for _, d := range payload.Diag {
				if d.Frame == "" {
					d.Frame = f.Sel
				}
				r.diag = append(r.diag, d)
			}
			if len(r.diag) > 500 {
				r.diag = r.diag[len(r.diag)-500:]
			}
			r.mu.Unlock()
		}
		list := payload.Actions
		if len(list) == 0 {
			continue
		}
		for i := range list {
			if list[i].Frame == "" {
				list[i].Frame = f.Sel
			}
		}
		r.mu.Lock()
		for _, a := range list {
			// 连续输入合并：同一 iframe 内同一元素只保留最后一次输入
			if a.Type == "input" && len(r.actions) > 0 {
				last := r.actions[len(r.actions)-1]
				if last.Type == "input" && last.Selector == a.Selector && last.Frame == a.Frame && a.At-last.At < 3000 {
					r.actions[len(r.actions)-1] = a
					continue
				}
			}
			r.actions = append(r.actions, a)
		}
		r.mu.Unlock()
	}
}

func (r *Recorder) inject() {
	if r.SkipActions {
		return
	}
	// 主页面 + 已存在的 iframe 都注入一遍（页面跳转中可能失败，忽略）。
	// 每次求值单独抢锁，避免占着锁把回放步骤堵住。
	evalLocked(r.page, 2*time.Second, func(p *rod.Page) {
		_, _ = p.Timeout(1500 * time.Millisecond).Eval("(" + recordJS + ")()")
	})
	for _, f := range r.framePages(1500 * time.Millisecond) {
		evalLocked(f.Page, 1200*time.Millisecond, func(p *rod.Page) {
			_, _ = p.Timeout(1500 * time.Millisecond).Eval("(" + recordJS + ")()")
		})
	}
}

func (r *Recorder) Stop() {
	r.stopOnce.Do(func() {
		close(r.stopCh)
	})
	// 取消事件分发上下文即可结束 EachEvent 的循环（不要直接调用 stopFn，它会一直阻塞）
	if r.cancel != nil {
		r.cancel()
		r.cancel = nil
	}
	done := make(chan struct{})
	go func() { r.wg.Wait(); close(done) }()
	select {
	case <-done:
	case <-time.After(6 * time.Second):
	}
	// 最后一次拾取动作
	if !r.SkipActions {
		r.drainActions(3 * time.Second)
	}
}

func (r *Recorder) Requests() []CapRequest {
	r.mu.Lock()
	defer r.mu.Unlock()
	out := make([]CapRequest, 0, len(r.reqs))
	for _, q := range r.reqs {
		out = append(out, *q)
	}
	return out
}

func (r *Recorder) Actions() []Action {
	r.mu.Lock()
	defer r.mu.Unlock()
	out := make([]Action, len(r.actions))
	copy(out, r.actions)
	return out
}

// Diagnostics 返回录制诊断（每次点击/按下的原始目标与处理结果）
func (r *Recorder) Diagnostics() []DiagItem {
	r.mu.Lock()
	defer r.mu.Unlock()
	out := make([]DiagItem, len(r.diag))
	copy(out, r.diag)
	return out
}

const recordJS = `() => {
  // 版本号：脚本逻辑更新后，页面里若还是旧版注入（SPA 未刷新/热更新），
  // 必须重装，否则用户「改了代码却还不行」。改录制逻辑时递增此版本。
  const REC_VERSION = 3;
  if (window.__recordInstalled && window.__recordVersion === REC_VERSION) return true;
  window.__recordInstalled = true;
  window.__recordVersion = REC_VERSION;
  // 动作持久化：仅「顶层主文档」使用 sessionStorage，用于录制中页面跳转
  // 时新文档重新注入脚本后不丢上一页未取走的动作。
  // 关键限制：同源 iframe 与父页面共享同一个 sessionStorage，若 iframe 也
  // 读写它会互相覆盖（父页面 drain 清空 → iframe 动作丢失；iframe 读到父页面
  // 动作 → 重复）。因此 iframe 内只用内存数组（其生命周期跟随该文档）。
  const isTop = (function () { try { return window.top === window; } catch (e) { return false; } })();
  const STORE = '__collect_actions';
  const DIAG = '__collect_diag';
  const loadStore = (key) => {
    if (!isTop) return [];
    try {
      const raw = sessionStorage.getItem(key);
      const a = raw ? JSON.parse(raw) : [];
      return Array.isArray(a) ? a : [];
    } catch (e) { return []; }
  };
  window.__rec = loadStore(STORE);
  const persist = () => {
    if (!isTop) return;
    try { sessionStorage.setItem(STORE, JSON.stringify(window.__rec)); } catch (e) {}
  };
  const push = (o) => { try { window.__rec.push(o); persist(); } catch (e) {} };
  // 诊断：记录每一次点击/按下的原始目标（tag/文字/是否被转成动作），
  // 供工作台「录制诊断」查看，解决「明明点了却没录到」的排查。
  window.__diag = loadStore(DIAG);
  const diag = (o) => {
    try {
      o.at = Date.now();
      window.__diag.push(o);
      if (window.__diag.length > 300) window.__diag = window.__diag.slice(-300);
      if (isTop) sessionStorage.setItem(DIAG, JSON.stringify(window.__diag));
    } catch (e) {}
  };
  const cpath = (el) => {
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
          const same = Array.prototype.filter.call(parent.children, c => c.tagName === cur.tagName);
          if (same.length > 1) part += ':nth-of-type(' + (same.indexOf(cur) + 1) + ')';
        }
        parts.unshift(part);
        if (cur.id) { parts[0] = '#' + CSS.escape(cur.id); break; }
        cur = parent; depth++;
      }
      return parts.join(' > ');
    } catch (e) { return ''; }
  };
  const info = (el) => ({ selector: cpath(el), text: ((el.innerText || el.value || el.getAttribute('aria-label') || '') + '').trim().slice(0, 80), url: location.href, at: Date.now() });
  // optionValue 从选项元素上取出「提交给业务的值」：data-* 优先，其次 value 属性
  const optionValue = (el) => {
    const attrs = ['data-value', 'data-val', 'data-v', 'data-key', 'data-id', 'value'];
    for (let i = 0; i < attrs.length; i++) {
      const v = el.getAttribute(attrs[i]);
      if (v !== null && v !== '') return v;
    }
    return ((el.innerText || '') + '').trim().slice(0, 120);
  };
  // optionLooksLike 判断元素是否带「下拉选项」语义。
  // 关键区分：弹层选项几乎总是数据驱动（data-value/data-v/role=option），
  // 普通页面的 li（侧边菜单项、列表行）不带这些。裸 li/dd 不能算选项，
  // 否则 fixed 定位菜单里的点击会被误判成下拉选择。
  const optionLooksLike = (el) => {
    if (!el || el.nodeType !== 1) return false;
    const tag = (el.tagName || '').toLowerCase();
    const role = (el.getAttribute('role') || '').toLowerCase();
    const hasValue = !!el.getAttribute('data-value') || !!el.getAttribute('data-v') || !!el.getAttribute('data-val');
    if (hasValue) return true;
    if (role === 'option' || role === 'menuitem' || role === 'treeitem') return true;
    // .el-select-dropdown__item 等知名组件库选项类
    const cls = String(el.className || '');
    if (/el-select-dropdown__item|ant-select-item-option|pika-option|dropdown-item/i.test(cls)) return true;
    // 裸 option 永远是选项（在原生 select 里）
    return tag === 'option';
  };
  // popupLayer 向上找「浮层容器」：绝对/固定定位且当前可见。
  const popupLayer = (el) => {
    let cur = el;
    while (cur && cur !== document.body && cur !== document.documentElement) {
      const cs = getComputedStyle(cur);
      const shown = cs.display !== 'none' && cs.visibility !== 'hidden' && cs.opacity !== '0' && !cur.hidden;
      if (shown && (cs.position === 'absolute' || cs.position === 'fixed')) return cur;
      cur = cur.parentElement;
    }
    return null;
  };
  // 最近一次点击：用于确认「弹层是这次点击才打开的」
  let lastClickEl = null, lastClickAt = 0;
  // 抑制标记：mousedown 已把某元素记成 select 后，紧随其后的 click 不再重复记录
  let suppressClickEl = null, suppressClickUntil = 0;
  // seq：给动作一个单调序号，drain 时按它去重/合并
  let seq = 0;
  const stamp = (o) => { seq += 1; o.k = seq; return o; };
  // textInputLike 输入类控件：它们的 mousedown/click 是「聚焦/输入」，
  // 绝不能当选项（否则普通表单输入框会被误记成下拉选择）。
  const textInputLike = (el) => {
    const tag = (el.tagName || '').toLowerCase();
    if (tag === 'textarea') return true;
    if (tag !== 'input') return false;
    const ty = (el.type || '').toLowerCase();
    return ty === '' || ty === 'text' || ty === 'password' || ty === 'number' ||
      ty === 'search' || ty === 'email' || ty === 'tel' || ty === 'url' || ty === 'checkbox' || ty === 'radio' || ty === 'file' || ty === 'range';
  };
  // popupKind 判断浮层是不是「下拉弹层」而非页面常驻布局。
  // 页面常驻的 fixed/absolute 容器（侧边菜单、吸顶导航、表单区）里点
  // li/div 是普通点击，不能算下拉选择。
  //
  // 判定依据（按可靠度）：
  //  1. class/role 带下拉语义 → 直接认定弹层
  //  2. 直接挂在 body 下的 portal 浮层 → 弹层
  //  3. 「出现时机」：首次观测到该浮层可见的时间晚于最近一次点击
  //     （说明它是用户点击后才打开的）→ 弹层
  // seenAt 用 WeakMap 记录每个定位容器「第一次被看到可见」的时刻，
  // 在每次 mousedown / click 的 capture 阶段刷新。
  // layerShownAt 记录「某定位容器最近一次变为可见」的时刻（不是首次）。
  // 隐藏→可见的转变才更新，因此能准确反映「它是什么时候被打开的」。
  const layerShownAt = new WeakMap();
  const layerWasShown = new WeakMap();
  // scanLayers 刷新各定位容器的可见状态与「变为可见」的时间。
  // 性能：只扫事件 target 祖先链 + body 直接子级（portal 弹层）。
  // 每个元素只取一次 getComputedStyle。
  const scanLayers = (target) => {
    const now = Date.now();
    const visit = (e) => {
      if (!e || e.nodeType !== 1) return;
      const cs = getComputedStyle(e);
      if (cs.position !== 'absolute' && cs.position !== 'fixed') return;
      const shown = cs.display !== 'none' && cs.visibility !== 'hidden' && Number(cs.opacity) !== 0 && !e.hidden;
      const was = !!layerWasShown.get(e);
      if (shown && !was) {
        // 由隐藏变可见：记录「刚被打开」的时刻
        layerShownAt.set(e, now);
      }
      layerWasShown.set(e, shown);
    };
    let cur = target;
    while (cur && cur !== document.documentElement) { visit(cur); cur = cur.parentElement; }
    const kids = document.body ? document.body.children : [];
    for (let i = 0; i < kids.length && i < 200; i++) visit(kids[i]);
  };
  const popupKind = (layer) => {
    const cls = String(layer.className || '');
    const role = (layer.getAttribute('role') || '').toLowerCase();
    if (/dropdown|popover|popup|select|picker|options|combo|listbox|popper/i.test(cls) ||
        /listbox|menu|dialog/i.test(role)) return 'dropdown';
    if (layer.parentElement === document.body) return 'portal';
    // 最近 5 秒内才变为可见 → 是用户点击后才打开的弹层
    const shownAt = layerShownAt.get(layer);
    if (shownAt && Date.now() - shownAt < 5000) return 'opened';
    return '';
  };
  // optionRule 判断元素是否是「候选选项」。
  //   1) 不是输入类控件、不是按钮/链接/图片
  //   2) 带选项语义（role/组件库类/data-*）→ 直接接受
  //   3) 裸 li/dd/span/div 等 → 先记为候选，由后面的「弹层判定」把关
  const optionRule = (el) => {
    if (!el || el.nodeType !== 1) return false;
    if (textInputLike(el)) return false;
    const tag = (el.tagName || '').toLowerCase();
    if (tag === 'button' || tag === 'a' || tag === 'img' || tag === 'svg' || tag === 'input' ||
        tag === 'select' || tag === 'textarea' || tag === 'html' || tag === 'body') return false;
    if (optionLooksLike(el)) return true;
    // 裸元素：只有文字短小才可能是选项（避免整块容器）
    const t = ((el.innerText || el.textContent || '') + '').replace(/\s+/g, ' ').trim();
    if (t.length === 0 || t.length > 60) return false;
    return tag === 'li' || tag === 'dd' || tag === 'option' || tag === 'span' ||
      tag === 'div' || tag === 'p' || tag === 'em' || tag === 'strong';
  };
  document.addEventListener('mousedown', (ev) => {
    // capture 阶段、组件库 handler 之前：刷新各定位容器的「首次可见时间」，
    // 保证本次 mousedown 判定用的是事件发生前的观测状态。
    scanLayers(ev.target);
    const el = ev.target && ev.target.nodeType === 1 ? ev.target : null;
    if (!el) return;
    const rawTag = (el.tagName || '').toLowerCase();
    const rawText = ((el.innerText || el.textContent || '') + '').replace(/\s+/g, ' ').trim().slice(0, 40);
    if (!optionRule(el)) { diag({ ev: 'mousedown', tag: rawTag, text: rawText, skip: 'not-option' }); return; }
    // 必须在「浮层」里（绝对/固定定位容器、且非 body）。
    const layer = popupLayer(el);
    if (!layer) { diag({ ev: 'mousedown', tag: rawTag, text: rawText, skip: 'no-layer' }); return; }
    // 浮层必须是「下拉弹层」，不能是页面常驻的 fixed/absolute 布局。
    // 这是防止「普通点击被误判成下拉选择」的关键闸门。
    const kind = popupKind(layer);
    if (!kind) { diag({ ev: 'mousedown', tag: rawTag, text: rawText, skip: 'not-dropdown' }); return; }
    // 触发器：优先用最近点击的元素；没有则回退到浮层的「兄弟/前序」可点元素。
    let triggerEl = lastClickEl;
    let trigger = triggerEl ? cpath(triggerEl) : '';
    if (!trigger) {
      // 找浮层容器外的、最近的可见可点元素作为触发器（组件库常见：弹层与
      // 触发器同级挂在 body 下）。这里简单回退到 body 前一个兄弟。
      const sib = layer.previousElementSibling;
      if (sib && selectableItem(sib)) { triggerEl = sib; trigger = cpath(sib); }
    }
    const o = stamp(info(el));
    o.type = 'select';
    o.value = optionValue(el);
    if (trigger) o.trigger = trigger;
    const tv = triggerEl ? ((triggerEl.innerText || triggerEl.value || '') + '').trim().slice(0, 120) : '';
    // 注意：字段名必须是 trigger_text，与 Go 端 Action.TriggerText 的 json tag 一致；
    // 写成驼峰 triggerText 会被反序列化静默丢弃
    if (tv) o.trigger_text = tv;
    diag({ ev: 'mousedown', tag: rawTag, text: rawText, rec: 'select', sel: o.selector, trigger: o.trigger || '' });
    push(o);
    // 这次 mousedown 已经提交了选择：紧随其后的 click（若还触发）不再重复记录
    suppressClickEl = el; suppressClickUntil = Date.now() + 900;
    lastClickEl = null; lastClickAt = 0;
  }, true);
  document.addEventListener('click', (ev) => {
    // 同步刷新可见层时间戳：click 阶段弹层可能已展开（触发器自身 handler 已跑），
    // 此时记录的 seenAt 会晚于 lastClickAt，下一次 mousedown 判定为「新弹层」。
    scanLayers(ev.target);
    let el = ev.target;
    if (!el || el.nodeType !== 1) return;
    const rawTag = (el.tagName || '').toLowerCase();
    const rawText = ((el.innerText || el.textContent || '') + '').replace(/\s+/g, ' ').trim().slice(0, 40);
    // 已被 mousedown 记成 select 的同一次操作，跳过避免重复
    if (suppressClickEl && Date.now() < suppressClickUntil &&
      (el === suppressClickEl || suppressClickEl.contains(el) || el.contains(suppressClickEl))) {
      diag({ ev: 'click', tag: rawTag, text: rawText, skip: 'dup-select' });
      return;
    }
    // 记录策略：尽量不丢。只跳过「纯文本输入框/多行文本」这类点击没有意义的元素，
    // 其余一律记录（用户要求「所有页面动作都要记录」）。是否转成步骤由生成层决定。
    const tag = (el.tagName || '').toLowerCase();
    const ty = (el.type || '').toLowerCase();
    const textInput = tag === 'input' &&
      (ty === 'text' || ty === 'password' || ty === 'number' || ty === 'search' || ty === 'email' || ty === '' || ty === 'tel' || ty === 'url');
    if (textInput || tag === 'textarea') {
      diag({ ev: 'click', tag: rawTag, text: rawText, skip: 'text-input' });
      return;
    }
    // 优先上溯到可点击语义元素（按钮/链接/选项等），拿不到就用原始 target。
    // 注意：li 必须在候选里，否则下拉选项会被 closest 成外层容器。
    el = el.closest('button,a,[role=button],[role=option],[role=menuitem],[role=treeitem],input,select,textarea,label,li,dd,option,td,th,img,span,i') || el;
    lastClickEl = el; lastClickAt = Date.now();
    const o = stamp(info(el)); o.type = 'click'; o.x = ev.clientX; o.y = ev.clientY;
    diag({ ev: 'click', tag: rawTag, text: rawText, rec: o.type, sel: o.selector });
    push(o);
  }, true);
  const timers = new WeakMap();
  document.addEventListener('input', (ev) => {
    const el = ev.target;
    if (!el || !el.tagName) return;
    const tag = el.tagName.toLowerCase();
    if (tag !== 'input' && tag !== 'textarea') return;
    const ty = (el.type || 'text').toLowerCase();
    if (ty === 'checkbox' || ty === 'radio' || ty === 'file' || ty === 'range') return;
    if (timers.has(el)) clearTimeout(timers.get(el));
    timers.set(el, setTimeout(() => { const o = stamp(info(el)); o.type = 'input'; o.value = el.value; push(o); }, 350));
  }, true);
  document.addEventListener('change', (ev) => {
    const el = ev.target;
    if (!el || !el.tagName) return;
    const tag = el.tagName.toLowerCase();
    const ty = (el.type || '').toLowerCase();
    const o = stamp(info(el));
    if (tag === 'select') { o.type = 'select'; o.value = el.value; push(o); return; }
    if (ty === 'checkbox' || ty === 'radio') { o.type = 'input'; o.value = el.checked ? 'true' : 'false'; push(o); }
  }, true);
  document.addEventListener('keydown', (ev) => {
    if (ev.key === 'Enter' || ev.key === 'Tab') {
      const o = stamp(info(ev.target));
      o.type = 'press'; o.key = ev.key;
      push(o);
    }
  }, true);
  return true;
}`
