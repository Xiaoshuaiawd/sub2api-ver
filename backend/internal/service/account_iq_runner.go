package service

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/pkg/claude"
	infraerrors "github.com/Wei-Shaw/sub2api/internal/pkg/errors"
	"github.com/Wei-Shaw/sub2api/internal/pkg/modeltrace"
	"github.com/Wei-Shaw/sub2api/internal/pkg/openai"
	"github.com/gin-gonic/gin"
)

const accountIQMaxOutput = 64 << 10
const accountIQSampleTimeout = 75 * time.Second

type accountIQContextKey struct{}

type AccountIQSample struct {
	Output string `json:"output"`
	Model  string `json:"model"`
	Error  string `json:"error,omitempty"`
}

type AccountIQResult struct {
	AccountIQSample
	QuestionID string               `json:"question_id"`
	Kind       string               `json:"kind"`
	DurationMs int64                `json:"duration_ms"`
	Correct    *bool                `json:"correct,omitempty"`
	Analysis   *modeltrace.Analysis `json:"analysis,omitempty"`
	Samples    []AccountIQSample    `json:"samples,omitempty"`
}

type accountIQRun struct {
	prompt, effort string
	fingerprint    bool
	cancel         context.CancelFunc
	sample         AccountIQSample
	output         strings.Builder
	complete       bool
}

func accountIQRunFrom(ctx context.Context) *accountIQRun {
	run, _ := ctx.Value(accountIQContextKey{}).(*accountIQRun)
	return run
}

func (run *accountIQRun) capture(event TestEvent) {
	switch event.Type {
	case "test_start":
		run.sample.Model = event.Model
	case "content":
		if run.output.Len()+len(event.Text) > accountIQMaxOutput {
			run.sample.Error = "测试输出超过大小限制"
			run.cancel()
			return
		}
		run.output.WriteString(event.Text)
	case "test_complete":
		run.complete = event.Success
	case "error":
		if run.sample.Error == "" {
			run.sample.Error = "上游测试请求失败"
		}
	}
}

func applyAccountIQPayload(ctx context.Context, payload map[string]any, protocol, model string, oauth bool) {
	run := accountIQRunFrom(ctx)
	if run == nil {
		return
	}
	switch protocol {
	case "responses":
		input := payload["input"].([]map[string]any)
		input[0]["content"].([]map[string]any)[0]["text"] = run.prompt
		if run.effort != "" {
			payload["reasoning"] = map[string]any{"effort": run.effort}
		}
		if run.fingerprint && !oauth {
			delete(payload, "instructions")
			payload["max_output_tokens"] = 4096
		}
	case "messages":
		messages := payload["messages"].([]map[string]any)
		messages[0]["content"].([]map[string]any)[0]["text"] = run.prompt
		delete(payload, "temperature")
		payload["max_tokens"] = 16384
		if run.fingerprint && !oauth {
			delete(payload, "system")
			payload["max_tokens"] = 4096
		}
		if run.effort != "" && slices.Contains(claude.EffortLevelsForModel(model), run.effort) {
			payload["output_config"] = map[string]any{"effort": run.effort}
			payload["thinking"] = map[string]any{"type": "adaptive"}
		}
	case "chat_completions":
		if run.effort != "" {
			payload["reasoning_effort"] = run.effort
		}
		if run.fingerprint {
			payload["max_completion_tokens"] = 4096
		}
	}
}

func (s *AccountTestService) AccountIQCatalog(ctx context.Context) (*AccountIQCatalog, error) {
	if s == nil {
		return nil, ErrAccountIQPluginDisabled
	}
	return s.pluginManager.AccountIQCatalog(ctx)
}

