package pools

import (
	"context"
	"errors"
	"math"
	"slices"
	"strconv"
)

// ShortPolicy is independent of the long-window Q used to derive the unmodified
// optimizer result. Inputs, curve knots and coefficients are percentages.
type ShortPolicy struct {
	Alpha   float64 `json:"alpha"`
	Up      float64 `json:"up"`
	Y0      int     `json:"y0"`
	Y50     int     `json:"y50"`
	Y80     int     `json:"y80"`
	Y90     int     `json:"y90"`
	Top     int     `json:"top"`
	FastOn  bool    `json:"fastOn"`
	FastX   int     `json:"fastX"`
	FastN   int     `json:"fastN"`
	FastCap int     `json:"fastCap"`
	StopOn  bool    `json:"stopOn"`
	StopX   int     `json:"stopX"`
	StopN   int     `json:"stopN"`
	OpenN   int     `json:"openN"`
	Step    int     `json:"step"`
}

func ShortDefaults(pool string) ShortPolicy {
	switch pool {
	case Rapid:
		return ShortPolicy{.35, .80, 5, 25, 60, 90, 94, true, 20, 2, 20, true, 0, 3, 1, 65}
	case Official:
		return ShortPolicy{.65, .65, 1, 5, 15, 55, 97, true, 20, 1, 5, true, 0, 1, 2, 40}
	default:
		return ShortPolicy{.50, .70, 2, 10, 35, 75, 95, true, 20, 1, 8, true, 20, 2, 2, 50}
	}
}

// ShortPreset pairs a profile with a group-specific curve. Only the long
// allocator consumes the profile percentages. Preserve the verified baseline,
// pause thresholds and clearance rules in every availability-focused preset.
func ShortPreset(pool, profile string) (ShortPolicy, bool) {
	p := ShortDefaults(pool)
	if !ValidPool(pool) {
		return ShortPolicy{}, false
	}
	switch profile {
	case Balanced, Original:
		return p, true
	case Conservative:
		p.Alpha += .15
		p.Up -= .10
		p.Y0 = max(1, p.Y0-2)
		p.Y50 = max(p.Y0, p.Y50*7/10)
		p.Y80 = max(p.Y50, p.Y80*3/4)
		p.Y90 = max(p.Y80, p.Y90-10)
		p.Top = min(100, p.Top+2)
		p.FastCap = max(1, p.FastCap*3/4)
		p.OpenN++
		p.Step -= 15
	case Aggressive:
		p.Alpha -= .10
		p.Up += .10
		p.Y50 += 5
		p.Y80 += 8
		p.Y90 = min(98, p.Y90+5)
		p.Top--
		p.Step += 15
	default:
		return ShortPolicy{}, false
	}
	// Round to the hundredths accepted by the precision editors.
	p.Alpha = math.Round(p.Alpha*100) / 100
	p.Up = math.Round(p.Up*100) / 100
	return p, p.Valid()
}

func (p ShortPolicy) Valid() bool {
	for _, n := range []float64{p.Alpha, p.Up} {
		if !between(n, 1) || n < .05 || math.Abs(100*n-math.Round(100*n)) > 1e-8 {
			return false
		}
	}
	for _, n := range []int{p.FastX, p.StopX} {
		if n != 0 && n != 20 && n != 80 {
			return false
		}
	}
	for _, n := range []int{p.FastN, p.StopN, p.OpenN} {
		if n < 1 || n > 5 {
			return false
		}
	}
	return p.Y0 >= 1 && p.Y0 <= p.Y50 && p.Y50 <= p.Y80 && p.Y80 <= p.Y90 && p.Y90 < 100 &&
		p.Top >= 91 && p.Top <= 100 && p.FastCap >= 1 && p.FastCap < 100 && p.Step >= 1 && p.Step <= 100
}

func (c Config) ShortFor(name string) ShortPolicy {
	if override := c.Models[name].Short; override != nil {
		return *override
	}
	if c.Short != nil {
		return *c.Short
	}
	return ShortDefaults(c.ID)
}

func (p ShortPolicy) Curve(s float64) float64 {
	if s >= float64(p.Top) {
		return 100
	}
	xs := [...]int{0, 50, 80, 90, p.Top}
	ys := [...]int{p.Y0, p.Y50, p.Y80, p.Y90, 100}
	for i := 1; i < len(xs); i++ {
		if s <= float64(xs[i]) {
			return float64(ys[i-1]) + float64(ys[i]-ys[i-1])*(s-float64(xs[i-1]))/float64(xs[i]-xs[i-1])
		}
	}
	return 100
}

// ShortSample is absent when a warning arrived before any usable dual
// observation. H can be held at zero without inventing a score or an EWMA.
type ShortSample struct {
	X int     `json:"x"`
	S float64 `json:"s"`
	C float64 `json:"c"`
}

type ShortState struct {
	*ShortSample
	H       float64 `json:"h"`
	Fast    int     `json:"fast"`
	Bad     int     `json:"bad"`
	Good    int     `json:"good"`
	Mode    string  `json:"mode"`
	Why     string  `json:"why"`
	Entered bool    `json:"entered"`
}

