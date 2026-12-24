//go:build unit

package handler

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"
)

func chatToolsCompatibilityRequest(stream bool) string {
	return fmt.Sprintf(`{"model":"public-alias","messages":[{"role":"user","content":"hello"}],"stream":%t,"tools":[{"type":"function","function":{"name":"lookup","parameters":{"type":"object"}}}]}`, stream)
}

func newChatToolsCompatibilityContext(t *testing.T, body string) (*gin.Context, *httptest.ResponseRecorder) {
	t.Helper()
	c, rec := newAstraProFailoverContext(t, body)
	c.Request = httptest.NewRequest(http.MethodPost, "/v1/chat/completions", strings.NewReader(body))
	c.Request.Header.Set("Content-Type", "application/json")
	return c, rec
}

// The Chat -> Responses bridge always asks upstream for SSE, even when the
// downstream caller requests a buffered Chat response.
func chatToolsCompatibilitySuccess(_ bool) *http.Response {
	body := "event: response.created\ndata: {\"type\":\"response.created\",\"response\":{\"id\":\"resp_tools\",\"status\":\"in_progress\"}}\n\n" +
		"event: response.output_item.added\ndata: {\"type\":\"response.output_item.added\",\"output_index\":0,\"item\":{\"id\":\"fc_lookup\",\"type\":\"function_call\",\"call_id\":\"call_lookup\",\"name\":\"lookup\",\"arguments\":\"\",\"status\":\"in_progress\"}}\n\n" +
		"event: response.function_call_arguments.delta\ndata: {\"type\":\"response.function_call_arguments.delta\",\"item_id\":\"fc_lookup\",\"output_index\":0,\"delta\":\"{}\"}\n\n" +
		"event: response.output_item.done\ndata: {\"type\":\"response.output_item.done\",\"output_index\":0,\"item\":{\"id\":\"fc_lookup\",\"type\":\"function_call\",\"call_id\":\"call_lookup\",\"name\":\"lookup\",\"arguments\":\"{}\",\"status\":\"completed\"}}\n\n" +
		"event: response.completed\ndata: {\"type\":\"response.completed\",\"response\":" + solToolsTestResponse + "}\n\n"
	return &http.Response{StatusCode: http.StatusOK, Header: http.Header{"Content-Type": []string{"text/event-stream"}}, Body: io.NopCloser(strings.NewReader(body))}
}

func assertChatToolsCompatibilityNoPenalty(t *testing.T, c *gin.Context, repo *grokCredentialHandlerRepo, before []byte) {
	t.Helper()
	repo.mu.Lock()
	after, err := json.Marshal(repo.accounts)
	errors := append([]int64(nil), repo.setErrorIDs...)
	temporary := append([]int64(nil), repo.setTempIDs...)
	rateLimited := append([]int64(nil), repo.rateLimitIDs...)
	extraUpdates := append([]int64(nil), repo.updateExtraIDs...)
	repo.mu.Unlock()
	require.NoError(t, err)
	require.Empty(t, errors)
	require.Empty(t, temporary)
	require.Empty(t, rateLimited)
	require.Empty(t, extraUpdates)
	require.JSONEq(t, string(before), string(after), "request incompatibility must not change account health, mapping or capability state")
	_, hasUpstreamStatus := c.Get(service.OpsUpstreamStatusCodeKey)
	require.False(t, hasUpstreamStatus, "local compatibility rejection is not an upstream HTTP failure")
	_, hasUpstreamErrors := c.Get(service.OpsUpstreamErrorsKey)
	require.False(t, hasUpstreamErrors, "local rejection must not create upstream failure events")
}

