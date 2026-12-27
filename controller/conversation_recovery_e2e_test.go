package controller

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/constant"
	"github.com/QuantumNous/new-api/i18n"
	"github.com/QuantumNous/new-api/middleware"
	"github.com/QuantumNous/new-api/model"
	channelscheduler "github.com/QuantumNous/new-api/pkg/channel_scheduler"
	"github.com/QuantumNous/new-api/relaykit/types"
	"github.com/QuantumNous/new-api/service"
	"github.com/QuantumNous/new-api/setting/operation_setting"
	"github.com/QuantumNous/new-api/setting/ratio_setting"
	"github.com/gin-gonic/gin"
	"github.com/gorilla/websocket"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"
)

// Each full-stack scenario owns a process because the scheduler's production
// refresh loop is intentionally process-scoped. No test mutates another test's
// database, owner registry, background refresh loop, or recovery journal.
func TestConversationRecoveryHTTP(t *testing.T) {
	for _, scenario := range []string{"storage quota", "storage checkpoint", "storage no spare", "encrypted continuation", "response id continuation", "truncated stream", "no healthy spare", "large preamble", "disk spool guard", "unknown cipher", "token isolation", "shared attempt budget", "hosted tool", "emitted function call", "websocket disabled migration"} {
		t.Run(scenario, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(context.Background(), 180*time.Second)
			defer cancel()
			command := exec.CommandContext(ctx, os.Args[0], "-test.run=^TestConversationRecoveryHTTPChild$", "-test.v", "-test.timeout=150s")
			root := t.TempDir()
			command.Env = append(os.Environ(), "NEW_API_RECOVERY_E2E_CHILD="+scenario, "NEW_API_RECOVERY_E2E_ROOT="+root)
			output, err := command.CombinedOutput()
			require.NoError(t, err, "%s", output)
			leftovers, err := filepath.Glob(filepath.Join(root, "spool", ".new-api-responses-buffer-*"))
			require.NoError(t, err)
			assert.Empty(t, leftovers, "completed and failed requests must release their temporary response spool")
		})
	}
}

type recoveryHTTPCall struct {
	Channel string
	Body    string
}

type recoveryHTTPFixture struct {
	mu        sync.Mutex
	calls     []recoveryHTTPCall
	mode      string
	url       string
	user      *model.User
	token     *model.Token
	sequence  int
	delivered chan struct{}
}

