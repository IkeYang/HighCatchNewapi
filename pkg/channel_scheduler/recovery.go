package channelscheduler

import (
	"errors"
	"slices"
	"sort"
	"time"
)

var recoveryLocation = time.FixedZone("Asia/Shanghai", 8*60*60)

const RecoveryProbeTopN = 3

type RecoveryProbeTask struct {
	Manual             bool   `json:"manual,omitempty"`
	ProbeModel         string `json:"probe_model"`
	Kind               string `json:"kind"`
	ActivityGeneration uint64 `json:"activity_generation"`
	PolicyRevision     uint64 `json:"policy_revision"`
	ConfigRevision     uint64 `json:"config_revision"`
	ID                 uint64 `json:"id"`
	ChannelID          int    `json:"channel_id"`
	Model              string `json:"model"`
	RoutingModel       string `json:"routing_model"`
	Group              string `json:"group"`
	RequestPath        string `json:"request_path"`
	Identity           string `json:"-"`
	Generation         uint64 `json:"generation"`
	ExpiresAt          int64  `json:"expires_at"`
}

type RecoveryProbeResult struct {
	Success         bool
	Canceled        bool
	LatencyMS       int64
	Reason          string
	InputTokens     int64
	OutputTokens    int64
	CacheReadTokens int64
}

// Base intervals are anchored to the last failure, with the interval selected
// for the Beijing period in which a probe may run. At 09:00 a pending 60-minute
// wait is recalculated against the peak interval, not restarted at 09:00.
func (e *Engine) baseRecoveryDueLocked(anchor int64) int64 {
	if anchor <= 0 {
		anchor = e.now().Unix()
	}
	now := time.Unix(anchor, 0).In(recoveryLocation)
	for range 4 {
		minutes := e.config.PeakRecoveryIntervalMinutes
		if now.Hour() < 9 {
			minutes = 60
		}
		due := time.Unix(anchor, 0).Add(time.Duration(minutes) * time.Minute)
		if due.Unix() <= now.Unix() {
			return now.Unix()
		}
		var boundary time.Time
		if now.Hour() < 9 {
			boundary = time.Date(now.Year(), now.Month(), now.Day(), 9, 0, 0, 0, recoveryLocation)
		} else {
			boundary = time.Date(now.Year(), now.Month(), now.Day()+1, 0, 0, 0, 0, recoveryLocation)
		}
		if due.Before(boundary) {
			return due.Unix()
		}
		now = boundary
	}
	return now.Unix()
}

func (e *Engine) resetRecoveryLocked(m *Metrics, reason string) {
	m.ManualProbeRequested = false
	m.ManualRecovery = false
	m.Health = "open"
	m.RecoveryStage = 0
	m.RecoverySuccesses = 0
	m.FirstProbeSuccessAt = 0
	m.RecoveryAnchorAt = e.now().Unix()
	m.RecoveryGeneration++
	m.RecoveryProbeInFlight = false
	m.probeInFlight = false
	m.RecoveryReason = reason
	m.NextProbeAt = e.baseRecoveryDueLocked(m.RecoveryAnchorAt)
	m.OpenUntil = m.NextProbeAt
	m.CooldownSeconds = max(0, m.NextProbeAt-m.RecoveryAnchorAt)
	// A health incident drains new admissions without hard-opening the account.
	// Existing affinity leases remain eligible and can supply recovery evidence.
	m.SoftAdmissionPercent = 0
	m.SoftState = "draining"
	m.SoftAdmissionCursor = 0
	m.SoftRecoverySuccesses, m.SoftConsecutiveFailures = 0, 0
	m.SoftFailureWindow = nil
}

func (e *Engine) recoveryChannelAllowedLocked(s *channelState) bool {
	if s.channel.Status != 1 || s.policy.Mode == "paused" || s.policy.Mode == "drain" {
		return false
	}
	return !((e.config.Mode == "manual" || s.policy.Mode == "manual") && s.policy.Weight != nil && *s.policy.Weight == 0)
}

