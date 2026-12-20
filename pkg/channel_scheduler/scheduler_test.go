package channelscheduler

import (
	"fmt"
	"math"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/QuantumNous/new-api/common"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestHighCachePoolRouting(t *testing.T) {
	for _, mode := range []string{"effective_cost", "random"} {
		t.Run(mode, func(t *testing.T) {
			e := New("")
			rates := []float64{.01, .2, .1}
			channels := []Channel{}
			for i, rate := range rates {
				channels = append(channels, Channel{ID: i + 1, Name: fmt.Sprintf("account_%d", i+1), Status: 1, Models: []string{"m"}, Groups: []string{"g", "other"}, Rate: &rate, RateSource: "api", RateFreshUntil: time.Now().Add(time.Hour).Unix(), Weight: 1})
			}
			e.Sync(channels)
			_, err := e.PatchSettings(ConfigPatch{Mode: common.GetPointer("auto"), HighCachePool: &HighCachePoolConfig{ChannelIDs: []int{2, 3}, ProbabilityPercent: 100, Selection: mode}})
			require.NoError(t, err)
			e.Observe(AttemptSample{ChannelID: 2, Model: "m", Group: "g", Success: true, InputTokens: 1000, CacheReadTokens: 900})
			e.Observe(AttemptSample{ChannelID: 3, Model: "m", Group: "g", Success: true, InputTokens: 1000})
			// Positive manual priorities and weights cannot bias the pool's random mode.
			_, err = e.SetPolicy(2, Policy{Mode: "manual", Priority: common.GetPointer(int64(100)), Weight: common.GetPointer(1000000)}, "test")
			require.NoError(t, err)
			counts := map[int]int{}
			for range 2000 {
				id, lease, reason, decision := e.SelectForRouteWithDecision([]int{1, 2, 3}, "m", nil, 0, true, "g")
				require.NotNil(t, lease)
				assert.Equal(t, "high_cache_"+mode, reason)
				assert.Equal(t, "high_cache_pool", decision.SelectionSource)
				counts[id]++
				lease.Release()
			}
			assert.Zero(t, counts[1])
			if mode == "effective_cost" {
				assert.Equal(t, 2000, counts[2], "0.2 × 0.1 beats 0.1 × 1")
				id, lease, _, _ := e.SelectForRouteWithDecision([]int{1, 2, 3}, "m", nil, 0, true, "other")
				require.NotNil(t, lease)
				assert.Equal(t, 3, id, "another group must not inherit cache history")
				lease.Release()
			} else {
				assert.InDelta(t, 1000, counts[2], 150)
				assert.InDelta(t, 1000, counts[3], 150)
			}
			_, err = e.SetPolicy(2, Policy{Mode: "auto"}, "test")
			require.NoError(t, err)
			id, lease, reason := e.Select([]int{1, 2, 3}, "m", nil, 0, "g")
			require.NotNil(t, lease)
			assert.Equal(t, 1, id, "original branch keeps procurement ranking")
			assert.Equal(t, "lowest_rate", reason)
			lease.Release()
			id, lease, _, _ = e.SelectForRouteWithDecision([]int{1, 2, 3}, "m", nil, 1, true, "g")
			require.NotNil(t, lease)
			assert.Equal(t, 1, id, "pool must not take a known affinity owner")
			lease.Release()
			id, lease, _, _ = e.SelectForRouteWithDecision([]int{1, 2, 3}, "m", map[int]bool{2: true, 3: true}, 0, true, "g")
			require.NotNil(t, lease)
			assert.Equal(t, 1, id, "unavailable pool falls back to the original route")
			lease.Release()
		})
	}
}

func TestContinuationKeepsEligibleOwnerAcrossCostPriorityAndCanary(t *testing.T) {
	for _, scenario := range []string{"expensive", "priority", "canary", "excluded", "paused", "capacity", "disabled"} {
		t.Run(scenario, func(t *testing.T) {
			e := New("")
			e.Sync([]Channel{{ID: 1, Identity: "a", Status: 1, Models: []string{"m"}, Groups: []string{"g"}, Weight: 1}, {ID: 2, Identity: "b", Status: 1, Models: []string{"m"}, Groups: []string{"g"}, Weight: 1}})
			_, err := e.SetConfig(Config{Mode: "auto"})
			require.NoError(t, err)
			_, err = e.SetPolicy(1, Policy{Mode: "auto", ManualRate: common.GetPointer(0.01), Priority: common.GetPointer(int64(100))}, "test")
			require.NoError(t, err)
			_, err = e.SetPolicy(2, Policy{Mode: "auto", ManualRate: common.GetPointer(0.9)}, "test")
			require.NoError(t, err)
			excluded := map[int]bool{}
			want := 2
			switch scenario {
			case "priority":
				e.config.Mode = "manual"
			case "canary":
				m := e.metricLocked(e.channels[2], "m", "g")
				m.SoftAdmissionPercent = 5
				m.SoftState = "reduced"
			case "excluded":
				excluded[2], want = true, 1
			case "paused":
				e.channels[2].policy.Mode, want = "paused", 1
			case "capacity":
				e.channels[2].policy.MaxConcurrency, e.channels[2].inFlight, want = 1, 1, 1
			case "disabled":
				e.channels[2].channel.Status, want = 2, 1
			}
			id, lease, _, decision := e.SelectForRouteWithDecision([]int{1, 2}, "m", excluded, 2, true, "g")
			require.NotNil(t, lease)
			defer lease.Release()
			assert.Equal(t, want, id)
			if want == 2 {
				assert.Equal(t, "affinity", decision.SelectionSource)
			}
		})
	}
}

func TestHighCachePoolAdmissionAndPersistence(t *testing.T) {
	e := New(filepath.Join(t.TempDir(), "scheduler.json"))
	low, high := .01, .2
	e.Sync([]Channel{{ID: 1, Status: 1, Models: []string{"m"}, Groups: []string{"g"}, Rate: &low, RateSource: "api", RateFreshUntil: time.Now().Add(time.Hour).Unix()}, {ID: 2, Status: 1, Models: []string{"m"}, Groups: []string{"g"}, Rate: &high, RateSource: "api", RateFreshUntil: time.Now().Add(time.Hour).Unix()}})
	pool := HighCachePoolConfig{ChannelIDs: []int{2}, ProbabilityPercent: 30, Selection: "effective_cost"}
	_, err := e.PatchSettings(ConfigPatch{Mode: common.GetPointer("auto"), HighCachePool: &pool})
	require.NoError(t, err)
	pool.ChannelIDs[0] = 99
	assert.Equal(t, []int{2}, e.Config().HighCachePool.ChannelIDs)
	config := e.Snapshot().Config
	config.HighCachePool.ChannelIDs[0] = 99
	assert.Equal(t, []int{2}, e.Config().HighCachePool.ChannelIDs)
	draws := 0
	for range 10000 {
		if e.DrawHighCacheRoute() {
			draws++
		}
	}
	assert.InDelta(t, 3000, draws, 300)
	e.mu.Lock()
	m := e.metricLocked(e.channels[2], "m", "g")
	m.SoftAdmissionPercent, m.SoftState = 50, "reduced"
	e.mu.Unlock()
	counts := map[int]int{}
	for range 4 {
		id, lease, _, _ := e.SelectForRouteWithDecision([]int{1, 2}, "m", nil, 0, true, "g")
		require.NotNil(t, lease)
		counts[id]++
		lease.Release()
	}
	assert.Equal(t, map[int]int{1: 2, 2: 2}, counts)
	for _, mode := range []string{"paused", "drain"} {
		_, err = e.SetPolicy(2, Policy{Mode: mode}, "test")
		require.NoError(t, err)
		id, lease, _, _ := e.SelectForRouteWithDecision([]int{1, 2}, "m", nil, 0, true, "g")
		require.NotNil(t, lease)
		assert.Equal(t, 1, id)
		lease.Release()
	}
	pool = HighCachePoolConfig{ChannelIDs: []int{2}, ProbabilityPercent: 0, Selection: "random"}
	_, err = e.PatchSettings(ConfigPatch{HighCachePool: &pool})
	require.NoError(t, err)
	assert.False(t, e.DrawHighCacheRoute())
	loaded := New(e.path)
	require.NoError(t, loaded.Load())
	assert.Equal(t, pool, loaded.Config().HighCachePool, "explicit zero survives restart")
	pool.ChannelIDs = []int{}
	pool.ProbabilityPercent = 100
	_, err = loaded.PatchSettings(ConfigPatch{HighCachePool: &pool})
	require.NoError(t, err)
	assert.False(t, loaded.DrawHighCacheRoute())
	reloaded := New(e.path)
	require.NoError(t, reloaded.Load())
	assert.Empty(t, reloaded.Config().HighCachePool.ChannelIDs, "cleared pool stays empty")
	for _, invalid := range []HighCachePoolConfig{
		{ChannelIDs: []int{1, 1}, ProbabilityPercent: 30, Selection: "random"},
		{ChannelIDs: []int{-1}, ProbabilityPercent: 30, Selection: "random"},
		{ProbabilityPercent: -1, Selection: "random"}, {ProbabilityPercent: 101, Selection: "random"},
		{ProbabilityPercent: math.NaN(), Selection: "random"}, {ProbabilityPercent: math.Inf(1), Selection: "random"},
		{ProbabilityPercent: 30, Selection: "bad"},
	} {
		_, err = reloaded.PatchSettings(ConfigPatch{HighCachePool: &invalid})
		require.Error(t, err)
		assert.Equal(t, pool, reloaded.Config().HighCachePool)
	}
}

func TestAdaptiveDeliveryBufferPersistsExpiresAndFollowsIdentity(t *testing.T) {
	now := time.Unix(1800000000, 0)
	path := filepath.Join(t.TempDir(), "scheduler.json")
	e := New(path)
	e.now = func() time.Time { return now }
	channels := []Channel{{ID: 1, Identity: "original", Status: 1, Models: []string{"m"}, Groups: []string{"g"}}}
	e.Sync(channels)
	require.Zero(t, e.DeliveryBuffer(1))
	for _, sample := range []AttemptSample{
		{ChannelID: 1, Model: "m", Group: "g", Success: true, DeliveryFailure: true},
		{ChannelID: 1, Model: "m", Group: "g", Ignored: true, DeliveryFailure: true},
		{ChannelID: 1, Model: "m", Group: "g", RecoveryProbe: true, DeliveryFailure: true},
		{ChannelID: 1, Model: "m", Group: "g", DeliveryFailure: true, Identity: "stale"},
	} {
		e.Observe(sample)
		assert.Zero(t, e.DeliveryBuffer(1))
	}
	e.Observe(AttemptSample{ChannelID: 1, Model: "m", Group: "g", Identity: "original", DeliveryFailure: true, Outcome: &UserOutcome{HealthOutcome: "failure"}})
	assert.Equal(t, time.Second, e.DeliveryBuffer(1))
	firstUntil := e.Snapshot().Channels[0].DeliveryBufferUntil
	now = now.Add(10 * time.Minute)
	e.Observe(AttemptSample{ChannelID: 1, Model: "m", Group: "g", Success: true})
	e.Observe(AttemptSample{ChannelID: 1, Model: "m", Group: "g"})
	assert.Equal(t, firstUntil, e.Snapshot().Channels[0].DeliveryBufferUntil, "ordinary outcomes must not extend stream protection")
	e.Observe(AttemptSample{ChannelID: 1, Model: "m", Group: "g", DeliveryFailure: true})
	assert.Greater(t, e.Snapshot().Channels[0].DeliveryBufferUntil, firstUntil)
	require.NoError(t, e.Save())
	loaded := New(path)
	loaded.now = e.now
	require.NoError(t, loaded.Load())
	assert.Equal(t, time.Second, loaded.DeliveryBuffer(1))
	assert.EqualValues(t, 1000, loaded.Snapshot().Channels[0].DeliveryBufferMS)
	now = now.Add(30 * time.Minute)
	assert.Zero(t, loaded.DeliveryBuffer(1))
	assert.Zero(t, loaded.Snapshot().Channels[0].DeliveryBufferMS)
	loaded.Observe(AttemptSample{ChannelID: 1, Model: "m", Group: "g", DeliveryFailure: true})
	channels[0].Identity = "replacement"
	loaded.Sync(channels)
	assert.Zero(t, loaded.DeliveryBuffer(1), "replacement credentials must not inherit incident state")
}

func TestSoftAdmissionActuallySplitsCheapestNewTrafficAndKeepsAffinity(t *testing.T) {
	for _, tc := range []struct{ failures, percent, selected int }{
		{5, 50, 2}, {7, 25, 1}, {9, 0, 0},
	} {
		t.Run(fmt.Sprintf("failures_%d", tc.failures), func(t *testing.T) {
			now := time.Unix(1800000000, 0)
			e := New("")
			e.now = func() time.Time { return now }
			low, high := .1, .2
			e.Sync([]Channel{
				{ID: 1, Identity: "a", Status: 1, Models: []string{"m"}, Groups: []string{"g", "other"}, Rate: &low, RateSource: "api", RateFreshUntil: now.Add(time.Hour).Unix(), Weight: 1},
				{ID: 2, Identity: "b", Status: 1, Models: []string{"m"}, Groups: []string{"g"}, Rate: &high, RateSource: "api", RateFreshUntil: now.Add(time.Hour).Unix(), Weight: 1},
			})
			_, err := e.SetConfig(Config{Mode: "auto", ConsecutiveFailureThreshold: 100, ErrorRateWindow: 20, ErrorRateThresholdPercent: 100})
			require.NoError(t, err)
			for i := range 19 {
				e.Observe(AttemptSample{ChannelID: 1, Model: "m", Group: "g", Success: i >= tc.failures})
			}
			assert.Equal(t, 100, e.Snapshot().Channels[0].ModelStats[0].SoftAdmissionPercent, "a partial window cannot reduce admission")
			e.Observe(AttemptSample{ChannelID: 1, Model: "m", Group: "g", Success: true})
			assert.Equal(t, tc.percent, e.Snapshot().Channels[0].SoftAdmissionPercent)
			selected := 0
			for range 4 {
				// Neither dashboard nor route/decision previews can consume traffic slots.
				e.Snapshot()
				e.RoutePlan("m", "g", "", false)
				e.mu.Lock()
				e.decisionLocked([]int{1, 2}, "m", "g", nil, 0, 0, "preview")
				e.mu.Unlock()
				id, lease, _, decision := e.SelectWithDecision([]int{1, 2}, "m", nil, 0, "g")
				require.NotNil(t, lease)
				if id == 1 {
					selected++
				} else {
					expected := "soft_admission_reduced"
					if tc.percent == 0 {
						expected = "soft_auto_drain"
					}
					var cause string
					for _, c := range decision.Candidates {
						if c.ChannelID == 1 {
							cause = c.Reason
						}
					}
					assert.Equal(t, expected, cause)
				}
				lease.Release()
			}
			assert.Equal(t, tc.selected, selected)
			if tc.percent > 0 {
				for range 4 {
					id, lease, _ := e.Select([]int{1}, "m", nil, 0, "g")
					require.NotNil(t, lease, "partial admission must not fail without an alternative")
					assert.Equal(t, 1, id)
					lease.Release()
				}
			}
			id, lease, reason := e.Select([]int{1, 2}, "m", nil, 1, "g")
			require.NotNil(t, lease)
			if tc.percent == 0 {
				assert.Equal(t, 2, id, "zero admission cannot be bypassed by a new sticky session")
			} else if id == 1 {
				assert.Equal(t, "affinity_retained", reason)
			}
			lease.Release()
			lease, reason = e.Acquire(1, "m", true, "g")
			require.NotNil(t, lease)
			lease.Release()
			lease, reason = e.Acquire(1, "m", false, "other")
			require.NotNil(t, lease, "another model/group retains its own admission")
			lease.Release()
			consecutive := 1
			_, err = e.PatchSettings(ConfigPatch{ConsecutiveFailureThreshold: &consecutive})
			require.NoError(t, err)
			e.Observe(AttemptSample{ChannelID: 1, Model: "m", Group: "g"})
			lease, reason = e.Acquire(1, "m", true, "g")
			require.NotNil(t, lease, "soft exit drains established affinity instead of breaking the session")
			assert.Equal(t, "affinity_retained_during_soft_exit", reason)
			lease.Release()
			lease, reason = e.Acquire(1, "m", false, "g")
			assert.Nil(t, lease, "full soft exit rejects new sessions")
			assert.Equal(t, "circuit_open", reason)
		})
	}
}

func TestSoftAdmissionPercentForReadsExactMetricWithoutCreatingState(t *testing.T) {
	e := New("")
	e.Sync([]Channel{{ID: 1, Status: 1, Models: []string{"m"}, Groups: []string{"g", "other"}}})
	mode := "auto"
	_, err := e.PatchSettings(ConfigPatch{Mode: &mode})
	require.NoError(t, err)
	for i := range 20 {
		e.Observe(AttemptSample{ChannelID: 1, Model: "m", Group: "g", Success: i%2 == 1 || i >= 18})
	}

	percent, found := e.SoftAdmissionPercentFor(1, "m", "g")
	assert.True(t, found)
	assert.Equal(t, 0, percent)
	percent, found = e.SoftAdmissionPercentFor(1, "m", "other")
	assert.True(t, found)
	assert.Equal(t, 100, percent, "a different group must not inherit the exhausted admission")
	percent, found = e.SoftAdmissionPercentFor(2, "m", "g")
	assert.False(t, found)
	assert.Zero(t, percent)

	e.mu.Lock()
	metricCount := len(e.channels[1].metrics)
	e.mu.Unlock()
	_, found = e.SoftAdmissionPercentFor(1, "unseen", "g")
	assert.True(t, found)
	e.mu.Lock()
	assert.Len(t, e.channels[1].metrics, metricCount, "a read must not create a metric")
	e.mu.Unlock()
}

