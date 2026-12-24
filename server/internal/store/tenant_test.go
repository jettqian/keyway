package store

import (
	"context"
	"errors"
	"fmt"
	"testing"

	"gorm.io/gorm"
)

// seedTenantFixtures 两用户（A=1 / B=2）基础数据：各持 API 密钥与 OAuth 密钥、
// 一个启用渠道与一个停用渠道、一个有效令牌与一个已吊销令牌，以及各自渠道的
// 熔断行；返回 (aKeyID, aChanID, aTokenID)（B 的资源同 id 段 +1000 便于追溯）
func seedTenantFixtures(t *testing.T, st *Store) (int64, int64, int64) {
	t.Helper()
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatalf("造数失败: %v", err)
		}
	}
	for i, uid := range []int64{1, 2} {
		kAPI := Key{ID: int64(10 + i), UserID: uid, Name: "api", Kind: KeyKindAPI, ValueEnc: []byte("enc")}
		kOAuth := Key{ID: int64(20 + i), UserID: uid, Name: "oauth", Kind: KeyKindChatGPT, ValueEnc: []byte("enc")}
		chOn := Channel{ID: int64(30 + i), UserID: uid, Name: "启用-" + string(rune('A'+i)), Type: "openai",
			BaseURLsJSON: `["https://a.example.com"]`, KeyIDsJSON: `[]`, ModelsJSON: `["m1","m2"]`, Enabled: 1}
		chOff := Channel{ID: int64(40 + i), UserID: uid, Name: "停用-" + string(rune('A'+i)), Type: "openai",
			BaseURLsJSON: `["https://b.example.com"]`, KeyIDsJSON: `[]`, ModelsJSON: `["m1"]`, Enabled: 0}
		tk := Token{ID: int64(50 + i), UserID: uid, Name: "有效", KeyEnc: []byte("enc"),
			KeyPrefix: "sk-keyway-a", KeyHash: fmt.Sprintf("hash-%d", 50+i), ChannelIDsJSON: "[30]", Restricted: 1}
		tkRevoked := Token{ID: int64(60 + i), UserID: uid, Name: "已吊销", KeyEnc: []byte("enc"),
			KeyPrefix: "sk-keyway-b", KeyHash: fmt.Sprintf("hash-r-%d", 60+i), Revoked: 1}
		brk := BreakerState{ChannelID: chOn.ID, Model: "m1", FailCount: 3, CooldownUntil: 99}
		for _, m := range []any{&kAPI, &kOAuth, &chOn, &chOff, &tk, &tkRevoked, &brk} {
			must(st.db.Create(m).Error)
		}
	}
	return 10, 30, 50 // A 的密钥 / 渠道 / 令牌
}

// TestTenantCrossTenantIsolation 跨租户隔离核心契约：B 无法读取/更新/删除
// A 的 Key / Channel / Token，统一表现为 ErrNotFound 且不产生副作用
func TestTenantCrossTenantIsolation(t *testing.T) {
	st := openTestStore(t)
	aKey, aChan, aToken := seedTenantFixtures(t, st)
	b := st.ForUser(2)
	ctx := context.Background()

	for _, tc := range []struct {
		name string
		act  func() error
	}{
		{"读他人密钥", func() error { _, err := b.GetKey(aKey); return err }},
		{"改他人密钥", func() error { return b.UpdateKey(aKey, map[string]any{"note": "x"}) }},
		{"删他人密钥", func() error { return b.DeleteKey(aKey) }},
		{"读他人渠道", func() error { _, err := b.GetChannel(aChan); return err }},
		{"改他人渠道", func() error { return b.UpdateChannel(aChan, map[string]any{"name": "x"}) }},
		{"按名读他人渠道", func() error { _, err := b.GetChannelByName("启用-A"); return err }},
		{"读他人令牌", func() error { _, err := b.GetToken(aToken); return err }},
		{"改他人令牌", func() error { return b.UpdateToken(aToken, map[string]any{"name": "x"}) }},
		{"删他人令牌", func() error { return b.DeleteToken(aToken) }},
		{"删他人渠道", func() error {
			// DeleteChannel 契约：未命中（不存在/跨租户）返回 (false, nil)
			deleted, err := b.DeleteChannel(ctx, aChan)
			if err != nil {
				return err
			}
			if deleted {
				t.Error("跨租户删除渠道不应成功")
			}
			return ErrNotFound
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if err := tc.act(); !errors.Is(err, ErrNotFound) {
				t.Fatalf("期望 ErrNotFound，实际 %v", err)
			}
		})
	}
	// 副作用核验：A 的资源原样存在
	a := st.ForUser(1)
	if k, err := a.GetKey(aKey); err != nil || k.Note != "" {
		t.Fatalf("A 密钥被跨租户修改: %v %v", k, err)
	}
	if ch, err := a.GetChannel(aChan); err != nil || ch.Name != "启用-A" {
		t.Fatalf("A 渠道被跨租户修改: %v %v", ch, err)
	}
	if tk, err := a.GetToken(aToken); err != nil || tk.Name != "有效" {
		t.Fatalf("A 令牌被跨租户修改: %v %v", tk, err)
	}
}

