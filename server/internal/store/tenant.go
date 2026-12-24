package store

// ---------- 租户隔离深模块（C1） ----------
//
// 用户私有资源（keys / channels / tokens / 模型绑定 / 熔断可见性）的全部
// 读写经由 Tenant 完成，user_id 过滤只出现在本文件；api 层通过
// st.ForUser(u.ID)（或事务内 store.ForUserTx(tx, u.ID)）获取入口。
// Store.DB() 保留给全局表、管理端视角与既有内部包（auth / usage /
// routing / probe 等，其中 usage_logs 的聚合统计由 usage 深模块统一隔离）。
//
// 错误契约：
//   - ErrNotFound：单个资源不存在；跨租户访问他人资源同样返回此错误，
//     不泄露他租户资源的存在性
//   - ErrNotOwned：批量归属校验失败，集合中含不属于当前租户（或不存在）
//     的资源，与重复 id 视同失败（沿用归拢前 Count 口径）

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"

	"gorm.io/gorm"
)

var (
	// ErrNotFound 资源不存在（含跨租户访问）
	ErrNotFound = errors.New("资源不存在")
	// ErrNotOwned 批量归属校验失败
	ErrNotOwned = errors.New("包含不属于当前用户的资源")
)

// Tenant 租户隔离访问入口：构建后与单个 userID 绑定，所有方法只触碰该
// 用户的私有资源
type Tenant struct {
	db     *gorm.DB
	userID int64
}

// ForUser 构建指定用户的租户隔离入口
func (s *Store) ForUser(userID int64) *Tenant {
	return &Tenant{db: s.db, userID: userID}
}

// ForUserTx 在既有事务内构建租户隔离入口（配置导入等事务流程同样强制隔离）
func ForUserTx(tx *gorm.DB, userID int64) *Tenant {
	return &Tenant{db: tx, userID: userID}
}

// firstOne 单资源读取的统一映射：未命中（不存在或跨租户）→ ErrNotFound
func firstOne(err error, what string, id int64) error {
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return ErrNotFound
	}
	if err != nil {
		return fmt.Errorf("读取%s %d 失败: %w", what, id, err)
	}
	return nil
}

// affectOne 单资源写入的统一映射：零行受影响（不存在或跨租户）→ ErrNotFound
func affectOne(res *gorm.DB, what string, id int64) error {
	if res.Error != nil {
		return fmt.Errorf("写入%s %d 失败: %w", what, id, res.Error)
	}
	if res.RowsAffected == 0 {
		return ErrNotFound
	}
	return nil
}

// ---------- 密钥域 ----------

// ListKeys 本人全部密钥（按 id 升序）
func (t *Tenant) ListKeys() ([]Key, error) {
	var keys []Key
	if err := t.db.Where("user_id = ?", t.userID).Order("id").Find(&keys).Error; err != nil {
		return nil, fmt.Errorf("查询用户 %d 密钥失败: %w", t.userID, err)
	}
	return keys, nil
}

// GetKey 按 id 取本人密钥；不存在或属于他人统一返回 ErrNotFound
func (t *Tenant) GetKey(id int64) (*Key, error) {
	var k Key
	if err := t.db.Where("id = ? AND user_id = ?", id, t.userID).First(&k).Error; err != nil {
		return nil, firstOne(err, "密钥", id)
	}
	return &k, nil
}

// CreateKey 创建密钥；UserID 以租户为准强制覆写（调用方无从写错归属）
func (t *Tenant) CreateKey(k *Key) error {
	k.UserID = t.userID
	if err := t.db.Create(k).Error; err != nil {
		return fmt.Errorf("创建密钥失败: %w", err)
	}
	return nil
}

// UpdateKey 更新本人密钥的指定列；不存在或跨租户返回 ErrNotFound
func (t *Tenant) UpdateKey(id int64, updates map[string]any) error {
	res := t.db.Model(&Key{}).Where("id = ? AND user_id = ?", id, t.userID).Updates(updates)
	return affectOne(res, "密钥", id)
}

// DeleteKey 删除本人密钥；不存在或跨租户返回 ErrNotFound
func (t *Tenant) DeleteKey(id int64) error {
	res := t.db.Where("id = ? AND user_id = ?", id, t.userID).Delete(&Key{})
	return affectOne(res, "密钥", id)
}

// OwnKeyKinds 批量归属校验并返回 id → kind 映射（渠道绑定校验用）：
// ids 全部属于本租户才成功，任一不属于 / 不存在 / 重复均返回 ErrNotOwned。
// 空集返回空映射
func (t *Tenant) OwnKeyKinds(ids []int64) (map[int64]string, error) {
	kinds := make(map[int64]string, len(ids))
	if len(ids) == 0 {
		return kinds, nil
	}
	var keys []Key
	if err := t.db.Select("id", "kind").Where("user_id = ? AND id IN ?", t.userID, ids).Find(&keys).Error; err != nil {
		return nil, fmt.Errorf("校验密钥归属失败: %w", err)
	}
	if len(keys) != len(ids) {
		return nil, ErrNotOwned
	}
	for _, k := range keys {
		kinds[k.ID] = k.Kind
	}
	return kinds, nil
}

