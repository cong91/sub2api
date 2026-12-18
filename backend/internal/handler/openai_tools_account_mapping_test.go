//go:build unit

package handler

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"
)

func TestOpenAIToolRoutingUsesAccountMappedModel(t *testing.T) {
	testOpenAIToolRoutingUsesAccountMappedModel(t)
}

func TestOpenAIToolRoutingUsesAccountMappedModelAdvancedScheduler(t *testing.T) {
	service.EnableOpenAIAdvancedSchedulerStickyWeightedForTest(t)
	testOpenAIToolRoutingUsesAccountMappedModel(t)
}

func TestOpenAIResponsesRequestRequiresResponsesForAdditionalTools(t *testing.T) {
	for _, tc := range []struct {
		name string
		body string
		want bool
	}{
		{"function", `{"input":[{"type":"additional_tools","tools":[{"type":"function","name":"lookup"}]}]}`, true},
		{"string_shorthand", `{"input":["hello",{"type":"additional_tools","tools":["exec"]}]}`, true},
		{"empty_top_level", `{"tools":[],"functions":[],"input":[{"type":"additional_tools","tools":[{"type":"function","name":"lookup"}]}]}`, true},
		{"empty", `{"input":[{"type":"additional_tools","tools":[]}]}`, false},
		{"null", `{"input":[{"type":"additional_tools","tools":null}]}`, false},
		{"missing", `{"input":[{"type":"additional_tools"}]}`, false},
		{"non_additional_item", `{"input":[{"type":"message","tools":[{"type":"function","name":"lookup"}]}]}`, false},
		{"string_tools", `{"input":[{"type":"additional_tools","tools":"not-an-array"}]}`, false},
		{"object_tools", `{"input":[{"type":"additional_tools","tools":{"type":"function","name":"lookup"}}]}`, false},
		{"invalid_tool", `{"input":[{"type":"additional_tools","tools":[123]}]}`, false},
		{"invalid_after_valid", `{"input":[{"type":"additional_tools","tools":[{"type":"function","name":"lookup"}]},{"type":"additional_tools","tools":false}]}`, false},
		{"string_input", `{"tools":[],"functions":[],"input":"additional_tools"}`, false},
		{"legacy_functions_ignored", `{"functions":[{"name":"lookup"}],"input":"hello"}`, false},
		{"top_level_tool", `{"tools":[{"type":"function","name":"lookup"}],"input":"hello"}`, true},
		{"top_level_string_shorthand", `{"tools":["exec"],"input":"hello"}`, true},
		{"top_level_invalid_number", `{"tools":[123],"input":"hello"}`, false},
		{"top_level_invalid_name", `{"tools":[{"type":"function","name":123}],"input":"hello"}`, false},
		{"invalid_tools_with_additional", `{"tools":"bad","input":[{"type":"additional_tools","tools":["exec"]}]}`, false},
		{"valid_tools_with_invalid_additional", `{"tools":[{"type":"function","name":"lookup"}],"input":[{"type":"additional_tools","tools":false}]}`, false},
		{"valid_tools_with_invalid_item", `{"tools":[{"type":"function","name":"lookup"}],"input":[{"type":123}]}`, false},
		{"valid_tools_with_invalid_stream", `{"tools":[{"type":"function","name":"lookup"}],"stream":"false","input":"hello"}`, false},
		{"functions_and_additional", `{"functions":[{"name":"unused"}],"input":[{"type":"additional_tools","tools":["exec"]}]}`, true},
		{"ignored_message_tools", `{"tools":["exec"],"input":[{"type":"message","tools":"bad"}]}`, true},
		{"conflicting_discovery", `{"tools":[{"type":"tool_search"},{"type":"function","name":"inspect","parameters":{"type":"object"}}],"input":[{"type":"tool_search_output","status":"completed","tools":[{"type":"function","name":"inspect","parameters":{"type":"string"}}]}]}`, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			require.Equal(t, tc.want, openAIResponsesRequestRequiresResponsesForToolCalls("gpt-6.1-sol", service.PlatformOpenAI, []byte(tc.body)))
			require.False(t, openAIResponsesRequestRequiresResponsesForToolCalls("gpt-5.4", service.PlatformOpenAI, []byte(tc.body)))
			require.False(t, openAIResponsesRequestRequiresResponsesForToolCalls("gpt-6.1-sol", service.PlatformGrok, []byte(tc.body)))
		})
	}
}

func TestOpenAIChatToolCompatibilityIgnoresResponsesInput(t *testing.T) {
	body := []byte(`{"model":"gpt-6.1-sol","messages":[{"role":"user","content":"hello"}],"input":[{"type":"additional_tools","tools":[{"type":"function","name":"lookup"}]}]}`)
	require.False(t, openAIRequestRequiresResponsesForToolCalls("gpt-6.1-sol", service.PlatformOpenAI, body))
}

