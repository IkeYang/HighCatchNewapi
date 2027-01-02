package service

import (
	"net/http"
	"strings"
	"time"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/constant"
	"github.com/QuantumNous/new-api/model"
	conversationrecovery "github.com/QuantumNous/new-api/pkg/conversation_recovery"
	"github.com/gin-gonic/gin"
	"github.com/tidwall/gjson"
)

const SchedulerDeliveryBufferContextKey = "channel_scheduler_delivery_buffer_duration"

func ScheduledDeliveryBuffer(c *gin.Context) time.Duration {
	value, _ := c.Get(SchedulerDeliveryBufferContextKey)
	delay, _ := value.(time.Duration)
	return delay
}

// Content readiness stops the first-content budget without allowing pings or
// committing buffered protocol events to the downstream writer.
func MarkScheduledResponseContent(c *gin.Context, buffering bool) {
	state := schedulerRequest(c)
	if state.firstContent != nil {
		state.firstContentOnce.Do(func() { close(state.firstContent) })
	}
	if buffering {
		state.bufferWindowStarted = true
	}
}

func DisallowScheduledStateRetry(c *gin.Context) {
	state := schedulerRequest(c)
	state.sameStateRetrySafe, state.retryUnsafeObserved = false, true
}

// This independent inspection must not stop at encrypted input: such requests
// can also contain hosted tools or background work with already-executed effects.
func schedulerSameStateRetrySafe(body []byte, path string) bool {
	if path != "/v1/responses" || !gjson.ValidBytes(body) {
		return false
	}
	root := gjson.ParseBytes(body)
	if !root.IsObject() || root.Get("background").Bool() || !root.Get("input").Exists() {
		return false
	}
	return conversationrecovery.ReadOnlyTools(root)
}

func selectBufferedStateRetry(c *gin.Context, retry *RetryParam) (*model.Channel, string, *ChannelSelectError) {
	state := schedulerRequest(c)
	group, id := state.transientRetryGroup, state.transientRetryChannel
	state.bufferStateRetry = false
	reject := func(reason string) (*model.Channel, string, *ChannelSelectError) {
		recordScheduledSelection(c, nil, retry.ModelName, group, reason, nil, nil, "buffer_same_channel")
		return nil, group, &ChannelSelectError{StatusCode: http.StatusServiceUnavailable, Message: reason}
	}
	if state.sameChannelRetryUsed || RequestPolicy(c).Attempts >= 2 || c.Request.Context().Err() != nil || c.Writer.Written() || !state.sameStateRetrySafe {
		return reject("buffered_state_retry_unavailable")
	}
	channel, err := model.CacheGetChannel(id)
	if err != nil || channel == nil || channel.Status != common.ChannelStatusEnabled || model.IsChannelQuarantined(id) || channel.ChannelInfo.IsMultiKey {
		return reject("buffered_state_channel_unavailable")
	}
	constraints := GetChannelConstraints(c)
	if constraints.SuppressesRetry() {
		return reject("buffered_state_retry_constrained")
	}
	if ok, _ := model.ChannelSatisfiesFilters(channel, retry.ModelName, constraints.Filters); !ok || !model.IsChannelEnabledForGroupModel(group, retry.ModelName, id) {
		return reject("buffered_state_channel_unavailable")
	}
	if state.bufferRetryIdentity == "" || schedulerCredentialFingerprint(channel) != state.bufferRetryIdentity {
		return reject("buffered_state_identity_changed")
	}
	lease, reason := AcquireScheduledCandidate(channel, retry.ModelName, true, group)
	if lease == nil {
		return reject(reason)
	}
	if lease.Identity != state.bufferRetryIdentity {
		lease.Release()
		return reject("buffered_state_identity_changed")
	}
	state.sameChannelRetryUsed, state.lease = true, lease
	if retry.TokenGroup == "auto" {
		common.SetContextKey(c, constant.ContextKeyAutoGroup, group)
	}
	state.bindingState = "buffered_state_retry"
	recordScheduledSelection(c, channel, retry.ModelName, group, "buffered_same_identity_retry", lease, nil, "buffer_same_channel")
	return channel, group, nil
}

// Unknown provider actions can have effects even when their bytes are buffered.

func ScheduledResponseEventReplaySafe(root gjson.Result) bool {
	if conversationrecovery.IsAdvisoryMetadataEvent(root) || conversationrecovery.IsAdvisoryQueuedEvent(root) {
		return true
	}
	items := append(root.Get("output").Array(), root.Get("response.output").Array()...)
	if item := root.Get("item"); item.IsObject() {
		items = append(items, item)
	}
	for _, item := range items {
		itemType := item.Get("type").String()
		if itemType == "error" && FixedGateway() && item.Get("error").IsObject() && !item.Get("action").Exists() && !item.Get("arguments").Exists() {
			continue
		}
		if itemType != "" && itemType != "message" && itemType != "reasoning" && itemType != "compaction" && itemType != "function_call" && itemType != "custom_tool_call" && itemType != "web_search_call" && itemType != "file_search_call" {
			return false
		}
	}
	eventType := root.Get("type").String()
	if eventType == "" {
		return true
	} // Invalid/error envelopes are handled by protocol validation.
	for _, prefix := range []string{"response.output_text.", "response.reasoning_text.", "response.reasoning_summary_text.", "response.reasoning_summary_part.", "response.content_part.", "response.refusal.", "response.function_call_arguments.", "response.custom_tool_call_input.", "response.output_item.", "response.web_search_call.", "response.file_search_call."} {
		if strings.HasPrefix(eventType, prefix) {
			return true
		}
	}
	switch eventType {
	case "response.created", "response.in_progress", "response.completed", "response.done", "response.failed", "response.incomplete", "error":
		return true
	case "response.error", "response.cancelled", "response.canceled", "server_error", "upstream_error", "rate_limit_error", "overloaded_error":
		// Only explicit failure events, after the output/action checks above.
		return FixedGateway()
	}
	return false
}
