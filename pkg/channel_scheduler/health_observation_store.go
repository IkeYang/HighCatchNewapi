package channelscheduler

import (
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strconv"
	"sync"
	"time"

	"github.com/QuantumNous/new-api/common"
	quarantine "github.com/QuantumNous/new-api/pkg/upstream_quarantine"
)

const DefaultObservationIntervalSeconds = 2 * 60 * 60

// Five accounts may each expose all 64 selected models; retain bounded history
// beyond those 320 active schedules without invalidating the persisted state.
const maxObservationEntries = 512

var ErrObservationUnavailable = errors.New("health_observation_storage_unavailable")
var ErrObservationTarget = errors.New("health_observation_target_unavailable")
var ErrObservationBusy = errors.New("health_observation_already_queued")

type ObservationResult struct {
	ChannelID   int    `json:"channel_id"`
	ChannelName string `json:"channel_name"`
	quarantine.Result
}
type ObservationChannel struct {
	ObservationCandidate
	InFlight          bool               `json:"in_flight"`
	Queued            bool               `json:"queued"`
	LastProbeAt       int64              `json:"last_probe_at"`
	NextProbeAt       int64              `json:"next_probe_at"`
	LastResult        *quarantine.Result `json:"last_result,omitempty"`
	ResultCount       int                `json:"result_count"`
	UnavailableReason string             `json:"unavailable_reason"`
}
type ObservationSnapshot struct {
	TopN              int                  `json:"top_n"`
	IntervalSeconds   int                  `json:"interval_seconds"`
	ProbeModels       []string             `json:"probe_models"`
	Channels          []ObservationChannel `json:"channels"`
	Results           []ObservationResult  `json:"results"`
	UnavailableReason string               `json:"unavailable_reason"`
}
type observationEntry struct {
	BudgetRetryAt int64               `json:"budget_retry_at,omitempty"`
	ChannelID     int                 `json:"channel_id"`
	Name          string              `json:"name"`
	Model         string              `json:"model"`
	Identity      string              `json:"identity"`
	Anchor        int64               `json:"anchor"`
	LastProbeAt   int64               `json:"last_probe_at"`
	Queued        bool                `json:"queued"`
	RunID         uint64              `json:"run_id"`
	RunExpires    int64               `json:"run_expires"`
	Results       []quarantine.Result `json:"results"`
}
type observationState struct {
	Schema          int                          `json:"schema"`
	IntervalSeconds int                          `json:"interval_seconds"`
	NextRunID       uint64                       `json:"next_run_id"`
	Entries         map[string]*observationEntry `json:"entries"`
}
type ObservationTask struct {
	Target   ObservationTarget
	RunID    uint64
	Revision uint64
}
type ObservationStore struct {
	mu          sync.Mutex
	path        string
	now         func() time.Time
	data        observationState
	candidates  []ObservationCandidate
	models      []string
	revision    uint64
	reason      string
	unavailable bool
}

