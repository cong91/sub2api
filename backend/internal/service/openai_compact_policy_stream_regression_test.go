//go:build unit

package service

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/Wei-Shaw/sub2api/internal/pkg/ctxkey"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"
)

type compactPolicyStreamRegressionBody struct {
	io.Reader
	closed bool
}

func (b *compactPolicyStreamRegressionBody) Close() error {
	b.closed = true
	return nil
}

// A pre-output Lite rejection may select a model whose reasoning effort is
// denied locally. That denial must not inherit the rejected attempt's headers,
// lose preexisting multi-value headers, or put JSON into an already-started SSE
// stream. Explicitly disable automatic passthrough to exercise native Forward.
func TestOpenAICompactRetryPolicyDenialStreamHeaders(t *testing.T) {
	gin.SetMode(gin.TestMode)
	for _, path := range []struct {
		name                    string
		passthrough             bool
		streamKeepaliveInterval int
	}{
		{name: "forward"},
		{name: "forward-async", streamKeepaliveInterval: 3600},
		{name: "passthrough", passthrough: true},
		{name: "passthrough-inner-keepalive", passthrough: true, streamKeepaliveInterval: 3600},
	} {
		for _, keepalive := range []string{"none", "uncommitted", "committed"} {
			t.Run(path.name+"/keepalive="+keepalive, func(t *testing.T) {
				body := []byte(`{"model":"gpt-5.5","stream":true,"instructions":"test","reasoning":{"effort":"disabled"},"input":[{"type":"message","role":"user","content":"hi"},{"type":"compaction_trigger"}]}`)
				rec := httptest.NewRecorder()
				c, _ := gin.CreateTestContext(rec)
				c.Request = httptest.NewRequest(http.MethodPost, "/v1/responses", strings.NewReader(string(body)))
				c.Request.Header.Set("Content-Type", "application/json")
				c.Request.Header.Set(responsesLiteHeader, "true")
				MarkOpenAINativeCompactionV2(c)

				original := http.Header{
					"Cache-Control":      {"private", "no-store"},
					"X-Accel-Buffering":  {"yes"},
					"X-Gateway-Policy":   {"policy-a", "policy-b"},
					"X-Request-Id":       {"gateway-id-a", "gateway-id-b"},
					"X-Codex-Turn-State": {"gateway-turn-a", "gateway-turn-b"},
				}
				for key, values := range original {
					for _, value := range values {
						c.Writer.Header().Add(key, value)
					}
				}
				if keepalive != "none" {
					stop := startOpenAISSEKeepalive(c, time.Hour)
					defer stop()
					if keepalive == "committed" {
						require.True(t, keepaliveInstance(t, c).beat())
					}
				}

				failed := "event: response.failed\ndata: " + `{"type":"response.failed","response":{"status":"failed","error":{"code":"unsupported_value","param":"model","message":"This model is not supported when using X-OpenAI-Internal-Codex-Responses-Lite."}}}` + "\n\n"
				first := &compactPolicyStreamRegressionBody{Reader: strings.NewReader(failed)}
				upstream := &httpUpstreamRecorder{responses: []*http.Response{{
					StatusCode: http.StatusOK,
					Header: http.Header{
						"Content-Type":                 {"text/event-stream"},
						"X-Request-Id":                 {"failed-upstream-id"},
						"X-Codex-Turn-State":           {"failed-upstream-turn"},
						"X-Codex-Primary-Used-Percent": {"99"},
					},
					Body: first,
				}}}
				svc := &OpenAIGatewayService{
					cfg: &config.Config{Gateway: config.GatewayConfig{
						OpenAICompactModel:      "gpt-6.3-astra",
						StreamKeepaliveInterval: path.streamKeepaliveInterval,
					}},
					httpUpstream: upstream,
				}
				account := &Account{
					ID: 1, Platform: PlatformOpenAI, Type: AccountTypeOAuth,
					Concurrency: 1, Status: StatusActive, Schedulable: true,
					Credentials: map[string]any{"access_token": "[REDACTED]", "chatgpt_account_id": "[REDACTED]"},
					Extra: map[string]any{
						"openai_passthrough":                        path.passthrough,
						"openai_oauth_responses_websockets_v2_mode": OpenAIWSIngressModeOff,
					},
				}
				ctx := context.WithValue(context.Background(), ctxkey.Group, &Group{
					ID: 1, Platform: PlatformOpenAI, Status: StatusActive, Hydrated: true,
					MaxReasoningEffort: "high", MaxReasoningEffortOverLimit: ReasoningEffortOverLimitDeny,
				})

				result, err := svc.Forward(ctx, c, account, body)

				require.True(t, IsReasoningEffortPolicyDenied(err), "expected retry-model policy denial, got %v", err)
				require.Nil(t, result)
				require.Len(t, upstream.bodies, 1, "denied fallback must not reach upstream")
				require.Equal(t, "gpt-5.5", gjson.GetBytes(upstream.bodies[0], "model").String())
				require.True(t, first.closed, "rejected upstream body must be closed")
				assert.Equal(t, path.passthrough, c.GetBool("openai_passthrough"), "both forwarding implementations must be exercised")

				// Result() captures the headers actually sent on the wire, not the
				// mutable map after an earlier keepalive committed HTTP 200.
				response := rec.Result()
				defer response.Body.Close()
				wire := rec.Body.String()
				if keepalive == "committed" {
					assert.Equal(t, http.StatusOK, response.StatusCode)
					assert.Equal(t, "text/event-stream", response.Header.Get("Content-Type"))
					assert.True(t, strings.HasPrefix(wire, ": keepalive\n\n"))
					assert.Equal(t, 1, strings.Count(wire, "event: response.failed"))
					assert.Contains(t, wire, "permission_error")
					assert.NotContains(t, wire, `{"error":`)
				} else {
					assert.Equal(t, http.StatusForbidden, response.StatusCode)
					assert.Equal(t, "application/json; charset=utf-8", response.Header.Get("Content-Type"))
					assert.True(t, gjson.Valid(wire), "denial must be one valid JSON document: %s", wire)
					assert.Equal(t, "permission_error", gjson.Get(wire, "error.type").String())
					assert.NotContains(t, wire, "event:")
					assert.Empty(t, response.Header.Get("Connection"), "uncommitted SSE headers must be rolled back")
					assert.Equal(t, original.Values("Cache-Control"), response.Header.Values("Cache-Control"))
					assert.Equal(t, original.Values("X-Accel-Buffering"), response.Header.Values("X-Accel-Buffering"))
				}
				for _, key := range []string{"X-Gateway-Policy", "X-Request-Id", "X-Codex-Turn-State"} {
					assert.Equal(t, original.Values(key), response.Header.Values(key), "preexisting %s values must survive", key)
				}
				assert.Empty(t, response.Header.Get("X-Codex-Primary-Used-Percent"), "failed upstream usage headers must not leak")
				assert.NotContains(t, wire, "unsupported_value", "rejected upstream failure must be replaced by the local denial")
				assert.NotContains(t, wire, "X-OpenAI-Internal-Codex-Responses-Lite")
			})
		}
	}
}
