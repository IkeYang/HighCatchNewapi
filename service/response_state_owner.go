package service

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/constant"
	"github.com/QuantumNous/new-api/model"
	"github.com/gin-gonic/gin"
	"github.com/tidwall/gjson"
)

const responseStateOutputKey = "response_state_output_markers"
const responseStateConflictKey = "response_state_owner_conflict"
const responseStateIdentityChangedKey = "response_state_owner_identity_changed"
const responseStateOwnerCapacity = 100_000
const responseStateMarkerLimit = 512

// This registry contains only tenant-scoped SHA-256 identifiers, producer
// channel numbers and expiries. Request text, item IDs and ciphertext are never
// retained. It supplements affinity when a stateless client resends encrypted
// reasoning/compaction without previous_response_id or a stable cache key.
type responseStateOwnerEntry struct {
	ChannelID int    `json:"channel_id"`
	ExpiresAt int64  `json:"expires_at"`
	Identity  string `json:"identity,omitempty"`
}

type responseStateOwnerStore struct {
	mu              sync.Mutex
	saveMu          sync.Mutex
	entries         map[string]responseStateOwnerEntry
	path            string
	now             func() time.Time
	capacity        int
	revision        uint64
	savedRevision   uint64
	channelIdentity func(int) (string, bool)
}

var responseStateOwnerCurrent atomic.Pointer[responseStateOwnerStore]
var responseStateOwnerInit sync.Once

func newResponseStateOwnerStore(path string) *responseStateOwnerStore {
	return &responseStateOwnerStore{entries: make(map[string]responseStateOwnerEntry), path: path, now: time.Now, capacity: responseStateOwnerCapacity, channelIdentity: responseStateCurrentChannelIdentity}
}

func responseStateCurrentChannelIdentity(channelID int) (string, bool) {
	channel, err := model.CacheGetChannel(channelID)
	if err != nil || channel == nil {
		return "", false
	}
	return schedulerCredentialFingerprint(channel), true
}

func currentResponseStateOwners() *responseStateOwnerStore {
	if store := responseStateOwnerCurrent.Load(); store != nil {
		return store
	}
	store := newResponseStateOwnerStore("")
	if responseStateOwnerCurrent.CompareAndSwap(nil, store) {
		return store
	}
	return responseStateOwnerCurrent.Load()
}

// InitResponseStateOwners is called once alongside the scheduler. The local
// hashed registry remains useful without Redis and across graceful restarts.
// Persistence is batched, never performed for every streamed token.
func InitResponseStateOwners(schedulerPath string) {
	responseStateOwnerInit.Do(func() {
		store := newResponseStateOwnerStore(schedulerPath + ".owners.json")
		if err := store.load(); err != nil {
			common.SysError("response state owners could not be loaded; unknown context will be forwarded unchanged once")
		}
		responseStateOwnerCurrent.Store(store)
		go func() {
			ticker := time.NewTicker(5 * time.Second)
			defer ticker.Stop()
			for range ticker.C {
				if err := store.save(); err != nil {
					common.SysError("response state owners could not be persisted")
				}
			}
		}()
	})
}

// FlushResponseStateOwners is called after active requests drain on shutdown.
func FlushResponseStateOwners() error { return currentResponseStateOwners().save() }

func (s *responseStateOwnerStore) load() error {
	if s.path == "" {
		return nil
	}
	f, err := os.Open(s.path)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	defer f.Close()
	data, err := io.ReadAll(io.LimitReader(f, 32*1024*1024+1))
	if err != nil {
		return err
	}
	if len(data) > 32*1024*1024 {
		return errors.New("response owner registry exceeds size limit")
	}
	var entries map[string]responseStateOwnerEntry
	if err := common.Unmarshal(data, &entries); err != nil {
		return err
	}
	if len(entries) > s.capacity {
		return errors.New("response owner registry exceeds entry limit")
	}
	now := s.now().Unix()
	s.mu.Lock()
	defer s.mu.Unlock()
	for key, entry := range entries {
		digest, err := hex.DecodeString(key)
		identity, identityErr := hex.DecodeString(entry.Identity)
		if err == nil && len(digest) == sha256.Size && identityErr == nil && (entry.Identity == "" || len(identity) == sha256.Size) && entry.ChannelID != 0 && entry.ExpiresAt > now && entry.ExpiresAt <= now+24*3600 {
			s.entries[key] = entry
		}
	}
	return nil
}

