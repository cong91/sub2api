//go:build unit

package service

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/Wei-Shaw/sub2api/internal/pkg/ctxkey"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"
)

// Candidate validation must observe the post-ceiling body, but policy errors
// must still reach the forwarding loop rather than select another candidate.
func TestOpenAICompactRetryPostCeilingCandidate(t *testing.T) {
	gin.SetMode(gin.TestMode)
	for _, passthrough := range []bool{false, true} {
		for _, wire := range []string{"http", "buffered-sse", "streaming-sse"} {
			for _, tc := range []struct {
				name        string
				effort      string
				max         string
				mode        string
				alternative bool
				wantModel   string
				wantEffort  string
				wantDenied  bool
			}{
				{name: "skip-invalid-downgrade", effort: "disabled", max: "minimal", mode: "downgrade", alternative: true, wantModel: "gpt-5.3-codex", wantEffort: "disabled"},
				{name: "invalid-downgrade-exhausted", effort: "disabled", max: "minimal", mode: "downgrade"},
				{name: "deny-does-not-skip-to-alternative", effort: "disabled", max: "minimal", mode: "deny", alternative: true, wantDenied: true},
				{name: "supported-downgrade", effort: "disabled", max: "high", mode: "downgrade", alternative: true, wantModel: "gpt-6.3-astra", wantEffort: "high"},
				{name: "no-ceiling", effort: "disabled", wantModel: "gpt-6.3-astra", wantEffort: "disabled"},
				{name: "unsupported-before-ceiling-still-skipped", effort: "minimal", max: "minimal", mode: "deny", alternative: true, wantModel: "gpt-5.3-codex", wantEffort: "minimal"},
			} {
				t.Run(fmtPolicyCase(passthrough, wire)+"/"+tc.name, func(t *testing.T) {
					stream := wire == "streaming-sse"
					// Unlike gpt-5.5, this initial model does not enable the legacy
					// probe, making candidate exhaustion explicit and deterministic.
					body := []byte(fmt.Sprintf(`{"model":"gpt-5.4","stream":%t,"instructions":"test","reasoning":{"effort":%q},"input":[{"type":"message","role":"user","content":"hi"},{"type":"compaction_trigger"}]}`, stream, tc.effort))
					rec := httptest.NewRecorder()
					c, _ := gin.CreateTestContext(rec)
					c.Request = httptest.NewRequest(http.MethodPost, "/v1/responses", strings.NewReader(string(body)))
					c.Request.Header.Set("Content-Type", "application/json")
					c.Request.Header.Set(responsesLiteHeader, "true")
					MarkOpenAINativeCompactionV2(c)
					c.Writer.Header().Add("X-Gateway-Policy", "first")
					c.Writer.Header().Add("X-Gateway-Policy", "second")

					failed := compactPolicyLiteRejection
					status, contentType := http.StatusBadRequest, "application/json"
					if wire != "http" {
						status, contentType = http.StatusOK, "text/event-stream"
						failed = "event: response.failed\ndata: " + `{"type":"response.failed","response":{"status":"failed","error":{"code":"unsupported_value","param":"model","message":"This model is not supported when using X-OpenAI-Internal-Codex-Responses-Lite."}}}` + "\n\n"
					}
					first := &passthroughCloseTrackingReadCloser{Reader: strings.NewReader(failed)}
					completed := fmt.Sprintf(`{"id":"resp_ceiling","status":"completed","model":%q,"output":[],"usage":{"input_tokens":1,"output_tokens":1}}`, tc.wantModel)
					successType := "application/json"
					if stream {
						successType = "text/event-stream"
						completed = "event: response.completed\ndata: " + `{"type":"response.completed","response":` + completed + "}\n\n"
					}
					upstream := &httpUpstreamRecorder{responses: []*http.Response{
						{StatusCode: status, Header: http.Header{"Content-Type": {contentType}, "X-Codex-Primary-Used-Percent": {"99"}}, Body: first},
						{StatusCode: http.StatusOK, Header: http.Header{"Content-Type": {successType}}, Body: io.NopCloser(strings.NewReader(completed))},
					}}
					svc := &OpenAIGatewayService{
						cfg:          &config.Config{Gateway: config.GatewayConfig{OpenAICompactModel: "gpt-6.3-astra"}},
						httpUpstream: upstream,
					}
					account := &Account{
						ID: 1, Platform: PlatformOpenAI, Type: AccountTypeOAuth, Concurrency: 1,
						Status: StatusActive, Schedulable: true,
						Credentials: map[string]any{"access_token": "[REDACTED]", "chatgpt_account_id": "[REDACTED]"},
						Extra: map[string]any{
							"openai_passthrough":                        passthrough,
							"openai_oauth_responses_websockets_v2_mode": OpenAIWSIngressModeOff,
						},
					}
					if tc.alternative {
						account.SetUpstreamModelMetadataSnapshot(UpstreamModelMetadataSnapshot{Models: map[string]UpstreamModelMetadata{
							"gpt-5.3-codex": {CodexToolCapabilities: map[string]json.RawMessage{"use_responses_lite": json.RawMessage("true")}},
						}})
					}
					ctx := context.WithValue(context.Background(), ctxkey.Group, &Group{
						ID: 1, Platform: PlatformOpenAI, Status: StatusActive, Hydrated: true,
						MaxReasoningEffort: tc.max, MaxReasoningEffortOverLimit: tc.mode,
						// This mapping would corrupt a supported downgrade if the retry
						// re-applied mappings instead of only enforcing the ceiling.
						ReasoningEffortMappings: []ReasoningEffortMapping{{From: "high", To: "low"}},
					})

					result, err := svc.Forward(ctx, c, account, body)

					require.Equal(t, passthrough, c.GetBool("openai_passthrough"), "exercise both forwarding implementations")
					require.True(t, first.closed)
					require.Equal(t, []string{"first", "second"}, rec.Header().Values("X-Gateway-Policy"))
					require.NotEmpty(t, upstream.bodies)
					require.Equal(t, "gpt-5.4", gjson.GetBytes(upstream.bodies[0], "model").String())
					for _, outbound := range upstream.bodies {
						if gjson.GetBytes(outbound, "model").String() == "gpt-6.3-astra" {
							require.NotEqual(t, "minimal", gjson.GetBytes(outbound, "reasoning.effort").String(), "must not transmit locally incompatible GPT-6.3 effort")
						}
					}
					if tc.wantDenied {
						require.True(t, IsReasoningEffortPolicyDenied(err), "got %v", err)
						var denied *ReasoningEffortOverLimitError
						require.ErrorAs(t, err, &denied)
						require.Equal(t, "disabled", denied.Requested)
						require.Equal(t, "minimal", denied.Max)
						require.Nil(t, result)
						require.Len(t, upstream.bodies, 1, "deny must not transmit a fallback or try the alternative")
						require.Equal(t, http.StatusForbidden, rec.Code)
						require.Equal(t, "application/json; charset=utf-8", rec.Header().Get("Content-Type"))
						require.Equal(t, "permission_error", gjson.Get(rec.Body.String(), "error.type").String())
						require.Empty(t, rec.Header().Get("X-Codex-Primary-Used-Percent"))
						return
					}
					if tc.wantModel == "" {
						require.Error(t, err)
						require.False(t, IsReasoningEffortPolicyDenied(err))
						require.Nil(t, result)
						require.Len(t, upstream.bodies, 1, "locally incompatible candidate must not be transmitted")
						var signal *openAICompactFallbackSignal
						if !passthrough && wire == "buffered-sse" {
							// Native buffered SSE exhaustion already returns the signal
							// to its caller without committing; keep that contract.
							require.ErrorAs(t, err, &signal)
							require.False(t, c.Writer.Written())
							require.Empty(t, rec.Body.String())
							require.JSONEq(t, strings.TrimSpace(strings.TrimPrefix(failed, "event: response.failed\ndata: ")), string(signal.payload))
						} else {
							require.False(t, errors.As(err, &signal))
							require.Equal(t, http.StatusBadRequest, rec.Code)
							if passthrough {
								require.JSONEq(t, `{"error":{"type":"upstream_error","message":"Upstream request failed"}}`, rec.Body.String())
							} else {
								require.JSONEq(t, `{"error":{"type":"invalid_request_error","code":"unsupported_value","param":"model","message":"This model is not supported when using X-OpenAI-Internal-Codex-Responses-Lite."}}`, rec.Body.String())
							}
						}
						return
					}
					require.NoError(t, err)
					require.NotNil(t, result)
					require.Len(t, upstream.bodies, 2)
					require.Equal(t, tc.wantModel, gjson.GetBytes(upstream.bodies[1], "model").String())
					wantEffort := tc.wantEffort
					if !passthrough && tc.effort == "minimal" {
						// Native forwarding already normalizes minimal to none on
						// the original model; passthrough keeps the client spelling.
						wantEffort = "none"
					}
					require.Equal(t, wantEffort, gjson.GetBytes(upstream.bodies[1], "reasoning.effort").String())
					require.True(t, HasCompactionTriggerInInput(upstream.bodies[1]))
					require.Equal(t, upstream.requests[0].URL.Path, upstream.requests[1].URL.Path)
					require.Equal(t, "true", upstream.requests[1].Header.Get(responsesLiteHeader))
					require.Equal(t, tc.wantModel, result.UpstreamModel)
					require.Equal(t, "gpt-5.4", result.Model)
					if !passthrough {
						require.Equal(t, "gpt-5.4", result.BillingModel)
					}
					if tc.wantEffort == "high" {
						require.NotNil(t, result.ReasoningEffort)
						require.Equal(t, "high", *result.ReasoningEffort, "billing metadata must observe the actual ceiling downgrade")
					}
					require.Empty(t, rec.Header().Get("X-Codex-Primary-Used-Percent"))
					require.NotContains(t, rec.Body.String(), "unsupported_value")
				})
			}
		}
	}
}
