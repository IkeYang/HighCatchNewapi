package service

import (
	"context"
	"os"
	"path/filepath"
	"strconv"
	"testing"
	"time"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/model"
	"github.com/QuantumNous/new-api/pkg/channel_scheduler/pools"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func gatewaySample(start int64) (*qualityFile, *poolView) {
	cfg := pools.Empty(pools.Flagship)
	cfg.Binding = &pools.Binding{Generation: 1, Group: "flagship"}
	policy := pools.Defaults(pools.Flagship)
	policy.Model, policy.Strategy = "alias", "auto"
	policy.Members = evidencePlanMembers()
	cfg.Models["alias"] = pools.ModelConfig{Current: &policy}
	cfg.QualityMappings = []pools.QualityMapping{{Channel: 12, Account: "V7-12", Revision: "local-3", Actual: "actual", Model: "alias", Remote: 33, RemoteRevision: "remote-a", From: start, Generation: 1, Version: 5, Source: "owner_confirmed"}}
	view := &poolView{Settings: pools.DefaultSettings(), Configs: map[string]pools.Config{"F": cfg}, Catalog: map[int]pools.CatalogEntry{
		12: {ID: 12, Enabled: true, Supported: true, Models: []string{"alias"}, Mapping: map[string]string{"alias": "actual"}, Revision: "local-3", Groups: []string{"flagship"}},
	}}
	var events []qualityProbe
	for i, id := range []string{"earlier", "start", "test"} {
		at := start + int64(i-1)*30*cadenceMinute
		e := cadenceGold(id, at, 100)
		e.qualityBinding = qualityBinding{}
		e.Seen = at + 1200
		e.Alert, e.Review = common.GetPointer(false), common.GetPointer(false)
		events = append(events, e)
	}
	stamp := start + 30*cadenceMinute
	latest := remoteStatus{Channel: 33, Model: "actual", Policy: pelicanFinal, Status: "ok", Score: common.GetPointer(1.), Mode: "normal", Pelican: "pass", Until: common.GetPointer(time.UnixMilli(stamp + 45*cadenceMinute)), Probe: "test", Rate: common.GetPointer(.079), RateUntil: common.GetPointer(time.UnixMilli(stamp + 10*cadenceMinute))}
	raw := &qualityFile{Source: "dmit_v2", Schema: replaySchema, RemoteFeed: true, Synced: stamp + 1600, Remote: []remoteQuality{{Channel: 33, Model: "actual", Revision: "remote-a", From: start - 60*cadenceMinute, Latest: &latest, Events: events}}}
	return raw, view
}

func evidencePlanMembers() []pools.Member {
	var members []pools.Member
	for _, l := range evidencePlan().Lanes {
		members = append(members, l.Member)
	}
	return members
}

func TestGatewayScopedEvidence(t *testing.T) {
	start := time.Date(2026, 12, 31, 10, 0, 0, 0, time.UTC).UnixMilli()
	raw, v := gatewaySample(start)
	now := time.UnixMilli(raw.Synced)
	cfg := v.Configs["F"]
	require.NoError(t, raw.index(raw.Synced))
	f, err := raw.mapped(v, now.UnixMilli())
	require.NoError(t, err)
	require.Len(t, f.Bindings, 1)
	b := f.Bindings[0]
	require.Len(t, f.streams[b], 2)
	require.Len(t, f.matureSamples[b], 1, "prior samples only establish maturity")
	require.Equal(t, "local-3", b.Revision)
	require.Equal(t, 12, b.Channel)
	assert.Zero(t, f.Unmapped)
	runtime := &poolRuntime{now: func() time.Time { return now }}
	runtime.replays.replay.Store(raw)
	only := func() bool {
		dir := runtime.qualityDirectory(v, cfg).(map[string]any)
		items := dir["streams"].([]directoryStream)
		require.Len(t, items, 1)
		require.Empty(t, items[0].Events)
		return items[0].MonitorOnly
	}
	require.False(t, only())
	d := poolData{quality: f, now: now}
	lane := pools.Lane{Member: cfg.Policy("alias").Members[0], Actual: "actual", LowSample: true}
	d.applyGatewayEvidence(&lane, cfg, "alias", true, v.Settings)
	require.Equal(t, "dmit_dual", lane.QualitySource)
	require.Equal(t, 2, lane.QualityN)
	require.Equal(t, 3, lane.MaturityN)
	require.Equal(t, 100., *lane.Q)
	require.Equal(t, int64(79000), *lane.Cost)
	require.Nil(t, lane.Cache)
	require.Equal(t, pools.ColdCache, lane.CacheSource)
	manual := lane
	manual.QualitySource, manual.CostStatus = "manual", "manual_rate"
	manual.Q, manual.Cost = common.GetPointer(66.), common.GetPointer(int64(71000))
	d.applyGatewayEvidence(&manual, cfg, "alias", true, v.Settings)
	require.Equal(t, 66., *manual.Q)
	require.Equal(t, int64(71000), *manual.Cost)
	cohort, err := raw.researchCohort(raw.Synced)
	require.NoError(t, err)
	require.True(t, cohort.research)
	require.Len(t, cohort.streams[cohort.Bindings[0]], 3)
	plan := evidencePlan()
	require.NoError(t, protectPlan(t.Context(), plan, cfg, cohort, now))
	require.False(t, plan.ShortApplied)
	raw.Remote[0].Revision = "other"
	require.True(t, only())
	rotated, err := raw.mapped(v, raw.Synced)
	require.NoError(t, err)
	assert.Empty(t, rotated.Bindings)
	assert.Equal(t, 1, rotated.Unmapped)
	raw.Remote[0].Revision = "remote-a"
	local := v.Catalog[12]
	local.Revision = "local-4"
	v.Catalog[12] = local
	changed, err := raw.mapped(v, raw.Synced)
	require.NoError(t, err)
	assert.Empty(t, changed.latest)
	require.True(t, only())
	rotatedLane := pools.Lane{Member: pools.Member{ID: 12, Revision: "local-4"}, Actual: "actual"}
	d.quality = changed
	d.applyGatewayEvidence(&rotatedLane, cfg, "alias", true, v.Settings)
	assert.Nil(t, rotatedLane.Cost)
	assert.Nil(t, rotatedLane.Q)
	cfg.Binding.Generation++
	rebound, err := raw.mapped(v, raw.Synced)
	require.NoError(t, err)
	assert.Empty(t, rebound.Bindings)
}

func TestGatewayReaderOfflineAndReplayBoundary(t *testing.T) {
	start := time.Date(2026, 12, 31, 10, 0, 0, 0, time.UTC).UnixMilli()
	raw, v := gatewaySample(start)
	data, err := common.Marshal(raw)
	require.NoError(t, err)
	path := filepath.Join(privateQualityHistoryTestDir(t), "snapshot.json")
	require.NoError(t, os.WriteFile(path, data, 0600))
	t.Setenv("QUALITY_REPLAY_PATH", path)
	rt := poolRuntime{requireActive: true}
	f, status := rt.readEvidence(t.Context(), time.UnixMilli(raw.Synced), v)
	require.Equal(t, "dmit_v2", status)
	require.NotNil(t, f)
	require.True(t, f.strictTime)
	require.NoError(t, os.Remove(path))
	again, status := rt.readEvidence(t.Context(), time.UnixMilli(raw.Synced+11*cadenceMinute), v)
	require.Equal(t, "unavailable", status)
	require.NotNil(t, again)
	assert.Nil(t, again.latest[again.Bindings[0]].Rate)
	assert.NotNil(t, f.latest[f.Bindings[0]].Rate, "an expired copy must not mutate an existing snapshot")
	t.Setenv("QUALITY_GATEWAY_ARCHIVE_PATH", "private-archive")
	binding := &model.Token{ModelLimitsEnabled: true, ModelLimits: "alias"}
	require.True(t, rt.canReplayModel(binding, "lab-1", true))
	require.False(t, rt.canReplayModel(binding, "lab-1", false))
	require.False(t, rt.canReplayModel(binding, "alias", true))
	require.True(t, rt.canReplayModel(binding, "alias", false))
}

func TestGatewayNoFutureOrDuplicateScores(t *testing.T) {
	start := time.Date(2026, 12, 31, 10, 0, 0, 0, time.UTC).UnixMilli()
	raw, v := gatewaySample(start)
	line := raw.Remote[0].Events
	late := line[1]
	late.ID, late.Seen, late.Observed, late.Available = "delayed", raw.Synced+1, start+1, start+10
	late.X, late.Pelican = common.GetPointer(0), common.GetPointer(false)
	fp := qualityProbe{ID: "fingerprint", Observed: raw.Synced - 1, Seen: raw.Synced, Status: "ok", Fingerprint: common.GetPointer(true)}
	fp.Scope = "fp"
	raw.Remote[0].Events = []qualityProbe{late, line[2], fp, line[1], line[2]}
	require.NoError(t, raw.index(raw.Synced))
	f, err := raw.mapped(v, raw.Synced+10)
	require.NoError(t, err)
	require.Equal(t, 1, f.Duplicates)
	b := f.Bindings[0]
	p := pools.ShortDefaults("F")
	var c replayCursor
	c.advanceCadence(p, f.streams[b], line[2].Seen-1)
	require.Equal(t, 1, c.state.Good)
	require.Equal(t, "start", c.last.ID)
	c.advanceCadence(p, f.streams[b], raw.Synced+10)
	require.Equal(t, "test", c.last.ID)
	require.Equal(t, 2, c.state.Good)
	require.Equal(t, "fingerprint", c.fp.ID)
	require.Equal(t, 100., c.state.H)
	c.advanceCadence(p, f.streams[b], raw.Synced+10)
	require.Equal(t, 2, c.state.Good)
	broken := line[2]
	broken.X = common.GetPointer(0)
	raw.Remote[0].Events = append(raw.Remote[0].Events, broken)
	_, err = raw.mapped(v, raw.Synced+10)
	require.Error(t, err, "conflicting duplicates must reject publication")
}

func TestGatewayNightWindowRequiresPriorSuccessAndCurrentPrice(t *testing.T) {
	// Last dual probe at 01:50 Beijing. The instantaneous score has expired
	// by the next hour. The price is independently refreshed by the reader.
	start := time.Date(2026, 12, 31, 17, 20, 0, 0, time.UTC).UnixMilli()
	for _, tc := range []struct {
		name    string
		elapsed int64
		want    bool
	}{
		{"night", 120, true}, {"first_staggered_cycle", 504, true}, {"deadline", 505, false},
		{"price_expired", 100, false}, {"alert", 100, false}, {"review", 100, false},
		{"probe_changed", 100, false}, {"failed_source", 100, false}, {"low", 100, false}, {"single", 100, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			raw, v := gatewaySample(start)
			now := time.UnixMilli(start + tc.elapsed*cadenceMinute)
			cfg := v.Configs["F"]
			s := raw.Remote[0].Latest
			s.RateUntil = common.GetPointer(now.Add(time.Minute))
			switch tc.name {
			case "price_expired":
				s.RateUntil = &now
			case "alert":
				s.Alert = true
			case "review":
				s.Mode = "review"
			case "probe_changed":
				s.Probe = "unseen"
			case "failed_source":
				s.Status = "unavailable"
			case "low":
				last := &raw.Remote[0].Events[2]
				last.X, last.Pelican = common.GetPointer(0), common.GetPointer(false)
			case "single":
				raw.Remote[0].Events = raw.Remote[0].Events[2:]
			}
			f, err := raw.mapped(v, now.UnixMilli())
			require.NoError(t, err)
			require.Nil(t, f.latest[f.Bindings[0]].Score)
			d := poolData{quality: f, now: now}
			l := pools.Lane{Member: cfg.Policy("alias").Members[0], Actual: "actual", LowSample: true}
			d.applyGatewayEvidence(&l, cfg, "alias", true, v.Settings)
			if tc.want {
				require.Equal(t, "dmit_window", l.QualitySource)
				require.Equal(t, 2, l.QualityN)
				require.Equal(t, start/1000+505*60, l.QualityUntil)
				require.Greater(t, l.QualityUntil, now.Unix())
				require.NotNil(t, l.Cost)
			} else {
				require.Nil(t, l.Q)
			}
		})
	}
}

