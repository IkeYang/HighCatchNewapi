package channelscheduler

import (
	"errors"
	"fmt"
	"maps"
	"math"
	"math/rand/v2"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/QuantumNous/new-api/common"
)

const HistoryLimit = 2000

const DefaultProbeModel = "gpt-6-astra"

// ProbePolicy is shared by all automatic synthetic probes.
type ProbePolicy struct {
	Models          []string `json:"models"`
	Revision        uint64   `json:"revision"`
	ReasoningEffort string   `json:"reasoning_effort"`
}

type Config struct {
	HighCachePool               HighCachePoolConfig `json:"high_cache_pool"`
	ProbeModels                 []string            `json:"probe_models"`
	Mode                        string              `json:"mode"`
	PeakRecoveryIntervalMinutes int                 `json:"peak_recovery_interval_minutes"`
	FirstEventTimeoutSeconds    int                 `json:"first_event_timeout_seconds"`
	AffinityRetryLimit          int                 `json:"affinity_retry_limit"`
	ConsecutiveFailureThreshold int                 `json:"consecutive_failure_threshold"`
	ErrorRateWindow             int                 `json:"error_rate_window"`
	ErrorRateThresholdPercent   int                 `json:"error_rate_threshold_percent"`
	IdleProbeFailureThreshold   int                 `json:"idle_probe_failure_threshold"`
}

func defaultConfig() Config {
	return Config{HighCachePool: HighCachePoolConfig{ChannelIDs: []int{}, ProbabilityPercent: 30, Selection: "effective_cost"}, Mode: "observe", PeakRecoveryIntervalMinutes: 30, FirstEventTimeoutSeconds: 60,
		AffinityRetryLimit: 10, ProbeModels: []string{DefaultProbeModel}, ConsecutiveFailureThreshold: 3,
		ErrorRateWindow: 20, ErrorRateThresholdPercent: 50, IdleProbeFailureThreshold: 3}
}

// ConfigPatch applies an administrative update atomically without replacing
// settings omitted by this client or concurrently changed by another client.
type ConfigPatch struct {
	HighCachePool               *HighCachePoolConfig `json:"high_cache_pool"`
	ProbeModels                 *[]string            `json:"probe_models"`
	Mode                        *string              `json:"mode"`
	PeakRecoveryIntervalMinutes *int                 `json:"peak_recovery_interval_minutes"`
	FirstEventTimeoutSeconds    *int                 `json:"first_event_timeout_seconds"`
	AffinityRetryLimit          *int                 `json:"affinity_retry_limit"`
	ConsecutiveFailureThreshold *int                 `json:"consecutive_failure_threshold"`
	ErrorRateWindow             *int                 `json:"error_rate_window"`
	ErrorRateThresholdPercent   *int                 `json:"error_rate_threshold_percent"`
	IdleProbeFailureThreshold   *int                 `json:"idle_probe_failure_threshold"`
}

func (p ConfigPatch) Empty() bool {
	return p.HighCachePool == nil && p.ProbeModels == nil && p.Mode == nil && p.PeakRecoveryIntervalMinutes == nil &&
		p.FirstEventTimeoutSeconds == nil && p.AffinityRetryLimit == nil && p.ConsecutiveFailureThreshold == nil &&
		p.ErrorRateWindow == nil && p.ErrorRateThresholdPercent == nil && p.IdleProbeFailureThreshold == nil
}

func (p ConfigPatch) apply(config Config) Config {
	if p.HighCachePool != nil {
		config.HighCachePool = *p.HighCachePool
		config.HighCachePool.ChannelIDs = slices.Clone(p.HighCachePool.ChannelIDs)
	}
	if p.ProbeModels != nil {
		config.ProbeModels = append([]string{}, (*p.ProbeModels)...)
	}
	if p.Mode != nil {
		config.Mode = *p.Mode
	}
	if p.PeakRecoveryIntervalMinutes != nil {
		config.PeakRecoveryIntervalMinutes = *p.PeakRecoveryIntervalMinutes
	}
	if p.FirstEventTimeoutSeconds != nil {
		config.FirstEventTimeoutSeconds = *p.FirstEventTimeoutSeconds
	}
	if p.AffinityRetryLimit != nil {
		config.AffinityRetryLimit = *p.AffinityRetryLimit
	}
	if p.ConsecutiveFailureThreshold != nil {
		config.ConsecutiveFailureThreshold = *p.ConsecutiveFailureThreshold
	}
	if p.ErrorRateWindow != nil {
		config.ErrorRateWindow = *p.ErrorRateWindow
	}
	if p.ErrorRateThresholdPercent != nil {
		config.ErrorRateThresholdPercent = *p.ErrorRateThresholdPercent
	}
	if p.IdleProbeFailureThreshold != nil {
		config.IdleProbeFailureThreshold = *p.IdleProbeFailureThreshold
	}
	return config
}

func (p ConfigPatch) Validate() error { return ValidateConfig(p.apply(defaultConfig())) }

type Policy struct {
	Mode           string   `json:"mode"`
	ManualRate     *float64 `json:"manual_rate"`
	Priority       *int64   `json:"priority"`
	Weight         *int     `json:"weight"`
	MaxConcurrency int      `json:"max_concurrency"`
}

type Channel struct {
	InitialConcurrency  int               `json:"-"`
	IsMultiKey          bool              `json:"-"`
	ProbeUpstreamModels map[string]string `json:"-"`
	ProbePaths          map[string]string `json:"-"`
	Identity            string            `json:"-"`
	ID                  int               `json:"id"`
	Name                string            `json:"name"`
	Status              int               `json:"status"`
	Models              []string          `json:"models"`
	Groups              []string          `json:"groups"`
	Priority            int64             `json:"priority"`
	Weight              int               `json:"weight"`
	Rate                *float64          `json:"rate"`
	RateSource          string            `json:"rate_source"`
	RateFreshUntil      int64             `json:"rate_fresh_until"`
}

type AttemptSample struct {
	AdmissionEpoch     *uint64      `json:"-"`
	DeliveryFailure    bool         `json:"delivery_failure,omitempty"`
	Outcome            *UserOutcome `json:"outcome,omitempty"`
	Group              string       `json:"group"`
	RequestPath        string       `json:"request_path"`
	RoutingModel       string       `json:"-"`
	Identity           string       `json:"-"`
	RecoveryProbe      bool         `json:"-"`
	RecoveryGeneration uint64       `json:"-"`
	ChannelID          int          `json:"channel_id"`
	Model              string       `json:"model"`
	Success            bool         `json:"success"`
	Ignored            bool         `json:"ignored"`
	LatencyMS          int64        `json:"latency_ms"`
	TTFTMS             int64        `json:"ttft_ms"`
	HasTTFT            bool         `json:"has_ttft"`
	InputTokens        int64        `json:"input_tokens"`
	CacheReadTokens    int64        `json:"cache_read_tokens"`
	Reason             string       `json:"reason"`
}

