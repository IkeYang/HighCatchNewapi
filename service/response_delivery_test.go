package service

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/constant"
	"github.com/QuantumNous/new-api/dto"
	"github.com/QuantumNous/new-api/model"
	channelscheduler "github.com/QuantumNous/new-api/pkg/channel_scheduler"
	relaycommon "github.com/QuantumNous/new-api/relay/common"
	"github.com/QuantumNous/new-api/relaykit/types"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"
)

func TestRelayDiagnosticsPreserveCategoriesWithoutPrivateDetails(t *testing.T) {
	for _, tc := range []struct{ code, kind, wantCode string }{
		{"vendor_capacity_unavailable_v2", "provider_error", "vendor_capacity_unavailable_v2"},
		{"", "", "not_provided"},
		{"sk-secret-testing-credential", "provider_error", "redacted"},
		{"resp_private-id", "provider_error", "redacted"},
		{"bad\nAuthorization: secret", "provider_error", "redacted"},
		{strings.Repeat("x", 2048), "provider_error", "redacted"},
	} {
		d := NewRelayDiagnostic(tc.code, tc.kind, "temporarily unavailable: secret prompt and https://host/?api_key=secret", "response.failed")
		assert.Equal(t, tc.wantCode, d.Code)
		assert.Equal(t, "upstream_unavailable", d.MessageClass)
		assert.Len(t, d.Fingerprint, 24)
		raw, err := common.Marshal(d)
		require.NoError(t, err)
		assert.NotContains(t, string(raw), "secret")
		assert.NotContains(t, string(raw), "https://")
		assert.True(t, d.DetailsRedacted)
	}
}

func TestRelayDiagnosticsSeparateSchedulerTimeoutFromDownstreamCancellation(t *testing.T) {
	for _, tc := range []struct {
		name  string
		cause error
		want  string
	}{
		{"scheduler", errSchedulerFirstEventTimeout, "scheduler_wait_timeout"},
		{"downstream", context.Canceled, "downstream_context_canceled"},
		{"deadline", context.DeadlineExceeded, "request_deadline"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c, _ := gin.CreateTestContext(httptest.NewRecorder())
			ctx, cancel := context.WithCancelCause(context.Background())
			cancel(tc.cause)
			c.Request = httptest.NewRequest(http.MethodPost, "/v1/responses", nil).WithContext(ctx)
			assert.Equal(t, tc.want, RelayCancellationSource(c))
		})
	}
	c, _ := gin.CreateTestContext(httptest.NewRecorder())
	c.Request = httptest.NewRequest(http.MethodPost, "/v1/responses", nil)
	err := types.NewErrorWithStatusCode(context.DeadlineExceeded, SchedulerFirstEventTimeoutCode, http.StatusGatewayTimeout)
	RecordPolicyFailure(c, 12, err, PolicyDecision{Action: "retry", Reason: "cache_owner_retry", Source: "channel_affinity"})
	events := RequestPolicy(c).Events()
	require.Len(t, events, 2)
	assert.Equal(t, "scheduler", events[0].ErrorSource)
	assert.Equal(t, "scheduler_wait_timeout", events[0].Decision.Reason)
	assert.Equal(t, "scheduler_wait_timeout", events[0].Diagnostic.Cancellation)
	assert.Empty(t, events[0].Diagnostic.MessageClass, "a gateway timeout is not an upstream message")
}

