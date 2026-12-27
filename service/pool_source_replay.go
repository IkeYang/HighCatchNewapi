package service

import (
	"context"
	"errors"
	"math"
	"slices"
	"strconv"
	"time"

	"github.com/QuantumNous/new-api/common"
	scheduler "github.com/QuantumNous/new-api/pkg/channel_scheduler"
	"github.com/QuantumNous/new-api/pkg/channel_scheduler/pools"
)

// All figures in this response are scenario results. The inputs are SUB
// aggregates, not customer requests, actual procurement invoices or Q events.
type sourceReplay struct {
	Pricing   string             `json:"pricing_basis,omitempty"`
	Model     string             `json:"model"`
	Version   string             `json:"weights_version"`
	Quality   string             `json:"quality_source"`
	Status    string             `json:"status"`
	Sampled   int                `json:"sampled"`
	Failures  int                `json:"upstream_errors"`
	Cache     float64            `json:"observed_cache_pct"`
	Projected *float64           `json:"projected_cache_pct"`
	Goal      float64            `json:"cache_goal_pct"`
	Price     float64            `json:"billed_multiplier"`
	Joint     int                `json:"joint_models"`
	Sequence  []int              `json:"first_ten"`
	Total     int                `json:"simulated_dispatches"`
	Items     []sourceAllocation `json:"items"`
}

type sourceAllocation struct {
	ID        int     `json:"account_id"`
	Count     int     `json:"samples"`
	Failures  int     `json:"upstream_errors"`
	Cache     float64 `json:"cache_pct"`
	Cost      float64 `json:"reference_multiplier"`
	Proxy     bool    `json:"multiplier_only"`
	Share     float64 `json:"share"`
	Allocated int     `json:"allocated"`
}

type replayDemand struct {
	input             pools.Input
	items             []sourceAllocation
	snapshot          *pools.Snapshot
	delivered, failed int
	tokens, cached    int64
	list, billed      float64
}

func (d *replayDemand) add(a sourceAccount, s sourceSample, entry pools.CatalogEntry, member pools.Member) {
	for _, it := range d.items {
		if it.ID == a.ID {
			return
		}
	}
	cost := s.Reference / s.List
	if cost <= 0 || cost > 1000 || s.Billed/s.List > 1000 {
		return
	}
	d.delivered += s.Delivered
	d.failed += s.Failures
	d.tokens += s.Tokens
	d.cached += s.Cached
	d.list += s.List
	d.billed += s.Billed
	cache := 100 * float64(s.Cached) / float64(s.Tokens)
	score := 100 * float64(s.Delivered) / float64(s.Delivered+s.Failures)
	// The temporary Q=100 assumption exists only on this call stack, not in
	// evidence(), the fact table, the planner cache, or the real allocation book.
	acc := pools.Account{ID: strconv.Itoa(entry.ID), Source: member.Source, Q: 100, S: score, Cache: cache, Cost: cost, Tokens: float64(s.Tokens) / float64(s.Delivered), State: "normal"}
	d.input.Accounts = append(d.input.Accounts, acc)
	d.items = append(d.items, sourceAllocation{ID: a.ID, Count: s.Delivered, Failures: s.Failures, Cache: cache, Cost: cost, Proxy: s.MultiplierOnly})
	d.snapshot.Lanes = append(d.snapshot.Lanes, pools.Lane{Member: member, Actual: s.Actual, Q: common.GetPointer(acc.Q), Cache: common.GetPointer(cache), Cost: common.GetPointer(int64(math.Round(cost * 1e6))), First: common.GetPointer(score), LowSample: true, Reason: "eligible"})
}

func replayMember(cfg pools.Config, ch pools.CatalogEntry, name string, native scheduler.Snapshot) (pools.Member, bool) {
	mc := cfg.Policy(name)
	if mc == nil || mc.Strategy != "auto" || cfg.Drained(name, ch.ID) || !ch.Enabled || !ch.Supported || ch.Multi {
		return pools.Member{}, false
	}
	metric, mode := exactPoolMetric(native, ch.ID, ch.Actual(name), name, cfg.Binding.Group)
	if mode == "drain" || mode == "paused" || mode == "zero_weight" || metric != nil && (metric.Health == "open" || metric.Health == "half_open" || metric.SoftState != "" && metric.SoftAdmissionPercent == 0) {
		return pools.Member{}, false
	}
	for _, m := range mc.Members {
		if m.ID == ch.ID && m.Revision == ch.Revision && m.Role == "primary" {
			return m, true
		}
	}
	return pools.Member{}, false
}

