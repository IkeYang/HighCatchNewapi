package service

import (
	"context"
	"errors"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/constant"
	"github.com/QuantumNous/new-api/logger"
	"github.com/QuantumNous/new-api/model"
	perfmetrics "github.com/QuantumNous/new-api/pkg/perf_metrics"
	relaycommon "github.com/QuantumNous/new-api/relay/common"
	"github.com/QuantumNous/new-api/relaykit/types"
	"github.com/QuantumNous/new-api/setting/operation_setting"

	"github.com/bytedance/gopkg/util/gopool"
	"github.com/gin-gonic/gin"
)

// DecideRelayRetry is the single retry decision for relay attempts. The reason
// is recorded in the request policy decision events of the log details.
func DecideRelayRetry(c *gin.Context, err *types.NewAPIError, retryTimes int) PolicyDecision {
	if err == nil {
		return PolicyDecision{Action: "stop", Reason: "request_completed", Source: "system"}
	}
	if c != nil && c.Writer != nil && c.Writer.Written() {
		return PolicyDecision{Action: "stop", Reason: "response_already_committed", Source: "system"}
	}
	if c != nil && c.Request != nil && c.Request.Context().Err() != nil {
		return PolicyDecision{Action: "stop", Reason: "request_context_done", Source: "system"}
	}
	if FixedGateway() && types.IsSkipRetryError(err) && migrationFailureClass(err) == "" {
		return PolicyDecision{Action: "stop", Reason: "non_retryable_error", Source: "system"}
	}
	if perfmetrics.IsStorageQuotaFailure(err) && lossyPrivateRequest(c) == nil {
		return decideStorageRetry(c, err, retryTimes)
	}
	if lossyPrivateRequest(c) != nil {
		return decideCacheRetry(c, err, retryTimes)
	}
	if IsConversationRecoveryRetry(c) {
		return PolicyDecision{Action: "stop", Reason: "downstream_recovery_single_attempt", Source: "scheduler"}
	}
	if types.IsSkipRetryError(err) {
		return PolicyDecision{Action: "stop", Reason: "non_retryable_error", Source: "system"}
	}
	// Delivery buffering wraps stream failures in a generic 502. Classify the
	// recorded protocol cause so credentials and rejected input never acquire
	// the transient retry budget just because their event was buffered.
	err = relayRetryFailureCause(c, err)
	if ScheduledRoutingEnabled(c) && retryFailureIsRequestRejection(err) && !(IsStandaloneSearch(c) && (err.StatusCode == http.StatusNotFound || err.StatusCode == http.StatusMethodNotAllowed)) {
		return PolicyDecision{Action: "stop", Reason: "non_retryable_error", Source: "upstream"}
	}
	if ScheduledRoutingEnabled(c) && schedulerRequest(c).retryUnsafeObserved {
		return PolicyDecision{Action: "stop", Reason: "unreplayable_upstream_action", Source: "upstream"}
	}
	if ScheduledRoutingEnabled(c) && !schedulerRequest(c).bufferStateRetry && !schedulerRequest(c).sameStateRetrySafe && !ScheduledRequestReplayable(c) {
		return PolicyDecision{Action: "stop", Reason: "stateful_request", Source: "scheduler"}
	}
	if !schedulerRequest(c).sameStateRetrySafe && !schedulerRequest(c).bufferStateRetry && (schedulerRequest(c).replayReason == "hosted_tool_request" || ScheduledRequestHasHostedTool(c)) {
		return PolicyDecision{Action: "stop", Reason: "stateful_request", Source: "scheduler"}
	}
	if limit := ChannelAffinityRetryLimit(c); limit > 0 {
		state := schedulerRequest(c)
		if GetChannelConstraints(c).SuppressesRetry() {
			return PolicyDecision{Action: "stop", Reason: "pinned_channel", Source: "channel_constraint"}
		}
		if retryTimes <= 0 || state.affinityFallbackAttempts >= ChannelSchedulerMaxAttempts() {
			return PolicyDecision{Action: "stop", Reason: "attempt_budget_exhausted", Source: "channel_affinity"}
		}
		transient := shouldRetryAffinityFailure(err)
		if retryTimes > 0 && (transient || providerLocalRetryFailure(err)) && (migrationOwnerUnavailable(c) || providerLocalRetryFailure(err)) && LossyPrivateFallbackAvailable(c) {
			if activateLossyPrivateFallback(c, state.affinityChannelID) {
				return PolicyDecision{Action: "retry", Reason: "unavailable_binding_migrated", Source: "scheduler"}
			}
		}
		if !state.affinityFallbackUsed && max(1, RequestPolicy(c).Attempts) <= limit && transient &&
			(!ShouldSkipRetryAfterChannelAffinityFailure(c) || RequestPolicy(c).SessionModeSource == "responses_state") &&
			(!ScheduledRoutingEnabled(c) || ScheduledRequestReplayable(c) || state.sameStateRetrySafe) &&
			(!ScheduledRoutingEnabled(c) || (state.replayReason != "opaque_context_request" && state.replayReason != "hosted_tool_request") || RequestPolicy(c).SessionModeSource == "responses_state") &&
			(c.Request == nil || c.Request.URL == nil || c.Request.URL.Path != "/v1/responses" || state.sameStateRetrySafe) {
			return PolicyDecision{Action: "retry", Reason: "affinity_channel_failure", Source: "channel_affinity"}
		}
		if max(1, RequestPolicy(c).Attempts) > limit && transient && LossyPrivateFallbackAvailable(c) {
			return PolicyDecision{Action: "retry", Reason: "lossy_private_state_fallback", Source: "channel_affinity"}
		}
		if affinityFallbackAllowed(c) && (transient || providerLocalRetryFailure(err)) &&
			!operation_setting.IsAlwaysSkipRetryCode(err.GetErrorCode()) {
			state.affinityFallback = true
			return PolicyDecision{Action: "retry", Reason: "affinity_portable_fallback", Source: "channel_affinity"}
		}
		if max(1, RequestPolicy(c).Attempts) > limit && transient {
			return PolicyDecision{Action: "stop", Reason: "attempt_budget_exhausted", Source: "channel_affinity"}
		}
		return PolicyDecision{Action: "stop", Reason: "non_retryable_error", Source: "channel_affinity"}
	}
	if ScheduledRoutingEnabled(c) {
		if schedulerRequest(c).bufferStateRetry && retryTimes > 0 && !types.IsSkipRetryError(err) {
			return PolicyDecision{Action: "retry", Reason: "buffered_same_identity_retry", Source: "scheduler"}
		}
		if !ScheduledRequestReplayable(c) {
			return PolicyDecision{Action: "stop", Reason: "stateful_request", Source: "scheduler"}
		}
		if retryTimes <= 0 {
			return PolicyDecision{Action: "stop", Reason: "attempt_budget_exhausted", Source: "scheduler"}
		}
	}
	if RequestPolicy(c).SessionMode == "strict" || ShouldSkipRetryAfterChannelAffinityFailure(c) {
		source := RequestPolicy(c).SessionModeSource
		if source == "" {
			source = "session_rule"
		}
		return PolicyDecision{Action: "stop", Reason: "strict_session", Source: source}
	}
	if GetChannelConstraints(c).SuppressesRetry() {
		return PolicyDecision{Action: "stop", Reason: "pinned_channel", Source: "channel_constraint"}
	}
	if types.IsChannelError(err) {
		return PolicyDecision{Action: "retry", Reason: "channel_error", Source: "system"}
	}
	if types.IsSkipRetryError(err) {
		return PolicyDecision{Action: "stop", Reason: "non_retryable_error", Source: "system"}
	}
	if ScheduledRoutingEnabled(c) && err.GetErrorCode() == SchedulerDeliveryFailureCode {
		return PolicyDecision{Action: "retry", Reason: "retry_before_delivery", Source: "scheduler"}
	}
	if ScheduledRoutingEnabled(c) && err.GetErrorCode() == SchedulerFirstEventTimeoutCode {
		return PolicyDecision{Action: "retry", Reason: "first_upstream_event_timeout", Source: "scheduler"}
	}
	if ScheduledRoutingEnabled(c) {
		if IsStandaloneSearch(c) && (err.StatusCode == http.StatusForbidden || err.StatusCode == http.StatusNotFound || err.StatusCode == http.StatusMethodNotAllowed) {
			return PolicyDecision{Action: "retry", Reason: "search_endpoint_unavailable", Source: "scheduler"}
		}
		if providerLocalRetryFailure(err) {
			return PolicyDecision{Action: "retry", Reason: "upstream_provider_failure", Source: "scheduler"}
		}
		if scheduledTransientFailure(err) {
			return PolicyDecision{Action: "retry", Reason: "transient_upstream_failure", Source: "scheduler"}
		}
		if err.GetErrorType() != types.ErrorTypeNewAPIError {
			switch err.GetErrorCode() {
			case "invalid_api_key", "authentication_error", "insufficient_quota",
				"basispoints_protocol_error", "basispoints_delivery_timeout":
				return PolicyDecision{Action: "retry", Reason: "upstream_provider_failure", Source: "scheduler"}
			}
		}
	}
	if retryTimes <= 0 {
		return PolicyDecision{Action: "stop", Reason: "attempt_budget_exhausted", Source: "global"}
	}
	code := err.StatusCode
	if code >= 200 && code < 300 {
		return PolicyDecision{Action: "stop", Reason: "system_retry_exclusion", Source: "system"}
	}
	if code < 100 || code > 599 {
		return PolicyDecision{Action: "retry", Reason: "unrecognized_status", Source: "system"}
	}
	if operation_setting.IsAlwaysSkipRetryCode(err.GetErrorCode()) || operation_setting.IsAlwaysSkipRetryStatusCode(code) {
		return PolicyDecision{Action: "stop", Reason: "system_retry_exclusion", Source: "system"}
	}
	if operation_setting.ShouldRetryByStatusCode(code) {
		return PolicyDecision{Action: "retry", Reason: "retry_status_matched", Source: "global"}
	}
	return PolicyDecision{Action: "stop", Reason: "status_not_retryable", Source: "global"}
}

