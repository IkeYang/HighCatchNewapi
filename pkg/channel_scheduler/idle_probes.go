package channelscheduler

import (
	"errors"
	"slices"
	"sort"
)

// Manual quarantine review clears only the reviewed model's old circuit. A
// single review task does not certify every admission group as freshly healthy.
func (e *Engine) ResetReviewedModel(id int, model string, groups []string) error {
	e.writeMu.Lock()
	defer e.writeMu.Unlock()
	e.mu.Lock()
	defer e.mu.Unlock()
	s := e.channels[id]
	if s == nil {
		return errors.New("channel not found")
	}
	if model == "" || len(model) > 256 || len(groups) == 0 {
		return errors.New("review model and groups are required")
	}
	before := make(map[string]*Metrics, len(groups))
	for _, group := range groups {
		if group == "" || len(group) > 256 {
			return errors.New("invalid review group")
		}
	}
	routes := []string{}
	for _, name := range s.channel.Models {
		if probeUpstreamModel(s, name) == model && !slices.Contains(routes, name) {
			routes = append(routes, name)
		}
	}
	// Quarantine admission can precede a capability refresh; preserve the
	// existing literal-model behavior when no mapped declaration is available.
	if len(routes) == 0 {
		routes = []string{model}
	}
	for _, route := range routes {
		for _, group := range groups {
			key := metricKey(route, group)
			if _, seen := before[key]; seen {
				continue
			}
			if current := s.metrics[key]; current != nil {
				copy := *current
				before[key] = &copy
			} else {
				before[key] = nil
			}
			m := e.metricLocked(s, route, group)
			m.Health, m.RecoveryReason, m.IdleProbeReason = "unknown", "quarantine_review_approved", "idle_probe_due"
			m.RecoveryStage, m.RecoverySuccesses, m.ConsecutiveFailures, m.IdleProbeFailures = 0, 0, 0, 0
			m.ManualRecovery = false
			m.EWMAError = 0
			m.SoftAdmissionPercent, m.SoftState, m.SoftAdmissionCursor = 100, "normal", 0
			m.SoftNextRecoveryAt, m.SoftRecoveryAnchorAt, m.SoftLastFailureAt = 0, 0, 0
			m.FailureWindow = nil
			m.NextProbeAt, m.OpenUntil, m.CooldownSeconds, m.FirstProbeSuccessAt, m.RecoveryAnchorAt = 0, 0, 0, 0, 0
			m.IdleProbeLastAt, m.IdleProbeNextAt, m.LastSuccessAt = 0, 0, 0
			m.RecoveryProbeInFlight, m.IdleProbeInFlight, m.probeInFlight = false, false, false
			m.RecoveryGeneration++
			m.ActivityGeneration++
		}
	}
	if err := e.writeLocked(); err != nil {
		for key, old := range before {
			if old == nil {
				delete(s.metrics, key)
			} else if current := s.metrics[key]; current != nil {
				*current = *old
			} else {
				s.metrics[key] = old
			}
		}
		return err
	}
	for _, group := range groups {
		e.addEventLocked(Event{Type: "health", ChannelID: id, ChannelName: s.channel.Name, Model: model, Group: group, Reason: "quarantine_review_approved"})
	}
	return nil
}

const IdleProbeIntervalSeconds int64 = 30 * 60
const IdleProbeTopN = 2

