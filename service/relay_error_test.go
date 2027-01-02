package service

import (
	"context"
	"errors"
	"fmt"
	"io"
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
	perfmetrics "github.com/QuantumNous/new-api/pkg/perf_metrics"
	relaycommon "github.com/QuantumNous/new-api/relay/common"
	kitdto "github.com/QuantumNous/new-api/relaykit/dto"
	"github.com/QuantumNous/new-api/relaykit/types"
	"github.com/QuantumNous/new-api/setting/system_setting"

	"github.com/gin-gonic/gin"
	"github.com/glebarez/sqlite"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"gorm.io/gorm"
)

func TestScheduledRetryClassifiesProviderFailuresAndPreservesValidationGuards(t *testing.T) {
	for _, tc := range []struct {
		name, code, kind, message string
		status                    int
		retry, revisit            bool
	}{
		{"provider gateway timeout", "bad_response_status_code", "upstream_error", "timed out", 504, true, true},
		{"provider edge timeout", "bad_response_status_code", "upstream_error", "timed out", 524, true, true},
		{"server error carried with 200", "server_error", "server_error", "overloaded", 200, true, true},
		{"provider authentication", "authentication_error", "upstream_error", "authentication failed", 401, true, false},
		{"masked authentication as 502", "unknown_error", "upstream_error", "Upstream authentication failed", 502, true, false},
		{"401 mislabeled server error", "server_error", "server_error", "upstream failed", 401, true, false},
		{"400 mislabeled server error", "server_error", "server_error", "upstream failed", 400, false, false},
		{"400 observed temporary availability", "upstream_error", "upstream_error", "Upstream service temporarily unavailable. Please retry later.", 400, true, true},
		{"400 explicit availability code", "service_unavailable", "server_error", "temporarily overloaded", 400, true, true},
		{"400 overload code", "overloaded", "overloaded_error", "try later", 400, true, true},
		{"400 validation type wins", "service_unavailable", "invalid_request_error", "Upstream service temporarily unavailable. Please retry later.", 400, false, false},
		{"400 validation code wins", "invalid_request_error", "upstream_error", "Upstream service temporarily unavailable. Please retry later.", 400, false, false},
		{"400 rejected context wins", "service_unavailable", "server_error", "context length exceeded", 400, false, false},
		{"400 rejected encrypted state wins", "service_unavailable", "server_error", "invalid encrypted_content", 400, false, false},
		{"400 rejected content wins", "service_unavailable", "server_error", "content policy violation", 400, false, false},
		{"400 text substring is insufficient", "upstream_error", "upstream_error", "Upstream service temporarily unavailable. Please retry later. Invalid parameter.", 400, false, false},
		{"400 unknown explicit code wins", "unrecognized_provider_error", "upstream_error", "Upstream service temporarily unavailable. Please retry later.", 400, false, false},
		{"BPS delivery timeout", "basispoints_delivery_timeout", "server_error", "no output", 200, true, false},
		{"BPS schema rejection", "basispoints_protocol_error", "server_error", "schema_mismatch; no tool was executed", 502, true, false},
		{"invalid input disguised as 500", "invalid_request", "invalid_request_error", "bad input", 500, false, false},
		{"content policy", "content_policy_violation", "server_error", "rejected", 500, false, false},
		{"invalid encrypted context", "encrypted_context_invalid", "invalid_request_error", "invalid context", 400, false, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c, _ := gin.CreateTestContext(httptest.NewRecorder())
			c.Request = httptest.NewRequest(http.MethodPost, "/v1/responses", strings.NewReader(`{"input":"hello"}`))
			c.Set(schedulerRequestContextKey, &schedulerRequestState{enabled: true, supported: true, replayable: true})
			err := types.WithOpenAIError(types.OpenAIError{Code: tc.code, Type: tc.kind, Message: tc.message}, tc.status)
			assert.Equal(t, tc.retry, DecideRelayRetry(c, err, 1).Action == "retry")
			assert.Equal(t, tc.revisit, scheduledTransientFailure(err))
			assert.Equal(t, "stop", DecideRelayRetry(c, err, 0).Action, "request budget remains authoritative")
		})
	}
}

func TestTemporary400RetryKeepsSafetyAndBudgetGuards(t *testing.T) {
	for _, tc := range []struct {
		name  string
		setup func(*gin.Context, *schedulerRequestState)
		limit int
	}{
		{name: "committed response", limit: 3, setup: func(c *gin.Context, _ *schedulerRequestState) { c.Writer.WriteHeaderNow() }},
		{name: "cancelled request", limit: 3, setup: func(c *gin.Context, _ *schedulerRequestState) {
			ctx, cancel := context.WithCancel(c.Request.Context())
			cancel()
			c.Request = c.Request.WithContext(ctx)
		}},
		{name: "tool action observed", limit: 3, setup: func(_ *gin.Context, s *schedulerRequestState) { s.retryUnsafeObserved = true }},
		{name: "private state not safe", limit: 3, setup: func(_ *gin.Context, s *schedulerRequestState) { s.replayable, s.sameStateRetrySafe = false, false }},
		{name: "hosted tool", limit: 3, setup: func(_ *gin.Context, s *schedulerRequestState) {
			s.replayReason = "hosted_tool_request"
			s.sameStateRetrySafe = false
		}},
		{name: "single attempt pin", limit: 3, setup: func(c *gin.Context, _ *schedulerRequestState) {
			GetChannelConstraints(c).AddPin(dto.ChannelPin{ChannelId: 7, Source: dto.PinSourceToken, Rank: dto.PinRankToken, RetryMode: dto.PinRetrySingleAttempt})
		}},
		{name: "attempt budget exhausted", limit: 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c, _ := gin.CreateTestContext(httptest.NewRecorder())
			c.Request = httptest.NewRequest(http.MethodPost, "/v1/responses", nil)
			state := &schedulerRequestState{enabled: true, supported: true, replayable: true, sameStateRetrySafe: true, affinityChannelID: 7, affinityGroup: "default"}
			c.Set(schedulerRequestContextKey, state)
			RequestPolicy(c).SessionMode = "prefer"
			MarkChannelAffinityUsed(c, "default", 7)
			if tc.setup != nil {
				tc.setup(c, state)
			}
			err := types.WithOpenAIError(types.OpenAIError{Type: "upstream_error", Code: "upstream_error", Message: "Upstream service temporarily unavailable. Please retry later."}, 400)
			assert.Equal(t, "stop", DecideRelayRetry(c, err, tc.limit).Action)
			assert.False(t, state.affinityFallback)
		})
	}
	c, _ := gin.CreateTestContext(httptest.NewRecorder())
	c.Request = httptest.NewRequest(http.MethodPost, "/v1/responses", nil)
	c.Set(schedulerRequestContextKey, &schedulerRequestState{enabled: true, supported: true, replayable: true})
	err := types.WithOpenAIError(types.OpenAIError{Type: "upstream_error", Code: "service_unavailable", Param: "input", Message: "temporarily unavailable"}, 400)
	assert.Equal(t, "stop", DecideRelayRetry(c, err, 3).Action, "a parameter-specific rejection is not an availability retry")
}

