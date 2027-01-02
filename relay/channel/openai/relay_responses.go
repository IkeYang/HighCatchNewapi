package openai

import (
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/constant"
	"github.com/QuantumNous/new-api/logger"
	relaycommon "github.com/QuantumNous/new-api/relay/common"
	"github.com/QuantumNous/new-api/relay/helper"
	"github.com/QuantumNous/new-api/relaykit/dto"
	"github.com/QuantumNous/new-api/relaykit/types"
	"github.com/QuantumNous/new-api/service"

	"github.com/gin-gonic/gin"
	"github.com/tidwall/gjson"
	"github.com/tidwall/sjson"
)

func OaiResponsesHandler(c *gin.Context, info *relaycommon.RelayInfo, resp *http.Response) (*dto.Usage, *types.NewAPIError) {
	defer service.CloseResponseBodyGracefully(resp)

	// read response body
	var responsesResponse dto.OpenAIResponsesResponse
	fixed := service.FixedGateway()
	responseBody, err := io.ReadAll(resp.Body)
	if err != nil {
		if fixed {
			return nil, service.GatewayProviderFailure(http.StatusOK, "")
		}
		return nil, types.NewOpenAIError(err, types.ErrorCodeReadResponseBodyFailed, http.StatusInternalServerError)
	}
	err = common.Unmarshal(responseBody, &responsesResponse)
	if fixed {
		root := gjson.ParseBytes(responseBody)
		if err != nil || !gatewayValidResponses(root) {
			if !service.ScheduledResponseEventReplaySafe(root) {
				service.DisallowScheduledStateRetry(c)
			}
			return nil, service.GatewayProviderFailure(http.StatusOK, string(responseBody))
		}
	}
	if err != nil {
		return nil, types.NewOpenAIError(err, types.ErrorCodeBadResponseBody, http.StatusInternalServerError)
	}
	if !gjson.ParseBytes(responseBody).IsObject() {
		return nil, types.NewOpenAIError(fmt.Errorf("invalid upstream Responses object"), types.ErrorCodeBadResponseBody, http.StatusBadGateway)
	}
	if oaiError := responsesResponse.GetOpenAIError(); oaiError != nil {
		status := resp.StatusCode
		if status >= 200 && status < 300 {
			status = http.StatusBadGateway
		}
		if responsesRequestRejected(oaiError.Type, fmt.Sprint(oaiError.Code), "") {
			return nil, types.WithOpenAIError(*oaiError, http.StatusBadRequest, types.ErrOptionWithSkipRetry())
		}
		return nil, types.WithOpenAIError(*oaiError, status)
	}
	if gjson.GetBytes(responseBody, "status").String() == "failed" {
		return nil, types.NewOpenAIError(fmt.Errorf("upstream response failed before delivery"), service.SchedulerDeliveryFailureCode, http.StatusBadGateway)
	}
	if responsesResponse.ID != "" {
		c.Set(service.StateOwnerResponseContextKey, responsesResponse.ID)
	}

	info.ObserveResponseModel(responsesResponse.Model)
	responseBody = rewriteSGLangResponsesCreatedAt(info, responseBody, "created_at", responsesResponse.CreatedAt)
	service.ObserveResponseStateOutput(c, responseBody)

	// 写入新的 response body
	service.IOCopyBytesGracefully(c, resp, responseBody)

	// compute usage
	usage := &dto.Usage{}
	service.ApplyResponsesUsage(usage, responsesResponse.Usage)
	service.ObserveCacheUsage(c, responseBody)
	// Count actual tool invocations from Output (not tool declarations).
	for _, output := range responsesResponse.Output {
		switch output.Type {
		case dto.BuildInCallWebSearchCall:
			info.CountBillableToolCall(dto.BuildInCallWebSearchCall, "")
		case dto.BuildInCallFileSearchCall:
			info.CountBillableToolCall(dto.BuildInCallFileSearchCall, "")
		case dto.BuildInCallFunctionCall:
			info.CountBillableToolCall(dto.BuildInCallFunctionCall, output.Name)
		}
	}
	info.ApplyVendorToolUsage(responseBody)

	imageCounter := &relaycommon.ImageGenerationCallCounter{}
	for i := range responsesResponse.Output {
		imageCounter.Observe(&responsesResponse.Output[i], &i)
	}
	imageCounter.Commit(info)

	return usage, nil
}

