// Package conversationrecovery keeps bounded, opt-in recovery checkpoints for
// Responses requests. It never decrypts or guesses provider-owned state.
package conversationrecovery

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	hashpkg "hash"
	"slices"
	"sync"
	"time"

	"github.com/QuantumNous/new-api/common"
)

var (
	ErrInFlight            = errors.New("conversation recovery request already in flight")
	ErrBudget              = errors.New("conversation recovery attempt budget exhausted")
	ErrClosed              = errors.New("conversation recovery store closed")
	ErrCapacity            = errors.New("conversation recovery capacity exceeded")
	ErrUnsafe              = errors.New("conversation recovery retry cannot be replayed safely")
	ErrIdentityUnavailable = errors.New("conversation recovery selected identity unavailable")
	ErrProducerChanged     = errors.New("conversation recovery old producer identity changed")
)

type Config struct {
	// Path is a dedicated directory; empty keeps an ephemeral in-memory store.
	Path         string
	TTL          time.Duration
	RetryTTL     time.Duration
	MaxBytes     int64
	MaxTurnBytes int
	MaxAttempts  int
	Now          func() time.Time
	// ProducerIdentity returns the current credential fingerprint, never a secret.
	ProducerIdentity func(int) (string, bool)
}

func DefaultConfig() Config {
	return Config{TTL: 24 * time.Hour, RetryTTL: 10 * time.Minute, MaxBytes: 256 << 20, MaxTurnBytes: 16 << 20, MaxAttempts: 5, Now: time.Now}
}

type node struct {
	Parent string `json:"parent,omitempty"`
	Blob   string `json:"blob"`
}
type checkpoint struct {
	Head       string `json:"head"`
	Scope      string `json:"scope"`
	Updated    int64  `json:"updated"`
	Expires    int64  `json:"expires"`
	Producer   int    `json:"producer"`
	Identity   string `json:"identity,omitempty"`
	Migrated   bool   `json:"migrated,omitempty"`
	Conflicted bool   `json:"conflicted,omitempty"`
}
type turn struct {
	LastChannel     int         `json:"last_channel,omitempty"`
	Switches        int         `json:"switches,omitempty"`
	FirstAttempt    int64       `json:"first_attempt,omitempty"`
	ChannelAttempts map[int]int `json:"channel_attempts,omitempty"`

	Migration  bool           `json:"migration,omitempty"`
	Head       string         `json:"head"`
	Params     string         `json:"params"`
	Scope      string         `json:"scope"`
	Attempts   int            `json:"attempts"`
	Failed     []int          `json:"failed,omitempty"`
	Identities map[int]string `json:"identities,omitempty"`
	Retryable  bool           `json:"retryable"`
	Blocked    bool           `json:"blocked"`
	Running    bool           `json:"running,omitempty"`
	Updated    int64          `json:"updated"`
	Expires    int64          `json:"expires"`
}
type diskState struct {
	Version     int                   `json:"version"`
	Nodes       map[string]node       `json:"nodes"`
	Sizes       map[string]int        `json:"sizes"`
	Checkpoints map[string]checkpoint `json:"checkpoints"`
	Turns       map[string]*turn      `json:"turns"`
}

// Attempt is request-local and must not be reused for another HTTP request.
// Body contains original bytes unless Reconstructed is true. Oversized or
// unscoped requests do not retain a copy. An unsuccessful preparation returns
// a diagnostic Reason and must pass through the caller-owned original body.
type Attempt struct {
	Migration        bool
	Recovery         bool
	Reconstructed    bool
	PreferredChannel int
	Body             []byte
	Excluded         []int
	Reason           string
	Diagnostic       string
	PrivateHistory   bool
	HealthyOnly      bool
	verifiedOwners   map[int]string
	ownersVerified   bool
	identity         string
	store            *Store
	key              string
	scope            string
	portable         bool
	finished         bool
	channel          int
	started          bool
	lastFinished     bool
	terminal         bool
	unsafe           bool
	invalid          bool
	output           []common.RawMessage
	markers          []string
	observedBytes    int
	deltas           map[string]hashpkg.Hash
	doneItems        map[int]common.RawMessage
}

