package pools

import (
	"context"
	"crypto/sha256"
	_ "embed"
	"encoding/hex"
	"errors"
	"math"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/QuantumNous/new-api/common"
)

//go:embed v6-weights.json
var weightsJSON []byte
var calibration = sync.OnceValues(func() ([][6]float64, error) {
	sum := sha256.Sum256(weightsJSON)
	invalid := errors.New("invalid_v6_calibration")
	if hex.EncodeToString(sum[:]) != "33fa9efe3625673d33c2050a108724fcfcb199615bedfe17dd38a8e3da8e61e3" {
		return nil, invalid
	}
	var table struct {
		Rows [][6]float64 `json:"rows"`
	}
	if common.Unmarshal(weightsJSON, &table) != nil || len(table.Rows) != 2025 {
		return nil, invalid
	}
	for _, i := range []int{4, 5} {
		total := 0.
		for _, row := range table.Rows {
			total += row[i]
		}
		if math.Abs(total-1) > 1e-8 {
			return nil, invalid
		}
	}
	return table.Rows, nil
})

type Account struct {
	Source string   `json:"source_id,omitempty"`
	ID     string   `json:"id"`
	Cost   float64  `json:"cost"`
	Cache  float64  `json:"cache"`
	Q      float64  `json:"q"`
	S      float64  `json:"s"`
	Final  *float64 `json:"final"`
	State  string   `json:"state"`
	New    bool     `json:"new,omitempty"`
	Bad    bool     `json:"bad,omitempty"`
	Tokens float64  `json:"tokens,omitempty"`
	// Online admission uses integer money comparisons made by the snapshot builder.
	NoReserve bool `json:"-"`
}

func (a Account) isNew() bool { return a.New || a.State == "new" }
func (a Account) isBad() bool { return a.Bad || a.State == "bad" }
func (a Account) volume() float64 {
	if a.Tokens <= 0 {
		return 1
	}
	return a.Tokens
}

type Carry struct {
	Cache      float64 `json:"cache"`
	Tokens     float64 `json:"tokens"`
	NextTokens float64 `json:"nextTokens"`
}

func (c *Carry) Need(target float64) float64 {
	if c == nil {
		return target
	}
	if c.NextTokens == 0 {
		return math.Inf(1)
	}
	return max(0, target+(target-c.Cache)*c.Tokens/c.NextTokens)
}

type Input struct {
	Profile    string    `json:"profile,omitempty"`
	Group      string    `json:"group"`
	Accounts   []Account `json:"accounts"`
	Price      *float64  `json:"price"`
	FastBuffer *float64  `json:"fastBuffer,omitempty"`
	Recovering bool      `json:"recovering,omitempty"`
	Carry      *Carry    `json:"carry,omitempty"`
	Rules      *Rules    `json:"rules,omitempty"`
	Fixed      []float64 `json:"fixed,omitempty"`
}
type Metrics struct {
	Cost       float64    `json:"cost"`
	Q          float64    `json:"q"`
	Cache      float64    `json:"cache"`
	S          float64    `json:"s"`
	Full       *float64   `json:"full"`
	Risk       float64    `json:"risk"`
	Low        float64    `json:"weak_share"`
	New        float64    `json:"new_share"`
	Bad        float64    `json:"bad_share"`
	Thresholds [4]float64 `json:"thresholds"`
}
type Result struct {
	Profile   string           `json:"profile,omitempty"`
	Basis     *AllocationBasis `json:"allocation_basis,omitempty"`
	Status    string           `json:"status"`
	Group     string           `json:"group"`
	Shares    []float64        `json:"shares"`
	Metrics   Metrics          `json:"metrics"`
	Reference []float64        `json:"reference"`
	Gap       float64          `json:"projectionGap"`
	CachePlan *float64         `json:"cachePlan"`
	Projected *float64         `json:"projected"`
	Shortfall float64          `json:"shortfall_pp"`
	Required  *float64         `json:"required_pct"`
	Alerts    []string         `json:"alerts"`
	Notes     [][]string       `json:"notes"`
	Limits    Limits           `json:"limits"`
	Weighted  bool             `json:"token_weighted"`
}

var cuts = [4]float64{95, 97, 98, 99}

func stats(a []Account, x vector) Metrics {
	var m Metrics
	var cacheTokens, volume, full float64
	known := true
	for i, v := range a {
		w := x[i]
		if w == 0 {
			continue
		}
		m.Cost += v.Cost * w
		m.Q += v.Q * w
		m.S += v.S * w
		m.Risk += w * (100 - v.Q) * (100 - v.Q)
		if v.Final == nil {
			known = false
		} else {
			full += w * (*v.Final)
		}
		if v.isNew() {
			m.New += w
		}
		if v.isBad() {
			m.Bad += w
		}
		if v.Q < 99 {
			m.Low += w
		}
		for j, limit := range cuts {
			if v.Q < limit {
				m.Thresholds[j] += w
			}
		}
		cacheTokens += v.Cache * v.volume() * w
		volume += v.volume() * w
	}
	if known {
		m.Full = &full
	}
	if volume > 0 {
		m.Cache = cacheTokens / volume
	}
	return m
}