// Idle probes share the single durable background lease with recovery probes.
// Recoveries have priority; no synthetic request enters customer accounting.
func (e *Engine) ClaimBackgroundProbe() (*RecoveryProbeTask, string) {
	if task, reason := e.ClaimRecoveryProbe(); task != nil || reason != "recovery_no_due_candidate" {
		return task, reason
	}
	e.writeMu.Lock()
	defer e.writeMu.Unlock()
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.loadFailed || e.config.Mode == "observe" || e.activeProbe != nil {
		return nil, "idle_probe_unavailable"
	}
	type contextKey struct{ model, group string }
	contexts := make(map[contextKey]bool)
	for _, state := range e.channels {
		if !e.recoveryChannelAllowedLocked(state) {
			continue
		}
		for _, model := range e.config.ProbeModels {
			if probeRoutingModel(state, model) == "" {
				continue
			}
			for _, group := range state.channel.Groups {
				if group != "" && len(group) <= 256 {
					contexts[contextKey{model, group}] = true
				}
			}
		}
	}
	type candidate struct {
		ranked       rankedCandidate
		model, group string
		due          int64
	}
	var due []candidate
	for key := range contexts {
		for _, ranked := range e.idleCandidatesLocked(key.model, key.group) {
			routingModel := probeRoutingModel(ranked.state, key.model)
			if ranked.state.channel.ProbePaths != nil && ranked.state.channel.ProbePaths[routingModel] == "" {
				continue
			}
			if ranked.state.inFlight > 0 {
				continue
			}
			metric := e.findMetricLocked(ranked.state, routingModel, key.group)
			if metric == nil {
				metric = e.metricLocked(ranked.state, routingModel, key.group)
			}
			if metric.Model != routingModel {
				continue
			}
			if metric.RequestPath == "" && ranked.state.channel.ProbePaths != nil {
				metric.RequestPath = ranked.state.channel.ProbePaths[routingModel]
			}
			e.refreshIdleScheduleLocked(ranked.state, metric)
			if metric.IdleProbeNextAt <= e.now().Unix() {
				ranked.metric = metric
				due = append(due, candidate{ranked, key.model, key.group, metric.IdleProbeNextAt})
			}
		}
	}
	if len(due) == 0 {
		return nil, "idle_probe_no_due_candidate"
	}
	sort.Slice(due, func(i, j int) bool {
		a, b := due[i], due[j]
		if a.due != b.due {
			return a.due < b.due
		}
		if a.group != b.group {
			return a.group < b.group
		}
		if a.model != b.model {
			return a.model < b.model
		}
		return e.candidateLessLocked(a.ranked, b.ranked)
	})
	chosen := due[0]
	s, m := chosen.ranked.state, chosen.ranked.metric
	before := *m
	e.nextProbeID++
	task := RecoveryProbeTask{ProbeModel: chosen.model, Kind: "idle", ID: e.nextProbeID, ChannelID: s.channel.ID, Model: m.Model, RoutingModel: m.Model, Group: m.Group, RequestPath: m.RequestPath, Identity: s.channel.Identity, Generation: m.RecoveryGeneration, ActivityGeneration: m.ActivityGeneration, ExpiresAt: e.now().Unix() + 60, PolicyRevision: s.policyRevision, ConfigRevision: e.configRevision}
	m.BudgetRetryAt = 0
	m.IdleProbeLastAt, m.IdleProbeInFlight, m.IdleProbeReason = e.now().Unix(), true, "idle_probe_in_flight"
	m.IdleProbeNextAt = m.IdleProbeLastAt + IdleProbeIntervalSeconds
	s.inFlight++
	e.activeProbe, e.activeProbeState, e.activeProbeMetric = &task, s, m
	if e.writeLocked() != nil {
		e.releaseRecoveryProbeLocked()
		*m = before
		return nil, "idle_probe_storage_unavailable"
	}
	e.addEventLocked(Event{Type: "probe", ChannelID: s.channel.ID, ChannelName: s.channel.Name, Model: task.ProbeModel, Group: m.Group, Reason: "idle_probe_started"})
	issued := task
	return &issued, "idle_probe_started"
}

// Select two concrete channels in the same order as the new-session preview.
// Equal-ranked channels use channel ID to make the monitoring pair stable.
func (e *Engine) idleCandidatesLocked(model, group string) []rankedCandidate {
	var candidates []rankedCandidate
	for _, state := range e.channels {
		routingModel := probeRoutingModel(state, model)
		if !slices.Contains(e.config.ProbeModels, model) || routingModel == "" || !e.recoveryChannelAllowedLocked(state) || !supportsRecoveryContext(state, routingModel, group) {
			continue
		}
		if state.channel.ProbePaths != nil && state.channel.ProbePaths[routingModel] == "" {
			continue
		}
		m := e.findMetricLocked(state, routingModel, group)
		if m != nil && (m.Health == "open" || m.Health == "half_open") {
			continue
		}
		inFlight := state.inFlight
		if e.activeProbe != nil && e.activeProbe.Kind == "idle" && e.activeProbeState == state {
			inFlight--
		}
		if state.policy.MaxConcurrency > 0 && inFlight >= state.policy.MaxConcurrency {
			continue
		}
		ranked := e.rankCandidateLocked(state, m)
		if ranked.weight > 0 {
			candidates = append(candidates, ranked)
		}
	}
	sort.Slice(candidates, func(i, j int) bool { return e.candidateLessLocked(candidates[i], candidates[j]) })
	return candidates[:min(len(candidates), IdleProbeTopN)]
}