func TestGatewayDedicatedReaderRejectsUnscopedHistory(t *testing.T) {
	now := time.UnixMilli(evidenceEpoch + 100)
	e := cadenceGold("a", evidenceEpoch, 100)
	rt := poolRuntime{requireActive: true}
	path := filepath.Join(privateQualityHistoryTestDir(t), "untrusted.json")
	f := qualityFile{Schema: 3, Source: "dmit_v2", Synced: now.UnixMilli(), Bindings: []qualityBinding{e.qualityBinding}, Events: []qualityProbe{e}}
	data, err := common.Marshal(f)
	require.NoError(t, err)
	require.NoError(t, os.WriteFile(path, data, 0600))
	t.Setenv("QUALITY_REPLAY_PATH", path)
	got, status := rt.readEvidence(t.Context(), now, &poolView{})
	require.Nil(t, got)
	require.Equal(t, "unavailable", status)
	t.Setenv("QUALITY_REPLAY_PATH", "")
	t.Setenv("QUALITY_HISTORY_PATH", path)
	f.Schema = 2
	f.Events[0].replayEvidence = replayEvidence{}
	data, err = common.Marshal(f)
	require.NoError(t, err)
	require.NoError(t, os.WriteFile(path, data, 0600))
	got, status = rt.readEvidence(t.Context(), now, &poolView{})
	require.Nil(t, got)
	require.Equal(t, "unconfigured", status)
	legacy, ok := loadQualityHistory(now)
	require.NotNil(t, legacy)
	require.Equal(t, "dmit_v2", ok)
}

func TestGatewayAlertRecoveryCannotUseProfileEditOrManualGrade(t *testing.T) {
	at := time.Date(2026, 12, 31, 10, 0, 0, 0, time.UTC).UnixMilli()
	cfg := pools.Empty("F")
	cfg.Binding = &pools.Binding{Generation: 1}
	for _, flag := range []string{"alert", "review"} {
		t.Run(flag, func(t *testing.T) {
			gold := cadenceGold("last", at, 100)
			gold.Alert, gold.Review = common.GetPointer(flag == "alert"), common.GetPointer(flag == "review")
			status := qualityProbe{qualityBinding: gold.qualityBinding, Observed: at + 1, Seen: at + 1, ID: "state1", replayEvidence: replayEvidence{Scope: "state", Alert: common.GetPointer(false), Review: common.GetPointer(false)}}
			match := status
			match.ID, match.ForProbe, match.Observed, match.Seen = "state2", "last", at+2, at+2
			f := &qualityFile{strictTime: true, Schema: 3, Source: "dmit_v2", Synced: at + 3, Bindings: []qualityBinding{gold.qualityBinding}, Events: []qualityProbe{match, status, gold}}
			require.NoError(t, f.index(at+3))
			for _, profile := range []string{pools.Conservative, pools.Balanced, pools.Aggressive} {
				p, _ := pools.ShortPreset("F", profile)
				cfg.Short = &p
				plan := evidencePlan()
				plan.Lanes[0].QualitySource = "manual"
				require.NoError(t, protectPlan(t.Context(), plan, cfg, f, time.UnixMilli(at+1)))
				require.True(t, plan.ShortApplied)
				assert.Zero(t, plan.Lanes[0].Share)
				require.NotNil(t, plan.Lanes[0].Short.State)
				assert.Equal(t, 100, plan.Lanes[0].Short.State.X)
				assert.Equal(t, "stop", plan.Lanes[0].Short.State.Mode)
				other := evidencePlan()
				assert.True(t, clearsExistingPause(plan, other))
				assert.False(t, clearsExistingPause(plan, plan))
				require.NoError(t, protectPlan(t.Context(), other, cfg, f, time.UnixMilli(at+2)))
				assert.Zero(t, other.Lanes[0].Share, "clearance cannot re-count the original full score")
				assert.Equal(t, "stop", other.Lanes[0].Short.State.Mode)
				assert.Zero(t, other.Lanes[0].Short.State.Good)
				for i := range p.OpenN {
					next := cadenceGold(string(rune('a'+i)), at+int64(i+1)*5*cadenceMinute, 100)
					next.Alert, next.Review = common.GetPointer(false), common.GetPointer(false)
					f.streams[gold.qualityBinding] = append(f.streams[gold.qualityBinding], next)
				}
				ramp := evidencePlan()
				ramp.Lanes[0].QualitySource = "manual"
				require.NoError(t, protectPlan(t.Context(), ramp, cfg, f, time.UnixMilli(at+int64(p.OpenN)*5*cadenceMinute)))
				require.True(t, ramp.ShortApplied)
				assert.Equal(t, "ramp", ramp.Lanes[0].Short.State.Mode)
				assert.Equal(t, float64(p.Step), ramp.Lanes[0].Short.State.H)
				f.streams[gold.qualityBinding] = f.streams[gold.qualityBinding][:3]
			}
		})
	}
}