func beforeDeliveryMigrationFailure(c *gin.Context, err *types.NewAPIError) bool {
	if c == nil || c.Writer.Written() || err == nil || err.GetErrorCode() != SchedulerDeliveryFailureCode || err.StatusCode < 500 || types.IsSkipRetryError(err) {
		return false
	}
	stream, _ := common.GetContextKeyType[*relaycommon.StreamStatus](c, constant.ContextKeyResponseStreamStatus)
	if stream != nil {
		outcome := stream.OutcomeSnapshot()
		if outcome.Response == relaycommon.ResponseOutcomeCancelled || outcome.Response == relaycommon.ResponseOutcomeIncomplete || outcome.DownstreamWriteFailed {
			return false
		}
	}
	return !retryFailureIsRequestRejection(relayRetryFailureCause(c, err))
}

func shouldRetryAffinityFailure(err *types.NewAPIError) bool {
	if err == nil || types.IsSkipRetryError(err) {
		return false
	}
	if types.IsChannelError(err) {
		return true
	}
	// Affinity retries must be limited to transient upstream failures. The
	// global retry status list intentionally contains legacy 4xx values, but a
	// model/credential/permission error cannot be repaired by hitting the same
	// account repeatedly and would otherwise consume the whole affinity budget.
	return scheduledTransientFailure(err)
}

