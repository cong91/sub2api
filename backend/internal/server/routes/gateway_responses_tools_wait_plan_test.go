//go:build unit

package routes

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/Wei-Shaw/sub2api/internal/handler"
	"github.com/Wei-Shaw/sub2api/internal/repository"
	servermiddleware "github.com/Wei-Shaw/sub2api/internal/server/middleware"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/alicebob/miniredis/v2"
	"github.com/gin-gonic/gin"
	"github.com/redis/go-redis/v9"
	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"
)

// Delegate to the production Redis cache; observe queue admission and release
// without replacing the slot semantics that produce a sticky WaitPlan.
type responsesToolsConcurrencyProbe struct {
	service.ConcurrencyCache
	waits    atomic.Int32
	releases atomic.Int32
}

func (p *responsesToolsConcurrencyProbe) IncrementAccountWaitCount(ctx context.Context, id int64, maxWait int) (bool, error) {
	p.waits.Add(1)
	return p.ConcurrencyCache.IncrementAccountWaitCount(ctx, id, maxWait)
}

func (p *responsesToolsConcurrencyProbe) ReleaseAccountSlot(ctx context.Context, id int64, requestID string) error {
	p.releases.Add(1)
	return p.ConcurrencyCache.ReleaseAccountSlot(ctx, id, requestID)
}

func TestResponsesToolsCompatibilityBeforeWaitPlan(t *testing.T) {
	testResponsesToolsCompatibilityBeforeWaitPlan(t)
}

func TestResponsesToolsCompatibilityBeforeWaitPlanAdvancedScheduler(t *testing.T) {
	service.EnableOpenAIAdvancedSchedulerStickyWeightedForTest(t)
	testResponsesToolsCompatibilityBeforeWaitPlan(t)
}