// Exercise the real selector, per-account mapping, protocol routing, converter,
// and handler retry loop. Only the repository and HTTP transport are fixtures.
func TestOpenAIChatToolsCompatibilityFailover_SwitchesMappedAccount(t *testing.T) {
	gin.SetMode(gin.TestMode)
	for _, stream := range []bool{false, true} {
		t.Run(fmt.Sprintf("stream=%t", stream), func(t *testing.T) {
			accounts := solToolsTestAccounts(false, true)
			before, err := json.Marshal(accounts)
			require.NoError(t, err)
			upstream := newAstraProCapturedUpstream(chatToolsCompatibilitySuccess(stream), chatToolsCompatibilityRawSuccess())
			h, repo := newSolToolsFailoverHandler(t, accounts, upstream)
			c, rec := newChatToolsCompatibilityContext(t, chatToolsCompatibilityRequest(stream))

			h.ChatCompletions(c)

			urls, accountIDs, bodies := upstream.snapshot()
			require.Equal(t, http.StatusOK, rec.Code, "a locally incompatible first account must not terminate the request: %s", rec.Body.String())
			require.Equal(t, []int64{2}, accountIDs, "Chat-only account 1 must be skipped locally, not sent an upstream request")
			require.Equal(t, []string{"https://upstream.example/v1/responses"}, urls)
			require.Len(t, bodies, 1)
			require.Equal(t, "gpt-6.1-sol", gjson.GetBytes(bodies[0], "model").String())
			require.Equal(t, "lookup", gjson.GetBytes(bodies[0], "tools.0.name").String(), "retry must preserve and convert the client's tool")
			require.Contains(t, rec.Body.String(), "lookup")
			require.NotContains(t, rec.Body.String(), "invalid_request_error")
			require.NotContains(t, rec.Body.String(), "only supports Chat Completions")
			require.Equal(t, 2, repo.selectorCalls(), "prove a real account reselection, not scheduler prefiltering")
			assertChatToolsCompatibilityNoPenalty(t, c, repo, before)

			// Account 1 is still eligible on a later, compatible request. A retry
			// exclusion must never escape the request that discovered the mismatch.
			next, nextRec := newChatToolsCompatibilityContext(t, `{"model":"public-alias","messages":[{"role":"user","content":"hello"}]}`)
			h.ChatCompletions(next)
			urls, accountIDs, _ = upstream.snapshot()
			require.Equal(t, http.StatusOK, nextRec.Code, nextRec.Body.String())
			require.Equal(t, []int64{2, 1}, accountIDs)
			require.Equal(t, "https://upstream.example/v1/chat/completions", urls[1])
			require.Equal(t, "ok", gjson.GetBytes(nextRec.Body.Bytes(), "choices.0.message.content").String())
			require.Equal(t, 3, repo.selectorCalls())
			assertChatToolsCompatibilityNoPenalty(t, next, repo, before)
		})
	}
}

func chatToolsCompatibilityRawSuccess() *http.Response {
	return &http.Response{
		StatusCode: http.StatusOK, Header: http.Header{"Content-Type": []string{"application/json"}},
		Body: io.NopCloser(strings.NewReader(`{"id":"chat_compatible","object":"chat.completion","model":"gpt-6.1-sol","choices":[{"message":{"role":"assistant","content":"ok"},"finish_reason":"stop"}],"usage":{"prompt_tokens":1,"completion_tokens":1}}`)),
	}
}

