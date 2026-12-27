package service

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"time"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/model"
	scheduler "github.com/QuantumNous/new-api/pkg/channel_scheduler"
	"github.com/QuantumNous/new-api/pkg/channel_scheduler/pools"
	"github.com/google/uuid"
	"gorm.io/gorm"
)

type poolPlanSet struct {
	Plans   map[poolKey]*pools.Snapshot
	Updated time.Time
}
type preparedPlan struct {
	plan   *pools.Snapshot
	input  pools.Input
	starts float64
	policy pools.Policy
}

func (d *poolData) delivery(l *pools.Lane, pool string, s pools.Settings, metric *scheduler.Metrics) {
	for _, period := range []time.Duration{time.Hour, 24 * time.Hour} {
		start := d.now.Add(-period).UnixMilli()
		var count, completed, first, firstOK, input, cached, trusted int64
		for _, e := range d.traffic {
			if e.PoolID != pool || e.ChannelID != l.ID || e.Actual != l.Actual || e.Revision != l.Revision || e.Stamp < start || !judged(e.Outcome) {
				continue
			}
			if e.Phase == "outcome" && e.Attempt == 1 && e.Attribution != "undetermined" && e.Attribution != "client_or_network" {
				first++
				if e.Outcome == "completed" {
					firstOK++
				}
			}
			if e.Phase != "final" {
				continue
			}
			count++
			if e.Outcome == "completed" {
				completed++
				if e.Input > 0 {
					input += e.Input
					cached += e.Cached
					trusted++
				}
			}
		}
		l.TechnicalN = int(count)
		l.Final = pct(completed, count)
		l.First = pct(firstOK, first)
		l.Cache = pct(cached, input)
		if trusted > 0 {
			l.Tokens = float64(input) / float64(trusted)
		}
		if l.TechnicalN >= s.MinDelivery || period == 24*time.Hour {
			break
		}
	}
	l.LowSample = l.TechnicalN < s.MinDelivery
	// A native model/group observation is an internal estimate only. A
	// top-level channel aggregate cannot supply a missing model measurement.
	if l.Cache == nil && metric != nil && metric.InputTokens > 0 && metric.LastSeen >= d.now.Add(-24*time.Hour).Unix() {
		l.Cache = pct(metric.CacheReadTokens, metric.InputTokens)
		if metric.Successes > 0 {
			l.Tokens = float64(metric.InputTokens) / float64(metric.Successes)
		}
	}
}

func exactPoolMetric(native scheduler.Snapshot, id int, actual, name, group string) (*scheduler.Metrics, string) {
	for _, ch := range native.Channels {
		if ch.ID != id {
			continue
		}
		mode := ch.Policy.Mode
		if (native.Mode == "manual" || mode == "manual") && ch.Policy.Weight != nil && *ch.Policy.Weight == 0 {
			mode = "zero_weight"
		}
		for _, m := range ch.ModelStats {
			if m.Group == group && m.Model != "__other__" && (m.Model == actual || m.Model == name) {
				return &m, mode
			}
		}
		return nil, mode
	}
	return nil, ""
}