func (e *Engine) trustedRateLocked(s *channelState) *float64 {
	rate, source, _ := e.rateLocked(s)
	if source != "api" && source != "upstream_api" && source != "verified_export_and_bill_fallback" && source != "manual" {
		return nil
	}
	return rate
}

func supportsRecoveryContext(s *channelState, model, group string) bool {
	return model != "" && model != "__other__" && group != "" && slices.Contains(s.channel.Models, model) && slices.Contains(s.channel.Groups, group)
}

func (e *Engine) recoveryContextEligibilityLocked(s *channelState, model, group, requestPath string) string {
	if e.config.Mode == "observe" {
		return "recovery_observation_mode"
	}
	if !e.recoveryChannelAllowedLocked(s) {
		return "recovery_manually_paused"
	}
	if !e.probeModelSelectedLocked(s, model) {
		return "probe_model_not_selected"
	}
	if s.channel.ProbePaths != nil && s.channel.ProbePaths[model] == "" {
		return "idle_probe_unsupported"
	}
	if requestPath != "" && requestPath != "/v1/responses" && requestPath != "/v1/chat/completions" {
		return "idle_probe_unsupported"
	}
	if !supportsRecoveryContext(s, model, group) {
		return "recovery_context_missing"
	}
	return ""
}

func (e *Engine) recoveryEligibilityLocked(s *channelState, m *Metrics, manual bool) string {
	model := m.RoutingModel
	if model == "" {
		model = m.Model
	}
	if reason := e.recoveryContextEligibilityLocked(s, model, m.Group, m.RequestPath); reason != "" {
		return reason
	}
	upstream := probeUpstreamModel(s, model)
	for _, peer := range s.metrics {
		if peer == m || peer.Group != m.Group {
			continue
		}
		peerRoute := peer.RoutingModel
		if peerRoute == "" {
			peerRoute = peer.Model
		}
		if probeUpstreamModel(s, peerRoute) != upstream {
			continue
		}
		if peer.Health == "half_open" && peer.RecoveryStage > 0 {
			return "probe_alias_waiting_confirmation"
		}
		if m.RecoveryStage == 0 && peer.LastProbeAt > m.LastProbeAt && e.baseRecoveryDueLocked(peer.LastProbeAt) > e.now().Unix() {
			return "probe_alias_waiting_interval"
		}
	}
	rate := e.trustedRateLocked(s)
	if rate == nil {
		return "recovery_price_unknown"
	}
	// An explicit detection authorizes its whole bounded confirmation sequence.
	// Channel policy, model selection, protocol and alias checks still apply.
	if manual || m.ManualRecovery {
		return ""
	}
	// Rank distinct probeable accounts, including healthy accounts, by trusted
	// procurement rate and then ID. Health and confirmation progress do not
	// remove an account from this set or block another member's confirmation.
	cheaper := 0
	for _, other := range e.channels {
		otherRoute := probeRoutingModel(other, upstream)
		if other.channel.ID == s.channel.ID {
			continue
		}
		requestPath := ""
		otherMetric := e.findMetricLocked(other, otherRoute, m.Group)
		if otherMetric != nil {
			requestPath = otherMetric.RequestPath
		}
		if e.recoveryContextEligibilityLocked(other, otherRoute, m.Group, requestPath) != "" {
			continue
		}
		otherRate := e.trustedRateLocked(other)
		if otherRate != nil && (*otherRate < *rate || *otherRate == *rate && other.channel.ID < s.channel.ID) {
			cheaper++
			if cheaper >= RecoveryProbeTopN {
				return "recovery_blocked_cheaper"
			}
		}
	}
	return ""
}

