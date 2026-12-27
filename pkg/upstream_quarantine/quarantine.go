package upstreamquarantine

import (
	"cmp"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"maps"
	"math"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/QuantumNous/new-api/common"
)

const (
	Model         = "gpt-6-astra"
	Prompt        = "创建一个HTML，内容是SVG绘制一个马斯克骑自行车的2D动画，你不需要任何测试"
	PromptVersion = "musk-bicycle-v1"
	Interval      = 30 * time.Minute
	// HTML generation waits for the complete document; keep leases alive through cleanup.
	HTMLProbeTimeout   = 10 * time.Minute
	HTMLProbeLease     = HTMLProbeTimeout + time.Minute
	MaxResults         = 48
	MaxUpstreams       = 64
	MaxApprovedHistory = 256
	MaxHTMLBytes       = 256 << 10
	MaxStoredHTMLBytes = 32 << 20
)

var ErrUnavailable = errors.New("quarantine_storage_unavailable")
var ErrNotFound = errors.New("quarantine_not_found")
var ErrNotReviewable = errors.New("quarantine_result_not_reviewable")

// Input is private. Never marshal it into an administrative response or log.
type Input struct {
	Proxy          string            `json:"proxy,omitempty"`
	Models         []string          `json:"models,omitempty"`
	ModelMapping   map[string]string `json:"model_mapping,omitempty"`
	MaxConcurrency int               `json:"max_concurrency,omitempty"`
	Priority       int64             `json:"priority,omitempty"`
	Weight         *int              `json:"weight,omitempty"`
	Name           string            `json:"name"`
	BaseURL        string            `json:"base_url"`
	Key            string            `json:"key"`
	Groups         []string          `json:"groups"`
	Multiplier     float64           `json:"multiplier"`
	Protocol       string            `json:"protocol"`
	DeclaredModels []string          `json:"-"`
}

func ValidateInput(in Input) error {
	if _, err := common.ParseProxyURLStrict(in.Proxy); err != nil {
		return errors.New("quarantine_invalid_proxy")
	}
	if in.MaxConcurrency < 0 || in.MaxConcurrency > 1000000 || in.Priority < -1000000 || in.Priority > 1000000 || in.Weight != nil && (*in.Weight < 0 || *in.Weight > 1000000) {
		return errors.New("quarantine_invalid_policy")
	}
	u, err := url.Parse(in.BaseURL)
	if err != nil || u.Host == "" || (u.Scheme != "http" && u.Scheme != "https") || u.User != nil || u.RawQuery != "" || u.Fragment != "" || len(in.BaseURL) > 2048 {
		return errors.New("quarantine_invalid_url")
	}
	if strings.TrimSpace(in.Name) == "" || utf8.RuneCountInString(in.Name) > 80 || len(in.Key) < 1 || len(in.Key) > 8192 || strings.ContainsAny(in.Key, "\r\n\x00") {
		return errors.New("quarantine_invalid_input")
	}
	if math.IsNaN(in.Multiplier) || math.IsInf(in.Multiplier, 0) || in.Multiplier <= 0 || in.Multiplier > 100 {
		return errors.New("quarantine_invalid_multiplier")
	}
	if in.Protocol != "responses" && in.Protocol != "chat_completions" {
		return errors.New("quarantine_invalid_protocol")
	}
	if len(in.Groups) == 0 || len(in.Groups) > 8 || len(strings.Join(in.Groups, ",")) > 64 {
		return errors.New("quarantine_invalid_groups")
	}
	for _, group := range in.Groups {
		if group == "" || strings.TrimSpace(group) != group || strings.ContainsAny(group, ",\r\n\x00") {
			return errors.New("quarantine_invalid_groups")
		}
	}
	return nil
}

type Result struct {
	SourceRevision  uint64 `json:"source_revision,omitempty"`
	Model           string `json:"model"`
	ReasoningEffort string `json:"reasoning_effort"`
	ProbeRevision   uint64 `json:"probe_revision"`
	CanApprove      bool   `json:"can_approve"`
	ID              string `json:"id"`
	Timestamp       int64  `json:"timestamp"`
	LatencyMS       int64  `json:"latency_ms"`
	Success         bool   `json:"success"`
	Reason          string `json:"reason"`
	HTML            string `json:"html,omitempty"`
	PromptVersion   string `json:"prompt_version"`
	InputTokens     int64  `json:"input_tokens"`
	OutputTokens    int64  `json:"output_tokens"`
}