func (d *poolData) evidence(v *poolView, cfg pools.Config, policy pools.Policy, m pools.Member, native scheduler.Snapshot, rates bool) pools.Lane {
	c := v.Catalog[m.ID]
	l := pools.Lane{Member: m, Actual: c.Actual(policy.Model), CostStatus: "unknown", Quality: "unknown", New: true}
	l.Revision = c.Revision
	group := ""
	if cfg.Binding != nil {
		group = cfg.Binding.Group
	}
	metric, mode := exactPoolMetric(native, m.ID, l.Actual, policy.Model, group)
	d.delivery(&l, cfg.ID, v.Settings, metric)
	var rounds []pools.Event
	for _, e := range d.facts[pools.QualityEvents] {
		if e.Channel != l.ID || e.Revision != l.Revision || e.Actual != l.Actual || e.Pool != "" && e.Pool != cfg.ID {
			continue
		}
		rounds = append(rounds, e)
	}
	q := pools.EvaluateQuality(rounds, v.Settings, d.now)
	l.Q, l.Quality, l.QualityN, l.LastQuality, l.HoldUntil, l.QualityUntil = q.Percent, q.State, q.Count, q.Last, q.Hold, q.Until
	l.New, l.Bad, l.Round, l.TestSet, l.PassSets = q.New, q.Bad, q.Round, q.Set, q.PassSets
	for _, e := range d.facts[pools.Costs] {
		if e.Channel != l.ID || e.Revision != l.Revision || e.Actual != l.Actual || e.Unit != policy.Unit || e.Currency != policy.Currency || e.Until == nil {
			continue
		}
		l.CostUntil = e.Until.Unix()
		if !e.Until.After(d.now) {
			l.CostStatus = "expired"
			continue
		}
		l.Cost, l.CostStatus = e.Cost, e.Evidence
		if e.Evidence == "verified_bound" {
			l.Cost, l.Bound = e.Upper, e.Upper
		}
	}
	d.ops.apply(&l, policy, rates, native, d.now, v.Settings)
	l.ValidUntil = min(l.CostUntil, l.QualityUntil)
	if l.CacheUntil > 0 {
		l.ValidUntil = min(l.ValidUntil, l.CacheUntil)
	}
	switch {
	case c.ID == 0 || m.Revision != c.Revision:
		l.Reason = "credential_changed"
	case (d.ops != nil && !d.ops.available[m.ID][policy.Model]) || !c.Enabled || !c.Supported || !slices.Contains(c.Groups, group) || !slices.Contains(c.Models, policy.Model):
		l.Reason = "not_authorized"
	case cfg.Drained(policy.Model, m.ID):
		l.Reason = "pool_drain"
	case mode == "paused" || mode == "drain" || mode == "zero_weight":
		l.Reason = mode
	case metric != nil && (metric.Health == "open" || metric.Health == "half_open" || metric.SoftState != "" && metric.SoftAdmissionPercent == 0):
		l.Reason = "technical_hold"
	case m.Role == "reserve":
		l.Reason = "reserve_only"
	case l.Bad && cfg.ID != pools.Flagship:
		l.Reason = "quality_hold"
	case l.Q == nil:
		l.Reason = "missing_quality"
	case l.Cost == nil:
		l.Reason = "missing_cost"
	case l.Cache == nil:
		l.Reason = "missing_cache"
	default:
		l.Reason = "eligible"
	}
	return l
}