func (e *Engine) refreshRecoveryScheduleLocked(s *channelState, m *Metrics) {
	if m.Health != "open" && m.Health != "half_open" {
		m.NextProbeAt = 0
		m.OpenUntil = 0
		return
	}
	routing := m.RoutingModel
	if routing == "" {
		routing = m.Model
	}
	if !e.probeModelSelectedLocked(s, routing) {
		m.NextProbeAt = 0
		m.RecoveryReason = "probe_model_not_selected"
		return
	}
	if m.BudgetRetryAt > e.now().Unix() {
		m.RecoveryReason = "deferred_budget"
		m.NextProbeAt = m.BudgetRetryAt
		return
	}
	if m.RecoveryAnchorAt == 0 {
		m.RecoveryAnchorAt = m.LastSeen
		if m.RecoveryAnchorAt == 0 {
			m.RecoveryAnchorAt = e.now().Unix()
		}
	}
	if m.RecoveryStage == 1 && m.FirstProbeSuccessAt > 0 {
		m.NextProbeAt = m.FirstProbeSuccessAt + 60
	} else if m.RecoveryStage == 2 && m.FirstProbeSuccessAt > 0 {
		m.NextProbeAt = m.FirstProbeSuccessAt + 180
	} else {
		m.NextProbeAt = e.baseRecoveryDueLocked(m.RecoveryAnchorAt)
	}
	m.OpenUntil = m.NextProbeAt
	if m.RecoveryProbeInFlight {
		m.RecoveryReason = "recovery_probe_in_flight"
		return
	}
	if reason := e.recoveryEligibilityLocked(s, m, m.ManualProbeRequested); reason != "" {
		m.RecoveryReason = reason
		return
	}
	if m.ManualProbeRequested {
		m.NextProbeAt = e.now().Unix()
		m.OpenUntil = m.NextProbeAt
		m.RecoveryReason = "manual_probe_requested"
		return
	}
	m.RecoveryReason = "recovery_waiting_interval"
	if m.NextProbeAt <= e.now().Unix() {
		m.RecoveryReason = "recovery_probe_due"
	}
}

func (e *Engine) releaseRecoveryProbeLocked() {
	if e.activeProbeState != nil && e.activeProbeState.inFlight > 0 {
		e.activeProbeState.inFlight--
	}
	if e.activeProbeMetric != nil {
		e.activeProbeMetric.RecoveryProbeInFlight = false
		e.activeProbeMetric.IdleProbeInFlight = false
		e.activeProbeMetric.probeInFlight = false
	}
	e.activeProbe = nil
	e.activeProbeState = nil
	e.activeProbeMetric = nil
}