type entry struct {
	SourceRevision              uint64                   `json:"source_revision,omitempty"`
	AvailableModels             []string                 `json:"available_models"`
	ModelSchedule               map[string]ModelSchedule `json:"model_schedule"`
	RunModel                    string                   `json:"run_model,omitempty"`
	RunRevision                 uint64                   `json:"run_revision,omitempty"`
	ApprovedModel               string                   `json:"approved_model,omitempty"`
	ID                          int                      `json:"id"`
	Config                      Input                    `json:"config"`
	Marker                      string                   `json:"marker"`
	Status                      string                   `json:"status"`
	CreatedAt                   int64                    `json:"created_at"`
	NextProbeAt                 int64                    `json:"next_probe_at"`
	LastProbeAt                 int64                    `json:"last_probe_at"`
	RunID                       uint64                   `json:"run_id"`
	RunExpires                  int64                    `json:"run_expires"`
	ChannelID                   int                      `json:"channel_id"`
	ApprovedResultID            string                   `json:"approved_result_id"`
	ApprovedAt                  int64                    `json:"approved_at,omitempty"`
	Results                     []Result                 `json:"results"`
	SourceChannelID             int                      `json:"source_channel_id,omitempty"`
	SourceFingerprint           string                   `json:"source_fingerprint,omitempty"`
	MonitoringUnavailableReason string                   `json:"monitoring_unavailable_reason,omitempty"`
}

type state struct {
	Schema    int            `json:"schema"`
	NextID    int            `json:"next_id"`
	NextRunID uint64         `json:"next_run_id"`
	Entries   map[int]*entry `json:"entries"`
}

type Upstream struct {
	ProbeModels                 []string        `json:"probe_models"`
	UnsupportedProbeModels      []string        `json:"unsupported_probe_models"`
	AvailableModels             []string        `json:"available_models"`
	ModelSchedule               []ModelSchedule `json:"model_schedule"`
	ID                          int             `json:"id"`
	Name                        string          `json:"name"`
	BaseURL                     string          `json:"base_url"`
	Groups                      []string        `json:"groups"`
	Multiplier                  float64         `json:"multiplier"`
	Protocol                    string          `json:"protocol"`
	Status                      string          `json:"status"`
	CreatedAt                   int64           `json:"created_at"`
	NextProbeAt                 int64           `json:"next_probe_at"`
	LastProbeAt                 int64           `json:"last_probe_at"`
	InFlight                    bool            `json:"in_flight"`
	LastResult                  *Result         `json:"last_result,omitempty"`
	ResultCount                 int             `json:"result_count"`
	CanApprove                  bool            `json:"can_approve"`
	ChannelID                   int             `json:"channel_id,omitempty"`
	SourceChannelID             int             `json:"source_channel_id,omitempty"`
	MonitoringEnabled           bool            `json:"monitoring_enabled"`
	MonitoringUnavailableReason string          `json:"monitoring_unavailable_reason,omitempty"`
	SourceMissing               bool            `json:"source_missing"`
	CanDelete                   bool            `json:"can_delete"`
	CanDeleteSource             bool            `json:"can_delete_source"`
}

type Task struct {
	Model             string
	ProbeRevision     uint64
	ID                int
	RunID             uint64
	Marker            string
	Config            Input
	SourceChannelID   int
	SourceFingerprint string
}
type Admission struct {
	Model             string
	ProbeRevision     uint64
	Marker            string
	Config            Input
	SourceChannelID   int
	SourceFingerprint string
}
type Store struct {
	mu                     sync.Mutex
	path                   string
	data                   state
	now                    func() time.Time
	unavailable            bool
	probeModels            []string
	probeRevision          uint64
	unsupportedProbeModels []string
}

func New(path string) *Store {
	return &Store{path: path, data: state{Schema: 1, Entries: make(map[int]*entry)}, now: time.Now, probeModels: []string{Model}}
}

