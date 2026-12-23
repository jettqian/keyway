package api

import (
	"log/slog"
	"net/http"
	"net/url"
	"strconv"
	"time"

	"github.com/gin-gonic/gin"

	"keyway/internal/summary"
)

// HandleModelsSummary 公开只读接口，不依赖控制台会话或网关令牌。
func (s *Server) HandleModelsSummary(c *gin.Context) {
	params, err := url.ParseQuery(c.Request.URL.RawQuery)
	values := params["days"]
	if len(values) == 0 {
		values = []string{"14"}
	}
	days, parseErr := strconv.ParseUint(values[0], 10, 8)
	if err != nil || len(values) != 1 || parseErr != nil || days < 1 || days > 90 {
		s.fail(c, http.StatusBadRequest, "days 须为 1 到 90 的整数")
		return
	}
	out, err := summary.Query(c.Request.Context(), s.Store.DB(), int(days), time.Now().Unix())
	if err != nil {
		slog.Error("查询公开模型汇总失败", "error", err)
		s.fail(c, http.StatusInternalServerError, "查询模型汇总失败")
		return
	}
	c.Header("Cache-Control", "no-store")
	s.ok(c, out)
}
