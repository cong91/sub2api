package service

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"
)

func TestOpenAICompactFallbackPreservesOrdinaryForwarding(t *testing.T) {
	gin.SetMode(gin.TestMode)
	for _, passthrough := range []bool{false, true} {
		for _, wire := range []string{"http", "buffered-sse", "streaming-sse"} {
			for _, failure := range []struct{ name, errorJSON string }{
				{"context", `{"code":"context_length_exceeded","message":"context window exceeded"}`},
				{"model", `{"code":"model_not_found","message":"The model gpt-5.4 does not exist"}`},
				{"empty-shell", `null`},
			} {
				t.Run(fmtPolicyCase(passthrough, wire)+"/"+failure.name, func(t *testing.T) {
					stream := wire == "streaming-sse"
					body := []byte(fmt.Sprintf(`{"model":"gpt-5.4","stream":%t,"instructions":"test","input":[{"type":"message","role":"user","content":"hi"},{"type":"compaction_trigger"}]}`, stream))
					c := newOpenAICompactFallbackTestContext(t, "/v1/responses")
					c.Request.Body = io.NopCloser(strings.NewReader(string(body)))
					c.Request.Header.Set("Content-Type", "application/json")
					MarkOpenAINativeCompactionV2(c)
					failed := `{"response":{"status":"failed","error":` + failure.errorJSON + `}}`
					status, contentType := http.StatusBadRequest, "application/json"
					if failure.errorJSON != "null" {
						failed = `{"error":` + failure.errorJSON + `}`
					}
					if wire != "http" {
						status, contentType = http.StatusOK, "text/event-stream"
						failed = "event: response.failed\ndata: " + `{"type":"response.failed","response":{"status":"failed","error":` + failure.errorJSON + `}}` + "\n\n"
					}
					completed := `{"id":"resp_upstream_compact","status":"completed","model":"gpt-5.3-codex","output":[],"usage":{"input_tokens":1,"output_tokens":1}}`
					successType := "application/json"
					if stream {
						successType = "text/event-stream"
						completed = "event: response.completed\ndata: " + `{"type":"response.completed","response":` + completed + "}\n\n"
					}
					upstream := &httpUpstreamRecorder{responses: []*http.Response{
						{StatusCode: status, Header: http.Header{"Content-Type": {contentType}}, Body: io.NopCloser(strings.NewReader(failed))},
						{StatusCode: http.StatusOK, Header: http.Header{"Content-Type": {successType}}, Body: io.NopCloser(strings.NewReader(completed))},
					}}
					svc := &OpenAIGatewayService{cfg: &config.Config{Gateway: config.GatewayConfig{OpenAICompactModel: "gpt-5.3-codex"}}, httpUpstream: upstream}
					account, _ := compactFallbackManagedProxyAccount()
					account.Extra = map[string]any{"openai_passthrough": passthrough, "openai_oauth_responses_websockets_v2_mode": OpenAIWSIngressModeOff}

					result, err := svc.Forward(context.Background(), c, account, body)

					if failure.errorJSON == "null" && wire != "http" {
						// Upstream's SSE readers supply a diagnostic message for an
						// empty terminal, so it is not a blank-message shell eligible
						// for compact retry. Preserve that existing failover path.
						require.Error(t, err)
						require.Len(t, upstream.bodies, 1)
						return
					}
					require.NoError(t, err)
					require.NotNil(t, result)
					require.Equal(t, passthrough, c.GetBool("openai_passthrough"))
					require.Len(t, upstream.bodies, 2)
					require.Equal(t, "gpt-5.3-codex", gjson.GetBytes(upstream.bodies[1], "model").String())
					require.Equal(t, "gpt-5.3-codex", result.UpstreamModel)
					require.True(t, HasCompactionTriggerInInput(upstream.bodies[1]))
					require.Equal(t, upstream.requests[0].URL.Path, upstream.requests[1].URL.Path)
				})
			}
		}
	}
}

func TestOpenAICompactFallbackCandidatesHonorUpstreamGuards(t *testing.T) {
	for _, accountType := range []string{AccountTypeOAuth, AccountTypeSetupToken, AccountTypeAPIKey} {
		for _, source := range []string{"compact mapping", "global", "mapped global", "manifest"} {
			t.Run(accountType+"/"+source, func(t *testing.T) {
				account := &Account{Platform: PlatformOpenAI, Type: accountType, Credentials: map[string]any{}}
				globalModel := ""
				switch source {
				case "compact mapping":
					account.Credentials["compact_model_mapping"] = map[string]any{"gpt-5.4": "gpt-5.5"}
				case "global":
					globalModel = "gpt-5.5"
				case "mapped global":
					globalModel = "compact-alias"
					account.Credentials["model_mapping"] = map[string]any{"compact-alias": "gpt-5.5"}
				case "manifest":
					account.SetUpstreamModelMetadataSnapshot(UpstreamModelMetadataSnapshot{Models: map[string]UpstreamModelMetadata{
						"gpt-5.5": {CodexToolCapabilities: map[string]json.RawMessage{"use_responses_lite": json.RawMessage("true")}},
					}})
				}
				svc := &OpenAIGatewayService{cfg: &config.Config{Gateway: config.GatewayConfig{OpenAICompactModel: globalModel}}}
				require.Empty(t, svc.openAICompactFallbackCandidates(account, "gpt-5.4", "gpt-5.4", false), "retired subscription models and API-key Lite exclusions must apply to every candidate source")
			})
		}
	}
	for _, mapping := range []bool{false, true} {
		t.Run(fmt.Sprintf("deepseek/declared=%t", mapping), func(t *testing.T) {
			account := deepSeekResponsesAccount(nil)
			if mapping {
				account.Credentials["model_mapping"] = map[string]any{"gpt-5.4": "deepseek-v4-pro"}
			}
			svc := &OpenAIGatewayService{cfg: &config.Config{Gateway: config.GatewayConfig{OpenAICompactModel: "gpt-5.4"}}}
			got := svc.openAICompactFallbackCandidates(account, "gpt-5.5", "gpt-5.5", true)
			if mapping {
				require.Equal(t, []string{"deepseek-v4-pro"}, got, "both global and legacy probe must honor ordinary mapping")
			} else {
				require.Empty(t, got, "neither global nor legacy OpenAI probe may leak to foreign platforms")
			}
		})
	}
}