func (d *poolData) prepare(v *poolView, cfg pools.Config, policy pools.Policy, native scheduler.Snapshot) (preparedPlan, error) {
	if policy.Inherit {
		policy.Rules = cfg.Defaults
	}
	if err := policy.Validate(cfg.ID); err != nil {
		return preparedPlan{}, err
	}
	policy.Members = slices.Clone(policy.Members)
	slices.SortFunc(policy.Members, func(a, b pools.Member) int { return cmp.Compare(a.ID, b.ID) })
	s := &pools.Snapshot{ID: uuid.NewString(), Pool: cfg.ID, Model: policy.Model, Version: cfg.RoutingVersion, SettingsVersion: v.Settings.Version, Tariff: policy.Tariff, Unit: policy.Unit, Currency: policy.Currency, Scale: policy.Scale, Rules: policy.Rules, Weights: pools.WeightVersion, AsOf: d.now.Unix(), ValidUntil: d.now.Add(time.Duration(v.Settings.TTL) * time.Minute).Unix(), Status: "unavailable", Scope: "hc_only", Warnings: []string{}}
	if cfg.Binding != nil {
		s.Generation = cfg.Binding.Generation
	}
	for _, e := range d.facts[pools.Revenue] {
		if e.Pool != cfg.ID || e.Model != policy.Model || e.Unit != policy.Unit || e.Tariff != policy.Tariff || e.Currency != policy.Currency || e.Until == nil || !e.Until.After(d.now) {
			continue
		}
		s.Revenue = e.Price
		s.RevenueUntil = e.Until.Unix()
		s.ValidUntil = min(s.ValidUntil, s.RevenueUntil)
	}
	d.ops.price(s, cfg, d.now.Unix())
	in := pools.Input{Group: cfg.ID, Rules: &policy.Rules}
	if policy.Strategy == "auto" {
		in.Profile = cfg.SelectedProfile(policy.Model)
	}
	if s.Revenue != nil {
		in.Price = common.GetPointer(float64(*s.Revenue) / float64(s.Scale))
	} else {
		s.Warnings = append(s.Warnings, "unknown_revenue")
	}
	var mapping []string
	best := 3
	for _, m := range policy.Members {
		l := d.evidence(v, cfg, policy, m, native, s.PricingBasis == rateUnit)
		s.Lanes = append(s.Lanes, l)
		mapping = append(mapping, fmt.Sprintf("%d:%s:%s", m.ID, l.Revision, l.Actual))
		switch l.Reason {
		case "pool_drain", "not_authorized", "technical_hold", "paused", "drain", "zero_weight", "credential_changed":
			continue
		}
		if l.LowSample || l.Final == nil {
			best = min(best, 1)
		} else if *l.Final >= policy.Thresholds.Final {
			best = 0
		} else {
			best = min(best, 2)
		}
	}
	s.Mapping = poolHash(mapping)
	for i := range s.Lanes {
		l := &s.Lanes[i]
		a := pools.Account{ID: strconv.Itoa(l.ID), Source: l.Source, State: "down", Final: l.Final, New: l.New, Bad: l.Bad, Tokens: l.Tokens, S: policy.Thresholds.First}
		if l.Q != nil {
			a.Q = *l.Q
		}
		if l.Final == nil || l.LowSample {
			a.Final = nil
		}
		if l.First != nil && !l.LowSample {
			a.S = *l.First
		}
		if l.Cache != nil {
			a.Cache = *l.Cache
		}
		if l.Cost != nil {
			a.Cost = float64(*l.Cost) / float64(s.Scale)
		}
		if l.Reason == "eligible" {
			switch {
			case s.Revenue == nil:
				l.Reason = "unknown_revenue"
			case *l.Cost > *s.Revenue:
				l.Reason = "loss"
			case best >= 2 || best == 0 && (l.LowSample || l.Final == nil) || l.Final != nil && !l.LowSample && *l.Final < policy.Thresholds.Final:
				l.Reason = "lower_delivery_tier"
			default:
				a.State = "normal"
				if l.Quality == "once" {
					a.State = "once"
				}
				a.NoReserve = !pools.Covers(*l.Cost, *s.Revenue, policy.ReserveBP)
				s.ValidUntil = min(s.ValidUntil, l.ValidUntil)
			}
		}
		if policy.Strategy == "fixed" {
			in.Fixed = append(in.Fixed, float64(l.BP)/10000)
		}
		in.Accounts = append(in.Accounts, a)
	}
	starts := 0.
	for _, e := range d.traffic {
		if e.Phase == "final" && e.PoolID == cfg.ID && e.Model == policy.Model && e.Fresh && e.Stamp >= d.now.Add(-time.Hour).UnixMilli() {
			starts++
		}
	}
	if starts == 0 && d.ops != nil && d.ops.group.AsOf+900 > d.now.Unix() {
		for _, l := range s.Lanes {
			if x, ok := d.ops.group.ByChannel[inputIdentity{l.ID, l.Revision, l.Actual}][policy.Model]; ok {
				starts += float64(x.Delivered)
			}
		}
	}
	if starts == 0 {
		starts = 1
		s.Warnings = append(s.Warnings, "equal_volume_assumption")
	}
	return preparedPlan{s, in, starts, policy}, nil
}

func (d *poolData) rapidCarry(cfg pools.Config) (float64, float64, *float64, string, error) {
	hour, err := d.stats(cfg, "", d.now.Add(-time.Hour), d.now, nil)
	if err != nil {
		return 0, 0, nil, "", err
	}
	// Forecast only the part still in the next rolling window. Use measured
	// unassignable deliveries including retries and the residual outer volume.
	var fixed, hits int64
	for _, e := range d.traffic {
		if e.PoolID == cfg.ID && e.Stamp >= d.now.Add(-55*time.Minute).UnixMilli() && e.Phase == "final" && !e.Fresh && e.Outcome == "completed" {
			fixed += e.Input
			hits += e.Cached
		}
	}
	if hour.Scope == "whole_group" {
		fixed += max(0, hour.Input-hour.HC.Input)
		hits += max(0, hour.Cached-hour.HC.Cached)
	}
	return float64(fixed), float64(min(fixed, hits)), hour.Cache, hour.Scope, nil
}