func TestBufferedStateRetrySafetyAndIdentity(t *testing.T) {
	t.Run("gateway explicit fault does not authorize replay after a tool action", func(t *testing.T) {
		t.Setenv("HC_V7_REQUIRE_ACTIVE", "true")
		assert.True(t, ScheduledResponseEventReplaySafe(gjson.Parse(`{"type":"response.error","code":"rate_limit_exceeded"}`)))
		assert.True(t, ScheduledResponseEventReplaySafe(gjson.Parse(`{"type":"server_error","message":"unavailable"}`)))
		assert.False(t, ScheduledResponseEventReplaySafe(gjson.Parse(`{"type":"response.error","item":{"type":"computer_call"}}`)))
		assert.False(t, ScheduledResponseEventReplaySafe(gjson.Parse(`{"type":"unknown.action","error":{"message":"failed"}}`)))
		assert.True(t, ScheduledResponseEventReplaySafe(gjson.Parse(`{"type":"response.cancelled","response":{"output":[]}}`)))
		assert.True(t, ScheduledResponseEventReplaySafe(gjson.Parse(`{"output":[{"type":"error","error":{"message":"failed"}}]}`)))
		assert.False(t, ScheduledResponseEventReplaySafe(gjson.Parse(`{"output":[{"type":"error","error":{}},{"type":"computer_call"}]}`)))
		assert.False(t, ScheduledResponseEventReplaySafe(gjson.Parse(`{"output":[{"type":"error","error":{},"action":{}}]}`)))
	})
	for _, event := range []string{
		`{"type":"response.in_progress","response":{"output":[{"type":"mcp_call"}]}}`,
		`{"type":"response.created","output":[{"type":"vendor_action"}]}`,
		`{"type":"response.output_item.added","item":{"type":"computer_call"}}`,
	} {
		assert.False(t, ScheduledResponseEventReplaySafe(gjson.Parse(event)))
	}
	assert.True(t, ScheduledResponseEventReplaySafe(gjson.Parse(`{"error":{"code":"server_error"}}`)))
	c, _ := gin.CreateTestContext(httptest.NewRecorder())
	c.Request = httptest.NewRequest(http.MethodPost, "/v1/responses", nil)
	c.Set(schedulerRequestContextKey, &schedulerRequestState{enabled: true, supported: true, replayable: true})
	DisallowScheduledStateRetry(c)
	assert.Equal(t, "unreplayable_upstream_action", DecideRelayRetry(c, types.NewOpenAIError(errors.New("failed"), SchedulerDeliveryFailureCode, http.StatusBadGateway), 2).Reason)
	for _, tc := range []struct {
		name, body string
		safe       bool
	}{
		{"encrypted text", `{"input":[{"type":"reasoning","encrypted_content":"opaque"}],"stream":true}`, true},
		{"encrypted with hosted tool", `{"input":[{"type":"reasoning","encrypted_content":"opaque"}],"tools":[{"type":"web_search"}]}`, true},
		{"encrypted background", `{"input":[{"type":"reasoning","encrypted_content":"opaque"}],"background":true}`, false},
		{"unknown tool", `{"input":"hi","tools":[{"type":"vendor_side_effect"}]}`, false},
		{"client function is not yet executed", `{"input":"hi","tools":[{"type":"function","name":"read"}]}`, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			assert.Equal(t, tc.safe, schedulerSameStateRetrySafe([]byte(tc.body), "/v1/responses"))
		})
	}
	for _, scenario := range []string{"same identity", "stream read error", "upstream stream read error", "credential changed", "disabled", "circuit open", "second retry", "unknown event"} {
		t.Run(scenario, func(t *testing.T) {
			db := setupChannelSelectAutoGroupsTest(t)
			common.MemoryCacheEnabled = false
			old := channelSchedulerEngine
			t.Cleanup(func() { channelSchedulerEngine = old })
			channelSchedulerEngine = channelscheduler.New(t.TempDir() + "/scheduler.json")
			t.Setenv("CHANNEL_SCHEDULER_PRICE_PATH", t.TempDir()+"/absent-prices.json")
			createChannelSelectAutoGroupsChannel(t, db, 1, "default", "test-model")
			createChannelSelectAutoGroupsChannel(t, db, 2, "default", "test-model")
			require.NoError(t, RefreshChannelScheduler())
			c, _ := gin.CreateTestContext(httptest.NewRecorder())
			c.Request = httptest.NewRequest(http.MethodPost, "/v1/responses", strings.NewReader(`{"input":[{"type":"reasoning","encrypted_content":"private"}]}`))
			channel, err := model.CacheGetChannel(1)
			require.NoError(t, err)
			lease, _ := AcquireScheduledCandidate(channel, "test-model", true, "default")
			require.NotNil(t, lease)
			state := &schedulerRequestState{enabled: true, supported: true, sameStateRetrySafe: true, bufferWindowStarted: true, replayReason: "opaque_context_request", excluded: map[int]bool{}, lease: lease, channelID: 1, modelName: "test-model", startedAt: time.Now(), attemptActive: true}
			c.Set(schedulerRequestContextKey, state)
			RequestPolicy(c).Attempts, RequestPolicy(c).SelectedGroup, RequestPolicy(c).SessionMode = 1, "default", "strict"
			if scenario == "second retry" {
				state.sameChannelRetryUsed = true
			}
			if scenario == "unknown event" {
				DisallowScheduledStateRetry(c)
			}
			stream := relaycommon.NewStreamStatus()
			code := "server_error"
			if scenario == "stream read error" {
				code = "stream_read_error"
			}
			if scenario == "upstream stream read error" {
				code = "upstream_stream_read_error"
			}
			stream.MarkFailed(code, "upstream_error", 0)
			stream.SetEndReason(relaycommon.StreamEndReasonHandlerStop, nil)
			apiErr := types.NewOpenAIError(errors.New("buffered failure"), SchedulerDeliveryFailureCode, http.StatusBadGateway)
			FinishScheduledAttempt(c, &relaycommon.RelayInfo{IsStream: true, StreamStatus: stream}, apiErr)
			if scenario == "second retry" || scenario == "unknown event" {
				assert.False(t, state.bufferStateRetry)
				assert.Equal(t, "stop", DecideRelayRetry(c, apiErr, 1).Action)
				return
			}
			require.True(t, state.bufferStateRetry)
			assert.Equal(t, "buffered_same_identity_retry", DecideRelayRetry(c, apiErr, 1).Reason)
			switch scenario {
			case "credential changed":
				require.NoError(t, db.Model(&model.Channel{}).Where("id = ?", 1).Update("key", "new-private-key").Error)
			case "disabled":
				require.NoError(t, db.Model(&model.Channel{}).Where("id = ?", 1).Update("status", common.ChannelStatusManuallyDisabled).Error)
			case "circuit open":
				for range 3 {
					channelSchedulerEngine.Observe(channelscheduler.AttemptSample{ChannelID: 1, Model: "test-model", Group: "default", Success: false})
				}
			}
			selected, _, selectErr := selectScheduledRequestChannel(c, &RetryParam{Ctx: c, TokenGroup: "default", ModelName: "test-model", Retry: common.GetPointer(1)})
			if scenario == "same identity" || strings.Contains(scenario, "stream read error") {
				require.Nil(t, selectErr)
				require.NotNil(t, selected)
				assert.Equal(t, 1, selected.Id, "must not choose the second healthy channel")
				assert.True(t, state.sameChannelRetryUsed)
				ReleaseScheduledRequest(c)
			} else if scenario == "circuit open" {
				require.Nil(t, selectErr)
				require.NotNil(t, selected)
				assert.Equal(t, 1, selected.Id, "soft exit retains the established owner")
				ReleaseScheduledRequest(c)
			} else {
				assert.Nil(t, selected)
				require.NotNil(t, selectErr)
			}
		})
	}
}

func TestConversationRecoveryAdvisoryMetadataReplaySafety(t *testing.T) {
	for _, event := range []string{
		`{"type":"response.metadata","metadata":{},"item":{"type":"function_call"}}`,
		`{"type":"response.metadata","metadata":{},"error":{"code":"server_error"}}`,
		`{"type":"response.metadata","metadata":{},"output":[]}`,
		`{"type":"response.metadata","metadata":{},"response":{}}`,
		`{"type":"response.metadata","metadata":[]}`,
		`{"type":"response.metadata","metadata":{},"sequence_number":"2"}`,
		`{"type":"response.queued","sequence_number":1,"response":{"id":"resp1","status":"queued","output":[{"type":"function_call"}]}}`,
	} {
		assert.False(t, ScheduledResponseEventReplaySafe(gjson.Parse(event)), event)
	}
	assert.True(t, ScheduledResponseEventReplaySafe(gjson.Parse(`{"type":"response.metadata","sequence_number":4,"response_id":"response1","metadata":{"openai_chatgpt_moderation_metadata":{"prompt":{"flagged":false},"generation":{},"tool_call":{},"tool_response":{}}}}`)))
	assert.True(t, ScheduledResponseEventReplaySafe(gjson.Parse(`{"type":"response.queued","sequence_number":4,"response":{"id":"response1","status":"queued","output":[]}}`)))
}