func (s *Store) Load() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	f, err := os.Open(s.path)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		s.unavailable = true
		return ErrUnavailable
	}
	data, err := io.ReadAll(io.LimitReader(f, 48<<20+1))
	closeErr := f.Close()
	if err == nil {
		err = closeErr
	}
	var loaded state
	if err != nil || len(data) > 48<<20 || common.Unmarshal(data, &loaded) != nil || loaded.Schema != 1 || loaded.Entries == nil || len(loaded.Entries) > MaxUpstreams+MaxApprovedHistory {
		s.unavailable = true
		return ErrUnavailable
	}
	total, active := 0, 0
	for id, e := range loaded.Entries {
		if e == nil || e.ID != id || id <= 0 || loaded.NextID < id || len(e.Marker) != 32 || e.SourceChannelID == 0 && ValidateInput(e.Config) != nil || len(e.Results) > MaxResults || !slices.Contains([]string{"pending", "paused", "importing", "admitting", "approved"}, e.Status) {
			s.unavailable = true
			return ErrUnavailable
		}
		if e.Status != "approved" {
			active++
		}
		if e.AvailableModels == nil {
			e.AvailableModels = []string{Model}
		}
		if e.ModelSchedule == nil {
			e.ModelSchedule = map[string]ModelSchedule{Model: {Model: Model, NextProbeAt: e.NextProbeAt, LastProbeAt: e.LastProbeAt}}
		}
		for i := range e.Results {
			if e.Results[i].Model == "" {
				e.Results[i].Model = Model
			}
			if e.Results[i].ReasoningEffort == "" {
				e.Results[i].ReasoningEffort = "low"
			}
		}
		for _, r := range e.Results {
			if len(r.HTML) > MaxHTMLBytes {
				s.unavailable = true
				return ErrUnavailable
			}
			total += len(r.HTML)
		}
		if e.RunID != 0 {
			running := e.RunModel
			if running == "" {
				running = Model
			}
			schedule := e.ModelSchedule[running]
			schedule.Model = running
			schedule.NextProbeAt = s.now().Add(Interval).Unix()
			e.ModelSchedule[running] = schedule
			e.RunID = 0
			e.RunExpires = 0
			e.NextProbeAt = s.now().Add(Interval).Unix()
		}
	}
	if total > MaxStoredHTMLBytes || active > MaxUpstreams {
		s.unavailable = true
		return ErrUnavailable
	}
	s.data = loaded
	if err = s.saveLocked(); err != nil {
		s.unavailable = true
		return err
	}
	return nil
}

func (s *Store) saveLocked() error {
	if s.unavailable {
		return ErrUnavailable
	}
	if s.path == "" {
		return nil
	}
	data, err := common.Marshal(s.data)
	if err != nil {
		return ErrUnavailable
	}
	// JSON escaping can make a raw HTML byte cap insufficient. Persist only
	// states that the bounded loader can reopen, even for adversarial output.
	if len(data) > 48<<20 {
		excess := len(data) - (48 << 20)
		for _, e := range s.data.Entries {
			for i := range e.Results {
				if excess <= 0 {
					break
				}
				if (e.Status != "approved" && i == len(e.Results)-1) || e.Results[i].HTML == "" {
					continue
				}
				encoded, _ := common.Marshal(e.Results[i].HTML)
				excess -= len(encoded) - 2
				e.Results[i].HTML = ""
			}
		}
		data, err = common.Marshal(s.data)
		if err != nil || len(data) > 48<<20 {
			return ErrUnavailable
		}
	}
	if err = os.MkdirAll(filepath.Dir(s.path), 0700); err != nil {
		return ErrUnavailable
	}
	f, err := os.CreateTemp(filepath.Dir(s.path), ".quarantine-*")
	if err != nil {
		return ErrUnavailable
	}
	name := f.Name()
	defer os.Remove(name)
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
		err = replaceStateFile(name, s.path)
	}
	if err != nil {
		return ErrUnavailable
	}
	return nil
}

func (s *Store) viewLocked(e *entry) Upstream {
	out := Upstream{ID: e.ID, Name: e.Config.Name, BaseURL: e.Config.BaseURL, Groups: slices.Clone(e.Config.Groups), Multiplier: e.Config.Multiplier, Protocol: e.Config.Protocol, Status: e.Status, CreatedAt: e.CreatedAt, NextProbeAt: e.NextProbeAt, LastProbeAt: e.LastProbeAt, InFlight: e.RunID != 0, ResultCount: len(e.Results), ChannelID: e.ChannelID, SourceChannelID: e.SourceChannelID, MonitoringEnabled: e.Status == "pending"}
	if len(e.Results) > 0 {
		r := e.Results[len(e.Results)-1]
		r.HTML = ""
		out.LastResult = &r
		out.LastResult.CanApprove = s.reviewableLocked(e, e.Results[len(e.Results)-1].ID)
		for _, result := range e.Results {
			if s.reviewableLocked(e, result.ID) {
				out.CanApprove = true
				break
			}
		}
	}
	out.AvailableModels = slices.Clone(e.AvailableModels)
	out.ProbeModels = s.eligibleModelsLocked(e)
	out.UnsupportedProbeModels = []string{}
	for _, name := range s.unsupportedProbeModels {
		if slices.Contains(e.AvailableModels, name) {
			out.UnsupportedProbeModels = append(out.UnsupportedProbeModels, name)
		}
	}
	out.ModelSchedule = []ModelSchedule{}
	out.NextProbeAt = 0
	for _, name := range out.ProbeModels {
		schedule := e.ModelSchedule[name]
		schedule.Model = name
		out.ModelSchedule = append(out.ModelSchedule, schedule)
		if e.Status == "pending" && (out.NextProbeAt == 0 || schedule.NextProbeAt < out.NextProbeAt) {
			out.NextProbeAt = schedule.NextProbeAt
		}
	}
	out.MonitoringUnavailableReason = e.MonitoringUnavailableReason
	if out.MonitoringUnavailableReason == "probe_model_unavailable" {
		out.MonitoringUnavailableReason = ""
	}
	if out.MonitoringUnavailableReason == "" {
		if len(s.probeModels) == 0 {
			out.MonitoringUnavailableReason = "probe_selection_empty"
		} else if len(out.ProbeModels) == 0 {
			out.MonitoringUnavailableReason = "probe_selected_models_unavailable"
			if len(out.UnsupportedProbeModels) > 0 {
				out.MonitoringUnavailableReason = "probe_low_unsupported"
			}
		}
	}
	out.CanDelete = e.Status != "admitting" && e.Status != "importing" && (e.SourceChannelID == 0 || e.Status == "approved")
	return out
}
func (s *Store) reviewableLocked(e *entry, id string) bool {
	if (e.Status != "pending" && e.Status != "paused") || e.RunID != 0 || len(e.Results) == 0 {
		return false
	}
	var r *Result
	for i := len(e.Results) - 1; i >= 0; i-- {
		if e.Results[i].ID == id {
			r = &e.Results[i]
			for _, later := range e.Results[i+1:] {
				if later.Model == r.Model {
					return false
				}
			}
			break
		}
	}
	return r != nil && r.SourceRevision == e.SourceRevision && r.Success && r.HTML != "" && r.PromptVersion == PromptVersion && s.now().Unix()-r.Timestamp <= 3600 && slices.Contains(s.eligibleModelsLocked(e), r.Model) && r.ProbeRevision == s.probeRevision
}