// ClaimRecoveryProbe durably reserves one background request. A failed write
// returns no task, so the executor must never dispatch unpersisted probes.
func (e *Engine) ClaimRecoveryProbe() (*RecoveryProbeTask, string) {
	e.writeMu.Lock()
	defer e.writeMu.Unlock()
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.loadFailed {
		return nil, "recovery_storage_unavailable"
	}
	if e.activeProbe != nil {
		if e.activeProbe.ExpiresAt > e.now().Unix() {
			return nil, "recovery_probe_in_flight"
		}
		old := *e.activeProbe
		metric := e.activeProbeMetric
		state := e.activeProbeState
		e.releaseRecoveryProbeLocked()
		if current := e.channels[old.ChannelID]; old.Kind != "observation" && current == state && current.channel.Identity == old.Identity && metric.RecoveryGeneration == old.Generation {
			if old.Kind == "idle" {
				metric.IdleProbeLastAt = e.now().Unix()
				metric.IdleProbeReason = "idle_probe_abandoned"
			} else {
				e.resetRecoveryLocked(metric, "recovery_probe_abandoned")
			}
		}
		if e.writeLocked() != nil {
			return nil, "recovery_storage_unavailable"
		}
	}
	if e.config.Mode == "observe" {
		return nil, "recovery_observation_mode"
	}
	type candidate struct {
		state  *channelState
		metric *Metrics
		rate   float64
	}
	candidates := []candidate{}
	for _, s := range e.channels {
		for _, m := range s.metrics {
			if m.Health != "open" && m.Health != "half_open" {
				continue
			}
			e.refreshRecoveryScheduleLocked(s, m)
			if m.RecoveryReason != "recovery_probe_due" && m.RecoveryReason != "manual_probe_requested" {
				continue
			}
			if s.policy.MaxConcurrency > 0 && s.inFlight >= s.policy.MaxConcurrency {
				m.RecoveryReason = "recovery_capacity_exhausted"
				continue
			}
			rate := e.trustedRateLocked(s)
			if rate == nil {
				continue
			}
			candidates = append(candidates, candidate{s, m, *rate})
		}
	}
	if len(candidates) == 0 {
		return nil, "recovery_no_due_candidate"
	}
	sort.Slice(candidates, func(i, j int) bool {
		a, b := candidates[i], candidates[j]
		if a.metric.ManualProbeRequested != b.metric.ManualProbeRequested {
			return a.metric.ManualProbeRequested
		}
		if a.rate != b.rate {
			return a.rate < b.rate
		}
		if a.metric.NextProbeAt != b.metric.NextProbeAt {
			return a.metric.NextProbeAt < b.metric.NextProbeAt
		}
		if a.metric.LastProbeAt != b.metric.LastProbeAt {
			return a.metric.LastProbeAt < b.metric.LastProbeAt
		}
		if a.state.channel.ID != b.state.channel.ID {
			return a.state.channel.ID < b.state.channel.ID
		}
		if a.metric.Group != b.metric.Group {
			return a.metric.Group < b.metric.Group
		}
		return a.metric.Model < b.metric.Model
	})
	s, m := candidates[0].state, candidates[0].metric
	if e.recoveryEligibilityLocked(s, m, m.ManualProbeRequested) != "" {
		return nil, "recovery_price_changed"
	}
	before := *m
	e.nextProbeID++
	model := m.RoutingModel
	if model == "" {
		model = m.Model
	}
	task := RecoveryProbeTask{ProbeModel: probeUpstreamModel(s, model), Kind: "recovery", ID: e.nextProbeID, ChannelID: s.channel.ID, Model: m.Model, RoutingModel: model, Group: m.Group, RequestPath: m.RequestPath, Identity: s.channel.Identity, Generation: m.RecoveryGeneration, ExpiresAt: e.now().Unix() + 60, PolicyRevision: s.policyRevision, ConfigRevision: e.configRevision}
	m.Health = "half_open"
	task.Manual = m.ManualProbeRequested || m.ManualRecovery
	m.RecoveryProbeInFlight = true
	m.probeInFlight = true
	m.LastProbeAt = e.now().Unix()
	m.RecoveryReason = "recovery_probe_in_flight"
	m.ManualProbeRequested = false
	s.inFlight++
	e.activeProbe = &task
	e.activeProbeState = s
	e.activeProbeMetric = m
	if err := e.writeLocked(); err != nil {
		e.releaseRecoveryProbeLocked()
		*m = before
		return nil, "recovery_storage_unavailable"
	}
	rate, source, _ := e.rateLocked(s)
	e.addEventLocked(Event{Type: "probe", ChannelID: s.channel.ID, ChannelName: s.channel.Name, Model: task.ProbeModel, Group: m.Group, Reason: "recovery_probe_started", Rate: rate, RateSource: source})
	issued := task
	return &issued, "recovery_probe_started"
}

