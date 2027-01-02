package service

import (
	"errors"
	"io"
	"net/http"
	"strings"

	"github.com/QuantumNous/new-api/common"
	perfmetrics "github.com/QuantumNous/new-api/pkg/perf_metrics"
	"github.com/QuantumNous/new-api/relaykit/dto"
	"github.com/QuantumNous/new-api/relaykit/types"
	"github.com/tidwall/gjson"
)

// Classify failures where their source is known. Never promote an upstream
// account's credentials, error text, status or provider metadata to a client
// authentication failure. Local gateway errors do not carry this marker.
var errGatewayProvider = errors.New("upstream service unavailable")

// A client-facing response can differ from the status used for health,
// failover and the attempt ledger.
func RelayClientStatus(err *types.NewAPIError) int {
	if errors.Is(err, errGatewayProvider) {
		return http.StatusBadGateway
	}
	return err.StatusCode
}

type gatewayRejection struct{ repair string }

func (gatewayRejection) Error() string { return "upstream rejected request" }

// GatewayHTTPFailure also handles a stream request answered by an HTTP 200
// JSON error. Error bodies are diagnostic input only, bounded and not logged.
func GatewayHTTPFailure(resp *http.Response) *types.NewAPIError {
	defer CloseResponseBodyGracefully(resp)
	const limit = 64 << 10
	data, _ := io.ReadAll(io.LimitReader(resp.Body, limit+1))
	if resp.StatusCode == http.StatusBadRequest && len(data) <= limit && !strings.HasPrefix(strings.ToLower(resp.Header.Get("Content-Type")), "text/event-stream") {
		// Preserve the existing exact, unambiguous disk-cache recovery rule.
		var envelope dto.GeneralErrorResponse
		if common.Unmarshal(data, &envelope) == nil && common.GetJsonType(envelope.Error) == "object" {
			if detail := envelope.TryToOpenAIError(); detail != nil {
				err := types.WithOpenAIError(*detail, resp.StatusCode)
				perfmetrics.TagHTTPStorageFailure(err, data)
				if perfmetrics.IsStorageQuotaFailure(err) {
					return err
				}
			}
		}
	}
	return GatewayProviderFailure(resp.StatusCode, string(data))
}

// GatewayOutputFault inspects protocol objects, never model-generated text,
// tool arguments or arbitrary metadata. A later item can invalidate an
// otherwise well-formed completion. Do not stop at the first text item.
func GatewayOutputFault(root gjson.Result) gjson.Result {
	if !root.IsObject() {
		return gjson.Result{}
	}
	for _, choice := range root.Get("choices").Array() {
		if detail := choice.Get("error"); detail.Type != gjson.Null {
			return detail
		}
		for _, field := range []string{"message", "delta"} {
			if fault := gatewayItemFault(choice.Get(field)); fault.Exists() {
				return fault
			}
		}
	}
	for _, field := range []string{"item", "part"} {
		if fault := gatewayItemFault(root.Get(field)); fault.Exists() {
			return fault
		}
	}
	for _, response := range []gjson.Result{root, root.Get("response")} {
		if !response.IsObject() {
			continue
		}
		for _, item := range response.Get("output").Array() {
			if fault := gatewayItemFault(item); fault.Exists() {
				return fault
			}
		}
		switch response.Get("status").String() {
		case "cancelled", "canceled":
			return response
		case "incomplete":
			details := response.Get("incomplete_details")
			if details.Get("reason").String() != "max_output_tokens" {
				if details.IsObject() {
					return details
				}
				return response
			}
		}
	}
	return gjson.Result{}
}

func gatewayItemFault(item gjson.Result) gjson.Result {
	if !item.IsObject() {
		return gjson.Result{}
	}
	if fault := gatewayPartFault(item); fault.Exists() {
		return fault
	}
	if parts := item.Get("content"); parts.IsArray() {
		for _, part := range parts.Array() {
			if fault := gatewayPartFault(part); fault.Exists() {
				return fault
			}
		}
	}
	return gjson.Result{}
}