func TestBufferedContentStopsBudgetWithoutCommitting(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		c, _ := gin.CreateTestContext(httptest.NewRecorder())
		c.Request = httptest.NewRequest(http.MethodPost, "/v1/responses", strings.NewReader(`{"input":"hello","stream":true}`))
		c.Set(schedulerRequestContextKey, &schedulerRequestState{enabled: true, supported: true, replayable: true})
		info := &relaycommon.RelayInfo{IsStream: true, OriginModelName: "test-model"}
		finish := StartScheduledFirstEventWatch(c, info)
		require.Equal(t, time.Second, ScheduledDeliveryBuffer(c), "healthy/new requests must also retain the full guard")
		time.Sleep(time.Duration(ChannelSchedulerFirstEventTimeoutSeconds())*time.Second - 500*time.Millisecond)
		MarkScheduledResponseContent(c, true)
		time.Sleep(2 * time.Second)
		synctest.Wait()
		assert.NoError(t, c.Request.Context().Err())
		assert.True(t, info.WaitingForResponseDelivery(), "buffering must continue suppressing pings")
		assert.False(t, c.Writer.Written())
		assert.Nil(t, finish(nil))
	})
}

func TestResponseDeliveryBuffersUnsafeRequestsWithoutEnablingReplay(t *testing.T) {
	for _, tc := range []struct {
		name                       string
		replayable, strict, pinned bool
	}{
		{"opaque context", false, false, false},
		{"strict session", true, true, false},
		{"pinned channel", true, false, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				c, _ := gin.CreateTestContext(httptest.NewRecorder())
				c.Request = httptest.NewRequest(http.MethodPost, "/v1/responses", strings.NewReader(`{"input":"hello","stream":true}`))
				c.Set(schedulerRequestContextKey, &schedulerRequestState{enabled: true, supported: true, replayable: tc.replayable})
				if tc.strict {
					RequestPolicy(c).SessionMode = "strict"
					c.Set(ginKeyChannelAffinitySkipRetry, true)
				}
				if tc.pinned {
					GetChannelConstraints(c).AddPin(dto.ChannelPin{ChannelId: 1, Source: dto.PinSourceToken, Rank: dto.PinRankToken, RetryMode: dto.PinRetrySingleAttempt})
				}
				info := &relaycommon.RelayInfo{IsStream: true, OriginModelName: "test-model"}
				finish := StartScheduledFirstEventWatch(c, info)
				require.True(t, info.WaitingForResponseDelivery())
				require.Equal(t, time.Second, ScheduledDeliveryBuffer(c), "private, strict and pinned requests also retain the guard")
				time.Sleep(2 * time.Duration(ChannelSchedulerFirstEventTimeoutSeconds()) * time.Second)
				require.NoError(t, c.Request.Context().Err(), "unsafe requests retain provider waits")
				upstream := types.NewOpenAIError(errors.New("upstream failed"), SchedulerDeliveryFailureCode, http.StatusBadGateway)
				assert.Same(t, upstream, finish(upstream))
				assert.Equal(t, "stop", DecideRelayRetry(c, upstream, 2).Action)
			})
		})
	}
}

func TestScheduledTransientSingleChannelRevisit(t *testing.T) {
	for _, tc := range []struct {
		name                                                                                      string
		secondLane, open, full, strict, pinned, committed, cancelled, exhausted, used, lastResort bool
		want                                                                                      int
	}{
		{name: "one healthy lane may be revisited once", want: 1},
		{name: "unused healthy lane wins", secondLane: true, want: 2},
		{name: "open health state remains soft-routable", open: true, want: 1},
		{name: "two last-resort failures are each attempted only once", open: true, secondLane: true, lastResort: true},
		{name: "capacity cannot be bypassed", full: true},
		{name: "strict session cannot be replayed", strict: true},
		{name: "pin cannot be replayed", pinned: true},
		{name: "committed stream cannot be replayed", committed: true},
		{name: "cancelled request cannot be replayed", cancelled: true},
		{name: "attempt budget is enforced", exhausted: true},
		{name: "second revisit is forbidden", used: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			db := setupChannelSelectAutoGroupsTest(t)
			common.MemoryCacheEnabled = false
			previous := channelSchedulerEngine
			t.Cleanup(func() { channelSchedulerEngine = previous })
			channelSchedulerEngine = channelscheduler.New(t.TempDir() + "/scheduler.json")
			t.Setenv("CHANNEL_SCHEDULER_PRICE_PATH", t.TempDir()+"/absent-prices.json")
			createChannelSelectAutoGroupsChannel(t, db, 1, "default", "test-model")
			if tc.secondLane {
				createChannelSelectAutoGroupsChannel(t, db, 2, "default", "test-model")
			}
			require.NoError(t, RefreshChannelScheduler())
			config := channelSchedulerEngine.Config()
			config.Mode = "auto"
			config.ConsecutiveFailureThreshold = 1
			_, err := channelSchedulerEngine.SetConfig(config)
			require.NoError(t, err)
			if tc.open {
				channelSchedulerEngine.Observe(channelscheduler.AttemptSample{ChannelID: 1, Model: "test-model", Group: "default", Success: false})
				if tc.lastResort {
					channelSchedulerEngine.Observe(channelscheduler.AttemptSample{ChannelID: 2, Model: "test-model", Group: "default", Success: false})
				}
			}
			if tc.full {
				_, err := channelSchedulerEngine.SetPolicy(1, channelscheduler.Policy{Mode: "auto", MaxConcurrency: 1}, "")
				require.NoError(t, err)
				lease, _ := channelSchedulerEngine.Acquire(1, "test-model", false, "default")
				require.NotNil(t, lease)
				defer lease.Release()
			}
			c, _ := gin.CreateTestContext(httptest.NewRecorder())
			c.Request = httptest.NewRequest(http.MethodPost, "/v1/responses", strings.NewReader(`{"input":"hello"}`))
			state := &schedulerRequestState{enabled: true, supported: true, replayable: true, excluded: map[int]bool{1: true}, transientRetryChannel: 1, transientRetryGroup: "default", sameChannelRetryUsed: tc.used}
			c.Set(schedulerRequestContextKey, state)
			RequestPolicy(c).Attempts = 1
			if tc.exhausted {
				RequestPolicy(c).Attempts = 3
			}
			if tc.strict {
				RequestPolicy(c).SessionMode = "strict"
			}
			if tc.pinned {
				GetChannelConstraints(c).AddPin(dto.ChannelPin{ChannelId: 1, Source: dto.PinSourceToken, Rank: dto.PinRankToken, RetryMode: dto.PinRetrySingleAttempt})
			}
			if tc.committed {
				_, err := c.Writer.Write([]byte("data: delivered"))
				require.NoError(t, err)
			}
			if tc.cancelled {
				ctx, cancel := context.WithCancel(c.Request.Context())
				cancel()
				c.Request = c.Request.WithContext(ctx)
			}
			retryIndex := 1
			if tc.lastResort {
				state.excluded = make(map[int]bool)
				state.transientRetryChannel, state.transientRetryGroup = 0, ""
				selected := make(map[int]bool)
				for attempt := range 2 {
					RequestPolicy(c).Attempts = attempt
					channel, group, selectErr := selectScheduledRequestChannel(c, &RetryParam{Ctx: c, TokenGroup: "default", ModelName: "test-model", Retry: common.GetPointer(attempt)})
					require.Nil(t, selectErr)
					require.NotNil(t, channel)
					assert.False(t, selected[channel.Id], "each last-resort account gets one attempt")
					selected[channel.Id] = true
					RequestPolicy(c).SelectedGroup = group
					RequestPolicy(c).Attempts = attempt + 1
					BeginScheduledAttempt(c, channel.Id, "test-model")
					FinishScheduledAttempt(c, nil, types.WithOpenAIError(types.OpenAIError{Message: "temporarily unavailable", Type: "server_error", Code: "server_error"}, http.StatusServiceUnavailable))
				}
				require.Len(t, selected, 2)
				retryIndex = 2
			}
			channel, _, selectErr := selectScheduledRequestChannel(c, &RetryParam{Ctx: c, TokenGroup: "default", ModelName: "test-model", Retry: &retryIndex})
			if tc.want == 0 {
				assert.Nil(t, channel)
				require.NotNil(t, selectErr)
				assert.Equal(t, http.StatusServiceUnavailable, selectErr.StatusCode)
				return
			}
			require.Nil(t, selectErr)
			require.NotNil(t, channel)
			assert.Equal(t, tc.want, channel.Id)
			ReleaseScheduledRequest(c)
			if tc.want == 1 {
				assert.True(t, state.sameChannelRetryUsed)
				assert.True(t, state.excluded[1], "prior exclusions must remain intact")
				channel, _, selectErr = selectScheduledRequestChannel(c, &RetryParam{Ctx: c, TokenGroup: "default", ModelName: "test-model", Retry: common.GetPointer(2)})
				assert.Nil(t, channel)
				assert.NotNil(t, selectErr)
			}
		})
	}
}

