package privacy

import (
	"bytes"
	"encoding/base64"
	"encoding/binary"
	"regexp"
	"strings"
)

// topLevelMetadataKeys 顶层用户/会话/设备指纹字段（OpenAI / Responses / Anthropic）
var topLevelMetadataKeys = []string{
	"user",
	"safety_identifier",
	"prompt_cache_key",
	"client_id",
	"session_id",
	"device_id",
}

// metadataSubKeys Anthropic/通用 metadata 对象内的用户/账号/会话标识键
var metadataSubKeys = []string{
	"user_id",
	"account_id",
	"session_id",
	"device_id",
	"client_id",
	"machine_id",
	"installation_id",
	"hostname",
	"username",
}

// systemEnvLinePatterns Claude Code / Codex / Cursor 等客户端注入的系统环境指纹行。
// 注意区分：
//   - workingDirLineRe：工作目录行（当同时开启 L3 Paths 脱敏时保留结构、交由 L3 把 /home/xxx 换为可逆占位符，
//     避免 Agent 丢失当前目录上下文；仅开 L2 未开 L3 Paths 时直接脱敏该路径值）
//   - systemEnvDropLineRe：纯 OS/主机/Shell/用户名指纹行（直接清洗移除）
var (
	workingDirLineRe    = regexp.MustCompile(`(?i)^(\s*[-*•]?\s*(?:primary\s+|current\s+)?(?:working\s+directory|workspace\s+(?:root|dir|path)|cwd)\s*[:=]\s*)(.+)$`)
	systemEnvDropLineRe = regexp.MustCompile(`(?i)^\s*[-*•]?\s*(?:platform|os\s+version|operating\s+system|host(?:name)?|machine(?:\s+name)?|username|current\s+user|shell|default\s+shell|home\s+directory|local\s+ip|architecture|cpu\s+arch)\s*[:=]\s*.+$`)
)

// applyEnhancedBody 执行 L2 增强保护（就地修改 JSON 对象）：
//   1. 清理 metadata.user_id、user、safety_identifier 等非必要客户端标识；
//   2. 清洗 system / instructions / systemInstruction / system role message 中的环境信息；
//   3. 剥离 base64 JPEG/PNG 图片附件中的 EXIF/XMP/IPTC/tEXt/iTXt/zTXt 元数据块（像素零损）
func applyEnhancedBody(root map[string]any, enh EnhancedPolicy, preserveWorkdirForL3 bool) (metaStripped []string, sysEnvStripped int, imgMetaStripped int) {
	if !enh.Enabled {
		return nil, 0, 0
	}
	if enh.StripMetadata {
		metaStripped = stripBodyMetadata(root)
	}
	if enh.StripSystemEnv {
		sysEnvStripped = stripSystemEnvironment(root, preserveWorkdirForL3)
	}
	if enh.StripImageMeta {
		imgMetaStripped = stripImagesMetadata(root)
	}
	return metaStripped, sysEnvStripped, imgMetaStripped
}

func stripBodyMetadata(root map[string]any) []string {
	var removed []string
	for _, k := range topLevelMetadataKeys {
		if _, ok := root[k]; ok {
			delete(root, k)
			removed = append(removed, k)
		}
	}
	if meta, ok := root["metadata"].(map[string]any); ok {
		for _, k := range metadataSubKeys {
			if _, exists := meta[k]; exists {
				delete(meta, k)
				removed = append(removed, "metadata."+k)
			}
		}
		if len(meta) == 0 {
			delete(root, "metadata")
		}
	}
	return removed
}

func stripSystemEnvironment(root map[string]any, preserveWorkdirForL3 bool) int {
	count := 0
	// 1. OpenAI Responses / Codex 的顶层 instructions
	if s, ok := root["instructions"].(string); ok {
		cleaned, n := cleanSystemEnvText(s, preserveWorkdirForL3)
		if n > 0 {
			root["instructions"] = cleaned
			count += n
		}
	}
	// 2. Anthropic 的顶层 system（string 或 content block 数组）
	switch sys := root["system"].(type) {
	case string:
		cleaned, n := cleanSystemEnvText(sys, preserveWorkdirForL3)
		if n > 0 {
			root["system"] = cleaned
			count += n
		}
	case []any:
		count += cleanTextBlocks(sys, preserveWorkdirForL3)
	}
	// 3. Gemini 的 systemInstruction / system_instruction
	for _, key := range []string{"systemInstruction", "system_instruction"} {
		if si, ok := root[key].(map[string]any); ok {
			if parts, ok := si["parts"].([]any); ok {
				count += cleanTextBlocks(parts, preserveWorkdirForL3)
			}
		}
	}
	// 4. OpenAI Chat / Responses 的 system/developer 角色消息
	for _, listKey := range []string{"messages", "input"} {
		arr, ok := root[listKey].([]any)
		if !ok {
			continue
		}
		for _, item := range arr {
			msg, ok := item.(map[string]any)
			if !ok {
				continue
			}
			role, _ := msg["role"].(string)
			if role != "system" && role != "developer" {
				continue
			}
			switch content := msg["content"].(type) {
			case string:
				cleaned, n := cleanSystemEnvText(content, preserveWorkdirForL3)
				if n > 0 {
					msg["content"] = cleaned
					count += n
				}
			case []any:
				count += cleanTextBlocks(content, preserveWorkdirForL3)
			}
		}
	}
	return count
}

