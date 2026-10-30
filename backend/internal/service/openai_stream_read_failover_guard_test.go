//go:build unit

package service

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

func TestOpenAIReadFailoverGuardAndErrorMetadata(t *testing.T) {
	gin.SetMode(gin.TestMode)
	c, _ := gin.CreateTestContext(httptest.NewRecorder())
	c.Request = httptest.NewRequest(http.MethodPost, "/v1/chat/completions", nil)
	svc := &OpenAIGatewayService{}
	account := &Account{ID: 1, Platform: PlatformOpenAI}
	headers := http.Header{"X-Request-Id": {"upstream-id"}, "X-Example": {"first"}}

	for _, err := range []error{bufio.ErrTooLong, fmt.Errorf("sse limit: %w", bufio.ErrTooLong), ErrUpstreamResponseBodyTooLarge, context.Canceled, context.DeadlineExceeded} {
		require.Nil(t, svc.newOpenAIUpstreamReadFailoverError(c, account, err, headers))
	}
	cancelled, cancel := context.WithCancel(c.Request.Context())
	cancel()
	c.Request = c.Request.WithContext(cancelled)
	require.Nil(t, svc.newOpenAIUpstreamReadFailoverError(c, account, errors.New("connection reset"), headers))
	c.Request = c.Request.WithContext(context.Background())

	failure := svc.newOpenAIUpstreamReadFailoverError(c, account, errors.New("http2: stream error: stream ID 7; INTERNAL_ERROR"), headers)
	require.NotNil(t, failure)
	require.Equal(t, http.StatusBadGateway, failure.StatusCode)
	require.JSONEq(t, `{"error":{"type":"upstream_error","code":"upstream_http2_stream_error","message":"Upstream HTTP/2 stream failed"}}`, string(failure.ResponseBody))
	require.Equal(t, "upstream-id", failure.ResponseHeaders.Get("X-Request-Id"))
	headers.Set("X-Example", "changed")
	require.Equal(t, "first", failure.ResponseHeaders.Get("X-Example"))
}
