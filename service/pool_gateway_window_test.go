package service

import (
	"fmt"
	"net/url"
	"path/filepath"
	"testing"
	"time"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/model"
	"github.com/QuantumNous/new-api/pkg/channel_scheduler/pools"
	"github.com/glebarez/sqlite"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"gorm.io/gorm"
)

func TestGatewayWeeklyPlanHistory(t *testing.T) {
	if testing.Short() {
		t.Skip("one week of minute-by-minute plan publications")
	}
	db, err := gorm.Open(sqlite.Open(filepath.Join(t.TempDir(), "plans.db")), &gorm.Config{})
	require.NoError(t, err)
	raw, err := db.DB()
	require.NoError(t, err)
	defer raw.Close()
	require.NoError(t, db.AutoMigrate(&model.PoolRecord{}))
	start := time.Date(2026, 12, 24, 2, 0, 0, 0, time.UTC).UnixMilli()
	const count = 7 * 24 * 60
	d := frozenQuality{pool: "F", model: "alias", generation: 1, current: pools.ShortDefaults("F"), meta: historyMeta{DualCadence: true, Source: "dmit_v2", From: start, To: start + count*cadenceMinute}}
	plan := evidencePlan()
	plan.Mapping, plan.Digest, plan.Profile = "same", "test", pools.Balanced
	plan.ShortPolicy = &d.current
	plan.Weights, plan.Currency = pools.WeightVersion, "CNY"
	plan.Inputs = &pools.PlanningContext{Inherited: true}
	plan.Plan.Basis = &pools.AllocationBasis{Quality: []float64{.4, .6, 0, 0, 0, 0}, Calibrated: []float64{.3, .7, 0, 0, 0, 0}, Economy: []float64{.16, .84, 0, 0, 0, 0}}
	for id := 14; id < 18; id++ {
		lane := plan.Lanes[0]
		lane.ID = id
		lane.Share = 0
		lane.Reason = "zero_target"
		plan.Lanes = append(plan.Lanes, lane)
	}
	for i := range plan.Lanes {
		l := &plan.Lanes[i]
		plan.Inputs.Admission = append(plan.Inputs.Admission, "eligible")
		l.Short = &pools.ShortWeight{Base: l.Share, State: &pools.ShortState{H: 100, Mode: "live"}}
		b := evidenceBinding()
		b.Channel, b.From = l.ID, start
		d.lines = append(d.lines, b)
		d.meta.Accounts = append(d.meta.Accounts, historyAccount{ID: fmt.Sprint(b.Channel)})
		var events []qualityProbe
		for minute := 0; minute < count; minute += 30 {
			at := start + int64(minute)*cadenceMinute
			if !monitoringOpen(at) {
				continue
			}
			e := cadenceGold(fmt.Sprint(minute), at, 100)
			e.qualityBinding, e.at = b, at
			e.Alert, e.Review = common.GetPointer(false), common.GetPointer(false)
			events = append(events, e)
		}
		d.probes = append(d.probes, events)
	}
	plan.Plan.Shares = plan.Plan.Basis.SharesFor(plan.Profile)
	records := make([]model.PoolRecord, 0, 48)
	for i := range count {
		plan.ID = fmt.Sprint(i)
		plan.AsOfMS = start + int64(i)*cadenceMinute + 125
		plan.Version, plan.AsOf, plan.ValidUntil = 1+int64(i/720), plan.AsOfMS/1000, plan.AsOfMS/1000+300
		for j := range plan.Lanes {
			plan.Lanes[j].CostUntil = plan.AsOf + 600
			plan.Lanes[j].ValidUntil = plan.AsOf + 240
		}
		if i >= count/2 {
			plan.Lanes[0].Revision = "changed"
		}
		doc, err := common.Marshal(persistedPlan(plan))
		require.NoError(t, err)
		records = append(records, model.PoolRecord{KeyHash: plan.ID, EventHash: plan.ID, Kind: "plan", PoolID: "F", Model: "alias", Version: plan.Version, Stamp: plan.AsOf, PlanID: plan.ID, Document: string(doc)})
		if len(records) == cap(records) || i == count-1 {
			require.NoError(t, db.Create(&records).Error)
			records = records[:0]
		}
	}
	before := time.Now()
	require.NoError(t, d.readRecords(t.Context(), &poolRuntime{db: db}))
	require.NoError(t, d.timeline())
	require.Len(t, d.plans, count)
	require.Equal(t, plan.Inputs, d.plans[0].Inputs)
	require.Same(t, d.plans[0].Inputs, d.plans[count-1].Inputs)
	require.Less(t, d.bytes, 64<<20)
	require.Equal(t, "changed", d.plans[count/2].Lanes[0].Revision)
	require.Equal(t, "local-3", d.plans[count/2-1].Lanes[0].Revision)
	loaded := time.Since(before)
	out, err := d.compare(t.Context(), 1, d.current, pools.Balanced)
	require.NoError(t, err)
	require.Empty(t, out.Rows[0].PlanID)
	require.Equal(t, "0", out.Rows[1].PlanID)
	require.Equal(t, fmt.Sprint(count-1), out.Rows[len(out.Rows)-1].PlanID)
	require.Contains(t, out.Gaps, "historical_mapping_missing")
	require.NotNil(t, out.Rows[1].Lanes[0].Current.Feasible)
	require.Nil(t, out.Rows[len(out.Rows)-1].Lanes[0].Current.Feasible)
	body, err := common.Marshal(out)
	require.NoError(t, err)
	t.Logf("isolated fixture: plans=%d rows=%d cache-budget=%d JSON-bytes=%d freeze=%s replay-and-encode=%s", count, len(out.Rows), d.bytes, len(body), loaded, time.Since(before)-loaded)
}