func TestExitedOwnerCannotStartNewAffinityButSupportsBoundRetryAndLastResort(t *testing.T) {
	e := New("")
	e.Sync([]Channel{
		{ID: 1, Identity: "a", Status: 1, Models: []string{"m"}, Groups: []string{"g"}, Weight: 1},
		{ID: 2, Identity: "b", Status: 1, Models: []string{"m"}, Groups: []string{"g"}, Weight: 1},
	})
	mode, consecutiveFailures, window, threshold := "auto", 100, 20, 100
	_, err := e.PatchSettings(ConfigPatch{Mode: &mode, ConsecutiveFailureThreshold: &consecutiveFailures, ErrorRateWindow: &window, ErrorRateThresholdPercent: &threshold})
	require.NoError(t, err)
	for i := range 20 {
		e.Observe(AttemptSample{ChannelID: 1, Model: "m", Group: "g", Success: i < 8})
	}
	percent, health, found := e.NewSessionAdmission(1, "m", "g")
	require.True(t, found)
	require.Zero(t, percent)
	require.Equal(t, "healthy", health)

	lease, reason := e.AcquireNewSessionAffinity(1, "m", "g")
	assert.Nil(t, lease, "a new request cannot start on an exited sticky owner")
	assert.Equal(t, "soft_auto_drain", reason)
	id, lease, reason, decision := e.SelectWithDecision([]int{1, 2}, "m", nil, 1, "g")
	require.NotNil(t, lease)
	assert.Equal(t, 2, id, "the healthy replacement beats the old affinity owner")
	assert.NotNil(t, decision)
	lease.Release()

	lease, reason = e.Acquire(1, "m", true, "g")
	require.NotNil(t, lease, "an already-started request keeps its bounded same-account retry path")
	lease.Release()

	id, lease, reason, _ = e.SelectWithDecision([]int{1}, "m", nil, 1, "g")
	require.NotNil(t, lease, "without a healthy alternative, the engine exposes a last-resort attempt")
	assert.Equal(t, 1, id)
	assert.Equal(t, "last_resort_unhealthy", reason)
	lease.Release()
}

func TestFivePercentCanaryUsesBoundedLastResortWhenAlone(t *testing.T) {
	e := New("")
	e.Sync([]Channel{{ID: 1, Identity: "a", Status: 1, Models: []string{"m"}, Groups: []string{"g"}, Weight: 1}})
	mode := "auto"
	_, err := e.PatchSettings(ConfigPatch{Mode: &mode})
	require.NoError(t, err)
	e.mu.Lock()
	m := e.metricLocked(e.channels[1], "m", "g")
	m.SoftAdmissionPercent, m.SoftState = 5, softAdmissionState(5)
	e.mu.Unlock()

	id, lease, reason, _ := e.SelectWithDecision([]int{1}, "m", nil, 0, "g")
	require.NotNil(t, lease, "one bounded last-resort request is allowed after no healthy route exists")
	assert.Equal(t, 1, id)
	assert.Equal(t, "last_resort_unhealthy", reason)
	lease.Release()
}

func TestSoftAdmissionRecoversOnlyWithFreshEvidenceAndPersists(t *testing.T) {
	now := time.Unix(1800000000, 0)
	path := filepath.Join(t.TempDir(), "scheduler.json")
	e := New(path)
	e.now = func() time.Time { return now }
	ch := []Channel{{ID: 1, Identity: "a", Status: 1, Models: []string{"m"}, Groups: []string{"g"}, Weight: 1}}
	e.Sync(ch)
	_, err := e.SetConfig(Config{Mode: "auto", ConsecutiveFailureThreshold: 100, ErrorRateWindow: 20, ErrorRateThresholdPercent: 100})
	require.NoError(t, err)
	for i := range 20 {
		e.Observe(AttemptSample{ChannelID: 1, Model: "m", Group: "g", Success: i >= 9})
	}
	assert.Equal(t, 0, e.Snapshot().Channels[0].SoftAdmissionPercent)
	_, err = e.SetSoftExit(1, true)
	require.NoError(t, err)
	now = now.Add(10 * time.Minute)
	assert.Equal(t, 0, e.Snapshot().Channels[0].SoftAdmissionPercent, "an idle clock cannot prove recovery")
	e.RoutePlan("m", "g", "", false)
	assert.Equal(t, 0, e.Snapshot().Channels[0].SoftAdmissionPercent)
	e.Observe(AttemptSample{ChannelID: 1, Model: "m", Group: "g", Success: true})
	assert.Equal(t, 0, e.Snapshot().Channels[0].SoftAdmissionPercent, "one success cannot restore an account")
	e.Observe(AttemptSample{ChannelID: 1, Model: "m", Group: "g", Success: true})
	assert.Equal(t, 0, e.Snapshot().Channels[0].SoftAdmissionPercent, "two successes are still insufficient for a canary")
	e.Observe(AttemptSample{ChannelID: 1, Model: "m", Group: "g", Success: true})
	assert.Equal(t, 5, e.Snapshot().Channels[0].SoftAdmissionPercent)
	require.NoError(t, e.Save())
	loaded := New(path)
	loaded.now = e.now
	require.NoError(t, loaded.Load())
	e = loaded
	assert.Equal(t, 5, e.Snapshot().Channels[0].SoftAdmissionPercent)
	now = now.Add(5 * time.Minute)
	for range 3 {
		e.Observe(AttemptSample{ChannelID: 1, Model: "m", Group: "g", Success: true})
	}
	assert.Equal(t, 10, e.Snapshot().Channels[0].SoftAdmissionPercent)
	canaryFailureThreshold := 3
	_, err = e.PatchSettings(ConfigPatch{ConsecutiveFailureThreshold: &canaryFailureThreshold})
	require.NoError(t, err)
	for range 2 {
		e.Observe(AttemptSample{ChannelID: 1, Model: "m", Group: "g", Success: false})
	}
	assert.Equal(t, 10, e.Snapshot().Channels[0].SoftAdmissionPercent, "two failures remain below the three-consecutive threshold")
	e.Observe(AttemptSample{ChannelID: 1, Model: "m", Group: "g", Success: false})
	assert.Equal(t, 0, e.Snapshot().Channels[0].SoftAdmissionPercent, "three consecutive canary failures return the account to zero admission")
	assert.Equal(t, "open", e.Snapshot().Channels[0].ModelStats[0].Health)
	assert.Equal(t, "drain", e.Snapshot().Channels[0].Policy.Mode, "automatic recovery must not cancel manual soft exit")
	ch[0].Identity = "replacement"
	e.Sync(ch)
	assert.Equal(t, 100, e.Snapshot().Channels[0].SoftAdmissionPercent)
	assert.Empty(t, e.Snapshot().Channels[0].ModelStats)
}

func TestAutomaticSoftDrainRetainsOptedInIdleProbeRecovery(t *testing.T) {
	now := time.Unix(1800000000, 0)
	e := New("")
	e.now = func() time.Time { return now }
	e.Sync([]Channel{{ID: 1, Identity: "a", Status: 1, Models: []string{"m"}, Groups: []string{"g"}, ProbePaths: map[string]string{"m": "/v1/responses"}, Weight: 1}})
	_, err := e.SetConfig(Config{Mode: "auto", ProbeModels: []string{"m"}, ConsecutiveFailureThreshold: 100, ErrorRateWindow: 20, ErrorRateThresholdPercent: 100})
	require.NoError(t, err)
	for i := range 20 {
		e.Observe(AttemptSample{ChannelID: 1, Model: "m", Group: "g", RequestPath: "/v1/responses", Success: i >= 9})
	}
	assert.Equal(t, 0, e.Snapshot().Channels[0].SoftAdmissionPercent)
	requests := e.Snapshot().Channels[0].Requests
	now = now.Add(31 * time.Minute)
	task, _ := e.ClaimBackgroundProbe()
	require.NotNil(t, task, "automatic soft drain must retain already opted-in idle probes")
	assert.Equal(t, "idle", task.Kind)
	require.True(t, e.CompleteRecoveryProbe(*task, RecoveryProbeResult{Success: true}))
	view := e.Snapshot().Channels[0]
	assert.Equal(t, 5, view.SoftAdmissionPercent, "a successful idle probe starts a canary instead of restoring full admission")
	assert.Equal(t, requests, view.Requests, "synthetic recovery evidence never enters the real sample count")
	assert.Len(t, view.ModelStats[0].FailureWindow, 20)
	assert.Empty(t, view.ModelStats[0].SoftFailureWindow, "canary measurements start after recovery")
}

func TestManualSoftExitPreservesPolicyAndRestoresModeAtomically(t *testing.T) {
	path := filepath.Join(t.TempDir(), "scheduler.json")
	e := New(path)
	e.Sync([]Channel{{ID: 1, Identity: "a", Status: 1, Models: []string{"m"}, Groups: []string{"g"}, Weight: 1}})
	rate, weight, priority := .12, 7, int64(4)
	original := Policy{Mode: "manual", ManualRate: &rate, Priority: &priority, Weight: &weight, MaxConcurrency: 3}
	_, err := e.SetPolicy(1, original, "")
	require.NoError(t, err)
	version, err := e.SetSoftExit(1, true)
	require.NoError(t, err)
	same, err := e.SetSoftExit(1, true)
	require.NoError(t, err)
	assert.Equal(t, version, same)
	expected := original
	expected.Mode = "drain"
	assert.Equal(t, expected, e.Snapshot().Channels[0].Policy)
	lease, reason := e.Acquire(1, "m", false, "g")
	assert.Nil(t, lease)
	assert.Equal(t, "draining", reason)
	lease, _ = e.Acquire(1, "m", true, "g")
	require.NotNil(t, lease)
	lease.Release()
	loaded := New(path)
	require.NoError(t, loaded.Load())
	_, err = loaded.SetSoftExit(1, false)
	require.NoError(t, err)
	assert.Equal(t, original, loaded.Snapshot().Channels[0].Policy)
	_, err = loaded.SetSoftExit(1, true)
	require.NoError(t, err)
	replacement := original
	replacement.Mode = "auto"
	replacement.MaxConcurrency = 9
	_, err = loaded.SetPolicy(1, replacement, "external_policy_change")
	require.NoError(t, err)
	_, err = loaded.SetSoftExit(1, false)
	require.NoError(t, err)
	assert.Equal(t, replacement, loaded.Snapshot().Channels[0].Policy, "old resume mode must not override a later explicit mode")
	paused := replacement
	paused.Mode = "paused"
	_, err = loaded.SetPolicy(1, paused, "")
	require.NoError(t, err)
	_, err = loaded.SetSoftExit(1, true)
	require.Error(t, err)
	assert.Equal(t, "paused", loaded.Snapshot().Channels[0].Policy.Mode)
	_, err = loaded.SetPolicy(1, replacement, "")
	require.NoError(t, err)
	blocked := filepath.Join(t.TempDir(), "file")
	require.NoError(t, os.WriteFile(blocked, []byte("x"), 0600))
	loaded.path = filepath.Join(blocked, "scheduler.json")
	_, err = loaded.SetSoftExit(1, true)
	require.Error(t, err)
	assert.Equal(t, replacement, loaded.Snapshot().Channels[0].Policy)
	loaded.Sync([]Channel{{ID: 1, Identity: "a", Status: 2}})
	_, err = loaded.SetSoftExit(1, false)
	require.Error(t, err)
	assert.Equal(t, 2, loaded.Snapshot().Channels[0].Status)
}

func TestRestoreAdmissionRestoresAllModelsAndGroupsAndPreservesPolicy(t *testing.T) {
	for _, mode := range []string{"auto", "manual"} {
		for _, percent := range []int{0, 25, 50} {
			for _, drain := range []bool{false, true} {
				t.Run(fmt.Sprintf("%s/%d/drain=%t", mode, percent, drain), func(t *testing.T) {
					now := time.Unix(1800000000, 0)
					path := filepath.Join(t.TempDir(), "scheduler.json")
					e := New(path)
					e.now = func() time.Time { return now }
					e.Sync([]Channel{{ID: 1, Identity: "a", Status: 1, Models: []string{"m", "n"}, Groups: []string{"g", "other"}, Priority: 8, Weight: 2}})
					_, err := e.SetConfig(Config{Mode: "auto", ConsecutiveFailureThreshold: 100, ErrorRateWindow: 20, ErrorRateThresholdPercent: 100})
					require.NoError(t, err)
					rate, weight, priority := .12, 7, int64(4)
					policy := Policy{Mode: mode, ManualRate: &rate, Priority: &priority, Weight: &weight, MaxConcurrency: 3}
					_, err = e.SetPolicy(1, policy, "")
					require.NoError(t, err)
					failures := map[int]int{0: 9, 25: 7, 50: 5}[percent]
					for _, model := range []string{"m", "n"} {
						for _, group := range []string{"g", "other"} {
							for i := range 20 {
								e.Observe(AttemptSample{ChannelID: 1, Model: model, Group: group, Success: i >= failures, Reason: "upstream_failure", DeliveryFailure: i == 0, InputTokens: 10, CacheReadTokens: 3})
							}
						}
					}
					assert.Equal(t, percent, e.Snapshot().Channels[0].SoftAdmissionPercent)
					if drain {
						_, err = e.SetSoftExit(1, true)
						require.NoError(t, err)
					}
					lease, _ := e.Acquire(1, "m", true, "g")
					require.NotNil(t, lease)
					before := e.Snapshot().Channels[0]
					historyBefore := e.History(1, HistoryLimit, 1, "").Total
					version, err := e.RestoreAdmission(1)
					require.NoError(t, err)
					after := e.Snapshot().Channels[0]
					assert.Equal(t, policy, after.Policy)
					assert.Equal(t, before.Channel, after.Channel)
					assert.Equal(t, before.InFlight, after.InFlight)
					assert.Equal(t, before.DeliveryBufferUntil, after.DeliveryBufferUntil)
					assert.Equal(t, before.Requests, after.Requests)
					assert.Equal(t, before.Successes, after.Successes)
					assert.Equal(t, before.Failures, after.Failures)
					assert.Equal(t, before.InputTokens, after.InputTokens)
					assert.Equal(t, before.CacheReadTokens, after.CacheReadTokens)
					assert.Equal(t, before.EWMAError, after.EWMAError)
					assert.Equal(t, before.LastSuccessAt, after.LastSuccessAt)
					require.Len(t, after.ModelStats, 4)
					for i, m := range after.ModelStats {
						assert.Equal(t, 100, m.SoftAdmissionPercent)
						assert.Equal(t, "normal", m.SoftState)
						assert.Empty(t, m.FailureWindow)
						assert.Zero(t, m.SoftAdmissionCursor)
						assert.Zero(t, m.SoftRecoveryAnchorAt)
						assert.Zero(t, m.SoftNextRecoveryAt)
						assert.Zero(t, m.SoftLastFailureAt)
						assert.Equal(t, before.ModelStats[i].LastFailureReason, m.LastFailureReason)
					}
					assert.Equal(t, historyBefore+1, e.History(1, HistoryLimit, 1, "").Total)
					same, err := e.RestoreAdmission(1)
					require.NoError(t, err)
					assert.Equal(t, version, same, "repeated restoration is a no-op")
					assert.Equal(t, historyBefore+1, e.History(1, HistoryLimit, 1, "").Total)
					lease.Release()
					assert.Zero(t, e.Snapshot().Summary.InFlight)
					for range 100 {
						id, admitted, _ := e.Select([]int{1}, "m", nil, 0, "g")
						require.NotNil(t, admitted, "every new admission must be available")
						assert.Equal(t, 1, id)
						admitted.Release()
					}
					loaded := New(path)
					loaded.now = e.now
					require.NoError(t, loaded.Load())
					assert.Equal(t, policy, loaded.Snapshot().Channels[0].Policy)
					assert.Equal(t, 100, loaded.Snapshot().Channels[0].SoftAdmissionPercent)
					assert.Equal(t, e.channels[1].admissionEpoch, loaded.channels[1].admissionEpoch)
					assert.Empty(t, loaded.channels[1].softExitPreviousMode)
				})
			}
		}
	}
}

