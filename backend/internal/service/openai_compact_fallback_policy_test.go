package service

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/Wei-Shaw/sub2api/internal/pkg/ctxkey"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"
)

const compactPolicyLiteRejection = `{"error":{"code":"unsupported_value","param":"model","message":"This model is not supported when using X-OpenAI-Internal-Codex-Responses-Lite."}}`

func TestCompactFallbackSkipsIncompatibleCandidate(t *testing.T) {
	gin.SetMode(gin.TestMode)
	svc := &OpenAIGatewayService{cfg: &config.Config{Gateway: config.GatewayConfig{OpenAICompactModel: "gpt-6.3-astra"}}}
	account := &Account{Platform: PlatformOpenAI, Type: AccountTypeOAuth}
	account.SetUpstreamModelMetadataSnapshot(UpstreamModelMetadataSnapshot{Models: map[string]UpstreamModelMetadata{
		"gpt-5.4": {CodexToolCapabilities: map[string]json.RawMessage{"use_responses_lite": json.RawMessage("true")}},
	}})
	c := newOpenAICompactFallbackTestContext(t, "/v1/responses")
	MarkOpenAINativeCompactionV2(c)
	body := []byte(`{"model":"gpt-5.5","reasoning":{"effort":"minimal"},"input":[{"type":"compaction_trigger"}]}`)
	retryBody, model, retry := svc.prepareOpenAICompactFallbackRetryWithState(c, context.Background(), account, "gpt-5.5", body, http.StatusBadRequest, compactPolicyLiteRejection, []byte(compactPolicyLiteRejection), newOpenAICompactFallbackState())
	require.True(t, retry)
	require.Equal(t, "gpt-5.4", model)
	require.Equal(t, "minimal", gjson.GetBytes(retryBody, "reasoning.effort").String())
}

func TestCompactFallbackEnforcesPersistentCeiling(t *testing.T) {
	gin.SetMode(gin.TestMode)
	for _, passthrough := range []bool{false, true} {
		for _, mode := range []string{ReasoningEffortOverLimitDeny, ReasoningEffortOverLimitDowngrade} {
			t.Run(fmtPolicyCase(passthrough, mode), func(t *testing.T) {
				body := []byte(`{"model":"gpt-5.5","stream":false,"instructions":"test","reasoning":{"effort":"disabled"},"input":[{"type":"message","role":"user","content":"hi"},{"type":"compaction_trigger"}]}`)
				c := newOpenAICompactFallbackTestContext(t, "/v1/responses")
				c.Request.Body = io.NopCloser(strings.NewReader(string(body)))
				c.Request.Header.Set("Content-Type", "application/json")
				c.Request.Header.Set(responsesLiteHeader, "true")
				MarkOpenAINativeCompactionV2(c)
				upstream := &httpUpstreamRecorder{responses: []*http.Response{
					{StatusCode: http.StatusBadRequest, Header: http.Header{"Content-Type": []string{"application/json"}}, Body: io.NopCloser(strings.NewReader(compactPolicyLiteRejection))},
					{StatusCode: http.StatusOK, Header: http.Header{"Content-Type": []string{"application/json"}}, Body: io.NopCloser(strings.NewReader(`{"id":"resp_test","status":"completed","model":"gpt-6.3-astra","output":[],"usage":{"input_tokens":1,"output_tokens":1}}`))},
				}}
				svc := &OpenAIGatewayService{cfg: &config.Config{Gateway: config.GatewayConfig{OpenAICompactModel: "gpt-6.3-astra"}}, httpUpstream: upstream}
				account := &Account{ID: 1, Name: "test", Platform: PlatformOpenAI, Type: AccountTypeOAuth, Concurrency: 1, Status: StatusActive, Schedulable: true, Credentials: map[string]any{"access_token": "[REDACTED]", "chatgpt_account_id": "[REDACTED]"}, Extra: map[string]any{"openai_passthrough": passthrough, "openai_oauth_responses_websockets_v2_mode": OpenAIWSIngressModeOff}}
				ctx := context.WithValue(context.Background(), ctxkey.Group, &Group{ID: 1, Platform: PlatformOpenAI, Status: StatusActive, Hydrated: true, MaxReasoningEffort: "high", MaxReasoningEffortOverLimit: mode})
				var err error
				if passthrough {
					_, err = svc.forwardOpenAIPassthrough(ctx, c, account, body, body, "gpt-5.5", false, nil, false, time.Now())
				} else {
					_, err = svc.Forward(ctx, c, account, body)
				}
				if mode == ReasoningEffortOverLimitDeny {
					require.True(t, IsReasoningEffortPolicyDenied(err), "got error: %v", err)
					require.Len(t, upstream.bodies, 1)
					return
				}
				require.NoError(t, err)
				require.Len(t, upstream.bodies, 2)
				require.Equal(t, "gpt-6.3-astra", gjson.GetBytes(upstream.bodies[1], "model").String())
				require.Equal(t, "high", gjson.GetBytes(upstream.bodies[1], "reasoning.effort").String())
			})
		}
	}
}

func fmtPolicyCase(passthrough bool, mode string) string {
	if passthrough {
		return "passthrough/" + mode
	}
	return "forward/" + mode
}
