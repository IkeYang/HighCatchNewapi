package service

import (
	"github.com/QuantumNous/new-api/common"
	recovery "github.com/QuantumNous/new-api/pkg/conversation_recovery"
	"github.com/gin-gonic/gin"
	"net/http"
)

const largeRequestThreshold int64 = 16 << 20

var largeRequestWork = make(chan struct{}, 1)
var largeRequestActive = make(chan struct{}, 1)

// Admission limits parsed DTOs and per-item transforms, not just spool writes.
// Small requests never acquire this gate. Queued clients can cancel immediately.
func AcquireLargeRequest(c *gin.Context) (func(), error) {
	storage, err := common.GetBodyStorage(c)
	if err != nil {
		return func() {}, err
	}
	if storage.Size() <= largeRequestThreshold {
		return func() {}, nil
	}
	select {
	case largeRequestActive <- struct{}{}:
		return func() { <-largeRequestActive }, nil
	case <-c.Request.Context().Done():
		return func() {}, c.Request.Context().Err()
	}
}

type largeRequestInspection struct {
	value recovery.BodyInspection
	err   error
}

func inspectLargeRequest(c *gin.Context, storage common.BodyStorage) (recovery.BodyInspection, error) {
	if value, ok := c.Get("large_request_inspection"); ok {
		r := value.(largeRequestInspection)
		return r.value, r.err
	}
	select {
	case largeRequestWork <- struct{}{}:
	case <-c.Request.Context().Done():
		return recovery.BodyInspection{}, c.Request.Context().Err()
	}
	result, err := recovery.InspectBody(c.Request.Context(), storage)
	<-largeRequestWork
	c.Set("large_request_inspection", largeRequestInspection{result, err})
	return result, err
}

func prepareLargeFallback(c *gin.Context, state *lossyPrivateState) bool {
	if !state.lazy {
		return len(state.body) > 0 || state.spool != nil
	}
	state.lazy = false
	source, err := common.GetBodyStorage(c)
	if err != nil {
		return false
	}
	select {
	case largeRequestWork <- struct{}{}:
	case <-c.Request.Context().Done():
		return false
	}
	defer func() { <-largeRequestWork }()
	spool, removed, level, reason := recovery.MigrationStorage(c.Request.Context(), source, max(source.Size()*2, 32<<20))
	if reason != "" {
		RequestPolicy(c).AddEvent(PolicyEvent{Decision: PolicyDecision{Action: "observe", Reason: "lossy_input_" + reason, Source: "conversation_recovery"}})
		return false
	}
	state.spool, state.removed, state.level = spool, removed, level
	RequestPolicy(c).AddEvent(PolicyEvent{Body: &BodyDiagnostic{RequestBytes: source.Size(), FallbackBytes: spool.Size(), Storage: "disk_spool"}, Decision: PolicyDecision{Action: "observe", Reason: "large_fallback_spooled", Source: "conversation_recovery"}})
	return true
}

func largeFallbackError(c *gin.Context) *ChannelSelectError {
	if state := lossyPrivateRequest(c); state != nil && state.large && state.preserveChannel == 0 && state.spool == nil && !state.lazy {
		return &ChannelSelectError{StatusCode: http.StatusServiceUnavailable, Message: "conversation_fallback_storage_unavailable"}
	}
	return nil
}
