package pools

import (
	"errors"
	"math"
	"slices"
)

var ErrInvalidProfile = errors.New("invalid_profile")

// Unset is the historical optimizer. Presets operate on its feasible
// solution; they never rescale model prices or the underlying V6 table.
const (
	Original       = "original"
	Conservative   = "conservative"
	Balanced       = "balanced"
	Aggressive     = "aggressive"
	InheritProfile = "inherit"
)

type AllocationWeights struct {
	Quality    int `json:"quality"`
	Calibrated int `json:"calibrated"`
	Economy    int `json:"economy"`
}

func ProfileWeights(name string) (AllocationWeights, bool) {
	switch name {
	case Original, "":
		return AllocationWeights{0, 100, 0}, true
	case Conservative:
		return AllocationWeights{70, 20, 10}, true
	case Balanced:
		return AllocationWeights{35, 40, 25}, true
	case Aggressive:
		return AllocationWeights{10, 20, 70}, true
	}
	return AllocationWeights{}, false
}

func (c Config) DefaultProfile() string {
	if c.Profile == "" {
		return Original
	}
	return c.Profile
}

func (c Config) SelectedProfile(name string) string {
	if selected := c.Models[name].Profile; selected != "" {
		return selected
	}
	return c.DefaultProfile()
}

// These vectors are aligned with the actual solver input, including excluded
// positions. The latter stay at zero in every intermediate and final mix.
type AllocationBasis struct {
	Quality    []float64 `json:"quality"`
	Calibrated []float64 `json:"calibrated"`
	Economy    []float64 `json:"economy"`
	Fallback   bool      `json:"fallback"`
	// Blocked explains why a lane cannot be used on its own. It can still
	// have a calibrated share in a feasible multi-channel allocation.
	Blocked []string `json:"blocked"`
}

func (a *AllocationBasis) SharesFor(name string) []float64 {
	w, ok := ProfileWeights(name)
	if a == nil || !ok || len(a.Calibrated) == 0 || len(a.Quality) != len(a.Calibrated) || len(a.Economy) != len(a.Calibrated) {
		return nil
	}
	if w.Calibrated == 100 || a.Fallback {
		return slices.Clone(a.Calibrated)
	}
	out := make([]float64, len(a.Calibrated))
	for i, v := range a.Calibrated {
		out[i] = (float64(w.Quality)*a.Quality[i] + float64(w.Calibrated)*v + float64(w.Economy)*a.Economy[i]) / 100
	}
	return out
}

// A complete one-lane allocation is a valid endpoint only if it satisfies
// the financial, health, new-account, exposure and performance constraints.
// For Rapid, preserve its contribution to the joint cache floor in token
// units. This also keeps the joint floor safe for mixed per-model presets.
func (p *problem) allocateProfile(allowed []bool, jointTarget, jointCache float64) error {
	name := p.input.Profile
	if name == "" || p.input.Fixed != nil {
		return nil
	}
	if _, ok := ProfileWeights(name); !ok {
		return ErrInvalidProfile
	}
	base := p.out.Shares
	metrics := stats(p.input.Accounts, base)
	rules := p.rules
	qFloor := math.Min(rules.Thresholds.Q, metrics.Q)
	cacheFloor := math.Min(rules.Thresholds.Cache, metrics.Cache)
	balance := 0.
	if p.input.Group == Rapid {
		if jointTarget >= 0 {
			cacheFloor = math.Min(jointTarget, jointCache)
			balance = dot(p.cachePlane(cacheFloor), base)
		} else if p.out.CachePlan != nil {
			cacheFloor = math.Min(metrics.Cache, *p.out.CachePlan)
		}
	}
	var eligible []int
	maxQ, cheapest := 0., math.Inf(1)
	blocked := make([]string, len(base))
	for i, channel := range p.input.Accounts {
		switch {
		case !allowed[i]:
			// The solver notes or the original lane reason provide the cause.
			continue
		case channel.isBad():
			blocked[i] = "quality_hold"
		case channel.State == "once":
			blocked[i] = "once"
		case channel.isNew() && (channel.State != "normal" || rules.Limits.New < 100):
			blocked[i] = "new"
		case channel.State != "normal":
			blocked[i] = "unavailable"
		case channel.NoReserve || p.input.Price != nil && channel.Cost*(1+float64(rules.ReserveBP)/10000) > *p.input.Price+1e-12:
			blocked[i] = "thin"
		case channel.S+eps < rules.Thresholds.First:
			blocked[i] = "first_below_target"
		case channel.Final != nil && *channel.Final+eps < rules.Thresholds.Final:
			blocked[i] = "lower_delivery_tier"
		case channel.Q+eps < qFloor:
			blocked[i] = "below_quality_floor"
		case p.input.Group == Official && channel.Q < 99:
			blocked[i] = "exposure_cap"
		case (channel.Cache-cacheFloor)*channel.volume()+eps < balance:
			blocked[i] = "insufficient_cache"
		}
		if blocked[i] != "" {
			continue
		}
		eligible = append(eligible, i)
		maxQ = max(maxQ, channel.Q)
		cheapest = min(cheapest, channel.Cost)
	}
	a := &AllocationBasis{Blocked: blocked, Calibrated: slices.Clone(base), Quality: make(vector, len(base)), Economy: make(vector, len(base))}
	if len(eligible) == 0 {
		a.Fallback = true
		copy(a.Quality, base)
		copy(a.Economy, base)
	} else {
		// Group the best one-percentage-point quality tier by upstream source.
		// Unknown sources share a bucket so aliases cannot manufacture diversity.
		size := map[string]int{}
		lowCount := 0
		for _, i := range eligible {
			ch := p.input.Accounts[i]
			if ch.Q+1+eps >= maxQ {
				size[ch.Source]++
			}
			if ch.Cost <= cheapest+1e-11 {
				lowCount++
			}
		}
		for _, i := range eligible {
			ch := p.input.Accounts[i]
			if ch.Q+1+eps >= maxQ {
				a.Quality[i] = 1 / float64(len(size)*size[ch.Source])
			}
			if ch.Cost <= cheapest+1e-11 {
				a.Economy[i] = 1 / float64(lowCount)
			}
		}
	}
	p.out.Basis = a
	p.out.Profile = name
	p.out.Shares = a.SharesFor(name)
	return nil
}

// MetricsFor computes a comparison using the same per-lane token volumes as
// the solver. It never touches reservations or the running allocation book.
func (s *Snapshot) MetricsFor(shares []float64) (Metrics, bool) {
	if len(shares) == 0 || len(shares) != len(s.Lanes) || s.Scale <= 0 {
		return Metrics{}, false
	}
	accounts := make([]Account, len(shares))
	sum := 0.
	for i, l := range s.Lanes {
		x := shares[i]
		if !between(x, 1+eps) {
			return Metrics{}, false
		}
		if x <= 0 {
			continue
		}
		if l.Cost == nil || l.Q == nil || !l.HasCacheBound() {
			return Metrics{}, false
		}
		a := Account{Cost: float64(*l.Cost) / float64(s.Scale), Q: *l.Q, Cache: l.CacheBound(), New: l.New, Bad: l.Bad, Tokens: l.Tokens, S: s.Rules.Thresholds.First}
		if !l.LowSample {
			a.Final = l.Final
			if l.First != nil {
				a.S = *l.First
			}
		}
		accounts[i] = a
		sum += x
	}
	if math.Abs(sum-1) > 1e-7 {
		return Metrics{}, false
	}
	return stats(accounts, shares), true
}
