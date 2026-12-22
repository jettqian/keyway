package privacy

import (
	"bytes"
	"encoding/json"
	"fmt"
	"maps"
	"sort"
	"strconv"
	"strings"

	"keyway/internal/jsonx"
)

const maxPlaceholderLen = 40 // "{{CATEGORY_24_CHARS_12345678}}"

// RestoreText 纯文本中将已知占位符换回原值
func (s *Session) RestoreText(text string) string {
	if !s.Active() || !strings.Contains(text, "{{") {
		return text
	}
	return placeholderRe.ReplaceAllStringFunc(text, func(ph string) string {
		if orig, ok := s.lookup(ph); ok {
			return orig
		}
		return ph
	})
}

// RestoreBody 非流式响应体还原：
// JSON 响应按 JSON 字符串值递归还原后重序列化（保证含 \ / " / \n 的原值如 Windows 路径、
// PEM 私钥还原后依然是 100% 合法 JSON）；非 JSON 走纯文本还原
func (s *Session) RestoreBody(body []byte, contentType string) []byte {
	if !s.Active() || !bytes.Contains(body, []byte("{{")) {
		return body
	}
	if strings.Contains(strings.ToLower(contentType), "json") || bytes.HasPrefix(bytes.TrimSpace(body), []byte("{")) {
		var doc any
		if jsonx.Decode(body, &doc) == nil {
			if restoreJSONValue(doc, s) {
				if out, err := json.Marshal(doc); err == nil {
					return out
				}
			}
			return body
		}
	}
	return []byte(s.RestoreText(string(body)))
}

// RestoreTextInJSONString 针对“嵌套 JSON 字符串”（如工具调用 arguments / partial_json）还原占位符：
// 原值含 \、"、\n 等字符时执行内层 JSON 转义，保证客户端二次 JSON.parse 100% 合法
func (s *Session) RestoreTextInJSONString(text string) string {
	if !s.Active() || !strings.Contains(text, "{{") {
		return text
	}
	return placeholderRe.ReplaceAllStringFunc(text, func(ph string) string {
		if orig, ok := s.lookup(ph); ok {
			if b, err := json.Marshal(orig); err == nil && len(b) >= 2 {
				return string(b[1 : len(b)-1])
			}
			return orig
		}
		return ph
	})
}

func restoreJSONValue(v any, s *Session) bool {
	changed := false
	switch x := v.(type) {
	case map[string]any:
		for k, val := range x {
			if str, ok := val.(string); ok {
				var out string
				if k == "arguments" || k == "partial_json" {
					out = s.RestoreTextInJSONString(str)
				} else {
					out = s.RestoreText(str)
				}
				if out != str {
					x[k] = out
					changed = true
				}
				continue
			}
			if restoreJSONValue(val, s) {
				changed = true
			}
		}
	case []any:
		for i, item := range x {
			if str, ok := item.(string); ok {
				if out := s.RestoreText(str); out != str {
					x[i] = out
					changed = true
				}
				continue
			}
			if restoreJSONValue(item, s) {
				changed = true
			}
		}
	}
	return changed
}

// ---------- 流式 SSE 跨帧还原器（支持正文与工具调用参数跨 chunk 拼接还原） ----------

type pendingDelta struct {
	buf  string
	line []byte // 只含待输出片段，避免在流结束时重复输出其他候选或工具调用
}

// StreamRestorer SSE 响应流还原器：
//   - 对 OpenAI Chat / OpenAI Responses / Anthropic Messages / Gemini 的文本与工具参数 delta
//     维护按通道隔离的滑动缓冲，即使 {{API_KEY_k3v9x2mq}} 被模型 token 拆成 3~4 个 SSE 帧
//     也能无缝拼齐并还原为原值（含 JSON 字符串转义安全）；
//   - 对非 delta 完整 JSON 帧（如 response.completed）直接做递归 JSON 字符串还原；
//   - 对非占位符的普通 "{{"（如 Go 模板 `{{ .Name }}`）立刻放行，零延迟不吞字。
type StreamRestorer struct {
	session *Session
	streams map[string]*pendingDelta
}

// NewStreamRestorer 构造 SSE 还原器；session 为空或未启用还原时返回 nil
func NewStreamRestorer(s *Session) *StreamRestorer {
	if s == nil || !s.Active() {
		return nil
	}
	return &StreamRestorer{
		session: s,
		streams: map[string]*pendingDelta{},
	}
}