func sourceRehearsal(ctx context.Context, name string, cfg pools.Config, v *poolView, raw *sourceSnapshot, plan sourcePlan, native scheduler.Snapshot, now time.Time, ops *operatingInputs) (*sourceReplay, []string, error) {
	models := map[string]*replayDemand{}
	for i, a := range raw.Accounts {
		row := plan.result.Rows[i]
		if row.State != "linked" {
			continue
		}
		ch := v.Catalog[row.Channel]
		for _, s := range a.Samples {
			if s.Delivered < 1 || s.Delivered > 160 || s.Failures < 0 || s.Failures > 40 || s.Tokens < 1 || s.Tokens > 1e15 || s.Cached < 0 || s.Cached > s.Tokens || s.List <= 0 || s.Billed < 0 || s.Reference <= 0 || !slices.Contains(plan.allowed[a.ID], s.Model) || s.Actual != ch.Actual(s.Model) {
				continue
			}
			member, ok := replayMember(cfg, ch, s.Model, native)
			if !ok {
				continue
			}
			if ops != nil {
				if !ops.available[ch.ID][s.Model] {
					continue
				}
				cost := ops.manual.effective(s.Model, member, s.Actual).Cost
				if cost == nil {
					for _, c := range native.Channels {
						if c.ID == ch.ID {
							cost, _, _ = knownRate(c, now.Unix())
							break
						}
					}
				}
				if cost == nil {
					continue
				}
				s.Reference = s.List * *cost
				s.MultiplierOnly = false
			}
			d := models[s.Model]
			if d == nil {
				rules := cfg.Policy(s.Model).Rules
				d = &replayDemand{input: pools.Input{Group: cfg.ID, Profile: cfg.SelectedProfile(s.Model), Rules: &rules}, snapshot: &pools.Snapshot{Pool: cfg.ID, ID: "source-replay", Version: cfg.RoutingVersion, Model: s.Model, Rules: rules, ValidUntil: now.Add(time.Minute).Unix()}}
				models[s.Model] = d
			}
			d.add(a, s, ch, member)
		}
	}
	names := make([]string, 0, len(models))
	for m, d := range models {
		if len(d.items) == 0 {
			continue
		}
		d.input.Price = common.GetPointer(d.billed / d.list)
		if ops != nil {
			price, _, _ := ops.income(cfg.Binding.Group, now.Unix())
			if price == nil {
				continue
			}
			d.input.Price = common.GetPointer(*price / 5)
		}
		d.snapshot.Revenue = common.GetPointer(int64(math.Round(*d.input.Price * 1e6)))
		names = append(names, m)
	}
	slices.Sort(names)
	slices.SortStableFunc(names, func(a, b string) int { return models[b].delivered - models[a].delivered })
	if len(names) == 0 {
		return nil, names, nil
	}
	if name == "" {
		name = names[0]
	}
	if !slices.Contains(names, name) {
		return nil, names, errors.New("sample_unavailable")
	}
	d := models[name]
	replay := &sourceReplay{Model: name, Quality: "assumed_pass", Version: pools.WeightVersion, Status: "unavailable", Items: d.items, Sampled: d.delivered, Failures: d.failed, Cache: 100 * float64(d.cached) / float64(d.tokens), Goal: d.input.Rules.Thresholds.Cache, Price: *d.input.Price, Sequence: []int{}, Joint: 1}
	if ops != nil {
		replay.Pricing = rateUnit
	}
	// A private, short-lived solver and dispatch book: no probes, leases, ledger,
	// customer exposure, incidents, or writes to policy/prediction tables.
	ctx, cancel := context.WithTimeout(ctx, 2200*time.Millisecond)
	defer cancel()
	var result pools.Result
	var err error
	if cfg.ID == pools.Rapid {
		demands := []pools.RapidDemand{{Input: d.input, Starts: float64(d.delivered), Currency: "USD", PriceScale: d.list / float64(d.delivered)}}
		for _, other := range names {
			alt := models[other]
			if other == name || len(demands) >= 12 || !slices.ContainsFunc(alt.input.Accounts, func(a pools.Account) bool { return a.Cost <= *alt.input.Price }) {
				continue
			}
			demands = append(demands, pools.RapidDemand{Input: alt.input, Starts: float64(alt.delivered), Currency: "USD", PriceScale: alt.list / float64(alt.delivered)})
		}
		replay.Joint = len(demands)
		var results []pools.Result
		results, err = pools.SolveRapidJoint(ctx, demands, 0, 0)
		if err == nil {
			result = results[0]
		}
	} else {
		result, err = pools.Solve(ctx, d.input)
	}
	if err != nil {
		if !errors.Is(err, pools.ErrNoPlan) {
			replay.Status = "limited"
		}
		return replay, names, nil
	}
	replay.Status = result.Status
	replay.Projected = common.GetPointer(result.Metrics.Cache)
	p := d.snapshot
	p.Plan = &result
	ids := make([]int, len(d.items))
	for i, share := range result.Shares {
		replay.Items[i].Share = share
		p.Lanes[i].Share = share
		ids[i] = p.Lanes[i].ID
	}
	book := pools.NewBook()
	for range 100 {
		if ctx.Err() != nil {
			replay.Status = "limited"
			break
		}
		reservation := book.Reserve(p, ids, "v7-rehearsal", true, v.Settings, now)
		if reservation == nil || reservation.ID == 0 {
			break
		}
		_, ok := book.Commit(reservation, p, reservation.ID, cfg.ID, "v7-rehearsal", true, v.Settings, now)
		if !ok {
			book.Cancel(reservation)
			break
		}
		idx := slices.Index(ids, reservation.ID)
		replay.Items[idx].Allocated++
		replay.Total++
		if replay.Total <= 10 {
			replay.Sequence = append(replay.Sequence, replay.Items[idx].ID)
		}
	}
	return replay, names, nil
}