func newRecoveryHTTPFixture(t *testing.T) *recoveryHTTPFixture {
	t.Helper()
	gin.SetMode(gin.TestMode)
	require.NoError(t, i18n.Init())
	root := os.Getenv("NEW_API_RECOVERY_E2E_ROOT")
	require.NotEmpty(t, root)
	spool := filepath.Join(root, "spool")
	require.NoError(t, os.Mkdir(spool, 0700))
	for key, value := range map[string]string{
		"TMPDIR": spool, "TMP": spool, "TEMP": spool,
		"SQL_DSN": "", "LOG_SQL_DSN": "", "REDIS_CONN_STRING": "",
		"CHANNEL_SCHEDULER_STATE_PATH":       filepath.Join(root, "scheduler.json"),
		"CHANNEL_SCHEDULER_PRICE_PATH":       filepath.Join(root, "absent-price.json"),
		"UPSTREAM_QUARANTINE_STATE_PATH":     filepath.Join(root, "quarantine.json"),
		"CONVERSATION_RECOVERY_ENABLED":      "true",
		"CONVERSATION_RECOVERY_PATH":         filepath.Join(root, "recovery"),
		"CONVERSATION_RECOVERY_MAX_ATTEMPTS": "5",
	} {
		require.NoError(t, os.Setenv(key, value))
	}
	common.SQLitePath = filepath.Join(root, "fixture.db")
	common.IsMasterNode = false
	common.RedisEnabled, common.MemoryCacheEnabled, common.BatchUpdateEnabled = false, false, false
	common.LogConsumeEnabled, constant.CountToken = true, false
	constant.StreamingTimeout = 60
	operation_setting.GetGeneralSetting().PingIntervalEnabled = false
	require.NoError(t, model.InitDB())
	require.NoError(t, model.InitLogDB())
	require.NoError(t, model.DB.AutoMigrate(&model.User{}, &model.Token{}, &model.Channel{}, &model.Ability{}, &model.Log{}, &model.Option{}))
	sqlDB, err := model.DB.DB()
	require.NoError(t, err)
	sqlDB.SetMaxOpenConns(1)
	require.NoError(t, ratio_setting.UpdateModelRatioByJSONString(`{"gpt-6-astra":5}`))
	require.NoError(t, ratio_setting.UpdateCompletionRatioByJSONString(`{"gpt-6-astra":5}`))
	f := &recoveryHTTPFixture{mode: "seed"}
	f.user = &model.User{Id: 701, Username: "recovery-http", Status: common.UserStatusEnabled, Group: "default", Quota: 10_000_000, AuthVersion: 1, Setting: `{"billing_preference":"wallet_only"}`}
	require.NoError(t, model.DB.Create(f.user).Error)
	f.token = &model.Token{UserId: f.user.Id, Key: "recoveryhttptoken", Status: common.TokenStatusEnabled, ExpiredTime: -1, RemainQuota: 10_000_000, UnlimitedQuota: true, Group: "default"}
	require.NoError(t, model.DB.Create(f.token).Error)
	upstream := httptest.NewServer(http.HandlerFunc(f.upstream))
	t.Cleanup(upstream.Close)
	service.InitHttpClient()
	service.InitChannelScheduler()
	_, err = service.SetChannelSchedulerConfig(channelscheduler.Config{Mode: "auto", ProbeModels: []string{}, FirstEventTimeoutSeconds: 60, ConsecutiveFailureThreshold: 1000, ErrorRateWindow: 1000, ErrorRateThresholdPercent: 100, AffinityRetryLimit: 1})
	require.NoError(t, err)
	for index, name := range []string{"a", "b", "c", "d", "e"} {
		baseURL := upstream.URL + "/" + name
		channel := &model.Channel{Name: name, Key: "synthetic-" + name, Status: common.ChannelStatusEnabled, Type: constant.ChannelTypeOpenAI, Group: "default", Models: "gpt-6-astra", BaseURL: &baseURL, AutoBan: common.GetPointer(0)}
		channel.Setting = common.GetPointer(`{"responses_websocket_enabled":true}`)
		require.NoError(t, model.DB.Create(channel).Error)
		require.NoError(t, model.DB.Create(&model.Ability{ChannelId: channel.Id, Model: "gpt-6-astra", Group: "default", Enabled: true}).Error)
		require.NoError(t, service.RefreshChannelScheduler())
		_, err = service.SetChannelSchedulerPolicy(channel.Id, channelscheduler.Policy{Mode: "auto", ManualRate: common.GetPointer(0.1 + float64(index)*0.1)}, "recovery_http_fixture")
		require.NoError(t, err)
	}
	engine := gin.New()
	engine.GET("/v1/responses", middleware.TokenAuth(), ResponsesWebSocket)
	engine.POST("/v1/responses", func(c *gin.Context) {
		c.Set(common.RequestIdKey, c.GetHeader("X-Request-ID"))
	}, middleware.TokenAuth(), middleware.Distribute(), func(c *gin.Context) { Relay(c, types.RelayFormatOpenAIResponses) })
	gateway := httptest.NewServer(engine)
	t.Cleanup(gateway.Close)
	f.url = gateway.URL
	return f
}