type Metrics struct {
	SoftAdmissionPercent    int     `json:"soft_admission_percent"`
	SoftState               string  `json:"soft_state"`
	SoftNextRecoveryAt      int64   `json:"soft_next_recovery_at"`
	SoftRecoveryAnchorAt    int64   `json:"soft_recovery_anchor_at,omitempty"`
	SoftLastFailureAt       int64   `json:"soft_last_failure_at,omitempty"`
	SoftAdmissionCursor     int     `json:"soft_admission_cursor,omitempty"`
	SoftRecoverySuccesses   int     `json:"soft_recovery_successes,omitempty"`
	SoftConsecutiveFailures int     `json:"soft_consecutive_failures,omitempty"`
	SoftFailureWindow       []bool  `json:"soft_failure_window,omitempty"`
	ActivityGeneration      uint64  `json:"activity_generation"`
	IdleProbeLastAt         int64   `json:"idle_probe_last_at"`
	IdleProbeNextAt         int64   `json:"idle_probe_next_at"`
	IdleProbeFailures       int     `json:"idle_probe_failures"`
	IdleProbeInFlight       bool    `json:"idle_probe_in_flight"`
	BudgetRetryAt           int64   `json:"budget_retry_at,omitempty"`
	IdleProbeReason         string  `json:"idle_probe_reason"`
	LastSuccessAt           int64   `json:"last_success_at"`
	Group                   string  `json:"group"`
	RequestPath             string  `json:"request_path"`
	RoutingModel            string  `json:"routing_model"`
	NextProbeAt             int64   `json:"next_probe_at"`
	RecoveryStage           int     `json:"recovery_stage"`
	LastProbeAt             int64   `json:"last_probe_at"`
	FirstProbeSuccessAt     int64   `json:"first_probe_success_at"`
	RecoveryAnchorAt        int64   `json:"recovery_anchor_at"`
	RecoveryReason          string  `json:"recovery_reason"`
	LastFailureReason       string  `json:"last_failure_reason"`
	RecoveryProbeInFlight   bool    `json:"recovery_probe_in_flight"`
	ManualProbeRequested    bool    `json:"manual_probe_requested"`
	ManualRecovery          bool    `json:"manual_recovery,omitempty"`
	Model                   string  `json:"model"`
	Requests                int64   `json:"requests"`
	Successes               int64   `json:"successes"`
	Failures                int64   `json:"failures"`
	Ignored                 int64   `json:"ignored"`
	EWMAError               float64 `json:"ewma_error"`
	TTFTEWMA                float64 `json:"ttft_ewma_ms"`
	ConsecutiveFailures     int     `json:"consecutive_failures"`
	// True denotes a failed real attempt. Probes and ignored outcomes never enter this window.
	FailureWindow      []bool   `json:"failure_window,omitempty"`
	InputTokens        int64    `json:"input_tokens"`
	CacheReadTokens    int64    `json:"cache_read_tokens"`
	CacheTokenRate     *float64 `json:"cache_token_rate"`
	TTFTCount          int64    `json:"ttft_count"`
	TTFTSumMS          int64    `json:"ttft_sum_ms"`
	AvgTTFTMS          *int64   `json:"avg_ttft_ms"`
	LastSeen           int64    `json:"last_seen"`
	Health             string   `json:"health"`
	OpenUntil          int64    `json:"open_until"`
	CooldownSeconds    int64    `json:"cooldown_seconds"`
	RecoverySuccesses  int      `json:"recovery_successes"`
	RecoveryGeneration uint64   `json:"recovery_generation"`
	probeInFlight      bool
}

type ChannelView struct {
	DeliveryBufferUntil int64 `json:"delivery_buffer_until"`
	DeliveryBufferMS    int64 `json:"delivery_buffer_ms"`
	Channel
	Metrics
	InFlight        int       `json:"in_flight"`
	SelectionReason string    `json:"selection_reason"`
	Policy          Policy    `json:"policy"`
	ModelStats      []Metrics `json:"model_stats"`
}

type Summary struct {
	Channels        int     `json:"channels"`
	Enabled         int     `json:"enabled"`
	InFlight        int     `json:"in_flight"`
	Requests        int64   `json:"requests"`
	Successes       int64   `json:"successes"`
	Failures        int64   `json:"failures"`
	InputTokens     int64   `json:"input_tokens"`
	CacheReadTokens int64   `json:"cache_read_tokens"`
	CacheTokenRate  float64 `json:"cache_token_rate"`
}

type Snapshot struct {
	ProbePolicy                    ProbePolicy   `json:"probe_policy"`
	Config                         Config        `json:"config"`
	PeakRecoveryIntervalMinutes    int           `json:"peak_recovery_interval_minutes"`
	OffPeakRecoveryIntervalMinutes int           `json:"off_peak_recovery_interval_minutes"`
	RecoveryTimezone               string        `json:"recovery_timezone"`
	Mode                           string        `json:"mode"`
	Version                        uint64        `json:"version"`
	LastUpdated                    int64         `json:"last_updated"`
	StorageError                   string        `json:"storage_error"`
	HistoryLimit                   int           `json:"history_limit"`
	Summary                        Summary       `json:"summary"`
	Channels                       []ChannelView `json:"channels"`
}

type Event struct {
	Decision             *SelectionDecision `json:"decision,omitempty"`
	Outcome              *UserOutcome       `json:"outcome,omitempty"`
	Group                string             `json:"group,omitempty"`
	ProbeInputTokens     int64              `json:"probe_input_tokens,omitempty"`
	ProbeOutputTokens    int64              `json:"probe_output_tokens,omitempty"`
	ProbeCacheReadTokens int64              `json:"probe_cache_read_tokens,omitempty"`
	ID                   uint64             `json:"id"`
	Timestamp            int64              `json:"timestamp"`
	Type                 string             `json:"type"`
	ChannelID            int                `json:"channel_id,omitempty"`
	ChannelName          string             `json:"channel_name,omitempty"`
	Model                string             `json:"model,omitempty"`
	Reason               string             `json:"reason"`
	Success              *bool              `json:"success,omitempty"`
	LatencyMS            int64              `json:"latency_ms,omitempty"`
	Rate                 *float64           `json:"rate,omitempty"`
	RateSource           string             `json:"rate_source,omitempty"`
}