func TestRestoreAdmissionFencesOldAttemptsWithoutDiscardingEvidence(t *testing.T) {
	e := New("")
	e.Sync([]Channel{{ID: 1, Identity: "a", Status: 1, Models: []string{"m"}, Groups: []string{"g"}, Weight: 1}})
	_, err := e.SetConfig(Config{Mode: "auto", ConsecutiveFailureThreshold: 2})
	require.NoError(t, err)
	old := e.Track(1, "m", "g")
	require.NotNil(t, old)
	e.Observe(AttemptSample{ChannelID: 1, Model: "m", Group: "g"})
	e.Observe(AttemptSample{ChannelID: 1, Model: "m", Group: "g"})
	_, err = e.RestoreAdmission(1)
	require.NoError(t, err)
	assert.Equal(t, 1, e.Snapshot().Summary.InFlight)
	before := e.Snapshot().Channels[0]
	for range 3 {
		e.Observe(AttemptSample{ChannelID: 1, Identity: old.Identity, AdmissionEpoch: &old.AdmissionEpoch, Model: "m", Group: "g", Reason: "old_failure", InputTokens: 5})
	}
	after := e.Snapshot().Channels[0]
	assert.Equal(t, before.Requests+3, after.Requests)
	assert.Equal(t, before.Failures+3, after.Failures)
	assert.Equal(t, before.InputTokens+15, after.InputTokens)
	assert.Equal(t, 100, after.SoftAdmissionPercent)
	assert.Empty(t, after.ModelStats[0].FailureWindow)
	assert.Zero(t, after.ConsecutiveFailures)
	assert.Equal(t, "old_failure", after.ModelStats[0].LastFailureReason)
	assert.Equal(t, "old_failure", e.History(1, 1, 1, "attempt").Items[0].Reason)
	current, _ := e.Acquire(1, "m", false, "g")
	require.NotNil(t, current)
	require.NotEqual(t, old.AdmissionEpoch, current.AdmissionEpoch)
	e.Observe(AttemptSample{ChannelID: 1, Identity: current.Identity, AdmissionEpoch: &current.AdmissionEpoch, Model: "m", Group: "g"})
	e.Observe(AttemptSample{ChannelID: 1, Identity: old.Identity, AdmissionEpoch: &old.AdmissionEpoch, Model: "m", Group: "g", Success: true})
	assert.Equal(t, 1, e.Snapshot().Channels[0].ConsecutiveFailures, "late successes cannot erase new failure evidence")
	e.Observe(AttemptSample{ChannelID: 1, Identity: current.Identity, AdmissionEpoch: &current.AdmissionEpoch, Model: "m", Group: "g"})
	assert.Equal(t, 0, e.Snapshot().Channels[0].SoftAdmissionPercent, "new failures retain normal protection")
	assert.Equal(t, "open", e.Snapshot().Channels[0].Health)
	old.Release()
	old.Release()
	current.Release()
	assert.Zero(t, e.Snapshot().Summary.InFlight)
}

func TestRestoreAdmissionRejectsDelayedAutomaticSoftExit(t *testing.T) {
	e := New("")
	e.Sync([]Channel{{ID: 1, Identity: "a", Status: 1, Models: []string{"m"}, Groups: []string{"g"}}})
	old := e.Track(1, "m", "g")
	require.NotNil(t, old)
	_, err := e.SetSoftExit(1, true)
	require.NoError(t, err)
	version, err := e.RestoreAdmission(1)
	require.NoError(t, err)
	same, err := e.SetSoftExitForAdmission(1, old.Identity, old.AdmissionEpoch)
	require.NoError(t, err)
	assert.Equal(t, version, same)
	assert.Equal(t, "auto", e.Snapshot().Channels[0].Policy.Mode)
	current := e.Track(1, "m", "g")
	require.NotNil(t, current)
	_, err = e.SetSoftExitForAdmission(1, "replaced-credential", current.AdmissionEpoch)
	require.NoError(t, err)
	assert.Equal(t, "auto", e.Snapshot().Channels[0].Policy.Mode)
	_, err = e.SetSoftExitForAdmission(1, current.Identity, current.AdmissionEpoch)
	require.NoError(t, err)
	assert.Equal(t, "drain", e.Snapshot().Channels[0].Policy.Mode, "new confirmed failures retain automatic protection")
	old.Release()
	current.Release()
	assert.Zero(t, e.Snapshot().Summary.InFlight)
}

func TestRestoreAdmissionInvalidatesLiveAndExpiredRecoveryProbes(t *testing.T) {
	for _, expired := range []bool{false, true} {
		t.Run(fmt.Sprintf("expired=%t", expired), func(t *testing.T) {
			now := time.Unix(1800000000, 0)
			path := filepath.Join(t.TempDir(), "scheduler.json")
			e := New(path)
			e.now = func() time.Time { return now }
			rate := .1
			e.Sync([]Channel{{ID: 1, Identity: "a", Status: 1, Models: []string{"m"}, Groups: []string{"g"}, ProbePaths: map[string]string{"m": "/v1/responses"}, Weight: 1, Rate: &rate, RateSource: "api", RateFreshUntil: now.Add(24 * time.Hour).Unix()}})
			_, err := e.SetConfig(Config{Mode: "auto", ProbeModels: []string{"m"}})
			require.NoError(t, err)
			for range 3 {
				e.Observe(AttemptSample{ChannelID: 1, Model: "m", Group: "g", RequestPath: "/v1/responses"})
			}
			now = now.Add(31 * time.Minute)
			task, reason := e.ClaimRecoveryProbe()
			require.NotNil(t, task, reason)
			// Legacy persisted states can have a circuit with full soft admission.
			m := e.channels[1].metrics[metricKey("m", "g")]
			m.Health, m.RecoveryStage, m.RecoverySuccesses = "half_open", 1, 1
			m.SoftState, m.SoftAdmissionPercent = "normal", 100
			_, err = e.RestoreAdmission(1)
			require.NoError(t, err)
			view := e.Snapshot().Channels[0]
			assert.Equal(t, "unknown", view.Health)
			assert.Equal(t, 1, view.InFlight, "a live probe retains its reservation until completion or expiry")
			assert.Zero(t, view.RecoveryStage)
			assert.Zero(t, view.NextProbeAt)
			assert.Zero(t, view.OpenUntil)
			assert.False(t, view.RecoveryProbeInFlight)
			assert.False(t, e.ValidateRecoveryProbe(*task))
			loaded := New(path)
			loaded.now = e.now
			require.NoError(t, loaded.Load())
			assert.Equal(t, "unknown", loaded.Snapshot().Channels[0].Health, "reload cannot revive the canceled circuit")
			if expired {
				now = now.Add(time.Minute + time.Second)
				_, _ = e.ClaimRecoveryProbe()
			} else {
				assert.False(t, e.CompleteRecoveryProbe(*task, RecoveryProbeResult{Success: false}))
			}
			assert.Zero(t, e.Snapshot().Summary.InFlight)
			assert.Equal(t, 100, e.Snapshot().Channels[0].SoftAdmissionPercent)
			assert.Equal(t, "unknown", e.Snapshot().Channels[0].Health)
			lease, _ := e.Acquire(1, "m", false, "g")
			require.NotNil(t, lease)
			lease.Release()
		})
	}
}

func TestRestoreAdmissionRollsBackAndRefusesUnavailableChannels(t *testing.T) {
	for _, status := range []int{common.ChannelStatusManuallyDisabled, common.ChannelStatusAutoDisabled, common.ChannelStatusQuarantined} {
		e := New("")
		e.Sync([]Channel{{ID: 1, Status: status}})
		_, err := e.RestoreAdmission(1)
		require.Error(t, err)
		assert.Equal(t, status, e.Snapshot().Channels[0].Status)
		assert.Zero(t, e.channels[1].admissionEpoch)
	}
	e := New("")
	e.Sync([]Channel{{ID: 1, Identity: "a", Status: 1, Models: []string{"m"}, Groups: []string{"g"}}})
	_, err := e.SetPolicy(1, Policy{Mode: "paused"}, "")
	require.NoError(t, err)
	_, err = e.RestoreAdmission(1)
	require.Error(t, err)
	assert.Equal(t, "paused", e.Snapshot().Channels[0].Policy.Mode)
	_, err = e.RestoreAdmission(999)
	require.Error(t, err)
	_, err = e.SetPolicy(1, Policy{Mode: "manual", MaxConcurrency: 9}, "")
	require.NoError(t, err)
	_, err = e.SetSoftExit(1, true)
	require.NoError(t, err)
	e.Observe(AttemptSample{ChannelID: 1, Model: "m", Group: "g"})
	state := e.channels[1]
	metric := state.metrics[metricKey("m", "g")]
	beforeMetric, beforePolicy := *metric, state.policy
	beforeEpoch, beforeRevision, beforeVersion, beforeUpdated := state.admissionEpoch, state.policyRevision, e.version, e.updated
	beforeHistory := e.History(1, HistoryLimit, 1, "").Total
	blocked := filepath.Join(t.TempDir(), "file")
	require.NoError(t, os.WriteFile(blocked, []byte("x"), 0600))
	e.path = filepath.Join(blocked, "scheduler.json")
	_, err = e.RestoreAdmission(1)
	require.Error(t, err)
	assert.Equal(t, beforeMetric, *metric)
	assert.Equal(t, beforePolicy, state.policy)
	assert.Equal(t, "manual", state.softExitPreviousMode)
	assert.Equal(t, beforeEpoch, state.admissionEpoch)
	assert.Equal(t, beforeRevision, state.policyRevision)
	assert.Equal(t, beforeVersion, e.version)
	assert.Equal(t, beforeUpdated, e.updated)
	assert.Equal(t, beforeHistory, e.History(1, HistoryLimit, 1, "").Total)
	e.path = ""
	_, err = e.RestoreAdmission(1)
	require.NoError(t, err)
	assert.Equal(t, "manual", state.policy.Mode)
	assert.Equal(t, beforeEpoch+1, state.admissionEpoch)
}

func TestAdaptiveStateLegacyLoadDefaultsToFullAdmission(t *testing.T) {
	path := filepath.Join(t.TempDir(), "scheduler.json")
	data, err := common.Marshal(storedState{Schema: 1, Config: defaultConfig(), Channels: []storedChannel{
		{Channel: Channel{ID: 1, Status: 1, Models: []string{"m"}, Groups: []string{"g"}}, Policy: Policy{Mode: "drain"}, Metrics: map[string]*Metrics{"g\x00m": {Model: "m", Group: "g", Health: "healthy"}}},
	}})
	require.NoError(t, err)
	require.NoError(t, os.WriteFile(path, data, 0600))
	e := New(path)
	require.NoError(t, e.Load())
	assert.Equal(t, 100, e.Snapshot().Channels[0].SoftAdmissionPercent)
	assert.Zero(t, e.DeliveryBuffer(1))
	_, err = e.SetSoftExit(1, false)
	require.NoError(t, err)
	assert.Equal(t, "auto", e.Snapshot().Channels[0].Policy.Mode)
}

func TestCircuitBreakerSettingsPersistAndRejectInvalidAtomicPatches(t *testing.T) {
	path := filepath.Join(t.TempDir(), "scheduler.json")
	e := New(path)
	consecutive, window, percentage, idle, affinity := 5, 4, 50, 2, 4
	_, err := e.PatchSettings(ConfigPatch{ConsecutiveFailureThreshold: &consecutive, ErrorRateWindow: &window, ErrorRateThresholdPercent: &percentage, IdleProbeFailureThreshold: &idle, AffinityRetryLimit: &affinity})
	require.NoError(t, err)
	_, err = e.PatchFirstEventTimeout(45)
	require.NoError(t, err)
	before := e.Config()
	assert.Equal(t, 5, before.ConsecutiveFailureThreshold)
	assert.Equal(t, 4, before.ErrorRateWindow)
	assert.Equal(t, 50, before.ErrorRateThresholdPercent)
	assert.Equal(t, 2, before.IdleProbeFailureThreshold)
	assert.Equal(t, 4, before.AffinityRetryLimit)
	assert.Equal(t, 45, before.FirstEventTimeoutSeconds)
	for _, invalid := range []ConfigPatch{
		{ConsecutiveFailureThreshold: new(int)},
		{ErrorRateWindow: new(int)},
		{ErrorRateThresholdPercent: new(int)},
		{IdleProbeFailureThreshold: new(int)},
	} {
		mode := "manual"
		invalid.Mode = &mode
		require.Error(t, invalid.Validate())
		_, err = e.PatchSettings(invalid)
		require.Error(t, err)
		assert.Equal(t, before, e.Config(), "invalid combined update changed another setting")
	}
	tooLarge, badPercentage, badAffinity := 1001, 101, 11
	for _, invalid := range []ConfigPatch{{ConsecutiveFailureThreshold: &tooLarge}, {ErrorRateWindow: &tooLarge}, {ErrorRateThresholdPercent: &badPercentage}, {IdleProbeFailureThreshold: &tooLarge}, {AffinityRetryLimit: &badAffinity}} {
		_, err = e.PatchSettings(invalid)
		require.Error(t, err)
	}
	loaded := New(path)
	require.NoError(t, loaded.Load())
	assert.Equal(t, before, loaded.Config())
	broken := filepath.Join(t.TempDir(), "not-a-directory")
	require.NoError(t, os.WriteFile(broken, []byte("file"), 0600))
	loaded.path = filepath.Join(broken, "state.json")
	next := 9
	_, err = loaded.PatchSettings(ConfigPatch{ConsecutiveFailureThreshold: &next})
	require.Error(t, err)
	assert.Equal(t, before, loaded.Config(), "failed persistence changed live thresholds")
}

func TestAffinityRetryLimitMigratesAndPersists(t *testing.T) {
	path := filepath.Join(t.TempDir(), "scheduler.json")
	data, err := common.Marshal(storedState{Schema: 1, Config: Config{Mode: "auto", PeakRecoveryIntervalMinutes: 30, FirstEventTimeoutSeconds: 60, ProbeModels: []string{}}, Channels: []storedChannel{}})
	require.NoError(t, err)
	require.NoError(t, os.WriteFile(path, data, 0600))
	e := New(path)
	require.NoError(t, e.Load())
	assert.Equal(t, 10, e.Config().AffinityRetryLimit)
	value := 2
	_, err = e.PatchSettings(ConfigPatch{AffinityRetryLimit: &value})
	require.NoError(t, err)
	loaded := New(path)
	require.NoError(t, loaded.Load())
	assert.Equal(t, 2, loaded.Config().AffinityRetryLimit)
}

func TestCircuitBreakerLegacySettingsAndIndependentConcurrentUpdates(t *testing.T) {
	path := filepath.Join(t.TempDir(), "scheduler.json")
	data, err := common.Marshal(storedState{Schema: 1, Config: Config{Mode: "auto", PeakRecoveryIntervalMinutes: 30, FirstEventTimeoutSeconds: 60, ProbeModels: []string{}}, Channels: []storedChannel{}})
	require.NoError(t, err)
	require.NoError(t, os.WriteFile(path, data, 0600))
	e := New(path)
	require.NoError(t, e.Load())
	assert.Empty(t, e.Config().ProbeModels, "legacy empty selection must not enable paid probes")
	assert.Equal(t, 3, e.Config().ConsecutiveFailureThreshold)
	assert.Equal(t, 20, e.Config().ErrorRateWindow)
	assert.Equal(t, 50, e.Config().ErrorRateThresholdPercent)
	assert.Equal(t, 3, e.Config().IdleProbeFailureThreshold)
	var wg sync.WaitGroup
	errors := make(chan error, 2)
	wg.Go(func() {
		value := 7
		_, err := e.PatchSettings(ConfigPatch{ConsecutiveFailureThreshold: &value})
		errors <- err
	})
	wg.Go(func() { _, err := e.PatchFirstEventTimeout(40); errors <- err })
	wg.Wait()
	require.NoError(t, <-errors)
	require.NoError(t, <-errors)
	assert.Equal(t, 7, e.Config().ConsecutiveFailureThreshold)
	assert.Equal(t, 40, e.Config().FirstEventTimeoutSeconds)
}

func TestCircuitBreakerUsesFullRollingRequestWindowAndPreservesItOnRestart(t *testing.T) {
	for _, tc := range []struct {
		name      string
		successes []bool
	}{
		{"full window opens even when the last attempt succeeded", []bool{false, true, false, true}},
		{"old failures leave the rolling window", []bool{false, true, true, true, false, false}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "scheduler.json")
			e := New(path)
			e.Sync([]Channel{{ID: 1, Status: 1, Models: []string{"m"}, Groups: []string{"a", "b"}, Weight: 1}})
			_, err := e.SetConfig(Config{Mode: "auto", ConsecutiveFailureThreshold: 10, ErrorRateWindow: 4, ErrorRateThresholdPercent: 50})
			require.NoError(t, err)
			for i, success := range tc.successes {
				e.Observe(AttemptSample{ChannelID: 1, Model: "m", Group: "a", Success: success})
				e.Observe(AttemptSample{ChannelID: 1, Model: "m", Group: "a", Ignored: true})
				if i == 1 {
					require.NoError(t, e.Save())
					reloaded := New(path)
					require.NoError(t, reloaded.Load())
					e = reloaded
				}
				health := e.Snapshot().Channels[0].ModelStats[0].Health
				if i == len(tc.successes)-1 {
					assert.Equal(t, "open", health)
				} else {
					assert.NotEqual(t, "open", health, "hard circuit opened before a full over-threshold window at %d", i+1)
				}
			}
			lease, reason := e.Acquire(1, "m", false, "b")
			require.NotNil(t, lease, reason)
			lease.Release()
			assert.LessOrEqual(t, len(e.Snapshot().Channels[0].ModelStats[0].FailureWindow), 4)
		})
	}
}

