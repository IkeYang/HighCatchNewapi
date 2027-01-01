package service

import (
	"context"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"testing"
	"time"

	"github.com/QuantumNous/new-api/common"
	scheduler "github.com/QuantumNous/new-api/pkg/channel_scheduler"
	"github.com/QuantumNous/new-api/pkg/channel_scheduler/pools"
	"github.com/QuantumNous/new-api/relaykit/dto"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestV7CachePresence(t *testing.T) {
	for _, tc := range []struct {
		name, frame         string
		parsed, input, hits int
	}{
		{"no details", `{"usage":{"input_tokens":100}}`, 0, 0, 0},
		{"null", `{"usage":{"input_tokens":100,"input_tokens_details":{"cached_tokens":null}}}`, 0, 0, 0},
		{"absent", `{"usage":{"input_tokens":100,"input_tokens_details":{}}}`, 0, 0, 0},
		{"explicit zero", `{"usage":{"input_tokens":100,"input_tokens_details":{"cached_tokens":0}}}`, 0, 100, 0},
		{"explicit hit", `{"usage":{"input_tokens":100,"input_tokens_details":{"cached_tokens":31}}}`, 31, 100, 31},
		{"nested SSE", `{"type":"response.completed","response":{"usage":{"input_tokens":100,"input_tokens_details":{"cached_tokens":16}}}}`, 16, 100, 16},
		{"not terminal", `{"type":"response.created","response":{"usage":{"input_tokens":100,"input_tokens_details":{"cached_tokens":0}}}}`, 0, 0, 0},
		{"oversize", `{"usage":{"input_tokens":100,"input_tokens_details":{"cached_tokens":101}}}`, 101, 0, 0},
		{"negative", `{"usage":{"input_tokens":100,"input_tokens_details":{"cached_tokens":-1}}}`, -1, 0, 0},
		{"fractional", `{"usage":{"input_tokens":100,"input_tokens_details":{"cached_tokens":0.5}}}`, 0, 0, 0},
		{"unreported input", `{"usage":{"input_tokens_details":{"cached_tokens":0}}}`, 0, 0, 0},
		{"mismatched input", `{"usage":{"input_tokens":109,"input_tokens_details":{"cached_tokens":0}}}`, 0, 0, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c, _ := gin.CreateTestContext(httptest.NewRecorder())
			c.Request = httptest.NewRequest(http.MethodPost, "/v1/responses", http.NoBody)
			p := &poolRequest{localToken: 11, runtime: &poolRuntime{requireActive: true}, attempt: &poolEvent{}}
			c.Set(poolContextKey, p)
			state := &schedulerRequestState{attemptActive: true, supported: true}
			c.Set(schedulerRequestContextKey, state)
			u := &dto.Usage{PromptTokens: 100, PromptTokensDetails: dto.InputTokenDetails{CachedTokens: tc.parsed}}
			before := *u
			ObserveCacheUsage(c, []byte(tc.frame))
			observeScheduledUsage(c, u, cacheTokenRateModeCachedOverPrompt)
			assert.Equal(t, before, *u)
			require.EqualValues(t, tc.input, state.inputTokens)
			require.EqualValues(t, tc.hits, state.cacheTokens)
			p.attempt = &poolEvent{}
			state.inputTokens, state.cacheTokens = 0, 0
			observeScheduledUsage(c, &dto.Usage{PromptTokens: 100}, cacheTokenRateModeCachedOverPrompt)
			require.Zero(t, state.inputTokens, "a retry has no usage evidence from the previous attempt")
		})
	}
}

func TestV7MissingCacheAfterDeliveryThreshold(t *testing.T) {
	raw, v := gatewaySample(time.Date(2027, 1, 1, 10, 0, 0, 0, time.UTC).UnixMilli())
	require.NoError(t, raw.index(raw.Synced))
	f, err := raw.mapped(v, raw.Synced)
	require.NoError(t, err)
	cfg := v.Configs["F"]
	d := poolData{quality: f, now: time.UnixMilli(raw.Synced)}
	l := pools.Lane{Member: cfg.Policy("alias").Members[0], Actual: "actual", TechnicalN: v.Settings.MinDelivery}
	d.applyGatewayEvidence(&l, cfg, "alias", true, v.Settings)
	require.Nil(t, l.Cache)
	require.True(t, l.HasCacheBound(), "the count of deliveries cannot prove the existence of cache counters")
	require.Equal(t, pools.ColdCache, l.CacheSource)
	require.Zero(t, l.CacheBound())
}