func TestTemporary400UsesOwnerThenHealthyHigherRateFallback(t *testing.T) {
	for _, alternative := range []bool{true, false} {
		t.Run(fmt.Sprintf("alternative=%v", alternative), func(t *testing.T) {
			db := setupChannelSelectAutoGroupsTest(t)
			common.MemoryCacheEnabled = false
			previous := channelSchedulerEngine
			t.Cleanup(func() { channelSchedulerEngine = previous })
			channelSchedulerEngine = channelscheduler.New(t.TempDir() + "/scheduler.json")
			t.Setenv("CHANNEL_SCHEDULER_PRICE_PATH", t.TempDir()+"/absent-prices.json")
			createChannelSelectAutoGroupsChannel(t, db, 1, "default", "test-model")
			if alternative {
				createChannelSelectAutoGroupsChannel(t, db, 2, "default", "test-model")
			}
			require.NoError(t, RefreshChannelScheduler())
			_, err := SetChannelSchedulerPolicy(1, channelscheduler.Policy{Mode: "auto", ManualRate: common.GetPointer(0.1)}, "")
			require.NoError(t, err)
			if alternative {
				_, err = SetChannelSchedulerPolicy(2, channelscheduler.Policy{Mode: "auto", ManualRate: common.GetPointer(0.5)}, "")
				require.NoError(t, err)
			}
			limit := 1
			_, err = channelSchedulerEngine.PatchSettings(channelscheduler.ConfigPatch{AffinityRetryLimit: &limit})
			require.NoError(t, err)
			c, _ := gin.CreateTestContext(httptest.NewRecorder())
			c.Request = httptest.NewRequest(http.MethodPost, "/v1/responses", strings.NewReader(`{"input":"hello"}`))
			state := &schedulerRequestState{enabled: true, supported: true, replayable: true, sameStateRetrySafe: true, replayReason: "portable_request", excluded: map[int]bool{}, affinityChannelID: 1, affinityGroup: "default", bindingState: "binding_used"}
			c.Set(schedulerRequestContextKey, state)
			RequestPolicy(c).SessionMode = "prefer"
			MarkChannelAffinityUsed(c, "default", 1)
			upstream := types.WithOpenAIError(types.OpenAIError{Code: "upstream_error", Type: "upstream_error", Message: "Upstream service temporarily unavailable. Please retry later."}, 400)
			RequestPolicy(c).Attempts = 1
			require.Equal(t, "affinity_channel_failure", DecideRelayRetry(c, upstream, 3).Reason)
			channel, _, selectErr := selectScheduledRequestChannel(c, &RetryParam{Ctx: c, TokenGroup: "default", ModelName: "test-model", Retry: common.GetPointer(1)})
			require.Nil(t, selectErr)
			require.NotNil(t, channel)
			assert.Equal(t, 1, channel.Id)
			ReleaseScheduledRequest(c)
			RequestPolicy(c).Attempts = 2
			require.Equal(t, "affinity_portable_fallback", DecideRelayRetry(c, upstream, 2).Reason)
			channel, _, selectErr = selectScheduledRequestChannel(c, &RetryParam{Ctx: c, TokenGroup: "default", ModelName: "test-model", Retry: common.GetPointer(2)})
			if alternative {
				require.Nil(t, selectErr)
				require.NotNil(t, channel)
				assert.Equal(t, 2, channel.Id, "higher procurement cost cannot exclude the healthy replacement")
				ReleaseScheduledRequest(c)
			} else {
				assert.Nil(t, channel)
				require.NotNil(t, selectErr)
				assert.Equal(t, "scheduler_no_healthy_capacity", selectErr.Message)
				assert.Equal(t, 1, state.affinityChannelID, "a failed selection does not erase the original owner")
			}
		})
	}
}

func TestRelayRetryWaitHonorsCancellationDeadlinesAndUpstreamMinimum(t *testing.T) {
	t.Setenv("RELAY_RETRY_BACKOFF_BASE_MS", "200")
	t.Setenv("RELAY_RETRY_BACKOFF_MAX_MS", "2000")
	t.Setenv("RELAY_RETRY_BACKOFF_BUDGET_MS", "5000")
	for _, scenario := range []string{"cancel during wait", "deadline too short", "server minimum exceeds budget", "server minimum honored", "expired server date", "clear previous server minimum"} {
		t.Run(scenario, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				c, _ := gin.CreateTestContext(httptest.NewRecorder())
				c.Request = httptest.NewRequest(http.MethodPost, "/v1/responses", nil)
				c.Set(schedulerRequestContextKey, &schedulerRequestState{enabled: true, supported: true, replayable: true})
				RequestPolicy(c).Attempts = 1
				start := time.Now()
				switch scenario {
				case "cancel during wait":
					ctx, cancel := context.WithCancel(c.Request.Context())
					defer cancel()
					c.Request = c.Request.WithContext(ctx)
					time.AfterFunc(10*time.Millisecond, cancel)
					assert.Equal(t, "request_context_done", WaitRelayRetry(c))
					assert.Equal(t, 10*time.Millisecond, time.Since(start))
				case "deadline too short":
					ctx, cancel := context.WithTimeout(c.Request.Context(), time.Millisecond)
					defer cancel()
					c.Request = c.Request.WithContext(ctx)
					assert.Equal(t, "retry_wait_deadline_insufficient", WaitRelayRetry(c))
					assert.Zero(t, time.Since(start), "do not consume a deadline that cannot fit the wait")
				case "server minimum exceeds budget":
					SetRelayRetryAfter(c, "60")
					assert.Equal(t, "retry_wait_budget_exhausted", WaitRelayRetry(c))
					assert.Zero(t, time.Since(start), "never shorten Retry-After to fit the local cap")
				case "server minimum honored":
					SetRelayRetryAfter(c, "1")
					assert.Empty(t, WaitRelayRetry(c))
					assert.Equal(t, time.Second, time.Since(start))
				case "expired server date":
					SetRelayRetryAfter(c, time.Now().Add(-time.Hour).UTC().Format(http.TimeFormat))
					assert.Empty(t, WaitRelayRetry(c))
					assert.GreaterOrEqual(t, time.Since(start), 100*time.Millisecond)
					assert.LessOrEqual(t, time.Since(start), 200*time.Millisecond)
				case "clear previous server minimum":
					SetRelayRetryAfter(c, "60")
					SetRelayRetryAfter(c, "")
					assert.Empty(t, WaitRelayRetry(c))
					assert.LessOrEqual(t, time.Since(start), 200*time.Millisecond)
				}
				assert.Equal(t, 1, RequestPolicy(c).Attempts, "waiting does not allocate a new attempt")
			})
		})
	}
}

func TestRelayRetryWaitBudgetIsFrozenAndCumulative(t *testing.T) {
	t.Setenv("RELAY_RETRY_BACKOFF_BASE_MS", "0")
	t.Setenv("RELAY_RETRY_BACKOFF_BUDGET_MS", "1500")
	synctest.Test(t, func(t *testing.T) {
		c, _ := gin.CreateTestContext(httptest.NewRecorder())
		c.Request = httptest.NewRequest(http.MethodPost, "/v1/responses", nil)
		c.Set(schedulerRequestContextKey, &schedulerRequestState{enabled: true, supported: true})
		SetRelayRetryAfter(c, "1")
		require.Empty(t, WaitRelayRetry(c))
		t.Setenv("RELAY_RETRY_BACKOFF_BUDGET_MS", "60000")
		SetRelayRetryAfter(c, "1")
		assert.Equal(t, "retry_wait_budget_exhausted", WaitRelayRetry(c), "later config edits do not extend this request's wait budget")
	})
}

func TestRelayRetryAfterDoesNotTrustClientHeader(t *testing.T) {
	t.Setenv("RELAY_RETRY_BACKOFF_BASE_MS", "0")
	c, _ := gin.CreateTestContext(httptest.NewRecorder())
	c.Request = httptest.NewRequest(http.MethodPost, "/v1/responses", nil)
	c.Request.Header.Set("Retry-After", "600")
	c.Set(schedulerRequestContextKey, &schedulerRequestState{enabled: true, supported: true})
	require.Empty(t, WaitRelayRetry(c), "request headers must not control upstream retry pacing")
	SetRelayRetryAfter(c, "60")
	assert.Equal(t, "retry_wait_budget_exhausted", WaitRelayRetry(c))
	SetRelayRetryAfter(c, "184467440737095516160")
	assert.Equal(t, "retry_wait_budget_exhausted", WaitRelayRetry(c), "an overflowing valid delay must not cause an early retry")
}

