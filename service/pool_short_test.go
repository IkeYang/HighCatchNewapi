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
	"gorm.io/gorm"
)

func TestShortReplayWindows(t *testing.T) {
	p := pools.ShortDefaults("F")
	d := &frozenQuality{pool: "F", model: "m", current: p}
	require.NoError(t, d.synthetic(2))
	require.NoError(t, d.timeline())
	p.StopN = 3
	out, err := d.run(t.Context(), 1, p)
	require.NoError(t, err)
	require.Len(t, out.Rows, 7)
	for i, row := range out.Rows {
		a, b := row.Lanes[0], row.Lanes[1]
		require.Equal(t, d.meta.From+int64(i)*300000, row.At)
		assert.InDelta(t, 100., *a.Current.Target+*b.Current.Target, 1e-8)
		assert.Equal(t, -1, a.Total)
		assert.Nil(t, a.Planned)
	}
	assert.True(t, out.Rows[2].Lanes[0].Current.Entered)
	assert.False(t, out.Rows[2].Lanes[0].Adjusted.Entered)
	assert.Equal(t, 0., *out.Rows[3].Lanes[0].Current.H)
	assert.Equal(t, 50., *out.Rows[4].Lanes[0].Current.H)
	assert.Equal(t, 100., *out.Rows[5].Lanes[0].Current.H)
	// Re-evaluate pre-window probes with each policy, never borrow an old EWMA.
	d = &frozenQuality{pool: "F", model: "m", current: p}
	require.NoError(t, d.synthetic(0))
	d.meta.From += 600000
	require.NoError(t, d.timeline())
	p.Alpha = .25
	out, err = d.run(t.Context(), 2, p)
	require.NoError(t, err)
	require.Len(t, out.Rows, 3)
	assert.InDelta(t, 19.0751445, *out.Rows[0].Lanes[0].Current.Target, 1e-6)
	assert.InDelta(t, 25.8278, *out.Rows[0].Lanes[0].Adjusted.Target, .01)
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	_, err = d.run(ctx, 3, p)
	require.ErrorIs(t, err, context.Canceled)
}

