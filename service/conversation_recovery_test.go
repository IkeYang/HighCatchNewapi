package service

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/constant"
	"github.com/QuantumNous/new-api/dto"
	"github.com/QuantumNous/new-api/model"
	channelscheduler "github.com/QuantumNous/new-api/pkg/channel_scheduler"
	recovery "github.com/QuantumNous/new-api/pkg/conversation_recovery"
	relaycommon "github.com/QuantumNous/new-api/relay/common"
	"github.com/QuantumNous/new-api/relaykit/types"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"
)

func installConversationRecoveryTest(t *testing.T) *recovery.Store {
	t.Helper()
	lossyPrivateBindings.Lock()
	oldBindings := lossyPrivateBindings.entries
	lossyPrivateBindings.entries = make(map[string]lossyPrivateBinding)
	lossyPrivateBindings.Unlock()
	t.Cleanup(func() {
		lossyPrivateBindings.Lock()
		lossyPrivateBindings.entries = oldBindings
		lossyPrivateBindings.Unlock()
	})
	oldRuntime := conversationRecoveryCurrent.Swap(nil)
	oldUnavailable := conversationRecoveryUnavailable.Swap(false)
	oldScheduler := channelSchedulerEngine
	channelSchedulerEngine = channelscheduler.New(filepath.Join(t.TempDir(), "scheduler.json"))
	config := channelSchedulerEngine.Config()
	config.Mode = "auto"
	_, configErr := channelSchedulerEngine.SetConfig(config)
	require.NoError(t, configErr)
	store, err := recovery.New(recovery.DefaultConfig())
	require.NoError(t, err)
	conversationRecoveryCurrent.Store(&conversationRecoveryRuntime{store: store, stop: make(chan struct{})})
	t.Cleanup(func() {
		require.NoError(t, CloseConversationRecovery())
		conversationRecoveryCurrent.Store(oldRuntime)
		conversationRecoveryUnavailable.Store(oldUnavailable)
		channelSchedulerEngine = oldScheduler
	})
	return store
}

func conversationRecoveryContextTest(t *testing.T, body string, tokenID int) *gin.Context {
	t.Helper()
	c, _ := gin.CreateTestContext(httptest.NewRecorder())
	c.Request = httptest.NewRequest(http.MethodPost, "/v1/responses", strings.NewReader(body))
	c.Request.Header.Set("Content-Type", "application/json")
	common.SetContextKey(c, constant.ContextKeyUserId, 100)
	common.SetContextKey(c, constant.ContextKeyTokenId, tokenID)
	common.SetContextKey(c, constant.ContextKeyUsingGroup, "default")
	RequestPolicy(c).SelectedGroup = "default"
	t.Cleanup(func() { ReleaseLossyPrivateState(c); CancelConversationRecovery(c); common.CleanupBodyStorage(c) })
	return c
}

func TestConversationRecoveryBodyReplacementAndAccessBoundaries(t *testing.T) {
	store := installConversationRecoveryTest(t)
	first := conversationRecoveryContextTest(t, `{"model":"test-model","input":"Remember the blue notebook","stream":true}`, 7)
	require.Nil(t, PrepareConversationRecovery(first, "test-model", "default"))
	first.Set("channel_id", 1)
	require.Nil(t, StartConversationRecoveryAttempt(first, 1))
	ObserveConversationRecoveryOutput(first, []byte(`{"type":"response.completed","response":{"id":"resp_original","status":"completed","output":[{"type":"reasoning","id":"rs_original","encrypted_content":"original-secret"},{"type":"message","role":"assistant","content":[{"type":"output_text","text":"I remember the blue notebook."}]}]}}`))
	completed := &relaycommon.RelayInfo{IsStream: true, StreamStatus: relaycommon.NewStreamStatus()}
	completed.StreamStatus.MarkCompleted()
	completed.StreamStatus.SetEndReason(relaycommon.StreamEndReasonDone, nil)
	FinishConversationRecoveryAttempt(first, completed, nil)
	CompleteConversationRecovery(first, completed, nil)
	require.Positive(t, store.Stats().Checkpoints)

	requestBody := `{"model":"test-model","previous_response_id":"resp_original","input":"What color was it?","stream":true,"temperature":0,"metadata":{"keep":"value"}}`
	failed := conversationRecoveryContextTest(t, requestBody, 7)
	require.Nil(t, PrepareConversationRecovery(failed, "test-model", "default"))
	failed.Set("channel_id", 1)
	require.Nil(t, StartConversationRecoveryAttempt(failed, 1))
	ObserveConversationRecoveryOutput(failed, []byte(`{"type":"response.output_text.delta","delta":"Wrong partial answer"}`))
	interrupted := &relaycommon.RelayInfo{IsStream: true, StreamStatus: relaycommon.NewStreamStatus()}
	interrupted.StreamStatus.MarkFailed("server_error", "server_error", http.StatusBadGateway)
	interrupted.StreamStatus.SetEndReason(relaycommon.StreamEndReasonHandlerStop, nil)
	FinishConversationRecoveryAttempt(failed, interrupted, nil)
	CompleteConversationRecovery(failed, interrupted, nil)

	for _, scenario := range []string{"other token", "pinned", "auto without cross permission"} {
		t.Run(scenario, func(t *testing.T) {
			tokenID, group := 7, "default"
			if scenario == "other token" {
				tokenID = 8
			}
			c := conversationRecoveryContextTest(t, requestBody, tokenID)
			if scenario == "pinned" {
				GetChannelConstraints(c).AddPin(dto.ChannelPin{ChannelId: 1, Source: dto.PinSourceToken, Rank: dto.PinRankToken})
			}
			if scenario == "auto without cross permission" {
				group = "auto"
			}
			require.Nil(t, PrepareConversationRecovery(c, "test-model", group))
			require.False(t, IsConversationRecoveryRetry(c))
			body, err := common.GetBodyStorage(c)
			require.NoError(t, err)
			data, err := body.Bytes()
			require.NoError(t, err)
			require.JSONEq(t, requestBody, string(data))
		})
	}

	retry := conversationRecoveryContextTest(t, requestBody, 7)
	retry.Request.Header.Set("X-Request-Id", "different-downstream-request-id")
	// Classification performed earlier must not leave the old private owner.
	require.False(t, schedulerRequest(retry).replayable)
	require.Nil(t, PrepareConversationRecovery(retry, "test-model", "default"))
	require.True(t, IsConversationRecoveryRetry(retry))
	require.True(t, schedulerRequest(retry).replayable)
	require.True(t, schedulerRequest(retry).excluded[1])
	require.Equal(t, 1, ScheduledAttemptLimit(retry))
	body, err := common.GetBodyStorage(retry)
	require.NoError(t, err)
	data, err := body.Bytes()
	require.NoError(t, err)
	require.False(t, gjson.GetBytes(data, "previous_response_id").Exists())
	require.NotContains(t, string(data), "original-secret")
	require.NotContains(t, string(data), "Wrong partial answer")
	require.Contains(t, string(data), "Remember the blue notebook")
	require.Contains(t, string(data), "I remember the blue notebook.")
	require.Contains(t, string(data), "What color was it?")
	require.True(t, gjson.GetBytes(data, "temperature").Exists())
	require.Equal(t, int64(0), gjson.GetBytes(data, "temperature").Int())
	require.Equal(t, "value", gjson.GetBytes(data, "metadata.keep").String())
	require.Equal(t, int64(len(data)), retry.Request.ContentLength)
	require.NotNil(t, retry.Request.GetBody)
	reader, err := retry.Request.GetBody()
	require.NoError(t, err)
	replayed, err := io.ReadAll(reader)
	require.NoError(t, reader.Close())
	require.NoError(t, err)
	require.Equal(t, data, replayed)
}

func TestConversationRecoveryOptInAndInvalidConfiguration(t *testing.T) {
	oldRuntime := conversationRecoveryCurrent.Swap(nil)
	oldUnavailable := conversationRecoveryUnavailable.Swap(false)
	t.Cleanup(func() {
		require.NoError(t, CloseConversationRecovery())
		conversationRecoveryCurrent.Store(oldRuntime)
		conversationRecoveryUnavailable.Store(oldUnavailable)
	})
	for _, key := range []string{"CONVERSATION_RECOVERY_MAX_BYTES", "CONVERSATION_RECOVERY_MAX_TURN_BYTES", "CONVERSATION_RECOVERY_TTL_SECONDS", "CONVERSATION_RECOVERY_RETRY_TTL_SECONDS", "CONVERSATION_RECOVERY_MAX_ATTEMPTS"} {
		t.Setenv(key, "")
	}
	t.Setenv("CONVERSATION_RECOVERY_ENABLED", "false")
	InitConversationRecovery(filepath.Join(t.TempDir(), "scheduler.json"))
	require.Nil(t, conversationRecoveryCurrent.Load())
	require.False(t, conversationRecoveryUnavailable.Load())
	t.Setenv("CONVERSATION_RECOVERY_ENABLED", "true")
	t.Setenv("CONVERSATION_RECOVERY_MAX_ATTEMPTS", "0")
	InitConversationRecovery(filepath.Join(t.TempDir(), "scheduler.json"))
	require.Nil(t, conversationRecoveryCurrent.Load())
	require.True(t, conversationRecoveryUnavailable.Load())
	t.Setenv("CONVERSATION_RECOVERY_MAX_ATTEMPTS", "5")
	t.Setenv("CONVERSATION_RECOVERY_PATH", filepath.Join(t.TempDir(), "checkpoints"))
	InitConversationRecovery(filepath.Join(t.TempDir(), "scheduler.json"))
	require.NotNil(t, conversationRecoveryCurrent.Load())
	require.False(t, conversationRecoveryUnavailable.Load())
}