func OaiResponsesStreamHandler(c *gin.Context, info *relaycommon.RelayInfo, resp *http.Response) (*dto.Usage, *types.NewAPIError) {
	if resp == nil || resp.Body == nil {
		logger.LogError(c, common.LogText("invalid response or response body"))
		return nil, types.NewError(fmt.Errorf("invalid response"), types.ErrorCodeBadResponse)
	}

	fixed := service.FixedGateway()
	if fixed {
		if gatewayJSONStream(resp) {
			return nil, service.GatewayHTTPFailure(resp)
		}
		if !info.WaitingForResponseDelivery() {
			info.BeginResponseDeliveryWatch()
		}
	}
	defer service.CloseResponseBodyGracefully(resp)
	service.SetRelayRetryAfter(c, resp.Header.Get("Retry-After"))

	accumulator := service.NewResponsesUsageAccumulator(info)
	guardDelivery := info.WaitingForResponseDelivery()
	completionGuard := acquireResponsesCompletionGuard(c, guardDelivery)
	defer completionGuard.release()
	var prelude responsesDeliveryBuffer
	defer func() {
		if err := prelude.close(); err != nil {
			logger.LogError(c, "response delivery temporary storage cleanup failed")
		}
	}()
	var deliveryError *types.NewAPIError
	var diagnostic *service.RelayDiagnostic
	firstContentEvent := ""
	bufferDelay := service.ScheduledDeliveryBuffer(c)
	buffering := false
	var deliveryDeadline time.Time
	var minimumDeliveryDeadline time.Time
	// On a genuine storage failure keep only the current event and stop taking
	// more data until the original deadline. Upstream TCP backpressure bounds
	// growth, and disk pressure can neither shorten the guard nor synthesize a
	// size-limit 502. Existing buffered bytes stay intact for replay.
	var pendingEvent *responsesDeliveryBufferedEvent
	var flushBuffered func(*helper.StreamResult, string)
	flushBuffered = func(sr *helper.StreamResult, flushReason string) {
		if c.Writer.Written() {
			return
		}
		if c.Request.Context().Err() != nil {
			sr.Stop(nil)
			return
		}
		snapshot := info.StreamStatus.OutcomeSnapshot()
		if info.StreamStatus.HasErrors() || snapshot.Response == relaycommon.ResponseOutcomeFailed ||
			snapshot.EndReason == relaycommon.StreamEndReasonTimeout || snapshot.EndReason == relaycommon.StreamEndReasonScannerErr ||
			(sr.InputDrained() && (snapshot.EndReason == relaycommon.StreamEndReasonEOF || snapshot.EndReason == relaycommon.StreamEndReasonDone) && snapshot.Response != relaycommon.ResponseOutcomeCompleted) {
			deliveryError = types.NewOpenAIError(fmt.Errorf("upstream stream failed during delivery buffer"), service.SchedulerDeliveryFailureCode, http.StatusBadGateway)
			sr.Stop(nil)
			return
		}
		if completionGuard != nil && completionGuard.active && flushReason == "delivery_buffer_elapsed" &&
			snapshot.Response != relaycommon.ResponseOutcomeCompleted && time.Now().Before(deliveryDeadline) {
			// Poll input completion on the serialized handler loop so a missing
			// terminal is rejected promptly, rather than waiting the entire guard.
			sr.Schedule(min(time.Second, time.Until(deliveryDeadline)), func(sr *helper.StreamResult) { flushBuffered(sr, flushReason) })
			return
		}
		if completionGuard != nil && completionGuard.active && flushReason == "delivery_buffer_elapsed" &&
			snapshot.Response != relaycommon.ResponseOutcomeCompleted {
			flushReason = "completion_guard_deadline"
		}
		info.MarkResponseDelivery()
		service.RequestPolicy(c).AddEvent(service.PolicyEvent{ChannelID: c.GetInt("channel_id"), Decision: service.PolicyDecision{Action: "buffer_commit", Reason: flushReason, Source: "upstream"}})
		service.RequestPolicy(c).AddEvent(service.PolicyEvent{ChannelID: c.GetInt("channel_id"), Decision: service.PolicyDecision{Action: "deliver", Reason: "actual_delivery_started", Source: "upstream"}})
		if err := prelude.replay(func(eventType string, data io.Reader, size int64) error {
			if err := helper.ResponseChunkReader(c, eventType, data, size); err != nil {
				if !errors.Is(err, helper.ErrBufferedResponseRead) {
					sr.StopDownstream(err)
				}
				return err
			}
			return nil
		}); err != nil {
			if !sr.IsStopped() {
				deliveryError = types.NewErrorWithStatusCode(errors.New("response delivery temporary storage could not be read"), types.ErrorCode("response_buffer_storage_error"), http.StatusInternalServerError, types.ErrOptionWithSkipRetry())
				sr.Stop(deliveryError)
			}
			return
		}
		if pendingEvent != nil {
			if err := helper.ResponseChunkReader(c, pendingEvent.eventType, strings.NewReader(pendingEvent.data), int64(len(pendingEvent.data))); err != nil {
				sr.StopDownstream(err)
				return
			}
			pendingEvent = nil
		}
		buffering, bufferDelay = false, 0
		completionGuard.release()
		if snapshot.Response == relaycommon.ResponseOutcomeCompleted {
			sr.Done()
		}
	}
	usageReported := false
	// Failed attempts must not contaminate the winning attempt's tool charges.
	priorTools := info.ResponsesUsageInfo
	if guardDelivery {
		info.ResponsesUsageInfo = &relaycommon.ResponsesUsageInfo{BuiltInTools: make(map[string]*relaycommon.BuildInToolInfo)}
	}

	helper.StreamScannerHandler(c, resp, info, func(data string, sr *helper.StreamResult) {

		// 检查当前数据是否包含 completed 状态和 usage 信息
		var streamResponse dto.ResponsesStreamResponse
		root := gjson.Parse(data)
		if !service.ScheduledResponseEventReplaySafe(root) {
			service.DisallowScheduledStateRetry(c)
		}
		invalidEvent := !validResponsesDeliveryEvent(root)
		if fixed && firstContentEvent == "" && (root.Get("type").String() == "response.completed" || root.Get("type").String() == "response.done") &&
			root.Get("response.status").String() == "completed" && !gatewayValidResponses(root.Get("response")) {
			invalidEvent = true
		}
		decodeErr := common.UnmarshalJsonStr(data, &streamResponse)
		if fixed && (gatewayFailedEnvelope(root) || invalidEvent || decodeErr != nil) {
			failure := service.GatewayProviderFailure(http.StatusOK, data)
			code, kind := string(failure.GetErrorCode()), failure.ToOpenAIError().Type
			info.StreamStatus.MarkFailed(code, kind, failure.StatusCode)
			diagnostic = service.NewRelayDiagnostic(code, kind, "", streamResponse.Type)
			if !c.Writer.Written() {
				deliveryError = failure
			} else if c.Request.Context().Err() == nil {
				helper.GatewayInterruption(c, true)
			}
			sr.Stop(nil)
			return
		}
		if guardDelivery && !c.Writer.Written() && invalidEvent {
			deliveryError = types.NewOpenAIError(fmt.Errorf("invalid upstream event before delivery"), service.SchedulerDeliveryFailureCode, http.StatusBadGateway)
			info.StreamStatus.MarkFailed("invalid_upstream_event", "upstream_error", http.StatusBadGateway)
			sr.Stop(deliveryError)
			return
		}
		if err := decodeErr; err != nil {
			logger.LogError(c, common.LogText("failed to unmarshal stream response: %s", err.Error()))
			if guardDelivery && !c.Writer.Written() {
				deliveryError = types.NewOpenAIError(fmt.Errorf("invalid upstream event before delivery"), service.SchedulerDeliveryFailureCode, http.StatusBadGateway)
				sr.Stop(deliveryError)
			} else {
				sr.Error(err)
			}
			return
		}
		kind := root.Get("response.error.type").String()
		code := root.Get("response.error.code").String()
		if kind == "" {
			kind = root.Get("error.type").String()
		}
		if code == "" {
			code = root.Get("error.code").String()
		}
		if code == "" {
			code = streamResponse.Code
		}
		failure, responseFailure := root.Get("error"), root.Get("response.error")
		if (failure.Exists() && failure.Type != gjson.Null) || (responseFailure.Exists() && responseFailure.Type != gjson.Null) {
			// Some upstreams send a JSON error envelope inside SSE without the
			// Responses event type. Do not treat it as a successful first event.
			info.StreamStatus.MarkFailed(code, kind, 0)
		}
		if root.Get("response.status").String() == "canceled" {
			info.StreamStatus.MarkCancelled()
		}
		if diagnostic == nil && (info.StreamStatus.ResponseFailed() || streamResponse.Type == "response.failed" || streamResponse.Type == "error" || root.Get("response.status").String() == "failed") {
			message := root.Get("response.error.message").String()
			if message == "" {
				message = root.Get("error.message").String()
			}
			if message == "" {
				message = root.Get("message").String()
			}
			diagnostic = service.NewRelayDiagnostic(code, kind, message, streamResponse.Type)
		}
		if firstContentEvent == "" && !responsesPrelude(data) {
			firstContentEvent = service.DiagnosticCategory(streamResponse.Type)
		}
		service.ObserveResponseStateOutput(c, []byte(data))
		responseID := gjson.Get(data, "response.id").String()
		if responseID == "" {
			responseID = gjson.Get(data, "id").String()
		}
		if responseID != "" {
			c.Set(service.StateOwnerResponseContextKey, responseID)
		}
		if streamResponse.Response != nil {
			if streamResponse.Response.ID != "" {
				c.Set(service.StateOwnerResponseContextKey, streamResponse.Response.ID)
			}
			data = string(rewriteSGLangResponsesCreatedAt(info, []byte(data), "response.created_at", streamResponse.Response.CreatedAt))
		}
		accumulator.Observe(&streamResponse, common.StringToByteSlice(data))
		if streamResponse.Response != nil && streamResponse.Response.Usage != nil {
			service.ObserveCacheUsage(c, common.StringToByteSlice(data))
		}
		if info.StreamStatus.ResponseFailed() {
			// The DTO has no nested top-level error field. Preserve its structured
			// code/type for health, recovery and diagnostics before cleanup runs.
			info.StreamStatus.MarkFailed(code, kind, 0)
		}
		if streamResponse.Response != nil && streamResponse.Response.Usage != nil {
			usageReported = true
		}
		if guardDelivery && !c.Writer.Written() {
			outcome := info.StreamStatus.ResponseOutcome()
			if fixed && outcome == "incomplete" && root.Get("response.incomplete_details.reason").String() == "max_output_tokens" &&
				(buffering || root.Get("response.output.0").IsObject()) {
				// Preserve useful output stopped by a requested token limit,
				// including short responses still in the delivery window.
				sr.CancelScheduled()
				flushBuffered(sr, "output_limit")
				if sr.IsStopped() {
					return
				}
				if err := helper.ResponseChunkData(c, streamResponse, data); err != nil {
					sr.StopDownstream(err)
					return
				}
				sr.Stop(nil)
				return
			}
			if outcome == "failed" || outcome == "incomplete" || outcome == "cancelled" {
				deliveryError = types.NewOpenAIError(fmt.Errorf("upstream response %s before delivery", outcome), service.SchedulerDeliveryFailureCode, http.StatusBadGateway)
				// Validation and policy rejections are not repaired by replay.
				incompleteReason := root.Get("response.incomplete_details.reason").String()
				if responsesRequestRejected(kind, code, incompleteReason) {
					deliveryError = types.NewOpenAIError(fmt.Errorf("upstream rejected request before delivery"), service.SchedulerDeliveryFailureCode, http.StatusBadRequest, types.ErrOptionWithSkipRetry())
				}
				// Preserve the protocol outcome parsed above.
				sr.Stop(nil)
				return
			}
			isPrelude := responsesPrelude(data)
			completionByteLimit := false
			if completionGuard != nil && completionGuard.active {
				reason := ""
				if !responsesCompletionEventSafe(root) {
					reason = "completion_guard_action_boundary"
				} else if int64(len(data)+len(streamResponse.Type)+responsesDeliveryRecordHeaderSize) > completionGuard.limit-completionGuard.used {
					reason = "completion_guard_byte_limit"
					completionByteLimit = true
				}
				if reason != "" {
					completionGuard.active = false
					service.RequestPolicy(c).AddEvent(service.PolicyEvent{Decision: service.PolicyDecision{Action: "buffer_bypass", Reason: reason, Source: "gateway"}})
					if buffering {
						deliveryDeadline = minimumDeliveryDeadline
						sr.Schedule(max(0, time.Until(deliveryDeadline)), func(sr *helper.StreamResult) { flushBuffered(sr, reason) })
					}
				}
			}
			if completionByteLimit {
				// Keep this single already-decoded event, rather than appending
				// beyond the reserved extended-buffer budget. Preserve the normal
				// minimum guard while applying TCP backpressure to further events.
				pendingEvent = &responsesDeliveryBufferedEvent{eventType: streamResponse.Type, data: data}
				if minimumDeliveryDeadline.IsZero() {
					minimumDeliveryDeadline = time.Now().Add(bufferDelay)
					service.MarkScheduledResponseContent(c, bufferDelay > 0)
				}
				buffering = true
				deliveryDeadline = minimumDeliveryDeadline
				if remaining := time.Until(deliveryDeadline); remaining > 0 {
					sr.Schedule(remaining, func(sr *helper.StreamResult) { flushBuffered(sr, "completion_guard_byte_limit") })
					sr.PauseUntilScheduled()
				} else {
					sr.CancelScheduled()
					flushBuffered(sr, "completion_guard_byte_limit")
				}
				return
			}
			if !isPrelude && !buffering {
				service.MarkScheduledResponseContent(c, bufferDelay > 0)
				if bufferDelay > 0 {
					buffering = true
					deliveryDeadline = time.Now().Add(bufferDelay)
					minimumDeliveryDeadline = deliveryDeadline
					if completionGuard != nil && completionGuard.active {
						deliveryDeadline = time.Now().Add(max(bufferDelay, completionGuard.wait))
					}
					service.RequestPolicy(c).AddEvent(service.PolicyEvent{ChannelID: c.GetInt("channel_id"), Decision: service.PolicyDecision{Action: "buffer_open", Reason: "adaptive_delivery_guard", Source: "scheduler"}})
					interval := time.Until(deliveryDeadline)
					if completionGuard != nil && completionGuard.active {
						interval = min(time.Second, interval)
					}
					sr.Schedule(interval, func(sr *helper.StreamResult) { flushBuffered(sr, "delivery_buffer_elapsed") })
				}
			}
			if isPrelude || buffering {
				err := prelude.append(streamResponse, data)
				if completionGuard != nil {
					completionGuard.used += int64(len(data) + len(streamResponse.Type) + responsesDeliveryRecordHeaderSize)
				}
				if err != nil {
					if completionGuard != nil && completionGuard.active {
						completionGuard.active = false
						deliveryDeadline = minimumDeliveryDeadline
					}
					pendingEvent = &responsesDeliveryBufferedEvent{eventType: streamResponse.Type, data: data}
					if deliveryDeadline.IsZero() {
						buffering = true
						deliveryDeadline = time.Now().Add(time.Second)
					}
					service.RequestPolicy(c).AddEvent(service.PolicyEvent{ChannelID: c.GetInt("channel_id"), Decision: service.PolicyDecision{Action: "buffer_backpressure", Reason: "delivery_spool_storage_pressure", Source: "gateway"}})
					remaining := time.Until(deliveryDeadline)
					if remaining <= 0 {
						flushBuffered(sr, "delivery_buffer_elapsed")
						return
					}
					sr.Schedule(remaining, func(sr *helper.StreamResult) { flushBuffered(sr, "delivery_buffer_elapsed") })
					sr.PauseUntilScheduled()
				}
				if err == nil && completionGuard != nil && completionGuard.active && outcome == "completed" {
					remaining := time.Until(minimumDeliveryDeadline)
					if remaining <= 0 {
						sr.CancelScheduled()
						flushBuffered(sr, "completion_guard_completed")
					} else {
						sr.Schedule(remaining, func(sr *helper.StreamResult) { flushBuffered(sr, "completion_guard_completed") })
					}
				}
				return
			}
			info.MarkResponseDelivery()
			service.RequestPolicy(c).AddEvent(service.PolicyEvent{ChannelID: c.GetInt("channel_id"), Decision: service.PolicyDecision{Action: "deliver", Reason: "actual_delivery_started", Source: "upstream"}})
			if err := prelude.replay(func(eventType string, data io.Reader, size int64) error {
				if err := helper.ResponseChunkReader(c, eventType, data, size); err != nil {
					if !errors.Is(err, helper.ErrBufferedResponseRead) {
						sr.StopDownstream(err)
					}
					return err
				}
				return nil
			}); err != nil {
				if !sr.IsStopped() {
					deliveryError = types.NewErrorWithStatusCode(errors.New("response delivery temporary storage could not be read"), types.ErrorCode("response_buffer_storage_error"), http.StatusInternalServerError, types.ErrOptionWithSkipRetry())
					sr.Stop(deliveryError)
				}
				return
			}
		}
		if info.StreamStatus.ResponseFailed() {
			// Malformed providers sometimes label an error as completed, or omit
			// its event type. Preserve the error payload but never send a success
			// event name after the protocol outcome has already failed.
			if streamResponse.Type == "response.completed" || streamResponse.Type == "response.done" {
				streamResponse.Type = "response.failed"
				patched, err := sjson.Set(data, "response.status", "failed")
				if err != nil {
					sr.Stop(err)
					return
				}
				data = patched
			} else if streamResponse.Type == "" {
				streamResponse.Type = "error"
			}
			patched, err := sjson.Set(data, "type", streamResponse.Type)
			if err != nil {
				sr.Stop(err)
				return
			}
			data = patched
		}
		if err := helper.ResponseChunkData(c, streamResponse, data); err != nil {
			sr.StopDownstream(err)
			return
		}
		if outcome := info.StreamStatus.ResponseOutcome(); outcome == "failed" || outcome == "incomplete" || outcome == "cancelled" {
			// Terminal outcomes end the stream even if the transport stays open
			// or a broken upstream appends a completed event. Never forward a
			// later success after a failure, truncation or cancellation.
			sr.Stop(nil)
			return
		}
		if (streamResponse.Type == "response.completed" || streamResponse.Type == "response.done") &&
			streamResponse.Response != nil && info.StreamStatus.ResponseOutcome() == string(relaycommon.ResponseOutcomeCompleted) {
			sr.Done()
		}
	})

	common.SetContextKey(c, constant.ContextKeyResponseStreamStatus, info.StreamStatus)
	info.StreamStatus.RequireTerminal()
	// A provider can disappear after delivering text without sending a failure
	// event. Make the broken turn visible to downstream retry controllers; never
	// disguise EOF/[DONE] without a terminal Responses outcome as completion.
	snapshot := info.StreamStatus.OutcomeSnapshot()
	if guardDelivery && c.Writer.Written() && snapshot.Response == relaycommon.ResponseOutcomeUnknown &&
		!snapshot.DownstreamWriteFailed && !snapshot.EndCanceled && c.Request.Context().Err() == nil {
		info.StreamStatus.MarkFailed("upstream_stream_interrupted", "server_error", http.StatusBadGateway)
		helper.GatewayInterruption(c, true)
	}
	usage := accumulator.Finish()
	if guardDelivery && !c.Writer.Written() && info.StreamStatus.ResponseOutcome() != "completed" {
		info.ResponsesUsageInfo = priorTools
		if deliveryError == nil {
			deliveryError = types.NewOpenAIError(fmt.Errorf("upstream stream ended before delivery"), service.SchedulerDeliveryFailureCode, http.StatusBadGateway)
		}
	}
	if deliveryError != nil || (c.Writer.Written() && (info.StreamStatus.ResponseOutcome() != "completed" || info.StreamStatus.HasErrors() || !info.StreamStatus.IsNormalEnd())) {
		phase := "before_delivery"
		if c.Writer.Written() {
			phase = "after_delivery"
		}
		reason := "upstream_stream_interrupted"
		if info.StreamStatus.ResponseFailed() {
			reason = "upstream_response_failed"
		}
		snapshot := info.StreamStatus.OutcomeSnapshot()
		source := "upstream"
		if !info.StreamStatus.ResponseFailed() && (snapshot.DownstreamWriteFailed || snapshot.EndCanceled) {
			reason, source = "request_context_done", "transport"
		}
		if diagnostic == nil {
			diagnostic = service.NewRelayDiagnostic(snapshot.ErrorCode, snapshot.ErrorType, "", "")
		}
		diagnostic.Cancellation = service.RelayCancellationSource(c)
		if !snapshot.ProtocolFailure {
			switch {
			case diagnostic.Cancellation == "scheduler_wait_timeout":
				reason, source = "scheduler_wait_timeout", "scheduler"
			case diagnostic.Cancellation != "":
				reason, source = "request_context_done", "transport"
			case snapshot.DownstreamWriteFailed:
				reason, source = "downstream_write_failed", "transport"
				diagnostic.Cancellation = "downstream_write_failed"
			}
		}
		diagnostic.Origin = source
		service.RequestPolicy(c).AddEvent(service.PolicyEvent{ChannelID: c.GetInt("channel_id"), ErrorCode: diagnostic.Code, Diagnostic: diagnostic, Decision: service.PolicyDecision{Action: "delivery_failure", Reason: reason, Source: source}, Delivery: &service.DeliveryFailure{FirstContentEvent: firstContentEvent, Phase: phase, ResponseStatus: info.StreamStatus.ResponseOutcome(), EndReason: string(info.StreamStatus.EndReason), InputTokens: usage.PromptTokens, OutputTokens: usage.CompletionTokens, UsageEstimated: info.PerformanceInputTokensEstimated || !usageReported}})
	}
	if deliveryError != nil {
		return nil, deliveryError
	}
	if !c.Writer.Written() && info.StreamStatus.ResponseOutcome() != string(relaycommon.ResponseOutcomeCompleted) {
		err := c.Request.Context().Err()
		if err == nil {
			err = fmt.Errorf("upstream stream ended before a deliverable response event")
		}
		return nil, types.NewOpenAIError(err, types.ErrorCodeEmptyResponse, http.StatusBadGateway)
	}
	return usage, nil
}

func rewriteSGLangResponsesCreatedAt(info *relaycommon.RelayInfo, payload []byte, path string, createdAt dto.IntValue) []byte {
	if info.GetChannelType() != constant.ChannelTypeSGLang {
		return payload
	}
	if !gjson.GetBytes(payload, path).Exists() {
		return payload
	}
	patched, err := sjson.SetBytes(payload, path, int(createdAt))
	if err != nil {
		return payload
	}
	return patched
}
