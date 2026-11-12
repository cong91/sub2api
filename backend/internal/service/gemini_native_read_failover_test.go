//go:build unit

package service

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"
)

func TestGeminiForwardNative_CollectedStreamReadFailures(t *testing.T) {
	gin.SetMode(gin.TestMode)

	for _, tc := range []struct {
		name     string
		gateway  config.GatewayConfig
		body     io.Reader
		failover bool
	}{
		{
			name:    "line limit preserves Google error",
			gateway: config.GatewayConfig{MaxLineSize: 32},
			body:    strings.NewReader("data: " + strings.Repeat("x", 64)),
		},
		{
			name:    "event byte limit preserves Google error",
			gateway: config.GatewayConfig{MaxLineSize: 1024, SSEEventMaxBytes: 32},
			body:    strings.NewReader(strings.Repeat(": "+strings.Repeat("x", 20)+"\n", 2)),
		},
		{
			name:    "event line limit preserves Google error",
			gateway: config.GatewayConfig{SSEEventMaxLines: 2},
			body:    strings.NewReader(strings.Repeat(": ping\n", 3)),
		},
		{
			name:     "transport read failure remains retryable",
			body:     &errAfterReader{data: strings.NewReader(""), err: errors.New("stream ID 33; INTERNAL_ERROR")},
			failover: true,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			upstream := &geminiCompatHTTPUpstreamStub{response: &http.Response{
				StatusCode: http.StatusOK,
				Header:     http.Header{"Content-Type": []string{"text/event-stream"}},
				Body:       io.NopCloser(tc.body),
			}}
			svc := &GeminiMessagesCompatService{
				tokenProvider: &GeminiTokenProvider{},
				httpUpstream:  upstream,
				cfg:           &config.Config{Gateway: tc.gateway},
			}
			account := &Account{
				ID:       1,
				Platform: PlatformGemini,
				Type:     AccountTypeOAuth,
				Credentials: map[string]any{
					"access_token": "test-token",
					"project_id":   "test-project",
				},
			}
			rec := httptest.NewRecorder()
			c, _ := gin.CreateTestContext(rec)
			body := []byte(`{"contents":[{"role":"user","parts":[{"text":"hi"}]}]}`)
			c.Request = httptest.NewRequest(http.MethodPost, "/v1beta/models/gemini-2.5-flash:generateContent", nil)

			result, err := svc.ForwardNative(c.Request.Context(), c, account, "gemini-2.5-flash", "generateContent", false, body)
			require.Nil(t, result)
			require.Error(t, err)
			require.Equal(t, 1, upstream.calls)
			require.Equal(t, "/v1internal:streamGenerateContent", upstream.lastReq.URL.Path)
			var failover *UpstreamFailoverError
			if tc.failover {
				require.ErrorAs(t, err, &failover)
				require.Equal(t, http.StatusBadGateway, failover.StatusCode)
				require.True(t, failover.RetryableOnSameAccount)
				require.NotContains(t, string(failover.ResponseBody), "stream ID 33")
				require.Empty(t, rec.Body.String())
				require.False(t, c.Writer.Written())
				require.False(t, IsResponseCommitted(c))
				return
			}
			require.NotErrorAs(t, err, &failover)
			require.Equal(t, http.StatusBadGateway, rec.Code)
			require.True(t, c.Writer.Written())
			require.True(t, IsResponseCommitted(c))
			require.Contains(t, rec.Header().Get("Content-Type"), "application/json")
			require.JSONEq(t, `{"error":{"code":502,"message":"Failed to read upstream stream","status":"INTERNAL"}}`, rec.Body.String())
		})
	}
}

func TestGeminiNativeReadFailoverBoundary(t *testing.T) {
	gin.SetMode(gin.TestMode)
	readErr := errors.New("read tcp 10.0.0.1:1234->52.1.2.3:443: stream ID 33; INTERNAL_ERROR")
	for _, tc := range []struct {
		name     string
		stream   bool
		prefix   string
		cancel   bool
		failover bool
	}{
		{name: "buffered before output", failover: true},
		{name: "buffered partial body", prefix: `{"candidates":[{"content":{"parts":[{"text":"partial"}]}}]}`, failover: true},
		{name: "stream before output", stream: true, failover: true},
		{name: "stream after semantic output", stream: true, prefix: "data: {\"candidates\":[{\"content\":{\"parts\":[{\"text\":\"hello\"}]}}]}\n\n"},
		{name: "stream after committed keepalive", stream: true, prefix: ": ping\n\n"},
		{name: "buffered canceled", cancel: true},
		{name: "stream canceled", stream: true, cancel: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rec := httptest.NewRecorder()
			c, _ := gin.CreateTestContext(rec)
			ctx := context.Background()
			if tc.cancel {
				var cancel context.CancelFunc
				ctx, cancel = context.WithCancel(ctx)
				cancel()
			}
			c.Request = httptest.NewRequest(http.MethodPost, "/v1beta/models/gemini:streamGenerateContent", nil).WithContext(ctx)
			resp := &http.Response{
				StatusCode: http.StatusOK,
				Header:     http.Header{"X-Request-Id": []string{"gemini-read-boundary"}},
				Body:       io.NopCloser(&errAfterReader{data: strings.NewReader(tc.prefix), err: readErr}),
			}
			svc := &GeminiMessagesCompatService{}
			var err error
			if tc.stream {
				_, err = svc.handleNativeStreamingResponse(c, resp, time.Now(), false, &Account{ID: 1}, "gemini-read-boundary", nil)
			} else {
				_, err = svc.handleNativeNonStreamingResponse(c, resp, false, &Account{ID: 1}, "gemini-read-boundary")
			}
			var failover *UpstreamFailoverError
			if tc.failover {
				require.ErrorAs(t, err, &failover)
				require.Equal(t, http.StatusBadGateway, failover.StatusCode)
				require.True(t, failover.RetryableOnSameAccount)
				require.Equal(t, "gemini-read-boundary", failover.ResponseHeaders.Get("x-request-id"))
				require.Equal(t, "UNAVAILABLE", gjson.GetBytes(failover.ResponseBody, "error.status").String())
				require.NotContains(t, string(failover.ResponseBody), "stream ID 33")
				require.Empty(t, rec.Body.String())
				require.False(t, c.Writer.Written())
			} else {
				require.Error(t, err)
				require.NotErrorAs(t, err, &failover)
			}
		})
	}
}
