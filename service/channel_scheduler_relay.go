package service

import (
	"context"
	"errors"
	"fmt"
	"math"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/constant"
	"github.com/QuantumNous/new-api/model"
	channelscheduler "github.com/QuantumNous/new-api/pkg/channel_scheduler"
	conversationrecovery "github.com/QuantumNous/new-api/pkg/conversation_recovery"
	perfmetrics "github.com/QuantumNous/new-api/pkg/perf_metrics"
	relaycommon "github.com/QuantumNous/new-api/relay/common"
	"github.com/QuantumNous/new-api/relaykit/dto"
	"github.com/QuantumNous/new-api/relaykit/types"
	"github.com/QuantumNous/new-api/setting/ratio_setting"
	"github.com/gin-gonic/gin"
	"github.com/tidwall/gjson"
)

const schedulerRequestContextKey = "channel_scheduler_request"
const schedulerUpstreamFinishedKey = "channel_scheduler_upstream_finished"

const SchedulerFirstEventTimeoutCode types.ErrorCode = "scheduler_first_event_timeout"
const SchedulerDeliveryFailureCode types.ErrorCode = "upstream_before_delivery_failed"

var errSchedulerFirstEventTimeout = errors.New("scheduler first upstream event timeout")

type schedulerAttemptAdmission struct {
	channelID int
	identity  string
	epoch     uint64
}

type schedulerRequestState struct {
	cacheRetryChannel int
	cacheRetryGroup   string
	cacheAttempts     map[int]int
	cacheStarted      time.Time
	cacheStageStarted time.Time
	cacheExtended     bool
	cacheLimit        int

	storageFailover          bool
	qualityMigration         bool
	repairChannel            int
	repairGroup              string
	migrationSwitches        int
	migrationLastChannel     int
	enabled                  bool
	supported                bool
	replayable               bool
	replayReason             string
	ownershipReason          string
	bindingState             string
	highCacheDecided         bool
	highCacheRoute           bool
	excluded                 map[int]bool
	lease                    *channelscheduler.Lease
	attemptAdmission         *schedulerAttemptAdmission
	channelID                int
	modelName                string
	startedAt                time.Time
	inputTokens              int64
	cacheTokens              int64
	attemptActive            bool
	transientRetryChannel    int
	transientRetryGroup      string
	lastResortAttempt        bool
	affinityChannelID        int
	affinityGroup            string
	affinityFallback         bool
	affinityFallbackUsed     bool
	affinityFallbackAttempts int
	sameChannelRetryUsed     bool
	sameStateRetrySafe       bool
	bufferWindowStarted      bool
	bufferStateRetry         bool
	bufferRetryIdentity      string
	retryUnsafeObserved      bool
	firstContent             chan struct{}
	firstContentOnce         sync.Once
}

func schedulerRequest(c *gin.Context) *schedulerRequestState {
	if value, ok := c.Get(schedulerRequestContextKey); ok {
		return value.(*schedulerRequestState)
	}
	state := &schedulerRequestState{excluded: make(map[int]bool), bindingState: "not_matched"}
	c.Set(schedulerRequestContextKey, state)
	if c.Request == nil || c.Request.Method != http.MethodPost || c.Request.Header.Get("Upgrade") != "" {
		return state
	}
	switch c.Request.URL.Path {
	case "/v1/chat/completions", "/v1/messages", "/v1/responses", "/v1/responses/compact", "/v1/alpha/search":
		state.supported = true
	default:
		return state
	}
	state.enabled = ChannelSchedulerEnabled()
	if !state.enabled {
		return state
	}
	storage, err := common.GetBodyStorage(c)
	if err != nil {
		// An uninspected payload cannot establish ownership of upstream state.
		state.replayReason, state.ownershipReason = "payload_not_inspected", "payload_not_inspected"
		return state
	}
	if storage.Size() > largeRequestThreshold && c.Request.URL.Path == "/v1/responses" {
		inspection, readErr := inspectLargeRequest(c, storage)
		if readErr != nil {
			state.replayReason, state.ownershipReason = "payload_unreadable", "payload_unreadable"
			return state
		}
		state.sameStateRetrySafe = inspection.ReadOnly
		state.ownershipReason = inspection.Ownership
		switch {
		case inspection.Ownership != "":
			state.replayReason = inspection.Ownership
		case inspection.Opaque:
			state.replayReason = "opaque_context_request"
		case !inspection.HasInput:
			state.replayReason, state.ownershipReason = "missing_request_context", "missing_request_context"
		case !inspection.ReadOnly:
			state.replayReason = "hosted_tool_request"
		default:
			state.replayable, state.replayReason = true, "portable_request"
		}
		return state
	}
	body, err := storage.Bytes()
	if err == nil {
		state.replayable, state.replayReason, state.ownershipReason = schedulerBodyRoutingPolicy(body, c.Request.URL.Path)
		state.sameStateRetrySafe = schedulerSameStateRetrySafe(body, c.Request.URL.Path)
	} else {
		state.replayReason, state.ownershipReason = "payload_unreadable", "payload_unreadable"
	}
	return state
}

// A complete text request may be replayed only before downstream commitment.
// Upstream-owned state and hosted tools keep their original strict behavior.
func schedulerBodyReplayable(body []byte, path string) bool {
	replayable, _, _ := schedulerBodyRoutingPolicy(body, path)
	return replayable
}

// Initial placement and retry safety are independent. Hosted tools and
// background generation may start on the cheapest eligible channel, but must
// not be replayed. Existing upstream identifiers require an owner first.
func schedulerBodyRoutingPolicy(body []byte, path string) (bool, string, string) {
	if !gjson.ValidBytes(body) {
		return false, "invalid_payload", "invalid_payload"
	}
	root := gjson.ParseBytes(body)
	if !root.IsObject() {
		return false, "invalid_payload", "invalid_payload"
	}
	if reason := schedulerPayloadOwnership(root, 0); reason != "" {
		return false, reason, reason
	}
	if path == "/v1/alpha/search" {
		// Only fresh web queries are known to be portable. Commands referring
		// to prior search results or future extensions still get one attempt.
		commands := root.Get("commands")
		queries := commands.Get("search_query")
		if !commands.IsObject() || len(commands.Map()) != 1 || !queries.IsArray() || len(queries.Array()) == 0 {
			return false, "search_commands_not_portable", ""
		}
		for _, query := range queries.Array() {
			if !query.IsObject() || query.Get("q").Type != gjson.String || strings.TrimSpace(query.Get("q").String()) == "" {
				return false, "search_commands_not_portable", ""
			}
		}
		return true, "standalone_search_query", ""
	}
	// Encrypted reasoning/compaction is self-contained input, not a resource
	// identifier to delete. Preserve it exactly and retain session affinity.
	// Portability across independently operated providers is not guaranteed,
	// so an opaque-context request is never blindly replayed across channels.
	for _, item := range root.Get("input").Array() {
		if kind := item.Get("type").String(); kind == "reasoning" || kind == "compaction" || item.Get("encrypted_content").Exists() {
			return false, "opaque_context_request", ""
		}
	}
	if root.Get("background").Bool() {
		return false, "background_request", ""
	}
	if path == "/v1/chat/completions" || path == "/v1/messages" {
		if !root.Get("messages").IsArray() || len(root.Get("messages").Array()) == 0 {
			return false, "missing_request_context", "missing_request_context"
		}
	} else if input := root.Get("input"); !input.Exists() || input.Type == gjson.Null || input.String() == "" {
		return false, "missing_request_context", "missing_request_context"
	}
	if !conversationrecovery.ReadOnlyTools(root) {
		return false, "hosted_tool_request", ""
	}
	return true, "portable_request", ""
}

