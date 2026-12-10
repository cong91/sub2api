package service

import (
	"bytes"
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"
)

func TestImageAdapterRejectsDuplicateImagesKeys(t *testing.T) {
	for _, body := range []string{
		`{"model":"gpt-image-1","images":[{"image_url":"https://example.com/one.png"}],"images":[{"image_url":"https://example.com/two.png"}]}`,
		`{"model":"gpt-image-1","images":[{"image_url":"https://example.com/one.png"}],"imag\u0065s":[{"image_url":"https://example.com/two.png"}]}`,
	} {
		account := &Account{Extra: map[string]any{"openai_image_edit_format": "url_array"}}
		_, err := adaptOpenAIImageEditRequest([]byte(body), &OpenAIImagesRequest{Endpoint: openAIImagesEditsEndpoint}, account)
		var adapterErr *OpenAIImageAdapterInputError
		require.ErrorAs(t, err, &adapterErr)

		account.Extra = nil
		unchanged, err := adaptOpenAIImageEditRequest([]byte(body), &OpenAIImagesRequest{Endpoint: openAIImagesEditsEndpoint}, account)
		require.NoError(t, err)
		require.Equal(t, body, string(unchanged))
	}
}

func TestForwardImagesURLArrayAdapter(t *testing.T) {
	gin.SetMode(gin.TestMode)
	cases := []struct {
		name    string
		format  any
		images  string
		want    string
		wantErr bool
	}{
		{"configured", "url_array", `[{"image_url":"https://example.com/one.png"},{"image_url":"https://example.com/two.png"}]`, `["https://example.com/one.png","https://example.com/two.png"]`, false},
		{"default passthrough", nil, `[{"image_url":"https://example.com/one.png"}]`, `[{"image_url":"https://example.com/one.png"}]`, false},
		{"unknown profile", "unknown", `[{"image_url":"https://example.com/one.png"}]`, "", true},
		{"data URL rejected", "url_array", `[{"image_url":"data:image/png;base64,AA=="}]`, "", true},
		{"extra image fields rejected", "url_array", `[{"image_url":"https://example.com/one.png","detail":"high"}]`, "", true},
		{"duplicate image url rejected", "url_array", `[{"image_url":"https://example.com/one.png","image_url":"https://example.com/two.png"}]`, "", true},
		{"invalid list member rejected", "url_array", `[{"image_url":"https://example.com/one.png"},{}]`, "", true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			body := []byte(`{"model":"gemini-3.1-flash-image-preview","prompt":"edit","images":` + tc.images + `,"quality":"1k","custom_option":true}`)
			rec := httptest.NewRecorder()
			c, _ := gin.CreateTestContext(rec)
			c.Request = httptest.NewRequest(http.MethodPost, "/v1/images/edits", bytes.NewReader(body))
			c.Request.Header.Set("Content-Type", "application/json")
			upstream := &httpUpstreamRecorder{resp: &http.Response{StatusCode: http.StatusOK, Header: http.Header{"Content-Type": []string{"application/json"}}, Body: io.NopCloser(strings.NewReader(`{"data":[{"url":"https://example.com/result.png"}]}`))}}
			svc := &OpenAIGatewayService{cfg: &config.Config{}, httpUpstream: upstream}
			parsed, err := svc.ParseOpenAIImagesRequest(c, body)
			if tc.name == "invalid list member rejected" {
				// Upstream validation now rejects malformed images before the adapter.
				require.ErrorContains(t, err, "images[].image_url is required")
				require.Nil(t, upstream.lastReq)
				_, adapterErr := adaptOpenAIImageEditRequest(body, &OpenAIImagesRequest{Endpoint: openAIImagesEditsEndpoint}, &Account{Extra: map[string]any{"openai_image_edit_format": "url_array"}})
				var inputErr *OpenAIImageAdapterInputError
				require.ErrorAs(t, adapterErr, &inputErr)
				return
			}
			require.NoError(t, err)
			account := &Account{Platform: PlatformOpenAI, Type: AccountTypeAPIKey, Credentials: map[string]any{"api_key": "test", "base_url": "https://image-upstream.example/v1", "model_mapping": map[string]any{"gemini-3.1-flash-image-preview": "gpt-image-1"}}, Extra: map[string]any{}}
			if tc.format != nil {
				account.Extra["openai_image_edit_format"] = tc.format
			}
			_, err = svc.ForwardImages(context.Background(), c, account, body, parsed, "")
			if tc.wantErr {
				require.Error(t, err)
				require.Nil(t, upstream.lastReq)
				return
			}
			require.NoError(t, err)
			require.JSONEq(t, tc.want, gjson.GetBytes(upstream.lastBody, "images").Raw)
			require.Equal(t, "gpt-image-1", gjson.GetBytes(upstream.lastBody, "model").String())
			require.Equal(t, "1k", gjson.GetBytes(upstream.lastBody, "quality").String())
			require.True(t, gjson.GetBytes(upstream.lastBody, "custom_option").Bool())
		})
	}
}