func (f *recoveryHTTPFixture) upstream(w http.ResponseWriter, r *http.Request) {
	if websocket.IsWebSocketUpgrade(r) {
		ws, err := (&websocket.Upgrader{CheckOrigin: func(*http.Request) bool { return true }}).Upgrade(w, r, nil)
		if err != nil {
			return
		}
		defer ws.Close()
		for {
			_, data, err := ws.ReadMessage()
			if err != nil {
				return
			}
			name := strings.Split(strings.TrimPrefix(r.URL.Path, "/"), "/")[0]
			f.mu.Lock()
			f.calls = append(f.calls, recoveryHTTPCall{Channel: name, Body: string(data)})
			n := len(f.calls)
			f.mu.Unlock()
			payload := fmt.Sprintf(`{"type":"response.completed","response":{"id":"ws_%s_%d","status":"completed","output":[{"type":"message","role":"assistant","content":[{"type":"output_text","text":"answer"}]}],"usage":{"input_tokens":3,"output_tokens":1,"total_tokens":4}}}`, name, n)
			if err = ws.WriteMessage(websocket.TextMessage, []byte(payload)); err != nil {
				return
			}
		}
	}
	data, err := io.ReadAll(r.Body)
	if err != nil {
		http.Error(w, "request read failed", http.StatusBadRequest)
		return
	}
	name := strings.Split(strings.TrimPrefix(r.URL.Path, "/"), "/")[0]
	f.mu.Lock()
	f.calls = append(f.calls, recoveryHTTPCall{Channel: name, Body: string(data)})
	mode, index, delivered := f.mode, len(f.calls), f.delivered
	f.mu.Unlock()
	if mode == "storage" && name == "a" {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusBadRequest)
		_, _ = io.WriteString(w, `{"error":{"type":"invalid_request_error","code":"invalid_request","message":"disk cache quota exceeded","param":null}}`)
		return
	}
	if mode == "storage" || mode == "spool_fail" && name != "a" {
		mode = "winner"
	}
	w.Header().Set("Content-Type", "text/event-stream")
	emit := func(value any) {
		payload, marshalErr := common.Marshal(value)
		if marshalErr == nil {
			_, _ = fmt.Fprintf(w, "data: %s\n\n", payload)
			w.(http.Flusher).Flush()
		}
	}
	id := fmt.Sprintf("resp_%s_%d", name, index)
	emit(gin.H{"type": "response.created", "response": gin.H{"id": id, "status": "in_progress", "output": []any{}}})
	emit(gin.H{"type": "response.queued", "sequence_number": 1, "response": gin.H{"id": id, "status": "queued", "output": []any{}}})
	emit(gin.H{"type": "response.metadata", "sequence_number": 2, "response_id": id, "metadata": gin.H{"openai_chatgpt_moderation_metadata": gin.H{"prompt": gin.H{"flagged": false}, "generation": gin.H{}, "tool_call": gin.H{}, "tool_response": gin.H{}}}})
	if mode == "fail" || mode == "hosted" || mode == "eof" || mode == "function" || mode == "spool_fail" {
		if mode == "hosted" {
			emit(gin.H{"type": "response.web_search_call.in_progress", "item_id": "search_side_effect"})
		} else if mode == "function" {
			emit(gin.H{"type": "response.output_item.added", "output_index": 0, "item": gin.H{"type": "function_call", "id": "call_item", "call_id": "call_maybe_executed", "name": "send_message", "arguments": `{}`}})
		}
		delta := "FAILED_PARTIAL_MUST_NOT_ENTER_HISTORY"
		if mode == "spool_fail" {
			delta = strings.Repeat("x", 512<<10)
		}
		emit(gin.H{"type": "response.output_text.delta", "delta": delta})
		if mode != "spool_fail" {
			// This scenario exercises failure after actual downstream delivery.
			// The client signals when it receives flushed headers, so the mock
			// does not race the gateway's one-second delivery guard.
			select {
			case <-delivered:
			case <-r.Context().Done():
				return
			}
		}
		if mode == "eof" {
			return
		}
		emit(gin.H{"type": "response.failed", "response": gin.H{"id": id, "status": "failed", "error": gin.H{"code": "server_error", "type": "server_error", "message": "synthetic upstream failure"}}})
		return
	}
	text := "INITIAL_ASSISTANT_ANSWER"
	if mode == "winner" {
		text = "RECOVERED_COMPLETE_ANSWER"
	} else if mode == "large" {
		text = strings.Repeat("x", (4<<20)+1024)
	}
	reasoning := gin.H{"type": "reasoning", "id": "reasoning_" + id, "encrypted_content": "cipher_" + id, "summary": []any{}}
	message := gin.H{"type": "message", "id": "message_" + id, "role": "assistant", "status": "completed", "content": []any{gin.H{"type": "output_text", "text": text, "annotations": []any{}}}}
	emit(gin.H{"type": "response.output_text.delta", "output_index": 1, "content_index": 0, "delta": text})
	emit(gin.H{"type": "response.output_item.done", "output_index": 0, "item": reasoning})
	emit(gin.H{"type": "response.output_item.done", "output_index": 1, "item": message})
	emit(gin.H{"type": "response.completed", "response": gin.H{"id": id, "status": "completed", "model": "gpt-6-astra", "output": []any{reasoning, message}, "usage": gin.H{"input_tokens": 30, "output_tokens": 8, "total_tokens": 38}}})
}

