package channelscheduler

import "slices"

const DecisionCandidateLimit = 64

type CandidateDecision struct {
	SoftAdmissionPercent int      `json:"soft_admission_percent"`
	SoftState            string   `json:"soft_state"`
	SoftNextRecoveryAt   int64    `json:"soft_next_recovery_at"`
	ChannelID            int      `json:"channel_id"`
	Name                 string   `json:"name"`
	Model                string   `json:"model"`
	Group                string   `json:"group"`
	Eligible             bool     `json:"eligible"`
	Selected             bool     `json:"selected"`
	Reason               string   `json:"reason"`
	Rate                 *float64 `json:"rate"`
	RateSource           string   `json:"rate_source"`
	Priority             int64    `json:"priority"`
	Weight               int      `json:"weight"`
	InFlight             int      `json:"in_flight"`
	MaxConcurrency       int      `json:"max_concurrency"`
	Health               string   `json:"health"`
	// Deprecated: retained for historical/API compatibility; new decisions use zero.
	FluencyTier int     `json:"fluency_tier"`
	TTFTEWMA    float64 `json:"ttft_ewma_ms"`
}

type SelectionDecision struct {
	EventID           uint64              `json:"-"`
	RequestID         string              `json:"request_id,omitempty"`
	Attempt           int                 `json:"attempt"`
	SelectionSource   string              `json:"selection_source"`
	Replayable        bool                `json:"replayable"`
	ReplayReason      string              `json:"replay_reason"`
	InputReplayable   bool                `json:"input_replayable"`
	InputReplayReason string              `json:"input_replay_reason,omitempty"`
	OwnershipReason   string              `json:"ownership_reason,omitempty"`
	SessionMode       string              `json:"session_mode,omitempty"`
	SessionModeSource string              `json:"session_mode_source,omitempty"`
	BindingState      string              `json:"binding_state"`
	Candidates        []CandidateDecision `json:"candidates"`
	Truncated         bool                `json:"truncated"`
}

type UserOutcome struct {
	RequestID                string `json:"request_id,omitempty"`
	Attempt                  int    `json:"attempt"`
	HealthOutcome            string `json:"health_outcome"`
	UserOutcome              string `json:"user_outcome"`
	Attribution              string `json:"attribution"`
	Reason                   string `json:"reason"`
	ResponseStatus           string `json:"response_status,omitempty"`
	EndReason                string `json:"end_reason,omitempty"`
	FailureObservedAtMS      int64  `json:"failure_observed_at_ms,omitempty"`
	TerminalObservedAtMS     int64  `json:"terminal_observed_at_ms,omitempty"`
	TransportEndedAtMS       int64  `json:"transport_ended_at_ms,omitempty"`
	CancellationObservedAtMS int64  `json:"cancellation_observed_at_ms,omitempty"`
}

func cloneSelectionDecision(value *SelectionDecision) *SelectionDecision {
	if value == nil {
		return nil
	}
	copy := *value
	copy.Candidates = slices.Clone(value.Candidates)
	for i := range copy.Candidates {
		if copy.Candidates[i].Rate != nil {
			rate := *copy.Candidates[i].Rate
			copy.Candidates[i].Rate = &rate
		}
	}
	if len(copy.Candidates) > DecisionCandidateLimit {
		copy.Candidates = copy.Candidates[:DecisionCandidateLimit]
		copy.Truncated = true
	}
	return &copy
}

func (l *Lease) Decision() *SelectionDecision {
	if l == nil {
		return nil
	}
	return cloneSelectionDecision(l.decision)
}

func (e *Engine) ChannelIDs() []int {
	e.mu.Lock()
	defer e.mu.Unlock()
	ids := make([]int, 0, len(e.channels))
	for id := range e.channels {
		ids = append(ids, id)
	}
	slices.Sort(ids)
	return ids
}

// RecordDecision attaches request-specific filters and session facts to the
// atomic selection snapshot. It never re-evaluates mutable state after dispatch.
func (e *Engine) RecordDecision(channelID int, model, group, reason string, decision *SelectionDecision) {
	e.mu.Lock()
	defer e.mu.Unlock()
	copy := cloneSelectionDecision(decision)
	if copy == nil {
		copy = &SelectionDecision{Candidates: []CandidateDecision{}}
	}
	if copy.EventID > 0 {
		for i := len(e.history) - 1; i >= 0; i-- {
			index := (e.historyStart + i) % len(e.history)
			if e.history[index].ID == copy.EventID {
				e.history[index].Decision = copy
				e.history[index].Reason = reason
				return
			}
		}
	}
	name := ""
	if s := e.channels[channelID]; s != nil {
		name = s.channel.Name
	}
	e.addEventLocked(Event{Type: "selection", ChannelID: channelID, ChannelName: name, Model: model, Group: group, Reason: reason, Decision: copy})
}