// Observe consumes exactly one validated independent sample. After a gap only
// the bounded protection survives, not the old EWMA or consecutive counts.
func (p ShortPolicy) Observe(old *ShortState, x int, reset bool) (ShortState, error) {
	if !p.Valid() || (x != 0 && x != 20 && x != 80 && x != 100) {
		return ShortState{}, errors.New("invalid_quality_sample")
	}
	s := ShortState{ShortSample: &ShortSample{X: x, S: float64(x)}, Mode: "live"}
	mode, prior := "live", 100.
	if old != nil {
		mode, prior = old.Mode, old.H
		if !reset && old.ShortSample != nil {
			a := p.Alpha
			if x == 100 {
				a = p.Up
			}
			s.S = old.S + a*(float64(x)-old.S)
			if x == 100 && 100-s.S <= 1e-8 {
				s.S = 100
			}
			s.Fast, s.Bad, s.Good = old.Fast, old.Bad, old.Good
		}
	}
	if x <= p.FastX {
		s.Fast++
	} else {
		s.Fast = 0
	}
	if x <= p.StopX {
		s.Bad++
	} else {
		s.Bad = 0
	}
	if x == 100 {
		s.Good++
	} else {
		s.Good = 0
	}
	s.C = p.Curve(s.S)
	stop := p.StopOn && s.Bad >= p.StopN
	switch {
	case stop || mode == "stop" && s.Good < p.OpenN:
		s.Mode, s.Why, s.Entered = "stop", "severe", mode != "stop"
		if !stop {
			s.Why = "waiting_full_scores"
		}
	case p.FastOn && s.Fast >= p.FastN:
		s.H, s.Mode, s.Why = min(prior, s.C, float64(p.FastCap)), "fast", "fast_drop"
	case mode != "live":
		step := 0.
		if x == 100 {
			step = float64(p.Step)
		}
		s.H, s.Mode, s.Why = min(s.C, prior+step), "ramp", "ramp"
		switch {
		case s.H >= 100:
			s.Mode, s.Why = "live", "full"
		case x != 100:
			s.Why = "hold"
			if mode == "fast" {
				s.Mode = "fast"
			}
		case mode == "stop":
			s.Why = "reopened"
		}
	default:
		s.H, s.Why = s.C, "curve"
		switch {
		case s.H == 100 && prior < 100:
			s.Why = "full"
		case s.H == 100:
			s.Why = "normal"
		case s.H < prior:
			s.Why = "reduced"
		case s.H > prior:
			s.Why = "increased"
		}
	}
	return s, nil
}

// ShortWeight keeps the pre-protection share alongside the target. Shares in
// snapshots are fractions, whereas H and the admin table use percentages.
type ShortWeight struct {
	Standby bool        `json:"standby,omitempty"`
	Base    float64     `json:"base"`
	State   *ShortState `json:"state,omitempty"`
	Held    bool        `json:"held,omitempty"`
	UntilMS int64       `json:"until_ms,omitempty"`
	Target  float64     `json:"target"`
}

func (l Lane) BaseShare() float64 {
	if l.Short != nil {
		return l.Short.Base
	}
	return l.Share
}

func QualityTarget(base, h []float64) []float64 {
	target, _ := qualityTarget(base, h)
	return target
}

// Keep the mass before normalization. If every original winner is impaired,
// normalization alone would silently give the missing mass back to them.
func qualityTarget(base, h []float64) ([]float64, float64) {
	if len(base) != len(h) {
		return nil, 0
	}
	out := make([]float64, len(base))
	total := 0.
	for i, v := range base {
		if !between(v, 100) || !between(h[i], 100) {
			return nil, 0
		}
		out[i] = v * h[i] / 100
		total += out[i]
	}
	if total <= 0 {
		return nil, 0
	}
	for i := range out {
		out[i] /= total
	}
	return out, total
}

// The projection version is stored on the plan, independent of the V6
// calibration weights. Old records keep their original tier behavior.
const StandbyProjection = 2

// A low delivery count is different from measured poor delivery. To take
// over from an impaired tier, the alternate must have independent quality
// evidence, current pricing and a healthy technical history. The usual
// exposure limits, joint cache floor and Q constraints still apply.
func (s *Snapshot) QualityStandby(l Lane) bool {
	t := s.Rules.Thresholds
	return s.Projection == StandbyProjection && l.Reason == "lower_delivery_tier" &&
		l.Role == "primary" && l.LowSample && !l.Bad && l.Quality == "normal" &&
		(l.QualitySource == "dmit_dual" || l.QualitySource == "dmit_window") &&
		l.Q != nil && *l.Q >= t.Q && l.Cost != nil && s.Revenue != nil && Covers(*l.Cost, *s.Revenue, s.Rules.ReserveBP) &&
		(l.First == nil || *l.First >= t.First) && (l.Final == nil || *l.Final >= t.Final) && l.HasCacheBound()
}