func TestCircuitBreakerConsecutiveThresholdIsConfigurable(t *testing.T) {
	for _, threshold := range []int{1, 2, 5} {
		e := New("")
		e.Sync([]Channel{{ID: 1, Status: 1, Models: []string{"m"}, Groups: []string{"default"}, Weight: 1}})
		_, err := e.SetConfig(Config{Mode: "auto", ConsecutiveFailureThreshold: threshold, ErrorRateWindow: 1000})
		require.NoError(t, err)
		for i := range threshold {
			e.Observe(AttemptSample{ChannelID: 1, Model: "m", Group: "default"})
			lease, reason := e.Acquire(1, "m", false, "default")
			if i+1 == threshold {
				assert.Nil(t, lease)
				assert.Equal(t, "circuit_open", reason)
			} else {
				require.NotNil(t, lease, reason)
				lease.Release()
			}
		}
		raised := 1000
		_, err = e.PatchSettings(ConfigPatch{ConsecutiveFailureThreshold: &raised})
		require.NoError(t, err)
		lease, reason := e.Acquire(1, "m", false, "default")
		assert.Nil(t, lease, "editing limits must not release an existing circuit")
		assert.Equal(t, "circuit_open", reason)
	}
}

func TestCircuitBreakerIdleThresholdIsConfigurableAndVisible(t *testing.T) {
	for _, threshold := range []int{2, 4} {
		now := time.Date(2026, 11, 4, 12, 0, 0, 0, recoveryLocation)
		e := New("")
		e.now = func() time.Time { return now }
		rate := .1
		e.Sync([]Channel{{ID: 1, Status: 1, Models: []string{"m"}, Groups: []string{"default"}, Weight: 1, Rate: &rate, RateSource: "api", RateFreshUntil: now.Add(24 * time.Hour).Unix()}})
		_, err := e.SetConfig(Config{Mode: "auto", ProbeModels: []string{"m"}, IdleProbeFailureThreshold: threshold})
		require.NoError(t, err)
		for i := range threshold {
			task, reason := e.ClaimBackgroundProbe()
			require.NotNil(t, task, reason)
			require.Equal(t, "idle", task.Kind)
			require.True(t, e.CompleteRecoveryProbe(*task, RecoveryProbeResult{Success: false}))
			lease, reason := e.Acquire(1, "m", false, "default")
			if i+1 == threshold {
				assert.Nil(t, lease)
				assert.Equal(t, "circuit_open", reason)
			} else {
				require.NotNil(t, lease, reason)
				lease.Release()
			}
			now = now.Add(30 * time.Minute)
		}
		assert.Zero(t, e.Snapshot().Summary.Requests)
		assert.Empty(t, e.Snapshot().Channels[0].ModelStats[0].FailureWindow)
		plan := e.RoutePlan("m", "default", "m", false)
		assert.Equal(t, threshold, plan.IdleProbeFailureThreshold)
		assert.Equal(t, threshold, plan.Groups[0].Candidates[0].IdleProbeFailureThreshold)
	}
}

func TestCircuitBreakerRecoveryStartsCanaryWithFreshRealRequestWindows(t *testing.T) {
	now := time.Date(2026, 11, 4, 12, 0, 0, 0, recoveryLocation)
	e := New("")
	e.now = func() time.Time { return now }
	rate := .1
	e.Sync([]Channel{{ID: 1, Status: 1, Models: []string{"m"}, Groups: []string{"default"}, Weight: 1, Rate: &rate, RateSource: "api", RateFreshUntil: now.Add(24 * time.Hour).Unix()}})
	_, err := e.SetConfig(Config{Mode: "auto", ProbeModels: []string{"m"}, ConsecutiveFailureThreshold: 100, ErrorRateWindow: 4, ErrorRateThresholdPercent: 50})
	require.NoError(t, err)
	for _, success := range []bool{true, false, false, true} {
		e.Observe(AttemptSample{ChannelID: 1, Model: "m", Group: "default", Success: success})
	}
	for _, wait := range []time.Duration{30 * time.Minute, time.Minute, 2 * time.Minute} {
		now = now.Add(wait)
		lease, reason := e.Acquire(1, "m", true, "default")
		require.NotNil(t, lease, "an already-running call can keep its original lease: %s", reason)
		assert.Equal(t, "affinity_retained_during_soft_exit", reason)
		lease.Release()
		lease, reason = e.Acquire(1, "m", false, "default")
		assert.Nil(t, lease)
		assert.Equal(t, "circuit_open", reason)
		task, reason := e.ClaimRecoveryProbe()
		require.NotNil(t, task, reason)
		require.True(t, e.CompleteRecoveryProbe(*task, RecoveryProbeResult{Success: true}))
	}
	view := e.Snapshot().Channels[0]
	assert.Equal(t, 5, view.SoftAdmissionPercent)
	assert.Empty(t, view.ModelStats[0].FailureWindow, "an opened circuit starts a fresh hard-failure window after recovery probes")
	assert.Empty(t, view.ModelStats[0].SoftFailureWindow, "real canary results get a fresh window")
	assert.Equal(t, "healthy", view.Health, "probe success only enters canary; it does not restore full traffic")
	assert.Equal(t, int64(4), view.ModelStats[0].Requests, "recovery retains actual request history")
	assert.Equal(t, int64(2), view.ModelStats[0].Failures)
	e.Observe(AttemptSample{ChannelID: 1, Model: "m", Group: "default", Success: true})
	view = e.Snapshot().Channels[0]
	assert.Equal(t, "healthy", view.Health, "the first real canary success must not reopen the old circuit")
	assert.Equal(t, 5, view.SoftAdmissionPercent)
	assert.Equal(t, int64(5), view.ModelStats[0].Requests)
	assert.Equal(t, int64(2), view.ModelStats[0].Failures)
	assert.Equal(t, int64(3), view.ModelStats[0].Successes)
}

func TestIdleProbeKeepsTopTwoWarmWithoutCustomerAccounting(t *testing.T) {
	now := time.Date(2026, 11, 3, 12, 0, 0, 0, recoveryLocation)
	e := New("")
	e.now = func() time.Time { return now }
	rates := []float64{.1, .12, .135}
	channels := []Channel{}
	for i := range rates {
		channels = append(channels, Channel{ID: i + 1, Status: 1, Name: "test", Models: []string{"m"}, Groups: []string{"default"}, Rate: &rates[i], RateSource: "api", RateFreshUntil: now.Add(24 * time.Hour).Unix(), Weight: 1})
	}
	e.Sync(channels)
	_, err := e.SetConfig(Config{ProbeModels: []string{"m"}, Mode: "auto", PeakRecoveryIntervalMinutes: 30})
	require.NoError(t, err)
	for _, id := range []int{1, 2} {
		task, reason := e.ClaimBackgroundProbe()
		require.NotNil(t, task, reason)
		assert.Equal(t, "idle", task.Kind)
		assert.Equal(t, id, task.ChannelID)
		require.True(t, e.ValidateRecoveryProbe(*task))
		require.True(t, e.CompleteRecoveryProbe(*task, RecoveryProbeResult{Success: true, InputTokens: 4, OutputTokens: 2}))
	}
	task, _ := e.ClaimBackgroundProbe()
	assert.Nil(t, task, "third-ranked channel must not be proactively charged")
	snapshot := e.Snapshot()
	assert.Zero(t, snapshot.Summary.Requests)
	assert.Zero(t, snapshot.Summary.InputTokens)
	assert.Equal(t, "ready", e.RoutePlan("m", "default", "m", false).Readiness)
	now = now.Add(29 * time.Minute)
	e.Observe(AttemptSample{ChannelID: 1, Model: "m", Group: "default", Success: true})
	now = now.Add(time.Minute)
	task, _ = e.ClaimBackgroundProbe()
	require.NotNil(t, task)
	assert.Equal(t, 2, task.ChannelID, "recent real traffic should suppress channel1 probe")
	require.True(t, e.CompleteRecoveryProbe(*task, RecoveryProbeResult{Success: true}))
	task, _ = e.ClaimBackgroundProbe()
	assert.Nil(t, task)
}

func TestIdleProbeThreeFailuresOpenOnlyAffectedGroup(t *testing.T) {
	now := time.Date(2026, 11, 3, 12, 0, 0, 0, recoveryLocation)
	e := New("")
	e.now = func() time.Time { return now }
	rate := .1
	e.Sync([]Channel{{ID: 1, Status: 1, Models: []string{"m"}, Groups: []string{"a", "b"}, Rate: &rate, RateSource: "api", RateFreshUntil: now.Add(24 * time.Hour).Unix(), Weight: 1}})
	_, err := e.SetConfig(Config{ProbeModels: []string{"m"}, Mode: "auto", PeakRecoveryIntervalMinutes: 30})
	require.NoError(t, err)
	for round := range 3 {
		if round > 0 {
			now = now.Add(30 * time.Minute)
		}
		for _, group := range []string{"a", "b"} {
			task, reason := e.ClaimBackgroundProbe()
			require.NotNil(t, task, reason)
			assert.Equal(t, group, task.Group)
			require.True(t, e.CompleteRecoveryProbe(*task, RecoveryProbeResult{Success: group == "b"}))
		}
	}
	lease, reason := e.Acquire(1, "m", false, "a")
	assert.Nil(t, lease)
	assert.Equal(t, "circuit_open", reason)
	lease, _ = e.Acquire(1, "m", false, "b")
	require.NotNil(t, lease, "one group's fault poisoned the other group")
	lease.Release()
	snapshot := e.Snapshot()
	assert.Zero(t, snapshot.Summary.Requests)
	assert.Equal(t, 3, snapshot.Channels[0].ModelStats[0].IdleProbeFailures)
	assert.Equal(t, "open", snapshot.Channels[0].ModelStats[0].Health)
	assert.Equal(t, "healthy", snapshot.Channels[0].ModelStats[1].Health)
}

func TestIdleProbeSuccessResetsFailuresAndLiveChangesCancelResults(t *testing.T) {
	now := time.Date(2026, 11, 3, 12, 0, 0, 0, recoveryLocation)
	e := New("")
	e.now = func() time.Time { return now }
	channel := Channel{ID: 1, Status: 1, Models: []string{"m"}, Groups: []string{"default"}, Weight: 1}
	e.Sync([]Channel{channel})
	_, err := e.SetConfig(Config{ProbeModels: []string{"m"}, Mode: "auto", PeakRecoveryIntervalMinutes: 30})
	require.NoError(t, err)
	for _, success := range []bool{false, false, true, false} {
		task, reason := e.ClaimBackgroundProbe()
		require.NotNil(t, task, reason)
		require.True(t, e.CompleteRecoveryProbe(*task, RecoveryProbeResult{Success: success}))
		now = now.Add(30 * time.Minute)
	}
	assert.Equal(t, 1, e.Snapshot().Channels[0].ModelStats[0].IdleProbeFailures)
	task, _ := e.ClaimBackgroundProbe()
	require.NotNil(t, task)
	channel.Status = 2
	e.Sync([]Channel{channel})
	channel.Status = 1
	e.Sync([]Channel{channel})
	assert.False(t, e.ValidateRecoveryProbe(*task))
	require.True(t, e.CompleteRecoveryProbe(*task, RecoveryProbeResult{Success: false}))
	assert.Equal(t, 1, e.Snapshot().Channels[0].ModelStats[0].IdleProbeFailures, "cancellation counted as upstream failure")
}

func TestIdleProbeRestartAndUnsupportedCapabilitiesDoNotDispatch(t *testing.T) {
	now := time.Date(2026, 11, 3, 12, 0, 0, 0, recoveryLocation)
	path := filepath.Join(t.TempDir(), "scheduler.json")
	e := New(path)
	e.now = func() time.Time { return now }
	channel := Channel{ID: 1, Status: 1, Models: []string{"m"}, Groups: []string{"default"}, Weight: 1}
	e.Sync([]Channel{channel})
	_, err := e.SetConfig(Config{ProbeModels: []string{"m"}, Mode: "auto", PeakRecoveryIntervalMinutes: 30})
	require.NoError(t, err)
	task, _ := e.ClaimBackgroundProbe()
	require.NotNil(t, task)
	reloaded := New(path)
	reloaded.now = func() time.Time { return now }
	require.NoError(t, reloaded.Load())
	reloaded.Sync([]Channel{channel})
	task, _ = reloaded.ClaimBackgroundProbe()
	assert.Nil(t, task, "restart duplicated a paid background probe")
	assert.Equal(t, "unknown", reloaded.Snapshot().Channels[0].ModelStats[0].Health, "abandoned idle probe must not open a circuit")
	now = now.Add(30 * time.Minute)
	channel.ProbePaths = map[string]string{}
	reloaded.Sync([]Channel{channel})
	task, _ = reloaded.ClaimBackgroundProbe()
	assert.Nil(t, task, "unsupported text protocol was probed")
	plan := reloaded.RoutePlan("m", "default", "m", false)
	assert.Equal(t, "idle_probe_unsupported", plan.Groups[0].Candidates[0].IdleProbeReason)
}

func TestManualReviewOnlyClearsReviewedModelAndPreservesHistory(t *testing.T) {
	e := New("")
	e.Sync([]Channel{{ID: 1, Status: 4, Models: []string{"gpt-6-astra", "other"}, Groups: []string{"default"}}})
	// Create historical circuits while both upstream models are selected.
	selected := []string{"gpt-6-astra", "other"}
	_, err := e.PatchConfig(nil, nil, &selected)
	require.NoError(t, err)
	for _, name := range []string{"gpt-6-astra", "other"} {
		for range 3 {
			e.Observe(AttemptSample{ChannelID: 1, Model: name, Group: "default"})
		}
	}
	require.NoError(t, e.ResetReviewedModel(1, "gpt-6-astra", []string{"default"}))
	view := e.Snapshot().Channels[0]
	assert.Equal(t, int64(6), view.Requests)
	assert.Equal(t, "unknown", view.ModelStats[0].Health)
	assert.Equal(t, "open", view.ModelStats[1].Health)
	assert.GreaterOrEqual(t, e.History(1, 200, 1, "health").Total, 3)
	aliased := New("")
	channel := Channel{ID: 2, Status: 4, Models: []string{"alias-a", "alias-b", "other"}, Groups: []string{"default", "premium"}, Weight: 1, ProbeUpstreamModels: map[string]string{"alias-a": "gpt-6-astra", "alias-b": "gpt-6-astra", "other": "other"}}
	aliased.Sync([]Channel{channel})
	_, err = aliased.PatchConfig(nil, nil, &selected)
	require.NoError(t, err)
	for _, name := range channel.Models {
		for _, group := range channel.Groups {
			for range 3 {
				aliased.Observe(AttemptSample{ChannelID: 2, Model: name, Group: group})
			}
		}
	}
	require.NoError(t, aliased.ResetReviewedModel(2, "gpt-6-astra", []string{"default", "default"}))
	for _, name := range []string{"alias-a", "alias-b"} {
		assert.Equal(t, "unknown", aliased.channels[2].metrics[metricKey(name, "default")].Health)
		assert.Equal(t, "open", aliased.channels[2].metrics[metricKey(name, "premium")].Health)
	}
	assert.Equal(t, "open", aliased.channels[2].metrics[metricKey("other", "default")].Health)
	assert.Nil(t, aliased.channels[2].metrics[metricKey("gpt-6-astra", "default")], "raw name must not create an unroutable phantom metric")
	channel.Status = 1
	aliased.Sync([]Channel{channel})
	_, err = aliased.SetConfig(Config{Mode: "auto", PeakRecoveryIntervalMinutes: 30})
	require.NoError(t, err)
	lease, reason := aliased.Acquire(2, "alias-a", false, "default")
	require.NotNil(t, lease, reason)
	lease.Release()
}

func TestUnselectedModelFailuresProtectCustomersWithoutPaidProbes(t *testing.T) {
	e := New("")
	rate := 0.1
	e.Sync([]Channel{{ID: 1, Status: 1, Models: []string{"selected", "unselected"}, Groups: []string{"default"}, Rate: &rate, RateSource: "api", RateFreshUntil: time.Now().Add(time.Hour).Unix()}})
	_, err := e.SetConfig(Config{ProbeModels: []string{"selected"}, Mode: "auto", PeakRecoveryIntervalMinutes: 30})
	require.NoError(t, err)
	for range 5 {
		e.Observe(AttemptSample{ChannelID: 1, Model: "unselected", Group: "default", Reason: "upstream_failure"})
	}
	view := e.Snapshot().Channels[0]
	require.Len(t, view.ModelStats, 1)
	assert.Equal(t, "unselected", view.ModelStats[0].Model)
	assert.Equal(t, "open", view.ModelStats[0].Health)
	assert.Equal(t, 5, view.ModelStats[0].ConsecutiveFailures)
	assert.Equal(t, int64(5), view.ModelStats[0].Failures)
	plan := e.RoutePlan("unselected", "default", "", false)
	require.Len(t, plan.Groups, 1)
	require.Len(t, plan.Groups[0].Candidates, 1)
	assert.Equal(t, "circuit_open", plan.Groups[0].Candidates[0].Reason)
	assert.False(t, plan.Groups[0].Candidates[0].AffinityOnly)
	lease, reason := e.Acquire(1, "unselected", true, "default")
	require.NotNil(t, lease, "bound sessions drain without enabling new requests")
	assert.Equal(t, "affinity_retained_during_soft_exit", reason)
	lease.Release()
	lease, reason = e.Acquire(1, "unselected", false, "default")
	assert.Nil(t, lease, "soft drain keeps new sessions out without hard circuit rejection")
	assert.Equal(t, "circuit_open", reason)
	_, lease, reason, _ = e.SelectWithDecision([]int{1}, "unselected", nil, 1, "default")
	require.NotNil(t, lease, "an old affinity can use the last-resort route")
	assert.Equal(t, "last_resort_unhealthy", reason)
	lease.Release()
	_, lease, reason, _ = e.SelectWithDecision([]int{1}, "unselected", nil, 0, "default")
	require.NotNil(t, lease, "an open unselected account can be used when there is no healthy route")
	assert.Equal(t, "last_resort_unhealthy", reason)
	lease.Release()
	assert.Equal(t, "probe_model_not_selected", view.ModelStats[0].RecoveryReason)
}