func TestScheduledFailureLogsPersistWithoutGlobalFlagAndKeepCause(t *testing.T) {
	previousDB, previousLogDB := model.DB, model.LOG_DB
	previousType, previousLogType := common.MainDatabaseType(), common.LogDatabaseType()
	previousRedis, previousLog := common.RedisEnabled, constant.ErrorLogEnabled
	db, err := gorm.Open(sqlite.Open(":memory:"), &gorm.Config{})
	require.NoError(t, err)
	sqlDB, err := db.DB()
	require.NoError(t, err)
	sqlDB.SetMaxOpenConns(1)
	require.NoError(t, db.AutoMigrate(&model.User{}, &model.Log{}))
	model.DB, model.LOG_DB = db, db
	common.SetDatabaseTypes(common.DatabaseTypeSQLite, common.DatabaseTypeSQLite)
	common.RedisEnabled, constant.ErrorLogEnabled = false, false
	t.Cleanup(func() {
		model.DB, model.LOG_DB = previousDB, previousLogDB
		common.SetDatabaseTypes(previousType, previousLogType)
		common.RedisEnabled, constant.ErrorLogEnabled = previousRedis, previousLog
		require.NoError(t, sqlDB.Close())
	})
	require.NoError(t, db.Create(&model.User{Id: 7, Username: "scheduled-log-test", Group: "default"}).Error)
	for _, portable := range []bool{false, true} {
		c, _ := gin.CreateTestContext(httptest.NewRecorder())
		c.Request = httptest.NewRequest(http.MethodPost, "/v1/responses", strings.NewReader(`{"input":"hello"}`))
		c.Set("id", 7)
		c.Set("username", "scheduled-log-test")
		c.Set("original_model", "test-model")
		c.Set("channel_id", 11)
		c.Set("group", "default")
		c.Set(schedulerRequestContextKey, &schedulerRequestState{enabled: true, supported: true, replayable: portable})
		RequestPolicy(c).BeginAttempt(&model.Channel{Id: 11}, "default")
		info := &relaycommon.RelayInfo{OriginModelName: "test-model", IsStream: true, UsingGroup: "default"}
		apiErr := types.NewOpenAIError(errors.New("upstream authentication failed"), "authentication_error", http.StatusUnauthorized)
		decision := DecideRelayRetry(c, apiErr, 1)
		RecordPolicyFailure(c, 11, apiErr, decision)
		ProcessChannelError(c, types.ChannelError{ChannelId: 11}, apiErr, info)
		if portable {
			selectionErr := types.NewErrorWithStatusCode(errors.New("scheduler_no_healthy_capacity"), types.ErrorCodeGetChannelFailed, http.StatusServiceUnavailable)
			RecordPolicySelectionFailure(c, selectionErr, apiErr)
			RecordRecoverySelectionFailure(c, info, selectionErr)
			RecordRecoverySelectionFailure(c, info, selectionErr)
		} else {
			RecordRecoverySelectionFailure(c, info, apiErr)
		}
	}
	var stored []model.Log
	require.NoError(t, db.Order("id").Find(&stored).Error)
	require.Len(t, stored, 3, "one row per attempted failure plus one final selection failure; no duplicate stops")
	first, err := common.StrToMap(stored[0].Other)
	require.NoError(t, err)
	assert.Equal(t, float64(http.StatusUnauthorized), first["status_code"])
	last, err := common.StrToMap(stored[2].Other)
	require.NoError(t, err)
	assert.Equal(t, float64(http.StatusServiceUnavailable), last["status_code"])
	admin, ok := last["admin_info"].(map[string]any)
	require.True(t, ok)
	events, ok := admin["request_policy"].([]any)
	require.True(t, ok)
	var cause any
	for _, event := range events {
		entry := event.(map[string]any)
		if entry["decision"].(map[string]any)["reason"] == "no_recovery_channel" {
			cause = entry["cause"]
		}
	}
	assert.Equal(t, map[string]any{"status": float64(http.StatusUnauthorized), "error_code": "authentication_error", "error_type": "openai_error"}, cause)
	for _, reason := range []string{"scheduler_no_healthy_capacity", "upstream_state_owner_conflict", "ordinary validation failure"} {
		c, _ := gin.CreateTestContext(httptest.NewRecorder())
		c.Request = httptest.NewRequest(http.MethodPost, "/v1/responses", strings.NewReader(`{"input":"private request content"}`))
		c.Set("id", 7)
		c.Set(schedulerRequestContextKey, &schedulerRequestState{enabled: true, supported: true})
		rejection := &ChannelSelectError{Message: reason, StatusCode: http.StatusServiceUnavailable}
		if reason == "upstream_state_owner_conflict" {
			rejection.StatusCode = http.StatusConflict
		}
		RecordScheduledRoutingRejection(c, "test-model", "default", rejection)
		RecordScheduledRoutingRejection(c, "test-model", "default", rejection)
	}
	require.NoError(t, db.Order("id").Find(&stored).Error)
	require.Len(t, stored, 5, "zero-attempt scheduler failures persist once; ordinary validation is excluded")
	for _, row := range stored[3:] {
		assert.Zero(t, row.ChannelId, "no upstream was actually dispatched")
		assert.NotContains(t, row.Other, "private request content")
		other, err := common.StrToMap(row.Other)
		require.NoError(t, err)
		events := other["admin_info"].(map[string]any)["request_policy"].([]any)
		for _, event := range events {
			assert.Equal(t, float64(0), event.(map[string]any)["attempt"])
		}
	}
}

func TestShouldRetryRelayErrorHonorsChannelPinOnChannelError(t *testing.T) {
	err := types.NewError(errors.New("channel failed"), types.ErrorCodeChannelNoAvailableKey)
	for _, test := range []struct {
		name      string
		pin       *dto.ChannelPin
		wantRetry bool
	}{
		{name: "unrestricted channel error", wantRetry: true},
		{
			name: "single attempt pin suppresses channel error retry",
			pin: &dto.ChannelPin{
				ChannelId: 1, Source: dto.PinSourceToken, Rank: dto.PinRankToken, RetryMode: dto.PinRetrySingleAttempt,
			},
			wantRetry: false,
		},
		{
			name: "origin task pin permits retry on the same channel",
			pin: &dto.ChannelPin{
				ChannelId: 1, Source: dto.PinSourceOriginTask, Rank: dto.PinRankOriginTask, RetryMode: dto.PinRetrySameChannel,
			},
			wantRetry: true,
		},
	} {
		t.Run(test.name, func(t *testing.T) {
			c, _ := gin.CreateTestContext(httptest.NewRecorder())
			if test.pin != nil {
				GetChannelConstraints(c).AddPin(*test.pin)
			}
			assert.Equal(t, test.wantRetry, ShouldRetryRelayError(c, err, 1))
		})
	}
}