func TestOpenAIChatToolsCompatibilityFailover_PreservesUpstreamFailure(t *testing.T) {
	gin.SetMode(gin.TestMode)
	for _, upstreamFailure := range []struct {
		status         int
		body           string
		wantStatus     int
		wantType       string
		wantMessage    string
		wantRetryAfter string
	}{
		{
			status:     http.StatusTooManyRequests,
			body:       `{"error":{"type":"rate_limit_error","message":"request rate exceeded"}}`,
			wantStatus: http.StatusTooManyRequests, wantType: "rate_limit_error",
			wantMessage: "Upstream rate limit exceeded, please retry later", wantRetryAfter: "17",
		},
		{
			status:     http.StatusServiceUnavailable,
			body:       `{"error":{"type":"server_error","message":"provider maintenance"}}`,
			wantStatus: http.StatusBadGateway, wantType: "upstream_error",
			wantMessage: "Upstream service temporarily unavailable",
		},
	} {
		for _, compatibilityFirst := range []bool{false, true} {
			for _, termination := range []struct {
				name           string
				maxSwitches    int
				wantSelections int
			}{
				{name: "accounts_exhausted", maxSwitches: 10, wantSelections: 3},
				{name: "switch_budget_exhausted", maxSwitches: 1, wantSelections: 2},
			} {
				for _, stream := range []bool{false, true} {
					t.Run(fmt.Sprintf("status=%d/compatibility_first=%t/%s/stream=%t", upstreamFailure.status, compatibilityFirst, termination.name, stream), func(t *testing.T) {
						// Only the Responses-capable account reaches the provider; the
						// other account rejects this tool request locally after mapping.
						accounts := solToolsTestAccounts(!compatibilityFirst, compatibilityFirst)
						before, err := json.Marshal(accounts)
						require.NoError(t, err)
						upstream := newAstraProCapturedUpstream(&http.Response{
							StatusCode: upstreamFailure.status,
							Header:     http.Header{"Content-Type": []string{"application/json"}, "Retry-After": []string{"17"}},
							Body:       io.NopCloser(strings.NewReader(upstreamFailure.body)),
						})
						h, repo := newSolToolsFailoverHandler(t, accounts, upstream)
						h.maxAccountSwitches = termination.maxSwitches
						c, rec := newChatToolsCompatibilityContext(t, chatToolsCompatibilityRequest(stream))

						h.ChatCompletions(c)

						upstreamAccountID := int64(1)
						if compatibilityFirst {
							upstreamAccountID = 2
						}
						urls, accountIDs, bodies := upstream.snapshot()
						require.Equal(t, []int64{upstreamAccountID}, accountIDs, "compatibility rejection must not send another upstream request")
						require.Equal(t, []string{"https://upstream.example/v1/responses"}, urls)
						require.Len(t, bodies, 1)
						require.Equal(t, "gpt-6.1-sol", gjson.GetBytes(bodies[0], "model").String())
						require.Equal(t, termination.wantSelections, repo.selectorCalls(), "priority must exercise both candidates before bounded exhaustion")
						require.Equal(t, upstreamFailure.wantStatus, rec.Code, "a real upstream failure must win over local incompatibility: %s", rec.Body.String())
						require.True(t, json.Valid(rec.Body.Bytes()), "an uncommitted stream must still return a JSON error")
						require.Equal(t, upstreamFailure.wantType, gjson.GetBytes(rec.Body.Bytes(), "error.type").String())
						require.Equal(t, upstreamFailure.wantMessage, gjson.GetBytes(rec.Body.Bytes(), "error.message").String())
						require.Equal(t, upstreamFailure.wantRetryAfter, rec.Header().Get("Retry-After"))
						require.NotContains(t, rec.Body.String(), "requires Responses")
						require.NotContains(t, rec.Body.String(), "event:")
						status, ok := c.Get(service.OpsUpstreamStatusCodeKey)
						require.True(t, ok)
						require.Equal(t, upstreamFailure.status, status, "ops must retain the actual upstream failure")

						repo.mu.Lock()
						defer repo.mu.Unlock()
						after, err := json.Marshal(repo.accounts)
						require.NoError(t, err)
						require.JSONEq(t, string(before), string(after), "local incompatibility must not mutate either account")
						require.Empty(t, repo.setErrorIDs)
						require.Empty(t, repo.setTempIDs)
						require.Empty(t, repo.rateLimitIDs)
						require.Empty(t, repo.updateExtraIDs)
					})
				}
			}
		}
	}
}

func TestOpenAIChatToolsCompatibilityFailover_Exhausted(t *testing.T) {
	gin.SetMode(gin.TestMode)
	for _, tc := range []struct {
		name           string
		stream         bool
		maxSwitches    int
		wantSelections int
	}{
		{name: "buffered", maxSwitches: 10, wantSelections: 3},
		{name: "stream_uncommitted", stream: true, maxSwitches: 10, wantSelections: 3},
		{name: "switch_budget_zero", maxSwitches: 0, wantSelections: 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			accounts := solToolsTestAccounts(false, false)
			before, err := json.Marshal(accounts)
			require.NoError(t, err)
			upstream := newAstraProCapturedUpstream()
			h, repo := newSolToolsFailoverHandler(t, accounts, upstream)
			h.maxAccountSwitches = tc.maxSwitches
			c, rec := newChatToolsCompatibilityContext(t, chatToolsCompatibilityRequest(tc.stream))

			h.ChatCompletions(c)

			_, accountIDs, _ := upstream.snapshot()
			require.Empty(t, accountIDs, "incompatible accounts must never reach transport")
			require.Equal(t, http.StatusBadRequest, rec.Code)
			require.True(t, json.Valid(rec.Body.Bytes()), "uncommitted streaming errors must remain JSON, not SSE")
			require.Equal(t, "invalid_request_error", gjson.GetBytes(rec.Body.Bytes(), "error.type").String())
			require.Contains(t, gjson.GetBytes(rec.Body.Bytes(), "error.message").String(), "gpt-6.1-sol requires Responses for tool calls")
			require.NotContains(t, rec.Body.String(), "upstream_error")
			require.NotContains(t, rec.Body.String(), "event:")
			assertChatToolsCompatibilityNoPenalty(t, c, repo, before)
			require.Equal(t, tc.wantSelections, repo.selectorCalls(), "exhaustion must try both accounts once and remain bounded")
		})
	}
}

