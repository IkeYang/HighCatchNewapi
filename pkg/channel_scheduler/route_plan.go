package channelscheduler

import (
	"slices"
	"sort"

	"github.com/QuantumNous/new-api/common"
)

// RoutePlan is a read-only preview for new, unbound requests. Request-level
// authorization, protocol filters and session state remain authoritative.
type RoutePlan struct {
	IdleProbeIntervalMinutes  int              `json:"idle_probe_interval_minutes"`
	IdleProbeTopN             int              `json:"idle_probe_top_n"`
	IdleProbeFailureThreshold int              `json:"idle_probe_failure_threshold"`
	Readiness                 string           `json:"readiness"`
	HealthyCandidates         int              `json:"healthy_candidates"`
	Model                     string           `json:"model"`
	Group                     string           `json:"group"`
	RoutingModel              string           `json:"routing_model"`
	Mode                      string           `json:"mode"`
	GeneratedAt               int64            `json:"generated_at"`
	AffinityFirst             bool             `json:"affinity_first"`
	PreviewOnly               bool             `json:"preview_only"`
	Groups                    []RoutePlanGroup `json:"groups"`
	Notes                     []string         `json:"notes"`
}

type RoutePlanGroup struct {
	Kind       string               `json:"kind"`
	Rank       int                  `json:"rank"`
	Candidates []RoutePlanCandidate `json:"candidates"`
}

type RoutePlanCandidate struct {
	SoftAdmissionPercent      int      `json:"soft_admission_percent"`
	SoftState                 string   `json:"soft_state"`
	SoftNextRecoveryAt        int64    `json:"soft_next_recovery_at"`
	IdleProbeLastAt           int64    `json:"idle_probe_last_at"`
	IdleProbeNextAt           int64    `json:"idle_probe_next_at"`
	IdleProbeFailures         int      `json:"idle_probe_failures"`
	IdleProbeFailureThreshold int      `json:"idle_probe_failure_threshold"`
	IdleProbeInFlight         bool     `json:"idle_probe_in_flight"`
	IdleProbeReason           string   `json:"idle_probe_reason"`
	IdleProbeMonitored        bool     `json:"idle_probe_monitored"`
	LastSuccessAt             int64    `json:"last_success_at"`
	ChannelID                 int      `json:"channel_id"`
	Name                      string   `json:"name"`
	EffectivePriority         int64    `json:"effective_priority"`
	EffectiveWeight           int      `json:"effective_weight"`
	NativePriority            int64    `json:"native_priority"`
	NativeWeight              int      `json:"native_weight"`
	Rate                      *float64 `json:"rate"`
	RateSource                string   `json:"rate_source"`
	Health                    string   `json:"health"`
	PolicyMode                string   `json:"policy_mode"`
	InFlight                  int      `json:"in_flight"`
	MaxConcurrency            int      `json:"max_concurrency"`
	Reason                    string   `json:"reason"`
	AffinityOnly              bool     `json:"affinity_only"`
	NextProbeAt               int64    `json:"next_probe_at"`
	RecoveryStage             int      `json:"recovery_stage"`
	RecoveryReason            string   `json:"recovery_reason"`
	RecoveryProbeInFlight     bool     `json:"recovery_probe_in_flight"`
	LastProbeAt               int64    `json:"last_probe_at"`
}

