package service

import (
	"errors"
	"io"
	"net/http"
	"os"
	"slices"
	"strconv"
	"strings"
	"sync"

	"sync/atomic"
	"time"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/constant"
	"github.com/QuantumNous/new-api/model"
	recovery "github.com/QuantumNous/new-api/pkg/conversation_recovery"
	perfmetrics "github.com/QuantumNous/new-api/pkg/perf_metrics"
	relaycommon "github.com/QuantumNous/new-api/relay/common"
	"github.com/QuantumNous/new-api/relaykit/dto"
	"github.com/QuantumNous/new-api/relaykit/types"
	"github.com/gin-gonic/gin"
	"github.com/tidwall/gjson"
)

const conversationRecoveryContextKey = "conversation_recovery_attempt"

type conversationRecoveryRuntime struct {
	store         *recovery.Store
	stop          chan struct{}
	migrationPath string
}

type conversationRecoveryRequest struct {
	storageRebuilt *dto.OpenAIResponsesRequest
	store          *recovery.Store
	attempt        *recovery.Attempt
	started        bool
	finished       bool
	lastChannel    int
	lastRetryable  bool
	observed       bool
}

var conversationRecoveryCurrent atomic.Pointer[conversationRecoveryRuntime]
var conversationRecoveryUnavailable atomic.Bool

// InitConversationRecovery is opt-in. It only opens the configured local
// checkpoint directory; it never contacts an upstream or changes routing data.
func InitConversationRecovery(schedulerPath string) {
	if os.Getenv("CONVERSATION_RECOVERY_ENABLED") != "true" {
		return
	}
	cfg := recovery.DefaultConfig()
	cfg.ProducerIdentity = responseStateCurrentChannelIdentity
	cfg.Path = os.Getenv("CONVERSATION_RECOVERY_PATH")
	if cfg.Path == "" {
		cfg.Path = schedulerPath + ".recovery"
	}
	settings := []struct {
		name            string
		fallback, upper int64
	}{
		{"CONVERSATION_RECOVERY_MAX_BYTES", 256 << 20, 8 << 30},
		{"CONVERSATION_RECOVERY_MAX_TURN_BYTES", 16 << 20, 128 << 20},
		{"CONVERSATION_RECOVERY_TTL_SECONDS", 86400, 604800},
		{"CONVERSATION_RECOVERY_RETRY_TTL_SECONDS", 600, 3600},
		{"CONVERSATION_RECOVERY_MAX_ATTEMPTS", 5, 20},
	}
	values := make([]int64, len(settings))
	for i, setting := range settings {
		value := setting.fallback
		if raw := os.Getenv(setting.name); raw != "" {
			parsed, err := strconv.ParseInt(raw, 10, 64)
			if err != nil || parsed < 1 || parsed > setting.upper {
				conversationRecoveryUnavailable.Store(true)
				common.SysError("conversation recovery configuration is invalid")
				return
			}
			value = parsed
		}
		values[i] = value
	}
	cfg.MaxBytes, cfg.MaxTurnBytes = values[0], int(values[1])
	cfg.TTL, cfg.RetryTTL = time.Duration(values[2])*time.Second, time.Duration(values[3])*time.Second
	cfg.MaxAttempts = int(values[4])
	store, err := recovery.New(cfg)
	if err != nil {
		conversationRecoveryUnavailable.Store(true)
		common.SysError("conversation recovery storage could not be opened")
		return
	}
	runtime := &conversationRecoveryRuntime{store: store, stop: make(chan struct{}), migrationPath: cfg.Path + ".migration.json"}
	if err := loadMigrationBindings(runtime.migrationPath); err != nil {
		common.SysError("conversation migration state could not be loaded")
	}
	if !conversationRecoveryCurrent.CompareAndSwap(nil, runtime) {
		_ = store.Close()
		return
	}
	conversationRecoveryUnavailable.Store(false)
	go func() {
		ticker := time.NewTicker(time.Minute)
		defer ticker.Stop()
		for {
			select {
			case <-runtime.stop:
				return
			case <-ticker.C:
				if err := store.Prune(); err != nil {
					common.SysError("conversation recovery cleanup failed")
				}
			}
		}
	}()
}

func CloseConversationRecovery() error {
	if runtime := conversationRecoveryCurrent.Swap(nil); runtime != nil {
		close(runtime.stop)
		if err := saveMigrationBindings(runtime.migrationPath); err != nil {
			common.SysError("conversation migration state could not be persisted")
		}
		return runtime.store.Close()
	}
	return nil
}

func conversationRecoveryRequestFor(c *gin.Context) *conversationRecoveryRequest {
	if c == nil {
		return nil
	}
	value, _ := c.Get(conversationRecoveryContextKey)
	request, _ := value.(*conversationRecoveryRequest)
	return request
}

