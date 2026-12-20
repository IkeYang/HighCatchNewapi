package controller

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/constant"
	"github.com/QuantumNous/new-api/model"
	"github.com/QuantumNous/new-api/pkg/billingexpr"
	quarantine "github.com/QuantumNous/new-api/pkg/upstream_quarantine"
	relaycommon "github.com/QuantumNous/new-api/relay/common"
	"github.com/QuantumNous/new-api/relaykit/dto"
	"github.com/QuantumNous/new-api/service"
	"github.com/QuantumNous/new-api/setting/operation_setting"
	"github.com/QuantumNous/new-api/setting/system_setting"
	"github.com/QuantumNous/new-api/types"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"
)

func TestGetChannelDefaultBaseURLsUsesBuiltInDefaults(t *testing.T) {
	originalBaseURLs := constant.ChannelBaseURLs
	constant.ChannelBaseURLs = append([]string(nil), originalBaseURLs...)
	constant.ChannelBaseURLs[constant.ChannelTypeDeepSeek] = "https://deepseek.server.example"
	t.Cleanup(func() {
		constant.ChannelBaseURLs = originalBaseURLs
	})

	recorder := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(recorder)
	c.Request = httptest.NewRequest(http.MethodGet, "/api/channel/default_base_urls", nil)
	GetChannelDefaultBaseURLs(c)

	require.Equal(t, http.StatusOK, recorder.Code)
	var response struct {
		Success bool           `json:"success"`
		Data    map[int]string `json:"data"`
	}
	require.NoError(t, common.Unmarshal(recorder.Body.Bytes(), &response))
	require.True(t, response.Success)
	assert.Equal(t, "https://deepseek.server.example", response.Data[constant.ChannelTypeDeepSeek])
	assert.Equal(t, "https://api.openai.com", response.Data[constant.ChannelTypeOpenAI])
	assert.NotContains(t, response.Data, constant.ChannelTypeAzure)
	assert.NotContains(t, response.Data, constant.ChannelTypeNewAPI)
	assert.NotContains(t, response.Data, constant.ChannelTypeTaskPlugin)
}

