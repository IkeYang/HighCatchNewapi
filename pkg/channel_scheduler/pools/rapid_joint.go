package pools

import (
	"cmp"
	"context"
	"errors"
	"math"
	"slices"
	"time"
)

// RapidDemand forecasts actual input volume rather than treating a short
// first message and a long conversation as equal cache opportunities.
type RapidDemand struct {
	Input      Input
	Starts     float64
	Currency   string
	PriceScale float64
}

type point struct {
	x                   vector
	savings, cost, risk float64
}
type step struct {
	model, index int
	slope, risk  float64
}

func slope(a, b point) float64 { return (b.cost - a.cost) / (b.savings - a.savings) }

// The lower convex envelope maps each model's achievable incremental cached
// tokens to its least expected spend. The Minkowski sum of the envelopes
// is obtained by merging their ordered marginal-cost segments.
func envelope(points []point) []point {
	slices.SortFunc(points, func(a, b point) int {
		return cmp.Or(cmp.Compare(a.savings, b.savings), cmp.Compare(a.cost, b.cost), cmp.Compare(a.risk, b.risk))
	})
	out := make([]point, 0, len(points))
	for _, p := range points {
		if len(out) > 0 && p.savings-out[len(out)-1].savings < 1e-10 {
			continue
		}
		for len(out) > 1 {
			n := len(out)
			if slope(out[n-2], out[n-1]) < slope(out[n-1], p) {
				break
			}
			out = out[:n-1]
		}
		out = append(out, p)
	}
	return out
}

func SolveRapidJoint(ctx context.Context, demands []RapidDemand, fixedTokens, fixedHits float64) ([]Result, error) {
	if len(demands) == 0 || !between(fixedTokens, 1e18) || !between(fixedHits, fixedTokens) {
		return nil, errors.New("invalid_carry")
	}
	ctx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	problems := make([]problem, len(demands))
	domains := make([]polytope, len(demands))
	allowed := make([][]bool, len(demands))
	ref, ideal := 0., 0.
	for i, d := range demands {
		if d.Input.Group != Rapid || !ValidCurrency(d.Currency) || d.Currency != demands[0].Currency || !between(d.Starts, 1e15) || d.Starts == 0 || !between(d.PriceScale, float64(MaxMoney)) || d.PriceScale == 0 {
			return nil, errors.New("invalid_joint_input")
		}
		r := Defaults(Rapid).Rules
		if d.Input.Rules != nil {
			r = *d.Input.Rules
		}
		ref = max(ref, r.Thresholds.Cache)
		buf := r.Thresholds.Buffer
		if d.Input.Recovering {
			buf = r.Thresholds.RecoveryBuffer
		}
		if d.Input.FastBuffer != nil {
			buf = *d.Input.FastBuffer
		}
		ideal = max(ideal, r.Thresholds.Cache+buf)
		problems[i] = problem{geometry: geometry{ctx: ctx}, input: d.Input, rules: r, out: Result{Group: Rapid, Status: "advice", Limits: r.Limits, Notes: make([][]string, len(d.Input.Accounts)), Weighted: true}}
		s := &problems[i]
		s.input.Carry = nil
		if err := s.validate(); err != nil {
			return nil, err
		}
		allowed[i] = s.normalSet()
		domains[i] = s.bounded(allowed[i], true)
		if !s.ok() {
			return nil, s.err
		}
		if len(domains[i].vertices) == 0 {
			return nil, ErrNoPlan
		}
		if d.Input.Fixed != nil {
			s.out.Shares = d.Input.Fixed
			if err := s.check(allowed[i]); err != nil {
				return nil, err
			}
			domains[i] = polytope{vertices: []vector{d.Input.Fixed}}
		}
	}
	for phase, target := range []float64{ideal, ref, ref} {
		available := 100*fixedHits - target*fixedTokens
		chains := make([][]point, len(demands))
		var segments []step
		valid := true
		for i, s := range problems {
			domain := domains[i]
			if phase < 2 {
				domain = s.lower(domain, s.q, s.rules.Thresholds.Q)
			}
			if !s.ok() {
				return nil, s.err
			}
			if len(domain.vertices) == 0 {
				valid = false
				break
			}
			d := demands[i]
			axis := s.cachePlane(target)
			var points []point
			for _, x := range domain.vertices {
				points = append(points, point{x, d.Starts * dot(axis, x), d.Starts * d.PriceScale * dot(s.price, x), d.Starts * dot(s.risk, x)})
			}
			chains[i] = envelope(points)
			chain := chains[i]
			available += chain[0].savings
			problems[i].out.Shares = slices.Clone(chain[0].x)
			for j := 1; j < len(chain); j++ {
				segments = append(segments, step{i, j, slope(chain[j-1], chain[j]), (chain[j].risk - chain[j-1].risk) / (chain[j].savings - chain[j-1].savings)})
			}
		}
		if !valid {
			continue
		}
		slices.SortStableFunc(segments, func(a, b step) int { return cmp.Or(cmp.Compare(a.slope, b.slope), cmp.Compare(a.risk, b.risk)) })
		for _, step := range segments {
			if available >= -eps && (step.slope > 0 || step.slope == 0 && step.risk >= 0) {
				break
			}
			i, j := step.model, step.index
			a, b := chains[i][j-1], chains[i][j]
			fraction := 1.
			if step.slope > 0 {
				fraction = math.Min(1, -available/(b.savings-a.savings))
			}
			available += fraction * (b.savings - a.savings)
			problems[i].out.Shares = mixture([]vector{a.x, b.x}, vector{1 - fraction, fraction})
		}
		if available < -1e-6 && phase < 2 {
			continue
		}
		sum, hits := fixedTokens, fixedHits
		for i, s := range problems {
			for j, x := range s.out.Shares {
				a := s.input.Accounts[j]
				volume := demands[i].Starts * x * a.volume()
				sum += volume
				hits += volume * a.Cache / 100
			}
		}
		baseCache := 100 * hits / sum
		sum, hits = fixedTokens, fixedHits
		for i := range problems {
			p := &problems[i]
			if err := p.allocateProfile(allowed[i], target, baseCache); err != nil {
				return nil, err
			}
			for j, x := range p.out.Shares {
				a := p.input.Accounts[j]
				vol := demands[i].Starts * x * a.volume()
				sum += vol
				hits += vol * a.Cache / 100
			}
		}
		result := make([]Result, len(problems))
		group := 100 * hits / sum
		required := max(0, (target*sum-100*fixedHits)/(sum-fixedTokens))
		for i := range problems {
			p := &problems[i]
			// These limits are pool-wide; an inexpensive model may be below the
			// reference while a larger one contributes the remaining cached tokens.
			p.rules.Thresholds.Cache = 0
			p.rules.Thresholds.Ideal = 0
			if err := p.check(allowed[i]); err != nil {
				return nil, err
			}
			p.out.Projected = &group
			p.out.Required = &required
			p.out.CachePlan = &target
			if target < ideal {
				p.out.Alerts = append(p.out.Alerts, "buffer_unreachable")
			}
			if group < ref-1e-6 {
				p.review("cache_shortfall")
				p.out.Shortfall = ref - group
			}
			result[i] = p.out
		}
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		return result, nil
	}
	return nil, ErrNoPlan
}
