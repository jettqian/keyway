package store

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"

	"gorm.io/gorm"
)

// DeleteChannel 在同一事务中移除渠道及令牌引用，保留 restricted，避免清空后扩大路由范围。
func (s *Store) DeleteChannel(ctx context.Context, userID, id int64) (bool, error) {
	return deleteChannel(ctx, s.db, userID, id)
}

// DeleteChannel 租户内删除渠道（级联清理令牌引用；不存在或跨租户返回 false）
func (t *Tenant) DeleteChannel(ctx context.Context, id int64) (bool, error) {
	return deleteChannel(ctx, t.db, t.userID, id)
}

func deleteChannel(ctx context.Context, db *gorm.DB, userID, id int64) (bool, error) {
	var deleted bool
	err := db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		res := tx.Where("id = ? AND user_id = ?", id, userID).Delete(&Channel{})
		if res.Error != nil {
			return fmt.Errorf("删除渠道 %d: %w", id, res.Error)
		}
		if res.RowsAffected == 0 {
			return nil
		}
		deleted = true
		var tokens []Token
		if err := tx.Select("id", "channel_id", "channel_ids_json", "channel_order_json").Where("user_id = ?", userID).Find(&tokens).Error; err != nil {
			return fmt.Errorf("查询渠道 %d 的令牌: %w", id, err)
		}
		for _, tk := range tokens {
			updates := map[string]any{}
			if tk.ChannelID != nil && *tk.ChannelID == id {
				updates["channel_id"] = nil
			}
			for field, raw := range map[string]string{"channel_ids_json": tk.ChannelIDsJSON, "channel_order_json": tk.ChannelOrderJSON} {
				if raw == "" {
					continue
				}
				var ids []int64
				if err := json.Unmarshal([]byte(raw), &ids); err != nil {
					return fmt.Errorf("读取令牌 %d 的 %s: %w", tk.ID, field, err)
				}
				remaining := slices.DeleteFunc(ids, func(cid int64) bool { return cid == id })
				if len(remaining) == len(ids) {
					continue
				}
				data, err := json.Marshal(remaining)
				if err != nil {
					return fmt.Errorf("编码令牌 %d 的 %s: %w", tk.ID, field, err)
				}
				updates[field] = string(data)
			}
			if len(updates) > 0 {
				if err := tx.Model(&tk).Updates(updates).Error; err != nil {
					return fmt.Errorf("清理令牌 %d 的渠道 %d: %w", tk.ID, id, err)
				}
			}
		}
		return nil
	})
	return deleted && err == nil, err
}