func TestOpenAIChatToolsCompatibilityFailover_CompatibleMappedRequests(t *testing.T) {
	gin.SetMode(gin.TestMode)
	for _, tc := range []struct {
		name           string
		requestedModel string
		mappedModel    string
		withTools      bool
	}{
		{name: "alias_maps_away_from_sol", requestedModel: "public-alias", mappedModel: "gpt-5.1", withTools: true},
		{name: "sol_spelling_maps_to_compatible_model", requestedModel: "gpt-6.1-sol", mappedModel: "gpt-5.1", withTools: true},
		{name: "no_tools_maps_to_sol", requestedModel: "public-alias", mappedModel: "gpt-6.1-sol"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			accounts := solToolsTestAccounts(false, true)
			accounts[0].Credentials["model_mapping"] = map[string]any{tc.requestedModel: tc.mappedModel}
			before, err := json.Marshal(accounts)
			require.NoError(t, err)
			upstream := newAstraProCapturedUpstream(chatToolsCompatibilityRawSuccess())
			h, repo := newSolToolsFailoverHandler(t, accounts, upstream)
			body := fmt.Sprintf(`{"model":%q,"messages":[{"role":"user","content":"hello"}]`, tc.requestedModel)
			if tc.withTools {
				body += `,"tools":[{"type":"function","function":{"name":"lookup","parameters":{"type":"object"}}}]`
			}
			body += `}`
			c, rec := newChatToolsCompatibilityContext(t, body)

			h.ChatCompletions(c)

			urls, accountIDs, bodies := upstream.snapshot()
			require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
			require.Equal(t, []int64{1}, accountIDs)
			require.Equal(t, []string{"https://upstream.example/v1/chat/completions"}, urls)
			require.Len(t, bodies, 1)
			require.Equal(t, tc.mappedModel, gjson.GetBytes(bodies[0], "model").String())
			if tc.withTools {
				require.JSONEq(t, gjson.Get(body, "tools").Raw, gjson.GetBytes(bodies[0], "tools").Raw)
			} else {
				require.False(t, gjson.GetBytes(bodies[0], "tools").Exists())
			}
			require.Equal(t, "ok", gjson.GetBytes(rec.Body.Bytes(), "choices.0.message.content").String())
			require.Equal(t, 1, repo.selectorCalls(), "compatible requests must not skip the Chat-only account")
			assertChatToolsCompatibilityNoPenalty(t, c, repo, before)
		})
	}
}

// Observe the production Chat stream's keepalive rather than manufacturing
// writer accounting: the upstream error is released only after that write.
type chatToolsCompatibilityKeepaliveWriter struct {
	gin.ResponseWriter
	once      sync.Once
	committed chan struct{}
}

func (w *chatToolsCompatibilityKeepaliveWriter) Write(p []byte) (int, error) {
	n, err := w.ResponseWriter.Write(p)
	if n == len(p) && string(p) == ":\n\n" {
		w.once.Do(func() { close(w.committed) })
	}
	return n, err
}

type chatToolsCompatibilityAfterKeepaliveBody struct {
	io.ReadCloser
	committed <-chan struct{}
}

func (b *chatToolsCompatibilityAfterKeepaliveBody) Read(p []byte) (int, error) {
	select {
	case <-b.committed:
		return b.ReadCloser.Read(p)
	case <-time.After(10 * time.Second):
		return 0, fmt.Errorf("upstream fixture timed out waiting for Chat keepalive")
	}
}