// ProjectQuality preserves the original delivery/economic tier when healthy.
// The Q and cache constraints cannot deepen an existing shortfall. In R each
// model must preserve its signed token contribution to the joint floor.
// No solver runs on a request.
func (s *Snapshot) ProjectQuality(ctx context.Context, base, h []float64) ([]float64, error) {
	if s.Plan == nil || s.Plan.Basis == nil || len(base) != len(s.Lanes) || len(h) != len(base) || len(s.Rules.Limits.Caps) != 4 || s.Scale <= 0 {
		return nil, ErrNoPlan
	}
	metrics, ok := s.MetricsFor(base)
	if !ok {
		return nil, ErrNoPlan
	}
	z, retained := qualityTarget(base, h)
	impaired := s.Projection == StandbyProjection
	for i, x := range h {
		if !between(x, 100) {
			return nil, ErrNoPlan
		}
		if base[i] > 0 && x == 100 {
			impaired = false
		}
	}
	if !impaired && z != nil && slices.EqualFunc(base, z, func(a, b float64) bool { return math.Abs(a-b) < 1e-12 }) {
		return slices.Clone(base), nil
	}
	in := Input{Group: s.Pool, Rules: &s.Rules}
	if s.Revenue != nil {
		price := float64(*s.Revenue) / float64(s.Scale)
		in.Price = &price
	}
	for i, l := range s.Lanes {
		a := Account{ID: strconv.Itoa(l.ID), State: "down", Source: l.Source, S: s.Rules.Thresholds.First, Tokens: l.Tokens, New: l.New, Bad: l.Bad}
		if l.Role == "primary" && l.Cost != nil && l.Q != nil && l.HasCacheBound() && s.Revenue != nil && *l.Cost <= *s.Revenue &&
			(base[i] > 0 || l.Reason == "zero_target" || l.Reason == "eligible" || l.Reason == "recheck" ||
				impaired && h[i] == 100 && s.QualityStandby(l)) {
			a.State, a.Q, a.Cache, a.Cost = "normal", *l.Q, l.CacheBound(), float64(*l.Cost)/float64(s.Scale)
			a.NoReserve = !Covers(*l.Cost, *s.Revenue, s.Rules.ReserveBP)
			if !l.LowSample {
				a.Final = l.Final
				if l.First != nil {
					a.S = *l.First
				}
			}
			if l.Quality == "once" {
				a.State = "once"
			}
		}
		in.Accounts = append(in.Accounts, a)
	}
	p := problem{geometry: geometry{ctx: ctx}, input: in, rules: s.Rules, out: Result{Notes: make([][]string, len(base))}}
	if err := p.validate(); err != nil {
		return nil, err
	}
	allowed := p.normalSet()
	healthy := false
	for i := range allowed {
		allowed[i] = allowed[i] && h[i] > 0
		healthy = healthy || allowed[i] && h[i] == 100
	}
	if impaired && !healthy {
		for i, l := range s.Lanes {
			if h[i] == 100 && s.QualityStandby(l) {
				allowed[i] = true
			}
		}
	}
	poly := p.bounded(allowed, true)
	poly = p.lower(poly, p.q, min(metrics.Q, s.Rules.Thresholds.Q))
	floor, balance := min(metrics.Cache, s.Rules.Thresholds.Cache), 0.
	if s.Pool == Rapid {
		if s.Plan.CachePlan == nil || s.Plan.Projected == nil {
			return nil, ErrNoPlan
		}
		floor = min(*s.Plan.CachePlan, *s.Plan.Projected)
		balance = dot(p.cachePlane(floor), base)
	}
	poly = p.lower(poly, p.cachePlane(floor), balance)
	if impaired && retained > 0 && len(poly.vertices) > 0 {
		// Only the aggregate mass left after the single b*H calculation is
		// retained by the impaired tier, to the extent feasible. Give the
		// residual to eligible full-weight alternatives. Never trade through
		// an existing cache, exposure or quality floor to meet this bound.
		reduced := make(vector, len(h))
		for i, x := range h {
			if x < 100 {
				reduced[i] = 1
			}
		}
		minimum := 1.
		for _, v := range poly.vertices {
			minimum = min(minimum, dot(reduced, v))
		}
		poly = p.clip(poly, reduced, max(minimum, retained))
	}
	if !p.ok() {
		return nil, p.err
	}
	if len(poly.vertices) == 0 {
		return nil, ErrNoPlan
	}
	if z == nil {
		// All former winners stopped. Search the surviving feasible vertices
		// for the cheapest mix, including previously zero-target candidates.
		z = poly.vertices[0]
		for _, v := range poly.vertices[1:] {
			if dot(v, p.price) < dot(z, p.price) {
				z = v
			}
		}
	}
	shares, _, err := p.project(poly.vertices, z)
	if err != nil {
		return nil, err
	}
	p.out.Shares = shares
	if err := p.check(allowed); err != nil {
		return nil, err
	}
	return shares, nil
}