func TestGatewayPlanPreviewReplayAgreement(t *testing.T) {
	start := time.Date(2026, 12, 31, 10, 0, 0, 0, time.UTC).UnixMilli()
	for _, id := range pools.IDs {
		for _, profile := range []string{pools.Conservative, pools.Balanced, pools.Aggressive} {
			t.Run(id+"/"+profile, func(t *testing.T) {
				cfg := pools.Empty(id)
				cfg.Binding = &pools.Binding{Generation: 1}
				policy, ok := pools.ShortPreset(id, profile)
				require.True(t, ok)
				cfg.Short = &policy
				cfg.Profile = profile
				now := time.UnixMilli(start + 5*cadenceMinute + 100)
				plan := evidencePlan()
				plan.Profile, plan.Plan.Profile = profile, profile
				plan.ID, plan.Pool, plan.Version = "frozen", id, 14
				plan.Rules = pools.Defaults(id).Rules
				plan.AsOf, plan.AsOfMS, plan.ValidUntil = now.Unix(), now.UnixMilli(), now.Add(10*time.Minute).Unix()
				plan.Plan.Projected = common.GetPointer(90.)
				plan.Plan.CachePlan = common.GetPointer(90.)
				plan.Plan.Basis = &pools.AllocationBasis{Quality: []float64{.6, .4}, Calibrated: []float64{.3, .7}, Economy: []float64{.2, .8}}
				plan.Plan.Shares = plan.Plan.Basis.SharesFor(profile)
				f := &qualityFile{Schema: replaySchema, Source: "dmit_v2", strictTime: true, Synced: now.UnixMilli()}
				for i := range plan.Lanes {
					lane := &plan.Lanes[i]
					lane.Share, lane.Reason = plan.Plan.Shares[i], "eligible"
					b := evidenceBinding()
					b.Channel, b.Pool, b.From = lane.ID, id, start
					f.Bindings = append(f.Bindings, b)
					for j := range 2 {
						x := 100
						if i == 0 && j == 1 {
							x = 0
						}
						e := cadenceGold([]string{"initial", "later"}[j], start+int64(j)*5*cadenceMinute, x)
						e.qualityBinding = b
						e.Alert, e.Review = common.GetPointer(false), common.GetPointer(false)
						f.Events = append(f.Events, e)
					}
				}
				require.NoError(t, f.index(now.UnixMilli()))
				require.NoError(t, protectPlan(t.Context(), plan, cfg, f, now))
				require.True(t, plan.ShortApplied)
				once := poolHash(plan)
				require.NoError(t, protectPlan(t.Context(), plan, cfg, f, now))
				require.Equal(t, once, poolHash(plan))
				preview := projectProfile(plan, profile)
				require.Len(t, preview.Shares, 2)
				d := frozenQuality{pool: id, model: plan.Model, meta: historyMeta{DualCadence: true, Source: "dmit_v2", From: plan.AsOfMS, To: plan.AsOfMS + 1}, current: policy, lines: f.Bindings, plans: []*pools.Snapshot{plan}}
				for _, b := range d.lines {
					d.meta.Accounts = append(d.meta.Accounts, historyAccount{ID: poolHash(b)})
					d.probes = append(d.probes, f.streams[b])
				}
				require.NoError(t, d.timeline())
				out, err := d.compare(t.Context(), 1, policy, profile)
				require.NoError(t, err)
				require.Len(t, out.Rows, 1)
				row := out.Rows[0]
				require.Equal(t, plan.ID, row.PlanID)
				for i, l := range row.Lanes {
					require.NotNil(t, l.Current.Feasible)
					require.NotNil(t, l.Adjusted.Feasible)
					assert.InDelta(t, plan.Lanes[i].Share, preview.Shares[i], 1e-9)
					assert.InDelta(t, plan.Lanes[i].Share*100, *l.Current.Feasible, 1e-8)
					assert.InDelta(t, *l.Current.Feasible, *l.Adjusted.Feasible, 1e-8)
					assert.InDelta(t, plan.Lanes[i].Short.State.H, *l.Current.H, 1e-8)
					assert.InDelta(t, plan.Lanes[i].BaseShare()*100, *l.Base, 1e-8)
					assert.Zero(t, l.Total)
				}
			})
		}
	}
}

func TestGatewaySuggestionsRequireIndependentConfirmation(t *testing.T) {
	_, v := gatewaySample(time.Now().UnixMilli())
	target := v.Catalog[12]
	target.ID, target.Revision, target.Groups = 53, "target-1", []string{"rapid"}
	v.Catalog[53] = target
	edit := mappingEdit{Channel: 53, Model: "alias", Actual: "actual", Remote: 33, Revision: "target-1", RemoteRevision: "remote-a"}
	_, _, ok := qualityLinkAnchor(v, edit)
	require.False(t, ok, "same name or model is insufficient")
	v.equivalent = map[int]string{12: "proof", 53: "proof"}
	m, g, ok := qualityLinkAnchor(v, edit)
	require.True(t, ok)
	assert.Equal(t, 12, m.Channel)
	assert.Equal(t, "flagship", g)
	wrong := edit
	wrong.RemoteRevision = "remote-b"
	_, _, ok = qualityLinkAnchor(v, wrong)
	require.False(t, ok)
	src := v.Catalog[12]
	src.Revision = "new-local"
	v.Catalog[12] = src
	_, _, ok = qualityLinkAnchor(v, edit)
	require.False(t, ok)
	src.Revision = "local-3"
	v.Catalog[12] = src
	cfg := v.Configs["F"]
	cfg.QualityMappings[0].Source = "verified_pair"
	_, _, ok = qualityLinkAnchor(v, edit)
	require.False(t, ok)
	cfg.QualityMappings[0].Source = "operator"
	conflict := cfg.QualityMappings[0]
	conflict.Remote = 77
	cfg.QualityMappings = append(cfg.QualityMappings, conflict)
	v.Configs["F"] = cfg
	_, _, ok = qualityLinkAnchor(v, edit)
	require.False(t, ok, "conflicting confirmations must not create suggestions")
}

func TestGatewayPelicanWithoutSameProbeFingerprintKeepsIndependentFP(t *testing.T) {
	start := time.Date(2026, 12, 31, 10, 0, 0, 0, time.UTC).UnixMilli()
	fp := qualityProbe{Observed: start, at: start + 1000, ID: "fp-distinct", Fingerprint: common.GetPointer(false)}
	fp.Scope = "fp"
	gold := cadenceGold("separate-gold", start+cadenceMinute, 100)
	// A batch can point to a newer FP result. The reader does not attach
	// its observation or timestamp to this distinct Pelican detail.
	gold.Fingerprint = nil
	line := []qualityProbe{fp, gold}
	d := frozenQuality{meta: historyMeta{From: start, To: gold.at + 1000, DualCadence: true}, lines: []qualityBinding{gold.qualityBinding}, probes: [][]qualityProbe{line}}
	require.NoError(t, d.timeline())
	require.Equal(t, 1, d.meta.Valid)
	assert.Equal(t, 1, d.meta.Fingerprints)
	var c replayCursor
	c.advanceCadence(pools.ShortDefaults("F"), line, gold.at)
	var lane shortLane
	c.signals(&lane, gold.at)
	assert.True(t, lane.Observed)
	assert.False(t, lane.FPObserved)
	assert.Equal(t, common.GetPointer(false), lane.Fingerprint)
	assert.Equal(t, start, lane.FingerprintMS)
	assert.Equal(t, common.GetPointer(100), c.cadencePoint(gold.at, true).X)
}

func TestGatewayPelicanAfterBindingExcludesPreBindingFingerprint(t *testing.T) {
	start := time.Date(2026, 12, 31, 10, 0, 0, 0, time.UTC).UnixMilli()
	raw, v := gatewaySample(start)
	raw.Remote[0].Events[1].FPTime = start - 800
	require.NoError(t, raw.index(raw.Synced))
	f, err := raw.mapped(v, raw.Synced)
	require.NoError(t, err)
	line := f.streams[f.Bindings[0]]
	require.Len(t, line, 2)
	assert.Nil(t, line[0].Fingerprint)
	assert.Zero(t, line[0].FPTime)
	assert.Equal(t, common.GetPointer(100), line[0].X)
	assert.Equal(t, start-800, raw.Remote[0].Events[1].FPTime)
}

func TestGatewayReadOnlyFeedDoesNotAcceptLegacyRefresh(t *testing.T) {
	r := newPoolRuntime(nil)
	r.requireActive, r.operational = true, true
	prev := schedulerPools.Swap(r)
	defer schedulerPools.Store(prev)
	_, err := PoolQualityWrite(t.Context(), 1, "quality-fetch", "action-one", []byte("{}"))
	require.ErrorIs(t, err, errQualityRefreshDisabled)
}

