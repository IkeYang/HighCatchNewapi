package common

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"time"
)

type StreamEndReason string

const (
	StreamEndReasonNone        StreamEndReason = ""
	StreamEndReasonDone        StreamEndReason = "done"
	StreamEndReasonTimeout     StreamEndReason = "timeout"
	StreamEndReasonClientGone  StreamEndReason = "client_gone"
	StreamEndReasonScannerErr  StreamEndReason = "scanner_error"
	StreamEndReasonHandlerStop StreamEndReason = "handler_stop"
	StreamEndReasonEOF         StreamEndReason = "eof"
	StreamEndReasonPanic       StreamEndReason = "panic"
	StreamEndReasonPingFail    StreamEndReason = "ping_fail"
)

// ResponseOutcome is the protocol-level result of one response, independent of
// how the transport ended. Adaptors mark it from the events they already parse.
type ResponseOutcome string

const (
	ResponseOutcomeUnknown    ResponseOutcome = ""
	ResponseOutcomeCompleted  ResponseOutcome = "completed"
	ResponseOutcomeFailed     ResponseOutcome = "failed"
	ResponseOutcomeIncomplete ResponseOutcome = "incomplete"
	ResponseOutcomeCancelled  ResponseOutcome = "cancelled"
)

const maxStreamErrorEntries = 20

type StreamErrorEntry struct {
	Message   string
	Timestamp time.Time
}

type StreamStatus struct {
	EndReason StreamEndReason
	EndError  error
	endOnce   sync.Once

	mu         sync.Mutex
	Errors     []StreamErrorEntry
	ErrorCount int

	response                 ResponseOutcome
	errorCode                string
	errorType                string
	errorStatus              int
	incompleteReason         string
	expectsTerminal          bool
	failureObservedAtMS      int64
	terminalObservedAtMS     int64
	transportEndedAtMS       int64
	cancellationObservedAtMS int64
	protocolFailure          bool
	downstreamWriteFailed    bool
}

// StreamOutcome holds classification facts only; upstream messages never
// enter it because they may contain credentials or request content.
type StreamOutcome struct {
	EndReason                StreamEndReason
	HasErrors                bool
	ExpectsTerminal          bool
	Response                 ResponseOutcome
	ErrorCode                string
	ErrorType                string
	ErrorStatus              int
	IncompleteReason         string
	FailureObservedAtMS      int64
	TerminalObservedAtMS     int64
	TransportEndedAtMS       int64
	CancellationObservedAtMS int64
	EndHasError              bool
	EndCanceled              bool
	EndDeadlineExceeded      bool
	ProtocolFailure          bool
	DownstreamWriteFailed    bool
}

func NewStreamStatus() *StreamStatus {
	return &StreamStatus{}
}

func (s *StreamStatus) SetEndReason(reason StreamEndReason, err error) {
	if s == nil {
		return
	}
	s.endOnce.Do(func() {
		s.mu.Lock()
		defer s.mu.Unlock()
		s.EndReason = reason
		s.EndError = err
		s.transportEndedAtMS = time.Now().UnixMilli()
		if reason == StreamEndReasonClientGone || errors.Is(err, context.Canceled) {
			s.cancellationObservedAtMS = s.transportEndedAtMS
		}
	})
}