func TestGatewayReplayNeedsRecordedPolicy(t *testing.T) {
	at := time.Date(2026, 12, 31, 2, 0, 0, 0, time.UTC).UnixMilli()
	raw, v := gatewaySample(at)
	f, err := raw.mapped(v, raw.Synced)
	require.NoError(t, err)
	cfg := v.Configs["F"]
	recorded := cfg.ShortFor("alias")
	live, ok := pools.ShortPreset("F", pools.Conservative)
	require.True(t, ok)
	plan := evidencePlan()
	plan.ID, plan.AsOfMS, plan.ValidUntil = "later", at+2000, at/1000+60
	plan.ShortPolicy = &recorded
	d := frozenQuality{pool: "F", model: "alias", requireRecorded: true, current: live, lines: f.Bindings,
		probes: [][]qualityProbe{f.streams[f.Bindings[0]]}, plans: []*pools.Snapshot{plan},
		meta: historyMeta{DualCadence: true, Source: "dmit_v2", From: at, To: at + 70000, Accounts: []historyAccount{{ID: "line"}}}}
	require.NoError(t, d.timeline())
	replay, err := d.compare(t.Context(), 1, live, pools.Conservative)
	require.NoError(t, err)
	require.Contains(t, replay.Gaps, "missing_policy")
	var checked, absent int
	for _, row := range replay.Rows {
		lane := row.Lanes[0]
		if row.At < at+1200 {
			continue
		}
		require.NotNil(t, lane.Current.X, "the actual score is independent of plan availability")
		if row.PlanID != "" {
			require.NotNil(t, lane.Current.H)
			checked++
			continue
		}
		require.NotNil(t, lane.Adjusted.H)
		require.Nil(t, lane.Current.H)
		require.Nil(t, lane.Current.Feasible)
		absent++
	}
	require.Equal(t, 1, checked)
	require.Equal(t, 2, absent)
}

func TestGatewayUnavailablePlanRetainsPolicyOnly(t *testing.T) {
	raw, v := gatewaySample(1_798_000_000_000)
	cfg := v.Configs["F"]
	plan := evidencePlan()
	plan.Plan = nil
	require.NoError(t, protectPlan(t.Context(), plan, cfg, nil, time.UnixMilli(raw.Synced)))
	require.NotNil(t, plan.ShortPolicy)
	require.Equal(t, cfg.ShortFor(plan.Model), *plan.ShortPolicy)
	require.False(t, plan.ShortApplied)
}