// List contains current quarantine members only. Approved records stay private
// for audit, direct result lookup and safe retries, not as a second pool copy.
func (s *Store) List() ([]Upstream, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.unavailable {
		return nil, ErrUnavailable
	}
	out := make([]Upstream, 0, len(s.data.Entries))
	for _, e := range s.data.Entries {
		if e.Status == "approved" || e.Status == "admitting" && e.ChannelID > 0 {
			continue
		}
		out = append(out, s.viewLocked(e))
	}
	slices.SortFunc(out, func(a, b Upstream) int { return b.ID - a.ID })
	return out, nil
}

func (s *Store) activeCountLocked() int {
	count := 0
	for _, e := range s.data.Entries {
		if e.Status != "approved" {
			count++
		}
	}
	return count
}

// Keep bounded audit/retry records without consuming active quarantine slots.
// IDs are never reused: a request for an expired record returns not-found and
// cannot recreate a previously admitted channel.
func (s *Store) pruneApprovedHistoryLocked() map[int]*entry {
	approved := make([]*entry, 0)
	for _, e := range s.data.Entries {
		if e.Status == "approved" {
			approved = append(approved, e)
		}
	}
	slices.SortFunc(approved, func(a, b *entry) int {
		aTime, bTime := a.ApprovedAt, b.ApprovedAt
		if aTime == 0 {
			aTime = a.CreatedAt
			if len(a.Results) > 0 {
				aTime = max(aTime, a.Results[len(a.Results)-1].Timestamp)
			}
		}
		if bTime == 0 {
			bTime = b.CreatedAt
			if len(b.Results) > 0 {
				bTime = max(bTime, b.Results[len(b.Results)-1].Timestamp)
			}
		}
		if order := cmp.Compare(aTime, bTime); order != 0 {
			return order
		}
		return cmp.Compare(a.ID, b.ID)
	})
	removed := make(map[int]*entry)
	for _, e := range approved[:max(0, len(approved)-MaxApprovedHistory)] {
		removed[e.ID] = e
		delete(s.data.Entries, e.ID)
	}
	return removed
}
func (s *Store) Results(id, page, size int) (Upstream, []Result, int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.unavailable {
		return Upstream{}, nil, 0, ErrUnavailable
	}
	e := s.data.Entries[id]
	if e == nil {
		return Upstream{}, nil, 0, ErrNotFound
	}
	page = max(1, min(10000, page))
	size = max(1, min(24, size))
	n := len(e.Results)
	out := []Result{}
	for i := n - 1 - (page-1)*size; i >= 0 && len(out) < size; i-- {
		result := e.Results[i]
		result.CanApprove = s.reviewableLocked(e, result.ID)
		out = append(out, result)
	}
	return s.viewLocked(e), out, n, nil
}
func (s *Store) Create(in Input, monitoring ...bool) (Upstream, error) {
	in.Name = strings.TrimSpace(in.Name)
	in.BaseURL = strings.TrimRight(strings.TrimSpace(in.BaseURL), "/")
	in.Key = strings.TrimSpace(in.Key)
	in.Groups = slices.Clone(in.Groups)
	if err := ValidateInput(in); err != nil {
		return Upstream{}, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.unavailable {
		return Upstream{}, ErrUnavailable
	}
	if s.activeCountLocked() >= MaxUpstreams {
		return Upstream{}, errors.New("quarantine_pool_limit")
	}
	random := make([]byte, 16)
	if _, err := rand.Read(random); err != nil {
		return Upstream{}, ErrUnavailable
	}
	pruned := s.pruneApprovedHistoryLocked()
	s.data.NextID++
	e := &entry{ID: s.data.NextID, Config: in, Marker: hex.EncodeToString(random), Status: "pending", CreatedAt: s.now().Unix(), NextProbeAt: s.now().Unix(), Results: []Result{}, AvailableModels: append([]string{}, in.DeclaredModels...), ModelSchedule: map[string]ModelSchedule{}}
	for _, name := range e.AvailableModels {
		e.ModelSchedule[name] = ModelSchedule{Model: name, NextProbeAt: s.now().Unix()}
	}
	s.data.Entries[e.ID] = e
	if len(monitoring) > 0 && !monitoring[0] {
		e.Status = "paused"
		e.NextProbeAt = 0
	}
	if err := s.saveLocked(); err != nil {
		delete(s.data.Entries, e.ID)
		s.data.NextID--
		maps.Copy(s.data.Entries, pruned)
		return Upstream{}, err
	}
	return s.viewLocked(e), nil
}
func (s *Store) SetPaused(id int, paused bool) (Upstream, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	e := s.data.Entries[id]
	if e == nil {
		return Upstream{}, ErrNotFound
	}
	if e.Status != "pending" && e.Status != "paused" {
		return Upstream{}, ErrNotReviewable
	}
	if !paused && e.MonitoringUnavailableReason != "" && e.MonitoringUnavailableReason != "probe_model_unavailable" {
		return Upstream{}, errors.New("quarantine_monitoring_unsupported")
	}
	old := *e
	e.RunID = 0
	e.RunExpires = 0
	if paused {
		e.Status = "paused"
		e.NextProbeAt = 0
	} else {
		e.Status = "pending"
		e.NextProbeAt = s.now().Unix()
		for _, name := range s.eligibleModelsLocked(e) {
			schedule := e.ModelSchedule[name]
			schedule.Model = name
			schedule.NextProbeAt = e.NextProbeAt
			e.ModelSchedule[name] = schedule
		}
	}
	if err := s.saveLocked(); err != nil {
		*e = old
		return Upstream{}, err
	}
	return s.viewLocked(e), nil
}

// EnableSourceProtocol upgrades a previously unsupported source without
// resuming monitoring or trusting a channel whose identity has changed.
func (s *Store) EnableSourceProtocol(id int, marker, fingerprint string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.unavailable {
		return ErrUnavailable
	}
	e := s.data.Entries[id]
	if e == nil || e.SourceChannelID == 0 || e.Marker != marker || e.SourceFingerprint != fingerprint {
		return ErrNotReviewable
	}
	if e.MonitoringUnavailableReason != "probe_protocol_unsupported" {
		return nil
	}
	if e.Status != "paused" || e.RunID != 0 {
		return ErrNotReviewable
	}
	e.MonitoringUnavailableReason = ""
	if err := s.saveLocked(); err != nil {
		e.MonitoringUnavailableReason = "probe_protocol_unsupported"
		return err
	}
	return nil
}

// RefreshTaskSource serializes token rotation with pause, deletion and approval.
// A failed state write closes the store; an SQL/state mismatch after a crash is
// rejected by the normal source fingerprint check instead of admitting it.
func (s *Store) RefreshTaskSource(task Task, refresh func() (string, error)) (Task, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.unavailable {
		return task, ErrUnavailable
	}
	e := s.data.Entries[task.ID]
	if e == nil || e.SourceChannelID == 0 || e.Status != "pending" || e.Marker != task.Marker || e.SourceFingerprint != task.SourceFingerprint || e.RunID != task.RunID || e.RunExpires <= s.now().Unix() || e.RunModel != task.Model || task.ProbeRevision != s.probeRevision || !slices.Contains(s.eligibleModelsLocked(e), task.Model) {
		return task, ErrNotReviewable
	}
	fingerprint, err := refresh()
	if err != nil {
		return task, err
	}
	if fingerprint == "" {
		return task, ErrNotReviewable
	}
	e.SourceFingerprint = fingerprint
	e.SourceRevision++
	if err := s.saveLocked(); err != nil {
		s.unavailable = true
		return task, err
	}
	task.SourceFingerprint = fingerprint
	return task, nil
}
func (s *Store) Delete(id int, sourceMissing ...bool) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	e := s.data.Entries[id]
	if e == nil {
		return ErrNotFound
	}
	orphan := e.SourceChannelID > 0 && len(sourceMissing) > 0 && sourceMissing[0]
	if !orphan && (e.Status == "admitting" || e.Status == "importing" || e.SourceChannelID != 0 && e.Status != "approved") {
		return ErrNotReviewable
	}
	delete(s.data.Entries, id)
	if err := s.saveLocked(); err != nil {
		s.data.Entries[id] = e
		return err
	}
	return nil
}

