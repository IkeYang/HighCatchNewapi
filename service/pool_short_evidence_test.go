package service

import (
	"fmt"
	"os"
	"os/exec"
	"os/user"
	"path/filepath"
	"runtime"
	"testing"
	"time"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/pkg/channel_scheduler/pools"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const evidenceEpoch = int64(1_755_000_000_000)

func privateQualityHistoryTestDir(t *testing.T) string {
	t.Helper()
	directory := t.TempDir()
	if runtime.GOOS != "windows" {
		return directory
	}
	current, err := user.Current()
	require.NoError(t, err)
	command := exec.Command("icacls.exe", directory,
		"/inheritance:r",
		"/grant:r", "*"+current.Uid+":(OI)(CI)F",
		"/grant", "*S-1-5-18:(OI)(CI)F",
		"/grant", "*S-1-5-32-544:(OI)(CI)F")
	output, err := command.CombinedOutput()
	require.NoError(t, err, "restrict quality test directory ACL: %s", output)
	return directory
}

func evidenceBinding() qualityBinding {
	return qualityBinding{Pool: pools.Flagship, Channel: 12, Model: "alias", Actual: "actual",
		Account: "acct-42", Revision: "local-3", Generation: "1", From: evidenceEpoch - 86_400_000}
}

func evidenceProbe(id string, offset int64, x int) qualityProbe {
	t := evidenceEpoch + offset
	return qualityProbe{qualityBinding: evidenceBinding(), ID: id, Observed: t, Seen: t,
		UntilMS: t + 600_000, Status: "ok", X: &x}
}

func TestQualityEvidenceSnapshot(t *testing.T) {
	now := time.UnixMilli(evidenceEpoch + 600_000)
	t.Setenv("QUALITY_HISTORY_PATH", "")
	_, source := loadQualityHistory(now)
	require.Equal(t, "unconfigured", source)
	path := filepath.Join(privateQualityHistoryTestDir(t), "history.json")
	t.Setenv("QUALITY_HISTORY_PATH", path)
	_, source = loadQualityHistory(now)
	require.Equal(t, "unavailable", source)

	first := evidenceProbe("p1", 0, 0)
	first.Available = evidenceEpoch + 90_000
	second := evidenceProbe("p2", 10_000, 20)
	third := evidenceProbe("p3", 10_000, 100)
	future := evidenceProbe("future", 300_000, 0)
	future.Seen = now.UnixMilli() + 1
	f := qualityFile{Schema: 2, Source: "dmit_v2", Synced: now.UnixMilli(),
		Bindings: []qualityBinding{evidenceBinding()}, Events: []qualityProbe{third, second, first, first, future}}
	raw, err := common.Marshal(f)
	require.NoError(t, err)
	require.NoError(t, os.WriteFile(path, raw, 0600))
	var cache qualityCache
	out, source := readQualityHistory(t.Context(), now, &cache.snapshot)
	again, _ := readQualityHistory(t.Context(), now, &cache.snapshot)
	require.Same(t, out, again)
	later, _ := readQualityHistory(t.Context(), now.Add(time.Millisecond), &cache.snapshot)
	require.NotNil(t, later)
	require.Len(t, later.streams[first.qualityBinding], 4)
	require.Len(t, out.streams[first.qualityBinding], 3)
	require.Equal(t, "dmit_v2", source)
	require.NotNil(t, out)
	assert.Equal(t, 1, out.Duplicates)
	line := out.streams[first.qualityBinding]
	require.Len(t, line, 3)
	assert.Equal(t, []string{"p1", "p2", "p3"}, []string{line[0].ID, line[1].ID, line[2].ID})
	assert.Equal(t, first.Available, line[2].at, "late evidence keeps observation order")
	var c qualityCursor
	p := pools.ShortDefaults(pools.Flagship)
	assert.False(t, c.advance(p, line, first.Available-1))
	assert.Nil(t, c.state)
	assert.True(t, c.advance(p, line, first.Available))
	require.NotNil(t, c.state)
	assert.Equal(t, "stop", c.state.Mode)
	assert.Equal(t, 1, c.state.Good)
	assert.False(t, c.advance(p, line, first.Available), "polls are not samples")
	assert.Equal(t, 1, c.state.Good)

	if runtime.GOOS != "windows" {
		require.NoError(t, os.Chmod(path, 0644))
		_, source = readQualityHistory(t.Context(), now.Add(time.Millisecond), &cache.snapshot)
		assert.Equal(t, "unavailable", source)
		require.NoError(t, os.Chmod(path, 0600))
	}
	for name, body := range map[string][]byte{
		"trailing": append([]byte(string(raw)), '{', '}'),
		"unknown":  append([]byte(`{"extra":1,`), raw[1:]...),
		"v1":       []byte(`{"schema_version":1,"source":"dmit_v2","synced_ms":1755000000000}`),
		"future":   []byte(`{"schema_version":2,"source":"dmit_v2","synced_ms":1755000900000}`),
	} {
		t.Run(name, func(t *testing.T) {
			require.NoError(t, os.WriteFile(path, body, 0600))
			_, status := loadQualityHistory(now)
			assert.Equal(t, "unavailable", status)
		})
	}
}

func TestQualityEvidenceIdentityConflicts(t *testing.T) {
	a := evidenceProbe("p1", 0, 0)
	end := evidenceEpoch + 300_000
	b := a.qualityBinding
	b.Until = end
	a.qualityBinding = b
	other := evidenceProbe("p1", 300_000, 100)
	other.Revision, other.From = "rotated", end
	f := qualityFile{Synced: end + 1, Bindings: []qualityBinding{b, other.qualityBinding}, Events: []qualityProbe{other, a}}
	require.NoError(t, f.index(f.Synced))
	assert.Len(t, f.streams[b], 1)
	assert.Len(t, f.streams[other.qualityBinding], 1)
	conflict := a
	conflict.X = common.GetPointer(100)
	misbound := a
	misbound.Actual = "different"
	tooLate := a
	tooLate.Observed, tooLate.Seen = end, end
	for _, e := range []qualityProbe{conflict, misbound, tooLate} {
		f.Events = []qualityProbe{a, e}
		assert.Error(t, f.index(f.Synced))
	}
	f.Events = nil
	f.Bindings[1].From--
	assert.Error(t, f.index(f.Synced), "overlapping channel bindings")
}

func TestQualityEvidenceGapsAndProtection(t *testing.T) {
	policy := pools.ShortDefaults(pools.Flagship)
	a, b := evidenceProbe("a", 0, 0), evidenceProbe("b", 300_000, 0)
	a.UntilMS = b.Observed // Adjacent five-minute TTLs have no gap.
	b.UntilMS = b.Observed + 60_000
	f := qualityFile{Synced: evidenceEpoch + 2_000_000, Bindings: []qualityBinding{a.qualityBinding},
		Events: []qualityProbe{a, b}}
	require.NoError(t, f.index(f.Synced))
	var c qualityCursor
	c.advance(policy, f.streams[a.qualityBinding], b.Observed)
	s, held, until := c.weight(b.UntilMS - 1)
	require.NotNil(t, s)
	assert.Equal(t, "stop", s.Mode)
	assert.False(t, held)
	assert.Equal(t, b.UntilMS, until)
	s, held, until = c.weight(b.UntilMS)
	require.NotNil(t, s)
	assert.True(t, held)
	assert.Zero(t, s.H)
	assert.Equal(t, b.UntilMS+300_000, until)
	s, held, _ = c.weight(until)
	assert.Nil(t, s)
	assert.False(t, held)

	// Within the hold, reinitialize EWMA but retain the pause pending two full scores.
	f.Events = []qualityProbe{a, b, evidenceProbe("open1", 600_000, 100), evidenceProbe("open2", 900_000, 100)}
	require.NoError(t, f.index(f.Synced))
	c = qualityCursor{}
	c.advance(policy, f.streams[a.qualityBinding], evidenceEpoch+600_000)
	require.NotNil(t, c.state)
	assert.Equal(t, 100., c.state.S)
	assert.Equal(t, "stop", c.state.Mode)
	assert.Equal(t, 1, c.state.Good)
	c.advance(policy, f.streams[a.qualityBinding], evidenceEpoch+900_000)
	assert.Equal(t, 50., c.state.H)

	for _, change := range []func(*qualityProbe){
		func(e *qualityProbe) { e.Status, e.X = "unknown", nil },
		func(e *qualityProbe) { e.Fingerprint = common.GetPointer(true) },
		func(e *qualityProbe) { e.UntilMS = e.Observed },
		func(e *qualityProbe) { e.X = common.GetPointer(42) },
	} {
		gap := evidenceProbe("gap", 120_000, 0)
		change(&gap)
		f.Events = []qualityProbe{a, gap, evidenceProbe("after", 300_000, 20)}
		require.NoError(t, f.index(f.Synced))
		c = qualityCursor{}
		c.advance(policy, f.streams[a.qualityBinding], gap.Observed)
		_, held, _ := c.weight(gap.Observed)
		assert.True(t, held)
		c.advance(policy, f.streams[a.qualityBinding], evidenceEpoch+300_000)
		require.NotNil(t, c.state)
		assert.Equal(t, 20., c.state.S)
		assert.Equal(t, 1, c.state.Bad, "invalid evidence breaks the streak")
		assert.Equal(t, "fast", c.state.Mode)
	}
	f.Events = []qualityProbe{a, evidenceProbe("cold", 800_000, 100)}
	require.NoError(t, f.index(f.Synced))
	c = qualityCursor{}
	c.advance(policy, f.streams[a.qualityBinding], evidenceEpoch+800_000)
	require.NotNil(t, c.state)
	assert.Equal(t, 100., c.state.H)
	assert.Equal(t, "live", c.state.Mode)
}

func evidencePlan() *pools.Snapshot {
	cfg := pools.Defaults(pools.Flagship)
	s := &pools.Snapshot{Pool: pools.Flagship, Model: "alias", Generation: 1, Rules: cfg.Rules,
		Revenue: common.GetPointer(int64(200000)), Scale: cfg.Scale, ValidUntil: evidenceEpoch/1000 + 3600,
		Plan: &pools.Result{Basis: &pools.AllocationBasis{}, Shares: []float64{.3, .7}}}
	for i, share := range s.Plan.Shares {
		s.Lanes = append(s.Lanes, pools.Lane{
			Member: pools.Member{ID: 12 + i, Revision: "local-3", Role: "primary", Source: "source"},
			Actual: "actual", Share: share, Cost: common.GetPointer(int64(80000)), Q: common.GetPointer(100.),
			Cache: common.GetPointer(90.), First: common.GetPointer(100.), Final: common.GetPointer(100.)})
	}
	return s
}

func TestQualityEvidenceProjection(t *testing.T) {
	cfg := pools.Empty(pools.Flagship)
	cfg.Binding = &pools.Binding{Generation: 1}
	at := time.UnixMilli(evidenceEpoch + 1)
	f := &qualityFile{Synced: at.UnixMilli(), Bindings: []qualityBinding{evidenceBinding()},
		Events: []qualityProbe{evidenceProbe("baseline", -300_000, 100), evidenceProbe("p1", 0, 20)}}
	require.NoError(t, f.index(f.Synced))
	s := evidencePlan()
	require.NoError(t, protectPlan(t.Context(), s, cfg, f, at))
	require.True(t, s.ShortApplied)
	require.NotNil(t, s.Lanes[0].Short)
	assert.Equal(t, .3, s.Lanes[0].BaseShare())
	assert.InDelta(t, .024/.724, s.Lanes[0].Share, 1e-8)
	assert.Equal(t, evidenceEpoch/1000+450, s.ValidUntil)
	require.NoError(t, protectPlan(t.Context(), s, cfg, f, at))
	assert.InDelta(t, .024/.724, s.Lanes[0].Share, 1e-8, "do not multiply twice")
	held := evidencePlan()
	require.NoError(t, protectPlan(t.Context(), held, cfg, f, at.Add(450*time.Second)))
	require.NotNil(t, held.Lanes[0].Short)
	assert.True(t, held.Lanes[0].Short.Held)
	assert.InDelta(t, .024/.724, held.Lanes[0].Share, 1e-8)
	assert.Equal(t, evidenceEpoch/1000+750, held.ValidUntil)
	expired := evidencePlan()
	require.NoError(t, protectPlan(t.Context(), expired, cfg, f, at.Add(750*time.Second)))
	assert.False(t, expired.ShortApplied)
	for name, mutate := range map[string]func(*pools.Snapshot){
		"manual":   func(s *pools.Snapshot) { s.Lanes[0].QualitySource = "manual" },
		"revision": func(s *pools.Snapshot) { s.Lanes[0].Revision = "rotated" },
		"model":    func(s *pools.Snapshot) { s.Model = "other" },
		"actual":   func(s *pools.Snapshot) { s.Lanes[0].Actual = "other" },
	} {
		t.Run(name, func(t *testing.T) {
			plan := evidencePlan()
			mutate(plan)
			require.NoError(t, protectPlan(t.Context(), plan, cfg, f, at))
			assert.False(t, plan.ShortApplied)
			assert.Equal(t, .3, plan.Lanes[0].Share)
		})
	}
	cfg.Binding.Generation = 2
	s = evidencePlan()
	require.NoError(t, protectPlan(t.Context(), s, cfg, f, at))
	assert.False(t, s.ShortApplied)
}

func TestQualityEvidenceCollectorContract(t *testing.T) {
	interpreter := "python3"
	if runtime.GOOS == "windows" {
		interpreter = "python"
	}
	python, err := exec.LookPath(interpreter)
	if err != nil {
		if runtime.GOOS == "windows" {
			python, err = exec.LookPath("python3")
		}
	}
	if err != nil {
		t.Skip("Python 3.9 or newer is required for the cross-language collector contract")
	}
	version, err := exec.Command(python, "--version").CombinedOutput()
	if err != nil {
		t.Skip("Python version could not be verified for the cross-language collector contract")
	}
	var major, minor int
	if _, err := fmt.Sscanf(string(version), "Python %d.%d", &major, &minor); err != nil || major < 3 || major == 3 && minor < 9 {
		t.Skip("Python 3.9 or newer is required for the cross-language collector contract")
	}
	dir := privateQualityHistoryTestDir(t)
	if runtime.GOOS != "windows" {
		require.NoError(t, os.Chmod(dir, 0700))
	}
	// Exercise the production Python converter and publisher without a token or a socket.
	const fixture = `
import importlib.util, json, pathlib, sys
spec = importlib.util.spec_from_file_location("quality", "../scripts/v7_quality_history.py")
q = importlib.util.module_from_spec(spec)
spec.loader.exec_module(q)
now = 1755000000000
q.time.time_ns = lambda: now * 1000000
directory = pathlib.Path(sys.argv[1]).resolve()
remote = dict(channel_id=891, actual_model="actual", credential_revision="remote-2")
catalog = dict(channel_id=891, actual_models=["actual"], credential_revision="remote-2")
binding = dict(channel_id=12, pool_id="F", model="alias", actual_model="actual", credential_revision="local-3",
               account_id="acct-42", binding_version="1", from_ms=now-86400000, until_ms=0,
               remote_channel_id=891, remote_revision="remote-2")
(directory / "bindings.json").write_text(json.dumps(dict(schema_version=2, bindings=[binding])))
sample = dict(remote, status="ok", probe_id="00000000-0000-4000-8000-000000000001", score=0.2, pelican=False,
              fingerprint=True, observed_at=now-60000, valid_until=now+600000)
class FakeReader:
    def request(self, operation, query=None):
        page = {"channels":{"channels":[catalog]}, "batch":{"scores":[sample]}, "history":{"items":[sample]}}
        return q.decode(json.dumps(dict(page[operation], schema_version=2)).encode())
q.sync(directory, FakeReader(), days=1)
gold = dict(sample, score=1, pelican="pass", fingerprint="alert", observed_at=now-1_200_000,
            detail=dict(scope="both", policy="continuous", finished=now-1_180_000))
fp = dict(sample, probe_id="00000000-0000-4000-8000-000000000002", score=None,
          detail=dict(scope="fp"), fingerprint="pass")
batch = dict(gold, fingerprint="pass", fingerprint_probe_id=fp["probe_id"],
             alert=True, mode="review", in_monitoring_window=True)
class ReplayReader:
    def request(self, operation, query=None):
        page = {"channels":{"channels":[catalog]}, "batch":{"scores":[batch]}, "history":{"items":[fp,gold]}}
        return q.decode(json.dumps(dict(page[operation], schema_version=2)).encode())
q.sync(directory, ReplayReader(), days=1, replay=True)
`
	cmd := exec.CommandContext(t.Context(), python, "-I", "-B", "-c", fixture, dir)
	cmd.Env = []string{}
	if runtime.GOOS == "windows" {
		systemRoot := os.Getenv("SystemRoot")
		cmd.Env = []string{
			"SystemRoot=" + systemRoot,
			"PATH=" + filepath.Dir(python) + string(os.PathListSeparator) + filepath.Join(systemRoot, "System32"),
		}
	}
	output, err := cmd.CombinedOutput()
	require.NoError(t, err, "%s", output)
	t.Setenv("QUALITY_HISTORY_PATH", filepath.Join(dir, "history.json"))
	f, source := loadQualityHistory(time.UnixMilli(evidenceEpoch))
	require.Equal(t, "dmit_v2", source)
	require.NotNil(t, f)
	assert.Equal(t, 1, f.Duplicates)
	line := f.streams[evidenceBinding()]
	require.Len(t, line, 1)
	require.True(t, line[0].valid())
	assert.Equal(t, 20, *line[0].X)
	assert.Equal(t, evidenceEpoch-60_000, line[0].at)
	assert.Equal(t, evidenceEpoch, line[0].Seen)

	var cache qualityCache
	replay, status := readQualityFile(t.Context(), time.UnixMilli(evidenceEpoch), &cache.replay, filepath.Join(dir, "replay.json"), replaySchema)
	require.NotNil(t, replay)
	require.Equal(t, "dmit_v2", status)
	events := replay.streams[evidenceBinding()]
	require.Len(t, events, 3)
	assert.Equal(t, evidenceEpoch-1_180_000, events[0].at)
	var cursor replayCursor
	cursor.advanceCadence(pools.ShortDefaults("F"), events, evidenceEpoch)
	var lane shortLane
	cursor.signals(&lane, evidenceEpoch)
	s := cursor.cadencePoint(evidenceEpoch, lane.Observed)
	assert.Equal(t, common.GetPointer(100), s.X)
	assert.Zero(t, s.Good, "the first outstanding review must start a new recovery streak")
	assert.Equal(t, "stop", s.Mode)
	assert.Equal(t, common.GetPointer(0.), s.H)
	assert.Equal(t, evidenceEpoch-60_000, lane.FingerprintMS)
	assert.Equal(t, evidenceEpoch-1_200_000, lane.PelicanMS)
	assert.True(t, lane.StateObserved)
	assert.Equal(t, common.GetPointer(true), lane.Review)
	assert.Equal(t, common.GetPointer(true), lane.Alert)
}