type Store struct {
	mu            sync.Mutex
	cfg           Config
	state         diskState
	blobs         map[string][]byte
	active        map[string]*Attempt
	closed        bool
	retainedBytes int64
}

func New(cfg Config) (*Store, error) {
	d := DefaultConfig()
	if cfg.TTL <= 0 {
		cfg.TTL = d.TTL
	}
	if cfg.RetryTTL <= 0 {
		cfg.RetryTTL = d.RetryTTL
	}
	if cfg.MaxBytes <= 0 {
		cfg.MaxBytes = d.MaxBytes
	}
	if cfg.MaxTurnBytes <= 0 {
		cfg.MaxTurnBytes = d.MaxTurnBytes
	}
	if cfg.MaxAttempts <= 0 {
		cfg.MaxAttempts = d.MaxAttempts
	}
	if cfg.Now == nil {
		cfg.Now = d.Now
	}
	s := &Store{cfg: cfg, blobs: map[string][]byte{}, active: map[string]*Attempt{}, state: diskState{Version: 1, Nodes: map[string]node{}, Sizes: map[string]int{}, Checkpoints: map[string]checkpoint{}, Turns: map[string]*turn{}}}
	if err := s.load(); err != nil {
		return nil, err
	}
	s.prune("")
	return s, nil
}

func hash(parts ...string) string {
	b, _ := common.Marshal(parts)
	h := sha256.Sum256(b)
	return hex.EncodeToString(h[:])
}

// MaxTurnBytes lets callers reject capture before materializing disk-backed bodies.
func (s *Store) MaxTurnBytes() int { return s.cfg.MaxTurnBytes }

// Reconstruct replaces private references only after every marker was resolved
// to a compatible complete checkpoint and every producer identity is verified.
// It does not alter stored ownership or spend an upstream attempt.
func (s *Store) Reconstruct(a *Attempt) (bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if !s.live(a) || a.started {
		return false, nil
	}
	return s.reconstruct(a)
}

// ReconstructAfterFailure shares the original turn reservation, attempt limit
// and failed-channel list. Only a finished, retryable, pre-output failure is
// eligible. Never switch from an in-flight or reduced-context attempt.
func (s *Store) ReconstructAfterFailure(a *Attempt, channelID int) (bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if !s.live(a) || !a.started || !a.lastFinished || a.Migration || a.Recovery || a.unsafe || a.terminal || a.invalid || a.observedBytes != 0 || a.channel != channelID {
		return false, ErrUnsafe
	}
	t := s.state.Turns[a.key]
	if t.Blocked || !t.Retryable || t.Running || !slices.Contains(t.Failed, channelID) || t.Attempts >= s.cfg.MaxAttempts {
		return false, ErrUnsafe
	}
	return s.reconstruct(a)
}

func (s *Store) reconstruct(a *Attempt) (bool, error) {
	if !a.PrivateHistory || !a.ownersVerified || len(a.verifiedOwners) == 0 {
		return false, nil
	}
	for id, identity := range a.verifiedOwners {
		current, ok := s.cfg.ProducerIdentity(id)
		if !ok || current == "" || current != identity {
			return false, ErrUnsafe
		}
	}
	t := s.state.Turns[a.key]
	items, err := s.items(t.Head)
	if err != nil {
		return false, err
	}
	if !completeToolHistory(items) {
		return false, ErrUnsafe
	}
	body, err := rebuild(s.blobs[t.Params], items)
	if err != nil {
		return false, err
	}
	if len(body) > s.cfg.MaxTurnBytes {
		return false, ErrCapacity
	}
	original := a.Body
	a.Body = body
	if s.size() > s.cfg.MaxBytes {
		a.Body = original
		return false, ErrCapacity
	}
	a.Reconstructed, a.HealthyOnly, a.PreferredChannel = true, true, 0
	a.Reason = "trusted_history_reconstructed"
	return true, nil
}

func (s *Store) Prepare(scope string, body []byte) (*Attempt, error) {
	return s.prepare(scope, body, false)
}

