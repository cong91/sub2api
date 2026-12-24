//go:build unit

package handler

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"
)

// Keep the actual composite selector, dispatch, model mapping and converters;
// only the scheduler/repository, concurrency cache and transport are fixtures.
func newCompositeChatToolsHarness(t *testing.T, accounts []*service.Account, onSelect ...func(int64)) (*compositePoolMessagesHarness, *grokCredentialHandlerRepo, *[]int64) {
	t.Helper()
	h := newCompositePoolMessagesHarness(t, accounts)
	repo := &grokCredentialHandlerRepo{}
	for _, account := range accounts {
		repo.accounts = append(repo.accounts, *account)
	}
	h.handler.openAIGatewayService = service.NewOpenAIGatewayService(
		repo, h.usageRepo, nil, nil, nil, nil, nil, h.handler.cfg, nil, nil,
		service.NewBillingService(h.handler.cfg, nil), nil, nil, h.openAIUpstream,
		service.NewDeferredService(nil, nil, 0), nil, nil, nil, nil, nil, nil, nil,
	)
	selected := new([]int64)
	cache := &concurrencyCacheMock{
		acquireUserSlotFn: func(context.Context, int64, int, string) (bool, error) {
			return true, nil
		},
		acquireAccountSlotFn: func(_ context.Context, id int64, _ int, _ string) (bool, error) {
			*selected = append(*selected, id)
			for _, hook := range onSelect {
				hook(id)
			}
			return true, nil
		},
	}
	concurrency := service.NewConcurrencyService(cache)
	snapshot := service.NewSchedulerSnapshotService(&platformScopedSchedulerCache{fakeSchedulerCache{accounts: accounts}}, nil, nil, nil, nil)
	h.handler.gatewayService = service.NewGatewayService(
		repo, &fakeGroupRepo{group: h.group}, h.usageRepo, nil, nil, nil, nil, nil,
		h.handler.cfg, snapshot, concurrency, service.NewBillingService(h.handler.cfg, nil),
		nil, nil, nil, h.gwUpstream, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil,
	)
	h.handler.concurrencyHelper = NewConcurrencyHelper(concurrency, SSEPingFormatClaude, 0)
	return h, repo, selected
}

func compositeChatToolsAccount(id int64, priority int) *service.Account {
	account := poolOpenAIAccount(id, 41011, priority)
	account.Credentials["model_mapping"] = map[string]any{"my-model": "gpt-6.1-sol"}
	account.Extra = map[string]any{"openai_responses_supported": false}
	return account
}

func compositeChatToolsAnthropicSuccess(t *testing.T) *http.Response {
	t.Helper()
	response := anthropicMessagesSSEStreamResponse()
	body, err := io.ReadAll(response.Body)
	require.NoError(t, err)
	require.NoError(t, response.Body.Close())
	body = []byte(strings.Replace(string(body), "event: content_block_delta", "event: content_block_start\ndata: {\"type\":\"content_block_start\",\"index\":0,\"content_block\":{\"type\":\"text\",\"text\":\"\"}}\n\nevent: content_block_delta", 1))
	response.Body = io.NopCloser(strings.NewReader(string(body)))
	return response
}

func compositeChatToolsBody(stream bool) string {
	return fmt.Sprintf(`{"model":"my-model","messages":[{"role":"user","content":"hello"}],"stream":%t,"tools":[{"type":"function","function":{"name":"lookup","parameters":{"type":"object"}}}]}`, stream)
}

func assertCompositeChatToolsAccountsUnchanged(t *testing.T, repo *grokCredentialHandlerRepo, before []byte) {
	t.Helper()
	repo.mu.Lock()
	defer repo.mu.Unlock()
	after, err := json.Marshal(repo.accounts)
	require.NoError(t, err)
	require.JSONEq(t, string(before), string(after), "local incompatibility must not mutate account health, capability or mapping")
	require.Empty(t, repo.setErrorIDs)
	require.Empty(t, repo.setTempIDs)
	require.Empty(t, repo.rateLimitIDs)
	require.Empty(t, repo.updateExtraIDs)
}