func TestAffinityFailureRetriesKeepTheBoundChannelForTenAttempts(t *testing.T) {
	db := setupChannelSelectAutoGroupsTest(t)
	common.MemoryCacheEnabled = false
	previous := channelSchedulerEngine
	t.Cleanup(func() { channelSchedulerEngine = previous })
	channelSchedulerEngine = channelscheduler.New(t.TempDir() + "/scheduler.json")
	t.Setenv("CHANNEL_SCHEDULER_PRICE_PATH", t.TempDir()+"/absent-prices.json")
	createChannelSelectAutoGroupsChannel(t, db, 1, "default", "test-model")
	createChannelSelectAutoGroupsChannel(t, db, 2, "default", "test-model")
	require.NoError(t, RefreshChannelScheduler())
	c, _ := gin.CreateTestContext(httptest.NewRecorder())
	c.Request = httptest.NewRequest(http.MethodPost, "/v1/responses", strings.NewReader(`{"input":"hello"}`))
	state := &schedulerRequestState{
		enabled: true, supported: true, replayable: true,
		excluded: map[int]bool{}, affinityChannelID: 1, affinityGroup: "default",
	}
	c.Set(schedulerRequestContextKey, state)
	c.Set(ginKeyChannelAffinityBound, true)
	RequestPolicy(c).SessionMode = "prefer"
	limit := channelSchedulerEngine.Config().AffinityRetryLimit
	for attempt := 1; attempt <= limit; attempt++ {
		channel, _, selectErr := selectScheduledRequestChannel(c, &RetryParam{Ctx: c, TokenGroup: "default", ModelName: "test-model", Retry: common.GetPointer(attempt)})
		require.Nil(t, selectErr, "attempt %d should stay on the affinity owner", attempt)
		require.NotNil(t, channel)
		assert.Equal(t, 1, channel.Id, "attempt %d moved the conversation to another account", attempt)
		state.lease.Release()
	}
}