func TestOpenHealthStateBlocksNewSessionsButAllowsLastResortFallback(t *testing.T) {
	e := New("")
	e.Sync([]Channel{{ID: 1, Status: 1, Models: []string{"m"}, Groups: []string{"default"}}})
	_, err := e.SetConfig(Config{Mode: "auto", ConsecutiveFailureThreshold: 1, ProbeModels: []string{}})
	require.NoError(t, err)
	e.Observe(AttemptSample{ChannelID: 1, Model: "m", Group: "default", Reason: "upstream_failure"})

	e.mu.Lock()
	metric := e.channels[1].metrics[metricKey("m", "default")]
	require.Equal(t, "open", metric.Health)
	metric.SoftAdmissionPercent, metric.SoftState = 50, "reduced"
	e.mu.Unlock()

	lease, reason := e.AcquireNewSessionAffinity(1, "m", "default")
	assert.Nil(t, lease, "an old session cannot start on a circuit-open owner")
	assert.Equal(t, "circuit_open", reason)

	id, lease, reason, _ := e.SelectWithDecision([]int{1}, "m", nil, 1, "default")
	require.NotNil(t, lease, "a circuit-open account can serve as a bounded last resort without a healthy alternative")
	assert.Equal(t, 1, id)
	assert.Equal(t, "last_resort_unhealthy", reason)
	lease.Release()
}

func TestNormalChannelsUseCostUntilCircuitOpensAndCacheAffinityIsBounded(t *testing.T) {
	for _, tc := range []struct {
		name     string
		rate     float64
		failures int
		slow     bool
		warmup   int
		affinity int
		want     int
	}{
		{"normal channels use lower price", .1, 0, false, 0, 0, 1},
		{"one failure does not demote a normal channel", .1, 1, false, 0, 0, 1},
		{"two failures do not demote a normal channel", .1, 2, false, 0, 0, 1},
		{"recent failure does not reject affordable affinity", .1, 1, false, 0, 1, 1},
		{"third consecutive failure excludes cheap affinity", .1, 3, false, 0, 1, 2},
		{"high error EWMA below circuit threshold does not demote", .1, 2, false, 5, 0, 1},
		{"slow successful responses do not demote", .1, 0, true, 0, 0, 1},
		{"warm session within premium retained", .11, 0, false, 0, 1, 1},
		{"expensive session retains its cache owner", .14, 0, false, 0, 1, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			e := New("")
			e.Sync([]Channel{{ID: 1, Status: 1, Models: []string{"m"}, Groups: []string{"default"}}, {ID: 2, Status: 1, Models: []string{"m"}, Groups: []string{"default"}}})
			_, err := e.SetConfig(Config{Mode: "auto", FirstEventTimeoutSeconds: 20, ProbeModels: []string{}})
			require.NoError(t, err)
			other := .1
			if tc.rate == .1 {
				other = .135
			}
			for id, rate := range map[int]float64{1: tc.rate, 2: other} {
				_, err = e.SetPolicy(id, Policy{Mode: "auto", ManualRate: &rate}, "")
				require.NoError(t, err)
			}
			if tc.slow {
				for range 5 {
					e.Observe(AttemptSample{ChannelID: 1, Model: "m", Group: "default", Success: true, HasTTFT: true, TTFTMS: 30000})
				}
			}
			for range tc.warmup {
				e.Observe(AttemptSample{ChannelID: 1, Model: "m", Group: "default", Success: true})
			}
			for range tc.failures {
				e.Observe(AttemptSample{ChannelID: 1, Model: "m", Group: "default", Reason: "upstream_failure"})
			}
			plan := e.RoutePlan("m", "default", "m", false)
			require.NotEmpty(t, plan.Groups)
			if tc.failures < 3 {
				wantFirst := 2
				if tc.rate == .1 {
					wantFirst = 1
				}
				assert.Equal(t, wantFirst, plan.Groups[0].Candidates[0].ChannelID)
			} else {
				assert.Equal(t, 2, plan.Groups[0].Candidates[0].ChannelID)
				assert.Equal(t, "circuit_open", plan.Groups[len(plan.Groups)-1].Candidates[0].Reason)
			}
			id, lease, _ := e.Select([]int{1, 2}, "m", nil, tc.affinity, "default")
			require.NotNil(t, lease)
			defer lease.Release()
			want := tc.want
			if tc.failures >= 3 {
				want = 2
			}
			assert.Equal(t, want, id)
			for _, candidate := range lease.Decision().Candidates {
				assert.Zero(t, candidate.FluencyTier)
				assert.NotEqual(t, "lower_fluency_tier", candidate.Reason)
			}
		})
	}
}

func TestNormalChannelsShareWeightedRankDespiteLatencyAndRecentErrors(t *testing.T) {
	now := time.Date(2026, 11, 4, 12, 0, 0, 0, recoveryLocation)
	e := New("")
	e.now = func() time.Time { return now }
	rate := .1
	e.Sync([]Channel{
		{ID: 1, Status: 1, Models: []string{"m"}, Groups: []string{"default"}, Weight: 3, Rate: &rate, RateSource: "api", RateFreshUntil: now.Add(time.Hour).Unix()},
		{ID: 2, Status: 1, Models: []string{"m"}, Groups: []string{"default"}, Weight: 1, Rate: &rate, RateSource: "api", RateFreshUntil: now.Add(time.Hour).Unix()},
	})
	_, err := e.SetConfig(Config{Mode: "auto", FirstEventTimeoutSeconds: 20, ProbeModels: []string{}})
	require.NoError(t, err)
	for range 5 {
		e.Observe(AttemptSample{ChannelID: 1, Model: "m", Group: "default", Success: true, HasTTFT: true, TTFTMS: 30000})
	}
	for range 2 {
		e.Observe(AttemptSample{ChannelID: 1, Model: "m", Group: "default", Reason: "upstream_failure"})
	}
	for _, elapsed := range []time.Duration{0, 16 * time.Minute} {
		now = now.Add(elapsed)
		plan := e.RoutePlan("m", "default", "m", false)
		require.Len(t, plan.Groups, 1)
		require.Len(t, plan.Groups[0].Candidates, 2)
		assert.Equal(t, "preferred", plan.Groups[0].Kind)
		assert.Equal(t, 3, plan.Groups[0].Candidates[0].EffectiveWeight)
		assert.Equal(t, 1, plan.Groups[0].Candidates[1].EffectiveWeight)
		id, lease, _ := e.Select([]int{1, 2}, "m", nil, 0, "default")
		require.NotNil(t, lease)
		assert.Contains(t, []int{1, 2}, id)
		for _, candidate := range lease.Decision().Candidates {
			assert.True(t, candidate.Eligible)
			if !candidate.Selected {
				assert.Equal(t, "same_rank_weighted_choice", candidate.Reason)
			}
		}
		lease.Release()
	}
}

func TestRoutePreviewMatchesActiveAndNativeSelectionLayers(t *testing.T) {
	now := time.Date(2026, 11, 2, 12, 0, 0, 0, recoveryLocation)
	e := New("")
	e.now = func() time.Time { return now }
	low, high := .1, .2
	e.Sync([]Channel{
		{ID: 1, Name: "native-primary", Status: 1, Models: []string{"m"}, Groups: []string{"default"}, Priority: 98, Weight: 2, Rate: &high, RateSource: "api", RateFreshUntil: now.Add(24 * time.Hour).Unix()},
		{ID: 2, Name: "cheap-a", Status: 1, Models: []string{"m"}, Groups: []string{"default"}, Priority: 1, Weight: 3, Rate: &low, RateSource: "api", RateFreshUntil: now.Add(24 * time.Hour).Unix()},
		{ID: 3, Name: "cheap-b", Status: 1, Models: []string{"m"}, Groups: []string{"default"}, Priority: 1, Weight: 1, Rate: &low, RateSource: "api", RateFreshUntil: now.Add(24 * time.Hour).Unix()},
		{ID: 4, Name: "disabled", Status: 2, Models: []string{"m"}, Groups: []string{"default"}, Priority: 500, Weight: 1},
	})
	_, err := e.SetConfig(Config{ProbeModels: []string{"m"}, Mode: "auto", PeakRecoveryIntervalMinutes: 30})
	require.NoError(t, err)
	plan := e.RoutePlan("m", "default", "m", true)
	require.Len(t, plan.Groups, 3)
	assert.Equal(t, "preferred", plan.Groups[0].Kind)
	require.Len(t, plan.Groups[0].Candidates, 2)
	assert.Equal(t, []int{2, 3}, []int{plan.Groups[0].Candidates[0].ChannelID, plan.Groups[0].Candidates[1].ChannelID})
	assert.Equal(t, int64(0), plan.Groups[0].Candidates[0].EffectivePriority)
	assert.Equal(t, 1, plan.Groups[1].Candidates[0].ChannelID)
	assert.Equal(t, "disabled", plan.Groups[2].Candidates[0].Reason)
	assert.Empty(t, e.channels[1].metrics, "preview must not invent request metrics")
	id, lease, _ := e.Select([]int{1, 2, 3}, "m", nil, 0)
	require.NotNil(t, lease)
	assert.Contains(t, []int{2, 3}, id)
	lease.Release()
	decision := lease.Decision()
	require.NotNil(t, decision)
	decision.RequestID = "test-request"
	decision.ReplayReason = "hosted_tools_no_retry"
	e.RecordDecision(id, "m", "default", "lowest_rate", decision)
	selection := e.History(1, 1, 0, "selection").Items[0]
	require.NotNil(t, selection.Decision)
	assert.Equal(t, "test-request", selection.Decision.RequestID)
	assert.Equal(t, "lowest_rate", selection.Reason)
	assert.True(t, selection.Decision.Candidates[0].Selected)
	assert.Equal(t, "higher_rate", selection.Decision.Candidates[1].Reason)
	selection.Decision.Candidates[0].Name = "mutated"
	assert.NotEqual(t, "mutated", e.History(1, 1, 0, "selection").Items[0].Decision.Candidates[0].Name)
	for range 3 {
		e.Observe(AttemptSample{ChannelID: 2, Model: "m", Group: "default", RequestPath: "/v1/responses"})
	}
	now = now.Add(2 * time.Hour)
	plan = e.RoutePlan("m", "default", "m", true)
	assert.Equal(t, 3, plan.Groups[0].Candidates[0].ChannelID)
	blocked := plan.Groups[len(plan.Groups)-1].Candidates
	require.Len(t, blocked, 2)
	assert.Equal(t, "circuit_open", blocked[0].Reason, "an open circuit excludes new sessions even if recovery is due")
	_, err = e.SetConfig(Config{ProbeModels: []string{"m"}, Mode: "manual", PeakRecoveryIntervalMinutes: 30})
	require.NoError(t, err)
	plan = e.RoutePlan("m", "default", "m", true)
	assert.Equal(t, 1, plan.Groups[0].Candidates[0].ChannelID)
	assert.Equal(t, int64(98), plan.Groups[0].Candidates[0].EffectivePriority)
	_, err = e.SetConfig(Config{ProbeModels: []string{"m"}, Mode: "observe", PeakRecoveryIntervalMinutes: 30})
	require.NoError(t, err)
	plan = e.RoutePlan("m", "default", "m", true)
	assert.Equal(t, 12, plan.Groups[0].Candidates[0].EffectiveWeight)
	assert.Len(t, plan.Groups[1].Candidates, 2, "native observation does not enforce scheduler circuits")
	assert.Empty(t, e.RoutePlan("m", "another-group", "m", true).Groups)
}

func TestSchedulerRoutingAndRecovery(t *testing.T) {
	now := time.Unix(100000, 0)
	e := New("")
	e.now = func() time.Time { return now }
	cheap, expensive := 0.1, 0.2
	e.Sync([]Channel{{ID: 1, Name: "cheap", Status: 1, Models: []string{"m"}, Groups: []string{"default"}, Priority: 1, Weight: 1, Rate: &cheap, RateSource: "api", RateFreshUntil: now.Unix() + 3600}, {ID: 2, Name: "backup", Status: 1, Models: []string{"m"}, Groups: []string{"default"}, Priority: 100, Weight: 1, Rate: &expensive, RateSource: "api", RateFreshUntil: now.Unix() + 3600}, {ID: 3, Name: "unknown", Status: 1, Priority: 999, Weight: 1, RateSource: "unknown"}})
	_, err := e.SetConfig(Config{ProbeModels: []string{"m"}, Mode: "auto"})
	require.NoError(t, err)
	id, lease, reason := e.Select([]int{1, 2, 3}, "m", nil, 0)
	require.Equal(t, 1, id, "auto used old priorities")
	lease.Release()
	lease.Release()
	id, lease, _ = e.Select([]int{1, 2, 3}, "m", nil, 2)
	require.Equal(t, 2, id, "a healthy continuation retains its owner regardless of the procurement premium")
	lease.Release()
	for range 3 {
		e.Observe(AttemptSample{ChannelID: 1, Model: "m", Reason: "upstream_failure"})
	}
	id, lease, reason = e.Select([]int{1, 2, 3}, "m", nil, 1)
	require.Equal(t, 2, id, "a new turn on an open affinity should transfer to the healthy channel")
	require.Equal(t, "lowest_rate", reason)
	lease.Release()
	id, lease, _ = e.Select([]int{1, 2, 3}, "different-model", nil, 0)
	require.Equal(t, 1, id, "model fault disabled other models")
	lease.Release()
	now = now.Add(30*time.Minute + time.Second)
	for attempt := range 3 {
		id, lease, _ = e.Select([]int{1, 2, 3}, "m", nil, 0)
		require.Equal(t, 2, id, "customer traffic reached an unrecovered channel at stage %d", attempt)
		lease.Release()
		task, reason := e.ClaimRecoveryProbe()
		require.NotNil(t, task, "background probe missing: %s", reason)
		require.Equal(t, 1, task.ChannelID, "background probe missing: %s", reason)
		duplicate, _ := e.ClaimRecoveryProbe()
		require.Nil(t, duplicate, "concurrent recovery probes were admitted")
		if attempt == 0 {
			for range 3 {
				e.Observe(AttemptSample{ChannelID: 1, Model: "m", Success: true, Reason: "old_request_completed"})
			}
			require.Zero(t, e.Snapshot().Channels[0].ModelStats[1].RecoverySuccesses, "old ordinary successes impersonated recovery probes")
		}
		require.True(t, e.CompleteRecoveryProbe(*task, RecoveryProbeResult{Success: true}), "recovery completion rejected")
		require.False(t, e.CompleteRecoveryProbe(*task, RecoveryProbeResult{Success: true}), "duplicate completion counted")
		if attempt < 2 {
			premature, _ := e.ClaimRecoveryProbe()
			require.Nil(t, premature, "confirmation probe ran before its due time")
			now = now.Add(time.Duration(attempt+1) * time.Minute)
		}
	}
	require.Equal(t, "healthy", e.Snapshot().Channels[0].ModelStats[1].Health, "recovery did not close circuit")
	_, err = e.SetConfig(Config{ProbeModels: []string{"m"}, Mode: "manual"})
	require.NoError(t, err)
	id, lease, _ = e.Select([]int{1, 2}, "m", nil, 0)
	require.Equal(t, 2, id, "manual mode did not honor native priority")
	lease.Release()
}

func TestManualRecoveryProbeOverridesEconomicWaitWithoutCustomerAccounting(t *testing.T) {
	now := time.Date(2026, 11, 3, 15, 0, 0, 0, recoveryLocation)
	e := New("")
	e.now = func() time.Time { return now }
	cheap, expensive := .1, .2
	e.Sync([]Channel{
		{ID: 1, Status: 1, Models: []string{"m"}, Groups: []string{"default"}, Weight: 1, Rate: &cheap, RateSource: "api", RateFreshUntil: now.Add(time.Hour).Unix()},
		{ID: 2, Status: 1, Models: []string{"m"}, Groups: []string{"default"}, Weight: 1, Rate: &expensive, RateSource: "api", RateFreshUntil: now.Add(time.Hour).Unix()},
	})
	_, err := e.SetConfig(Config{ProbeModels: []string{"m"}, Mode: "auto", PeakRecoveryIntervalMinutes: 30})
	require.NoError(t, err)
	for range 3 {
		e.Observe(AttemptSample{ChannelID: 2, Model: "m", Group: "default", RequestPath: "/v1/responses"})
	}
	task, _ := e.ClaimRecoveryProbe()
	require.Nil(t, task)
	before := e.Snapshot().Summary
	require.NoError(t, e.RequestManualRecoveryProbe(2, "m", "default"))
	task, reason := e.ClaimRecoveryProbe()
	require.NotNil(t, task, reason)
	require.Equal(t, 2, task.ChannelID)
	require.True(t, e.ValidateRecoveryProbe(*task), "manual request was rejected by automatic price ranking after being claimed")
	require.Error(t, e.RequestManualRecoveryProbe(2, "m", "default"), "duplicate manual requests must not queue while a probe runs")
	require.True(t, e.CompleteRecoveryProbe(*task, RecoveryProbeResult{Success: true}))
	after := e.Snapshot()
	require.Equal(t, before.Requests, after.Summary.Requests)
	require.Equal(t, before.InputTokens, after.Summary.InputTokens)
	for _, channel := range after.Channels {
		if channel.ID == 2 {
			require.Equal(t, "half_open", channel.ModelStats[0].Health)
			require.Equal(t, 1, channel.ModelStats[0].RecoveryStage)
		}
	}
}