// RequestManualRecoveryProbe makes one known circuit eligible immediately.
// It keeps the same background Hi probe path and never dispatches a customer request.
func (e *Engine) RequestManualRecoveryProbe(id int, model, group string) error {
	e.writeMu.Lock()
	defer e.writeMu.Unlock()
	e.mu.Lock()
	defer e.mu.Unlock()
	s := e.channels[id]
	if s == nil {
		return errors.New("channel not found")
	}
	m := e.findMetricLocked(s, model, group)
	if m == nil || (m.Health != "open" && m.Health != "half_open") {
		return errors.New("circuit is not open")
	}
	if e.loadFailed {
		return errors.New("scheduler storage unavailable")
	}
	if m.RecoveryProbeInFlight || m.probeInFlight {
		return errors.New("probe already running")
	}
	if m.RecoveryStage > 0 {
		return errors.New("recovery confirmation already in progress")
	}
	if reason := e.recoveryEligibilityLocked(s, m, true); reason != "" {
		return errors.New(reason)
	}
	before, updated := *m, e.updated
	m.ManualProbeRequested = true
	m.ManualRecovery = true
	m.NextProbeAt = e.now().Unix()
	m.RecoveryReason = "manual_probe_requested"
	e.updated = e.now().Unix()
	if err := e.writeLocked(); err != nil {
		*m, e.updated = before, updated
		return err
	}
	e.addEventLocked(Event{Type: "health", ChannelID: id, ChannelName: s.channel.Name, Model: model, Group: group, Reason: "manual_probe_requested"})
	return nil
}

func (e *Engine) ValidateRecoveryProbe(task RecoveryProbeTask) bool {
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.recoveryTaskValidLocked(task)
}

func (e *Engine) recoveryTaskValidLocked(task RecoveryProbeTask) bool {
	if e.activeProbe == nil || e.activeProbe.Manual != task.Manual {
		return false
	}
	if e.activeProbe == nil || e.activeProbe.ID != task.ID || e.activeProbe.Generation != task.Generation || e.activeProbe.Identity != task.Identity || e.activeProbe.ChannelID != task.ChannelID || e.activeProbe.Model != task.Model || e.activeProbe.ProbeModel != task.ProbeModel || e.activeProbe.Group != task.Group || e.activeProbe.RequestPath != task.RequestPath || e.activeProbe.ExpiresAt != task.ExpiresAt || task.ExpiresAt <= e.now().Unix() {
		return false
	}
	s := e.channels[task.ChannelID]
	if s == nil || s != e.activeProbeState || s.channel.Identity != task.Identity || !e.probeModelSelectedLocked(s, task.RoutingModel) || probeUpstreamModel(s, task.RoutingModel) != task.ProbeModel {
		return false
	}
	if task.PolicyRevision != s.policyRevision || task.ConfigRevision != e.configRevision || task.PolicyRevision != e.activeProbe.PolicyRevision || task.ConfigRevision != e.activeProbe.ConfigRevision {
		return false
	}
	m := e.findMetricLocked(s, task.Model, task.Group)
	if m == nil || m != e.activeProbeMetric || m.RecoveryGeneration != task.Generation || e.activeProbe.Kind != task.Kind {
		return false
	}
	if task.Kind == "idle" {
		return e.idleTaskValidLocked(task, s, m)
	}
	if e.recoveryEligibilityLocked(s, m, task.Manual) != "" {
		return false
	}
	// A reserved task keeps its turn when another eligible account becomes due.
	// Live membership, identity, revisions and all safety checks were rechecked.
	return true
}

