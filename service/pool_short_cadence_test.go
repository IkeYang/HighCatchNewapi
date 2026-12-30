package service

import (
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/pkg/channel_scheduler/pools"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const cadenceMinute = int64(time.Minute / time.Millisecond)

func TestCadenceReplayF(t *testing.T) {
	p := pools.ShortDefaults("F")
	d := &frozenQuality{pool: "F", model: "m", current: p}
	require.NoError(t, d.synthetic(8))
	require.NoError(t, d.timeline())
	require.True(t, d.meta.DualCadence)
	assert.Equal(t, 18, d.meta.Fingerprints)
	assert.Equal(t, 9, d.meta.Valid)
	assert.Zero(t, d.meta.Unknown)
	assert.Zero(t, d.meta.Expired)
	p.StopN = 3
	out, err := d.run(t.Context(), 1, p)
	require.NoError(t, err)
	want := map[int64]float64{0: 100, 10: 100, 20: 100, 30: 8, 35: 0, 40: 0, 45: 50, 75: 100}
	for _, row := range out.Rows {
		require.Len(t, row.Lanes, 2)
		a, b := row.Lanes[0], row.Lanes[1]
		m := (row.At - d.meta.From) / cadenceMinute
		if h, ok := want[m]; ok {
			require.NotNil(t, a.Current.H)
			assert.Equal(t, h, *a.Current.H, "minute %d", m)
			delete(want, m)
		}
		require.NotNil(t, a.Current.Target)
		require.NotNil(t, b.Current.Target)
		assert.InDelta(t, 100., *a.Current.Target+*b.Current.Target, 1e-8)
		switch m {
		case 10, 20:
			assert.False(t, a.Observed)
			assert.True(t, a.FPObserved)
			assert.Equal(t, d.meta.From, a.PelicanMS)
			assert.Equal(t, row.At, a.FingerprintMS)
			assert.Equal(t, common.GetPointer(m == 10), a.Fingerprint)
			assert.Equal(t, 1, a.Current.Good)
		case 35:
			assert.True(t, a.Current.Entered)
			assert.False(t, a.Adjusted.Entered)
			assert.Equal(t, 2, a.Current.Bad)
		case 40:
			assert.Equal(t, common.GetPointer(true), a.Alert)
			assert.Equal(t, 1, a.Current.Good)
		case 45:
			assert.Equal(t, 2, a.Current.Good)
			assert.Equal(t, "reopened", a.Current.Why)
		}
	}
	assert.Empty(t, want)
	// A shorter window still warms up from genuine observations, without
	// counting the initial carried score as another hit.
	d.meta.From += 42 * cadenceMinute
	d.meta.To = d.meta.From + cadenceMinute
	d.meta.Valid, d.meta.Fingerprints, d.meta.First, d.meta.Last = 0, 0, 0, 0
	d.times = nil
	require.NoError(t, d.timeline())
	assert.NotContains(t, d.meta.Gaps, "no_history")
	assert.Zero(t, d.meta.Valid)
	out, err = d.run(t.Context(), 2, p)
	require.NoError(t, err)
	require.Len(t, out.Rows, 1)
	a := out.Rows[0].Lanes[0]
	assert.False(t, a.Observed)
	assert.Equal(t, "stop", a.Current.Mode)
	assert.Equal(t, 1, a.Current.Good)
}

func cadenceGold(id string, at int64, x int) qualityProbe {
	e := evidenceProbe(id, at-evidenceEpoch, x)
	e.at, e.Available, e.UntilMS = at, at, at+45*cadenceMinute
	e.Scope, e.Policy = "both", pelicanFinal
	e.Pelican, e.Fingerprint = common.GetPointer(x == 100), common.GetPointer(x == 0)
	return e
}

func TestCadenceReplayClearance(t *testing.T) {
	start := time.Date(2026, 1, 1, 2, 0, 0, 0, time.UTC).UnixMilli()
	line := []qualityProbe{
		cadenceGold("zero1", start, 0),
		cadenceGold("zero2", start+5*cadenceMinute, 0),
		cadenceGold("good1", start+10*cadenceMinute, 100),
		cadenceGold("good2", start+15*cadenceMinute, 100),
	}
	for i, probe := range []string{"good2", "good2", "wrong", "good2", "good2"} {
		ms := start + int64(16+i)*cadenceMinute
		status := qualityProbe{at: ms, Observed: ms}
		status.Scope, status.ForProbe = "state", probe
		status.Alert, status.Review = common.GetPointer(i == 0), common.GetPointer(i == 1)
		line = append(line, status)
	}
	p := pools.ShortDefaults("F")
	var c replayCursor
	var first shortPoint
	for i, e := range line {
		c.advanceCadence(p, line, e.at)
		c.advanceCadence(p, line, e.at)
		pt := c.cadencePoint(e.at, e.Scope == "both")
		require.NotNil(t, pt.H)
		if i == 3 {
			assert.Equal(t, "clearance_unknown", pt.Why)
			first = pt
		}
		if i >= 3 {
			assert.Equal(t, 2, pt.Good)
			assert.Equal(t, first.S, pt.S)
		}
		if i >= 1 && i < 7 {
			assert.Zero(t, *pt.H)
		}
		if i >= 7 {
			assert.Equal(t, 50., *pt.H)
		}
	}
	assert.Equal(t, 0., *first.H, "later clearance must not mutate earlier points")
}

func TestCadenceReplayExpiryAndNight(t *testing.T) {
	// 01:50 Beijing. A fingerprint at 02:00 neither cancels nor
	// prolongs the gold result. The previous alert survives the rest.
	start := time.Date(2026, 1, 1, 17, 50, 0, 0, time.UTC).UnixMilli()
	next := start + 430*cadenceMinute
	first := cadenceGold("a", start, 0)
	first.Alert = common.GetPointer(true)
	fp := qualityProbe{Observed: start + 10*cadenceMinute, Fingerprint: common.GetPointer(false)}
	fp.at, fp.Scope = fp.Observed, "fp"
	after := cadenceGold("b", next, 0)
	unknown := cadenceGold("c", next+5*cadenceMinute, 0)
	unknown.X = nil
	late := cadenceGold("d", next+10*cadenceMinute, 100)
	late.UntilMS = late.at
	line := []qualityProbe{first, fp, after, unknown, late}
	d := frozenQuality{meta: historyMeta{DualCadence: true, From: start, To: next + 15*cadenceMinute},
		lines: []qualityBinding{first.qualityBinding}, probes: [][]qualityProbe{line}}
	require.NoError(t, d.timeline())
	assert.Equal(t, 2, d.meta.Valid)
	assert.Equal(t, 1, d.meta.Unknown)
	assert.Equal(t, 1, d.meta.Expired)
	assert.Contains(t, d.times, first.UntilMS)
	assert.Contains(t, d.times, next)
	var c replayCursor
	p := pools.ShortDefaults("F")
	for _, at := range d.times {
		c.advanceCadence(p, line, at)
		var lane shortLane
		c.signals(&lane, at)
		pt := c.cadencePoint(at, lane.Observed)
		switch at {
		case fp.at:
			assert.Equal(t, common.GetPointer(false), lane.InWindow)
			assert.Equal(t, common.GetPointer(0), pt.X)
			assert.Equal(t, common.GetPointer(true), lane.Alert)
		case first.UntilMS:
			assert.Nil(t, pt.X)
			assert.Nil(t, pt.H)
			assert.Equal(t, common.GetPointer(true), lane.Alert)
		case next:
			assert.Equal(t, common.GetPointer(true), lane.InWindow)
			assert.Equal(t, 1, pt.Bad)
			assert.Equal(t, "fast", pt.Mode)
		case unknown.at, late.at:
			assert.Nil(t, pt.X)
			assert.Nil(t, pt.H)
		}
	}
}

func TestCadenceReplayFileIsolation(t *testing.T) {
	start := evidenceEpoch
	now := time.UnixMilli(start + 60*cadenceMinute)
	gold := cadenceGold("private-probe", start, 100)
	gold.Available = start + 12*cadenceMinute
	fp := evidenceProbe("private-fp", 10*cadenceMinute, 0)
	fp.Scope, fp.X, fp.Fingerprint = "fp", nil, common.GetPointer(false)
	b := gold.qualityBinding
	b.Until = start + 30*cadenceMinute
	fp.qualityBinding, gold.qualityBinding = b, b
	rotated := cadenceGold(gold.ID, b.Until, 0)
	rotated.Revision, rotated.From = "rotated", b.Until
	file := qualityFile{Schema: replaySchema, Source: "dmit_v2", Synced: now.UnixMilli(),
		Bindings: []qualityBinding{b, rotated.qualityBinding}, Events: []qualityProbe{gold, fp, gold, rotated}}
	path := filepath.Join(privateQualityHistoryTestDir(t), "replay.json")
	raw, err := common.Marshal(file)
	require.NoError(t, err)
	require.NoError(t, os.WriteFile(path, raw, 0600))
	t.Setenv("QUALITY_HISTORY_PATH", path)
	_, status := loadQualityHistory(now)
	assert.Equal(t, "unavailable", status, "planner cannot accept a replay file")
	var cache qualityCache
	f, status := readQualityFile(t.Context(), now, &cache.replay, path, replaySchema)
	require.NotNil(t, f)
	require.Equal(t, "dmit_v2", status)
	assert.Equal(t, 1, f.Duplicates)
	line := f.streams[b]
	require.Len(t, line, 2)
	require.Len(t, f.streams[rotated.qualityBinding], 1)
	assert.Equal(t, fp.ID, line[0].ID)
	var c replayCursor
	p := pools.ShortDefaults("K")
	c.advanceCadence(p, line, gold.Available-1)
	assert.Nil(t, c.last)
	c.advanceCadence(p, line, gold.Available)
	var lane shortLane
	c.signals(&lane, gold.Available)
	lane.Current = c.cadencePoint(gold.Available, lane.Observed)
	assert.Equal(t, common.GetPointer(100), lane.Current.X)
	assert.Equal(t, fp.Observed, lane.FingerprintMS)
	assert.Equal(t, gold.Observed, lane.PelicanMS)
	body, err := common.Marshal(lane)
	require.NoError(t, err)
	assert.NotContains(t, string(body), "private-")
	legacy := cadenceGold("legacy", start, 80)
	legacy.Policy = "pelican80-fp20-v1"
	assert.True(t, legacy.scored())
	legacy.Policy = pelicanFinal
	assert.False(t, legacy.scored())
}

func TestCadenceReplayRestDoesNotBuildStreak(t *testing.T) {
	night := time.Date(2026, 1, 1, 18, 10, 0, 0, time.UTC).UnixMilli()
	// Explicit jobs can finish during the rest period. No window flag
	// is available in historic records. Do not infer an overnight streak.
	line := []qualityProbe{cadenceGold("one", night, 0), cadenceGold("two", night+5*cadenceMinute, 0)}
	var c replayCursor
	c.advanceCadence(pools.ShortDefaults("F"), line, line[1].at)
	pt := c.cadencePoint(line[1].at, true)
	assert.LessOrEqual(t, pt.Bad, 1)
	assert.NotEqual(t, "stop", pt.Mode)
}

func TestCadenceReplayCohortReadBoundary(t *testing.T) {
	dir := privateQualityHistoryTestDir(t)
	path := filepath.Join(dir, "replay.json")
	t.Setenv("QUALITY_REPLAY_PATH", path)
	t.Cleanup(func() { common.QualityLab = false })
	start := evidenceEpoch
	one := cadenceGold("one", start, 0)
	one.Pool, one.Model = "monitor", one.Actual
	raw, err := common.Marshal(map[string]any{"schema_version": 3, "source": "dmit_v2", "synced_ms": start + 10,
		"monitor_cohort": true, "bindings": []qualityBinding{one.qualityBinding}, "events": []qualityProbe{one, one}})
	require.NoError(t, err)
	require.NoError(t, os.WriteFile(path, raw, 0600))
	now := time.UnixMilli(start + 20)
	var cache qualityCache
	_, status := readQualityFile(t.Context(), now, &cache.replay, path, replaySchema)
	require.Equal(t, "unavailable", status)
	common.QualityLab = true
	f, status := readQualityFile(t.Context(), now, &cache.replay, path, replaySchema)
	require.Equal(t, "dmit_v2", status)
	require.Len(t, f.streams[one.qualityBinding], 1)
	assert.Equal(t, 1, f.Duplicates)
	t.Setenv("QUALITY_HISTORY_PATH", path)
	_, status = loadQualityHistory(now)
	assert.Equal(t, "unavailable", status)
}

func TestCadenceReplayGroupStreaks(t *testing.T) {
	at := time.Date(2026, 1, 1, 2, 0, 0, 0, time.UTC).UnixMilli()
	for _, test := range []struct {
		group        string
		stop, reopen int
		step         float64
	}{{"R", 3, 1, 65}, {"F", 2, 2, 50}, {"K", 1, 2, 40}} {
		t.Run(test.group, func(t *testing.T) {
			policy := pools.ShortDefaults(test.group)
			scores := []int{100}
			for range test.stop {
				scores = append(scores, 0)
			}
			for range test.reopen + 1 {
				scores = append(scores, 100)
			}
			var c replayCursor
			var line []qualityProbe
			for i, x := range scores {
				e := cadenceGold(string(rune('a'+i)), at+int64(i)*5*cadenceMinute, x)
				e.Alert = common.GetPointer(i > 0 && i < test.stop+test.reopen)
				e.Review = common.GetPointer(false)
				line = append(line, e)
				for range 10 {
					c.advanceCadence(policy, line, e.at)
				}
				pt := c.cadencePoint(e.at, true)
				require.NotNil(t, pt.H)
				if i > 0 && i <= test.stop {
					require.Equal(t, i, pt.Bad)
					require.Equal(t, i == test.stop, pt.Entered)
				}
				if i >= test.stop && i < test.stop+test.reopen {
					require.Zero(t, *pt.H)
				}
				if i == test.stop+test.reopen {
					require.Equal(t, "reopened", pt.Why)
					require.InDelta(t, min(test.step, *pt.C), *pt.H, 1e-7)
				}
			}
		})
	}
}

func TestCadenceReplayAllPaused(t *testing.T) {
	for _, values := range [][]*float64{{common.GetPointer(0.), common.GetPointer(0.)}, {nil, common.GetPointer(100.)}} {
		lanes := []shortLane{{Current: shortPoint{H: values[0]}}, {Current: shortPoint{H: values[1]}}}
		var out shortReplay
		out.equalBaseline(lanes, false)
		for _, lane := range lanes {
			require.Nil(t, lane.Current.Target)
			require.Nil(t, lane.Current.Feasible)
		}
		if values[0] == nil {
			require.Contains(t, out.Gaps, "limited_coverage")
		} else {
			require.Contains(t, out.Gaps, "paused_rescue")
		}
	}
}

func TestCadenceReplayDoesNotInheritPriorAlarmAcrossRevision(t *testing.T) {
	at := time.Date(2026, 1, 1, 2, 0, 0, 0, time.UTC).UnixMilli()
	a := cadenceGold("same-id", at, 0)
	a.Alert = common.GetPointer(true)
	a.From = at
	a.Until = at + cadenceMinute
	b := cadenceGold("same-id", a.Until, 100)
	b.Revision = "new"
	b.From = a.Until
	d := frozenQuality{
		meta:    historyMeta{From: at, To: at + 2*cadenceMinute, DualCadence: true, Source: "monitor", Accounts: []historyAccount{{ID: "a"}, {ID: "b"}}},
		lines:   []qualityBinding{a.qualityBinding, b.qualityBinding},
		probes:  [][]qualityProbe{{a}, {b}},
		current: pools.ShortDefaults("K"),
	}
	require.NoError(t, d.timeline())
	out, err := d.run(t.Context(), 1, d.current)
	require.NoError(t, err)
	require.Len(t, out.Rows, 2)
	require.Len(t, out.Rows[0].Lanes, 1)
	require.Len(t, out.Rows[1].Lanes, 1)
	require.True(t, out.Rows[0].Lanes[0].Current.Entered)
	require.Nil(t, out.Rows[1].Lanes[0].Alert)
	require.Equal(t, 100., *out.Rows[1].Lanes[0].Current.H)
}

func TestCadenceReplayLocateVerifiedRound(t *testing.T) {
	const probe = "00000000-0000-4000-8000-000000000001"
	gold := cadenceGold(probe, evidenceEpoch+cadenceMinute, 0)
	state := qualityProbe{replayEvidence: replayEvidence{Scope: "state", ForProbe: probe}, at: gold.at + 1000}
	d := frozenQuality{
		meta: historyMeta{Source: "monitor", From: evidenceEpoch, To: evidenceEpoch + 2*cadenceMinute,
			Accounts: []historyAccount{{ID: "other"}, {ID: "selected"}}},
		probes: [][]qualityProbe{{}, {gold, state}},
	}
	// The result and the independent roster confirmation must have been
	// verified on one binding. The returned location contains no probe ID.
	anchor := d.locateMonitorProbe(probe)
	require.NotNil(t, anchor)
	assert.Equal(t, "selected", anchor.ID)
	assert.Equal(t, gold.at, anchor.At)
	raw, err := common.Marshal(anchor)
	require.NoError(t, err)
	assert.NotContains(t, string(raw), probe)
	assert.Len(t, d.meta.Accounts, 2)
	d.probes = [][]qualityProbe{{state}, {gold}}
	assert.Nil(t, d.locateMonitorProbe(probe), "confirmation on another credential")
	d.probes = [][]qualityProbe{{gold}, {gold, state}}
	assert.Nil(t, d.locateMonitorProbe(probe), "ambiguous probe")
	d.probes = [][]qualityProbe{{}, {gold, state}}
	d.meta.Accounts[1].Historical = true
	assert.Nil(t, d.locateMonitorProbe(probe), "retired binding")
	d.meta.Accounts[1].Historical = false
	d.meta.To = gold.at
	assert.Nil(t, d.locateMonitorProbe(probe), "end is exclusive")
	d.meta.To = state.at + 1000
	d.meta.Source = "archive"
	assert.Nil(t, d.locateMonitorProbe(probe), "archive cannot be matched to current monitoring")
	d.meta.Source = "monitor"
	d.probes[1][0].Scope = "fp"
	assert.Nil(t, d.locateMonitorProbe(probe), "independent fingerprint")
	d.probes[1][0] = gold
	d.gap("stale_snapshot")
	assert.Nil(t, d.locateMonitorProbe(probe), "stale roster")
}