// DeleteSource holds the same lock as approval. Persist the paused state first,
// so failed SQL deletion is safe to retry and an outstanding probe is canceled.
// The callback must atomically verify the source's quarantine marker and status
// before deleting its channel and abilities; it may accept an already absent row.
func (s *Store) DeleteSource(id int, remove func(Admission) error) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.unavailable {
		return 0, ErrUnavailable
	}
	e := s.data.Entries[id]
	if e == nil {
		return 0, ErrNotFound
	}
	if e.SourceChannelID <= 0 || e.Status != "pending" && e.Status != "paused" {
		return 0, ErrNotReviewable
	}
	previous := *e
	e.Status, e.RunID, e.RunExpires, e.NextProbeAt = "paused", 0, 0, 0
	if err := s.saveLocked(); err != nil {
		*e = previous
		return 0, err
	}
	if err := remove(Admission{Marker: e.Marker, Config: e.Config, SourceChannelID: e.SourceChannelID, SourceFingerprint: e.SourceFingerprint}); err != nil {
		return 0, err
	}
	delete(s.data.Entries, id)
	if err := s.saveLocked(); err != nil {
		s.data.Entries[id] = e
		return e.SourceChannelID, err
	}
	return e.SourceChannelID, nil
}

// MayDeleteSource is only a display capability. DeleteSource and its SQL
// callback recheck these conditions while serializing the actual mutation.
func (s *Store) MayDeleteSource(id int, marker string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	e := s.data.Entries[id]
	return !s.unavailable && e != nil && e.SourceChannelID > 0 && (e.Status == "pending" || e.Status == "paused") && e.Marker == marker
}
func (s *Store) Claim() (*Task, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.unavailable {
		return nil, ErrUnavailable
	}
	now := s.now().Unix()
	var candidate *entry
	var selected string
	var due int64
	for _, e := range s.data.Entries {
		if e.RunID != 0 {
			if e.RunExpires > now {
				return nil, nil
			}
			running := e.RunModel
			if running == "" {
				running = Model
			}
			schedule := e.ModelSchedule[running]
			schedule.Model = running
			schedule.NextProbeAt = s.now().Add(Interval).Unix()
			if e.ModelSchedule == nil {
				e.ModelSchedule = map[string]ModelSchedule{}
			}
			e.ModelSchedule[running] = schedule
			e.RunID, e.RunExpires = 0, 0
			e.RunModel = ""
			if err := s.saveLocked(); err != nil {
				return nil, err
			}
		}
		if e.Status != "pending" {
			continue
		}
		for _, name := range s.eligibleModelsLocked(e) {
			schedule := e.ModelSchedule[name]
			if schedule.NextProbeAt <= now && (candidate == nil || schedule.NextProbeAt < due || schedule.NextProbeAt == due && (e.ID < candidate.ID || e.ID == candidate.ID && name < selected)) {
				candidate, selected, due = e, name, schedule.NextProbeAt
			}
		}
	}
	if candidate == nil {
		return nil, nil
	}
	old := *candidate
	candidate.ModelSchedule = maps.Clone(candidate.ModelSchedule)
	if candidate.ModelSchedule == nil {
		candidate.ModelSchedule = map[string]ModelSchedule{}
	}
	s.data.NextRunID++
	candidate.RunID = s.data.NextRunID
	candidate.RunExpires = now + int64(HTMLProbeLease/time.Second)
	candidate.LastProbeAt = now
	candidate.NextProbeAt = now + int64(Interval/time.Second)
	candidate.RunModel = selected
	candidate.RunRevision = s.probeRevision
	candidate.ModelSchedule[selected] = ModelSchedule{Model: selected, LastProbeAt: now, NextProbeAt: candidate.NextProbeAt}
	if err := s.saveLocked(); err != nil {
		*candidate = old
		s.data.NextRunID--
		return nil, err
	}
	return &Task{ID: candidate.ID, RunID: candidate.RunID, Marker: candidate.Marker, Config: candidate.Config, SourceChannelID: candidate.SourceChannelID, SourceFingerprint: candidate.SourceFingerprint, Model: selected, ProbeRevision: s.probeRevision}, nil
}
func (s *Store) Valid(task Task) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.validTaskLocked(task)
}