func (e *Engine) RecordSessionEvent(channelID int, model, group, reason, requestID string) {
	e.mu.Lock()
	defer e.mu.Unlock()
	name := ""
	if state := e.channels[channelID]; state != nil {
		name = state.channel.Name
	}
	e.addEventLocked(Event{Type: "session", ChannelID: channelID, ChannelName: name, Model: model, Group: group, Reason: reason, Decision: &SelectionDecision{RequestID: requestID, SelectionSource: "session", BindingState: reason, Candidates: []CandidateDecision{}}})
}

func (e *Engine) decisionLocked(ids []int, model, group string, excluded map[int]bool, selected, affinityID int, reason string, softBlocked ...map[int]string) *SelectionDecision {
	decision := &SelectionDecision{SelectionSource: "economic", BindingState: "miss", Candidates: []CandidateDecision{}}
	if reason == "high_cache_effective_cost" || reason == "high_cache_random" {
		decision.SelectionSource = "high_cache_pool"
	}
	if reason == "affinity_retained" || reason == "affinity_admitted" {
		decision.SelectionSource = "affinity"
		decision.BindingState = "hit"
	}
	ordered := []int{}
	if selected > 0 {
		ordered = append(ordered, selected)
	}
	for _, id := range ids {
		if !slices.Contains(ordered, id) {
			ordered = append(ordered, id)
		}
	}
	for _, id := range ordered {
		if len(decision.Candidates) >= DecisionCandidateLimit {
			decision.Truncated = true
			break
		}
		s := e.channels[id]
		view := CandidateDecision{ChannelID: id, Model: model, Group: group, Reason: "channel_unknown", Health: "unknown", SoftAdmissionPercent: 100, SoftState: "normal"}
		if s == nil {
			decision.Candidates = append(decision.Candidates, view)
			continue
		}
		m := e.findMetricLocked(s, model, group)
		if m != nil {
			view.Health, view.TTFTEWMA = m.Health, m.TTFTEWMA
			view.SoftAdmissionPercent, view.SoftState, view.SoftNextRecoveryAt = softAdmissionPercent(m), softAdmissionState(softAdmissionPercent(m)), m.SoftNextRecoveryAt
		}
		ranked := e.rankCandidateLocked(s, m)
		view.Name = s.channel.Name
		view.Rate, view.RateSource, _ = e.rateLocked(s)
		view.Priority, view.Weight, view.InFlight, view.MaxConcurrency = ranked.priority, ranked.weight, s.inFlight, s.policy.MaxConcurrency
		if id == selected {
			view.Eligible, view.Selected, view.Reason = true, true, reason
			view.InFlight = max(0, view.InFlight-1)
		} else if len(softBlocked) > 0 && softBlocked[0][id] != "" {
			view.Reason = softBlocked[0][id]
		} else if excluded[id] {
			view.Reason = "already_attempted"
		} else {
			metric, blocked := e.eligibleNewSelectionLocked(s, model, id == affinityID, group)
			view.Reason = blocked
			view.Eligible = metric != nil
			if view.Eligible {
				view.Reason = "eligible_backup"
				if chosen := e.channels[selected]; chosen != nil {
					best := e.rankCandidateLocked(chosen, e.findMetricLocked(chosen, model, group))
					switch {
					case decision.SelectionSource == "high_cache_pool":
						if !slices.Contains(e.config.HighCachePool.ChannelIDs, id) {
							view.Reason = "outside_high_cache_pool"
						} else if reason == "high_cache_effective_cost" && highCacheCost(ranked) > highCacheCost(best) {
							view.Reason = "higher_cache_adjusted_cost"
						} else {
							view.Reason = "high_cache_random_choice"
						}
					case reason == "affinity_retained":
						view.Reason = "healthy_binding_preferred"
					case ranked.priority < best.priority:
						view.Reason = "lower_manual_priority"
					case e.sameCandidateRankLocked(ranked, best):
						view.Reason = "same_rank_weighted_choice"
					case ranked.rate == nil && best.rate != nil:
						view.Reason = "unverified_rate"
					case ranked.rate != nil && best.rate != nil && *ranked.rate > *best.rate:
						view.Reason = "higher_rate"
					}
				}
			}
		}
		decision.Candidates = append(decision.Candidates, view)
	}
	return cloneSelectionDecision(decision)
}

func (e *Engine) attachLeaseDecisionLocked(lease *Lease, ids []int, model string, excluded map[int]bool, affinityID int, reason string, softBlocked ...map[int]string) *Lease {
	decision := e.decisionLocked(ids, model, lease.metric.Group, excluded, lease.state.channel.ID, affinityID, reason, softBlocked...)
	decision.EventID = e.nextID
	lease.decision = decision
	if len(e.history) > 0 {
		e.history[(e.historyStart+len(e.history)-1)%len(e.history)].Decision = cloneSelectionDecision(decision)
	}
	return lease
}