func TestManualRecoveryProbeRetainsSafetyChecks(t *testing.T) {
	for _, scenario := range []string{"paused", "unselected", "disabled", "unsupported"} {
		t.Run(scenario, func(t *testing.T) {
			now := time.Date(2026, 11, 3, 15, 0, 0, 0, recoveryLocation)
			e := New("")
			e.now = func() time.Time { return now }
			rate := .1
			channel := Channel{ID: 1, Status: 1, Models: []string{"m"}, Groups: []string{"default"}, Weight: 1, Rate: &rate, RateSource: "api", RateFreshUntil: now.Add(time.Hour).Unix()}
			e.Sync([]Channel{channel})
			_, err := e.SetConfig(Config{ProbeModels: []string{"m"}, Mode: "auto", PeakRecoveryIntervalMinutes: 30})
			require.NoError(t, err)
			for range 3 {
				e.Observe(AttemptSample{ChannelID: 1, Model: "m", Group: "default", RequestPath: "/v1/responses"})
			}
			switch scenario {
			case "paused":
				_, err = e.SetPolicy(1, Policy{Mode: "paused"}, "")
			case "unselected":
				_, err = e.SetConfig(Config{ProbeModels: []string{}, Mode: "auto", PeakRecoveryIntervalMinutes: 30})
			case "disabled":
				channel.Status = 2
				e.Sync([]Channel{channel})
			case "unsupported":
				channel.ProbePaths = map[string]string{"m": ""}
				e.Sync([]Channel{channel})
			}
			require.NoError(t, err)
			require.Error(t, e.RequestManualRecoveryProbe(1, "m", "default"))
			task, _ := e.ClaimRecoveryProbe()
			require.Nil(t, task)
		})
	}
}

func TestRecoveryFailureAdvancesToNextCheapestDueChannel(t *testing.T) {
	now := time.Date(2026, 11, 2, 10, 0, 0, 0, recoveryLocation)
	e := New("")
	e.now = func() time.Time { return now }
	rates := []float64{0.10, 0.12, 0.15, 0.20}
	channels := []Channel{}
	for i := range rates {
		channels = append(channels, Channel{ID: i + 1, Name: "channel", Status: 1, Identity: string(rune('a' + i)), Models: []string{"m"}, Groups: []string{"default"}, Weight: 1, Rate: &rates[i], RateSource: "api", RateFreshUntil: now.Unix() + 86400})
	}
	e.Sync(channels)
	_, err := e.SetConfig(Config{ProbeModels: []string{"m"}, Mode: "auto", PeakRecoveryIntervalMinutes: 30})
	require.NoError(t, err)
	for _, id := range []int{1, 2, 4} {
		for range 3 {
			e.Observe(AttemptSample{ChannelID: id, Model: "m", Group: "default", RequestPath: "/v1/responses"})
		}
	}
	now = now.Add(30 * time.Minute)
	first, _ := e.ClaimRecoveryProbe()
	require.NotNil(t, first, "did not probe 0.10 first")
	require.Equal(t, 1, first.ChannelID, "did not probe 0.10 first")
	require.True(t, e.ValidateRecoveryProbe(*first), "valid first probe rejected")
	require.True(t, e.CompleteRecoveryProbe(*first, RecoveryProbeResult{Success: false}), "first failure not accepted")
	second, _ := e.ClaimRecoveryProbe()
	require.NotNil(t, second, "failed 0.10 permanently blocked due 0.12")
	require.Equal(t, 2, second.ChannelID, "failed 0.10 permanently blocked due 0.12")
	require.True(t, e.CompleteRecoveryProbe(*second, RecoveryProbeResult{Success: false}), "second failure not accepted")
	costly, _ := e.ClaimRecoveryProbe()
	require.Nil(t, costly, "0.20 was probed while 0.15 could serve")
	for _, view := range e.Snapshot().Channels {
		if view.ID == 4 {
			require.Equal(t, "recovery_blocked_cheaper", view.ModelStats[0].RecoveryReason, "missing cheaper-channel explanation")
		}
	}
	_, err = e.SetPolicy(3, Policy{Mode: "paused"}, "")
	require.NoError(t, err)
	next, _ := e.ClaimRecoveryProbe()
	require.NotNil(t, next, "pausing cheaper healthy channel did not release due backup probe")
	require.Equal(t, 4, next.ChannelID, "pausing cheaper healthy channel did not release due backup probe")
	_, err = e.SetPolicy(4, Policy{Mode: "paused"}, "")
	require.NoError(t, err)
	require.False(t, e.ValidateRecoveryProbe(*next), "manual pause did not cancel active probe")
	e.CompleteRecoveryProbe(*next, RecoveryProbeResult{Canceled: true})
}

func TestRecoveryBeijingPeriodsAndFailureReset(t *testing.T) {
	now := time.Date(2026, 11, 2, 8, 50, 0, 0, recoveryLocation)
	e := New("")
	e.now = func() time.Time { return now }
	rate := 0.1
	e.Sync([]Channel{{ID: 1, Name: "one", Status: 1, Models: []string{"m"}, Groups: []string{"default"}, Rate: &rate, RateSource: "api", RateFreshUntil: now.Unix() + 86400}})
	_, err := e.SetConfig(Config{ProbeModels: []string{"m"}, Mode: "auto", PeakRecoveryIntervalMinutes: 30})
	require.NoError(t, err)
	for range 3 {
		e.Observe(AttemptSample{ChannelID: 1, Model: "m"})
	}
	require.Equal(t, time.Date(2026, 11, 2, 9, 20, 0, 0, recoveryLocation).Unix(), e.Snapshot().Channels[0].NextProbeAt, "08:50 failure should be due at 09:20")
	now = time.Date(2026, 11, 2, 9, 19, 59, 0, recoveryLocation)
	early, _ := e.ClaimRecoveryProbe()
	require.Nil(t, early, "probe ran before peak-adjusted due")
	now = now.Add(time.Second)
	task, _ := e.ClaimRecoveryProbe()
	require.NotNil(t, task, "09:20 probe missing")
	e.CompleteRecoveryProbe(*task, RecoveryProbeResult{Success: true})
	firstSuccess := now.Unix()
	now = now.Add(time.Minute)
	task, _ = e.ClaimRecoveryProbe()
	require.NotNil(t, task, "+1m confirmation missing")
	e.CompleteRecoveryProbe(*task, RecoveryProbeResult{Success: false})
	m := e.Snapshot().Channels[0].ModelStats[0]
	require.Zero(t, m.RecoveryStage, "failed confirmation did not reset the base interval")
	require.Zero(t, m.FirstProbeSuccessAt, "failed confirmation did not reset the base interval")
	require.Equal(t, now.Add(30*time.Minute).Unix(), m.NextProbeAt, "failed confirmation did not reset the base interval")
	require.NotEqual(t, firstSuccess+180, m.NextProbeAt, "third confirmation survived a failed second probe")
	now = time.Date(2026, 11, 2, 0, 10, 0, 0, recoveryLocation)
	e.mu.Lock()
	due := e.baseRecoveryDueLocked(now.Unix())
	e.mu.Unlock()
	require.Equal(t, now.Add(time.Hour).Unix(), due, "off-peak interval was not fixed at 60m")
}

func TestRecoveryRestartAndIdentityChangesAreConservative(t *testing.T) {
	now := time.Date(2026, 11, 2, 10, 0, 0, 0, recoveryLocation)
	path := filepath.Join(t.TempDir(), "state.json")
	e := New(path)
	e.now = func() time.Time { return now }
	rate := 0.1
	channel := Channel{ID: 1, Name: "one", Identity: "old", Status: 1, Models: []string{"m"}, Groups: []string{"default"}, Rate: &rate, RateSource: "api", RateFreshUntil: now.Unix() + 86400}
	e.Sync([]Channel{channel})
	_, err := e.SetConfig(Config{ProbeModels: []string{"m"}, Mode: "auto", PeakRecoveryIntervalMinutes: 30})
	require.NoError(t, err)
	for range 3 {
		e.Observe(AttemptSample{ChannelID: 1, Model: "m"})
	}
	now = now.Add(30 * time.Minute)
	task, _ := e.ClaimRecoveryProbe()
	require.NotNil(t, task, "initial probe missing")
	now = now.Add(time.Minute)
	restored := New(path)
	restored.now = func() time.Time { return now }
	require.NoError(t, restored.Load())
	duplicate, _ := restored.ClaimRecoveryProbe()
	require.Nil(t, duplicate, "restart repeated a possibly charged probe immediately")
	view := restored.Snapshot().Channels[0]
	require.Equal(t, now.Add(30*time.Minute).Unix(), view.NextProbeAt, "restart did not restart a conservative recovery sequence")
	require.Zero(t, view.RecoveryStage, "restart did not restart a conservative recovery sequence")
	channel.Identity = "new"
	e.Sync([]Channel{channel})
	require.False(t, e.ValidateRecoveryProbe(*task), "old identity probe restored a new account")
	require.False(t, e.CompleteRecoveryProbe(*task, RecoveryProbeResult{Success: true}), "old identity probe restored a new account")
}

func TestRecoveryLegacyStateAndPendingConfirmationMigration(t *testing.T) {
	path := filepath.Join(t.TempDir(), "state.json")
	legacy := `{"schema":1,"config":{"mode":"auto"},"channels":[{"identity":"old","channel":{"id":1,"name":"legacy","status":1,"models":["m"],"groups":["default"]},"policy":{"mode":"auto"},"metrics":{"m":{"model":"m","health":"half_open","requests":2,"successes":2,"last_seen":1,"recovery_successes":2}}}]}`
	require.NoError(t, os.WriteFile(path, []byte(legacy), 0600))
	legacyEngine := New(path)
	require.NoError(t, legacyEngine.Load())
	m := legacyEngine.Snapshot().Channels[0].ModelStats[0]
	require.Equal(t, 30, legacyEngine.Config().PeakRecoveryIntervalMinutes)
	require.Zero(t, m.RecoveryStage, "legacy customer half-open successes were treated as background confirmations")
	require.Zero(t, m.RecoverySuccesses, "legacy customer half-open successes were treated as background confirmations")
	require.Zero(t, m.FirstProbeSuccessAt, "legacy customer half-open successes were treated as background confirmations")
	require.NotEqual(t, "healthy", m.Health, "legacy customer half-open successes were treated as background confirmations")
	lease, _ := legacyEngine.Acquire(1, "m", true)
	require.NotNil(t, lease, "legacy half-open state must drain an established owner")
	lease.Release()
	now := time.Date(2026, 11, 2, 10, 0, 0, 0, recoveryLocation)
	path = filepath.Join(t.TempDir(), "confirmation.json")
	e := New(path)
	e.now = func() time.Time { return now }
	rate := 0.1
	e.Sync([]Channel{{ID: 1, Name: "one", Identity: "one", Status: 1, Models: []string{"m"}, Groups: []string{"default"}, Rate: &rate, RateSource: "api", RateFreshUntil: now.Unix() + 86400}})
	_, err := e.SetConfig(Config{ProbeModels: []string{"m"}, Mode: "auto", PeakRecoveryIntervalMinutes: 30})
	require.NoError(t, err)
	for range 3 {
		e.Observe(AttemptSample{ChannelID: 1, Model: "m"})
	}
	now = now.Add(30 * time.Minute)
	task, _ := e.ClaimRecoveryProbe()
	require.NotNil(t, task, "initial probe missing")
	require.True(t, e.CompleteRecoveryProbe(*task, RecoveryProbeResult{Success: true}), "first confirmation not saved")
	due := now.Add(time.Minute).Unix()
	now = now.Add(30 * time.Second)
	restored := New(path)
	restored.now = func() time.Time { return now }
	require.NoError(t, restored.Load())
	m = restored.Snapshot().Channels[0].ModelStats[0]
	require.Equal(t, 1, m.RecoveryStage, "restart lost a completed first confirmation or changed its deadline")
	require.Equal(t, due, m.NextProbeAt, "restart lost a completed first confirmation or changed its deadline")
	early, _ := restored.ClaimRecoveryProbe()
	require.Nil(t, early, "confirmation was repeated early after restart")
	now = now.Add(30 * time.Second)
	next, _ := restored.ClaimRecoveryProbe()
	require.NotNil(t, next, "persisted +1m confirmation not due")
}

func TestSchedulerConfigPatchPreservesUnspecifiedFields(t *testing.T) {
	e := New(filepath.Join(t.TempDir(), "config.json"))
	_, err := e.SetConfig(Config{ProbeModels: []string{"m"}, Mode: "auto", PeakRecoveryIntervalMinutes: 45})
	require.NoError(t, err)
	mode := "manual"
	_, err = e.PatchConfig(&mode, nil)
	require.NoError(t, err)
	require.Equal(t, "manual", e.Config().Mode, "mode patch lost mode")
	require.Equal(t, 45, e.Config().PeakRecoveryIntervalMinutes, "mode patch lost interval")
	interval := 90
	_, err = e.PatchConfig(nil, &interval)
	require.NoError(t, err)
	require.Equal(t, "manual", e.Config().Mode, "interval patch lost mode")
	require.Equal(t, 90, e.Config().PeakRecoveryIntervalMinutes, "interval patch lost interval")
	zero := 0
	_, err = e.PatchConfig(nil, &zero)
	require.Error(t, err, "explicit zero interval was accepted")
	require.Equal(t, 90, e.Config().PeakRecoveryIntervalMinutes, "invalid patch changed live configuration")
}

func TestRecoveryFastManualTransitionsInvalidateOldProbe(t *testing.T) {
	for _, transition := range []string{"policy", "mode"} {
		t.Run(transition, func(t *testing.T) {
			now := time.Date(2026, 11, 2, 10, 0, 0, 0, recoveryLocation)
			e := New("")
			e.now = func() time.Time { return now }
			rate := 0.1
			e.Sync([]Channel{{ID: 1, Name: "one", Identity: "one", Status: 1, Models: []string{"m"}, Groups: []string{"default"}, Rate: &rate, RateSource: "api", RateFreshUntil: now.Unix() + 86400}})
			_, err := e.SetConfig(Config{ProbeModels: []string{"m"}, Mode: "auto", PeakRecoveryIntervalMinutes: 30})
			require.NoError(t, err)
			for range 3 {
				e.Observe(AttemptSample{ChannelID: 1, Model: "m"})
			}
			now = now.Add(30 * time.Minute)
			task, _ := e.ClaimRecoveryProbe()
			require.NotNil(t, task, "probe missing")
			if transition == "policy" {
				_, err = e.SetPolicy(1, Policy{Mode: "paused"}, "")
				require.NoError(t, err)
				_, err = e.SetPolicy(1, Policy{Mode: "auto"}, "")
				require.NoError(t, err)
			} else {
				mode := "observe"
				_, err = e.PatchConfig(&mode, nil)
				require.NoError(t, err)
				mode = "auto"
				_, err = e.PatchConfig(&mode, nil)
				require.NoError(t, err)
			}
			require.False(t, e.ValidateRecoveryProbe(*task), "fast manual transition revalidated an obsolete probe")
			second, _ := e.ClaimRecoveryProbe()
			require.Nil(t, second, "manual cancellation prematurely released the paid-probe slot")
			e.CompleteRecoveryProbe(*task, RecoveryProbeResult{Success: true})
			m := e.Snapshot().Channels[0].ModelStats[0]
			require.Equal(t, "open", m.Health, "obsolete successful probe advanced recovery")
			require.Zero(t, m.RecoveryStage, "obsolete successful probe advanced recovery")
		})
	}
}

func TestRecoveryTopThreeProgressIndependentlyDuringCheaperConfirmation(t *testing.T) {
	now := time.Date(2026, 11, 2, 10, 0, 0, 0, recoveryLocation)
	e := New("")
	e.now = func() time.Time { return now }
	cheap, backup := 0.10, 0.12
	e.Sync([]Channel{
		{ID: 1, Name: "cheap", Status: 1, Models: []string{"m"}, Groups: []string{"default"}, Rate: &cheap, RateSource: "api", RateFreshUntil: now.Unix() + 86400},
		{ID: 2, Name: "backup", Status: 1, Models: []string{"m"}, Groups: []string{"default"}, Rate: &backup, RateSource: "api", RateFreshUntil: now.Unix() + 86400},
	})
	_, err := e.SetConfig(Config{ProbeModels: []string{"m"}, Mode: "auto", PeakRecoveryIntervalMinutes: 30})
	require.NoError(t, err)
	for _, id := range []int{1, 2} {
		for range 3 {
			e.Observe(AttemptSample{ChannelID: id, Model: "m", Group: "default"})
		}
	}
	now = now.Add(30 * time.Minute)
	first, _ := e.ClaimRecoveryProbe()
	require.NotNil(t, first, "cheapest initial probe missing")
	require.Equal(t, 1, first.ChannelID, "cheapest initial probe missing")
	require.True(t, e.CompleteRecoveryProbe(*first, RecoveryProbeResult{Success: true}), "initial success rejected")
	backupTask, reason := e.ClaimRecoveryProbe()
	require.NotNil(t, backupTask, reason)
	require.Equal(t, 2, backupTask.ChannelID)
	require.True(t, e.CompleteRecoveryProbe(*backupTask, RecoveryProbeResult{Success: true}))
	now = now.Add(time.Minute)
	confirmation, _ := e.ClaimRecoveryProbe()
	require.NotNil(t, confirmation, "cheaper +1m confirmation missing")
	require.Equal(t, 1, confirmation.ChannelID, "cheaper +1m confirmation missing")
	require.True(t, e.CompleteRecoveryProbe(*confirmation, RecoveryProbeResult{Success: false}), "confirmation failure rejected")
	next, _ := e.ClaimRecoveryProbe()
	require.NotNil(t, next, "failed cheaper confirmation did not release the due backup")
	require.Equal(t, 2, next.ChannelID, "failed cheaper confirmation did not release the due backup")
	require.True(t, e.CompleteRecoveryProbe(*next, RecoveryProbeResult{Success: true}))
}