func (s *StreamStatus) RecordError(msg string) {
	if s == nil {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.ErrorCount++
	if len(s.Errors) < maxStreamErrorEntries {
		s.Errors = append(s.Errors, StreamErrorEntry{
			Message:   msg,
			Timestamp: time.Now(),
		})
	}
}

// MarkDownstreamWriteFailed is transport evidence, independent of whether
// the scanner reached EOF first. It must never be counted as provider failure.
func (s *StreamStatus) MarkDownstreamWriteFailed() {
	if s == nil {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.downstreamWriteFailed = true
}

// RequireTerminal declares that the protocol always ends with an explicit
// terminal event, so a stream that ends without one was cut short.
func (s *StreamStatus) RequireTerminal() {
	if s == nil {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.expectsTerminal = true
}

// MarkCompleted, MarkIncomplete and MarkCancelled keep the first terminal seen;
// MarkFailed always wins because an error after completion is still a failure.
func (s *StreamStatus) MarkCompleted() {
	s.markTerminal(ResponseOutcomeCompleted, "")
}

func (s *StreamStatus) MarkIncomplete(reason string) {
	s.markTerminal(ResponseOutcomeIncomplete, reason)
}

func (s *StreamStatus) MarkCancelled() {
	s.markTerminal(ResponseOutcomeCancelled, "")
}

func (s *StreamStatus) markTerminal(outcome ResponseOutcome, incompleteReason string) {
	if s == nil {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.response != ResponseOutcomeUnknown {
		return
	}
	s.response = outcome
	s.incompleteReason = incompleteReason
	s.terminalObservedAtMS = time.Now().UnixMilli()
	if outcome == ResponseOutcomeCancelled && s.cancellationObservedAtMS == 0 {
		s.cancellationObservedAtMS = s.terminalObservedAtMS
	}
}

// MarkFailed records a protocol failure. The first structured cause survives
// later gateway cleanup errors and bare envelopes after a client disconnect.
func (s *StreamStatus) MarkFailed(code, errorType string, status int) {
	s.markFailed(code, errorType, status, true)
}

// MarkRelayFailed describes a gateway-emitted error envelope. It must not be
// mistaken for an upstream protocol failure after transport cancellation.
func (s *StreamStatus) MarkRelayFailed(code, errorType string, status int) {
	s.markFailed(code, errorType, status, false)
}

func (s *StreamStatus) markFailed(code, errorType string, status int, protocol bool) {
	if s == nil {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.protocolFailure && !protocol {
		return
	}
	if protocol && !s.protocolFailure {
		s.errorCode, s.errorType, s.errorStatus = "", "", 0
		s.failureObservedAtMS = 0
	}
	s.protocolFailure = protocol
	s.response = ResponseOutcomeFailed
	if s.failureObservedAtMS == 0 {
		s.failureObservedAtMS = time.Now().UnixMilli()
	}
	if s.terminalObservedAtMS == 0 {
		s.terminalObservedAtMS = s.failureObservedAtMS
	}
	if code != "" && s.errorCode == "" {
		s.errorCode = code
	}
	if errorType != "" && s.errorType == "" {
		s.errorType = errorType
	}
	if status != 0 && s.errorStatus == 0 {
		s.errorStatus = status
	}
}

func (s *StreamStatus) ResponseOutcome() string {
	if s == nil {
		return ""
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	return string(s.response)
}

func (s *StreamStatus) ResponseFailed() bool {
	return s.ResponseOutcome() == string(ResponseOutcomeFailed)
}

func (s *StreamStatus) OutcomeSnapshot() StreamOutcome {
	if s == nil {
		return StreamOutcome{}
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	return StreamOutcome{
		EndReason:                s.EndReason,
		HasErrors:                s.ErrorCount > 0,
		ExpectsTerminal:          s.expectsTerminal,
		Response:                 s.response,
		ErrorCode:                s.errorCode,
		ErrorType:                s.errorType,
		ErrorStatus:              s.errorStatus,
		IncompleteReason:         s.incompleteReason,
		FailureObservedAtMS:      s.failureObservedAtMS,
		TerminalObservedAtMS:     s.terminalObservedAtMS,
		TransportEndedAtMS:       s.transportEndedAtMS,
		CancellationObservedAtMS: s.cancellationObservedAtMS,
		EndHasError:              s.EndError != nil,
		EndCanceled:              errors.Is(s.EndError, context.Canceled),
		EndDeadlineExceeded:      errors.Is(s.EndError, context.DeadlineExceeded),
		ProtocolFailure:          s.protocolFailure,
		DownstreamWriteFailed:    s.downstreamWriteFailed,
	}
}

func (s *StreamStatus) HasErrors() bool {
	if s == nil {
		return false
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.ErrorCount > 0
}

func (s *StreamStatus) TotalErrorCount() int {
	if s == nil {
		return 0
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.ErrorCount
}

func (s *StreamStatus) IsNormalEnd() bool {
	if s == nil {
		return true
	}
	return s.EndReason == StreamEndReasonDone ||
		s.EndReason == StreamEndReasonEOF ||
		s.EndReason == StreamEndReasonHandlerStop
}

func (s *StreamStatus) Summary() string {
	if s == nil {
		return "StreamStatus<nil>"
	}
	b := &strings.Builder{}
	fmt.Fprintf(b, "reason=%s", s.EndReason)
	if s.EndError != nil {
		fmt.Fprintf(b, " end_error=%q", s.EndError.Error())
	}
	s.mu.Lock()
	if s.ErrorCount > 0 {
		fmt.Fprintf(b, " soft_errors=%d", s.ErrorCount)
	}
	s.mu.Unlock()
	return b.String()
}