func TestCompositeChatToolsCompatibility_SwitchesToAnotherLane(t *testing.T) {
	for _, stream := range []bool{false, true} {
		t.Run(fmt.Sprintf("stream=%t", stream), func(t *testing.T) {
			h, repo, selected := newCompositeChatToolsHarness(t, []*service.Account{
				compositeChatToolsAccount(48101, 0), poolAnthropicAccount(48102, 41011, 5),
			})
			before, err := json.Marshal(repo.accounts)
			require.NoError(t, err)
			h.gwUpstream.respond = func(compositePoolUpstreamCall, int) *http.Response {
				return compositeChatToolsAnthropicSuccess(t)
			}
			c, rec := h.newRequest(t, "/v1/chat/completions", compositeChatToolsBody(stream), service.PlatformOpenAI, service.PlatformAnthropic)

			h.handler.ChatCompletions(c)

			require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
			require.Equal(t, []int64{48101, 48102}, *selected)
			require.Empty(t, h.openAIUpstream.snapshot(), "the incompatible mapped OpenAI account must not reach transport")
			calls := h.gwUpstream.snapshot()
			require.Len(t, calls, 1)
			require.EqualValues(t, 48102, calls[0].AccountID)
			require.Equal(t, "/v1/messages", calls[0].Path)
			require.Equal(t, "claude-sonnet-4-5", gjson.GetBytes(calls[0].Body, "model").String())
			require.Equal(t, "lookup", gjson.GetBytes(calls[0].Body, "tools.0.name").String())
			require.Contains(t, rec.Body.String(), "hi from anthropic")
			require.NotContains(t, rec.Body.String(), "requires Responses")
			logs := h.usageRepo.snapshot()
			require.Len(t, logs, 1)
			require.EqualValues(t, 48102, logs[0].AccountID)
			assertCompositeChatToolsAccountsUnchanged(t, repo, before)
			_, hasUpstreamError := c.Get(service.OpsUpstreamStatusCodeKey)
			require.False(t, hasUpstreamError)
		})
	}
}

func TestCompositeChatToolsCompatibility_PureExhaustion(t *testing.T) {
	for _, stream := range []bool{false, true} {
		for _, maxSwitches := range []int{0, 1, 3} {
			t.Run(fmt.Sprintf("stream=%t/budget=%d", stream, maxSwitches), func(t *testing.T) {
				h, repo, selected := newCompositeChatToolsHarness(t, []*service.Account{
					compositeChatToolsAccount(48201, 0), compositeChatToolsAccount(48202, 5),
				})
				h.handler.maxAccountSwitches = maxSwitches
				before, err := json.Marshal(repo.accounts)
				require.NoError(t, err)
				c, rec := h.newRequest(t, "/v1/chat/completions", compositeChatToolsBody(stream), service.PlatformOpenAI, service.PlatformAnthropic)

				h.handler.ChatCompletions(c)

				require.Equal(t, http.StatusBadRequest, rec.Code, rec.Body.String())
				require.True(t, json.Valid(rec.Body.Bytes()), "uncommitted streams must return a JSON client error")
				require.Equal(t, "invalid_request_error", gjson.GetBytes(rec.Body.Bytes(), "error.type").String())
				require.Equal(t, "gpt-6.1-sol requires Responses for tool calls; this account only supports Chat Completions", gjson.GetBytes(rec.Body.Bytes(), "error.message").String())
				wantSelected := []int64{48201, 48202}
				if maxSwitches == 0 {
					wantSelected = wantSelected[:1]
				}
				require.Equal(t, wantSelected, *selected, "each incompatible account is tried at most once")
				require.Empty(t, h.openAIUpstream.snapshot())
				require.Empty(t, h.gwUpstream.snapshot())
				require.Empty(t, h.usageRepo.snapshot())
				assertCompositeChatToolsAccountsUnchanged(t, repo, before)
				_, hasUpstreamError := c.Get(service.OpsUpstreamStatusCodeKey)
				require.False(t, hasUpstreamError)
			})
		}
	}
}

