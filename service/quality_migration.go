package service

import (
	"net/http"
	"strings"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/model"
	"github.com/gin-gonic/gin"
	"github.com/tidwall/gjson"
)

// Field lookup and DTO decoding can disagree when a key appears twice.
// Reject ambiguous turn boundaries, including case variants.
func qualityTurnFieldsUnique(value gjson.Result) bool {
	if !value.IsObject() {
		return false
	}
	seen := make(map[string]bool)
	unique := true
	value.ForEach(func(key, _ gjson.Result) bool {
		field := strings.ToLower(key.String())
		if seen[field] {
			unique = false
			return false
		}
		seen[field] = true
		return true
	})
	return unique
}

// A new HTTP request may be a tool result. Only an explicit, final user text
// message (or the Responses shorthand for it) establishes a safe turn. Unknown
// formats, streams already in progress and private references keep their owner.
func qualityUserTurn(path string, body []byte) bool {
	root := gjson.ParseBytes(body)
	if !qualityTurnFieldsUnique(root) {
		return false
	}
	var messages gjson.Result
	switch path {
	case "/v1/responses":
		messages = root.Get("input")
		if messages.Type == gjson.String {
			return strings.TrimSpace(messages.String()) != ""
		}
	case "/v1/messages", "/v1/chat/completions":
		messages = root.Get("messages")
	default:
		return false
	}
	if !messages.IsArray() {
		return false
	}
	var last gjson.Result
	messages.ForEach(func(_, item gjson.Result) bool {
		last = item
		return true
	})
	if !qualityTurnFieldsUnique(last) || last.Get("role").String() != "user" || last.Get("tool_call_id").Exists() || last.Get("tool_calls").Exists() {
		return false
	}
	if kind := last.Get("type"); kind.Exists() && kind.String() != "message" {
		return false
	}
	content := last.Get("content")
	if content.Type == gjson.String {
		return strings.TrimSpace(content.String()) != ""
	}
	if !content.IsArray() {
		return false
	}
	hasText := false
	for _, part := range content.Array() {
		kind, value := part.Get("type").String(), part.Get("text")
		if !qualityTurnFieldsUnique(part) || kind != "text" && kind != "input_text" || value.Type != gjson.String {
			return false
		}
		hasText = hasText || strings.TrimSpace(value.String()) != ""
	}
	return hasText
}

func acquireQualityMigration(c *gin.Context, owner int, name, group string) *model.Channel {
	p := poolRequestFor(c)
	if p == nil || !p.text || p.model != name || p.owner != 0 || !common.MemoryCacheEnabled || channelSchedulerEngine == nil {
		return nil
	}
	target, ok := qualityMigrationTarget(c, owner)
	if !ok || target <= 0 || target == owner {
		return nil
	}
	state := schedulerRequest(c)
	meta, found := getChannelAffinityMeta(c)
	if !found || meta.observed == nil || meta.observed.channel != owner || meta.ExplicitStrict || RequestPolicy(c).SessionMode != "prefer" ||
		state.excluded[target] || !state.replayable || state.replayReason != "portable_request" || state.ownershipReason != "" ||
		state.retryUnsafeObserved || c.Request == nil || c.Request.Method != http.MethodPost || c.Request.Header.Get("Upgrade") != "" ||
		c.Request.Header.Get("X-Codex-Turn-State") != "" || c.Request.Context().Err() != nil || c.Writer.Written() ||
		c.GetString("expected_task_plugin_key") != "" || ShouldSkipRetryAfterChannelAffinityFailure(c) {
		return nil
	}
	if _, pinned, _ := GetChannelConstraints(c).ResolvedPin(); pinned || GetChannelConstraints(c).SuppressesRetry() {
		return nil
	}
	if recovery := conversationRecoveryRequestFor(c); recovery != nil && (recovery.attempt.Recovery || recovery.attempt.Migration || recovery.attempt.Reconstructed || recovery.attempt.PrivateHistory) {
		return nil
	}
	if lossy := lossyPrivateRequest(c); lossy != nil && (lossy.active || lossy.continuation || lossy.unsafeObserved || lossy.preserveChannel != 0) {
		return nil
	}
	body, err := common.GetBodyStorage(c)
	if err != nil || body.IsDisk() || body.Size() > largeRequestThreshold {
		return nil
	}
	data, err := body.Bytes()
	if err != nil || !qualityUserTurn(c.Request.URL.Path, data) {
		return nil
	}
	// Use memory admission here. SelectChannelForRequest and BeforePoolDispatch
	// still perform the existing final identity, group and permission checks.
	candidate, err := model.CacheGetChannel(target)
	if err != nil || candidate == nil || candidate.Status != common.ChannelStatusEnabled || candidate.ChannelInfo.IsMultiKey || model.IsChannelQuarantined(target) ||
		!poolChannelAllowed(c, name, group, candidate, false) || !model.IsChannelEnabledForGroupModel(group, name, target) {
		return nil
	}
	if allowed, _ := model.ChannelSatisfiesFilters(candidate, name, GetChannelConstraints(c).Filters); !allowed {
		return nil
	}
	lease, _ := channelSchedulerEngine.AcquireNewSessionAffinity(target, schedulerHealthModel(candidate, name), group)
	if lease == nil {
		return nil
	}
	if latest, eligible := qualityMigrationTarget(c, owner); !eligible || latest != target ||
		lease.Identity == "" || lease.Identity != schedulerCredentialFingerprint(candidate) || c.Request.Context().Err() != nil {
		lease.Release()
		return nil
	}
	state.lease, state.bindingState = lease, "quality_migration_pending"
	state.affinityChannelID, state.affinityGroup = 0, ""
	state.qualityMigration = true
	recordQualityMove(c, owner, target, "eligible")
	recordScheduledSelection(c, candidate, name, group, "quality_migration_pending", lease, nil, "quality")
	return candidate
}
