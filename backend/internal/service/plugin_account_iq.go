package service

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"regexp"
	"strings"
	"time"
)

const (
	accountIQCatalogPath         = "ui/questions.json"
	accountIQCatalogMaxBytes     = 64 * 1024
	accountIQCatalogMaxQuestions = 32
)

var (
	ErrAccountIQPluginDisabled = errors.New("账号智商测试插件未启用")
	accountIQQuestionID        = regexp.MustCompile(`^[a-z0-9][a-z0-9_-]{0,63}$`)
)

type AccountIQCatalog struct {
	Questions []AccountIQQuestion `json:"questions"`
}

type AccountIQQuestion struct {
	ID     string `json:"id"`
	Title  string `json:"title"`
	Kind   string `json:"kind"`
	Prompt string `json:"prompt,omitempty"`
	Answer string `json:"answer,omitempty"`
}

// AccountIQCatalog reads the enabled catalog from locally verified plugin assets.
// Enablement is looked up in the shared repository, including after a restart.
func (m *PluginManager) AccountIQCatalog(ctx context.Context) (*AccountIQCatalog, error) {
	if m == nil {
		return nil, ErrAccountIQPluginDisabled
	}
	m.operationMu.Lock()
	defer m.operationMu.Unlock()

	installations, err := m.repo.List(ctx)
	if err != nil {
		return nil, err
	}
	var enabled *PluginInstallation
	for _, installation := range installations {
		if !accountIQInstallationEnabled(installation) || !EvaluatePluginCompatibility(installation.Manifest, m.hostInfo).Compatible {
			continue
		}
		if enabled != nil {
			return nil, errors.New("检测到多个账号智商测试插件同时启用")
		}
		enabled = installation
	}
	if enabled == nil {
		return nil, ErrAccountIQPluginDisabled
	}
	return m.readAccountIQInstallation(ctx, enabled)
}

func accountIQInstallationEnabled(installation *PluginInstallation) bool {
	return installation != nil && installation.State == PluginStateEnabled && installation.Manifest.IsAccountIQTest() &&
		len(installation.Bindings) == 1 && installation.Bindings[0].Enabled &&
		installation.Bindings[0].Capability == PluginCapabilityAccountIQTest && installation.Bindings[0].Platform == "account" &&
		installation.Bindings[0].AccountType == "test"
}

func (m *PluginManager) readAccountIQInstallation(ctx context.Context, installation *PluginInstallation) (*AccountIQCatalog, error) {
	local, err := m.ensureLocalInstallation(ctx, installation)
	if err != nil {
		return nil, err
	}
	return readLocalAccountIQCatalog(local.InstallPath, local.Manifest)
}

func (m *PluginManager) enableAccountIQInstallation(ctx context.Context, installation *PluginInstallation) (*PluginInstallation, error) {
	if _, err := m.readAccountIQInstallation(ctx, installation); err != nil {
		return nil, err
	}
	if accountIQInstallationEnabled(installation) {
		return m.Get(ctx, installation.ID)
	}
	bindings := []PluginBinding{{
		Capability: PluginCapabilityAccountIQTest, Platform: "account", AccountType: "test",
		Enabled: true, RolloutPercent: 100,
	}}
	now := time.Now()
	if err := m.repo.UpdateBindingsAndState(ctx, installation.ID, bindings, PluginStateEnabled, "", &now,
		installation.State, installation.BinarySHA256); err != nil {
		return nil, err
	}
	return m.Get(ctx, installation.ID)
}

func readLocalAccountIQCatalog(root string, manifest PluginManifest) (*AccountIQCatalog, error) {
	path, err := safePluginJoin(root, accountIQCatalogPath)
	if err != nil {
		return nil, err
	}
	file, err := os.Open(path)
	if err != nil {
		return nil, fmt.Errorf("读取账号智商测试题库: %w", err)
	}
	defer file.Close()
	data, err := io.ReadAll(io.LimitReader(file, accountIQCatalogMaxBytes+1))
	if err != nil {
		return nil, fmt.Errorf("读取账号智商测试题库: %w", err)
	}
	if len(data) > accountIQCatalogMaxBytes {
		return nil, errors.New("账号智商测试题库超过大小限制")
	}
	digest := sha256.Sum256(data)
	if hex.EncodeToString(digest[:]) != manifest.Files[accountIQCatalogPath] {
		return nil, errors.New("账号智商测试题库哈希不匹配")
	}
	return decodeAccountIQCatalog(data)
}

func decodeAccountIQCatalog(data []byte) (*AccountIQCatalog, error) {
	var catalog AccountIQCatalog
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&catalog); err != nil {
		return nil, fmt.Errorf("解析账号智商测试题库: %w", err)
	}
	if err := decoder.Decode(&struct{}{}); err != io.EOF {
		return nil, errors.New("账号智商测试题库只能包含一个 JSON 对象")
	}
	if len(catalog.Questions) == 0 || len(catalog.Questions) > accountIQCatalogMaxQuestions {
		return nil, errors.New("账号智商测试题目数量无效")
	}

	seen := make(map[string]bool, len(catalog.Questions))
	for _, question := range catalog.Questions {
		if !accountIQQuestionID.MatchString(question.ID) || strings.TrimSpace(question.Title) == "" || len(question.Title) > 240 {
			return nil, errors.New("账号智商测试题目的 ID 或标题无效")
		}
		if seen[question.ID] {
			return nil, fmt.Errorf("账号智商测试题目 ID 重复: %s", question.ID)
		}
		seen[question.ID] = true
		switch question.Kind {
		case "question":
			if strings.TrimSpace(question.Prompt) == "" || len(question.Prompt) > 8*1024 || len(question.Answer) > 1024 {
				return nil, fmt.Errorf("账号智商测试题目的文本无效: %s", question.ID)
			}
		case "probe", "modeltrace":
			if question.Prompt != "" || question.Answer != "" {
				return nil, fmt.Errorf("账号智商测试探测项不能自定义输入: %s", question.ID)
			}
		default:
			return nil, fmt.Errorf("不支持的账号智商测试题目类型: %s", question.Kind)
		}
	}
	return &catalog, nil
}