type History struct {
	Items    []Event `json:"items"`
	Page     int     `json:"page"`
	PageSize int     `json:"page_size"`
	Total    int     `json:"total"`
}

type channelState struct {
	admissionEpoch       uint64
	deliveryBufferUntil  int64
	softExitPreviousMode string
	policyRevision       uint64
	channel              Channel
	policy               Policy
	inFlight             int
	metrics              map[string]*Metrics
	reason               string
}

type rankedCandidate struct {
	state    *channelState
	metric   *Metrics
	priority int64
	rate     *float64
	weight   int
}

func (e *Engine) rankCandidateLocked(s *channelState, m *Metrics) rankedCandidate {
	priority := int64(0)
	manual := e.config.Mode == "manual" || s.policy.Mode == "manual"
	if manual {
		priority = s.channel.Priority
	}
	if manual && s.policy.Priority != nil {
		priority = *s.policy.Priority
	}
	weight := max(1, s.channel.Weight)
	if manual && s.policy.Weight != nil {
		weight = *s.policy.Weight
	}
	return rankedCandidate{state: s, metric: m, priority: priority, rate: e.trustedRateLocked(s), weight: min(weight, 1000000)}
}

// Circuit admission is checked before ranking. All admitted channels use the
// same priority/rate/weight rules, regardless of latency or recent failures.
func (e *Engine) candidateLessLocked(a, b rankedCandidate) bool {
	if a.priority != b.priority {
		return a.priority > b.priority
	}
	if e.config.Mode != "manual" {
		if (a.rate == nil) != (b.rate == nil) {
			return a.rate != nil
		}
		if a.rate != nil && *a.rate != *b.rate {
			return *a.rate < *b.rate
		}
	}
	return a.state.channel.ID < b.state.channel.ID
}

func (e *Engine) sameCandidateRankLocked(a, b rankedCandidate) bool {
	if a.priority != b.priority {
		return false
	}
	return e.config.Mode == "manual" || (a.rate == nil && b.rate == nil) || (a.rate != nil && b.rate != nil && *a.rate == *b.rate)
}

type Engine struct {
	probeRevision     uint64
	configRevision    uint64
	activeProbe       *RecoveryProbeTask
	activeProbeState  *channelState
	activeProbeMetric *Metrics
	nextProbeID       uint64
	mu                sync.Mutex
	writeMu           sync.Mutex
	config            Config
	version           uint64
	updated           int64
	channels          map[int]*channelState
	history           []Event
	historyStart      int
	nextID            uint64
	path              string
	storageError      string
	loadFailed        bool
	now               func() time.Time
}

func New(path string) *Engine {
	return &Engine{config: defaultConfig(), channels: make(map[int]*channelState), history: []Event{}, path: path, now: time.Now}
}

func (e *Engine) Config() Config {
	e.mu.Lock()
	defer e.mu.Unlock()
	config := e.config
	config.ProbeModels = slices.Clone(config.ProbeModels)
	config.HighCachePool.ChannelIDs = slices.Clone(config.HighCachePool.ChannelIDs)
	return config
}

func (e *Engine) ProbePolicy() ProbePolicy {
	e.mu.Lock()
	defer e.mu.Unlock()
	return ProbePolicy{Models: slices.Clone(e.config.ProbeModels), Revision: e.probeRevision, ReasoningEffort: "low"}
}

func ValidateProbeModels(models []string) error {
	if len(models) > 64 {
		return errors.New("at most 64 probe models are allowed")
	}
	seen := make(map[string]bool, len(models))
	for _, name := range models {
		if name == "" || name != strings.TrimSpace(name) || utf8.RuneCountInString(name) > 256 || strings.ContainsAny(name, "\r\n\x00") || seen[name] {
			return errors.New("invalid probe model selection")
		}
		seen[name] = true
	}
	return nil
}

func ValidateConfig(config Config) error {
	if err := config.HighCachePool.Validate(); err != nil {
		return err
	}
	if err := ValidateProbeModels(config.ProbeModels); err != nil {
		return err
	}
	if config.Mode != "observe" && config.Mode != "auto" && config.Mode != "manual" {
		return errors.New("invalid scheduler mode")
	}
	if config.PeakRecoveryIntervalMinutes < 1 || config.PeakRecoveryIntervalMinutes > 1440 {
		return errors.New("peak recovery interval must be between 1 and 1440 minutes")
	}
	if config.FirstEventTimeoutSeconds < 1 || config.FirstEventTimeoutSeconds > 60 {
		return errors.New("first event timeout must be between 1 and 60 seconds")
	}
	if config.AffinityRetryLimit < 1 || config.AffinityRetryLimit > 10 {
		return errors.New("affinity retry limit must be between 1 and 10 retries")
	}
	if config.ConsecutiveFailureThreshold < 1 || config.ConsecutiveFailureThreshold > 1000 ||
		config.ErrorRateWindow < 1 || config.ErrorRateWindow > 1000 ||
		config.IdleProbeFailureThreshold < 1 || config.IdleProbeFailureThreshold > 1000 {
		return errors.New("circuit breaker counts must be between 1 and 1000")
	}
	if config.ErrorRateThresholdPercent < 1 || config.ErrorRateThresholdPercent > 100 {
		return errors.New("circuit breaker failure percentage must be between 1 and 100")
	}
	return nil
}

func (e *Engine) Enabled() bool {
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.config.Mode != "observe"
}

func ValidatePolicy(p Policy) error {
	if p.Mode != "auto" && p.Mode != "manual" && p.Mode != "paused" && p.Mode != "drain" {
		return errors.New("invalid channel policy mode")
	}
	if p.ManualRate != nil && (math.IsNaN(*p.ManualRate) || math.IsInf(*p.ManualRate, 0) || *p.ManualRate <= 0 || *p.ManualRate > 100) {
		return errors.New("manual_rate must be greater than 0 and at most 100")
	}
	if p.Priority != nil && (*p.Priority < -1000000 || *p.Priority > 1000000) {
		return errors.New("priority is out of range")
	}
	if p.Weight != nil && (*p.Weight < 0 || *p.Weight > 1000000) {
		return errors.New("weight is out of range")
	}
	if p.MaxConcurrency < 0 || p.MaxConcurrency > 1000000 {
		return errors.New("max_concurrency is out of range")
	}
	return nil
}

