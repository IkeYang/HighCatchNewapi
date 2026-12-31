package service

import (
	"context"
	"errors"
	"slices"
	"time"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/model"
	"github.com/QuantumNous/new-api/pkg/channel_scheduler/pools"
)

type shortTrial struct {
	Rules      *pools.Rules       `json:"rules,omitempty"`
	RulesScope string             `json:"rules_scope,omitempty"`
	Profile    string             `json:"profile,omitempty"`
	ID         string             `json:"data_id"`
	Base       *int64             `json:"base_version"`
	Seq        int64              `json:"seq"`
	Policy     *pools.ShortPolicy `json:"policy"`
}
type shortPoint struct {
	HeldH    *float64 `json:"held_h,omitempty"`
	X        *int     `json:"x,omitempty"`
	S        *float64 `json:"s,omitempty"`
	C        *float64 `json:"c,omitempty"`
	H        *float64 `json:"h,omitempty"`
	Fast     int      `json:"fast"`
	Bad      int      `json:"bad"`
	Good     int      `json:"good"`
	Mode     string   `json:"mode"`
	Why      string   `json:"why"`
	Entered  bool     `json:"entered"`
	Weight   *float64 `json:"w,omitempty"`
	Target   *float64 `json:"p,omitempty"`
	Feasible *float64 `json:"feasible,omitempty"`
}
type shortLane struct {
	BaseCandidate *float64 `json:"candidate_base,omitempty"`
	Rate          *float64 `json:"cost_rate,omitempty"`
	Cache         *float64 `json:"cache_pct,omitempty"`
	replaySignals
	ID          string     `json:"id"`
	Observed    bool       `json:"observed"`
	Pelican     *bool      `json:"pelican,omitempty"`
	Fingerprint *bool      `json:"fingerprint,omitempty"`
	Base        *float64   `json:"base,omitempty"`
	Planned     *float64   `json:"planned,omitempty"`
	Sent        int        `json:"sent"`
	Total       int        `json:"total"`
	Current     shortPoint `json:"current"`
	Adjusted    shortPoint `json:"adjusted"`
}

// Only the subset dispatched under a different verified plan is listed.
// Sent is already included in the row's actual counts. Without a binding
// the placement contributes to the denominator only.
type shortOverlap struct {
	PlanID  string   `json:"plan_id"`
	PlanAt  int64    `json:"plan_at_ms"`
	Version int64    `json:"routing_version"`
	ID      string   `json:"id,omitempty"`
	Planned *float64 `json:"planned,omitempty"`
	First   int64    `json:"first_ms"`
	Last    int64    `json:"last_ms"`
	Sent    int      `json:"sent"`
}

type shortRow struct {
	Overlap []shortOverlap `json:"overlap,omitempty"`
	// PlanAt is the basis of Planned. A later observation may change both
	// replays before the scheduler publishes its next immutable plan.
	PlanAt  int64       `json:"plan_at_ms,omitempty"`
	Version int64       `json:"routing_version,omitempty"`
	Profile string      `json:"profile,omitempty"`
	PlanID  string      `json:"plan_id,omitempty"`
	At      int64       `json:"at"`
	Lanes   []shortLane `json:"lanes"`
}
type shortReplay struct {
	Counts *shortTrafficCounts `json:"counts,omitempty"`
	Faults []shortFault        `json:"faults,omitempty"`
	Seq    int64               `json:"seq"`
	ID     string              `json:"data_id"`
	Digest string              `json:"digest"`
	Rows   []shortRow          `json:"rows"`
	Moves  []qualityMove       `json:"moves"`
	Gaps   []string            `json:"gaps"`
}

func (out *shortReplay) gap(key string) {
	if !slices.Contains(out.Gaps, key) {
		out.Gaps = append(out.Gaps, key)
	}
}
func (c *qualityCursor) point(at int64, observed bool) shortPoint {
	state, held, _ := c.weight(at)
	if state == nil || state.ShortSample == nil || held {
		pt := shortPoint{Mode: "unknown", Why: "missing"}
		if c.last != nil {
			pt.Why = "expired"
			if !c.last.valid() {
				pt.Why = "invalid"
			}
		}
		if held {
			pt.H = &state.H
		}
		return pt
	}
	return shortPoint{X: &state.X, S: &state.S, C: &state.C, H: &state.H, Fast: state.Fast, Bad: state.Bad, Good: state.Good, Mode: state.Mode, Why: state.Why, Entered: observed && state.Entered}
}