func TestGatewayHistoricalRateRequiresSameCredentialAndUnit(t *testing.T) {
	const now = int64(1_800_000_000)
	old := evidencePlan()
	old.AsOf, old.ID, old.Generation, old.PricingBasis, old.Scale = now-600, "older", 4, rateUnit, 1_000_000
	old.Lanes[0].Cost, old.Lanes[0].CostUntil = common.GetPointer(int64(75000)), now-500
	current := *old
	current.AsOf, current.ID = now, "latest"
	current.Lanes = append([]pools.Lane(nil), old.Lanes...)
	current.Lanes[0].Cost, current.Lanes[0].CostUntil = common.GetPointer(int64(82000)), now+100
	require.Equal(t, .075, openingRates(&current, old)[old.Lanes[0].ID])
	for _, change := range []func(*pools.Snapshot){
		func(s *pools.Snapshot) { s.ID = old.ID }, func(s *pools.Snapshot) { s.AsOf = old.AsOf - 1 },
		func(s *pools.Snapshot) { s.Generation++ }, func(s *pools.Snapshot) { s.Model = "other" },
		func(s *pools.Snapshot) { s.PricingBasis = "other" }, func(s *pools.Snapshot) { s.Scale = 0 },
		func(s *pools.Snapshot) { s.Lanes[0].Revision = "changed" }, func(s *pools.Snapshot) { s.Lanes[0].Actual = "changed" },
		func(s *pools.Snapshot) { s.Lanes[0].Cost = nil },
	} {
		other := current
		other.Lanes = append([]pools.Lane(nil), current.Lanes...)
		change(&other)
		require.NotContains(t, openingRates(&other, old), old.Lanes[0].ID)
	}
	old.Lanes[0].CostUntil = old.AsOf
	require.NotContains(t, openingRates(&current, old), old.Lanes[0].ID)
}

func TestGatewayCommonValueCannotSelectAnArbitraryModel(t *testing.T) {
	var value *float64
	var source string
	foldMeasurement(&value, &source, 1, common.GetPointer(90.), "measured")
	require.Equal(t, 90., *value)
	foldMeasurement(&value, &source, 2, common.GetPointer(90.), "measured")
	require.Equal(t, 90., *value)
	foldMeasurement(&value, &source, 3, common.GetPointer(91.), "measured")
	require.Nil(t, value)
	foldMeasurement(&value, &source, 4, common.GetPointer(90.), "measured")
	require.Nil(t, value)
	require.Empty(t, source)
	foldMeasurement(&value, &source, 1, common.GetPointer(0.), "measured")
	require.NotNil(t, value)
	foldMeasurement(&value, &source, 2, common.GetPointer(0.), "manual")
	require.Nil(t, value)
}

func TestGatewayNeverAcceptsStationBindingOrManualProbes(t *testing.T) {
	rt := &poolRuntime{requireActive: true}
	_, v := gatewaySample(time.Now().UnixMilli())
	cfg := v.Configs["F"]
	require.ErrorContains(t, rt.bind(nil, v, &cfg, pools.Binding{}), "fixed_gateway_binding")
	t.Setenv("HC_V7_DISABLE_PROBES", "true")
	require.ErrorContains(t, RequestManualChannelSchedulerProbe(12, "alias", "flagship"), "probes_disabled")
	t.Setenv("HC_V7_DISABLE_PROBES", "false")
	t.Setenv("HC_V7_REQUIRE_ACTIVE", "true")
	require.True(t, SchedulerProbesDisabled())
	t.Setenv("HC_V7_REQUIRE_ACTIVE", "false")
	require.False(t, SchedulerProbesDisabled())
}

func TestGatewayMeasuredVolumeFollowsCredentialAndModel(t *testing.T) {
	at := time.Now()
	from := at.Add(-time.Hour)
	_, v := gatewaySample(at.UnixMilli())
	cfg := v.Configs["F"]
	d := poolData{measure: v.Catalog, measureFrom: from, now: at}
	add := func(rev, actual string, count int, cached int64) {
		for i := range count {
			e := poolEvent{PoolID: cfg.ID, Model: "alias", ChannelID: 12, Revision: rev, Actual: actual, Stamp: at.UnixMilli() - 100, Phase: "dispatch", RequestID: "one", Attempt: 1, First: true}
			d.traffic = append(d.traffic, e)
			e.Phase, e.Outcome, e.Latency = "outcome", "completed", 270
			if i == 1 {
				e.Outcome = "failed"
			}
			if i == 2 {
				e.Attribution = "client_or_network"
				e.Outcome = "timeout"
			}
			d.traffic = append(d.traffic, e)
			e.Phase, e.Input, e.Cached = "final", 100, cached
			d.traffic = append(d.traffic, e)
		}
	}
	add("old", "actual", 1, 80)
	add("local-3", "peer", 1, 90)
	before, err := d.stats(cfg, "alias", from, at, nil)
	require.NoError(t, err)
	require.Empty(t, before.Measurements)
	add("local-3", "actual", 3, 0)
	got, err := d.stats(cfg, "alias", from, at, nil)
	require.NoError(t, err)
	m := got.Measurements[12]
	require.NotNil(t, m)
	require.Equal(t, int64(3), m.Attempts)
	require.Equal(t, common.GetPointer(60.), m.FirstShare)
	require.Equal(t, common.GetPointer(0.), m.Cache)
	require.Equal(t, common.GetPointer(50.), m.Success)
	require.Equal(t, common.GetPointer(int64(270)), m.Latency)
	require.Nil(t, m.latencies)
	require.Equal(t, int64(5), got.First, "the whole history still includes older identities")
}

func TestGatewaySummaryCacheRequiresSamePlanAndCredentialScope(t *testing.T) {
	var cache summaryCache
	at := time.Date(2026, 12, 31, 15, 59, 57, 0, time.UTC)
	key := summaryKey{pool: "K", model: "alias", plan: &pools.Snapshot{ValidUntil: at.Unix() + 60}, catalog: "revision", window: "24h"}
	cache.put(key, at, map[string]any{"window": "24h"})
	require.NotNil(t, cache.get(key, at.Add(time.Second)))
	require.Nil(t, cache.get(key, at.Add(3*time.Second)), "do not carry yesterday's summary into the new day")
	require.Nil(t, cache.get(key, at.Add(5*time.Second)))
	for _, change := range []func(*summaryKey){
		func(k *summaryKey) { k.plan = &pools.Snapshot{} },
		func(k *summaryKey) { k.catalog = "new" },
		func(k *summaryKey) { k.epoch++ },
		func(k *summaryKey) { k.version++ },
		func(k *summaryKey) { k.model = "other" },
	} {
		q := key
		change(&q)
		require.Nil(t, cache.get(q, at))
	}
}

func TestGatewayFirstWarningNeedsNewEvidence(t *testing.T) {
	at := time.Date(2026, 12, 31, 10, 0, 0, 0, time.UTC).UnixMilli()
	for _, id := range pools.IDs {
		for _, profile := range []string{pools.Conservative, pools.Balanced, pools.Aggressive} {
			t.Run(id+"/"+profile, func(t *testing.T) {
				policy, _ := pools.ShortPreset(id, profile)
				first := cadenceGold("first", at, 100)
				first.Alert, first.Review = common.GetPointer(true), common.GetPointer(false)
				clear := qualityProbe{qualityBinding: first.qualityBinding, ID: "status", Observed: at + 1, Seen: at + 1, replayEvidence: replayEvidence{Scope: "state", ForProbe: "first", Alert: common.GetPointer(false), Review: common.GetPointer(false)}}
				fp := qualityProbe{qualityBinding: first.qualityBinding, ID: "fp", Observed: at + 2, Seen: at + 2, Fingerprint: common.GetPointer(true), replayEvidence: replayEvidence{Scope: "fp"}}
				late := cadenceGold("older", at-1, 100)
				late.Seen = at + 3
				f := &qualityFile{strictTime: true, Schema: 3, Synced: at + 4, Bindings: []qualityBinding{first.qualityBinding}, Events: []qualityProbe{first, clear, fp, first, late}}
				require.NoError(t, f.index(at+4))
				require.Equal(t, 1, f.Duplicates)
				line := f.streams[first.qualityBinding]
				var c replayCursor
				for _, e := range line {
					c.advanceCadence(policy, line, e.at)
					require.NotNil(t, c.state)
					require.Equal(t, "stop", c.state.Mode)
					require.Zero(t, c.state.Good)
				}
				for i := range policy.OpenN + 5 {
					next := cadenceGold(string(rune('a'+i)), at+int64(i+1)*5*cadenceMinute, 100)
					next.Alert, next.Review = common.GetPointer(false), common.GetPointer(false)
					line = append(line, next)
					c.advanceCadence(policy, line, next.at)
					var all replayCursor
					all.advanceCadence(policy, line, next.at)
					require.Equal(t, all.state, c.state)
					require.Equal(t, float64(min(100, max(0, i+2-policy.OpenN)*policy.Step)), c.state.H)
				}
				assert.Equal(t, "live", c.state.Mode)
			})
		}
	}
}