// PrepareOriginal captures a new turn without replacing an available owner's
// request with checkpoint history. Actual retries retain their existing ledger.
func (s *Store) PrepareOriginal(scope string, body []byte) (*Attempt, error) {
	return s.prepare(scope, body, true)
}

func (s *Store) prepare(scope string, body []byte, preserveOriginal bool) (*Attempt, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		return nil, ErrClosed
	}
	a := &Attempt{store: s, scope: hash(scope), Reason: "capture_ready", ownersVerified: true, verifiedOwners: make(map[int]string)}
	if scope == "" {
		a.Reason = "missing_recovery_scope"
		return a, nil
	}
	if len(body) > s.cfg.MaxTurnBytes {
		a.key = hash(a.scope, string(body))
		a.Reason = "recovery_request_too_large"
		return a, nil
	}
	a.Body = slices.Clone(body)
	canonical, err := canonicalObject(body)
	if err != nil {
		a.Reason = "invalid_recovery_request"
		return a, nil
	}
	a.key = hash(a.scope, string(canonical))
	s.prune("")
	if _, exists := s.active[a.key]; exists {
		return nil, ErrInFlight
	}
	if old := s.state.Turns[a.key]; old != nil && (len(old.Failed) > 0 || old.Blocked) {
		if old.Migration {
			if old.Attempts >= s.cfg.MaxAttempts {
				return nil, ErrBudget
			}
			if old.Blocked || !old.Retryable {
				return nil, ErrUnsafe
			}
			a.Migration, a.Recovery, a.portable = true, true, true
			a.Excluded, a.Reason = slices.Clone(old.Failed), "migration_downstream_retry"
			s.active[a.key] = a
			return a, nil
		}
		if s.cfg.ProducerIdentity != nil {
			for id, identity := range old.Identities {
				current, ok := s.cfg.ProducerIdentity(id)
				if !ok || current == "" || current != identity {
					return nil, ErrProducerChanged
				}
			}
		}
		if old.Attempts >= s.cfg.MaxAttempts {
			return nil, ErrBudget
		}
		if old.Blocked || !old.Retryable {
			return nil, ErrUnsafe
		}
		items, err := s.items(old.Head)
		if err != nil {
			a.Reason = "recovery_checkpoint_missing"
			return a, nil
		}
		rebuilt, err := rebuild(s.blobs[old.Params], items)
		if err != nil || len(rebuilt) > s.cfg.MaxTurnBytes {
			a.Reason = "recovery_request_too_large"
			return a, nil
		}
		a.Recovery, a.Reconstructed, a.portable, a.Body, a.Excluded, a.Reason = true, true, true, rebuilt, slices.Clone(old.Failed), "downstream_retry_rebuilt"
		old.Updated = s.cfg.Now().UnixNano()
		old.Expires = s.cfg.Now().Add(s.cfg.RetryTTL).UnixNano()
		s.active[a.key] = a
		// A restored body consumes active memory too. Evict unrelated idle
		// checkpoints before rejecting it, while retaining this turn's budget
		// and failed-channel evidence even if admission is still impossible.
		s.prune(a.key)
		if s.size() > s.cfg.MaxBytes {
			delete(s.active, a.key)
			return nil, ErrCapacity
		}
		return a, nil
	}
	params, items, preferred, reason := s.portableInput(a, body)
	if reason != "" {
		a.Reason = reason
		return a, nil
	}
	if preferred > 0 && s.cfg.ProducerIdentity != nil && !a.ownersVerified {
		// A pre-upgrade checkpoint can still pass through to its known owner;
		// it does not certify identity continuity for an automatic rewrite.
		preferred = 0
	}
	if n := len(params) + itemsSize(items); n > s.cfg.MaxTurnBytes {
		a.Reason = "recovery_request_too_large"
		return a, nil
	}
	if preferred > 0 && !preserveOriginal {
		rebuilt, buildErr := rebuild(params, items)
		if buildErr != nil {
			return nil, buildErr
		}
		if len(rebuilt) > s.cfg.MaxTurnBytes {
			a.Reason = "recovery_request_too_large"
			return a, nil
		}
		a.Body = rebuilt
		a.Reconstructed = true
		a.HealthyOnly = true
		a.PreferredChannel = preferred
		a.Reason = "migrated_conversation_rebuilt"
	}
	head := ""
	for _, item := range items {
		head = s.appendItem(a.scope, head, item)
	}
	paramID := s.putBlob(a.scope, params)
	now := s.cfg.Now()
	s.state.Turns[a.key] = &turn{Head: head, Params: paramID, Scope: a.scope, Identities: a.verifiedOwners, Updated: now.UnixNano(), Expires: now.Add(s.cfg.RetryTTL).UnixNano()}
	a.portable = true
	s.active[a.key] = a
	s.prune(a.key)
	if s.size() > s.cfg.MaxBytes {
		delete(s.active, a.key)
		delete(s.state.Turns, a.key)
		s.gc()
		a.portable, a.Reconstructed, a.HealthyOnly, a.PreferredChannel = false, false, false, 0
		a.Body = slices.Clone(body)
		a.Reason = "recovery_capacity_exceeded"
		return a, nil
	}
	if err := s.save(); err != nil {
		delete(s.active, a.key)
		delete(s.state.Turns, a.key)
		s.gc()
		return nil, err
	}
	return a, nil
}