func NewObservationStore(path string) *ObservationStore {
	return &ObservationStore{path: path, now: time.Now, data: observationState{Schema: 1, IntervalSeconds: DefaultObservationIntervalSeconds, Entries: map[string]*observationEntry{}}}
}
func ValidObservationInterval(seconds int) bool {
	return seconds >= 60 && seconds <= 7*24*60*60 && seconds%60 == 0
}
func observationKey(id int, model string) string { return strconv.Itoa(id) + ":" + model }
func (s *ObservationStore) Load() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	f, err := os.Open(s.path)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		s.unavailable = true
		return ErrObservationUnavailable
	}
	data, err := io.ReadAll(io.LimitReader(f, 64<<20+1))
	// Load persists abandoned leases below. Windows cannot replace the file
	// while this read handle remains open. Close it before saving the state.
	closeErr := f.Close()
	if err == nil {
		err = closeErr
	}
	var state observationState
	if err != nil || len(data) > 64<<20 || common.Unmarshal(data, &state) != nil || state.Schema != 1 || !ValidObservationInterval(state.IntervalSeconds) || state.Entries == nil || len(state.Entries) > maxObservationEntries {
		s.unavailable = true
		return ErrObservationUnavailable
	}
	total := 0
	for key, e := range state.Entries {
		if e == nil || e.ChannelID <= 0 || e.Model == "" || len(e.Model) > 1024 || key != observationKey(e.ChannelID, e.Model) || len(e.Results) > quarantine.MaxResults {
			s.unavailable = true
			return ErrObservationUnavailable
		}
		for _, r := range e.Results {
			if len(r.HTML) > quarantine.MaxHTMLBytes {
				s.unavailable = true
				return ErrObservationUnavailable
			}
			total += len(r.HTML)
		}
		if e.RunID != 0 {
			e.RunID = 0
			e.RunExpires = 0
			e.Queued = false
			e.Anchor = s.now().Unix()
		}
	}
	if total > quarantine.MaxStoredHTMLBytes {
		s.unavailable = true
		return ErrObservationUnavailable
	}
	s.data = state
	if err = s.saveLocked(); err != nil {
		s.unavailable = true
		return ErrObservationUnavailable
	}
	return nil
}
func (s *ObservationStore) saveLocked() error {
	if s.unavailable {
		return ErrObservationUnavailable
	}
	if s.path == "" {
		return nil
	}
	data, err := common.Marshal(s.data)
	if err != nil || len(data) > 64<<20 {
		return ErrObservationUnavailable
	}
	dir := filepath.Dir(s.path)
	if os.MkdirAll(dir, 0700) != nil {
		return ErrObservationUnavailable
	}
	f, err := os.CreateTemp(dir, ".health-observation-*")
	if err != nil {
		return ErrObservationUnavailable
	}
	defer os.Remove(f.Name())
	if err = f.Chmod(0600); err == nil {
		_, err = f.Write(data)
	}
	if err == nil {
		err = f.Sync()
	}
	closeErr := f.Close()
	if err == nil {
		err = closeErr
	}
	if err == nil {
		err = os.Rename(f.Name(), s.path)
	}
	if err != nil {
		return ErrObservationUnavailable
	}
	return nil
}

