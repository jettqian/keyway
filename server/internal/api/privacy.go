package api

import (
	"net/http"
	"strings"

	"github.com/gin-gonic/gin"

	"keyway/internal/privacy"
)

// ---------- 隐私保护配置、试一试预览与观测审计 ----------

func (s *Server) handleGetPrivacyPolicy(c *gin.Context) {
	if s.Privacy == nil {
		s.ok(c, gin.H{"policy": privacy.DefaultPolicy()})
		return
	}
	s.ok(c, gin.H{"policy": s.Privacy.GetPolicy(currentUser(c).ID)})
}

func (s *Server) handleUpdatePrivacyPolicy(c *gin.Context) {
	if s.Privacy == nil {
		s.fail(c, http.StatusInternalServerError, "隐私保护引擎未初始化")
		return
	}
	var p privacy.Policy
	if err := c.BindJSON(&p); err != nil {
		s.fail(c, http.StatusBadRequest, "非法配置格式")
		return
	}
	saved, err := s.Privacy.SavePolicy(currentUser(c).ID, p)
	if err != nil {
		s.fail(c, http.StatusBadRequest, err.Error())
		return
	}
	s.ok(c, gin.H{"policy": saved})
}

func (s *Server) handleTestPrivacy(c *gin.Context) {
	if s.Privacy == nil {
		s.fail(c, http.StatusInternalServerError, "隐私保护引擎未初始化")
		return
	}
	var req struct {
		Text   string          `json:"text"`
		IsJSON bool            `json:"isJson"`
		Policy *privacy.Policy `json:"policy"`
	}
	if err := c.BindJSON(&req); err != nil {
		s.fail(c, http.StatusBadRequest, "非法请求体")
		return
	}
	if strings.TrimSpace(req.Text) == "" {
		s.fail(c, http.StatusBadRequest, "测试内容不能为空")
		return
	}
	if len(req.Text) > 256<<10 {
		s.fail(c, http.StatusBadRequest, "测试内容过大（上限 256KB）")
		return
	}
	u := currentUser(c)
	p := s.Privacy.GetPolicy(u.ID)
	if req.Policy != nil {
		p = *req.Policy
	}
	res, err := s.Privacy.TestPreview(u.ID, p, req.Text, req.IsJSON)
	if err != nil {
		s.fail(c, http.StatusBadRequest, err.Error())
		return
	}
	s.ok(c, gin.H{"result": res})
}

func (s *Server) handleGetPrivacyEvents(c *gin.Context) {
	if s.Privacy == nil {
		s.ok(c, privacy.AuditSnapshot{ByCategory: map[string]int64{}, Events: []privacy.PrivacyEvent{}})
		return
	}
	s.ok(c, s.Privacy.GetAudit(currentUser(c).ID))
}

func (s *Server) handleClearPrivacyEvents(c *gin.Context) {
	if s.Privacy != nil {
		s.Privacy.ClearAudit(currentUser(c).ID)
	}
	s.ok(c, gin.H{})
}

func (s *Server) handleClearPrivacyVault(c *gin.Context) {
	if s.Privacy != nil {
		s.Privacy.ClearVault(currentUser(c).ID)
	}
	s.ok(c, gin.H{})
}