func TestScheduledAutoBanCannotCrossAdmissionRestoration(t *testing.T) {
	previousDB, previousLogDB, previousEngine := model.DB, model.LOG_DB, channelSchedulerEngine
	previousType, previousLogType := common.MainDatabaseType(), common.LogDatabaseType()
	previousCache, previousRedis := common.MemoryCacheEnabled, common.RedisEnabled
	previousAutoDisable, previousErrorLog := common.AutomaticDisableChannelEnabled, constant.ErrorLogEnabled
	t.Cleanup(func() {
		model.DB, model.LOG_DB, channelSchedulerEngine = previousDB, previousLogDB, previousEngine
		common.SetDatabaseTypes(previousType, previousLogType)
		common.MemoryCacheEnabled, common.RedisEnabled = previousCache, previousRedis
		common.AutomaticDisableChannelEnabled, constant.ErrorLogEnabled = previousAutoDisable, previousErrorLog
	})
	db, err := gorm.Open(sqlite.Open(":memory:"), &gorm.Config{})
	require.NoError(t, err)
	sqlDB, err := db.DB()
	require.NoError(t, err)
	sqlDB.SetMaxOpenConns(1)
	t.Cleanup(func() { require.NoError(t, sqlDB.Close()) })
	require.NoError(t, db.AutoMigrate(&model.Channel{}, &model.User{}, &model.Log{}))
	model.DB, model.LOG_DB = db, db
	common.SetDatabaseTypes(common.DatabaseTypeSQLite, common.DatabaseTypeSQLite)
	common.MemoryCacheEnabled, common.RedisEnabled = false, false
	common.AutomaticDisableChannelEnabled, constant.ErrorLogEnabled = true, false
	channel := &model.Channel{Name: "auto-ban-generation", Key: "fixture-key", Type: 1, Status: common.ChannelStatusEnabled, Group: "default", Models: "test-model"}
	require.NoError(t, db.Create(channel).Error)
	require.NoError(t, db.Create(&model.User{Id: 7, Username: "auto-ban-generation", Group: "default"}).Error)
	channelSchedulerEngine = channelscheduler.New("")
	require.NoError(t, RefreshChannelScheduler())
	_, err = channelSchedulerEngine.SetConfig(channelscheduler.Config{Mode: "auto"})
	require.NoError(t, err)
	apiErr := types.NewErrorWithStatusCode(errors.New("invalid upstream credential"), types.ErrorCodeChannelNoAvailableKey, http.StatusUnauthorized)
	channelError := types.ChannelError{ChannelId: channel.Id, ChannelName: channel.Name, AutoBan: true}
	for _, restored := range []bool{true, false} {
		c, _ := gin.CreateTestContext(httptest.NewRecorder())
		c.Request = httptest.NewRequest(http.MethodPost, "/v1/responses", nil)
		c.Set("id", 7)
		c.Set("username", "auto-ban-generation")
		c.Set("original_model", "test-model")
		RequestPolicy(c).BeginAttempt(channel, "default")
		lease := channelSchedulerEngine.Track(channel.Id, "test-model", "default")
		require.NotNil(t, lease)
		state := &schedulerRequestState{enabled: true, supported: true, excluded: make(map[int]bool), lease: lease}
		c.Set(schedulerRequestContextKey, state)
		BeginScheduledAttempt(c, channel.Id, "test-model")
		info := &relaycommon.RelayInfo{OriginModelName: "test-model", UsingGroup: "default"}
		FinishScheduledAttempt(c, info, apiErr)
		require.Nil(t, state.lease, "the real call chain releases its lease before error processing")
		require.NotNil(t, state.attemptAdmission)
		assert.Equal(t, lease.AdmissionEpoch, state.attemptAdmission.epoch)
		assert.Zero(t, channelSchedulerEngine.Snapshot().Summary.InFlight)
		if restored {
			// Hold refresh so the queued action has captured its admission, then
			// restore before that action can check and commit under engine.mu.
			channelSchedulerRefreshMu.Lock()
			ProcessChannelError(c, channelError, apiErr, info)
			started := assert.Eventually(t, func() bool {
				if quarantineConfigPolicyMu.TryLock() {
					quarantineConfigPolicyMu.Unlock()
					return false
				}
				return true
			}, 5*time.Second, time.Millisecond)
			if !started {
				channelSchedulerRefreshMu.Unlock()
				t.FailNow()
			}
			_, restoreErr := channelSchedulerEngine.RestoreAdmission(channel.Id)
			channelSchedulerRefreshMu.Unlock()
			quarantineConfigPolicyMu.Lock()
			quarantineConfigPolicyMu.Unlock()
			require.NoError(t, restoreErr)
			assert.Equal(t, "auto", channelSchedulerEngine.Snapshot().Channels[0].Policy.Mode)
			assert.Equal(t, 100, channelSchedulerEngine.Snapshot().Channels[0].SoftAdmissionPercent)
		} else {
			ProcessChannelError(c, channelError, apiErr, info)
			require.Eventually(t, func() bool {
				return channelSchedulerEngine.Snapshot().Channels[0].Policy.Mode == "drain"
			}, 5*time.Second, time.Millisecond, "a new failure still enables automatic soft exit")
			quarantineConfigPolicyMu.Lock()
			quarantineConfigPolicyMu.Unlock()
		}
	}
	var errorLogs int64
	require.NoError(t, db.Model(&model.Log{}).Where("channel_id = ? AND type = ?", channel.Id, model.LogTypeError).Count(&errorLogs).Error)
	assert.EqualValues(t, 2, errorLogs, "both old and new errors retain their audit rows")
	assert.EqualValues(t, 2, channelSchedulerEngine.Snapshot().Summary.Failures)
	assert.Equal(t, 2, channelSchedulerEngine.History(1, 10, channel.Id, "attempt").Total)
}

func TestProcessChannelErrorMasksDisableReasonAndNotification(t *testing.T) {
	previousDB, previousType := model.DB, common.MainDatabaseType()
	previousCache, previousRedis := common.MemoryCacheEnabled, common.RedisEnabled
	previousAutoDisable, previousErrorLog := common.AutomaticDisableChannelEnabled, constant.ErrorLogEnabled
	previousNotifyLimit := constant.NotifyLimitCount
	previousClient, previousWorker := httpClient, system_setting.WorkerUrl
	fetch := system_setting.GetFetchSetting()
	previousFetch := *fetch
	t.Cleanup(func() {
		model.DB = previousDB
		common.SetMainDatabaseType(previousType)
		common.MemoryCacheEnabled, common.RedisEnabled = previousCache, previousRedis
		common.AutomaticDisableChannelEnabled, constant.ErrorLogEnabled = previousAutoDisable, previousErrorLog
		constant.NotifyLimitCount = previousNotifyLimit
		httpClient, system_setting.WorkerUrl = previousClient, previousWorker
		*fetch = previousFetch
	})
	database, err := gorm.Open(sqlite.Open(":memory:"), &gorm.Config{})
	require.NoError(t, err)
	sqlDB, err := database.DB()
	require.NoError(t, err)
	sqlDB.SetMaxOpenConns(1)
	t.Cleanup(func() { require.NoError(t, sqlDB.Close()) })
	require.NoError(t, database.AutoMigrate(&model.Channel{}, &model.Ability{}, &model.User{}))
	model.DB = database
	common.SetMainDatabaseType(common.DatabaseTypeSQLite)
	common.MemoryCacheEnabled, common.RedisEnabled = false, false
	common.AutomaticDisableChannelEnabled, constant.ErrorLogEnabled = true, false
	constant.NotifyLimitCount = 10
	channel := &model.Channel{Name: "relay-review", Key: "fixture-key", Type: 1, Status: common.ChannelStatusEnabled, Group: "default", Models: "test-model"}
	require.NoError(t, channel.Insert())
	notifications := make(chan []byte, 1)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		notifications <- body
		w.WriteHeader(http.StatusNoContent)
	}))
	t.Cleanup(server.Close)
	httpClient, system_setting.WorkerUrl = server.Client(), ""
	fetch.EnableSSRFProtection = false
	settings, err := common.Marshal(kitdto.UserSetting{NotifyType: kitdto.NotifyTypeWebhook, WebhookUrl: server.URL})
	require.NoError(t, err)
	root := &model.User{Username: "notification-test-root", Role: common.RoleRootUser, Status: common.UserStatusEnabled, Setting: string(settings)}
	require.NoError(t, database.Create(root).Error)
	notifyKey := fmt.Sprintf("%d:%s:%s", root.Id, formatNotifyType(channel.Id, common.ChannelStatusAutoDisabled), time.Now().Format("2006010215"))
	notifyLimitStore.Delete(notifyKey)
	t.Cleanup(func() { notifyLimitStore.Delete(notifyKey) })
	c, _ := gin.CreateTestContext(httptest.NewRecorder())
	common.SetContextKey(c, constant.ContextKeyChannelBaseUrl, "https://private.example.com")
	apiErr := types.NewErrorWithStatusCode(errors.New("upstream https://private.example.com/path?token=review-token api_key:review-secret"), types.ErrorCodeChannelNoAvailableKey, http.StatusUnauthorized)
	ProcessChannelError(c, types.ChannelError{ChannelId: channel.Id, ChannelName: channel.Name, AutoBan: true}, apiErr, nil)
	var notification WebhookPayload
	select {
	case payload := <-notifications:
		require.NoError(t, common.Unmarshal(payload, &notification))
	case <-time.After(5 * time.Second):
		t.Fatal("automatic channel-disable notification was not delivered")
	}
	loaded, err := model.GetChannelById(channel.Id, true)
	require.NoError(t, err)
	assert.Equal(t, common.ChannelStatusAutoDisabled, loaded.Status)
	wantReason := "status_code=401, upstream https://***.com/***?token=*** api_key:***"
	assert.Equal(t, wantReason, loaded.GetOtherInfo()["status_reason"])
	assert.Contains(t, notification.Content, wantReason)
	assert.NotContains(t, notification.Content, "review-token")
	assert.NotContains(t, notification.Content, "review-secret")
	assert.Equal(t, http.StatusUnauthorized, apiErr.StatusCode)
}