func TestCompositeChatToolsCompatibility_PreservesRealUpstreamFailure(t *testing.T) {
	for _, status := range []int{http.StatusTooManyRequests, http.StatusServiceUnavailable} {
		for _, compatibilityFirst := range []bool{false, true} {
			for _, maxSwitches := range []int{1, 3} {
				for _, stream := range []bool{false, true} {
					t.Run(fmt.Sprintf("status=%d/compatibility_first=%t/budget=%d/stream=%t", status, compatibilityFirst, maxSwitches, stream), func(t *testing.T) {
						local := compositeChatToolsAccount(48301, 5)
						upstream := poolKimiAccount(48302, 41011, 0)
						if compatibilityFirst {
							local.Priority, upstream.Priority = 0, 5
						}
						h, repo, selected := newCompositeChatToolsHarness(t, []*service.Account{local, upstream})
						h.handler.maxAccountSwitches = maxSwitches
						before, err := json.Marshal(repo.accounts)
						require.NoError(t, err)
						h.openAIUpstream.respond = func(compositePoolUpstreamCall, int) *http.Response {
							return &http.Response{StatusCode: status, Header: http.Header{"Content-Type": []string{"application/json"}, "Retry-After": []string{"17"}}, Body: io.NopCloser(strings.NewReader(`{"error":{"type":"server_error","message":"provider unavailable"}}`))}
						}
						c, rec := h.newRequest(t, "/v1/chat/completions", compositeChatToolsBody(stream), service.PlatformOpenAI, service.PlatformKimi)

						h.handler.ChatCompletions(c)

						require.Equal(t, status, rec.Code, "real upstream error must win over local incompatibility: %s", rec.Body.String())
						require.Equal(t, "server_error", gjson.GetBytes(rec.Body.Bytes(), "error.type").String())
						require.Equal(t, "All available accounts exhausted", gjson.GetBytes(rec.Body.Bytes(), "error.message").String(), "retain the composite handler's existing upstream error contract")
						require.True(t, json.Valid(rec.Body.Bytes()))
						wantSelected := []int64{48302, 48301}
						if compatibilityFirst {
							wantSelected = []int64{48301, 48302}
						}
						require.Equal(t, wantSelected, *selected, "compatibility exclusions must survive exhaustion, including upstream 503 backoff")
						calls := h.openAIUpstream.snapshot()
						require.Len(t, calls, 1)
						require.EqualValues(t, 48302, calls[0].AccountID)
						require.Empty(t, h.gwUpstream.snapshot())
						require.Empty(t, h.usageRepo.snapshot())
						if actualStatus, ok := c.Get(service.OpsUpstreamStatusCodeKey); ok {
							require.Equal(t, status, actualStatus)
						}
						assertCompositeChatToolsAccountsUnchanged(t, repo, before)
					})
				}
			}
		}
	}
}

func TestCompositeChatToolsCompatibility_CommittedOutputNeverReselects(t *testing.T) {
	for _, stream := range []bool{false, true} {
		for _, tc := range []struct{ name, contentType, prefix string }{
			{name: "headers_only", contentType: "text/event-stream"},
			{name: "json_headers_only", contentType: "application/json"},
			{name: "untyped_headers_only"},
			{name: "keepalive", contentType: "text/event-stream", prefix: ": keepalive\n\n"},
			{name: "semantic_output", contentType: "text/event-stream", prefix: "data: {\"choices\":[{\"delta\":{\"content\":\"partial\"}}]}\n\n"},
			{name: "sse_error_already_written", contentType: "text/event-stream", prefix: "data: {\"error\":{\"type\":\"server_error\",\"message\":\"already failed\"}}\n\n"},
			{name: "json_error_already_written", contentType: "application/json", prefix: `{"error":{"type":"server_error","message":"already failed"}}`},
		} {
			t.Run(fmt.Sprintf("stream=%t/%s", stream, tc.name), func(t *testing.T) {
				h, repo, selected := newCompositeChatToolsHarness(t, []*service.Account{
					compositeChatToolsAccount(48401, 0), poolAnthropicAccount(48402, 41011, 5),
				})
				before, err := json.Marshal(repo.accounts)
				require.NoError(t, err)
				h.gwUpstream.respond = func(compositePoolUpstreamCall, int) *http.Response { return compositeChatToolsAnthropicSuccess(t) }
				c, rec := h.newRequest(t, "/v1/chat/completions", compositeChatToolsBody(stream), service.PlatformOpenAI, service.PlatformAnthropic)
				if tc.contentType != "" {
					c.Header("Content-Type", tc.contentType)
				}
				if tc.prefix != "" {
					_, err := c.Writer.WriteString(tc.prefix)
					require.NoError(t, err)
				}
				c.Writer.Flush()
				require.True(t, c.Writer.Written())

				h.handler.ChatCompletions(c)

				require.Equal(t, []int64{48401}, *selected, "even output committed before forwarding is a replay barrier")
				require.Empty(t, h.openAIUpstream.snapshot())
				require.Empty(t, h.gwUpstream.snapshot())
				require.Empty(t, h.usageRepo.snapshot())
				require.Equal(t, http.StatusOK, rec.Code)
				require.Equal(t, tc.prefix, rec.Body.String(), "do not append a second response or a JSON 400 after commitment")
				require.Equal(t, tc.contentType, rec.Result().Header.Get("Content-Type"))
				assertCompositeChatToolsAccountsUnchanged(t, repo, before)
			})
		}
	}
}