func TestSoftExitedOpaqueAffinityKeepsConfiguredRetryBudget(t *testing.T) {
	db := setupChannelSelectAutoGroupsTest(t)
	common.MemoryCacheEnabled = false
	previous := channelSchedulerEngine
	t.Cleanup(func() { channelSchedulerEngine = previous })
	channelSchedulerEngine = channelscheduler.New(t.TempDir() + "/scheduler.json")
	t.Setenv("CHANNEL_SCHEDULER_PRICE_PATH", t.TempDir()+"/absent-prices.json")
	createChannelSelectAutoGroupsChannel(t, db, 1, "default", "test-model")
	createChannelSelectAutoGroupsChannel(t, db, 2, "default", "test-model")
	require.NoError(t, RefreshChannelScheduler())
	mode, affinityLimit, consecutive, window, threshold := "auto", 5, 100, 20, 100
	_, err := channelSchedulerEngine.PatchSettings(channelscheduler.ConfigPatch{Mode: &mode, AffinityRetryLimit: &affinityLimit, ConsecutiveFailureThreshold: &consecutive, ErrorRateWindow: &window, ErrorRateThresholdPercent: &threshold})
	require.NoError(t, err)
	for i := range 20 {
		channelSchedulerEngine.Observe(channelscheduler.AttemptSample{
			ChannelID: 1, Model: "test-model", Group: "default", Success: i < 8,
		})
	}
	percent, health, found := channelSchedulerEngine.NewSessionAdmission(1, "test-model", "default")
	require.True(t, found)
	require.Zero(t, percent)
	require.Equal(t, "healthy", health, "soft exit does not require opening the hard circuit")

	c, _ := gin.CreateTestContext(httptest.NewRecorder())
	c.Request = httptest.NewRequest(http.MethodPost, "/v1/responses", strings.NewReader(`{"input":[{"type":"reasoning","encrypted_content":"opaque"}]}`))
	state := &schedulerRequestState{
		enabled: true, supported: true, modelName: "test-model", replayReason: "opaque_context_request",
		sameStateRetrySafe: true, excluded: map[int]bool{}, affinityChannelID: 1, affinityGroup: "default",
	}
	c.Set(schedulerRequestContextKey, state)
	c.Set(ginKeyChannelAffinityBound, true)
	RequestPolicy(c).SessionMode, RequestPolicy(c).SessionModeSource = "strict", "responses_state"
	MarkChannelAffinityUsed(c, "default", 1)
	assert.Equal(t, 5, ChannelAffinityRetryLimit(c))
	assert.Equal(t, 5, ChannelAffinityAttemptLimit(c), "strict provider state uses the operator's configured retry budget")

	upstream := types.WithOpenAIError(types.OpenAIError{Code: "server_error", Type: "server_error"}, http.StatusBadGateway)
	for attempt := 1; attempt <= affinityLimit; attempt++ {
		RequestPolicy(c).Attempts = attempt
		assert.Equal(t, "affinity_channel_failure", DecideRelayRetry(c, upstream, 10).Reason)
	}
	RequestPolicy(c).Attempts = affinityLimit + 1
	assert.Equal(t, "attempt_budget_exhausted", DecideRelayRetry(c, upstream, 10).Reason)
}

func TestAffinityRetryFallsBackForPortableRequest(t *testing.T) {
	db := setupChannelSelectAutoGroupsTest(t)
	common.MemoryCacheEnabled = false
	previous := channelSchedulerEngine
	t.Cleanup(func() { channelSchedulerEngine = previous })
	channelSchedulerEngine = channelscheduler.New(t.TempDir() + "/scheduler.json")
	t.Setenv("CHANNEL_SCHEDULER_PRICE_PATH", t.TempDir()+"/absent-prices.json")
	createChannelSelectAutoGroupsChannel(t, db, 1, "default", "test-model")
	createChannelSelectAutoGroupsChannel(t, db, 2, "default", "test-model")
	require.NoError(t, RefreshChannelScheduler())
	c, _ := gin.CreateTestContext(httptest.NewRecorder())
	c.Request = httptest.NewRequest(http.MethodPost, "/v1/responses", strings.NewReader(`{"input":"hello"}`))
	state := &schedulerRequestState{enabled: true, supported: true, replayable: true, replayReason: "portable_request", excluded: map[int]bool{}, affinityChannelID: 1, affinityGroup: "default"}
	c.Set(schedulerRequestContextKey, state)
	c.Set(ginKeyChannelAffinityBound, true)
	RequestPolicy(c).SessionMode = "prefer"
	limit := channelSchedulerEngine.Config().AffinityRetryLimit
	channel, _, selectErr := selectScheduledRequestChannel(c, &RetryParam{Ctx: c, TokenGroup: "default", ModelName: "test-model", Retry: common.GetPointer(limit + 1)})
	require.Nil(t, selectErr)
	require.NotNil(t, channel)
	assert.Equal(t, 2, channel.Id)
	assert.True(t, state.excluded[1])
	assert.Equal(t, "binding_fallback", state.bindingState)
	ReleaseScheduledRequest(c)
}

func TestAffinityFallbackUsesBoundedDistinctCandidates(t *testing.T) {
	db := setupChannelSelectAutoGroupsTest(t)
	common.MemoryCacheEnabled = false
	previous := channelSchedulerEngine
	t.Cleanup(func() { channelSchedulerEngine = previous })
	channelSchedulerEngine = channelscheduler.New(t.TempDir() + "/scheduler.json")
	t.Setenv("CHANNEL_SCHEDULER_PRICE_PATH", t.TempDir()+"/absent-prices.json")
	for id := 1; id <= 5; id++ {
		createChannelSelectAutoGroupsChannel(t, db, id, "default", "test-model")
	}
	require.NoError(t, RefreshChannelScheduler())
	limit := 1
	_, err := channelSchedulerEngine.PatchSettings(channelscheduler.ConfigPatch{AffinityRetryLimit: &limit})
	require.NoError(t, err)
	c, _ := gin.CreateTestContext(httptest.NewRecorder())
	c.Request = httptest.NewRequest(http.MethodPost, "/v1/responses", strings.NewReader(`{"input":"hello"}`))
	state := &schedulerRequestState{enabled: true, supported: true, replayable: true, sameStateRetrySafe: true, replayReason: "portable_request", excluded: map[int]bool{}, affinityChannelID: 1, affinityGroup: "default"}
	c.Set(schedulerRequestContextKey, state)
	RequestPolicy(c).SessionMode = "prefer"
	MarkChannelAffinityUsed(c, "default", 1)
	upstream := types.WithOpenAIError(types.OpenAIError{Code: "server_error", Type: "server_error"}, http.StatusBadGateway)
	RequestPolicy(c).Attempts = 2 // Initial owner attempt and its single configured retry both failed.
	selectedIDs := map[int]bool{1: true}
	for attempt := range ChannelSchedulerMaxAttempts() {
		require.Equal(t, "affinity_portable_fallback", DecideRelayRetry(c, upstream, 10).Reason)
		channel, _, selectionErr := selectScheduledRequestChannel(c, &RetryParam{Ctx: c, TokenGroup: "default", ModelName: "test-model", Retry: common.GetPointer(attempt + 2)})
		require.Nil(t, selectionErr)
		require.NotNil(t, channel)
		assert.False(t, selectedIDs[channel.Id], "no failed owner or fallback candidate may be revisited")
		selectedIDs[channel.Id] = true
		RequestPolicy(c).BeginAttempt(channel, "default")
		ReleaseScheduledRequest(c)
	}
	assert.Len(t, selectedIDs, 4)
	assert.Equal(t, "attempt_budget_exhausted", DecideRelayRetry(c, upstream, 10).Reason, "the ordinary fallback allowance is authoritative even with excess outer budget")
	selected, _, selectionErr := selectScheduledRequestChannel(c, &RetryParam{Ctx: c, TokenGroup: "default", ModelName: "test-model", Retry: common.GetPointer(5)})
	assert.Nil(t, selected)
	require.NotNil(t, selectionErr)
}