// relayRetryFailureCause preserves structured upstream failure evidence without
// copying potentially sensitive upstream message text into request state.
func relayRetryFailureCause(c *gin.Context, err *types.NewAPIError) *types.NewAPIError {
	if c == nil || (err.GetErrorCode() != SchedulerDeliveryFailureCode && err.GetErrorCode() != SchedulerFirstEventTimeoutCode) {
		return err
	}
	stream, _ := common.GetContextKeyType[*relaycommon.StreamStatus](c, constant.ContextKeyResponseStreamStatus)
	if stream == nil {
		return err
	}
	outcome := stream.OutcomeSnapshot()
	if outcome.ProtocolFailure {
		status := outcome.ErrorStatus
		if status == 0 {
			status = http.StatusOK
			if FixedGateway() && err.StatusCode >= 500 {
				status = err.StatusCode
			}
		}
		return types.WithOpenAIError(types.OpenAIError{Code: outcome.ErrorCode, Type: outcome.ErrorType}, status)
	}
	return err
}

func retryFailureIsRequestRejection(err *types.NewAPIError) bool {
	if perfmetrics.IsStorageQuotaFailure(err) {
		return false
	}
	switch err.GetErrorCode() {
	case "invalid_request", "invalid_request_error", "missing_required_parameter", "unsupported_parameter",
		"context_length_exceeded", "content_policy_violation", "content_filter", "safety_violation",
		"encrypted_context_invalid", "invalid_encrypted_content", "tool_validation_error", "request_schema_invalid",
		types.ErrorCodeInsufficientUserQuota, types.ErrorCodePreConsumeTokenQuotaFailed:
		return true
	}
	switch err.ToOpenAIError().Type {
	case "content_policy_violation", "content_filter", "safety_violation":
		return true
	case "invalid_request_error":
		return !providerLocalRetryFailure(err)
	}
	return false
}