func TestV7CacheChatPairsAndScope(t *testing.T) {
	for _, tc := range []struct {
		name, raw    string
		cached, want int
	}{
		{"usage without a count", `{"usage":{"prompt_tokens":10,"prompt_tokens_details":{}}}`, 0, 0},
		{"zero count", `{"usage":{"prompt_tokens":10,"prompt_tokens_details":{"cached_tokens":0}}}`, 0, 10},
		{"valid", `{"usage":{"prompt_tokens":10,"prompt_tokens_details":{"cached_tokens":6}}}`, 6, 10},
		{"alternate", `{"usage":{"prompt_tokens":10,"prompt_cache_hit_tokens":3}}`, 3, 10},
		{"conflicting", `{"usage":{"prompt_tokens":10,"prompt_cache_hit_tokens":8,"prompt_tokens_details":{"cached_tokens":4}}}`, 8, 0},
		{"string", `{"usage":{"prompt_tokens":10,"prompt_tokens_details":{"cached_tokens":"0"}}}`, 0, 0},
		{"converted", `{"type":"response.done","response":{"usage":{"input_tokens":10,"input_tokens_details":{"cached_tokens":2}}}}`, 2, 10},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c, _ := gin.CreateTestContext(httptest.NewRecorder())
			c.Request = httptest.NewRequest(http.MethodPost, "/v1/chat/completions", http.NoBody)
			p := &poolRequest{localToken: 11, runtime: &poolRuntime{requireActive: true}, attempt: &poolEvent{}}
			c.Set(poolContextKey, p)
			state := &schedulerRequestState{attemptActive: true, supported: true}
			c.Set(schedulerRequestContextKey, state)
			ObservePoolCacheUsage(c, []byte(tc.raw))
			u := &dto.Usage{PromptTokens: 10, PromptTokensDetails: dto.InputTokenDetails{CachedTokens: tc.cached}}
			observeScheduledUsage(c, u, cacheTokenRateModeCachedOverPrompt)
			require.EqualValues(t, tc.want, state.inputTokens)
			if tc.want != 0 {
				require.EqualValues(t, tc.cached, state.cacheTokens)
			} else {
				require.Zero(t, state.cacheTokens)
			}
			// A subsequent request under the original scheduler keeps its prior meaning.
			p.runtime.requireActive = false
			observeScheduledUsage(c, &dto.Usage{PromptTokens: 14}, cacheTokenRateModeCachedOverPrompt)
			require.EqualValues(t, 14, state.inputTokens)
			require.Zero(t, state.cacheTokens)
		})
	}
}

func TestV7CacheCoverageIsByReportedTokens(t *testing.T) {
	var v poolVolume
	var stats laneMeasurements
	for _, e := range []poolEvent{
		{Phase: "final", Outcome: "completed"},
		{Phase: "final", Outcome: "completed", Input: 100, Cached: 0},
		{Phase: "final", Outcome: "completed", Input: 300, Cached: 80},
	} {
		v.add(e)
		stats.observe(e)
	}
	require.EqualValues(t, 3, v.Delivered)
	require.EqualValues(t, 2, v.Trusted)
	require.EqualValues(t, 400, v.Input)
	require.EqualValues(t, 80, v.Cached)
	assert.EqualValues(t, 3, stats.Delivered)
	assert.EqualValues(t, 2, stats.CacheSamples)
	assert.Equal(t, v.Input, stats.input)
	assert.Equal(t, v.Cached, stats.cached)
	require.Equal(t, 20., *pct(v.Cached, v.Input))
}

func TestV7CacheSocketAndSnapshot(t *testing.T) {
	path := filepath.Join(t.TempDir(), "sub.sock")
	listener, err := net.Listen("unix", path)
	require.NoError(t, err)
	defer listener.Close()
	received := make(chan string, 1)
	go func() {
		c, err := listener.Accept()
		if err != nil {
			return
		}
		defer c.Close()
		packet, _ := io.ReadAll(c)
		received <- string(packet)
		_, _ = io.WriteString(c, `{"schema":2,"as_of":1798821443,"scope":2,"verified":1,"unavailable":1,"changed":0,"links":[{"pool":"F","channel_id":7,"revision":"one","state":"verified"},{"pool":"R","channel_id":7,"revision":"one","state":"unavailable"}],"rows":[{"pool":"F","channel_id":7,"revision":"one","model_count":2,"input":100,"cached":0,"requests":2,"latest":1798821343}]}`)
	}()
	b, failure := readSubCacheSocket(t.Context(), path)
	require.Empty(t, failure)
	assert.Equal(t, "cache-v2\n", <-received)
	require.True(t, b.valid())
	raw := b.Rows[0]
	b.Rows = append(b.Rows, raw)
	assert.False(t, b.valid(), "duplicate account")
	b.Rows = b.Rows[:1]
	b.Rows[0].Cached = nil
	assert.False(t, b.valid(), "missing counter is not an explicit zero")
	b.Rows[0].Cached = common.GetPointer(int64(101))
	assert.False(t, b.valid())
	b.Rows[0] = raw
	b.Rows[0].Models = 3
	assert.False(t, b.valid(), "more models than requests")
	b.Rows[0].Models = 0
	assert.False(t, b.valid(), "missing contributing models")
	b.Rows[0] = raw
	b.Schema = 1
	assert.False(t, b.valid(), "old model batches must not become account averages")
}

