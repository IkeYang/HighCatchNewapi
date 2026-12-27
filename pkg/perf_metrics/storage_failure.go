package perfmetrics

import (
	"net/http"
	"slices"
	"strings"

	"github.com/QuantumNous/new-api/relaykit/types"
	"github.com/tidwall/gjson"
)

const StorageQuotaFailure = "upstream_storage_quota"

// This private tag is attached only at the upstream HTTP parser. A locally
// constructed error, a display wrapper and a code-only SSE event cannot earn it.
type storageQuotaFailure struct{ error }

// TagHTTPStorageFailure checks the original envelope before a channel's optional
// status remapping. Retain the original protocol tuple and error text.
func TagHTTPStorageFailure(err *types.NewAPIError, body []byte) {
	if err == nil || err.StatusCode != http.StatusBadRequest || err.GetErrorType() != types.ErrorTypeOpenAIError || err.GetErrorCode() != "invalid_request" {
		return
	}
	upstream, ok := err.RelayError.(types.OpenAIError)
	if !ok || upstream.Param != "" || len(upstream.Metadata) != 0 ||
		!strings.EqualFold(strings.Join(strings.Fields(upstream.Message), " "), "disk cache quota exceeded") {
		return
	}
	// Reject ambiguous envelopes, including duplicate keys and conflicting
	// top-level or nested diagnostics even if a decoder discarded them.
	root := gjson.ParseBytes(body)
	if !onlyStorageFields(root, "error", "request_id") {
		return
	}
	detail := root.Get("error")
	if !onlyStorageFields(detail, "type", "code", "message", "param") ||
		detail.Get("code").String() != "invalid_request" || detail.Get("message").String() != upstream.Message {
		return
	}
	switch detail.Get("type").String() {
	case "invalid_request", "invalid_request_error", "upstream_error", "server_error":
		err.Err = storageQuotaFailure{err.Err}
	}
}

func onlyStorageFields(object gjson.Result, fields ...string) bool {
	if !object.IsObject() {
		return false
	}
	seen := make(map[string]bool, len(fields))
	valid := true
	object.ForEach(func(key, value gjson.Result) bool {
		name := key.String()
		if seen[name] || !slices.Contains(fields, name) || (name == "request_id" && value.Type != gjson.String) {
			valid = false
			return false
		}
		seen[name] = true
		return true
	})
	return valid
}

func IsStorageQuotaFailure(err *types.NewAPIError) bool {
	if err == nil || err.GetErrorType() != types.ErrorTypeOpenAIError || err.GetErrorCode() != "invalid_request" {
		return false
	}
	_, tagged := err.Err.(storageQuotaFailure)
	return tagged
}