func (s *Store) validTaskLocked(task Task) bool {
	e := s.data.Entries[task.ID]
	return !s.unavailable && e != nil && e.Status == "pending" && e.Marker == task.Marker && e.SourceFingerprint == task.SourceFingerprint && e.RunID == task.RunID && e.RunExpires > s.now().Unix() && e.RunModel == task.Model && task.ProbeRevision == s.probeRevision && slices.Contains(s.eligibleModelsLocked(e), task.Model)
}

// PauseTask cannot let an old cancellation watcher pause a newer edited run.
func (s *Store) PauseTask(task Task) (bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.unavailable {
		return false, ErrUnavailable
	}
	if !s.validTaskLocked(task) {
		return false, nil
	}
	e := s.data.Entries[task.ID]
	before := *e
	e.Status = "paused"
	e.RunID, e.RunExpires, e.RunRevision = 0, 0, 0
	e.RunModel = ""
	e.NextProbeAt = 0
	if err := s.saveLocked(); err != nil {
		*e = before
		return false, err
	}
	return true, nil
}
func (s *Store) Complete(task Task, r Result) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	e := s.data.Entries[task.ID]
	if s.unavailable || e == nil || e.Status != "pending" || e.Marker != task.Marker || e.SourceFingerprint != task.SourceFingerprint || e.RunID != task.RunID || e.RunModel != task.Model || task.ProbeRevision != s.probeRevision || !slices.Contains(s.eligibleModelsLocked(e), task.Model) {
		return nil
	}
	oldEntries := make(map[int]*entry, len(s.data.Entries))
	for id, item := range s.data.Entries {
		copyEntry := *item
		copyEntry.Results = slices.Clone(item.Results)
		oldEntries[id] = &copyEntry
	}
	if r.Reason == "deferred_budget" {
		e.RunID, e.RunExpires, e.NextProbeAt = 0, 0, s.now().Unix()+60
		if err := s.saveLocked(); err != nil {
			s.data.Entries = oldEntries
			return err
		}
		return nil
	}
	encodedHTML, encodeErr := common.Marshal(r.HTML)
	if encodeErr != nil || len(r.HTML) > MaxHTMLBytes || len(encodedHTML) > MaxHTMLBytes {
		r.HTML = ""
		r.Success = false
		r.Reason = "output_too_large"
	}
	r.Model, r.ReasoningEffort, r.ProbeRevision = task.Model, "low", task.ProbeRevision
	r.SourceRevision = e.SourceRevision
	r.ID = fmt.Sprintf("%d-%d", e.ID, task.RunID)
	r.Timestamp = s.now().Unix()
	r.PromptVersion = PromptVersion
	r.LatencyMS = max(0, min(r.LatencyMS, HTMLProbeTimeout.Milliseconds()))
	r.InputTokens = max(0, min(r.InputTokens, math.MaxInt32))
	r.OutputTokens = max(0, min(r.OutputTokens, math.MaxInt32))
	if !slices.Contains([]string{"completed", "timeout", "upstream_failure", "incomplete_output", "invalid_html", "output_too_large", "canceled", "internal_error"}, r.Reason) {
		r.Reason = "upstream_failure"
	}
	if !r.Success {
		r.HTML = ""
	}
	e.RunID = 0
	e.RunExpires = 0
	e.Results = append(e.Results, r)
	if len(e.Results) > MaxResults {
		e.Results = slices.Clone(e.Results[len(e.Results)-MaxResults:])
	}
	for {
		total := 0
		var oldest *entry
		index := -1
		var ts int64
		for _, item := range s.data.Entries {
			for i, res := range item.Results {
				total += len(res.HTML)
				if (item.Status == "approved" || i < len(item.Results)-1) && res.HTML != "" && (oldest == nil || res.Timestamp < ts) {
					oldest = item
					index = i
					ts = res.Timestamp
				}
			}
		}
		if total <= MaxStoredHTMLBytes || oldest == nil {
			break
		}
		oldest.Results[index].HTML = ""
	}
	if err := s.saveLocked(); err != nil {
		s.data.Entries = oldEntries
		return err
	}
	return nil
}