// StartAttempt reserves one actual upstream attempt, across both gateway and
// downstream retries. Call before sending to the upstream, not after headers.
func (s *Store) StartAttempt(a *Attempt, channelID int, selectedIdentities ...string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if !s.live(a) {
		return nil
	}
	t := s.state.Turns[a.key]
	selectedIdentity := ""
	if len(selectedIdentities) > 0 {
		selectedIdentity = selectedIdentities[0]
	}
	if s.cfg.ProducerIdentity != nil && selectedIdentity == "" {
		return ErrIdentityUnavailable
	}
	if s.cfg.ProducerIdentity != nil && !a.Migration {
		for id, identity := range t.Identities {
			current, found := s.cfg.ProducerIdentity(id)
			if !found || current == "" || current != identity {
				return ErrUnsafe
			}
		}
	}
	if t.Attempts >= s.cfg.MaxAttempts {
		return ErrBudget
	}
	if a.Recovery && slices.Contains(t.Failed, channelID) {
		return errors.New("conversation recovery failed channel excluded")
	}
	if s.cfg.ProducerIdentity != nil {
		currentIdentity, found := s.cfg.ProducerIdentity(channelID)
		if selectedIdentity == "" || !found || currentIdentity != selectedIdentity {
			return ErrUnsafe
		}
		if t.Identities == nil {
			t.Identities = make(map[int]string)
		}
		if saved, ok := t.Identities[channelID]; ok && saved != selectedIdentity && !a.Migration {
			return ErrUnsafe
		}
		t.Identities[channelID] = selectedIdentity
	}
	// Record the identity of the selected credentials, never a later cache
	// lookup. A rotation after this check cannot relabel the old output.
	a.identity = selectedIdentity
	if t.FirstAttempt == 0 {
		t.FirstAttempt = s.cfg.Now().UnixNano()
	}
	if s.cfg.Now().Sub(time.Unix(0, t.FirstAttempt)) >= 300*time.Second {
		return ErrBudget
	}
	if t.ChannelAttempts == nil {
		t.ChannelAttempts = make(map[int]int)
	}
	if t.LastChannel > 0 && t.LastChannel != channelID {
		if t.Migration && t.Switches >= 2 {
			return ErrBudget
		}
		t.Switches++
	}
	t.LastChannel = channelID
	t.ChannelAttempts[channelID]++
	t.Attempts++
	t.Running = true
	a.channel = channelID
	a.started = true
	a.lastFinished = false
	a.terminal = false
	a.unsafe = false
	a.invalid = false
	a.output = nil
	a.markers = nil
	a.observedBytes = 0
	a.deltas = map[string]hashpkg.Hash{}
	a.doneItems = map[int]common.RawMessage{}
	t.Updated = s.cfg.Now().UnixNano()
	t.Expires = s.cfg.Now().Add(s.cfg.RetryTTL).UnixNano()
	return s.save()
}