// PrepareConversationRecovery runs after authorization and before initial
// selection/DTO parsing. Only the native Responses HTTP route is supported.
func PrepareConversationRecovery(c *gin.Context, modelName, group string) *ChannelSelectError {
	if c == nil || c.Request == nil || c.Request.Method != http.MethodPost || c.Request.URL.Path != "/v1/responses" ||
		c.Request.Header.Get("Upgrade") != "" || !ChannelSchedulerEnabled() {
		return nil
	}
	if _, exists := c.Get(conversationRecoveryContextKey); exists {
		return nil
	}
	c.Set(conversationRecoveryContextKey, (*conversationRecoveryRequest)(nil))
	runtime := conversationRecoveryCurrent.Load()
	if runtime == nil {
		if conversationRecoveryUnavailable.Load() {
			return recoverySelectionError("conversation_recovery_storage_unavailable")
		}
		return nil
	}
	if _, pinned, _ := GetChannelConstraints(c).ResolvedPin(); pinned || GetChannelConstraints(c).SuppressesRetry() {
		return nil
	}
	// An auto-group token without cross-group retry permission needs a saved
	// per-turn group constraint. Until supported, retain its existing behavior.
	if group == "auto" && !common.GetContextKeyBool(c, constant.ContextKeyTokenCrossGroupRetry) {
		return nil
	}
	userID, tokenID := common.GetContextKeyInt(c, constant.ContextKeyUserId), common.GetContextKeyInt(c, constant.ContextKeyTokenId)
	if userID <= 0 || tokenID <= 0 {
		return nil
	}
	storage, err := common.GetBodyStorage(c)
	if err != nil {
		return recoverySelectionError("conversation_recovery_body_unavailable")
	}
	if storage.Size() > int64(runtime.store.MaxTurnBytes()) {
		RequestPolicy(c).AddEvent(PolicyEvent{Decision: PolicyDecision{Action: "observe", Reason: "recovery_request_too_large", Source: "conversation_recovery"}})
	}
	var body []byte
	if storage.Size() <= largeRequestThreshold {
		body, err = storage.Bytes()
		if err != nil {
			return recoverySelectionError("conversation_recovery_body_unavailable")
		}
	}
	scopeParts := []any{userID, tokenID, modelName, group}
	if group == "auto" {
		scopeParts = append(scopeParts, GetRequestAutoGroups(c, common.GetContextKeyString(c, constant.ContextKeyUserGroup)))
	}
	scope, _ := common.Marshal(poolScope(c, "conversation", scopeParts))
	prepareLossyPrivateState(c, modelName, group)
	prepareOriginalCacheOwner(c, modelName, group)
	prepare := runtime.store.Prepare
	if lossy := lossyPrivateRequest(c); lossy != nil && lossy.preserveChannel > 0 {
		prepare = runtime.store.PrepareOriginal
	}
	prepareAttempt := func() (*recovery.Attempt, error) {
		if storage.Size() > largeRequestThreshold {
			inspection, readErr := inspectLargeRequest(c, storage)
			if readErr != nil {
				return nil, readErr
			}
			return runtime.store.PrepareLarge(string(scope), inspection.Digest)
		}
		return prepare(string(scope), body)
	}
	attempt, err := prepareAttempt()
	// The final response can reach the client just before deferred settlement
	// releases this turn. Serialize that short tail instead of exposing a 503.
	settleDeadline := time.Now().Add(500 * time.Millisecond)
	for errors.Is(err, recovery.ErrInFlight) && time.Now().Before(settleDeadline) {
		timer := time.NewTimer(25 * time.Millisecond)
		select {
		case <-c.Request.Context().Done():
			timer.Stop()
			return recoverySelectionError("request_context_done")
		case <-timer.C:
		}
		attempt, err = prepareAttempt()
	}
	if errors.Is(err, recovery.ErrProducerChanged) && LossyPrivateFallbackAvailable(c) {
		attempt, err = runtime.store.PrepareMigration(string(scope), body)
	}
	if err != nil {
		switch {
		case errors.Is(err, recovery.ErrInFlight):
			return recoverySelectionError("conversation_recovery_request_in_flight")
		case errors.Is(err, recovery.ErrBudget):
			return recoverySelectionError("conversation_recovery_budget_exhausted")
		case errors.Is(err, recovery.ErrCapacity):
			return recoverySelectionError("conversation_recovery_capacity_exceeded")
		case errors.Is(err, recovery.ErrUnsafe):
			return recoverySelectionError("conversation_recovery_unsafe_to_repeat")
		}
		return recoverySelectionError("conversation_recovery_unavailable")
	}
	if attempt.Reason == "recovery_producer_identity_changed" && !LossyPrivateFallbackAvailable(c) {
		runtime.store.Cancel(attempt)
		return recoverySelectionError("conversation_recovery_identity_changed")
	}
	if attempt.Reason != "" && attempt.Reason != "capture_ready" && !attempt.Reconstructed && LossyPrivateFallbackAvailable(c) {
		if err := runtime.store.EnableMigration(attempt); err != nil {
			return recoverySelectionError("conversation_migration_ledger_unavailable")
		}
	}
	request := &conversationRecoveryRequest{store: runtime.store, attempt: attempt}
	c.Set(conversationRecoveryContextKey, request)
	if lossyPrivateRequest(c) != nil {
		started, attempts, lastChannel, switches := runtime.store.RetryHistory(attempt)
		if !started.IsZero() {
			schedulerRequest(c).cacheStarted = started
		}
		schedulerRequest(c).cacheAttempts = attempts
		schedulerRequest(c).migrationLastChannel = lastChannel
		schedulerRequest(c).migrationSwitches = switches
	}

	preserveOriginal := !attempt.Recovery && lossyPrivateRequest(c) != nil && lossyPrivateRequest(c).preserveChannel > 0
	if !attempt.Recovery && !attempt.Reconstructed && attempt.PrivateHistory && !preserveOriginal {
		ownerID, ownerGroup, found := preferredResponseStateOwner(c, modelName, group)
		needsMigration := ResponseStateOwnershipConflict(c)
		if c.GetBool(responseStateIdentityChangedKey) {
			if !LossyPrivateFallbackAvailable(c) {
				runtime.store.Cancel(attempt)
				request.finished = true
				return recoverySelectionError("conversation_recovery_identity_changed")
			}
			if migrationErr := runtime.store.EnableMigration(attempt); migrationErr != nil {
				return recoverySelectionError("conversation_migration_ledger_unavailable")
			}
			needsMigration = true
		}
		if found {
			owner, ownerErr := model.CacheGetChannel(ownerID)
			if ownerErr != nil || owner == nil || owner.Status != common.ChannelStatusEnabled || model.IsChannelQuarantined(ownerID) {
				needsMigration = true
			} else {
				percent, health, registered := channelSchedulerEngine.NewSessionAdmission(ownerID, schedulerHealthModel(owner, modelName), ownerGroup)
				needsMigration = needsMigration || registered && (percent == 0 || health == "open" || health == "half_open")
				if !model.IsChannelEnabledForGroupModel(ownerGroup, modelName, ownerID) {
					needsMigration = true
				}
				for _, view := range channelSchedulerEngine.Snapshot().Channels {
					if view.ID == ownerID && (view.Policy.Mode == "drain" || view.Policy.Mode == "paused") {
						needsMigration = true
					}
				}
			}
		}
		if needsMigration {
			rebuilt, rebuildErr := runtime.store.Reconstruct(attempt)
			if rebuildErr != nil {
				runtime.store.Cancel(attempt)
				request.finished = true
				if !LossyPrivateFallbackAvailable(c) {
					return recoverySelectionError("conversation_recovery_context_unavailable")
				}
				request.finished = false
				if migrationErr := runtime.store.EnableMigration(attempt); migrationErr != nil {
					return recoverySelectionError("conversation_migration_ledger_unavailable")
				}
			}
			if rebuilt {
				// Only request-local ambiguity is discarded. The persistent
				// owner registry changes only when the replacement succeeds.
				delete(c.Keys, responseStateConflictKey)
			}
		}
	}
	if (attempt.Recovery || attempt.Reconstructed) && !attempt.Migration {
		// The store only supplies a complete, independently replayable body.
		if !schedulerBodyReplayable(attempt.Body, c.Request.URL.Path) {
			runtime.store.Cancel(attempt)
			request.finished = true
			return recoverySelectionError("conversation_recovery_context_incomplete")
		}
		replacement, err := common.CreateBodyStorage(attempt.Body)
		if err != nil {
			return recoverySelectionError("conversation_recovery_body_unavailable")
		}
		_ = storage.Close()
		c.Set(common.KeyBodyStorage, replacement)
		c.Set(common.KeyRequestBody, attempt.Body)
		c.Request.Body = io.NopCloser(replacement)
		c.Request.GetBody = replacement.NewReader
		c.Request.ContentLength = replacement.Size()
		c.Request.Header.Del("Content-Length")
		// Discard only request-local classification; persisted ownership remains
		// unchanged until a successful response establishes its actual producer.
		delete(c.Keys, schedulerRequestContextKey)
		state := schedulerRequest(c)
		for _, id := range attempt.Excluded {
			state.excluded[id] = true
		}
		source := "downstream_retry"
		if attempt.HealthyOnly {
			source = "trusted_history"
		}
		RequestPolicy(c).AddEvent(PolicyEvent{Decision: PolicyDecision{Action: "recover", Reason: "conversation_checkpoint_reconstructed", Source: source}})
	} else if attempt.Reason != "" {
		RequestPolicy(c).AddEvent(PolicyEvent{Decision: PolicyDecision{Action: "observe", Reason: attempt.Reason, Source: "conversation_recovery"}})
		if attempt.Diagnostic != "" {
			RequestPolicy(c).AddEvent(PolicyEvent{Decision: PolicyDecision{Action: "observe", Reason: "recovery_input_" + attempt.Diagnostic, Source: "conversation_recovery"}})
		}
	}
	return nil
}