func schedulerPayloadPortable(value gjson.Result, depth int) bool {
	return schedulerPayloadOwnership(value, depth) == ""
}

// Record field categories only. Raw response/file/session identifiers never
// enter routing reasons or request-policy logs.
func schedulerPayloadOwnership(value gjson.Result, depth int) string {
	if depth > 128 {
		return "payload_depth_exceeded"
	}
	reason := ""
	value.ForEach(func(key, child gjson.Result) bool {
		switch key.String() {
		case "parameters", "schema", "metadata":
			// JSON schemas and caller metadata describe data rather than owning state.
			return true
		case "previous_response_id", "conversation", "file_id", "vector_store_ids", "container_id":
			if child.Type != gjson.Null && child.String() != "" && !(child.IsArray() && len(child.Array()) == 0) {
				reason = "upstream_state_" + key.String()
				return false
			}
		case "type":
			if child.String() == "item_reference" || child.String() == "container_reference" {
				reason = "upstream_state_" + child.String()
				return false
			}
		}
		if child.IsArray() || child.IsObject() {
			reason = schedulerPayloadOwnership(child, depth+1)
		}
		return reason == ""
	})
	return reason
}

func ScheduledRoutingEnabled(c *gin.Context) bool {
	return c != nil && schedulerRequest(c).enabled
}

func ScheduledRequestReplayable(c *gin.Context) bool {
	return c != nil && schedulerRequest(c).replayable
}

func ScheduledRequestHasHostedTool(c *gin.Context) bool {
	if c == nil || c.Request == nil {
		return false
	}
	storage, err := common.GetBodyStorage(c)
	if err != nil {
		return false
	}
	if storage.Size() > largeRequestThreshold {
		inspection, err := inspectLargeRequest(c, storage)
		return err != nil || !inspection.ReadOnly
	}
	body, err := storage.Bytes()
	if err != nil {
		return false
	}
	return !conversationrecovery.ReadOnlyTools(gjson.ParseBytes(body))
}

func affinityFallbackAllowed(c *gin.Context) bool {
	if c == nil || c.Request == nil || c.Request.Context().Err() != nil || c.Writer.Written() {
		return false
	}
	if _, pinned, _ := GetChannelConstraints(c).ResolvedPin(); pinned {
		return false
	}
	state := schedulerRequest(c)
	return state.enabled && state.supported && state.affinityChannelID > 0 && state.replayable && !state.retryUnsafeObserved &&
		state.ownershipReason == "" && state.replayReason != "opaque_context_request" &&
		RequestPolicy(c).SessionMode != "strict" &&
		!ScheduledRequestHasHostedTool(c) &&
		!ShouldSkipRetryAfterChannelAffinityFailure(c) &&
		!GetChannelConstraints(c).SuppressesRetry()
}

func ScheduledAttemptLimit(c *gin.Context) int {
	if IsConversationRecoveryRetry(c) {
		return 1
	}
	if lossyPrivateRequest(c) != nil {
		if runtime := conversationRecoveryCurrent.Load(); runtime != nil {
			return runtime.store.MaxAttempts()
		}
	}
	if ChannelAffinityRetryLimit(c) > 0 {
		return 1 + ChannelAffinityAttemptLimit(c)
	}
	if !ScheduledRoutingEnabled(c) || !ScheduledRequestReplayable(c) || RequestPolicy(c).SessionMode == "strict" || ShouldSkipRetryAfterChannelAffinityFailure(c) {
		if ScheduledRoutingEnabled(c) && schedulerRequest(c).sameStateRetrySafe && !GetChannelConstraints(c).SuppressesRetry() {
			return 2
		}
		return 1
	}
	if _, pinned, _ := GetChannelConstraints(c).ResolvedPin(); pinned {
		return 1
	}
	return max(1, min(3, ChannelSchedulerMaxAttempts()))
}

// Responses wait for deliverable output; other protocols wait for an upstream event.
// Each attempt receives the full configured wait, independent of prior attempts.
// Thinking/stateful requests retain the existing provider timeout settings.
func StartScheduledFirstEventWatch(c *gin.Context, info *relaycommon.RelayInfo) func(*types.NewAPIError) *types.NewAPIError {
	passthrough := func(err *types.NewAPIError) *types.NewAPIError { return err }
	c.Set(schedulerUpstreamFinishedKey, passthrough)
	if info != nil {
		info.ResetResponseWatches()
	}
	if !ScheduledRoutingEnabled(c) || info == nil || !info.IsStream {
		return passthrough
	}
	// Buffer preparation events even when the request cannot be replayed.
	// This avoids turning a pre-output failure into an already committed SSE.
	guardChat := FixedGateway() && c.Request.URL.Path == "/v1/chat/completions"
	guardDelivery := c.Request.URL.Path == "/v1/responses" || guardChat
	if guardDelivery {
		info.BeginResponseDeliveryWatch()
		state := schedulerRequest(c)
		state.bufferWindowStarted = false
		state.firstContent, state.firstContentOnce = make(chan struct{}), sync.Once{}
		// Every native Responses attempt receives the complete initial guard,
		// including healthy channels and newly created sessions. Buffer storage
		// may spill to disk but never shortens this delivery window.
		if !guardChat {
			c.Set(SchedulerDeliveryBufferContextKey, time.Second)
			prepareScheduledCompletionGuard(c)
		}
	}
	if lossyPrivateRequest(c) == nil && (!ScheduledRequestReplayable(c) || RequestPolicy(c).SessionMode == "strict" || ShouldSkipRetryAfterChannelAffinityFailure(c) || GetChannelConstraints(c).SuppressesRetry()) {
		return passthrough
	}
	storage, err := common.GetBodyStorage(c)
	if err != nil {
		return passthrough
	}
	body, err := storage.Bytes()
	if err != nil {
		return passthrough
	}
	root := gjson.ParseBytes(body)
	effort := strings.ToLower(root.Get("reasoning.effort").String())
	if effort == "" {
		effort = strings.ToLower(root.Get("reasoning_effort").String())
	}
	modelName := strings.ToLower(info.OriginModelName)
	if effort == "high" || effort == "xhigh" || effort == "max" || root.Get("thinking.type").String() == "enabled" || root.Get("thinking.type").String() == "adaptive" || strings.HasPrefix(modelName, "o1") || strings.HasPrefix(modelName, "o3") || strings.HasPrefix(modelName, "o4") || strings.Contains(modelName, "reasoner") {
		return passthrough
	}
	state := schedulerRequest(c)
	wait := time.Duration(ChannelSchedulerFirstEventTimeoutSeconds()) * time.Second
	if lossyPrivateRequest(c) != nil {
		wait = min(wait, max(time.Millisecond, cacheRetryBudget(c)-cacheRetryElapsed(c)))
	}
	firstResponse := info.BeginFirstResponseWatch()
	if guardDelivery {
		firstResponse = info.BeginResponseDeliveryWatch()
	}
	parent := c.Request.Context()
	attemptContext, cancel := context.WithCancelCause(parent)
	c.Request = c.Request.WithContext(attemptContext)
	finished, watcherDone := make(chan struct{}), make(chan struct{})
	timer := time.NewTimer(max(0, wait))
	go func() {
		defer close(watcherDone)
		select {
		case <-firstResponse:
		case <-state.firstContent:
		case <-finished:
		case <-attemptContext.Done():
		case <-timer.C:
			select {
			case <-firstResponse:
			case <-state.firstContent:
			default:
				cancel(errSchedulerFirstEventTimeout)
			}
		}
	}()
	var cleanup sync.Once
	timedOut := false
	finish := func(apiErr *types.NewAPIError) *types.NewAPIError {
		cleanup.Do(func() {
			close(finished)
			<-watcherDone
			timer.Stop()
			timedOut = errors.Is(context.Cause(attemptContext), errSchedulerFirstEventTimeout)
			c.Request = c.Request.WithContext(parent)
			cancel(nil)
			if timedOut {
				reason := "first_upstream_event_budget"
				if guardDelivery {
					reason = "first_delivery_budget"
				}
				RequestPolicy(c).AddEvent(PolicyEvent{ChannelID: state.channelID, Decision: PolicyDecision{Action: "timeout", Reason: reason, Source: "scheduler"}})
			}
		})
		if timedOut {
			return types.NewErrorWithStatusCode(fmt.Errorf("%w: no upstream event within the scheduler wait budget", context.DeadlineExceeded), SchedulerFirstEventTimeoutCode, http.StatusGatewayTimeout)
		}
		return apiErr
	}
	c.Set(schedulerUpstreamFinishedKey, finish)
	return finish
}

