package openai

import (
	"net/http"
	"strings"
	"time"

	relaycommon "github.com/QuantumNous/new-api/relay/common"
	"github.com/QuantumNous/new-api/relay/helper"
	"github.com/QuantumNous/new-api/relaykit/types"
	"github.com/QuantumNous/new-api/service"
	"github.com/gin-gonic/gin"
	"github.com/tidwall/gjson"
)

func gatewayFailedEnvelope(root gjson.Result) bool {
	if !root.IsObject() || root.Get("error").Type != gjson.Null || root.Get("response.error").Type != gjson.Null ||
		root.Get("status").String() == "failed" || root.Get("response.status").String() == "failed" || root.Get("success").Type == gjson.False ||
		service.GatewayOutputFault(root).Exists() {
		return true
	}
	switch root.Get("type").String() {
	case "error", "response.failed", "response.error", "response.cancelled", "response.canceled", "server_error", "invalid_request_error", "upstream_error", "rate_limit_error", "overloaded_error":
		return true
	}
	return false
}

func gatewayJSONStream(resp *http.Response) bool {
	media, _, _ := strings.Cut(strings.ToLower(resp.Header.Get("Content-Type")), ";")
	return strings.TrimSpace(media) == "application/json" || strings.HasSuffix(strings.TrimSpace(media), "+json")
}

// A role, a usage report or an empty choice is not a completion. Refusals,
// limit stops, audio and tool calls are legitimate responses in their own right.
func gatewayChatContent(choice gjson.Result, key string) bool {
	part := choice.Get(key)
	for _, field := range []string{"content", "reasoning_content", "reasoning", "refusal"} {
		v := part.Get(field)
		if v.Type == gjson.String && v.String() != "" || v.IsArray() && len(v.Array()) != 0 {
			return true
		}
	}
	switch choice.Get("finish_reason").String() {
	case "length", "content_filter":
		return true
	}
	return part.Get("function_call").IsObject() || part.Get("audio").IsObject() || part.Get("tool_calls.0").IsObject()
}

func gatewayValidChat(root gjson.Result) bool {
	if gatewayFailedEnvelope(root) || !root.Get("choices").IsArray() {
		return false
	}
	choices := root.Get("choices").Array()
	for _, choice := range choices {
		if !choice.Get("message").IsObject() || choice.Get("error").Type != gjson.Null || choice.Get("message.error").Type != gjson.Null ||
			choice.Get("finish_reason").String() == "error" || choice.Get("finish_reason").String() == "failed" || !gatewayChatContent(choice, "message") {
			return false
		}
	}
	return len(choices) > 0
}

func gatewayValidResponses(root gjson.Result) bool {
	if gatewayFailedEnvelope(root) {
		return false
	}
	switch root.Get("status").String() {
	case "in_progress", "queued":
		return root.Get("id").String() != ""
	case "incomplete":
		return root.Get("incomplete_details.reason").String() != "" && root.Get("output").IsArray()
	case "completed", "":
		for _, item := range root.Get("output").Array() {
			switch item.Get("type").String() {
			case "":
				continue
			case "message":
				if item.Get("content.0").IsObject() {
					return true
				}
			default:
				// Function calls, reasoning and provider tools can carry
				// legitimate output without a text message.
				return true
			}
		}
	}
	return false
}

// Operated exclusively by the scanner's serialized callbacks. The short
// initial window can catch an error behind a token without delaying a finished
// response. Never concatenate a replacement stream after writing to a client.
type gatewayChatDelivery struct {
	frames  []string
	bytes   int
	content bool
	failure *types.NewAPIError
}

func (g *gatewayChatDelivery) fail(info *relaycommon.RelayInfo, sr *helper.StreamResult, data string) {
	g.failure = service.GatewayProviderFailure(http.StatusOK, data)
	info.StreamStatus.MarkFailed(string(g.failure.GetErrorCode()), g.failure.ToOpenAIError().Type, g.failure.StatusCode)
	g.frames = nil
	sr.Stop(nil)
}

func (g *gatewayChatDelivery) flush(c *gin.Context, info *relaycommon.RelayInfo, sr *helper.StreamResult) {
	sr.CancelScheduled()
	outcome := info.StreamStatus.OutcomeSnapshot()
	if c.Request.Context().Err() != nil {
		sr.Stop(nil)
		return
	}
	if !g.content || outcome.HasErrors || outcome.Response == relaycommon.ResponseOutcomeFailed ||
		outcome.EndReason == relaycommon.StreamEndReasonTimeout || outcome.EndReason == relaycommon.StreamEndReasonScannerErr ||
		(sr.InputDrained() && outcome.Response != relaycommon.ResponseOutcomeCompleted) {
		g.fail(info, sr, "")
		return
	}
	info.MarkResponseDelivery()
	for _, frame := range g.frames {
		if err := HandleStreamFormat(c, info, frame, info.ChannelSetting.ForceFormat, info.ChannelSetting.ThinkingToContent); err != nil {
			sr.StopDownstream(err)
			return
		}
	}
	g.frames = nil
	g.bytes = 0
}

func (g *gatewayChatDelivery) accept(c *gin.Context, info *relaycommon.RelayInfo, sr *helper.StreamResult, data string) bool {
	root := gjson.Parse(data)
	if gatewayFailedEnvelope(root) {
		g.fail(info, sr, data)
		return false
	}
	choices := root.Get("choices")
	if !choices.IsArray() || !choices.Get("0").Exists() && !root.Get("usage").IsObject() {
		g.fail(info, sr, data)
		return false
	}
	hasContent, terminal := false, false
	for _, choice := range choices.Array() {
		finish := choice.Get("finish_reason").String()
		if choice.Get("error").Type != gjson.Null || choice.Get("delta.error").Type != gjson.Null || finish == "error" || finish == "failed" ||
			(!choice.Get("delta").IsObject() && finish == "") {
			g.fail(info, sr, data)
			return false
		}
		hasContent = hasContent || gatewayChatContent(choice, "delta")
		terminal = terminal || finish != ""
	}
	if !choices.Get("0").Exists() && !info.ShouldIncludeUsage {
		return true
	}
	// No new buffering after the first delivery.
	if c.Writer.Written() {
		if err := HandleStreamFormat(c, info, data, info.ChannelSetting.ForceFormat, info.ChannelSetting.ThinkingToContent); err != nil {
			sr.StopDownstream(err)
			return false
		}
		return true
	}
	if !g.content && hasContent {
		g.content = true
		service.MarkScheduledResponseContent(c, true)
		sr.Schedule(200*time.Millisecond, func(sr *helper.StreamResult) { g.flush(c, info, sr) })
	}
	if !g.content && (len(g.frames) >= 64 || g.bytes+len(data) > 256<<10) {
		g.fail(info, sr, "")
		return false
	}
	g.frames = append(g.frames, data)
	g.bytes += len(data)
	if terminal && g.content || len(g.frames) >= 64 || g.bytes >= 256<<10 {
		g.flush(c, info, sr)
	}
	return !sr.IsStopped()
}