func gatewayPartFault(part gjson.Result) gjson.Result {
	if !part.IsObject() {
		return gjson.Result{}
	}
	if detail := part.Get("error"); detail.Type != gjson.Null {
		return detail
	}
	switch part.Get("type").String() {
	case "error", "response.error", "server_error", "upstream_error", "invalid_request_error":
		return part
	}
	if part.Get("status").String() == "failed" {
		return part
	}
	return gjson.Result{}
}

// GatewayProviderFailure is called only on a failed envelope or a malformed
// result, never on generated text. HTTP, JSON and SSE use the same ordering.
// Policy and input rejections precede capacity failures, even for 5xx wrappers.
func GatewayProviderFailure(status int, data string) *types.NewAPIError {
	root := gjson.Parse(data)
	detail := root.Get("response.error")
	if detail.Type == gjson.Null {
		detail = root.Get("error")
	}
	if detail.Type == gjson.Null {
		detail = GatewayOutputFault(root)
	}
	if detail.Type == gjson.Null {
		detail = root
	}
	code, kind := detail.Get("code").String(), detail.Get("type").String()
	if code == "" {
		code = root.Get("code").String()
	}
	if reason := detail.Get("reason").String(); reason == "content_filter" || reason == "content_policy_violation" {
		code = reason
	}
	if kind == "" {
		kind = root.Get("type").String()
	}
	code = strings.ToLower(code)
	kind = strings.ToLower(kind)
	message := detail.Get("message").String()
	if message == "" {
		message = root.Get("detail").String()
	}
	if message == "" && detail.Type == gjson.String {
		message = detail.String()
	}
	if message == "" {
		message = root.Get("message").String()
	}
	if !root.IsObject() {
		message = data
	}
	message = message[:min(len(message), 16384)]
	text := strings.ToLower(message)
	if code == "" {
		code = "upstream_error"
	}
	if kind == "" || kind == "error" || kind == "response.failed" {
		kind = "upstream_error"
	}
	policy := status == http.StatusUnavailableForLegalReasons || gatewayPolicyRejection(code, kind, text) ||
		gatewayPolicyRejection(strings.ToLower(root.Get("code").String()), strings.ToLower(root.Get("type").String()), strings.ToLower(root.Get("message").String()))
	if nested := root.Get("error"); nested.IsObject() {
		policy = policy || gatewayPolicyRejection(strings.ToLower(nested.Get("code").String()), strings.ToLower(nested.Get("type").String()), strings.ToLower(nested.Get("message").String()))
	}
	// Preserve the existing safety-fee decision without persisting the message.
	if strings.Contains(message, CSAMViolationMarker) || strings.Contains(message, ContentViolatesUsageMarker) {
		code = string(types.ErrorCodeViolationFeeGrokCSAM)
	}
	if IsViolationFeeCode(types.ErrorCode(code)) {
		return types.WithOpenAIError(types.OpenAIError{Code: DiagnosticCategory(code), Type: DiagnosticCategory(code), Message: "upstream rejected request"}, http.StatusBadRequest, types.ErrOptionWithSkipRetry())
	}
	switch code {
	case "token_expired", "token_revoked", "api_key_invalid", "api_key_expired", "invalid_authentication":
		code = "invalid_api_key"
	}
	errInfo := types.OpenAIError{Code: DiagnosticCategory(code), Type: DiagnosticCategory(kind), Message: message, Param: detail.Get("param").String()}
	raw := types.WithOpenAIError(errInfo, status)
	// Keep only the context-repair category. The repair path separately
	// requires a verified checkpoint, a safe request and a remaining budget.
	repair := migrationFailureClass(raw)
	rejected := policy || status == http.StatusRequestEntityTooLarge || repair != "" ||
		retryFailureIsRequestRejection(raw) || gatewayInputRejection(code, kind, text)
	if !rejected && status >= 400 && status < 500 {
		switch status {
		case http.StatusUnauthorized, http.StatusPaymentRequired, http.StatusForbidden, http.StatusNotFound,
			http.StatusRequestTimeout, http.StatusTooManyRequests:
			// Provider identity, route and temporary limits are account-local.
		case http.StatusUnprocessableEntity:
			// The supplier has no route at its configured price. Keep the
			// original budget and select only from V7's admitted same-pool set.
			if kind == "api_error" && strings.HasPrefix(text, "no provider ") && strings.Contains(text, "your price limit") && strings.Contains(text, "this model") {
				errInfo.Code = "model_not_available"
			} else {
				rejected = !providerLocalRetryFailure(raw)
			}
		case http.StatusBadRequest:
			temporary := upstreamTemporaryBadRequest(raw)
			rejected = !providerLocalRetryFailure(raw) && !temporary
			if temporary {
				errInfo.Code = "service_unavailable"
			}
		default:
			rejected = !providerLocalRetryFailure(raw) && !strings.Contains(text, "temporarily unavailable")
		}
	}
	errInfo.Param = ""
	if rejected {
		if status != http.StatusRequestEntityTooLarge && status != http.StatusUnprocessableEntity && status != http.StatusUnavailableForLegalReasons {
			status = http.StatusBadRequest
		}
		if policy {
			errInfo.Code, repair = "content_policy_violation", ""
		}
		errInfo.Type = "invalid_request_error"
		reason := gatewayRejection{repair: repair}
		errInfo.Message = reason.Error()
		err := types.WithOpenAIError(errInfo, status, types.ErrOptionWithSkipRetry())
		err.Err = reason
		return err
	}
	if status < 400 || status > 599 {
		status = http.StatusBadGateway
	}
	errInfo.Message = errGatewayProvider.Error()
	err := types.WithOpenAIError(errInfo, status)
	err.Err = errGatewayProvider
	return err
}