func cleanTextBlocks(blocks []any, preserveWorkdirForL3 bool) int {
	count := 0
	for _, item := range blocks {
		m, ok := item.(map[string]any)
		if !ok {
			continue
		}
		if t, ok := m["text"].(string); ok {
			cleaned, n := cleanSystemEnvText(t, preserveWorkdirForL3)
			if n > 0 {
				m["text"] = cleaned
				count += n
			}
		}
	}
	return count
}

func cleanSystemEnvText(text string, preserveWorkdirForL3 bool) (string, int) {
	if text == "" {
		return text, 0
	}
	lines := strings.Split(text, "\n")
	out := make([]string, 0, len(lines))
	stripped := 0
	for _, line := range lines {
		trimmed := strings.TrimRight(line, "\r")
		if m := workingDirLineRe.FindStringSubmatch(trimmed); m != nil {
			if preserveWorkdirForL3 {
				// 保留工作目录声明行，让 L3 Paths 规则把敏感路径替换为可逆占位符，
				// 确保 Coding Agent 依然理解目录结构且回复中路径可自动还原
				out = append(out, line)
			} else {
				stripped++
				out = append(out, m[1]+"[redacted]")
			}
			continue
		}
		if systemEnvDropLineRe.MatchString(trimmed) {
			stripped++
			continue
		}
		out = append(out, line)
	}
	if stripped == 0 {
		return text, 0
	}
	return strings.Join(out, "\n"), stripped
}

// ---------- 图片 EXIF / PNG 文本元数据无损剥离 ----------

func stripImagesMetadata(v any) int {
	count := 0
	switch x := v.(type) {
	case map[string]any:
		// Anthropic: {"type":"image","source":{"type":"base64","media_type":"image/jpeg","data":"..."}}
		if src, ok := x["source"].(map[string]any); ok {
			mt, _ := src["media_type"].(string)
			data, _ := src["data"].(string)
			if data != "" && isSupportedImageMime(mt) {
				if cleaned, changed := stripBase64ImageMeta(mt, data); changed {
					src["data"] = cleaned
					count++
				}
			}
		}
		// Gemini: {"inlineData":{"mimeType":"image/jpeg","data":"..."}}
		for _, k := range []string{"inlineData", "inline_data"} {
			if inl, ok := x[k].(map[string]any); ok {
				mt, _ := inl["mimeType"].(string)
				if mt == "" {
					mt, _ = inl["mime_type"].(string)
				}
				data, _ := inl["data"].(string)
				if data != "" && isSupportedImageMime(mt) {
					if cleaned, changed := stripBase64ImageMeta(mt, data); changed {
						inl["data"] = cleaned
						count++
					}
				}
			}
		}
		// OpenAI Chat / Responses: data:image/jpeg;base64,...
		for k, val := range x {
			if k == "url" || k == "image_url" {
				if s, ok := val.(string); ok && strings.HasPrefix(s, "data:image/") {
					if cleaned, changed := stripDataURLImageMeta(s); changed {
						x[k] = cleaned
						count++
						continue
					}
				}
			}
			count += stripImagesMetadata(val)
		}
	case []any:
		for _, item := range x {
			count += stripImagesMetadata(item)
		}
	}
	return count
}

func isSupportedImageMime(mt string) bool {
	mt = strings.ToLower(strings.TrimSpace(mt))
	return mt == "image/jpeg" || mt == "image/jpg" || mt == "image/png"
}

func stripDataURLImageMeta(dataURL string) (string, bool) {
	comma := strings.IndexByte(dataURL, ',')
	if comma <= 0 {
		return dataURL, false
	}
	prefix := dataURL[:comma]
	lower := strings.ToLower(prefix)
	if !strings.Contains(lower, ";base64") {
		return dataURL, false
	}
	mime := strings.TrimPrefix(lower, "data:")
	if semi := strings.IndexByte(mime, ';'); semi > 0 {
		mime = mime[:semi]
	}
	if !isSupportedImageMime(mime) {
		return dataURL, false
	}
	cleaned, changed := stripBase64ImageMeta(mime, dataURL[comma+1:])
	if !changed {
		return dataURL, false
	}
	return prefix + "," + cleaned, true
}