// TestTenantListScopes 列表类查询的租户边界与筛选口径
func TestTenantListScopes(t *testing.T) {
	st := openTestStore(t)
	seedTenantFixtures(t, st)
	a, b := st.ForUser(1), st.ForUser(2)

	keys, err := a.ListKeys()
	if err != nil || len(keys) != 2 {
		t.Fatalf("A 密钥列表: %v %v", keys, err)
	}
	chans, err := a.ListChannels()
	if err != nil || len(chans) != 2 {
		t.Fatalf("A 渠道列表: %v %v", chans, err)
	}
	if len(chans) == 2 && (chans[0].Name != "启用-A" || chans[1].Name != "停用-A") {
		t.Fatalf("渠道应按优先级/序号稳定排序: %v", chans)
	}
	enabled, err := a.ListEnabledChannels()
	if err != nil || len(enabled) != 1 || enabled[0].Name != "启用-A" {
		t.Fatalf("A 启用渠道: %v %v", enabled, err)
	}
	tokens, err := a.ListTokens()
	if err != nil || len(tokens) != 2 {
		t.Fatalf("A 令牌列表: %v %v", tokens, err)
	}
	active, err := a.ListActiveTokens()
	if err != nil || len(active) != 1 || active[0].Name != "有效" {
		t.Fatalf("A 有效令牌: %v %v", active, err)
	}
	names, err := a.ChannelNames()
	if err != nil || names[30] != "启用-A" || len(names) != 2 {
		t.Fatalf("A 渠道名映射: %v %v", names, err)
	}
	// B 视角看不到 A 的任何资源
	if got, _ := b.ListKeys(); len(got) != 2 {
		t.Fatalf("B 密钥列表混入他人资源: %v", got)
	}
	if got, _ := b.ListBreakerStates(); len(got) != 1 || got[0].ChannelID != 31 {
		t.Fatalf("B 熔断可见性应仅限本人渠道: %v", got)
	}
}

// TestOwnKeyKinds 批量密钥归属校验：全量归属返回 id → kind；混入他租户 /
// 不存在 / 重复 id 精确拒绝
func TestOwnKeyKinds(t *testing.T) {
	st := openTestStore(t)
	seedTenantFixtures(t, st)
	a := st.ForUser(1)

	for _, tc := range []struct {
		name    string
		ids     []int64
		wantMap map[int64]string
		wantErr error
	}{
		{"全部归属", []int64{10, 20}, map[int64]string{10: KeyKindAPI, 20: KeyKindChatGPT}, nil},
		{"空集", nil, map[int64]string{}, nil},
		{"混入他租户密钥", []int64{10, 11}, nil, ErrNotOwned},
		{"包含不存在密钥", []int64{10, 999}, nil, ErrNotOwned},
		{"重复 id", []int64{10, 10}, nil, ErrNotOwned},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, err := a.OwnKeyKinds(tc.ids)
			if tc.wantErr != nil {
				if !errors.Is(err, tc.wantErr) {
					t.Fatalf("期望 %v，实际 %v", tc.wantErr, err)
				}
				return
			}
			if err != nil {
				t.Fatalf("意外错误: %v", err)
			}
			if len(got) != len(tc.wantMap) {
				t.Fatalf("映射 %v，期望 %v", got, tc.wantMap)
			}
			for id, kind := range tc.wantMap {
				if got[id] != kind {
					t.Fatalf("密钥 %d 类型 %q，期望 %q", id, got[id], kind)
				}
			}
		})
	}
}

