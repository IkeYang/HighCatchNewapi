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
	ID     string             `json:"data_id"`
	Base   *int64             `json:"base_version"`
	Seq    int64              `json:"seq"`
	Policy *pools.ShortPolicy `json:"policy"`
}
type shortPoint struct {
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
type shortRow struct {
	At    int64       `json:"at"`
	Lanes []shortLane `json:"lanes"`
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
	if state == nil || held {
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

func (out *shortReplay) project(ctx context.Context, row shortRow, lineByChannel map[int]int, bindings []qualityBinding, plan *pools.Snapshot, synthetic bool, adjusted bool) {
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
	for i := range n {
		j := i
		share := .30
		if i == 1 {
			share = .70
		}
		manual := false
		if !synthetic {
			l := plan.Lanes[i]
			idx, ok := lineByChannel[l.ID]
			if !ok || !bindings[idx].matches(l) {
				if l.BaseShare() > 0 {
					out.gap("historical_mapping_missing")
					return
				}
				base = append(base, 0)
				h = append(h, 100)
				points = append(points, nil)
				continue
			}
			j = idx
			share = l.BaseShare()
			manual = l.QualitySource == "manual"
		}
		lane := &row.Lanes[j]
		lane.Base = common.GetPointer(share * 100)
		pt := &lane.Current
		if adjusted {
			pt = &lane.Adjusted
		}
		if pt.H == nil && share > 0 && !manual {
			out.gap("limited_coverage")
			return
		}
		coeff := 100.
		if pt.H != nil {
			coeff = *pt.H
		}
		if manual {
			coeff = 100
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
			return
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
	out := shortReplay{Seq: seq, ID: d.meta.ID, Digest: poolHash(d.meta.ID, policy), Gaps: slices.Clone(d.meta.Gaps), Moves: d.moves, Counts: d.counts, Faults: d.faults, Rows: make([]shortRow, 0, len(d.times))}
	a, b := make([]replayCursor, len(d.lines)), make([]replayCursor, len(d.lines))
	var plan *pools.Snapshot
	pi, di := 0, 0
	synthetic := d.meta.Source == "synthetic"
	for index, at := range d.times {
		if err := ctx.Err(); err != nil {
			return shortReplay{}, err
		}
		for pi < len(d.plans) && d.plans[pi].AsOf*1000 <= at {
			plan = d.plans[pi]
			pi++
		}
		if plan != nil && at >= plan.ValidUntil*1000 {
			plan = nil
		}
		row := shortRow{At: at, Lanes: []shortLane{}}
		byChannel := map[int]int{}
		var bindings []qualityBinding
		for i, line := range d.lines {
			if !line.contains(at) {
				continue
			}
			lane := shortLane{ID: d.meta.Accounts[i].ID}
			if d.meta.DualCadence {
				a[i].advanceCadence(d.current, d.probes[i], at)
				b[i].advanceCadence(policy, d.probes[i], at)
				a[i].signals(&lane, at)
				lane.Current = a[i].cadencePoint(at, lane.Observed)
				lane.Adjusted = b[i].cadencePoint(at, lane.Observed)
			} else {
				lane.Observed = a[i].advance(d.current, d.probes[i], at)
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
						break
					}
				}
			}
			byChannel[line.Channel] = len(row.Lanes)
			bindings = append(bindings, line)
			row.Lanes = append(row.Lanes, lane)
		}
		// Count the segment [at, next) only with its own historical plan.
		end := d.meta.To
		if index+1 < len(d.times) {
			end = d.times[index+1]
		}
		total := 0
		complete := plan != nil && !slices.Contains(d.meta.Gaps, "missing_dispatch")
		for di < len(d.dispatches) && d.dispatches[di].Stamp < end {
			e := d.dispatches[di]
			di++
			idx, ok := byChannel[e.ChannelID]
			if !ok || plan == nil || plan.ID != e.PlanID || bindings[idx].Revision != e.Revision || bindings[idx].Actual != e.Actual {
				complete = false
				out.gap("missing_dispatch")
				continue
			}
			row.Lanes[idx].Sent++
			total++
		}
		for i := range row.Lanes {
			if !complete || row.Lanes[i].Planned == nil {
				row.Lanes[i].Total = -1
			} else {
				row.Lanes[i].Total = total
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
			out.project(ctx, row, byChannel, bindings, input, synthetic, false)
			out.project(ctx, row, byChannel, bindings, input, synthetic, true)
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
		if err != nil || !poolModelAllowed(token, data.model) {
			return nil, errors.New("scope_denied")
		}
		if *cmd.Base != cfg.Version {
			return nil, poolConflict("version_conflict", cfg.Version)
		}
		ctx, cancel := context.WithTimeout(ctx, 15*time.Second)
		defer cancel()
		result, err := data.run(ctx, cmd.Seq, *cmd.Policy)
		if r.view.Load().Configs[id].Version != cfg.Version {
			return nil, poolConflict("preview_stale", cfg.Version)
		}
		return result, err
	}
	return nil, errors.New("unknown_operation")
}
