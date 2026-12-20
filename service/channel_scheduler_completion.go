package service

import "github.com/gin-gonic/gin"

// The relay may extend its delivery guard only for requests whose upstream
// work can still be retried safely before delivery. It never authorizes replay.
const SchedulerCompletionGuardContextKey = "scheduler_completion_guard_eligible"

func prepareScheduledCompletionGuard(c *gin.Context) {
	state := schedulerRequest(c)
	c.Set(SchedulerCompletionGuardContextKey, state.sameStateRetrySafe && !state.retryUnsafeObserved &&
		!GetChannelConstraints(c).SuppressesRetry())
}
