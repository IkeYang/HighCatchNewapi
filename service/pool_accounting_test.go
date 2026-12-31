package service

import (
	"testing"
	"time"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/pkg/channel_scheduler/pools"
	"github.com/stretchr/testify/require"
)

func TestPoolAllocationAccountingCoverage(t *testing.T) {
	start := time.Date(2030, 5, 1, 11, 33, 0, 0, pools.Shanghai)
	end := start.Add(time.Minute)
	cfg := pools.Empty(pools.Rapid)
	cfg.Binding = &pools.Binding{GroupID: 42}
	d := poolData{facts: map[string][]pools.Event{}, now: end}
	stamp := start.Add(time.Second)
	event := poolEvent{Phase: "dispatch", Attempt: 1, PoolID: "R", Model: "text", First: true, RequestID: "req", DispatchID: "dispatch", ChannelID: 11, Stamp: stamp.UnixMilli()}
	d.traffic = append(d.traffic, event)
	event.Phase = "final"
	event.Outcome = "completed"
	event.Input, event.Cached = 100, 90
	d.traffic = append(d.traffic, event)
	stats := func() poolStats {
		t.Helper()
		out, err := d.stats(cfg, "text", start, end, nil)
		require.NoError(t, err)
		return out
	}
	initial := stats()
	require.Equal(t, "hc_only", initial.Scope)
	require.Equal(t, int64(100), initial.Input)
	require.Nil(t, initial.Cost)
	require.Nil(t, initial.Margin)
	require.Equal(t, int64(1), initial.MissingCost)
	require.Equal(t, common.GetPointer(100.), initial.Unknown)
	direct := pools.Event{Pool: "R", GroupID: 42, Model: "text", Bucket: &start, Observed: stamp, Accepted: 3, Delivered: 3, Input: 300, Cached: 225, Scope: "direct_only", Complete: true, Disjoint: true, Version: 1, Direct: common.GetPointer(int64(50))}
	d.facts[pools.Rollups] = []pools.Event{direct}
	withOuter := stats()
	require.Equal(t, int64(400), withOuter.Input)
	require.Equal(t, int64(315), withOuter.Cached)
	require.Nil(t, withOuter.Revenue)
	require.Nil(t, withOuter.Margin)
	insecure := direct
	insecure.Disjoint = false
	d.facts[pools.Rollups] = []pools.Event{insecure}
	require.Equal(t, "partial", stats().Scope)
	require.Equal(t, int64(100), stats().Input)
	all := direct
	all.Scope, all.Input, all.Cached = "final_all", 400, 315
	all.Accepted, all.Delivered = 4, 4
	all.Net = common.GetPointer(int64(500))
	old := all
	old.Net = common.GetPointer(int64(300))
	all.Version = 2
	debit := pools.Event{Pool: "R", Channel: 11, Model: "text", Category: "business_success", Currency: "CNY", Dispatch: "dispatch", Observed: stamp, Direction: "debit", Line: "bill", Paid: common.GetPointer(int64(90))}
	credit := pools.Event{Original: "bill", Line: "return", Category: "refund", Currency: "CNY", Observed: stamp, Direction: "credit", Paid: common.GetPointer(int64(15))}
	require.Empty(t, verifyBillingLine(nil, &credit, []pools.Event{debit}))
	excess := credit
	excess.Line, excess.Paid = "excess", common.GetPointer(int64(76))
	require.Equal(t, "excess_refund", verifyBillingLine(nil, &excess, []pools.Event{debit, credit}))
	probe := debit
	probe.Category = "probe"
	probe.Paid = common.GetPointer(int64(700))
	unrelated := debit
	unrelated.Pool = "F"
	d.facts[pools.Settlements] = []pools.Event{debit, credit, probe, unrelated}
	for _, set := range [][]pools.Event{{direct, old, all}, {all, direct, old}} {
		d.facts[pools.Rollups] = set
		complete := stats()
		require.Equal(t, "whole_group", complete.Scope)
		require.Equal(t, int64(400), complete.Input)
		require.Equal(t, int64(100), complete.HC.Input)
		require.Equal(t, int64(315), complete.Cached)
		require.Equal(t, common.GetPointer(78.75), complete.Cache)
		require.Equal(t, common.GetPointer(int64(500)), complete.Revenue)
		require.Equal(t, common.GetPointer(int64(75)), complete.Cost)
		require.Equal(t, common.GetPointer(int64(375)), complete.Margin)
		require.Zero(t, complete.MissingCost)
	}
}