func recoverySelectionError(reason string) *ChannelSelectError {
	return &ChannelSelectError{StatusCode: http.StatusServiceUnavailable, Code: types.ErrorCode(reason), Message: reason}
}

func IsConversationRecoveryRetry(c *gin.Context) bool {
	request := conversationRecoveryRequestFor(c)
	return request != nil && request.attempt.Recovery && !request.attempt.Migration
}

func StartConversationRecoveryAttempt(c *gin.Context, channelID int) *types.NewAPIError {
	request := conversationRecoveryRequestFor(c)
	if request == nil {
		return nil
	}
	selectedIdentity := ""
	if lease := schedulerRequest(c).lease; lease != nil {
		if decision := lease.Decision(); decision != nil {
			for _, candidate := range decision.Candidates {
				if candidate.Selected && candidate.ChannelID == channelID {
					selectedIdentity = lease.Identity
					break
				}
			}
		}
	}
	if lossy := lossyPrivateRequest(c); lossy != nil && !lossy.active && lossy.preserveChannel == channelID && selectedIdentity != lossy.preserveIdentity {
		return types.NewErrorWithStatusCode(errors.New("cache owner identity changed before dispatch"), types.ErrorCode("conversation_recovery_attempt_unavailable"), http.StatusServiceUnavailable, types.ErrOptionWithSkipRetry())
	}
	if err := request.store.StartAttempt(request.attempt, channelID, selectedIdentity); err != nil {
		if errors.Is(err, recovery.ErrIdentityUnavailable) && !request.attempt.Reconstructed && !request.attempt.Recovery {
			request.store.Cancel(request.attempt)
			request.finished = true
			RequestPolicy(c).AddEvent(PolicyEvent{Decision: PolicyDecision{Action: "observe", Reason: "recovery_capture_identity_unavailable", Source: "conversation_recovery"}})
			return nil
		}
		return types.NewErrorWithStatusCode(errors.New("conversation_recovery_attempt_unavailable"), types.ErrorCode("conversation_recovery_attempt_unavailable"), http.StatusServiceUnavailable, types.ErrOptionWithSkipRetry())
	}
	request.started = true
	request.observed = false
	return nil
}