// ---------- 渠道域 ----------

// ListChannels 本人全部渠道（按优先级降序、id 升序）
func (t *Tenant) ListChannels() ([]Channel, error) {
	var chans []Channel
	if err := t.db.Where("user_id = ?", t.userID).Order("priority DESC, id").Find(&chans).Error; err != nil {
		return nil, fmt.Errorf("查询用户 %d 渠道失败: %w", t.userID, err)
	}
	return chans, nil
}

// ListEnabledChannels 本人启用中的渠道（OAuth 刷新出口推断等只看可路由渠道）
func (t *Tenant) ListEnabledChannels() ([]Channel, error) {
	var chans []Channel
	if err := t.db.Where("user_id = ? AND enabled = 1", t.userID).Order("priority DESC, id").Find(&chans).Error; err != nil {
		return nil, fmt.Errorf("查询用户 %d 启用渠道失败: %w", t.userID, err)
	}
	return chans, nil
}

// GetChannel 按 id 取本人渠道；不存在或属于他人统一返回 ErrNotFound
func (t *Tenant) GetChannel(id int64) (*Channel, error) {
	var ch Channel
	if err := t.db.Where("id = ? AND user_id = ?", id, t.userID).First(&ch).Error; err != nil {
		return nil, firstOne(err, "渠道", id)
	}
	return &ch, nil
}

// GetChannelByName 按名称取本人渠道（重名时取 id 最小者；导入的同名复用
// 判定）；不存在返回 ErrNotFound
func (t *Tenant) GetChannelByName(name string) (*Channel, error) {
	var ch Channel
	err := t.db.Where("user_id = ? AND name = ?", t.userID, name).Order("id").First(&ch).Error
	if err != nil {
		return nil, firstOne(err, "渠道（名 "+name+"）", 0)
	}
	return &ch, nil
}

// CreateChannel 创建渠道；UserID 以租户为准强制覆写
func (t *Tenant) CreateChannel(ch *Channel) error {
	ch.UserID = t.userID
	if err := t.db.Create(ch).Error; err != nil {
		return fmt.Errorf("创建渠道失败: %w", err)
	}
	return nil
}

// UpdateChannel 更新本人渠道的指定列；不存在或跨租户返回 ErrNotFound
func (t *Tenant) UpdateChannel(id int64, updates map[string]any) error {
	res := t.db.Model(&Channel{}).Where("id = ? AND user_id = ?", id, t.userID).Updates(updates)
	return affectOne(res, "渠道", id)
}

// OwnChannelIDs 批量归属校验：ids 全部属于本租户返回 nil，任一不属于 /
// 不存在 / 重复返回 ErrNotOwned；空集直接通过
func (t *Tenant) OwnChannelIDs(ids []int64) error {
	if len(ids) == 0 {
		return nil
	}
	var count int64
	if err := t.db.Model(&Channel{}).Where("user_id = ? AND id IN ?", t.userID, ids).Count(&count).Error; err != nil {
		return fmt.Errorf("校验渠道归属失败: %w", err)
	}
	if count != int64(len(ids)) {
		return ErrNotOwned
	}
	return nil
}

// ClearDefaultChannels 清空本租户除 keepID 外的默认渠道标记（单默认约束）
func (t *Tenant) ClearDefaultChannels(keepID int64) error {
	if err := t.db.Model(&Channel{}).
		Where("user_id = ? AND id != ? AND is_default = 1", t.userID, keepID).
		Update("is_default", 0).Error; err != nil {
		return fmt.Errorf("清理用户 %d 默认渠道标记失败: %w", t.userID, err)
	}
	return nil
}

// ChannelNames 本人渠道 id → 名称映射（日志/导出展示用）
func (t *Tenant) ChannelNames() (map[int64]string, error) {
	var chans []Channel
	if err := t.db.Select("id", "name").Where("user_id = ?", t.userID).Find(&chans).Error; err != nil {
		return nil, fmt.Errorf("查询用户 %d 渠道名称失败: %w", t.userID, err)
	}
	out := make(map[int64]string, len(chans))
	for i := range chans {
		out[chans[i].ID] = chans[i].Name
	}
	return out, nil
}

// ListBreakerStates 本人全部渠道的熔断状态（按渠道、模型排序）。只返回
// 熔断中的行（无行 = 关闭）；经子查询限定渠道归属，跨租户渠道的熔断行
// 不可见
func (t *Tenant) ListBreakerStates() ([]BreakerState, error) {
	var rows []BreakerState
	if err := t.db.
		Where("channel_id IN (SELECT id FROM channels WHERE user_id = ?)", t.userID).
		Order("channel_id, model").Find(&rows).Error; err != nil {
		return nil, fmt.Errorf("查询用户 %d 熔断状态失败: %w", t.userID, err)
	}
	return rows, nil
}

// ---------- 令牌域 ----------