// Only addresses the admin configured are masked: a channel on the base URL
// new-api presets reaches a public official endpoint, and so do adaptors that
// build official endpoints themselves.
func TestUpstreamAddressesMaskOnlyConfiguredAddresses(t *testing.T) {
	for _, tc := range []struct {
		name        string
		channelType int
		baseURL     string
		origin      string
		proxyEnv    string
		message     string
		want        string
	}{
		{
			name:        "preset base URL stays readable",
			channelType: constant.ChannelTypeAnthropic,
			baseURL:     "https://api.anthropic.com",
			origin:      "https://api.anthropic.com",
			message:     "request to https://api.anthropic.com/v1/messages failed, see https://platform.claude.com/docs/en/build-with-claude/task-budgets",
			want:        "request to https://api.anthropic.com/v1/messages failed, see https://platform.claude.com/docs/en/build-with-claude/task-budgets",
		},
		{
			name:        "official endpoint built by the adaptor stays readable",
			channelType: constant.ChannelTypeVertexAi,
			origin:      "https://us-central1-aiplatform.googleapis.com",
			message:     "request to https://us-central1-aiplatform.googleapis.com/v1/projects failed",
			want:        "request to https://us-central1-aiplatform.googleapis.com/v1/projects failed",
		},
		{
			name:        "configured base URL is masked",
			channelType: constant.ChannelTypeOpenAI,
			baseURL:     "https://relay.private.example",
			origin:      "https://relay.private.example",
			message:     "request to https://relay.private.example/v1/chat/completions failed",
			want:        "request to https://***.example/***/***/*** failed",
		},
		{
			name:        "absolute Advanced Custom route is masked",
			channelType: constant.ChannelTypeAdvancedCustom,
			origin:      "https://route.private.example",
			message:     "dial tcp: lookup route.private.example: no such host",
			want:        "dial tcp: lookup ***.***.example: no such host",
		},
		{
			name:        "environment proxy is masked on a preset channel",
			channelType: constant.ChannelTypeAnthropic,
			baseURL:     "https://api.anthropic.com",
			proxyEnv:    "http://egress.private.invalid:8080",
			message:     "proxyconnect tcp: dial tcp: lookup egress.private.invalid: no such host",
			want:        "proxyconnect tcp: dial tcp: lookup ***.***.invalid: no such host",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv("HTTPS_PROXY", tc.proxyEnv)
			t.Setenv("HTTP_PROXY", "")
			c, _ := gin.CreateTestContext(httptest.NewRecorder())
			common.SetContextKey(c, constant.ContextKeyChannelType, tc.channelType)
			common.SetContextKey(c, constant.ContextKeyChannelBaseUrl, tc.baseURL)
			common.SetContextKey(c, constant.ContextKeyUpstreamRequestOrigin, tc.origin)
			apiErr := types.NewErrorWithStatusCode(errors.New(tc.message), types.ErrorCodeBadResponseStatusCode, http.StatusBadGateway)

			assert.Equal(t, tc.want, apiErr.ToOpenAIError(common.UpstreamAddresses(c)...).Message)
		})
	}
}

func TestDecideRelayRetryReasons(t *testing.T) {
	upstream := func(status int) *types.NewAPIError {
		return types.NewOpenAIError(errors.New("upstream"), types.ErrorCodeBadResponseStatusCode, status)
	}
	for _, tc := range []struct {
		name    string
		err     *types.NewAPIError
		retries int
		setup   func(*gin.Context)
		want    PolicyDecision
	}{
		{name: "retry status matched", err: upstream(http.StatusTooManyRequests), retries: 1, want: PolicyDecision{Action: "retry", Reason: "retry_status_matched", Source: "global"}},
		{name: "status outside retry rules", err: upstream(http.StatusBadRequest), retries: 1, want: PolicyDecision{Action: "stop", Reason: "status_not_retryable", Source: "global"}},
		{name: "attempt budget exhausted", err: upstream(http.StatusTooManyRequests), retries: 0, want: PolicyDecision{Action: "stop", Reason: "attempt_budget_exhausted", Source: "global"}},
		{name: "always skipped status", err: upstream(http.StatusGatewayTimeout), retries: 1, want: PolicyDecision{Action: "stop", Reason: "system_retry_exclusion", Source: "system"}},
		{name: "success status never retries", err: upstream(http.StatusOK), retries: 1, want: PolicyDecision{Action: "stop", Reason: "system_retry_exclusion", Source: "system"}},
		{name: "skip retry error", err: types.NewErrorWithStatusCode(errors.New("local"), types.ErrorCodeInvalidRequest, http.StatusBadRequest, types.ErrOptionWithSkipRetry()), retries: 1, want: PolicyDecision{Action: "stop", Reason: "non_retryable_error", Source: "system"}},
		{name: "channel error retries without budget", err: types.NewError(errors.New("no key"), types.ErrorCodeChannelNoAvailableKey), retries: 0, want: PolicyDecision{Action: "retry", Reason: "channel_error", Source: "system"}},
		{name: "single attempt pin", err: upstream(http.StatusTooManyRequests), retries: 1, setup: func(c *gin.Context) {
			GetChannelConstraints(c).AddPin(dto.ChannelPin{ChannelId: 1, Source: dto.PinSourceToken, Rank: dto.PinRankToken, RetryMode: dto.PinRetrySingleAttempt})
		}, want: PolicyDecision{Action: "stop", Reason: "pinned_channel", Source: "channel_constraint"}},
		{name: "strict session", err: upstream(http.StatusTooManyRequests), retries: 1, setup: func(c *gin.Context) {
			c.Set(ginKeyChannelAffinitySkipRetry, true)
			RequestPolicy(c).SessionModeSource = "global"
		}, want: PolicyDecision{Action: "stop", Reason: "strict_session", Source: "global"}},
		{name: "bound stateful affinity retries on its owner", err: upstream(http.StatusTooManyRequests), retries: 10, setup: func(c *gin.Context) {
			c.Request = httptest.NewRequest(http.MethodPost, "/v1/responses", strings.NewReader(`{"previous_response_id":"resp_existing","input":"continue"}`))
			c.Set(schedulerRequestContextKey, &schedulerRequestState{enabled: true, supported: true, ownershipReason: "upstream_state_reference", sameStateRetrySafe: true})
			c.Set(ginKeyChannelAffinityBound, true)
			RequestPolicy(c).SessionMode = "strict"
			RequestPolicy(c).SessionModeSource = "responses_state"
		}, want: PolicyDecision{Action: "retry", Reason: "affinity_channel_failure", Source: "channel_affinity"}},
		{name: "bound affinity does not retry an explicitly skipped error", err: types.NewErrorWithStatusCode(errors.New("local"), types.ErrorCodeInvalidRequest, http.StatusBadRequest, types.ErrOptionWithSkipRetry()), retries: 10, setup: func(c *gin.Context) {
			c.Set(ginKeyChannelAffinityBound, true)
		}, want: PolicyDecision{Action: "stop", Reason: "non_retryable_error", Source: "system"}},
		{name: "nil error", retries: 1, want: PolicyDecision{Action: "stop", Reason: "request_completed", Source: "system"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c, _ := gin.CreateTestContext(httptest.NewRecorder())
			if tc.setup != nil {
				tc.setup(c)
			}
			decision := DecideRelayRetry(c, tc.err, tc.retries)
			assert.Equal(t, tc.want, decision)
			assert.Equal(t, tc.want.Action == "retry", ShouldRetryRelayError(c, tc.err, tc.retries))
		})
	}
}