func TestConversationRecoveryUnobservedDeliveredStreamIsNotReplayed(t *testing.T) {
	installConversationRecoveryTest(t)
	body := `{"model":"test-model","input":"Use a tool if needed","stream":true,"tools":[{"type":"function","name":"send_email","parameters":{"type":"object"}}]}`
	c := conversationRecoveryContextTest(t, body, 7)
	require.Nil(t, PrepareConversationRecovery(c, "test-model", "default"))
	c.Set("channel_id", 1)
	require.Nil(t, StartConversationRecoveryAttempt(c, 1))
	// An uninstrumented conversion adapter may have delivered tool calls. Its
	// upstream failure alone cannot certify that the turn is safe to rerun.
	c.Writer.Header().Set("Content-Type", "text/event-stream")
	_, err := c.Writer.Write([]byte("data: {\"type\":\"response.output_item.added\"}\n\n"))
	require.NoError(t, err)
	info := &relaycommon.RelayInfo{IsStream: true, StreamStatus: relaycommon.NewStreamStatus()}
	info.StreamStatus.MarkFailed("server_error", "server_error", http.StatusBadGateway)
	info.StreamStatus.SetEndReason(relaycommon.StreamEndReasonHandlerStop, nil)
	FinishConversationRecoveryAttempt(c, info, nil)
	CompleteConversationRecovery(c, info, nil)
	retry := conversationRecoveryContextTest(t, body, 7)
	require.NotNil(t, PrepareConversationRecovery(retry, "test-model", "default"))
	require.False(t, IsConversationRecoveryRetry(retry))
}

func TestConversationRecoveryProactiveRoutingTrustBoundaries(t *testing.T) {
	for _, scenario := range []string{"zero admission", "disabled owner", "draining owner", "capacity owner", "consistent mixed owners", "unknown history", "identity changed", "no healthy alternative", "failed replacement preserves owner", "legacy checkpoint"} {
		t.Run(scenario, func(t *testing.T) {
			db := setupChannelSelectAutoGroupsTest(t)
			common.MemoryCacheEnabled = false
			oldStore := installConversationRecoveryTest(t)
			require.NoError(t, oldStore.Close())
			cfg := recovery.DefaultConfig()
			if scenario != "legacy checkpoint" {
				cfg.ProducerIdentity = responseStateCurrentChannelIdentity
			}
			store, err := recovery.New(cfg)
			require.NoError(t, err)
			conversationRecoveryCurrent.Load().store = store
			owners := responseOwnerTestStore(t)
			t.Setenv("CHANNEL_SCHEDULER_PRICE_PATH", t.TempDir()+"/absent.json")
			for _, id := range []int{1, 2} {
				createChannelSelectAutoGroupsChannel(t, db, id, "default", "test-model")
			}
			require.NoError(t, RefreshChannelScheduler())
			completedInfo := &relaycommon.RelayInfo{IsStream: true, StreamStatus: relaycommon.NewStreamStatus()}
			completedInfo.StreamStatus.MarkCompleted()
			completedInfo.StreamStatus.SetEndReason(relaycommon.StreamEndReasonDone, nil)
			first := conversationRecoveryContextTest(t, `{"model":"test-model","input":"Remember blue","stream":true}`, 7)
			require.Nil(t, PrepareConversationRecovery(first, "test-model", "default"))
			first.Set("channel_id", 1)
			firstLease, _ := channelSchedulerEngine.Acquire(1, "test-model", true, "default")
			require.NotNil(t, firstLease)
			schedulerRequest(first).lease = firstLease
			require.Nil(t, StartConversationRecoveryAttempt(first, 1))
			ObserveConversationRecoveryOutput(first, []byte(`{"type":"response.completed","response":{"id":"r1","status":"completed","output":[{"type":"reasoning","id":"reason-1","encrypted_content":"cipher-1"},{"type":"message","role":"assistant","content":[{"type":"output_text","text":"Remembered blue"}]}]}}`))
			FinishConversationRecoveryAttempt(first, completedInfo, nil)
			CompleteConversationRecovery(first, completedInfo, nil)
			firstLease.Release()
			identity1, ok := responseStateCurrentChannelIdentity(1)
			require.True(t, ok)
			body := `{"model":"test-model","input":[{"type":"reasoning","id":"reason-1","encrypted_content":"cipher-1"},{"role":"user","content":"What color?"}],"stream":true}`
			if scenario == "consistent mixed owners" {
				second := conversationRecoveryContextTest(t, `{"model":"test-model","previous_response_id":"r1","input":"Tell me more","stream":true}`, 7)
				require.Nil(t, PrepareConversationRecovery(second, "test-model", "default"))
				second.Set("channel_id", 2)
				secondLease, _ := channelSchedulerEngine.Acquire(2, "test-model", true, "default")
				require.NotNil(t, secondLease)
				schedulerRequest(second).lease = secondLease
				require.Nil(t, StartConversationRecoveryAttempt(second, 2))
				ObserveConversationRecoveryOutput(second, []byte(`{"type":"response.completed","response":{"id":"r2","status":"completed","output":[{"type":"reasoning","id":"reason-2","encrypted_content":"cipher-2"},{"type":"message","role":"assistant","content":[{"type":"output_text","text":"It is blue"}]}]}}`))
				FinishConversationRecoveryAttempt(second, completedInfo, nil)
				CompleteConversationRecovery(second, completedInfo, nil)
				secondLease.Release()
				body = `{"model":"test-model","input":[{"type":"reasoning","id":"reason-1","encrypted_content":"cipher-1"},{"type":"reasoning","id":"reason-2","encrypted_content":"cipher-2"},{"role":"user","content":"What color?"}],"stream":true}`
			}
			next := conversationRecoveryContextTest(t, body, 7)
			for _, marker := range responseInputStateMarkers(next) {
				identity, id := identity1, 1
				if scenario == "consistent mixed owners" && (marker == responseStateMarker("encrypted", "cipher-2") || marker == responseStateMarker("item", "reason-2")) {
					id = 2
					identity, _ = responseStateCurrentChannelIdentity(2)
				}
				owners.remember([]string{responseStateScopedKey(next, "test-model", "default", marker)}, id, 24*time.Hour, identity)
			}
			switch scenario {
			case "disabled owner":
				require.NoError(t, db.Model(&model.Channel{}).Where("id = ?", 1).Update("status", common.ChannelStatusManuallyDisabled).Error)
				require.NoError(t, RefreshChannelScheduler())
			case "draining owner":
				_, err = channelSchedulerEngine.SetPolicy(1, channelscheduler.Policy{Mode: "drain"}, "test")
				require.NoError(t, err)
			case "capacity owner":
				_, err = channelSchedulerEngine.SetPolicy(1, channelscheduler.Policy{Mode: "auto", MaxConcurrency: 1}, "test")
				require.NoError(t, err)
				held, _ := channelSchedulerEngine.Acquire(1, "test-model", true, "default")
				require.NotNil(t, held)
				defer held.Release()
			case "identity changed":
				require.NoError(t, db.Model(&model.Channel{}).Where("id = ?", 1).Update("key", "rotated-key").Error)
				require.NoError(t, RefreshChannelScheduler())
			case "unknown history":
				body = `{"model":"test-model","input":[{"type":"reasoning","encrypted_content":"unknown-cipher"},{"role":"user","content":"What color?"}],"stream":true}`
				next = conversationRecoveryContextTest(t, body, 7)
				for _, marker := range responseInputStateMarkers(next) {
					owners.remember([]string{responseStateScopedKey(next, "test-model", "default", marker)}, 1, 24*time.Hour, identity1)
				}
			}
			if scenario == "zero admission" || scenario == "unknown history" || scenario == "legacy checkpoint" || scenario == "failed replacement preserves owner" || scenario == "no healthy alternative" {
				channels := []int{1}
				if scenario == "no healthy alternative" {
					channels = append(channels, 2)
				}
				for _, id := range channels {
					for range 20 {
						channelSchedulerEngine.Observe(channelscheduler.AttemptSample{ChannelID: id, Model: "test-model", Group: "default", Success: false, Reason: "test failure"})
					}
				}
			}
			errSelect := PrepareConversationRecovery(next, "test-model", "default")
			if scenario == "identity changed" {
				require.Nil(t, errSelect)
				chosen, _, selectionErr := selectScheduledRequestChannel(next, &RetryParam{Ctx: next, TokenGroup: "default", ModelName: "test-model", RequestPath: "/v1/responses"})
				require.Nil(t, selectionErr)
				require.NotNil(t, chosen)
				assert.Equal(t, 2, chosen.Id)
				assert.True(t, lossyPrivateRequest(next).active)
				assert.NotContains(t, string(lossyPrivateRequest(next).body), "cipher-1")
				return
			}
			require.Nil(t, errSelect)
			attempt := conversationRecoveryRequestFor(next).attempt
			if scenario == "unknown history" || scenario == "legacy checkpoint" || scenario == "capacity owner" || scenario == "consistent mixed owners" {
				assert.False(t, attempt.Reconstructed)
				storage, err := common.GetBodyStorage(next)
				require.NoError(t, err)
				original, err := storage.Bytes()
				require.NoError(t, err)
				assert.Equal(t, body, string(original))
			} else {
				assert.True(t, attempt.Reconstructed, attempt.Reason)
				assert.True(t, attempt.HealthyOnly)
				assert.False(t, ResponseStateOwnershipConflict(next))
				assert.NotContains(t, string(attempt.Body), "cipher-")
				assert.Contains(t, string(attempt.Body), "Remember blue")
				assert.Contains(t, string(attempt.Body), "Remembered blue")
			}
			selected, _, selectionErr := selectScheduledRequestChannel(next, &RetryParam{Ctx: next, TokenGroup: "default", ModelName: "test-model", RequestPath: "/v1/responses"})
			defer ReleaseScheduledRequest(next)
			if scenario == "no healthy alternative" {
				require.NotNil(t, selectionErr)
				assert.Nil(t, selected)
				return
			}
			require.Nil(t, selectionErr)
			require.NotNil(t, selected)
			if scenario == "unknown history" || scenario == "legacy checkpoint" || scenario == "capacity owner" {
				// Exact recovery remains unavailable; the newly authorized
				// lossy continuation may use the remaining visible context.
				assert.Equal(t, 2, selected.Id)
				assert.True(t, lossyPrivateRequest(next).active)
				return
			}
			if scenario != "consistent mixed owners" {
				assert.Equal(t, 2, selected.Id)
			}
			next.Set("channel_id", selected.Id)
			require.Nil(t, StartConversationRecoveryAttempt(next, selected.Id))
			if scenario == "failed replacement preserves owner" {
				failed := &relaycommon.RelayInfo{IsStream: true, StreamStatus: relaycommon.NewStreamStatus()}
				failed.StreamStatus.MarkFailed("server_error", "server_error", 502)
				failed.StreamStatus.SetEndReason(relaycommon.StreamEndReasonHandlerStop, nil)
				FinishConversationRecoveryAttempt(next, failed, nil)
				CompleteConversationRecovery(next, failed, nil)
				original := conversationRecoveryContextTest(t, body, 7)
				owner, _, found := preferredResponseStateOwner(original, "test-model", "default")
				require.True(t, found)
				assert.Equal(t, 1, owner)
				return
			}
			ObserveResponseStateOutput(next, []byte(`{"type":"response.completed","response":{"id":"winner","status":"completed","output":[{"type":"reasoning","id":"winner-reason","encrypted_content":"winner-cipher"},{"type":"message","role":"assistant","content":[{"type":"output_text","text":"Blue"}]}]}}`))
			FinishConversationRecoveryAttempt(next, completedInfo, nil)
			CompleteConversationRecovery(next, completedInfo, nil)
			RecordRelayAffinityOutcome(next, true)
			RecordChannelAffinity(next, selected.Id)
			follow := conversationRecoveryContextTest(t, `{"model":"test-model","input":[{"type":"reasoning","id":"reason-1","encrypted_content":"cipher-1"},{"type":"reasoning","id":"winner-reason","encrypted_content":"winner-cipher"},{"role":"user","content":"Continue"}],"stream":true}`, 7)
			require.Nil(t, PrepareConversationRecovery(follow, "test-model", "default"))
			assert.False(t, conversationRecoveryRequestFor(follow).attempt.Reconstructed)
			assert.Equal(t, selected.Id, lossyPrivateRequest(follow).preserveChannel)
		})
	}
}

