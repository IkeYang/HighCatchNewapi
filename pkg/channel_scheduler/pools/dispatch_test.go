package pools

import (
	"fmt"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

var instant = time.Unix(1_800_000_000, 0)

func ptr[T any](v T) *T { return &v }
func testPlan(group string, shares ...float64) *Snapshot {
	p := &Snapshot{ID: "stable", Pool: group, Model: "text", Version: 1, Rules: Defaults(group).Rules, ValidUntil: instant.Add(time.Hour).Unix(), Revenue: ptr(int64(250000))}
	for i, x := range shares {
		p.Lanes = append(p.Lanes, Lane{Member: Member{ID: i + 1, Revision: fmt.Sprint("r", i+1), Role: "primary", Source: fmt.Sprint("source", i+1)}, Share: x, Cost: ptr(int64(80000 + i*50000)), Cache: ptr(90.), Q: ptr(99.9), First: ptr(99.9), Final: ptr(99.97)})
	}
	return p
}
func TestPlacementsAndReserve(t *testing.T) {
	for _, tc := range []struct {
		name     string
		target   []float64
		expected []int
	}{
		{"fixed", []float64{.7, .3, 0}, []int{70, 30, 0}},
		{"calibrated", []float64{.5807376, .3913074, .027955}, []int{58, 39, 3}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p := testPlan(Flagship, tc.target...)
			if tc.name == "fixed" {
				p.Lanes[2].Role = "reserve"
			}
			b, s := NewBook(), DefaultSettings()
			counts := make([]int, 3)
			for i := range 100 {
				if i == 30 {
					tmp := b.Reserve(p, []int{3, 2, 1}, "u", false, s, instant)
					b.Cancel(tmp)
					b.Cancel(tmp)
				}
				res := b.Reserve(p, []int{3, 2, 1}, "u", false, s, instant)
				require.True(t, res.Normal)
				counts[res.ID-1]++
				_, ok := b.Commit(res, p, res.ID, p.Pool, "u", false, s, instant)
				require.True(t, ok)
				_, ok = b.Commit(res, p, res.ID, p.Pool, "u", false, s, instant)
				require.False(t, ok)
			}
			assert.Equal(t, tc.expected, counts)
			if tc.name == "fixed" {
				r := b.Reserve(p, []int{3}, "u", false, s, instant)
				assert.Equal(t, 3, r.ID)
				assert.False(t, r.Normal)
				assert.Equal(t, "relax", r.Decision)
				b.Cancel(r)
				r = b.Reserve(p, []int{1, 2, 3}, "u", false, s, instant)
				assert.Equal(t, 1, r.ID)
				b.Cancel(r)
			}
			assert.Zero(t, b.Pending())
		})
	}
}
func TestKConcurrentLimitAndRestart(t *testing.T) {
	p := testPlan(Official, .05, .95)
	p.Lanes[0].Q = ptr(95.)
	b, s := NewBook(), DefaultSettings()
	var committed []Exposure
	for i := 1; i < 20; i++ {
		r := b.Reserve(p, []int{1, 2}, "one", false, s, instant)
		require.Equal(t, 2, r.ID, "placement %d", i)
		if i == 19 {
			weak := b.Reserve(p, []int{1, 2}, "one", false, s, instant)
			require.Equal(t, 2, weak.ID, "a pending strong dispatch is not a denominator")
			b.Cancel(weak)
		}
		e, ok := b.Commit(r, p, r.ID, p.Pool, "one", false, s, instant)
		require.True(t, ok)
		committed = append(committed, e)
	}
	var wg sync.WaitGroup
	pending := make([]*Reservation, 24)
	for i := range pending {
		wg.Go(func() { pending[i] = b.Reserve(p, []int{1, 2}, "one", false, s, instant) })
	}
	wg.Wait()
	weak := 0
	for _, r := range pending {
		if r.ID == 1 {
			weak++
			e, ok := b.Commit(r, p, r.ID, p.Pool, "one", false, s, instant)
			require.True(t, ok)
			committed = append(committed, e)
		} else {
			b.Cancel(r)
		}
	}
	require.Equal(t, 1, weak)
	b = NewBook()
	b.Restore(committed, s, instant)
	b.Restore(committed, s, instant)
	p.Model = "second-model"
	p.Version++
	p.Lanes[0].Q = ptr(98.8)
	p.Lanes[0].Share = .3
	p.Lanes[1].Share = .7
	r := b.Reserve(p, []int{1, 2}, "one", false, s, instant)
	assert.Equal(t, 2, r.ID)
	b.Cancel(r)
	for range 4 {
		r = b.Reserve(p, []int{1, 2}, "one", false, s, instant)
		if r.ID == 1 {
			break
		}
		_, ok := b.Commit(r, p, r.ID, p.Pool, "one", false, s, instant)
		require.True(t, ok)
	}
	require.Equal(t, 1, r.ID)
	later := instant.Add(31 * 24 * time.Hour)
	p.ValidUntil = later.Add(time.Minute).Unix()
	_, ok := b.Commit(r, p, r.ID, p.Pool, "one", false, s, later)
	assert.False(t, ok)
	b.Cancel(r)
	assert.Zero(t, b.Pending())
}
func TestExposureWindowUsesPostEvictionCount(t *testing.T) {
	p := testPlan(Official, .05, .95)
	p.Lanes[0].Q = ptr(95.)
	b, s := NewBook(), DefaultSettings()
	s.Window = 20
	var ev []Exposure
	for i := range 20 {
		e := exposureOf(p, 2, Official, "u", false, instant)
		if i == 0 {
			e.Q = 95
		}
		e.Seq = uint64(i + 1)
		ev = append(ev, e)
	}
	// The final page may contain an earlier dispatch, and a retry can
	// redeliver a committed page. Both windows must retain sequence order.
	b.Restore(ev[10:], s, instant)
	b.Restore(ev[:10], s, instant)
	b.Restore(ev[5:15], s, instant)
	assert.Equal(t, ev, b.history[population{pool: Official}])
	assert.Equal(t, ev, b.history[population{pool: Official, user: "u"}])
	weak := exposureOf(p, 1, Official, "u", false, instant)
	all, one := b.counts(Official, "u", false, s, instant, nil)
	assert.True(t, all.permits(weak, p.Rules.Limits, false))
	assert.True(t, one.permits(weak, p.Rules.Limits, true))
}
func TestSourceFailoverAndFinancialPriority(t *testing.T) {
	p := testPlan(Flagship, .7, .3, 0)
	s, b := DefaultSettings(), NewBook()
	p.Lanes[0].Source = "X"
	p.Lanes[1].Source = "X"
	p.Lanes[2].Role = "reserve"
	b.Observe(p, 1, "failure", "upstream", "timeout", instant)
	pick := func(ids []int, want int, decision string) {
		t.Helper()
		r := b.Reserve(p, ids, "u", false, s, instant)
		require.NotNil(t, r)
		assert.Equal(t, want, r.ID)
		assert.Equal(t, decision, r.Decision)
		b.Cancel(r)
	}
	ids := []int{1, 2, 3}
	pick(ids, 1, "normal")
	b.Observe(p, 2, "failure", "upstream", "timeout", instant)
	pick(ids, 3, "relax")
	pick([]int{1, 2}, 1, "normal")
	b.Observe(p, 1, "success", "none", "completed", instant)
	p.ValidUntil = instant.Unix()
	p.Revenue = ptr(int64(150000))
	p.Lanes[0].Cost = ptr(int64(160000))
	p.Lanes[1].Cost = ptr(int64(200000))
	p.Lanes[2].Cost = ptr(int64(140000))
	pick(ids, 3, "relax")
	p.Lanes[2].Final = ptr(95.)
	r := b.Reserve(p, ids, "u", false, s, instant)
	require.Equal(t, 1, r.ID)
	assert.Equal(t, "loss", r.Decision)
	assert.Equal(t, int64(10000), r.EstimatedLoss)
	b.Cancel(r)
	p.Revenue = nil
	pick(ids, 1, "unknown")
	p.Revenue = ptr(int64(150000))
	p.Lanes[0].Cost = ptr(int64(149000))
	pick(ids, 1, "thin")
	p.Lanes[1].Cost = ptr(int64(115000))
	pick(ids, 2, "relax")
}
func TestMonotoneRollout(t *testing.T) {
	for _, user := range []string{"00000000", "000003e7", "ffffffff", "22220000"} {
		var steps []bool
		for _, bp := range []int{0, 500, 2000, 5000, 10000} {
			steps = append(steps, InRollout(user, Mode{RolloutBP: bp}))
		}
		assert.False(t, steps[0])
		assert.True(t, steps[4])
		assert.False(t, slices.Contains(steps[slices.Index(steps, true):], false))
	}
}