func (s *responseStateOwnerStore) save() error {
	if s.path == "" {
		return nil
	}
	s.saveMu.Lock()
	defer s.saveMu.Unlock()
	s.mu.Lock()
	if s.revision == s.savedRevision {
		s.mu.Unlock()
		return nil
	}
	revision := s.revision
	snapshot := make(map[string]responseStateOwnerEntry, len(s.entries))
	now := s.now().Unix()
	for key, entry := range s.entries {
		if entry.ExpiresAt > now {
			snapshot[key] = entry
		}
	}
	s.mu.Unlock()
	data, err := common.Marshal(snapshot)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(s.path), 0o700); err != nil {
		return err
	}
	f, err := os.CreateTemp(filepath.Dir(s.path), ".response-owners-")
	if err != nil {
		return err
	}
	temp := f.Name()
	defer os.Remove(temp)
	if err := f.Chmod(0o600); err != nil {
		f.Close()
		return err
	}
	if _, err := f.Write(data); err != nil {
		f.Close()
		return err
	}
	if err := f.Sync(); err != nil {
		f.Close()
		return err
	}
	if err := f.Close(); err != nil {
		return err
	}
	if err := os.Rename(temp, s.path); err != nil {
		return err
	}
	s.mu.Lock()
	s.savedRevision = revision
	s.mu.Unlock()
	return nil
}