// Approval is serialized with probe claims and mutation. The marker is persisted
// before SQL admission; callback must reconcile it after a crash/retry.
func (s *Store) Approve(id int, resultID string, admit func(Admission) (int, error), validate ...func(Admission) error) (Upstream, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.unavailable {
		return Upstream{}, ErrUnavailable
	}
	e := s.data.Entries[id]
	if e == nil {
		return Upstream{}, ErrNotFound
	}
	if e.Status == "approved" {
		if e.ApprovedResultID != resultID {
			return Upstream{}, ErrNotReviewable
		}
		return s.viewLocked(e), nil
	}
	reviewModel, reviewRevision := e.ApprovedModel, uint64(0)
	for _, r := range e.Results {
		if r.ID == resultID {
			reviewModel, reviewRevision = r.Model, r.ProbeRevision
			break
		}
	}
	if reviewModel == "" {
		reviewModel = Model
	}
	admission := admissionFor(e, reviewModel, reviewRevision)
	if len(validate) > 0 {
		if err := validate[0](admission); err != nil {
			return Upstream{}, ErrNotReviewable
		}
	}
	if e.Status != "admitting" {
		if !s.reviewableLocked(e, resultID) {
			return Upstream{}, ErrNotReviewable
		}
		old := *e
		e.Status = "admitting"
		e.ApprovedResultID = resultID
		e.ApprovedModel = reviewModel
		e.NextProbeAt = 0
		if err := s.saveLocked(); err != nil {
			*e = old
			return Upstream{}, err
		}
	} else if e.ApprovedResultID != resultID {
		return Upstream{}, ErrNotReviewable
	}
	channelID, err := admit(admission)
	if err != nil {
		return Upstream{}, errors.New("quarantine_admission_failed")
	}
	e.ChannelID = channelID
	e.Status = "approved"
	e.ApprovedAt = s.now().Unix()
	if err = s.saveLocked(); err != nil {
		e.Status = "admitting"
		e.ApprovedAt = 0
		return Upstream{}, err
	}
	return s.viewLocked(e), nil
}

