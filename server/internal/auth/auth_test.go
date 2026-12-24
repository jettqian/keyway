package auth

import (
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"keyway/internal/store"
)

// newTestService 内存库 + 飞书 OAuth 模拟服务（FeishuConfig.BaseURL 可覆盖）；
// secret 须为 32 字节（crypto.Encrypt 密钥格式要求）
func newTestService(t *testing.T) (*Service, *store.Store) {
	t.Helper()
	st, err := store.Open(store.Options{DataDir: ":memory:"})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	return New(st, "0123456789abcdef0123456789abcdef"), st
}

// mockFeishu 启动模拟飞书 OAuth 服务：授权码换令牌 + 用户信息，固定返回 openID/name
func mockFeishu(t *testing.T) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/open-apis/authen/v2/oauth/token":
			_ = json.NewEncoder(w).Encode(map[string]any{"code": 0, "access_token": "at-1"})
		case "/open-apis/authen/v1/user_info":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"code": 0,
				"data": map[string]any{"open_id": "ou-test", "name": "张三"},
			})
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(srv.Close)
	return srv
}

// enableFeishu 配置并启用飞书登录（指向模拟服务）
func enableFeishu(t *testing.T, s *Service, srv *httptest.Server) {
	t.Helper()
	set := func(k, v string) {
		if err := s.store.SetSetting(k, v); err != nil {
			t.Fatal(err)
		}
	}
	set("feishu_enabled", "1")
	set("feishu_app_id", "cli-test")
	set("feishu_base_url", srv.URL)
	if err := s.SaveFeishuSecret("secret"); err != nil {
		t.Fatal(err)
	}
}

// TestRegisterMode策略:开放/邀请码/关闭三种模式下常规注册的行为（FR-A2）；
// 空值与非法值均回退开放注册（单一权威实现的兜底语义）
func TestRegisterMode策略(t *testing.T) {
	svc, st := newTestService(t)
	if mode := svc.RegisterMode(); mode != RegisterModeOpen {
		t.Fatalf("缺省策略应为 open，实际 %q", mode)
	}
	// 常规注册：开放模式直接成功，且首个用户自动成为管理员
	u, _, err := svc.Register("alice", "password123", "")
	if err != nil {
		t.Fatal(err)
	}
	if u.Role != 100 {
		t.Fatalf("首个用户应为管理员，实际 role=%d", u.Role)
	}
	// 第二个用户为普通用户
	u2, _, err := svc.Register("bob", "password123", "")
	if err != nil {
		t.Fatal(err)
	}
	if u2.Role != 1 {
		t.Fatalf("后续用户应为普通用户，实际 role=%d", u2.Role)
	}

	// 邀请码模式：无码拒绝；有效码成功且码被消费；已用码拒绝
	if err := st.SetSetting("register_mode", RegisterModeInvite); err != nil {
		t.Fatal(err)
	}
	if mode := svc.RegisterMode(); mode != RegisterModeInvite {
		t.Fatalf("策略应为 invite，实际 %q", mode)
	}
	if _, _, err := svc.Register("carol", "password123", ""); !errors.Is(err, ErrInvalidInvite) {
		t.Fatalf("邀请码模式无码注册应拒绝，实际 err=%v", err)
	}
	if err := st.DB().Create(&store.InviteCode{Code: "INV-1", CreatedBy: &u.ID}).Error; err != nil {
		t.Fatal(err)
	}
	if _, _, err := svc.Register("carol", "password123", "INV-1"); err != nil {
		t.Fatal(err)
	}
	if _, _, err := svc.Register("dave", "password123", "INV-1"); !errors.Is(err, ErrInvalidInvite) {
		t.Fatalf("已用邀请码应拒绝，实际 err=%v", err)
	}

	// 关闭模式：一律拒绝
	if err := st.SetSetting("register_mode", RegisterModeClosed); err != nil {
		t.Fatal(err)
	}
	if _, _, err := svc.Register("erin", "password123", ""); !errors.Is(err, ErrRegisterClosed) {
		t.Fatalf("关闭模式应拒绝注册，实际 err=%v", err)
	}

	// 非法值兜底回退开放（历史脏数据不产生双轨解释）
	if err := st.SetSetting("register_mode", "OPEN"); err != nil {
		t.Fatal(err)
	}
	if mode := svc.RegisterMode(); mode != RegisterModeOpen {
		t.Fatalf("非法值应回退 open，实际 %q", mode)
	}
}