func (f *recoveryHTTPFixture) request(t *testing.T, body string, token *model.Token) (int, string) {
	t.Helper()
	f.sequence++
	delivered := make(chan struct{})
	f.mu.Lock()
	f.delivered = delivered
	f.mu.Unlock()
	request, err := http.NewRequest(http.MethodPost, f.url+"/v1/responses", bytes.NewBufferString(body))
	require.NoError(t, err)
	request.Header.Set("Authorization", "Bearer sk-"+token.Key)
	request.Header.Set("Content-Type", "application/json")
	request.Header.Set("X-Request-ID", fmt.Sprintf("new-downstream-request-%d", f.sequence))
	response, err := (&http.Client{Timeout: 60 * time.Second}).Do(request)
	require.NoError(t, err)
	close(delivered)
	defer response.Body.Close()
	data, err := io.ReadAll(response.Body)
	require.NoError(t, err)
	return response.StatusCode, string(data)
}

func (f *recoveryHTTPFixture) setMode(mode string) {
	f.mu.Lock()
	f.mode = mode
	f.mu.Unlock()
}

func (f *recoveryHTTPFixture) snapshot() []recoveryHTTPCall {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]recoveryHTTPCall(nil), f.calls...)
}

func TestConversationRecoveryHTTPChild(t *testing.T) {
	scenario := os.Getenv("NEW_API_RECOVERY_E2E_CHILD")
	if scenario == "" {
		t.Skip("subprocess fixture")
	}
	f := newRecoveryHTTPFixture(t)
	if scenario == "websocket disabled migration" {
		header := http.Header{"Authorization": []string{"Bearer sk-" + f.token.Key}}
		client, _, err := websocket.DefaultDialer.Dial("ws"+strings.TrimPrefix(f.url, "http")+"/v1/responses", header)
		require.NoError(t, err)
		defer client.Close()
		for turn := 0; turn < 2; turn++ {
			if turn == 1 {
				require.NoError(t, model.DB.Model(&model.Channel{}).Where("id = ?", 1).Update("status", common.ChannelStatusManuallyDisabled).Error)
				require.NoError(t, service.RefreshChannelScheduler())
				service.CloseActiveWebSocketsForChannels([]int{1}, service.ChannelDisabledCloseReason)
			}
			require.NoError(t, client.WriteMessage(websocket.TextMessage, []byte(`{"type":"response.create","model":"gpt-6-astra","input":"current user question","prompt_cache_key":"ws-migration-test"}`)))
			require.NoError(t, client.SetReadDeadline(time.Now().Add(5*time.Second)))
			_, raw, err := client.ReadMessage()
			require.NoError(t, err)
			assert.Equal(t, "response.completed", gjson.GetBytes(raw, "type").String(), string(raw))
		}
		calls := f.snapshot()
		require.Len(t, calls, 2)
		assert.Equal(t, "a", calls[0].Channel)
		assert.Equal(t, "b", calls[1].Channel, "same client connection must move its next turn to a healthy account")
		return
	}
	plain := `{"model":"gpt-6-astra","instructions":"PRESERVE_SYSTEM_RULE","input":[{"role":"user","content":"FIRST_USER_QUESTION"}],"prompt_cache_key":"recovery-http-session","stream":true,"store":false,"reasoning":{"effort":"low"}}`
	if scenario == "shared attempt budget" {
		f.setMode("fail")
		for range 5 {
			_, response := f.request(t, plain, f.token)
			assert.NotContains(t, response, `"type":"response.completed"`)
		}
		calls := f.snapshot()
		require.Len(t, calls, 5, "the downstream retries must share a total attempt budget")
		var channels []string
		for _, call := range calls {
			channels = append(channels, call.Channel)
		}
		assert.Equal(t, []string{"a", "b", "c", "d", "e"}, channels)
		status, response := f.request(t, plain, f.token)
		assert.GreaterOrEqual(t, status, 400, response)
		assert.Len(t, f.snapshot(), 5, "an exhausted retry cannot contact a sixth upstream")
		return
	}
	if scenario == "large preamble" {
		f.setMode("large")
		status, response := f.request(t, plain, f.token)
		assert.Equal(t, http.StatusOK, status, response)
		assert.Contains(t, response, `"type":"response.completed"`)
		assert.NotContains(t, response, "upstream preamble exceeded buffer limit")
		require.Len(t, f.snapshot(), 1)
		return
	}
	if scenario == "disk spool guard" {
		f.setMode("spool_fail")
		status, response := f.request(t, plain, f.token)
		calls := f.snapshot()
		require.Len(t, calls, 3, response)
		assert.Equal(t, []string{"a", "a", "b"}, []string{calls[0].Channel, calls[1].Channel, calls[2].Channel})
		assert.Equal(t, http.StatusOK, status, response)
		assert.NotContains(t, response, strings.Repeat("x", 256))
		assert.Contains(t, response, "RECOVERED_COMPLETE_ANSWER")
		assert.Contains(t, response, `"type":"response.completed"`)
		return
	}
	status, seed := f.request(t, plain, f.token)
	require.Equal(t, http.StatusOK, status, seed)
	require.Contains(t, seed, "cipher_resp_a_1")
	require.Contains(t, seed, `"type":"response.completed"`)
	continuation := `{"model":"gpt-6-astra","instructions":"PRESERVE_SYSTEM_RULE","input":[{"type":"reasoning","id":"reasoning_resp_a_1","encrypted_content":"cipher_resp_a_1","summary":[]},{"role":"user","content":"SECOND_USER_QUESTION"}],"prompt_cache_key":"recovery-http-session","stream":true,"store":false,"reasoning":{"effort":"low"}}`
	if scenario == "storage no spare" {
		for id := 2; id <= 5; id++ {
			_, err := service.SetChannelSchedulerPolicy(id, channelscheduler.Policy{Mode: "paused"}, "fixture_spares_paused")
			require.NoError(t, err)
		}
		f.setMode("storage")
		status, response := f.request(t, strings.Replace(plain, "FIRST_USER_QUESTION", "SECOND_USER_QUESTION", 1), f.token)
		require.Equal(t, http.StatusServiceUnavailable, status, response)
		require.Len(t, f.snapshot(), 2, "no second hit on the exhausted account")
		_, err := service.SetChannelSchedulerPolicy(2, channelscheduler.Policy{Mode: "auto", ManualRate: common.GetPointer(0.01)}, "fixture_restore_spare")
		require.NoError(t, err)
		f.setMode("winner")
		status, response = f.request(t, strings.Replace(plain, "FIRST_USER_QUESTION", "THIRD_USER_QUESTION", 1), f.token)
		require.Equal(t, http.StatusOK, status, response)
		calls := f.snapshot()
		require.Len(t, calls, 3)
		assert.Equal(t, "a", calls[2].Channel, "a failed replacement did not clear the original binding")
		return
	}
	if scenario == "storage quota" || scenario == "storage checkpoint" {
		var before, after model.User
		require.NoError(t, model.DB.First(&before, f.user.Id).Error)
		f.setMode("storage")
		if scenario == "storage quota" {
			continuation = strings.Replace(plain, "FIRST_USER_QUESTION", "SECOND_USER_QUESTION", 1)
		}
		status, response := f.request(t, continuation, f.token)
		require.Equal(t, http.StatusOK, status, response)
		require.Contains(t, response, "RECOVERED_COMPLETE_ANSWER")
		require.Contains(t, response, "response.completed")
		calls := f.snapshot()
		require.Len(t, calls, 3)
		assert.Equal(t, "a", calls[1].Channel)
		assert.Equal(t, "b", calls[2].Channel)
		assert.Contains(t, calls[2].Body, "PRESERVE_SYSTEM_RULE")
		assert.Contains(t, calls[2].Body, "SECOND_USER_QUESTION")
		assert.NotContains(t, calls[2].Body, "encrypted_content")
		if scenario == "storage checkpoint" {
			assert.Contains(t, calls[2].Body, "FIRST_USER_QUESTION")
			assert.Contains(t, calls[2].Body, "INITIAL_ASSISTANT_ANSWER")
		}
		var consumed, failures []model.Log
		require.NoError(t, model.LOG_DB.Where("request_id = ? AND type = ?", "new-downstream-request-2", model.LogTypeConsume).Find(&consumed).Error)
		require.NoError(t, model.LOG_DB.Where("request_id = ? AND type = ?", "new-downstream-request-2", model.LogTypeError).Find(&failures).Error)
		require.Len(t, consumed, 1)
		require.Len(t, failures, 1)
		assert.Equal(t, 2, consumed[0].ChannelId)
		assert.Equal(t, 1, failures[0].ChannelId)
		assert.Contains(t, failures[0].Other, "upstream_storage_quota")
		require.NoError(t, model.DB.First(&after, f.user.Id).Error)
		assert.EqualValues(t, consumed[0].Quota, before.Quota-after.Quota)
		f.setMode("winner")
		status, response = f.request(t, strings.Replace(plain, "FIRST_USER_QUESTION", "THIRD_USER_QUESTION", 1), f.token)
		require.Equal(t, http.StatusOK, status, response)
		calls = f.snapshot()
		require.Len(t, calls, 4)
		assert.Equal(t, "b", calls[3].Channel)
		return
	}
	token := f.token
	switch scenario {
	case "response id continuation":
		continuation = `{"model":"gpt-6-astra","instructions":"PRESERVE_SYSTEM_RULE","previous_response_id":"resp_a_1","input":[{"role":"user","content":"SECOND_USER_QUESTION"}],"prompt_cache_key":"recovery-http-session","stream":true,"store":false,"reasoning":{"effort":"low"}}`
	case "unknown cipher":
		continuation = strings.ReplaceAll(continuation, "cipher_resp_a_1", "unknown_opaque_history")
		continuation = strings.ReplaceAll(continuation, "reasoning_resp_a_1", "unknown_item")
	case "token isolation":
		token = &model.Token{UserId: f.user.Id, Key: "isolatedsecondtoken", Status: common.TokenStatusEnabled, ExpiredTime: -1, UnlimitedQuota: true, Group: "default"}
		require.NoError(t, model.DB.Create(token).Error)
	case "hosted tool":
		continuation = strings.Replace(continuation, `"stream":true`, `"tools":[{"type":"web_search"}],"stream":true`, 1)
	case "emitted function call":
		continuation = strings.Replace(continuation, `"stream":true`, `"tools":[{"type":"function","name":"send_message","parameters":{"type":"object","properties":{}}}],"stream":true`, 1)
	}
	f.setMode("fail")
	if scenario == "hosted tool" {
		f.setMode("hosted")
	} else if scenario == "truncated stream" {
		f.setMode("eof")
	} else if scenario == "emitted function call" {
		f.setMode("function")
	}
	var before, after model.User
	require.NoError(t, model.DB.First(&before, f.user.Id).Error)
	status, failed := f.request(t, continuation, token)
	require.Equal(t, http.StatusOK, status, failed)
	assert.Contains(t, failed, "FAILED_PARTIAL_MUST_NOT_ENTER_HISTORY")
	assert.Contains(t, failed, `"type":"response.failed"`)
	assert.Equal(t, 1, strings.Count(failed, `"type":"response.failed"`), "a failed stream has one terminal failure")
	assert.NotContains(t, failed, `"type":"response.completed"`)
	require.NoError(t, model.DB.First(&after, f.user.Id).Error)
	var failedLogs []model.Log
	require.NoError(t, model.LOG_DB.Where("request_id = ? AND type = ?", "new-downstream-request-2", model.LogTypeConsume).Find(&failedLogs).Error)
	require.Len(t, failedLogs, 1, "the failed HTTP attempt produces one consumption record")
	assert.Equal(t, "error", gjson.Get(failedLogs[0].Other, "stream_status.status").String())
	assert.Equal(t, "failed", gjson.Get(failedLogs[0].Other, "stream_status.response_status").String())
	assert.EqualValues(t, failedLogs[0].Quota, before.Quota-after.Quota, "partial-output billing retains existing usage policy without a duplicate debit")
	if scenario == "no healthy spare" {
		for id := 2; id <= 5; id++ {
			_, err := service.SetChannelSchedulerPolicy(id, channelscheduler.Policy{Mode: "paused"}, "recovery_spares_paused")
			require.NoError(t, err)
		}
		status, response := f.request(t, continuation, token)
		assert.Equal(t, http.StatusServiceUnavailable, status, response)
		assert.Len(t, f.snapshot(), 2, "no spare must not fall back to the known failed owner")
		_, err := service.SetChannelSchedulerPolicy(2, channelscheduler.Policy{Mode: "auto", ManualRate: common.GetPointer(0.2)}, "recovery_spare_available")
		require.NoError(t, err)
		f.setMode("winner")
		status, response = f.request(t, continuation, token)
		require.Equal(t, http.StatusOK, status, response)
		calls := f.snapshot()
		require.Len(t, calls, 3)
		assert.Equal(t, "b", calls[2].Channel, "selection failure retains the saved recovery request for a later retry")
		return
	}
	if scenario == "unknown cipher" || scenario == "token isolation" || scenario == "hosted tool" {
		f.setMode("winner")
		status, response := f.request(t, continuation, token)
		require.Equal(t, http.StatusOK, status, response)
		require.Contains(t, response, "response.completed")
		calls := f.snapshot()
		require.Len(t, calls, 3)
		assert.Equal(t, "b", calls[2].Channel)
		assert.Contains(t, calls[2].Body, "SECOND_USER_QUESTION")
		assert.NotContains(t, calls[2].Body, "encrypted_content")
		if scenario == "token isolation" {
			assert.NotContains(t, calls[2].Body, "FIRST_USER_QUESTION", "migration cannot borrow another token's saved history")
			assert.NotContains(t, calls[2].Body, "INITIAL_ASSISTANT_ANSWER")
		}
		return
	}
	if scenario != "encrypted continuation" && scenario != "truncated stream" && scenario != "response id continuation" {
		_, _ = f.request(t, continuation, token)
		for _, call := range f.snapshot()[1:] {
			assert.Equal(t, "a", call.Channel, "unsupported recovery must not cross accounts")
			assert.Contains(t, call.Body, "encrypted_content", "unknown/private state cannot be silently dropped")
		}
		return
	}
	f.setMode("winner")
	status, recovered := f.request(t, continuation, token)
	require.Equal(t, http.StatusOK, status, recovered)
	require.Contains(t, recovered, "RECOVERED_COMPLETE_ANSWER")
	assert.NotContains(t, recovered, "FAILED_PARTIAL_MUST_NOT_ENTER_HISTORY")
	var recoveredLogs []model.Log
	require.NoError(t, model.LOG_DB.Where("request_id = ? AND type = ?", "new-downstream-request-3", model.LogTypeConsume).Find(&recoveredLogs).Error)
	require.Len(t, recoveredLogs, 1)
	assert.Equal(t, "ok", gjson.Get(recoveredLogs[0].Other, "stream_status.status").String())
	assert.Equal(t, 2, recoveredLogs[0].ChannelId, "only the successful replacement is recorded for the downstream retry")
	calls := f.snapshot()
	require.Len(t, calls, 3)
	assert.Equal(t, "b", calls[2].Channel)
	request := calls[2].Body
	assert.Contains(t, request, "PRESERVE_SYSTEM_RULE")
	assert.Contains(t, request, "FIRST_USER_QUESTION")
	assert.Contains(t, request, "INITIAL_ASSISTANT_ANSWER")
	assert.Contains(t, request, "SECOND_USER_QUESTION")
	assert.EqualValues(t, 3, gjson.Get(request, "input.#").Int(), "restored history contains each completed exchange once")
	assert.NotContains(t, request, "FAILED_PARTIAL_MUST_NOT_ENTER_HISTORY")
	assert.NotContains(t, request, "encrypted_content")
	assert.NotContains(t, request, "previous_response_id")
	assert.False(t, gjson.Get(request, "store").Bool())
	assert.True(t, gjson.Get(request, "store").Exists(), "explicit false survives reconstruction")
	followup := `{"model":"gpt-6-astra","instructions":"PRESERVE_SYSTEM_RULE","prompt_cache_key":"recovery-http-session","input":[{"role":"user","content":"FIRST_USER_QUESTION"},{"type":"reasoning","id":"reasoning_resp_a_1","encrypted_content":"cipher_resp_a_1","summary":[]},{"role":"assistant","content":"INITIAL_ASSISTANT_ANSWER"},{"role":"user","content":"SECOND_USER_QUESTION"},{"type":"reasoning","id":"reasoning_resp_b_3","encrypted_content":"cipher_resp_b_3","summary":[]},{"role":"assistant","content":"RECOVERED_COMPLETE_ANSWER"},{"role":"user","content":"THIRD_USER_QUESTION"}],"stream":true,"reasoning":{"effort":"low"}}`
	status, response := f.request(t, followup, token)
	require.Equal(t, http.StatusOK, status, response)
	assert.Contains(t, response, `"type":"response.completed"`)
	calls = f.snapshot()
	require.Len(t, calls, 4)
	assert.Equal(t, "b", calls[3].Channel, "successful replacement owns later private continuation")
	assert.JSONEq(t, gjson.Get(followup, "input").Raw, gjson.Get(calls[3].Body, "input").Raw, "new turn preserves the exact history before this account rejects it")
	assert.EqualValues(t, 7, gjson.Get(calls[3].Body, "input.#").Int(), "preserving history must not add or delete items")
	status, response = f.request(t, `{"model":"gpt-6-astra","previous_response_id":"resp_b_4","input":"FOURTH_USER_QUESTION","stream":true,"reasoning":{"effort":"low"}}`, token)
	require.Equal(t, http.StatusOK, status, response)
	assert.Contains(t, response, `"type":"response.completed"`)
	calls = f.snapshot()
	require.Len(t, calls, 5)
	assert.Equal(t, "b", calls[4].Channel, "previous_response_id also remains with the successful replacement")
}
