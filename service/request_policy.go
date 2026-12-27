package service

import (
	"errors"
	"slices"
	"sync"
	"time"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/constant"
	"github.com/QuantumNous/new-api/model"
	channelscheduler "github.com/QuantumNous/new-api/pkg/channel_scheduler"
	perfmetrics "github.com/QuantumNous/new-api/pkg/perf_metrics"
	relaycommon "github.com/QuantumNous/new-api/relay/common"
	"github.com/QuantumNous/new-api/relaykit/types"
	"github.com/QuantumNous/new-api/setting/operation_setting"
	"github.com/gin-gonic/gin"
)

const requestPolicyContextKey = "request_policy_state"

type PolicyDecision struct {
	Action string `json:"action"`
	Reason string `json:"reason"`
	Source string `json:"source"`
}

type PolicyEvent struct {
	Body        *BodyDiagnostic                     `json:"body,omitempty"`
	Diagnostic  *RelayDiagnostic                    `json:"diagnostic,omitempty"`
	Migration   *MigrationDecision                  `json:"migration,omitempty"`
	Cause       *PolicyErrorCause                   `json:"cause,omitempty"`
	Delivery    *DeliveryFailure                    `json:"delivery,omitempty"`
	Model       string                              `json:"model,omitempty"`
	Routing     *channelscheduler.SelectionDecision `json:"routing,omitempty"`
	Attempt     int                                 `json:"attempt"`
	ChannelID   int                                 `json:"channel_id,omitempty"`
	Group       string                              `json:"group,omitempty"`
	Rule        string                              `json:"rule,omitempty"`
	Status      int                                 `json:"status,omitempty"`
	ErrorCode   string                              `json:"error_code,omitempty"`
	ErrorSource string                              `json:"error_source,omitempty"`
	ElapsedMS   int64                               `json:"elapsed_ms"`
	Decision    PolicyDecision                      `json:"decision"`
	Health      string                              `json:"health,omitempty"`
}

// Only bounded diagnostic categories are retained; raw provider messages and
// request context never enter the causal link.
type PolicyErrorCause struct {
	Status    int    `json:"status"`
	ErrorCode string `json:"error_code"`
	ErrorType string `json:"error_type"`
}

type BodyDiagnostic struct {
	RequestBytes  int64  `json:"request_bytes"`
	FallbackBytes int64  `json:"fallback_bytes,omitempty"`
	Storage       string `json:"storage"`
}

type MigrationDecision struct {
	Level             int `json:"level"`
	RemovedItems      int `json:"removed_items"`
	RemainingAttempts int `json:"remaining_attempts"`
	Switches          int `json:"switches"`
}

// DeliveryFailure contains facts safe for admin usage logs, never raw events,
// model output, provider messages, or private response identifiers.
type DeliveryFailure struct {
	FirstContentEvent string `json:"first_content_event,omitempty"`
	Phase             string `json:"phase"`
	ResponseStatus    string `json:"response_status,omitempty"`
	EndReason         string `json:"end_reason,omitempty"`
	InputTokens       int    `json:"input_tokens"`
	OutputTokens      int    `json:"output_tokens"`
	UsageEstimated    bool   `json:"usage_estimated"`
}

// RequestPolicyState records how one request was routed so administrators can
// read the decision flow in the log details. Channel selection and the retry
// decision stay in the relay flows; this state only records them.
type RequestPolicyState struct {
	FinalLogged       bool
	StartedAt         time.Time
	Attempts          int
	SelectedGroup     string
	SessionMode       string
	SessionModeSource string
	RuleName          string
	Successful        bool
	OutcomeRecorded   bool
	LoggedEventCount  int
	mu                sync.Mutex
	events            []PolicyEvent
}

// Retain the failed upstream attempt when a later selection error replaces
// the outward response. Operators can distinguish original failure from the
// absence of a usable recovery route without exposing upstream credentials.
func RecordPolicySelectionFailure(c *gin.Context, selectionErr, priorErr *types.NewAPIError) {
	if c == nil || selectionErr == nil {
		return
	}
	reason := "selection_rejected"
	if priorErr != nil {
		reason = "no_recovery_channel"
	}
	event := PolicyEvent{Status: selectionErr.StatusCode, ErrorCode: string(selectionErr.GetErrorCode()), ErrorSource: "scheduler", Decision: PolicyDecision{Action: "selection_failure", Reason: reason, Source: "scheduler"}}
	if priorErr != nil {
		event.Cause = &PolicyErrorCause{Status: priorErr.StatusCode, ErrorCode: DiagnosticCategory(string(priorErr.GetErrorCode())), ErrorType: DiagnosticCategory(string(priorErr.GetErrorType()))}
	}
	RequestPolicy(c).AddEvent(event)
}

