package channelscheduler

import (
	"errors"
	"slices"
	"sort"
	"time"

	quarantine "github.com/QuantumNous/new-api/pkg/upstream_quarantine"
)

const HealthObservationTopN = 5

// ObservationTarget describes a single actual model, deduplicated across aliases
// and groups. It never contains credentials.
type ObservationTarget struct {
	ChannelID    int    `json:"channel_id"`
	Model        string `json:"model"`
	RoutingModel string `json:"routing_model"`
	Group        string `json:"group"`
	RequestPath  string `json:"request_path"`
	Identity     string `json:"-"`
}

type ObservationCandidate struct {
	ChannelID int                 `json:"channel_id"`
	Name      string              `json:"name"`
	Rank      int                 `json:"rank"`
	Models    []string            `json:"models"`
	Groups    []string            `json:"groups"`
	Rate      *float64            `json:"rate,omitempty"`
	Targets   []ObservationTarget `json:"-"`
}

func (e *Engine) HealthObservationCandidates() ([]ObservationCandidate, string) {
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.healthObservationCandidatesLocked()
}

// Reuse the request scheduler's comparator, cap unique accounts globally, and
// never let aliases or multiple groups consume additional paid probe slots.
func (e *Engine) healthObservationCandidatesLocked() ([]ObservationCandidate, string) {
	if e.loadFailed {
		return nil, "scheduler_storage_unavailable"
	}
	if e.config.Mode == "observe" {
		return nil, "recovery_observation_mode"
	}
	if len(e.config.ProbeModels) == 0 {
		return nil, "probe_model_not_selected"
	}
	type candidate struct {
		view   ObservationCandidate
		ranked rankedCandidate
	}
	var rows []candidate
	for _, s := range e.channels {
		if s.channel.IsMultiKey || !e.recoveryChannelAllowedLocked(s) {
			continue
		}
		inFlight := s.inFlight
		if e.activeProbe != nil && e.activeProbe.Kind == "observation" && e.activeProbeState == s {
			inFlight--
		}
		if s.policy.MaxConcurrency > 0 && inFlight >= s.policy.MaxConcurrency {
			continue
		}
		view := ObservationCandidate{ChannelID: s.channel.ID, Name: s.channel.Name, Models: []string{}, Groups: []string{}}
		groups := slices.Clone(s.channel.Groups)
		slices.Sort(groups)
		for _, name := range e.config.ProbeModels {
			route := probeRoutingModel(s, name)
			path := s.channel.ProbePaths[route]
			if route == "" || path != "/v1/responses" && path != "/v1/chat/completions" {
				continue
			}
			for _, group := range groups {
				if !supportsRecoveryContext(s, route, group) {
					continue
				}
				m := e.findMetricLocked(s, route, group)
				if m != nil && (m.Health == "open" || m.Health == "half_open") {
					continue
				}
				if !slices.Contains(view.Groups, group) {
					view.Groups = append(view.Groups, group)
				}
				if slices.Contains(view.Models, name) {
					continue
				}
				view.Models = append(view.Models, name)
				view.Targets = append(view.Targets, ObservationTarget{ChannelID: s.channel.ID, Model: name, RoutingModel: route, Group: group, RequestPath: path, Identity: s.channel.Identity})
			}
		}
		if len(view.Targets) == 0 {
			continue
		}
		ranked := e.rankCandidateLocked(s, nil)
		if ranked.weight <= 0 {
			continue
		}
		view.Rate, _, _ = e.rateLocked(s)
		rows = append(rows, candidate{view, ranked})
	}
	sort.Slice(rows, func(i, j int) bool { return e.candidateLessLocked(rows[i].ranked, rows[j].ranked) })
	out := make([]ObservationCandidate, 0, min(HealthObservationTopN, len(rows)))
	for i, row := range rows[:min(HealthObservationTopN, len(rows))] {
		row.view.Rank = i + 1
		out = append(out, row.view)
	}
	return out, ""
}

func (e *Engine) ClaimHealthObservation(target ObservationTarget) (*RecoveryProbeTask, error) {
	e.writeMu.Lock()
	defer e.writeMu.Unlock()
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.activeProbe != nil {
		return nil, errors.New("probe_already_running")
	}
	if !e.observationTargetCurrentLocked(target) {
		return nil, errors.New("observation_target_changed")
	}
	s := e.channels[target.ChannelID]
	e.nextProbeID++
	task := RecoveryProbeTask{Kind: "observation", ID: e.nextProbeID, ChannelID: target.ChannelID, Model: target.RoutingModel, RoutingModel: target.RoutingModel, ProbeModel: target.Model, Group: target.Group, RequestPath: target.RequestPath, Identity: target.Identity, ExpiresAt: e.now().Unix() + int64(quarantine.HTMLProbeLease/time.Second), PolicyRevision: s.policyRevision, ConfigRevision: e.configRevision}
	s.inFlight++
	e.activeProbe, e.activeProbeState = &task, s
	// Persist the scheduler lease number before the separate durable observation
	// lease can dispatch. No request health metric is changed by this operation.
	if err := e.writeLocked(); err != nil {
		e.releaseRecoveryProbeLocked()
		return nil, err
	}
	return &task, nil
}

func (e *Engine) observationTargetCurrentLocked(target ObservationTarget) bool {
	rows, reason := e.healthObservationCandidatesLocked()
	if reason != "" {
		return false
	}
	for _, row := range rows {
		for _, current := range row.Targets {
			if current == target {
				return true
			}
		}
	}
	return false
}

func (e *Engine) ValidateHealthObservation(task RecoveryProbeTask) bool {
	e.mu.Lock()
	defer e.mu.Unlock()
	s := e.channels[task.ChannelID]
	if e.activeProbe == nil || *e.activeProbe != task || task.Kind != "observation" || task.ExpiresAt <= e.now().Unix() || s == nil || s != e.activeProbeState || s.policyRevision != task.PolicyRevision || e.configRevision != task.ConfigRevision {
		return false
	}
	return e.observationTargetCurrentLocked(ObservationTarget{ChannelID: task.ChannelID, Model: task.ProbeModel, RoutingModel: task.RoutingModel, Group: task.Group, RequestPath: task.RequestPath, Identity: task.Identity})
}

func (e *Engine) ReleaseHealthObservation(task RecoveryProbeTask) {
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.activeProbe != nil && *e.activeProbe == task && task.Kind == "observation" {
		e.releaseRecoveryProbeLocked()
	}
}