func (e *Engine) CompleteRecoveryProbe(task RecoveryProbeTask, result RecoveryProbeResult) bool {
	e.writeMu.Lock()
	defer e.writeMu.Unlock()
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.activeProbe == nil || e.activeProbe.ID != task.ID || e.activeProbe.Kind != task.Kind || e.activeProbe.Generation != task.Generation || e.activeProbe.Identity != task.Identity || e.activeProbe.ChannelID != task.ChannelID {
		return false
	}
	valid := e.recoveryTaskValidLocked(task)
	s, m := e.activeProbeState, e.activeProbeMetric
	e.releaseRecoveryProbeLocked()
	if e.channels[task.ChannelID] != s || s.channel.Identity != task.Identity || e.findMetricLocked(s, task.Model, task.Group) != m || m.RecoveryGeneration != task.Generation {
		_ = e.writeLocked()
		return false
	}
	if valid && result.Reason == "deferred_budget" {
		m.BudgetRetryAt = e.now().Unix() + 60
		if task.Kind == "idle" {
			m.IdleProbeNextAt, m.IdleProbeReason = m.BudgetRetryAt, result.Reason
		} else {
			m.Health = "open"
			m.NextProbeAt, m.OpenUntil, m.RecoveryReason = m.BudgetRetryAt, m.BudgetRetryAt, result.Reason
			m.ManualProbeRequested = task.Manual
		}
		e.addEventLocked(Event{Type: "probe", ChannelID: task.ChannelID, Model: task.Model, Group: task.Group, Reason: result.Reason})
		return e.writeLocked() == nil
	}
	if task.Kind == "idle" {
		return e.completeIdleProbeLocked(task, result, s, m, valid)
	}
	canceled := result.Canceled || !valid
	reason := "recovery_probe_failed"
	if canceled {
		reason = "recovery_probe_canceled"
		e.resetRecoveryLocked(m, reason)
	} else if !result.Success {
		e.resetRecoveryLocked(m, reason)
	} else {
		m.RecoveryStage++
		m.RecoverySuccesses = m.RecoveryStage
		if m.RecoveryStage == 1 {
			m.FirstProbeSuccessAt = e.now().Unix()
		}
		reason = "recovery_probe_success"
		if m.RecoveryStage >= 3 {
			m.ManualRecovery = false
			m.Health = "healthy"
			e.beginSoftCanaryLocked(m)
			m.IdleProbeFailures = 0
			m.LastSuccessAt = e.now().Unix()
			m.NextProbeAt = 0
			m.OpenUntil = 0
			m.CooldownSeconds = 0
			m.ConsecutiveFailures = 0
			m.EWMAError = 0
			m.FailureWindow = nil
			reason = "recovery_completed"
			m.RecoveryReason = reason
			// A completed recovery proves the same actual upstream model for aliases,
			// without incrementing customer successes or clearing unrelated models.
			for _, peer := range s.metrics {
				peerRoute := peer.RoutingModel
				if peerRoute == "" {
					peerRoute = peer.Model
				}
				if peer == m || peer.Group != m.Group || probeUpstreamModel(s, peerRoute) != task.ProbeModel || peer.Health != "open" && peer.Health != "half_open" {
					continue
				}
				peer.Health, peer.RecoveryReason = "healthy", "recovery_completed"
				peer.ManualRecovery = false
				e.beginSoftCanaryLocked(peer)
				peer.RecoveryStage, peer.RecoverySuccesses, peer.ConsecutiveFailures, peer.IdleProbeFailures = 0, 0, 0, 0
				peer.NextProbeAt, peer.OpenUntil, peer.CooldownSeconds, peer.FirstProbeSuccessAt, peer.RecoveryAnchorAt = 0, 0, 0, 0, 0
				peer.LastSuccessAt = e.now().Unix()
				peer.EWMAError = 0
				peer.FailureWindow = nil
				peer.RecoveryProbeInFlight = false
				peer.probeInFlight = false
				peer.RecoveryGeneration++
			}
		} else {
			m.Health = "half_open"
			e.refreshRecoveryScheduleLocked(s, m)
		}
	}
	e.updated = e.now().Unix()
	success := result.Success && !canceled
	event := Event{Type: "probe", ChannelID: s.channel.ID, ChannelName: s.channel.Name, Model: task.ProbeModel, Group: m.Group, Reason: reason, LatencyMS: max(0, result.LatencyMS), ProbeInputTokens: min(1000000000, max(0, result.InputTokens)), ProbeOutputTokens: min(1000000000, max(0, result.OutputTokens)), ProbeCacheReadTokens: min(max(0, result.InputTokens), max(0, result.CacheReadTokens))}
	if !canceled {
		event.Success = &success
	}
	e.addEventLocked(event)
	if e.writeLocked() != nil {
		// A successful probe whose result was not saved must not release a
		// channel to customers. Re-run a fresh sequence after a full interval.
		e.resetRecoveryLocked(m, "recovery_storage_unavailable")
		return false
	}
	return true
}