func testSubCacheMatrix(t *testing.T, r *poolRuntime) {
	ctx := t.Context()
	oldTime, oldRead, oldInputs, oldFixed, oldOps := r.now, r.subCache.read, r.inputs.Load(), r.requireActive, r.operational
	defer func() {
		r.requireActive, r.operational, r.now, r.subCache.read = oldFixed, oldOps, oldTime, oldRead
		r.inputs.Store(oldInputs)
		require.NoError(t, r.renew())
	}()
	now := time.Now().UTC().Truncate(time.Second).Add(300 * time.Millisecond)
	r.now = func() time.Time { return now }
	r.requireActive, r.operational = true, true
	r.inputs.Store(nil)
	require.NoError(t, r.renew())
	calls := 0
	failure := ""
	const name = "gpt-6.2-sol"
	r.subCache.read = func(context.Context) (subCacheBatch, string) {
		calls++
		stamp := r.now().Unix()
		return subCacheBatch{Schema: 2, Scope: 3, Verified: 3, AsOf: stamp, Links: []subCacheLink{{"F", 1, "a", "verified"}, {"R", 1, "a", "verified"}, {"K", 1, "a", "verified"}}, Rows: []subCacheRow{
			{Pool: "R", Channel: 1, Revision: "a", Models: 1, Input: 100, Cached: common.GetPointer(int64(0)), Requests: 1, Latest: stamp},
			{Pool: "F", Channel: 1, Revision: "a", Models: 2, Input: 200, Cached: common.GetPointer(int64(178)), Requests: 5, Latest: stamp},
		}}, failure
	}
	write := func(action, key, raw string) (any, error) {
		return PoolSubCacheWrite(ctx, 57, action, key, []byte(raw))
	}
	status := func() map[string]any {
		t.Helper()
		data, err := PoolRead("sub-cache", "", nil)
		require.NoError(t, err)
		return data.(map[string]any)
	}
	require.Equal(t, true, status()["enabled"])
	old := subCacheState{Enabled: true, Interval: 4, Attempt: now.Unix() - 60, ReceivedMS: now.UnixMilli() - 59000,
		Batch: subCacheBatch{Schema: 1, AsOf: now.Unix() - 60}}
	require.NoError(t, old.save(r.db, now.Unix()))
	assert.Equal(t, 4, status()["interval_minutes"])
	assert.Equal(t, false, status()["fresh"], "schema 1 is never reused")
	require.Zero(t, calls)
	require.NoError(t, r.syncSubCache(ctx))
	require.NoError(t, r.syncSubCache(ctx))
	assert.Equal(t, 1, calls)
	assert.Equal(t, 2, status()["samples"])
	assert.Nil(t, status()["rows"])
	lane := func(group, model, rev string, at time.Time, measured, manual *float64) pools.Lane {
		t.Helper()
		op, err := r.loadInputs(r.db, r.view.Load().Configs[group])
		require.NoError(t, err)
		require.NotNil(t, op)
		op.manual = operationConfig{Values: map[string]operationOverride{overrideKey(name, 1): {Channel: 1, Revision: "a", Model: name, Actual: name, Cache: manual}}}
		l := pools.Lane{Member: pools.Member{ID: 1, Revision: rev}, Actual: model, Cache: measured}
		op.apply(&l, pools.Policy{Model: model}, false, scheduler.Snapshot{}, at, pools.Settings{TTL: 15})
		return l
	}
	first := now
	ref := lane("F", name, "a", now, nil, nil)
	require.NotNil(t, ref.SubCache)
	assert.Equal(t, "matched", ref.SubCacheStatus)
	assert.Equal(t, "empty", lane("K", name, "a", now, nil, nil).SubCacheStatus)
	assert.Equal(t, "changed", lane("F", name, "b", now, nil, nil).SubCacheStatus)
	assert.Equal(t, "matched", lane("F", "gpt-6.3-astra", "a", now, nil, nil).SubCacheStatus)
	assert.Equal(t, 2, ref.SubCache.Models)
	assert.Equal(t, pools.SubCacheSource, ref.CacheSource)
	assert.Equal(t, common.GetPointer(89.0), ref.Cache)
	assert.EqualValues(t, 5, ref.SubCache.Requests)
	assert.Zero(t, ref.TechnicalN)
	assert.Equal(t, common.GetPointer(0.0), lane("R", name, "a", now, nil, nil).Cache)
	assert.Nil(t, lane("K", name, "a", now, nil, nil).Cache)
	assert.Nil(t, lane("F", name, "b", now, nil, nil).Cache)
	assert.Equal(t, ref.SubCache, lane("F", "gpt-6.3-astra", "a", now, nil, nil).SubCache, "one account value for every model")
	assert.Equal(t, ref.Cache, lane("F", "gpt-6.3-astra", "a", now, nil, nil).Cache)
	assert.Equal(t, ref.Cache, lane("F", "another-model", "a", now, nil, nil).Cache)
	assert.Nil(t, lane("F", name, "a", now.Add(-time.Millisecond), nil, nil).Cache)
	assert.Nil(t, lane("F", name, "a", now.Add(15*time.Minute), nil, nil).Cache)
	actual := lane("F", name, "a", now, common.GetPointer(0.0), nil)
	assert.Equal(t, "observed", actual.CacheSource)
	assert.Equal(t, common.GetPointer(0.0), actual.Cache)
	assert.NotNil(t, actual.SubCache)
	manual := lane("F", name, "a", now, actual.Cache, common.GetPointer(40.0))
	assert.Equal(t, "manual", manual.CacheSource)
	assert.Equal(t, common.GetPointer(40.0), manual.Cache)
	assert.Zero(t, manual.CacheUntil)
	const set = "sub-cache-schedule"
	const fetch = "sub-cache-fetch"
	_, err := write(fetch, "pull-before", `{"base_version":0}`)
	require.ErrorContains(t, err, "sub_cache_cooldown")
	_, err = write(set, "invalid-int", `{"base_version":0,"enabled":true,"interval_minutes":0}`)
	require.ErrorContains(t, err, "invalid_cache_control")
	const off = `{"base_version":0,"enabled":false,"interval_minutes":3}`
	saved, err := write(set, "switch-off", off)
	require.NoError(t, err)
	repeat, err := write(set, "switch-off", off)
	require.NoError(t, err)
	assert.Equal(t, saved, repeat)
	_, err = write(set, "switch-off", `{"base_version":1,"enabled":true,"interval_minutes":5}`)
	require.ErrorContains(t, err, "idempotency_conflict")
	_, err = write(set, "old-control", off)
	require.ErrorContains(t, err, "version_conflict")
	now = first.Add(4 * time.Minute)
	require.NoError(t, r.renew())
	r.inputs.Store(nil)
	require.NoError(t, r.syncSubCache(ctx))
	require.Equal(t, 1, calls)
	assert.Equal(t, ref.Cache, lane("F", name, "a", now, nil, nil).Cache, "restore the last good snapshot on restart")
	_, err = write(fetch, "pull-now", `{"base_version":1}`)
	require.NoError(t, err)
	_, err = write(fetch, "double-click", `{"base_version":2}`)
	require.ErrorContains(t, err, "sub_cache_busy")
	failure = "unavailable"
	require.NoError(t, r.syncSubCache(ctx))
	assert.Equal(t, "unavailable", status()["failure"])
	assert.Equal(t, true, status()["manual"])
	assert.Equal(t, ref.Cache, lane("F", name, "a", now, nil, nil).Cache)
	_, err = write(fetch, "pull-now", `{"base_version":1}`)
	require.NoError(t, err)
	require.NoError(t, r.syncSubCache(ctx))
	require.Equal(t, 2, calls)
	now = first.Add(16 * time.Minute)
	require.NoError(t, r.renew())
	assert.Equal(t, false, status()["fresh"])
	assert.Nil(t, lane("F", name, "a", now, nil, nil).Cache)
	_, err = write(set, "switch-on", `{"base_version":2,"enabled":true,"interval_minutes":3}`)
	require.NoError(t, err)
	failure = ""
	require.NoError(t, r.syncSubCache(ctx))
	assert.Equal(t, 3, calls)
	assert.Equal(t, false, status()["manual"])
	assert.Equal(t, now.Unix(), status()["as_of"])
	assert.Equal(t, first.Unix(), ref.SubCache.AsOf, "an earlier plan must stay frozen")
	r.requireActive = false
	_, err = write(fetch, "other-mode", `{"base_version":3}`)
	assert.ErrorContains(t, err, "sub_cache_unconfigured")
}