// Distributor rejections happen before a RelayInfo or billable attempt exists.
// Persist only known scheduler availability/ownership categories here; ordinary
// authentication, user permissions and request validation keep their own paths.
func RecordScheduledRoutingRejection(c *gin.Context, modelName, group string, rejection *ChannelSelectError) {
	if c == nil || rejection == nil || !ScheduledRoutingEnabled(c) {
		return
	}
	switch rejection.Message {
	case "scheduler_no_healthy_capacity", "scheduler_bound_channel_unavailable",
		"strict_session_binding_unavailable", "upstream_state_owner_conflict":
	default:
		return
	}
	state := RequestPolicy(c)
	if state.FinalLogged {
		return
	}
	state.SelectedGroup = group
	apiErr := types.NewErrorWithStatusCode(errors.New(rejection.Message), types.ErrorCodeGetChannelFailed, rejection.StatusCode, types.ErrOptionWithSkipRetry())
	RecordPolicySelectionFailure(c, apiErr, nil)
	RecordRequestPolicyTermination(c, apiErr)
	other := model.NewLogOther()
	other.SetPublic("error_type", apiErr.GetErrorType())
	other.SetPublic("error_code", apiErr.GetErrorCode())
	other.SetPublic("status_code", apiErr.StatusCode)
	if c.Request != nil && c.Request.URL != nil {
		other.SetPublic("request_path", c.Request.URL.Path)
	}
	AppendRelayLogAdminInfo(c, nil, other)
	model.RecordErrorLog(c, c.GetInt("id"), 0, modelName, c.GetString("token_name"), rejection.Message, c.GetInt("token_id"), int(time.Since(state.StartedAt).Seconds()), common.GetContextKeyBool(c, constant.ContextKeyIsStream), group, other)
	state.LoggedEventCount = len(state.Events())
}

func RequestPolicy(c *gin.Context) *RequestPolicyState {
	if c != nil {
		if value, ok := c.Get(requestPolicyContextKey); ok {
			return value.(*RequestPolicyState)
		}
	}
	state := &RequestPolicyState{StartedAt: time.Now()}
	if c != nil {
		c.Set(requestPolicyContextKey, state)
	}
	return state
}