func TestAffinityFallbackKeepsBindingWhenNoReplacementExists(t *testing.T) {
	db := setupChannelSelectAutoGroupsTest(t)
	common.MemoryCacheEnabled = false
	previous := channelSchedulerEngine
	t.Cleanup(func() { channelSchedulerEngine = previous })
	channelSchedulerEngine = channelscheduler.New(t.TempDir() + "/scheduler.json")
	t.Setenv("CHANNEL_SCHEDULER_PRICE_PATH", t.TempDir()+"/absent-prices.json")
	createChannelSelectAutoGroupsChannel(t, db, 1, "default", "test-model")
	require.NoError(t, RefreshChannelScheduler())
	c, _ := gin.CreateTestContext(httptest.NewRecorder())
	c.Request = httptest.NewRequest(http.MethodPost, "/v1/responses", strings.NewReader(`{"input":"hello"}`))
	state := &schedulerRequestState{enabled: true, supported: true, replayable: true, sameStateRetrySafe: true, replayReason: "portable_request", excluded: map[int]bool{}, affinityChannelID: 1, affinityGroup: "default", bindingState: "binding_used"}
	c.Set(schedulerRequestContextKey, state)
	RequestPolicy(c).SessionMode = "prefer"
	MarkChannelAffinityUsed(c, "default", 1)
	upstream := types.WithOpenAIError(types.OpenAIError{Code: "model_not_found", Type: "invalid_request_error"}, http.StatusNotFound)
	require.Equal(t, "affinity_portable_fallback", DecideRelayRetry(c, upstream, 10).Reason)
	selected, _, selectionErr := selectScheduledRequestChannel(c, &RetryParam{Ctx: c, TokenGroup: "default", ModelName: "test-model", Retry: common.GetPointer(1)})
	assert.Nil(t, selected)
	require.NotNil(t, selectionErr)
	assert.True(t, c.GetBool(ginKeyChannelAffinityBound))
	assert.Equal(t, "binding_used", state.bindingState)
	assert.Zero(t, state.affinityFallbackAttempts)
}

func TestAffinityFallbackRespectsCrossGroupPermission(t *testing.T) {
	for _, allowed := range []bool{false, true} {
		t.Run(map[bool]string{false: "same group only", true: "permitted auto groups"}[allowed], func(t *testing.T) {
			db := setupChannelSelectAutoGroupsTest(t)
			common.MemoryCacheEnabled = false
			previous := channelSchedulerEngine
			t.Cleanup(func() { channelSchedulerEngine = previous })
			channelSchedulerEngine = channelscheduler.New(t.TempDir() + "/scheduler.json")
			t.Setenv("CHANNEL_SCHEDULER_PRICE_PATH", t.TempDir()+"/absent-prices.json")
			createChannelSelectAutoGroupsChannel(t, db, 1, "default", "test-model")
			createChannelSelectAutoGroupsChannel(t, db, 2, "vip", "test-model")
			require.NoError(t, RefreshChannelScheduler())
			c, _ := gin.CreateTestContext(httptest.NewRecorder())
			c.Request = httptest.NewRequest(http.MethodPost, "/v1/responses", strings.NewReader(`{"input":"hello"}`))
			state := &schedulerRequestState{enabled: true, supported: true, replayable: true, sameStateRetrySafe: true, replayReason: "portable_request", excluded: map[int]bool{}, affinityChannelID: 1, affinityGroup: "default"}
			c.Set(schedulerRequestContextKey, state)
			common.SetContextKey(c, constant.ContextKeyUserGroup, "default")
			common.SetContextKey(c, constant.ContextKeyTokenAutoGroups, []string{"default", "vip"})
			common.SetContextKey(c, constant.ContextKeyAutoGroup, "default")
			common.SetContextKey(c, constant.ContextKeyTokenCrossGroupRetry, allowed)
			RequestPolicy(c).SessionMode = "prefer"
			MarkChannelAffinityUsed(c, "default", 1)
			upstream := types.WithOpenAIError(types.OpenAIError{Code: "invalid_api_key", Type: "authentication_error"}, http.StatusUnauthorized)
			require.Equal(t, "affinity_portable_fallback", DecideRelayRetry(c, upstream, 10).Reason)
			selected, group, selectionErr := selectScheduledRequestChannel(c, &RetryParam{Ctx: c, TokenGroup: "auto", ModelName: "test-model", Retry: common.GetPointer(1)})
			if !allowed {
				assert.Nil(t, selected)
				require.NotNil(t, selectionErr)
				assert.True(t, c.GetBool(ginKeyChannelAffinityBound))
				return
			}
			require.Nil(t, selectionErr)
			require.NotNil(t, selected)
			assert.Equal(t, 2, selected.Id)
			assert.Equal(t, "vip", group)
			ReleaseScheduledRequest(c)
		})
	}
}