// TestOwnChannelIDs 批量渠道归属校验
func TestOwnChannelIDs(t *testing.T) {
	st := openTestStore(t)
	seedTenantFixtures(t, st)
	a := st.ForUser(1)

	for _, tc := range []struct {
		name    string
		ids     []int64
		wantErr bool
	}{
		{"全部归属", []int64{30, 40}, false},
		{"空集", nil, false},
		{"混入他租户渠道", []int64{30, 31}, true},
		{"包含不存在渠道", []int64{30, 999}, true},
		{"重复 id", []int64{30, 30}, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			err := a.OwnChannelIDs(tc.ids)
			if tc.wantErr != errors.Is(err, ErrNotOwned) {
				t.Fatalf("期望 ErrNotOwned=%v，实际 %v", tc.wantErr, err)
			}
		})
	}
}

// TestForUserTx 事务内租户隔离同样生效（导入等事务流程）
func TestForUserTx(t *testing.T) {
	st := openTestStore(t)
	aKey, aChan, aToken := seedTenantFixtures(t, st)

	err := st.db.Transaction(func(tx *gorm.DB) error {
		b := ForUserTx(tx, 2)
		if _, err := b.GetKey(aKey); !errors.Is(err, ErrNotFound) {
			t.Errorf("事务内读他人密钥: %v", err)
		}
		if err := b.DeleteKey(aKey); !errors.Is(err, ErrNotFound) {
			t.Errorf("事务内删他人密钥: %v", err)
		}
		if _, err := b.GetChannel(aChan); !errors.Is(err, ErrNotFound) {
			t.Errorf("事务内读他人渠道: %v", err)
		}
		if _, err := b.GetToken(aToken); !errors.Is(err, ErrNotFound) {
			t.Errorf("事务内读他人令牌: %v", err)
		}
		// 事务内创建：归属强制覆写
		k := Key{Name: "tx-key", ValueEnc: []byte("enc"), UserID: 999}
		if err := b.CreateKey(&k); err != nil {
			return err
		}
		if k.UserID != 2 {
			t.Errorf("事务内创建应覆写归属为 2，实际 %d", k.UserID)
		}
		return nil
	})
	if err != nil {
		t.Fatalf("事务失败: %v", err)
	}
	// A 的资源未被事务内操作触碰
	if _, err := st.ForUser(1).GetKey(aKey); err != nil {
		t.Fatalf("A 密钥异常: %v", err)
	}
}

// TestTenantCreateStampsUser 创建类方法的归属以租户为准强制覆写
func TestTenantCreateStampsUser(t *testing.T) {
	st := openTestStore(t)
	a := st.ForUser(1)

	k := Key{UserID: 999, Name: "k", ValueEnc: []byte("enc")}
	if err := a.CreateKey(&k); err != nil {
		t.Fatalf("创建密钥: %v", err)
	}
	ch := Channel{UserID: 999, Name: "c", Type: "openai", BaseURLsJSON: `[]`, KeyIDsJSON: `[]`, ModelsJSON: `[]`}
	if err := a.CreateChannel(&ch); err != nil {
		t.Fatalf("创建渠道: %v", err)
	}
	tk := Token{UserID: 999, Name: "t", KeyEnc: []byte("enc"), KeyHash: "h"}
	if err := a.CreateToken(&tk); err != nil {
		t.Fatalf("创建令牌: %v", err)
	}
	for _, row := range []struct {
		what string
		got  int64
	}{
		{"密钥", k.UserID}, {"渠道", ch.UserID}, {"令牌", tk.UserID},
	} {
		if row.got != 1 {
			t.Errorf("%s 归属应被覆写为 1，实际 %d", row.what, row.got)
		}
	}
	// 经租户入口可读回（归属正确落库）
	if _, err := a.GetKey(k.ID); err != nil {
		t.Fatalf("读回密钥: %v", err)
	}
	if _, err := st.ForUser(2).GetKey(k.ID); !errors.Is(err, ErrNotFound) {
		t.Errorf("他租户不应读到新建密钥: %v", err)
	}
}