// Response handlers call this before settling the shared billing session.
// Stopping the timer here also closes the race between a timeout check and
// settlement: an expired attempt cannot settle before a successful fallback.
func FinalizeScheduledUpstream(c *gin.Context, apiErr *types.NewAPIError) *types.NewAPIError {
	value, exists := c.Get(schedulerUpstreamFinishedKey)
	if !exists {
		return apiErr
	}
	finish, ok := value.(func(*types.NewAPIError) *types.NewAPIError)
	if !ok {
		return apiErr
	}
	return finish(apiErr)
}

// ReleaseScheduledRequest also covers validation errors and panics before an
// attempt starts. A lease is always released once, independently of success.
func ReleaseScheduledRequest(c *gin.Context) {
	cancelPoolReservation(c)
	value, exists := c.Get(schedulerRequestContextKey)
	if !exists {
		return
	}
	state := value.(*schedulerRequestState)
	if state.lease != nil {
		state.lease.Release()
		state.lease = nil
	}
}

func BeginScheduledAttempt(c *gin.Context, channelID int, modelName string) {
	state := schedulerRequest(c)
	if !state.supported {
		return
	}
	if state.lease == nil {
		state.lease = TrackScheduledAttempt(channelID, modelName, RequestPolicy(c).SelectedGroup)
	}
	if state.migrationLastChannel > 0 && state.migrationLastChannel != channelID {
		state.migrationSwitches++
	}
	if state.migrationLastChannel != channelID {
		state.cacheStageStarted = time.Now()
		if lossy := lossyPrivateRequest(c); lossy != nil {
			lossy.repaired = false
		}
	}
	state.migrationLastChannel = channelID
	if state.cacheAttempts == nil {
		state.cacheAttempts = make(map[int]int)
	}
	state.cacheAttempts[channelID]++
	if state.cacheStarted.IsZero() {
		state.cacheStarted = RequestPolicy(c).StartedAt
	}
	if lossy := lossyPrivateRequest(c); lossy != nil {
		lossy.clientToolObserved = false
	}
	state.attemptAdmission = nil
	state.channelID, state.modelName, state.startedAt = channelID, modelName, time.Now()
	state.inputTokens, state.cacheTokens, state.attemptActive = 0, 0, true
	common.SetContextKey(c, constant.ContextKeyLocalCountTokens, false)
}