// ListTokens 本人全部令牌（按 id 降序）
func (t *Tenant) ListTokens() ([]Token, error) {
	var tokens []Token
	if err := t.db.Where("user_id = ?", t.userID).Order("id DESC").Find(&tokens).Error; err != nil {
		return nil, fmt.Errorf("查询用户 %d 令牌失败: %w", t.userID, err)
	}
	return tokens, nil
}

// ListActiveTokens 本人未吊销令牌（按 id 升序；导出用——吊销即弃用，
// 不随配置迁移）
func (t *Tenant) ListActiveTokens() ([]Token, error) {
	var tokens []Token
	if err := t.db.Where("user_id = ? AND revoked = 0", t.userID).Order("id").Find(&tokens).Error; err != nil {
		return nil, fmt.Errorf("查询用户 %d 有效令牌失败: %w", t.userID, err)
	}
	return tokens, nil
}

// GetToken 按 id 取本人令牌；不存在或属于他人统一返回 ErrNotFound
func (t *Tenant) GetToken(id int64) (*Token, error) {
	var tk Token
	if err := t.db.Where("id = ? AND user_id = ?", id, t.userID).First(&tk).Error; err != nil {
		return nil, firstOne(err, "令牌", id)
	}
	return &tk, nil
}

// CreateToken 创建令牌；UserID 以租户为准强制覆写
func (t *Tenant) CreateToken(tk *Token) error {
	tk.UserID = t.userID
	if err := t.db.Create(tk).Error; err != nil {
		return fmt.Errorf("创建令牌失败: %w", err)
	}
	return nil
}

// UpdateToken 更新本人令牌的指定列；不存在或跨租户返回 ErrNotFound
func (t *Tenant) UpdateToken(id int64, updates map[string]any) error {
	res := t.db.Model(&Token{}).Where("id = ? AND user_id = ?", id, t.userID).Updates(updates)
	return affectOne(res, "令牌", id)
}

// DeleteToken 删除本人令牌；不存在或跨租户返回 ErrNotFound
func (t *Tenant) DeleteToken(id int64) error {
	res := t.db.Where("id = ? AND user_id = ?", id, t.userID).Delete(&Token{})
	return affectOne(res, "令牌", id)
}

// ---------- 模型绑定域 ----------

// SetModelBinding 原子更新一个模型在本租户多渠道间的绑定（模型绑定面板）：
// channelIDs 选中的渠道追加 modelName（重命名时迁移模型映射），其余渠道
// 移除 previousName；任一 channelID 不属于本租户则整体回滚并返回
// ErrNotOwned
func (t *Tenant) SetModelBinding(ctx context.Context, previousName, modelName string, channelIDs []int64) error {
	selected := make(map[int64]bool, len(channelIDs))
	for _, id := range channelIDs {
		selected[id] = true
	}
	return t.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		var chans []Channel
		if err := tx.Where("user_id = ?", t.userID).Find(&chans).Error; err != nil {
			return fmt.Errorf("查询用户 %d 渠道失败: %w", t.userID, err)
		}
		owned := make(map[int64]bool, len(chans))
		for _, ch := range chans {
			owned[ch.ID] = true
		}
		for id := range selected {
			if !owned[id] {
				return ErrNotOwned
			}
		}
		for _, ch := range chans {
			var models []string
			if err := json.Unmarshal([]byte(ch.ModelsJSON), &models); err != nil {
				return fmt.Errorf("读取渠道 %d 模型列表失败: %w", ch.ID, err)
			}
			var mapping map[string]string
			if err := json.Unmarshal([]byte(ch.ModelMappingJSON), &mapping); err != nil {
				return fmt.Errorf("读取渠道 %d 模型映射失败: %w", ch.ID, err)
			}
			if mapping == nil {
				mapping = make(map[string]string)
			}
			updated := make([]string, 0, len(models)+1)
			touched := selected[ch.ID]
			for _, model := range models {
				if previousName != "" && model == previousName {
					touched = true
					continue
				}
				if selected[ch.ID] && model == modelName {
					continue
				}
				updated = append(updated, model)
			}
			if !touched {
				continue
			}
			if selected[ch.ID] {
				updated = append(updated, modelName)
				if previousName != modelName && mapping[previousName] != "" {
					mapping[modelName] = mapping[previousName]
				}
			}
			if previousName != modelName || !selected[ch.ID] {
				delete(mapping, previousName)
			}
			modelsJSON, err := json.Marshal(updated)
			if err != nil {
				return fmt.Errorf("编码渠道 %d 模型列表失败: %w", ch.ID, err)
			}
			mappingJSON, err := json.Marshal(mapping)
			if err != nil {
				return fmt.Errorf("编码渠道 %d 模型映射失败: %w", ch.ID, err)
			}
			if err := tx.Model(&ch).Updates(map[string]any{
				"models_json": string(modelsJSON), "model_mapping_json": string(mappingJSON),
			}).Error; err != nil {
				return fmt.Errorf("更新渠道 %d 模型绑定失败: %w", ch.ID, err)
			}
		}
		return nil
	})
}