func (out *shortReplay) project(ctx context.Context, row shortRow, lineByChannel map[int]int, bindings []qualityBinding, plan *pools.Snapshot, synthetic bool, adjusted bool, profile string) {
	var base []float64
	var points []*shortPoint
	var h []float64
	n := 2
	if !synthetic {
		if plan == nil || plan.Plan == nil || plan.Plan.Basis == nil || len(plan.Lanes) == 0 {
			out.gap("missing_plan")
			return
		}
		n = len(plan.Lanes)
	}
	var candidate []float64
	if adjusted && profile != "" && !synthetic {
		candidate = plan.Plan.Basis.SharesFor(profile)
		if len(candidate) != n {
			out.gap("constraints_unavailable")
			return
		}
	}
	for i := range n {
		j := i
		share := .30
		if i == 1 {
			share = .70
		}
		manual := false
		if !synthetic {
			l := plan.Lanes[i]
			share = l.BaseShare()
			if len(candidate) > 0 {
				share = candidate[i]
			}
			idx, ok := lineByChannel[l.ID]
			if !ok || !bindings[idx].matches(l) {
				if share > 0 {
					out.gap("historical_mapping_missing")
				}
				base = append(base, share)
				h = append(h, 100)
				points = append(points, nil)
				continue
			}
			j = idx
			manual = l.QualitySource == "manual"
		}
		lane := &row.Lanes[j]
		if adjusted {
			lane.BaseCandidate = common.GetPointer(share * 100)
		} else {
			lane.Base = common.GetPointer(share * 100)
		}
		pt := &lane.Current
		if adjusted {
			pt = &lane.Adjusted
		}
		if pt.H == nil && pt.HeldH == nil && share > 0 && !manual {
			out.gap("limited_coverage")
			if synthetic {
				return
			}
		}
		coeff := 100.
		if pt.H != nil {
			coeff = *pt.H
		} else if pt.HeldH != nil {
			coeff = *pt.HeldH
		}
		if manual {
			if pt.HeldH == nil && pt.Mode == "live" && pt.Why != "awaiting_clearance" && pt.Why != "clearance_unknown" && (lane.Alert == nil || !*lane.Alert) && (lane.Review == nil || !*lane.Review) {
				coeff = 100
			}
			out.gap("manual_override")
		}
		pt.Weight = common.GetPointer(share * coeff)
		base = append(base, share)
		h = append(h, coeff)
		points = append(points, pt)
	}
	targets := pools.QualityTarget(base, h)
	feasible := targets
	if !synthetic {
		var err error
		feasible, err = plan.ProjectQuality(ctx, base, h)
		if err != nil {
			if errors.Is(err, pools.ErrNoPlan) {
				out.gap("no_feasible_mix")
			} else {
				out.gap("constraints_unavailable")
			}
		}
	}
	// A re-solved zero-base alternative is useful only if we can
	// identify it in the authorized historical scope.
	for i, v := range feasible {
		if v > 0 && points[i] == nil {
			out.gap("historical_mapping_missing")
		}
	}
	if targets == nil && feasible == nil {
		out.gap("paused_rescue")
	}
	for i, point := range points {
		if point == nil {
			continue
		}
		if targets != nil {
			point.Target = common.GetPointer(100 * targets[i])
		}
		if feasible != nil {
			point.Feasible = common.GetPointer(100 * feasible[i])
		}
	}
}

// Equal starting shares are a lab assumption. Missing scores leave the
// denominator unknown. No production constraints or placements are implied.
func (out *shortReplay) equalBaseline(lanes []shortLane, adjusted bool) {
	base, h := make([]float64, len(lanes)), make([]float64, len(lanes))
	points := make([]*shortPoint, len(lanes))
	for i := range lanes {
		base[i] = 1 / float64(len(lanes))
		points[i] = &lanes[i].Current
		if adjusted {
			points[i] = &lanes[i].Adjusted
		}
		if points[i].H == nil {
			out.gap("limited_coverage")
			return
		}
		h[i] = *points[i].H
	}
	target := pools.QualityTarget(base, h)
	if target == nil {
		out.gap("paused_rescue")
	}
	for i, pt := range points {
		lanes[i].Base = common.GetPointer(base[i] * 100)
		pt.Weight = common.GetPointer(base[i] * h[i])
		if target != nil {
			pt.Target = common.GetPointer(100 * target[i])
		}
	}
}

