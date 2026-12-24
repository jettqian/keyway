package api

import (
	"errors"
	"net/http"

	"github.com/gin-gonic/gin"

	"keyway/internal/store"
)

// ---------- 渠道×模型熔断（FR-B5/FR-B6，v1.5.45） ----------

// handleListBreakers GET /api/breakers：本人渠道的熔断状态列表（渠道名关联）。
// 只返回熔断中的行（无行 = 关闭）
func (s *Server) handleListBreakers(c *gin.Context) {
	tt := s.Store.ForUser(currentUser(c).ID)
	chans, err := tt.ListChannels()
	if err != nil {
		s.fail(c, http.StatusInternalServerError, "查询渠道失败")
		return
	}
	nameByID := make(map[int64]string, len(chans))
	for i := range chans {
		nameByID[chans[i].ID] = chans[i].Name
	}
	out := []gin.H{}
	if len(chans) > 0 {
		rows, err := tt.ListBreakerStates()
		if err != nil {
			s.fail(c, http.StatusInternalServerError, "查询熔断状态失败")
			return
		}
		for i := range rows {
			r := &rows[i]
			out = append(out, gin.H{
				"channelId":     r.ChannelID,
				"channelName":   nameByID[r.ChannelID],
				"model":         r.Model,
				"failCount":     r.FailCount,
				"openedAt":      r.OpenedAt,
				"cooldownUntil": r.CooldownUntil,
				"lastError":     r.LastError,
				"updatedAt":     r.UpdatedAt,
			})
		}
	}
	s.ok(c, gin.H{"breakers": out})
}

// handleResetBreaker POST /api/breakers/reset {channelId, model?}：手动恢复——
// 删除熔断状态并清零失败计数，下一个请求即恢复路由；model 为空 = 恢复该渠道
// 全部模型。仅渠道所有者可操作
func (s *Server) handleResetBreaker(c *gin.Context) {
	var req struct {
		ChannelID int64  `json:"channelId"`
		Model     string `json:"model"`
	}
	if err := c.BindJSON(&req); err != nil || req.ChannelID == 0 {
		s.fail(c, http.StatusBadRequest, "channelId 不能为空")
		return
	}
	_, err := s.Store.ForUser(currentUser(c).ID).GetChannel(req.ChannelID)
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			s.fail(c, http.StatusNotFound, "渠道不存在")
			return
		}
		s.fail(c, http.StatusInternalServerError, "查询渠道失败")
		return
	}
	s.Breaker.Reset(req.ChannelID, trimOrEmpty(req.Model))
	s.ok(c, gin.H{})
}