func testOpenAIToolRoutingUsesAccountMappedModel(t *testing.T) {
	t.Helper()
	gin.SetMode(gin.TestMode)
	for _, route := range []string{"responses", "chat/completions"} {
		t.Run(route, func(t *testing.T) {
			for _, tc := range []struct {
				name          string
				requested     string
				mapped        []string
				responses     []bool
				unprobed      bool
				withoutTools  bool
				noSwitches    bool
				wantAccountID int64
				wantModel     string
				wantEndpoint  string
			}{
				{
					name: "responses_model_mapped_to_chat_model", requested: "gpt-6.1-sol",
					mapped: []string{"gpt-5.4"}, responses: []bool{false},
					wantAccountID: 1, wantModel: "gpt-5.4", wantEndpoint: "chat/completions",
				},
				{
					name: "skip_incompatible_mapping_before_chat_mapping", requested: "gpt-6.1-sol",
					mapped: []string{"gpt-6.1-sol", "gpt-5.4"}, responses: []bool{false, false},
					wantAccountID: 2, wantModel: "gpt-5.4", wantEndpoint: "chat/completions",
				},
				{
					name: "alias_mapped_to_responses_model", requested: "public-alias",
					mapped: []string{"gpt-6.1-sol", "gpt-6.1-sol"}, responses: []bool{false, true},
					wantAccountID: 2, wantModel: "gpt-6.1-sol", wantEndpoint: "responses",
				},
				{
					name: "no_chat_fallback_for_mapped_responses_model", requested: "public-alias",
					mapped: []string{"gpt-6.1-sol"}, responses: []bool{false},
				},
				{
					name: "mapping_rejection_obeys_switch_budget", requested: "public-alias",
					mapped: []string{"gpt-6.1-sol", "gpt-5.4"}, responses: []bool{false, false}, noSwitches: true,
				},
				{
					name: "unprobed_keeps_responses_default", requested: "gpt-6.1-sol",
					mapped: []string{"gpt-6.1-sol"}, responses: []bool{false}, unprobed: true,
					wantAccountID: 1, wantModel: "gpt-6.1-sol", wantEndpoint: "responses",
				},
				{
					name: "plain_text_keeps_chat_fallback", requested: "gpt-6.1-sol",
					mapped: []string{"gpt-6.1-sol"}, responses: []bool{false}, withoutTools: true,
					wantAccountID: 1, wantModel: "gpt-6.1-sol", wantEndpoint: "chat/completions",
				},
			} {
				t.Run(tc.name, func(t *testing.T) {
					accounts := solToolsTestAccounts(tc.responses...)
					for i := range accounts {
						accounts[i].Credentials["model_mapping"] = map[string]any{tc.requested: tc.mapped[i]}
						if tc.unprobed {
							delete(accounts[i].Extra, "openai_responses_supported")
						}
					}
					before, err := json.Marshal(accounts)
					require.NoError(t, err)
					response := `{"id":"chat_tools","model":"` + tc.wantModel + `","choices":[{"message":{"role":"assistant","content":"ok"},"finish_reason":"stop"}],"usage":{"prompt_tokens":1,"completion_tokens":1}}`
					contentType := "application/json"
					if tc.wantEndpoint == "responses" {
						response = solToolsTestResponse
						if route == "chat/completions" {
							// The Chat bridge requests a Responses stream even for a buffered client.
							contentType = "text/event-stream"
							response = "event: response.completed\ndata: {\"type\":\"response.completed\",\"response\":" + response + "}\n\n"
						}
					}
					upstream := newAstraProCapturedUpstream(&http.Response{
						StatusCode: http.StatusOK, Header: http.Header{"Content-Type": []string{contentType}},
						Body: io.NopCloser(strings.NewReader(response)),
					})
					h, repo := newSolToolsFailoverHandler(t, accounts, upstream)
					// Keep the advanced scheduler's first candidate deterministic.
					h.cfg.Gateway.OpenAIWS.LBTopK = 1
					h.cfg.Gateway.OpenAIWS.SchedulerScoreWeights.Priority = 1
					if tc.noSwitches {
						h.maxAccountSwitches = 0
					}
					input := `"input":"hello"`
					tools := `,"tools":[{"type":"function","name":"lookup","parameters":{"type":"object"}}]`
					if route == "chat/completions" {
						input = `"messages":[{"role":"user","content":"hello"}]`
						tools = `,"tools":[{"type":"function","function":{"name":"lookup","parameters":{"type":"object"}}}]`
					}
					if tc.withoutTools {
						tools = ""
					}
					body := fmt.Sprintf(`{"model":%q,%s,"stream":false%s}`, tc.requested, input, tools)
					c, rec := newAstraProFailoverContext(t, body)
					c.Request.URL.Path = "/v1/" + route
					if route == "responses" {
						h.Responses(c)
					} else {
						h.ChatCompletions(c)
					}

					urls, accountIDs, bodies := upstream.snapshot()
					if tc.wantAccountID == 0 {
						require.Empty(t, accountIDs, "Responses-only tool calls must never reach a Chat upstream")
						require.Equal(t, http.StatusBadRequest, rec.Code, rec.Body.String())
						require.Equal(t, "invalid_request_error", gjson.GetBytes(rec.Body.Bytes(), "error.type").String())
						require.Contains(t, rec.Body.String(), "requires Responses for tool calls")
					} else {
						require.Equal(t, []int64{tc.wantAccountID}, accountIDs, rec.Body.String())
						require.Equal(t, []string{"https://upstream.example/v1/" + tc.wantEndpoint}, urls)
						require.Len(t, bodies, 1)
						require.Equal(t, tc.wantModel, gjson.GetBytes(bodies[0], "model").String())
						if !tc.withoutTools {
							require.Len(t, gjson.GetBytes(bodies[0], "tools").Array(), 1)
							name := gjson.GetBytes(bodies[0], "tools.0.name").String()
							if tc.wantEndpoint == "chat/completions" {
								name = gjson.GetBytes(bodies[0], "tools.0.function.name").String()
							}
							require.Equal(t, "lookup", name)
						}
						require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
					}
					require.Empty(t, repo.errorIDs())
					require.Empty(t, repo.rateLimitedAccountIDs())
					after, err := json.Marshal(accounts)
					require.NoError(t, err)
					require.JSONEq(t, string(before), string(after), "local routing must not mutate capability or account state")
					_, upstreamError := c.Get(service.OpsUpstreamStatusCodeKey)
					require.False(t, upstreamError)
				})
			}
		})
	}
}