func TestLossyMigrationRetriesBeforeDeliveryGatewayFailure(t *testing.T) {
	c, _ := gin.CreateTestContext(httptest.NewRecorder())
	c.Request = httptest.NewRequest(http.MethodPost, "/v1/responses", strings.NewReader(`{"input":"current"}`))
	c.Set(lossyPrivateStateKey, &lossyPrivateState{active: true, body: []byte(`{"input":"current"}`)})
	c.Set(schedulerRequestContextKey, &schedulerRequestState{channelID: 17, sameStateRetrySafe: true, replayable: true, excluded: map[int]bool{}})
	err := types.NewErrorWithStatusCode(errors.New("upstream response failed before delivery"), SchedulerDeliveryFailureCode, http.StatusBadGateway)
	decision := DecideRelayRetry(c, err, 1)
	assert.Equal(t, PolicyDecision{Action: "retry", Reason: "cache_owner_exhausted_migrate", Source: "scheduler"}, decision)

	skipped := types.NewErrorWithStatusCode(errors.New("upstream rejected before delivery"), SchedulerDeliveryFailureCode, http.StatusBadRequest, types.ErrOptionWithSkipRetry())
	decision = DecideRelayRetry(c, skipped, 1)
	assert.Equal(t, PolicyDecision{Action: "stop", Reason: "non_retryable_error", Source: "upstream"}, decision)
}

func TestAffinityRetryLimitRequiresAnActualOwner(t *testing.T) {
	c, _ := gin.CreateTestContext(httptest.NewRecorder())
	assert.Zero(t, ChannelAffinityRetryLimit(c), "a matched rule without a selected owner gets no expanded budget")
	MarkChannelAffinityUsed(c, "default", 7)
	assert.Equal(t, ChannelAffinityMaxRetries, ChannelAffinityRetryLimit(c))
}

func TestAffinityRetryLimitUsesSchedulerConfig(t *testing.T) {
	previous := channelSchedulerEngine
	t.Cleanup(func() { channelSchedulerEngine = previous })
	channelSchedulerEngine = channelscheduler.New("")
	for _, tc := range []struct {
		name                string
		scheduled, portable bool
		budget              int
	}{
		{name: "strict owner", scheduled: true, budget: 1},
		{name: "portable scheduler", scheduled: true, portable: true, budget: 4},
		{name: "non-scheduler websocket", budget: 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			value := 1
			_, err := channelSchedulerEngine.PatchSettings(channelscheduler.ConfigPatch{AffinityRetryLimit: &value})
			require.NoError(t, err)
			c, _ := gin.CreateTestContext(httptest.NewRecorder())
			c.Request = httptest.NewRequest(http.MethodPost, "/v1/responses", strings.NewReader(`{"input":"hello"}`))
			c.Set(schedulerRequestContextKey, &schedulerRequestState{enabled: tc.scheduled, supported: true, replayable: tc.portable, sameStateRetrySafe: true, affinityChannelID: 7, affinityGroup: "default"})
			RequestPolicy(c).SessionMode, RequestPolicy(c).SessionModeSource = "strict", "responses_state"
			if tc.portable {
				RequestPolicy(c).SessionMode = "prefer"
			}
			MarkChannelAffinityUsed(c, "default", 7)
			value = 10
			_, err = channelSchedulerEngine.PatchSettings(channelscheduler.ConfigPatch{AffinityRetryLimit: &value})
			require.NoError(t, err)
			assert.Equal(t, 1, ChannelAffinityRetryLimit(c), "admin edits must not increase an in-flight owner budget")
			assert.Equal(t, tc.budget, ChannelAffinityAttemptLimit(c))
			upstream := types.WithOpenAIError(types.OpenAIError{Code: "server_error", Type: "server_error"}, http.StatusBadGateway)
			RequestPolicy(c).Attempts = 1
			assert.Equal(t, "affinity_channel_failure", DecideRelayRetry(c, upstream, 50).Reason)
			RequestPolicy(c).Attempts = 2
			if tc.portable {
				assert.Equal(t, "affinity_portable_fallback", DecideRelayRetry(c, upstream, 50).Reason)
			} else {
				assert.Equal(t, "attempt_budget_exhausted", DecideRelayRetry(c, upstream, 50).Reason)
			}
			if !tc.scheduled {
				selected, _, selectionErr := SelectChannelForRequest(c, "test-model", &RetryParam{Ctx: c, TokenGroup: "default", ModelName: "test-model", Retry: common.GetPointer(2)})
				assert.Nil(t, selected)
				require.NotNil(t, selectionErr)
				assert.Equal(t, "affinity_retry_unavailable", selectionErr.Message)
			}
		})
	}
}

func TestAffinityRetryOnlyRetriesTransientFailures(t *testing.T) {
	for _, tc := range []struct {
		name   string
		status int
		code   string
		want   bool
		reason string
	}{
		{name: "model unsupported", status: http.StatusNotFound, code: "model_not_found", want: true, reason: "affinity_portable_fallback"},
		{name: "invalid credential", status: http.StatusUnauthorized, code: "invalid_api_key", want: true, reason: "affinity_portable_fallback"},
		{name: "model access forbidden", status: http.StatusForbidden, code: "model_access_denied", want: true, reason: "affinity_portable_fallback"},
		{name: "unknown forbidden", status: http.StatusForbidden, reason: "non_retryable_error"},
		{name: "unknown not found", status: http.StatusNotFound, reason: "non_retryable_error"},
		{name: "bad gateway", status: http.StatusBadGateway, want: true, reason: "affinity_channel_failure"},
		{name: "service unavailable", status: http.StatusServiceUnavailable, want: true, reason: "affinity_channel_failure"},
		{name: "rate limited", status: http.StatusTooManyRequests, want: true, reason: "affinity_channel_failure"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c, _ := gin.CreateTestContext(httptest.NewRecorder())
			c.Request = httptest.NewRequest(http.MethodPost, "/v1/responses", strings.NewReader(`{"input":"hello"}`))
			c.Set(ginKeyChannelAffinityBound, true)
			state := &schedulerRequestState{enabled: true, supported: true, replayable: true, sameStateRetrySafe: true, replayReason: "portable_request", affinityChannelID: 7, affinityGroup: "default"}
			c.Set(schedulerRequestContextKey, state)
			RequestPolicy(c).SessionMode = "prefer"
			err := types.WithOpenAIError(types.OpenAIError{Code: tc.code, Type: "upstream_error", Message: "upstream"}, tc.status)
			decision := DecideRelayRetry(c, err, 1)
			assert.Equal(t, tc.want, decision.Action == "retry")
			assert.Equal(t, tc.reason, decision.Reason)
		})
	}
}

func TestAffinityRetryClassifiesOriginalHTTPAndSSEFailures(t *testing.T) {
	for _, tc := range []struct {
		name, code, kind       string
		status                 int
		portable, stream, skip bool
		want                   string
	}{
		{name: "HTTP context validation", status: 422, code: "context_length_exceeded", kind: "invalid_request_error", portable: true, want: "stop"},
		{name: "HTTP content rejection", status: 403, code: "content_policy_violation", kind: "server_error", portable: true, want: "stop"},
		{name: "HTTP content type wins over permission code", status: 403, code: "permission_error", kind: "content_policy_violation", portable: true, want: "stop"},
		{name: "SSE credential failure stays stopped on strict owner", code: "invalid_api_key", kind: "server_error", stream: true, want: "stop"},
		{name: "SSE credential failure switches portable owner", code: "invalid_api_key", kind: "server_error", portable: true, stream: true, want: "affinity_portable_fallback"},
		{name: "SSE model invalid request is provider local", code: "model_not_found", kind: "invalid_request_error", portable: true, stream: true, want: "affinity_portable_fallback"},
		{name: "SSE content rejection survives wrapper", status: 403, code: "content_policy_violation", kind: "server_error", portable: true, stream: true, want: "stop"},
		{name: "SSE encrypted rejection survives wrapper", code: "encrypted_context_invalid", kind: "invalid_request_error", portable: true, stream: true, want: "stop"},
		{name: "SSE transient stays retryable", code: "server_error", kind: "server_error", stream: true, want: "affinity_channel_failure"},
		{name: "explicit skip overrides provider fallback", status: 401, code: "invalid_api_key", portable: true, skip: true, want: "stop"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c, _ := gin.CreateTestContext(httptest.NewRecorder())
			c.Request = httptest.NewRequest(http.MethodPost, "/v1/responses", strings.NewReader(`{"input":"hello"}`))
			state := &schedulerRequestState{enabled: true, supported: true, replayable: tc.portable, sameStateRetrySafe: true, affinityChannelID: 7, affinityGroup: "default"}
			c.Set(schedulerRequestContextKey, state)
			c.Set(ginKeyChannelAffinityBound, true)
			RequestPolicy(c).Attempts = 1
			RequestPolicy(c).SessionMode, RequestPolicy(c).SessionModeSource = "strict", "responses_state"
			if tc.portable {
				RequestPolicy(c).SessionMode = "prefer"
			}
			upstream := types.WithOpenAIError(types.OpenAIError{Code: tc.code, Type: tc.kind}, tc.status)
			if tc.stream {
				stream := relaycommon.NewStreamStatus()
				stream.MarkFailed(tc.code, tc.kind, tc.status)
				common.SetContextKey(c, constant.ContextKeyResponseStreamStatus, stream)
				upstream = types.NewOpenAIError(errors.New("buffered upstream failed"), SchedulerDeliveryFailureCode, http.StatusBadGateway)
			}
			if tc.skip {
				upstream = types.NewErrorWithStatusCode(errors.New("must not replay"), types.ErrorCodeInvalidRequest, tc.status, types.ErrOptionWithSkipRetry())
			}
			decision := DecideRelayRetry(c, upstream, 10)
			if tc.want == "stop" {
				assert.Equal(t, "stop", decision.Action)
				assert.False(t, state.affinityFallback)
			} else {
				assert.Equal(t, "retry", decision.Action)
				assert.Equal(t, tc.want, decision.Reason)
			}
		})
	}
}

