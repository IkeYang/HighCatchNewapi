package openai

import (
	"os"
	"strings"
	"sync/atomic"
	"time"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/service"
	"github.com/gin-gonic/gin"
	"github.com/tidwall/gjson"
)

// Optional protection for failures after the ordinary one-second window. The
// fixed process cap reserves the entire per-stream byte budget up front; it is
// not a promise about the decoder's independent memory use. Enable on one
// service first when multiple gateways share a small host.
const responsesCompletionMaxStreams = 2
const responsesCompletionMaxBytes = 64 << 20

var responsesCompletionStreams atomic.Int64
var responsesCompletionBytes atomic.Int64

type responsesCompletionGuard struct {
	wait     time.Duration
	limit    int64
	used     int64
	active   bool
	reserved bool
}

func acquireResponsesCompletionGuard(c *gin.Context, guarded bool) *responsesCompletionGuard {
	if !guarded || !c.GetBool(service.SchedulerCompletionGuardContextKey) ||
		os.Getenv("RESPONSES_COMPLETION_GUARD_ENABLED") != "true" {
		return nil
	}
	seconds := max(1, min(60, common.GetEnvOrDefault("RESPONSES_COMPLETION_GUARD_SECONDS", 45)))
	limit := int64(max(1, min(32, common.GetEnvOrDefault("RESPONSES_COMPLETION_GUARD_MAX_MB", 8)))) << 20
	if responsesCompletionStreams.Add(1) > responsesCompletionMaxStreams {
		responsesCompletionStreams.Add(-1)
		service.RequestPolicy(c).AddEvent(service.PolicyEvent{Decision: service.PolicyDecision{Action: "buffer_bypass", Reason: "completion_guard_capacity", Source: "gateway"}})
		return nil
	}
	if responsesCompletionBytes.Add(limit) > responsesCompletionMaxBytes {
		responsesCompletionBytes.Add(-limit)
		responsesCompletionStreams.Add(-1)
		return nil
	}
	return &responsesCompletionGuard{wait: time.Duration(seconds) * time.Second, limit: limit, active: true, reserved: true}
}

func (g *responsesCompletionGuard) release() {
	if g == nil || !g.reserved {
		return
	}
	g.reserved = false
	responsesCompletionBytes.Add(-g.limit)
	responsesCompletionStreams.Add(-1)
}

// Once tools or unknown actions appear, stop extending the guard. Even an
// unexposed tool may have provider-side effects; this mode never guesses them.
func responsesCompletionEventSafe(root gjson.Result) bool {
	if !service.ScheduledResponseEventReplaySafe(root) {
		return false
	}
	if kind := root.Get("type").String(); strings.HasPrefix(kind, "response.function_call_") || strings.HasPrefix(kind, "response.custom_tool_call_") {
		return false
	}
	for _, path := range []string{"item", "response.output", "output"} {
		value := root.Get(path)
		items := value.Array()
		if value.IsObject() {
			items = []gjson.Result{value}
		}
		for _, item := range items {
			switch item.Get("type").String() {
			case "message", "reasoning", "compaction":
			default:
				return false
			}
		}
	}
	return true
}