// A scheduled refresh may be replayed as a single production decision. A
// failed sibling must not leave an orphaned plan in the historical ledger.
func TestGatewayScheduledPublicationIsAtomic(t *testing.T) {
	db, err := gorm.Open(sqlite.Open(filepath.Join(t.TempDir(), "plans.db")), &gorm.Config{})
	require.NoError(t, err)
	raw, err := db.DB()
	require.NoError(t, err)
	defer raw.Close()
	require.NoError(t, model.MigratePools(db))
	r := newPoolRuntime(db)
	r.operational = false
	r.ledger = &poolJournal{}
	r.ledger.replayed.Store(true)
	require.NoError(t, r.renew())
	_, v := gatewaySample(r.now().UnixMilli())
	cfg := v.Configs["F"]
	peer := *cfg.Policy("alias")
	peer.Model = "peer"
	cfg.Models[peer.Model] = pools.ModelConfig{Current: &peer}
	v.Configs["F"] = cfg
	r.view.Store(v)
	require.NoError(t, db.Exec(`create trigger fail_second before insert on pool_records
       when new.kind = 'plan' and exists(select 1 from pool_records where kind='plan')
       begin select raise(abort,'failed second plan'); end`).Error)
	err = r.refreshPlans(t.Context(), true)
	require.ErrorContains(t, err, "failed second plan")
	var records []model.PoolRecord
	require.NoError(t, db.Where("kind = ?", "plan").Find(&records).Error)
	require.Empty(t, records)
	require.Nil(t, r.currentPlan("F", "alias"))
	require.Nil(t, r.currentPlan("F", "peer"))
	require.NoError(t, db.Exec("drop trigger fail_second").Error)
	require.NoError(t, r.refreshPlans(t.Context(), true))
	require.NoError(t, db.Where("kind = ?", "plan").Find(&records).Error)
	require.Len(t, records, 2)
	for _, record := range records {
		current := r.currentPlan("F", record.Model)
		require.NotNil(t, current)
		require.Equal(t, current.ID, record.PlanID)
	}
}

func TestGatewayReportStreamsExactWindowsAndLateEvents(t *testing.T) {
	db, err := gorm.Open(sqlite.Open(filepath.Join(t.TempDir(), "reports.db")), &gorm.Config{})
	require.NoError(t, err)
	handle, err := db.DB()
	require.NoError(t, err)
	defer handle.Close()
	require.NoError(t, db.AutoMigrate(&model.PoolRecord{}, &model.PoolFact{}))
	now := time.Date(2026, 12, 31, 12, 0, 0, 500000000, time.UTC)
	cfg := pools.Empty("R")
	r := &poolRuntime{db: db, requireActive: true}
	ref := poolData{facts: map[string][]pools.Event{}, now: now}
	const count = 850
	add := func(e poolEvent) {
		t.Helper()
		id := fmt.Sprint(len(ref.traffic) + 1)
		doc, err := common.Marshal(e)
		require.NoError(t, err)
		require.NoError(t, db.Create(&model.PoolRecord{KeyHash: id, EventHash: id, Kind: e.Phase, PoolID: e.PoolID, Model: e.Model, Stamp: e.Stamp / 1000, Document: string(doc)}).Error)
		ref.traffic = append(ref.traffic, e)
	}
	require.NoError(t, db.Exec("PRAGMA synchronous=OFF").Error)
	for n := range count {
		stamp := now.Add(time.Duration(n-count) * time.Second).UnixMilli()
		e := poolEvent{Phase: "dispatch", Stamp: stamp, PoolID: "R", RequestID: fmt.Sprint(n), ChannelID: 12, Attempt: 1, First: true, Model: "alias", Customer: "guest", DispatchID: fmt.Sprint(n), Decision: "normal"}
		if n%3 == 0 {
			e.Model = "peer"
		}
		add(e)
		e.Phase, e.Outcome, e.Stamp = "outcome", "completed", stamp+333
		if n%4 == 0 {
			e.Outcome = "failed"
		}
		add(e)
		e.Phase, e.Input, e.Cached, e.Latency, e.TTFT = "final", 100, 90, int64(n), int64(n/2)
		e.Stamp += 120
		add(e)
	}
	r.ledger = &poolJournal{}
	r.ledger.replayed.Store(true)
	query := url.Values{"phase": {"dispatch"}, "limit": {"80"}, "model": {"alias"}}
	var sent int
	for {
		page, err := r.history(t.Context(), "R", "decisions", query)
		require.NoError(t, err)
		result := page.(map[string]any)
		items := result["items"].([]map[string]any)
		for _, item := range items {
			require.Equal(t, "dispatch", item["record_kind"])
			require.Equal(t, "alias", item["record_model"])
			require.NotContains(t, item, "customer")
		}
		sent += len(items)
		if result["next_cursor"] == "" {
			break
		}
		require.Len(t, items, 80)
		require.Less(t, sent, count)
		query.Set("cursor", result["next_cursor"].(string))
	}
	require.Equal(t, count-(count+2)/3, sent)
	query.Set("phase", "plan")
	_, err = r.history(t.Context(), "R", "decisions", query)
	require.ErrorContains(t, err, "invalid_filter")
	start := now.Add(-time.Hour)
	frozen, err := r.dataset(db, "R", "", start, now, reportDataset)
	require.NoError(t, err)
	require.Empty(t, len(frozen.traffic), "the report must not retain a full request ledger in memory")
	add(poolEvent{Phase: "final", Stamp: now.Add(-2 * time.Millisecond).UnixMilli(), PoolID: "R", Model: "alias", ChannelID: 12, RequestID: "late", Outcome: "completed"})
	for _, name := range []string{"alias", "peer", ""} {
		for _, window := range []time.Duration{time.Minute, time.Hour} {
			from := now.Add(-window)
			prior := ref
			prior.traffic = prior.traffic[:count*3]
			want, err := prior.stats(cfg, name, from, now, nil)
			require.NoError(t, err)
			got, err := frozen.stats(cfg, name, from, now, nil)
			require.NoError(t, err)
			require.Equal(t, want, got)
			fresh, err := r.dataset(db, "R", name, from, now, reportDataset)
			require.NoError(t, err)
			current, err := fresh.stats(cfg, name, from, now, nil)
			require.NoError(t, err)
			want, err = ref.stats(cfg, name, from, now, nil)
			require.NoError(t, err)
			require.Equal(t, want, current)
		}
	}
}

