package service

import (
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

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