func testShortChanges(t *testing.T, r *poolRuntime, db *gorm.DB, cid int) {
	t.Helper()
	ctx := t.Context()
	const name = "test-mini"
	before := r.view.Load().Configs
	original := before["F"]
	saved := original.ShortFor("*")
	t.Setenv("QUALITY_HISTORY_PATH", "")
	r.shortQuality["F"] = false
	raw := func(v any) []byte { b, err := common.Marshal(v); require.NoError(t, err); return b }
	now := r.now()
	window := historyWindow{Model: name, From: now.Add(-time.Hour), To: now.Add(time.Second)}
	blank, err := PoolShortAction(ctx, 17, "F", "short-history", raw(window))
	require.NoError(t, err)
	require.Equal(t, "unconfigured", blank.(historyMeta).Source)
	require.Empty(t, blank.(historyMeta).Accounts)
	t.Run("isolated monitor and archive", func(t *testing.T) {
		testLabHistory(t, r, window)
	})
	// Capture an actual plan/dispatch association in this isolated test database.
	plan := r.currentPlan("F", name)
	require.NotNil(t, plan.Plan)
	require.Equal(t, cid, plan.Lanes[0].ID)
	b := qualityBinding{Pool: "F", Account: "masked", Generation: strconv.FormatInt(original.Binding.Generation, 10), Channel: cid, Actual: plan.Lanes[0].Actual, Revision: plan.Lanes[0].Revision, From: window.From.UnixMilli(), Model: name}
	stamp := now.UnixMilli() - 5000
	sample := qualityProbe{qualityBinding: b, ID: "never-expose-id", Observed: stamp, Seen: stamp + 20, Status: "ok", X: common.GetPointer(20), UntilMS: stamp + 600000}
	file := qualityFile{Schema: 2, Source: "dmit_v2", Synced: now.UnixMilli(), Bindings: []qualityBinding{b}, Events: []qualityProbe{sample, sample}}
	path := filepath.Join(privateQualityHistoryTestDir(t), "history.json")
	require.NoError(t, os.WriteFile(path, raw(file), 0600))
	t.Setenv("QUALITY_HISTORY_PATH", path)
	e := poolEvent{Phase: "dispatch", RequestID: "first", DispatchID: "dispatch-one", Attempt: 1, Model: name, PoolID: "F", Mode: pools.Active, First: true, Fresh: true, PlanID: plan.ID, ChannelID: cid, Revision: b.Revision, Actual: b.Actual, Stamp: now.UnixMilli() + 10, Version: plan.Version, Decision: "normal"}
	for i := range 3 {
		event := e
		if i == 1 {
			event.RequestID = "not-fresh"
			event.DispatchID = "second"
			event.Fresh = false
		}
		if i == 2 {
			event.RequestID = "shadow"
			event.DispatchID = "third"
			event.Mode = pools.Shadow
		}
		require.NoError(t, storePoolRecord(db, model.PoolRecord{KeyHash: poolHash("short-dispatch", i), Kind: "dispatch", Stamp: event.Stamp / 1000, Version: plan.Version, PlanID: plan.ID, PoolID: "F", Model: name}, event))
	}
	data, err := PoolShortAction(ctx, 17, "F", "short-history", raw(window))
	require.NoError(t, err)
	meta := data.(historyMeta)
	require.Equal(t, 1, meta.Valid)
	require.Equal(t, 1, meta.Duplicates)
	require.NoError(t, os.Remove(path))
	trial := shortTrial{ID: meta.ID, Base: &meta.Version, Seq: 8, Policy: &saved}
	res, err := PoolShortAction(ctx, 17, "F", "short-replay", raw(trial))
	require.NoError(t, err)
	replay := res.(shortReplay)
	require.Equal(t, &shortTrafficCounts{Normal: 1, Shadow: 1, Other: 1}, replay.Counts)
	require.NotEmpty(t, replay.Rows)
	assert.NotContains(t, string(raw(replay)), sample.ID)
	last := replay.Rows[len(replay.Rows)-1].Lanes[0]
	require.Equal(t, 1, last.Total)
	require.Equal(t, 1, last.Sent)
	require.InDelta(t, 5.2, *last.Current.H, 1e-8)
	require.Equal(t, 100., *last.Current.Target)
	require.Equal(t, 100., *last.Planned)
	for _, actor := range []int{18, 0} {
		_, err = PoolShortAction(ctx, actor, "F", "short-replay", raw(trial))
		require.ErrorContains(t, err, "scope_denied")
	}
	_, err = PoolShortAction(ctx, 17, "R", "short-replay", raw(trial))
	require.ErrorContains(t, err, "scope_denied")
	cmd := shortCommand{Base: &original.Version, Model: "*", Operation: "save", Policy: &saved, Reason: "version test"}
	invalid := raw(cmd)
	var extra map[string]any
	require.NoError(t, common.Unmarshal(invalid, &extra))
	extra["account_id"] = "ignored?"
	_, err = PoolShortAction(ctx, 17, "F", "short-preview", raw(extra))
	require.Error(t, err)
	cmd.Digest = "wrong"
	_, err = PoolWrite(ctx, 17, "short-policy", "F", 0, "short-stale", raw(cmd))
	require.ErrorContains(t, err, "preview_stale")
	change := func(op, scope, key string, policy *pools.ShortPolicy, version int64) pools.Config {
		t.Helper()
		prior := r.view.Load().Configs["F"]
		c := shortCommand{Operation: op, Model: scope, Base: &prior.Version, Policy: policy, Target: version, Reason: "isolated preview"}
		value, err := PoolShortAction(ctx, 17, "F", "short-preview", raw(c))
		require.NoError(t, err)
		impact := value.(shortImpact)
		if scope == "*" && prior.Models[name].Short != nil {
			require.Contains(t, impact.Preserved, name)
		}
		c.Digest = impact.Digest
		for range 2 {
			_, err = PoolWrite(ctx, 17, "short-policy", "F", 0, key, raw(c))
			require.NoError(t, err)
		}
		require.NoError(t, r.reload())
		next := r.view.Load().Configs["F"]
		require.Equal(t, prior.Version+1, next.Version)
		require.Equal(t, original.RoutingVersion, next.RoutingVersion)
		require.Equal(t, original.Models[name].Mode, next.Models[name].Mode)
		require.Equal(t, original.Models[name].Profile, next.Models[name].Profile)
		return next
	}
	tuned := saved
	tuned.StopX, tuned.StopN = 0, 5
	draft := change("draft", "*", "short-draft", &tuned, 0)
	require.Equal(t, saved, draft.ShortFor(name))
	require.Equal(t, tuned, draft.ShortDrafts["*"])
	first := change("save", "*", "short-save", &tuned, 0)
	require.Equal(t, tuned, first.ShortFor(name))
	require.Equal(t, tuned, first.ShortFor("new-model"))
	require.Empty(t, first.ShortDrafts)
	_, err = PoolWrite(ctx, 17, "short-policy", "F", 0, "short-conflict", raw(cmd))
	require.ErrorContains(t, err, "version_conflict")
	_, err = PoolShortAction(ctx, 17, "F", "short-replay", raw(trial))
	require.ErrorContains(t, err, "preview_stale")
	override := pools.ShortDefaults("K")
	change("save", name, "short-override", &override, 0)
	next := change("save", "*", "short-resave", &saved, 0)
	require.Equal(t, override, next.ShortFor(name))
	next = change("rollback", "*", "short-revert", nil, first.Version)
	require.Equal(t, tuned, next.ShortFor("*"))
	require.Equal(t, override, next.ShortFor(name))
	next = change("inherit", name, "short-inherit", nil, 0)
	require.Equal(t, tuned, next.ShortFor(name))
	next = change("rollback", "*", "short-original", nil, draft.Version)
	require.Nil(t, next.Short)
	require.Equal(t, saved, next.ShortFor(name))
	config, err := PoolRead("short-config", "F", nil)
	require.NoError(t, err)
	require.Equal(t, next.Version, config.(map[string]any)["version"])
	require.Equal(t, saved, config.(map[string]any)["group"])
	require.Equal(t, before["R"], r.view.Load().Configs["R"])
	require.Equal(t, before["K"], r.view.Load().Configs["K"])
	var count int64
	require.NoError(t, db.Model(&model.PoolRecord{}).Where("kind = ? AND pool_id = ? AND reason = ?", "audit", "F", "short-policy").Count(&count).Error)
	require.Equal(t, int64(7), count)
	var row model.PoolRecord
	require.NoError(t, db.Where("kind = ? AND pool_id = ? AND reason = ? AND version = ?", "audit", "F", "short-policy", draft.Version).First(&row).Error)
	var audit struct {
		Before  pools.ShortPolicy `json:"previous_short_policy"`
		Draft   pools.ShortPolicy `json:"short_draft"`
		Current pools.ShortPolicy `json:"short_policy"`
		Routing int64             `json:"routing_version"`
	}
	require.NoError(t, common.UnmarshalJsonStr(row.Document, &audit))
	require.Equal(t, saved, audit.Before)
	require.Equal(t, tuned, audit.Draft)
	require.Equal(t, audit.Before, audit.Current)
	require.Equal(t, original.RoutingVersion, audit.Routing)
}