func TestGatewayFrozenRulesUsePublishedInputs(t *testing.T) {
	for _, pid := range pools.IDs {
		t.Run(pid, func(t *testing.T) {
			policy := pools.Defaults(pid)
			policy.Inherit = true
			var prepared []preparedPlan
			var joint []pools.RapidDemand
			models := 1
			if pid == pools.Rapid {
				models = 2
			}
			for index := range models {
				plan := evidencePlan()
				plan.Pool, plan.Rules, plan.Model = pid, policy.Rules, fmt.Sprint("business-", index)
				plan.Profile, plan.Weights, plan.Currency = pools.Balanced, pools.WeightVersion, policy.Currency
				plan.Inputs = &pools.PlanningContext{Admission: []string{"eligible", "eligible"}, Inherited: true}
				for i := range plan.Lanes {
					l := &plan.Lanes[i]
					k := index*2 + i
					l.Reason = "eligible"
					l.Tokens = []float64{1000, 320, 300, 1600}[k]
					l.Cache = common.GetPointer([]float64{40, 96, 88, 99}[k])
					l.Cost = common.GetPointer([]int64{30000, 180000, 90000, 140000}[k])
					l.Q = common.GetPointer([]float64{99, 100, 99, 100}[k])
				}
				in := buildLongInput(plan, policy)
				in.Recovering = pid == pools.Rapid
				pp := preparedPlan{plan: plan, input: in, policy: policy, starts: 4}
				prepared = append(prepared, pp)
				joint = append(joint, pools.RapidDemand{Input: in, Starts: pp.starts, Currency: plan.Currency, PriceScale: float64(plan.Scale)})
			}
			var results []pools.Result
			if pid == pools.Rapid {
				out, err := pools.SolveRapidJoint(t.Context(), joint, 100, 40)
				require.NoError(t, err)
				results = out
				for i, p := range prepared {
					p.plan.Inputs.Joint = freezeRapidInputs(prepared, i, 100, 40, common.GetPointer(57.), true)
				}
			} else {
				out, err := pools.Solve(t.Context(), prepared[0].input)
				require.NoError(t, err)
				results = []pools.Result{out}
			}
			for i, p := range prepared {
				finishPlan(p, results[i], nil)
				public, err := common.Marshal(p.plan)
				require.NoError(t, err)
				require.NotContains(t, string(public), "planning_context")
				data, err := common.Marshal(persistedPlan(p.plan))
				require.NoError(t, err)
				var record planRecord
				require.NoError(t, common.Unmarshal(data, &record))
				orig := &record.Snapshot
				_, err = replayRules(t.Context(), orig, policy.Rules, false)
				require.ErrorIs(t, err, errReplayInputs, "older publication lacks context")
				orig.Inputs = record.Context
				prior := poolHash(orig, orig.Inputs)
				altered := policy.Rules
				altered.Weights.Cost = 1.25
				altered.Thresholds.Cache, altered.Thresholds.Ideal = 91.5, 94
				require.NoError(t, altered.Validate(pid))
				for _, group := range []bool{true, false} {
					trial, err := replayRules(t.Context(), orig, altered, group)
					require.NoError(t, err)
					require.Equal(t, altered, trial.Rules)
					if pid == pools.Rapid {
						require.GreaterOrEqual(t, *trial.Plan.Projected, 91.5-1e-6)
					} else {
						require.GreaterOrEqual(t, trial.Plan.Metrics.Cache, 91.5-1e-6)
					}
					same, err := replayRules(t.Context(), orig, policy.Rules, group)
					require.NoError(t, err)
					require.InDeltaSlice(t, results[i].Shares, same.Plan.Shares, 1e-9)
					require.Equal(t, prior, poolHash(orig, orig.Inputs))
				}
				orig.Inputs.Inherited = false
				preserved, err := replayRules(t.Context(), orig, altered, true)
				require.NoError(t, err)
				require.Equal(t, policy.Rules, preserved.Rules)
				if pid == pools.Rapid {
					orig.Inputs.Joint = nil
					_, err = replayRules(t.Context(), orig, altered, false)
					require.ErrorIs(t, err, errReplayInputs)
				}
			}
		})
	}
}

