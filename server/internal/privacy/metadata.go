package privacy

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"strings"
)

// MetadataChanges 只记录字段路径，不保存原始标识或别名。
type MetadataChanges struct {
	MetadataStripped      []string `json:"metadataStripped,omitempty"`
	MetadataPseudonymized []string `json:"metadataPseudonymized,omitempty"`
}

func (c MetadataChanges) MetadataCount() int {
	return len(c.MetadataStripped) + len(c.MetadataPseudonymized)
}

// 生成的别名与普通文本区分，避免被 L3 的自定义规则再次替换或拦截。
type metadataAlias string

func (e *Engine) metadataAlias(userID int64, field, value string) metadataAlias {
	mac := hmac.New(sha256.New, []byte(e.secret))
	fmt.Fprintf(mac, "keyway:metadata:v1:%d:%s:%s", userID, field, value)
	return metadataAlias(hex.EncodeToString(mac.Sum(nil)[:16]))
}

// 只处理根对象和直属 metadata，不递归改写工具参数或消息内容。
func (e *Engine) cleanMetadata(userID int64, root map[string]any, preserveCacheKey bool) MetadataChanges {
	var changes MetadataChanges
	clean := func(fields map[string]any, prefix string) {
		drop := func(key string) {
			delete(fields, key)
			changes.MetadataStripped = append(changes.MetadataStripped, prefix+key)
		}
		for _, key := range []string{"hostname", "username", "machine_id", "installation_id"} {
			if _, ok := fields[key]; ok {
				drop(key)
			}
		}
		for _, key := range []string{"user", "user_id", "account_id", "safety_identifier", "session_id", "client_id", "device_id", "prompt_cache_key"} {
			value, ok := fields[key]
			if !ok {
				continue
			}
			s, ok := value.(string)
			if !ok || strings.TrimSpace(s) == "" {
				drop(key)
				continue
			}
			if key == "prompt_cache_key" && preserveCacheKey && prefix == "" {
				continue
			}
			fields[key] = e.metadataAlias(userID, key, s)
			changes.MetadataPseudonymized = append(changes.MetadataPseudonymized, prefix+key)
		}
	}
	clean(root, "")
	if meta, ok := root["metadata"].(map[string]any); ok && len(meta) > 0 {
		clean(meta, "metadata.")
		if len(meta) == 0 {
			delete(root, "metadata")
		}
	}
	return changes
}