func TestOpenAIChatToolsCompatibilityFailover_CommittedKeepalivePreservesUpstreamFailure(t *testing.T) {
	gin.SetMode(gin.TestMode)
	// Account 1 fails upstream after a real keepalive. Account 2 rejects tools
	// locally; account 3 could succeed but must not be selected after that
	// committed compatibility rejection.
	accounts := solToolsTestAccounts(true, false, true)
	before, err := json.Marshal(accounts)
	require.NoError(t, err)
	committed := make(chan struct{})
	upstream := newAstraProCapturedUpstream(&http.Response{
		StatusCode: http.StatusOK,
		Header:     http.Header{"Content-Type": []string{"text/event-stream"}, "Retry-After": []string{"17"}},
		Body: &chatToolsCompatibilityAfterKeepaliveBody{
			ReadCloser: io.NopCloser(strings.NewReader("event: error\ndata: " +
				`{"type":"error","error":{"type":"rate_limit_error","code":"rate_limit_exceeded","message":"request rate exceeded","status":429}}` + "\n\n")),
			committed: committed,
		},
	}, chatToolsCompatibilitySuccess(true))
	h, repo := newSolToolsFailoverHandler(t, accounts, upstream)
	h.cfg.Gateway.StreamKeepaliveInterval = 1
	c, rec := newChatToolsCompatibilityContext(t, chatToolsCompatibilityRequest(true))
	c.Writer = &chatToolsCompatibilityKeepaliveWriter{ResponseWriter: c.Writer, committed: committed}

	h.ChatCompletions(c)

	urls, accountIDs, bodies := upstream.snapshot()
	require.Equal(t, []int64{1}, accountIDs, "neither the local rejection nor the compatible third account may reach upstream")
	require.Equal(t, []string{"https://upstream.example/v1/responses"}, urls)
	require.Len(t, bodies, 1)
	require.Equal(t, "gpt-6.1-sol", gjson.GetBytes(bodies[0], "model").String())
	require.Equal(t, 2, repo.selectorCalls(), "ordinary upstream keepalive failover still selects account 2, but compatibility must stop there")
	require.Equal(t, http.StatusOK, rec.Code, "the keepalive has already committed the HTTP status")
	require.Equal(t, "text/event-stream", rec.Result().Header.Get("Content-Type"))
	require.True(t, strings.HasPrefix(rec.Body.String(), ":\n\n"), "the real upstream reader must emit a keepalive before failing")
	remainder := strings.TrimLeft(rec.Body.String(), ":\n")
	require.True(t, strings.HasPrefix(remainder, "event: error\ndata: "), "must terminate with an SSE error: %q", remainder)
	require.Equal(t, 1, strings.Count(remainder, "event: error\n"))
	payload := strings.TrimSuffix(strings.TrimPrefix(remainder, "event: error\ndata: "), "\n\n")
	require.True(t, json.Valid([]byte(payload)))
	require.Equal(t, "rate_limit_error", gjson.Get(payload, "error.type").String(), "the genuine upstream 429 must win over the later local incompatibility")
	require.Equal(t, "Upstream rate limit exceeded, please retry later", gjson.Get(payload, "error.message").String())
	require.NotContains(t, rec.Body.String(), "invalid_request_error")
	require.NotContains(t, rec.Body.String(), "requires Responses")
	require.NotContains(t, rec.Body.String(), "lookup")
	requireNoBareJSONLine(t, rec.Body.String())
	status, ok := c.Get(service.OpsUpstreamStatusCodeKey)
	require.True(t, ok)
	require.Equal(t, http.StatusTooManyRequests, status, "ops must retain the real upstream failure")

	repo.mu.Lock()
	defer repo.mu.Unlock()
	after, err := json.Marshal(repo.accounts)
	require.NoError(t, err)
	require.JSONEq(t, string(before), string(after), "local compatibility must not mutate account health, mapping or capabilities")
	require.Empty(t, repo.setErrorIDs)
	require.Empty(t, repo.setTempIDs)
	require.Empty(t, repo.rateLimitIDs)
	require.Empty(t, repo.updateExtraIDs)
}