func (s *responseStateOwnerStore) remember(keys []string, channelID int, ttl time.Duration, identities ...string) {
	if channelID <= 0 {
		return
	}
	now := s.now().Unix()
	expiry := now + max(1, min(int64(ttl/time.Second), int64(24*3600)))
	identity := ""
	if len(identities) > 0 {
		identity = identities[0]
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if len(s.entries)+len(keys) > s.capacity {
		for key, entry := range s.entries {
			if entry.ExpiresAt <= now {
				delete(s.entries, key)
			}
		}
	}
	for _, key := range keys {
		old, found := s.entries[key]
		if !found && len(s.entries) >= s.capacity {
			continue
		}
		owner := channelID
		// Conflicting evidence is never resolved by overwriting the first
		// producer with a different account. The ambiguity expires normally.
		if found && old.ExpiresAt > now && (old.ChannelID != channelID || (old.Identity != "" && identity != "" && old.Identity != identity)) {
			owner = -1
		}
		s.entries[key] = responseStateOwnerEntry{ChannelID: owner, ExpiresAt: expiry, Identity: identity}
		s.revision++
	}
}

func (s *responseStateOwnerStore) lookup(keys []string) (int, string, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	owner, now := 0, s.now().Unix()
	identity := ""
	for _, key := range keys {
		entry, found := s.entries[key]
		if !found {
			continue
		}
		if entry.ExpiresAt <= now {
			delete(s.entries, key)
			s.revision++
			continue
		}
		if entry.ChannelID < 0 || (owner > 0 && owner != entry.ChannelID) || (identity != "" && entry.Identity != "" && identity != entry.Identity) {
			return 0, "", true
		}
		owner = entry.ChannelID
		if entry.Identity != "" {
			identity = entry.Identity
		}
	}
	return owner, identity, false
}

func responseStateMarker(kind, value string) string {
	digest := sha256.Sum256([]byte(value))
	return kind + ":" + hex.EncodeToString(digest[:])
}

func responseStateScopedKey(c *gin.Context, modelName, group, marker string) string {
	data, _ := common.Marshal(poolScope(c, "owner", []any{common.GetContextKeyInt(c, constant.ContextKeyUserId), common.GetContextKeyInt(c, constant.ContextKeyTokenId), modelName, group, marker}))
	digest := sha256.Sum256(data)
	return hex.EncodeToString(digest[:])
}

func responseOpaqueMarkers(item gjson.Result) []string {
	if kind := item.Get("type").String(); kind != "reasoning" && kind != "compaction" && kind != "compaction_summary" {
		return nil
	}
	var markers []string
	if value := item.Get("encrypted_content"); value.Type == gjson.String && value.String() != "" {
		markers = append(markers, responseStateMarker("encrypted", value.String()))
	}
	if value := item.Get("id"); value.Type == gjson.String && value.String() != "" {
		markers = append(markers, responseStateMarker("item", value.String()))
	}
	return markers
}

func responseInputStateMarkers(c *gin.Context) []string {
	if c == nil || c.Request == nil || c.Request.URL == nil || (c.Request.URL.Path != "/v1/responses" && c.Request.URL.Path != "/v1/responses/compact") {
		return nil
	}
	storage, err := common.GetBodyStorage(c)
	if err != nil {
		return nil
	}
	if storage.Size() > largeRequestThreshold {
		inspection, readErr := inspectLargeRequest(c, storage)
		if readErr != nil {
			return nil
		}
		return slices.Clone(inspection.Markers)
	}
	body, err := storage.Bytes()
	if err != nil {
		return nil
	}
	root := gjson.ParseBytes(body)
	var markers []string
	if previous := strings.TrimSpace(root.Get("previous_response_id").String()); previous != "" {
		markers = append(markers, responseStateMarker("response", previous))
	}
	for _, item := range root.Get("input").Array() {
		if item.Get("type").String() == "item_reference" {
			if id := item.Get("id"); id.Type == gjson.String && id.String() != "" {
				markers = append(markers, responseStateMarker("item", id.String()))
			}
		} else {
			markers = append(markers, responseOpaqueMarkers(item)...)
		}
	}
	return markers
}

type responseStateOutputMarkers struct {
	channelID int
	attempt   int
	identity  string
	markers   map[string]bool
}

func ResetResponseStateOutput(c *gin.Context) {
	if c != nil {
		c.Set(responseStateOutputKey, (*responseStateOutputMarkers)(nil))
	}
}

// ObserveResponseStateOutput accepts the raw response before DTO narrowing.
// Collection alone never establishes ownership; abandoned or failed attempts
// cannot teach the next request an incorrect producer.
func ObserveResponseStateOutput(c *gin.Context, data []byte) {
	if c == nil {
		return
	}
	ObserveConversationRecoveryOutput(c, data)
	channelID, attempt := c.GetInt("channel_id"), RequestPolicy(c).Attempts
	var pending *responseStateOutputMarkers
	if value, ok := c.Get(responseStateOutputKey); ok {
		pending, _ = value.(*responseStateOutputMarkers)
	}
	if pending == nil || pending.channelID != channelID || pending.attempt != attempt {
		pending = &responseStateOutputMarkers{channelID: channelID, attempt: attempt, markers: make(map[string]bool)}
		if value, ok := c.Get(schedulerRequestContextKey); ok {
			if state, ok := value.(*schedulerRequestState); ok && state.lease != nil {
				pending.identity = state.lease.Identity
			}
		}
		c.Set(responseStateOutputKey, pending)
	}
	root := gjson.ParseBytes(data)
	items := append(root.Get("output").Array(), root.Get("response.output").Array()...)
	if item := root.Get("item"); item.IsObject() {
		items = append(items, item)
	}
	for _, item := range items {
		if poolRequestFor(c) != nil && len(pending.markers) < responseStateMarkerLimit {
			if id := item.Get("id"); id.Type == gjson.String && id.String() != "" {
				pending.markers[responseStateMarker("item", id.String())] = true
			}
		}
		for _, marker := range responseOpaqueMarkers(item) {
			if len(pending.markers) < responseStateMarkerLimit {
				pending.markers[marker] = true
			}
		}
	}
}

func ResponseStateOwnershipConflict(c *gin.Context) bool {
	return c != nil && c.GetBool(responseStateConflictKey)
}

func preferredResponseStateOwner(c *gin.Context, modelName, group string) (int, string, bool) {
	markers := responseInputStateMarkers(c)
	if len(markers) == 0 {
		return 0, group, false
	}
	groups := []string{group}
	if group == "auto" {
		groups = GetRequestAutoGroups(c, common.GetContextKeyString(c, constant.ContextKeyUserGroup))
	}
	owner, ownerGroup := 0, group
	for _, candidateGroup := range groups {
		keys := make([]string, 0, len(markers))
		for _, marker := range markers {
			keys = append(keys, responseStateScopedKey(c, modelName, candidateGroup, marker))
		}
		store := currentResponseStateOwners()
		candidate, identity, conflict := store.lookup(keys)
		if candidate > 0 && identity != "" {
			if current, found := store.channelIdentity(candidate); found && current != identity {
				c.Set(responseStateConflictKey, true)
				c.Set(responseStateIdentityChangedKey, true)
				RequestPolicy(c).AddEvent(PolicyEvent{ChannelID: candidate, Decision: PolicyDecision{Action: "binding", Reason: "response_state_owner_identity_changed", Source: "responses_state"}})
				return 0, group, false
			}
		}
		if conflict || (owner > 0 && candidate > 0 && owner != candidate) {
			c.Set(responseStateConflictKey, true)
			RequestPolicy(c).AddEvent(PolicyEvent{Decision: PolicyDecision{Action: "binding", Reason: "response_state_owner_conflict", Source: "responses_state"}})
			return 0, group, false
		}
		if candidate > 0 {
			owner, ownerGroup = candidate, candidateGroup
		}
	}
	return owner, ownerGroup, owner > 0
}

func rememberResponseStateOwners(c *gin.Context, channelID int) {
	if c == nil || channelID <= 0 || !ShouldRecordChannelAffinity(c) {
		return
	}
	modelName, group := "", RequestPolicy(c).SelectedGroup
	if meta, ok := getChannelAffinityMeta(c); ok {
		modelName, group = meta.ModelName, meta.UsingGroup
	}
	if modelName == "" {
		modelName = schedulerRequest(c).modelName
	}
	if modelName == "" {
		return
	}
	markers := responseInputStateMarkers(c)
	if p := poolRequestFor(c); p != nil {
		group, modelName = p.tenant.group, p.model
		markers = nil
	}
	if lossy := lossyPrivateRequest(c); lossy != nil && !lossy.active && lossy.preserveChannel == channelID {
		// Accepting an old item is not evidence that this account created it.
		// Keep old producer records unchanged and record only fresh output below.
		markers = nil
	}
	identity := ""
	if id := strings.TrimSpace(c.GetString(StateOwnerResponseContextKey)); id != "" {
		markers = append(markers, responseStateMarker("response", id))
	}
	if value, ok := c.Get(responseStateOutputKey); ok {
		if pending, ok := value.(*responseStateOutputMarkers); ok && pending != nil && pending.channelID == channelID && pending.attempt == RequestPolicy(c).Attempts {
			identity = pending.identity
			for marker := range pending.markers {
				markers = append(markers, marker)
			}
		}
	}
	keys := make([]string, 0, len(markers))
	for _, marker := range markers {
		keys = append(keys, responseStateScopedKey(c, modelName, group, marker))
	}
	// Private context frequently survives a short soft-affinity TTL. Retain
	// producer evidence for a bounded day without extending upstream validity.
	if p := poolRequestFor(c); p != nil && p.last != nil && p.last.ChannelID == channelID {
		identity = p.last.identity
	}
	currentResponseStateOwners().remember(keys, channelID, 24*time.Hour, identity)
}

func bindResponseStateOwner(c *gin.Context, modelName, group string, channelID int) {
	state := RequestPolicy(c)
	state.SessionMode, state.SessionModeSource = "strict", "responses_state"
	state.AddEvent(PolicyEvent{ChannelID: channelID, Group: group, Decision: PolicyDecision{Action: "binding", Reason: "responses_state_owner_found", Source: "responses_state"}})
	// This synthetic affinity key contains no client data and is never used
	// as ownership evidence; only the scoped marker registry proves a match.
	if _, exists := getChannelAffinityMeta(c); !exists {
		setChannelAffinityContext(c, channelAffinityMeta{CacheKey: poolSyntheticKey(c, stateOwnerAffinityPrefix+":producer:"+strconv.Itoa(channelID)), TTLSeconds: 3600, RuleName: "responses_state_owner", SkipRetry: true, UsingGroup: group, ModelName: modelName, RequestPath: c.Request.URL.Path})
	}
}