func TestPoolAllocationQualityRecovery(t *testing.T) {
	start := time.Date(2030, 5, 1, 11, 33, 0, 0, pools.Shanghai)
	var rows []pools.Event
	grade := func(minute int, round, set, verdict string) pools.Quality {
		at := start.Add(time.Duration(minute) * time.Minute)
		rows = append(rows, pools.Event{Round: round, TestSet: set, Verdict: verdict, Valid: true, Observed: at})
		return pools.EvaluateQuality(rows, pools.DefaultSettings(), at)
	}
	one := grade(0, "one", "A", "degraded")
	require.Equal(t, "once", one.State)
	require.False(t, one.Bad)
	require.Equal(t, 1, grade(1, "invalid", "B", "technical_error").Count)
	require.Equal(t, 1, grade(2, "one", "A", "degraded").Count)
	two := grade(3, "two", "B", "degraded")
	require.True(t, two.Bad)
	require.Equal(t, start.Add(33*time.Minute).Unix(), two.Hold)
	require.True(t, grade(15, "p1", "C", "pass").Bad)
	require.True(t, grade(34, "p2", "C", "pass").Bad)
	clean := grade(35, "p3", "D", "pass")
	require.False(t, clean.Bad)
	require.Equal(t, "normal", clean.State)
	require.Equal(t, 2, clean.PassSets)
	require.Equal(t, common.GetPointer(60.), clean.Percent)
	stale := pools.EvaluateQuality(rows, pools.DefaultSettings(), start.Add(26*time.Hour))
	require.Nil(t, stale.Percent)
	require.Equal(t, "unknown", stale.State)
}

// Run inside the existing isolated SQLite/MySQL/Postgres fixture. The same
// events feed the detailed report and the planner, including a late outcome.
func testRollingPlanTraffic(t *testing.T, run *poolRuntime) {
	t.Helper()
	tx := run.db.Begin()
	require.NoError(t, tx.Error)
	defer tx.Rollback()
	r := newPoolRuntime(tx)
	r.operational = false
	r.requireActive = true
	r.view.Store(run.view.Load())
	cfg := pools.Empty(pools.Rapid)
	now := run.now().Truncate(time.Minute).Add(13*time.Second + 17*time.Millisecond)
	key := inputIdentity{7, "rev", "actual"}
	add := func(id, phase, outcome string, age time.Duration, fresh bool) {
		t.Helper()
		e := poolEvent{Model: "alias", PoolID: cfg.ID, ChannelID: key.Channel, Revision: key.Revision, Actual: key.Actual, Stamp: now.Add(-age).UnixMilli(), Phase: phase, Attempt: 1, RequestID: id, Fresh: fresh, Outcome: outcome, Input: 100, Cached: 70}
		raw, err := common.Marshal(e)
		require.NoError(t, err)
		require.NoError(t, persistPoolEvent(tx, e, string(raw)))
	}
	add("outside", "final", "completed", 24*time.Hour+time.Millisecond, true)
	add("day", "final", "failed", 24*time.Hour, true)
	add("first", "outcome", "completed", time.Hour, true)
	add("first", "final", "completed", time.Hour, true)
	add("bound", "final", "completed", 55*time.Minute, false)
	add("open", "final", "completed", time.Millisecond, true)
	add("future", "final", "failed", 0, true)
	check := func(at time.Time, day, hour, started, attempts, fixed int64) {
		t.Helper()
		start := at.Add(-24 * time.Hour)
		d, err := r.dataset(tx, cfg.ID, "", start, at, planDataset)
		require.NoError(t, err)
		require.Empty(t, d.traffic)
		c := d.planned.lanes[key]
		require.Equal(t, day, c[1].count)
		require.Equal(t, hour, c[0].count)
		require.Equal(t, attempts, c[0].first)
		require.Equal(t, started, d.planned.starts["alias"])
		require.Equal(t, fixed, d.planned.fixed)
		raw, err := r.dataset(tx, cfg.ID, "", start, at, reportDataset)
		require.NoError(t, err)
		want, err := raw.stats(cfg, "", at.Add(-time.Hour), at, nil)
		require.NoError(t, err)
		got, err := d.stats(cfg, "", at.Add(-time.Hour), at, nil)
		require.NoError(t, err)
		require.Equal(t, want.HC, got.HC)
		require.Equal(t, want.Cache, got.Cache)
		require.Equal(t, want.Scope, got.Scope)
	}
	check(now, 4, 3, 2, 1, 100)
	add("late", "outcome", "failed", 15*time.Minute, true)
	check(now, 4, 3, 2, 2, 100)
	check(now.Add(time.Millisecond), 4, 3, 2, 1, 0)
	check(now.Add(time.Minute).Truncate(time.Minute), 4, 3, 2, 1, 0)
	r.epoch.Add(1)
	check(now, 4, 3, 2, 2, 100)
}
