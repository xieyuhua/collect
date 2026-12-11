package browser

import (
	"regexp"
	"testing"
)

// 静态检查：recordJS 里出现的所有「函数调用」，必须在本脚本内定义过
// 或是已知的浏览器全局函数。这能抓到「重命名/删除函数后忘记更新调用」。
func TestRecordJSAllCalleesDefined(t *testing.T) {
	// 去掉字符串字面量（单/双引号），避免把 CSS 选择器（如 ':nth-of-type('）
	// 或文本内容误判成函数调用。
	src := recordJS
	src = regexp.MustCompile(`'(?:[^'\\]|\\.)*'`).ReplaceAllString(src, "STR")
	src = regexp.MustCompile(`"(?:[^"\\]|\\.)*"`).ReplaceAllString(src, "STR")

	// 1) 收集本脚本定义的函数/常量（const name = (...) => / function name( / const name = function）
	defineRe := regexp.MustCompile(`(?:const|let|var)\s+([A-Za-z_$][\w$]*)\s*=|function\s+([A-Za-z_$][\w$]*)\s*\(`)
	defined := map[string]bool{}
	for _, m := range defineRe.FindAllStringSubmatch(src, -1) {
		if m[1] != "" {
			defined[m[1]] = true
		}
		if m[2] != "" {
			defined[m[2]] = true
		}
	}
	// 常见的内置/全局
	builtin := map[string]bool{
		"if": true, "for": true, "while": true, "switch": true, "catch": true, "return": true,
		"function": true, "typeof": true, "new": true, "Date": true, "JSON": true, "String": true,
		"Number": true, "Array": true, "Object": true, "Math": true, "Promise": true, "setTimeout": true,
		"clearTimeout": true, "setInterval": true, "clearInterval": true, "parseInt": true, "parseFloat": true,
		"encodeURIComponent": true, "decodeURIComponent": true, "Event": true, "MouseEvent": true,
		"KeyboardEvent": true, "PointerEvent": true, "WeakMap": true, "WeakSet": true, "Map": true,
		"Set": true, "RegExp": true, "Error": true, "isNaN": true, "Boolean": true, "getComputedStyle": true,
		"querySelector": true, "querySelectorAll": true, "getElementById": true, "addEventListener": true,
		"removeEventListener": true, "dispatchEvent": true, "contains": true, "closest": true,
		"getAttribute": true, "setAttribute": true, "hasAttribute": true, "removeAttribute": true,
		"getBoundingClientRect": true, "indexOf": true, "includes": true,
		"forEach": true, "map": true, "filter": true, "find": true, "some": true, "every": true,
		"push": true, "slice": true, "join": true, "split": true, "replace": true, "trim": true,
		"startsWith": true, "endsWith": true, "toLowerCase": true, "toUpperCase": true, "toString": true,
		"test": true, "exec": true, "apply": true, "call": true, "bind": true, "has": true, "get": true,
		"set": true, "add": true, "delete": true, "keys": true, "values": true, "entries": true,
	}
	// Go 的 RE2 不支持 lookbehind，先匹配「标识符 + 括号」再过滤掉
	// 前面紧跟 . 或 $ 的情况（对象方法、jQuery 风格）以及关键字。
	callRe := regexp.MustCompile(`([A-Za-z_$][\w$]*)\s*\(`)
	missing := []string{}
	seen := map[string]bool{}
	for _, loc := range callRe.FindAllStringSubmatchIndex(src, -1) {
		name := src[loc[2]:loc[3]]
		start := loc[0]
		if start > 0 {
			prev := src[start-1]
			if prev == '.' || prev == '$' || prev == '_' || (prev >= '0' && prev <= '9') ||
				(prev >= 'a' && prev <= 'z') || (prev >= 'A' && prev <= 'Z') {
				continue // 方法调用 / 属性名 / 标识符的一部分
			}
		}
		if defined[name] || builtin[name] || seen[name] {
			continue
		}
		seen[name] = true
		missing = append(missing, name)
	}
	if len(missing) > 0 {
		t.Fatalf("recordJS 中调用了未定义的函数（会导致运行时 ReferenceError）: %v", missing)
	}
}