// FinishAttempt keeps the request reservation. It may be followed by another
// StartAttempt or by Complete. No partial response becomes a checkpoint here.
func (s *Store) FinishAttempt(a *Attempt, channelID int, success, retryable bool) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if !s.live(a) {
		return nil
	}
	s.finishAttempt(a, channelID, success, retryable)
	return s.save()
}

func (s *Store) finishAttempt(a *Attempt, channelID int, success, retryable bool) {
	if !a.started || a.lastFinished {
		return
	}
	a.lastFinished = true
	t := s.state.Turns[a.key]
	t.Running = false
	if !success {
		if channelID > 0 && !slices.Contains(t.Failed, channelID) {
			t.Failed = append(t.Failed, channelID)
		}
		t.Blocked = t.Blocked || a.unsafe
		t.Retryable = retryable && !t.Blocked
	}
	t.Updated = s.cfg.Now().UnixNano()
	t.Expires = s.cfg.Now().Add(s.cfg.RetryTTL).UnixNano()
}

func (s *Store) Complete(a *Attempt, channelID int, success, retryable bool) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if !s.live(a) {
		return nil
	}
	s.finishAttempt(a, channelID, success, retryable)
	t := s.state.Turns[a.key]
	if success && a.started && a.terminal && !a.invalid && !a.Migration {
		head := t.Head
		for _, item := range a.output {
			head = s.appendItem(a.scope, head, item)
		}
		now := s.cfg.Now()
		for _, marker := range a.markers {
			key := hash(a.scope, marker)
			cp := checkpoint{Head: head, Scope: a.scope, Updated: now.UnixNano(), Expires: now.Add(s.cfg.TTL).UnixNano(), Producer: channelID, Identity: a.identity, Migrated: a.Reconstructed}
			if old, ok := s.state.Checkpoints[key]; ok && (old.Conflicted || old.Head != head) {
				cp.Head = ""
				cp.Conflicted = true
			}
			s.state.Checkpoints[key] = cp
		}
		delete(s.state.Turns, a.key)
	} else if success || !a.started {
		delete(s.state.Turns, a.key)
	}
	a.finished = true
	delete(s.active, a.key)
	s.prune("")
	return s.save()
}

// Cancel releases only this request's reservation. It does not erase another
// request's in-flight state or previously recorded failures.
func (s *Store) Cancel(a *Attempt) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if !s.live(a) {
		return
	}
	a.finished = true
	delete(s.active, a.key)
	if t := s.state.Turns[a.key]; t != nil && !a.started && len(t.Failed) == 0 {
		delete(s.state.Turns, a.key)
	}
	s.prune("")
}

func (s *Store) Close() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		return nil
	}
	s.closed = true
	s.prune("")
	return s.save()
}

func (s *Store) live(a *Attempt) bool {
	return a != nil && a.store == s && a.portable && !a.finished && s.active[a.key] == a && s.state.Turns[a.key] != nil && !s.closed
}

func (s *Store) putBlob(scope string, data []byte) string {
	id := hash(scope, string(data))
	if _, ok := s.blobs[id]; !ok {
		s.blobs[id] = slices.Clone(data)
		s.state.Sizes[id] = len(data)
	}
	return id
}
func (s *Store) appendItem(scope, head string, item []byte) string {
	id := s.putBlob(scope, item)
	next := hash(scope, head, id)
	s.state.Nodes[next] = node{Parent: head, Blob: id}
	return next
}
func (s *Store) items(head string) ([]common.RawMessage, error) {
	var items []common.RawMessage
	for head != "" {
		n, ok := s.state.Nodes[head]
		if !ok || len(items) > 100000 {
			return nil, errors.New("conversation recovery checkpoint incomplete")
		}
		b, ok := s.blobs[n.Blob]
		if !ok {
			return nil, errors.New("conversation recovery checkpoint incomplete")
		}
		items = append(items, common.RawMessage(b))
		head = n.Parent
	}
	slices.Reverse(items)
	return items, nil
}
func itemsSize(items []common.RawMessage) int {
	n := 0
	for _, b := range items {
		n += len(b)
	}
	return n
}