// TestFeishuCallback自动建号策略（FR-A5）：未绑定用户仅在开放注册时自动建号；
// 邀请码/关闭模式下仅已绑定用户可登录，新用户拒绝；已绑定用户任意模式可登录
func TestFeishuCallback自动建号策略(t *testing.T) {
	svc, st := newTestService(t)
	srv := mockFeishu(t)
	enableFeishu(t, svc, srv)

	// 开放模式：未绑定 → 自动建号（用户名取飞书昵称）
	u, _, err := svc.FeishuCallback("code-1", "http://localhost")
	if err != nil {
		t.Fatal(err)
	}
	if u.Username != "张三" || u.FeishuUserID == nil || *u.FeishuUserID != "ou-test" {
		t.Fatalf("自动建号应绑定 open_id 且用户名取昵称，实际 %+v", u)
	}
	// 现有设计：首个管理员引导仅在密码注册路径（Register），飞书建号恒为普通用户
	if u.Role != 1 {
		t.Fatalf("飞书自动建号应为普通用户，实际 role=%d", u.Role)
	}

	// 邀请码模式：已绑定 → 一键登录成功
	if err := st.SetSetting("register_mode", RegisterModeInvite); err != nil {
		t.Fatal(err)
	}
	u2, _, err := svc.FeishuCallback("code-2", "http://localhost")
	if err != nil {
		t.Fatalf("邀请码模式下已绑定用户应可登录，实际 err=%v", err)
	}
	if u2.ID != u.ID {
		t.Fatalf("已绑定用户应登录原账号，期望 id=%d 实际 %d", u.ID, u2.ID)
	}

	// 邀请码模式：未绑定 → 拒绝（PRD FR-A5）
	var bound int64
	if err := st.DB().Model(&store.User{}).Count(&bound).Error; err != nil {
		t.Fatal(err)
	}
	if err := st.DB().Where("feishu_user_id = ?", "ou-test").Delete(&store.User{}).Error; err != nil {
		t.Fatal(err)
	}
	_, _, err = svc.FeishuCallback("code-3", "http://localhost")
	if err == nil || !strings.Contains(err.Error(), "不允许新用户") {
		t.Fatalf("邀请码模式未绑定用户应拒绝，实际 err=%v", err)
	}

	// 关闭模式：已绑定仍可登录；未绑定拒绝
	if err := st.SetSetting("register_mode", RegisterModeClosed); err != nil {
		t.Fatal(err)
	}
	if _, _, err := svc.Register("feishu-return", "password123", ""); !errors.Is(err, ErrRegisterClosed) {
		t.Fatalf("关闭模式常规注册应拒绝，实际 err=%v", err)
	}
	// 重新绑定一个用户验证关闭模式下已绑定可登录
	if err := st.DB().Create(&store.User{Username: "绑定用户", FeishuUserID: strpOf("ou-test"), Role: 1, Status: 1, CreatedAt: time.Now().Unix()}).Error; err != nil {
		t.Fatal(err)
	}
	u3, _, err := svc.FeishuCallback("code-4", "http://localhost")
	if err != nil || u3.Username != "绑定用户" {
		t.Fatalf("关闭模式下已绑定用户应可登录，实际 u=%+v err=%v", u3, err)
	}

	// 关闭模式：未绑定 → 拒绝
	if err := st.DB().Where("feishu_user_id = ?", "ou-test").Delete(&store.User{}).Error; err != nil {
		t.Fatal(err)
	}
	if _, _, err := svc.FeishuCallback("code-5", "http://localhost"); err == nil || !strings.Contains(err.Error(), "不允许新用户") {
		t.Fatalf("关闭模式未绑定用户应拒绝，实际 err=%v", err)
	}
}

// TestFeishuCallback未启用:飞书登录未启用/未配置时拒绝
func TestFeishuCallback未启用(t *testing.T) {
	svc, _ := newTestService(t)
	if _, _, err := svc.FeishuCallback("code", "http://localhost"); err == nil {
		t.Fatal("未启用飞书登录应拒绝")
	}
}

func strpOf(v string) *string { s := v; return &s }
