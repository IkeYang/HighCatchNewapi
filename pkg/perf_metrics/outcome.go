package perfmetrics

import (
	"context"
	"errors"
	"strings"

	relaycommon "github.com/QuantumNous/new-api/relay/common"
	"github.com/QuantumNous/new-api/relaykit/types"
)

type Outcome string

const (
	OutcomeSuccess Outcome = "success"
	OutcomeFailure Outcome = "failure"
	OutcomeIgnored Outcome = "ignored"
)

// RelayOutcomeAssessment separates the user's result from whether this attempt
// is evidence against a channel. It contains fixed codes and observed times,
// never provider error messages, prompts or referenced upstream state IDs.
type RelayOutcomeAssessment struct {
	HealthOutcome            Outcome `json:"health_outcome"`
	UserOutcome              string  `json:"user_outcome"`
	Attribution              string  `json:"attribution"`
	Reason                   string  `json:"reason"`
	ResponseStatus           string  `json:"response_status,omitempty"`
	EndReason                string  `json:"end_reason,omitempty"`
	FailureObservedAtMS      int64   `json:"failure_observed_at_ms,omitempty"`
	TerminalObservedAtMS     int64   `json:"terminal_observed_at_ms,omitempty"`
	TransportEndedAtMS       int64   `json:"transport_ended_at_ms,omitempty"`
	CancellationObservedAtMS int64   `json:"cancellation_observed_at_ms,omitempty"`
}

// ClassifyRelayOutcome remains the health-only compatibility API. Billing is
// independent of this result; ignored never means a successful user response.
func ClassifyRelayOutcome(ctx context.Context, info *relaycommon.RelayInfo, apiErr *types.NewAPIError) Outcome {
	return AssessRelayOutcome(ctx, info, apiErr).HealthOutcome
}

// RelayCompletedNormally is deliberately stricter than channel health. A model
// reaching the output limit is functioning, but that truncated response must
// not certify a newly successful session binding.
func RelayCompletedNormally(ctx context.Context, info *relaycommon.RelayInfo, apiErr *types.NewAPIError) bool {
	return AssessRelayOutcome(ctx, info, apiErr).UserOutcome == "completed"
}