func TestQuarantineProbeSendsExactTaskAndNeverCustomerBilling(t *testing.T) {
	previousDB, previousLogDB := model.DB, model.LOG_DB
	model.DB, model.LOG_DB = nil, nil
	t.Cleanup(func() { model.DB, model.LOG_DB = previousDB, previousLogDB })
	fetch := system_setting.GetFetchSetting()
	previousFetch := *fetch
	fetch.AllowPrivateIp = true
	fetch.AllowedPorts = []string{"1-65535"}
	t.Cleanup(func() { *fetch = previousFetch })
	service.InitHttpClient()
	requests := make(chan []byte, 1)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		requests <- body
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"id":"test","object":"response","status":"completed","model":"gpt-6-astra","output":[{"type":"message","role":"assistant","status":"completed","content":[{"type":"output_text","text":"<!doctype html><html><body><svg></svg></body></html>"}]}],"usage":{"input_tokens":20,"output_tokens":30,"total_tokens":50}}`)
	}))
	t.Cleanup(server.Close)
	channel := &model.Channel{Type: constant.ChannelTypeOpenAI, Key: "test-only", Status: common.ChannelStatusQuarantined, Name: "quarantine-fixture", Models: quarantine.Model, Group: "default", BaseURL: common.GetPointer(server.URL)}
	result := testChannel(context.Background(), channel, 0, quarantine.Model, string(constant.EndpointTypeOpenAIResponse), false, channelTestOptions{recoveryProbe: true, quarantineProbe: true, configureProbe: configureQuarantineProbeRequest, probeBodyLimit: 2 << 20, group: "default"})
	require.NoError(t, result.localErr)
	require.Nil(t, result.newAPIError)
	require.NotNil(t, result.relayInfo)
	assert.Zero(t, result.relayInfo.UserId)
	assert.Nil(t, result.relayInfo.Billing)
	assert.Nil(t, model.DB)
	html, reason := extractQuarantineHTML(result.responseBody)
	assert.Equal(t, "completed", reason)
	assert.Contains(t, html, "<svg>")
	body := <-requests
	assert.Equal(t, quarantine.Model, gjson.GetBytes(body, "model").String())
	assert.Equal(t, quarantine.Prompt, gjson.GetBytes(body, "input.0.content").String())
	assert.Equal(t, "low", gjson.GetBytes(body, "reasoning.effort").String())
	assert.EqualValues(t, 12000, gjson.GetBytes(body, "max_output_tokens").Int())
	assert.False(t, gjson.GetBytes(body, "stream").Bool())
	// The model picker contains actual upstream identifiers. Channel aliases
	// and parameter overrides must not turn a selected-model probe into another.
	selectedModel := "gpt-6-sol"
	channel.ModelMapping = common.GetPointer(`{"gpt-6-sol":"gpt-6-astra"}`)
	channel.ParamOverride = common.GetPointer(`{"model":"unselected-model","reasoning":{"effort":"high"},"max_output_tokens":999999}`)
	second := testChannel(context.Background(), channel, 0, selectedModel, string(constant.EndpointTypeOpenAIResponse), false, channelTestOptions{recoveryProbe: true, quarantineProbe: true, configureProbe: func(request dto.Request) error {
		request.SetModelName(selectedModel)
		return configureQuarantineProbeRequest(request)
	}, probeBodyLimit: 2 << 20, group: "default"})
	require.NoError(t, second.localErr)
	require.Nil(t, second.newAPIError)
	body = <-requests
	assert.Equal(t, selectedModel, gjson.GetBytes(body, "model").String())
	assert.Equal(t, "low", gjson.GetBytes(body, "reasoning.effort").String())
	assert.EqualValues(t, 12000, gjson.GetBytes(body, "max_output_tokens").Int())
}

func TestQuarantineOnlyAcceptsCompletedHTMLWithSVG(t *testing.T) {
	for _, tc := range []struct{ name, body, reason string }{
		{"truncated", `{"choices":[{"message":{"content":"<html><svg></svg></html>"},"finish_reason":"length"}]}`, "incomplete_output"},
		{"no svg", `{"choices":[{"message":{"content":"<html>Hello</html>"},"finish_reason":"stop"}]}`, "invalid_html"},
		{"complete", `{"choices":[{"message":{"content":"<html><svg></svg></html>"},"finish_reason":"stop"}]}`, "completed"},
		{"error", `{"error":{"message":"no"}}`, "upstream_failure"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, reason := extractQuarantineHTML([]byte(tc.body))
			assert.Equal(t, tc.reason, reason)
		})
	}
}

func TestQuarantineAPIKeyStreamsCompleteHTML(t *testing.T) {
	previousTimeout := constant.StreamingTimeout
	constant.StreamingTimeout = 10
	t.Cleanup(func() { constant.StreamingTimeout = previousTimeout })
	previousDB, previousLogDB := model.DB, model.LOG_DB
	model.DB, model.LOG_DB = nil, nil
	t.Cleanup(func() { model.DB, model.LOG_DB = previousDB, previousLogDB })
	fetch := system_setting.GetFetchSetting()
	previousFetch := *fetch
	fetch.AllowPrivateIp = true
	fetch.AllowedPorts = []string{"1-65535"}
	t.Cleanup(func() { *fetch = previousFetch })
	service.InitHttpClient()
	html := "<!doctype html><html><body><!--" + strings.Repeat("fixture ", 2000) + "--><svg></svg></body></html>"
	for _, endpoint := range []constant.EndpointType{constant.EndpointTypeOpenAIResponse, constant.EndpointTypeOpenAI} {
		t.Run(string(endpoint), func(t *testing.T) {
			bodies := make(chan []byte, 1)
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				body, err := io.ReadAll(r.Body)
				if err != nil {
					http.Error(w, "cannot read fixture request", http.StatusBadRequest)
					return
				}
				bodies <- body
				w.Header().Set("Content-Type", "text/event-stream")
				var event any
				if endpoint == constant.EndpointTypeOpenAIResponse {
					event = map[string]any{"type": "response.completed", "response": map[string]any{
						"id": "test", "status": "completed", "model": quarantine.Model,
						"output": []any{map[string]any{"type": "message", "role": "assistant", "content": []any{map[string]string{"type": "output_text", "text": html}}}},
						"usage":  map[string]int{"input_tokens": 20, "output_tokens": 30, "total_tokens": 50},
					}}
				} else {
					event = map[string]any{"id": "test", "object": "chat.completion.chunk", "model": quarantine.Model,
						"choices": []any{map[string]any{"index": 0, "delta": map[string]string{"content": html}, "finish_reason": "stop"}},
						"usage":   map[string]int{"prompt_tokens": 20, "completion_tokens": 30, "total_tokens": 50}}
				}
				encoded, err := common.Marshal(event)
				if err != nil {
					http.Error(w, "cannot encode fixture event", http.StatusInternalServerError)
					return
				}
				_, _ = fmt.Fprintf(w, "data: %s\n\ndata: [DONE]\n\n", encoded)
			}))
			t.Cleanup(server.Close)
			channel := &model.Channel{Type: constant.ChannelTypeOpenAI, Key: "test-only", Status: common.ChannelStatusQuarantined, Name: "stream fixture", Models: quarantine.Model, Group: "default", BaseURL: common.GetPointer(server.URL)}
			result := testChannel(context.Background(), channel, 0, quarantine.Model, string(endpoint), true, channelTestOptions{
				recoveryProbe: true, quarantineProbe: true, configureProbe: configureQuarantineStreamingProbeRequest, probeBodyLimit: 2 << 20, group: "default",
			})
			require.NoError(t, result.localErr)
			require.Nil(t, result.newAPIError)
			require.NotNil(t, result.relayInfo)
			assert.Zero(t, result.relayInfo.UserId)
			assert.Nil(t, result.relayInfo.Billing)
			assert.Nil(t, model.DB)
			actual, reason := extractQuarantineHTML(result.responseBody)
			assert.Equal(t, "completed", reason)
			assert.Equal(t, html, actual)
			body := <-bodies
			assert.True(t, gjson.GetBytes(body, "stream").Bool())
			assert.Equal(t, quarantine.Model, gjson.GetBytes(body, "model").String())
			if endpoint == constant.EndpointTypeOpenAIResponse {
				assert.Equal(t, quarantine.Prompt, gjson.GetBytes(body, "input.0.content").String())
				assert.Equal(t, "low", gjson.GetBytes(body, "reasoning.effort").String())
				assert.EqualValues(t, 12000, gjson.GetBytes(body, "max_output_tokens").Int())
			} else {
				assert.Equal(t, quarantine.Prompt, gjson.GetBytes(body, "messages.0.content").String())
				assert.Equal(t, "low", gjson.GetBytes(body, "reasoning_effort").String())
				assert.EqualValues(t, 12000, gjson.GetBytes(body, "max_completion_tokens").Int())
			}
		})
	}
}

func TestQuarantineChatStreamRequiresCompleteTextAndTermination(t *testing.T) {
	delta := "data: {\"choices\":[{\"index\":0,\"delta\":{\"content\":\"<html><svg></svg></html>\"},\"finish_reason\":null}]}\n\n"
	stop := "data: {\"choices\":[{\"index\":0,\"delta\":{},\"finish_reason\":\"stop\"}]}\n\n"
	done := "data: [DONE]\n\n"
	for _, tc := range []struct{ name, body, reason string }{
		{"complete", delta + stop + done, "completed"},
		{"missing stop", delta + done, "incomplete_output"},
		{"missing done", delta + stop, "incomplete_output"},
		{"no text", stop + done, "incomplete_output"},
		{"length", delta + strings.ReplaceAll(stop, "stop", "length") + done, "incomplete_output"},
		{"tool call", delta + strings.ReplaceAll(stop, "stop", "tool_calls") + done, "incomplete_output"},
		{"error after text", delta + stop + "data: {\"error\":{\"message\":\"interrupted\"}}\n\n" + done, "upstream_failure"},
		{"malformed", delta + stop + "data: {broken}\n\n" + done, "incomplete_output"},
		{"missing svg", strings.ReplaceAll(delta, "<svg></svg>", "Hello") + stop + done, "invalid_html"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, reason := extractQuarantineHTML([]byte(tc.body))
			assert.Equal(t, tc.reason, reason)
		})
	}
}

func TestQuarantineCodexStreamsThroughProxyWithoutCustomerBilling(t *testing.T) {
	previousTimeout := constant.StreamingTimeout
	constant.StreamingTimeout = 10
	t.Cleanup(func() { constant.StreamingTimeout = previousTimeout })
	previousDB, previousLogDB := model.DB, model.LOG_DB
	model.DB, model.LOG_DB = nil, nil
	t.Cleanup(func() { model.DB, model.LOG_DB = previousDB, previousLogDB })
	fetch := system_setting.GetFetchSetting()
	previousFetch := *fetch
	fetch.AllowPrivateIp = true
	fetch.AllowedPorts = []string{"1-65535"}
	t.Cleanup(func() { *fetch = previousFetch })
	service.InitHttpClient()
	html := "<html><body><!--" + strings.Repeat("fixture ", 2000) + "--><svg></svg></body></html>"
	encoded, err := common.Marshal(map[string]any{"type": "response.completed", "response": map[string]any{"id": "test", "object": "response", "status": "completed", "model": quarantine.Model, "output": []any{map[string]any{"type": "message", "role": "assistant", "content": []any{map[string]any{"type": "output_text", "text": html}}}}, "usage": map[string]int{"input_tokens": 20, "output_tokens": 30, "total_tokens": 50}}})
	require.NoError(t, err)
	requests := make(chan *http.Request, 1)
	bodies := make(chan []byte, 1)
	proxy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		requests <- r.Clone(context.Background())
		bodies <- body
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = fmt.Fprintf(w, "data: %s\n\ndata: [DONE]\n\n", encoded)
	}))
	t.Cleanup(proxy.Close)
	setting, err := common.Marshal(map[string]string{"proxy": strings.Replace(proxy.URL, "://", "://fixture:password@", 1)})
	require.NoError(t, err)
	channel := &model.Channel{Type: constant.ChannelTypeCodex, Key: `{"access_token":"fixture-access","account_id":"fixture-account"}`, Status: common.ChannelStatusQuarantined, Name: "oauth fixture", Models: quarantine.Model, Group: "default", BaseURL: common.GetPointer("http://codex-fixture.invalid"), Setting: common.GetPointer(string(setting))}
	configure := func(request dto.Request) error {
		if err := configureQuarantineProbeRequest(request); err != nil {
			return err
		}
		request.(*dto.OpenAIResponsesRequest).Stream = common.GetPointer(true)
		return nil
	}
	result := testChannel(context.Background(), channel, 0, quarantine.Model, string(constant.EndpointTypeOpenAIResponse), true, channelTestOptions{recoveryProbe: true, quarantineProbe: true, configureProbe: configure, probeBodyLimit: 2 << 20, group: "default"})
	require.NoError(t, result.localErr)
	require.Nil(t, result.newAPIError)
	require.NotNil(t, result.relayInfo)
	assert.Zero(t, result.relayInfo.UserId)
	assert.Nil(t, result.relayInfo.Billing)
	assert.Nil(t, model.DB)
	request, body := <-requests, <-bodies
	assert.Equal(t, "/backend-api/codex/responses", request.URL.Path)
	assert.Equal(t, "Bearer fixture-access", request.Header.Get("Authorization"))
	assert.Equal(t, "fixture-account", request.Header.Get("ChatGPT-Account-Id"))
	assert.NotEmpty(t, request.Header.Get("Proxy-Authorization"))
	assert.True(t, gjson.GetBytes(body, "stream").Bool())
	assert.False(t, gjson.GetBytes(body, "store").Bool())
	assert.False(t, gjson.GetBytes(body, "max_output_tokens").Exists())
	assert.Equal(t, quarantine.Prompt, gjson.GetBytes(body, "input.0.content").String())
	assert.Equal(t, "low", gjson.GetBytes(body, "reasoning.effort").String())
	actual, reason := extractQuarantineHTML(result.responseBody)
	assert.Equal(t, "completed", reason)
	assert.Equal(t, html, actual, "completed HTML must survive the 8 KiB ordinary stream-log limit")
	for _, tc := range []struct{ name, body, reason string }{
		{"truncated", `data: {"type":"response.output_text.delta","delta":"<html><svg></svg></html>"}` + "\n\n", "incomplete_output"},
		{"failed", string(result.responseBody) + "data: {\"type\":\"response.failed\"}\n\n", "upstream_failure"},
		{"incomplete", "data: {\"type\":\"response.incomplete\"}\n\n", "incomplete_output"},
		{"malformed", string(result.responseBody) + "data: {broken}\n\n", "incomplete_output"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, reason := extractQuarantineHTML([]byte(tc.body))
			assert.Equal(t, tc.reason, reason)
		})
	}
}

type quarantineModelRoundTripper func(*http.Request) (*http.Response, error)

func (f quarantineModelRoundTripper) RoundTrip(request *http.Request) (*http.Response, error) {
	return f(request)
}

func TestQuarantineCodexModelDiscoveryDoesNotLeakCredentials(t *testing.T) {
	service.InitHttpClient()
	proxyURL := "http://fixture:password@127.0.0.1:19994"
	client, err := service.GetHttpClientWithProxy(proxyURL)
	require.NoError(t, err)
	transport := client.Transport
	t.Cleanup(func() { client.Transport = transport; service.InvalidateProxyClient(proxyURL) })
	setting, err := common.Marshal(map[string]string{"proxy": proxyURL})
	require.NoError(t, err)
	channel := &model.Channel{Type: constant.ChannelTypeCodex, Key: `{"access_token":"fixture-secret","account_id":"fixture-account"}`, BaseURL: common.GetPointer("https://codex-fixture.invalid"), Setting: common.GetPointer(string(setting))}
	mode := "success"
	forwarded := 0
	client.Transport = quarantineModelRoundTripper(func(request *http.Request) (*http.Response, error) {
		body := ""
		status := http.StatusOK
		headers := make(http.Header)
		if request.URL.Host == "api.github.com" {
			assert.Empty(t, request.Header.Get("Authorization"))
			assert.Empty(t, request.Header.Get("ChatGPT-Account-Id"))
			body = `{"name":"1.0.0","draft":false,"prerelease":false}`
		} else if request.URL.Host != "codex-fixture.invalid" {
			forwarded++
		} else {
			assert.Equal(t, "/backend-api/codex/models", request.URL.Path)
			assert.NotEmpty(t, request.URL.Query().Get("client_version"))
			assert.Equal(t, "Bearer fixture-secret", request.Header.Get("Authorization"))
			assert.Equal(t, "fixture-account", request.Header.Get("ChatGPT-Account-Id"))
			switch mode {
			case "success":
				body = `{"models":[{"slug":"gpt-6-astra"},{"slug":"gpt-6-astra"},{"slug":"vendor/exact"}]}`
			case "redirect":
				status = http.StatusTemporaryRedirect
				headers.Set("Location", "https://untrusted-fixture.invalid/models")
			case "unauthorized":
				status, body = http.StatusUnauthorized, "fixture-secret"
			case "oversized":
				body = strings.Repeat("x", (1<<20)+1)
			}
		}
		return &http.Response{StatusCode: status, Header: headers, Body: io.NopCloser(strings.NewReader(body)), Request: request}, nil
	})
	names, err := fetchProbeModelIDs(context.Background(), channel)
	require.NoError(t, err)
	assert.Equal(t, []string{"gpt-6-astra", "vendor/exact"}, names)
	for _, tc := range []struct{ mode, code string }{{"redirect", "probe_model_http_307"}, {"unauthorized", "probe_model_http_401"}, {"oversized", "probe_model_fetch_failed"}} {
		mode = tc.mode
		_, err = fetchProbeModelIDs(context.Background(), channel)
		require.EqualError(t, err, tc.code)
		assert.NotContains(t, err.Error(), "fixture-secret")
	}
	assert.Zero(t, forwarded)
}

func TestSchedulerProbeRequiresTextAndNormalTermination(t *testing.T) {
	for _, tc := range []struct {
		name, body string
		want       bool
	}{
		{"chat complete", "data: {\"choices\":[{\"delta\":{\"content\":\"Hello\"},\"finish_reason\":\"stop\"}]}\n\ndata: [DONE]\n\n", true},
		{"chat role only", "data: {\"choices\":[{\"delta\":{\"role\":\"assistant\"},\"finish_reason\":\"stop\"}]}\n\ndata: [DONE]\n\n", false},
		{"text without terminal", "data: {\"choices\":[{\"delta\":{\"content\":\"Hello\"}}]}\n\n", false},
		{"responses terminal text", "data: {\"type\":\"response.completed\",\"response\":{\"status\":\"completed\",\"output\":[{\"content\":[{\"type\":\"output_text\",\"text\":\"Hi\"}]}]}}\n\n", true},
		{"responses metadata only", "data: {\"type\":\"response.created\",\"response\":{\"id\":\"r\"}}\n\ndata: {\"type\":\"response.completed\",\"response\":{\"status\":\"completed\"}}\n\n", false},
		{"reasoning only", "data: {\"type\":\"response.reasoning_text.delta\",\"delta\":\"think\"}\n\ndata: {\"type\":\"response.completed\"}\n\n", false},
		{"error after text", "data: {\"choices\":[{\"delta\":{\"content\":\"Hello\"}}]}\n\ndata: {\"error\":{\"code\":\"server_error\"}}\n\ndata: [DONE]\n\n", false},
		{"claude complete", "data: {\"type\":\"content_block_delta\",\"delta\":{\"type\":\"text_delta\",\"text\":\"Hi\"}}\n\ndata: {\"type\":\"message_stop\"}\n\n", true},
		{"json array is not text", `{"choices":[{"message":{"content":[]},"finish_reason":"stop"}]}`, false},
		{"responses object is not text", "data: {\"type\":\"response.output_text.delta\",\"delta\":{\"metadata\":\"x\"}}\n\ndata: {\"type\":\"response.completed\"}\n\n", false},
	} {
		t.Run(tc.name, func(t *testing.T) { assert.Equal(t, tc.want, schedulerProbeHasCompletedText([]byte(tc.body))) })
	}
}

func TestSchedulerProbeUsesTargetMappingAndNeverCustomerBilling(t *testing.T) {
	previousStreamingTimeout := constant.StreamingTimeout
	constant.StreamingTimeout = 30
	t.Cleanup(func() { constant.StreamingTimeout = previousStreamingTimeout })
	previousDB, previousLogDB := model.DB, model.LOG_DB
	model.DB, model.LOG_DB = nil, nil
	t.Cleanup(func() { model.DB, model.LOG_DB = previousDB, previousLogDB })
	fetch := system_setting.GetFetchSetting()
	previousFetch := *fetch
	fetch.AllowPrivateIp = true
	fetch.AllowedPorts = []string{"1-65535"}
	t.Cleanup(func() { *fetch = previousFetch })
	service.InitHttpClient()
	requests := make(chan []byte, 1)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		requests <- body
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = io.WriteString(w, "data: {\"type\":\"response.output_text.delta\",\"delta\":\"Hi\"}\n\ndata: {\"type\":\"response.completed\",\"response\":{\"status\":\"completed\",\"model\":\"gpt-5.4\",\"usage\":{\"input_tokens\":2,\"output_tokens\":1,\"total_tokens\":3}}}\n\n")
	}))
	t.Cleanup(server.Close)
	channel := &model.Channel{Id: 991, Type: constant.ChannelTypeOpenAI, Key: "test-only", Status: common.ChannelStatusEnabled, Name: "probe-fixture", Models: "probe-alias", Group: "default", BaseURL: common.GetPointer(server.URL), ModelMapping: common.GetPointer(`{"probe-alias":"gpt-5.4"}`), ParamOverride: common.GetPointer(`{"max_output_tokens":100000,"previous_response_id":"private-state"}`)}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	validated := false
	result := testChannel(ctx, channel, 0, "probe-alias", string(constant.EndpointTypeOpenAIResponse), true, channelTestOptions{recoveryProbe: true, group: "default", beforeDispatch: func() error { validated = true; return nil }})
	require.NoError(t, result.localErr)
	require.Nil(t, result.newAPIError)
	require.NotNil(t, result.relayInfo)
	assert.True(t, validated, "eligibility is rechecked immediately before dispatch")
	assert.True(t, schedulerProbeHasCompletedText(result.responseBody))
	assert.Zero(t, result.relayInfo.UserId)
	assert.Zero(t, result.relayInfo.TokenId)
	assert.Nil(t, result.relayInfo.Billing, "a synthetic probe never reserves or settles a customer billing session")
	assert.Nil(t, model.DB, "probe success does not require or write customer records")
	select {
	case body := <-requests:
		assert.Equal(t, "gpt-5.4", gjson.GetBytes(body, "model").String())
		assert.EqualValues(t, 32, gjson.GetBytes(body, "max_output_tokens").Int())
		assert.Equal(t, "low", gjson.GetBytes(body, "reasoning.effort").String())
		assert.Contains(t, gjson.GetBytes(body, "input").Raw, "Hi")
		assert.False(t, gjson.GetBytes(body, "previous_response_id").Exists())
		assert.False(t, gjson.GetBytes(body, "tools").Exists())
	default:
		t.Fatal("no direct upstream probe was sent")
	}
	blocked := testChannel(ctx, channel, 0, "probe-alias", string(constant.EndpointTypeOpenAIResponse), true, channelTestOptions{recoveryProbe: true, group: "default", beforeDispatch: func() error { return errors.New("probe no longer eligible") }})
	require.Error(t, blocked.localErr)
	select {
	case <-requests:
		t.Fatal("a probe was dispatched after its eligibility check failed")
	default:
	}
}

func TestValidateChannelProxy(t *testing.T) {
	tests := []struct {
		name    string
		proxy   string
		wantErr bool
	}{
		{name: "empty"},
		{name: "http", proxy: "http://proxy.example:8080"},
		{name: "https", proxy: "https://proxy.example:8443"},
		{name: "socks5", proxy: "socks5://proxy.example"},
		{name: "socks5h", proxy: "socks5h://proxy.example:1080/"},
		{name: "unsupported", proxy: "ftp://proxy.example", wantErr: true},
		{name: "path", proxy: "socks5://proxy.example:1080/path", wantErr: true},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			setting, err := common.Marshal(dto.ChannelSettings{Proxy: test.proxy})
			require.NoError(t, err)
			channel := &model.Channel{
				Type:    constant.ChannelTypeOpenAI,
				Setting: common.GetPointer(string(setting)),
			}

			err = validateChannel(channel, false)

			if test.wantErr {
				require.ErrorContains(t, err, "invalid channel proxy")
				return
			}
			require.NoError(t, err)
		})
	}
}

func TestValidateChannelRequiresNewAPIBaseURL(t *testing.T) {
	tests := []struct {
		name    string
		baseURL *string
		wantErr bool
	}{
		{name: "missing", wantErr: true},
		{name: "blank", baseURL: common.GetPointer("  "), wantErr: true},
		{name: "configured", baseURL: common.GetPointer("https://new-api.example")},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			channel := &model.Channel{
				Type:    constant.ChannelTypeNewAPI,
				BaseURL: test.baseURL,
			}

			err := validateChannel(channel, false)

			if test.wantErr {
				require.ErrorContains(t, err, "New API channel base URL cannot be empty")
				return
			}
			require.NoError(t, err)
		})
	}
}

func TestNewAPIChannelRegistration(t *testing.T) {
	apiType, ok := common.ChannelType2APIType(constant.ChannelTypeNewAPI)

	require.True(t, ok)
	assert.Equal(t, constant.APITypeNewAPI, apiType)
	assert.Equal(t, "New API", constant.GetChannelTypeName(constant.ChannelTypeNewAPI))
	require.Greater(t, len(constant.ChannelBaseURLs), constant.ChannelTypeNewAPI)
	assert.Empty(t, constant.ChannelBaseURLs[constant.ChannelTypeNewAPI])
}

func TestResponsesCompactChannelSupport(t *testing.T) {
	tests := []struct {
		name        string
		channelType int
		apiType     int
		want        bool
	}{
		{name: "OpenAI", channelType: constant.ChannelTypeOpenAI, apiType: constant.APITypeOpenAI, want: true},
		{name: "Azure", channelType: constant.ChannelTypeAzure, apiType: constant.APITypeOpenAI, want: true},
		{name: "Codex", channelType: constant.ChannelTypeCodex, apiType: constant.APITypeCodex, want: true},
		{name: "Advanced Custom", channelType: constant.ChannelTypeAdvancedCustom, apiType: constant.APITypeAdvancedCustom, want: true},
		{name: "Sub2API", channelType: constant.ChannelTypeSub2API, apiType: constant.APITypeSub2API, want: true},
		{name: "New API", channelType: constant.ChannelTypeNewAPI, apiType: constant.APITypeNewAPI, want: true},
		{name: "Anthropic", channelType: constant.ChannelTypeAnthropic, apiType: constant.APITypeAnthropic, want: false},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			assert.Equal(t, test.want, common.SupportsResponsesCompact(test.channelType, test.apiType))
		})
	}
}

func TestMultiprotocolGatewayEndpointTypes(t *testing.T) {
	want := []constant.EndpointType{
		constant.EndpointTypeOpenAI,
		constant.EndpointTypeOpenAIResponse,
		constant.EndpointTypeOpenAIResponseCompact,
		constant.EndpointTypeAnthropic,
		constant.EndpointTypeGemini,
		constant.EndpointTypeOpenAIAlphaSearch,
	}

	assert.Equal(t, want, common.GetEndpointTypesByChannelType(constant.ChannelTypeNewAPI, "gpt-5"))
	assert.Equal(t, want, common.GetEndpointTypesByChannelType(constant.ChannelTypeSub2API, "gpt-5"))
}

func TestCopyChannelRejectsInvalidLegacyProxySettings(t *testing.T) {
	db := setupModelListControllerTestDB(t)
	settingBytes, err := common.Marshal(dto.ChannelSettings{
		Proxy: "socks5://proxy.example/legacy-path",
	})
	require.NoError(t, err)
	setting := string(settingBytes)
	origin := &model.Channel{
		Type:    constant.ChannelTypeOpenAI,
		Name:    "legacy proxy channel",
		Key:     "test-key",
		Models:  "gpt-test",
		Group:   "default",
		Setting: &setting,
	}
	require.NoError(t, db.Create(origin).Error)

	recorder := httptest.NewRecorder()
	ctx, _ := gin.CreateTestContext(recorder)
	ctx.Params = gin.Params{{Key: "id", Value: fmt.Sprintf("%d", origin.Id)}}
	ctx.Request = httptest.NewRequest(http.MethodPost, "/api/channel/copy", nil)

	CopyChannel(ctx)

	assert.Contains(t, recorder.Body.String(), "invalid channel settings")
	var channelCount int64
	require.NoError(t, db.Model(&model.Channel{}).Count(&channelCount).Error)
	assert.Equal(t, int64(1), channelCount)
}

func TestDeleteChannelResetsProxyCacheWhenPreReadFails(t *testing.T) {
	db := setupModelListControllerTestDB(t)
	require.NoError(t, db.AutoMigrate(&model.Log{}, &model.AuditLog{}))
	service.ResetProxyClientCache()
	t.Cleanup(service.ResetProxyClientCache)

	proxyURL := "http://proxy.example:8080"
	beforeDelete, err := service.GetHttpClientWithProxy(proxyURL)
	require.NoError(t, err)

	recorder := httptest.NewRecorder()
	ctx, _ := gin.CreateTestContext(recorder)
	ctx.Params = gin.Params{{Key: "id", Value: "999999"}}
	ctx.Request = httptest.NewRequest(http.MethodDelete, "/api/channel/999999", nil)

	DeleteChannel(ctx)

	assert.Contains(t, recorder.Body.String(), `"success":true`)
	afterDelete, err := service.GetHttpClientWithProxy(proxyURL)
	require.NoError(t, err)
	assert.NotSame(t, beforeDelete, afterDelete)
}

func TestDeleteChannelBatchReportsAndAuditsActualDeletedCount(t *testing.T) {
	db := setupModelListControllerTestDB(t)
	require.NoError(t, db.AutoMigrate(&model.Log{}, &model.AuditLog{}))
	channel := &model.Channel{Name: "existing", Key: "test-key"}
	require.NoError(t, db.Create(channel).Error)

	requestBody, err := common.Marshal(ChannelBatch{Ids: []int{channel.Id, 999999}})
	require.NoError(t, err)
	recorder := httptest.NewRecorder()
	ctx, _ := gin.CreateTestContext(recorder)
	ctx.Request = httptest.NewRequest(http.MethodDelete, "/api/channel/batch", bytes.NewReader(requestBody))
	ctx.Request.Header.Set("Content-Type", "application/json")

	DeleteChannelBatch(ctx)

	var response struct {
		Success bool  `json:"success"`
		Data    int64 `json:"data"`
	}
	require.NoError(t, common.Unmarshal(recorder.Body.Bytes(), &response))
	assert.True(t, response.Success)
	assert.Equal(t, int64(1), response.Data)

	var auditLog model.AuditLog
	require.NoError(t, db.Order("id desc").First(&auditLog).Error)
	var auditData struct {
		Operation struct {
			Params map[string]any `json:"params"`
		} `json:"op"`
	}
	encodedAudit, err := common.Marshal(auditLog.Other)
	require.NoError(t, err)
	require.NoError(t, common.Unmarshal(encodedAudit, &auditData))
	assert.Equal(t, float64(1), auditData.Operation.Params["count"])
}

func TestSettleTestQuotaUsesTieredBilling(t *testing.T) {
	info := &relaycommon.RelayInfo{
		TieredBillingSnapshot: &billingexpr.BillingSnapshot{
			BillingMode:   "tiered_expr",
			ExprString:    `param("stream") == true ? tier("stream", p * 3) : tier("base", p * 2)`,
			ExprHash:      billingexpr.ExprHashString(`param("stream") == true ? tier("stream", p * 3) : tier("base", p * 2)`),
			GroupRatio:    1,
			EstimatedTier: "stream",
			QuotaPerUnit:  common.QuotaPerUnit,
			ExprVersion:   1,
		},
		BillingRequestInput: &billingexpr.RequestInput{
			Body: []byte(`{"stream":true}`),
		},
	}

	quota, result := settleTestQuota(info, types.PriceData{
		ModelRatio:      1,
		CompletionRatio: 2,
	}, &dto.Usage{
		PromptTokens: 1000,
	})

	require.Equal(t, 1500, quota)
	require.NotNil(t, result)
	require.Equal(t, "stream", result.MatchedTier)
}

func TestBuildTestLogOtherInjectsTieredInfo(t *testing.T) {
	gin.SetMode(gin.TestMode)
	ctx, _ := gin.CreateTestContext(httptest.NewRecorder())

	info := &relaycommon.RelayInfo{
		TieredBillingSnapshot: &billingexpr.BillingSnapshot{
			BillingMode: "tiered_expr",
			ExprString:  `tier("base", p * 2)`,
		},
		ChannelMeta: &relaycommon.ChannelMeta{},
	}
	priceData := types.PriceData{
		GroupRatioInfo: types.GroupRatioInfo{GroupRatio: 1},
	}
	usage := &dto.Usage{
		PromptTokensDetails: dto.InputTokenDetails{
			CachedTokens: 12,
		},
	}

	requestRules := []billingexpr.RequestRuleTrace{{
		Cond:       `param("service_tier") == "fast"`,
		Multiplier: 2,
		Matched:    true,
	}}
	other := buildTestLogOther(ctx, info, priceData, usage, &billingexpr.TieredResult{
		MatchedTier:  "base",
		RequestRules: requestRules,
	})

	fields := other.Snapshot()
	require.Equal(t, "tiered_expr", fields["billing_mode"])
	require.Equal(t, "base", fields["matched_tier"])
	require.Equal(t, requestRules, fields["request_rules"])
	require.NotEmpty(t, fields["expr_b64"])
}

func TestResolveChannelTestUserIDUsesRequestUser(t *testing.T) {
	gin.SetMode(gin.TestMode)
	ctx, _ := gin.CreateTestContext(httptest.NewRecorder())
	ctx.Set("id", 2)

	userID, err := resolveChannelTestUserID(ctx)

	require.NoError(t, err)
	require.Equal(t, 2, userID)
}

func TestSelectChannelsForAutomaticTestPassiveRecoveryOnlyUsesAutoDisabled(t *testing.T) {
	channels := []*model.Channel{
		{Id: 1, Status: common.ChannelStatusEnabled},
		{Id: 2, Status: common.ChannelStatusAutoDisabled},
		{Id: 3, Status: common.ChannelStatusManuallyDisabled},
	}

	selected := selectChannelsForAutomaticTest(channels, operation_setting.ChannelTestModePassiveRecovery)

	require.Len(t, selected, 1)
	require.Equal(t, 2, selected[0].Id)
}

func TestSelectChannelsForAutomaticTestScheduledSkipsManualDisabled(t *testing.T) {
	channels := []*model.Channel{
		{Id: 1, Status: common.ChannelStatusEnabled},
		{Id: 2, Status: common.ChannelStatusAutoDisabled},
		{Id: 3, Status: common.ChannelStatusManuallyDisabled},
	}

	selected := selectChannelsForAutomaticTest(channels, operation_setting.ChannelTestModeScheduledAll)

	require.Len(t, selected, 2)
	require.Equal(t, 1, selected[0].Id)
	require.Equal(t, 2, selected[1].Id)
}

func TestSelectChannelsForAutomaticTestAutoBanOnlyUsesEligibleChannels(t *testing.T) {
	autoBanEnabled := 1
	autoBanDisabled := 0
	channels := []*model.Channel{
		{Id: 1, Status: common.ChannelStatusEnabled, AutoBan: &autoBanEnabled},
		{Id: 2, Status: common.ChannelStatusEnabled, AutoBan: &autoBanDisabled},
		{Id: 3, Status: common.ChannelStatusAutoDisabled, AutoBan: &autoBanEnabled},
		{Id: 4, Status: common.ChannelStatusManuallyDisabled, AutoBan: &autoBanEnabled},
		{Id: 5, Status: common.ChannelStatusEnabled},
	}

	selected := selectChannelsForAutomaticTest(channels, operation_setting.ChannelTestModeAutoBanOnly)

	require.Len(t, selected, 2)
	require.Equal(t, 1, selected[0].Id)
	require.Equal(t, 3, selected[1].Id)
}

func TestRunChannelTestWorkersHonorsConfiguredConcurrency(t *testing.T) {
	originalInterval := common.RequestInterval
	common.RequestInterval = 0
	t.Cleanup(func() { common.RequestInterval = originalInterval })

	channels := []*model.Channel{
		{Id: 1, Status: common.ChannelStatusEnabled},
		{Id: 2, Status: common.ChannelStatusEnabled},
		{Id: 3, Status: common.ChannelStatusEnabled},
		{Id: 4, Status: common.ChannelStatusEnabled},
	}
	started := make(chan struct{}, len(channels))
	release := make(chan struct{})
	var active atomic.Int32
	var maxActive atomic.Int32
	progress := make([]int, 0, len(channels)+1)
	summaryResult := make(chan channelTestSummary, 1)

	go func() {
		summaryResult <- runChannelTestWorkers(
			context.Background(),
			channels,
			2,
			func(_ context.Context, _ *model.Channel) channelTestSummary {
				current := active.Add(1)
				defer active.Add(-1)
				for {
					observed := maxActive.Load()
					if current <= observed || maxActive.CompareAndSwap(observed, current) {
						break
					}
				}
				started <- struct{}{}
				<-release
				return channelTestSummary{Tested: 1, Succeeded: 1}
			},
			func(processed, _ int) {
				progress = append(progress, processed)
			},
		)
	}()

	<-started
	<-started
	select {
	case <-started:
		t.Fatal("started more channel tests than the configured concurrency")
	default:
	}
	close(release)

	summary := <-summaryResult

	assert.Equal(t, int32(2), maxActive.Load())
	assert.Equal(t, channelTestSummary{Tested: 4, Succeeded: 4}, summary)
	assert.Equal(t, []int{0, 1, 2, 3, 4}, progress)
}

func TestRunChannelTestWorkersStopsAfterCancellation(t *testing.T) {
	originalInterval := common.RequestInterval
	common.RequestInterval = 0
	t.Cleanup(func() { common.RequestInterval = originalInterval })

	ctx, cancel := context.WithCancel(context.Background())
	channels := []*model.Channel{
		{Id: 1, Status: common.ChannelStatusEnabled},
		{Id: 2, Status: common.ChannelStatusEnabled},
		{Id: 3, Status: common.ChannelStatusEnabled},
		{Id: 4, Status: common.ChannelStatusEnabled},
	}
	started := make(chan struct{}, len(channels))
	progress := make([]int, 0, 1)
	summaryResult := make(chan channelTestSummary, 1)

	go func() {
		summaryResult <- runChannelTestWorkers(
			ctx,
			channels,
			2,
			func(ctx context.Context, _ *model.Channel) channelTestSummary {
				started <- struct{}{}
				<-ctx.Done()
				return channelTestSummary{Tested: 1, Succeeded: 1}
			},
			func(processed, _ int) {
				progress = append(progress, processed)
			},
		)
	}()

	<-started
	<-started
	cancel()

	summary := <-summaryResult

	select {
	case <-started:
		t.Fatal("started another channel test after cancellation")
	default:
	}
	assert.Equal(t, channelTestSummary{Tested: 2, Succeeded: 2}, summary)
	assert.Equal(t, []int{0}, progress)
}

func TestTestAllChannelsRejectsExistingActiveTask(t *testing.T) {
	db := setupModelListControllerTestDB(t)
	require.NoError(t, db.AutoMigrate(&model.SystemTask{}, &model.SystemTaskLock{}))

	existing, err := model.CreateSystemTask(model.SystemTaskTypeChannelTest, nil, nil)
	require.NoError(t, err)

	recorder := httptest.NewRecorder()
	ctx, _ := gin.CreateTestContext(recorder)
	ctx.Request = httptest.NewRequest(http.MethodPost, "/api/channel/test", nil)

	TestAllChannels(ctx)

	require.Equal(t, http.StatusConflict, recorder.Code)
	require.Contains(t, recorder.Body.String(), existing.TaskID)
	require.Contains(t, recorder.Body.String(), "A channel test task is already running or queued")
}