// Roll back the complete durable state on a failed write, including interval
// changes and leases. An unpersisted claim can never authorize a paid request.
func (s *ObservationStore) changeLocked(change func()) error {
	if s.unavailable {
		return ErrObservationUnavailable
	}
	before, err := common.Marshal(s.data)
	if err != nil {
		return ErrObservationUnavailable
	}
	change()
	if err = s.saveLocked(); err != nil {
		var restored observationState
		_ = common.Unmarshal(before, &restored)
		s.data = restored
		return err
	}
	return nil
}
func (s *ObservationStore) Sync(candidates []ObservationCandidate, policy ProbePolicy, reason string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.unavailable {
		return ErrObservationUnavailable
	}
	s.candidates = candidates
	s.models = slices.Clone(policy.Models)
	s.revision = policy.Revision
	s.reason = reason
	changed := false
	active := map[string]bool{}
	for _, c := range candidates {
		for _, t := range c.Targets {
			key := observationKey(c.ChannelID, t.Model)
			active[key] = true
			e := s.data.Entries[key]
			if e == nil || e.Identity != t.Identity || e.Name != c.Name {
				changed = true
			}
		}
	}
	for key, e := range s.data.Entries {
		if e.Queued && !active[key] {
			changed = true
		}
	}
	if !changed {
		return nil
	}
	return s.changeLocked(func() {
		for key, e := range s.data.Entries {
			if !active[key] {
				e.Queued = false
			}
		}
		for _, c := range candidates {
			for _, t := range c.Targets {
				key := observationKey(c.ChannelID, t.Model)
				e := s.data.Entries[key]
				if e == nil || e.Identity != t.Identity {
					anchor := s.now().Unix()
					if e != nil {
						anchor = e.Anchor
					}
					e = &observationEntry{ChannelID: c.ChannelID, Model: t.Model, Identity: t.Identity, Anchor: anchor, Results: []quarantine.Result{}}
					s.data.Entries[key] = e
				}
				e.Name = c.Name
			}
		}
		for len(s.data.Entries) > maxObservationEntries {
			oldest := ""
			for key, e := range s.data.Entries {
				if !active[key] && e.RunID == 0 && (oldest == "" || e.Anchor < s.data.Entries[oldest].Anchor) {
					oldest = key
				}
			}
			if oldest == "" {
				break
			}
			delete(s.data.Entries, oldest)
		}
	})
}
func (s *ObservationStore) SetInterval(seconds int) error {
	if !ValidObservationInterval(seconds) {
		return errors.New("health_observation_invalid_interval")
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.changeLocked(func() { s.data.IntervalSeconds = seconds })
}
func (s *ObservationStore) Snapshot() (ObservationSnapshot, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.unavailable {
		return ObservationSnapshot{}, ErrObservationUnavailable
	}
	out := ObservationSnapshot{TopN: HealthObservationTopN, IntervalSeconds: s.data.IntervalSeconds, ProbeModels: slices.Clone(s.models), Channels: []ObservationChannel{}, Results: []ObservationResult{}, UnavailableReason: s.reason}
	for _, c := range s.candidates {
		row := ObservationChannel{ObservationCandidate: c}
		for _, t := range c.Targets {
			e := s.data.Entries[observationKey(c.ChannelID, t.Model)]
			if e == nil {
				continue
			}
			row.InFlight = row.InFlight || e.RunID != 0
			row.Queued = row.Queued || e.Queued
			row.LastProbeAt = max(row.LastProbeAt, e.LastProbeAt)
			due := e.Anchor + int64(s.data.IntervalSeconds)
			if e.Queued {
				due = s.now().Unix()
			}
			if row.NextProbeAt == 0 || due < row.NextProbeAt {
				row.NextProbeAt = due
			}
			row.ResultCount += len(e.Results)
			if len(e.Results) > 0 {
				r := e.Results[len(e.Results)-1]
				if row.LastResult == nil || newerObservationResult(r, *row.LastResult) {
					row.LastResult = &r
				}
			}
		}
		out.Channels = append(out.Channels, row)
	}
	for _, e := range s.data.Entries {
		for _, r := range e.Results {
			out.Results = append(out.Results, ObservationResult{ChannelID: e.ChannelID, ChannelName: e.Name, Result: r})
		}
	}
	sort.Slice(out.Results, func(i, j int) bool {
		return newerObservationResult(out.Results[i].Result, out.Results[j].Result)
	})
	// A dashboard refresh stays bounded; the persisted history is separately
	// capped per model and globally by HTML bytes.
	out.Results = out.Results[:min(24, len(out.Results))]
	return out, nil
}

func newerObservationResult(a, b quarantine.Result) bool {
	if a.Timestamp != b.Timestamp {
		return a.Timestamp > b.Timestamp
	}
	// IDs share a fixed prefix followed by an unpadded decimal run number.
	// Compare digit length first so run 10 sorts after run 9 in the same second.
	if len(a.ID) != len(b.ID) {
		return len(a.ID) > len(b.ID)
	}
	return a.ID > b.ID
}

func (s *ObservationStore) Request(id int) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.unavailable {
		return ErrObservationUnavailable
	}
	var entries []*observationEntry
	for _, c := range s.candidates {
		if c.ChannelID == id {
			for _, t := range c.Targets {
				entries = append(entries, s.data.Entries[observationKey(id, t.Model)])
			}
		}
	}
	if len(entries) == 0 || s.reason != "" {
		return ErrObservationTarget
	}
	for _, e := range entries {
		if e == nil {
			return ErrObservationTarget
		}
		if e.Queued || e.RunID != 0 {
			return ErrObservationBusy
		}
	}
	return s.changeLocked(func() {
		for _, e := range entries {
			e.Queued = true
		}
	})
}
func (s *ObservationStore) currentLocked(task ObservationTask) bool {
	if s.unavailable || task.Revision != s.revision || s.reason != "" {
		return false
	}
	e := s.data.Entries[observationKey(task.Target.ChannelID, task.Target.Model)]
	if e == nil || e.RunID != task.RunID || e.RunExpires <= s.now().Unix() {
		return false
	}
	for _, c := range s.candidates {
		for _, t := range c.Targets {
			if t == task.Target {
				return true
			}
		}
	}
	return false
}
func (s *ObservationStore) Valid(task ObservationTask) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.currentLocked(task)
}
func (s *ObservationStore) Claim() (*ObservationTask, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.unavailable {
		return nil, ErrObservationUnavailable
	}
	if s.reason != "" {
		return nil, nil
	}
	for _, e := range s.data.Entries {
		if e.RunID != 0 && e.RunExpires > s.now().Unix() {
			return nil, nil
		}
	}
	expired := false
	for _, e := range s.data.Entries {
		if e.RunID != 0 {
			expired = true
			break
		}
	}
	if expired {
		if err := s.changeLocked(func() {
			for _, e := range s.data.Entries {
				if e.RunID != 0 {
					e.RunID = 0
					e.RunExpires = 0
					e.Queued = false
					e.Anchor = s.now().Unix()
				}
			}
		}); err != nil {
			return nil, err
		}
	}
	var chosen *ObservationTarget
	var entry *observationEntry
	for _, c := range s.candidates {
		for _, t := range c.Targets {
			e := s.data.Entries[observationKey(c.ChannelID, t.Model)]
			if e == nil || e.BudgetRetryAt > s.now().Unix() || !e.Queued && e.Anchor+int64(s.data.IntervalSeconds) > s.now().Unix() {
				continue
			}
			if entry == nil || e.Queued && !entry.Queued || e.Queued == entry.Queued && e.Anchor < entry.Anchor {
				copy := t
				chosen = &copy
				entry = e
			}
		}
	}
	if chosen == nil {
		return nil, nil
	}
	var task ObservationTask
	err := s.changeLocked(func() {
		s.data.NextRunID++
		entry.RunID = s.data.NextRunID
		entry.RunExpires = s.now().Unix() + int64(quarantine.HTMLProbeLease/time.Second)
		task = ObservationTask{Target: *chosen, RunID: entry.RunID, Revision: s.revision}
	})
	if err != nil {
		return nil, err
	}
	return &task, nil
}