func AssessRelayOutcome(ctx context.Context, info *relaycommon.RelayInfo, apiErr *types.NewAPIError) RelayOutcomeAssessment {
	result := RelayOutcomeAssessment{HealthOutcome: OutcomeIgnored, UserOutcome: "unknown", Attribution: "undetermined", Reason: "outcome_missing_evidence"}
	if info == nil {
		return result
	}
	stream := info.StreamStatus.OutcomeSnapshot()
	result.ResponseStatus, result.EndReason = string(stream.Response), string(stream.EndReason)
	result.FailureObservedAtMS, result.TerminalObservedAtMS = stream.FailureObservedAtMS, stream.TerminalObservedAtMS
	result.TransportEndedAtMS, result.CancellationObservedAtMS = stream.TransportEndedAtMS, stream.CancellationObservedAtMS
	if info.PerformanceBusinessRejection {
		result.UserOutcome, result.Attribution, result.Reason = "rejected", "request", "business_rejection"
		return result
	}
	if IsStorageQuotaFailure(apiErr) && !stream.ProtocolFailure {
		result.HealthOutcome, result.UserOutcome = OutcomeFailure, "interrupted"
		result.Attribution, result.Reason = "upstream", StorageQuotaFailure
		return result
	}
	canceled := ctx != nil && errors.Is(ctx.Err(), context.Canceled) || apiErr != nil && errors.Is(apiErr, context.Canceled) || stream.EndCanceled
	// A parsed failed response is independent evidence. A later client disconnect
	// cannot erase it. Gateway cancellation wrappers are not protocol evidence.
	gatewayCancelFailure := canceled && stream.Response == relaycommon.ResponseOutcomeFailed && !stream.ProtocolFailure
	if stream.Response == relaycommon.ResponseOutcomeFailed && !gatewayCancelFailure {
		local := stream.ErrorType == string(types.ErrorTypeNewAPIError)
		result.HealthOutcome = classifyFailure(local, stream.ErrorCode, stream.ErrorType, stream.ErrorStatus)
		result.UserOutcome, result.Attribution, result.Reason = "interrupted", "upstream", "upstream_response_failed"
		if result.HealthOutcome == OutcomeIgnored {
			result.UserOutcome, result.Attribution, result.Reason = "rejected", "request", "business_rejection"
		} else if local && !localErrorDescribesUpstream(types.ErrorCode(stream.ErrorCode)) {
			result.HealthOutcome, result.Attribution, result.Reason = OutcomeIgnored, "gateway", "gateway_response_failed"
		}
		return result
	}
	// Preserve a genuine HTTP/protocol error even when cancellation races with
	// finalization. A canceled upstream read alone has no causal attribution.
	if apiErr != nil && !errors.Is(apiErr, context.Canceled) {
		root := rootAPIError(apiErr)
		code := root.GetErrorCode()
		local := root.GetErrorType() == types.ErrorTypeNewAPIError
		transportAfterCancel := canceled && (code == types.ErrorCodeDoRequestFailed || code == types.ErrorCodeBadResponseBody || code == types.ErrorCodeBadResponse)
		if !transportAfterCancel {
			result.HealthOutcome = classifyFailure(local, string(code), root.ToOpenAIError().Type, root.StatusCode)
			result.UserOutcome, result.Attribution, result.Reason = "interrupted", "upstream", "upstream_request_failed"
			if result.HealthOutcome == OutcomeIgnored {
				result.UserOutcome, result.Attribution, result.Reason = "rejected", "request", "business_rejection"
			} else if local && !localErrorDescribesUpstream(code) {
				result.HealthOutcome, result.Attribution, result.Reason = OutcomeIgnored, "gateway", "gateway_request_failed"
			}
			if errors.Is(apiErr, context.DeadlineExceeded) {
				result.UserOutcome, result.Reason = "timeout", "upstream_timeout"
			}
			return result
		}
	}
	// A non-stream adaptor returns nil only after validating and delivering its
	// response. Request cleanup may cancel the context before this deferred
	// assessment runs; cancellation alone cannot overturn that completed relay.
	// Explicit transport/protocol failures and actual cancellation errors still
	// take precedence over this evidence.
	nonStreamCompleted := !info.IsStream && !stream.ExpectsTerminal && apiErr == nil && !stream.HasErrors && !stream.EndHasError &&
		(stream.Response == relaycommon.ResponseOutcomeUnknown || stream.Response == relaycommon.ResponseOutcomeCompleted) &&
		(stream.EndReason == relaycommon.StreamEndReasonNone || stream.EndReason == relaycommon.StreamEndReasonEOF || stream.EndReason == relaycommon.StreamEndReasonDone || stream.EndReason == relaycommon.StreamEndReasonHandlerStop)
	completed := nonStreamCompleted || apiErr == nil && stream.Response == relaycommon.ResponseOutcomeCompleted && !stream.HasErrors && !stream.EndHasError && (stream.EndReason == relaycommon.StreamEndReasonEOF || stream.EndReason == relaycommon.StreamEndReasonDone)
	if completed {
		result.HealthOutcome, result.UserOutcome, result.Attribution, result.Reason = OutcomeSuccess, "completed", "none", "response_completed"
		return result
	}
	if stream.DownstreamWriteFailed {
		result.UserOutcome, result.Attribution, result.Reason = "interrupted", "client_or_network", "downstream_write_failed"
		return result
	}
	if stream.EndDeadlineExceeded || stream.EndReason == relaycommon.StreamEndReasonTimeout {
		result.HealthOutcome, result.UserOutcome, result.Attribution, result.Reason = OutcomeFailure, "timeout", "upstream", "upstream_timeout"
		return result
	}
	if canceled || stream.Response == relaycommon.ResponseOutcomeCancelled || stream.EndReason == relaycommon.StreamEndReasonClientGone || stream.EndReason == relaycommon.StreamEndReasonPingFail {
		result.UserOutcome, result.Attribution, result.Reason = "canceled", "client_or_network", "client_or_network_disconnected"
		if stream.HasErrors || stream.EndReason == relaycommon.StreamEndReasonScannerErr || gatewayCancelFailure {
			result.UserOutcome, result.Attribution, result.Reason = "interrupted", "undetermined", "interruption_cause_unconfirmed"
		}
		return result
	}
	if stream.Response == relaycommon.ResponseOutcomeIncomplete {
		result.UserOutcome = "interrupted"
		switch stream.IncompleteReason {
		case "max_output_tokens", "max_tokens":
			result.HealthOutcome, result.Attribution, result.Reason = OutcomeSuccess, "request", "output_limit_reached"
		case "content_filter", "safety", "content_policy_violation":
			result.Attribution, result.UserOutcome, result.Reason = "request", "rejected", "business_rejection"
		default:
			result.HealthOutcome, result.Attribution, result.Reason = OutcomeFailure, "upstream", "upstream_response_incomplete"
		}
		return result
	}
	if stream.HasErrors || stream.EndReason == relaycommon.StreamEndReasonScannerErr || stream.EndReason == relaycommon.StreamEndReasonPanic {
		result.HealthOutcome, result.UserOutcome, result.Attribution, result.Reason = OutcomeFailure, "interrupted", "upstream", "upstream_stream_error"
		if stream.EndReason == relaycommon.StreamEndReasonPanic {
			result.HealthOutcome, result.Attribution, result.Reason = OutcomeIgnored, "gateway", "gateway_stream_error"
		}
		return result
	}
	if stream.ExpectsTerminal && stream.Response == relaycommon.ResponseOutcomeUnknown && stream.EndReason != relaycommon.StreamEndReasonDone {
		result.HealthOutcome, result.UserOutcome, result.Attribution, result.Reason = OutcomeFailure, "interrupted", "upstream", "upstream_terminal_missing"
		return result
	}
	if !info.IsStream || stream.EndReason == relaycommon.StreamEndReasonDone || stream.EndReason == relaycommon.StreamEndReasonEOF || stream.EndReason == relaycommon.StreamEndReasonHandlerStop {
		result.HealthOutcome, result.UserOutcome, result.Attribution, result.Reason = OutcomeSuccess, "completed", "none", "response_completed"
	}
	return result
}

