package helper

import (
	"errors"
	"time"

	relaycommon "github.com/QuantumNous/new-api/relay/common"
	"github.com/QuantumNous/new-api/relaykit/types"
)

// StreamResult is passed to each dataHandler invocation, providing methods
// to record soft errors, signal fatal stops, or mark normal completion.
// StreamScannerHandler checks IsStopped() after each callback invocation.
type StreamResult struct {
	status          *relaycommon.StreamStatus
	stopped         bool
	done            bool
	deferredTimer   *time.Timer
	deferredHandler func(*StreamResult)
	inputDrained    bool
	dataPaused      bool
}

// InputDrained is true only after every scanned event has reached the handler.
// A transport EOF can be observed earlier while terminal events are queued.
func (r *StreamResult) InputDrained() bool { return r.inputDrained }

// PauseUntilScheduled applies backpressure without committing the downstream
// response. The scanner resumes consumption when the pending timer fires.
func (r *StreamResult) PauseUntilScheduled() {
	if r.deferredTimer != nil {
		r.dataPaused = true
	}
}

// Schedule runs a callback on the scanner's serialized data-handler loop.
// It can flush buffered events even when the upstream is silent.
func (r *StreamResult) Schedule(delay time.Duration, handler func(*StreamResult)) {
	r.CancelScheduled()
	r.deferredTimer = time.NewTimer(delay)
	r.deferredHandler = handler
}

func (r *StreamResult) CancelScheduled() {
	if r.deferredTimer != nil {
		r.deferredTimer.Stop()
	}
	r.deferredTimer, r.deferredHandler = nil, nil
}

func newStreamResult(status *relaycommon.StreamStatus) *StreamResult {
	return &StreamResult{status: status}
}

// Error records a soft error. The stream continues processing.
// Can be called multiple times per chunk.
func (r *StreamResult) Error(err error) {
	if err == nil {
		return
	}
	r.status.RecordError(err.Error())
	var apiErr *types.NewAPIError
	if errors.As(err, &apiErr) {
		if apiErr.GetErrorType() == types.ErrorTypeNewAPIError {
			r.status.MarkRelayFailed(string(apiErr.GetErrorCode()), string(apiErr.GetErrorType()), apiErr.StatusCode)
		} else {
			r.status.MarkFailed(string(apiErr.GetErrorCode()), apiErr.ToOpenAIError().Type, apiErr.StatusCode)
		}
	}
}

// Stop records a fatal error and marks the stream to stop after this chunk.
func (r *StreamResult) Stop(err error) {
	r.CancelScheduled()
	r.Error(err)
	r.status.SetEndReason(relaycommon.StreamEndReasonHandlerStop, err)
	r.stopped = true
}

func (r *StreamResult) StopDownstream(err error) {
	r.status.MarkDownstreamWriteFailed()
	r.Stop(err)
}

// Done signals that the handler has finished processing normally
// (e.g., Dify "message_end"). The stream stops after this chunk.
func (r *StreamResult) Done() {
	r.CancelScheduled()
	r.status.SetEndReason(relaycommon.StreamEndReasonDone, nil)
	r.stopped = true
	r.done = true
}

// IsStopped returns whether Stop() or Done() was called during this chunk.
func (r *StreamResult) IsStopped() bool {
	return r.stopped
}

// reset clears the per-chunk stopped flag so the object can be reused.
func (r *StreamResult) reset() {
	r.stopped = false
}
