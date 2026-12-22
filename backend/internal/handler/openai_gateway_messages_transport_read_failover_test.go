//go:build unit

package handler

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/Wei-Shaw/sub2api/internal/server/middleware"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

// The request succeeds at the HTTP transport boundary; only reading its body
// fails, after any supplied Responses prelude or semantic content.
type messagesTransportReadFailureBody struct {
	payload *strings.Reader
	failed  atomic.Bool
}

func (b *messagesTransportReadFailureBody) Read(p []byte) (int, error) {
	if b.payload.Len() > 0 {
		return b.payload.Read(p)
	}
	b.failed.Store(true)
	return 0, errors.New("stream error: stream ID 7; INTERNAL_ERROR; received from peer")
}

func (*messagesTransportReadFailureBody) Close() error { return nil }

func newMessagesTransportReadFailoverHandler(t *testing.T, upstream service.HTTPUpstream, keepalive int) *OpenAIGatewayHandler {
	t.Helper()
	cfg := &config.Config{RunMode: config.RunModeSimple}
	cfg.Gateway.MaxAccountSwitches = 3
	cfg.Gateway.StreamKeepaliveInterval = keepalive
	cfg.Security.URLAllowlist.AllowInsecureHTTP = true
	repo := &preContentFailoverAccountRepo{&grokCredentialHandlerRepo{
		accounts: preContentAccounts(2), missingOnGet: map[int64]bool{},
	}}
	billingCache := service.NewBillingCacheService(nil, nil, nil, nil, nil, nil, cfg, nil)
	t.Cleanup(billingCache.Stop)
	gateway := service.NewOpenAIGatewayService(
		repo, nil, nil, nil, nil, nil, nil, cfg, nil, nil,
		service.NewBillingService(cfg, nil), nil, billingCache, upstream,
		&service.DeferredService{}, nil, nil, nil, nil, nil, nil, nil,
	)
	cache := &concurrencyCacheMock{
		acquireUserSlotFn:    func(context.Context, int64, int, string) (bool, error) { return true, nil },
		acquireAccountSlotFn: func(context.Context, int64, int, string) (bool, error) { return true, nil },
	}
	return NewOpenAIGatewayHandler(gateway, service.NewConcurrencyService(cache), billingCache, &service.APIKeyService{}, nil, nil, nil, nil, cfg)
}

