package service

import (
	"io"
	"net/http"
	"time"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/constant"
	relaycommon "github.com/QuantumNous/new-api/relay/common"
	"github.com/QuantumNous/new-api/relaykit/dto"
	"github.com/QuantumNous/new-api/relaykit/types"
	"github.com/QuantumNous/new-api/setting/operation_setting"
	"github.com/gin-gonic/gin"
)

// Storage exhaustion is a deterministic account fault. Never turn a broad
// invalid_request or a buffered SSE code into a transient same-channel retry.
func storageRetryGuard(c *gin.Context, failure *types.NewAPIError) PolicyDecision {
	stop := PolicyDecision{Action: "stop", Reason: "non_retryable_error", Source: "upstream"}
	if !ScheduledRoutingEnabled(c) || c.Request == nil || c.Writer == nil || c.Writer.Written() || c.Request.Context().Err() != nil ||
		failure.StatusCode != http.StatusBadRequest || types.IsSkipRetryError(failure) || IsConversationRecoveryRetry(c) ||
		operation_setting.IsAlwaysSkipRetryCode(failure.GetErrorCode()) || operation_setting.IsAlwaysSkipRetryStatusCode(failure.StatusCode) {
		return stop
	}
	if stream, _ := common.GetContextKeyType[*relaycommon.StreamStatus](c, constant.ContextKeyResponseStreamStatus); stream != nil {
		return stop
	}
	state := schedulerRequest(c)
	if !state.supported || state.channelID <= 0 || state.retryUnsafeObserved || state.bufferWindowStarted || state.bufferStateRetry ||
		c.GetBool("conversation_recovery_output_delivered") || state.replayReason == "hosted_tool_request" || ScheduledRequestHasHostedTool(c) {
		return PolicyDecision{Action: "stop", Reason: "unreplayable_upstream_action", Source: "scheduler"}
	}
	if _, pinned, _ := GetChannelConstraints(c).ResolvedPin(); pinned || GetChannelConstraints(c).SuppressesRetry() {
		return PolicyDecision{Action: "stop", Reason: "pinned_channel", Source: "channel_constraint"}
	}
	policy := RequestPolicy(c)
	meta, _ := getChannelAffinityMeta(c)
	ownerOnly := policy.SessionModeSource == "cache_preservation" || policy.SessionModeSource == "responses_state"
	if meta.ExplicitStrict || !ownerOnly && (policy.SessionMode == "strict" || ShouldSkipRetryAfterChannelAffinityFailure(c)) {
		return PolicyDecision{Action: "stop", Reason: "strict_session", Source: policy.SessionModeSource}
	}
	if request := conversationRecoveryRequestFor(c); request != nil && (request.observed || request.attempt.Migration) {
		return PolicyDecision{Action: "stop", Reason: "stateful_request", Source: "scheduler"}
	}
	if state.replayable && c.Request.Header.Get("X-Codex-Turn-State") != "" {
		return PolicyDecision{Action: "stop", Reason: "stateful_request", Source: "scheduler"}
	}
	if lossy := lossyPrivateRequest(c); lossy != nil {
		if lossy.unsafeObserved || lossy.clientToolObserved || !state.sameStateRetrySafe || lossy.active {
			return PolicyDecision{Action: "stop", Reason: "migration_action_not_replayable", Source: "scheduler"}
		}
		if state.migrationSwitches >= cacheRetryMaxSwitches {
			return PolicyDecision{Action: "stop", Reason: "migration_switch_budget_exhausted", Source: "scheduler"}
		}
		if cacheRetryBudget(c)-cacheRetryElapsed(c) < time.Duration(max(1, ChannelSchedulerFirstEventTimeoutSeconds()))*time.Second {
			return PolicyDecision{Action: "stop", Reason: "migration_time_budget_exhausted", Source: "scheduler"}
		}
	}
	return PolicyDecision{}
}

func decideStorageRetry(c *gin.Context, failure *types.NewAPIError, remaining int) PolicyDecision {
	if stop := storageRetryGuard(c, failure); stop.Action == "stop" {
		return stop
	}
	state := schedulerRequest(c)
	if remaining <= 0 || state.affinityFallbackAttempts >= ChannelSchedulerMaxAttempts() {
		return PolicyDecision{Action: "stop", Reason: "attempt_budget_exhausted", Source: "scheduler"}
	}
	// Private input requires an independently verified full checkpoint.
	// An explicit operator strict rule always wins in storageRetryGuard.
	if !state.replayable || state.ownershipReason != "" || state.replayReason == "opaque_context_request" {
		if !restoreStorageCheckpoint(c) {
			return PolicyDecision{Action: "stop", Reason: "stateful_request", Source: "scheduler"}
		}
		state.replayable, state.ownershipReason, state.replayReason = true, "", "trusted_history_reconstructed"
	}
	policy := RequestPolicy(c)
	if policy.SessionModeSource == "cache_preservation" || policy.SessionModeSource == "responses_state" {
		policy.SessionMode, policy.SessionModeSource = "prefer", "storage_recovery"
		c.Set(ginKeyChannelAffinitySkipRetry, false)
	}
	if state.excluded == nil {
		state.excluded = make(map[int]bool)
	}
	state.excluded[state.channelID] = true
	state.affinityFallback = state.affinityChannelID > 0
	state.storageFailover = true
	state.transientRetryChannel, state.transientRetryGroup = 0, ""
	state.cacheRetryChannel, state.repairChannel = 0, 0
	return PolicyDecision{Action: "retry", Reason: "storage_quota_failover", Source: "scheduler"}
}

func restoreStorageCheckpoint(c *gin.Context) bool {
	request := conversationRecoveryRequestFor(c)
	state := schedulerRequest(c)
	if request == nil || request.finished || !request.lastRetryable || request.observed || request.lastChannel != state.channelID ||
		c.Request.URL.Path != "/v1/responses" || !state.sameStateRetrySafe || ResponseStateOwnershipConflict(c) || c.GetBool(responseStateIdentityChangedKey) {
		return false
	}
	rebuilt, err := request.store.ReconstructAfterFailure(request.attempt, state.channelID)
	if err != nil || !rebuilt || !schedulerBodyReplayable(request.attempt.Body, c.Request.URL.Path) {
		return false
	}
	var parsed dto.OpenAIResponsesRequest
	if common.Unmarshal(request.attempt.Body, &parsed) != nil {
		return false
	}
	original, err := common.GetBodyStorage(c)
	if err != nil {
		return false
	}
	replacement, err := common.CreateBodyStorage(request.attempt.Body)
	if err != nil {
		return false
	}
	_ = original.Close()
	c.Set(common.KeyBodyStorage, replacement)
	c.Set(common.KeyRequestBody, request.attempt.Body)
	delete(c.Keys, "large_request_inspection")
	c.Request.Body, c.Request.GetBody, c.Request.ContentLength = io.NopCloser(replacement), replacement.NewReader, replacement.Size()
	c.Request.Header.Del("Content-Length")
	c.Request.Header.Del("X-Codex-Turn-State")
	request.storageRebuilt = &parsed
	RequestPolicy(c).AddEvent(PolicyEvent{ChannelID: state.channelID, Decision: PolicyDecision{Action: "recover", Reason: "conversation_checkpoint_reconstructed", Source: "trusted_history"}})
	return true
}