func TestConversationRecoveryLogsOnlyStructuralDiagnostic(t *testing.T) {
	installConversationRecoveryTest(t)
	c := conversationRecoveryContextTest(t, `{"model":"test-model","input":[{"type":"private-item-name","content":"private-prompt","encrypted_other":"private-secret"}]}`, 7)
	require.Nil(t, PrepareConversationRecovery(c, "test-model", "default"))
	reasons := []string{}
	for _, event := range RequestPolicy(c).Events() {
		reasons = append(reasons, event.Decision.Reason)
	}
	assert.Contains(t, reasons, "unsupported_recovery_item")
	assert.Contains(t, reasons, "recovery_input_item_type")
	serialized, err := common.Marshal(RequestPolicy(c).Events())
	require.NoError(t, err)
	for _, secret := range []string{"private-item-name", "private-prompt", "private-secret"} {
		assert.NotContains(t, string(serialized), secret)
	}
}

func TestCacheOriginalBeforeLossyContinuation(t *testing.T) {
	for _, scenario := range []string{"remembered winner", "mixed owners newest", "temporary failure", "explicit private rejection", "winner disabled", "delivered", "cancelled", "observed action", "producer evidence"} {
		t.Run(scenario, func(t *testing.T) {
			db := setupChannelSelectAutoGroupsTest(t)
			common.MemoryCacheEnabled = false
			installConversationRecoveryTest(t)
			owners := responseOwnerTestStore(t)
			lossyPrivateBindings.Lock()
			lossyPrivateBindings.entries = make(map[string]lossyPrivateBinding)
			lossyPrivateBindings.Unlock()
			t.Setenv("CHANNEL_SCHEDULER_PRICE_PATH", t.TempDir()+"/absent.json")
			for _, id := range []int{1, 2, 3} {
				createChannelSelectAutoGroupsChannel(t, db, id, "default", "test-model")
			}
			require.NoError(t, RefreshChannelScheduler())
			body := `{ "model":"test-model", "prompt_cache_key":"preserve-session", "tools":[{"type":"web_search"}], "input":[{"role":"user","content":"remember all history"},{"type":"reasoning","encrypted_content":"old-private"},{"type":"reasoning","encrypted_content":"winner-private"},{"role":"user","content":"continue unchanged"}],"stream":true }`
			c := conversationRecoveryContextTest(t, body, 7)
			identity1, _ := responseStateCurrentChannelIdentity(1)
			identity2, _ := responseStateCurrentChannelIdentity(2)
			markers := responseInputStateMarkers(c)
			require.Len(t, markers, 2)
			owners.remember([]string{responseStateScopedKey(c, "test-model", "default", markers[0])}, 1, time.Hour, identity1)
			owners.remember([]string{responseStateScopedKey(c, "test-model", "default", markers[1])}, 2, time.Hour, identity2)
			if scenario != "mixed owners newest" {
				key := responseStateScopedKey(c, "test-model", "default", responseStateMarker("migration_session", "preserve-session"))
				lossyPrivateBindings.Lock()
				lossyPrivateBindings.entries[key] = lossyPrivateBinding{channelID: 2, identity: identity2, expires: time.Now().Add(time.Hour)}
				lossyPrivateBindings.Unlock()
			}
			if scenario == "winner disabled" {
				require.NoError(t, db.Model(&model.Channel{}).Where("id = ?", 2).Update("status", 2).Error)
				require.NoError(t, RefreshChannelScheduler())
			}
			require.Nil(t, PrepareConversationRecovery(c, "test-model", "default"))
			retry := &RetryParam{Ctx: c, TokenGroup: "default", ModelName: "test-model", RequestPath: "/v1/responses"}
			chosen, _, selectionErr := selectScheduledRequestChannel(c, retry)
			require.Nil(t, selectionErr)
			require.NotNil(t, chosen)
			defer ReleaseScheduledRequest(c)
			if scenario == "winner disabled" {
				assert.NotEqual(t, 2, chosen.Id)
				assert.True(t, lossyPrivateRequest(c).active)
				return
			}
			assert.Equal(t, 2, chosen.Id)
			assert.False(t, lossyPrivateRequest(c).active, "a past migration must not clean a new turn before failure")
			storage, err := common.GetBodyStorage(c)
			require.NoError(t, err)
			actual, err := storage.Bytes()
			require.NoError(t, err)
			assert.Equal(t, body, string(actual), "keep original bytes and cache prefix")
			if scenario == "delivered" || scenario == "cancelled" || scenario == "observed action" {
				c.Set("channel_id", chosen.Id)
				BeginScheduledAttempt(c, chosen.Id, "test-model")
				switch scenario {
				case "delivered":
					_, err = c.Writer.Write([]byte("already delivered"))
					require.NoError(t, err)
				case "cancelled":
					ctx, cancel := context.WithCancel(c.Request.Context())
					cancel()
					c.Request = c.Request.WithContext(ctx)
				case "observed action":
					DisallowScheduledStateRetry(c)
				}
				decision := DecideRelayRetry(c, types.NewOpenAIError(errors.New("temporary"), "server_error", 503), 14)
				assert.Equal(t, "stop", decision.Action)
				assert.False(t, lossyPrivateRequest(c).active)
			}
			if scenario == "producer evidence" {
				c.Set("channel_id", chosen.Id)
				BeginScheduledAttempt(c, chosen.Id, "test-model")
				ObserveResponseStateOutput(c, []byte(`{"type":"response.completed","response":{"id":"new-output","status":"completed","output":[{"type":"reasoning","encrypted_content":"fresh-private"}]}}`))
				RecordRelayAffinityOutcome(c, true)
				RecordChannelAffinity(c, chosen.Id)
				id, _, conflict := owners.lookup([]string{responseStateScopedKey(c, "test-model", "default", markers[0])})
				assert.False(t, conflict)
				assert.Equal(t, 1, id, "old producer must not be relabeled")
				id, _, conflict = owners.lookup([]string{responseStateScopedKey(c, "test-model", "default", responseStateMarker("encrypted", "fresh-private"))})
				assert.False(t, conflict)
				assert.Equal(t, 2, id)
			}
			if scenario == "temporary failure" || scenario == "explicit private rejection" {
				c.Set("channel_id", chosen.Id)
				BeginScheduledAttempt(c, chosen.Id, "test-model")
				require.Nil(t, StartConversationRecoveryAttempt(c, chosen.Id))
				code := "server_error"
				if scenario == "explicit private rejection" {
					code = "invalid_encrypted_content"
				}
				decision := DecideRelayRetry(c, types.NewOpenAIError(errors.New("provider failure"), types.ErrorCode(code), 502), 14)
				assert.Equal(t, "retry", decision.Action)
				if scenario == "temporary failure" {
					assert.Equal(t, "cache_owner_retry", decision.Reason)
					assert.False(t, lossyPrivateRequest(c).active)
				} else {
					assert.True(t, lossyPrivateRequest(c).active)
					assert.True(t, schedulerRequest(c).excluded[2])
				}
			}
		})
	}
}