// Hold the real Responses reader until its keepalive commits the downstream
// response, then fail upstream and select a locally incompatible account. A
// compatible third account must never be selected after that local rejection.
func TestCompositeChatToolsCompatibility_CommittedKeepalivePreservesUpstreamFailure(t *testing.T) {
	for _, canceled := range []bool{false, true} {
		t.Run(fmt.Sprintf("canceled=%t", canceled), func(t *testing.T) {
			first := compositeChatToolsAccount(48601, 0)
			first.Extra["openai_responses_supported"] = true
			var cancel context.CancelFunc
			h, repo, selected := newCompositeChatToolsHarness(t, []*service.Account{
				first, compositeChatToolsAccount(48602, 5), poolAnthropicAccount(48603, 41011, 10),
			}, func(id int64) {
				if canceled && id == 48602 {
					cancel() // after selection, before the local compatibility check
				}
			})
			h.handler.cfg.Gateway.StreamKeepaliveInterval = 1
			before, err := json.Marshal(repo.accounts)
			require.NoError(t, err)
			committed := make(chan struct{})
			h.openAIUpstream.respond = func(compositePoolUpstreamCall, int) *http.Response {
				return &http.Response{
					StatusCode: http.StatusOK,
					Header:     http.Header{"Content-Type": []string{"text/event-stream"}, "Retry-After": []string{"17"}},
					Body: &chatToolsCompatibilityAfterKeepaliveBody{
						ReadCloser: io.NopCloser(strings.NewReader("event: error\ndata: " +
							`{"type":"error","error":{"type":"rate_limit_error","code":"rate_limit_exceeded","message":"request rate exceeded","status":429}}` + "\n\n")),
						committed: committed,
					},
				}
			}
			c, rec := h.newRequest(t, "/v1/chat/completions", compositeChatToolsBody(true), service.PlatformOpenAI, service.PlatformAnthropic)
			ctx, cancelRequest := context.WithCancel(c.Request.Context())
			cancel = cancelRequest
			defer cancel()
			c.Request = c.Request.WithContext(ctx)
			c.Writer = &chatToolsCompatibilityKeepaliveWriter{ResponseWriter: c.Writer, committed: committed}

			h.handler.ChatCompletions(c)

			require.Equal(t, []int64{48601, 48602}, *selected, "ordinary keepalive failover may select account 2; local incompatibility must stop there")
			calls := h.openAIUpstream.snapshot()
			require.Len(t, calls, 1, "neither the incompatible account nor a third account may reach transport")
			require.EqualValues(t, 48601, calls[0].AccountID)
			require.Equal(t, "/v1/responses", calls[0].Path)
			require.Equal(t, "gpt-6.1-sol", gjson.GetBytes(calls[0].Body, "model").String())
			require.Empty(t, h.gwUpstream.snapshot())
			require.Empty(t, h.usageRepo.snapshot())
			require.Equal(t, http.StatusOK, rec.Code)
			require.Equal(t, "text/event-stream", rec.Result().Header.Get("Content-Type"))
			body := rec.Body.String()
			require.True(t, strings.HasPrefix(body, ":\n\n"), "the production stream must emit a keepalive before the upstream error: %q", body)
			remainder := strings.TrimLeft(body, ":\n")
			streamErr, hasStreamErr := service.GetOpsStreamError(c)
			if canceled {
				require.Empty(t, remainder, "client cancellation must win over compatibility and failover-exhaustion output")
				require.False(t, hasStreamErr)
			} else {
				require.True(t, strings.HasPrefix(remainder, "data: "), "a committed keepalive must end with a framed error: %q", body)
				payload := strings.TrimSuffix(strings.TrimPrefix(remainder, "data: "), "\n\n")
				require.True(t, json.Valid([]byte(payload)), "exactly one complete SSE error is required: %q", remainder)
				require.Equal(t, "error", gjson.Get(payload, "type").String())
				require.Equal(t, "server_error", gjson.Get(payload, "error.type").String())
				require.Equal(t, "All available accounts exhausted", gjson.Get(payload, "error.message").String(), "preserve the composite upstream-failure contract, not the later compatibility 400")
				require.True(t, hasStreamErr)
				require.Equal(t, http.StatusTooManyRequests, streamErr.IntendedStatus)
			}
			require.NotContains(t, body, "requires Responses")
			require.NotContains(t, body, "invalid_request_error")
			require.NotContains(t, body, "lookup")
			requireNoBareJSONLine(t, body)
			status, ok := c.Get(service.OpsUpstreamStatusCodeKey)
			require.True(t, ok)
			require.Equal(t, http.StatusTooManyRequests, status)
			assertCompositeChatToolsAccountsUnchanged(t, repo, before)
		})
	}
}