func TestRequestPolicyEventsReachLogAdminInfo(t *testing.T) {
	previousAutoDisable := common.AutomaticDisableChannelEnabled
	common.AutomaticDisableChannelEnabled = true
	t.Cleanup(func() { common.AutomaticDisableChannelEnabled = previousAutoDisable })
	c, _ := gin.CreateTestContext(httptest.NewRecorder())
	c.Request = httptest.NewRequest(http.MethodPost, "/v1/chat/completions", nil)
	c.Set("auto_ban", true)
	c.Set("channel_id", 7)
	state := RequestPolicy(c)
	state.BeginAttempt(&model.Channel{Id: 7}, "default")
	apiErr := types.NewOpenAIError(errors.New("invalid credential"), types.ErrorCodeBadResponseStatusCode, http.StatusUnauthorized)
	RecordPolicyFailure(c, 7, apiErr, DecideRelayRetry(c, apiErr, 0))

	failed := model.NewLogOther()
	AppendRelayLogAdminInfo(c, nil, failed)
	events, ok := failed.Snapshot()["admin_info"].(map[string]any)["request_policy"].([]PolicyEvent)
	require.True(t, ok, "a failed relay exposes its decision events to administrators")
	require.Len(t, events, 3)
	assert.Equal(t, PolicyDecision{Action: "attempt", Reason: "channel_selected", Source: "routing"}, events[0].Decision)
	assert.Equal(t, "default", events[0].Group)
	assert.Equal(t, PolicyDecision{Action: "failure", Reason: "upstream_failure", Source: "upstream"}, events[1].Decision)
	assert.Equal(t, http.StatusUnauthorized, events[1].Status)
	assert.Equal(t, PolicyDecision{Action: "stop", Reason: "attempt_budget_exhausted", Source: "global"}, events[2].Decision)
	assert.Equal(t, "channel_disable_requested", events[2].Health, "the health entry follows the automatic disable rules")
	common.SetContextKey(c, constant.ContextKeyChannelIsMultiKey, true)
	RecordPolicyFailure(c, 7, apiErr, DecideRelayRetry(c, apiErr, 0))
	assert.Equal(t, "key_disable_requested", state.Events()[4].Health)

	state.BeginAttempt(&model.Channel{Id: 8}, "default")
	c.Set("channel_id", 8)
	MarkRequestPolicySuccess(c, nil)
	MarkRequestPolicySuccess(c, nil)
	succeeded := model.NewLogOther()
	AppendRelayLogAdminInfo(c, nil, succeeded)
	events, ok = succeeded.Snapshot()["admin_info"].(map[string]any)["request_policy"].([]PolicyEvent)
	require.True(t, ok, "a successful relay exposes its decision events to administrators")
	require.Len(t, events, 7, "the outcome is recorded once")
	assert.Equal(t, PolicyDecision{Action: "success", Reason: "request_completed", Source: "upstream"}, events[6].Decision)
	assert.Equal(t, 8, events[6].ChannelID)
	assert.Equal(t, 2, events[6].Attempt)
	assert.True(t, state.Successful)

	untouched, _ := gin.CreateTestContext(httptest.NewRecorder())
	other := model.NewLogOther()
	AppendRelayLogAdminInfo(untouched, nil, other)
	assert.NotContains(t, other.Snapshot()["admin_info"], "request_policy", "requests without decisions do not carry an empty record")
}

func TestStorageQuotaHTTPClassificationAndRetry(t *testing.T) {
	const valid = `{"error":{"type":"invalid_request_error","code":"invalid_request","message":"  DISK   cache quota exceeded ","param":null}}`
	for _, tc := range []struct {
		name    string
		body    string
		status  int
		trusted bool
	}{
		{"confirmed", valid, 400, true},
		{"parameter", strings.Replace(valid, "null", `"input"`, 1), 400, false},
		{"echo", strings.Replace(valid, "DISK", "user said: DISK", 1), 400, false},
		{"quota only", strings.Replace(valid, "DISK   cache ", "", 1), 400, false},
		{"conflicting type", strings.Replace(valid, "invalid_request_error", "content_policy_violation", 1), 400, false},
		{"conflicting envelope", strings.Replace(valid, `"error":`, `"code":"permission_error","error":`, 1), 400, false},
		{"duplicate field", strings.Replace(valid, `"code":`, `"code":"permission_error","code":`, 1), 400, false},
		{"missing type", strings.Replace(valid, `"type":"invalid_request_error",`, "", 1), 400, false},
		{"different code", strings.Replace(valid, `"invalid_request"`, `"invalid_request_error"`, 1), 400, false},
		{"wrong status", valid, 422, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			for _, cache := range []bool{false, true} {
				c, _ := gin.CreateTestContext(httptest.NewRecorder())
				c.Request = httptest.NewRequest(http.MethodPost, "/v1/responses", strings.NewReader(`{"input":"disk cache quota exceeded"}`))
				state := &schedulerRequestState{enabled: true, supported: true, replayable: true, sameStateRetrySafe: true, channelID: 1, affinityChannelID: 1, affinityGroup: "default"}
				c.Set(schedulerRequestContextKey, state)
				if cache {
					c.Set(lossyPrivateStateKey, &lossyPrivateState{})
				}
				failure := RelayErrorHandler(c.Request.Context(), &http.Response{StatusCode: tc.status, Body: io.NopCloser(strings.NewReader(tc.body))}, true)
				assert.Equal(t, tc.trusted, perfmetrics.IsStorageQuotaFailure(failure))
				assert.False(t, scheduledTransientFailure(failure))
				assert.Equal(t, tc.trusted, providerLocalRetryFailure(failure))
				assert.Equal(t, !tc.trusted, retryFailureIsRequestRejection(failure))
				assert.Equal(t, "stop", DecideRelayRetry(c, failure, 0).Action)
				decision := DecideRelayRetry(c, failure, 1)
				assert.Equal(t, tc.trusted, decision.Action == "retry")
				assert.Equal(t, tc.trusted, state.excluded[1])
				result := perfmetrics.AssessRelayOutcome(c.Request.Context(), &relaycommon.RelayInfo{}, failure)
				if tc.trusted {
					assert.Equal(t, types.ErrorCode("invalid_request"), failure.GetErrorCode())
					assert.Equal(t, "storage_quota_failover", decision.Reason)
					assert.Equal(t, perfmetrics.OutcomeFailure, result.HealthOutcome)
					assert.Equal(t, "upstream", result.Attribution)
					RecordPolicyFailure(c, 1, failure, decision)
					events := RequestPolicy(c).Events()
					require.NotEmpty(t, events)
					assert.Equal(t, perfmetrics.StorageQuotaFailure, events[0].Diagnostic.MessageClass)
				} else {
					assert.Equal(t, perfmetrics.OutcomeIgnored, result.HealthOutcome)
				}
			}
		})
	}
}