func TestConversationRecoverySelectedLeaseIdentityAndObserverPassthrough(t *testing.T) {
	for _, scenario := range []string{"rotated after selection", "observe without lease", "reconstructed without lease"} {
		t.Run(scenario, func(t *testing.T) {
			db := setupChannelSelectAutoGroupsTest(t)
			common.MemoryCacheEnabled = false
			previous := installConversationRecoveryTest(t)
			require.NoError(t, previous.Close())
			cfg := recovery.DefaultConfig()
			cfg.ProducerIdentity = responseStateCurrentChannelIdentity
			store, err := recovery.New(cfg)
			require.NoError(t, err)
			conversationRecoveryCurrent.Load().store = store
			t.Setenv("CHANNEL_SCHEDULER_PRICE_PATH", t.TempDir()+"/absent.json")
			createChannelSelectAutoGroupsChannel(t, db, 1, "default", "test-model")
			require.NoError(t, RefreshChannelScheduler())
			body := `{"model":"test-model","input":"do not alter this body","stream":true}`
			c := conversationRecoveryContextTest(t, body, 7)
			require.Nil(t, PrepareConversationRecovery(c, "test-model", "default"))
			if scenario == "rotated after selection" {
				selected, _, selectErr := selectScheduledRequestChannel(c, &RetryParam{Ctx: c, TokenGroup: "default", ModelName: "test-model", RequestPath: "/v1/responses"})
				require.Nil(t, selectErr)
				require.Equal(t, 1, selected.Id)
				defer ReleaseScheduledRequest(c)
				require.NoError(t, db.Model(&model.Channel{}).Where("id = ?", 1).Update("key", "new-key-after-selection").Error)
				require.NoError(t, RefreshChannelScheduler())
				startErr := StartConversationRecoveryAttempt(c, 1)
				require.NotNil(t, startErr)
				assert.Equal(t, "conversation_recovery_attempt_unavailable", string(startErr.GetErrorCode()))
				assert.Zero(t, store.Stats().Checkpoints)
				assert.False(t, conversationRecoveryRequestFor(c).started)
			} else {
				config := channelSchedulerEngine.Config()
				config.Mode = "observe"
				_, err := channelSchedulerEngine.SetConfig(config)
				require.NoError(t, err)
				if scenario == "reconstructed without lease" {
					conversationRecoveryRequestFor(c).attempt.Reconstructed = true
				}
				startErr := StartConversationRecoveryAttempt(c, 1)
				if scenario == "reconstructed without lease" {
					require.NotNil(t, startErr)
					return
				}
				require.Nil(t, startErr)
				assert.True(t, conversationRecoveryRequestFor(c).finished)
				assert.Zero(t, store.Stats().Active)
				assert.Zero(t, store.Stats().Checkpoints)
				storage, readErr := common.GetBodyStorage(c)
				require.NoError(t, readErr)
				original, readErr := storage.Bytes()
				require.NoError(t, readErr)
				assert.Equal(t, body, string(original))
				reasons := []string{}
				for _, event := range RequestPolicy(c).Events() {
					reasons = append(reasons, event.Decision.Reason)
				}
				assert.Contains(t, reasons, "recovery_capture_identity_unavailable")
			}
		})
	}
}

func TestLossyPrivateFallbackBudgetWinnerAndSafety(t *testing.T) {
	for _, limit := range []int{1, 2} {
		for _, success := range []bool{false, true} {
			t.Run(fmt.Sprintf("limit%d_success%t", limit, success), func(t *testing.T) {
				db := setupChannelSelectAutoGroupsTest(t)
				common.MemoryCacheEnabled = false
				installConversationRecoveryTest(t)
				owners := responseOwnerTestStore(t)
				lossyPrivateBindings.Lock()
				lossyPrivateBindings.entries = make(map[string]lossyPrivateBinding)
				lossyPrivateBindings.Unlock()
				t.Setenv("CHANNEL_SCHEDULER_PRICE_PATH", t.TempDir()+"/absent.json")
				for _, id := range []int{1, 2, 3} {
					createChannelSelectAutoGroupsChannel(t, db, id, "default", "test-model")
				}
				require.NoError(t, RefreshChannelScheduler())
				config := channelSchedulerEngine.Config()
				config.AffinityRetryLimit = limit
				_, err := channelSchedulerEngine.SetConfig(config)
				require.NoError(t, err)
				canonical := `{"model":"test-model","input":[{"role":"user","content":"remember blue"},{"type":"reasoning","id":"rs_old","encrypted_content":"old-secret","summary":[]},{"type":"compaction","encrypted_content":"compact-secret"},{"role":"user","content":"continue"}],"stream":true,"temperature":0,"max_output_tokens":99}`
				c := conversationRecoveryContextTest(t, canonical, 7)
				defer ReleaseLossyPrivateState(c)
				defer ReleaseScheduledRequest(c)
				identity, _ := responseStateCurrentChannelIdentity(1)
				for _, marker := range responseInputStateMarkers(c) {
					owners.remember([]string{responseStateScopedKey(c, "test-model", "default", marker)}, 1, 24*time.Hour, identity)
				}
				require.Nil(t, PrepareConversationRecovery(c, "test-model", "default"))
				retry := &RetryParam{Ctx: c, TokenGroup: "default", ModelName: "test-model", RequestPath: "/v1/responses"}
				apiErr := types.NewOpenAIError(errors.New("upstream temporary"), "server_error", http.StatusBadGateway)
				for index := 0; index <= limit; index++ {
					retry.SetRetry(index)
					channel, _, selectErr := selectScheduledRequestChannel(c, retry)
					require.Nil(t, selectErr)
					require.Equal(t, 1, channel.Id)
					BeginScheduledAttempt(c, channel.Id, "test-model")
					RequestPolicy(c).Attempts = index + 1
					assert.Equal(t, 4, ChannelAffinityAttemptLimit(c), "shared recovery total remains five in this fixture")
					decision := DecideRelayRetry(c, apiErr, limit+1-index)
					require.Equal(t, "retry", decision.Action)
					if index < limit {
						assert.Equal(t, "cache_owner_retry", decision.Reason)
					} else {
						assert.Equal(t, "cache_owner_exhausted_migrate", decision.Reason)
					}
					ReleaseScheduledRequest(c)
					assert.Positive(t, lossyPrivateRequest(c).reserved, "attempt cleanup must not release request reservation")
				}
				retry.SetRetry(limit + 1)
				channel, _, selectErr := selectScheduledRequestChannel(c, retry)
				require.Nil(t, selectErr)
				require.NotEqual(t, 1, channel.Id)
				lossy := lossyPrivateRequest(c)
				require.True(t, lossy.active)
				assert.NotContains(t, string(lossy.body), "old-secret")
				assert.NotContains(t, string(lossy.body), "compact-secret")
				assert.NotContains(t, string(lossy.body), "rs_old")
				assert.Contains(t, string(lossy.body), "remember blue")
				info := &relaycommon.RelayInfo{}
				require.Nil(t, ApplyLossyFallbackRequest(c, info))
				encoded, e := common.Marshal(info.Request)
				require.NoError(t, e)
				assert.NotContains(t, string(encoded), "old-secret")
				assert.EqualValues(t, 99, gjson.GetBytes(encoded, "max_output_tokens").Int())
				BeginScheduledAttempt(c, channel.Id, "test-model")
				assert.Equal(t, "cache_owner_retry", DecideRelayRetry(c, apiErr, 99).Reason)
				c.Set("channel_id", channel.Id)
				softKey := "lossy-test-" + t.Name()
				setChannelAffinityContext(c, channelAffinityMeta{CacheKey: softKey, TTLSeconds: 3600})
				require.NoError(t, getChannelAffinityCache().SetWithTTL(softKey, 1, time.Hour))
				defer getChannelAffinityCache().DeleteMany([]string{softKey})
				outcomeInfo := &relaycommon.RelayInfo{IsStream: true, StreamStatus: relaycommon.NewStreamStatus()}
				outcomeErr := apiErr
				if success {
					outcomeInfo.StreamStatus.MarkCompleted()
					outcomeInfo.StreamStatus.SetEndReason(relaycommon.StreamEndReasonDone, nil)
					outcomeErr = nil
				} else {
					outcomeInfo.StreamStatus.MarkFailed("server_error", "upstream_error", 502)
					outcomeInfo.StreamStatus.SetEndReason(relaycommon.StreamEndReasonHandlerStop, nil)
				}
				FinishScheduledAttempt(c, outcomeInfo, outcomeErr)
				RecordRelayAffinityOutcome(c, success)
				if !success {
					value, found, err := getChannelAffinityCache().Get(softKey)
					require.NoError(t, err)
					require.True(t, found)
					assert.Equal(t, 1, value)
				}
				RecordChannelAffinity(c, channel.Id)
				CancelConversationRecovery(c) // This unit fixture did not send an upstream attempt.
				again := conversationRecoveryContextTest(t, canonical, 7)
				defer ReleaseLossyPrivateState(again)
				defer ReleaseScheduledRequest(again)
				require.Nil(t, PrepareConversationRecovery(again, "test-model", "default"))
				next, _, nextErr := selectScheduledRequestChannel(again, &RetryParam{Ctx: again, TokenGroup: "default", ModelName: "test-model", RequestPath: "/v1/responses"})
				require.Nil(t, nextErr)
				if success {
					assert.Equal(t, channel.Id, next.Id)
					assert.False(t, lossyPrivateRequest(again).active, "new turn first tries the winner with intact context")
				} else {
					assert.Equal(t, 1, next.Id)
					assert.False(t, lossyPrivateRequest(again).active)
				}
				// Lossy memory must not rewrite the producer of an old encrypted item.
				original := conversationRecoveryContextTest(t, canonical, 7)
				oldOwner, _, found := preferredResponseStateOwner(original, "test-model", "default")
				require.True(t, found)
				assert.Equal(t, 1, oldOwner)
				assert.Contains(t, canonical, "old-secret")
			})
		}
	}
}

