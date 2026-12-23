package handler

import (
	"encoding/json"
	"net/http"
	"strings"

	pkghttputil "github.com/Wei-Shaw/sub2api/internal/pkg/httputil"
	"github.com/Wei-Shaw/sub2api/internal/pkg/logger"
	middleware2 "github.com/Wei-Shaw/sub2api/internal/server/middleware"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/gin-gonic/gin"
	"go.uber.org/zap"
)

// bindIntelligenceRouting keeps the requirement on the request context for all
// scheduling attempts, including retries and sticky-session selection.
func bindIntelligenceRouting(c *gin.Context, body []byte, settings ...*service.SettingService) bool {
	return bindIntelligenceRoutingWithBody(c, body, body, settings...)
}

func bindIntelligenceRoutingWithBody(c *gin.Context, body, original []byte, settings ...*service.SettingService) bool {
	return bindIntelligenceRoutingInternal(c, body, original, nil, settings...)
}

func bindIntelligenceRoutingWithExtraPrompt(c *gin.Context, body []byte, prompt string, settings ...*service.SettingService) bool {
	return bindIntelligenceRoutingInternal(c, body, body, &prompt, settings...)
}

func bindIntelligenceRoutingInternal(c *gin.Context, body, original []byte, extraPrompt *string, settings ...*service.SettingService) bool {
	defer pkghttputil.ReleaseOriginalRequestBody(c.Request.Context())
	var rules service.IntelligenceRules
	if len(settings) > 0 && settings[0] != nil {
		var err error
		rules, err = settings[0].RuntimeIntelligenceRules(c.Request.Context())
		if err != nil {
			intelligenceRoutingError(c, "Intelligence routing rules unavailable; please retry")
			return false
		}
	}
	matches, _ := service.ClassifyIntelligenceRequest(c.Request.Context(), body, rules)
	if extraPrompt != nil {
		extraBody, _ := json.Marshal(map[string]string{"prompt": *extraPrompt})
		extraMatches, _ := service.ClassifyIntelligenceRequest(c.Request.Context(), extraBody, rules)
		matches = service.MergeIntelligenceRuleMatches(matches, extraMatches)
	}
	// Regex rules are the fast path. Only requests that did not match are
	// sent to the LLM classifier, and only on text/multimodal chat endpoints.
	eligiblePath := c.Request != nil && c.Request.URL != nil && service.IntelligenceLLMEligiblePath(c.Request.URL.Path)
	var meta service.IntelligenceRequestMeta
	if eligiblePath && len(matches) == 0 {
		meta = service.ExtractIntelligenceRequestMeta(body)
		if key, ok := middleware2.GetAPIKeyFromContext(c); ok && key != nil {
			meta = service.ScopeIntelligenceConversation(meta, key.ID)
		}
	}
	if eligiblePath {
		service.RecordIntelligenceRequest(matches, meta, true)
	}
	if len(matches) == 0 && eligiblePath {
		classifier := service.GetIntelligenceLLMClassifier()
		if len(settings) > 0 && settings[0] != nil {
			classifier.ApplyConfig(settings[0].GetIntelligenceLLMConfig(c.Request.Context()))
		}
		if classifier == nil || !classifier.Enabled() {
			service.RecordIntelligenceClassifierDisabled()
		} else if sticky, ok := func() (*service.IntelligenceLLMResult, bool) {
			if classifier.ShadowMode() {
				return nil, false
			}
			return classifier.StickyIQ(c.Request.Context(), meta)
		}(); ok && sticky != nil {
			matches = append(matches, service.IntelligenceRuleMatch{
				ID:              "llm.sticky_iq_test",
				Name:            "LLM 对话复用智商题分类",
				Type:            "llm",
				MatchedKeywords: []string{sticky.Type},
			})
		} else if !classifier.ShouldClassify(meta) {
			service.RecordIntelligenceClassifierSkipped()
		} else {
			service.RecordIntelligenceClassifierAttempted()
			if classifier.ShadowMode() {
				service.RecordIntelligenceShadow()
			}
			result, classifyErr := classifier.Classify(c.Request.Context(), meta)
			if classifyErr != nil {
				logger.L().Warn("intelligence.llm_classify_failed",
					zap.Error(classifyErr),
					zap.Bool("single_turn", meta.IsSingleTurn),
					zap.Int("images", len(meta.Images)),
				)
			} else if result != nil {
				logger.L().Debug("intelligence.llm_classify_result",
					zap.Bool("iq_test", result.IsIQ),
					zap.String("type", result.Type),
					zap.String("source", result.Source),
					zap.Bool("shadow", classifier.ShadowMode()),
					zap.Bool("single_turn", meta.IsSingleTurn),
					zap.Int("images", len(meta.Images)),
				)
				if result.IsIQ && !classifier.ShadowMode() {
					matches = append(matches, service.IntelligenceRuleMatch{
						ID:              "llm.iq_test",
						Name:            "LLM 智商/模型能力探针分类",
						Type:            "llm",
						MatchedKeywords: []string{result.Type},
					})
				}
			}
		}
	}
	if len(matches) > 0 {
		var setting *service.SettingService
		if len(settings) > 0 {
			setting = settings[0]
		}
		key, _ := middleware2.GetAPIKeyFromContext(c)
		ctx, err := service.CaptureIntelligenceRequest(c.Request.Context(), setting, key, original, c.GetHeader("Content-Type"), matches)
		if err != nil {
			intelligenceRoutingError(c, "Intelligence request capture unavailable; please retry")
			return false
		}
		c.Request = c.Request.WithContext(ctx)
	}
	return true
}

func intelligenceRoutingError(c *gin.Context, message string) {
	if strings.Contains(c.Request.URL.Path, "/v1beta/") {
		googleError(c, http.StatusServiceUnavailable, message)
		c.Abort()
	} else {
		c.AbortWithStatusJSON(http.StatusServiceUnavailable, gin.H{"type": "error", "error": gin.H{"type": "api_error", "message": message}})
	}
}

func bindIntelligenceRoutingPrompt(c *gin.Context, prompt string, original []byte, settings ...*service.SettingService) bool {
	body, _ := json.Marshal(map[string]string{"prompt": prompt})
	return bindIntelligenceRoutingWithBody(c, body, original, settings...)
}