func testResponsesToolsCompatibilityBeforeWaitPlan(t *testing.T) {
	t.Helper()
	gin.SetMode(gin.TestMode)
	for _, tc := range []struct {
		name            string
		requested       string
		channelModel    string
		firstModel      string
		secondModel     string
		busy            bool
		pool            bool
		unprobed        bool
		withoutTools    bool
		additionalTools bool
		exhausted       bool
		wantFirst       bool
	}{
		{name: "busy_sticky_native_model", requested: "gpt-6.1-sol", firstModel: "gpt-6.1-sol", busy: true},
		{name: "busy_sticky_additional_tools", requested: "public-alias", firstModel: "gpt-6.1-sol", busy: true, additionalTools: true},
		{name: "busy_sticky_additional_tools_pool_mapping", requested: "public-alias", channelModel: "channel-alias", firstModel: "gpt-6.1-sol", secondModel: "gpt-5.4", busy: true, pool: true, additionalTools: true},
		{name: "busy_sticky_account_mapping", requested: "public-alias", firstModel: "gpt-6.1-sol", busy: true},
		{name: "busy_sticky_channel_then_account_mapping", requested: "public-alias", channelModel: "channel-alias", firstModel: "gpt-6.1-sol", secondModel: "gpt-5.4", busy: true},
		{name: "busy_sticky_pool_attempt_mapping", requested: "public-alias", channelModel: "channel-alias", firstModel: "gpt-6.1-sol", secondModel: "gpt-5.4", busy: true, pool: true},
		{name: "acquired_selection_released", requested: "public-alias", channelModel: "channel-alias", firstModel: "gpt-6.1-sol", pool: true},
		{name: "switch_budget", requested: "public-alias", firstModel: "gpt-6.1-sol", busy: true, exhausted: true},
		{name: "mapped_chat_model_allowed", requested: "gpt-6.1-sol", channelModel: "channel-alias", firstModel: "gpt-5.4", pool: true, wantFirst: true},
		{name: "additional_tools_mapped_chat_model_allowed", requested: "gpt-6.1-sol", channelModel: "channel-alias", firstModel: "gpt-5.4", pool: true, wantFirst: true, additionalTools: true},
		{name: "unprobed_keeps_responses_default", requested: "gpt-6.1-sol", firstModel: "gpt-6.1-sol", unprobed: true, wantFirst: true},
		{name: "plain_text_keeps_chat_fallback", requested: "gpt-6.1-sol", firstModel: "gpt-6.1-sol", withoutTools: true, wantFirst: true},
	} {
		for _, stream := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s/stream=%t", tc.name, stream), func(t *testing.T) {
				ctx := context.Background()
				redisServer := miniredis.RunT(t)
				client := redis.NewClient(&redis.Options{Addr: redisServer.Addr()})
				t.Cleanup(func() { require.NoError(t, client.Close()) })
				cache := &responsesToolsConcurrencyProbe{ConcurrencyCache: repository.NewConcurrencyCache(client, 1, 10)}
				concurrency := service.NewConcurrencyService(cache)
				cfg := &config.Config{RunMode: config.RunModeSimple}
				cfg.Gateway.MaxAccountSwitches = 1
				cfg.Gateway.Scheduling.StickySessionMaxWaiting = 3
				cfg.Gateway.Scheduling.StickySessionWaitTimeout = 50 * time.Millisecond
				cfg.Gateway.Scheduling.FallbackMaxWaiting = 3
				cfg.Gateway.Scheduling.FallbackWaitTimeout = 50 * time.Millisecond
				cfg.Gateway.Scheduling.LoadBatchEnabled = true
				cfg.Gateway.OpenAIWS.LBTopK = 1
				cfg.Gateway.OpenAIWS.SchedulerScoreWeights.Priority = 1

				group := &service.Group{ID: attemptPolicyGroupID, Platform: service.PlatformOpenAI, Status: service.StatusActive}
				if tc.pool {
					group.Platform = service.PlatformComposite
					ctx = service.WithCompositeCandidatePlatforms(ctx, []string{service.PlatformOpenAI, service.PlatformDeepseek})
				}
				mappingKey := tc.requested
				var channel *service.ChannelService
				if tc.channelModel != "" {
					mappingKey = tc.channelModel
					channel = service.NewChannelService(&attemptPolicyChannelRepo{
						channels: []service.Channel{{
							ID: 1, Status: service.StatusActive, GroupIDs: []int64{group.ID},
							ModelMapping: map[string]map[string]string{service.PlatformOpenAI: {tc.requested: tc.channelModel}},
						}},
						platforms: map[int64]string{group.ID: group.Platform},
					}, nil, nil, nil, nil)
				}
				secondModel := tc.secondModel
				if secondModel == "" {
					secondModel = "gpt-6.1-sol"
				}
				accounts := []service.Account{
					newAttemptPolicyAccount(1, service.PlatformOpenAI, 1, map[string]any{tc.requested: "gpt-5.4", mappingKey: tc.firstModel}),
					newAttemptPolicyAccount(2, service.PlatformOpenAI, 2, map[string]any{tc.requested: "gpt-5.4", mappingKey: secondModel}),
				}
				accounts[0].Extra = map[string]any{"openai_responses_supported": false}
				accounts[1].Extra = map[string]any{"openai_responses_supported": tc.secondModel == "" && !tc.exhausted}
				if tc.unprobed {
					accounts[0].Extra = nil
				}
				if tc.exhausted {
					third := newAttemptPolicyAccount(3, service.PlatformOpenAI, 3, map[string]any{tc.requested: "gpt-6.1-sol"})
					third.Extra = map[string]any{"openai_responses_supported": true}
					accounts = append(accounts, third)
				}
				for i := range accounts {
					accounts[i].Concurrency = 1
				}
				before, err := json.Marshal(accounts)
				require.NoError(t, err)
				sticky := newAttemptPolicyStickyCache()
				upstream := &attemptPolicyUpstream{}
				gateway := service.NewOpenAIGatewayService(
					&compositeDispatchAccountRepo{accounts: accounts}, nil, nil, nil, nil, nil, sticky, cfg, nil, concurrency,
					nil, nil, nil, upstream, nil, nil, nil, nil, channel, nil, nil, nil,
				)
				billing := service.NewBillingCacheService(nil, nil, nil, nil, nil, nil, cfg, nil)
				t.Cleanup(billing.Stop)
				h := handler.NewOpenAIGatewayHandler(gateway, concurrency, billing,
					service.NewAPIKeyService(nil, nil, nil, nil, nil, nil, cfg), nil, nil, nil, nil, cfg)
				tools := `,"tools":[{"type":"function","name":"lookup","parameters":{"type":"object"}}]`
				input := `"hello"`
				if tc.withoutTools {
					tools = ""
				}
				if tc.additionalTools {
					input = `[{"type":"additional_tools","tools":[{"type":"function","name":"lookup","parameters":{"type":"object"}}]},{"role":"user","content":"hello"}]`
					tools = ""
				}
				body := fmt.Sprintf(`{"model":%q,"input":%s,"prompt_cache_key":"wait-plan-regression","stream":%t%s}`, tc.requested, input, stream, tools)
				rec := httptest.NewRecorder()
				c, _ := gin.CreateTestContext(rec)
				c.Request = httptest.NewRequest(http.MethodPost, "/v1/responses", strings.NewReader(body)).WithContext(ctx)
				c.Request.Header.Set("Content-Type", "application/json")
				c.Set(string(servermiddleware.ContextKeyAPIKey), &service.APIKey{
					ID: attemptPolicyAPIKey, GroupID: &group.ID, Group: group, User: &service.User{ID: attemptPolicyUserID},
				})
				c.Set(string(servermiddleware.ContextKeyUser), servermiddleware.AuthSubject{UserID: attemptPolicyUserID})
				sessionHash := gateway.GenerateSessionHash(c, []byte(body))
				require.NotEmpty(t, sessionHash)
				require.NoError(t, gateway.BindStickySession(ctx, &group.ID, sessionHash, 1))
				if tc.busy {
					held, err := concurrency.AcquireAccountSlot(ctx, 1, 1)
					require.NoError(t, err)
					require.True(t, held.Acquired)
					t.Cleanup(held.ReleaseFunc)
					// Prove the real scheduler returns a busy sticky WaitPlan even
					// while the compatible second account has a free Redis slot.
					selection, _, err := gateway.SelectAccountWithSchedulerForCapability(ctx, &group.ID, "", sessionHash, tc.requested, nil,
						service.OpenAIUpstreamTransportAny, service.OpenAIEndpointCapabilityChatCompletions, false, false, true)
					require.NoError(t, err)
					require.EqualValues(t, 1, selection.Account.ID)
					require.False(t, selection.Acquired)
					require.NotNil(t, selection.WaitPlan)
				}

				h.Responses(c)

				require.Zero(t, cache.waits.Load(), "an incompatible selection must be rejected before entering its WaitPlan")
				captured := upstream.snapshot()
				if tc.exhausted {
					require.Equal(t, http.StatusBadRequest, rec.Code, rec.Body.String())
					require.Equal(t, "invalid_request_error", gjson.GetBytes(rec.Body.Bytes(), "error.type").String())
					require.Contains(t, rec.Body.String(), "requires Responses for tool calls")
					require.Empty(t, captured, "one switch must not reach the compatible third account")
				} else {
					require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
					require.Len(t, captured, 1)
					wantID, wantModel, wantPath := int64(2), secondModel, "/v1/responses"
					if tc.wantFirst {
						wantID, wantModel = 1, tc.firstModel
					}
					if tc.secondModel != "" || tc.wantFirst && !tc.unprobed {
						wantPath = "/v1/chat/completions"
					}
					require.Equal(t, wantID, captured[0].accountID)
					require.Equal(t, wantPath, captured[0].path)
					require.Equal(t, wantModel, gjson.GetBytes(captured[0].body, "model").String())
					if !tc.withoutTools {
						toolsPath := "tools"
						namePath := "tools.0.function.name"
						if wantPath == "/v1/responses" {
							if tc.additionalTools {
								toolsPath = "input.0.tools"
							}
							namePath = toolsPath + ".0.name"
						}
						require.Len(t, gjson.GetBytes(captured[0].body, toolsPath).Array(), 1)
						require.Equal(t, "lookup", gjson.GetBytes(captured[0].body, namePath).String())
					}
				}
				if !tc.busy && !tc.wantFirst {
					require.EqualValues(t, 2, cache.releases.Load(), "both rejected selection and successful account must be released")
				}
				for i := range accounts {
					count, err := cache.GetAccountConcurrency(ctx, accounts[i].ID)
					require.NoError(t, err)
					want := 0
					if i == 0 && tc.busy {
						want = 1
					}
					require.Equal(t, want, count, "selection must not leak account %d's slot", accounts[i].ID)
					waiting, err := cache.GetAccountWaitingCount(ctx, accounts[i].ID)
					require.NoError(t, err)
					require.Zero(t, waiting)
				}
				after, err := json.Marshal(accounts)
				require.NoError(t, err)
				require.JSONEq(t, string(before), string(after), "local compatibility rejection must not change account health/capabilities")
				_, upstreamError := c.Get(service.OpsUpstreamStatusCodeKey)
				require.False(t, upstreamError)
			})
		}
	}
}