func (e *Engine) Sync(channels []Channel) {
	e.mu.Lock()
	defer e.mu.Unlock()
	seen := make(map[int]bool, len(channels))
	for _, ch := range channels {
		if ch.ID <= 0 {
			continue
		}
		if ch.Rate != nil && (math.IsNaN(*ch.Rate) || math.IsInf(*ch.Rate, 0) || *ch.Rate <= 0 || *ch.Rate > 100) {
			ch.Rate = nil
			ch.RateSource = "unknown"
		}
		seen[ch.ID] = true
		state, ok := e.channels[ch.ID]
		if !ok {
			state = &channelState{policy: Policy{Mode: "auto", MaxConcurrency: max(0, min(ch.InitialConcurrency, 1000000))}, metrics: make(map[string]*Metrics)}
			e.channels[ch.ID] = state
			e.addEventLocked(Event{Type: "channel_added", ChannelID: ch.ID, ChannelName: ch.Name, Reason: "channel_discovered"})
		}
		if state.channel.Identity != "" && ch.Identity != "" && state.channel.Identity != ch.Identity {
			state.metrics = make(map[string]*Metrics)
			state.deliveryBufferUntil = 0
			state.policy.ManualRate = nil
			e.addEventLocked(Event{Type: "channel_updated", ChannelID: ch.ID, ChannelName: ch.Name, Reason: "channel_identity_changed"})
		}
		if state.channel.Status != ch.Status || state.channel.IsMultiKey != ch.IsMultiKey || !slices.Equal(state.channel.Models, ch.Models) || !slices.Equal(state.channel.Groups, ch.Groups) || !maps.Equal(state.channel.ProbePaths, ch.ProbePaths) || !maps.Equal(state.channel.ProbeUpstreamModels, ch.ProbeUpstreamModels) {
			state.policyRevision++
		}
		state.channel = ch
	}
	for id, state := range e.channels {
		if !seen[id] {
			e.addEventLocked(Event{Type: "channel_deleted", ChannelID: id, ChannelName: state.channel.Name, Reason: "channel_removed"})
			delete(e.channels, id)
		}
	}
	e.updated = e.now().Unix()
}

func (e *Engine) MatchesIdentity(id int, identity, name string) bool {
	e.mu.Lock()
	defer e.mu.Unlock()
	s := e.channels[id]
	return s != nil && s.channel.Identity == identity && s.channel.Name == name
}

func (e *Engine) addEventLocked(event Event) {
	// Keep rich candidate evidence for the latest 128 events. Older choices
	// retain the selected candidate and an explicit truncation marker so the
	// durable 2,000-event history stays bounded and can be loaded on restart.
	if len(e.history) >= 128 {
		index := (e.historyStart + len(e.history) - 128) % len(e.history)
		if detail := e.history[index].Decision; detail != nil && len(detail.Candidates) > 1 {
			copy := cloneSelectionDecision(detail)
			copy.Candidates = slices.DeleteFunc(copy.Candidates, func(c CandidateDecision) bool { return !c.Selected })
			copy.Truncated = true
			e.history[index].Decision = copy
		}
	}
	e.nextID++
	event.ID = e.nextID
	event.Timestamp = e.now().Unix()
	if utf8.RuneCountInString(event.Reason) > 160 {
		event.Reason = string([]rune(event.Reason)[:160])
	}
	if len(e.history) < HistoryLimit {
		e.history = append(e.history, event)
	} else {
		e.history[e.historyStart] = event
		e.historyStart = (e.historyStart + 1) % HistoryLimit
	}
}

func metricKey(model, group string) string {
	if group == "" {
		return model
	}
	return group + "\x00" + model
}

func metricGroup(state *channelState, groups []string) string {
	if len(groups) > 0 && groups[0] != "" {
		return groups[0]
	}
	if len(state.channel.Groups) == 1 {
		return state.channel.Groups[0]
	}
	return ""
}

func (e *Engine) findMetricLocked(state *channelState, model, group string) *Metrics {
	if m := state.metrics[metricKey(model, group)]; m != nil {
		return m
	}
	// Older versions keyed health by model. Only inherit it for its recorded
	// group, never for an unrelated group sharing the same upstream account.
	if m := state.metrics[model]; m != nil && m.Group == group {
		return m
	}
	return nil
}

func (e *Engine) metricLocked(state *channelState, model string, groups ...string) *Metrics {
	if len(model) > 256 {
		model = model[:256]
	}
	group := metricGroup(state, groups)
	m := e.findMetricLocked(state, model, group)
	if m == nil {
		count := 0
		for _, existing := range state.metrics {
			if existing.Group == group {
				count++
			}
		}
		if count >= 128 {
			model = "__other__"
			m = e.findMetricLocked(state, model, group)
		}
		if m == nil {
			m = &Metrics{Model: model, Group: group, RoutingModel: model, Health: "unknown", SoftState: "normal", SoftAdmissionPercent: 100}
			state.metrics[metricKey(model, group)] = m
		}
	}
	return m
}

// NewSessionAdmission reads the current model/group gate without creating a
// metric or consuming a canary admission slot.
func (e *Engine) NewSessionAdmission(id int, model, group string) (int, string, bool) {
	e.mu.Lock()
	defer e.mu.Unlock()
	s := e.channels[id]
	if s == nil {
		return 0, "unknown", false
	}
	if len(model) > 256 {
		model = model[:256]
	}
	group = metricGroup(s, []string{group})
	if e.config.Mode == "observe" {
		return 100, "healthy", true
	}
	m := e.findMetricLocked(s, model, group)
	if m == nil {
		return 100, "unknown", true
	}
	return softAdmissionPercent(m), m.Health, true
}

// SoftAdmissionPercentFor reads one model/group's current admission without
// creating a metric entry or consuming an admission slot.
func (e *Engine) SoftAdmissionPercentFor(id int, model, group string) (int, bool) {
	e.mu.Lock()
	defer e.mu.Unlock()
	s := e.channels[id]
	if s == nil {
		return 0, false
	}
	if len(model) > 256 {
		model = model[:256]
	}
	group = metricGroup(s, []string{group})
	m := e.findMetricLocked(s, model, group)
	if m == nil {
		return 100, true
	}
	return softAdmissionPercent(m), true
}

func (e *Engine) rateLocked(state *channelState) (*float64, string, int64) {
	if state.policy.ManualRate != nil {
		return state.policy.ManualRate, "manual", 0
	}
	ch := state.channel
	if ch.Rate == nil {
		return nil, ch.RateSource, ch.RateFreshUntil
	}
	if ch.RateFreshUntil < e.now().Unix() {
		return nil, "stale", ch.RateFreshUntil
	}
	return ch.Rate, ch.RateSource, ch.RateFreshUntil
}