func TestAffinityDeterministicFailureImmediatelyUsesAnotherLane(t *testing.T) {
	db := setupChannelSelectAutoGroupsTest(t)
	common.MemoryCacheEnabled = false
	previous := channelSchedulerEngine
	t.Cleanup(func() { channelSchedulerEngine = previous })
	channelSchedulerEngine = channelscheduler.New(t.TempDir() + "/scheduler.json")
	t.Setenv("CHANNEL_SCHEDULER_PRICE_PATH", t.TempDir()+"/absent-prices.json")
	createChannelSelectAutoGroupsChannel(t, db, 1, "default", "test-model")
	createChannelSelectAutoGroupsChannel(t, db, 2, "default", "test-model")
	require.NoError(t, RefreshChannelScheduler())
	c, _ := gin.CreateTestContext(httptest.NewRecorder())
	c.Request = httptest.NewRequest(http.MethodPost, "/v1/responses", strings.NewReader(`{"input":"hello"}`))
	state := &schedulerRequestState{enabled: true, supported: true, replayable: true, replayReason: "portable_request", excluded: map[int]bool{}, affinityChannelID: 1, affinityGroup: "default"}
	c.Set(schedulerRequestContextKey, state)
	c.Set(ginKeyChannelAffinityBound, true)
	RequestPolicy(c).SessionMode = "prefer"
	err := types.NewOpenAIError(errors.New("model unsupported"), types.ErrorCodeBadResponseStatusCode, http.StatusNotFound)
	decision := DecideRelayRetry(c, err, 1)
	require.Equal(t, "affinity_portable_fallback", decision.Reason)
	channel, _, selectErr := selectScheduledRequestChannel(c, &RetryParam{Ctx: c, TokenGroup: "default", ModelName: "test-model", Retry: common.GetPointer(1)})
	require.Nil(t, selectErr)
	require.NotNil(t, channel)
	assert.Equal(t, 2, channel.Id)
	assert.True(t, state.excluded[1])
	ReleaseScheduledRequest(c)
}

func TestAffinityRetryDoesNotFallbackUnsafeSession(t *testing.T) {
	for _, tc := range []struct {
		name, body, replayReason, session string
	}{
		{name: "strict", body: `{"input":"hello"}`, replayReason: "portable_request", session: "strict"},
		{name: "opaque", body: `{"input":[{"type":"reasoning","encrypted_content":"opaque"}]}`, replayReason: "opaque_context_request", session: "prefer"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			db := setupChannelSelectAutoGroupsTest(t)
			common.MemoryCacheEnabled = false
			previous := channelSchedulerEngine
			t.Cleanup(func() { channelSchedulerEngine = previous })
			channelSchedulerEngine = channelscheduler.New(t.TempDir() + "/scheduler.json")
			t.Setenv("CHANNEL_SCHEDULER_PRICE_PATH", t.TempDir()+"/absent-prices.json")
			createChannelSelectAutoGroupsChannel(t, db, 1, "default", "test-model")
			createChannelSelectAutoGroupsChannel(t, db, 2, "default", "test-model")
			require.NoError(t, RefreshChannelScheduler())
			c, _ := gin.CreateTestContext(httptest.NewRecorder())
			c.Request = httptest.NewRequest(http.MethodPost, "/v1/responses", strings.NewReader(tc.body))
			state := &schedulerRequestState{enabled: true, supported: true, replayable: tc.replayReason == "portable_request", replayReason: tc.replayReason, excluded: map[int]bool{}, affinityChannelID: 1, affinityGroup: "default"}
			c.Set(schedulerRequestContextKey, state)
			c.Set(ginKeyChannelAffinityBound, true)
			RequestPolicy(c).SessionMode = tc.session
			limit := channelSchedulerEngine.Config().AffinityRetryLimit
			channel, _, selectErr := selectScheduledRequestChannel(c, &RetryParam{Ctx: c, TokenGroup: "default", ModelName: "test-model", Retry: common.GetPointer(limit + 1)})
			assert.Nil(t, channel)
			require.NotNil(t, selectErr)
			assert.Equal(t, "affinity_retry_unavailable", selectErr.Message)
		})
	}
}

func TestScheduledTransientRevisitRetainsSSEFailureCause(t *testing.T) {
	previous := channelSchedulerEngine
	channelSchedulerEngine = nil
	t.Cleanup(func() { channelSchedulerEngine = previous })
	for _, tc := range []struct {
		name, code, kind                                                                         string
		status                                                                                   int
		endCancelled, parentCancelled, schedulerTimeout, downstreamFailed, incomplete, cancelled bool
		want                                                                                     bool
	}{
		{name: "server error remains transient", code: "server_error", kind: "server_error", want: true},
		{name: "provider stream read error remains transient", code: "stream_read_error", kind: "upstream_error", want: true},
		{name: "gateway upstream stream read code remains transient", code: "upstream_stream_read_error", kind: "upstream_error", want: true},
		{name: "content rejection cannot revisit", code: "content_policy_violation", kind: "invalid_request_error"},
		{name: "invalid encrypted state cannot revisit", code: "encrypted_context_invalid", kind: "invalid_request_error"},
		{name: "auth code survives 502 wrapper", code: "invalid_api_key", kind: "server_error"},
		{name: "auth type survives 502 wrapper", code: "unknown_error", kind: "authentication_error"},
		{name: "auth HTTP status survives generic code", code: "server_error", kind: "server_error", status: 401},
		{name: "BPS schema cannot revisit", code: "basispoints_protocol_error", kind: "server_error"},
		{name: "BPS timeout switches only to other lanes", code: "basispoints_delivery_timeout", kind: "server_error"},
		{name: "unknown protocol cause cannot revisit", code: "unknown_error", kind: "upstream_error"},
		{name: "auth beats later scheduler timeout", code: "authentication_error", kind: "upstream_error", schedulerTimeout: true, endCancelled: true},
		{name: "local scheduler expiry remains retryable", schedulerTimeout: true, endCancelled: true, want: true},
		{name: "parent cancellation cannot revisit", schedulerTimeout: true, endCancelled: true, parentCancelled: true},
		{name: "transport cancellation is not scheduler expiry", endCancelled: true},
		{name: "downstream write failure cannot revisit", code: "server_error", kind: "server_error", downstreamFailed: true},
		{name: "incomplete output cannot revisit", incomplete: true},
		{name: "cancelled output cannot revisit", cancelled: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c, _ := gin.CreateTestContext(httptest.NewRecorder())
			c.Request = httptest.NewRequest(http.MethodPost, "/v1/responses", nil)
			state := &schedulerRequestState{enabled: true, supported: true, replayable: true, excluded: map[int]bool{}, channelID: 7, modelName: "test-model", startedAt: time.Now(), attemptActive: true}
			c.Set(schedulerRequestContextKey, state)
			RequestPolicy(c).SelectedGroup = "default"
			stream := relaycommon.NewStreamStatus()
			if tc.code != "" || tc.kind != "" {
				stream.MarkFailed(tc.code, tc.kind, tc.status)
			}
			if tc.endCancelled {
				stream.SetEndReason(relaycommon.StreamEndReasonClientGone, context.Canceled)
			}
			if tc.downstreamFailed {
				stream.MarkDownstreamWriteFailed()
			}
			if tc.incomplete {
				stream.MarkIncomplete("max_output_tokens")
			}
			if tc.cancelled {
				stream.MarkCancelled()
			}
			if tc.parentCancelled {
				ctx, cancel := context.WithCancel(c.Request.Context())
				cancel()
				c.Request = c.Request.WithContext(ctx)
			}
			apiErr := types.NewOpenAIError(errors.New("upstream response failed before delivery"), SchedulerDeliveryFailureCode, http.StatusBadGateway)
			if tc.schedulerTimeout {
				apiErr = types.NewErrorWithStatusCode(context.DeadlineExceeded, SchedulerFirstEventTimeoutCode, http.StatusGatewayTimeout)
			}
			FinishScheduledAttempt(c, &relaycommon.RelayInfo{IsStream: true, StreamStatus: stream}, apiErr)
			assert.Equal(t, tc.want, state.transientRetryChannel == 7)
		})
	}
}