// Retry keeps the paid cadence unchanged when the shared scheduler lease is busy.
func (s *ObservationStore) Retry(task ObservationTask) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	e := s.data.Entries[observationKey(task.Target.ChannelID, task.Target.Model)]
	if e == nil || e.RunID != task.RunID {
		return ErrObservationTarget
	}
	return s.changeLocked(func() { e.RunID = 0; e.RunExpires = 0 })
}
func (s *ObservationStore) Complete(task ObservationTask, result quarantine.Result) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	e := s.data.Entries[observationKey(task.Target.ChannelID, task.Target.Model)]
	if e == nil || e.RunID != task.RunID {
		return ErrObservationTarget
	}
	if !s.currentLocked(task) {
		result = quarantine.Result{Reason: "canceled"}
	}
	if result.Reason == "deferred_budget" {
		return s.changeLocked(func() { e.RunID = 0; e.RunExpires = 0; e.BudgetRetryAt = s.now().Unix() + 60 })
	}
	if len(result.HTML) > quarantine.MaxHTMLBytes {
		result = quarantine.Result{Reason: "output_too_large"}
	}
	result.ID = fmt.Sprintf("observation-%d", task.RunID)
	result.Timestamp = s.now().Unix()
	result.Model = task.Target.Model
	result.ReasoningEffort = "low"
	result.ProbeRevision = task.Revision
	result.PromptVersion = quarantine.PromptVersion
	result.CanApprove = false
	return s.changeLocked(func() {
		e.RunID = 0
		e.RunExpires = 0
		e.Queued = false
		e.LastProbeAt = result.Timestamp
		e.Anchor = result.Timestamp
		e.Results = append(e.Results, result)
		if len(e.Results) > quarantine.MaxResults {
			e.Results = e.Results[len(e.Results)-quarantine.MaxResults:]
		}
		for {
			total := 0
			var oldest *observationEntry
			for _, row := range s.data.Entries {
				for _, r := range row.Results {
					total += len(r.HTML)
				}
				if len(row.Results) > 0 && (oldest == nil || row.Results[0].Timestamp < oldest.Results[0].Timestamp) {
					oldest = row
				}
			}
			if total <= quarantine.MaxStoredHTMLBytes || oldest == nil {
				break
			}
			oldest.Results = oldest.Results[1:]
		}
	})
}