func (s *RequestPolicyState) AddEvent(event PolicyEvent) {
	event.Attempt, event.ElapsedMS = s.Attempts, time.Since(s.StartedAt).Milliseconds()
	if event.Routing != nil && event.Routing.Attempt > 0 {
		event.Attempt = event.Routing.Attempt
	}
	if event.Group == "" {
		event.Group = s.SelectedGroup
	}
	if event.Rule == "" {
		event.Rule = s.RuleName
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if len(s.events) < 512 {
		s.events = append(s.events, event)
	}
}

func (s *RequestPolicyState) Events() []PolicyEvent {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.Clone(s.events)
}

func (s *RequestPolicyState) BeginAttempt(channel *model.Channel, group string) {
	s.Attempts++
	s.Successful = false
	s.OutcomeRecorded = false
	s.SelectedGroup = group
	s.AddEvent(PolicyEvent{ChannelID: channel.Id, Decision: PolicyDecision{Action: "attempt", Reason: "channel_selected", Source: "routing"}})
}

// RecordPolicyFailure appends the failed attempt and the retry decision made
// for it. The health entry mirrors the check in ProcessChannelError, which
// performs the actual disable.
func RecordPolicyFailure(c *gin.Context, channelID int, err *types.NewAPIError, decision PolicyDecision) {
	if c == nil || err == nil {
		return
	}
	source := "upstream"
	switch {
	case types.IsChannelError(err):
		source = "channel"
	case err.GetErrorCode() == types.ErrorCodeDoRequestFailed:
		source = "transport"
	case err.GetErrorType() == types.ErrorTypeNewAPIError:
		source = "local"
	}
	state := RequestPolicy(c)
	providerError := err.ToOpenAIError()
	message := ""
	if source == "upstream" || source == "channel" {
		message = providerError.Message
	}
	diagnostic := NewRelayDiagnostic(string(err.GetErrorCode()), providerError.Type, message, "")
	if perfmetrics.IsStorageQuotaFailure(err) {
		diagnostic.MessageClass = perfmetrics.StorageQuotaFailure
	}
	diagnostic.Origin = source
	diagnostic.Cancellation = RelayCancellationSource(c)
	if err.GetErrorCode() == SchedulerFirstEventTimeoutCode {
		source, diagnostic.Origin, diagnostic.Cancellation = "scheduler", "scheduler", "scheduler_wait_timeout"
	}
	if stream, ok := common.GetContextKeyType[*relaycommon.StreamStatus](c, constant.ContextKeyResponseStreamStatus); ok && stream != nil {
		outcome := stream.OutcomeSnapshot()
		if outcome.ProtocolFailure {
			diagnostic = NewRelayDiagnostic(outcome.ErrorCode, outcome.ErrorType, "", "")
			diagnostic.Cancellation = RelayCancellationSource(c)
			source = "upstream"
		}
	}
	event := PolicyEvent{ChannelID: channelID, Status: err.StatusCode, ErrorCode: string(err.GetErrorCode()), ErrorSource: source, Decision: PolicyDecision{Action: "failure", Reason: "upstream_failure", Source: source}}
	event.Diagnostic = diagnostic
	event.ErrorCode = DiagnosticCategory(event.ErrorCode)
	if diagnostic.Cancellation == "scheduler_wait_timeout" {
		event.Decision.Reason = "scheduler_wait_timeout"
	} else if diagnostic.Cancellation != "" {
		event.Decision.Reason = "request_context_done"
	}
	if source == "local" {
		event.Decision.Reason = "local_rejection"
	}
	state.AddEvent(event)
	event.Decision, event.Health = decision, "unchanged"
	if source != "local" && source != "scheduler" && c.GetBool("auto_ban") && ShouldDisableChannel(err) {
		event.Health = "channel_disable_requested"
		if ScheduledRoutingEnabled(c) {
			event.Health = "soft_exit_requested"
		}
		if common.GetContextKeyBool(c, constant.ContextKeyChannelIsMultiKey) {
			event.Health = "key_disable_requested"
		}
	}
	state.AddEvent(event)
}

func MarkRequestPolicySuccess(c *gin.Context, stream *relaycommon.StreamStatus) {
	state := RequestPolicy(c)
	if state.OutcomeRecorded {
		return
	}
	state.OutcomeRecorded = true
	state.Successful = stream == nil || stream.IsNormalEnd() && !stream.HasErrors() && (stream.ResponseOutcome() == "" || stream.ResponseOutcome() == "completed")
	decision := PolicyDecision{Action: "success", Reason: "request_completed", Source: "upstream"}
	if !state.Successful {
		decision = PolicyDecision{Action: "stop", Reason: "stream_not_successful", Source: "system"}
	}
	channelID := 0
	if c != nil {
		channelID = c.GetInt("channel_id")
	}
	state.AddEvent(PolicyEvent{ChannelID: channelID, Decision: decision})
}

// Rules explicitly inherit the global default or override it. Rules without a
// mode retain their legacy retry behavior until an administrator changes them.
func EffectiveSessionMode(setting *operation_setting.ChannelAffinitySetting, rule operation_setting.ChannelAffinityRule) (mode, source string) {
	if rule.SessionMode == "inherit" {
		if setting.SessionMode != "" {
			return setting.SessionMode, "global"
		}
		return "prefer", "global"
	}
	if rule.SessionMode != "" {
		return rule.SessionMode, "session_rule"
	}
	if rule.SkipRetryOnFailure {
		return "strict", "session_rule"
	}
	return "prefer", "session_rule"
}

// RecordRequestPolicyTermination appends the final decision after routing has
// stopped. It never writes a log row itself: the per-channel error log written
// by ProcessChannelError already carries the decision record, so a second row
// here would duplicate it.
func RecordRequestPolicyTermination(c *gin.Context, apiErr *types.NewAPIError) {
	if c == nil || apiErr == nil {
		return
	}
	state := RequestPolicy(c)
	if state.FinalLogged {
		return
	}
	state.FinalLogged = true
	events := state.Events()
	if len(events) == 0 || events[len(events)-1].Decision.Action != "stop" {
		state.AddEvent(PolicyEvent{ChannelID: c.GetInt("channel_id"), Status: apiErr.StatusCode, ErrorCode: string(apiErr.GetErrorCode()), Decision: PolicyDecision{Action: "stop", Reason: "request_failed", Source: "system"}, Health: "unchanged"})
	}
}

// A retry may fail during candidate selection, before ProcessChannelError can
// write its final row. Preserve that terminal decision instead of leaving the
// last usage-log entry claiming a fallback is still scheduled.
func RecordRecoverySelectionFailure(c *gin.Context, info *relaycommon.RelayInfo, apiErr *types.NewAPIError) {
	if c == nil || info == nil || apiErr == nil || !types.IsRecordErrorLog(apiErr) {
		return
	}
	state := RequestPolicy(c)
	events := state.Events()
	if len(events) == 0 {
		return
	}
	hasRetry := slices.ContainsFunc(events, func(e PolicyEvent) bool { return e.Decision.Action == "retry" })
	if !ScheduledRoutingEnabled(c) && !hasRetry {
		return
	}
	RecordRequestPolicyTermination(c, apiErr)
	if len(state.Events()) <= state.LoggedEventCount {
		return
	}
	other := model.NewLogOther()
	other.SetPublic("error_type", apiErr.GetErrorType())
	other.SetPublic("error_code", apiErr.GetErrorCode())
	other.SetPublic("status_code", apiErr.StatusCode)
	if c.Request != nil && c.Request.URL != nil {
		other.SetPublic("request_path", c.Request.URL.Path)
	}
	AppendRelayLogAdminInfo(c, info, other)
	message := apiErr.MaskSensitiveErrorWithStatusCode(common.UpstreamAddresses(c)...)
	if hasRetry && apiErr.GetErrorCode() == types.ErrorCodeGetChannelFailed {
		message = "Automatic recovery stopped before another channel was available"
	}
	model.RecordErrorLog(c, c.GetInt("id"), c.GetInt("channel_id"), info.OriginModelName, c.GetString("token_name"), message, c.GetInt("token_id"), int(time.Since(state.StartedAt).Seconds()), info.IsStream, info.UsingGroup, other)
	state.LoggedEventCount = len(state.Events())
}
