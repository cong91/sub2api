package service

import (
	"encoding/json"
	"fmt"
	"net/url"
	"strings"

	"github.com/tidwall/gjson"
	"github.com/tidwall/sjson"
)

// OpenAIImageAdapterInputError identifies an unsupported client request before upstream I/O.
type OpenAIImageAdapterInputError struct{ Message string }

func (e *OpenAIImageAdapterInputError) Error() string { return e.Message }

// adaptOpenAIImageEditRequest applies an explicitly configured upstream wire
// format after account selection. Unconfigured accounts retain passthrough.
func adaptOpenAIImageEditRequest(body []byte, parsed *OpenAIImagesRequest, account *Account) ([]byte, error) {
	raw, configured := account.Extra["openai_image_edit_format"]
	if !configured || raw == nil {
		return body, nil
	}
	format, ok := raw.(string)
	if !ok {
		return nil, fmt.Errorf("invalid account image edit format")
	}
	switch format {
	case "", "passthrough":
		return body, nil
	case "url_array":
	default:
		return nil, fmt.Errorf("unsupported account image edit format")
	}
	if parsed.Multipart {
		return nil, &OpenAIImageAdapterInputError{Message: "configured image provider requires JSON image URLs; multipart uploads are not supported"}
	}
	imageFields := 0
	gjson.ParseBytes(body).ForEach(func(key, _ gjson.Result) bool {
		if key.String() == "images" {
			imageFields++
		}
		return true
	})
	if imageFields > 1 {
		return nil, &OpenAIImageAdapterInputError{Message: "duplicate images fields are not supported by the image URL adapter"}
	}
	images := gjson.GetBytes(body, "images")
	if !images.IsArray() {
		return nil, &OpenAIImageAdapterInputError{Message: "images must be an array of image URL objects"}
	}
	urls := make([]string, 0, len(images.Array()))
	for _, image := range images.Array() {
		if !image.IsObject() {
			return nil, &OpenAIImageAdapterInputError{Message: "each image must be an image URL object"}
		}
		fieldCount := 0
		image.ForEach(func(_, _ gjson.Result) bool {
			fieldCount++
			return true
		})
		value := image.Get("image_url")
		if fieldCount != 1 || value.Type != gjson.String {
			return nil, &OpenAIImageAdapterInputError{Message: "image URL adapter requires an image_url string and does not support additional image fields"}
		}
		u, err := url.Parse(value.String())
		if err != nil || u.Scheme != "https" || u.Hostname() == "" || u.User != nil || strings.ContainsAny(value.String(), "\r\n") {
			return nil, &OpenAIImageAdapterInputError{Message: "image URL adapter requires HTTPS URLs"}
		}
		urls = append(urls, value.String())
	}
	if len(urls) == 0 {
		return nil, &OpenAIImageAdapterInputError{Message: "at least one image URL is required"}
	}
	encoded, err := json.Marshal(urls)
	if err != nil {
		return nil, fmt.Errorf("encode image URLs: %w", err)
	}
	updated, err := sjson.SetRawBytes(body, "images", encoded)
	if err != nil {
		return nil, fmt.Errorf("adapt image URLs: %w", err)
	}
	return updated, nil
}