// Lease reserves one actual attempt. Release is safe to call more than once.
type Lease struct {
	decision           *SelectionDecision
	AdmissionEpoch     uint64 `json:"-"`
	Identity           string `json:"-"`
	RecoveryProbe      bool   `json:"-"`
	RecoveryGeneration uint64 `json:"-"`
	once               sync.Once
	engine             *Engine
	state              *channelState
	metric             *Metrics
	probe              bool
}

func (l *Lease) Release() {
	if l == nil {
		return
	}
	l.once.Do(func() {
		l.engine.mu.Lock()
		defer l.engine.mu.Unlock()
		if l.state.inFlight > 0 {
			l.state.inFlight--
		}
		if l.probe {
			l.metric.probeInFlight = false
		}
	})
}

func (e *Engine) eligibleLocked(state *channelState, model string, affinity bool, groups ...string) (*Metrics, string) {
	if state.channel.Status != 1 {
		return nil, "disabled"
	}
	if state.policy.Mode == "paused" {
		return nil, "manual_paused"
	}
	m := e.metricLocked(state, model, groups...)
	if state.policy.Mode == "drain" && !affinity {
		return nil, "draining"
	}
	if state.policy.MaxConcurrency > 0 && state.inFlight >= state.policy.MaxConcurrency {
		return nil, "capacity_exhausted"
	}
	if (e.config.Mode == "manual" || state.policy.Mode == "manual") && state.policy.Weight != nil && *state.policy.Weight == 0 && !affinity {
		return nil, "zero_weight"
	}
	if !affinity && e.config.Mode != "observe" && (m.Health == "open" || m.Health == "half_open") {
		return nil, "circuit_open"
	}
	if !affinity && softAdmissionPercent(m) == 0 && e.config.Mode != "observe" {
		return nil, "soft_auto_drain"
	}
	return m, ""
}

func (e *Engine) eligibleNewSelectionLocked(state *channelState, model string, affinity bool, groups ...string) (*Metrics, string) {
	m, reason := e.eligibleLocked(state, model, affinity, groups...)
	if m == nil {
		return m, reason
	}
	if (e.config.Mode == "manual" || state.policy.Mode == "manual") && state.policy.Weight != nil && *state.policy.Weight == 0 {
		return nil, "zero_weight"
	}
	if state.policy.Mode == "drain" {
		return nil, "draining"
	}
	if e.config.Mode == "observe" {
		return m, ""
	}
	if m.Health == "open" || m.Health == "half_open" {
		return nil, "circuit_open"
	}
	if softAdmissionPercent(m) == 0 {
		return nil, "soft_auto_drain"
	}
	return m, ""
}

func (e *Engine) acquireLocked(state *channelState, m *Metrics, reason string) *Lease {
	state.inFlight++
	state.reason = reason
	rate, source, _ := e.rateLocked(state)
	e.addEventLocked(Event{Type: "selection", ChannelID: state.channel.ID, ChannelName: state.channel.Name, Model: m.Model, Group: m.Group, Reason: reason, Rate: rate, RateSource: source})
	return &Lease{Identity: state.channel.Identity, AdmissionEpoch: state.admissionEpoch, engine: e, state: state, metric: m}
}

func (e *Engine) Acquire(id int, model string, affinity bool, groups ...string) (*Lease, string) {
	e.mu.Lock()
	defer e.mu.Unlock()
	s := e.channels[id]
	if s == nil {
		return nil, "channel_unknown"
	}
	m, reason := e.eligibleLocked(s, model, affinity, groups...)
	if m == nil {
		s.reason = reason
		return nil, reason
	}
	if !affinity && !e.advanceSoftAdmissionLocked(m, false) {
		s.reason = "soft_admission_reduced"
		return nil, s.reason
	}
	reason = "pinned_channel"
	if affinity {
		reason = "affinity_retained"
		if m.Health == "open" || m.Health == "half_open" {
			reason = "affinity_retained_during_soft_exit"
		}
	}
	return e.attachLeaseDecisionLocked(e.acquireLocked(s, m, reason), []int{id}, model, nil, id, reason), reason
}

// AcquireNewSessionAffinity checks the same admission, circuit, policy and
// canary gates as economic placement before retaining an existing owner.
func (e *Engine) AcquireNewSessionAffinity(id int, model string, groups ...string) (*Lease, string) {
	e.mu.Lock()
	defer e.mu.Unlock()
	s := e.channels[id]
	if s == nil {
		return nil, "channel_unknown"
	}
	m, reason := e.eligibleNewSelectionLocked(s, model, false, groups...)
	if m == nil {
		s.reason = reason
		return nil, reason
	}
	if !e.advanceSoftAdmissionLocked(m, false) {
		s.reason = "soft_admission_reduced"
		return nil, s.reason
	}
	reason = "affinity_admitted"
	return e.attachLeaseDecisionLocked(e.acquireLocked(s, m, reason), []int{id}, model, nil, id, reason), reason
}

// Track records native-routing work in observation mode without changing its
// admission decision or promoting a half-open probe.
func (e *Engine) Track(id int, model string, groups ...string) *Lease {
	e.mu.Lock()
	defer e.mu.Unlock()
	s := e.channels[id]
	if s == nil {
		return nil
	}
	s.inFlight++
	return &Lease{Identity: s.channel.Identity, AdmissionEpoch: s.admissionEpoch, engine: e, state: s, metric: e.metricLocked(s, model, groups...)}
}

// Select receives only channels already permitted by the gateway's auth,
// model, protocol and group filters. It never broadens that candidate set.
func (e *Engine) Select(ids []int, model string, excluded map[int]bool, affinityID int, groups ...string) (int, *Lease, string) {
	id, lease, reason, _ := e.SelectWithDecision(ids, model, excluded, affinityID, groups...)
	return id, lease, reason
}

func (e *Engine) SelectWithDecision(ids []int, model string, excluded map[int]bool, affinityID int, groups ...string) (int, *Lease, string, *SelectionDecision) {
	return e.SelectForRouteWithDecision(ids, model, excluded, affinityID, false, groups...)
}

// SelectForRouteWithDecision applies the pool preference only to already
// admitted candidates. The caller draws the route once for a new conversation.
func (e *Engine) SelectForRouteWithDecision(ids []int, model string, excluded map[int]bool, affinityID int, highCache bool, groups ...string) (int, *Lease, string, *SelectionDecision) {
	return e.SelectAdmitted(ids, model, excluded, affinityID, highCache, nil, groups...)
}

