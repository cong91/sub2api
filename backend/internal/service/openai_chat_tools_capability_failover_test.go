//go:build unit

package service

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

func TestChatToolsMappedModelCompatibilityFailover(t *testing.T) {
	gin.SetMode(gin.TestMode)
	for _, stream := range []bool{false, true} {
		t.Run(fmt.Sprintf("stream=%t", stream), func(t *testing.T) {
			body := fmt.Sprintf(`{"model":"public-alias","messages":[{"role":"user","content":"hello"}],"stream":%t,"tools":[{"type":"function","function":{"name":"lookup","parameters":{"type":"object"}}}]}`, stream)
			rec := httptest.NewRecorder()
			c, _ := gin.CreateTestContext(rec)
			c.Request = httptest.NewRequest(http.MethodPost, "/v1/chat/completions", strings.NewReader(body))
			account := forceChatResponsesFallbackAccount()
			account.Credentials["model_mapping"] = map[string]any{"public-alias": "gpt-6.1-sol"}
			upstream := &httpUpstreamRecorder{}
			svc := &OpenAIGatewayService{cfg: rawChatCompletionsTestConfig(), accountRepo: &accountRepoStub{}, httpUpstream: upstream}

			result, err := svc.forwardAsRawChatCompletions(context.Background(), c, account, []byte(body), "")

			require.Nil(t, result)
			var failover *UpstreamFailoverError
			require.ErrorAs(t, err, &failover)
			require.Equal(t, OpenAIResponsesToolsUnsupportedReason, failover.Reason)
			require.True(t, failover.ShouldRetryNextAccount())
			require.False(t, failover.ShouldReportAccountScheduleFailure())
			_, _, healthFailure := classifyOpenAIAPIKeyHealthFailure(failover)
			require.False(t, healthFailure)
			require.False(t, c.Writer.Written())
			require.Empty(t, rec.Body.String())
			require.Empty(t, upstream.requests)
		})
	}
}

func TestChatToolsDirectCallerKeeps400(t *testing.T) {
	gin.SetMode(gin.TestMode)
	body := `{"model":"public-alias","messages":[{"role":"user","content":"hello"}],"functions":[{"name":"lookup","parameters":{"type":"object"}}]}`
	rec := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(rec)
	c.Request = httptest.NewRequest(http.MethodPost, "/v1/chat/completions", strings.NewReader(body))
	account := forceChatResponsesFallbackAccount()
	account.Credentials["model_mapping"] = map[string]any{"public-alias": "gpt-6.1-sol"}
	upstream := &httpUpstreamRecorder{}
	svc := &OpenAIGatewayService{cfg: rawChatCompletionsTestConfig(), httpUpstream: upstream}

	result, err := svc.forwardAsRawChatCompletions(context.Background(), c, account, []byte(body), "")

	require.Nil(t, result)
	var failover *UpstreamFailoverError
	require.Error(t, err)
	require.False(t, errors.As(err, &failover))
	require.Equal(t, http.StatusBadRequest, rec.Code)
	require.Contains(t, rec.Body.String(), "gpt-6.1-sol requires Responses for tool calls")
	require.Empty(t, upstream.requests)
}