func TestLossyPrivateFallbackIneligibleAndDirectUnavailable(t *testing.T) {
	for _, scenario := range []string{"disabled", "drain", "zero", "owner conflict", "identity changed", "already delivered", "side effect", "empty input", "incomplete tool", "budget capacity"} {
		t.Run(scenario, func(t *testing.T) {
			db := setupChannelSelectAutoGroupsTest(t)
			common.MemoryCacheEnabled = false
			installConversationRecoveryTest(t)
			owners := responseOwnerTestStore(t)
			lossyPrivateBindings.Lock()
			lossyPrivateBindings.entries = make(map[string]lossyPrivateBinding)
			lossyPrivateBindings.Unlock()
			t.Setenv("CHANNEL_SCHEDULER_PRICE_PATH", t.TempDir()+"/absent.json")
			for _, id := range []int{1, 2, 3} {
				createChannelSelectAutoGroupsChannel(t, db, id, "default", "test-model")
			}
			require.NoError(t, RefreshChannelScheduler())
			body := `{"model":"test-model","input":[{"type":"compaction_summary","encrypted_content":"old-cipher"},{"role":"user","content":"continue with visible context"}],"stream":true}`
			if scenario == "empty input" {
				body = `{"model":"test-model","input":[{"type":"compaction","encrypted_content":"old-cipher"}],"stream":true}`
			}
			if scenario == "incomplete tool" {
				body = `{"model":"test-model","input":[{"type":"reasoning","encrypted_content":"old-cipher"},{"type":"function_call_output","call_id":"c1","output":"done"},{"role":"user","content":"continue"}],"stream":true}`
			}
			if scenario == "owner conflict" {
				body = `{"model":"test-model","input":[{"type":"reasoning","encrypted_content":"old-cipher"},{"type":"compaction_summary","encrypted_content":"second-cipher"},{"role":"user","content":"continue"}],"stream":true}`
			}
			c := conversationRecoveryContextTest(t, body, 7)
			defer ReleaseLossyPrivateState(c)
			defer ReleaseScheduledRequest(c)
			for i, marker := range responseInputStateMarkers(c) {
				id := 1
				if scenario == "owner conflict" && i > 0 {
					id = 2
				}
				identity, _ := responseStateCurrentChannelIdentity(id)
				owners.remember([]string{responseStateScopedKey(c, "test-model", "default", marker)}, id, 24*time.Hour, identity)
			}
			switch scenario {
			case "disabled":
				require.NoError(t, db.Model(&model.Channel{}).Where("id = ?", 1).Update("status", common.ChannelStatusManuallyDisabled).Error)
				require.NoError(t, RefreshChannelScheduler())
			case "drain":
				_, err := channelSchedulerEngine.SetPolicy(1, channelscheduler.Policy{Mode: "drain"}, "test")
				require.NoError(t, err)
			case "identity changed":
				require.NoError(t, db.Model(&model.Channel{}).Where("id = ?", 1).Update("key", "rotated").Error)
				require.NoError(t, RefreshChannelScheduler())
			case "already delivered":
				_, err := c.Writer.Write([]byte("already sent"))
				require.NoError(t, err)
			case "side effect":
				DisallowScheduledStateRetry(c)
			case "budget capacity":
				previous := lossyPrivateReserved.Swap(lossyPrivateStateTotalBytes)
				defer lossyPrivateReserved.Store(previous)
			}
			if scenario == "zero" || scenario == "already delivered" || scenario == "side effect" || scenario == "empty input" || scenario == "incomplete tool" || scenario == "budget capacity" {
				for range 20 {
					channelSchedulerEngine.Observe(channelscheduler.AttemptSample{ChannelID: 1, Model: "test-model", Group: "default", Reason: "failed"})
				}
			}
			prepareErr := PrepareConversationRecovery(c, "test-model", "default")
			if scenario == "identity changed" && prepareErr != nil {
				return
			}
			require.Nil(t, prepareErr)
			chosen, _, selectErr := selectScheduledRequestChannel(c, &RetryParam{Ctx: c, TokenGroup: "default", ModelName: "test-model", RequestPath: "/v1/responses"})
			if scenario == "owner conflict" {
				require.Nil(t, selectErr)
				require.NotNil(t, chosen)
				assert.Equal(t, 2, chosen.Id)
				assert.False(t, lossyPrivateRequest(c).active)
			} else if scenario == "disabled" || scenario == "drain" || scenario == "zero" || scenario == "identity changed" || scenario == "incomplete tool" || scenario == "budget capacity" {
				require.Nil(t, selectErr)
				require.NotNil(t, chosen)
				require.True(t, lossyPrivateRequest(c).active)
			} else {
				if lossy := lossyPrivateRequest(c); lossy != nil {
					assert.False(t, lossy.active)
				}
			}
		})
	}
}

func TestLossyPrivateFallbackMemoryScopeExpiryAndIdentity(t *testing.T) {
	db := setupChannelSelectAutoGroupsTest(t)
	common.MemoryCacheEnabled = false
	installConversationRecoveryTest(t)
	owners := responseOwnerTestStore(t)
	t.Setenv("CHANNEL_SCHEDULER_PRICE_PATH", t.TempDir()+"/absent.json")
	for _, id := range []int{1, 2} {
		createChannelSelectAutoGroupsChannel(t, db, id, "default", "test-model")
	}
	require.NoError(t, RefreshChannelScheduler())
	lossyPrivateBindings.Lock()
	lossyPrivateBindings.entries = make(map[string]lossyPrivateBinding)
	lossyPrivateBindings.Unlock()
	body := `{"model":"test-model","input":[{"type":"reasoning","encrypted_content":"old-private"},{"role":"user","content":"visible input"}],"stream":true}`
	seed := conversationRecoveryContextTest(t, body, 7)
	identity1, _ := responseStateCurrentChannelIdentity(1)
	identity2, _ := responseStateCurrentChannelIdentity(2)
	key := responseStateScopedKey(seed, "test-model", "default", responseStateMarker("encrypted", "old-private"))
	owners.remember([]string{key}, 1, time.Hour, identity1)
	lossyPrivateBindings.Lock()
	lossyPrivateBindings.entries[key] = lossyPrivateBinding{channelID: 2, identity: identity2, expires: time.Now().Add(time.Hour)}
	lossyPrivateBindings.Unlock()
	for _, tc := range []struct {
		name            string
		token           int
		expired, rotate bool
	}{
		{"same scope", 7, false, false}, {"other token", 8, false, false}, {"expired", 7, true, false}, {"winner key changed", 7, false, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if tc.expired {
				lossyPrivateBindings.Lock()
				entry := lossyPrivateBindings.entries[key]
				entry.expires = time.Now().Add(-time.Second)
				lossyPrivateBindings.entries[key] = entry
				lossyPrivateBindings.Unlock()
			}
			if tc.rotate {
				lossyPrivateBindings.Lock()
				lossyPrivateBindings.entries[key] = lossyPrivateBinding{channelID: 2, identity: identity2, expires: time.Now().Add(time.Hour)}
				lossyPrivateBindings.Unlock()
				require.NoError(t, db.Model(&model.Channel{}).Where("id = ?", 2).Update("key", "rotated-winner").Error)
				require.NoError(t, RefreshChannelScheduler())
			}
			c := conversationRecoveryContextTest(t, body, tc.token)
			prepareLossyPrivateState(c, "test-model", "default")
			defer ReleaseLossyPrivateState(c)
			require.NotNil(t, lossyPrivateRequest(c))
			assert.Equal(t, tc.token == 7 && !tc.expired && !tc.rotate, lossyPrivateRequest(c).continuation)
		})
	}
	tooMany := `{"model":"test-model","input":[` + strings.Repeat(`{"type":"reasoning","id":"item","encrypted_content":"cipher"},`, 257) + `{"role":"user","content":"visible"}]}`
	bounded := conversationRecoveryContextTest(t, tooMany, 7)
	before := lossyPrivateReserved.Load()
	prepareLossyPrivateState(bounded, "test-model", "default")
	require.NotNil(t, lossyPrivateRequest(bounded), "repeated historical markers must not prevent sacrificing history")
	assert.Greater(t, lossyPrivateReserved.Load(), before)
	ReleaseLossyPrivateState(bounded)
	assert.Equal(t, before, lossyPrivateReserved.Load())
}