func TestGatewayReviewBeforeFirstScore(t *testing.T) {
	at := time.Date(2026, 12, 31, 10, 0, 0, 0, time.UTC).UnixMilli()
	policy := pools.ShortDefaults("K")
	notice := qualityProbe{at: at, Observed: at, ID: "review", replayEvidence: replayEvidence{Scope: "state", Review: common.GetPointer(true)}}
	first := cadenceGold("first", at+cadenceMinute, 100)
	first.Alert, first.Review = common.GetPointer(false), common.GetPointer(false)
	line := []qualityProbe{notice, first}
	var c replayCursor
	c.advanceCadence(policy, line, at)
	pt := c.cadencePoint(at, false)
	assert.Nil(t, pt.X)
	assert.Nil(t, pt.S)
	require.NotNil(t, pt.HeldH)
	assert.Zero(t, *pt.HeldH)
	data, err := common.Marshal(c.state)
	require.NoError(t, err)
	assert.NotContains(t, string(data), "\"x\"")
	c.advanceCadence(policy, line, first.at)
	require.Equal(t, "stop", c.state.Mode)
	assert.Equal(t, 1, c.state.Good)
	assert.Equal(t, 100., c.state.S)
}

func TestGatewayRestartAndInvalidPublication(t *testing.T) {
	start := time.Date(2026, 12, 31, 10, 0, 0, 0, time.UTC).UnixMilli()
	raw, v := gatewaySample(start)
	path := filepath.Join(privateQualityHistoryTestDir(t), "gateway.json")
	t.Setenv("QUALITY_REPLAY_PATH", path)
	write := func(f *qualityFile) {
		data, err := common.Marshal(f)
		require.NoError(t, err)
		require.NoError(t, os.WriteFile(path+".tmp", data, 0600))
		require.NoError(t, os.Rename(path+".tmp", path))
	}
	line := &raw.Remote[0]
	line.Events[2].Review = common.GetPointer(true)
	line.Latest.Mode = "review"
	write(raw)
	now := time.UnixMilli(raw.Synced)
	cfg := v.Configs["F"]
	rt := &poolRuntime{requireActive: true}
	check := func(want string) {
		f, status := rt.readEvidence(t.Context(), now, v)
		require.Equal(t, want, status)
		require.NotNil(t, f)
		s := evidencePlan()
		s.Lanes[0].QualitySource = "manual"
		require.NoError(t, protectPlan(t.Context(), s, cfg, f, now))
		require.True(t, s.ShortApplied)
		require.Equal(t, "stop", s.Lanes[0].Short.State.Mode)
		require.Zero(t, s.Lanes[0].Share)
	}
	check("dmit_v2")
	rt = &poolRuntime{requireActive: true}
	check("dmit_v2")
	older, _ := gatewaySample(start - 1000)
	write(older)
	check("unavailable")
	invalid, _ := gatewaySample(start + 10)
	invalid.Remote[0].Events = append(invalid.Remote[0].Events, line.Events[2])
	write(invalid)
	check("unavailable")
	require.NoError(t, os.Remove(path))
	check("unavailable")
	rt = &poolRuntime{requireActive: true}
	f, status := rt.readEvidence(t.Context(), now, v)
	require.Nil(t, f)
	require.Equal(t, "unavailable", status)
	d := poolData{now: now, licensed: map[string]bool{"alias": true}}
	s := evidencePlan()
	for i := range s.Lanes {
		s.Lanes[i].QualitySource = "manual"
		d.applyGatewayEvidence(&s.Lanes[i], cfg, "alias", true, v.Settings)
	}
	require.Nil(t, s.Lanes[0].Q, "an unavailable source cannot establish clearance on a cold start")
	require.NotNil(t, s.Lanes[1].Q, "unrelated lane keeps its manual inputs")
	write(raw)
	check("dmit_v2")
}

func TestGatewayMappingRetainsOnlyInitialWarning(t *testing.T) {
	at := time.Date(2026, 12, 31, 7, 30, 0, 0, time.UTC).UnixMilli()
	raw, v := gatewaySample(at)
	cfg := v.Configs["F"]
	cfg.QualityMappings[0].InitialReview = true
	f, err := raw.mapped(v, raw.Synced)
	require.NoError(t, err)
	b := f.Bindings[0]
	line := f.streams[b]
	require.Len(t, line, 3)
	var c replayCursor
	p := cfg.ShortFor("alias")
	c.advanceCadence(p, line, at)
	require.Equal(t, common.GetPointer(true), c.review)
	require.Nil(t, c.cadencePoint(at, false).X)
	c.advanceCadence(p, line, at+1500)
	require.Equal(t, "stop", c.state.Mode)
	require.Equal(t, 1, c.state.Good)
	c.advanceCadence(p, line, raw.Synced)
	require.Equal(t, float64(p.Step), c.state.H)
	raw.Remote[0].Revision = "new"
	other, err := raw.mapped(v, raw.Synced)
	require.NoError(t, err)
	require.Empty(t, other.Bindings)
	require.Empty(t, other.streams)
}

func TestGatewayLateStateCannotClearLaterReview(t *testing.T) {
	at := time.Date(2026, 12, 31, 7, 30, 0, 0, time.UTC).UnixMilli()
	gold := cadenceGold("one", at, 100)
	gold.Alert, gold.Review = common.GetPointer(false), common.GetPointer(false)
	status := qualityProbe{Observed: at + 4, at: at + 4, replayEvidence: replayEvidence{ForProbe: "one", Scope: "state", Review: common.GetPointer(true), Alert: common.GetPointer(false)}}
	delayed := status
	delayed.Observed, delayed.at, delayed.Review = at+1, at+5, common.GetPointer(false)
	var c replayCursor
	c.advanceCadence(pools.ShortDefaults("R"), []qualityProbe{gold, status, delayed}, at+5)
	require.True(t, *c.review)
	require.Zero(t, c.state.H)
	require.Equal(t, "stop", c.state.Mode)
}

func TestGatewayHandoffAgreement(t *testing.T) {
	start := time.Date(2026, 12, 31, 10, 0, 0, 0, time.UTC).UnixMilli()
	now := time.UnixMilli(start + 5*cadenceMinute + 100)
	cfg := pools.Empty(pools.Flagship)
	cfg.Binding = &pools.Binding{Generation: 1}
	cfg.Profile = pools.Balanced
	policy := cfg.ShortFor("alias")
	p := evidencePlan()
	p.ID, p.Version, p.Projection, p.Weights = "published", 7, pools.StandbyProjection, pools.WeightVersion
	p.Profile, p.AsOf, p.AsOfMS, p.ValidUntil = pools.Balanced, now.Unix(), now.UnixMilli(), now.Unix()+600
	p.Inputs = &pools.PlanningContext{Admission: []string{"eligible", "eligible"}, Inherited: true}
	f := &qualityFile{Schema: replaySchema, Source: "dmit_v2", strictTime: true, Synced: p.AsOfMS}
	for i := range p.Lanes {
		l := &p.Lanes[i]
		l.Reason, l.QualitySource, l.Quality, l.LowSample = "eligible", "dmit_dual", "normal", i == 1
		l.ValidUntil = now.Unix() + int64(580-440*i)
		b := evidenceBinding()
		b.Channel, b.From = l.ID, start
		f.Bindings = append(f.Bindings, b)
		for j := range 2 {
			score := 100
			if j == 1 && i == 0 {
				score = 0
			}
			e := cadenceGold([]string{"first", "new"}[j], start+int64(j)*5*cadenceMinute, score)
			e.qualityBinding = b
			e.Alert, e.Review = common.GetPointer(false), common.GetPointer(false)
			f.Events = append(f.Events, e)
		}
	}
	require.NoError(t, f.index(p.AsOfMS))
	p, err := replayRules(t.Context(), p, p.Rules, false)
	require.NoError(t, err)
	require.Equal(t, []float64{1, 0}, p.Plan.Shares)
	require.NoError(t, protectPlan(t.Context(), p, cfg, f, now))
	require.Equal(t, p.Lanes[1].ValidUntil, p.ValidUntil)
	require.True(t, p.Lanes[1].Short.Standby)
	require.Contains(t, p.Warnings, "quality_standby")
	require.InDeltaSlice(t, []float64{.08, .92}, p.Plan.Shares, 1e-9)
	// Preview a distinct preset on the same basis, keeping the current H.
	require.InDeltaSlice(t, p.Plan.Shares, projectProfile(p, pools.Aggressive).Shares, 1e-9)
	raw, err := common.Marshal(persistedPlan(p))
	require.NoError(t, err)
	var saved planRecord
	require.NoError(t, common.Unmarshal(raw, &saved))
	saved.Snapshot.Inputs = saved.Context
	require.Equal(t, pools.StandbyProjection, saved.Projection)
	d := frozenQuality{pool: p.Pool, model: p.Model, meta: historyMeta{DualCadence: true, Source: "dmit_v2", From: p.AsOfMS, To: p.AsOfMS + 1}, current: policy, lines: f.Bindings}
	require.NoError(t, d.retainPlan(&saved.Snapshot))
	for _, b := range d.lines {
		d.meta.Accounts = append(d.meta.Accounts, historyAccount{ID: poolHash(b)})
		d.probes = append(d.probes, f.streams[b])
	}
	require.NoError(t, d.timeline())
	out, err := d.compare(t.Context(), 1, policy, p.Profile)
	require.NoError(t, err)
	require.Len(t, out.Rows, 1)
	for i, l := range out.Rows[0].Lanes {
		require.NotNil(t, l.Current.Feasible)
		require.NotNil(t, l.Adjusted.Feasible)
		require.InDelta(t, p.Lanes[i].Share*100, *l.Current.Feasible, 1e-8)
		require.InDelta(t, *l.Current.Feasible, *l.Adjusted.Feasible, 1e-8)
	}
	recomputed, err := replayRules(t.Context(), &saved.Snapshot, p.Rules, false)
	require.NoError(t, err)
	require.NoError(t, protectPlan(t.Context(), recomputed, cfg, f, now))
	require.InDeltaSlice(t, p.Plan.Shares, recomputed.Plan.Shares, 1e-9)
	// Between receipt of a new observation and the next publication, the
	// prior plan remains immutable while both projections use the new H.
	d.meta.To += 3000
	next := cadenceGold("another-low", p.AsOfMS+1000, 0)
	next.qualityBinding = d.lines[0]
	next.at = next.Observed
	next.Alert, next.Review = common.GetPointer(true), common.GetPointer(false)
	d.probes[0] = append(d.probes[0], next)
	d.times = nil
	require.NoError(t, d.timeline())
	transitional, err := d.compare(t.Context(), 2, policy, p.Profile)
	require.NoError(t, err)
	require.Len(t, transitional.Rows, 2)
	changed := transitional.Rows[1]
	assert.Equal(t, p.AsOfMS, changed.PlanAt)
	assert.Greater(t, changed.At, changed.PlanAt)
	low := changed.Lanes[0]
	require.NotNil(t, low.Planned)
	require.NotNil(t, low.Current.Feasible)
	require.NotNil(t, low.Adjusted.Feasible)
	assert.InDelta(t, 8, *low.Planned, 1e-8)
	assert.Zero(t, *low.Current.Feasible)
	assert.Equal(t, *low.Current.Feasible, *low.Adjusted.Feasible)
}

