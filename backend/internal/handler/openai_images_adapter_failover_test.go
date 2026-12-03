//go:build unit

package handler

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/config"
	middleware2 "github.com/Wei-Shaw/sub2api/internal/server/middleware"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

const imageAdapterFailoverBody = `{"model":"gpt-image-1","prompt":"edit","images":[{"image_url":"data:image/png;base64,AA=="}]}`
const imageAdapterFailoverMessage = "image URL adapter requires HTTPS URLs"

// Exercise the real scheduler, concurrency service, adapter and forwarding path;
// only the repository, Redis slot boundary and HTTP transport are substituted.
type imageAdapterFailoverSlots struct {
	service.ConcurrencyCache
	mu            sync.Mutex
	acquired      []int64
	released      []int64
	active        map[int64]string
	beforeAcquire func(int64)
	waitForPing   bool
	userAttempts  int
}

func (s *imageAdapterFailoverSlots) AcquireAccountSlot(_ context.Context, id int64, _ int, requestID string) (bool, error) {
	if s.beforeAcquire != nil {
		s.beforeAcquire(id)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.active == nil {
		s.active = make(map[int64]string)
	}
	if len(s.active) != 0 {
		return false, fmt.Errorf("previous account slot was not released: %v", s.active)
	}
	s.active[id] = requestID
	s.acquired = append(s.acquired, id)
	return true, nil
}

func (s *imageAdapterFailoverSlots) ReleaseAccountSlot(_ context.Context, id int64, requestID string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.active[id] != requestID {
		return fmt.Errorf("wrong or duplicate account slot release for %d", id)
	}
	delete(s.active, id)
	s.released = append(s.released, id)
	return nil
}

func (s *imageAdapterFailoverSlots) AcquireUserSlot(context.Context, int64, int, string) (bool, error) {
	s.userAttempts++
	return !s.waitForPing || s.userAttempts > 1, nil
}
func (*imageAdapterFailoverSlots) ReleaseUserSlot(context.Context, int64, string) error { return nil }
func (*imageAdapterFailoverSlots) IncrementWaitCount(context.Context, int64, int) (bool, error) {
	return true, nil
}
func (*imageAdapterFailoverSlots) DecrementWaitCount(context.Context, int64) error { return nil }

func (s *imageAdapterFailoverSlots) assertReleased(t *testing.T, want []int64) {
	t.Helper()
	s.mu.Lock()
	defer s.mu.Unlock()
	require.Equal(t, want, s.acquired, "incompatible accounts must be excluded and attempts bounded")
	require.Equal(t, want, s.released, "every acquired slot must be released exactly once")
	require.Empty(t, s.active)
}

type imageAdapterFailoverTransport struct {
	service.HTTPUpstream
	accounts []int64
	body     []byte
	status   int
	stream   bool
}

func (u *imageAdapterFailoverTransport) Do(req *http.Request, _ string, accountID int64, _ int) (*http.Response, error) {
	var err error
	u.body, err = io.ReadAll(req.Body)
	if err != nil {
		return nil, err
	}
	u.accounts = append(u.accounts, accountID)
	status := u.status
	if status == 0 {
		status = http.StatusOK
	}
	body := `{"created":1,"data":[{"url":"https://example.com/result.png"}]}`
	if status >= 400 {
		body = `{"error":{"type":"server_error","message":"image backend unavailable"}}`
	}
	contentType := "application/json"
	if u.stream && status < 400 {
		contentType = "text/event-stream"
		body = "event: image_generation.completed\ndata: {\"type\":\"image_generation.completed\",\"b64_json\":\"AA==\"}\n\n"
	}
	return &http.Response{StatusCode: status, Header: http.Header{"Content-Type": {contentType}}, Body: io.NopCloser(bytes.NewBufferString(body))}, nil
}

func imageAdapterFailoverAccount(id int64, adapted bool) service.Account {
	a := service.Account{ID: id, Name: fmt.Sprintf("adapter-failover-%d", id), Priority: int(id), Platform: service.PlatformOpenAI, Type: service.AccountTypeAPIKey, Status: service.StatusActive, Schedulable: true, Concurrency: 1, Credentials: map[string]any{"api_key": "synthetic"}}
	if adapted {
		a.Extra = map[string]any{"openai_image_edit_format": "url_array"}
	}
	return a
}

func newImageAdapterFailoverHandler(t *testing.T, accounts []service.Account, slots *imageAdapterFailoverSlots, upstream *imageAdapterFailoverTransport, rateLimits ...*service.RateLimitService) *OpenAIGatewayHandler {
	t.Helper()
	cfg := &config.Config{RunMode: config.RunModeSimple}
	concurrency := service.NewConcurrencyService(slots)
	var rateLimit *service.RateLimitService
	if len(rateLimits) > 0 {
		rateLimit = rateLimits[0]
	}
	gateway := service.NewOpenAIGatewayService(
		openAIImagesSizeRoutingAccountRepo{openAIImagesFailoverAccountRepo{accounts: accounts}},
		nil, nil, nil, nil, nil, nil, cfg, nil, concurrency, nil, rateLimit, nil, upstream,
		nil, nil, nil, nil, nil, nil, nil, nil,
	)
	billing := service.NewBillingCacheService(nil, nil, nil, nil, nil, nil, cfg, nil)
	t.Cleanup(billing.Stop)
	h := NewOpenAIGatewayHandler(gateway, concurrency, billing, service.NewAPIKeyService(nil, nil, nil, nil, nil, nil, cfg), nil, nil, nil, nil, cfg)
	h.maxAccountSwitches = 3
	h.concurrencyHelper = NewConcurrencyHelper(concurrency, SSEPingFormat(": ping\n\n"), time.Millisecond)
	return h
}

func imageAdapterFailoverContext(t *testing.T, stream bool) (*httptest.ResponseRecorder, *gin.Context) {
	t.Helper()
	rec := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(rec)
	body := imageAdapterFailoverBody
	if stream {
		body = `{"model":"gpt-image-1","prompt":"edit","stream":true,"images":[{"image_url":"data:image/png;base64,AA=="}]}`
	}
	c.Request = httptest.NewRequest(http.MethodPost, "/v1/images/edits", bytes.NewBufferString(body))
	c.Request.Header.Set("Content-Type", "application/json")
	groupID := int64(98471)
	c.Set(string(middleware2.ContextKeyAPIKey), &service.APIKey{ID: 99, GroupID: &groupID, Group: &service.Group{ID: groupID, AllowImageGeneration: true}, User: &service.User{ID: 100}})
	c.Set(string(middleware2.ContextKeyUser), middleware2.AuthSubject{UserID: 100, Concurrency: 1})
	return rec, c
}

func assertImageAdapterFailover400(t *testing.T, rec *httptest.ResponseRecorder) {
	t.Helper()
	require.Equal(t, http.StatusBadRequest, rec.Code, rec.Body.String())
	require.JSONEq(t, `{"error":{"type":"invalid_request_error","message":"image URL adapter requires HTTPS URLs"}}`, rec.Body.String())
}

func TestImageAdapterFailoverMixedPool(t *testing.T) {
	gin.SetMode(gin.TestMode)
	slots := &imageAdapterFailoverSlots{}
	upstream := &imageAdapterFailoverTransport{}
	h := newImageAdapterFailoverHandler(t, []service.Account{imageAdapterFailoverAccount(1, true), imageAdapterFailoverAccount(2, false)}, slots, upstream)
	rec, c := imageAdapterFailoverContext(t, false)
	h.Images(c)
	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
	require.JSONEq(t, `{"created":1,"data":[{"url":"https://example.com/result.png"}]}`, rec.Body.String())
	require.Equal(t, []int64{2}, upstream.accounts, "adapter rejects locally; only passthrough performs upstream I/O")
	require.JSONEq(t, imageAdapterFailoverBody, string(upstream.body), "passthrough receives the original request, not a prior adaptation")
	slots.assertReleased(t, []int64{1, 2})
	_, penalized := c.Get(service.OpsUpstreamErrorsKey)
	require.False(t, penalized, "local compatibility rejection is not an upstream failure")
}

func TestImageAdapterFailoverUncommittedStreamSwitches(t *testing.T) {
	gin.SetMode(gin.TestMode)
	slots := &imageAdapterFailoverSlots{}
	upstream := &imageAdapterFailoverTransport{stream: true}
	h := newImageAdapterFailoverHandler(t, []service.Account{imageAdapterFailoverAccount(1, true), imageAdapterFailoverAccount(2, false)}, slots, upstream)
	rec, c := imageAdapterFailoverContext(t, true)
	h.Images(c)
	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
	require.Equal(t, "text/event-stream", rec.Header().Get("Content-Type"))
	require.Contains(t, rec.Body.String(), "event: image_generation.completed\n")
	require.NotContains(t, rec.Body.String(), "event: error")
	require.NotContains(t, rec.Body.String(), imageAdapterFailoverMessage)
	require.Equal(t, []int64{2}, upstream.accounts)
	slots.assertReleased(t, []int64{1, 2})
}

func TestImageAdapterFailoverExhaustionPreserves400(t *testing.T) {
	gin.SetMode(gin.TestMode)
	for _, tc := range []struct {
		name        string
		maxSwitches int
		accounts    []service.Account
		want        []int64
	}{
		{"no-compatible-account", 3, []service.Account{imageAdapterFailoverAccount(1, true), imageAdapterFailoverAccount(2, true)}, []int64{1, 2}},
		{"bounded-switches", 1, []service.Account{imageAdapterFailoverAccount(1, true), imageAdapterFailoverAccount(2, true), imageAdapterFailoverAccount(3, true), imageAdapterFailoverAccount(4, false)}, []int64{1, 2}},
		{"switches-disabled", 0, []service.Account{imageAdapterFailoverAccount(1, true), imageAdapterFailoverAccount(2, false)}, []int64{1}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			slots := &imageAdapterFailoverSlots{}
			upstream := &imageAdapterFailoverTransport{}
			h := newImageAdapterFailoverHandler(t, tc.accounts, slots, upstream)
			h.maxAccountSwitches = tc.maxSwitches
			rec, c := imageAdapterFailoverContext(t, false)
			h.Images(c)
			assertImageAdapterFailover400(t, rec)
			require.Empty(t, upstream.accounts)
			slots.assertReleased(t, tc.want)
			_, penalized := c.Get(service.OpsUpstreamErrorsKey)
			require.False(t, penalized)
		})
	}
}

