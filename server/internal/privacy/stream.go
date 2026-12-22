package privacy

import (
	"bytes"
	"encoding/json"
	"strings"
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
		if json.Unmarshal(body, &doc) == nil {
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
	buf        string
	nestedJSON bool
	template   map[string]any // 最近一帧的 JSON 模板，用于结束时把未闭合的普通 "{{" 原样吐出
	prefix     []byte         // "data: "
	suffix     []byte         // "\n" 或 "\r\n"
	setter     func(m map[string]any, text string)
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
// 当该帧文本恰好是未闭合占位符前缀（如 "{{" 或 "{{API_KEY_"）时，可能返回 nil 暂缓，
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
	if err := json.Unmarshal(payload, &obj); err != nil {
		// 非 JSON data 行：按纯文本直接还原
		if bytes.Contains(payload, []byte("{{")) {
			out := r.session.RestoreText(string(payload))
			return [][]byte{joinSSE(prefix, []byte(out), suffix)}
		}
		return [][]byte{line}
	}

	// 尝试提取已知协议的流式 delta 文本通道
	if key, text, nestedJSON, setter, ok := extractDelta(obj); ok {
		return r.handleDelta(key, text, nestedJSON, obj, prefix, suffix, setter)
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
	var out [][]byte
	for key, pd := range r.streams {
		if pd.buf != "" && pd.template != nil && pd.setter != nil {
			var text string
			if pd.nestedJSON {
				text = r.session.RestoreTextInJSONString(pd.buf)
			} else {
				text = r.session.RestoreText(pd.buf)
			}
			pd.setter(pd.template, text)
			if encoded, err := json.Marshal(pd.template); err == nil {
				out = append(out, joinSSE(pd.prefix, encoded, pd.suffix))
			}
		}
		delete(r.streams, key)
	}
	return out
}

func (r *StreamRestorer) handleDelta(key, text string, nestedJSON bool, obj map[string]any, prefix, suffix []byte, setter func(map[string]any, string)) [][]byte {
	pd := r.streams[key]
	if pd == nil {
		pd = &pendingDelta{nestedJSON: nestedJSON}
		r.streams[key] = pd
	}
	combined := pd.buf + text
	if combined == "" {
		// 空 delta（如首帧 role）直接原样透传
		return [][]byte{reencodeSSE(obj, prefix, suffix)}
	}
	// 先还原所有已闭合的占位符（嵌套 JSON 工具参数做内层 JSON 转义）
	if nestedJSON {
		combined = r.session.RestoreTextInJSONString(combined)
	} else {
		combined = r.session.RestoreText(combined)
	}
	// 检查尾部是否存在可能尚未闭合的占位符前缀（如 "{"、"{{"、"{{API_KEY_a1b"）
	holdIdx := trailingPlaceholderPrefix(combined)
	if holdIdx < len(combined) {
		emit := combined[:holdIdx]
		pd.buf = combined[holdIdx:]
		pd.nestedJSON = nestedJSON
		pd.template = obj
		pd.prefix = append([]byte(nil), prefix...)
		pd.suffix = append([]byte(nil), suffix...)
		pd.setter = setter
		if emit == "" {
			return nil // 整帧都属于待拼齐前缀，暂缓等待下一帧
		}
		setter(obj, emit)
		return [][]byte{reencodeSSE(obj, prefix, suffix)}
	}

	pd.buf = ""
	pd.template = nil
	if combined == text {
		// 未发生任何变化且无缓冲，直接原样写出
		return [][]byte{reencodeSSE(obj, prefix, suffix)}
	}
	setter(obj, combined)
	return [][]byte{reencodeSSE(obj, prefix, suffix)}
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
	if choices, ok := obj["choices"].([]any); ok && len(choices) > 0 {
		if ch, ok := choices[0].(map[string]any); ok {
			if fr, ok := ch["finish_reason"].(string); ok && fr != "" {
				return true
			}
		}
	}
	return false
}

// extractDelta 识别四大协议流式事件的文本/工具参数 delta 字段，返回通道键、当前文本、是否嵌套 JSON 字符串与回写函数
func extractDelta(obj map[string]any) (key, text string, nestedJSON bool, setter func(map[string]any, string), ok bool) {
	// 1. Anthropic Messages SSE: content_block_delta
	if t, _ := obj["type"].(string); t == "content_block_delta" {
		delta, dok := obj["delta"].(map[string]any)
		if !dok {
			return "", "", false, nil, false
		}
		dt, _ := delta["type"].(string)
		idxKey := jsonNumKey(obj["index"])
		switch dt {
		case "text_delta":
			if s, sok := delta["text"].(string); sok {
				return "an:text:" + idxKey, s, false, func(m map[string]any, v string) {
					if d, ok := m["delta"].(map[string]any); ok {
						d["text"] = v
					}
				}, true
			}
		case "input_json_delta":
			if s, sok := delta["partial_json"].(string); sok {
				return "an:json:" + idxKey, s, true, func(m map[string]any, v string) {
					if d, ok := m["delta"].(map[string]any); ok {
						d["partial_json"] = v
					}
				}, true
			}
		}
		return "", "", false, nil, false
	}

	// 2. OpenAI Responses SSE: response.output_text.delta / response.function_call_arguments.delta
	if t, _ := obj["type"].(string); t == "response.output_text.delta" || t == "response.function_call_arguments.delta" {
		if s, sok := obj["delta"].(string); sok {
			chKey := "resp:" + t + ":" + jsonNumKey(obj["output_index"]) + ":" + jsonNumKey(obj["content_index"])
			return chKey, s, t == "response.function_call_arguments.delta", func(m map[string]any, v string) {
				m["delta"] = v
			}, true
		}
		return "", "", false, nil, false
	}

	// 3. OpenAI Chat Completions SSE: choices[0].delta.content / tool_calls[0].function.arguments
	if choices, cok := obj["choices"].([]any); cok && len(choices) > 0 {
		ch, ok0 := choices[0].(map[string]any)
		if !ok0 {
			return "", "", false, nil, false
		}
		delta, dok := ch["delta"].(map[string]any)
		if !dok {
			return "", "", false, nil, false
		}
		if s, sok := delta["content"].(string); sok {
			return "oi:content", s, false, func(m map[string]any, v string) {
				if cs, ok := m["choices"].([]any); ok && len(cs) > 0 {
					if c0, ok := cs[0].(map[string]any); ok {
						if d, ok := c0["delta"].(map[string]any); ok {
							d["content"] = v
						}
					}
				}
			}, true
		}
		if tcs, tok := delta["tool_calls"].([]any); tok && len(tcs) == 1 {
			if tc, ok1 := tcs[0].(map[string]any); ok1 {
				if fn, fok := tc["function"].(map[string]any); fok {
					if args, aok := fn["arguments"].(string); aok {
						idxKey := jsonNumKey(tc["index"])
						return "oi:tc:" + idxKey, args, true, func(m map[string]any, v string) {
							if cs, ok := m["choices"].([]any); ok && len(cs) > 0 {
								if c0, ok := cs[0].(map[string]any); ok {
									if d, ok := c0["delta"].(map[string]any); ok {
										if list, ok := d["tool_calls"].([]any); ok && len(list) > 0 {
											if t0, ok := list[0].(map[string]any); ok {
												if f0, ok := t0["function"].(map[string]any); ok {
													f0["arguments"] = v
												}
											}
										}
									}
								}
							}
						}, true
					}
				}
			}
		}
		return "", "", false, nil, false
	}

	// 4. Gemini SSE: candidates[0].content.parts[0].text
	if cands, gok := obj["candidates"].([]any); gok && len(cands) > 0 {
		if c0, ok0 := cands[0].(map[string]any); ok0 {
			if content, ok1 := c0["content"].(map[string]any); ok1 {
				if parts, ok2 := content["parts"].([]any); ok2 && len(parts) == 1 {
					if p0, ok3 := parts[0].(map[string]any); ok3 {
						if s, sok := p0["text"].(string); sok {
							return "gem:text", s, false, func(m map[string]any, v string) {
								if cs, ok := m["candidates"].([]any); ok && len(cs) > 0 {
									if cand, ok := cs[0].(map[string]any); ok {
										if ct, ok := cand["content"].(map[string]any); ok {
											if ps, ok := ct["parts"].([]any); ok && len(ps) > 0 {
												if part, ok := ps[0].(map[string]any); ok {
													part["text"] = v
												}
											}
										}
									}
								}
							}, true
						}
					}
				}
			}
		}
	}

	return "", "", false, nil, false
}

func jsonNumKey(v any) string {
	b, _ := json.Marshal(v)
	return string(b)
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
