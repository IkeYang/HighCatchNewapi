package service

import (
	"errors"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/model"
	recovery "github.com/QuantumNous/new-api/pkg/conversation_recovery"
	"github.com/QuantumNous/new-api/relaykit/types"
	"github.com/gin-gonic/gin"
)

// Responses WebSocket turns share the HTTP-shaped request pipeline. This
// changes only the next turn, never a request already executing upstream.
func PrepareResponsesTurnMigration(c *gin.Context, body []byte, modelName, group string, owner int) ([]byte, bool) {
	storage, err := common.CreateBodyStorage(body)
	if err != nil {
		return nil, false
	}
	if old, exists := c.Get(common.KeyBodyStorage); exists {
		if closer, ok := old.(io.Closer); ok {
			_ = closer.Close()
		}
	}
	c.Set(common.KeyBodyStorage, storage)
	c.Set(common.KeyRequestBody, body)
	c.Request.Body = io.NopCloser(storage)
	c.Request.GetBody = storage.NewReader
	c.Request.ContentLength = storage.Size()
	prepareLossyPrivateState(c, modelName, group)
	if !activateLossyPrivateFallback(c, owner) {
		return nil, false
	}
	if state := lossyPrivateRequest(c); state.spool != nil {
		body, err := state.spool.Bytes()
		return body, err == nil
	}
	return lossyPrivateRequest(c).body, true
}

func ResponsesContinuationAvailable(channelID int, modelName, group string) bool {
	channel, err := model.GetChannelById(channelID, true)
	if err != nil || channel == nil || channel.Status != common.ChannelStatusEnabled || model.IsChannelQuarantined(channelID) || !model.IsChannelEnabledForGroupModel(group, modelName, channelID) {
		return false
	}
	if channelSchedulerEngine == nil {
		return true
	}
	percent, health, registered := channelSchedulerEngine.NewSessionAdmission(channelID, schedulerHealthModel(channel, modelName), group)
	if registered && (percent == 0 || health == "open" || health == "half_open") {
		return false
	}
	for _, view := range channelSchedulerEngine.Snapshot().Channels {
		if view.ID == channelID && (view.Policy.Mode == "drain" || view.Policy.Mode == "paused") {
			return false
		}
	}
	return true
}

// Only hashes, credential fingerprints and expiry times are persisted here.
// Failure lineage can be saved before success; winner bindings cannot.
type migrationBindingRecord struct {
	Channel  int       `json:"channel"`
	Identity string    `json:"identity"`
	Expires  time.Time `json:"expires"`
}

var migrationSaveMu sync.Mutex

func loadMigrationBindings(path string) error {
	if path == "" {
		return nil
	}
	data, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil || len(data) > 8<<20 {
		return errors.New("migration bindings unavailable")
	}
	var records map[string]migrationBindingRecord
	if common.Unmarshal(data, &records) != nil || len(records) > lossyPrivateStateMaxEntries {
		return errors.New("migration bindings invalid")
	}
	lossyPrivateBindings.Lock()
	defer lossyPrivateBindings.Unlock()
	for key, r := range records {
		if len(key) != 64 || r.Channel < 0 || !time.Now().Before(r.Expires) || r.Expires.After(time.Now().Add(24*time.Hour)) {
			continue
		}
		lossyPrivateBindings.entries[key] = lossyPrivateBinding{channelID: r.Channel, identity: r.Identity, expires: r.Expires}
	}
	return nil
}