func ObserveConversationRecoveryOutput(c *gin.Context, data []byte) {
	if lossy := lossyPrivateRequest(c); lossy != nil {
		root := gjson.ParseBytes(data)
		kind := root.Get("type").String()
		if strings.HasPrefix(kind, "response.function_call_arguments.") || strings.HasPrefix(kind, "response.custom_tool_call_input.") {
			lossy.clientToolObserved = true
		}
		items := append(root.Get("response.output").Array(), root.Get("output").Array()...)
		if item := root.Get("item"); item.IsObject() {
			items = append(items, item)
		}
		for _, item := range items {
			if kind := item.Get("type").String(); kind == "function_call" || kind == "custom_tool_call" {
				lossy.clientToolObserved = true
			}
		}
		if !ScheduledResponseEventReplaySafe(gjson.ParseBytes(data)) {
			lossy.unsafeObserved = true
		}
		if lossy.active || (conversationRecoveryRequestFor(c) != nil && conversationRecoveryRequestFor(c).attempt.Migration) {
			// Keep counting the replacement in the original turn budget, but
			// never attach its reduced context to a full-history checkpoint.
			if request := conversationRecoveryRequestFor(c); request != nil {
				request.observed = true
			}
			return
		}
	}
	if request := conversationRecoveryRequestFor(c); request != nil {
		request.observed = true
		request.store.Observe(request.attempt, data)
	}
}