func TestResponseDeliveryBudgetIgnoresPrelude(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		c, _ := gin.CreateTestContext(httptest.NewRecorder())
		c.Request = httptest.NewRequest("POST", "/v1/responses", strings.NewReader(`{"input":"hello","stream":true,"reasoning":{"effort":"low"}}`))
		c.Set(schedulerRequestContextKey, &schedulerRequestState{enabled: true, supported: true, replayable: true})
		info := &relaycommon.RelayInfo{IsStream: true, OriginModelName: "gpt-6-astra"}
		finish := StartScheduledFirstEventWatch(c, info)
		info.SetFirstResponseTime() // response.created is not actual delivery
		time.Sleep(time.Duration(ChannelSchedulerFirstEventTimeoutSeconds()) * time.Second)
		synctest.Wait()
		require.Error(t, c.Request.Context().Err(), "preamble must not disable the delivery deadline")
		err := finish(nil)
		require.NotNil(t, err)
		assert.Equal(t, SchedulerFirstEventTimeoutCode, err.GetErrorCode())
		assert.Equal(t, "retry", DecideRelayRetry(c, err, 1).Action)
		assert.Equal(t, "first_delivery_budget", RequestPolicy(c).Events()[0].Decision.Reason)
	})
}

func TestResponseDeliveryPreservesHighReasoningWait(t *testing.T) {
	c, _ := gin.CreateTestContext(httptest.NewRecorder())
	c.Request = httptest.NewRequest("POST", "/v1/responses", strings.NewReader(`{"input":"hello","stream":true,"reasoning":{"effort":"high"}}`))
	c.Set(schedulerRequestContextKey, &schedulerRequestState{enabled: true, supported: true, replayable: true})
	info := &relaycommon.RelayInfo{IsStream: true, OriginModelName: "gpt-6-astra"}
	finish := StartScheduledFirstEventWatch(c, info)
	info.SetFirstResponseTime()
	assert.True(t, info.WaitingForResponseDelivery(), "preambles still buffer for high reasoning")
	assert.NoError(t, c.Request.Context().Err(), "existing high-reasoning timeout exemption is retained")
	assert.Nil(t, finish(nil))
}

func TestResponseDeliveryEachAttemptGetsFullConfiguredBudget(t *testing.T) {
	for _, seconds := range []int{1, 7, 60} {
		t.Run((time.Duration(seconds) * time.Second).String(), func(t *testing.T) {
			previous := channelSchedulerEngine
			t.Cleanup(func() { channelSchedulerEngine = previous })
			channelSchedulerEngine = channelscheduler.New(t.TempDir() + "/state.json")
			config := channelSchedulerEngine.Config()
			config.FirstEventTimeoutSeconds = seconds
			_, err := channelSchedulerEngine.SetConfig(config)
			require.NoError(t, err)
			synctest.Test(t, func(t *testing.T) {
				c, _ := gin.CreateTestContext(httptest.NewRecorder())
				c.Request = httptest.NewRequest("POST", "/v1/responses", strings.NewReader(`{"input":"hello","stream":true,"reasoning":{"effort":"low"}}`))
				parent := c.Request.Context()
				c.Set(schedulerRequestContextKey, &schedulerRequestState{enabled: true, supported: true, replayable: true})
				info := &relaycommon.RelayInfo{IsStream: true, OriginModelName: "test-model"}
				budget := time.Duration(seconds) * time.Second
				for attempt := 1; attempt <= 3; attempt++ {
					finish := StartScheduledFirstEventWatch(c, info)
					time.Sleep(budget - time.Millisecond)
					synctest.Wait()
					require.NoError(t, c.Request.Context().Err(), "attempt %d lost part of its budget", attempt)
					time.Sleep(time.Millisecond)
					synctest.Wait()
					require.Error(t, c.Request.Context().Err(), "attempt %d did not time out", attempt)
					err := finish(nil)
					require.NotNil(t, err)
					assert.Equal(t, SchedulerFirstEventTimeoutCode, err.GetErrorCode())
					assert.Equal(t, parent, c.Request.Context())
					require.NoError(t, parent.Err())
				}
			})
		})
	}
}

func TestResponseDeliveryFallbackCanContinueStreamingPastBudget(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		c, _ := gin.CreateTestContext(httptest.NewRecorder())
		c.Request = httptest.NewRequest("POST", "/v1/responses", strings.NewReader(`{"input":"hello","stream":true}`))
		c.Set(schedulerRequestContextKey, &schedulerRequestState{enabled: true, supported: true, replayable: true})
		info := &relaycommon.RelayInfo{IsStream: true, OriginModelName: "test-model"}
		budget := time.Duration(ChannelSchedulerFirstEventTimeoutSeconds()) * time.Second
		finish := StartScheduledFirstEventWatch(c, info)
		time.Sleep(budget)
		synctest.Wait()
		require.NotNil(t, finish(nil))
		finish = StartScheduledFirstEventWatch(c, info)
		time.Sleep(budget - time.Millisecond)
		info.MarkResponseDelivery()
		synctest.Wait()
		time.Sleep(2 * budget)
		synctest.Wait()
		assert.NoError(t, c.Request.Context().Err(), "delivered stream must outlive the first-output budget")
		assert.Nil(t, finish(nil))
	})
}
