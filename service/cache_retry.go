package service

import (
	"time"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/model"
	channelscheduler "github.com/QuantumNous/new-api/pkg/channel_scheduler"
	perfmetrics "github.com/QuantumNous/new-api/pkg/perf_metrics"
	"github.com/QuantumNous/new-api/relaykit/types"
	"github.com/gin-gonic/gin"
)

const cacheRetryNormalBudget = 120 * time.Second
const cacheRetryExtendedBudget = 300 * time.Second
const cacheRetryMaxSwitches = 2

// Cache preservation does not override health, operator policy, credentials or
// model permissions. Canary percentages apply to new sessions, not this owner.
func cacheOwnerAvailable(c *gin.Context, id int, modelName, group string) bool {
	if id <= 0 || channelSchedulerEngine == nil {
		return false
	}
	if lossy := lossyPrivateRequest(c); lossy != nil && !lossy.active && lossy.preserveChannel == id {
		identity, found := responseStateCurrentChannelIdentity(id)
		if !found || identity == "" || identity != lossy.preserveIdentity {
			return false
		}
	}
	channel, err := model.CacheGetChannel(id)
	if err != nil || channel == nil || channel.Status != common.ChannelStatusEnabled || model.IsChannelQuarantined(id) || !model.IsChannelEnabledForGroupModel(group, modelName, id) {
		return false
	}
	if ok, _ := model.ChannelSatisfiesFilters(channel, modelName, GetChannelConstraints(c).Filters); !ok {
		return false
	}
	percent, health, registered := channelSchedulerEngine.NewSessionAdmission(id, schedulerHealthModel(channel, modelName), group)
	if registered && (percent == 0 || health == "open" || health == "half_open") {
		return false
	}
	for _, view := range channelSchedulerEngine.Snapshot().Channels {
		if view.ID == id && (view.Policy.Mode == "paused" || view.Policy.Mode == "drain" || view.Policy.Weight != nil && *view.Policy.Weight == 0) {
			return false
		}
	}
	return true
}

// Capacity waits are short, request-cancellable, and never hold a lease.
func acquireCacheOwner(c *gin.Context, channel *model.Channel, modelName, group string) (*channelscheduler.Lease, string) {
	deadline := time.Now().Add(3 * time.Second)
	for {
		if c.Request.Context().Err() != nil {
			return nil, "request_context_done"
		}
		if !cacheOwnerAvailable(c, channel.Id, modelName, group) {
			return nil, "cache_owner_unavailable"
		}
		lease, reason := AcquireScheduledCandidate(channel, modelName, true, group)
		if lease != nil || reason != "capacity_exhausted" {
			return lease, reason
		}
		if !time.Now().Before(deadline) {
			return nil, "cache_owner_capacity_timeout"
		}
		timer := time.NewTimer(100 * time.Millisecond)
		select {
		case <-c.Request.Context().Done():
			timer.Stop()
			return nil, "request_context_done"
		case <-timer.C:
		}
	}
}

func cacheRetryBudget(c *gin.Context) time.Duration {
	if schedulerRequest(c).cacheExtended {
		return cacheRetryExtendedBudget
	}
	return cacheRetryNormalBudget
}

func cacheRetryElapsed(c *gin.Context) time.Duration {
	started := schedulerRequest(c).cacheStarted
	if started.IsZero() {
		started = RequestPolicy(c).StartedAt
	}
	return time.Since(started)
}

func cacheRetryLimit(c *gin.Context) int {
	state := schedulerRequest(c)
	if state.cacheLimit == 0 {
		state.cacheLimit = ChannelAffinityMaxRetries
		if channelSchedulerEngine != nil {
			state.cacheLimit = max(1, channelSchedulerEngine.Config().AffinityRetryLimit)
		}
	}
	return state.cacheLimit
}

func cacheRetrySameAllowed(c *gin.Context) bool {
	state := schedulerRequest(c)
	count := state.cacheAttempts[state.channelID]
	if count == 0 {
		count = max(1, RequestPolicy(c).Attempts)
	}
	if count >= cacheRetryLimit(c)+1 {
		return false
	}
	// A slow owner gets one intact retry, not four more long waits.
	if count >= 2 && !state.cacheStageStarted.IsZero() && time.Since(state.cacheStageStarted) >= 60*time.Second {
		return false
	}
	window := time.Duration(max(1, ChannelSchedulerFirstEventTimeoutSeconds())) * time.Second
	estimated := 5 * time.Second
	if !state.startedAt.IsZero() {
		estimated = min(window, max(estimated, time.Since(state.startedAt)*3/2))
	}
	return cacheRetryBudget(c)-cacheRetryElapsed(c) >= window+estimated
}

