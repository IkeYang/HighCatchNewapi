package openai

import (
	conversationrecovery "github.com/QuantumNous/new-api/pkg/conversation_recovery"
	"github.com/tidwall/gjson"
)

// Only known empty protocol scaffolding is held back. Unknown events, tool
// items, encrypted output and non-empty deltas commit the response
// conservatively so an executed operation cannot be replayed.
func responsesPrelude(data string) bool {
	root := gjson.Parse(data)
	if conversationrecovery.IsAdvisoryMetadataEvent(root) || conversationrecovery.IsAdvisoryQueuedEvent(root) {
		return true
	}
	switch root.Get("type").String() {
	case "response.created", "response.in_progress":
		r := root.Get("response")
		return len(r.Get("output").Array()) == 0 && r.Get("error").Type == gjson.Null && r.Get("status").String() != "failed"
	case "response.output_item.added", "response.output_item.done":
		item := root.Get("item")
		kind := item.Get("type").String()
		return (kind == "message" || kind == "reasoning") &&
			len(item.Get("content").Array()) == 0 && len(item.Get("summary").Array()) == 0 &&
			!item.Get("encrypted_content").Exists()
	case "response.content_part.added", "response.reasoning_summary_part.added",
		"response.content_part.done", "response.reasoning_summary_part.done":
		part := root.Get("part")
		kind := part.Get("type").String()
		return (kind == "output_text" || kind == "summary_text") && part.Get("text").String() == "" && len(part.Get("annotations").Array()) == 0
	case "response.output_text.delta", "response.reasoning_summary_text.delta", "response.reasoning_text.delta", "response.refusal.delta":
		return root.Get("delta").String() == ""
	case "response.output_text.done", "response.reasoning_summary_text.done", "response.reasoning_text.done":
		return root.Get("text").String() == ""
	case "response.refusal.done":
		return root.Get("refusal").String() == ""
	}
	return false
}

// A JSON object is not necessarily a Responses event. Validate the structural
// fields we rely on before deciding that its first bytes are safe to deliver.
// Unknown named events remain conservative delivery boundaries.
func validResponsesDeliveryEvent(root gjson.Result) bool {
	if !root.IsObject() {
		return false
	}
	if failure := root.Get("error"); failure.Exists() && failure.Type != gjson.Null {
		return true
	}
	if failure := root.Get("response.error"); failure.Exists() && failure.Type != gjson.Null {
		return true
	}
	kind := root.Get("type")
	if kind.Type != gjson.String || kind.String() == "" {
		return false
	}
	switch kind.String() {
	case "response.created", "response.in_progress", "response.completed", "response.done":
		response := root.Get("response")
		if !response.IsObject() {
			return false
		}
		if output := response.Get("output"); output.Exists() && !output.IsArray() {
			return false
		}
		status := response.Get("status")
		if status.Exists() && status.Type != gjson.String {
			return false
		}
		if kind.String() == "response.completed" || kind.String() == "response.done" {
			switch status.String() {
			case "completed", "failed", "incomplete", "cancelled", "canceled":
				return true
			default:
				return false
			}
		}
		return status.String() != "completed"
	case "response.output_item.added", "response.output_item.done":
		item := root.Get("item")
		if !item.IsObject() || item.Get("type").Type != gjson.String || item.Get("type").String() == "" {
			return false
		}
		if item.Get("type").String() == "message" || item.Get("type").String() == "reasoning" {
			for _, key := range []string{"content", "summary"} {
				if value := item.Get(key); value.Exists() && !value.IsArray() {
					return false
				}
			}
		}
	case "response.content_part.added", "response.reasoning_summary_part.added",
		"response.content_part.done", "response.reasoning_summary_part.done":
		part := root.Get("part")
		return part.IsObject() && part.Get("type").Type == gjson.String && part.Get("type").String() != ""
	case "response.output_text.delta", "response.reasoning_summary_text.delta", "response.reasoning_text.delta", "response.refusal.delta",
		"response.function_call_arguments.delta", "response.custom_tool_call_input.delta":
		return root.Get("delta").Type == gjson.String
	case "response.output_text.done", "response.reasoning_summary_text.done", "response.reasoning_text.done":
		return root.Get("text").Type == gjson.String
	case "response.refusal.done":
		return root.Get("refusal").Type == gjson.String
	}
	return true
}

// User validation and output-limit failures cannot be repaired by changing
// channels. BPS protocol failures describe the provider bridge, not the client
// schema, and remain eligible for the scheduler's separate replay-safety check.
func responsesRequestRejected(kind, code, incompleteReason string) bool {
	if code == "basispoints_delivery_timeout" || code == "basispoints_protocol_error" {
		return false
	}
	if kind == "invalid_request_error" || kind == "content_policy_violation" || kind == "context_length_exceeded" {
		return true
	}
	switch code {
	case "invalid_request", "invalid_request_error", "request_schema_invalid", "missing_required_parameter", "unsupported_parameter",
		"content_policy_violation", "context_length_exceeded":
		return true
	}
	return incompleteReason == "max_output_tokens" || incompleteReason == "content_filter"
}