// AdmittedSelector runs once under the native lock. It must not call the engine
// or perform I/O. Zero leaves the native ranking and its random draws untouched.
type AdmittedSelector func(ids []int) (id int, reason string)

func (e *Engine) ValidateDispatch(l *Lease, owner bool) bool {
	if l == nil || l.engine != e || l.state == nil {
		return false
	}
	e.mu.Lock()
	defer e.mu.Unlock()
	state := e.channels[l.state.channel.ID]
	if state != l.state || state.admissionEpoch != l.AdmissionEpoch || state.channel.Identity != l.Identity || state.channel.Status != 1 || state.policy.Mode == "paused" {
		return false
	}
	if owner {
		return true
	}
	return state.policy.Mode != "drain" && !((e.config.Mode == "manual" || state.policy.Mode == "manual") && state.policy.Weight != nil && *state.policy.Weight == 0)
}

func (e *Engine) SelectAdmitted(ids []int, model string, excluded map[int]bool, affinityID int, highCache bool, choose AdmittedSelector, groups ...string) (int, *Lease, string, *SelectionDecision) {
	e.mu.Lock()
	defer e.mu.Unlock()
	// Retain a compatible owner before consuming any new-session admission
	// slots. Price and priority changes only affect fresh conversations.
	if affinityID > 0 && slices.Contains(ids, affinityID) && !excluded[affinityID] {
		if state := e.channels[affinityID]; state != nil {
			if metric, _ := e.eligibleNewSelectionLocked(state, model, true, groups...); metric != nil {
				reason := "affinity_retained"
				lease := e.attachLeaseDecisionLocked(e.acquireLocked(state, metric, reason), ids, model, excluded, affinityID, reason)
				return affinityID, lease, reason, lease.Decision()
			}
		}
	}
	available := make([]rankedCandidate, 0, len(ids))
	softBlocked := make(map[int]string)
	limited := make([]rankedCandidate, 0, len(ids))
	lastResort := make([]rankedCandidate, 0, len(ids))
	for _, id := range ids {
		if excluded[id] {
			continue
		}
		s := e.channels[id]
		if s == nil {
			continue
		}
		m, reason := e.eligibleNewSelectionLocked(s, model, id == affinityID, groups...)
		if m == nil {
			s.reason = reason
			if reason == "circuit_open" || reason == "soft_auto_drain" || reason == "draining" {
				if metric := e.findMetricLocked(s, model, metricGroup(s, groups)); metric != nil {
					softExited := softAdmissionPercent(metric) == 0
					if reason == "circuit_open" || softExited && reason == "soft_auto_drain" || id == affinityID && reason == "draining" {
						lastResort = append(lastResort, e.rankCandidateLocked(s, metric))
					}
				}
			} else if reason == "soft_admission_reduced" {
				if metric := e.findMetricLocked(s, model, metricGroup(s, groups)); metric != nil {
					percent := softAdmissionPercent(metric)
					if percent > 0 && percent <= 10 {
						lastResort = append(lastResort, e.rankCandidateLocked(s, metric))
					}
				}
			}
			continue
		}
		if !e.advanceSoftAdmissionLocked(m, false) {
			limited = append(limited, e.rankCandidateLocked(s, m))
			s.reason = "soft_admission_reduced"
			softBlocked[id] = s.reason
			continue
		}
		candidate := e.rankCandidateLocked(s, m)
		if candidate.weight <= 0 {
			continue
		}
		available = append(available, candidate)
	}
	if choose != nil && affinityID == 0 && e.config.Mode != "observe" && len(available) > 0 {
		admitted := make([]int, 0, len(available))
		for _, cand := range available {
			admitted = append(admitted, cand.state.channel.ID)
		}
		id, reason := choose(admitted)
		if id > 0 {
			for _, cand := range available {
				if cand.state.channel.ID != id {
					continue
				}
				lease := e.attachLeaseDecisionLocked(e.acquireLocked(cand.state, cand.metric, reason), ids, model, excluded, 0, reason, softBlocked)
				return id, lease, reason, lease.Decision()
			}
		}
	}
	if highCache && affinityID == 0 && e.config.Mode != "observe" {
		if best, ok := e.highCacheCandidateLocked(available); ok {
			reason := "high_cache_" + e.config.HighCachePool.Selection
			lease := e.attachLeaseDecisionLocked(e.acquireLocked(best.state, best.metric, reason), ids, model, excluded, 0, reason, softBlocked)
			return best.state.channel.ID, lease, reason, lease.Decision()
		}
	}
	// A fractional reduction sheds load only when another route can serve.
	// Never invent an outage just because every random/admission slot declined.
	canaryLimited := slices.ContainsFunc(limited, func(candidate rankedCandidate) bool {
		percent := softAdmissionPercent(candidate.metric)
		return percent > 0 && percent <= 10
	})
	if len(available) == 0 && len(limited) > 0 && !canaryLimited {
		available = limited
		clear(softBlocked)
	}
	if len(available) == 0 && canaryLimited {
		lastResort = append(lastResort, limited...)
	}
	if len(available) == 0 {
		if len(lastResort) > 0 {
			sort.SliceStable(lastResort, func(i, j int) bool {
				leftOpen := lastResort[i].metric.Health == "open" || lastResort[i].metric.Health == "half_open"
				rightOpen := lastResort[j].metric.Health == "open" || lastResort[j].metric.Health == "half_open"
				if leftOpen != rightOpen {
					return !leftOpen
				}
				return e.candidateLessLocked(lastResort[i], lastResort[j])
			})
			candidate := lastResort[0]
			reason := "last_resort_unhealthy"
			lease := e.attachLeaseDecisionLocked(e.acquireLocked(candidate.state, candidate.metric, reason), ids, model, excluded, affinityID, reason, softBlocked)
			return candidate.state.channel.ID, lease, reason, lease.Decision()
		}
		group := ""
		if len(groups) > 0 {
			group = groups[0]
		}
		decision := e.decisionLocked(ids, model, group, excluded, 0, affinityID, "no_eligible_capacity", softBlocked)
		e.addEventLocked(Event{Type: "selection", Model: model, Group: group, Reason: "no_eligible_capacity", Decision: decision})
		decision.EventID = e.nextID
		return 0, nil, "no_eligible_capacity", cloneSelectionDecision(decision)
	}
	sort.SliceStable(available, func(i, j int) bool { return e.candidateLessLocked(available[i], available[j]) })
	best := available[0]
	n, total := 0, int64(0)
	for _, item := range available {
		if !e.sameCandidateRankLocked(item, best) {
			break
		}
		n++
		total += int64(item.weight)
	}
	draw := rand.Int64N(total)
	for _, item := range available[:n] {
		draw -= int64(item.weight)
		if draw < 0 {
			best = item
			break
		}
	}
	reason := "lowest_rate"
	if e.config.Mode == "manual" || best.state.policy.Mode == "manual" {
		reason = "manual_priority"
	} else if best.rate == nil {
		reason = "price_unknown"
	}
	lease := e.attachLeaseDecisionLocked(e.acquireLocked(best.state, best.metric, reason), ids, model, excluded, affinityID, reason, softBlocked)
	return best.state.channel.ID, lease, reason, lease.Decision()
}