func FinishConversationRecoveryAttempt(c *gin.Context, info *relaycommon.RelayInfo, apiErr *types.NewAPIError) {
	request := conversationRecoveryRequestFor(c)
	if request == nil || !request.started {
		return
	}
	assessment := perfmetrics.AssessRelayOutcome(c.Request.Context(), info, apiErr)
	success := assessment.UserOutcome == "completed"
	retryable := assessment.HealthOutcome == perfmetrics.OutcomeFailure && assessment.Attribution == "upstream" && !schedulerRequest(c).retryUnsafeObserved
	if lossy := lossyPrivateRequest(c); lossy != nil && (lossy.unsafeObserved || lossy.clientToolObserved && (c.Writer.Written() || c.GetBool("conversation_recovery_output_delivered"))) {
		// Reduced-context output is not captured by the store, so explicitly
		// retain its side-effect boundary across downstream retries as well.
		retryable = false
	}
	// Converted Responses adapters that do not expose raw native events cannot
	// prove whether an already delivered stream executed a tool action.
	if info != nil && info.IsStream && c.Writer.Written() && !request.observed {
		retryable = false
	}
	if apiErr != nil && types.IsSkipRetryError(apiErr) {
		retryable = false
	}
	// A later downstream retry must not bypass an explicit strict rule,
	// delivery or ownership guard just because health attribution changed.
	if retryable && perfmetrics.IsStorageQuotaFailure(apiErr) && storageRetryGuard(c, apiErr).Action == "stop" {
		retryable = false
	}
	request.lastChannel, request.lastRetryable = c.GetInt("channel_id"), retryable
	if err := request.store.FinishAttempt(request.attempt, request.lastChannel, success, retryable); err != nil {
		common.SysError("conversation recovery attempt could not be saved")
	}
}

func CompleteConversationRecovery(c *gin.Context, info *relaycommon.RelayInfo, apiErr *types.NewAPIError) {
	request := conversationRecoveryRequestFor(c)
	if request == nil || request.finished {
		return
	}
	request.finished = true
	if !request.started {
		request.store.Cancel(request.attempt)
		return
	}
	success := perfmetrics.RelayCompletedNormally(c.Request.Context(), info, apiErr)
	if err := request.store.Complete(request.attempt, request.lastChannel, success, request.lastRetryable); err != nil {
		common.SysError("conversation recovery checkpoint could not be saved")
	}
}

func CancelConversationRecovery(c *gin.Context) {
	request := conversationRecoveryRequestFor(c)
	if request != nil && !request.finished {
		request.finished = true
		request.store.Cancel(request.attempt)
	}
}

const lossyPrivateStateKey = "lossy_private_state_fallback"
const lossyPrivateStateMaxBytes = 16 << 20
const lossyPrivateStateMaxEntries = 10000
const lossyPrivateStateTotalBytes int64 = 64 << 20

var lossyPrivateReserved atomic.Int64

type lossyPrivateState struct {
	observedBindings   map[string]lossyPrivateBinding
	spool              common.BodyStorage
	large              bool
	lazy               bool
	preserveChannel    int
	preserveGroup      string
	preserveIdentity   string
	clientToolObserved bool
	selectedIdentity   string
	selectedChannel    int
	unsafeObserved     bool
	reserved           int64
	body               []byte
	keys               []string
	identities         map[int]string
	originalOwner      int
	preferred          int
	preferredIdentity  string
	removed            int
	level              int
	repaired           bool
	active             bool
	continuation       bool
	selected           bool
}
type lossyPrivateBinding struct {
	channelID int
	identity  string
	expires   time.Time
}

var lossyPrivateBindings = struct {
	sync.Mutex
	entries map[string]lossyPrivateBinding
}{entries: make(map[string]lossyPrivateBinding)}

func lossyPrivateRequest(c *gin.Context) *lossyPrivateState {
	if c == nil {
		return nil
	}
	value, _ := c.Get(lossyPrivateStateKey)
	state, _ := value.(*lossyPrivateState)
	return state
}

