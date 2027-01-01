package service

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"maps"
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

// The policy preview and the active plans must observe the same committed
// evidence. Publication swaps the entire immutable set after the DB commit.
type poolPlanSet struct {
	subCacheAt int64
	replaced   chan struct{}
	evidence   *qualityFile
	Plans      map[poolKey]*pools.Snapshot
	Updated    time.Time
}

func (set *poolPlanSet) quality() *qualityFile {
	if set == nil {
		return nil
	}
	return set.evidence
}

type preparedPlan struct {
	plan   *pools.Snapshot
	input  pools.Input
	starts float64
	policy pools.Policy
}

func (d *poolData) delivery(l *pools.Lane, s pools.Settings, metric *scheduler.Metrics) {
	for _, c := range d.planned.lanes[inputIdentity{l.ID, l.Revision, l.Actual}] {
		l.TechnicalN = int(c.count)
		l.Final = pct(c.completed, c.count)
		l.First = pct(c.firstOK, c.first)
		l.Cache = pct(c.cached, c.input)
		if c.trusted > 0 {
			l.Tokens = float64(c.input) / float64(c.trusted)
		}
		if l.TechnicalN >= s.MinDelivery {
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
	d.delivery(&l, v.Settings, metric)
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
	d.applyGatewayEvidence(&l, cfg, policy.Model, rates, v.Settings)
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
	case !l.HasCacheBound():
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
	s := &pools.Snapshot{AsOfMS: d.now.UnixMilli(), Profile: cfg.SelectedProfile(policy.Model), ID: uuid.NewString(), Pool: cfg.ID, Model: policy.Model, Version: cfg.RoutingVersion, SettingsVersion: v.Settings.Version, Tariff: policy.Tariff, Unit: policy.Unit, Currency: policy.Currency, Scale: policy.Scale, Rules: policy.Rules, Weights: pools.WeightVersion, AsOf: d.now.Unix(), ValidUntil: d.now.Add(time.Duration(v.Settings.TTL) * time.Minute).Unix(), Status: "unavailable", Scope: "hc_only", Warnings: []string{}}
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
	var mapping []string
	for _, m := range policy.Members {
		l := d.evidence(v, cfg, policy, m, native, s.PricingBasis == rateUnit)
		if l.CostStatus == "supplier_api" && d.quality != nil && len(d.quality.directRates) > 0 && !slices.Contains(s.Warnings, "direct_key_billing") {
			s.Warnings = append(s.Warnings, "direct_key_billing")
		}
		if l.QualitySource == "dmit_window" && !slices.Contains(s.Warnings, "dmit_window") {
			s.Warnings = append(s.Warnings, "dmit_window")
		}
		if l.CacheSource == pools.ColdCache && !slices.Contains(s.Warnings, pools.ColdCache) {
			s.Warnings = append(s.Warnings, pools.ColdCache)
		}
		s.Lanes = append(s.Lanes, l)
		mapping = append(mapping, fmt.Sprintf("%d:%s:%s", m.ID, l.Revision, l.Actual))
	}
	s.Mapping = poolHash(mapping)
	if d.licensed != nil {
		s.Projection = pools.StandbyProjection
		s.Inputs = &pools.PlanningContext{Inherited: policy.Inherit, Admission: make([]string, len(s.Lanes))}
		for i, l := range s.Lanes {
			s.Inputs.Admission[i] = l.Reason
		}
	}
	in := buildLongInput(s, policy)
	starts := float64(d.planned.starts[policy.Model])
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

// buildLongInput performs the same delivery-tier, minimum reserve and
// profitability checks for real planning and frozen rule comparisons.
func buildLongInput(s *pools.Snapshot, policy pools.Policy) pools.Input {
	in := pools.Input{Group: s.Pool, Rules: &policy.Rules}
	if policy.Strategy == "auto" {
		in.Profile = s.Profile
	}
	if s.Revenue != nil {
		in.Price = common.GetPointer(float64(*s.Revenue) / float64(s.Scale))
	} else {
		s.Warnings = append(s.Warnings, "unknown_revenue")
	}
	best := 3
	for _, l := range s.Lanes {
		// An ineligible historical leader cannot block a healthy lower
		// sample tier when its price, authorization or evidence disappears.
		if s.Projection == pools.StandbyProjection && (l.Reason != "eligible" || l.Cost == nil || s.Revenue != nil && *l.Cost > *s.Revenue) {
			continue
		}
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
	return in
}

func (d *poolData) rapidCarry(cfg pools.Config) (float64, float64, *float64, string, error) {
	hour, err := d.stats(cfg, "", d.now.Add(-time.Hour), d.now, nil)
	if err != nil {
		return 0, 0, nil, "", err
	}
	// Forecast only the part still in the next rolling window. Use measured
	// unassignable deliveries including retries and the residual outer volume.
	fixed, hits := d.planned.fixed, d.planned.hits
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
	if s.Inputs != nil {
		s.Digest = poolHash(s.Digest, s.Projection, s.Inputs)
	}
}

// buildPoolPlans also backs draft preview. A model override replaces just its
// own input, and Rapid solves the entire pool against one token deficit.
func (d *poolData) buildPoolPlans(ctx context.Context, v *poolView, cfg pools.Config, override *pools.Policy, native scheduler.Snapshot) (map[poolKey]*pools.Snapshot, error) {
	policies := map[string]pools.Policy{}
	for name := range cfg.Models {
		if d.licensed != nil && !d.licensed[name] {
			continue
		}
		if p := cfg.Policy(name); p != nil {
			policies[name] = *p
		}
	}
	if override != nil {
		if d.licensed != nil && !d.licensed[override.Model] {
			return nil, errors.New("model_not_authorized")
		}
		policies[override.Model] = *override
	}
	var names []string
	for name := range policies {
		names = append(names, name)
	}
	slices.Sort(names)
	set := map[poolKey]*pools.Snapshot{}
	var rapid, allRapid []preparedPlan
	var demands []pools.RapidDemand
	for _, name := range names {
		pp, err := d.prepare(v, cfg, policies[name], native)
		if err != nil {
			return nil, err
		}
		set[poolKey{cfg.ID, name}] = pp.plan
		if cfg.ID == pools.Rapid && pp.policy.Strategy != "native" && pp.plan.Inputs != nil {
			allRapid = append(allRapid, pp)
		}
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
	if len(rapid) > 0 || len(allRapid) > 0 {
		tokens, hits, cache, scope, err := d.rapidCarry(cfg)
		if err != nil {
			return nil, err
		}
		for i, pp := range allRapid {
			pp.plan.Inputs.Joint = freezeRapidInputs(allRapid, i, tokens, hits, cache, scope == "whole_group")
		}
		if len(rapid) == 0 {
			return set, nil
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
	d, err := r.dataset(r.db.WithContext(ctx), cfg.ID, "", now.Add(-24*time.Hour), now, planDataset)
	if err != nil {
		return nil, err
	}
	f, _ := r.readEvidence(ctx, now, v)
	d.quality = f
	plans, err := d.buildPoolPlans(ctx, v, cfg, &p, poolNativeState())
	if err != nil {
		return nil, err
	}
	plan := plans[poolKey{cfg.ID, p.Model}]
	if r.usesShort(cfg, p.Model) && p.Strategy == "auto" {
		if err := protectPlan(ctx, plan, cfg, f, now); err != nil {
			return nil, err
		}
	}
	return plan, nil
}

func (r *poolRuntime) refreshPlans(ctx context.Context, force bool) error {
	if common.QualityLab {
		// The lab has no dispatch plans or plan ledger, even on a forced refresh.
		return nil
	}
	r.publication.Lock()
	defer r.publication.Unlock()
	v, now := r.view.Load(), r.now()
	if !r.leader() || !r.ledger.ready() {
		return model.ErrPoolStandby
	}
	previous := r.plans.Load()
	next := &poolPlanSet{Plans: map[poolKey]*pools.Snapshot{}, Updated: now}
	if inputs := r.inputs.Load(); r.hasSubCache() && inputs != nil {
		next.subCacheAt = inputs.Groups[pools.Rapid].ReceivedMS
	}
	native := poolNativeState()
	evidence, _ := r.readEvidence(ctx, now, v)
	next.evidence = evidence
	var issued []*pools.Snapshot
	for _, id := range pools.IDs {
		cfg := v.Configs[id]
		if len(cfg.Models) == 0 {
			continue
		}
		d, err := r.dataset(r.db.WithContext(ctx), id, "", now.Add(-24*time.Hour), now, planDataset)
		if err != nil {
			return err
		}
		d.quality = evidence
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
			issued = append(issued, plan)
			next.Plans[key] = plan
		}
	}
	// Never hold a write transaction while reading history or solving. A
	// partial batch would create orphaned plans during historical replay.
	r.refresh.Lock()
	defer r.refresh.Unlock()
	if err := ctx.Err(); err != nil {
		return err
	}
	if !r.leader() || !r.ledger.ready() {
		return model.ErrPoolStandby
	}
	live := r.view.Load()
	if live != v && poolHash(live.Configs, live.Settings, live.Catalog) != poolHash(v.Configs, v.Settings, v.Catalog) {
		return errors.New("stale_plan")
	}
	if len(issued) > 0 {
		err := r.transaction(func(tx *gorm.DB) error {
			// A command may already have committed while its reload waits
			// for the refresh lock. Check the durable versions as well.
			var rows []model.PoolControl
			if err := tx.Select("scope", "version").Find(&rows).Error; err != nil {
				return err
			}
			for _, row := range rows {
				expected := v.Configs[row.Scope].Version
				if row.Scope == "settings" {
					expected = v.Settings.Version
				}
				if row.Version != expected {
					return errors.New("stale_plan")
				}
			}
			for _, plan := range issued {
				if err := storePoolRecord(tx, model.PoolRecord{KeyHash: poolHash("plan", plan.ID), Kind: "plan", PoolID: plan.Pool, Model: plan.Model, PlanID: plan.ID, Stamp: plan.AsOf, Reason: plan.Status, Version: plan.Version}, persistedPlan(plan)); err != nil {
					return err
				}
			}
			if !r.leader() || !r.ledger.ready() {
				return model.ErrPoolStandby
			}
			return ctx.Err()
		})
		if err != nil {
			return err
		}
	}
	r.publishPlans(next)
	return nil
}

// Publication follows a successful ledger transaction. Readers at the
// expiry boundary can wait for the next immutable batch without triggering
// a solver, holding the write lock or using expired evidence.
func (r *poolRuntime) publishPlans(next *poolPlanSet) {
	if r.requireActive {
		next.replaced = make(chan struct{})
	}
	old := r.plans.Swap(next)
	if old != nil && old.replaced != nil {
		close(old.replaced)
	}
	if r.requireActive && next.evidence != nil && (old.quality() == nil || old.evidence.Synced != next.evidence.Synced) {
		// Coalesce with the periodic billing tick. Never wait for an
		// upstream price to publish holds or a new monitoring generation.
		select {
		case r.billingWake <- struct{}{}:
		default:
		}
	}
}

// Published TTLs have whole-second precision. A probe can expire partway
// through that second. Recompute once the last such probe is actually stale,
// never extrapolate a score or synthesize a new observation. A missed or
// failed deadline is retried by the existing feed and minute ticks.
func (set *poolPlanSet) nextExpiry(after time.Time) time.Time {
	if set == nil {
		return time.Time{}
	}
	var next time.Time
	consider := func(at time.Time) {
		if !at.After(after) || !at.After(set.Updated) {
			return
		}
		if next.IsZero() || at.Unix() < next.Unix() || at.Unix() == next.Unix() && at.After(next) {
			next = at
		}
	}
	// A feed or policy update can also arrive in the fractional second
	// between the whole-second cutoff and actual expiry. Preserve that
	// wake-up even if the intervening batch has no feasible plan.
	if set.evidence != nil {
		for _, status := range set.evidence.latest {
			if status.Until != nil && status.Score != nil {
				consider(*status.Until)
			}
		}
	}
	for _, plan := range set.Plans {
		if plan == nil || plan.Plan == nil || plan.ValidUntil <= 0 {
			continue
		}
		stamp := plan.ValidUntil * 1000
		for i := range plan.Lanes {
			if w := plan.Lanes[i].Short; w != nil && w.UntilMS/1000 == plan.ValidUntil {
				stamp = max(stamp, w.UntilMS)
			}
		}
		consider(time.UnixMilli(stamp))
	}
	return next
}

func (r *poolRuntime) planningLoop(ctx context.Context, minutes <-chan time.Time) {
	var last, attempted time.Time
	for {
		var expiry <-chan time.Time
		if r.requireActive {
			if at := r.plans.Load().nextExpiry(attempted); !at.IsZero() {
				expiry = time.After(at.Sub(r.now()))
			}
		}
		force := false
		select {
		case <-ctx.Done():
			return
		case <-expiry:
			force = true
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
				case <-expiry:
				case <-time.After(delay):
				}
			}
		}
		attempted = r.now()
		if !r.leader() {
			continue
		}
		if err := r.refreshPlans(ctx, force); err != nil && ctx.Err() == nil {
			common.SysError("Scheduler plan refresh deferred")
		}
		last = r.now()
	}
}

// stagePolicyPlans uses the validated preview's projection and the same
// evidence cut-off. All models share a pool routing version, so even an
// unchanged peer needs a new plan ID for historical dispatch attribution.
func (r *poolRuntime) stagePolicyPlans(tx *gorm.DB, v *poolView, cfg pools.Config, stage *shortImpact) (*poolPlanSet, error) {
	now := r.now()
	current := r.plans.Load()
	if current == nil || cfg.Binding == nil || stage.prepared == nil || cfg.RoutingVersion != stage.Next.Version {
		return nil, poolConflict("preview_stale", cfg.Version-1)
	}
	next := &poolPlanSet{subCacheAt: current.subCacheAt, Updated: now, evidence: current.evidence, Plans: maps.Clone(current.Plans)}
	for key, previous := range current.Plans {
		if key.pool != cfg.ID {
			continue
		}
		selected := previous
		if revised := stage.prepared[key.model]; revised != nil {
			selected = revised
		}
		if selected == nil || selected.Version != v.Configs[cfg.ID].RoutingVersion ||
			selected.SettingsVersion != v.Settings.Version || selected.Generation != cfg.Binding.Generation ||
			selected.ValidUntil <= now.Unix() {
			return nil, poolConflict("preview_stale", cfg.Version-1)
		}
		plan := *selected
		plan.ID, plan.Version = uuid.NewString(), cfg.RoutingVersion
		plan.AsOfMS, plan.AsOf = now.UnixMilli(), now.Unix()
		plan.Profile = cfg.SelectedProfile(key.model)
		policy := cfg.ShortFor(key.model)
		plan.ShortPolicy = &policy
		plan.Digest = poolHash("policy-activation", selected.Digest, stage.Digest, plan.Version, key.model)
		if previous != nil && cfg.Models[key.model].Mode.Mode == pools.Active && autoPlanReady(v, v.Configs[cfg.ID], key.model, previous, now) &&
			!autoPlanReady(v, cfg, key.model, &plan, now) {
			return nil, poolConflict("active_plan_infeasible", cfg.Version-1)
		}
		if err := storePoolRecord(tx, model.PoolRecord{KeyHash: poolHash("plan", plan.ID), Kind: "plan",
			PoolID: cfg.ID, Model: key.model, PlanID: plan.ID, Stamp: plan.AsOf, Reason: plan.Status, Version: plan.Version}, persistedPlan(&plan)); err != nil {
			return nil, err
		}
		next.Plans[key] = &plan
	}
	return next, nil
}
