package api

import (
	"os"
	"strings"
	"testing"
)

// TestNoHandwrittenTenantFilter 防回退守卫（C1）：用户私有资源（keys /
// channels / tokens / model_bindings 等）的租户过滤已收敛进 store.Tenant，
// api 层源码不得再出现手写 user_id 过滤；usage_logs 的聚合统计由 usage
// 深模块统一隔离，管理端全局 SQL 不受此限
func TestNoHandwrittenTenantFilter(t *testing.T) {
	entries, err := os.ReadDir(".")
	if err != nil {
		t.Fatalf("读取 api 源码目录失败: %v", err)
	}
	banned := []string{"user_id = ?", "user_id=?", "user_id IN ?"}
	for _, e := range entries {
		name := e.Name()
		if !strings.HasSuffix(name, ".go") || strings.HasSuffix(name, "_test.go") {
			continue
		}
		b, err := os.ReadFile(name)
		if err != nil {
			t.Fatalf("读取 %s 失败: %v", name, err)
		}
		src := string(b)
		for _, pat := range banned {
			if strings.Contains(src, pat) {
				t.Errorf("%s 手写租户过滤 %q（用户资源读写应走 store.Tenant / usage 深模块）", name, pat)
			}
		}
	}
}