func FinishScheduledAttempt(c *gin.Context, info *relaycommon.RelayInfo, apiErr *types.NewAPIError) {
	value, exists := c.Get(schedulerRequestContextKey)
	if !exists {
		return
	}
	state := value.(*schedulerRequestState)
	if !state.attemptActive {
		return
	}
	state.attemptActive = false
	FinishConversationRecoveryAttempt(c, info, apiErr)
	defer ReleaseScheduledRequest(c)
	assessment := perfmetrics.AssessRelayOutcome(c.Request.Context(), info, apiErr)
	outcome := assessment.HealthOutcome
	if IsStandaloneSearch(c) {
		// Search capability failures must not evict a working chat account.
		// Keep capacity leases shared, but track endpoint cooldown separately.
		if apiErr != nil {
			state.excluded[state.channelID] = true
		}
		if c.Request.Context().Err() == nil {
			group := RequestPolicy(c).SelectedGroup
			if group == "" && info != nil {
				group = info.UsingGroup
			}
			observeStandaloneSearch(c, state.channelID, state.modelName, group, apiErr)
		}
		return
	}
	sample := channelscheduler.AttemptSample{
		Outcome:   &channelscheduler.UserOutcome{RequestID: c.GetString(common.RequestIdKey), Attempt: RequestPolicy(c).Attempts, HealthOutcome: string(assessment.HealthOutcome), UserOutcome: assessment.UserOutcome, Attribution: assessment.Attribution, Reason: assessment.Reason, ResponseStatus: assessment.ResponseStatus, EndReason: assessment.EndReason, FailureObservedAtMS: assessment.FailureObservedAtMS, TerminalObservedAtMS: assessment.TerminalObservedAtMS, TransportEndedAtMS: assessment.TransportEndedAtMS, CancellationObservedAtMS: assessment.CancellationObservedAtMS},
		ChannelID: state.channelID, Model: state.modelName,
		Group: RequestPolicy(c).SelectedGroup, RequestPath: c.Request.URL.Path,
		Success: outcome == perfmetrics.OutcomeSuccess, Ignored: outcome == perfmetrics.OutcomeIgnored,
		LatencyMS:   time.Since(state.startedAt).Milliseconds(),
		InputTokens: state.inputTokens, CacheReadTokens: state.cacheTokens, Reason: string(outcome),
	}
	if sample.Group == "" && info != nil {
		sample.Group = info.UsingGroup
	}
	if state.lease != nil {
		sample.Identity = state.lease.Identity
		sample.AdmissionEpoch = &state.lease.AdmissionEpoch
		// ProcessChannelError runs after this function has released the lease.
		// Keep its failure action tied to the completed attempt, not a retry.
		state.attemptAdmission = &schedulerAttemptAdmission{channelID: state.channelID, identity: state.lease.Identity, epoch: state.lease.AdmissionEpoch}
		sample.RecoveryProbe = state.lease.RecoveryProbe
		sample.RecoveryGeneration = state.lease.RecoveryGeneration
	}
	if info != nil && info.PerformanceInputTokensEstimated || common.GetContextKeyBool(c, constant.ContextKeyLocalCountTokens) {
		sample.InputTokens, sample.CacheReadTokens = 0, 0
	}
	if info != nil && info.FirstResponseTime.After(state.startedAt) {
		sample.HasTTFT = true
		sample.TTFTMS = info.FirstResponseTime.Sub(state.startedAt).Milliseconds()
	}
	if apiErr != nil && apiErr.GetErrorCode() == SchedulerFirstEventTimeoutCode {
		sample.Reason = "first_upstream_event_timeout"
	}
	if !sample.Success && state.affinityChannelID != state.channelID {
		state.excluded[state.channelID] = true
	}
	state.transientRetryChannel, state.transientRetryGroup = 0, ""
	transientFailure := scheduledTransientFailure(apiErr)
	if info != nil && info.StreamStatus != nil {
		stream := info.StreamStatus.OutcomeSnapshot()
		if stream.ProtocolFailure {
			// A delivery wrapper's 502 is not the original protocol cause.
			// In particular auth/schema failures must never become eligible for
			// revisiting the same lane merely because buffering hid that event.
			status := stream.ErrorStatus
			if status == 0 {
				status = http.StatusOK // SSE carried the error; require a known transient code.
			}
			transientFailure = scheduledTransientFailure(types.WithOpenAIError(types.OpenAIError{Code: stream.ErrorCode, Type: stream.ErrorType}, status))
		}
		if stream.DownstreamWriteFailed || stream.Response == relaycommon.ResponseOutcomeCancelled ||
			stream.Response == relaycommon.ResponseOutcomeIncomplete ||
			(stream.EndCanceled && !stream.ProtocolFailure && (apiErr == nil || apiErr.GetErrorCode() != SchedulerFirstEventTimeoutCode)) {
			transientFailure = false
		}
		sample.DeliveryFailure = outcome == perfmetrics.OutcomeFailure && info.IsStream &&
			(c.Writer.Written() || state.bufferWindowStarted) && !stream.DownstreamWriteFailed &&
			(stream.ProtocolFailure || stream.EndReason == relaycommon.StreamEndReasonScannerErr ||
				stream.EndReason == relaycommon.StreamEndReasonTimeout || stream.EndReason == relaycommon.StreamEndReasonEOF ||
				(stream.EndReason == relaycommon.StreamEndReasonDone && stream.Response != relaycommon.ResponseOutcomeCompleted))
	}
	state.bufferStateRetry = false
	if sample.DeliveryFailure && state.bufferWindowStarted && !c.Writer.Written() &&
		state.sameStateRetrySafe && (!state.replayable || RequestPolicy(c).SessionMode == "strict") &&
		!state.sameChannelRetryUsed && transientFailure && sample.Identity != "" &&
		c.Request.Context().Err() == nil && !GetChannelConstraints(c).SuppressesRetry() &&
		RequestPolicy(c).Attempts < 2 {
		state.bufferStateRetry, state.bufferRetryIdentity = true, sample.Identity
		state.transientRetryChannel, state.transientRetryGroup = state.channelID, sample.Group
	}
	if !sample.Success && state.replayable && !state.retryUnsafeObserved && state.ownershipReason == "" &&
		state.affinityChannelID == 0 && !state.lastResortAttempt &&
		!state.sameChannelRetryUsed && c.Request.Context().Err() == nil && !c.Writer.Written() &&
		RequestPolicy(c).SessionMode != "strict" && !ShouldSkipRetryAfterChannelAffinityFailure(c) && !GetChannelConstraints(c).SuppressesRetry() &&
		transientFailure {
		state.transientRetryChannel, state.transientRetryGroup = state.channelID, sample.Group
	}
	// Only a confirmed upstream/transport failure breaks a movable session.
	// A cancellation alone neither punishes nor silently rebinds the channel.
	preserveBinding := perfmetrics.IsStorageQuotaFailure(apiErr) || state.storageFailover || state.qualityMigration
	if outcome == perfmetrics.OutcomeFailure && !preserveBinding && !IsConversationRecoveryRetry(c) &&
		(lossyPrivateRequest(c) == nil || !lossyPrivateRequest(c).active) && state.replayable && !state.retryUnsafeObserved && state.ownershipReason == "" &&
		state.affinityChannelID == 0 && RequestPolicy(c).SessionMode != "strict" {
		if ClearCurrentChannelAffinityCache(c) {
			state.bindingState = "binding_cleared_after_failure"
			RequestPolicy(c).AddEvent(PolicyEvent{ChannelID: state.channelID, Model: state.modelName, Decision: PolicyDecision{Action: "unbind", Reason: "upstream_failure_binding_cleared", Source: "scheduler"}})
		}
	}
	finishPoolAttempt(c, sample)
	ObserveScheduledAttempt(sample)
}

// Observe usage without changing the quota quantities or relying on a session
// rule being matched. Anthropic input excludes both cache reads and writes.
func observeScheduledUsage(c *gin.Context, usage *dto.Usage, rateMode string) {
	value, exists := c.Get(schedulerRequestContextKey)
	if !exists || usage == nil || usage.UsageSource == "estimated" || common.GetContextKeyBool(c, constant.ContextKeyLocalCountTokens) {
		return
	}
	state := value.(*schedulerRequestState)
	if !state.attemptActive {
		return
	}
	_, cached, alternateCached := usageCacheSignals(usage)
	cached = min(int64(math.MaxInt32), max(0, cached, alternateCached))
	prompt := int64(min(math.MaxInt32, max(0, usagePromptTokens(usage))))
	if usage.UsageSemantic == "anthropic" || (usage.UsageSemantic == "" && rateMode == cacheTokenRateModeCachedOverPromptPlusCached) {
		created := int64(min(math.MaxInt32, usage.PromptTokensDetails.CacheCreationTokensTotal()))
		splitCreated := int64(min(math.MaxInt32, max(0, usage.ClaudeCacheCreation5mTokens))) + int64(min(math.MaxInt32, max(0, usage.ClaudeCacheCreation1hTokens)))
		prompt = min(int64(math.MaxInt32), prompt+cached+max(created, splitCreated))
	}
	if p := poolRequestFor(c); p != nil && p.strict() {
		// These two counters are a paired measurement for the scheduler.
		// Usage used by billing and the delivery outcome are independent.
		state.inputTokens, state.cacheTokens = 0, 0
		r := p.cacheReading
		if r.attempt == nil || r.attempt != p.attempt || r.input != prompt || r.cached != cached {
			return
		}
	}
	state.inputTokens, state.cacheTokens = prompt, min(cached, prompt)
}