func TestImageAdapterFailoverCommittedStreamingDoesNotSwitch(t *testing.T) {
	gin.SetMode(gin.TestMode)
	for _, mode := range []string{"wait-heartbeat", "headers-only", "semantic-event"} {
		t.Run(mode, func(t *testing.T) {
			slots := &imageAdapterFailoverSlots{waitForPing: mode == "wait-heartbeat"}
			upstream := &imageAdapterFailoverTransport{}
			h := newImageAdapterFailoverHandler(t, []service.Account{imageAdapterFailoverAccount(1, true), imageAdapterFailoverAccount(2, false)}, slots, upstream)
			rec, c := imageAdapterFailoverContext(t, true)
			if mode != "wait-heartbeat" {
				// Commit during scheduler admission without setting the handler's
				// streamStarted flag: the actual writer is the replay barrier.
				slots.beforeAcquire = func(int64) {
					c.Header("Content-Type", "text/event-stream")
					if mode == "semantic-event" {
						_, err := c.Writer.WriteString("event: image_generation.partial_image\ndata: {}\n\n")
						require.NoError(t, err)
					}
					c.Writer.Flush()
				}
			}
			h.Images(c)
			require.Equal(t, http.StatusOK, rec.Code)
			require.Equal(t, "text/event-stream", rec.Header().Get("Content-Type"))
			body := rec.Body.String()
			if mode == "wait-heartbeat" {
				require.Contains(t, body, ": ping\n\n")
			}
			if mode == "semantic-event" {
				require.Contains(t, body, "event: image_generation.partial_image\ndata: {}\n\n")
			}
			frames := bytes.Split([]byte(body), []byte("event: error\ndata: "))
			require.Len(t, frames, 2, "exactly one terminal SSE error, never a raw JSON suffix")
			require.JSONEq(t, `{"error":{"type":"invalid_request_error","message":"image URL adapter requires HTTPS URLs"}}`, string(bytes.TrimSpace(frames[1])))
			require.Empty(t, upstream.accounts, "committed output forbids switching even though passthrough is available")
			slots.assertReleased(t, []int64{1})
		})
	}
}

