package pools

import (
	"context"
	_ "embed"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/QuantumNous/new-api/common"
)

// Only inputs are embedded in the application. Golden expected outputs live
// under testdata and cannot participate in planning.
//
//go:embed scenarios.json
var scenarioInputs []byte

type Example struct {
	Code   string    `json:"code"`
	Input  Input     `json:"input"`
	Survey []float64 `json:"survey,omitempty"`
}

func Examples(group string) []Example {
	var examples []Example
	if common.Unmarshal(scenarioInputs, &examples) != nil {
		return nil
	}
	answers := map[string][]float64{"Q1-R": {1, 0, 0}, "Q1-F": {.7, .3, 0}, "Q1-K": {0, .7, .3}, "Q3-K": {.16, .84}, "Q9-K": {.2, .8}, "DEF-F": {.8, .2, 0}, "DEF-K": {0, .8, .2}}
	out := make([]Example, 0, len(examples))
	for _, e := range examples {
		if e.Input.Group != group {
			continue
		}
		e.Survey = answers[e.Code]
		out = append(out, e)
	}
	return out
}

type Simulation struct {
	Plan      *Result  `json:"plan"`
	Auto      *Result  `json:"auto"`
	Decision  string   `json:"decision"`
	Counts    []int    `json:"counts"`
	Users     int      `json:"users"`
	Sessions  int      `json:"sessions"`
	Worst     float64  `json:"worst_exposure_pct"`
	Over      int      `json:"over_limit_users"`
	Overrides int      `json:"overrides"`
	Margin    *float64 `json:"unit_margin"`
	Warnings  []string `json:"warnings"`
	Next      int      `json:"next_index"`
}
type SimulationInput struct {
	Input    Input  `json:"input"`
	Users    int    `json:"users"`
	Sessions int    `json:"sessions"`
	Scenario string `json:"scenario"`
	Before   []int  `json:"before_counts"`
}

// NextIndex applies the same deficit objective to explicit historical counts.
// Prior exposure eligibility must be checked separately for real dispatches.
func NextIndex(target []float64, counts []int) int {
	if len(target) != len(counts) {
		return -1
	}
	total := int64(1)
	for _, n := range counts {
		if n < 0 || n > 1_000_000_000 {
			return -1
		}
		total += int64(n)
	}
	pick := -1
	var best float64
	for i, w := range target {
		d := float64(total)*w - float64(counts[i])
		if w > eps && (pick < 0 || d > best+eps) {
			pick = i
			best = d
		}
	}
	return pick
}
func Simulate(ctx context.Context, request SimulationInput) (Simulation, error) {
	if request.Users == 0 {
		request.Users = 1
	}
	if request.Sessions == 0 {
		request.Sessions = 100
	}
	if request.Users < 1 || request.Users > 50 || request.Sessions < 1 || request.Sessions > 100 || len(request.Input.Accounts) > 200 || !slices.Contains([]string{"", "normal", "outage", "loss", "reserve", "expired", "recovery", "unknown"}, request.Scenario) {
		return Simulation{}, errors.New("invalid_scenario")
	}
	in := request.Input
	if request.Scenario == "loss" {
		in.Price = common.GetPointer(0.)
	}
	if request.Scenario == "unknown" {
		in.Price = nil
	}
	in.Recovering = request.Scenario == "recovery" || in.Recovering
	auto := in
	auto.Fixed = nil
	result, err := Solve(ctx, auto)
	sim := Simulation{Next: -1, Users: request.Users, Sessions: request.Sessions, Counts: make([]int, len(in.Accounts)), Warnings: []string{}}
	if err == nil {
		sim.Auto = &result
	} else if !errors.Is(err, ErrNoPlan) {
		return sim, err
	}
	if in.Fixed != nil {
		fixed, err := Solve(ctx, in)
		if err != nil {
			return sim, err
		}
		sim.Plan = &fixed
	} else {
		sim.Plan = sim.Auto
	}
	now := time.Unix(1_800_000_000, 0)
	policy := Defaults(in.Group)
	if in.Rules != nil {
		policy.Rules = *in.Rules
	}
	p := &Snapshot{Pool: in.Group, Version: 1, ID: "simulation", Rules: policy.Rules, Model: "simulation", ValidUntil: now.Unix() + 600}
	if request.Scenario == "expired" {
		p.ValidUntil = now.Unix()
	}
	if in.Price != nil {
		if *in.Price > float64(MaxMoney)/1e6 {
			return sim, errors.New("invalid_amount")
		}
		p.Revenue = common.GetPointer(int64(*in.Price*1e6 + .5))
	}
	if sim.Plan != nil {
		if len(request.Before) > 0 {
			sim.Next = NextIndex(sim.Plan.Shares, request.Before)
			if sim.Next < 0 {
				return sim, errors.New("invalid_prior_counts")
			}
		}
		if in.Price != nil {
			sim.Margin = common.GetPointer(*in.Price - sim.Plan.Metrics.Cost)
		}
	}
	var ids []int
	for i, a := range in.Accounts {
		if a.Cost > float64(MaxMoney)/1e6 {
			return sim, errors.New("invalid_amount")
		}
		l := Lane{Member: Member{ID: i + 1, Revision: a.ID, Source: a.ID, Role: "primary"}, Cost: common.GetPointer(int64(a.Cost*1e6 + .5)), Q: &a.Q, Cache: &a.Cache, First: &a.S, Final: a.Final, New: a.isNew(), Bad: a.isBad(), Quality: a.State}
		if sim.Plan != nil {
			l.Share = sim.Plan.Shares[i]
		}
		if request.Scenario == "reserve" && i == len(in.Accounts)-1 {
			l.Role = "reserve"
			l.Share = 0
		}
		p.Lanes = append(p.Lanes, l)
		if a.State == "down" || request.Scenario == "outage" && i == 0 || request.Scenario == "reserve" && i != len(in.Accounts)-1 {
			continue
		}
		ids = append(ids, i+1)
	}
	b, s := NewBook(), DefaultSettings()
	histories := make([][]Exposure, request.Users)
	for range request.Sessions {
		if err := ctx.Err(); err != nil {
			return sim, err
		}
		for i := range request.Users {
			user := fmt.Sprint(i)
			r := b.Reserve(p, ids, user, false, s, now)
			if r == nil || r.ID < 1 {
				sim.Decision = "no_route"
				return sim, nil
			}
			e, ok := b.Commit(r, p, r.ID, p.Pool, user, false, s, now)
			if !ok {
				return sim, ErrNoPlan
			}
			sim.Counts[r.ID-1]++
			sim.Decision = r.Decision
			if r.Reason == "exposure_override" {
				sim.Overrides++
			}
			histories[i] = append(histories[i], e)
		}
	}
	for _, h := range histories {
		var m meter
		violation := false
		for _, e := range h {
			if !m.permits(e, p.Rules.Limits, true) {
				violation = true
			}
			m.count(e)
			m.n++
			m.lastWeak = e.Q < 99
		}
		if violation {
			sim.Over++
		}
		sim.Worst = max(sim.Worst, float64(m.weak[3])*100/float64(m.n))
	}
	return sim, nil
}