// Provider-local capability and account failures can be repaired by using an
// eligible different provider. Arbitrary 4xx/global retry ranges cannot grant
// this permission; request validation and content policy always take priority.
func providerLocalRetryFailure(err *types.NewAPIError) bool {
	if perfmetrics.IsStorageQuotaFailure(err) {
		return true
	}
	if err.GetErrorType() == types.ErrorTypeNewAPIError {
		return false
	}
	switch err.GetErrorCode() {
	case "invalid_api_key", "authentication_error", "permission_error", "insufficient_quota", "quota_exceeded",
		"model_not_found", "model_not_supported", "unsupported_model", "model_not_available", "model_access_denied":
		return true
	}
	switch err.ToOpenAIError().Type {
	case "authentication_error", "permission_error":
		return true
	}
	if err.StatusCode == http.StatusUnauthorized {
		return true
	}
	message := strings.ToLower(err.Error())
	return err.StatusCode == http.StatusNotFound && strings.Contains(message, "model") &&
		(strings.Contains(message, "not supported") || strings.Contains(message, "unsupported") || strings.Contains(message, "not found"))
}

func ShouldRetryRelayError(c *gin.Context, openaiErr *types.NewAPIError, retryTimes int) bool {
	return DecideRelayRetry(c, openaiErr, retryTimes).Action == "retry"
}

// This deliberately narrower class permits one same-channel revisit only for
// transient failures. Credential, policy, validation and bridge schema errors
// may have other recovery paths but must not repeatedly hit the same lane.
func scheduledTransientFailure(err *types.NewAPIError) bool {
	if err == nil || types.IsSkipRetryError(err) || operation_setting.IsAlwaysSkipRetryCode(err.GetErrorCode()) {
		return false
	}
	if errors.Is(err, context.Canceled) {
		return false
	}
	// A few providers encode a specific transient failure as HTTP 400. Only
	// narrowly identified availability failures may override that status;
	// generic server_error and request-rejection evidence remain authoritative.
	if err.StatusCode == http.StatusBadRequest {
		return upstreamTemporaryBadRequest(err)
	}
	// Other HTTP authentication/permission/validation statuses remain
	// non-transient even when their body is mislabeled server_error.
	if err.StatusCode >= 400 && err.StatusCode < 500 && err.StatusCode != http.StatusRequestTimeout && err.StatusCode != http.StatusTooManyRequests {
		return false
	}
	if err.GetErrorCode() == SchedulerFirstEventTimeoutCode {
		return true
	}
	upstream := err.ToOpenAIError()
	switch upstream.Type {
	case "invalid_request_error", "authentication_error", "permission_error", "content_policy_violation":
		return false
	}
	switch err.GetErrorCode() {
	case "invalid_api_key", "authentication_error", "insufficient_quota", "invalid_request",
		"invalid_request_error", "missing_required_parameter", "unsupported_parameter",
		"context_length_exceeded", "content_policy_violation", "encrypted_context_invalid",
		"basispoints_protocol_error", "basispoints_delivery_timeout", "tool_validation_error",
		"request_schema_invalid", "invalid_upstream_event":
		return false
	}
	message := strings.ToLower(err.Error())
	for _, term := range []string{"authentication", "invalid api key", "invalid_api_key", "invalid token", "unauthorized", "forbidden"} {
		if strings.Contains(message, term) {
			return false
		}
	}
	if err.GetErrorType() == types.ErrorTypeNewAPIError {
		return err.GetErrorCode() == types.ErrorCodeDoRequestFailed
	}
	switch err.GetErrorCode() {
	case "server_error", "overloaded", "rate_limit_exceeded", "stream_timeout", "stream_read_error", "upstream_stream_read_error", "upstream_http2_stream_error":
		return true
	}
	switch err.StatusCode {
	case http.StatusRequestTimeout, http.StatusTooManyRequests, http.StatusInternalServerError,
		http.StatusBadGateway, http.StatusServiceUnavailable, http.StatusGatewayTimeout, 524:
		return true
	}
	return false
}

