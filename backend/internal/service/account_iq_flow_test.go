//go:build unit

package service

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/base64"
	"io"
	"net/http"
	"testing"

	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"
)

type accountIQFlowAccountRepo struct {
	AccountRepository
	account *Account
}

func (r *accountIQFlowAccountRepo) GetByID(_ context.Context, id int64) (*Account, error) {
	if r.account.ID != id {
		panic("IQ test attempted to select a different account")
	}
	return r.account, nil
}

func TestAccountIQTestUsesInstalledQuestionAndSelectedAccount(t *testing.T) {
	ctx := context.Background()
	cfg := testPluginConfig(t.TempDir(), false)
	pub, key, err := ed25519.GenerateKey(rand.Reader)
	require.NoError(t, err)
	cfg.Plugins.TrustedPublishers["local-test"] = base64.StdEncoding.EncodeToString(pub)
	repo := &accountIQTestRepository{}
	manager := NewPluginManager(repo, pluginTokenEncryptor{}, cfg, PluginHostInfo{Version: "0.1.179"}, nil)
	const questions = `{"questions":[{"id":"candy","title":"糖果","kind":"question","prompt":"What is 2 + 2?","answer":"4"}]}`
	repo.installation, err = manager.installer.Install(ctx, bytes.NewReader(accountIQFixtureArchive(t, questions, key)), nil)
	require.NoError(t, err)
	repo.installation.ID = 3

	const accountID = 81
	accountRepo := &accountIQFlowAccountRepo{account: &Account{
		ID: accountID, Platform: PlatformOpenAI, Type: AccountTypeOAuth, Concurrency: 1,
		Credentials: map[string]any{"access_token": "test-token"},
	}}
	upstream := &queuedHTTPUpstream{responses: []*http.Response{newJSONResponse(http.StatusOK,
		"data: {\"type\":\"response.output_text.delta\",\"delta\":\"4\"}\n\ndata: {\"type\":\"response.completed\"}\n\n",
	)}}
	service := &AccountTestService{pluginManager: manager, accountRepo: accountRepo, httpUpstream: upstream}

	_, err = service.RunAccountIQTest(ctx, accountID, "candy", "gpt-5.4", "high")
	require.ErrorContains(t, err, "未启用")
	require.Empty(t, upstream.requests)
	_, err = manager.Enable(ctx, 3, true, 100)
	require.NoError(t, err)

	result, err := service.RunAccountIQTest(ctx, accountID, "candy", "gpt-5.4", "high")
	require.NoError(t, err)
	require.Empty(t, result.Error)
	require.Equal(t, "4", result.Output)
	require.NotNil(t, result.Correct)
	require.True(t, *result.Correct)
	require.Len(t, upstream.requests, 1)
	req := upstream.requests[0]
	wire, err := io.ReadAll(req.Body)
	require.NoError(t, err)
	require.Equal(t, "What is 2 + 2?", gjson.GetBytes(wire, "input.0.content.0.text").String())
	require.Equal(t, "high", gjson.GetBytes(wire, "reasoning.effort").String())
	require.Equal(t, "Bearer test-token", req.Header.Get("Authorization"))
}
