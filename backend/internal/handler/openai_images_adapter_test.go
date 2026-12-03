//go:build unit

package handler

import (
	"bytes"
	"io"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"testing"

	middleware2 "github.com/Wei-Shaw/sub2api/internal/server/middleware"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"
)

type imageAdapterUpstream struct {
	service.HTTPUpstream
	body      []byte
	accountID int64
}

func (u *imageAdapterUpstream) Do(req *http.Request, _ string, accountID int64, _ int) (*http.Response, error) {
	var err error
	u.body, err = io.ReadAll(req.Body)
	if err != nil {
		return nil, err
	}
	u.accountID = accountID
	return &http.Response{StatusCode: http.StatusOK, Header: http.Header{"Content-Type": []string{"application/json"}}, Body: io.NopCloser(bytes.NewBufferString(`{"created":1,"data":[{"url":"https://example.com/result.png"}]}`))}, nil
}

func TestImageAdapterHandlerForwardsSelectedAccount(t *testing.T) {
	gin.SetMode(gin.TestMode)
	for _, tc := range []struct {
		name  string
		extra map[string]any
		want  string
	}{
		{"url-array", map[string]any{"openai_image_edit_format": "url_array"}, `["https://example.com/input.png"]`},
		{"passthrough", nil, `[{"image_url":"https://example.com/input.png"}]`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			account := service.Account{ID: 1, Platform: service.PlatformOpenAI, Type: service.AccountTypeAPIKey, Status: service.StatusActive, Schedulable: true, Credentials: map[string]any{"api_key": "test"}, Extra: tc.extra}
			upstream := &imageAdapterUpstream{}
			h := newOpenAIImagesSizeRoutingTestHandler(t, []service.Account{account}, upstream)
			rec := httptest.NewRecorder()
			c, _ := gin.CreateTestContext(rec)
			c.Request = httptest.NewRequest(http.MethodPost, "/v1/images/edits", bytes.NewBufferString(`{"model":"gpt-image-1","prompt":"edit","images":[{"image_url":"https://example.com/input.png"}],"quality":"high"}`))
			c.Request.Header.Set("Content-Type", "application/json")
			groupID := int64(98740)
			c.Set(string(middleware2.ContextKeyAPIKey), &service.APIKey{ID: 99, GroupID: &groupID, Group: &service.Group{ID: groupID, AllowImageGeneration: true}, User: &service.User{ID: 100}})
			c.Set(string(middleware2.ContextKeyUser), middleware2.AuthSubject{UserID: 100, Concurrency: 0})
			h.Images(c)
			require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
			require.EqualValues(t, 1, upstream.accountID)
			require.JSONEq(t, tc.want, gjson.GetBytes(upstream.body, "images").Raw)
			require.Equal(t, "high", gjson.GetBytes(upstream.body, "quality").String())
			require.Equal(t, "https://example.com/result.png", gjson.GetBytes(rec.Body.Bytes(), "data.0.url").String())
		})
	}
}

func TestReviewImageAdapterValidationHTTPStatus(t *testing.T) {
	gin.SetMode(gin.TestMode)
	var upload bytes.Buffer
	mw := multipart.NewWriter(&upload)
	require.NoError(t, mw.WriteField("model", "gpt-image-1"))
	require.NoError(t, mw.WriteField("prompt", "edit"))
	f, err := mw.CreateFormFile("image", "input.png")
	require.NoError(t, err)
	_, err = f.Write([]byte("test image bytes; adapter must reject multipart before provider IO"))
	require.NoError(t, err)
	require.NoError(t, mw.Close())
	tests := []struct{ name, ct, body string }{
		{"data-url", "application/json", `{"model":"gpt-image-1","prompt":"edit","images":[{"image_url":"data:image/png;base64,AA=="}]}`},
		{"extra-field", "application/json", `{"model":"gpt-image-1","prompt":"edit","images":[{"image_url":"https://example.com/a.png","detail":"high"}]}`},
		{"invalid-member", "application/json", `{"model":"gpt-image-1","prompt":"edit","images":[{"image_url":"https://example.com/a.png"},{}]}`},
		{"multipart", mw.FormDataContentType(), upload.String()},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			account := service.Account{ID: 1, Name: "adapter-review", Platform: service.PlatformOpenAI, Type: service.AccountTypeAPIKey, Status: service.StatusActive, Schedulable: true, Credentials: map[string]any{"api_key": "test"}, Extra: map[string]any{"openai_image_edit_format": "url_array"}}
			upstream := &openAIImagesFailoverHTTPUpstream{}
			h := newOpenAIImagesSizeRoutingTestHandler(t, []service.Account{account}, upstream)
			rec := httptest.NewRecorder()
			c, _ := gin.CreateTestContext(rec)
			c.Request = httptest.NewRequest(http.MethodPost, "/v1/images/edits", bytes.NewBufferString(tc.body))
			c.Request.Header.Set("Content-Type", tc.ct)
			groupID := int64(98740)
			c.Set(string(middleware2.ContextKeyAPIKey), &service.APIKey{ID: 99, GroupID: &groupID, Group: &service.Group{ID: groupID, AllowImageGeneration: true}, User: &service.User{ID: 100}})
			c.Set(string(middleware2.ContextKeyUser), middleware2.AuthSubject{UserID: 100, Concurrency: 0})
			h.Images(c)
			require.Empty(t, upstream.calls(), "invalid adapter inputs must never invoke a provider")
			t.Logf("status=%d body=%s", rec.Code, rec.Body.String())
			require.Equal(t, http.StatusBadRequest, rec.Code, "adapter input rejection is a client error, not an upstream failure")
			require.Equal(t, "invalid_request_error", gjson.GetBytes(rec.Body.Bytes(), "error.type").String())
		})
	}
}