func TestSchedulerCapacityPauseDrainAndRemoval(t *testing.T) {
	e := New("")
	rate := 0.1
	e.Sync([]Channel{{ID: 1, Name: "one", Status: 1, Weight: 1, Rate: &rate, RateSource: "api", RateFreshUntil: time.Now().Unix() + 3600}})
	if _, err := e.SetPolicy(1, Policy{Mode: "auto", MaxConcurrency: 2}, ""); err != nil {
		t.Fatal(err)
	}
	var wg sync.WaitGroup
	var leasesMu sync.Mutex
	var leases []*Lease
	for range 30 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			_, l, _ := e.Select([]int{1}, "m", nil, 0)
			if l != nil {
				leasesMu.Lock()
				leases = append(leases, l)
				leasesMu.Unlock()
			}
		}()
	}
	wg.Wait()
	if len(leases) != 2 {
		t.Fatalf("capacity race: admitted %d", len(leases))
	}
	for _, l := range leases {
		l.Release()
	}
	if _, err := e.SetPolicy(1, Policy{Mode: "drain"}, ""); err != nil {
		t.Fatal(err)
	}
	if id, l, _ := e.Select([]int{1}, "m", nil, 0); id != 0 || l != nil {
		t.Fatal("draining accepted a new session")
	}
	id, l, reason := e.Select([]int{1}, "m", nil, 1)
	if id != 1 || l == nil || reason != "last_resort_unhealthy" {
		t.Fatalf("draining did not use the explicit existing-session last resort: id=%d lease=%t reason=%s", id, l != nil, reason)
	}
	l.Release()
	if _, err := e.SetPolicy(1, Policy{Mode: "paused"}, ""); err != nil {
		t.Fatal(err)
	}
	if id, l, _ := e.Select([]int{1}, "m", nil, 1); id != 0 || l != nil {
		t.Fatal("manual pause was bypassed by affinity")
	}
	e.Sync(nil)
	if id, l, _ := e.Select([]int{1}, "m", nil, 1); id != 0 || l != nil {
		t.Fatal("deleted channel was selected")
	}
	e.Sync([]Channel{{ID: 1, Name: "replacement", Status: 1, Weight: 1}})
	if e.Snapshot().Channels[0].Policy.Mode != "auto" {
		t.Fatal("replacement inherited deleted channel policy")
	}
}

func TestLastResortPreservesManualSelectionRestrictions(t *testing.T) {
	for _, tc := range []struct {
		name       string
		mode       string
		affinityID int
		weight     int
		occupied   bool
		wantID     int
	}{
		{name: "another owner cannot enter a draining account", mode: "auto", affinityID: 1, weight: 1},
		{name: "another owner cannot bypass draining account capacity", mode: "auto", affinityID: 1, weight: 1, occupied: true},
		{name: "original owner may use draining account last resort", mode: "auto", affinityID: 2, weight: 1, wantID: 2},
		{name: "original owner still respects account capacity", mode: "auto", affinityID: 2, weight: 1, occupied: true},
		{name: "original owner cannot bypass manual zero weight through drain", mode: "manual", affinityID: 2, weight: 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			e := New("")
			e.Sync([]Channel{
				{ID: 1, Status: 1, Models: []string{"m"}, Groups: []string{"g"}, Weight: 1},
				{ID: 2, Status: 1, Models: []string{"m"}, Groups: []string{"g"}, Weight: 1},
			})
			_, err := e.SetConfig(Config{Mode: tc.mode})
			require.NoError(t, err)
			_, err = e.SetPolicy(2, Policy{Mode: "drain", Weight: &tc.weight, MaxConcurrency: 1}, "")
			require.NoError(t, err)
			var held *Lease
			if tc.occupied {
				held, _ = e.Acquire(2, "m", true, "g")
				require.NotNil(t, held)
				defer held.Release()
			}

			id, lease, reason := e.Select([]int{1, 2}, "m", map[int]bool{1: true}, tc.affinityID, "g")
			assert.Equal(t, tc.wantID, id)
			if tc.wantID == 0 {
				assert.Nil(t, lease, "last resort must preserve account eligibility")
				assert.Equal(t, "no_eligible_capacity", reason)
			} else {
				require.NotNil(t, lease)
				assert.Equal(t, "last_resort_unhealthy", reason)
			}
			lease.Release()
			held.Release()
			retry, _ := e.Acquire(2, "m", true, "g")
			require.NotNil(t, retry, "an already-started request retains its original account retry path")
			retry.Release()
		})
	}
}

func TestSchedulerUnknownRatePersistenceAndFailure(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "scheduler.json")
	e := New(path)
	rate := 0.01
	e.Sync([]Channel{{ID: 1, Name: "expired", Status: 1, Weight: 1, Rate: &rate, RateSource: "api", RateFreshUntil: time.Now().Unix() - 1}, {ID: 2, Name: "known", Status: 1, Weight: 1, Rate: &rate, RateSource: "api", RateFreshUntil: time.Now().Unix() + 3600}})
	if _, err := e.SetConfig(Config{ProbeModels: []string{"m"}, Mode: "auto"}); err != nil {
		t.Fatal(err)
	}
	id, l, _ := e.Select([]int{1, 2}, "m", nil, 0)
	if id != 2 {
		t.Fatal("expired price was treated as cheap")
	}
	l.Release()
	if id, l, _ := e.Select([]int{1, 2}, "m", map[int]bool{2: true}, 0); id != 1 {
		t.Fatal("unknown price could not serve as final fallback")
	} else {
		l.Release()
	}
	e.Observe(AttemptSample{ChannelID: 2, Model: "m", Success: true, InputTokens: 100, CacheReadTokens: 85, HasTTFT: true, TTFTMS: 25})
	for range HistoryLimit + 10 {
		e.Observe(AttemptSample{ChannelID: 2, Model: "m", Success: true})
	}
	if err := e.Save(); err != nil {
		t.Fatal(err)
	}
	restored := New(path)
	if err := restored.Load(); err != nil {
		t.Fatal(err)
	}
	s := restored.Snapshot()
	if s.Mode != "auto" || s.Summary.CacheTokenRate != 0.85 || s.Channels[1].InFlight != 0 {
		t.Fatalf("unexpected restored state: %+v", s.Summary)
	}
	if restored.History(1, 50, 0, "").Total != HistoryLimit {
		t.Fatal("history is not bounded")
	}
	if err := os.WriteFile(path, []byte("invalid"), 0600); err != nil {
		t.Fatal(err)
	}
	broken := New(path)
	if err := broken.Load(); err == nil {
		t.Fatal("corrupt state was accepted")
	}
	broken.SetStorageError()
	if broken.Enabled() {
		t.Fatal("corrupt state enabled automatic routing")
	}
	if err := broken.Save(); err == nil {
		t.Fatal("corrupt state was silently overwritten")
	}
	blockedPath := filepath.Join(dir, "not-a-directory")
	if err := os.WriteFile(blockedPath, []byte("x"), 0600); err != nil {
		t.Fatal(err)
	}
	blocked := New(filepath.Join(blockedPath, "state.json"))
	if _, err := blocked.SetConfig(Config{ProbeModels: []string{"m"}, Mode: "auto"}); err == nil {
		t.Fatal("unwritable config reported success")
	}
	if blocked.Enabled() {
		t.Fatal("failed config write changed live routing")
	}
}

func TestSchedulerCredentialRotationClearsOldEvidence(t *testing.T) {
	e := New("")
	rate := 0.1
	e.Sync([]Channel{{ID: 1, Identity: "old-identity", Name: "one", Status: 1, Weight: 1, Rate: &rate, RateSource: "api", RateFreshUntil: time.Now().Unix() + 3600}})
	if _, err := e.SetPolicy(1, Policy{Mode: "manual", ManualRate: &rate, MaxConcurrency: 2}, ""); err != nil {
		t.Fatal(err)
	}
	lease, _ := e.Acquire(1, "m", false)
	e.Observe(AttemptSample{ChannelID: 1, Identity: lease.Identity, Model: "m", Success: true})
	e.Sync([]Channel{{ID: 1, Identity: "new-identity", Name: "one", Status: 1, Weight: 1, RateSource: "unknown"}})
	e.Observe(AttemptSample{ChannelID: 1, Identity: lease.Identity, Model: "m", Success: true})
	lease.Release()
	v := e.Snapshot().Channels[0]
	if v.Requests != 0 || v.Rate != nil || v.Policy.ManualRate != nil || v.InFlight != 0 || v.Policy.MaxConcurrency != 2 {
		t.Fatalf("credential rotation reused old evidence or lost safety limit: %+v", v)
	}
}

func TestSchedulerProvisionalPriceCannotBeatVerifiedPrice(t *testing.T) {
	e := New("")
	cheap, verified := 0.01, 0.2
	until := time.Now().Unix() + 3600
	e.Sync([]Channel{{ID: 1, Name: "provisional", Status: 1, Weight: 1, Rate: &cheap, RateSource: "name_suffix_fallback", RateFreshUntil: until}, {ID: 2, Name: "verified", Status: 1, Weight: 1, Rate: &verified, RateSource: "api", RateFreshUntil: until}})
	id, lease, _ := e.Select([]int{1, 2}, "m", nil, 0)
	if id != 2 {
		t.Fatal("unverified name price beat verified quote")
	}
	lease.Release()
	if e.Snapshot().Channels[0].Rate == nil {
		t.Fatal("provisional quote disappeared from workbench")
	}
}

func TestSchedulerManualOwnershipAndRestoreAuto(t *testing.T) {
	e := New("")
	cheap, expensive := 0.1, 0.2
	until := time.Now().Unix() + 3600
	e.Sync([]Channel{{ID: 1, Name: "cheap", Status: 1, Priority: 10, Weight: 1, Rate: &cheap, RateSource: "upstream_api", RateFreshUntil: until}, {ID: 2, Name: "manual", Status: 1, Priority: 100, Weight: 1, Rate: &expensive, RateSource: "api", RateFreshUntil: until}})
	if _, err := e.SetConfig(Config{ProbeModels: []string{"m"}, Mode: "auto"}); err != nil {
		t.Fatal(err)
	}
	if _, err := e.SetPolicy(2, Policy{Mode: "manual"}, ""); err != nil {
		t.Fatal(err)
	}
	id, lease, reason := e.Select([]int{1, 2}, "m", nil, 0)
	if id != 2 || reason != "manual_priority" {
		t.Fatal("per-channel manual did not inherit native priority")
	}
	lease.Release()
	priority, zero := int64(1000), 0
	if _, err := e.SetPolicy(2, Policy{Mode: "auto", Priority: &priority, Weight: &zero}, ""); err != nil {
		t.Fatal(err)
	}
	if _, err := e.SetPolicy(1, Policy{Mode: "auto", Weight: &zero}, ""); err != nil {
		t.Fatal(err)
	}
	id, lease, reason = e.Select([]int{1, 2}, "m", nil, 0)
	if id != 1 || reason != "lowest_rate" {
		t.Fatal("restoring auto left manual priority/zero weight active, or upstream_api was untrusted")
	}
	lease.Release()
	if _, err := e.SetPolicy(1, Policy{Mode: "manual", Weight: &zero}, ""); err != nil {
		t.Fatal(err)
	}
	id, lease, _ = e.Select([]int{1, 2}, "m", nil, 0)
	if id != 2 {
		t.Fatal("manual zero weight accepted a new session")
	}
	lease.Release()
	if e.History(1, 20, 2, "selection").Total == 0 {
		t.Fatal("historical selection reason is missing")
	}
}

func TestProbeModelSelectionDefaultsAndExplicitEmptySurviveRestart(t *testing.T) {
	path := filepath.Join(t.TempDir(), "scheduler.json")
	e := New(path)
	assert.Equal(t, []string{DefaultProbeModel}, e.Config().ProbeModels)
	assert.Equal(t, "low", e.ProbePolicy().ReasoningEffort)
	mode, interval := "auto", 45
	_, err := e.PatchConfig(&mode, &interval)
	require.NoError(t, err)
	models := []string{"gpt-6-sol", DefaultProbeModel}
	_, err = e.PatchConfig(nil, nil, &models)
	require.NoError(t, err)
	revision := e.ProbePolicy().Revision
	assert.Equal(t, "auto", e.Config().Mode)
	assert.Equal(t, 45, e.Config().PeakRecoveryIntervalMinutes)
	models[0] = "caller-mutation"
	assert.Equal(t, []string{DefaultProbeModel, "gpt-6-sol"}, e.Config().ProbeModels)
	copied := e.Config()
	copied.ProbeModels[0] = "copy-mutation"
	assert.Equal(t, DefaultProbeModel, e.Config().ProbeModels[0])
	interval = 60
	_, err = e.PatchConfig(nil, &interval)
	require.NoError(t, err)
	assert.Equal(t, revision, e.ProbePolicy().Revision, "interval edits must not invalidate selected-model proofs")
	empty := []string{}
	_, err = e.PatchConfig(nil, nil, &empty)
	require.NoError(t, err)
	assert.Greater(t, e.ProbePolicy().Revision, revision)
	loaded := New(path)
	require.NoError(t, loaded.Load())
	assert.NotNil(t, loaded.Config().ProbeModels)
	assert.Empty(t, loaded.Config().ProbeModels, "explicit empty must not reset to default on restart")
	legacy := storedState{Schema: 1, Config: Config{Mode: "auto", PeakRecoveryIntervalMinutes: 30}, History: []Event{}, Channels: []storedChannel{}}
	raw, err := common.Marshal(legacy)
	require.NoError(t, err)
	require.NoError(t, os.WriteFile(path, raw, 0600))
	loaded = New(path)
	require.NoError(t, loaded.Load())
	assert.Equal(t, []string{DefaultProbeModel}, loaded.Config().ProbeModels, "old missing/null settings must migrate to Astra only")
	for _, bad := range [][]string{{""}, {" gpt-6-astra"}, {"gpt-6-astra", "gpt-6-astra"}, {"bad\nmodel"}} {
		_, err = loaded.PatchConfig(nil, nil, &bad)
		require.Error(t, err)
	}
}

func TestProbeSelectionUsesUpstreamNamesAndDoesNotDuplicateIdleAliases(t *testing.T) {
	now := time.Date(2026, 11, 3, 12, 0, 0, 0, recoveryLocation)
	e := New("")
	e.now = func() time.Time { return now }
	rates := []float64{.10, .12, .15}
	channels := []Channel{}
	for i, rate := range rates {
		names := []string{DefaultProbeModel, "astra-alias", "gpt-6-sol"}
		if i == 1 {
			names = []string{"astra-alias", "gpt-6-sol"}
		}
		channels = append(channels, Channel{ID: i + 1, Status: 1, Models: names, Groups: []string{"default"}, Rate: common.GetPointer(rate), RateSource: "api", RateFreshUntil: now.Add(time.Hour).Unix(), Weight: 1, ProbeUpstreamModels: map[string]string{DefaultProbeModel: DefaultProbeModel, "astra-alias": DefaultProbeModel, "gpt-6-sol": "gpt-6-sol"}, ProbePaths: map[string]string{DefaultProbeModel: "/v1/responses", "astra-alias": "/v1/responses", "gpt-6-sol": "/v1/responses"}})
	}
	channels = append(channels, Channel{ID: 4, Status: 1, Models: []string{DefaultProbeModel, "gpt-6-sol"}, Groups: []string{"default"}, Rate: common.GetPointer(.05), RateSource: "api", RateFreshUntil: now.Add(time.Hour).Unix(), ProbePaths: map[string]string{}})
	e.Sync(channels)
	mode := "auto"
	_, err := e.PatchConfig(&mode, nil)
	require.NoError(t, err)
	for _, id := range []int{1, 2} {
		task, reason := e.ClaimBackgroundProbe()
		require.NotNil(t, task, reason)
		assert.Equal(t, id, task.ChannelID)
		assert.Equal(t, DefaultProbeModel, task.ProbeModel)
		if id == 1 {
			assert.Equal(t, DefaultProbeModel, task.Model)
		} else {
			assert.Equal(t, "astra-alias", task.Model)
		}
		require.True(t, e.CompleteRecoveryProbe(*task, RecoveryProbeResult{Success: true}))
	}
	task, _ := e.ClaimBackgroundProbe()
	assert.Nil(t, task, "aliases and third ranked account must not add paid idle probes")
	for _, event := range e.History(1, 200, 0, "probe").Items {
		assert.Equal(t, DefaultProbeModel, event.Model, "history must show actual upstream name rather than local alias")
	}
	plan := e.RoutePlan("gpt-6-sol", "default", "gpt-6-sol", false)
	for _, group := range plan.Groups {
		for _, candidate := range group.Candidates {
			assert.False(t, candidate.IdleProbeMonitored)
			assert.Equal(t, "probe_model_not_selected", candidate.IdleProbeReason)
			assert.Zero(t, candidate.IdleProbeNextAt)
		}
	}
	models := []string{"gpt-6-sol"}
	_, err = e.PatchConfig(nil, nil, &models)
	require.NoError(t, err)
	task, reason := e.ClaimBackgroundProbe()
	require.NotNil(t, task, reason)
	assert.Equal(t, "gpt-6-sol", task.ProbeModel)
	empty := []string{}
	_, err = e.PatchConfig(nil, nil, &empty)
	require.NoError(t, err)
	assert.False(t, e.ValidateRecoveryProbe(*task))
	require.True(t, e.CompleteRecoveryProbe(*task, RecoveryProbeResult{Success: true}))
	task, _ = e.ClaimBackgroundProbe()
	assert.Nil(t, task)
	_, lease, _ := e.Select([]int{1, 2, 3}, "gpt-6-sol", nil, 0, "default")
	require.NotNil(t, lease, "probe selection must not disable customer routing for unselected models")
	lease.Release()
	assert.Zero(t, e.Snapshot().Summary.Requests)
}