func (e *Engine) RoutePlan(modelName, group, normalizedModel string, legacyDatabaseWeights bool) RoutePlan {
	e.mu.Lock()
	defer e.mu.Unlock()
	out := RoutePlan{
		IdleProbeIntervalMinutes: 30, IdleProbeTopN: IdleProbeTopN, Readiness: "unavailable",
		IdleProbeFailureThreshold: e.config.IdleProbeFailureThreshold,
		Model:                     modelName, Group: group, RoutingModel: modelName, Mode: e.config.Mode,
		GeneratedAt: e.now().Unix(), AffinityFirst: true, PreviewOnly: true,
		Groups: []RoutePlanGroup{}, Notes: []string{"static_route_preview", "healthy_affinity_precedes_ranking"},
	}
	if modelName == "" || group == "" {
		return out
	}
	// Match the gateway's exact-name-before-normalized-name discovery rule.
	exactEnabled := false
	for _, state := range e.channels {
		if state.channel.Status == 1 && slices.Contains(state.channel.Groups, group) && slices.Contains(state.channel.Models, modelName) {
			exactEnabled = true
			break
		}
	}
	if !exactEnabled && normalizedModel != "" {
		out.RoutingModel = normalizedModel
	}
	if e.config.Mode == "observe" {
		out.Notes = append(out.Notes, "native_routing_observation")
		if legacyDatabaseWeights {
			out.Notes = append(out.Notes, "native_weights_not_exact_percentages")
		}
	} else if e.config.Mode == "manual" {
		out.Notes = append(out.Notes, "manual_priority_then_weight")
	} else {
		out.Notes = append(out.Notes, "automatic_tier_then_rate_then_weight")
	}
	type entry struct {
		ranked rankedCandidate
		view   RoutePlanCandidate
	}
	eligible := []entry{}
	isolated := []RoutePlanCandidate{}
	for _, state := range e.channels {
		ch := state.channel
		if ch.Status == common.ChannelStatusQuarantined || !slices.Contains(ch.Groups, group) || !slices.Contains(ch.Models, out.RoutingModel) {
			continue
		}
		metric := e.findMetricLocked(state, out.RoutingModel, group)
		metricCopy := Metrics{Model: modelName, Health: "unknown", SoftAdmissionPercent: 100, SoftState: "normal"}
		if metric != nil {
			e.refreshRecoveryScheduleLocked(state, metric)
			e.refreshIdleScheduleLocked(state, metric)
			metricCopy = metricView(*metric)
		}
		ranked := e.rankCandidateLocked(state, metric)
		rate, source, _ := e.rateLocked(state)
		view := RoutePlanCandidate{
			SoftAdmissionPercent: metricCopy.SoftAdmissionPercent, SoftState: metricCopy.SoftState, SoftNextRecoveryAt: metricCopy.SoftNextRecoveryAt,
			IdleProbeFailureThreshold: e.config.IdleProbeFailureThreshold,
			IdleProbeLastAt:           metricCopy.IdleProbeLastAt, IdleProbeNextAt: metricCopy.IdleProbeNextAt, IdleProbeFailures: metricCopy.IdleProbeFailures, IdleProbeInFlight: metricCopy.IdleProbeInFlight, IdleProbeReason: metricCopy.IdleProbeReason, LastSuccessAt: metricCopy.LastSuccessAt,
			ChannelID: ch.ID, Name: ch.Name, EffectivePriority: ranked.priority, EffectiveWeight: ranked.weight,
			NativePriority: ch.Priority, NativeWeight: ch.Weight, Rate: rate, RateSource: source,
			Health: metricCopy.Health, PolicyMode: state.policy.Mode, InFlight: state.inFlight,
			MaxConcurrency: state.policy.MaxConcurrency, NextProbeAt: metricCopy.NextProbeAt,
			RecoveryStage: metricCopy.RecoveryStage, RecoveryReason: metricCopy.RecoveryReason,
			RecoveryProbeInFlight: metricCopy.RecoveryProbeInFlight, LastProbeAt: metricCopy.LastProbeAt,
		}
		if e.config.Mode == "observe" {
			ranked.priority = ch.Priority
			ranked.weight = max(1, ch.Weight)
			if legacyDatabaseWeights {
				ranked.weight = max(0, ch.Weight) + 10
			}
			ranked.rate = nil
			view.EffectivePriority, view.EffectiveWeight = ranked.priority, ranked.weight
			view.MaxConcurrency = 0
			if ch.Status != 1 {
				view.Reason = "disabled"
			}
		} else {
			switch {
			case ch.Status != 1:
				view.Reason = "disabled"
			case state.policy.Mode == "paused":
				view.Reason = "manual_paused"
			case metricCopy.Health == "open" || metricCopy.Health == "half_open":
				view.Reason = "circuit_open"
			case state.policy.Mode == "drain":
				view.Reason, view.AffinityOnly = "draining", true
			case state.policy.MaxConcurrency > 0 && state.inFlight >= state.policy.MaxConcurrency:
				view.Reason = "capacity_exhausted"
			case metricCopy.SoftAdmissionPercent == 0:
				view.Reason = "soft_auto_drain"
			case ranked.weight <= 0:
				view.Reason, view.AffinityOnly = "zero_weight", true
			}
		}
		if view.Reason != "" {
			switch view.Reason {
			case "disabled":
				view.Health = "disabled"
			case "manual_paused":
				view.Health = "paused"
			case "draining":
				view.Health = "draining"
			}
			isolated = append(isolated, view)
			continue
		}
		view.Reason = "lowest_rate"
		if e.config.Mode != "auto" || state.policy.Mode == "manual" {
			view.Reason = "manual_priority"
		} else if ranked.rate == nil {
			view.Reason = "price_unknown"
		}
		if e.config.Mode != "observe" && metricCopy.SoftAdmissionPercent < 100 {
			view.Reason = "soft_admission_reduced"
		}
		eligible = append(eligible, entry{ranked, view})
	}
	sort.SliceStable(eligible, func(i, j int) bool {
		if e.config.Mode == "observe" {
			if eligible[i].ranked.priority != eligible[j].ranked.priority {
				return eligible[i].ranked.priority > eligible[j].ranked.priority
			}
			return eligible[i].view.ChannelID < eligible[j].view.ChannelID
		}
		return e.candidateLessLocked(eligible[i].ranked, eligible[j].ranked)
	})
	for i, item := range eligible {
		upstream := probeUpstreamModel(item.ranked.state, out.RoutingModel)
		item.view.IdleProbeMonitored = e.config.Mode != "observe" && probeRoutingModel(item.ranked.state, upstream) == out.RoutingModel && slices.ContainsFunc(e.idleCandidatesLocked(upstream, group), func(candidate rankedCandidate) bool { return candidate.state == item.ranked.state })
		if item.view.Health == "healthy" && item.view.LastSuccessAt > 0 && item.view.LastSuccessAt+IdleProbeIntervalSeconds >= e.now().Unix() {
			out.HealthyCandidates++
		}
		if item.view.IdleProbeMonitored && item.view.IdleProbeReason == "" {
			item.view.IdleProbeReason = "idle_probe_due"
		}
		if item.ranked.state.channel.ProbePaths != nil && item.ranked.state.channel.ProbePaths[out.RoutingModel] == "" {
			item.view.IdleProbeMonitored, item.view.IdleProbeReason, item.view.IdleProbeNextAt = false, "idle_probe_unsupported", 0
		}
		if !e.probeModelSelectedLocked(item.ranked.state, out.RoutingModel) {
			item.view.IdleProbeMonitored, item.view.IdleProbeNextAt, item.view.IdleProbeReason = false, 0, "probe_model_not_selected"
		} else if probeRoutingModel(item.ranked.state, upstream) != out.RoutingModel {
			item.view.IdleProbeMonitored, item.view.IdleProbeNextAt, item.view.IdleProbeReason = false, 0, "probe_alias_covered"
		}
		same := i > 0 && e.sameCandidateRankLocked(eligible[i-1].ranked, item.ranked)
		if e.config.Mode == "observe" {
			same = i > 0 && eligible[i-1].ranked.priority == item.ranked.priority
		}
		if !same {
			kind := "backup"
			if len(out.Groups) == 0 {
				kind = "preferred"
			}
			out.Groups = append(out.Groups, RoutePlanGroup{Kind: kind, Rank: len(out.Groups) + 1, Candidates: []RoutePlanCandidate{}})
		}
		last := len(out.Groups) - 1
		out.Groups[last].Candidates = append(out.Groups[last].Candidates, item.view)
	}
	if len(isolated) > 0 {
		sort.Slice(isolated, func(i, j int) bool { return isolated[i].ChannelID < isolated[j].ChannelID })
		out.Groups = append(out.Groups, RoutePlanGroup{Kind: "isolated", Candidates: isolated})
	}
	if len(eligible) > 0 {
		out.Readiness = "unverified"
		if out.HealthyCandidates == 1 {
			out.Readiness = "degraded"
		}
		if out.HealthyCandidates >= IdleProbeTopN {
			out.Readiness = "ready"
		}
	}
	if e.config.Mode == "observe" {
		out.Readiness = "observation"
	}
	return out
}