func stripBase64ImageMeta(mime, b64 string) (string, bool) {
	raw, err := base64.StdEncoding.DecodeString(strings.TrimSpace(b64))
	if err != nil || len(raw) < 16 {
		return b64, false
	}
	var cleaned []byte
	var changed bool
	switch strings.ToLower(mime) {
	case "image/jpeg", "image/jpg":
		cleaned, changed = stripJPEGMetadata(raw)
	case "image/png":
		cleaned, changed = stripPNGMetadata(raw)
	default:
		return b64, false
	}
	if !changed {
		return b64, false
	}
	return base64.StdEncoding.EncodeToString(cleaned), true
}

// stripJPEGMetadata 剔除 JPEG 中的 EXIF/XMP (APP1)、IPTC/Photoshop (APP13)、APP12/APP14、COM 注释段，
// 完整保留 JFIF (APP0)、ICC_PROFILE (APP2)、量化/哈夫曼表与图像扫描数据，像素零损
func stripJPEGMetadata(raw []byte) ([]byte, bool) {
	if len(raw) < 4 || raw[0] != 0xFF || raw[1] != 0xD8 {
		return raw, false
	}
	var out bytes.Buffer
	out.Write([]byte{0xFF, 0xD8})
	changed := false
	i := 2
	for i < len(raw) {
		if raw[i] != 0xFF {
			return raw, false
		}
		for i < len(raw) && raw[i] == 0xFF {
			i++
		}
		if i >= len(raw) {
			break
		}
		marker := raw[i]
		i++
		// SOS (0xDA) 之后直到文件结束为压缩扫描数据 + EOI，原样保留
		if marker == 0xDA {
			out.Write([]byte{0xFF, marker})
			out.Write(raw[i:])
			return out.Bytes(), changed
		}
		// EOI (0xD9) 或无长度 RSTn / TEM
		if marker == 0xD9 {
			out.Write([]byte{0xFF, marker})
			return out.Bytes(), changed
		}
		if (marker >= 0xD0 && marker <= 0xD7) || marker == 0x01 {
			out.Write([]byte{0xFF, marker})
			continue
		}
		if i+2 > len(raw) {
			return raw, false
		}
		segLen := int(binary.BigEndian.Uint16(raw[i : i+2]))
		if segLen < 2 || i+segLen > len(raw) {
			return raw, false
		}
		segData := raw[i : i+segLen]
		i += segLen

		// 剔除 EXIF/XMP (APP1=E1)、APP3~APP15 (E3~EF)、COM (FE)；
		// APP2 (E2) 仅保留 ICC_PROFILE 色彩配置
		drop := false
		switch {
		case marker == 0xE1 || marker == 0xFE || (marker >= 0xE3 && marker <= 0xEF):
			drop = true
		case marker == 0xE2:
			if len(segData) < 14 || !bytes.HasPrefix(segData[2:], []byte("ICC_PROFILE\x00")) {
				drop = true
			}
		}
		if drop {
			changed = true
			continue
		}
		out.Write([]byte{0xFF, marker})
		out.Write(segData)
	}
	return out.Bytes(), changed
}

var pngSig = []byte{0x89, 'P', 'N', 'G', 0x0D, 0x0A, 0x1A, 0x0A}

// pngStripChunks PNG 中包含潜在隐私信息的元数据块（文本注释、EXIF、修改时间等）
var pngStripChunks = map[string]bool{
	"tEXt": true,
	"zTXt": true,
	"iTXt": true,
	"eXIf": true,
	"tIME": true,
}

// stripPNGMetadata 剔除 PNG 中的 tEXt/zTXt/iTXt/eXIf/tIME 块，保留 IHDR/PLTE/IDAT/IEND 等全部图像块
func stripPNGMetadata(raw []byte) ([]byte, bool) {
	if len(raw) < 8 || !bytes.Equal(raw[:8], pngSig) {
		return raw, false
	}
	var out bytes.Buffer
	out.Write(pngSig)
	changed := false
	i := 8
	for i+12 <= len(raw) {
		length := int(binary.BigEndian.Uint32(raw[i : i+4]))
		if length < 0 || i+12+length > len(raw) {
			return raw, false
		}
		chunkType := string(raw[i+4 : i+8])
		chunkEnd := i + 12 + length
		if pngStripChunks[chunkType] {
			changed = true
		} else {
			out.Write(raw[i:chunkEnd])
		}
		i = chunkEnd
		if chunkType == "IEND" {
			break
		}
	}
	if !changed {
		return raw, false
	}
	return out.Bytes(), true
}