func TestLossyPrivateFallbackRespectsSharedRecoveryBudgetAndObservedTools(t *testing.T) {
	for _, limit := range []int{1, 2, 3, 4, 5} {
		t.Run(fmt.Sprintf("limit%d", limit), func(t *testing.T) {
			db := setupChannelSelectAutoGroupsTest(t)
			common.MemoryCacheEnabled = false
			store := installConversationRecoveryTest(t)
			owners := responseOwnerTestStore(t)
			lossyPrivateBindings.Lock()
			lossyPrivateBindings.entries = make(map[string]lossyPrivateBinding)
			lossyPrivateBindings.Unlock()
			t.Setenv("CHANNEL_SCHEDULER_PRICE_PATH", t.TempDir()+"/absent.json")
			for _, id := range []int{1, 2} {
				createChannelSelectAutoGroupsChannel(t, db, id, "default", "test-model")
			}
			require.NoError(t, RefreshChannelScheduler())
			config := channelSchedulerEngine.Config()
			config.AffinityRetryLimit = limit
			config.ConsecutiveFailureThreshold = 20
			_, err := channelSchedulerEngine.SetConfig(config)
			require.NoError(t, err)
			first := conversationRecoveryContextTest(t, `{"model":"test-model","input":"visible seed","stream":true}`, 7)
			require.Nil(t, PrepareConversationRecovery(first, "test-model", "default"))
			first.Set("channel_id", 1)
			require.Nil(t, StartConversationRecoveryAttempt(first, 1))
			ObserveConversationRecoveryOutput(first, []byte(`{"type":"response.completed","response":{"id":"budget-private","status":"completed","output":[{"type":"reasoning","encrypted_content":"budget-cipher"},{"type":"message","role":"assistant","content":[{"type":"output_text","text":"answer"}]}]}}`))
			complete := &relaycommon.RelayInfo{IsStream: true, StreamStatus: relaycommon.NewStreamStatus()}
			complete.StreamStatus.MarkCompleted()
			complete.StreamStatus.SetEndReason(relaycommon.StreamEndReasonDone, nil)
			FinishConversationRecoveryAttempt(first, complete, nil)
			CompleteConversationRecovery(first, complete, nil)
			body := `{"model":"test-model","input":[{"type":"reasoning","encrypted_content":"budget-cipher"},{"role":"user","content":"continue"}],"stream":true}`
			c := conversationRecoveryContextTest(t, body, 7)
			identity, _ := responseStateCurrentChannelIdentity(1)
			for _, marker := range responseInputStateMarkers(c) {
				owners.remember([]string{responseStateScopedKey(c, "test-model", "default", marker)}, 1, time.Hour, identity)
			}
			require.Nil(t, PrepareConversationRecovery(c, "test-model", "default"))
			originalAttempt := conversationRecoveryRequestFor(c).attempt
			retry := &RetryParam{Ctx: c, TokenGroup: "default", ModelName: "test-model", RequestPath: "/v1/responses"}
			failedInfo := &relaycommon.RelayInfo{IsStream: true, StreamStatus: relaycommon.NewStreamStatus()}
			failedInfo.StreamStatus.MarkFailed("server_error", "upstream_error", 502)
			failedInfo.StreamStatus.SetEndReason(relaycommon.StreamEndReasonHandlerStop, nil)
			failure := types.NewOpenAIError(errors.New("temporary"), "server_error", 502)
			ownerAttempts := min(limit+1, 5)
			for index := 0; index < ownerAttempts; index++ {
				retry.SetRetry(index)
				chosen, _, err := selectScheduledRequestChannel(c, retry)
				require.Nil(t, err)
				require.Equal(t, 1, chosen.Id)
				c.Set("channel_id", 1)
				RequestPolicy(c).Attempts = index + 1
				require.Nil(t, StartConversationRecoveryAttempt(c, 1))
				BeginScheduledAttempt(c, 1, "test-model")
				FinishConversationRecoveryAttempt(c, failedInfo, failure)
				assert.Equal(t, "retry", DecideRelayRetry(c, failure, 6-index).Action)
				ReleaseScheduledRequest(c)
			}
			retry.SetRetry(ownerAttempts)
			chosen, _, selectErr := selectScheduledRequestChannel(c, retry)
			require.Nil(t, selectErr)
			defer ReleaseScheduledRequest(c)
			if limit == 5 {
				require.Equal(t, 1, chosen.Id)
				assert.False(t, lossyPrivateRequest(c).active)
			} else {
				require.Equal(t, 2, chosen.Id)
				require.True(t, lossyPrivateRequest(c).active)
			}
			require.Same(t, originalAttempt, conversationRecoveryRequestFor(c).attempt, "switching must retain the original accumulated attempt budget")
			c.Set("channel_id", chosen.Id)
			budgetErr := StartConversationRecoveryAttempt(c, chosen.Id)
			if limit >= 4 {
				require.NotNil(t, budgetErr, "a sixth attempt must fail before either owner or backup is called")
			} else if limit == 2 {
				require.Nil(t, budgetErr)
				ObserveConversationRecoveryOutput(c, []byte(`{"type":"response.output_item.added","item":{"type":"computer_call","call_id":"replacement-action","name":"send","arguments":"{}"}}`))
				FinishConversationRecoveryAttempt(c, failedInfo, failure)
				CompleteConversationRecovery(c, failedInfo, failure)
				again := conversationRecoveryContextTest(t, body, 7)
				retryErr := PrepareConversationRecovery(again, "test-model", "default")
				require.NotNil(t, retryErr)
				assert.Equal(t, "conversation_recovery_unsafe_to_repeat", retryErr.Message, "a tool action from the replacement must prevent downstream replay even with budget remaining")
			} else if limit == 3 {
				require.Nil(t, budgetErr)
				FinishConversationRecoveryAttempt(c, failedInfo, failure)
				CompleteConversationRecovery(c, failedInfo, failure)
				again := conversationRecoveryContextTest(t, body, 7)
				retryErr := PrepareConversationRecovery(again, "test-model", "default")
				require.NotNil(t, retryErr)
				assert.Equal(t, "conversation_recovery_budget_exhausted", retryErr.Message, "a failed fifth attempt on the backup must remain counted on a downstream retry")
			} else {
				require.Nil(t, budgetErr)
				checkpoints := store.Stats().Checkpoints
				ObserveConversationRecoveryOutput(c, []byte(`{"type":"response.completed","response":{"id":"lossy-budget-winner","status":"completed","output":[{"type":"reasoning","encrypted_content":"new-lossy-cipher"},{"type":"message","role":"assistant","content":[{"type":"output_text","text":"continued"}]}]}}`))
				FinishConversationRecoveryAttempt(c, complete, nil)
				CompleteConversationRecovery(c, complete, nil)
				assert.Equal(t, checkpoints, store.Stats().Checkpoints, "lossy output must not become a full-history checkpoint")
			}
			// Even a buffered tool call from the current attempt is a distinct safety
			// signal; historical complete pairs do not authorize repeating this action.
			tools := conversationRecoveryContextTest(t, body, 7)
			prepareLossyPrivateState(tools, "test-model", "default")
			require.True(t, LossyPrivateFallbackAvailable(tools))
			ObserveConversationRecoveryOutput(tools, []byte(`{"type":"response.output_item.added","item":{"type":"computer_call","call_id":"live","name":"send","arguments":"{}"}}`))
			assert.False(t, LossyPrivateFallbackAvailable(tools))
		})
	}
}

