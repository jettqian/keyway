package relay

import (
	"encoding/json"
	"fmt"
	"net/http"
	"regexp"
	"strings"

	"github.com/gin-gonic/gin"

	"keyway/internal/convert"
	"keyway/internal/httpx"
	"keyway/internal/routing"
)

var geminiModelName = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]*$`)

type geminiEndpoint struct {
	version string
	action  string
}

func (e geminiEndpoint) stream() bool {
	return e.action == "streamGenerateContent"
}

func (e geminiEndpoint) url(base, model string) (string, error) {
	if !geminiModelName.MatchString(model) {
		return "", fmt.Errorf("Gemini 上游模型名无效")
	}
	return httpx.GeminiEndpoint(base, e.version, model, e.action), nil
}

// HandleGemini POST /v1{beta}/models/{model}:{action}
func (s *Server) HandleGemini(version string) gin.HandlerFunc {
	return func(c *gin.Context) {
		model, action, _ := strings.Cut(c.Param("operation"), ":")
		if !geminiModelName.MatchString(model) {
			respondProtocolError(c, "gemini", http.StatusBadRequest, "Gemini 模型名无效")
			return
		}
		switch action {
		case "generateContent", "streamGenerateContent", "countTokens":
		default:
			respondProtocolError(c, "gemini", http.StatusNotFound, "Gemini 方法不存在")
			return
		}
		if alt := c.Query("alt"); action == "streamGenerateContent" && alt != "" && alt != "sse" {
			respondProtocolError(c, "gemini", http.StatusBadRequest, "Gemini 流式请求仅支持 alt=sse")
			return
		}
		body := readProtocolBody(c, s.Cfg.BodyLimitMB, "gemini")
		if body == nil {
			return
		}
		if !json.Valid(body) {
			respondProtocolError(c, "gemini", http.StatusBadRequest, "请求体不是合法的 Gemini JSON")
			return
		}
		s.relay(c, "gemini", model, body, geminiEndpoint{version: version, action: action})
	}
}

func geminiChannels(candidates []*routing.ResolvedChannel) []*routing.ResolvedChannel {
	out := candidates[:0]
	for _, rc := range candidates {
		if rc.Channel.ForwardMode != "convert" {
			out = append(out, rc)
		}
	}
	return out
}

func respondGeminiError(c *gin.Context, code int, message string) {
	status := "INTERNAL"
	switch code {
	case http.StatusBadRequest, http.StatusRequestEntityTooLarge:
		status = "INVALID_ARGUMENT"
	case http.StatusUnauthorized:
		status = "UNAUTHENTICATED"
	case http.StatusNotFound:
		status = "NOT_FOUND"
	case http.StatusBadGateway:
		status = "UNAVAILABLE"
	}
	c.JSON(code, gin.H{"error": gin.H{"code": code, "message": message, "status": status}})
}

type geminiUsage struct {
	Prompt     int `json:"promptTokenCount"`
	Cached     int `json:"cachedContentTokenCount"`
	Candidates int `json:"candidatesTokenCount"`
	Thoughts   int `json:"thoughtsTokenCount"`
	ToolPrompt int `json:"toolUsePromptTokenCount"`
}

func (u geminiUsage) normalized() convert.Usage {
	return convert.Usage{
		PromptTokens:     u.Prompt + u.ToolPrompt,
		CompletionTokens: u.Candidates + u.Thoughts,
		CachedTokens:     u.Cached,
	}
}