func TestImageAdapterFailoverPreservesUpstreamFailure(t *testing.T) {
	gin.SetMode(gin.TestMode)
	for _, adapterFirst := range []bool{false, true} {
		t.Run(fmt.Sprintf("adapter-first-%t", adapterFirst), func(t *testing.T) {
			slots := &imageAdapterFailoverSlots{}
			upstream := &imageAdapterFailoverTransport{status: http.StatusInternalServerError}
			h := newImageAdapterFailoverHandler(t, []service.Account{imageAdapterFailoverAccount(1, adapterFirst), imageAdapterFailoverAccount(2, !adapterFirst)}, slots, upstream)
			rec, c := imageAdapterFailoverContext(t, false)
			h.Images(c)
			require.Equal(t, http.StatusBadGateway, rec.Code, rec.Body.String())
			require.NotContains(t, rec.Body.String(), imageAdapterFailoverMessage, "local incompatibility must not replace an actual compatible upstream failure")
			wantAccount := int64(1)
			if adapterFirst {
				wantAccount = 2
			}
			require.Equal(t, []int64{wantAccount}, upstream.accounts)
			slots.assertReleased(t, []int64{1, 2})
		})
	}
}

func TestImageAdapterFailoverCommittedJSONDoesNotSwitch(t *testing.T) {
	gin.SetMode(gin.TestMode)
	slots := &imageAdapterFailoverSlots{}
	upstream := &imageAdapterFailoverTransport{}
	h := newImageAdapterFailoverHandler(t, []service.Account{imageAdapterFailoverAccount(1, true), imageAdapterFailoverAccount(2, false)}, slots, upstream)
	rec, c := imageAdapterFailoverContext(t, false)
	slots.beforeAcquire = func(int64) {
		// Same client-visible whitespace/status commitment as the JSON keepalive.
		c.Header("Content-Type", "application/json; charset=utf-8")
		_, err := c.Writer.WriteString(" \n")
		require.NoError(t, err)
		c.Writer.Flush()
	}
	h.Images(c)
	require.Equal(t, http.StatusOK, rec.Code)
	require.JSONEq(t, `{"error":{"type":"invalid_request_error","message":"image URL adapter requires HTTPS URLs"}}`, rec.Body.String())
	require.NotContains(t, rec.Body.String(), "event:")
	require.Empty(t, upstream.accounts)
	slots.assertReleased(t, []int64{1})
}