func (s *Store) size() int64 {
	n := int64(len(s.state.Nodes)*256 + len(s.state.Checkpoints)*384 + len(s.state.Turns)*512)
	for _, size := range s.state.Sizes {
		n += int64(size) + 128
	}
	for _, t := range s.state.Turns {
		n += int64(len(t.Failed)*8 + len(t.Identities)*128)
	}
	s.retainedBytes = n
	return n + s.activeSize()
}

func (s *Store) activeSize() int64 {
	var n int64
	for _, a := range s.active {
		n += int64(len(a.Body) + a.observedBytes + itemsSize(a.output) + len(a.deltas)*256 + len(a.doneItems)*48 + len(a.verifiedOwners)*128)
		for _, marker := range a.markers {
			n += int64(len(marker))
		}
	}
	return n
}

func (s *Store) prune(protect string) {
	now := s.cfg.Now().UnixNano()
	for k, c := range s.state.Checkpoints {
		if c.Expires <= now {
			delete(s.state.Checkpoints, k)
		}
	}
	for k, t := range s.state.Turns {
		if k != protect && s.active[k] == nil && t.Expires <= now {
			delete(s.state.Turns, k)
		}
	}
	s.gc()
	for s.size() > s.cfg.MaxBytes {
		key, kind := "", ""
		oldest := int64(^uint64(0) >> 1)
		for k, c := range s.state.Checkpoints {
			if c.Updated < oldest {
				key, kind, oldest = k, "checkpoint", c.Updated
			}
		}
		for k, t := range s.state.Turns {
			// A failed request's small tombstone must survive capacity pressure
			// until RetryTTL. Otherwise eviction would reset its budget or
			// permit replay of an operation whose effects are uncertain.
			if k != protect && s.active[k] == nil && (t.Head != "" || t.Params != "") && t.Updated < oldest {
				key, kind, oldest = k, "turn", t.Updated
			}
		}
		if key == "" {
			break
		}
		if kind == "turn" {
			t := s.state.Turns[key]
			if len(t.Failed) > 0 || t.Blocked || t.Running {
				t.Head = ""
				t.Params = ""
				t.Blocked = true
				t.Retryable = false
			} else {
				delete(s.state.Turns, key)
			}
		} else {
			delete(s.state.Checkpoints, key)
		}
		s.gc()
	}
}

func (s *Store) gc() {
	nodes, blobs := map[string]bool{}, map[string]bool{}
	heads := make([]string, 0, len(s.state.Turns)+len(s.state.Checkpoints))
	for _, t := range s.state.Turns {
		heads = append(heads, t.Head)
		blobs[t.Params] = true
	}
	for _, c := range s.state.Checkpoints {
		heads = append(heads, c.Head)
	}
	for _, head := range heads {
		for head != "" && !nodes[head] {
			n, ok := s.state.Nodes[head]
			if !ok {
				break
			}
			nodes[head] = true
			blobs[n.Blob] = true
			head = n.Parent
		}
	}
	for id := range s.state.Nodes {
		if !nodes[id] {
			delete(s.state.Nodes, id)
		}
	}
	for id := range s.blobs {
		if !blobs[id] {
			delete(s.blobs, id)
			delete(s.state.Sizes, id)
		}
	}
}

// RetryHistory carries the logical request's time and per-account counts across
// downstream retries without changing the request-wide maximum attempt count.
func (s *Store) RetryHistory(a *Attempt) (time.Time, map[int]int, int, int) {
	s.mu.Lock()
	defer s.mu.Unlock()
	counts := make(map[int]int)
	if a == nil || a.store != s {
		return time.Time{}, counts, 0, 0
	}
	t := s.state.Turns[a.key]
	if t == nil {
		return time.Time{}, counts, 0, 0
	}
	for id, count := range t.ChannelAttempts {
		counts[id] = count
	}
	if t.FirstAttempt == 0 {
		return time.Time{}, counts, t.LastChannel, t.Switches
	}
	return time.Unix(0, t.FirstAttempt), counts, t.LastChannel, t.Switches
}