type problem struct {
	geometry
	input          Input
	rules          Rules
	q, price, risk vector
	out            Result
}

func (s *problem) validate() error {
	in := s.input
	if _, ok := ProfileWeights(in.Profile); !ok {
		return ErrInvalidProfile
	}
	if !ValidPool(in.Group) || len(in.Accounts) == 0 || in.Price != nil && !between(*in.Price, float64(MaxMoney)) || in.FastBuffer != nil && !between(*in.FastBuffer, 20) {
		return errors.New("invalid_plan_input")
	}
	if len(in.Accounts) > 1000 {
		return ErrComplex
	}
	if in.Carry != nil && (!between(in.Carry.Cache, 100) || !between(in.Carry.Tokens, 1e18) || !between(in.Carry.NextTokens, 1e18)) {
		return errors.New("invalid_carry")
	}
	if err := s.rules.Validate(in.Group); err != nil {
		return err
	}
	ids := map[string]bool{}
	for _, a := range in.Accounts {
		id := strings.TrimSpace(a.ID)
		if id == "" || len(id) > 128 || ids[id] || !between(a.Cost, float64(MaxMoney)) || !between(a.S, 100) || !between(a.Cache, 100) || !between(a.Q, 100) || !between(a.Tokens, 1e15) || a.Final != nil && !between(*a.Final, 100) || !slices.Contains([]string{"normal", "once", "bad", "new", "down"}, a.State) {
			return errors.New("invalid_plan_account")
		}
		ids[id] = true
		s.q = append(s.q, a.Q)
		s.price = append(s.price, a.Cost)
		s.risk = append(s.risk, (100-a.Q)*(100-a.Q))
		if a.Tokens > 0 {
			s.out.Weighted = true
		}
	}
	return nil
}
func (s *problem) review(reason string) {
	s.out.Status = "review"
	s.out.Alerts = append(s.out.Alerts, reason)
}
func (s *problem) bounded(allowed []bool, cumulative bool) polytope {
	p := simplex(allowed)
	caps := s.rules.Limits
	a := make(vector, len(allowed))
	b := make(vector, len(allowed))
	for i, x := range s.input.Accounts {
		if x.isNew() {
			a[i] = 1
		}
		if x.isBad() {
			b[i] = 1
		}
	}
	p = s.clip(p, a, caps.New/100)
	p = s.clip(p, b, caps.Bad/100)
	if cumulative && s.input.Group == Official {
		for j, t := range cuts {
			v := make(vector, len(allowed))
			for i, x := range s.q {
				if x < t {
					v[i] = 1
				}
			}
			p = s.clip(p, v, caps.Caps[j]/100)
		}
	}
	return p
}
func (s *problem) normalSet() []bool {
	in := s.input
	t := s.rules.Thresholds
	allowed := make([]bool, len(in.Accounts))
	rank := make([]int, len(allowed))
	best := 3
	for i, a := range in.Accounts {
		if a.State == "down" || a.S == 0 || a.Final != nil && *a.Final == 0 {
			s.out.Notes[i] = append(s.out.Notes[i], "unavailable")
			continue
		}
		if a.Final == nil {
			rank[i] = 1
		} else if *a.Final < t.Final {
			rank[i] = 2
		}
		best = min(best, rank[i])
		allowed[i] = true
	}
	if best == 2 {
		s.review("unstable_delivery")
	}
	for i, x := range in.Accounts {
		if !allowed[i] {
			continue
		}
		reason := ""
		switch {
		case rank[i] != best:
			reason = "lower_delivery_tier"
		case in.Price != nil && x.Cost > *in.Price+1e-12:
			reason = "loss"
		case x.isBad() && in.Group != Flagship:
			reason = "quality_hold"
		case x.State == "once":
			s.out.Notes[i] = append(s.out.Notes[i], "recheck")
		}
		if reason != "" {
			allowed[i] = false
			s.out.Notes[i] = append(s.out.Notes[i], reason)
		}
	}
	for _, reason := range []string{"first_below_target", "thin"} {
		if reason == "thin" && in.Price == nil {
			s.out.Alerts = append(s.out.Alerts, "unknown_revenue")
			continue
		}
		filtered := slices.Clone(allowed)
		for i, a := range in.Accounts {
			if reason == "thin" {
				filtered[i] = allowed[i] && !a.NoReserve && a.Cost*(1+float64(s.rules.ReserveBP)/10000) <= *in.Price+1e-12
			} else {
				filtered[i] = allowed[i] && a.S >= t.First
			}
		}
		if slices.Equal(filtered, allowed) {
			continue
		}
		if !slices.Contains(filtered, true) {
			s.review(reason)
			continue
		}
		if len(s.bounded(filtered, true).vertices) == 0 && len(s.bounded(allowed, true).vertices) > 0 {
			s.review("preserve_risk_limit")
			continue
		}
		for i, yes := range allowed {
			if yes && !filtered[i] {
				s.out.Notes[i] = append(s.out.Notes[i], reason)
			}
		}
		allowed = filtered
	}
	return allowed
}