func TestCompositeChatToolsCompatibility_LoneIncompatibilityReturnsClientError(t *testing.T) {
	for _, stream := range []bool{false, true} {
		t.Run(fmt.Sprintf("stream=%t", stream), func(t *testing.T) {
			h, repo, selected := newCompositeChatToolsHarness(t, []*service.Account{compositeChatToolsAccount(48701, 0)})
			before, err := json.Marshal(repo.accounts)
			require.NoError(t, err)
			c, rec := h.newRequest(t, "/v1/chat/completions", compositeChatToolsBody(stream), service.PlatformOpenAI, service.PlatformAnthropic)

			h.handler.ChatCompletions(c)

			require.Equal(t, []int64{48701}, *selected)
			require.Equal(t, http.StatusBadRequest, rec.Code)
			require.True(t, json.Valid(rec.Body.Bytes()))
			require.Equal(t, "application/json; charset=utf-8", rec.Result().Header.Get("Content-Type"))
			require.Equal(t, "invalid_request_error", gjson.GetBytes(rec.Body.Bytes(), "error.type").String())
			require.Contains(t, gjson.GetBytes(rec.Body.Bytes(), "error.message").String(), "gpt-6.1-sol requires Responses")
			require.Empty(t, h.openAIUpstream.snapshot())
			require.Empty(t, h.gwUpstream.snapshot())
			require.Empty(t, h.usageRepo.snapshot())
			_, hasUpstreamError := c.Get(service.OpsUpstreamStatusCodeKey)
			require.False(t, hasUpstreamError)
			assertCompositeChatToolsAccountsUnchanged(t, repo, before)
		})
	}
}

func TestCompositeChatToolsCompatibility_OrdinaryChatToolsKeepExistingRouting(t *testing.T) {
	for _, upstreamFails := range []bool{false, true} {
		t.Run(fmt.Sprintf("upstream_fails=%t", upstreamFails), func(t *testing.T) {
			ordinary := compositeChatToolsAccount(48501, 0)
			ordinary.Credentials["model_mapping"] = map[string]any{"my-model": "gpt-4.1"}
			h, _, selected := newCompositeChatToolsHarness(t, []*service.Account{ordinary, poolAnthropicAccount(48502, 41011, 5)})
			h.openAIUpstream.respond = func(compositePoolUpstreamCall, int) *http.Response {
				if upstreamFails {
					return &http.Response{StatusCode: http.StatusTooManyRequests, Header: http.Header{"Content-Type": []string{"application/json"}}, Body: io.NopCloser(strings.NewReader(`{"error":{"type":"rate_limit_error","message":"rate limited"}}`))}
				}
				return chatCompletionsOKResponse("gpt-4.1", 11, 7)
			}
			h.gwUpstream.respond = func(compositePoolUpstreamCall, int) *http.Response { return compositeChatToolsAnthropicSuccess(t) }
			c, rec := h.newRequest(t, "/v1/chat/completions", compositeChatToolsBody(false), service.PlatformOpenAI, service.PlatformAnthropic)

			h.handler.ChatCompletions(c)

			require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
			calls := h.openAIUpstream.snapshot()
			require.Len(t, calls, 1, "ordinary mapped models must still support tools on the raw Chat lane")
			require.Equal(t, "/v1/chat/completions", calls[0].Path)
			require.Equal(t, "gpt-4.1", gjson.GetBytes(calls[0].Body, "model").String())
			require.Equal(t, "lookup", gjson.GetBytes(calls[0].Body, "tools.0.function.name").String())
			if upstreamFails {
				require.Equal(t, []int64{48501, 48502}, *selected)
				require.Len(t, h.gwUpstream.snapshot(), 1, "real upstream failover must retain the existing cross-lane path")
			} else {
				require.Equal(t, []int64{48501}, *selected)
				require.Empty(t, h.gwUpstream.snapshot())
			}
			require.Len(t, h.usageRepo.snapshot(), 1)
		})
	}
}