func (e *Engine) Observe(sample AttemptSample) {
	e.mu.Lock()
	defer e.mu.Unlock()
	if len(sample.Model) > 256 {
		sample.Model = sample.Model[:256]
	}
	sample.InputTokens = min(1000000000, max(0, sample.InputTokens))
	sample.CacheReadTokens = min(sample.InputTokens, max(0, sample.CacheReadTokens))
	s := e.channels[sample.ChannelID]
	if s == nil {
		return
	}
	if sample.Identity != "" && sample.Identity != s.channel.Identity {
		return
	}
	// A manual restoration starts a new admission window. Late results still
	// contribute to real request evidence, but cannot undo that administrative
	// decision or erase newer failure evidence with an old success.
	currentAdmission := sample.AdmissionEpoch == nil || *sample.AdmissionEpoch == s.admissionEpoch
	m := e.metricLocked(s, sample.Model, sample.Group)
	m.ActivityGeneration++
	m.LastSeen = e.now().Unix()
	if m.Health != "open" && m.Health != "half_open" {
		if sample.Group != "" {
			m.Group = sample.Group
		} else if m.Group == "" && len(s.channel.Groups) == 1 {
			m.Group = s.channel.Groups[0]
		}
		if sample.RequestPath != "" {
			m.RequestPath = sample.RequestPath
		}
		if sample.RoutingModel != "" {
			m.RoutingModel = sample.RoutingModel
		} else if m.RoutingModel == "" {
			m.RoutingModel = sample.Model
		}
	}
	if sample.Ignored {
		m.Ignored++
		e.addEventLocked(Event{Type: "attempt", ChannelID: s.channel.ID, ChannelName: s.channel.Name, Model: sample.Model, Group: sample.Group, Reason: "ignored", LatencyMS: max(0, sample.LatencyMS), Outcome: sample.Outcome})
		return
	}
	if currentAdmission && sample.DeliveryFailure && !sample.Success && !sample.RecoveryProbe && (sample.Outcome == nil || sample.Outcome.HealthOutcome == "failure") {
		s.deliveryBufferUntil = e.now().Add(deliveryBufferRetention).Unix()
	}
	// Actual outcomes protect every model; probe opt-in controls synthetic work.
	m.Requests++
	failure := 0.0
	if sample.Success {
		m.Successes++
		if currentAdmission {
			m.ConsecutiveFailures = 0
			m.IdleProbeFailures = 0
			m.LastSuccessAt = e.now().Unix()
		}
	} else {
		m.Failures++
		if currentAdmission {
			m.ConsecutiveFailures++
		}
		m.LastFailureReason = sample.Reason
		failure = 1
	}
	if m.Requests == 1 {
		m.EWMAError = failure
	} else {
		m.EWMAError = 0.8*m.EWMAError + 0.2*failure
	}
	m.InputTokens += max(0, sample.InputTokens)
	m.CacheReadTokens += min(max(0, sample.CacheReadTokens), max(0, sample.InputTokens))
	if sample.HasTTFT && sample.TTFTMS >= 0 {
		if m.TTFTCount == 0 || m.TTFTEWMA <= 0 {
			m.TTFTEWMA = float64(sample.TTFTMS)
		} else {
			m.TTFTEWMA = .8*m.TTFTEWMA + .2*float64(sample.TTFTMS)
		}
		m.TTFTCount++
		m.TTFTSumMS += min(sample.TTFTMS, 86400000)
	}
	was := m.Health
	if currentAdmission {
		m.FailureWindow = append(m.FailureWindow, !sample.Success)
		if len(m.FailureWindow) > e.config.ErrorRateWindow {
			m.FailureWindow = slices.Clone(m.FailureWindow[len(m.FailureWindow)-e.config.ErrorRateWindow:])
		}
		recentFailures := 0
		for _, failed := range m.FailureWindow {
			if failed {
				recentFailures++
			}
		}
		rateExceeded := len(m.FailureWindow) == e.config.ErrorRateWindow &&
			recentFailures*100 >= len(m.FailureWindow)*e.config.ErrorRateThresholdPercent
		if m.Health != "open" && m.Health != "half_open" && (m.ConsecutiveFailures >= e.config.ConsecutiveFailureThreshold || rateExceeded) {
			e.resetRecoveryLocked(m, "recovery_waiting_interval")
		} else if sample.Success {
			if m.Health != "open" && m.Health != "half_open" {
				m.Health = "healthy"
			}
		}
		e.observeSoftAdmissionLocked(s, m, sample.Success)
	}
	if was != m.Health {
		e.addEventLocked(Event{Type: "health", ChannelID: s.channel.ID, ChannelName: s.channel.Name, Model: sample.Model, Group: m.Group, Reason: fmt.Sprintf("%s_to_%s", was, m.Health)})
	}
	rate, source, _ := e.rateLocked(s)
	success := sample.Success
	e.addEventLocked(Event{Type: "attempt", ChannelID: s.channel.ID, ChannelName: s.channel.Name, Model: sample.Model, Group: m.Group, Reason: sample.Reason, Success: &success, LatencyMS: max(0, sample.LatencyMS), Rate: rate, RateSource: source, Outcome: sample.Outcome})
	e.updated = e.now().Unix()
}

func metricView(m Metrics) Metrics {
	if m.SoftState == "" {
		m.SoftAdmissionPercent, m.SoftState = 100, "normal"
	}
	m.FailureWindow = slices.Clone(m.FailureWindow)
	m.SoftFailureWindow = slices.Clone(m.SoftFailureWindow)
	if m.InputTokens > 0 {
		ratio := float64(m.CacheReadTokens) / float64(m.InputTokens)
		m.CacheTokenRate = &ratio
	}
	if m.TTFTCount > 0 {
		avg := m.TTFTSumMS / m.TTFTCount
		m.AvgTTFTMS = &avg
	}
	return m
}