func TestOpenAIChatToolsCompatibilityFailover_CommittedStreamNeverReselects(t *testing.T) {
	gin.SetMode(gin.TestMode)
	for _, tc := range []struct {
		name   string
		prefix string
	}{
		{name: "headers_only"},
		{name: "keepalive", prefix: ": keepalive\n\n"},
		{name: "semantic_chunk", prefix: "data: {\"id\":\"already_sent\",\"object\":\"chat.completion.chunk\",\"choices\":[{\"index\":0,\"delta\":{\"content\":\"partial\"}}]}\n\n"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			accounts := solToolsTestAccounts(false, true)
			before, err := json.Marshal(accounts)
			require.NoError(t, err)
			upstream := newAstraProCapturedUpstream(chatToolsCompatibilitySuccess(true))
			h, repo := newSolToolsFailoverHandler(t, accounts, upstream)
			c, rec := newChatToolsCompatibilityContext(t, chatToolsCompatibilityRequest(true))
			c.Header("Content-Type", "text/event-stream")
			if tc.prefix != "" {
				_, err := c.Writer.WriteString(tc.prefix)
				require.NoError(t, err)
			}
			c.Writer.Flush()
			require.True(t, c.Writer.Written())

			h.ChatCompletions(c)

			_, accountIDs, _ := upstream.snapshot()
			require.Empty(t, accountIDs, "a committed response must prohibit replay on account 2")
			require.Equal(t, 1, repo.selectorCalls())
			require.Equal(t, http.StatusOK, rec.Code, "committed status cannot be replaced with a JSON 400")
			require.Equal(t, "text/event-stream", rec.Result().Header.Get("Content-Type"))
			require.True(t, strings.HasPrefix(rec.Body.String(), tc.prefix))
			remainder := strings.TrimPrefix(rec.Body.String(), tc.prefix)
			require.True(t, strings.HasPrefix(remainder, "event: error\ndata: "), "must close the committed Chat stream with an SSE error, not append bare JSON: %q", remainder)
			require.Equal(t, 1, strings.Count(remainder, "event: error\n"))
			payload := strings.TrimSuffix(strings.TrimPrefix(remainder, "event: error\ndata: "), "\n\n")
			require.True(t, json.Valid([]byte(payload)))
			require.Equal(t, "invalid_request_error", gjson.Get(payload, "error.type").String())
			require.Contains(t, gjson.Get(payload, "error.message").String(), "gpt-6.1-sol")
			require.NotContains(t, remainder, "lookup")
			assertChatToolsCompatibilityNoPenalty(t, c, repo, before)
		})
	}
}

func TestOpenAIChatToolsCompatibilityFailover_CancelledClientNeverReselects(t *testing.T) {
	gin.SetMode(gin.TestMode)
	for _, stream := range []bool{false, true} {
		t.Run(fmt.Sprintf("stream=%t", stream), func(t *testing.T) {
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			accounts := solToolsTestAccounts(false, true)
			accounts[0].Concurrency = 1
			before, err := json.Marshal(accounts)
			require.NoError(t, err)
			upstream := newAstraProCapturedUpstream(chatToolsCompatibilitySuccess(stream))
			h, repo := newSolToolsFailoverHandler(t, accounts, upstream)
			acquireCalls := 0
			cache := &concurrencyCacheMock{
				acquireAccountSlotFn: func(_ context.Context, accountID int64, _ int, _ string) (bool, error) {
					acquireCalls++
					require.Equal(t, int64(1), accountID)
					cancel() // disconnect after selection, immediately before local mapping/validation
					return true, nil
				},
			}
			concurrency := service.NewConcurrencyService(cache)
			h.gatewayService = service.NewOpenAIGatewayService(
				repo, nil, nil, nil, nil, nil, nil, h.cfg,
				nil, concurrency, nil, nil, nil, upstream, nil, nil, nil, nil, nil, nil, nil, nil,
			)
			h.concurrencyHelper = NewConcurrencyHelper(concurrency, SSEPingFormatNone, time.Second)
			c, rec := newChatToolsCompatibilityContext(t, chatToolsCompatibilityRequest(stream))
			c.Request = c.Request.WithContext(ctx)

			h.ChatCompletions(c)

			require.Equal(t, 1, acquireCalls, "cancellation must happen after selecting the incompatible first account")
			_, accountIDs, _ := upstream.snapshot()
			require.Empty(t, accountIDs)
			require.Equal(t, 1, repo.selectorCalls())
			require.Equal(t, statusClientClosedRequest, c.Writer.Status())
			require.Empty(t, rec.Body.String(), "client cancellation must not fabricate compatibility-exhaustion output")
			assertChatToolsCompatibilityNoPenalty(t, c, repo, before)
		})
	}
}