func finishPlan(pp preparedPlan, result pools.Result, err error) {
	s := pp.plan
	if pp.policy.Strategy == "native" {
		s.Status = "native"
		err = nil
	} else if err != nil {
		s.Status = "rescue"
		if errors.Is(err, pools.ErrNoPlan) {
			s.Warnings = append(s.Warnings, "no_feasible_mix")
		} else {
			s.Warnings = append(s.Warnings, "solver_failed")
			s.Status = "failed"
		}
	} else {
		s.Status = "ready"
		s.Plan = &result
		if result.Status == "review" {
			s.Status = "target_shortfall"
		}
		for i, x := range result.Shares {
			s.Lanes[i].Share = x
			if x <= 1e-9 && s.Lanes[i].Reason == "eligible" {
				s.Lanes[i].Reason = "zero_target"
				if len(result.Notes[i]) > 0 {
					s.Lanes[i].Reason = result.Notes[i][0]
				}
			}
		}
	}
	s.Digest = poolHash("plan-v7", s.Pool, s.Model, s.Mapping, s.Tariff, s.Unit, s.PricingBasis, s.RevenueSource, s.Version, s.SettingsVersion, pp.policy, s.Lanes, s.Revenue, s.RevenueUntil, s.Status, s.Plan, s.Scope, s.Warnings)
}

// buildPoolPlans also backs draft preview. A model override replaces just its
// own input, and Rapid solves the entire pool against one token deficit.
func (d *poolData) buildPoolPlans(ctx context.Context, v *poolView, cfg pools.Config, override *pools.Policy, native scheduler.Snapshot) (map[poolKey]*pools.Snapshot, error) {
	policies := map[string]pools.Policy{}
	for name := range cfg.Models {
		if p := cfg.Policy(name); p != nil {
			policies[name] = *p
		}
	}
	if override != nil {
		policies[override.Model] = *override
	}
	var names []string
	for name := range policies {
		names = append(names, name)
	}
	slices.Sort(names)
	set := map[poolKey]*pools.Snapshot{}
	var rapid []preparedPlan
	var demands []pools.RapidDemand
	for _, name := range names {
		pp, err := d.prepare(v, cfg, policies[name], native)
		if err != nil {
			return nil, err
		}
		set[poolKey{cfg.ID, name}] = pp.plan
		if cfg.ID == pools.Rapid && pp.policy.Strategy != "native" && slices.ContainsFunc(pp.input.Accounts, func(a pools.Account) bool { return a.State != "down" }) {
			rapid = append(rapid, pp)
			demands = append(demands, pools.RapidDemand{Input: pp.input, Currency: pp.policy.Currency, PriceScale: float64(pp.plan.Scale), Starts: pp.starts})
			continue
		}
		if pp.policy.Strategy == "native" {
			finishPlan(pp, pools.Result{}, nil)
			continue
		}
		result, err := pools.Solve(ctx, pp.input)
		finishPlan(pp, result, err)
	}
	if len(rapid) > 0 {
		tokens, hits, cache, scope, err := d.rapidCarry(cfg)
		if err != nil {
			return nil, err
		}
		for i, pp := range rapid {
			pp.plan.Scope = scope
			demands[i].Input.Recovering = scope == "whole_group" && cache != nil && *cache < pp.policy.Thresholds.Cache
		}
		results, err := pools.SolveRapidJoint(ctx, demands, tokens, hits)
		for i, pp := range rapid {
			if err != nil {
				finishPlan(pp, pools.Result{}, err)
				continue
			}
			finishPlan(pp, results[i], nil)
		}
	}
	return set, nil
}