func TestRefreshBeforeDispatchPreservesSafeReservation(t *testing.T) {
	b, s := NewBook(), DefaultSettings()
	plan := testPlan(Flagship, .7, .3)
	r := b.Reserve(plan, []int{1, 2}, "one", false, s, instant)
	require.True(t, r.Normal)
	plan.ID = "refreshed"
	_, ok := b.Commit(r, plan, r.ID, plan.Pool, "one", false, s, instant)
	require.True(t, ok, "a new snapshot ID alone does not invalidate a safe in-flight placement")
	r = b.Reserve(plan, []int{1, 2}, "one", false, s, instant)
	plan.Lanes[r.ID-1].Revision = "rotated"
	_, ok = b.Commit(r, plan, r.ID, plan.Pool, "one", false, s, instant)
	assert.False(t, ok)
	b.Cancel(r)
	assert.Zero(t, b.Pending())
}
func TestHistoricalDeficitAndJointRapid(t *testing.T) {
	assert.Equal(t, 1, NextIndex([]float64{.7, .3}, []int{73, 27}))
	cheap := Account{ID: "cheap", Cost: .08, Cache: 70, Q: 98, S: 99.9, State: "normal", Tokens: 100}
	rich := Account{ID: "high", Cost: .14, Cache: 95, Q: 99, S: 99.9, State: "normal", Tokens: 100}
	other := Account{ID: "second", Cost: .10, Cache: 92, Q: 99, S: 99.9, State: "normal", Tokens: 100}
	requests := []RapidDemand{{Input: Input{Group: Rapid, Accounts: []Account{cheap, rich}}, Starts: 1, Currency: "CNY", PriceScale: 1e6}, {Input: Input{Group: Rapid, Accounts: []Account{other}}, Starts: 1, Currency: "CNY", PriceScale: 1e6}}
	result, err := SolveRapidJoint(t.Context(), requests, 0, 0)
	require.NoError(t, err)
	assert.InDeltaSlice(t, []float64{1, 0}, result[0].Shares, 1e-8)
	assert.InDelta(t, 81, *result[0].Projected, 1e-8)
	result, err = SolveRapidJoint(t.Context(), requests, 200, 150)
	require.NoError(t, err)
	assert.InDeltaSlice(t, []float64{.52, .48}, result[0].Shares, 1e-8)
	assert.InDelta(t, 81, *result[1].Projected, 1e-8)
}
