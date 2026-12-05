package admin

import (
	"errors"
	"net/http"
	"strconv"
	"strings"

	"github.com/Wei-Shaw/sub2api/internal/pkg/response"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/gin-gonic/gin"
)

func (h *AccountHandler) AccountIQReasoning(c *gin.Context) {
	if !isIntelligenceContextAdmin(c) {
		response.Error(c, http.StatusForbidden, "administrator login required")
		return
	}
	c.Header("Cache-Control", "no-store")
	accountID, err := strconv.ParseInt(c.Param("id"), 10, 64)
	modelID := strings.TrimSpace(c.Query("model_id"))
	if err != nil || accountID <= 0 || modelID == "" || len(modelID) > 160 || strings.ContainsAny(modelID, "\r\n\x00") {
		response.BadRequest(c, "Invalid account or model ID")
		return
	}
	account, err := h.adminService.GetAccount(c.Request.Context(), accountID)
	if err != nil {
		response.ErrorFrom(c, err)
		return
	}
	response.Success(c, h.accountTestService.AccountIQReasoning(c.Request.Context(), account, modelID))
}

type accountIQQuestionOption struct {
	ID     string `json:"id"`
	Title  string `json:"title"`
	Kind   string `json:"kind"`
	Prompt string `json:"prompt,omitempty"`
}

func (h *AccountHandler) AccountIQTests(c *gin.Context) {
	options := make([]accountIQQuestionOption, 0)
	if !isIntelligenceContextAdmin(c) {
		response.Error(c, http.StatusForbidden, "administrator login required")
		return
	}
	c.Header("Cache-Control", "no-store")
	catalog, err := h.accountTestService.AccountIQCatalog(c.Request.Context())
	if err != nil && !errors.Is(err, service.ErrAccountIQPluginDisabled) {
		response.Error(c, http.StatusServiceUnavailable, "账号智商测试题库暂时不可用")
		return
	}
	if catalog != nil {
		for _, question := range catalog.Questions {
			options = append(options, accountIQQuestionOption{ID: question.ID, Title: question.Title, Kind: question.Kind, Prompt: question.Prompt})
		}
	}
	response.Success(c, gin.H{"enabled": catalog != nil, "questions": options})
}

func (h *AccountHandler) RunAccountIQTest(c *gin.Context) {
	if !isIntelligenceContextAdmin(c) {
		response.Error(c, http.StatusForbidden, "administrator login required")
		return
	}
	c.Header("Cache-Control", "no-store")
	accountID, err := strconv.ParseInt(c.Param("id"), 10, 64)
	if err != nil || accountID <= 0 {
		response.BadRequest(c, "Invalid account ID")
		return
	}
	c.Request.Body = http.MaxBytesReader(c.Writer, c.Request.Body, 4096)
	var req struct {
		QuestionID string `json:"question_id" binding:"required,max=64"`
		Model      string `json:"model_id"`
		Effort     string `json:"reasoning_effort"`
	}
	if err := c.ShouldBindJSON(&req); err != nil {
		response.BadRequest(c, "Invalid account IQ test request")
		return
	}
	result, err := h.accountTestService.RunAccountIQTest(c.Request.Context(), accountID, req.QuestionID, req.Model, req.Effort)
	if err != nil {
		if c.Request.Context().Err() == nil {
			response.ErrorFrom(c, err)
		}
		return
	}
	response.Success(c, result)
}