func migrateCacheRetry(c *gin.Context, reason string) PolicyDecision {
	state := schedulerRequest(c)
	lossy := lossyPrivateRequest(c)
	if state.migrationSwitches >= cacheRetryMaxSwitches {
		return PolicyDecision{Action: "stop", Reason: "migration_switch_budget_exhausted", Source: "scheduler"}
	}
	window := time.Duration(max(1, ChannelSchedulerFirstEventTimeoutSeconds())) * time.Second
	if cacheRetryBudget(c)-cacheRetryElapsed(c) < window {
		return PolicyDecision{Action: "stop", Reason: "migration_time_budget_exhausted", Source: "scheduler"}
	}
	if !lossy.active && !activateLossyPrivateFallback(c, state.channelID) {
		return PolicyDecision{Action: "stop", Reason: "stateful_request", Source: "scheduler"}
	}
	state.cacheRetryChannel, state.repairChannel = 0, 0
	state.excluded[state.channelID] = true
	lossy.preferred = 0
	return PolicyDecision{Action: "retry", Reason: reason, Source: "scheduler"}
}

// Both original and replacement accounts use this policy. Counters are keyed
// by channel; request attempts, start time and excluded accounts never reset.
func decideCacheRetry(c *gin.Context, failure *types.NewAPIError, remaining int) PolicyDecision {
	state, lossy := schedulerRequest(c), lossyPrivateRequest(c)
	if remaining <= 0 {
		return PolicyDecision{Action: "stop", Reason: "attempt_budget_exhausted", Source: "scheduler"}
	}
	if cacheRetryElapsed(c) >= cacheRetryExtendedBudget {
		return PolicyDecision{Action: "stop", Reason: "migration_time_budget_exhausted", Source: "scheduler"}
	}
	if state.retryUnsafeObserved || lossy.unsafeObserved || !state.sameStateRetrySafe {
		return PolicyDecision{Action: "stop", Reason: "migration_action_not_replayable", Source: "scheduler"}
	}
	if GetChannelConstraints(c).SuppressesRetry() {
		return PolicyDecision{Action: "stop", Reason: "pinned_channel", Source: "channel_constraint"}
	}
	if perfmetrics.IsStorageQuotaFailure(failure) {
		return decideStorageRetry(c, failure, remaining)
	}
	cause := relayRetryFailureCause(c, failure)
	class := migrationFailureClass(cause)
	healthy := cacheOwnerAvailable(c, state.channelID, state.modelName, RequestPolicy(c).SelectedGroup)
	transient := beforeDeliveryMigrationFailure(c, failure) || scheduledTransientFailure(cause) || cause.GetErrorCode() == SchedulerFirstEventTimeoutCode
	window := time.Duration(max(1, ChannelSchedulerFirstEventTimeoutSeconds())) * time.Second
	if !state.cacheExtended && (transient || class != "" || providerLocalRetryFailure(cause)) &&
		(cacheRetryElapsed(c) >= 60*time.Second || !state.startedAt.IsZero() && time.Since(state.startedAt) >= 30*time.Second) && cacheRetryElapsed(c)+2*window > cacheRetryNormalBudget {
		state.cacheExtended = true
		RequestPolicy(c).AddEvent(PolicyEvent{Decision: PolicyDecision{Action: "observe", Reason: "cache_retry_budget_extended_300s", Source: "scheduler"}})
	}
	if cacheRetryElapsed(c) >= cacheRetryBudget(c) {
		return PolicyDecision{Action: "stop", Reason: "migration_time_budget_exhausted", Source: "scheduler"}
	}
	if class != "" {
		if cacheRetryBudget(c)-cacheRetryElapsed(c) < window {
			return PolicyDecision{Action: "stop", Reason: "migration_time_budget_exhausted", Source: "scheduler"}
		}
		if class == "private" && state.migrationSwitches >= cacheRetryMaxSwitches {
			return PolicyDecision{Action: "stop", Reason: "migration_switch_budget_exhausted", Source: "scheduler"}
		}
		if !lossy.repaired && repairMigrationFailure(c, failure, remaining) {
			return PolicyDecision{Action: "retry", Reason: "private_state_repaired", Source: "conversation_recovery"}
		}
		if lossy.repaired && class != "context" {
			return migrateCacheRetry(c, "context_repair_failed_migrate")
		}
		return PolicyDecision{Action: "stop", Reason: "non_retryable_error", Source: "upstream"}
	}
	if types.IsSkipRetryError(failure) || retryFailureIsRequestRejection(cause) {
		return PolicyDecision{Action: "stop", Reason: "non_retryable_error", Source: "upstream"}
	}
	if providerLocalRetryFailure(cause) {
		return migrateCacheRetry(c, "unavailable_binding_migrated")
	}
	if !transient {
		return PolicyDecision{Action: "stop", Reason: "non_retryable_error", Source: "upstream"}
	}
	if healthy && cacheRetrySameAllowed(c) {
		state.cacheRetryChannel = state.channelID
		state.cacheRetryGroup = RequestPolicy(c).SelectedGroup
		delete(state.excluded, state.channelID)
		return PolicyDecision{Action: "retry", Reason: "cache_owner_retry", Source: "channel_affinity"}
	}
	return migrateCacheRetry(c, "cache_owner_exhausted_migrate")
}