func saveMigrationBindings(path string) error {
	if path == "" {
		return nil
	}
	migrationSaveMu.Lock()
	defer migrationSaveMu.Unlock()
	records := make(map[string]migrationBindingRecord)
	lossyPrivateBindings.Lock()
	for key, r := range lossyPrivateBindings.entries {
		if time.Now().Before(r.expires) {
			records[key] = migrationBindingRecord{r.channelID, r.identity, r.expires}
		}
	}
	lossyPrivateBindings.Unlock()
	data, err := common.Marshal(records)
	if err != nil {
		return err
	}
	if err = os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	f, err := os.CreateTemp(filepath.Dir(path), ".migration-*")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	if err = f.Chmod(0o600); err == nil {
		_, err = f.Write(data)
	}
	if err == nil {
		err = f.Sync()
	}
	closeErr := f.Close()
	if err != nil {
		return err
	}
	if closeErr != nil {
		return closeErr
	}
	return os.Rename(f.Name(), path)
}

func migrationBindingPath() string {
	if runtime := conversationRecoveryCurrent.Load(); runtime != nil {
		return runtime.migrationPath
	}
	return ""
}

// Explicitly rejected private state is discarded before moving to a new account.
// This is handled before the generic 400 rejection/skip-retry policy.
func repairMigrationFailure(c *gin.Context, apiErr *types.NewAPIError, remaining int) bool {
	lossy := lossyPrivateRequest(c)
	if lossy == nil || lossy.repaired || remaining <= 0 || c.Writer.Written() || c.Request.Context().Err() != nil || schedulerRequest(c).retryUnsafeObserved {
		return false
	}
	cause := relayRetryFailureCause(c, apiErr)
	class := migrationFailureClass(cause)
	if lossy.large {
		if class != "private" && class != "format" && class != "tool" {
			return false
		}
		state := schedulerRequest(c)
		if lossy.active {
			return false
		}
		if !activateLossyPrivateFallback(c, state.channelID) {
			return false
		}
		lossy.repaired = true
		state.excluded[state.channelID] = true
		lossy.preferred = 0
		return true
	}
	eligible := class == "private"
	if class == "context" {
		if reduced, removed, ok := recovery.CurrentQuestionInput(lossy.body); ok {
			lossy.body, lossy.level = reduced, 3
			lossy.removed += removed
			eligible = true
		}
	}
	toolHistoryRejected, unsupportedItem := class == "tool", class == "format"
	if toolHistoryRejected {
		if rebuilt, removed, ok := recovery.MigrationToolHistoryInput(lossy.body); ok {
			lossy.body, lossy.level = rebuilt, 3
			lossy.removed += removed
			eligible = true
		} else if !lossy.active && lossy.level >= 2 {
			// Orphan records have already been converted by MigrationInput.
			eligible = true
		}
	}
	if lossy.level >= 2 && unsupportedItem {
		if !lossy.active {
			// The original body was rejected. The prepared fallback is already
			// normalized, so an idempotent repair must not suppress its first use.
			eligible = true
		} else if repaired, removed, ok := recovery.RepairUnsupportedHistoryInput(lossy.body); ok {
			lossy.body = repaired
			lossy.level = 3
			lossy.removed += removed
			eligible = true
		}
	}
	if !eligible {
		return false
	}
	if class == "private" {
		// A new producer may require its own item_reference even for paired
		// calls. Carry visible tool evidence as text on this last-resort path.
		if rebuilt, removed, ok := recovery.MigrationToolHistoryInput(lossy.body); ok {
			lossy.body, lossy.level = rebuilt, 3
			lossy.removed += removed
		}
	}
	state := schedulerRequest(c)
	owner := state.channelID
	wasActive := lossy.active
	lossy.active = false
	if !activateLossyPrivateFallback(c, owner) {
		lossy.active = wasActive
		return false
	}
	lossy.repaired = true
	if class != "private" && cacheOwnerAvailable(c, owner, state.modelName, RequestPolicy(c).SelectedGroup) && cacheRetrySameAllowed(c) {
		state.repairChannel = owner
		state.repairGroup = RequestPolicy(c).SelectedGroup
		delete(state.excluded, owner)
	} else {
		state.repairChannel, state.repairGroup = 0, ""
		state.excluded[owner] = true
		lossy.preferred = 0
		RequestPolicy(c).AddEvent(PolicyEvent{ChannelID: owner, Decision: PolicyDecision{Action: "recover", Reason: "private_state_rejected_new_account", Source: "conversation_recovery"}})
	}
	lossyPrivateBindings.Lock()
	for _, key := range lossy.keys {
		// A pending repair may leave a marker for an unbound key. Do not
		// erase the last successful owner before a replacement completes.
		if _, exists := lossyPrivateBindings.entries[key]; !exists && lossy.observedBindings != nil && len(lossyPrivateBindings.entries) < lossyPrivateStateMaxEntries {
			marker := lossyPrivateBinding{expires: time.Now().Add(24 * time.Hour)}
			lossyPrivateBindings.entries[key] = marker
			lossy.observedBindings[key] = marker
		}
	}
	lossyPrivateBindings.Unlock()
	if err := saveMigrationBindings(migrationBindingPath()); err != nil {
		common.SysError("conversation migration state could not be persisted")
	}
	RequestPolicy(c).AddEvent(PolicyEvent{ChannelID: owner, Decision: PolicyDecision{Action: "recover", Reason: "private_state_rejected_cleaned", Source: "conversation_recovery"}})
	return true
}