// TestClearDefaultChannels 清理默认渠道标记只影响本租户，保留 keepID
func TestClearDefaultChannels(t *testing.T) {
	st := openTestStore(t)
	seedTenantFixtures(t, st)
	// A: 渠道 40 设为默认；B: 渠道 41 设为默认
	mustSetDefault := func(id int64) {
		if err := st.db.Model(&Channel{}).Where("id = ?", id).Update("is_default", 1).Error; err != nil {
			t.Fatalf("设置默认渠道失败: %v", err)
		}
	}
	mustSetDefault(40)
	mustSetDefault(41)

	if err := st.ForUser(1).ClearDefaultChannels(30); err != nil {
		t.Fatalf("清理失败: %v", err)
	}
	isDefault := func(id int64) int {
		var ch Channel
		if err := st.db.Select("is_default").First(&ch, id).Error; err != nil {
			t.Fatalf("查询渠道 %d 失败: %v", id, err)
		}
		return ch.IsDefault
	}
	if isDefault(40) != 0 {
		t.Error("本租户其他默认标记应被清理")
	}
	if isDefault(41) != 1 {
		t.Error("他租户默认标记不应被清理")
	}
	if isDefault(30) != 0 {
		t.Error("keepID 本身未被保留为默认（种子未设默认，维持原值）")
	}
}

// TestSetModelBinding 模型绑定重写：选中渠道追加/迁移、未选中渠道移除、
// 跨租户渠道整体拒绝并回滚
func TestSetModelBinding(t *testing.T) {
	st := openTestStore(t)
	seedTenantFixtures(t, st)
	ctx := context.Background()
	// A 渠道 30: [m1, m2] + 映射 {m1: up1}；A 渠道 40: [m1]（种子自带）
	if err := st.db.Model(&Channel{}).Where("id = ?", 30).
		Update("model_mapping_json", `{"m1":"up1"}`).Error; err != nil {
		t.Fatalf("造数失败: %v", err)
	}

	a := st.ForUser(1)
	// 重命名 m1 → m3 并只保留在渠道 30
	if err := a.SetModelBinding(ctx, "m1", "m3", []int64{30}); err != nil {
		t.Fatalf("重命名失败: %v", err)
	}
	ch30, _ := a.GetChannel(30)
	ch40, _ := a.GetChannel(40)
	if ch30.ModelsJSON != `["m2","m3"]` {
		t.Fatalf("渠道 30 模型 %s，期望 [m2 m3]", ch30.ModelsJSON)
	}
	if ch30.ModelMappingJSON != `{"m3":"up1"}` {
		t.Fatalf("渠道 30 映射 %s，期望 m3 继承 up1", ch30.ModelMappingJSON)
	}
	if ch40.ModelsJSON != `[]` {
		t.Fatalf("渠道 40 应移除 m1，实际 %s", ch40.ModelsJSON)
	}

	// 混入他租户渠道：整体拒绝且不产生部分写入
	if err := a.SetModelBinding(ctx, "", "m9", []int64{30, 31}); !errors.Is(err, ErrNotOwned) {
		t.Fatalf("期望 ErrNotOwned，实际 %v", err)
	}
	if ch30, _ = a.GetChannel(30); ch30.ModelsJSON != `["m2","m3"]` {
		t.Fatalf("拒绝路径不应产生写入，实际 %s", ch30.ModelsJSON)
	}

	// 空渠道集合 + 空 previousName：无操作幂等
	if err := a.SetModelBinding(ctx, "", "m3", nil); err != nil {
		t.Fatalf("幂等调用失败: %v", err)
	}
}

// TestTenantGetChannelByName 按名查找的租户边界
func TestTenantGetChannelByName(t *testing.T) {
	st := openTestStore(t)
	seedTenantFixtures(t, st)
	a, b := st.ForUser(1), st.ForUser(2)

	ch, err := a.GetChannelByName("启用-A")
	if err != nil || ch.UserID != 1 {
		t.Fatalf("A 按名查渠道: %v %v", ch, err)
	}
	if _, err := b.GetChannelByName("启用-A"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("B 按名查 A 渠道应未找到，实际 %v", err)
	}
	if _, err := a.GetChannelByName("不存在"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("不存在的名字应未找到，实际 %v", err)
	}
}