func TestMigrationRepairsObservedProviderHistoryRejections(t *testing.T) {
	installConversationRecoveryTest(t)
	lossyPrivateBindings.Lock()
	previousBindings := lossyPrivateBindings.entries
	lossyPrivateBindings.entries = make(map[string]lossyPrivateBinding)
	lossyPrivateBindings.Unlock()
	t.Cleanup(func() {
		lossyPrivateBindings.Lock()
		lossyPrivateBindings.entries = previousBindings
		lossyPrivateBindings.Unlock()
	})
	for _, tc := range []struct {
		name, code, message, param, event string
		want                              bool
	}{
		{"codex rate limits before encrypted rejection", "invalid_encrypted_content", "", "", `{"type":"codex.rate_limits","plan_type":"team","rate_limits":{"primary":{"used_percent":0}},"credits":null}`, true},
		{"codex headers before encrypted rejection", "invalid_encrypted_content", "", "", `{"type":"codex.response.metadata","headers":{"x-request-id":"test-id"}}`, true},
		{"provider item enum", "invalid_value", "Invalid value: 'vendor_context'. Supported values are: 'message', 'item_reference', and 'reasoning'.", "input[2].type", "", true},
		{"truncated provider item enum", "invalid_value", "Invalid value: 'vendor_action'. Supported values are: 'additional_tools', 'agent_message', 'apply_patch_call', 'apply_patch_call_output', 'code_interpreter_call', 'compaction', 'compaction_trigger', 'computer_call', 'computer_call_output', 'custom_tool_call', 'custom_tool_call_output', 'file_search_call', 'function_call', 'function_call_output', 'image_generation_call', 'item_reference', 'local_shell_call', 'local_shell_call_output', 'mcp_approval_request', 'mcp_approval_response', 'mcp_call', 'mcp_list_too", "", "", true},
		{"provider tool dependency", "unknown_error", "function_call_output requires item_reference ids matching each call_id on HTTP requests; continuation via previous_response_id is only supported on Responses WebSocket v2", "", "", true},
		{"enum for unrelated parameter", "invalid_value", "Invalid value: 'turbo'. Supported values are: 'low', 'high'.", "reasoning.effort", "", false},
		{"metadata cannot hide output", "invalid_encrypted_content", "", "", `{"type":"codex.response.metadata","headers":{},"output":[{"type":"computer_call"}]}`, false},
		{"metadata headers must be scalar", "invalid_encrypted_content", "", "", `{"type":"codex.response.metadata","headers":{"action":{"name":"send"}}}`, false},
		{"rate limits cannot hide action", "invalid_encrypted_content", "", "", `{"type":"codex.rate_limits","rate_limits":{},"action":{"name":"send"}}`, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c := conversationRecoveryContextTest(t, `{"model":"test-model","input":[{"type":"reasoning","encrypted_content":"old"},{"role":"user","content":"current"},{"type":"vendor_context","metadata":{"version":1}},{"type":"function_call","call_id":"c","name":"read","arguments":"{}"},{"type":"function_call_output","call_id":"c","output":"SAVED_RESULT"}]}`, 7)
			prepareLossyPrivateState(c, "test-model", "default")
			require.NotNil(t, lossyPrivateRequest(c))
			state := schedulerRequest(c)
			state.channelID, state.sameStateRetrySafe = 17, true
			RequestPolicy(c).Attempts = 1
			failure := types.WithOpenAIError(types.OpenAIError{Code: tc.code, Type: "invalid_request_error", Message: tc.message, Param: tc.param}, 400)
			if tc.event != "" {
				event := gjson.Parse(tc.event)
				if !ScheduledResponseEventReplaySafe(event) {
					DisallowScheduledStateRetry(c)
				}
				ObserveConversationRecoveryOutput(c, []byte(tc.event))
				stream := relaycommon.NewStreamStatus()
				stream.MarkFailed(tc.code, "invalid_request_error", 400)
				common.SetContextKey(c, constant.ContextKeyResponseStreamStatus, stream)
				failure = types.NewOpenAIError(errors.New("upstream rejected request before delivery"), SchedulerDeliveryFailureCode, 400, types.ErrOptionWithSkipRetry())
			}
			decision := DecideRelayRetry(c, failure, 5)
			assert.Equal(t, tc.want, decision.Action == "retry")
			assert.Equal(t, tc.want, lossyPrivateRequest(c).active)
			if tc.want {
				assert.True(t, state.excluded[17], "rejected producer cannot receive the fallback again")
				assert.Zero(t, state.repairChannel)
				assert.NotContains(t, string(lossyPrivateRequest(c).body), "encrypted_content")
				assert.Contains(t, string(lossyPrivateRequest(c).body), "SAVED_RESULT")
				if tc.name == "provider tool dependency" {
					assert.NotContains(t, string(lossyPrivateRequest(c).body), `"type":"function_call_output"`)
				}
				assert.NotEqual(t, "private_state_repaired", DecideRelayRetry(c, failure, 4).Reason, "one repair per account; failed repair may migrate")
			}
		})
	}
}

func TestMigrationTrustedOwnerCredentialChangeDiscardsOldState(t *testing.T) {
	db := setupChannelSelectAutoGroupsTest(t)
	common.MemoryCacheEnabled = false
	installConversationRecoveryTest(t)
	owners := responseOwnerTestStore(t)
	t.Setenv("CHANNEL_SCHEDULER_PRICE_PATH", t.TempDir()+"/absent.json")
	for _, id := range []int{1, 2} {
		createChannelSelectAutoGroupsChannel(t, db, id, "default", "test-model")
	}
	require.NoError(t, RefreshChannelScheduler())
	first := conversationRecoveryContextTest(t, `{"model":"test-model","input":"remember visible seed"}`, 7)
	require.Nil(t, PrepareConversationRecovery(first, "test-model", "default"))
	first.Set("channel_id", 1)
	require.Nil(t, StartConversationRecoveryAttempt(first, 1))
	ObserveConversationRecoveryOutput(first, []byte(`{"type":"response.completed","response":{"id":"trusted-old-owner","status":"completed","output":[{"type":"reasoning","encrypted_content":"trusted-old-cipher"},{"type":"message","role":"assistant","content":[{"type":"output_text","text":"saved visible answer"}]}]}}`))
	complete := &relaycommon.RelayInfo{IsStream: true, StreamStatus: relaycommon.NewStreamStatus()}
	complete.StreamStatus.MarkCompleted()
	complete.StreamStatus.SetEndReason(relaycommon.StreamEndReasonDone, nil)
	FinishConversationRecoveryAttempt(first, complete, nil)
	CompleteConversationRecovery(first, complete, nil)
	body := `{"model":"test-model","input":[{"type":"reasoning","encrypted_content":"trusted-old-cipher"},{"role":"user","content":"current user question"}]}`
	next := conversationRecoveryContextTest(t, body, 7)
	identity, _ := responseStateCurrentChannelIdentity(1)
	for _, marker := range responseInputStateMarkers(next) {
		owners.remember([]string{responseStateScopedKey(next, "test-model", "default", marker)}, 1, time.Hour, identity)
	}
	require.NoError(t, db.Model(&model.Channel{}).Where("id = ?", 1).Update("key", "new-owner-key").Error)
	require.NoError(t, RefreshChannelScheduler())
	require.Nil(t, PrepareConversationRecovery(next, "test-model", "default"))
	channel, _, err := SelectChannelForRequest(next, "test-model", &RetryParam{Ctx: next, TokenGroup: "default", ModelName: "test-model", RequestPath: "/v1/responses"})
	require.Nil(t, err)
	require.NotNil(t, channel)
	assert.Equal(t, 2, channel.Id)
	require.NotNil(t, lossyPrivateRequest(next))
	assert.True(t, lossyPrivateRequest(next).active)
	assert.NotContains(t, string(lossyPrivateRequest(next).body), "trusted-old-cipher")
	assert.Contains(t, string(lossyPrivateRequest(next).body), "current user question")
}