// Host wrappers also represent failures already observed while contacting an
// upstream. Only these explicit transport/response/credential codes are usable
// channel evidence; unrelated gateway implementation errors are excluded.
func localErrorDescribesUpstream(code types.ErrorCode) bool {
	switch code {
	case types.ErrorCodeDoRequestFailed, types.ErrorCodeReadResponseBodyFailed,
		types.ErrorCodeBadResponseStatusCode, types.ErrorCodeBadResponseBody,
		types.ErrorCodeEmptyResponse, types.ErrorCodeChannelNoAvailableKey,
		types.ErrorCodeChannelInvalidKey, types.ErrorCodeChannelResponseTimeExceeded,
		types.ErrorCodeModelNotFound, types.ErrorCodeAwsInvokeError,
		"scheduler_first_event_timeout":
		return true
	default:
		return false
	}
}

// rootAPIError follows host wrappers back to the error that describes what
// actually happened, e.g. an upstream credential error re-wrapped as a local
// invalid request.
func rootAPIError(apiErr *types.NewAPIError) *types.NewAPIError {
	for {
		var inner *types.NewAPIError
		if !errors.As(apiErr.Unwrap(), &inner) || inner == apiErr {
			return apiErr
		}
		apiErr = inner
	}
}

func classifyFailure(local bool, code, errorType string, status int) Outcome {
	code, errorType = strings.ToLower(code), strings.ToLower(errorType)
	if local {
		if strings.HasPrefix(code, "violation_fee.") {
			return OutcomeIgnored
		}
		switch types.ErrorCode(code) {
		case types.ErrorCodeInvalidRequest, types.ErrorCodeSensitiveWordsDetected, types.ErrorCodeReadRequestBodyFailed,
			types.ErrorCodeConvertRequestFailed, types.ErrorCodeAccessDenied, types.ErrorCodeBadRequestBody,
			types.ErrorCodeInsufficientUserQuota, types.ErrorCodePreConsumeTokenQuotaFailed, types.ErrorCodePromptBlocked:
			return OutcomeIgnored
		}
		return OutcomeFailure
	}
	// Specific codes take precedence over broad protocol types, because
	// providers also report invalid credentials as invalid_request_error.
	for _, value := range []string{code, errorType} {
		switch value {
		case "invalid_api_key", "api_key_invalid", "api_key_expired", "api_key_service_blocked", "invalid_authentication",
			"authentication_error", "unauthenticated", "permission_denied", "permission_error", "access_denied",
			"insufficient_quota", "quota_exceeded", "resource_exhausted", "rate_limit_exceeded", "rate_limit_error",
			"overloaded_error", "server_error", "internal_error", "service_unavailable", "model_not_found",
			"insufficient_user_quota", "pre_consume_token_quota_failed":
			return OutcomeFailure
		case "context_length_exceeded", "invalid_request", "invalid_request_error", "invalid_argument",
			"sensitive_words_detected", "prompt_blocked", "content_filter", "content_policy_violation", "safety":
			return OutcomeIgnored
		}
		if strings.HasPrefix(value, "violation_fee.") {
			return OutcomeIgnored
		}
	}
	switch status {
	case 400, 405, 409, 413, 415, 422:
		return OutcomeIgnored
	}
	return OutcomeFailure
}