// prepareLossyPrivateState retains only derived, bounded input and scoped hashes.
// The original body stays owned by BodyStorage until activation.
func prepareLossyPrivateState(c *gin.Context, modelName, group string) {
	if c == nil || c.Request == nil || c.Request.URL.Path != "/v1/responses" || c.Request.Method != http.MethodPost || c.Request.Header.Get("Upgrade") != "" || channelSchedulerEngine == nil || channelSchedulerEngine.Config().Mode == "observe" {
		return
	}
	if _, exists := c.Get(lossyPrivateStateKey); exists {
		return
	}
	c.Set(lossyPrivateStateKey, (*lossyPrivateState)(nil))
	if conversationRecoveryCurrent.Load() == nil || GetChannelConstraints(c).SuppressesRetry() || common.GetContextKeyInt(c, constant.ContextKeyUserId) <= 0 || common.GetContextKeyInt(c, constant.ContextKeyTokenId) <= 0 {
		return
	}
	if group == "auto" && !common.GetContextKeyBool(c, constant.ContextKeyTokenCrossGroupRetry) {
		return
	}
	storage, err := common.GetBodyStorage(c)
	if err != nil {
		return
	}
	var derived []byte
	var session string
	var removed, level int
	var reservation int64
	large := storage.Size() > largeRequestThreshold
	if large {
		inspection, readErr := inspectLargeRequest(c, storage)
		if readErr != nil {
			return
		}
		session = inspection.CacheKey
	} else {
		body, readErr := storage.Bytes()
		if readErr != nil {
			return
		}
		session = gjson.GetBytes(body, "prompt_cache_key").String()
		var reason string
		derived, removed, level, reason = recovery.MigrationInput(body, lossyPrivateStateMaxBytes)
		if reason != "" {
			RequestPolicy(c).AddEvent(PolicyEvent{Decision: PolicyDecision{Action: "observe", Reason: "lossy_input_" + reason, Source: "conversation_recovery"}})
		}
		reservation = int64(len(derived))
		if lossyPrivateReserved.Add(reservation) > lossyPrivateStateTotalBytes {
			lossyPrivateReserved.Add(-reservation)
			reservation = 0
			derived = nil
			large = true
		}
		if reason == "current_input_too_large" {
			large = true
		}
	}
	keys := make([]string, 0)
	for _, marker := range responseInputStateMarkers(c) {
		if len(keys) >= responseStateMarkerLimit {
			break
		}
		keys = append(keys, responseStateScopedKey(c, modelName, group, marker))
	}
	if session == "" {
		for _, header := range []string{"Session_id", "Session-Id", "X-Session-Id", "X-Codex-Session-Id", "Thread_id", "Thread-Id"} {
			if session = c.Request.Header.Get(header); session != "" {
				break
			}
		}
	}
	if session != "" {
		keys = append(keys, responseStateScopedKey(c, modelName, group, responseStateMarker("migration_session", session)))
	}
	state := &lossyPrivateState{reserved: reservation, body: derived, keys: keys, removed: removed, level: level, identities: make(map[int]string), large: large, lazy: large}
	owners := currentResponseStateOwners()
	owners.mu.Lock()
	for _, key := range keys {
		if entry, ok := owners.entries[key]; ok && entry.ExpiresAt > owners.now().Unix() {
			state.identities[entry.ChannelID] = entry.Identity
		}
	}
	owners.mu.Unlock()
	if len(state.identities) == 1 {
		for id := range state.identities {
			state.originalOwner = id
		}
	}
	state.observedBindings = make(map[string]lossyPrivateBinding, len(keys))
	lossyPrivateBindings.Lock()
	for _, key := range keys {
		if entry, ok := lossyPrivateBindings.entries[key]; ok && time.Now().Before(entry.expires) {
			state.observedBindings[key] = entry
			if entry.channelID == 0 {
				state.continuation = true
				continue
			}
			identity, found := responseStateCurrentChannelIdentity(entry.channelID)
			if found && identity == entry.identity {
				state.preferred, state.continuation = entry.channelID, true
				state.preferredIdentity = entry.identity
			}
		}
	}
	lossyPrivateBindings.Unlock()
	c.Set(lossyPrivateStateKey, state)
}

func LossyPrivateFallbackAvailable(c *gin.Context) bool {
	state := lossyPrivateRequest(c)
	return state != nil && (len(state.body) > 0 || state.spool != nil || state.lazy) && !state.active && !state.unsafeObserved && !c.Writer.Written() && c.Request.Context().Err() == nil && !schedulerRequest(c).retryUnsafeObserved && !GetChannelConstraints(c).SuppressesRetry()
}

