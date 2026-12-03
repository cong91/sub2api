//go:build unit

package handler

import (
	"bytes"
	"context"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	middleware2 "github.com/Wei-Shaw/sub2api/internal/server/middleware"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

type imageAdapterWaitingCache struct {
	service.ConcurrencyCache
	attempts int
}

func (c *imageAdapterWaitingCache) AcquireUserSlot(_ context.Context, _ int64, _ int, _ string) (bool, error) {
	c.attempts++
	return c.attempts > 1, nil
}
func (*imageAdapterWaitingCache) ReleaseUserSlot(context.Context, int64, string) error { return nil }
func (*imageAdapterWaitingCache) IncrementWaitCount(context.Context, int64, int) (bool, error) {
	return true, nil
}
func (*imageAdapterWaitingCache) DecrementWaitCount(context.Context, int64) error { return nil }

func TestImageAdapterStreamingValidationAfterHeartbeat(t *testing.T) {
	gin.SetMode(gin.TestMode)
	account := service.Account{ID: 1, Platform: service.PlatformOpenAI, Type: service.AccountTypeAPIKey, Status: service.StatusActive, Schedulable: true, Credentials: map[string]any{"api_key": "test"}, Extra: map[string]any{"openai_image_edit_format": "url_array"}}
	upstream := &openAIImagesFailoverHTTPUpstream{}
	h := newOpenAIImagesSizeRoutingTestHandler(t, []service.Account{account}, upstream)
	cache := &imageAdapterWaitingCache{}
	h.concurrencyHelper = NewConcurrencyHelper(service.NewConcurrencyService(cache), SSEPingFormat(": ping\n\n"), time.Millisecond)
	rec := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(rec)
	c.Request = httptest.NewRequest(http.MethodPost, "/v1/images/edits", bytes.NewBufferString(`{"model":"gpt-image-1","prompt":"edit","stream":true,"images":[{"image_url":"data:image/png;base64,AA=="}]}`))
	c.Request.Header.Set("Content-Type", "application/json")
	groupID := int64(98740)
	c.Set(string(middleware2.ContextKeyAPIKey), &service.APIKey{ID: 99, GroupID: &groupID, Group: &service.Group{ID: groupID, AllowImageGeneration: true}, User: &service.User{ID: 100}})
	c.Set(string(middleware2.ContextKeyUser), middleware2.AuthSubject{UserID: 100, Concurrency: 1})
	h.Images(c)
	require.Greater(t, cache.attempts, 1)
	require.Equal(t, http.StatusOK, rec.Code, "the heartbeat has already committed status")
	require.Contains(t, rec.Body.String(), ": ping\n\n")
	require.Contains(t, rec.Body.String(), "event: error\ndata: ")
	require.Contains(t, rec.Body.String(), `"type":"invalid_request_error"`)
	require.Empty(t, upstream.calls())
}
