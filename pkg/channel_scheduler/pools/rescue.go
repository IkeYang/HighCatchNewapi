package pools

import (
	"cmp"
	"math"
	"time"
)

// All comparisons for financial eligibility use integer micros, including
// the ceiling on the reserve. Split quotient and remainder avoid overflow.
func Covers(cost, revenue int64, reserveBP int) bool {
	if cost < 0 || cost > MaxMoney || revenue < cost || revenue > MaxMoney || reserveBP < 0 || reserveBP > 10000 {
		return false
	}
	bp := int64(reserveBP)
	return revenue-cost >= cost/10000*bp+(cost%10000*bp+9999)/10000
}

type option struct {
	l             Lane
	tier, finance int
	safe, suspect bool
	exposure      Exposure
}

func newOption(p *Snapshot, l Lane, now time.Time) option {
	o := option{l: l}
	t := p.Rules.Thresholds
	if l.Final == nil || l.LowSample {
		o.tier = 1
	} else if *l.Final < t.Final {
		o.tier = 2
	}
	if l.CostUntil > 0 && l.CostUntil <= now.Unix() {
		o.l.Cost = nil
		o.l.Bound = nil
	}
	if l.QualityUntil > 0 && l.QualityUntil <= now.Unix() {
		o.l.Q = nil
	}
	switch {
	case p.Revenue == nil || p.RevenueUntil > 0 && p.RevenueUntil <= now.Unix() || o.l.Cost == nil:
		o.finance = 2
	case *o.l.Cost > *p.Revenue:
		o.finance = 3
	case !Covers(*o.l.Cost, *p.Revenue, p.Rules.ReserveBP):
		o.finance = 1
	}
	return o
}
func bestEconomics(options []option, tier int) int {
	best := 4
	for _, o := range options {
		if o.tier == tier {
			best = min(best, o.finance)
		}
	}
	return best
}
func renormalizedAllowed(options []option, total float64, p *Snapshot) bool {
	if total < eps {
		return false
	}
	var n, b float64
	var weak [4]float64
	for _, o := range options {
		amount := o.l.Share / total * 100
		if o.exposure.New {
			n += amount
		}
		if o.exposure.Bad {
			b += amount
		}
		for i, t := range cuts {
			if o.exposure.Q < t {
				weak[i] += amount
			}
		}
	}
	l := p.Rules.Limits
	if n > l.New+1e-6 || b > l.Bad+1e-6 {
		return false
	}
	if p.Pool == Official {
		for i, x := range weak {
			if x > l.Caps[i]+1e-6 {
				return false
			}
		}
	}
	return true
}

func riskRank(o option) int {
	switch {
	case o.l.Bad:
		return 4
	case o.l.Q == nil:
		return 3
	case o.l.New:
		return 2
	case o.l.Quality == "once":
		return 1
	default:
		return 0
	}
}
func knownCost(n *int64) int64 {
	if n == nil {
		return math.MaxInt64
	}
	return *n
}
func distance(x *float64, t float64) float64 {
	if x == nil {
		return math.Inf(1)
	}
	return max(0, t-*x)
}
func economicsOrder(p *Snapshot, a, b option, level int) int {
	ca, cb := knownCost(a.l.Cost), knownCost(b.l.Cost)
	if level == 3 && ca != cb {
		return cmp.Compare(ca, cb)
	}
	if level == 2 {
		if d := cmp.Compare(knownCost(a.l.Bound), knownCost(b.l.Bound)); d != 0 {
			return d
		}
		if ca != cb {
			return cmp.Compare(ca, cb)
		}
	}
	if a.suspect != b.suspect {
		if a.suspect {
			return 1
		}
		return -1
	}
	if (a.l.Source == "unknown") != (b.l.Source == "unknown") {
		if a.l.Source == "unknown" {
			return 1
		}
		return -1
	}
	if a.safe != b.safe {
		if a.safe {
			return -1
		}
		return 1
	}
	if d := cmp.Compare(riskRank(a), riskRank(b)); d != 0 {
		return d
	}
	t := p.Rules.Thresholds
	if p.Pool == Official {
		t.Q, t.Cache = 100, 100
	}
	q := cmp.Compare(distance(a.l.Q, t.Q), distance(b.l.Q, t.Q))
	h := cmp.Compare(distance(a.l.Cache, t.Cache), distance(b.l.Cache, t.Cache))
	if p.Pool == Rapid {
		q, h = h, q
	}
	return cmp.Or(q, h, cmp.Compare(ca, cb), cmp.Compare(a.l.ID, b.l.ID))
}

// No retry loop, scheduler calls or optimization. A nil economic choice
// (ID=0) delegates to the original ranking within the already admitted set.
func chooseRescue(p *Snapshot, options []option, tier, level int) (option, string, string) {
	var best option
	for _, o := range options {
		if o.tier != tier {
			continue
		}
		if level == 2 && o.finance == 3 {
			continue
		}
		if level < 2 && o.finance > level {
			continue
		}
		if best.l.ID == 0 || economicsOrder(p, o, best, level) < 0 {
			best = o
		}
	}
	switch level {
	case 3:
		return best, "loss", "minimum_loss"
	case 2:
		if best.l.Cost == nil && best.l.Bound == nil && len(options) > 1 {
			allUnknown := true
			for _, o := range options {
				if o.tier != tier || o.finance != 2 || o.l.Cost != nil {
					allUnknown = false
					break
				}
			}
			if allUnknown {
				return option{}, "unknown", "native_price_unknown"
			}
		}
		return best, "unknown", "unverified_margin"
	case 1:
		return best, "thin", "reserve_not_covered"
	}
	if tier == 2 {
		return best, "relax", "unstable_only"
	}
	if !best.safe {
		return best, "relax", "exposure_override"
	}
	if best.l.Role == "reserve" {
		return best, "relax", "reserve_handover"
	}
	return best, "relax", "plan_unavailable"
}