// FeedLine 喂入一行 SSE 原始字节，返回应立即写给客户端的 0 条、1 条或多条 SSE 行。
// 当该帧文本恰好是未闭合占位符前缀（如 "{{" 或 "{{API_KEY_"）时，暂缓输出该字段的未完成部分，
// 待下一帧拼齐后一并还原吐出。
func (r *StreamRestorer) FeedLine(line []byte) [][]byte {
	if r == nil || len(line) == 0 {
		return [][]byte{line}
	}
	trimmed := bytes.TrimRight(line, "\r\n")
	suffix := line[len(trimmed):]
	if !bytes.HasPrefix(trimmed, []byte("data:")) {
		return [][]byte{line}
	}
	rest := trimmed[5:]
	leadSpaces := 0
	for leadSpaces < len(rest) && rest[leadSpaces] == ' ' {
		leadSpaces++
	}
	prefix := trimmed[:5+leadSpaces]
	payload := rest[leadSpaces:]
	if len(payload) == 0 || bytes.Equal(payload, []byte("[DONE]")) {
		flushed := r.Flush()
		return append(flushed, line)
	}

	var obj map[string]any
	if err := jsonx.Decode(payload, &obj); err != nil {
		// 非 JSON data 行：按纯文本直接还原
		if bytes.Contains(payload, []byte("{{")) {
			out := r.session.RestoreText(string(payload))
			return [][]byte{joinSSE(prefix, []byte(out), suffix)}
		}
		return [][]byte{line}
	}

	if out, ok := r.restoreDeltas(obj, prefix, suffix); ok {
		return out
	}

	// 非 delta 事件（如 content_block_stop / message_stop / response.completed）：
	// 先把任何残留的未闭合 delta 刷出，再对本帧自身做完整 JSON 还原
	var out [][]byte
	if shouldFlushBeforeEvent(obj) {
		out = append(out, r.Flush()...)
	}
	if bytes.Contains(payload, []byte("{{")) && restoreJSONValue(obj, r.session) {
		if encoded, err := json.Marshal(obj); err == nil {
			out = append(out, joinSSE(prefix, encoded, suffix))
			return out
		}
	}
	out = append(out, line)
	return out
}

// Flush 流结束时刷出所有缓冲区残留文本（如普通代码末尾恰好出现未闭合的 "{{"），确保绝不丢字
func (r *StreamRestorer) Flush() [][]byte {
	if r == nil || len(r.streams) == 0 {
		return nil
	}
	return r.flushPrefix("")
}

func (r *StreamRestorer) flushPrefix(prefix string) [][]byte {
	var keys []string
	for key := range r.streams {
		if strings.HasPrefix(key, prefix) {
			keys = append(keys, key)
		}
	}
	sort.Strings(keys)
	var out [][]byte
	for _, key := range keys {
		out = append(out, append(r.streams[key].line, '\n'))
		delete(r.streams, key)
	}
	return out
}

// trailingPlaceholderPrefix 返回 s 末尾可能是未闭合占位符 {{CATEGORY_hex8}} 的起始下标；
// 若无潜在前缀则返回 len(s)（全部可立即输出）。
// 对普通文本中的 "{{ .Name }}" 等非占位符语法立即返回 len(s)，零额外延迟。
func trailingPlaceholderPrefix(s string) int {
	n := len(s)
	start := n - maxPlaceholderLen
	if start < 0 {
		start = 0
	}
	// 末尾单个 '{'：下一个 chunk 可能以 '{' 开头组成 "{{"
	if n > 0 && s[n-1] == '{' {
		if n == 1 || s[n-2] != '{' {
			return n - 1
		}
	}
	idx := strings.LastIndex(s[start:], "{{")
	if idx < 0 {
		return n
	}
	abs := start + idx
	tail := s[abs:]
	// 若已包含 "}}"，则已经闭合（或已处理），不再扣留
	if strings.Contains(tail, "}}") {
		return n
	}
	if len(tail) > maxPlaceholderLen {
		return n
	}
	// 校验 "{{" 之后的字符是否全部合法属于占位符字符集 [A-Z0-9_a-f] 及末尾可选单 '}'
	body := tail[2:]
	if strings.HasSuffix(body, "}") {
		body = body[:len(body)-1]
	}
	for i := 0; i < len(body); i++ {
		ch := body[i]
		ok := (ch >= 'A' && ch <= 'Z') || (ch >= '0' && ch <= '9') || (ch >= 'a' && ch <= 'f') || ch == '_'
		if !ok {
			return n // 如 "{{ .Name"，立刻放行
		}
	}
	return abs
}

func shouldFlushBeforeEvent(obj map[string]any) bool {
	if t, ok := obj["type"].(string); ok {
		switch t {
		case "content_block_stop", "message_delta", "message_stop",
			"response.completed", "response.output_text.done", "response.function_call_arguments.done",
			"response.output_item.done", "response.done":
			return true
		}
	}
	return false
}

func deltaIndex(obj map[string]any, fallback int) string {
	if idx, ok := obj["index"].(json.Number); ok {
		return idx.String()
	}
	return strconv.Itoa(fallback)
}