func (s *problem) cachePlane(target float64) vector {
	v := make(vector, len(s.input.Accounts))
	for i, a := range s.input.Accounts {
		v[i] = (a.Cache - target) * a.volume()
	}
	return v
}
func (s *problem) cacheFrontier(p polytope, target float64) polytope {
	next := s.lower(p, s.cachePlane(target), 0)
	if len(next.vertices) > 0 || s.err != nil {
		return next
	}
	// The maximum ratio of two linear forms with a positive denominator
	// occurs at a vertex. Never maximize the unnormalised token difference.
	best := math.Inf(-1)
	for _, x := range p.vertices {
		best = max(best, stats(s.input.Accounts, x).Cache)
	}
	return s.lower(p, s.cachePlane(best), 0)
}
func (s *problem) guards(p polytope) polytope {
	if s.input.Group == Flagship {
		p = s.frontier(p, s.q, s.rules.Thresholds.Q)
	}
	return s.cacheFrontier(p, s.rules.Thresholds.Cache)
}

func (s *problem) rapid(p polytope) error {
	in, t := s.input, s.rules.Thresholds
	if in.Carry != nil && in.Carry.NextTokens == 0 {
		return errors.New("no_adjustable_input")
	}
	buf := t.Buffer
	if in.Recovering {
		buf = t.RecoveryBuffer
	}
	if in.FastBuffer != nil {
		buf = *in.FastBuffer
	}
	need, want := in.Carry.Need(t.Cache), in.Carry.Need(t.Cache+buf)
	if math.IsInf(want, 0) || math.IsNaN(want) {
		return ErrPrecision
	}
	s.out.Required = &want
	chosen := s.lower(s.lower(p, s.cachePlane(want), 0), s.q, t.Q)
	s.out.CachePlan = &want
	if len(chosen.vertices) == 0 {
		s.out.CachePlan = &need
		chosen = s.frontier(s.cacheFrontier(p, need), s.q, t.Q)
		if buf > eps {
			s.out.Alerts = append(s.out.Alerts, "buffer_unreachable")
		}
	}
	if s.err != nil {
		return s.err
	}
	if len(chosen.vertices) == 0 {
		return ErrNoPlan
	}
	cost, risk := math.Inf(1), math.Inf(1)
	for _, x := range chosen.vertices {
		cost = min(cost, dot(s.price, x))
	}
	for _, x := range chosen.vertices {
		if dot(s.price, x) <= cost+1e-11 {
			risk = min(risk, dot(s.risk, x))
		}
	}
	var ties []vector
	for _, x := range chosen.vertices {
		if dot(s.price, x) <= cost+1e-11 && dot(s.risk, x) <= risk+eps {
			ties = append(ties, x)
		}
	}
	if len(ties) == 0 {
		return ErrPrecision
	}
	weights := make(vector, len(ties))
	for i := range weights {
		weights[i] = 1 / float64(len(weights))
	}
	s.out.Shares = mixture(ties, weights)
	return nil
}

func (s *problem) vote(p polytope) (vector, error) {
	rows, err := calibration()
	if err != nil {
		return nil, err
	}
	var pts []vector
	for _, hc := range s.split(p, s.cachePlane(90), 0) {
		for _, cell := range s.split(hc, s.q, 99) {
			pts = append(pts, cell.vertices...)
		}
	}
	if s.err != nil {
		return nil, s.err
	}
	v := canonical(pts)
	if len(v) == 0 {
		return nil, ErrNoPlan
	}
	w := s.rules.Weights
	type point struct {
		cost, q, h float64
		qi, hi     int
	}
	scores := make([]point, len(v))
	for i, x := range v {
		m := stats(s.input.Accounts, x)
		z := point{-w.Cost * m.Cost, w.Quality * (m.Q - 99), w.Cache * (m.Cache - 90), 1, 3}
		if z.q < 0 {
			z.qi = 0
		}
		if z.h < 0 {
			z.hi = 2
		}
		scores[i] = z
	}
	column := 4
	if s.input.Group == Official {
		column = 5
	}
	votes, values := make(vector, len(v)), make(vector, len(v))
	for idx, row := range rows {
		if idx%16 == 0 && !s.ok() {
			return nil, s.err
		}
		if row[column] == 0 {
			continue
		}
		high := math.Inf(-1)
		for i, z := range scores {
			values[i] = z.cost + z.q*row[z.qi] + z.h*row[z.hi]
			high = max(high, values[i])
		}
		n := 0
		for _, x := range values {
			if x >= high-1e-8 {
				n++
			}
		}
		if n == 0 {
			return nil, ErrPrecision
		}
		for i, x := range values {
			if x >= high-1e-8 {
				votes[i] += row[column] / float64(n)
			}
		}
	}
	return mixture(v, votes), nil
}