func TestImageAdapterFailoverCanceledClientDoesNotSwitch(t *testing.T) {
	gin.SetMode(gin.TestMode)
	slots := &imageAdapterFailoverSlots{}
	upstream := &imageAdapterFailoverTransport{}
	h := newImageAdapterFailoverHandler(t, []service.Account{imageAdapterFailoverAccount(1, true), imageAdapterFailoverAccount(2, false)}, slots, upstream)
	rec, c := imageAdapterFailoverContext(t, false)
	ctx, cancel := context.WithCancel(c.Request.Context())
	defer cancel()
	c.Request = c.Request.WithContext(ctx)
	slots.beforeAcquire = func(int64) { cancel() }
	h.Images(c)
	require.Empty(t, rec.Body.String(), "do not fabricate an exhausted-account error after disconnect")
	require.Empty(t, upstream.accounts)
	slots.assertReleased(t, []int64{1})
}

type imageAdapterFailoverHealthSettings struct{ service.SettingRepository }

func (imageAdapterFailoverHealthSettings) GetMultiple(context.Context, []string) (map[string]string, error) {
	return map[string]string{}, nil
}

func (imageAdapterFailoverHealthSettings) GetValue(_ context.Context, key string) (string, error) {
	if key == service.SettingKeyOpenAIAPIKeyHealthBreakerSettings {
		return `{"enabled":true,"failure_threshold":3,"window_minutes":5,"cooldown_minutes":1}`, nil
	}
	return "", service.ErrSettingNotFound
}

type imageAdapterFailoverHealthCache struct{ failures []int64 }

func (c *imageAdapterFailoverHealthCache) RecordOpenAIAPIKeyHealthFailure(_ context.Context, id int64, _, _ int) (int64, bool, error) {
	c.failures = append(c.failures, id)
	return 1, false, nil
}

func TestImageAdapterFailoverDoesNotPenalizeAccountHealth(t *testing.T) {
	gin.SetMode(gin.TestMode)
	account := imageAdapterFailoverAccount(1, true)
	account.Credentials["pool_mode"] = true
	accounts := []service.Account{account, imageAdapterFailoverAccount(2, false)}
	repo := openAIImagesSizeRoutingAccountRepo{openAIImagesFailoverAccountRepo{accounts: accounts}}
	rates := service.NewRateLimitService(repo, nil, &config.Config{}, nil, nil)
	rates.SetSettingService(service.NewSettingService(imageAdapterFailoverHealthSettings{}, &config.Config{}))
	health := &imageAdapterFailoverHealthCache{}
	rates.SetOpenAIAPIKeyHealthCache(health)
	// Positive control: the configured breaker really records an eligible error.
	rates.ObserveOpenAIAPIKeyHealthFailure(context.Background(), &account, &service.UpstreamFailoverError{StatusCode: http.StatusBadGateway})
	require.Equal(t, []int64{1}, health.failures)
	health.failures = nil
	slots := &imageAdapterFailoverSlots{}
	upstream := &imageAdapterFailoverTransport{}
	h := newImageAdapterFailoverHandler(t, accounts, slots, upstream, rates)
	rec, c := imageAdapterFailoverContext(t, false)
	h.Images(c)
	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
	require.Empty(t, health.failures, "local account-format incompatibility must not count against the real health breaker")
	require.Equal(t, []int64{2}, upstream.accounts)
	slots.assertReleased(t, []int64{1, 2})
}
