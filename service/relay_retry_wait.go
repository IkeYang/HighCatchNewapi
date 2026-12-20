package service

import (
	"math/rand/v2"
	"net/http"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/gin-gonic/gin"
)

const relayRetryWaitContextKey = "relay_retry_wait_state"
const relayRetryAfterContextKey = "relay_retry_after"

type relayRetryWaitState struct {
	base, maximum, budget, reserved time.Duration
}

// SetRelayRetryAfter captures only an upstream header, never a client header.
// An empty value clears the previous attempt. Long valid delays remain a
// reason to stop when they cannot fit the local budget; they are not shortened.
func SetRelayRetryAfter(c *gin.Context, value string) {
	if c == nil {
		return
	}
	var until time.Time
	value = strings.TrimSpace(value)
	if len(value) > 0 && len(value) <= 128 {
		if seconds, err := strconv.ParseUint(value, 10, 64); err == nil {
			until = time.Now().Add(time.Duration(min(seconds, uint64(86400))) * time.Second)
		} else if parsed, err := http.ParseTime(value); err == nil {
			until = parsed
		} else if strings.IndexFunc(value, func(r rune) bool { return r < '0' || r > '9' }) == -1 {
			// A syntactically valid integer larger than uint64 still means a
			// wait exceeding every allowed local budget, not an absent header.
			until = time.Now().Add(24 * time.Hour)
		}
	}
	c.Set(relayRetryAfterContextKey, until)
}

// WaitRelayRetry runs only after the caller has approved another attempt. It
// never increases an attempt allowance or holds a channel lease. An empty
// reason permits the next selection; otherwise the original upstream error
// remains the response and the returned reason explains why retries stopped.
func WaitRelayRetry(c *gin.Context) string {
	if c == nil || c.Request == nil {
		return ""
	}
	ctx := c.Request.Context()
	if ctx.Err() != nil {
		return "request_context_done"
	}
	if c.Writer != nil && c.Writer.Written() {
		return "response_already_committed"
	}
	if !ScheduledRoutingEnabled(c) {
		return ""
	}
	stored, _ := c.Get(relayRetryWaitContextKey)
	state, _ := stored.(*relayRetryWaitState)
	if state == nil {
		state = &relayRetryWaitState{base: 200 * time.Millisecond, maximum: 2 * time.Second, budget: 5 * time.Second}
		if lossyPrivateRequest(c) != nil {
			state.budget = 30 * time.Second
		}
		for _, setting := range []struct {
			name   string
			target *time.Duration
			limit  int64
		}{
			{"RELAY_RETRY_BACKOFF_BASE_MS", &state.base, 5000},
			{"RELAY_RETRY_BACKOFF_MAX_MS", &state.maximum, 30000},
			{"RELAY_RETRY_BACKOFF_BUDGET_MS", &state.budget, 60000},
		} {
			if value, err := strconv.ParseInt(strings.TrimSpace(os.Getenv(setting.name)), 10, 64); err == nil && value >= 0 && value <= setting.limit {
				*setting.target = time.Duration(value) * time.Millisecond
			}
		}
		state.base = min(state.base, state.maximum)
		c.Set(relayRetryWaitContextKey, state)
	}
	ceiling := state.base
	for i := 1; i < RequestPolicy(c).Attempts && ceiling < state.maximum; i++ {
		ceiling = min(ceiling*2, state.maximum)
	}
	// Equal jitter retains a minimum pause while spreading simultaneous
	// recoveries. The ceiling and cumulative reservation both stay bounded.
	delay := ceiling/2 + time.Duration(rand.Int64N(int64(ceiling-ceiling/2)+1))
	if value, ok := c.Get(relayRetryAfterContextKey); ok {
		if until, ok := value.(time.Time); ok {
			delay = max(delay, time.Until(until))
		}
	}
	if delay <= 0 {
		return ""
	}
	if delay > state.budget-state.reserved {
		return "retry_wait_budget_exhausted"
	}
	if deadline, ok := ctx.Deadline(); ok && time.Until(deadline) <= delay {
		return "retry_wait_deadline_insufficient"
	}
	state.reserved += delay
	RequestPolicy(c).AddEvent(PolicyEvent{Decision: PolicyDecision{Action: "wait", Reason: "retry_backoff", Source: "scheduler"}})
	timer := time.NewTimer(delay)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return "request_context_done"
	case <-timer.C:
		if ctx.Err() != nil {
			return "request_context_done"
		}
		return ""
	}
}