func testLabHistory(t *testing.T, r *poolRuntime, window historyWindow) {
	t.Helper()
	dir := privateQualityHistoryTestDir(t)
	path := filepath.Join(dir, "replay.json")
	archive := filepath.Join(dir, "history.json")
	t.Setenv("QUALITY_ARCHIVE_PATH", archive)
	t.Setenv("QUALITY_REPLAY_PATH", path)
	t.Cleanup(func() { common.QualityLab = false })
	ms := r.now().Add(-time.Minute).UnixMilli()
	q := qualityFile{Schema: 3, Source: "dmit_v2", MonitorCohort: true, Synced: ms + 1, Unmapped: 2}
	for i, x := range []int{0, 100} {
		e := cadenceGold("monitor-"+strconv.Itoa(i), ms, x)
		e.Pool, e.Channel, e.Account, e.Model, e.Actual = "monitor", 20+i, "alias-"+strconv.Itoa(i), window.Model, window.Model
		e.From = window.From.UnixMilli()
		q.Bindings = append(q.Bindings, e.qualityBinding)
		for range 10 {
			q.Events = append(q.Events, e)
		}
	}
	raw, err := common.Marshal(q)
	require.NoError(t, err)
	require.NoError(t, os.WriteFile(path, raw, 0600))
	body, err := common.Marshal(window)
	require.NoError(t, err)
	result, err := PoolShortAction(t.Context(), 17, "F", "short-history", body)
	require.NoError(t, err)
	require.Equal(t, "unavailable", result.(historyMeta).Source)
	common.QualityLab = true
	for _, pool := range pools.IDs {
		result, err = PoolShortAction(t.Context(), 17, pool, "short-history", body)
		require.NoError(t, err)
		meta := result.(historyMeta)
		require.Equal(t, "monitor", meta.Source)
		require.Equal(t, 2, meta.Valid)
		assert.Equal(t, 18, meta.Duplicates)
		assert.Equal(t, 2, meta.Unmapped)
		require.Len(t, meta.Accounts, 2)
		policy := pools.ShortDefaults(pool)
		request, err := common.Marshal(shortTrial{ID: meta.ID, Base: &meta.Version, Policy: &policy})
		require.NoError(t, err)
		reply, err := PoolShortAction(t.Context(), 17, pool, "short-replay", request)
		require.NoError(t, err)
		got := reply.(shortReplay)
		require.NotEmpty(t, got.Rows)
		row := got.Rows[len(got.Rows)-1]
		require.Len(t, row.Lanes, 2)
		assert.Equal(t, 1, row.Lanes[0].Current.Bad)
		assert.Nil(t, row.Lanes[0].Current.Target)
		assert.Nil(t, row.Lanes[0].Planned)
		assert.Equal(t, -1, row.Lanes[0].Total)
		assert.Nil(t, got.Counts)
		assert.Empty(t, got.Moves)
	}
	window.Estimate = true
	body, err = common.Marshal(window)
	require.NoError(t, err)
	result, err = PoolShortAction(t.Context(), 17, "F", "short-history", body)
	require.NoError(t, err)
	meta := result.(historyMeta)
	require.Equal(t, "lab_estimate", meta.Source)
	data, err := r.replays.get(meta.ID, 17, r.view.Load().Configs["F"], r.now())
	require.NoError(t, err)
	require.NoError(t, os.Remove(path))
	replay, err := data.run(t.Context(), 1, pools.ShortDefaults("F"))
	require.NoError(t, err)
	last := replay.Rows[len(replay.Rows)-1].Lanes
	require.NotNil(t, last[0].Current.Target)
	assert.InDelta(t, 100., *last[0].Current.Target+*last[1].Current.Target, 1e-8)
	assert.Nil(t, last[0].Current.Feasible)
	assert.Nil(t, replay.Rows[0].Lanes[0].Current.Target, "missing scores have no denominator")
	gold := evidenceProbe("archive", ms-evidenceEpoch, 20)
	gold.From, gold.Model = window.From.UnixMilli(), window.Model
	raw, err = common.Marshal(qualityFile{Schema: 2, Source: "dmit_v2", Synced: ms + 1,
		Bindings: []qualityBinding{gold.qualityBinding}, Events: []qualityProbe{gold}})
	require.NoError(t, err)
	require.NoError(t, os.WriteFile(archive, raw, 0600))
	body, err = common.Marshal(map[string]any{"model": window.Model, "from": window.From, "to": window.To, "archive": true})
	require.NoError(t, err)
	result, err = PoolShortAction(t.Context(), 17, "F", "short-history", body)
	require.NoError(t, err)
	meta = result.(historyMeta)
	require.Equal(t, "archive", meta.Source)
	assert.Equal(t, 1, meta.Valid)
	assert.False(t, meta.DualCadence)
	common.QualityLab = false
	_, err = PoolShortAction(t.Context(), 17, "F", "short-history", body)
	require.Error(t, err)
}