func (e *Engine) refreshIdleScheduleLocked(state *channelState, m *Metrics) {
	if !e.probeModelSelectedLocked(state, m.Model) {
		m.IdleProbeNextAt, m.IdleProbeReason = 0, "probe_model_not_selected"
		return
	}
	if probeRoutingModel(state, probeUpstreamModel(state, m.Model)) != m.Model {
		m.IdleProbeNextAt, m.IdleProbeReason = 0, "probe_alias_covered"
		return
	}
	if m.Health == "open" || m.Health == "half_open" {
		m.IdleProbeNextAt, m.IdleProbeReason = 0, "idle_probe_circuit_open"
		return
	}
	if m.BudgetRetryAt > 0 {
		m.IdleProbeNextAt = m.BudgetRetryAt
		if m.IdleProbeNextAt > e.now().Unix() {
			m.IdleProbeReason = "deferred_budget"
			return
		}
		m.IdleProbeReason = "idle_probe_due"
		return
	}
	anchor := max(m.LastSeen, m.IdleProbeLastAt, m.LastSuccessAt)
	if anchor == 0 {
		m.IdleProbeNextAt = 0
	} else {
		m.IdleProbeNextAt = anchor + IdleProbeIntervalSeconds
	}
	if m.IdleProbeInFlight {
		m.IdleProbeReason = "idle_probe_in_flight"
		return
	}
	if m.IdleProbeNextAt <= e.now().Unix() {
		m.IdleProbeReason = "idle_probe_due"
	} else {
		m.IdleProbeReason = "idle_probe_waiting_interval"
	}
}

func (e *Engine) idleTaskValidLocked(task RecoveryProbeTask, state *channelState, metric *Metrics) bool {
	if state.channel.ProbePaths != nil && state.channel.ProbePaths[task.RoutingModel] == "" {
		return false
	}
	if task.Kind != "idle" || e.config.Mode == "observe" || !e.recoveryChannelAllowedLocked(state) || !supportsRecoveryContext(state, task.RoutingModel, task.Group) || metric.Health == "open" || metric.Health == "half_open" || metric.ActivityGeneration != task.ActivityGeneration {
		return false
	}
	return slices.ContainsFunc(e.idleCandidatesLocked(task.ProbeModel, task.Group), func(candidate rankedCandidate) bool { return candidate.state == state })
}

func (e *Engine) completeIdleProbeLocked(task RecoveryProbeTask, result RecoveryProbeResult, s *channelState, m *Metrics, valid bool) bool {
	canceled := result.Canceled || !valid
	reason := "idle_probe_failed"
	if canceled {
		reason = "idle_probe_canceled"
	} else if result.Success {
		m.Health, m.IdleProbeFailures, m.ConsecutiveFailures = "healthy", 0, 0
		m.LastSuccessAt = e.now().Unix()
		if softAdmissionPercent(m) == 0 {
			e.beginSoftCanaryLocked(m)
		}
		reason = "idle_probe_success"
	} else {
		m.IdleProbeFailures++
		if m.IdleProbeFailures >= e.config.IdleProbeFailureThreshold {
			e.resetRecoveryLocked(m, "recovery_waiting_interval")
			reason = "idle_probe_circuit_opened"
		}
	}
	m.IdleProbeReason = reason
	m.IdleProbeNextAt = max(m.LastSeen, m.IdleProbeLastAt, m.LastSuccessAt) + IdleProbeIntervalSeconds
	if m.Health == "open" || m.Health == "half_open" {
		m.IdleProbeNextAt = 0
	}
	e.updated = e.now().Unix()
	event := Event{Type: "probe", ChannelID: s.channel.ID, ChannelName: s.channel.Name, Model: task.ProbeModel, Group: m.Group, Reason: reason, LatencyMS: max(0, result.LatencyMS), ProbeInputTokens: min(1000000000, max(0, result.InputTokens)), ProbeOutputTokens: min(1000000000, max(0, result.OutputTokens)), ProbeCacheReadTokens: min(max(0, result.InputTokens), max(0, result.CacheReadTokens))}
	if !canceled {
		success := result.Success
		event.Success = &success
	}
	e.addEventLocked(event)
	if e.writeLocked() != nil {
		e.resetRecoveryLocked(m, "recovery_storage_unavailable")
		return false
	}
	return true
}