func (s *problem) preference(allowed []bool, final polytope) error {
	ref := s.bounded(allowed, false)
	if len(ref.vertices) == 0 {
		ref = final
	}
	r, err := s.vote(s.guards(ref))
	if err != nil {
		return err
	}
	s.out.Reference = r
	final = s.guards(final)
	idle := make(vector, len(r))
	z := slices.Clone(r)
	for i, val := range r {
		if val < eps {
			idle[i] = 1
		}
		z[i] -= s.rules.Weights.Risk * s.risk[i]
	}
	active := s.clip(final, idle, 0)
	if len(active.vertices) > 0 {
		final = active
	}
	if s.err != nil {
		return s.err
	}
	s.out.Shares, s.out.Gap, err = s.project(final.vertices, z)
	t := s.rules.Thresholds.Cache
	s.out.CachePlan = &t
	return err
}

func (s *problem) check(allowed []bool) error {
	x := s.out.Shares
	if len(x) != len(allowed) {
		return ErrNoPlan
	}
	total := 0.
	for i, v := range x {
		if !between(v, 1+1e-9) || v > eps && !allowed[i] {
			return ErrNoPlan
		}
		total += v
	}
	if math.Abs(total-1) > 1e-7 {
		return ErrPrecision
	}
	m := stats(s.input.Accounts, x)
	s.out.Metrics = m
	l, t := s.rules.Limits, s.rules.Thresholds
	if m.New*100 > l.New+1e-6 || m.Bad*100 > l.Bad+1e-6 {
		return ErrNoPlan
	}
	if s.input.Group == Official {
		for j, share := range m.Thresholds {
			if share*100 > l.Caps[j]+1e-6 {
				return ErrNoPlan
			}
		}
	}
	need := t.Cache
	if s.input.Group == Rapid {
		need = s.input.Carry.Need(need)
		if c := s.input.Carry; c != nil {
			if c.NextTokens <= 0 {
				return errors.New("no_adjustable_input")
			}
			projected := (c.Cache*c.Tokens + m.Cache*c.NextTokens) / (c.Tokens + c.NextTokens)
			s.out.Projected = &projected
		}
	}
	if m.Cache < need-1e-6 {
		s.out.Shortfall = need - m.Cache
		s.review("cache_shortfall")
	} else if m.Cache < t.Ideal-1e-6 {
		s.out.Alerts = append(s.out.Alerts, "below_ideal_cache")
	}
	if m.Q < t.Q-1e-6 {
		if s.input.Group == Official {
			s.out.Alerts = append(s.out.Alerts, "below_quality_goal")
		} else {
			s.review("quality_shortfall")
		}
	}
	if m.New > eps {
		s.out.Alerts = append(s.out.Alerts, "low_sample")
	}
	return s.err
}

// Solve is shared by online snapshots, previews and offline replay. It is
// never called on the relay path. Errors never include a partial solution.
func Solve(ctx context.Context, input Input) (Result, error) {
	ctx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	rules := Defaults(input.Group).Rules
	if input.Rules != nil {
		rules = *input.Rules
	}
	p := problem{geometry: geometry{ctx: ctx}, input: input, rules: rules, out: Result{Group: input.Group, Status: "advice", Limits: rules.Limits, Alerts: []string{}, Notes: make([][]string, len(input.Accounts))}}
	if err := p.validate(); err != nil {
		return Result{}, err
	}
	allowed := p.normalSet()
	poly := p.bounded(allowed, true)
	if !p.ok() {
		return Result{}, p.err
	}
	if len(poly.vertices) == 0 {
		return Result{}, ErrNoPlan
	}
	var err error
	switch {
	case input.Fixed != nil:
		p.out.Shares = slices.Clone(input.Fixed)
		target := rules.Thresholds.Cache
		p.out.CachePlan = &target
	case input.Group == Rapid:
		err = p.rapid(poly)
	default:
		err = p.preference(allowed, poly)
	}
	if err != nil {
		return Result{}, err
	}
	if err = p.allocateProfile(allowed, -1, 0); err != nil {
		return Result{}, err
	}
	if err = p.check(allowed); err != nil {
		return Result{}, err
	}
	if !p.ok() {
		return Result{}, p.err
	}
	return p.out, nil
}