func TestGatewayLowerTierNotBlockedByIneligibleLeader(t *testing.T) {
	for _, reason := range []string{"missing_cost", "missing_quality", "quality_hold", "not_authorized", "loss"} {
		t.Run(reason, func(t *testing.T) {
			p := evidencePlan()
			p.Projection = pools.StandbyProjection
			leader, peer := &p.Lanes[0], &p.Lanes[1]
			leader.Reason, peer.Reason, peer.LowSample = reason, "eligible", true
			switch reason {
			case "missing_cost":
				leader.Cost = nil
			case "missing_quality":
				leader.Q = nil
			case "loss":
				leader.Reason, leader.Cost = "eligible", common.GetPointer(*p.Revenue+1)
			}
			in := buildLongInput(p, pools.Defaults(pools.Flagship))
			require.Equal(t, "down", in.Accounts[0].State)
			require.Equal(t, "normal", in.Accounts[1].State)
		})
	}
}

func TestGatewayRosterRevisionAndDisappearance(t *testing.T) {
	f, _ := gatewaySample(time.Now().UnixMilli() - 40*cadenceMinute)
	live, err := activeRoster(f)
	require.NoError(t, err)
	initial := reconcileRoster(nil, live, f.Synced)
	require.Len(t, initial, 1)
	first := initial[0]
	first.Channel, first.Local = 87, "local"
	first.Models = append(first.Models, "removed-model")
	prev := map[int]intakeAccount{33: first}
	updates := reconcileRoster(prev, live, f.Synced+1000)
	require.Len(t, updates, 1)
	assert.Zero(t, updates[0].Absent)
	assert.Equal(t, 87, updates[0].Channel)
	moved := live[33]
	moved.Revision = "replacement"
	version := reconcileRoster(prev, map[int]intakeAccount{33: moved}, f.Synced+2000)
	require.Len(t, version, 1)
	assert.Equal(t, "revision_changed", version[0].Problem)
	assert.False(t, version[0].needsCredential(&poolView{}, &intakeSource{scope: intakeScope{After: 1}}))
	assert.Empty(t, reconcileRoster(prev, nil, f.Synced-1))
	suspect := reconcileRoster(prev, nil, f.Synced+1500)
	require.Len(t, suspect, 1)
	assert.Zero(t, suspect[0].Removed)
	prev[33] = suspect[0]
	assert.Empty(t, reconcileRoster(prev, nil, f.Synced+45000))
	confirmed := reconcileRoster(prev, nil, f.Synced+47000)
	require.Len(t, confirmed, 1)
	assert.Positive(t, confirmed[0].Removed)
	confirmed[0].Decisions = map[int]string{87: "kept"}
	prev[33] = confirmed[0]
	returned := reconcileRoster(prev, live, f.Synced+60000)
	require.Len(t, returned, 1)
	assert.Empty(t, returned[0].Decisions)
	assert.Zero(t, returned[0].Removed)
	assert.False(t, intakeFresh(f, time.UnixMilli(f.Synced+181000)))
	f.MonitorCohort = true
	assert.False(t, intakeFresh(f, time.UnixMilli(f.Synced)))
}

func TestGatewayReassignLegacyChannel(t *testing.T) {
	// Pre-intake channels have no local owner in the roster. Their live
	// credential links prove the approved scope, not the full model catalog.
	f, v := gatewaySample(evidenceEpoch)
	now := time.UnixMilli(f.Synced + 1)
	v.Tokens = map[int]string{1: "F", 2: "K"}
	ch := v.Catalog[12]
	ch.Models = []string{"alias", "retired"}
	v.Catalog[12] = ch
	a := intakeAccount{intakeRef: intakeRef{33, "remote-a"}, Models: []string{"actual"}}
	cmd := intakeCommand{Action: "reassign", Channel: 12, ID: 33, Groups: []string{"K"}, Confirm: true}
	from := v.Configs["F"]
	from.Binding = &pools.Binding{Station: "sub-main", GroupID: 58, Group: "flagship", TokenID: 1, Generation: 1}
	v.Configs[from.ID] = from
	to := pools.Empty("K")
	to.Binding = &pools.Binding{Station: "sub-main", GroupID: 92, Group: "official_k", TokenID: 2, Generation: 8}
	p := pools.Defaults("K")
	p.Model = "alias"
	p.Members = []pools.Member{{ID: 40, Revision: "local-other", Source: "source", Role: "primary"}}
	to.Models[p.Model] = pools.ModelConfig{Current: &p}
	alias := from.QualityMappings[0]
	alias.Channel, alias.Revision, alias.Generation, alias.Account = 40, "local-other", 8, "V7-40"
	to.QualityMappings = []pools.QualityMapping{alias}
	v.Configs["K"] = to
	r := &poolRuntime{}
	view := r.rosterRow(v, a, 12, rosterLinks(v, 33)[12], nil)
	require.Equal(t, "assigned", view.State)
	assert.Equal(t, map[string]int{"K": 40}, view.Conflicts)
	_, _, err := alterIntake(v, cmd, a, f, 1, now)
	require.ErrorContains(t, err, "intake_duplicate_group")
	assert.Zero(t, from.QualityMappings[0].Until)
	// An independent key sharing scores cannot prevent the owner from
	// joining, grant that key ownership, or lose its own pricing identity.
	alias.QualityOnlyRevision, alias.RemoteRevision = alias.RemoteRevision, ""
	to.QualityMappings[0] = alias
	assert.Empty(t, r.rosterRow(v, a, 12, rosterLinks(v, 33)[12], nil).Conflicts)
	next, changes, err := alterIntake(v, cmd, a, f, 1, now)
	require.NoError(t, err)
	assert.Equal(t, map[string][]string{"F": {"alias"}, "K": {"alias"}}, changes)
	assert.Equal(t, []string{"official_k"}, next.Catalog[12].Groups)
	assert.Equal(t, []string{"flagship"}, v.Catalog[12].Groups)
	assert.Zero(t, from.QualityMappings[0].Until)
	assert.Equal(t, now.UnixMilli(), next.Configs["F"].QualityMappings[0].Until)
	require.Len(t, next.Configs["K"].QualityMappings, 2)
	joined := next.Configs["K"].QualityMappings[1]
	assert.Equal(t, alias, next.Configs["K"].QualityMappings[0])
	assert.Equal(t, "alias", joined.Model)
	assert.Equal(t, "actual", joined.Actual)
	assert.Equal(t, now.UnixMilli(), joined.From)
	assert.EqualValues(t, 8, joined.Generation)
	assert.Equal(t, map[int][]pools.QualityMapping{12: {joined}}, rosterLinks(next, 33))
	evidence, err := f.mapped(next, now.UnixMilli())
	require.NoError(t, err)
	for b, events := range evidence.streams {
		if b.Channel == 12 && b.Pool == "K" {
			assert.Empty(t, events, "no grades before the start of the new membership")
		}
	}
	changed := a
	changed.Revision = "new-remote"
	_, _, err = alterIntake(v, cmd, changed, f, 1, now)
	require.ErrorContains(t, err, "intake_mapping_review")
	to.Drains["*"] = map[int]bool{12: true}
	_, _, err = alterIntake(v, cmd, a, f, 1, now)
	require.ErrorContains(t, err, "policy_review_required")
	assert.True(t, to.Drained("alias", 12))
}

