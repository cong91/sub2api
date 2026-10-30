//go:build unit

package service

import (
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"testing/iotest"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/Wei-Shaw/sub2api/internal/pkg/apicompat"
	"github.com/Wei-Shaw/sub2api/internal/util/responseheaders"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

const compatHeaderPartialStream = "event: message_start\n" +
	`data: {"type":"message_start","message":{"id":"msg_headers","type":"message","role":"assistant","content":[],"model":"claude-sonnet-4-6","usage":{"input_tokens":10}}}` + "\n\n"

const compatHeaderSuccessStream = compatHeaderPartialStream +
	"event: message_delta\n" + `data: {"type":"message_delta","delta":{"stop_reason":"end_turn"},"usage":{"output_tokens":1}}` + "\n\n" +
	"event: message_stop\n" + `data: {"type":"message_stop"}` + "\n\n"

func compatHeaderStreamHandlers() map[string]func(*GatewayService, *http.Response, *gin.Context) (*ForwardResult, error) {
	return map[string]func(*GatewayService, *http.Response, *gin.Context) (*ForwardResult, error){
		"chat_completions": func(svc *GatewayService, resp *http.Response, c *gin.Context) (*ForwardResult, error) {
			return svc.handleCCStreamingFromAnthropic(resp, c, "claude-sonnet-4-6", "claude-sonnet-4-6", nil, time.Now())
		},
		"responses": func(svc *GatewayService, resp *http.Response, c *gin.Context) (*ForwardResult, error) {
			return svc.handleResponsesStreamingResponse(resp, c, "claude-sonnet-4-6", "claude-sonnet-4-6", nil, time.Now(), apicompat.ResponsesClientToolMapping{})
		},
	}
}

func TestAnthropicCompatStreaming_ReadFailoverRestoresHeaders(t *testing.T) {
	gin.SetMode(gin.TestMode)
	for name, handle := range compatHeaderStreamHandlers() {
		for reader, interval := range map[string]int{"sync": 0, "async": 1} {
			for initial, headers := range map[string]http.Header{
				"empty": {},
				"policy": {
					"Cache-Control":     {"private", "max-age=0"},
					"Vary":              {"Origin", "Accept-Encoding"},
					"X-Request-Id":      {"gateway-request"},
					"X-Accel-Buffering": {"yes"},
				},
			} {
				for _, outcome := range []string{"retry", "exhausted"} {
					t.Run(name+"/"+reader+"/"+initial+"/"+outcome, func(t *testing.T) {
						rec := httptest.NewRecorder()
						c, _ := gin.CreateTestContext(rec)
						c.Request = httptest.NewRequest(http.MethodPost, "/v1/"+name, nil)
						for key, values := range headers.Clone() {
							c.Writer.Header()[key] = values
						}
						svc := &GatewayService{
							cfg:                  &config.Config{Gateway: config.GatewayConfig{StreamDataIntervalTimeout: interval}},
							responseHeaderFilter: responseheaders.CompileHeaderFilter(config.ResponseHeaderConfig{}),
						}
						resp := &http.Response{
							StatusCode: http.StatusOK,
							Header: http.Header{
								"Content-Type":     {"text/event-stream"},
								"Content-Encoding": {"gzip"},
								"X-Request-Id":     {"failed-attempt"},
								"Retry-After":      {"17"},
								"Vary":             {"X-Failed-Attempt"},
							},
							Body: io.NopCloser(iotest.ErrReader(io.ErrUnexpectedEOF)),
						}

						result, err := handle(svc, resp, c)

						var failoverErr *UpstreamFailoverError
						require.ErrorAs(t, err, &failoverErr)
						require.Nil(t, result)
						require.False(t, c.Writer.Written())
						require.Empty(t, rec.Body.String())
						require.Equal(t, headers, c.Writer.Header(), "a retry must start with the exact pre-attempt headers")
						require.Equal(t, "failed-attempt", failoverErr.ResponseHeaders.Get("X-Request-Id"))
						require.Equal(t, "17", failoverErr.ResponseHeaders.Get("Retry-After"), "rollback must not discard failover metadata")

						if outcome == "retry" {
							resp = &http.Response{
								StatusCode: http.StatusOK,
								Header:     http.Header{"X-Request-Id": {"replacement-attempt"}},
								Body:       io.NopCloser(strings.NewReader(compatHeaderSuccessStream)),
							}
							result, err = handle(svc, resp, c)
							require.NoError(t, err)
							require.NotNil(t, result)
							require.Contains(t, rec.Body.String(), map[string]string{"responses": "response.completed", "chat_completions": "[DONE]"}[name])
							require.Equal(t, "text/event-stream", rec.Result().Header.Get("Content-Type"))
							wantIDs := append(append([]string(nil), headers.Values("X-Request-Id")...), "replacement-attempt")
							require.Equal(t, wantIDs, rec.Result().Header.Values("X-Request-Id"))
						} else {
							if name == "responses" {
								writeResponsesError(c, http.StatusBadGateway, "server_error", "Upstream request failed")
							} else {
								writeGatewayCCError(c, http.StatusBadGateway, "server_error", "Upstream request failed")
							}
							require.Equal(t, http.StatusBadGateway, rec.Code)
							require.Equal(t, "application/json; charset=utf-8", rec.Result().Header.Get("Content-Type"))
							require.JSONEq(t, `{"error":{"`+map[string]string{"responses": "code", "chat_completions": "type"}[name]+`":"server_error","message":"Upstream request failed"}}`, rec.Body.String())
							require.Equal(t, headers.Values("X-Request-Id"), rec.Result().Header.Values("X-Request-Id"))
							require.Equal(t, headers.Values("Cache-Control"), rec.Result().Header.Values("Cache-Control"))
						}
						require.Empty(t, rec.Result().Header.Get("Content-Encoding"))
						require.Empty(t, rec.Result().Header.Get("Retry-After"))
						require.Equal(t, headers.Values("Vary"), rec.Result().Header.Values("Vary"))
					})
				}
			}
		}
	}
}

func TestAnthropicCompatStreaming_ReadErrorAfterCommitKeepsHeaders(t *testing.T) {
	gin.SetMode(gin.TestMode)
	for name, handle := range compatHeaderStreamHandlers() {
		for _, commit := range []string{"preamble", "keepalive", "semantic_output"} {
			t.Run(name+"/"+commit, func(t *testing.T) {
				rec := httptest.NewRecorder()
				c, _ := gin.CreateTestContext(rec)
				c.Request = httptest.NewRequest(http.MethodPost, "/v1/"+name, nil)
				c.Writer.Header().Set("X-Request-Id", "gateway-request")
				stream := ""
				switch commit {
				case "preamble":
					c.Writer.Header().Set("Content-Type", "text/event-stream")
					c.Writer.Flush()
				case "keepalive":
					c.Writer.Header().Set("Content-Type", "text/event-stream")
					_, err := io.WriteString(c.Writer, ": ping\n\n")
					require.NoError(t, err)
					c.Writer.Flush()
				case "semantic_output":
					stream = compatHeaderPartialStream
				}
				svc := &GatewayService{responseHeaderFilter: responseheaders.CompileHeaderFilter(config.ResponseHeaderConfig{})}
				resp := &http.Response{
					StatusCode: http.StatusOK,
					Header:     http.Header{"X-Request-Id": {"committed-attempt"}},
					Body:       io.NopCloser(io.MultiReader(strings.NewReader(stream), iotest.ErrReader(io.ErrUnexpectedEOF))),
				}

				_, err := handle(svc, resp, c)

				var failoverErr *UpstreamFailoverError
				require.Error(t, err)
				require.NotErrorAs(t, err, &failoverErr)
				require.True(t, c.Writer.Written())
				require.Contains(t, rec.Body.String(), map[string]string{"responses": "event: response.failed", "chat_completions": `data: {"error":`}[name])
				require.Equal(t, []string{"gateway-request", "committed-attempt"}, c.Writer.Header().Values("X-Request-Id"), "a committed response must not be rolled back")
				require.Equal(t, "text/event-stream", c.Writer.Header().Get("Content-Type"))
				if commit != "semantic_output" {
					require.Equal(t, []string{"gateway-request"}, rec.Result().Header.Values("X-Request-Id"))
				}
			})
		}
	}
}
