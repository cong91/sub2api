//go:build unit

package service

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/Wei-Shaw/sub2api/internal/pkg/ctxkey"
	"github.com/Wei-Shaw/sub2api/internal/pkg/openai"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"
)

func TestCompactFallbackSkipsNestedEffortUnsupportedAfterCeiling(t *testing.T) {
	gin.SetMode(gin.TestMode)
	for _, passthrough := range []bool{false, true} {
		t.Run(fmt.Sprintf("passthrough=%t", passthrough), func(t *testing.T) {
			body := []byte(`{"model":"gpt-5.4","stream":false,"instructions":"test","input":[{"type":"configuration_update","reasoning":{"effort":"disabled"}},{"type":"message","role":"user","content":"hi"},{"type":"compaction_trigger"}]}`)
			rec := httptest.NewRecorder()
			c, _ := gin.CreateTestContext(rec)
			c.Request = httptest.NewRequest(http.MethodPost, "/v1/responses", strings.NewReader(string(body)))
			c.Request.Header.Set("Content-Type", "application/json")
			c.Request.Header.Set(responsesLiteHeader, "true")
			MarkOpenAINativeCompactionV2(c)
			upstream := &httpUpstreamRecorder{responses: []*http.Response{
				{StatusCode: http.StatusBadRequest, Header: http.Header{"Content-Type": {"application/json"}}, Body: io.NopCloser(strings.NewReader(compactPolicyLiteRejection))},
				{StatusCode: http.StatusOK, Header: http.Header{"Content-Type": {"application/json"}}, Body: io.NopCloser(strings.NewReader(`{"id":"resp_review","status":"completed","model":"gpt-6.3-astra","output":[],"usage":{"input_tokens":1,"output_tokens":1}}`))},
			}}
			svc := &OpenAIGatewayService{cfg: &config.Config{Gateway: config.GatewayConfig{OpenAICompactModel: "gpt-6.3-astra"}}, httpUpstream: upstream}
			account := &Account{ID: 1, Platform: PlatformOpenAI, Type: AccountTypeOAuth, Concurrency: 1, Status: StatusActive, Schedulable: true,
				Credentials: map[string]any{"access_token": "review-fixture-not-a-secret", "chatgpt_account_id": "review-fixture"},
				Extra:       map[string]any{"openai_passthrough": passthrough, "openai_oauth_responses_websockets_v2_mode": OpenAIWSIngressModeOff},
			}
			account.SetUpstreamModelMetadataSnapshot(UpstreamModelMetadataSnapshot{Models: map[string]UpstreamModelMetadata{
				"gpt-5.3-codex": {CodexToolCapabilities: map[string]json.RawMessage{"use_responses_lite": json.RawMessage("true")}},
			}})
			ctx := context.WithValue(context.Background(), ctxkey.Group, &Group{ID: 1, Platform: PlatformOpenAI, Status: StatusActive, Hydrated: true, MaxReasoningEffort: "minimal", MaxReasoningEffortOverLimit: ReasoningEffortOverLimitDowngrade})
			result, err := svc.Forward(ctx, c, account, body)
			require.NoError(t, err)
			require.Len(t, upstream.bodies, 2)
			sent := upstream.bodies[1]
			model := gjson.GetBytes(sent, "model").String()
			require.Equal(t, "gpt-5.3-codex", model)
			effort := gjson.GetBytes(sent, "input.0.reasoning.effort").String()
			t.Logf("outbound=%s; result.UpstreamModel=%s", sent, result.UpstreamModel)
			require.NoError(t, openai.ValidateGPT61ReasoningEffort(model, effort), "outbound active configuration_update effort must be supported by the actual model")
		})
	}
}