func TestGatewayReassignPreservesActiveHolds(t *testing.T) {
	start := int64(evidenceEpoch)
	f, v := gatewaySample(start)
	cfg := v.Configs["F"]
	mc := cfg.Models["alias"]
	mc.Mode = pools.Mode{Mode: pools.Active, RolloutBP: 10000}
	cfg.Models["alias"] = mc
	f.Remote[0].Events = nil
	for i, score := range []int{0, 0, 100, 100, 100, 100, 100, 100} {
		at := start + int64(i)*30*cadenceMinute
		e := cadenceGold("sample-"+strconv.Itoa(i), at, score)
		e.qualityBinding = qualityBinding{}
		e.Alert, e.Review = common.GetPointer(false), common.GetPointer(false)
		e.Seen = at + 1200
		f.Remote[0].Events = append(f.Remote[0].Events, e)
		f.Synced = at + 1600
		cutover := f.Synced + 1
		cfg.QualityMappings[0].Until = cutover
		evidence, err := f.mapped(v, cutover)
		require.NoError(t, err)
		err = checkReassignmentHolds(v, evidence, 12, cutover)
		if i == 1 || i == 2 {
			require.ErrorContains(t, err, "active_plan_infeasible", "a new group cannot release a stop after one pass")
		}
		if i == 7 {
			require.NoError(t, err)
		}
		require.NoError(t, checkReassignmentHolds(v, evidence, 13, cutover))
	}
}