func (d *frozenQuality) run(ctx context.Context, seq int64, policy pools.ShortPolicy) (shortReplay, error) {
	return d.compare(ctx, seq, policy, "")
}
func (d *frozenQuality) compare(ctx context.Context, seq int64, policy pools.ShortPolicy, profile string) (shortReplay, error) {
	return d.compareTrial(ctx, seq, policy, profile, nil, false)
}
func (d *frozenQuality) compareTrial(ctx context.Context, seq int64, policy pools.ShortPolicy, profile string, rules *pools.Rules, group bool) (shortReplay, error) {
	var lastInput, lastSolution *pools.Snapshot
	var solveErr error
	out := shortReplay{Seq: seq, ID: d.meta.ID, Digest: poolHash(d.meta.ID, policy, profile, rules, group), Gaps: slices.Clone(d.meta.Gaps), Moves: d.moves, Counts: d.counts, Faults: d.faults, Rows: make([]shortRow, 0, len(d.times))}
	a, b := make([]replayCursor, len(d.lines)), make([]replayCursor, len(d.lines))
	var plan *pools.Snapshot
	pi, di := 0, 0
	baseline := d.current
	synthetic := d.meta.Source == "synthetic"
	for index, at := range d.times {
		if err := ctx.Err(); err != nil {
			return shortReplay{}, err
		}
		for pi < len(d.plans) && planTimeMS(d.plans[pi]) <= at {
			plan = d.plans[pi]
			pi++
		}
		if plan != nil && at >= plan.ValidUntil*1000 {
			plan = nil
		}
		row := shortRow{At: at, Lanes: []shortLane{}}
		if plan != nil {
			row.Version, row.Profile, row.PlanID, row.PlanAt = plan.Version, plan.Profile, plan.ID, planTimeMS(plan)
			if plan.ShortPolicy != nil && plan.ShortPolicy.Valid() && *plan.ShortPolicy != baseline {
				// A live policy update recomputes the retained evidence once.
				// The replay baseline must switch at this same boundary.
				baseline = *plan.ShortPolicy
				clear(a)
			}
		}
		recorded := !d.requireRecorded || plan != nil && plan.ShortPolicy != nil && plan.ShortPolicy.Valid()
		byChannel := map[int]int{}
		var bindings []qualityBinding
		for i, line := range d.lines {
			if !line.contains(at) {
				continue
			}
			lane := shortLane{ID: d.meta.Accounts[i].ID}
			if d.meta.DualCadence {
				a[i].advanceCadence(baseline, d.probes[i], at)
				b[i].advanceCadence(policy, d.probes[i], at)
				a[i].signals(&lane, at)
				lane.Current = a[i].cadencePoint(at, lane.Observed)
				lane.Adjusted = b[i].cadencePoint(at, lane.Observed)
				if !recorded {
					// The raw verdict exists independently of the policy.
					// Do not backdate today's saved curve through an archive gap.
					out.gap("missing_policy")
					lane.Current = shortPoint{X: lane.Current.X, Mode: "unknown", Why: "missing_policy"}
				}
			} else {
				lane.Observed = a[i].advance(baseline, d.probes[i], at)
				b[i].advance(policy, d.probes[i], at)
				lane.Current = a[i].point(at, lane.Observed)
				lane.Adjusted = b[i].point(at, lane.Observed)
				if lane.Observed && a[i].last.valid() {
					lane.Pelican, lane.Fingerprint = a[i].last.Pelican, a[i].last.Fingerprint
				}
			}
			if plan != nil && plan.Plan != nil {
				for _, l := range plan.Lanes {
					if line.matches(l) {
						lane.Planned = common.GetPointer(100 * l.Share)
						lane.Cache = l.Cache
						if plan.PricingBasis == rateUnit && plan.Scale > 0 && l.Cost != nil {
							lane.Rate = common.GetPointer(float64(*l.Cost) / float64(plan.Scale))
						}
						break
					}
				}
			}
			byChannel[line.Channel] = len(row.Lanes)
			bindings = append(bindings, line)
			row.Lanes = append(row.Lanes, lane)
		}
		// Use event time for [at, end) and the verified dispatch plan for
		// provenance. A new plan's as-of time precedes the atomic publish.
		end := d.meta.To
		if index+1 < len(d.times) {
			end = d.times[index+1]
		}
		total := 0
		complete := !slices.Contains(d.meta.Gaps, "missing_dispatch")
		type origin struct{ plan, account string }
		overlaps := map[origin]int{}
		for di < len(d.dispatches) && d.dispatches[di].Stamp < end {
			e := d.dispatches[di]
			di++
			idx, ok := byChannel[e.Lane.ID]
			if e.Stamp < at || ok && !bindings[idx].matches(*e.Lane) {
				complete = false
				out.gap("missing_dispatch")
				continue
			}
			total++
			key := origin{plan: e.Plan.ID}
			if ok {
				row.Lanes[idx].Sent++
				key.account = row.Lanes[idx].ID
			}
			if row.PlanID == key.plan {
				continue
			}
			j, found := overlaps[key]
			if !found {
				j = len(row.Overlap)
				overlaps[key] = j
				part := shortOverlap{PlanID: key.plan, PlanAt: planTimeMS(e.Plan), Version: e.Plan.Version, ID: key.account, First: e.Stamp}
				if ok {
					part.Planned = common.GetPointer(100 * e.Lane.Share)
				}
				row.Overlap = append(row.Overlap, part)
			}
			row.Overlap[j].Last = e.Stamp
			row.Overlap[j].Sent++
		}
		for i := range row.Lanes {
			lane := &row.Lanes[i]
			if !complete || lane.Planned == nil && lane.Sent == 0 {
				lane.Total = -1
			} else {
				lane.Total = total
			}
		}
		input := plan
		if d.estimate != nil {
			input = d.estimate
		}
		if len(row.Lanes) > 0 && d.meta.Source == "lab_estimate" {
			out.equalBaseline(row.Lanes, false)
			out.equalBaseline(row.Lanes, true)
		} else if len(row.Lanes) > 0 {
			if recorded {
				out.project(ctx, row, byChannel, bindings, input, synthetic, false, "")
			}
			if rules != nil && input != nil {
				if !sameRuleInput(input, lastInput) {
					lastInput = input
					lastSolution, solveErr = replayRules(ctx, input, *rules, group)
				}
				input = lastSolution
				if solveErr != nil {
					if errors.Is(solveErr, pools.ErrNoPlan) {
						out.gap("no_feasible_mix")
					} else if errors.Is(solveErr, errReplayInputs) {
						out.gap("missing_rule_inputs")
					} else {
						return shortReplay{}, solveErr
					}
				}
			}
			if rules == nil || input != nil {
				out.project(ctx, row, byChannel, bindings, input, synthetic, true, profile)
			}
		}
		out.Rows = append(out.Rows, row)
	}
	return out, ctx.Err()
}