// A known continuation gets an intact attempt before fallback. Local mixed
// ownership is evidence of history, not proof that this producer will reject it.
// No candidate outside the authenticated model/group/filter scope is admitted.
func prepareOriginalCacheOwner(c *gin.Context, modelName, group string) {
	lossy := lossyPrivateRequest(c)
	if lossy == nil || lossy.active || lossy.preserveChannel > 0 || c.Writer.Written() || c.Request.Context().Err() != nil {
		return
	}
	groups := []string{group}
	if group == "auto" {
		groups = GetRequestAutoGroups(c, common.GetContextKeyString(c, constant.ContextKeyUserGroup))
	}
	id, candidateGroup := lossy.preferred, group
	identity := ""
	if id > 0 {
		current, found := responseStateCurrentChannelIdentity(id)
		if !found || current != lossy.preferredIdentity {
			return
		}
		identity = lossy.preferredIdentity
	} else {
		// Explicit response continuation wins; otherwise the most recent known
		// private item identifies the current producer of a mixed history.
		markers := responseInputStateMarkers(c)
		slices.Reverse(markers)
		if previous := requestPreviousResponseID(c); previous != "" {
			markers = append([]string{responseStateMarker("response", previous)}, markers...)
		}
		store := currentResponseStateOwners()
		for _, marker := range markers {
			for _, selectedGroup := range groups {
				key := responseStateScopedKey(c, modelName, selectedGroup, marker)
				owner, producerIdentity, conflict := store.lookup([]string{key})
				if conflict || owner <= 0 || producerIdentity == "" {
					continue
				}
				currentIdentity, found := responseStateCurrentChannelIdentity(owner)
				if !found || currentIdentity != producerIdentity {
					return // A rotated producer must not receive its old private state.
				}
				id, identity, candidateGroup = owner, producerIdentity, selectedGroup
				break
			}
			if id > 0 {
				break
			}
		}
		if id == 0 && (lossy.continuation || len(lossy.identities) > 1) {
			// A stable client session can identify its last successful route even
			// when the older opaque markers are ambiguous. Do not erase them.
			id, _ = preferredChannelByRule(c, modelName, group)
			identity, _ = responseStateCurrentChannelIdentity(id)
		}
	}
	if id <= 0 || identity == "" {
		return
	}
	if candidateGroup != "auto" {
		groups = []string{candidateGroup}
	}
	for _, selectedGroup := range groups {
		if cacheOwnerAvailable(c, id, modelName, selectedGroup) {
			lossy.preserveChannel, lossy.preserveGroup, lossy.preserveIdentity = id, selectedGroup, identity
			return
		}
	}
}

func activateLossyPrivateFallback(c *gin.Context, owner int) bool {
	if !LossyPrivateFallbackAvailable(c) {
		return false
	}
	lossy := lossyPrivateRequest(c)
	if owner > 0 {
		lossy.originalOwner = owner
	}
	state := schedulerRequest(c)
	if request := conversationRecoveryRequestFor(c); request != nil {
		if err := request.store.EnableMigration(request.attempt); err != nil {
			return false
		}
		request.finished = false
	}
	if !prepareLargeFallback(c, lossy) {
		return false
	}
	var replacement common.BodyStorage
	var err error
	if lossy.spool != nil {
		replacement = lossy.spool
	} else {
		replacement, err = common.CreateBodyStorage(lossy.body)
	}
	if err != nil {
		return false
	}
	original, err := common.GetBodyStorage(c)
	if err != nil {
		replacement.Close()
		return false
	}
	// Preserve the original attempt and its accumulated budget. The actual
	// replacement is counted by StartConversationRecoveryAttempt after selection.
	if original != replacement {
		_ = original.Close()
	}
	c.Set(common.KeyBodyStorage, replacement)
	delete(c.Keys, common.KeyRequestBody)
	delete(c.Keys, "large_request_inspection")
	if lossy.spool == nil {
		c.Set(common.KeyRequestBody, lossy.body)
	}
	c.Request.Body = io.NopCloser(replacement)
	c.Request.GetBody = replacement.NewReader
	c.Request.ContentLength = replacement.Size()
	c.Request.Header.Del("Content-Length")
	c.Request.Header.Del("x-codex-turn-state")
	state.replayable = true
	state.replayReason = "lossy_private_state_fallback"
	state.ownershipReason = ""
	if lossy.spool == nil {
		state.sameStateRetrySafe = recovery.ReadOnlyTools(gjson.ParseBytes(lossy.body))
	}
	state.bufferStateRetry = false
	state.affinityChannelID = 0
	state.affinityGroup = ""
	state.affinityFallback = false
	state.affinityFallbackUsed = false
	if state.excluded == nil {
		state.excluded = make(map[int]bool)
	}
	if !lossy.continuation {
		if owner > 0 {
			state.excluded[owner] = true
		}
		for id := range lossy.identities {
			if id != lossy.preferred {
				state.excluded[id] = true
			}
		}
	}
	if request := conversationRecoveryRequestFor(c); request != nil {
		for _, id := range request.attempt.Excluded {
			state.excluded[id] = true
		}
	}
	lossy.active = true
	lossy.preserveChannel, lossy.preserveGroup, lossy.preserveIdentity = 0, "", ""
	delete(c.Keys, responseStateConflictKey)
	delete(c.Keys, responseStateIdentityChangedKey)
	RequestPolicy(c).SessionMode = "prefer"
	RequestPolicy(c).SessionModeSource = "lossy_private_state"
	c.Set(ginKeyChannelAffinitySkipRetry, false)
	RequestPolicy(c).AddEvent(PolicyEvent{ChannelID: owner, Decision: PolicyDecision{Action: "recover", Reason: "lossy_private_state_fallback", Source: "conversation_recovery"}})
	remaining := 0
	if runtime := conversationRecoveryCurrent.Load(); runtime != nil {
		remaining = max(0, runtime.store.MaxAttempts()-RequestPolicy(c).Attempts)
	}
	RequestPolicy(c).AddEvent(PolicyEvent{Migration: &MigrationDecision{Level: lossy.level, RemovedItems: lossy.removed, RemainingAttempts: remaining, Switches: state.migrationSwitches}, Decision: PolicyDecision{Action: "observe", Reason: "lossy_level_" + strconv.Itoa(lossy.level), Source: "conversation_recovery"}})
	return true
}