// Import persists intent before changing the original channel. A crash leaves
// an importing entry that can only be reconciled into the disabled pool.
func (s *Store) Import(channelID int, fingerprint string, in Input, monitor bool, disable func(Admission) error, unavailableReason ...string) (Upstream, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.unavailable {
		return Upstream{}, ErrUnavailable
	}
	for _, e := range s.data.Entries {
		if e.SourceChannelID == channelID && e.Status != "approved" {
			return s.viewLocked(e), nil
		}
	}
	if s.activeCountLocked() >= MaxUpstreams {
		return Upstream{}, errors.New("quarantine_pool_limit")
	}
	random := make([]byte, 16)
	if _, err := rand.Read(random); err != nil {
		return Upstream{}, ErrUnavailable
	}
	pruned := s.pruneApprovedHistoryLocked()
	s.data.NextID++
	e := &entry{ID: s.data.NextID, Config: in, Marker: hex.EncodeToString(random), Status: "importing", CreatedAt: s.now().Unix(), SourceChannelID: channelID, SourceFingerprint: fingerprint, Results: []Result{}, AvailableModels: append([]string{}, in.DeclaredModels...), ModelSchedule: map[string]ModelSchedule{}}
	for _, name := range e.AvailableModels {
		e.ModelSchedule[name] = ModelSchedule{Model: name, NextProbeAt: s.now().Unix()}
	}
	s.data.Entries[e.ID] = e
	if len(unavailableReason) > 0 {
		e.MonitoringUnavailableReason = unavailableReason[0]
		if e.MonitoringUnavailableReason != "" {
			monitor = false
		}
	}
	if err := s.saveLocked(); err != nil {
		delete(s.data.Entries, e.ID)
		s.data.NextID--
		maps.Copy(s.data.Entries, pruned)
		return Upstream{}, err
	}
	if err := disable(Admission{Marker: e.Marker, Config: in, SourceChannelID: channelID, SourceFingerprint: fingerprint}); err != nil {
		return Upstream{}, errors.New("quarantine_import_failed")
	}
	e.Status = "paused"
	if monitor {
		e.Status = "pending"
		e.NextProbeAt = s.now().Unix()
	}
	if err := s.saveLocked(); err != nil {
		e.Status = "importing"
		return Upstream{}, err
	}
	return s.viewLocked(e), nil
}

// Reconcile only completes previously persisted operator intent. It never
// approves an unreviewed entry or automatically imports a new channel.
func (s *Store) Reconcile(disable func(Admission) error, admit func(Admission) (int, error)) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.unavailable {
		return ErrUnavailable
	}
	for _, e := range s.data.Entries {
		admission := admissionFor(e, e.ApprovedModel, 0)
		switch e.Status {
		case "importing":
			if err := disable(admission); err != nil {
				return errors.New("quarantine_import_failed")
			}
			e.Status = "paused"
			e.NextProbeAt = 0
		case "admitting":
			id, err := admit(admission)
			if err != nil {
				return errors.New("quarantine_admission_failed")
			}
			e.ChannelID = id
			e.Status = "approved"
			e.ApprovedAt = s.now().Unix()
		}
	}
	return s.saveLocked()
}