func (s *AccountTestService) RunAccountIQTest(ctx context.Context, accountID int64, questionID, model, effort string) (AccountIQResult, error) {
	catalog, err := s.AccountIQCatalog(ctx)
	if errors.Is(err, ErrAccountIQPluginDisabled) {
		return AccountIQResult{}, infraerrors.NotFound("ACCOUNT_IQ_DISABLED", "账号智商测试插件未启用")
	}
	if err != nil {
		return AccountIQResult{}, infraerrors.ServiceUnavailable("ACCOUNT_IQ_CATALOG", "账号智商测试题库暂时不可用")
	}
	idx := slices.IndexFunc(catalog.Questions, func(question AccountIQQuestion) bool { return question.ID == questionID })
	if idx < 0 {
		return AccountIQResult{}, infraerrors.BadRequest("ACCOUNT_IQ_QUESTION", "请选择题库中的测试")
	}
	model = strings.TrimSpace(model)
	if len(model) > 160 || strings.ContainsAny(model, "\r\n\x00") {
		return AccountIQResult{}, infraerrors.BadRequest("ACCOUNT_IQ_MODEL", "模型名称无效")
	}
	switch effort {
	case "", "none", "minimal", "low", "medium", "high", "xhigh", "max", "ultra":
	default:
		return AccountIQResult{}, infraerrors.BadRequest("ACCOUNT_IQ_EFFORT", "思考强度无效")
	}
	account, err := s.accountRepo.GetByID(ctx, accountID)
	if err != nil {
		return AccountIQResult{}, err
	}
	if account == nil || (!account.IsOpenAI() && !account.IsAnthropic()) ||
		(account.Type != AccountTypeOAuth && account.Type != AccountTypeAPIKey) ||
		account.IsShadow() || account.IsOpenAIAgentIdentity() || account.IsBedrock() {
		return AccountIQResult{}, infraerrors.BadRequest("ACCOUNT_IQ_UNSUPPORTED", "请选择 OpenAI 或 Anthropic 文本账号")
	}
	if model == "" {
		model = claude.DefaultTestModel
		if account.IsOpenAI() {
			model = openai.DefaultTestModel
		}
	}
	if account.IsOpenAI() && isOpenAIImageModel(resolveOpenAIAccountTestModel(account, model)) {
		return AccountIQResult{}, infraerrors.BadRequest("ACCOUNT_IQ_TEXT_MODEL", "请选择文本模型")
	}
	if _, running := s.accountIQRuns.LoadOrStore(accountID, struct{}{}); running {
		return AccountIQResult{}, infraerrors.Conflict("ACCOUNT_IQ_BUSY", "该账号已有智商测试正在运行")
	}
	defer s.accountIQRuns.Delete(accountID)

	started := time.Now()
	question := catalog.Questions[idx]
	result := AccountIQResult{QuestionID: question.ID, Kind: question.Kind}
	switch question.Kind {
	case "modeltrace":
		challenges, err := modeltrace.Challenges()
		if err != nil {
			return AccountIQResult{}, err
		}
		var outputs []modeltrace.Output
		result.Model = model
		for _, challenge := range challenges {
			if ctx.Err() != nil {
				return AccountIQResult{}, ctx.Err()
			}
			sample := s.runIQSample(ctx, account, model, challenge.Prompt, effort, true)
			if sample.Error == "" {
				if len(modeltrace.ParseNumbers(sample.Output)) >= modeltrace.MinimumNumbers(challenge.ExpectedCount) {
					outputs = append(outputs, modeltrace.Output{Text: sample.Output, ExpectedCount: challenge.ExpectedCount})
				} else {
					sample.Error = "有效数字不足"
				}
			}
			result.Samples = append(result.Samples, sample)
		}
		if len(outputs) > 0 {
			result.Analysis, err = modeltrace.Analyze(outputs)
		}
		if err != nil || result.Analysis == nil {
			result.Error = "有效样本不足，无法完成指纹归因"
		}
	case "probe", "question":
		prompt := question.Prompt
		if question.Kind == "probe" {
			prompt = "Reply with OK."
		}
		result.AccountIQSample = s.runIQSample(ctx, account, model, prompt, effort, false)
		if question.Answer != "" && result.Error == "" {
			match := strings.EqualFold(strings.TrimSpace(result.Output), question.Answer)
			result.Correct = &match
		}
	}
	result.DurationMs = time.Since(started).Milliseconds()
	return result, ctx.Err()
}

func (s *AccountTestService) runIQSample(ctx context.Context, account *Account, model, prompt, effort string, fingerprint bool) AccountIQSample {
	ctx, cancel := context.WithTimeout(ctx, accountIQSampleTimeout)
	defer cancel()
	run := &accountIQRun{prompt: prompt, effort: effort, fingerprint: fingerprint, cancel: cancel, sample: AccountIQSample{Model: model}}
	ctx = context.WithValue(ctx, accountIQContextKey{}, run)
	c, _ := gin.CreateTestContext(httptest.NewRecorder())
	c.Request = (&http.Request{Header: make(http.Header)}).WithContext(ctx)
	initAccountTestLogger(c, account.ID, model, AccountTestModeDefault)
	bindAccountTestPlatform(c, account)

	var err error
	if account.IsOpenAI() {
		err = s.testOpenAIAccountConnection(c, account, model, prompt, AccountTestModeDefault)
	} else {
		err = s.testClaudeAccountConnection(c, account, model)
	}
	switch {
	case errors.Is(ctx.Err(), context.DeadlineExceeded):
		run.sample.Error = "测试超时"
	case run.sample.Error != "":
	case err != nil || !run.complete:
		run.sample.Error = "上游测试请求未正常完成"
	case strings.TrimSpace(run.output.String()) == "":
		run.sample.Error = "模型没有返回文本"
	}
	run.sample.Output = run.output.String()
	return run.sample
}

func accountIQStream(ctx context.Context, body io.Reader) io.Reader {
	if accountIQRunFrom(ctx) != nil {
		return io.LimitReader(body, 4<<20)
	}
	return body
}