func testIntakeMatrix(t *testing.T, r *poolRuntime) {
	t.Helper()
	ctx := t.Context()
	db := r.db
	oldNow, oldStrict, oldQuality, oldShort := r.now, r.requireActive, r.replays.replay.Load(), r.shortQuality
	defer func() {
		r.now, r.requireActive, r.shortQuality = oldNow, oldStrict, oldShort
		r.replays.replay.Store(oldQuality)
	}()
	now := oldNow().Add(time.Second)
	r.now = func() time.Time { return now }
	r.requireActive, r.shortQuality = true, map[string]bool{"R": true, "F": true, "K": true}
	require.NoError(t, r.renew())
	require.NoError(t, r.reload())
	// Give the pre-existing control lane complete, explicitly synthetic test
	// inputs. A cold lane must never displace it merely by joining the pool.
	for _, pid := range []string{"F", "K"} {
		cfg := r.view.Load().Configs[pid]
		p := cfg.Policy("test-mini")
		require.NotNil(t, p)
		member := p.Members[0]
		input := operationChange{Action: "save", Base: cfg.Version, Reason: "matrix fixture", Model: "test-mini", Entries: []operationOverride{{
			Channel: member.ID, Revision: member.Revision, Model: "test-mini", Actual: "test-actual",
			Cost: common.GetPointer(.10), Q: common.GetPointer(100.), Cache: common.GetPointer(99.),
		}}}
		raw, err := common.Marshal(input)
		require.NoError(t, err)
		_, err = PoolWrite(ctx, 17, "inputs", pid, 0, "intake-input-"+pid, raw)
		require.NoError(t, err)
	}
	require.NoError(t, r.refreshPlans(ctx, true))
	one := intakeRef{112, "rev-one"}
	two := intakeRef{1103, "rev-two"}
	duplicate := intakeRef{1104, "rev-dup"}
	invalid := intakeRef{1105, "rev-invalid"}
	excluded := intakeRef{111, "old"}
	transfers := 0
	src := &intakeSource{scope: intakeScope{After: 1100, Approved: []intakeRef{one}}}
	src.read = func(_ context.Context, refs []intakeRef) ([]intakeCredential, error) {
		transfers++
		require.ElementsMatch(t, []intakeRef{one, two, duplicate, invalid}, refs)
		var creds []intakeCredential
		for _, ref := range refs {
			c := intakeCredential{intakeRef: ref, Base: "https://supplier.invalid/v1", Key: "local-only-" + ref.Revision, Models: []string{"test-mini"}}
			if ref == duplicate {
				c.Key = "local-only-" + one.Revision
			}
			if ref == invalid {
				c.Base = "http://unusable.invalid"
			}
			creds = append(creds, c)
		}
		return creds, nil
	}
	feed := func(refs ...intakeRef) *qualityFile {
		t.Helper()
		f := &qualityFile{Schema: replaySchema, Source: "dmit_v2", Synced: now.UnixMilli() - 100, RemoteFeed: true}
		for _, ref := range refs {
			current := &remoteStatus{Channel: ref.ID, Name: "Same name", Model: "test-mini", Mode: "review", Active: true}
			f.Remote = append(f.Remote, remoteQuality{Channel: ref.ID, Model: "test-mini", Revision: ref.Revision, From: f.Synced - 1000, Latest: current})
		}
		require.NoError(t, f.validateRemote())
		r.replays.replay.Store(f)
		return f
	}
	all := feed(excluded, one, two, duplicate, invalid)
	require.NoError(t, r.updateRoster(ctx, all, src))
	require.NoError(t, r.updateRoster(ctx, all, src))
	assert.Equal(t, 1, transfers)
	read := func(id int) intakeRow {
		t.Helper()
		d, err := r.intakeView(ctx, r.view.Load())
		require.NoError(t, err)
		raw, err := common.Marshal(d)
		require.NoError(t, err)
		assert.NotContains(t, string(raw), "local-only-")
		assert.NotContains(t, string(raw), "/v1")
		for _, row := range d.Rows {
			if row.ID == id {
				return row
			}
		}
		t.Fatalf("missing monitor row %d", id)
		return intakeRow{}
	}
	count := func(table any, col string, cid int) int64 {
		t.Helper()
		var n int64
		require.NoError(t, db.Model(table).Where(col+" = ?", cid).Count(&n).Error)
		return n
	}
	assert.Equal(t, "duplicate_credential", read(duplicate.ID).State)
	assert.Equal(t, "invalid_credential", read(invalid.ID).State)
	assert.Equal(t, "monitor", read(excluded.ID).State)
	waiting := read(one.ID)
	require.Equal(t, "waiting", waiting.State)
	cid := waiting.Channel
	require.NotZero(t, cid)
	assert.NotEqual(t, cid, read(two.ID).Channel)
	assert.Zero(t, count(&model.Ability{}, "channel_id", cid))
	assert.False(t, r.view.Load().Catalog[cid].Enabled)
	assert.Empty(t, rosterLinks(r.view.Load(), one.ID))
	apply := func(key string, cmd intakeCommand) (any, error) {
		t.Helper()
		raw, err := common.Marshal(cmd)
		require.NoError(t, err)
		return PoolIntakeWrite(ctx, 17, key, raw)
	}
	command := func(row intakeRow, action string) intakeCommand {
		return intakeCommand{Action: action, ID: row.ID, Channel: row.Channel, Digest: row.Digest, Confirm: true}
	}
	_, err := apply("intake-no-remove", command(waiting, "delete"))
	require.ErrorContains(t, err, "intake_changed")
	assign := command(waiting, "assign")
	assign.Groups = []string{"F", "K"}
	blocked := assign
	blocked.Confirm = false
	_, err = apply("intake-confirm", blocked)
	require.ErrorContains(t, err, "invalid_intake_request")
	oldR := r.view.Load().Configs["R"].Version
	oldF := r.view.Load().Configs["F"].Version
	first, err := apply("intake-assign", assign)
	require.NoError(t, err)
	again, err := apply("intake-assign", assign)
	require.NoError(t, err)
	assert.Equal(t, first, again)
	assert.Equal(t, int64(2), count(&model.Ability{}, "channel_id", cid))
	assert.Equal(t, oldR, r.view.Load().Configs["R"].Version)
	assert.Equal(t, oldF+1, r.view.Load().Configs["F"].Version)
	assert.Equal(t, "assigned", read(one.ID).State)
	assert.ElementsMatch(t, []string{"F", "K"}, read(one.ID).Groups)
	for _, pid := range assign.Groups {
		cfg := r.view.Load().Configs[pid]
		p := r.currentPlan(pid, "test-mini")
		require.NotNil(t, p)
		assert.Equal(t, cfg.RoutingVersion, p.Version)
		require.NotNil(t, p.Plan)
		assert.True(t, p.ShortApplied)
		assert.Equal(t, pools.Off, cfg.Models["test-mini"].Mode.Mode)
		assert.Equal(t, float64(1), p.Lanes[0].Share)
		assert.Zero(t, p.Lanes[1].Share)
		require.NotEmpty(t, cfg.QualityMappings)
		m := cfg.QualityMappings[len(cfg.QualityMappings)-1]
		assert.Equal(t, cid, m.Channel)
		assert.Equal(t, now.UnixMilli(), m.From)
		assert.True(t, m.InitialReview)
	}
	require.NoError(t, r.reload())
	assert.Equal(t, "assigned", read(one.ID).State)
	// Change just K and verify that the continuing F membership is not
	// re-enrolled or re-priced, even on retries or after a reload.
	now = now.Add(time.Second)
	assigned := read(one.ID)
	keepF := command(assigned, "reassign")
	keepF.Groups = []string{"F"}
	_, err = apply("intake-wrong-state", command(waiting, "reassign"))
	require.ErrorContains(t, err, "intake_changed")
	for _, invalid := range [][]string{nil, {"K", "F"}, {"F", "F"}, {"A"}} {
		bad := keepF
		bad.Groups = invalid
		_, err = apply("intake-invalid-selection", bad)
		require.Error(t, err)
	}
	keptConfig := r.view.Load().Configs["F"]
	keptPlan := r.currentPlan("F", "test-mini").ID
	previous := r.view.Load()
	previousGroup := previous.Catalog[cid].Groups
	result, err := apply("intake-keep-F", keepF)
	require.NoError(t, err)
	assert.Equal(t, []string{"F"}, result.(intakeReceipt).Groups)
	repeated, err := apply("intake-keep-F", keepF)
	require.NoError(t, err)
	assert.Equal(t, result, repeated)
	assert.ElementsMatch(t, []string{"flagship", "official_k"}, previousGroup)
	assert.Equal(t, []string{"F"}, read(one.ID).Groups)
	assert.Equal(t, int64(1), count(&model.Ability{}, "channel_id", cid))
	assert.Equal(t, keptPlan, r.currentPlan("F", "test-mini").ID)
	closedAt := now.UnixMilli()
	oldK := r.view.Load().Configs["K"]
	assert.Equal(t, closedAt, oldK.QualityMappings[len(oldK.QualityMappings)-1].Until)
	assert.False(t, oldK.Allowed("test-mini", cid, true))
	assert.Len(t, r.currentPlan("K", "test-mini").Lanes, 1)
	_, err = apply("intake-stale-assignment", keepF)
	require.ErrorContains(t, err, "intake_changed")
	require.NoError(t, r.reload())
	require.Equal(t, keptConfig, r.view.Load().Configs["F"])
	require.Equal(t, []string{"flagship"}, r.view.Load().Catalog[cid].Groups)
	now = now.Add(time.Second)
	joinK := command(read(one.ID), "reassign")
	joinK.Groups = []string{"F", "K"}
	// A stale ability in the target must never be silently enabled.
	stale := model.Ability{ChannelId: cid, Group: "official_k", Model: "other-model"}
	require.NoError(t, db.Create(&stale).Error)
	// The same transaction removes F before checking K. A rejection in K
	// must restore every previously removed F ability and historical link.
	moveToK := joinK
	moveToK.Groups = []string{"K"}
	_, err = apply("intake-rollback", moveToK)
	require.ErrorContains(t, err, "intake_changed")
	require.NoError(t, r.reload())
	assert.Equal(t, []string{"F"}, read(one.ID).Groups)
	var originalAbility model.Ability
	require.NoError(t, db.Where(&model.Ability{ChannelId: cid, Group: "flagship", Model: "test-mini"}).Take(&originalAbility).Error)
	assert.True(t, originalAbility.Enabled)
	assert.Equal(t, keptConfig, r.view.Load().Configs["F"])
	_, err = apply("intake-join-K", joinK)
	require.ErrorContains(t, err, "intake_changed")
	assert.Equal(t, oldK, r.view.Load().Configs["K"])
	assert.Equal(t, joinK.Digest, read(one.ID).Digest)
	require.NoError(t, db.Delete(&stale).Error)
	// Existing channels can advertise older models outside the fixed key.
	// This is not a new credential, but a previous review is now stale.
	require.NoError(t, db.Model(&model.Channel{}).Where("id = ?", cid).Update("models", "test-mini,retired-model").Error)
	_, err = apply("intake-stale-catalog", joinK)
	require.ErrorContains(t, err, "credential_changed")
	require.NoError(t, r.reload())
	joinK.Digest = read(one.ID).Digest
	_, err = apply("intake-join-K", joinK)
	require.NoError(t, err)
	require.NoError(t, r.reload())
	assert.Equal(t, keptConfig, r.view.Load().Configs["F"])
	assert.Equal(t, keptPlan, r.currentPlan("F", "test-mini").ID)
	assert.ElementsMatch(t, []string{"F", "K"}, read(one.ID).Groups)
	require.Equal(t, "assigned", read(one.ID).State)
	rejoined := r.view.Load().Configs["K"].QualityMappings
	require.Len(t, rejoined, len(oldK.QualityMappings)+1)
	assert.Equal(t, closedAt, rejoined[len(rejoined)-2].Until)
	fresh := rejoined[len(rejoined)-1]
	assert.Equal(t, now.UnixMilli(), fresh.From)
	assert.True(t, fresh.InitialReview)
	assert.Zero(t, fresh.Until)
	assert.Equal(t, "monitor_reassignment", fresh.Source)
	assert.Equal(t, []string{"test-mini", "retired-model"}, r.view.Load().Catalog[cid].Models)
	assert.Equal(t, int64(2), count(&model.Ability{}, "channel_id", cid), "the extra legacy model was not added")
	assert.Len(t, r.currentPlan("K", "test-mini").Lanes, 2)
	assert.Equal(t, 1, transfers)
	var audits []model.PoolRecord
	require.NoError(t, db.Where("kind = ? AND reason = ? AND channel_id = ?", "audit", "intake-reassign", cid).Find(&audits).Error)
	require.Len(t, audits, 2)
	for _, audit := range audits {
		assert.Equal(t, "K", audit.PoolID)
		assert.Contains(t, audit.Document, "previous_pools")
	}
	now = now.Add(time.Second)
	require.NoError(t, r.updateRoster(ctx, feed(excluded), src))
	assert.Equal(t, "checking", read(one.ID).State)
	now = now.Add(time.Minute)
	require.NoError(t, r.renew())
	require.NoError(t, r.updateRoster(ctx, feed(excluded), src))
	removed := read(one.ID)
	require.Equal(t, "removed", removed.State)
	assert.Equal(t, int64(1), count(&model.Channel{}, "id", cid))
	assert.Equal(t, int64(2), count(&model.Ability{}, "channel_id", cid))
	remove := command(removed, "delete")
	feed(one, excluded)
	_, err = apply("intake-no-revive", remove)
	require.ErrorContains(t, err, "intake_changed")
	feed(excluded)
	_, err = apply("intake-keep", command(read(two.ID), "keep"))
	require.NoError(t, err)
	require.NoError(t, r.reload())
	assert.Equal(t, "kept", read(two.ID).State)
	assert.Equal(t, int64(1), count(&model.Channel{}, "id", read(two.ID).Channel))
	_, err = apply("intake-assign", remove)
	require.ErrorContains(t, err, "idempotency_conflict")
	_, err = apply("intake-delete", remove)
	require.NoError(t, err)
	require.NoError(t, r.reload())
	assert.Equal(t, "deleted", read(one.ID).State)
	assert.Zero(t, count(&model.Channel{}, "id", cid))
	assert.Zero(t, count(&model.Ability{}, "channel_id", cid))
	assert.Zero(t, count(&model.PoolCredential{}, "channel_id", cid))
	assert.Equal(t, oldF+2, r.view.Load().Configs["F"].Version)
	assert.Empty(t, rosterLinks(r.view.Load(), one.ID))
	for _, pid := range assign.Groups {
		cfg := r.view.Load().Configs[pid]
		assert.Equal(t, now.UnixMilli(), cfg.QualityMappings[len(cfg.QualityMappings)-1].Until)
	}
	for _, tgt := range []any{&model.PoolRecord{}, &model.PoolFact{}, &model.PoolControl{}} {
		var n int64
		require.NoError(t, db.Model(tgt).Where("document LIKE ?", "%local-only-rev-%").Count(&n).Error)
		assert.Zero(t, n)
	}
	t.Log("approved enrolment, no auto-routing, multi-pool confirmation, restored policy, removal hold, keep, delete and ledger verified")
}