func upstreamTemporaryBadRequest(err *types.NewAPIError) bool {
	if err == nil || err.StatusCode != http.StatusBadRequest || err.GetErrorType() == types.ErrorTypeNewAPIError || types.IsSkipRetryError(err) {
		return false
	}
	upstream := err.ToOpenAIError()
	if upstream.Param != "" {
		return false
	}
	switch upstream.Type {
	case "", "upstream_error", "server_error", "overloaded_error", "rate_limit_error":
	default:
		return false
	}
	message := strings.ToLower(strings.TrimSpace(upstream.Message))
	for _, rejected := range []string{"invalid", "parameter", "context", "content policy", "content_policy", "content filter", "content_filter", "safety", "encrypted", "schema", "tool", "permission", "authentication", "unauthorized", "forbidden", "quota"} {
		if strings.Contains(message, rejected) {
			return false
		}
	}
	switch err.GetErrorCode() {
	case "overloaded", "overloaded_error", "service_unavailable", "temporarily_unavailable", "rate_limit_exceeded":
		return true
	case "", "upstream_error", "unknown_error":
		// An observed provider response, compared as a whole rather than a
		// substring. Extra text may carry a request rejection and stays stopped.
		return message == "upstream service temporarily unavailable. please retry later."
	default:
		return false
	}
}

func ProcessChannelError(c *gin.Context, channelError types.ChannelError, err *types.NewAPIError, relayInfo *relaycommon.RelayInfo) {
	if err == nil {
		return
	}
	upstreamURLs := common.UpstreamAddresses(c)
	logger.LogError(c, common.LogText("channel error (channel #%d, status code: %d): %s", channelError.ChannelId, err.StatusCode, common.LocalLogPreview(err.MaskSensitiveErrorWithStatusCode(upstreamURLs...))))
	if !IsStandaloneSearch(c) && ShouldDisableChannel(err) && channelError.AutoBan {
		reason := err.MaskSensitiveErrorWithStatusCode(upstreamURLs...)
		scheduled := ScheduledRoutingEnabled(c)
		var admission schedulerAttemptAdmission
		if scheduled {
			state := schedulerRequest(c)
			if state.channelID == channelError.ChannelId && state.lease != nil {
				admission = schedulerAttemptAdmission{channelID: state.channelID, identity: state.lease.Identity, epoch: state.lease.AdmissionEpoch}
			} else if state.attemptAdmission != nil && state.attemptAdmission.channelID == channelError.ChannelId {
				admission = *state.attemptAdmission
			}
		}
		gopool.Go(func() {
			if scheduled {
				// Scheduled failures are reversible: drain new sessions while
				// retaining the channel and its existing affinity owner. Automatic
				// channel disable would hard-break active conversations.
				// Copying the lease generation before queueing also isolates this
				// action from a later retry mutating the request's state. Without
				// an attempt lease there is no admission decision to undo.
				if admission.channelID == 0 {
					return
				}
				if _, softErr := SetChannelSchedulerFailureSoftExit(admission.channelID, admission.identity, admission.epoch); softErr != nil {
					common.SysError(common.LogText("channel #%d soft exit could not be persisted: %v", channelError.ChannelId, softErr))
				}
				return
			}
			DisableChannel(channelError, reason)
		})
	}

	// Recovery evidence is part of the requested usage history even when the
	// optional general error log is disabled. In particular, an exhausted or
	// cancelled pre-delivery request has no consume row to carry this record.
	recoveryLog := slices.ContainsFunc(RequestPolicy(c).Events(), func(event PolicyEvent) bool {
		return event.Delivery != nil || event.Decision.Action == "retry" || event.Decision.Reason == "first_delivery_budget"
	})
	if (constant.ErrorLogEnabled || recoveryLog || ScheduledRoutingEnabled(c)) && types.IsRecordErrorLog(err) {
		userId := c.GetInt("id")
		tokenName := c.GetString("token_name")
		modelName := c.GetString("original_model")
		tokenId := c.GetInt("token_id")
		userGroup := c.GetString("group")
		other := model.NewLogOther()
		if c.Request != nil && c.Request.URL != nil {
			other.SetPublic("request_path", c.Request.URL.Path)
		}
		other.SetPublic("error_type", err.GetErrorType())
		other.SetPublic("error_code", err.GetErrorCode())
		other.SetPublic("status_code", err.StatusCode)
		AppendRelayLogAdminInfo(c, relayInfo, other)
		AppendResponseModelLogInfo(relayInfo, other)
		AppendTaskPluginContextAuditInfo(c, other)
		startTime := common.GetContextKeyTime(c, constant.ContextKeyRequestStartTime)
		if startTime.IsZero() {
			startTime = time.Now()
		}
		useTimeSeconds := int(time.Since(startTime).Seconds())
		model.RecordErrorLog(c, userId, channelError.ChannelId, modelName, tokenName, err.MaskSensitiveErrorWithStatusCode(upstreamURLs...), tokenId, useTimeSeconds, common.GetContextKeyBool(c, constant.ContextKeyIsStream), userGroup, other)
		RequestPolicy(c).LoggedEventCount = len(RequestPolicy(c).Events())
	}
}