func TestMigrationDeliveredClientToolBlocksDownstreamReplay(t *testing.T) {
	db := setupChannelSelectAutoGroupsTest(t)
	common.MemoryCacheEnabled = false
	installConversationRecoveryTest(t)
	t.Setenv("CHANNEL_SCHEDULER_PRICE_PATH", t.TempDir()+"/absent.json")
	for _, id := range []int{1, 2} {
		createChannelSelectAutoGroupsChannel(t, db, id, "default", "test-model")
	}
	require.NoError(t, RefreshChannelScheduler())
	body := `{"model":"test-model","input":[{"type":"reasoning","encrypted_content":"old"},{"role":"user","content":"current"}],"stream":true}`
	c := conversationRecoveryContextTest(t, body, 7)
	require.Nil(t, PrepareConversationRecovery(c, "test-model", "default"))
	require.True(t, activateLossyPrivateFallback(c, 1))
	channel, _, selectionErr := selectScheduledRequestChannel(c, &RetryParam{Ctx: c, TokenGroup: "default", ModelName: "test-model", RequestPath: "/v1/responses"})
	require.Nil(t, selectionErr)
	require.NotNil(t, channel)
	c.Set("channel_id", channel.Id)
	require.Nil(t, StartConversationRecoveryAttempt(c, channel.Id))
	ObserveConversationRecoveryOutput(c, []byte(`{"type":"response.output_item.added","item":{"type":"function_call","call_id":"write-once","name":"send","arguments":"{}"}}`))
	require.True(t, lossyPrivateRequest(c).clientToolObserved)
	c.Set("conversation_recovery_output_delivered", true) // WebSocket writes bypass the HTTP writer.
	info := &relaycommon.RelayInfo{IsStream: true, StreamStatus: relaycommon.NewStreamStatus()}
	info.StreamStatus.MarkFailed("server_error", "upstream_error", 502)
	info.StreamStatus.SetEndReason(relaycommon.StreamEndReasonHandlerStop, nil)
	failure := types.NewOpenAIError(errors.New("failed after tool delivery"), "server_error", 502)
	FinishConversationRecoveryAttempt(c, info, failure)
	CompleteConversationRecovery(c, info, failure)
	again := conversationRecoveryContextTest(t, body, 7)
	require.NotNil(t, PrepareConversationRecovery(again, "test-model", "default"))
}

func TestMigrationOriginalOwnerFailedBeforeDelivery(t *testing.T) {
	installConversationRecoveryTest(t)
	for _, tc := range []struct {
		name, code, kind string
		wantRetry        bool
	}{
		{"missing structured upstream cause", "", "", true},
		{"unknown provider failure", "vendor_processing_error", "upstream_error", true},
		{"explicit schema rejection", "request_schema_invalid", "invalid_request_error", false},
		{"policy rejection", "content_policy_violation", "invalid_request_error", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c := conversationRecoveryContextTest(t, `{"model":"test-model","input":[{"type":"reasoning","encrypted_content":"old"},{"role":"user","content":"current"}]}`, 7)
			prepareLossyPrivateState(c, "test-model", "default")
			require.NotNil(t, lossyPrivateRequest(c))
			state := schedulerRequest(c)
			state.channelID, state.affinityChannelID, state.sameStateRetrySafe = 17, 17, true
			stream := relaycommon.NewStreamStatus()
			stream.MarkFailed(tc.code, tc.kind, 0)
			common.SetContextKey(c, constant.ContextKeyResponseStreamStatus, stream)
			failure := types.NewOpenAIError(errors.New("failed before delivery"), SchedulerDeliveryFailureCode, http.StatusBadGateway)
			decision := DecideRelayRetry(c, failure, 2)
			assert.Equal(t, tc.wantRetry, decision.Action == "retry")
			assert.Equal(t, tc.wantRetry, lossyPrivateRequest(c).active)
			if tc.wantRetry {
				assert.True(t, state.excluded[17])
				assert.NotContains(t, string(lossyPrivateRequest(c).body), "encrypted_content")
			}
		})
	}
}

func TestCacheFirstRetryPreservesOwnerAndResetsReplacementBudget(t *testing.T) {
	for _, tc := range []struct {
		name                  string
		channel, count, total int
		elapsed, stage, last  time.Duration
		code, message, want   string
		unhealthy, repaired   bool
	}{
		{"first transient keeps full context", 1, 1, 1, time.Second, time.Second, time.Second, "server_error", "temporary", "cache_owner_retry", false, false},
		{"owner allowance exhausted", 1, 5, 5, 5 * time.Second, 5 * time.Second, time.Second, "server_error", "temporary", "cache_owner_exhausted_migrate", false, false},
		{"backup starts its own allowance", 2, 1, 6, 7 * time.Second, time.Second, time.Second, "server_error", "temporary", "cache_owner_retry", false, false},
		{"one slow failure retries intact", 1, 1, 1, 33 * time.Second, 33 * time.Second, 33 * time.Second, "server_error", "temporary", "cache_owner_retry", false, false},
		{"two slow failures switch", 1, 2, 2, 66 * time.Second, 66 * time.Second, 33 * time.Second, "server_error", "temporary", "cache_owner_exhausted_migrate", false, false},
		{"unhealthy original switches", 1, 1, 1, time.Second, time.Second, time.Second, "server_error", "temporary", "cache_owner_exhausted_migrate", true, false},
		{"format repair stays on owner", 1, 1, 1, time.Second, time.Second, time.Second, "unsupported_input_type", "unknown input item type", "private_state_repaired", false, false},
		{"format repair cannot exceed owner allowance", 1, 5, 5, 5 * time.Second, 5 * time.Second, time.Second, "unsupported_input_type", "unknown input item type", "private_state_repaired", false, false},
		{"format repair failed switches", 1, 2, 2, 2 * time.Second, 2 * time.Second, time.Second, "unsupported_input_type", "unknown input item type", "context_repair_failed_migrate", false, true},
		{"invalid cipher switches directly", 1, 1, 1, time.Second, time.Second, time.Second, "invalid_encrypted_content", "bad cipher", "private_state_repaired", false, false},
		{"request cap is never reset", 2, 1, 15, 20 * time.Second, time.Second, time.Second, "server_error", "temporary", "attempt_budget_exhausted", false, false},
		{"reserve final complete window", 2, 2, 7, 270 * time.Second, 80 * time.Second, 40 * time.Second, "server_error", "temporary", "migration_time_budget_exhausted", false, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			db := setupChannelSelectAutoGroupsTest(t)
			common.MemoryCacheEnabled = false
			installConversationRecoveryTest(t)
			for _, id := range []int{1, 2, 3} {
				createChannelSelectAutoGroupsChannel(t, db, id, "default", "test-model")
			}
			require.NoError(t, RefreshChannelScheduler())
			c := conversationRecoveryContextTest(t, `{"model":"test-model","input":[{"type":"reasoning","encrypted_content":"KEEP_PRIVATE"},{"role":"user","content":"current"},{"type":"vendor_context","metadata":{}}]}`, 7)
			prepareLossyPrivateState(c, "test-model", "default")
			state := schedulerRequest(c)
			state.channelID, state.modelName, state.sameStateRetrySafe = tc.channel, "test-model", true
			state.cacheLimit = 4
			state.cacheAttempts = map[int]int{tc.channel: tc.count}
			state.cacheStarted = time.Now().Add(-tc.elapsed)
			state.cacheStageStarted = time.Now().Add(-tc.stage)
			state.startedAt = time.Now().Add(-tc.last)
			RequestPolicy(c).SelectedGroup = "default"
			RequestPolicy(c).Attempts = tc.total
			lossyPrivateRequest(c).repaired = tc.repaired
			if tc.channel == 2 {
				state.migrationSwitches = 1
				state.excluded[1] = true
			}
			if tc.unhealthy {
				_, err := channelSchedulerEngine.SetPolicy(tc.channel, channelscheduler.Policy{Mode: "paused"}, "test")
				require.NoError(t, err)
			}
			failure := types.NewOpenAIError(errors.New(tc.message), types.ErrorCode(tc.code), 502)
			decision := DecideRelayRetry(c, failure, 15-tc.total)
			assert.Equal(t, tc.want, decision.Reason)
			if tc.want == "cache_owner_retry" {
				assert.Equal(t, tc.channel, state.cacheRetryChannel)
				assert.False(t, lossyPrivateRequest(c).active, "intact body is retained")
			}
			if tc.name == "format repair stays on owner" {
				assert.Equal(t, 1, state.repairChannel)
				assert.False(t, state.excluded[1])
			}
			if tc.name == "format repair cannot exceed owner allowance" {
				assert.Zero(t, state.repairChannel)
				assert.True(t, state.excluded[1])
			}
			if tc.name == "invalid cipher switches directly" {
				assert.Zero(t, state.repairChannel)
				assert.True(t, state.excluded[1])
			}
			if tc.channel == 2 {
				assert.True(t, state.excluded[1], "resetting replacement budget cannot revive original")
			}
			if tc.last >= 30*time.Second {
				assert.True(t, state.cacheExtended)
			}
		})
	}
}

func TestCacheRetryWaitsForCompletedTurnCleanupAndHonorsCancel(t *testing.T) {
	store := installConversationRecoveryTest(t)
	body := `{"model":"test-model","input":"same visible question"}`
	first := conversationRecoveryContextTest(t, body, 7)
	require.Nil(t, PrepareConversationRecovery(first, "test-model", "default"))
	a := conversationRecoveryRequestFor(first).attempt
	done := make(chan struct{})
	timer := time.AfterFunc(50*time.Millisecond, func() { store.Cancel(a); close(done) })
	defer timer.Stop()
	next := conversationRecoveryContextTest(t, body, 7)
	require.Nil(t, PrepareConversationRecovery(next, "test-model", "default"))
	<-done
	require.NotNil(t, conversationRecoveryRequestFor(next))
	cancelled := conversationRecoveryContextTest(t, body, 7)
	ctx, cancel := context.WithCancel(cancelled.Request.Context())
	cancel()
	cancelled.Request = cancelled.Request.WithContext(ctx)
	err := PrepareConversationRecovery(cancelled, "test-model", "default")
	require.NotNil(t, err)
	assert.Equal(t, "request_context_done", err.Message)
}