func migrationFailureClass(cause *types.NewAPIError) string {
	if cause != nil {
		if redacted, ok := cause.Err.(gatewayRejection); ok {
			return redacted.repair
		}
	}
	code := string(cause.GetErrorCode())
	message := cause.Error()
	private := code == "invalid_encrypted_content" || code == "encrypted_context_invalid" || code == "previous_response_not_found" ||
		(code == "thinking_signature_invalid" && strings.Contains(message, "The encrypted content") && strings.Contains(message, "could not be verified") && strings.Contains(message, "could not be decrypted or parsed"))
	lower := strings.ToLower(message)
	param := strings.ToLower(cause.ToOpenAIError().Param)
	unsupportedItem := code == "unsupported_input_type" || code == "invalid_item_type" || strings.Contains(lower, "unsupported input type") || strings.Contains(lower, "unknown input item type")
	// The native provider reports invalid_value for input item enum failures.
	// Keep unrelated invalid values (models, reasoning, limits) as rejections.
	unsupportedItem = unsupportedItem || code == "invalid_value" && strings.Contains(lower, "supported values are:") &&
		(strings.HasPrefix(param, "input[") && strings.HasSuffix(param, ".type") ||
			strings.Contains(lower, "'item_reference'") && strings.Contains(lower, "'reasoning'") && strings.Contains(lower, "'message'") ||
			// Some gateways truncate the supported-item list before message and
			// reasoning. Its native declaration/call types still identify input.
			strings.Contains(lower, "'additional_tools'") && strings.Contains(lower, "'function_call'") && strings.Contains(lower, "'custom_tool_call'"))
	toolHistoryRejected := cause.StatusCode == http.StatusBadRequest &&
		(strings.Contains(lower, "function_call_output") || strings.Contains(lower, "custom_tool_call_output")) &&
		(strings.Contains(lower, "requires item_reference") || strings.Contains(lower, "no tool call found") || strings.Contains(lower, "matching each call_id"))
	if private {
		return "private"
	}
	if code == "context_length_exceeded" {
		return "context"
	}
	if toolHistoryRejected {
		return "tool"
	}
	if unsupportedItem {
		return "format"
	}
	return ""
}

func migrationOwnerUnavailable(c *gin.Context) bool {
	state := schedulerRequest(c)
	id := state.affinityChannelID
	if id == 0 {
		return false
	}
	channel, err := model.CacheGetChannel(id)
	if err != nil || channel == nil || channel.Status != common.ChannelStatusEnabled || model.IsChannelQuarantined(id) {
		return true
	}
	percent, health, registered := channelSchedulerEngine.NewSessionAdmission(id, schedulerHealthModel(channel, state.modelName), state.affinityGroup)
	return registered && (percent == 0 || health == "open" || health == "half_open")
}