// 每个候选和工具调用独立缓冲。同一帧只编码一次，保留其他候选和用量字段。
func (r *StreamRestorer) restoreDeltas(obj map[string]any, prefix, suffix []byte) ([][]byte, bool) {
	var out [][]byte
	handled := false
	field := func(final bool, key string, target map[string]any, name string, tail func(string) map[string]any) {
		text, ok := target[name].(string)
		if !ok {
			return
		}
		handled = true
		if pd := r.streams[key]; pd != nil {
			text = pd.buf + text
			delete(r.streams, key)
		}
		if name == "arguments" || name == "partial_json" || obj["type"] == "response.function_call_arguments.delta" {
			text = r.session.RestoreTextInJSONString(text)
		} else {
			text = r.session.RestoreText(text)
		}
		n := len(text)
		if !final {
			n = trailingPlaceholderPrefix(text)
		}
		target[name] = text[:n]
		if n < len(text) {
			rest := text[n:]
			r.streams[key] = &pendingDelta{buf: rest, line: reencodeSSE(tail(rest), prefix, suffix)}
		}
	}
	switch obj["type"] {
	case "content_block_delta":
		delta, _ := obj["delta"].(map[string]any)
		name := "text"
		if delta["type"] == "input_json_delta" {
			name = "partial_json"
		} else if delta["type"] != "text_delta" {
			return nil, false
		}
		field(false, "an:"+deltaIndex(obj, 0)+":"+name, delta, name, func(t string) map[string]any {
			m := maps.Clone(obj)
			d := maps.Clone(delta)
			d[name] = t
			m["delta"] = d
			return m
		})
	case "response.output_text.delta", "response.function_call_arguments.delta":
		key := fmt.Sprint(obj["type"], ":", obj["output_index"], ":", obj["content_index"])
		field(false, key, obj, "delta", func(t string) map[string]any {
			m := maps.Clone(obj)
			m["delta"] = t
			return m
		})
	}
	choices, _ := obj["choices"].([]any)
	for i, item := range choices {
		ch, _ := item.(map[string]any)
		key := "oi:" + deltaIndex(ch, i) + ":"
		reason, _ := ch["finish_reason"].(string)
		delta, _ := ch["delta"].(map[string]any)
		tail := func(d map[string]any) map[string]any {
			m := maps.Clone(obj)
			delete(m, "usage")
			m["choices"] = []any{map[string]any{"index": indexValue(ch, i), "delta": d}}
			return m
		}
		field(reason != "", key+"content", delta, "content", func(t string) map[string]any { return tail(map[string]any{"content": t}) })
		calls, _ := delta["tool_calls"].([]any)
		for j, call := range calls {
			tc, _ := call.(map[string]any)
			fn, _ := tc["function"].(map[string]any)
			field(reason != "", key+"tc:"+deltaIndex(tc, j), fn, "arguments", func(t string) map[string]any {
				arg := map[string]any{"index": indexValue(tc, j), "function": map[string]any{"arguments": t}}
				return tail(map[string]any{"tool_calls": []any{arg}})
			})
		}
		if reason != "" {
			out = append(out, r.flushPrefix(key)...)
		}
	}
	candidates, _ := obj["candidates"].([]any)
	for i, item := range candidates {
		c, _ := item.(map[string]any)
		key := "gem:" + deltaIndex(c, i) + ":"
		reason, _ := c["finishReason"].(string)
		content, _ := c["content"].(map[string]any)
		parts, _ := content["parts"].([]any)
		for j, item := range parts {
			part, _ := item.(map[string]any)
			field(reason != "", key+strconv.Itoa(j), part, "text", func(t string) map[string]any {
				m := maps.Clone(obj)
				delete(m, "usageMetadata")
				partCopy := maps.Clone(part)
				partCopy["text"] = t
				body := maps.Clone(content)
				body["parts"] = []any{partCopy}
				m["candidates"] = []any{map[string]any{"index": indexValue(c, i), "content": body}}
				return m
			})
		}
		if reason != "" {
			out = append(out, r.flushPrefix(key)...)
		}
	}
	if !handled && len(out) == 0 {
		return nil, false
	}
	return append(out, reencodeSSE(obj, prefix, suffix)), true
}

func indexValue(obj map[string]any, fallback int) json.Number {
	return json.Number(deltaIndex(obj, fallback))
}

func reencodeSSE(obj map[string]any, prefix, suffix []byte) []byte {
	encoded, _ := json.Marshal(obj)
	return joinSSE(prefix, encoded, suffix)
}

func joinSSE(prefix, payload, suffix []byte) []byte {
	out := make([]byte, 0, len(prefix)+len(payload)+len(suffix))
	out = append(out, prefix...)
	out = append(out, payload...)
	out = append(out, suffix...)
	return out
}