func TestGatewayDispatchAttemptResults(t *testing.T) {
	db, err := gorm.Open(sqlite.Open(filepath.Join(t.TempDir(), "dispatch.db")), &gorm.Config{})
	require.NoError(t, err)
	h, err := db.DB()
	require.NoError(t, err)
	defer h.Close()
	require.NoError(t, db.AutoMigrate(&model.PoolRecord{}, &model.PoolMinute{}))
	testGatewayDispatchAttemptResults(t, db)
}

func testGatewayDispatchAttemptResults(t *testing.T, db *gorm.DB) {
	t.Helper()
	r := &poolRuntime{db: db, ledger: &poolJournal{}}
	r.ledger.replayed.Store(true)
	insert := func(e poolEvent) {
		t.Helper()
		doc, err := common.Marshal(e)
		require.NoError(t, err)
		require.NoError(t, persistPoolEvent(db, e, string(doc)))
	}
	read := func(q url.Values) []map[string]any {
		t.Helper()
		if q == nil {
			q = url.Values{}
		}
		q.Set("model", "alias")
		page, err := r.history(t.Context(), "R", "decisions", q)
		require.NoError(t, err)
		return page.(map[string]any)["items"].([]map[string]any)
	}
	start := time.Date(2026, 12, 31, 12, 0, 0, 0, time.UTC)
	e := poolEvent{Phase: "dispatch", RequestID: "retry", Attempt: 1, DispatchID: "one", PoolID: "R", Model: "alias", Actual: "vendor", ChannelID: 13, Revision: "r1", Version: 3, PlanID: "plan", Stamp: start.UnixMilli(), Outcome: "pending", Customer: "hidden"}
	insert(e)
	e.Phase, e.Stamp, e.Latency, e.Outcome = "outcome", e.Stamp+1400, 1400, "failed"
	insert(e)
	e.Phase, e.Stamp, e.Latency, e.Outcome, e.Attempt, e.ChannelID, e.DispatchID = "dispatch", e.Stamp+10, 0, "pending", 2, 15, "two"
	insert(e)
	e.Phase, e.Stamp, e.Latency, e.Outcome, e.TTFT, e.Input, e.Cached = "outcome", e.Stamp+1700, 1700, "completed", 330, 500, 401
	insert(e)
	e.Phase, e.Latency = "final", 3120
	insert(e)
	q := url.Values{"phase": {"dispatch"}, "limit": {"1"}}
	page := read(q)
	require.Len(t, page, 1)
	require.Equal(t, "pending", page[0]["user_outcome"])
	require.Equal(t, float64(0), page[0]["latency_ms"])
	require.Equal(t, map[string]any{"stamp_ms": e.Stamp, "user_outcome": "completed", "latency_ms": int64(1700), "ttft_ms": int64(330), "input_tokens": int64(500), "cache_read_tokens": int64(401)}, page[0]["attempt_result"])
	q.Set("end", start.Add(3*time.Second).Format(time.RFC3339))
	q.Set("limit", "2")
	page = read(q)
	require.Len(t, page, 2)
	require.NotContains(t, page[0], "attempt_result")
	require.Equal(t, map[string]any{"stamp_ms": start.UnixMilli() + 1400, "user_outcome": "failed", "latency_ms": int64(1400)}, page[1]["attempt_result"])
	all := read(nil)
	require.Len(t, all, 5)
	for _, item := range all {
		require.NotContains(t, item, "attempt_result")
		require.NotContains(t, item, "customer")
	}
	e.Phase, e.Stamp, e.Outcome = "dispatch", start.UnixMilli(), "pending"
	for i, mismatch := range []func(*poolEvent){
		func(o *poolEvent) { o.PoolID = "F" }, func(o *poolEvent) { o.DispatchID = "other" },
		func(o *poolEvent) { o.ChannelID++ }, func(o *poolEvent) { o.Model = "else" },
		func(o *poolEvent) { o.Actual = "else" }, func(o *poolEvent) { o.Revision = "next" },
		func(o *poolEvent) { o.PlanID = "other" }, func(o *poolEvent) { o.Version++ }, func(o *poolEvent) { o.Stamp-- },
	} {
		e.RequestID, e.DispatchID = fmt.Sprint(i), fmt.Sprint(i)
		insert(e)
		out := e
		out.Phase, out.Outcome = "outcome", "completed"
		mismatch(&out)
		insert(out)
		q.Set("request_id", e.RequestID)
		items := read(q)
		require.Len(t, items, 1)
		require.NotContains(t, items[0], "attempt_result", i)
	}
}