func TestOpenAIMessagesHandler_TransportReadFailoverBoundary(t *testing.T) {
	gin.SetMode(gin.TestMode)
	const firstID = "resp_failed_transport_attempt"
	const secondID = "resp_replacement_transport_attempt"
	firstPrelude := strings.ReplaceAll(preContentHandlerCreated, "resp_pc", firstID)
	const firstDelta = `data: {"type":"response.output_text.delta","output_index":0,"content_index":0,"delta":"partial from first account"}` + "\n\n"

	for _, mode := range []struct {
		name      string
		keepalive int
	}{
		{name: "synchronous", keepalive: 0},
		// Select the goroutine reader without timing-dependent keepalive writes.
		{name: "asynchronous", keepalive: 3600},
	} {
		t.Run(mode.name, func(t *testing.T) {
			for _, tc := range []struct {
				name      string
				firstBody string
				replay    bool
			}{
				{name: "before first event switches account", replay: true},
				{name: "held prelude switches account without leaking headers", firstBody: firstPrelude, replay: true},
				{name: "semantic output never replays", firstBody: firstPrelude + firstDelta},
			} {
				t.Run(tc.name, func(t *testing.T) {
					rec := httptest.NewRecorder()
					c, _ := gin.CreateTestContext(rec)
					c.Request = httptest.NewRequest(http.MethodPost, "/v1/messages", strings.NewReader(
						`{"model":"gpt-5.4","max_tokens":32,"messages":[{"role":"user","content":"hello"}],"stream":true}`,
					))
					c.Request.Header.Set("Content-Type", "application/json")
					groupID := int64(9101)
					c.Set(string(middleware.ContextKeyAPIKey), &service.APIKey{
						ID: 9102, GroupID: &groupID,
						User:  &service.User{ID: 9103, Status: service.StatusActive},
						Group: &service.Group{ID: groupID, Platform: service.PlatformOpenAI, Status: service.StatusActive, AllowMessagesDispatch: true},
					})
					c.Set(string(middleware.ContextKeyUser), middleware.AuthSubject{UserID: 9103, Concurrency: 1})
					initialHeaders := http.Header{
						"Content-Type": {"application/json"},
						"Vary":         {"Origin", "Accept-Encoding"},
						"X-Middleware": {"policy-one", "policy-two"},
					}
					for key, values := range initialHeaders {
						c.Writer.Header()[key] = append([]string(nil), values...)
					}

					firstBody := &messagesTransportReadFailureBody{payload: strings.NewReader(tc.firstBody)}
					var attemptedAccounts []int64
					var retryHeaders http.Header
					var retryBody string
					var retryWritten bool
					// Bind outcomes to account identity, not call count: retrying the
					// first account cannot accidentally manufacture a successful stream.
					transport := &preContentFailoverUpstream{}
					transport.respond = func(call int) (*http.Response, error) {
						transport.mu.Lock()
						accountID := transport.hits[call-1]
						transport.mu.Unlock()
						attemptedAccounts = append(attemptedAccounts, accountID)
						if accountID == 9201 {
							resp := preContentSSEResponse(firstBody)
							resp.Header.Set("X-Request-Id", "request-first")
							resp.Header.Set("X-Ratelimit-Remaining-Requests", "0")
							resp.Header.Set("Retry-After", "99")
							resp.Header.Set("Vary", "failed-attempt-policy")
							return resp, nil
						}
						if accountID != 9202 {
							return nil, errors.New("unexpected account")
						}
						retryHeaders = c.Writer.Header().Clone()
						retryBody, retryWritten = rec.Body.String(), c.Writer.Written()
						resp := preContentSSEResponse(io.NopCloser(strings.NewReader(
							strings.ReplaceAll(preContentHandlerSuccess, "resp_pc", secondID),
						)))
						resp.Header.Set("X-Request-Id", "request-second")
						return resp, nil
					}
					h := newMessagesTransportReadFailoverHandler(t, transport, mode.keepalive)
					h.Messages(c)

					body := rec.Body.String()
					require.True(t, firstBody.failed.Load(), "failure must occur while reading a successful HTTP response body")
					require.Equal(t, http.StatusOK, rec.Code, body)
					require.Equal(t, "text/event-stream", rec.Result().Header.Get("Content-Type"))
					require.Equal(t, 1, strings.Count(body, "event: message_start\n"), body)
					require.NotContains(t, body, "stream ID 7")
					require.NotContains(t, body, "INTERNAL_ERROR")
					require.Equal(t, initialHeaders.Values("X-Middleware"), rec.Result().Header.Values("X-Middleware"))

					if tc.replay {
						require.Equal(t, []int64{9201, 9202}, attemptedAccounts, body)
						require.Equal(t, initialHeaders, retryHeaders, "failed-attempt headers must stay private before retry")
						require.Empty(t, retryBody, "a held prelude must not commit the failed stream")
						require.False(t, retryWritten)
						require.Contains(t, body, secondID)
						require.Contains(t, body, "answer from second account")
						require.Contains(t, body, "event: message_stop\n")
						require.NotContains(t, body, firstID)
						require.NotContains(t, body, "event: error\n")
						require.Equal(t, []string{"request-second"}, rec.Result().Header.Values("X-Request-Id"))
						require.Equal(t, initialHeaders.Values("Vary"), rec.Result().Header.Values("Vary"))
						require.Empty(t, rec.Result().Header.Values("X-Ratelimit-Remaining-Requests"))
						require.Empty(t, rec.Result().Header.Values("Retry-After"))
						return
					}

					require.Equal(t, []int64{9201}, attemptedAccounts, body)
					require.Contains(t, body, firstID)
					require.Contains(t, body, "partial from first account")
					require.NotContains(t, body, secondID)
					require.NotContains(t, body, "answer from second account")
					require.NotContains(t, body, "event: message_stop\n")
					requireEndsWithSSEError(t, body)
					require.Contains(t, body, "Upstream stream interrupted")
					require.Equal(t, []string{"request-first"}, rec.Result().Header.Values("X-Request-Id"))
					require.Equal(t, "0", rec.Result().Header.Get("X-Ratelimit-Remaining-Requests"), "committed first-attempt headers must not be rolled back")
				})
			}
		})
	}
}