func gatewayPolicyRejection(code, kind, text string) bool {
	for _, value := range []string{code, kind} {
		switch value {
		case "content_policy_violation", "content_filter", "content_blocked", "prompt_blocked", "invalid_prompt",
			"safety_violation", "safety_error", "moderation_blocked", "request_rejected", "policy_violation":
			return true
		}
	}
	for _, term := range []string{"content policy", "content_policy", "content safety", "safety policy", "usage policy", "content filter", "content moderation", "content review", "prompt was flagged", "content was flagged", "request blocked", "invalid prompt", "invalid_prompt", "安全策略", "内容安全", "提示词安全", "违规内容", "内容审核", "内容被拦截"} {
		if strings.Contains(text, term) {
			return true
		}
	}
	return false
}

func gatewayInputRejection(code, kind, text string) bool {
	if strings.Contains(text, "encrypted") && (strings.Contains(text, "owner") || strings.Contains(text, "credentials changed")) ||
		strings.Contains(text, "do not") && strings.Contains(text, "retry the same request") {
		return true
	}
	switch code {
	case "invalid_value", "unsupported_value", "invalid_argument", "bad_request", "invalid_parameter",
		"request_too_large", "payload_too_large", "invalid_tool_call", "tool_call_not_found":
		return true
	}
	switch kind {
	case "invalid_argument", "context_length_exceeded", "unsupported_parameter", "invalid_request":
		return true
	}
	for _, term := range []string{"context length", "context window", "context limit", "context_length_exceeded", "prompt is too long", "input is too large", "invalid request parameter", "missing required parameter", "request validation failed", "request parameters are invalid", "encrypted content", "encrypted function output", "tool history is incomplete", "no tool output found", "previous_response_id", "input is invalid", "invalid parameter", "tool call history", "requires the original account", "conversation history is unavailable", "complete context", "replay is not allowed", "do not retry", "request was cancelled", "上下文限制", "请求参数不符合"} {
		if strings.Contains(text, term) {
			return true
		}
	}
	return false
}
