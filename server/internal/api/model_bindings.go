package api

import (
	"errors"
	"net/http"
	"strings"

	"github.com/gin-gonic/gin"

	"keyway/internal/store"
)

// handleUpdateModelBindings 原子更新一个模型在多个渠道中的列表项（归属
// 校验与重写事务统一收在 store.Tenant.SetModelBinding）
func (s *Server) handleUpdateModelBindings(c *gin.Context) {
	var req struct {
		Name         string  `json:"name"`
		PreviousName string  `json:"previousName"`
		ChannelIDs   []int64 `json:"channelIds"`
	}
	if err := c.ShouldBindJSON(&req); err != nil {
		s.fail(c, http.StatusBadRequest, "非法请求体")
		return
	}
	req.Name = strings.TrimSpace(req.Name)
	req.PreviousName = strings.TrimSpace(req.PreviousName)
	if req.Name == "" || len(req.Name) > 255 {
		s.fail(c, http.StatusBadRequest, "模型名须为 1~255 字节")
		return
	}
	err := s.Store.ForUser(currentUser(c).ID).SetModelBinding(c.Request.Context(), req.PreviousName, req.Name, req.ChannelIDs)
	if errors.Is(err, store.ErrNotOwned) {
		s.fail(c, http.StatusBadRequest, "包含不存在或不属于你的渠道")
		return
	}
	if err != nil {
		s.fail(c, http.StatusInternalServerError, "保存模型绑定失败")
		return
	}
	s.ok(c, gin.H{})
}