// Candidate discovery reuses the existing ability and channel lookups, so
// model/group permissions and disabled/deleted channels remain authoritative.
func selectScheduledRequestChannel(c *gin.Context, retry *RetryParam) (*model.Channel, string, *ChannelSelectError) {
	state := schedulerRequest(c)
	prepareLossyPrivateState(c, retry.ModelName, retry.TokenGroup)
	if state.cacheRetryChannel > 0 || state.repairChannel > 0 {
		id, group, reason := state.cacheRetryChannel, state.cacheRetryGroup, "cache_owner_retry"
		if state.repairChannel > 0 {
			id, group, reason = state.repairChannel, state.repairGroup, "private_state_repaired_same_channel"
		}
		state.cacheRetryChannel, state.repairChannel = 0, 0
		channel, err := model.CacheGetChannel(id)
		if err == nil && channel != nil {
			if lease, _ := acquireCacheOwner(c, channel, retry.ModelName, group); lease != nil {
				state.lease = lease
				delete(state.excluded, id)
				if lossy := lossyPrivateRequest(c); lossy != nil && lossy.active {
					lossy.selected, lossy.selectedChannel, lossy.selectedIdentity = true, id, lease.Identity
				}
				recordScheduledSelection(c, channel, retry.ModelName, group, reason, lease, nil, "cache_affinity")
				return channel, group, nil
			}
		}
		if c.Request.Context().Err() != nil {
			return nil, group, &ChannelSelectError{StatusCode: 499, Message: "request_context_done"}
		}
		if lossy := lossyPrivateRequest(c); lossy != nil && !lossy.active {
			_ = activateLossyPrivateFallback(c, id)
		}
		state.excluded[id] = true
	}

	if lossy := lossyPrivateRequest(c); lossy != nil {
		if lossy.active && lossy.selected {
			state.excluded[lossy.selectedChannel] = true
			lossy.selected = false
			state.affinityChannelID, state.affinityGroup = 0, ""
			state.affinityFallback, state.affinityFallbackUsed = false, false
		}
		if !state.storageFailover && !lossy.active && retry.GetRetry() > ChannelAffinityRetryLimit(c) && state.affinityChannelID > 0 {
			_ = activateLossyPrivateFallback(c, state.affinityChannelID)
		}
	}
	if state.modelName == "" {
		state.modelName = retry.ModelName
	}
	if retry.GetRetry() > 0 && ScheduledRequestHasHostedTool(c) && !state.sameStateRetrySafe && !state.bufferStateRetry {
		return nil, retry.TokenGroup, &ChannelSelectError{StatusCode: http.StatusServiceUnavailable, Message: "hosted_tool_retry_unavailable"}
	}
	if retry.GetRetry() > 0 && state.bufferStateRetry && LossyPrivateFallbackAvailable(c) {
		_ = activateLossyPrivateFallback(c, state.affinityChannelID)
	}
	if retry.GetRetry() > 0 && state.bufferStateRetry {
		return selectBufferedStateRetry(c, retry)
	}
	// The original owner gets its frozen same-channel retry budget. Portable
	// requests may then use the ordinary bounded fallback pool; stateful ones
	// never enter it. A deterministic account failure can enter it immediately.
	if retry.GetRetry() > 0 && state.affinityChannelID > 0 && retry.GetRetry() > ChannelAffinityRetryLimit(c) {
		if !affinityFallbackAllowed(c) {
			return nil, state.affinityGroup, &ChannelSelectError{StatusCode: http.StatusServiceUnavailable, Message: "affinity_retry_unavailable"}
		}
		state.affinityFallback = true
	}
	if retry.GetRetry() > 0 && state.affinityChannelID > 0 && !state.affinityFallback && !state.affinityFallbackUsed {
		channel, err := model.CacheGetChannel(state.affinityChannelID)
		if err != nil || channel == nil || channel.Status != common.ChannelStatusEnabled || model.IsChannelQuarantined(channel.Id) {
			if !affinityFallbackAllowed(c) {
				return nil, state.affinityGroup, &ChannelSelectError{StatusCode: http.StatusServiceUnavailable, Message: "affinity_channel_unavailable"}
			}
			state.affinityFallback = true
		} else {
			constraints := GetChannelConstraints(c)
			if constraints.SuppressesRetry() || !model.IsChannelEnabledForGroupModel(state.affinityGroup, retry.ModelName, channel.Id) {
				return nil, state.affinityGroup, &ChannelSelectError{StatusCode: http.StatusServiceUnavailable, Message: "affinity_channel_unavailable"}
			}
			if ok, _ := model.ChannelSatisfiesFilters(channel, retry.ModelName, constraints.Filters); !ok {
				return nil, state.affinityGroup, &ChannelSelectError{StatusCode: http.StatusServiceUnavailable, Message: "affinity_channel_unavailable"}
			}
			lease, _ := AcquireScheduledCandidate(channel, retry.ModelName, true, state.affinityGroup)
			if lease == nil {
				if !affinityFallbackAllowed(c) {
					return nil, state.affinityGroup, &ChannelSelectError{StatusCode: http.StatusServiceUnavailable, Message: "affinity_channel_unavailable"}
				}
				state.affinityFallback = true
			} else {
				state.lease = lease
				state.bindingState = "binding_retry_same_channel"
				if retry.TokenGroup == "auto" {
					common.SetContextKey(c, constant.ContextKeyAutoGroup, state.affinityGroup)
				}
				MarkChannelAffinityUsed(c, state.affinityGroup, state.affinityChannelID)
				recordScheduledSelection(c, channel, retry.ModelName, state.affinityGroup, "affinity_retry_same_channel", lease, nil, "affinity_retry")
				return channel, state.affinityGroup, nil
			}
		}
	}
	if state.affinityFallback || state.affinityFallbackUsed {
		if !affinityFallbackAllowed(c) || state.affinityFallbackAttempts >= ChannelSchedulerMaxAttempts() {
			return nil, state.affinityGroup, &ChannelSelectError{StatusCode: http.StatusServiceUnavailable, Message: "affinity_retry_unavailable"}
		}
		if state.excluded == nil {
			state.excluded = make(map[int]bool)
		}
		// This exclusion is request-local. Keep the stored binding until an
		// eligible replacement has actually been acquired.
		state.excluded[state.affinityChannelID] = true
	}
	constraints := GetChannelConstraints(c)
	groups := []string{retry.TokenGroup}
	if retry.TokenGroup == "auto" {
		groups = GetRequestAutoGroups(c, common.GetContextKeyString(c, constant.ContextKeyUserGroup))
		if retry.GetRetry() > 0 && !common.GetContextKeyBool(c, constant.ContextKeyTokenCrossGroupRetry) {
			groups = []string{common.GetContextKeyString(c, constant.ContextKeyAutoGroup)}
		}
	}
	affinityID, affinityGroup := 0, ""
	var affinityChannel *model.Channel
	if retry.GetRetry() == 0 {
		preferredID, found := GetPreferredChannelByAffinity(c, retry.ModelName, retry.TokenGroup)
		if recovery := conversationRecoveryRequestFor(c); recovery != nil && (recovery.attempt.Recovery || recovery.attempt.Reconstructed) {
			// Populate the existing session rule metadata above so only a successful
			// winner rebinds it. The reconstructed body has no old private owner.
			preferredID, found = recovery.attempt.PreferredChannel, recovery.attempt.PreferredChannel > 0 && !recovery.attempt.Recovery
			RequestPolicy(c).SessionMode, RequestPolicy(c).SessionModeSource = "prefer", "conversation_recovery"
			c.Set(ginKeyChannelAffinitySkipRetry, false)
		}
		if lossy := lossyPrivateRequest(c); lossy != nil && !lossy.active {
			unavailable := ResponseStateOwnershipConflict(c) || c.GetBool(responseStateIdentityChangedKey)
			if found {
				channel, err := model.CacheGetChannel(preferredID)
				if err != nil || channel == nil || channel.Status != common.ChannelStatusEnabled || model.IsChannelQuarantined(preferredID) {
					unavailable = true
				} else {
					percent, health, registered := channelSchedulerEngine.NewSessionAdmission(preferredID, schedulerHealthModel(channel, retry.ModelName), retry.TokenGroup)
					unavailable = unavailable || registered && (percent == 0 || health == "open" || health == "half_open")
					for _, view := range channelSchedulerEngine.Snapshot().Channels {
						if view.ID == preferredID && (view.Policy.Mode == "drain" || view.Policy.Mode == "paused") {
							unavailable = true
						}
					}
				}
			}
			if request := conversationRecoveryRequestFor(c); request != nil && request.attempt.Migration && request.attempt.Recovery {
				unavailable = true
			}
			preserveOriginal := lossy.preserveChannel > 0 && found && preferredID == lossy.preserveChannel && !unavailable
			if (lossy.continuation || unavailable) && !preserveOriginal {
				_ = activateLossyPrivateFallback(c, preferredID)
			}
		}
		if lossy := lossyPrivateRequest(c); lossy != nil && lossy.active {
			preferredID, found = lossy.preferred, lossy.preferred > 0 && !state.excluded[lossy.preferred]
			RequestPolicy(c).SessionMode, RequestPolicy(c).SessionModeSource = "prefer", "lossy_private_state"
		}
		if c.GetBool(responseStateIdentityChangedKey) {
			return nil, retry.TokenGroup, &ChannelSelectError{StatusCode: http.StatusConflict, Message: "upstream_state_owner_identity_changed"}
		}
		if ResponseStateOwnershipConflict(c) {
			if storageErr := largeFallbackError(c); storageErr != nil {
				return nil, retry.TokenGroup, storageErr
			}
			state.replayable = false
			state.ownershipReason = "upstream_state_owner_conflict"
			recordScheduledSelection(c, nil, retry.ModelName, retry.TokenGroup, "upstream_state_owner_conflict", nil, nil, "responses_state")
			return nil, retry.TokenGroup, &ChannelSelectError{StatusCode: http.StatusConflict, Message: "upstream_state_owner_conflict"}
		}
		if found {
			state.bindingState = "binding_found"
			preferred, err := model.CacheGetChannel(preferredID)
			rejection := "channel_unavailable"
			if err == nil && preferred != nil && preferred.Status == common.ChannelStatusEnabled && !model.IsChannelQuarantined(preferredID) {
				if ok, kind := model.ChannelSatisfiesFilters(preferred, retry.ModelName, constraints.Filters); ok {
					rejection = "model_group_incompatible"
					for _, group := range groups {
						if model.IsChannelEnabledForGroupModel(group, retry.ModelName, preferredID) {
							affinityID, affinityGroup, affinityChannel = preferredID, group, preferred
							break
						}
					}
				} else {
					rejection = "filter_" + string(kind)
				}
			}
			if affinityID > 0 {
				state.affinityChannelID, state.affinityGroup = affinityID, affinityGroup
			}
			if affinityID == 0 && state.replayable && state.ownershipReason == "" {
				RequestPolicy(c).SessionMode, RequestPolicy(c).SessionModeSource = "prefer", "binding_unavailable_migration"
				c.Set(ginKeyChannelAffinitySkipRetry, false)
			}
			if affinityID == 0 {
				state.bindingState = "binding_unavailable"
				recordScheduledSelection(c, nil, retry.ModelName, retry.TokenGroup, "affinity_rejected", nil, []channelscheduler.CandidateDecision{{ChannelID: preferredID, Model: retry.ModelName, Group: retry.TokenGroup, Reason: rejection}}, "affinity")
				if state.ownershipReason != "" || state.replayReason == "opaque_context_request" || RequestPolicy(c).SessionMode == "strict" {
					return nil, "", &ChannelSelectError{StatusCode: http.StatusServiceUnavailable, Message: "strict_session_binding_unavailable"}
				}
				if lossy := lossyPrivateRequest(c); lossy == nil || !lossy.active {
					ClearCurrentChannelAffinityCache(c)
				}
			}
		} else if RequestPolicy(c).RuleName != "" {
			state.bindingState = "binding_miss"
		}
	}
	if state.ownershipReason != "" && affinityID == 0 {
		if poolRequestFor(c) != nil {
			return nil, "", &ChannelSelectError{StatusCode: http.StatusConflict, Message: "unsafe_continuation"}
		}
		if !strings.HasPrefix(state.ownershipReason, "upstream_state_") {
			return nil, "", &ChannelSelectError{StatusCode: http.StatusBadRequest, Message: "scheduler_request_not_inspectable"}
		}
		// A cache miss is not proof that the provider cannot resolve a client
		// reference (including references created before this gateway started).
		// Make one ordinary placement with the original request, never synthesize
		// missing context and never replay it to another account after failure.
		state.replayReason = "unresolved_state_passthrough"
		RequestPolicy(c).AddEvent(PolicyEvent{Decision: PolicyDecision{Action: "binding", Reason: "state_owner_unknown_preserved", Source: "responses_state"}})
	}
	if lossy := lossyPrivateRequest(c); lossy != nil && lossy.active && affinityID > 0 {
		if lease, reason := acquireCacheOwner(c, affinityChannel, retry.ModelName, affinityGroup); lease != nil {
			state.lease = lease
			lossy.selected = true
			lossy.selectedIdentity = lease.Identity
			lossy.selectedChannel = affinityID
			state.bindingState = "lossy_winner_retained"
			MarkChannelAffinityUsed(c, affinityGroup, affinityID)
			recordScheduledSelection(c, affinityChannel, retry.ModelName, affinityGroup, reason, lease, nil, "lossy_private_state")
			return affinityChannel, affinityGroup, nil
		}
		affinityID, affinityGroup, affinityChannel = 0, "", nil
		state.affinityChannelID, state.affinityGroup = 0, ""
	}
	if recovery := conversationRecoveryRequestFor(c); recovery != nil && recovery.attempt.Reconstructed && !recovery.attempt.Recovery && affinityID > 0 {
		// Keep a successfully migrated conversation with its winner while it
		// remains eligible. Economic preference must not immediately undo the
		// migration merely because the old failing provider is cheaper.
		if lease, reason := acquireCacheOwner(c, affinityChannel, retry.ModelName, affinityGroup); lease != nil {
			state.lease = lease
			state.bindingState = "recovery_winner_retained"
			if retry.TokenGroup == "auto" {
				common.SetContextKey(c, constant.ContextKeyAutoGroup, affinityGroup)
			}
			MarkChannelAffinityUsed(c, affinityGroup, affinityID)
			recordScheduledSelection(c, affinityChannel, retry.ModelName, affinityGroup, reason, lease, nil, "conversation_recovery")
			return affinityChannel, affinityGroup, nil
		}
		state.affinityChannelID, state.affinityGroup = 0, ""
		affinityID, affinityGroup, affinityChannel = 0, "", nil
	}
	// Strict existing sessions and requests carrying upstream state stay with
	// their actual owner. A new strict session still takes economic placement.
	if affinityID > 0 && affinityChannel != nil && RequestPolicy(c).SessionMode == "strict" &&
		state.ownershipReason == "" && state.replayable && state.replayReason != "opaque_context_request" {
		percent, health, found := channelSchedulerEngine.NewSessionAdmission(affinityID, schedulerHealthModel(affinityChannel, retry.ModelName), affinityGroup)
		if found && (percent == 0 || health == "open" || health == "half_open") {
			// Explicit strict rules keep healthy owners, but a portable request can
			// rebuild on a healthy provider after its owner leaves the pool.
			state.affinityFallback = true
			RequestPolicy(c).SessionMode = "prefer"
			RequestPolicy(c).SessionModeSource = "scheduler_soft_exit"
			c.Set(ginKeyChannelAffinitySkipRetry, false)
		}
	}
	if affinityID > 0 {
		if candidate := acquireQualityMigration(c, affinityID, retry.ModelName, affinityGroup); candidate != nil {
			if retry.TokenGroup == "auto" {
				common.SetContextKey(c, constant.ContextKeyAutoGroup, affinityGroup)
			}
			return candidate, affinityGroup, nil
		}
		preserveProviderState := state.ownershipReason != "" || state.replayReason == "opaque_context_request" || RequestPolicy(c).SessionModeSource == "responses_state"
		var lease *channelscheduler.Lease
		var reason string
		if preserveProviderState {
			lease, reason = acquireCacheOwner(c, affinityChannel, retry.ModelName, affinityGroup)
		} else {
			lease, reason = acquireCacheOwner(c, affinityChannel, retry.ModelName, affinityGroup)
		}
		if lease == nil && state.replayable && state.ownershipReason == "" {
			state.excluded[affinityID] = true
			RequestPolicy(c).SessionMode, RequestPolicy(c).SessionModeSource = "prefer", "binding_unavailable_migration"
			state.affinityChannelID, state.affinityGroup = 0, ""
			affinityID, affinityGroup, affinityChannel = 0, "", nil
		}
		if lease == nil && affinityID > 0 && reason == "cache_owner_capacity_timeout" && LossyPrivateFallbackAvailable(c) {
			if activateLossyPrivateFallback(c, affinityID) {
				state.excluded[affinityID] = true
				lossyPrivateRequest(c).preferred = 0
				return selectScheduledRequestChannel(c, retry)
			}
		}
		if lease == nil && affinityID > 0 {
			state.bindingState = "binding_unavailable"
			recordScheduledSelection(c, nil, retry.ModelName, affinityGroup, reason, nil, []channelscheduler.CandidateDecision{{ChannelID: affinityID, Name: affinityChannel.Name, Model: retry.ModelName, Group: affinityGroup, Reason: reason}}, "affinity")
			return nil, "", &ChannelSelectError{StatusCode: http.StatusServiceUnavailable, Message: "scheduler_bound_channel_unavailable"}
		}
		if lease != nil {
			state.lease = lease
			state.bindingState = "binding_used"
			state.affinityChannelID, state.affinityGroup = affinityID, affinityGroup
			if retry.TokenGroup == "auto" {
				common.SetContextKey(c, constant.ContextKeyAutoGroup, affinityGroup)
			}
			MarkChannelAffinityUsed(c, affinityGroup, affinityID)
			recordScheduledSelection(c, affinityChannel, retry.ModelName, affinityGroup, reason, lease, nil, "affinity")
			return affinityChannel, affinityGroup, nil
		}
	}
	if affinityID > 0 && len(groups) > 1 {
		ordered := []string{affinityGroup}
		for _, group := range groups {
			if group != affinityGroup {
				ordered = append(ordered, group)
			}
		}
		groups = ordered
	}
	initial := retry.GetRetry() == 0 && affinityID == 0 && state.affinityChannelID == 0 && len(state.excluded) == 0 &&
		(state.bindingState == "not_matched" || state.bindingState == "binding_miss") && state.ownershipReason == "" && !IsStandaloneSearch(c)
	if recovery := conversationRecoveryRequestFor(c); recovery != nil {
		initial = initial && !recovery.attempt.Recovery && !recovery.attempt.Reconstructed
	}
	if lossy := lossyPrivateRequest(c); lossy != nil {
		initial = initial && !lossy.active && !lossy.continuation
	}
	p := poolRequestFor(c)
	if p != nil {
		p.initial = initial && state.replayable && RequestPolicy(c).SessionMode != "strict" && !constraints.SuppressesRetry() && c.GetString("expected_task_plugin_key") == ""
		if _, pinned, _ := constraints.ResolvedPin(); pinned {
			p.initial = false
		}
	}
	if !state.highCacheDecided {
		state.highCacheDecided = true
		active := false
		if p != nil && p.initial && (p.text || p.strict()) {
			if cfg, ok := p.current(); ok && p.mode(cfg) == "active" {
				plan := p.plan()
				active = plan != nil && plan.Version == cfg.RoutingVersion
			}
		}
		state.highCacheRoute = initial && !active && channelSchedulerEngine.DrawHighCacheRoute()
	}
	abilities := model.GetAllEnableAbilities()
	var revisitCandidate *model.Channel
	revisitGroup := ""
	for _, group := range groups {
		candidates := []*model.Channel{}
		exclusions := []channelscheduler.CandidateDecision{}
		names := []string{retry.ModelName}
		if normalized := ratio_setting.RoutingMatchModelName(retry.ModelName); normalized != "" && normalized != retry.ModelName {
			names = append(names, normalized)
		}
		seen := make(map[int]bool)
		for _, name := range names {
			for _, ability := range abilities {
				if ability.Group != group || ability.Model != name || seen[ability.ChannelId] {
					continue
				}
				seen[ability.ChannelId] = true
				channel, err := model.CacheGetChannel(ability.ChannelId)
				candidate := channelscheduler.CandidateDecision{ChannelID: ability.ChannelId, Model: retry.ModelName, Group: group}
				switch {
				case err != nil || channel == nil:
					candidate.Reason = "channel_unavailable"
				case !poolChannelAllowed(c, retry.ModelName, group, channel, false):
					candidate.Reason = "pool_excluded"
				case model.IsChannelQuarantined(channel.Id):
					candidate.Name = channel.Name
					candidate.Reason = "quarantined"
				case channel.Status != common.ChannelStatusEnabled:
					candidate.Name = channel.Name
					candidate.Reason = "disabled"
				default:
					candidate.Name = channel.Name
					if ok, kind := model.ChannelSatisfiesFilters(channel, retry.ModelName, constraints.Filters); !ok {
						candidate.Reason = "filter_" + string(kind)
					} else if IsStandaloneSearch(c) && standaloneSearchCoolingDown(channel, retry.ModelName, group) {
						candidate.Reason = "search_endpoint_cooldown"
					} else {
						candidates = append(candidates, channel)
						continue
					}
				}
				if len(exclusions) < 64 {
					exclusions = append(exclusions, candidate)
				}
			}
			if len(candidates) > 0 {
				break
			}
		}
		// Explain registered channels missing from the permitted ability set too.
		// This read is metadata only; it neither creates metrics nor broadens routing.
		if channelSchedulerEngine != nil {
			for _, id := range channelSchedulerEngine.ChannelIDs() {
				if seen[id] || len(exclusions) >= 64 {
					continue
				}
				channel, err := model.CacheGetChannel(id)
				if err != nil || channel == nil {
					continue
				}
				reason := "model_group_incompatible"
				switch {
				case model.IsChannelQuarantined(id):
					reason = "quarantined"
				case channel.Status != common.ChannelStatusEnabled:
					reason = "disabled"
				case !slices.Contains(strings.Split(channel.Group, ","), group):
					reason = "group_incompatible"
				case !slices.Contains(channel.GetModels(), schedulerHealthModel(channel, retry.ModelName)):
					reason = "model_incompatible"
				default:
					reason = "ability_unavailable"
				}
				exclusions = append(exclusions, channelscheduler.CandidateDecision{ChannelID: id, Name: channel.Name, Model: retry.ModelName, Group: group, Reason: reason})
			}
		}
		preferred := 0
		if retry.GetRetry() > 0 && !state.affinityFallback && !state.affinityFallbackUsed && !state.sameChannelRetryUsed && state.transientRetryGroup == group {
			for _, candidate := range candidates {
				if candidate.Id == state.transientRetryChannel {
					revisitCandidate, revisitGroup = candidate, group
					break
				}
			}
		}
		if affinityGroup == group {
			preferred = affinityID
		}
		channel, lease, reason, trace := selectPoolRoute(p, candidates, retry.ModelName, state.excluded, preferred, state.highCacheRoute && retry.GetRetry() == 0, group)
		if state.storageFailover && lease != nil && (reason == "last_resort_unhealthy" || channel == nil || state.excluded[channel.Id]) {
			lease.Release()
			continue
		}
		if lossy := lossyPrivateRequest(c); lossy != nil && lossy.active && reason == "last_resort_unhealthy" && lease != nil {
			lease.Release()
			continue
		}
		if recovery := conversationRecoveryRequestFor(c); recovery != nil && (recovery.attempt.Recovery || recovery.attempt.HealthyOnly) && reason == "last_resort_unhealthy" && lease != nil {
			lease.Release()
			recordScheduledSelection(c, nil, retry.ModelName, group, "recovery_no_healthy_alternative", nil, exclusions, "downstream_retry", trace)
			continue
		}
		if channel == nil || lease == nil {
			recordScheduledSelection(c, nil, retry.ModelName, group, reason, lease, exclusions, "economic", trace)
			continue
		}
		state.lease = lease
		// A last-resort attempt exhausts this account for the request; its
		// failure must not create a transient revisit that ignores exclusions.
		state.lastResortAttempt = reason == "last_resort_unhealthy"
		if retry.TokenGroup == "auto" {
			common.SetContextKey(c, constant.ContextKeyAutoGroup, group)
		}
		if channel.Id == affinityID {
			state.bindingState = "binding_used"
			state.affinityChannelID, state.affinityGroup = affinityID, group
			MarkChannelAffinityUsed(c, group, channel.Id)
		} else if affinityID > 0 {
			state.bindingState = "binding_replaced"
			for _, candidate := range trace.Candidates {
				if candidate.ChannelID == affinityID && (candidate.Reason == "soft_auto_drain" || candidate.Reason == "circuit_open" || candidate.Reason == "soft_admission_reduced") {
					state.affinityFallback = true
					break
				}
			}
		}
		source := "economic"
		if strings.HasPrefix(reason, "v7_") {
			source = "v7"
		}
		if strings.HasPrefix(reason, "high_cache_") {
			source = "high_cache_pool"
		}
		if reason == "last_resort_unhealthy" {
			source = "last_resort"
			if state.excluded == nil {
				state.excluded = make(map[int]bool)
			}
			state.excluded[channel.Id] = true
		}
		if channel.Id == affinityID && reason != "last_resort_unhealthy" {
			source = "affinity"
		}
		if state.affinityFallback || state.affinityFallbackUsed {
			state.affinityFallback, state.affinityFallbackUsed = false, true
			state.affinityFallbackAttempts++
			state.excluded[channel.Id] = true
			state.bindingState = "binding_fallback"
			source = "affinity_fallback"
		}
		if lossy := lossyPrivateRequest(c); lossy != nil && state.storageFailover && !lossy.active {
			// Record only a completed winner, with its actual admission identity.
			lossy.preserveChannel, lossy.preserveGroup, lossy.preserveIdentity = channel.Id, group, lease.Identity
		}
		if lossy := lossyPrivateRequest(c); lossy != nil && lossy.active {
			lossy.selected = true
			lossy.selectedIdentity = lease.Identity
			lossy.selectedChannel = channel.Id
			source = "lossy_private_state"
			state.bindingState = "lossy_fallback"
		}
		recordScheduledSelection(c, channel, retry.ModelName, group, reason, lease, exclusions, source)
		return channel, group, nil
	}
	// One bounded revisit can recover a transient single-lane failure. All
	// unused candidates across permitted groups were considered first, and
	// reacquisition still enforces circuit, capacity and operator policies.
	if revisitCandidate != nil && !state.affinityFallback && !state.affinityFallbackUsed && state.replayable && state.ownershipReason == "" &&
		!state.sameChannelRetryUsed && c.Request.Context().Err() == nil && !c.Writer.Written() &&
		RequestPolicy(c).SessionMode != "strict" && !ShouldSkipRetryAfterChannelAffinityFailure(c) && !constraints.SuppressesRetry() &&
		RequestPolicy(c).Attempts < ScheduledAttemptLimit(c) {
		channel, lease, _, trace := selectScheduledChannelWithDecision([]*model.Channel{revisitCandidate}, retry.ModelName, nil, 0, revisitGroup)
		if channel != nil && lease != nil {
			state.sameChannelRetryUsed, state.lease = true, lease
			if retry.TokenGroup == "auto" {
				common.SetContextKey(c, constant.ContextKeyAutoGroup, revisitGroup)
			}
			recordScheduledSelection(c, channel, retry.ModelName, revisitGroup, "transient_same_channel_retry", lease, nil, "transient_retry", trace)
			return channel, revisitGroup, nil
		}
	}
	return nil, "", &ChannelSelectError{StatusCode: http.StatusServiceUnavailable, Message: "scheduler_no_healthy_capacity"}
}