func (e *Engine) Snapshot() Snapshot {
	return e.snapshot(true)
}

// FormalPoolSnapshot is the workbench view. Internal snapshots retain moved
// channels so their policies, metrics and histories survive quarantine.
func (e *Engine) FormalPoolSnapshot() Snapshot {
	return e.snapshot(false)
}

func (e *Engine) snapshot(includeQuarantined bool) Snapshot {
	e.mu.Lock()
	defer e.mu.Unlock()
	config := e.config
	config.ProbeModels = slices.Clone(config.ProbeModels)
	config.HighCachePool.ChannelIDs = slices.Clone(config.HighCachePool.ChannelIDs)
	out := Snapshot{Config: config, ProbePolicy: ProbePolicy{Models: slices.Clone(config.ProbeModels), Revision: e.probeRevision, ReasoningEffort: "low"}, PeakRecoveryIntervalMinutes: e.config.PeakRecoveryIntervalMinutes, OffPeakRecoveryIntervalMinutes: 60, RecoveryTimezone: "Asia/Shanghai", Mode: e.config.Mode, Version: e.version, LastUpdated: e.updated, StorageError: e.storageError, HistoryLimit: HistoryLimit, Channels: []ChannelView{}}
	for _, s := range e.channels {
		if !includeQuarantined && s.channel.Status == common.ChannelStatusQuarantined {
			continue
		}
		v := ChannelView{Channel: s.channel, Policy: s.policy, InFlight: s.inFlight, SelectionReason: s.reason, Metrics: Metrics{Health: "unknown", SoftAdmissionPercent: 100, SoftState: "normal"}, ModelStats: []Metrics{}}
		v.DeliveryBufferUntil = s.deliveryBufferUntil
		if s.deliveryBufferUntil > e.now().Unix() {
			v.DeliveryBufferMS = deliveryBufferDuration.Milliseconds()
		}
		v.Rate, v.RateSource, v.RateFreshUntil = e.rateLocked(s)
		for _, m := range s.metrics {
			e.refreshRecoveryScheduleLocked(s, m)
			e.refreshIdleScheduleLocked(s, m)
			v.ModelStats = append(v.ModelStats, metricView(*m))
			if softAdmissionPercent(m) < v.SoftAdmissionPercent {
				v.SoftAdmissionPercent, v.SoftState, v.SoftNextRecoveryAt = m.SoftAdmissionPercent, m.SoftState, m.SoftNextRecoveryAt
			}
			v.Requests += m.Requests
			v.Successes += m.Successes
			v.Failures += m.Failures
			v.Ignored += m.Ignored
			v.InputTokens += m.InputTokens
			v.CacheReadTokens += m.CacheReadTokens
			v.TTFTCount += m.TTFTCount
			v.TTFTSumMS += m.TTFTSumMS
			v.LastSeen = max(v.LastSeen, m.LastSeen)
			v.EWMAError = max(v.EWMAError, m.EWMAError)
			v.ConsecutiveFailures = max(v.ConsecutiveFailures, m.ConsecutiveFailures)
			v.OpenUntil = max(v.OpenUntil, m.OpenUntil)
			if m.NextProbeAt > 0 && (v.NextProbeAt == 0 || m.NextProbeAt < v.NextProbeAt) {
				v.NextProbeAt = m.NextProbeAt
				v.RecoveryStage = m.RecoveryStage
				v.RecoverySuccesses = m.RecoverySuccesses
				v.RecoveryReason = m.RecoveryReason
				v.FirstProbeSuccessAt = m.FirstProbeSuccessAt
			}
			v.LastProbeAt = max(v.LastProbeAt, m.LastProbeAt)
			v.IdleProbeLastAt = max(v.IdleProbeLastAt, m.IdleProbeLastAt)
			v.IdleProbeFailures = max(v.IdleProbeFailures, m.IdleProbeFailures)
			v.IdleProbeInFlight = v.IdleProbeInFlight || m.IdleProbeInFlight
			v.LastSuccessAt = max(v.LastSuccessAt, m.LastSuccessAt)
			v.RecoveryProbeInFlight = v.RecoveryProbeInFlight || m.RecoveryProbeInFlight
			if m.Health == "open" || v.Health != "open" && m.Health == "half_open" || v.Health == "unknown" {
				v.Health = m.Health
			}
		}
		v.Metrics = metricView(v.Metrics)
		if v.Status != 1 {
			v.Health = "disabled"
		} else if s.policy.Mode == "paused" {
			v.Health = "paused"
		} else if s.policy.Mode == "drain" {
			v.Health = "draining"
		}
		sort.Slice(v.ModelStats, func(i, j int) bool {
			if v.ModelStats[i].Model != v.ModelStats[j].Model {
				return v.ModelStats[i].Model < v.ModelStats[j].Model
			}
			return v.ModelStats[i].Group < v.ModelStats[j].Group
		})
		out.Channels = append(out.Channels, v)
		out.Summary.Channels++
		if v.Status == 1 {
			out.Summary.Enabled++
		}
		out.Summary.InFlight += v.InFlight
		out.Summary.Requests += v.Requests
		out.Summary.Successes += v.Successes
		out.Summary.Failures += v.Failures
		out.Summary.InputTokens += v.InputTokens
		out.Summary.CacheReadTokens += v.CacheReadTokens
	}
	sort.Slice(out.Channels, func(i, j int) bool { return out.Channels[i].ID < out.Channels[j].ID })
	if out.Summary.InputTokens > 0 {
		out.Summary.CacheTokenRate = float64(out.Summary.CacheReadTokens) / float64(out.Summary.InputTokens)
	}
	return out
}

func (e *Engine) History(page, size, channelID int, eventType string) History {
	e.mu.Lock()
	defer e.mu.Unlock()
	page = max(1, page)
	size = min(200, max(1, size))
	out := History{Items: []Event{}, Page: page, PageSize: size}
	start := (page - 1) * size
	for i := len(e.history) - 1; i >= 0; i-- {
		event := e.history[(e.historyStart+i)%len(e.history)]
		if channelID > 0 && event.ChannelID != channelID || eventType != "" && event.Type != eventType {
			continue
		}
		if out.Total >= start && len(out.Items) < size {
			event.Decision = cloneSelectionDecision(event.Decision)
			if event.Outcome != nil {
				copy := *event.Outcome
				event.Outcome = &copy
			}
			out.Items = append(out.Items, event)
		}
		out.Total++
	}
	return out
}