func TestStorageQuotaRetryGuards(t *testing.T) {
	const body = `{"error":{"type":"upstream_error","code":"invalid_request","message":"disk cache quota exceeded"}}`
	for _, cache := range []bool{false, true} {
		for _, guard := range []string{"skip", "strict", "strict with owner", "pin", "committed", "canceled", "tool", "private", "SSE", "event stream header", "untrusted", "remapped"} {
			t.Run(fmt.Sprintf("%s/cache=%v", guard, cache), func(t *testing.T) {
				c, _ := gin.CreateTestContext(httptest.NewRecorder())
				c.Request = httptest.NewRequest(http.MethodPost, "/v1/responses", strings.NewReader(`{"input":"safe"}`))
				state := &schedulerRequestState{enabled: true, supported: true, replayable: true, sameStateRetrySafe: true, channelID: 19}
				c.Set(schedulerRequestContextKey, state)
				if cache {
					c.Set(lossyPrivateStateKey, &lossyPrivateState{})
				}
				failure := RelayErrorHandler(c.Request.Context(), &http.Response{StatusCode: 400, Body: io.NopCloser(strings.NewReader(body))}, false)
				require.True(t, perfmetrics.IsStorageQuotaFailure(failure))
				switch guard {
				case "skip":
					types.ErrOptionWithSkipRetry()(failure)
				case "strict":
					RequestPolicy(c).SessionMode = "strict"
				case "strict with owner":
					RequestPolicy(c).SessionMode, RequestPolicy(c).SessionModeSource = "strict", "responses_state"
					setChannelAffinityContext(c, channelAffinityMeta{CacheKey: "strict", ExplicitStrict: true})
				case "event stream header":
					failure = RelayErrorHandler(c.Request.Context(), &http.Response{
						StatusCode: 400, Body: io.NopCloser(strings.NewReader(body)), Header: http.Header{"Content-Type": []string{"text/event-stream; charset=utf-8"}},
					}, false)
					assert.False(t, perfmetrics.IsStorageQuotaFailure(failure))
				case "pin":
					GetChannelConstraints(c).AddPin(dto.ChannelPin{ChannelId: 19, Source: dto.PinSourceToken, Rank: dto.PinRankToken})
				case "committed":
					c.Writer.WriteHeaderNow()
				case "canceled":
					ctx, cancel := context.WithCancel(c.Request.Context())
					cancel()
					c.Request = c.Request.WithContext(ctx)
				case "tool":
					state.retryUnsafeObserved = true
				case "private":
					state.replayable, state.ownershipReason = false, "upstream_state_file_id"
				case "SSE":
					stream := relaycommon.NewStreamStatus()
					stream.MarkFailed("invalid_request", "invalid_request_error", 400)
					common.SetContextKey(c, constant.ContextKeyResponseStreamStatus, stream)
					failure = types.NewOpenAIError(errors.New("disk cache quota exceeded"), SchedulerDeliveryFailureCode, http.StatusBadGateway)
				case "untrusted":
					failure = types.WithOpenAIError(failure.ToOpenAIError(), 400)
				case "remapped":
					ResetStatusCode(failure, `{"400":503}`)
				}
				assert.Equal(t, "stop", DecideRelayRetry(c, failure, 3).Action)
				assert.Empty(t, state.excluded)
			})
		}
	}
}

func TestFixedProviderFaults(t *testing.T) {
	t.Setenv("HC_V7_REQUIRE_ACTIVE", "true")
	for _, tc := range []struct {
		status int
		body   string
		retry  bool
	}{
		{503, "private-marker", true},
		{500, "", true},
		{502, `{"error":{"message":"invalid prompt: your prompt was flagged for violating our usage policy private-marker"}}`, false},
		{502, `{"error":{"type":"server_error","code":"content_blocked","message":"private-marker"}}`, false},
		{503, `{"error":{"message":"The encrypted content could not be verified private-marker"}}`, false},
		{403, `{"error":{"type":"permission_error","message":"Request blocked by content safety policy private-marker"}}`, false},
		{403, `{"error":{"type":"permission_error","message":"提示词安全拒绝 private-marker"}}`, false},
		{403, `{"error":{"code":"group_disabled","message":"private-marker"}}`, true},
		{404, `{"error":{"type":"invalid_request_error","code":"model_not_found","message":"private-marker"}}`, true},
		{400, `{"error":{"type":"invalid_request_error","code":"model_not_found","message":"Content policy violation private-marker"}}`, false},
		{400, `{"error":{"type":"invalid_request_error","message":"private-marker"}}`, false},
		{413, `{"message":"private-marker"}`, false},
		{451, `{"error":{"type":"permission_error","message":"private-marker"}}`, false},
		{429, `{"error":"too many requests private-marker"}`, true},
		{502, "请求被内容安全规则拦截 private-marker", false},
		{502, `{"detail":"context length exceeded private-marker"}`, false},
		{502, `{"error":{"type":"invalid_request_error","code":"token_expired","message":"private-marker"}}`, true},
		{403, `{"error":{"type":"permission_error","message":"Content violates usage guidelines private-marker"}}`, false},
		{502, `{"error":{"type":"server_error","message":"上游内容安全审查未通过 private-marker"}}`, false},
		{502, `{"error":{"code":"content_blocked","message":"private-marker"},"response":{"error":{"code":"server_error"}}}`, false},
		{502, `{"error":{"message":"No tool output found for this call private-marker"}}`, false},
		{502, `{"error":{"code":"unsupported_parameter","message":"private-marker"}}`, false},
		{500, `{"error":"please do not automatically retry the same request private-marker"}`, false},
		{502, `{"error":"previous_response_id requires the original account private-marker"}`, false},
		{502, `{"error":"the encrypted state owner is currently unavailable private-marker"}`, false},
		{502, `{"error":"user input is invalid private-marker"}`, false},
		{422, `{"error":{"type":"api_error","message":"No provider within your price limit can serve this model now private-marker"}}`, true},
		{422, `{"error":{"type":"api_error","message":"No provider within your price limit can serve this model now: content policy violation private-marker"}}`, false},
		{400, `{"error":{"type":"upstream_error","message":"Upstream service temporarily unavailable. Please retry later."}}`, true},
		{400, `{"error":{"type":"upstream_error","message":"Upstream service temporarily unavailable. Please retry later. Invalid parameter."}}`, false},
		{400, `{"error":{"type":"server_error","message":"upstream request failed"}}`, false},
		{502, `{"error":{"code":"model_not_found","type":"invalid_request_error","message":"private-marker"}}`, true},
	} {
		t.Run(fmt.Sprint(tc.status), func(t *testing.T) {
			c, _ := gin.CreateTestContext(httptest.NewRecorder())
			c.Request = httptest.NewRequest(http.MethodPost, "/v1/chat/completions", strings.NewReader("{}"))
			c.Set(schedulerRequestContextKey, &schedulerRequestState{enabled: true, supported: true, replayable: true})
			err := RelayErrorHandler(c.Request.Context(), &http.Response{StatusCode: tc.status, Header: http.Header{}, Body: io.NopCloser(strings.NewReader(tc.body))}, false)
			require.NotNil(t, err)
			assert.NotContains(t, err.Error(), "private-marker")
			assert.NotContains(t, err.ToOpenAIError().Message, "private-marker")
			if tc.retry {
				assert.Equal(t, http.StatusBadGateway, RelayClientStatus(err))
			}
			assert.Equal(t, http.StatusUnauthorized, RelayClientStatus(types.NewOpenAIError(errors.New("local authentication"), "local_auth", http.StatusUnauthorized)))
			assert.Equal(t, tc.retry, DecideRelayRetry(c, err, 1).Action == "retry")
			assert.Equal(t, "stop", DecideRelayRetry(c, err, 0).Action)
			schedulerRequest(c).retryUnsafeObserved = true
			assert.Equal(t, "stop", DecideRelayRetry(c, err, 1).Action)
		})
	}
}