// Enrich the atomic selector snapshot with observed request constraints. The
// same bounded explanation is stored in scheduler history and request logs.
func recordScheduledSelection(c *gin.Context, channel *model.Channel, modelName, group, reason string, lease *channelscheduler.Lease, exclusions []channelscheduler.CandidateDecision, source string, traces ...*channelscheduler.SelectionDecision) {
	state := schedulerRequest(c)
	decision := &channelscheduler.SelectionDecision{}
	if len(traces) > 0 && traces[0] != nil {
		decision = traces[0]
	}
	if lease != nil {
		if trace := lease.Decision(); trace != nil {
			decision = trace
		}
	}
	if p := poolRequestFor(c); p != nil {
		p.selection, p.source = reason, source
	}
	decision.RequestID = c.GetString(common.RequestIdKey)
	decision.Attempt = RequestPolicy(c).Attempts + 1
	decision.SelectionSource = source
	decision.Replayable = state.replayable && RequestPolicy(c).SessionMode != "strict"
	decision.ReplayReason = state.replayReason
	decision.InputReplayable = state.replayable
	decision.InputReplayReason = state.replayReason
	decision.OwnershipReason = state.ownershipReason
	decision.SessionMode = RequestPolicy(c).SessionMode
	decision.SessionModeSource = RequestPolicy(c).SessionModeSource
	if RequestPolicy(c).SessionMode == "strict" {
		decision.ReplayReason = "strict_session"
	}
	decision.BindingState = state.bindingState
	for _, excluded := range exclusions {
		if len(decision.Candidates) >= 64 {
			decision.Truncated = true
			break
		}
		decision.Candidates = append(decision.Candidates, excluded)
	}
	id := 0
	if channel != nil {
		id = channel.Id
	}
	if channelSchedulerEngine != nil {
		channelSchedulerEngine.RecordDecision(id, modelName, group, reason, decision)
	}
	RequestPolicy(c).AddEvent(PolicyEvent{ChannelID: id, Group: group, Model: modelName, Routing: decision, Decision: PolicyDecision{Action: "select", Reason: reason, Source: "scheduler"}})
}

// Use authenticated identity as an affinity namespace; a shared gateway key
// still needs a stable, distinct session value from the outer gateway.
func scopedAffinityValue(c *gin.Context, value string) string {
	userID := common.GetContextKeyInt(c, constant.ContextKeyUserId)
	tokenID := common.GetContextKeyInt(c, constant.ContextKeyTokenId)
	if p := poolRequestFor(c); p != nil {
		return poolHash("affinity-v7", p.tenant.namespace, userID, tokenID, p.model, p.tenant.group, value)
	}
	if userID == 0 && tokenID == 0 {
		return value
	}
	return strings.Join([]string{"tenant", strconv.Itoa(userID), strconv.Itoa(tokenID), value}, ":")
}