func poolNativeState() scheduler.Snapshot {
	if channelSchedulerEngine == nil {
		return scheduler.Snapshot{Mode: "observe"}
	}
	return channelSchedulerEngine.Snapshot()
}
func (r *poolRuntime) preview(ctx context.Context, v *poolView, cfg pools.Config, p pools.Policy) (*pools.Snapshot, error) {
	now := r.now()
	d, err := r.dataset(r.db, cfg.ID, "", now.Add(-24*time.Hour), now, true)
	if err != nil {
		return nil, err
	}
	plans, err := d.buildPoolPlans(ctx, v, cfg, &p, poolNativeState())
	if err != nil {
		return nil, err
	}
	plan := plans[poolKey{cfg.ID, p.Model}]
	if r.usesShort(cfg, p.Model) && p.Strategy == "auto" {
		f, _ := loadQualityHistory(now)
		if err := protectPlan(ctx, plan, cfg, f, now); err != nil {
			return nil, err
		}
	}
	return plan, nil
}

func (r *poolRuntime) refreshPlans(ctx context.Context, force bool) error {
	v, now := r.view.Load(), r.now()
	if !r.leader() || !r.ledger.ready() {
		return model.ErrPoolStandby
	}
	previous := r.plans.Load()
	next := &poolPlanSet{Plans: map[poolKey]*pools.Snapshot{}, Updated: now}
	native := poolNativeState()
	evidence, _ := loadQualityHistory(now)
	r.qualityEvidence.Store(evidence)
	for _, id := range pools.IDs {
		cfg := v.Configs[id]
		if len(cfg.Models) == 0 {
			continue
		}
		d, err := r.dataset(r.db, id, "", now.Add(-24*time.Hour), now, true)
		if err != nil {
			return err
		}
		plans, err := d.buildPoolPlans(ctx, v, cfg, nil, native)
		if err != nil {
			return err
		}
		for key, plan := range plans {
			if r.usesShort(cfg, key.model) {
				if err := protectPlan(ctx, plan, cfg, evidence, now); err != nil {
					return err
				}
			}
			if previous != nil {
				prior := previous.Plans[key]
				if prior != nil && prior.Version == plan.Version && prior.SettingsVersion == plan.SettingsVersion && prior.ValidUntil > now.Unix() && prior.Mapping == plan.Mapping {
					unchanged := prior.Digest == plan.Digest
					legacyReuse := !prior.ShortApplied && !plan.ShortApplied && !r.operational && !force && prior.Status == plan.Status && prior.Status != "target_shortfall"
					keepOnFailure := plan.Status == "failed" && !prior.ShortApplied && (!r.operational || unchanged)
					if keepOnFailure || now.Unix()-prior.AsOf < int64(v.Settings.Period)*60 && (unchanged || legacyReuse) {
						next.Plans[key] = prior
						continue
					}
				}
			}
			if err := r.transaction(func(tx *gorm.DB) error {
				if r.view.Load().Configs[id].RoutingVersion != cfg.RoutingVersion || r.view.Load().Settings.Version != v.Settings.Version {
					return errors.New("stale_plan")
				}
				return storePoolRecord(tx, model.PoolRecord{KeyHash: poolHash("plan", plan.ID), Kind: "plan", PoolID: id, Model: key.model, PlanID: plan.ID, Stamp: now.Unix(), Reason: plan.Status, Version: cfg.RoutingVersion}, plan)
			}); err != nil {
				return err
			}
			next.Plans[key] = plan
		}
	}
	if r.leader() && ctx.Err() == nil {
		r.plans.Store(next)
	}
	return ctx.Err()
}
func (r *poolRuntime) planningLoop(ctx context.Context, minutes <-chan time.Time) {
	var last time.Time
	for {
		force := false
		select {
		case <-ctx.Done():
			return
		case <-minutes:
			if r.leader() {
				_ = r.transaction(func(tx *gorm.DB) error { return r.expireReservations(tx, r.now()) })
			}
		case <-r.wake:
			force = true
			if delay := last.Add(2 * time.Second).Sub(r.now()); delay > 0 {
				select {
				case <-ctx.Done():
					return
				case <-time.After(delay):
				}
			}
		}
		if !r.leader() {
			continue
		}
		if err := r.refreshPlans(ctx, force); err != nil && ctx.Err() == nil {
			common.SysError("Scheduler plan refresh deferred")
		}
		last = r.now()
	}
}
