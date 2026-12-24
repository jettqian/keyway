package privacy

import (
	"errors"
	"fmt"
	"net/http"
	"strings"
)

// baseWhitelistHeaders L1 基础保护请求头白名单（仅放行协议必需头，彻底杜绝真实 IP、
// Cloudflare 访客头、客户端自定义设备标识头如 X-Device-ID / X-Stainless-* / X-Claude-* 透传）
var baseWhitelistHeaders = map[string]bool{
	"content-type":      true,
	"accept":            true,
	"openai-beta":       true,
	"anthropic-version": true,
	"anthropic-beta":    true,
}

// IsHardForbiddenHeader 请求头硬红线的唯一权威定义：无论白名单还是黑名单模式、
// 哪怕用户配了 extraAllowedHeaders 也绝不放行。relay 侧默认清洗（copyForwardHeaders）
// 与本包 L1 白名单共同消费同一份名单，杜绝双份维护漂移。
func IsHardForbiddenHeader(lower string) bool {
	switch lower {
	case "authorization", "x-api-key", "x-goog-api-key", "host", "content-length", "accept-encoding":
		return true
	case "connection", "keep-alive", "proxy-authenticate", "proxy-authorization",
		"te", "trailers", "transfer-encoding", "upgrade":
		return true
	case "x-forwarded-for", "x-real-ip", "forwarded", "via",
		"cf-connecting-ip", "true-client-ip", "cf-ipcountry", "cf-ray", "cf-visitor",
		"x-client-ip", "x-original-forwarded-for", "fastly-client-ip",
		"x-forwarded-host", "x-forwarded-proto", "x-forwarded-port", "x-forwarded-prefix":
		return true
	case "cookie", "origin", "referer", "x-keyway-csrf":
		return true
	}
	if strings.HasPrefix(lower, "x-forwarded-") ||
		strings.HasPrefix(lower, "cf-") ||
		strings.HasPrefix(lower, "sec-fetch-") ||
		strings.HasPrefix(lower, "sec-ch-") {
		return true
	}
	return false
}

// isDeviceFingerprintHeader 黑名单模式下额外拦截的客户端设备/SDK 指纹头
func isDeviceFingerprintHeader(lower string) bool {
	switch lower {
	case "x-device-id", "x-client-id", "x-machine-id", "x-install-id", "x-installation-id",
		"x-session-id", "x-request-id", "x-trace-id", "x-correlation-id", "x-instance-id",
		"x-claude-client", "x-codex-client", "x-app-version", "x-client-version",
		"x-os", "x-platform", "x-arch", "x-hostname", "x-username":
		return true
	}
	return strings.HasPrefix(lower, "x-stainless-") ||
		strings.HasPrefix(lower, "x-device-") ||
		strings.HasPrefix(lower, "x-machine-") ||
		strings.HasPrefix(lower, "x-client-") ||
		strings.HasPrefix(lower, "x-claude-") ||
		strings.HasPrefix(lower, "x-codex-")
}

// FilterHeaders 执行 L1 基础保护：把允许透传的请求头写入 dst，返回被剥离的头数量。
//   - 当 Basic.Enabled && Basic.HeaderWhitelist：仅放行 baseWhitelistHeaders ∪ extraHeaders；
//   - 当 Basic.StripUserAgent：不透传客户端原 User-Agent，并显式写入空值阻止 Go net/http 附带默认 "Go-http-client/1.1" 或可设中性头；
//   - 任何模式下均强制拦截 IsHardForbiddenHeader 与 Connection 动态 hop-by-hop 头；
//   - 策略加载/编译失败时按 Fail-Closed 原则返回 error（上层应返回 503，绝不放行未过滤头）；
//     默认 v2 关闭态（含未配置策略的用户）正常编译，不会触发该错误，保持 100% 透传。
func (e *Engine) FilterHeaders(userID int64, dst, src http.Header) (stripped int, err error) {
	cp, err := e.getCompiled(userID)
	if err != nil {
		return 0, fmt.Errorf("隐私保护引擎异常: %w", err)
	}
	if cp == nil {
		return 0, errors.New("隐私保护引擎异常: 策略缺失")
	}
	return filterHeadersWithCompiled(cp, dst, src), nil
}

func filterHeadersWithCompiled(cp *compiledPolicy, dst, src http.Header) (stripped int) {
	connDrop := collectConnectionHeaders(src)
	basic := cp.policy.Basic
	whitelistMode := basic.Enabled && basic.HeaderWhitelist
	stripUA := basic.Enabled && basic.StripUserAgent

	for name, values := range src {
		lower := strings.ToLower(name)
		if IsHardForbiddenHeader(lower) || (connDrop != nil && connDrop[lower]) {
			stripped++
			continue
		}
		if lower == "user-agent" {
			if stripUA {
				stripped++
				continue
			}
			for _, v := range values {
				dst.Add(name, v)
			}
			continue
		}
		if whitelistMode {
			if !baseWhitelistHeaders[lower] && !cp.extraHeaders[lower] {
				stripped++
				continue
			}
		} else if basic.Enabled && isDeviceFingerprintHeader(lower) {
			stripped++
			continue
		}
		for _, v := range values {
			dst.Add(name, v)
		}
	}
	if stripUA {
		// 覆盖为空字符串可阻止 Go http.Transport 自动补写 Go-http-client/1.1，
		// 同时绝不暴露客户端原始 User-Agent（如 claude-cli/x.y.z、codex/x.y.z）
		dst.Set("User-Agent", "")
	}
	return stripped
}

func collectConnectionHeaders(src http.Header) map[string]bool {
	conns := src.Values("Connection")
	if len(conns) == 0 {
		return nil
	}
	drop := map[string]bool{}
	for _, v := range conns {
		for _, field := range strings.Split(v, ",") {
			if f := strings.ToLower(strings.TrimSpace(field)); f != "" {
				drop[f] = true
			}
		}
	}
	return drop
}