// ApplyLossyFallbackRequest keeps the parsed non-passthrough request consistent
// with the replacement wire body; all pricing/limit fields are copied intact.
func ApplyLossyFallbackRequest(c *gin.Context, info *relaycommon.RelayInfo) *types.NewAPIError {
	state := lossyPrivateRequest(c)
	if recovery := conversationRecoveryRequestFor(c); recovery != nil && recovery.storageRebuilt != nil && (state == nil || !state.active) {
		info.Request = recovery.storageRebuilt
		for key := range info.RequestHeaders {
			if strings.EqualFold(key, "X-Codex-Turn-State") {
				delete(info.RequestHeaders, key)
			}
		}
		return nil
	}
	if state == nil || !state.active {
		return nil
	}
	var request dto.OpenAIResponsesRequest
	var decodeErr error
	if state.spool != nil {
		reader, err := state.spool.NewReader()
		if err != nil {
			decodeErr = err
		} else {
			decodeErr = common.DecodeJson(reader, &request)
			_ = reader.Close()
		}
	} else {
		decodeErr = common.Unmarshal(state.body, &request)
	}
	if decodeErr != nil {
		return types.NewErrorWithStatusCode(decodeErr, types.ErrorCodeInvalidRequest, http.StatusBadRequest, types.ErrOptionWithSkipRetry())
	}
	current, ok := responseStateCurrentChannelIdentity(state.selectedChannel)
	if !ok || state.selectedIdentity == "" || current != state.selectedIdentity {
		return types.NewErrorWithStatusCode(errors.New("lossy_fallback_identity_changed"), types.ErrorCode("lossy_fallback_identity_changed"), http.StatusServiceUnavailable, types.ErrOptionWithSkipRetry())
	}
	info.Request = &request
	for key := range info.RequestHeaders {
		if strings.EqualFold(key, "x-codex-turn-state") {
			delete(info.RequestHeaders, key)
		}
	}
	return nil
}

func rememberLossyPrivateWinner(c *gin.Context, channelID int) {
	state := lossyPrivateRequest(c)
	if state == nil || channelID <= 0 || !ShouldRecordChannelAffinity(c) {
		return
	}
	selectedChannel, selectedIdentity := state.selectedChannel, state.selectedIdentity
	if !state.active {
		selectedChannel, selectedIdentity = state.preserveChannel, state.preserveIdentity
	}
	if selectedChannel != channelID || selectedIdentity == "" {
		return
	}
	identity, found := responseStateCurrentChannelIdentity(channelID)
	if !found || identity != selectedIdentity {
		return
	}
	now := time.Now()
	lossyPrivateBindings.Lock()
	defer func() {
		lossyPrivateBindings.Unlock()
		if err := saveMigrationBindings(migrationBindingPath()); err != nil {
			common.SysError("conversation migration state could not be persisted")
		}
	}()
	for key, entry := range lossyPrivateBindings.entries {
		if now.After(entry.expires) {
			delete(lossyPrivateBindings.entries, key)
		}
	}
	// An older turn must not undo a later completed migration. The captured
	// identity and exact expiry distinguish two writes to the same owner.
	for _, key := range state.keys {
		if lossyPrivateBindings.entries[key] != state.observedBindings[key] {
			return
		}
	}
	for _, key := range state.keys {
		if _, exists := lossyPrivateBindings.entries[key]; !exists && len(lossyPrivateBindings.entries) >= lossyPrivateStateMaxEntries {
			continue
		}
		lossyPrivateBindings.entries[key] = lossyPrivateBinding{channelID: channelID, identity: identity, expires: now.Add(24 * time.Hour)}
	}
}

func ReleaseLossyPrivateState(c *gin.Context) {
	if state := lossyPrivateRequest(c); state != nil && state.spool != nil {
		_ = state.spool.Close()
		state.spool = nil
	}
	if state := lossyPrivateRequest(c); state != nil && state.reserved > 0 {
		lossyPrivateReserved.Add(-state.reserved)
		state.reserved = 0
		state.body = nil
	}
}
