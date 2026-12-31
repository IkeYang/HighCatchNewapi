package service

import (
	"context"
	"errors"
	"reflect"
	"slices"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/pkg/channel_scheduler/pools"
)

// Embedding preserves the original plan record. The extra inputs are not
// exposed by the normal snapshot API or used for dispatch.
type planRecord struct {
	pools.Snapshot
	Context *pools.PlanningContext `json:"planning_context,omitempty"`
}

func persistedPlan(p *pools.Snapshot) any {
	if p.Inputs == nil {
		return p
	}
	record := planRecord{Snapshot: *p, Context: p.Inputs}
	// Respect the existing cross-database TEXT limit. A very large legacy
	// policy can still be published, with an explicit gap on rule replay.
	if raw, err := common.Marshal(record); err != nil || len(raw) > 65000 {
		return p
	}
	return record
}

func freezeRapidInputs(group []preparedPlan, index int, tokens, hits float64, cache *float64, whole bool) *pools.JointContext {
	origin := &pools.JointContext{Index: index, Starts: group[index].starts, Tokens: tokens, Hits: hits, Rolling: cache, Whole: whole}
	for j, peer := range group {
		if index == j {
			continue
		}
		s := peer.plan
		x := pools.PeerContext{Rules: s.Rules, Inherited: peer.policy.Inherit, Strategy: peer.policy.Strategy,
			Profile: s.Profile, Starts: peer.starts, Revenue: s.Revenue, Scale: s.Scale, Currency: s.Currency}
		for i, l := range s.Lanes {
			x.Lanes = append(x.Lanes, pools.PeerLane{ID: l.ID, Source: l.Source, BP: l.BP, Admission: s.Inputs.Admission[i],
				Cost: l.Cost, Cache: l.Cache, Q: l.Q, Final: l.Final, First: l.First, Low: l.LowSample, Tokens: l.Tokens,
				New: l.New, Bad: l.Bad, Quality: l.Quality})
		}
		origin.Peers = append(origin.Peers, x)
	}
	return origin
}

var errReplayInputs = errors.New("missing_rule_inputs")

func rapidTrial(ctx context.Context, p *pools.Snapshot, own pools.Input, rules pools.Rules, group bool) (pools.Result, error) {
	joint := p.Inputs.Joint
	if joint == nil || joint.Index < 0 || joint.Index > len(joint.Peers) || len(joint.Peers) > 64 {
		return pools.Result{}, errReplayInputs
	}
	demands := make([]pools.RapidDemand, 0, len(joint.Peers)+1)
	add := func(s *pools.Snapshot, in pools.Input, starts float64) {
		in.Recovering = joint.Whole && joint.Rolling != nil && *joint.Rolling < s.Rules.Thresholds.Cache
		demands = append(demands, pools.RapidDemand{Input: in, Starts: starts, Currency: s.Currency, PriceScale: float64(s.Scale)})
	}
	pos := 0
	for i := 0; i <= len(joint.Peers); i++ {
		if i == joint.Index {
			pos = len(demands)
			add(p, own, joint.Starts)
			continue
		}
		n := i
		if n > joint.Index {
			n--
		}
		saved := joint.Peers[n]
		s := pools.Snapshot{Projection: p.Projection, Rules: saved.Rules, Revenue: saved.Revenue, Scale: saved.Scale, Currency: saved.Currency, Profile: saved.Profile, Pool: pools.Rapid}
		if group && saved.Inherited {
			s.Rules = rules
		}
		if s.Scale <= 0 || s.Rules.Validate(pools.Rapid) != nil {
			return pools.Result{}, errReplayInputs
		}
		for _, l := range saved.Lanes {
			if l.Admission == "" || (l.Admission == "eligible" && (l.Cost == nil || l.Q == nil)) {
				return pools.Result{}, errReplayInputs
			}
			s.Lanes = append(s.Lanes, pools.Lane{
				Member: pools.Member{ID: l.ID, Source: l.Source, BP: l.BP}, Reason: l.Admission, Cost: l.Cost, Q: l.Q, Cache: l.Cache,
				Final: l.Final, First: l.First, LowSample: l.Low, Tokens: l.Tokens, New: l.New, Bad: l.Bad, Quality: l.Quality})
		}
		in := buildLongInput(&s, pools.Policy{Strategy: saved.Strategy, Rules: s.Rules})
		if slices.ContainsFunc(in.Accounts, func(a pools.Account) bool { return a.State != "down" }) {
			add(&s, in, saved.Starts)
		}
	}
	result, err := pools.SolveRapidJoint(ctx, demands, joint.Tokens, joint.Hits)
	if err != nil {
		return pools.Result{}, err
	}
	return result[pos], nil
}

// Start with the measurements and technical holds known at publication.
// Re-solve the long-term basis, then let the common per-event projection
// apply H once. No query, new plan publication or current-catalog lookup.
func replayRules(ctx context.Context, prior *pools.Snapshot, rules pools.Rules, group bool) (*pools.Snapshot, error) {
	if prior == nil || prior.Inputs == nil || prior.Scale <= 0 || len(prior.Lanes) == 0 ||
		len(prior.Inputs.Admission) != len(prior.Lanes) || prior.Weights != pools.WeightVersion {
		return nil, errReplayInputs
	}
	p := *prior
	p.Lanes = slices.Clone(prior.Lanes)
	p.Plan = nil
	p.ShortApplied = false
	if !group || prior.Inputs.Inherited {
		p.Rules = rules
	}
	for i := range p.Lanes {
		l := &p.Lanes[i]
		l.Reason, l.Share, l.Short = p.Inputs.Admission[i], 0, nil
		if l.Reason == "" || l.Reason == "eligible" && (l.Cost == nil || l.Q == nil || !l.HasCacheBound()) {
			return nil, errReplayInputs
		}
	}
	policy := pools.Policy{Strategy: "auto", Rules: p.Rules}
	in := buildLongInput(&p, policy)
	var result pools.Result
	var err error
	if p.Pool == pools.Rapid {
		result, err = rapidTrial(ctx, &p, in, rules, group)
	} else {
		result, err = pools.Solve(ctx, in)
	}
	if err != nil {
		return nil, err
	}
	finishPlan(preparedPlan{plan: &p, policy: policy}, result, nil)
	return &p, nil
}

func sameRuleInput(a, b *pools.Snapshot) bool {
	if a == b {
		return true
	}
	if a == nil || b == nil || a.Projection != b.Projection || a.Inputs != b.Inputs || a.Scale != b.Scale || a.Profile != b.Profile || a.Currency != b.Currency || a.Weights != b.Weights ||
		len(a.Lanes) != len(b.Lanes) || len(a.Lanes) == 0 || &a.Lanes[0] != &b.Lanes[0] {
		return false
	}
	return reflect.DeepEqual(a.Rules, b.Rules) && reflect.DeepEqual(a.Revenue, b.Revenue)
}