func PoolShortAction(ctx context.Context, actor int, id, action string, raw []byte) (any, error) {
	r := schedulerPools.Load()
	if r == nil {
		return nil, model.ErrPoolStandby
	}
	if actor <= 0 || !pools.ValidPool(id) {
		return nil, errors.New("scope_denied")
	}
	v := r.view.Load()
	cfg := v.Configs[id]
	switch action {
	case "short-preview":
		return r.checkShort(r.db.WithContext(ctx), v, cfg, raw, false)
	case "short-history":
		var input historyWindow
		if err := strictQuality(raw, &input); err != nil {
			return nil, err
		}
		return r.freezeQuality(ctx, actor, v, cfg, input)
	case "short-replay":
		var cmd shortTrial
		if strictQuality(raw, &cmd) != nil || !completePolicy(raw, cmd.Policy) || cmd.Base == nil || cmd.Seq < 0 {
			return nil, errors.New("invalid_quality_request")
		}
		data, err := r.replays.get(cmd.ID, actor, cfg, r.now())
		if err != nil {
			return nil, err
		}
		token, err := poolBindingToken(r.db.WithContext(ctx), *cfg.Binding, r.now().Unix())
		if err != nil || !r.canReplayModel(token, data.model, data.meta.Source == "archive") {
			return nil, errors.New("scope_denied")
		}
		if *cmd.Base != cfg.Version {
			return nil, poolConflict("version_conflict", cfg.Version)
		}
		ctx, cancel := context.WithTimeout(ctx, 15*time.Second)
		defer cancel()
		if _, valid := pools.ProfileWeights(cmd.Profile); !valid {
			return nil, pools.ErrInvalidProfile
		}
		if !completeRules(raw, id, cmd.Rules) || cmd.Rules == nil && cmd.RulesScope != "" ||
			cmd.Rules != nil && (!r.requireActive || data.meta.Source != "dmit_v2" || !data.requireRecorded || (cmd.RulesScope != "group" && cmd.RulesScope != "model")) {
			return nil, errors.New("invalid_quality_request")
		}
		result, err := data.compareTrial(ctx, cmd.Seq, *cmd.Policy, cmd.Profile, cmd.Rules, cmd.RulesScope == "group")
		if r.view.Load().Configs[id].Version != cfg.Version {
			return nil, poolConflict("preview_stale", cfg.Version)
		}
		return result, err
	}
	return nil, errors.New("unknown_operation")
}
