package api

import (
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
)

// TestParseLogQuery列表导出同口径（v1.5.96）：列表与 CSV 导出共用同一筛选
// 参数解析，start/end/channelId/model/clientIp/statusCode/failed 全部生效；
// 此前导出路径静默忽略 start/end/statusCode/failed
func TestParseLogQuery列表导出同口径(t *testing.T) {
	w := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(w)
	c.Request = httptest.NewRequest(http.MethodGet,
		"/api/logs/export?start=2026-01-01&end=2026-01-02&channelId=7&model=gpt-4&clientIp=10.0.0.8&statusCode=500&failed=1&page=3&pageSize=50",
		nil)
	q := parseLogQuery(c)
	if q.Start != mustUnix("2026-01-01") {
		t.Errorf("start 解析错误: %d", q.Start)
	}
	// end 含当天：YYYY-MM-DD + 24h
	if q.End != mustUnix("2026-01-02")+24*3600 {
		t.Errorf("end 解析错误（应含当天 24h）: %d", q.End)
	}
	if q.ChannelID == nil || *q.ChannelID != 7 {
		t.Errorf("channelId 解析错误: %v", q.ChannelID)
	}
	if q.Model != "gpt-4" {
		t.Errorf("model 解析错误: %q", q.Model)
	}
	if q.ClientIP != "10.0.0.8" {
		t.Errorf("clientIp 解析错误: %q", q.ClientIP)
	}
	if q.StatusCode == nil || *q.StatusCode != 500 {
		t.Errorf("statusCode 解析错误: %v", q.StatusCode)
	}
	if !q.FailedOnly {
		t.Error("failed=1 应置 FailedOnly")
	}
	// 分页不在共享解析内（列表专有；导出走 ExportMaxRows 上限）
	if q.Page != 0 || q.PageSize != 0 {
		t.Errorf("分页应由 handleLogs 单独解析，实际 page=%d pageSize=%d", q.Page, q.PageSize)
	}
}

// TestParseLogQuery缺省与容错：参数缺省时不过滤；非法值静默忽略
func TestParseLogQuery缺省与容错(t *testing.T) {
	w := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(w)
	c.Request = httptest.NewRequest(http.MethodGet, "/api/logs?failed=true", nil)
	q := parseLogQuery(c)
	if q.Start != 0 || q.End != 0 || q.ChannelID != nil || q.Model != "" || q.ClientIP != "" || q.StatusCode != nil {
		t.Errorf("缺省参数应全部不过滤，实际 %+v", q)
	}
	if !q.FailedOnly {
		t.Error("failed=true 应置 FailedOnly")
	}

	w2 := httptest.NewRecorder()
	c2, _ := gin.CreateTestContext(w2)
	c2.Request = httptest.NewRequest(http.MethodGet, "/api/logs?start=bad&end=bad&channelId=bad&statusCode=bad&failed=0", nil)
	q2 := parseLogQuery(c2)
	if q2.Start != 0 || q2.End != 0 {
		t.Errorf("非法日期应静默忽略，实际 %+v", q2)
	}
	// 数值解析沿用列表原行为：非法值按 0 计、指针仍设置（列表与导出口径一致）
	if q2.ChannelID == nil || *q2.ChannelID != 0 || q2.StatusCode == nil || *q2.StatusCode != 0 {
		t.Errorf("非法数值沿用列表原行为（解析为 0 并设置指针），实际 %+v", q2)
	}
	if q2.FailedOnly {
		t.Error("failed=0 不应置 FailedOnly")
	}
}

func mustUnix(day string) int64 {
	t, err := time.Parse("2006-01-02", day)
	if err != nil {
		panic(err)
	}
	return t.Unix()
}