func testGatewayReplayOverlappingPlans(t *testing.T, gateway *gorm.DB) {
	db := gateway.Begin()
	require.NoError(t, db.Error)
	defer func() { require.NoError(t, db.Rollback().Error) }()
	start := time.Date(2026, 12, 31, 2, 0, 0, 0, time.UTC).UnixMilli()
	raw, view := gatewaySample(start)
	f, err := raw.mapped(view, raw.Synced)
	require.NoError(t, err)
	d := frozenQuality{pool: "F", model: "alias", generation: 1, requireRecorded: true, current: pools.ShortDefaults("F"),
		lines: f.Bindings, probes: [][]qualityProbe{f.streams[f.Bindings[0]]},
		meta: historyMeta{DualCadence: true, Source: "dmit_v2", From: start, To: start + 60000, Accounts: []historyAccount{{ID: "line"}}}}
	write := func(phase, id, plan string, stamp, version int64, item any) {
		t.Helper()
		doc, err := common.Marshal(item)
		require.NoError(t, err)
		require.NoError(t, db.Create(&model.PoolRecord{KeyHash: id, EventHash: id, Kind: phase, PoolID: "F", Model: "alias", Stamp: stamp / 1000, Version: version, PlanID: plan, Document: string(doc)}).Error)
	}
	// Computation began at +2050, while the previous pointer still served requests.
	for i, offset := range []int64{100, 2050, 2050, 4000} {
		p := evidencePlan()
		p.ID, p.AsOfMS, p.Version = fmt.Sprint("p", i), start+offset, int64(i+1)
		p.AsOf, p.ValidUntil, p.Digest, p.Mapping = p.AsOfMS/1000, start/1000+60, "test", "same"
		p.ShortPolicy = &d.current
		p.Lanes[0].Share, p.Lanes[1].Share = .3+.1*float64(i), .7-.1*float64(i)
		write("plan", p.ID, p.ID, p.AsOfMS, p.Version, persistedPlan(p))
	}
	add := func(id string, offset int64, plan int, channel int) {
		t.Helper()
		e := poolEvent{PoolID: "F", Model: "alias", Phase: "dispatch", RequestID: id, DispatchID: id, Mode: pools.Active, Fresh: true, First: true, Decision: "normal", Attempt: 1, Stamp: start + offset, ChannelID: channel, Revision: "local-3", Actual: "actual", PlanID: fmt.Sprint("p", plan), Version: int64(plan + 1)}
		write("dispatch", fmt.Sprint(id, offset), e.PlanID, e.Stamp, e.Version, e)
	}
	add("later", 4000, 2, 12)
	add("unchanged", 2049, 0, 12)
	add("new", 2190, 2, 12)
	add("inflight", 2050, 0, 12)
	add("inflight", 2055, 0, 12) // duplicate dispatch
	add("also", 2075, 0, 12)
	add("unmapped", 2080, 0, 13)
	add("same-time", 2099, 1, 12)
	require.NoError(t, d.readRecords(t.Context(), &poolRuntime{db: db}))
	require.NoError(t, d.timeline())
	replay, err := d.compare(t.Context(), 1, d.current, "")
	require.NoError(t, err)
	assert.Equal(t, 7, replay.Counts.Normal)
	assert.NotContains(t, replay.Gaps, "missing_dispatch")
	var mapped int
	for _, row := range replay.Rows {
		lane := row.Lanes[0]
		mapped += lane.Sent
		switch row.At - start {
		case 2050:
			assert.Equal(t, "p2", row.PlanID)
			assert.Equal(t, start+2050, row.PlanAt)
			require.NotNil(t, lane.Planned)
			assert.InDelta(t, 50., *lane.Planned, 1e-9)
			assert.Equal(t, 4, lane.Sent)
			assert.Equal(t, 5, lane.Total)
			require.Len(t, row.Overlap, 3)
			assert.Equal(t, shortOverlap{PlanID: "p0", PlanAt: start + 100, Version: 1, ID: "line", Planned: common.GetPointer(30.), First: start + 2050, Last: start + 2075, Sent: 2}, row.Overlap[0])
			assert.Equal(t, shortOverlap{PlanID: "p0", PlanAt: start + 100, Version: 1, First: start + 2080, Last: start + 2080, Sent: 1}, row.Overlap[1])
			assert.Equal(t, "p1", row.Overlap[2].PlanID)
			assert.Equal(t, 1, row.Overlap[2].Sent)
		case 4000:
			require.Len(t, row.Overlap, 1)
			assert.Equal(t, "p2", row.Overlap[0].PlanID)
			assert.Equal(t, "p3", row.PlanID)
			assert.Equal(t, 1, lane.Sent)
			assert.Equal(t, 1, lane.Total)
		}
	}
	assert.Equal(t, 6, mapped)
	// Never credit a placement to a different credential.
	replaced := d
	replaced.lines = append([]qualityBinding(nil), d.lines...)
	replaced.lines[0].Revision = "local-4"
	reset, err := replaced.compare(t.Context(), 2, d.current, "")
	require.NoError(t, err)
	assert.Contains(t, reset.Gaps, "missing_dispatch")
	for _, row := range reset.Rows {
		assert.Zero(t, row.Lanes[0].Sent)
		assert.Equal(t, -1, row.Lanes[0].Total)
		for _, part := range row.Overlap {
			assert.Empty(t, part.ID)
			assert.Nil(t, part.Planned)
		}
	}

	add("before-origin", 2049, 1, 12)
	add("outside-plan", 2500, 9, 12)
	add("unlisted", 2501, 2, 18)
	testData := frozenQuality{pool: "F", model: "alias", generation: 1, meta: d.meta}
	require.NoError(t, testData.readRecords(t.Context(), &poolRuntime{db: db}))
	assert.Equal(t, 7, testData.counts.Normal)
	assert.Contains(t, testData.meta.Gaps, "missing_dispatch")
}