func TestRecoverySelectionStopsUnselectedAndInvalidatesInFlightProbe(t *testing.T) {
	now := time.Date(2026, 11, 3, 12, 0, 0, 0, recoveryLocation)
	e := New("")
	e.now = func() time.Time { return now }
	rate := .1
	e.Sync([]Channel{{ID: 1, Status: 1, Models: []string{DefaultProbeModel, "gpt-6-sol"}, Groups: []string{"default"}, Rate: &rate, RateSource: "api", RateFreshUntil: now.Add(24 * time.Hour).Unix()}})
	mode := "auto"
	selected := []string{DefaultProbeModel, "gpt-6-sol"}
	_, err := e.PatchConfig(&mode, nil, &selected)
	require.NoError(t, err)
	for _, name := range []string{DefaultProbeModel, "gpt-6-sol"} {
		for range 3 {
			e.Observe(AttemptSample{ChannelID: 1, Model: name, Group: "default", RequestPath: "/v1/responses"})
		}
	}
	selected = []string{DefaultProbeModel}
	_, err = e.PatchConfig(nil, nil, &selected)
	require.NoError(t, err)
	now = now.Add(31 * time.Minute)
	task, reason := e.ClaimRecoveryProbe()
	require.NotNil(t, task, reason)
	assert.Equal(t, DefaultProbeModel, task.ProbeModel)
	models := []string{"gpt-6-sol"}
	_, err = e.PatchConfig(nil, nil, &models)
	require.NoError(t, err)
	assert.False(t, e.ValidateRecoveryProbe(*task))
	require.True(t, e.CompleteRecoveryProbe(*task, RecoveryProbeResult{Success: true}))
	task, reason = e.ClaimRecoveryProbe()
	require.NotNil(t, task, reason)
	assert.Equal(t, "gpt-6-sol", task.ProbeModel)
	require.True(t, e.CompleteRecoveryProbe(*task, RecoveryProbeResult{Success: false}))
	for _, m := range e.Snapshot().Channels[0].ModelStats {
		assert.Equal(t, "open", m.Health)
		if m.Model == DefaultProbeModel {
			assert.Equal(t, "probe_model_not_selected", m.RecoveryReason)
			assert.Zero(t, m.NextProbeAt)
		}
	}
}

func TestRecoveryAliasesShareOneConfirmationSequenceForSelectedUpstream(t *testing.T) {
	now := time.Date(2026, 11, 3, 12, 0, 0, 0, recoveryLocation)
	e := New("")
	e.now = func() time.Time { return now }
	rate := .1
	e.Sync([]Channel{{ID: 1, Status: 1, Models: []string{DefaultProbeModel, "astra-alias", "other"}, Groups: []string{"default"}, ProbeUpstreamModels: map[string]string{DefaultProbeModel: DefaultProbeModel, "astra-alias": DefaultProbeModel, "other": "other"}, Rate: &rate, RateSource: "api", RateFreshUntil: now.Add(24 * time.Hour).Unix()}})
	mode := "auto"
	selected := []string{DefaultProbeModel, "other"}
	_, err := e.PatchConfig(&mode, nil, &selected)
	require.NoError(t, err)
	for _, name := range []string{DefaultProbeModel, "astra-alias", "other"} {
		for range 3 {
			e.Observe(AttemptSample{ChannelID: 1, Model: name, Group: "default", RequestPath: "/v1/responses"})
		}
	}
	selected = []string{DefaultProbeModel}
	_, err = e.PatchConfig(nil, nil, &selected)
	require.NoError(t, err)
	now = now.Add(31 * time.Minute)
	for stage := range 3 {
		task, reason := e.ClaimRecoveryProbe()
		require.NotNil(t, task, reason)
		assert.Equal(t, DefaultProbeModel, task.ProbeModel)
		require.True(t, e.CompleteRecoveryProbe(*task, RecoveryProbeResult{Success: true}))
		duplicate, _ := e.ClaimRecoveryProbe()
		assert.Nil(t, duplicate, "another alias cannot start an extra paid sequence")
		now = now.Add(time.Duration(stage+1) * time.Minute)
	}
	for _, m := range e.Snapshot().Channels[0].ModelStats {
		if m.Model == "other" {
			assert.Equal(t, "open", m.Health)
		} else {
			assert.Equal(t, "healthy", m.Health)
		}
	}
	original := e.channels[1].channel
	cheaper := Channel{ID: 2, Status: 1, Models: []string{"another-alias"}, Groups: []string{"default"}, ProbeUpstreamModels: map[string]string{"another-alias": DefaultProbeModel}, Rate: common.GetPointer(.05), RateSource: "api", RateFreshUntil: now.Add(time.Hour).Unix()}
	secondCheaper, thirdCheaper := cheaper, cheaper
	secondCheaper.ID, thirdCheaper.ID = 3, 4
	e.Sync([]Channel{original, cheaper, secondCheaper, thirdCheaper})
	for range 3 {
		e.Observe(AttemptSample{ChannelID: 1, Model: DefaultProbeModel, Group: "default", RequestPath: "/v1/responses"})
	}
	now = now.Add(31 * time.Minute)
	task, _ := e.ClaimRecoveryProbe()
	assert.Nil(t, task, "three cheaper accounts using an upstream alias occupy all automatic slots")
	for _, m := range e.Snapshot().Channels[0].ModelStats {
		if m.Model == DefaultProbeModel {
			assert.Equal(t, "recovery_blocked_cheaper", m.RecoveryReason)
		}
	}
}

func TestRecoveryCheapestThreeIncludeHealthyAndAllowIndependentConfirmations(t *testing.T) {
	now := time.Date(2026, 11, 14, 10, 0, 0, 0, recoveryLocation)
	e := New("")
	e.now = func() time.Time { return now }
	rates := []float64{.05, .08, .09, .095}
	var channels []Channel
	for i := range rates {
		channels = append(channels, Channel{ID: i + 1, Status: 1, Models: []string{"m"}, Groups: []string{"g"}, Rate: &rates[i], RateSource: "api", RateFreshUntil: now.Add(24 * time.Hour).Unix()})
	}
	e.Sync(channels)
	_, err := e.SetConfig(Config{Mode: "auto", ProbeModels: []string{"m"}, PeakRecoveryIntervalMinutes: 30})
	require.NoError(t, err)
	e.Observe(AttemptSample{ChannelID: 1, Model: "m", Group: "g", Success: true})
	for _, id := range []int{2, 3, 4} {
		for range 3 {
			e.Observe(AttemptSample{ChannelID: id, Model: "m", Group: "g"})
		}
	}
	now = now.Add(30 * time.Minute)
	for _, id := range []int{2, 3} {
		task, reason := e.ClaimRecoveryProbe()
		require.NotNil(t, task, reason)
		assert.Equal(t, id, task.ChannelID)
		require.True(t, e.CompleteRecoveryProbe(*task, RecoveryProbeResult{Success: true}))
	}
	task, _ := e.ClaimRecoveryProbe()
	require.Nil(t, task, "healthy cheapest account still occupies one of three slots")
	for _, advance := range []time.Duration{time.Minute, 2 * time.Minute} {
		now = now.Add(advance)
		for _, id := range []int{2, 3} {
			task, reason := e.ClaimRecoveryProbe()
			require.NotNil(t, task, reason)
			assert.Equal(t, id, task.ChannelID)
			require.True(t, e.ValidateRecoveryProbe(*task))
			require.True(t, e.CompleteRecoveryProbe(*task, RecoveryProbeResult{Success: true}))
		}
	}
	for _, id := range []int{2, 3} {
		m := e.findMetricLocked(e.channels[id], "m", "g")
		assert.Equal(t, "healthy", m.Health)
		assert.Equal(t, 5, m.SoftAdmissionPercent)
	}
	task, _ = e.ClaimRecoveryProbe()
	assert.Nil(t, task, "recovering the top three must not rotate to a fourth account")
}

func TestRecoveryCheapestThreeTieUsesChannelID(t *testing.T) {
	now := time.Date(2026, 11, 14, 10, 0, 0, 0, recoveryLocation)
	e := New("")
	e.now = func() time.Time { return now }
	rate := .1
	var channels []Channel
	for _, id := range []int{4, 2, 3, 1} {
		channels = append(channels, Channel{ID: id, Status: 1, Models: []string{"m"}, Groups: []string{"g"}, Rate: &rate, RateSource: "api", RateFreshUntil: now.Add(24 * time.Hour).Unix()})
	}
	e.Sync(channels)
	_, err := e.SetConfig(Config{Mode: "auto", ProbeModels: []string{"m"}})
	require.NoError(t, err)
	for _, id := range []int{4, 2, 3, 1} {
		for range 3 {
			e.Observe(AttemptSample{ChannelID: id, Model: "m", Group: "g"})
		}
	}
	now = now.Add(30 * time.Minute)
	for _, id := range []int{1, 2, 3} {
		task, reason := e.ClaimRecoveryProbe()
		require.NotNil(t, task, reason)
		assert.Equal(t, id, task.ChannelID)
		require.True(t, e.CompleteRecoveryProbe(*task, RecoveryProbeResult{}))
	}
	task, _ := e.ClaimRecoveryProbe()
	assert.Nil(t, task, "equal rates must not expand the automatic set beyond three accounts")
}

func TestRecoveryCheapestThreeExcludeUnprobeableChannels(t *testing.T) {
	for _, scenario := range []string{"disabled", "quarantined", "paused", "drain", "stale", "untrusted", "unsupported", "other_group", "other_model"} {
		t.Run(scenario, func(t *testing.T) {
			now := time.Date(2026, 11, 14, 10, 0, 0, 0, recoveryLocation)
			e := New("")
			e.now = func() time.Time { return now }
			rates := []float64{.01, .02, .03, .04}
			var channels []Channel
			for i := range rates {
				channels = append(channels, Channel{ID: i + 1, Status: 1, Models: []string{"m"}, Groups: []string{"g"}, Rate: &rates[i], RateSource: "api", RateFreshUntil: now.Add(24 * time.Hour).Unix()})
			}
			switch scenario {
			case "disabled":
				channels[0].Status = 2
			case "quarantined":
				channels[0].Status = 4
			case "stale":
				channels[0].RateFreshUntil = now.Add(-time.Hour).Unix()
			case "untrusted":
				channels[0].RateSource = "name_suffix_fallback"
			case "unsupported":
				channels[0].ProbePaths = map[string]string{"m": ""}
			case "other_group":
				channels[0].Groups = []string{"other"}
			case "other_model":
				channels[0].Models = []string{"other"}
			}
			e.Sync(channels)
			_, err := e.SetConfig(Config{Mode: "auto", ProbeModels: []string{"m"}})
			require.NoError(t, err)
			if scenario == "paused" || scenario == "drain" {
				_, err = e.SetPolicy(1, Policy{Mode: scenario}, "")
				require.NoError(t, err)
			}
			for range 3 {
				e.Observe(AttemptSample{ChannelID: 4, Model: "m", Group: "g"})
			}
			now = now.Add(30 * time.Minute)
			task, reason := e.ClaimRecoveryProbe()
			require.NotNil(t, task, reason)
			assert.Equal(t, 4, task.ChannelID)
		})
	}
}

func TestManualRecoveryOutsideCheapestThreeCompletesAcrossRestartAndFailureClearsOverride(t *testing.T) {
	for _, success := range []bool{true, false} {
		t.Run(fmt.Sprint(success), func(t *testing.T) {
			now := time.Date(2026, 11, 14, 10, 0, 0, 0, recoveryLocation)
			path := filepath.Join(t.TempDir(), "scheduler.json")
			e := New(path)
			e.now = func() time.Time { return now }
			rates := []float64{.01, .02, .03, .04}
			var channels []Channel
			for i := range rates {
				channels = append(channels, Channel{ID: i + 1, Status: 1, Models: []string{"m"}, Groups: []string{"g"}, Rate: &rates[i], RateSource: "api", RateFreshUntil: now.Add(24 * time.Hour).Unix()})
			}
			e.Sync(channels)
			_, err := e.SetConfig(Config{Mode: "auto", ProbeModels: []string{"m"}})
			require.NoError(t, err)
			for range 3 {
				e.Observe(AttemptSample{ChannelID: 4, Model: "m", Group: "g"})
			}
			require.NoError(t, e.RequestManualRecoveryProbe(4, "m", "g"))
			task, reason := e.ClaimRecoveryProbe()
			require.NotNil(t, task, reason)
			require.True(t, task.Manual)
			require.True(t, e.CompleteRecoveryProbe(*task, RecoveryProbeResult{Success: true}))
			restored := New(path)
			restored.now = func() time.Time { return now }
			require.NoError(t, restored.Load())
			restored.Sync(channels)
			e = restored
			now = now.Add(time.Minute)
			task, reason = e.ClaimRecoveryProbe()
			require.NotNil(t, task, reason)
			assert.Equal(t, 4, task.ChannelID)
			assert.True(t, task.Manual)
			require.True(t, e.ValidateRecoveryProbe(*task))
			require.True(t, e.CompleteRecoveryProbe(*task, RecoveryProbeResult{Success: success}))
			if success {
				now = now.Add(2 * time.Minute)
				task, reason = e.ClaimRecoveryProbe()
				require.NotNil(t, task, reason)
				require.True(t, e.CompleteRecoveryProbe(*task, RecoveryProbeResult{Success: true}))
				assert.Equal(t, "healthy", e.findMetricLocked(e.channels[4], "m", "g").Health)
				for range 3 {
					e.Observe(AttemptSample{ChannelID: 4, Model: "m", Group: "g"})
				}
			}
			now = now.Add(30 * time.Minute)
			task, _ = e.ClaimRecoveryProbe()
			assert.Nil(t, task, "manual override must end with this recovery sequence")
		})
	}
}

func TestRecoveryClaimKeepsItsTurnWhenCheaperAccountBecomesDue(t *testing.T) {
	now := time.Date(2026, 11, 14, 10, 0, 0, 0, recoveryLocation)
	e := New("")
	e.now = func() time.Time { return now }
	rates := []float64{.01, .02, .03}
	var channels []Channel
	for i := range rates {
		channels = append(channels, Channel{ID: i + 1, Status: 1, Models: []string{"m"}, Groups: []string{"g"}, Rate: &rates[i], RateSource: "api", RateFreshUntil: now.Add(24 * time.Hour).Unix()})
	}
	e.Sync(channels)
	_, err := e.SetConfig(Config{Mode: "auto", ProbeModels: []string{"m"}})
	require.NoError(t, err)
	for range 3 {
		e.Observe(AttemptSample{ChannelID: 3, Model: "m", Group: "g"})
	}
	now = now.Add(time.Second)
	for range 3 {
		e.Observe(AttemptSample{ChannelID: 1, Model: "m", Group: "g"})
	}
	now = now.Add(30*time.Minute - time.Second)
	task, reason := e.ClaimRecoveryProbe()
	require.NotNil(t, task, reason)
	require.Equal(t, 3, task.ChannelID)
	now = now.Add(2 * time.Second)
	require.True(t, e.ValidateRecoveryProbe(*task), "a cheaper due task must not cancel an already reserved top-three probe")
	require.True(t, e.CompleteRecoveryProbe(*task, RecoveryProbeResult{Success: true}))
	channels[1].Rate = common.GetPointer(.001)
	channels = append(channels, Channel{ID: 4, Status: 1, Models: []string{"m"}, Groups: []string{"g"}, Rate: common.GetPointer(.002), RateSource: "api", RateFreshUntil: now.Add(24 * time.Hour).Unix()})
	e.Sync(channels)
	now = now.Add(time.Minute)
	task, reason = e.ClaimRecoveryProbe()
	require.NotNil(t, task, reason)
	assert.Equal(t, 1, task.ChannelID, "repricing must move account 3 outside the automatic three")
}
