package service

import (
	"context"
	"errors"
	"fmt"
	"github.com/glebarez/sqlite"
	"gorm.io/gorm"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/constant"
	"github.com/QuantumNous/new-api/dto"
	"github.com/QuantumNous/new-api/model"
	"github.com/QuantumNous/new-api/pkg/cachex"
	channelscheduler "github.com/QuantumNous/new-api/pkg/channel_scheduler"
	"github.com/QuantumNous/new-api/pkg/channel_scheduler/pools"
	relaycommon "github.com/QuantumNous/new-api/relay/common"
	kitdto "github.com/QuantumNous/new-api/relaykit/dto"
	"github.com/QuantumNous/new-api/relaykit/types"
	"github.com/QuantumNous/new-api/setting/operation_setting"
	"github.com/alicebob/miniredis/v2"
	"github.com/gin-gonic/gin"
	"github.com/go-redis/redis/v8"
	"github.com/samber/hot"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestStandaloneSearchRoutingAndFailureIsolation(t *testing.T) {
	db, err := gorm.Open(sqlite.Open(filepath.Join(t.TempDir(), "search.db")), &gorm.Config{})
	require.NoError(t, err)
	previousDB, previousEngine, previousCache := model.DB, channelSchedulerEngine, common.MemoryCacheEnabled
	model.DB, common.MemoryCacheEnabled = db, false
	channelSchedulerEngine = channelscheduler.New(filepath.Join(t.TempDir(), "scheduler.json"))
	t.Setenv("CHANNEL_SCHEDULER_PRICE_PATH", filepath.Join(t.TempDir(), "absent.json"))
	t.Cleanup(func() {
		model.DB, channelSchedulerEngine, common.MemoryCacheEnabled = previousDB, previousEngine, previousCache
		sqlDB, closeErr := db.DB()
		require.NoError(t, closeErr)
		require.NoError(t, sqlDB.Close())
		searchEndpointHealth.Lock()
		clear(searchEndpointHealth.until)
		searchEndpointHealth.Unlock()
	})
	require.NoError(t, db.AutoMigrate(&model.Channel{}, &model.Ability{}))
	for id := 1; id <= 3; id++ {
		ch := model.Channel{Id: id, Type: constant.ChannelTypeOpenAI, Status: 1, Key: fmt.Sprint("search-fixture-", id), Name: fmt.Sprint("search-", id), Models: "test-model", Group: "default", Weight: common.GetPointer(uint(1))}
		if id < 3 {
			ch.SetSetting(kitdto.ChannelSettings{AlphaSearchModels: []string{"test-model"}})
		}
		require.NoError(t, db.Create(&ch).Error)
		require.NoError(t, ch.AddAbilities(db))
	}
	require.NoError(t, RefreshChannelScheduler())
	_, err = channelSchedulerEngine.SetConfig(channelscheduler.Config{Mode: "auto", PeakRecoveryIntervalMinutes: 30})
	require.NoError(t, err)
	for id, rate := range map[int]float64{1: .1, 2: .2, 3: .01} {
		_, err = channelSchedulerEngine.SetPolicy(id, channelscheduler.Policy{Mode: "auto", ManualRate: &rate}, "")
		require.NoError(t, err)
	}
	c, _ := gin.CreateTestContext(httptest.NewRecorder())
	c.Request = httptest.NewRequest(http.MethodPost, "/v1/alpha/search", strings.NewReader(`{"model":"test-model","id":"search-1","commands":{"search_query":[{"q":"public docs"}]}}`))
	GetChannelConstraints(c).AddFilter(dto.ChannelFilter{Kind: dto.FilterRequestPath, RequestPath: c.Request.URL.Path})
	retry := &RetryParam{Ctx: c, ModelName: "test-model", TokenGroup: "default", Retry: common.GetPointer(0)}
	selected, _, selectErr := SelectChannelForRequest(c, "test-model", retry)
	require.Nil(t, selectErr)
	require.NotNil(t, selected)
	assert.Equal(t, 1, selected.Id, "untested cheapest account must be excluded")
	assert.True(t, ScheduledRequestReplayable(c))
	assert.Equal(t, 3, ScheduledAttemptLimit(c))
	assert.False(t, ShouldRecordChannelAffinity(c))
	_, found := GetPreferredChannelByAffinity(c, "test-model", "default")
	assert.False(t, found)
	BeginScheduledAttempt(c, selected.Id, "test-model")
	failure := types.NewOpenAIError(errors.New("temporarily unavailable"), types.ErrorCodeDoRequestFailed, 503)
	FinishScheduledAttempt(c, &relaycommon.RelayInfo{UsingGroup: "default"}, failure)
	assert.True(t, standaloneSearchCoolingDown(selected, "test-model", "default"))
	assert.False(t, standaloneSearchCoolingDown(selected, "test-model", "another-group"))
	rotated := *selected
	rotated.Key = "new-credentials"
	assert.False(t, standaloneSearchCoolingDown(&rotated, "test-model", "default"))
	assert.Equal(t, "retry", DecideRelayRetry(c, failure, 2).Action)
	assert.Equal(t, "stop", DecideRelayRetry(c, failure, 0).Action)
	assert.Equal(t, "stop", DecideRelayRetry(c, types.NewOpenAIError(errors.New("invalid query"), "invalid_request_error", 400), 2).Action)
	assert.Equal(t, "retry", DecideRelayRetry(c, types.NewOpenAIError(errors.New("endpoint not found"), "invalid_request_error", 404), 2).Action)
	*retry.Retry = 1
	backup, _, selectErr := SelectChannelForRequest(c, "test-model", retry)
	require.Nil(t, selectErr)
	require.NotNil(t, backup)
	assert.Equal(t, 2, backup.Id)
	ReleaseScheduledRequest(c)
	snapshot := channelSchedulerEngine.Snapshot()
	assert.Zero(t, snapshot.Summary.Failures, "search errors must not change chat health")
	assert.Zero(t, snapshot.Summary.Requests, "search must not dilute chat failure rates")
	assert.Zero(t, snapshot.Summary.InFlight)
	searchEndpointHealth.Lock()
	for key := range searchEndpointHealth.until {
		searchEndpointHealth.until[key] = time.Now().Add(-time.Second)
	}
	searchEndpointHealth.Unlock()
	assert.False(t, standaloneSearchCoolingDown(selected, "test-model", "default"))
	for _, body := range []string{
		`{"commands":{"open":[{"ref_id":"prior-result"}]}}`,
		`{"commands":{"search_query":[{"q":"docs"}],"future_action":{}}}`,
		`{"commands":{"search_query":[{"q":""}]}}`,
		`{"commands":{"search_query":[{"q":"docs"}]},"previous_response_id":"private"}`,
	} {
		replayable, _, _ := schedulerBodyRoutingPolicy([]byte(body), "/v1/alpha/search")
		assert.False(t, replayable)
	}
}

func buildChannelAffinityTemplateContextForTest(meta channelAffinityMeta) *gin.Context {
	rec := httptest.NewRecorder()
	ctx, _ := gin.CreateTestContext(rec)
	setChannelAffinityContext(ctx, meta)
	return ctx
}

func TestApplyChannelAffinityOverrideTemplate_NoTemplate(t *testing.T) {
	ctx := buildChannelAffinityTemplateContextForTest(channelAffinityMeta{
		RuleName: "rule-no-template",
	})
	base := map[string]any{
		"temperature": 0.7,
	}

	merged, applied := ApplyChannelAffinityOverrideTemplate(ctx, base)
	require.False(t, applied)
	require.Equal(t, base, merged)
}

func TestApplyChannelAffinityOverrideTemplate_MergeTemplate(t *testing.T) {
	ctx := buildChannelAffinityTemplateContextForTest(channelAffinityMeta{
		RuleName: "rule-with-template",
		ParamTemplate: map[string]any{
			"temperature": 0.2,
			"top_p":       0.95,
		},
		UsingGroup:     "default",
		ModelName:      "gpt-4.1",
		RequestPath:    "/v1/responses",
		KeySourceType:  "gjson",
		KeySourcePath:  "prompt_cache_key",
		KeyHint:        "abcd...wxyz",
		KeyFingerprint: "abcd1234",
	})
	base := map[string]any{
		"temperature": 0.7,
		"max_tokens":  2000,
	}

	merged, applied := ApplyChannelAffinityOverrideTemplate(ctx, base)
	require.True(t, applied)
	require.Equal(t, 0.7, merged["temperature"])
	require.Equal(t, 0.95, merged["top_p"])
	require.Equal(t, 2000, merged["max_tokens"])
	require.Equal(t, 0.7, base["temperature"])

	anyInfo, ok := ctx.Get(ginKeyChannelAffinityLogInfo)
	require.True(t, ok)
	info, ok := anyInfo.(map[string]any)
	require.True(t, ok)
	overrideInfoAny, ok := info["override_template"]
	require.True(t, ok)
	overrideInfo, ok := overrideInfoAny.(map[string]any)
	require.True(t, ok)
	require.Equal(t, true, overrideInfo["applied"])
	require.Equal(t, "rule-with-template", overrideInfo["rule_name"])
	require.EqualValues(t, 2, overrideInfo["param_override_keys"])
}

func TestApplyChannelAffinityOverrideTemplate_MergeOperations(t *testing.T) {
	ctx := buildChannelAffinityTemplateContextForTest(channelAffinityMeta{
		RuleName: "rule-with-ops-template",
		ParamTemplate: map[string]any{
			"operations": []map[string]any{
				{
					"mode":  "pass_headers",
					"value": []string{"Originator"},
				},
			},
		},
	})
	base := map[string]any{
		"temperature": 0.7,
		"operations": []map[string]any{
			{
				"path":  "model",
				"mode":  "trim_prefix",
				"value": "openai/",
			},
		},
	}

	merged, applied := ApplyChannelAffinityOverrideTemplate(ctx, base)
	require.True(t, applied)
	require.Equal(t, 0.7, merged["temperature"])

	opsAny, ok := merged["operations"]
	require.True(t, ok)
	ops, ok := opsAny.([]any)
	require.True(t, ok)
	require.Len(t, ops, 2)

	firstOp, ok := ops[0].(map[string]any)
	require.True(t, ok)
	require.Equal(t, "pass_headers", firstOp["mode"])

	secondOp, ok := ops[1].(map[string]any)
	require.True(t, ok)
	require.Equal(t, "trim_prefix", secondOp["mode"])
}

func TestShouldSkipRetryAfterChannelAffinityFailure(t *testing.T) {
	tests := []struct {
		name string
		ctx  func() *gin.Context
		want bool
	}{
		{
			name: "nil context",
			ctx: func() *gin.Context {
				return nil
			},
			want: false,
		},
		{
			name: "explicit skip retry flag in context",
			ctx: func() *gin.Context {
				ctx := buildChannelAffinityTemplateContextForTest(channelAffinityMeta{
					RuleName:   "rule-explicit-flag",
					SkipRetry:  false,
					UsingGroup: "default",
					ModelName:  "gpt-5",
				})
				ctx.Set(ginKeyChannelAffinitySkipRetry, true)
				return ctx
			},
			want: true,
		},
		{
			name: "fallback to matched rule meta",
			ctx: func() *gin.Context {
				return buildChannelAffinityTemplateContextForTest(channelAffinityMeta{
					RuleName:   "rule-skip-retry",
					SkipRetry:  true,
					UsingGroup: "default",
					ModelName:  "gpt-5",
				})
			},
			want: true,
		},
		{
			name: "no flag and no skip retry meta",
			ctx: func() *gin.Context {
				return buildChannelAffinityTemplateContextForTest(channelAffinityMeta{
					RuleName:   "rule-no-skip-retry",
					SkipRetry:  false,
					UsingGroup: "default",
					ModelName:  "gpt-5",
				})
			},
			want: false,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			require.Equal(t, tt.want, ShouldSkipRetryAfterChannelAffinityFailure(tt.ctx()))
		})
	}
}

func TestExtractChannelAffinityValue_RequestHeader(t *testing.T) {
	rec := httptest.NewRecorder()
	ctx, _ := gin.CreateTestContext(rec)
	ctx.Request = httptest.NewRequest(http.MethodPost, "/v1/responses", nil)
	ctx.Request.Header.Set("X-Affinity-Key", " tenant-123 ")

	value := extractChannelAffinityValue(ctx, operation_setting.ChannelAffinityKeySource{
		Type: "request_header",
		Key:  "X-Affinity-Key",
	})

	require.Equal(t, "tenant-123", value)
}

func TestGetPreferredChannelByAffinity_RequestHeaderKeySource(t *testing.T) {
	gin.SetMode(gin.TestMode)

	rule := operation_setting.ChannelAffinityRule{
		Name:       "header-affinity",
		ModelRegex: []string{"^gpt-.*$"},
		PathRegex:  []string{"/v1/responses"},
		KeySources: []operation_setting.ChannelAffinityKeySource{
			{Type: "request_header", Key: "X-Affinity-Key"},
		},
		IncludeRuleName:  true,
		IncludeModelName: true,
	}

	affinityValue := fmt.Sprintf("header-hit-%d", time.Now().UnixNano())
	cacheKeySuffix := buildChannelAffinityCacheKeySuffix(rule, "gpt-5", "default", affinityValue)

	cache := getChannelAffinityCache()
	require.NoError(t, cache.SetWithTTL(cacheKeySuffix, 9528, time.Minute))
	t.Cleanup(func() {
		_, _ = cache.DeleteMany([]string{cacheKeySuffix})
	})

	setting := operation_setting.GetChannelAffinitySetting()
	originalRules := setting.Rules
	setting.Rules = append([]operation_setting.ChannelAffinityRule{rule}, originalRules...)
	t.Cleanup(func() {
		setting.Rules = originalRules
	})

	rec := httptest.NewRecorder()
	ctx, _ := gin.CreateTestContext(rec)
	ctx.Request = httptest.NewRequest(http.MethodPost, "/v1/responses", nil)
	ctx.Request.Header.Set("X-Affinity-Key", affinityValue)

	channelID, found := GetPreferredChannelByAffinity(ctx, "gpt-5", "default")
	require.True(t, found)
	require.Equal(t, 9528, channelID)

	meta, ok := getChannelAffinityMeta(ctx)
	require.True(t, ok)
	require.Equal(t, "request_header", meta.KeySourceType)
	require.Equal(t, "X-Affinity-Key", meta.KeySourceKey)
	require.Equal(t, buildChannelAffinityKeyHint(affinityValue), meta.KeyHint)
}

func TestClearCurrentChannelAffinityCache(t *testing.T) {
	gin.SetMode(gin.TestMode)

	cacheKeySuffix := fmt.Sprintf("codex cli trace:default:clear-current-%d", time.Now().UnixNano())
	cacheKeyFull := channelAffinityCacheNamespace + ":" + cacheKeySuffix
	cache := getChannelAffinityCache()
	require.NoError(t, cache.SetWithTTL(cacheKeySuffix, 9527, time.Minute))
	t.Cleanup(func() {
		_, _ = cache.DeleteMany([]string{cacheKeySuffix})
	})

	ctx := buildChannelAffinityTemplateContextForTest(channelAffinityMeta{
		CacheKey:   cacheKeyFull,
		TTLSeconds: 60,
		RuleName:   "codex cli trace",
		SkipRetry:  true,
	})
	require.True(t, ShouldSkipRetryAfterChannelAffinityFailure(ctx))

	deleted := ClearCurrentChannelAffinityCache(ctx)
	require.True(t, deleted)
	_, found, err := cache.Get(cacheKeySuffix)
	require.NoError(t, err)
	require.False(t, found)
	require.False(t, ShouldSkipRetryAfterChannelAffinityFailure(ctx))
}

func TestChannelAffinityHitCodexTemplatePassHeadersEffective(t *testing.T) {
	gin.SetMode(gin.TestMode)

	setting := operation_setting.GetChannelAffinitySetting()
	require.NotNil(t, setting)

	var codexRule *operation_setting.ChannelAffinityRule
	for i := range setting.Rules {
		rule := &setting.Rules[i]
		if strings.EqualFold(strings.TrimSpace(rule.Name), "codex cli trace") {
			codexRule = rule
			break
		}
	}
	require.NotNil(t, codexRule)

	affinityValue := fmt.Sprintf("pc-hit-%d", time.Now().UnixNano())
	cacheKeySuffix := buildChannelAffinityCacheKeySuffix(*codexRule, "gpt-5", "default", affinityValue)

	cache := getChannelAffinityCache()
	require.NoError(t, cache.SetWithTTL(cacheKeySuffix, 9527, time.Minute))
	t.Cleanup(func() {
		_, _ = cache.DeleteMany([]string{cacheKeySuffix})
	})

	rec := httptest.NewRecorder()
	ctx, _ := gin.CreateTestContext(rec)
	ctx.Request = httptest.NewRequest(http.MethodPost, "/v1/responses", strings.NewReader(fmt.Sprintf(`{"prompt_cache_key":"%s"}`, affinityValue)))
	ctx.Request.Header.Set("Content-Type", "application/json")

	channelID, found := GetPreferredChannelByAffinity(ctx, "gpt-5", "default")
	require.True(t, found)
	require.Equal(t, 9527, channelID)

	baseOverride := map[string]any{
		"temperature": 0.2,
	}
	mergedOverride, applied := ApplyChannelAffinityOverrideTemplate(ctx, baseOverride)
	require.True(t, applied)
	require.Equal(t, 0.2, mergedOverride["temperature"])

	info := &relaycommon.RelayInfo{
		RequestHeaders: map[string]string{
			"Originator": "Codex CLI",
			"Session_id": "sess-123",
			"User-Agent": "codex-cli-test",
		},
		ChannelMeta: &relaycommon.ChannelMeta{
			ParamOverride: mergedOverride,
			HeadersOverride: map[string]any{
				"X-Static": "legacy-static",
			},
		},
	}

	_, err := relaycommon.ApplyParamOverrideWithRelayInfo([]byte(`{"model":"gpt-5"}`), info)
	require.NoError(t, err)
	require.True(t, info.UseRuntimeHeadersOverride)

	require.Equal(t, "legacy-static", info.RuntimeHeadersOverride["x-static"])
	require.Equal(t, "Codex CLI", info.RuntimeHeadersOverride["originator"])
	require.Equal(t, "sess-123", info.RuntimeHeadersOverride["session_id"])
	require.Equal(t, "codex-cli-test", info.RuntimeHeadersOverride["user-agent"])

	_, exists := info.RuntimeHeadersOverride["x-codex-beta-features"]
	require.False(t, exists)
	_, exists = info.RuntimeHeadersOverride["x-codex-turn-metadata"]
	require.False(t, exists)
}

func TestMidjourneyPolicyAcceptance(t *testing.T) {
	for _, tc := range []struct {
		name       string
		status     int
		code       int
		properties map[string]any
		requestErr error
		accepted   bool
		reason     string
	}{
		{name: "submitted", status: 200, code: 1, accepted: true},
		{name: "existing task", status: 200, code: 21, accepted: true},
		{name: "queued", status: 200, code: 22, accepted: true},
		{name: "HTTP 200 with rejected prompt", status: 200, code: 24, reason: "non_retryable_error"},
		{name: "failed existing task", status: 200, code: 21, properties: map[string]any{"status": "FAILURE"}, reason: "task_accepted"},
		{name: "HTTP failure", status: 502, code: 1, reason: "non_retryable_error"},
		{name: "ambiguous transport failure", status: 502, requestErr: errors.New("connection reset"), reason: "non_retryable_error"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx, _ := gin.CreateTestContext(httptest.NewRecorder())
			ctx.Request = httptest.NewRequest(http.MethodPost, "/mj/submit/imagine", strings.NewReader(`{}`))
			ctx.Set("channel_id", 7)
			state := RequestPolicy(ctx)
			state.BeginAttempt(&model.Channel{Id: 7}, "default")
			response := &dto.MidjourneyResponseWithStatusCode{StatusCode: tc.status, Response: dto.MidjourneyResponse{Code: tc.code, Properties: tc.properties}}
			accepted := RecordMidjourneyPolicyResponse(ctx, response, tc.requestErr)
			assert.Equal(t, tc.accepted, accepted)
			assert.False(t, state.Successful, "acceptance alone must not bind before local processing finishes")
			if accepted {
				MarkRequestPolicySuccess(ctx, nil)
				assert.True(t, state.Successful)
				return
			}
			events := state.Events()
			require.Len(t, events, 3)
			assert.Equal(t, PolicyDecision{Action: "failure", Reason: "upstream_failure", Source: "upstream"}, events[1].Decision)
			assert.Equal(t, tc.status, events[1].Status)
			assert.Equal(t, PolicyDecision{Action: "stop", Reason: tc.reason, Source: "system"}, events[2].Decision, "submissions are never replayed")
		})
	}
}

func TestSessionRulesInheritOrOverrideGlobalDefault(t *testing.T) {
	setting := operation_setting.GetChannelAffinitySetting()
	previous := *setting
	t.Cleanup(func() { *setting = previous })
	for _, globalMode := range []string{"", "off", "prefer", "strict"} {
		for _, tc := range []struct {
			name, mode, expected string
			skipRetry            bool
		}{
			{name: "inherit", mode: "inherit", expected: globalMode},
			{name: "override-strict", mode: "strict", expected: "strict"},
			{name: "override-prefer", mode: "prefer", expected: "prefer", skipRetry: true},
			{name: "override-off", mode: "off", expected: "off", skipRetry: true},
			{name: "legacy-strict", expected: "strict", skipRetry: true},
			{name: "legacy-prefer", expected: "prefer"},
		} {
			t.Run(globalMode+"/"+tc.name, func(t *testing.T) {
				expected := tc.expected
				if expected == "" {
					expected = "prefer"
				}
				source := "session_rule"
				if tc.mode == "inherit" {
					source = "global"
				}
				rule := operation_setting.ChannelAffinityRule{
					Name: tc.name, ModelRegex: []string{"^test-model$"},
					KeySources:  []operation_setting.ChannelAffinityKeySource{{Type: "request_header", Key: "X-Session"}},
					SessionMode: tc.mode, SkipRetryOnFailure: tc.skipRetry,
					ParamOverrideTemplate: map[string]any{"temperature": 0}, IncludeRuleName: true,
				}
				encoded, err := common.Marshal([]operation_setting.ChannelAffinityRule{rule})
				require.NoError(t, err)
				snapshot, err := model.BuildRequestPolicy(map[string]string{"RetryTimes": "2", "channel_affinity_setting.enabled": "true", "channel_affinity_setting.session_mode": globalMode, "channel_affinity_setting.rules": string(encoded)})
				require.NoError(t, err)
				*setting = snapshot.Affinity
				key := t.Name()
				cacheKey := buildChannelAffinityCacheKeySuffix(rule, "test-model", "default", key)
				cache := getChannelAffinityCache()
				require.NoError(t, cache.SetWithTTL(cacheKey, 1, time.Minute))
				t.Cleanup(func() { _, err := cache.DeleteMany([]string{cacheKey}); assert.NoError(t, err) })
				ctx, _ := gin.CreateTestContext(httptest.NewRecorder())
				ctx.Request = httptest.NewRequest(http.MethodPost, "/v1/chat/completions", nil)
				ctx.Request.Header.Set("X-Session", key)
				state := RequestPolicy(ctx)
				channelID, found := GetPreferredChannelByAffinity(ctx, "test-model", "default")
				assert.Equal(t, expected != "off", found)
				if found {
					assert.Equal(t, 1, channelID)
				}
				assert.Equal(t, expected, state.SessionMode)
				assert.Equal(t, source, state.SessionModeSource)
				assert.Equal(t, expected == "strict", ShouldSkipRetryAfterChannelAffinityFailure(ctx))
				decision := DecideRelayRetry(ctx, types.NewOpenAIError(errors.New("upstream"), types.ErrorCodeBadResponseStatusCode, http.StatusTooManyRequests), 2)
				if expected == "strict" {
					assert.Equal(t, PolicyDecision{Action: "stop", Reason: "strict_session", Source: source}, decision)
				} else {
					assert.Equal(t, "retry", decision.Action)
				}
				events := state.Events()
				if expected == "off" {
					require.Len(t, events, 1)
				} else {
					require.Len(t, events, 2)
					assert.Equal(t, "session_binding_found", events[1].Decision.Reason)
				}
				assert.Equal(t, PolicyDecision{Action: "match", Reason: "session_rule_matched", Source: "session_rule"}, events[0].Decision)
				assert.Equal(t, tc.name, events[0].Rule)
				transformed, applied := ApplyChannelAffinityOverrideTemplate(ctx, nil)
				assert.True(t, applied, "session behavior does not disable request transforms")
				assert.EqualValues(t, 0, transformed["temperature"])
				if expected == "off" {
					ctx.Set("channel_id", 9)
					RecordChannelAffinity(ctx, 9)
					cached, found, err := cache.Get(cacheKey)
					require.NoError(t, err)
					assert.True(t, found)
					assert.Equal(t, 1, cached, "off does not refresh session bindings")
					_, err = cache.DeleteMany([]string{cacheKey})
					require.NoError(t, err)
					RecordChannelAffinity(ctx, 9)
					_, found, err = cache.Get(cacheKey)
					require.NoError(t, err)
					assert.False(t, found, "off does not establish session bindings")
				}
			})
		}
	}
}

func TestSchedulerOnlyReplaysPortableTextRequests(t *testing.T) {
	for _, tc := range []struct {
		name, path, body string
		want             bool
	}{
		{"chat with full context", "/v1/chat/completions", `{"messages":[{"role":"user","content":"hello"}]}`, true},
		{"responses with full input", "/v1/responses", `{"input":"hello"}`, true},
		{"client function tool", "/v1/responses", `{"input":"hello","tools":[{"type":"function","name":"lookup"}]}`, true},
		{"function schema field is not upstream state", "/v1/responses", `{"input":"hello","tools":[{"type":"function","name":"lookup","parameters":{"type":"object","properties":{"conversation":{"type":"string"}}}}]}`, true},
		{"empty upstream collections", "/v1/responses", `{"input":"hello","vector_store_ids":[]}`, true},
		{"previous response reference", "/v1/responses", `{"input":"hello","previous_response_id":"resp_1"}`, false},
		{"nested file reference", "/v1/responses", `{"input":[{"content":[{"type":"input_file","file_id":"file_1"}]}]}`, false},
		{"encrypted upstream state", "/v1/responses", `{"input":[{"type":"reasoning","encrypted_content":"encrypted"}]}`, false},
		{"item reference", "/v1/responses", `{"input":[{"type":"item_reference","id":"msg_1"}]}`, false},
		{"hosted tool", "/v1/responses", `{"input":"hello","tools":[{"type":"web_search"}]}`, true},
		{"background task", "/v1/responses", `{"input":"hello","background":true}`, false},
		{"invalid json", "/v1/responses", `{`, false},
	} {
		t.Run(tc.name, func(t *testing.T) { assert.Equal(t, tc.want, schedulerBodyReplayable([]byte(tc.body), tc.path)) })
	}
}

func TestSchedulerRetryNeverReplaysCommittedOrStatefulRequests(t *testing.T) {
	upstream := types.NewOpenAIError(errors.New("upstream unavailable"), types.ErrorCodeBadResponseStatusCode, 503)
	for _, tc := range []struct {
		name                          string
		portable, committed, canceled bool
		remaining                     int
		want                          string
	}{
		{"portable retry", true, false, false, 1, "transient_upstream_failure"},
		{"response already started", true, true, false, 1, "response_already_committed"},
		{"client canceled", true, false, true, 1, "request_context_done"},
		{"state reference", false, false, false, 1, "stateful_request"},
		{"exhausted", true, false, false, 0, "attempt_budget_exhausted"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c, _ := gin.CreateTestContext(httptest.NewRecorder())
			c.Request = httptest.NewRequest(http.MethodPost, "/v1/responses", nil)
			c.Set(schedulerRequestContextKey, &schedulerRequestState{enabled: true, supported: true, replayable: tc.portable})
			if tc.committed {
				c.Writer.WriteHeaderNow()
			}
			if tc.canceled {
				ctx, cancel := context.WithCancel(c.Request.Context())
				cancel()
				c.Request = c.Request.WithContext(ctx)
			}
			decision := DecideRelayRetry(c, upstream, tc.remaining)
			assert.Equal(t, tc.want, decision.Reason)
			assert.Equal(t, tc.portable && !tc.committed && !tc.canceled && tc.remaining > 0, decision.Action == "retry")
			assert.LessOrEqual(t, ScheduledAttemptLimit(c), 3)
		})
	}
}

func TestSchedulerRelaxesOnlyLegacyPortableSessionRules(t *testing.T) {
	setting := operation_setting.GetChannelAffinitySetting()
	previous := *setting
	t.Cleanup(func() { *setting = previous })
	for _, tc := range []struct {
		name, mode string
		portable   bool
		want       string
	}{
		{"legacy portable", "", true, "prefer"},
		{"legacy stateful", "", false, "strict"},
		{"explicit strict", "strict", true, "strict"},
		{"explicit prefer", "prefer", true, "prefer"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			*setting = operation_setting.ChannelAffinitySetting{Enabled: true, DefaultTTLSeconds: 60, Rules: []operation_setting.ChannelAffinityRule{{Name: t.Name(), ModelRegex: []string{".*"}, SessionMode: tc.mode, SkipRetryOnFailure: true, IncludeRuleName: true, KeySources: []operation_setting.ChannelAffinityKeySource{{Type: "request_header", Key: "X-Session"}}}}}
			c, _ := gin.CreateTestContext(httptest.NewRecorder())
			c.Request = httptest.NewRequest(http.MethodPost, "/v1/responses", nil)
			c.Request.Header.Set("X-Session", t.Name())
			c.Set(schedulerRequestContextKey, &schedulerRequestState{enabled: true, supported: true, replayable: tc.portable})
			GetPreferredChannelByAffinity(c, "test-model", "default")
			assert.Equal(t, tc.want, RequestPolicy(c).SessionMode)
			assert.Equal(t, tc.want == "strict", ShouldSkipRetryAfterChannelAffinityFailure(c))
		})
	}
}

func TestSchedulerUsageIncludesAllInputTokensOnce(t *testing.T) {
	for _, tc := range []struct {
		name, semantic, rateMode           string
		prompt, cached, created, wantInput int
	}{
		{"OpenAI includes cached and written input", "openai", cacheTokenRateModeCachedOverPrompt, 1000, 800, 100, 1000},
		{"Anthropic separates uncached read and write", "anthropic", cacheTokenRateModeCachedOverPromptPlusCached, 100, 400, 500, 1000},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c, _ := gin.CreateTestContext(httptest.NewRecorder())
			state := &schedulerRequestState{supported: true, attemptActive: true}
			c.Set(schedulerRequestContextKey, state)
			ObserveChannelAffinityUsageCacheFromContext(c, &kitdto.Usage{PromptTokens: tc.prompt, UsageSemantic: tc.semantic, PromptTokensDetails: kitdto.InputTokenDetails{CachedTokens: tc.cached, CachedCreationTokens: tc.created}}, tc.rateMode)
			assert.EqualValues(t, tc.wantInput, state.inputTokens, "usage is observed even without an affinity rule")
			assert.EqualValues(t, tc.cached, state.cacheTokens)
		})
	}
}

func TestSchedulerAttemptOutcomeReleasesLeaseAndCountsStreamFailure(t *testing.T) {
	previous := channelSchedulerEngine
	t.Cleanup(func() { channelSchedulerEngine = previous })
	for _, tc := range []struct {
		name             string
		failed, canceled bool
	}{
		{"completed", false, false}, {"HTTP 200 stream failure", true, false}, {"client cancellation", false, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			engine := channelscheduler.New(t.TempDir() + "/state.json")
			engine.Sync([]channelscheduler.Channel{{ID: 1, Status: 1, Name: "fixture"}})
			channelSchedulerEngine = engine
			lease, _ := engine.Acquire(1, "test-model", false)
			require.NotNil(t, lease)
			c, _ := gin.CreateTestContext(httptest.NewRecorder())
			c.Request = httptest.NewRequest(http.MethodPost, "/v1/responses", nil)
			state := &schedulerRequestState{supported: true, excluded: make(map[int]bool), lease: lease}
			c.Set(schedulerRequestContextKey, state)
			BeginScheduledAttempt(c, 1, "test-model")
			info := &relaycommon.RelayInfo{IsStream: true, StreamStatus: relaycommon.NewStreamStatus()}
			if tc.failed {
				info.StreamStatus.MarkFailed("server_error", "server_error", 500)
			} else {
				info.StreamStatus.MarkCompleted()
			}
			info.StreamStatus.SetEndReason(relaycommon.StreamEndReasonDone, nil)
			if tc.canceled {
				info.StreamStatus = relaycommon.NewStreamStatus()
				ctx, cancel := context.WithCancel(c.Request.Context())
				cancel()
				c.Request = c.Request.WithContext(ctx)
			}
			FinishScheduledAttempt(c, info, nil)
			FinishScheduledAttempt(c, info, nil)
			ReleaseScheduledRequest(c)
			snapshot := engine.Snapshot()
			assert.Zero(t, snapshot.Summary.InFlight)
			if tc.canceled {
				assert.Zero(t, snapshot.Summary.Requests)
			} else {
				assert.EqualValues(t, 1, snapshot.Summary.Requests)
			}
			if tc.failed {
				assert.EqualValues(t, 1, snapshot.Summary.Failures)
				assert.True(t, state.excluded[1])
			}
			if !tc.failed && !tc.canceled {
				assert.EqualValues(t, 1, snapshot.Summary.Successes)
			}
		})
	}
}

func TestSchedulerFirstEventTimeoutRestoresParentContext(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		c, _ := gin.CreateTestContext(httptest.NewRecorder())
		c.Request = httptest.NewRequest(http.MethodPost, "/v1/responses", strings.NewReader(`{"input":"hello","stream":true}`))
		parent := c.Request.Context()
		c.Set(schedulerRequestContextKey, &schedulerRequestState{enabled: true, supported: true, replayable: true})
		finish := StartScheduledFirstEventWatch(c, &relaycommon.RelayInfo{IsStream: true, OriginModelName: "test-model"})
		time.Sleep(time.Duration(ChannelSchedulerFirstEventTimeoutSeconds()) * time.Second)
		synctest.Wait()
		require.Error(t, c.Request.Context().Err())
		err := FinalizeScheduledUpstream(c, types.NewError(context.Canceled, types.ErrorCodeDoRequestFailed))
		require.NotNil(t, err)
		assert.Equal(t, SchedulerFirstEventTimeoutCode, err.GetErrorCode())
		assert.ErrorIs(t, err, context.DeadlineExceeded)
		assert.Equal(t, parent, c.Request.Context())
		assert.NoError(t, c.Request.Context().Err())
		assert.Equal(t, "retry", DecideRelayRetry(c, err, 1).Action)
		assert.Equal(t, "stop", DecideRelayRetry(c, err, 0).Action)
		assert.NotPanics(t, func() { finish(nil) }, "deferred cleanup is idempotent")
	})
}

func TestSchedulerOldAttemptDoesNotUpdateReplacementCredential(t *testing.T) {
	previous := channelSchedulerEngine
	t.Cleanup(func() { channelSchedulerEngine = previous })
	engine := channelscheduler.New(t.TempDir() + "/state.json")
	engine.Sync([]channelscheduler.Channel{{ID: 1, Status: 1, Name: "fixture", Identity: "old-credential"}})
	channelSchedulerEngine = engine
	lease, _ := engine.Acquire(1, "test-model", false)
	require.NotNil(t, lease)
	c, _ := gin.CreateTestContext(httptest.NewRecorder())
	c.Request = httptest.NewRequest(http.MethodPost, "/v1/responses", nil)
	c.Set(schedulerRequestContextKey, &schedulerRequestState{supported: true, excluded: make(map[int]bool), lease: lease})
	BeginScheduledAttempt(c, 1, "test-model")
	engine.Sync([]channelscheduler.Channel{{ID: 1, Status: 1, Name: "fixture", Identity: "new-credential"}})
	FinishScheduledAttempt(c, &relaycommon.RelayInfo{}, types.NewOpenAIError(errors.New("old upstream failed"), types.ErrorCodeBadResponseStatusCode, 500))
	snapshot := engine.Snapshot()
	assert.Zero(t, snapshot.Summary.Requests, "an old in-flight attempt must not poison the replacement credential")
	assert.Zero(t, snapshot.Summary.InFlight, "the old lease still releases its reservation")
}

func TestSchedulerCacheMetricsExcludeEstimatedInputWithoutChangingUsage(t *testing.T) {
	previous := channelSchedulerEngine
	t.Cleanup(func() { channelSchedulerEngine = previous })
	engine := channelscheduler.New(t.TempDir() + "/state.json")
	engine.Sync([]channelscheduler.Channel{{ID: 1, Status: 1, Name: "fixture"}})
	channelSchedulerEngine = engine
	c, _ := gin.CreateTestContext(httptest.NewRecorder())
	c.Request = httptest.NewRequest(http.MethodPost, "/v1/responses", nil)
	c.Set(schedulerRequestContextKey, &schedulerRequestState{supported: true, excluded: make(map[int]bool)})
	BeginScheduledAttempt(c, 1, "test-model")
	info := &relaycommon.RelayInfo{IsStream: true, StreamStatus: relaycommon.NewStreamStatus()}
	info.SetEstimatePromptTokens(9)
	accumulator := NewResponsesUsageAccumulator(info)
	accumulator.Observe(&kitdto.ResponsesStreamResponse{Type: "response.output_text.delta", Delta: "hello"}, nil)
	usage := accumulator.Finish()
	require.Equal(t, 9, usage.PromptTokens, "existing billing estimate remains unchanged")
	require.True(t, info.PerformanceInputTokensEstimated)
	ObserveChannelAffinityUsageCacheFromContext(c, usage, cacheTokenRateModeCachedOverPrompt)
	info.StreamStatus.MarkCompleted()
	info.StreamStatus.SetEndReason(relaycommon.StreamEndReasonDone, nil)
	FinishScheduledAttempt(c, info, nil)
	assert.Zero(t, engine.Snapshot().Summary.InputTokens, "estimated input is not measured cache-rate evidence")

	BeginScheduledAttempt(c, 1, "test-model")
	ResponseText2Usage(c, "hello", "test-model", 9)
	ObserveChannelAffinityUsageCacheFromContext(c, &kitdto.Usage{PromptTokens: 9}, cacheTokenRateModeCachedOverPrompt)
	FinishScheduledAttempt(c, &relaycommon.RelayInfo{}, nil)
	assert.Zero(t, engine.Snapshot().Summary.InputTokens, "local token counts must also be excluded")

	BeginScheduledAttempt(c, 1, "test-model")
	ObserveChannelAffinityUsageCacheFromContext(c, &kitdto.Usage{PromptTokens: 100, PromptTokensDetails: kitdto.InputTokenDetails{CachedTokens: 85}}, cacheTokenRateModeCachedOverPrompt)
	FinishScheduledAttempt(c, &relaycommon.RelayInfo{}, nil)
	snapshot := engine.Snapshot()
	assert.EqualValues(t, 3, snapshot.Summary.Requests, "health samples survive missing measured input usage")
	assert.EqualValues(t, 100, snapshot.Summary.InputTokens)
	assert.EqualValues(t, 85, snapshot.Summary.CacheReadTokens)
	assert.Equal(t, 0.85, snapshot.Summary.CacheTokenRate)
}

func TestAffinityNamespacesAndFinalStreamOutcome(t *testing.T) {
	setting := operation_setting.GetChannelAffinitySetting()
	previous := *setting
	t.Cleanup(func() { *setting = previous })
	*setting = operation_setting.ChannelAffinitySetting{Enabled: true, SwitchOnSuccess: true, DefaultTTLSeconds: 60, Rules: []operation_setting.ChannelAffinityRule{{Name: "tenant-fixture", ModelRegex: []string{".*"}, SessionMode: "prefer", IncludeRuleName: true, KeySources: []operation_setting.ChannelAffinityKeySource{{Type: "request_header", Key: "X-Session"}}}}}
	contexts := make([]*gin.Context, 3)
	for i, userID := range []int{101, 202, 101} {
		c, _ := gin.CreateTestContext(httptest.NewRecorder())
		c.Request = httptest.NewRequest(http.MethodPost, "/v1/responses", nil)
		c.Request.Header.Set("X-Session", t.Name())
		common.SetContextKey(c, constant.ContextKeyUserId, userID)
		common.SetContextKey(c, constant.ContextKeyTokenId, 1)
		contexts[i] = c
	}
	_, found := GetPreferredChannelByAffinity(contexts[0], "test-model", "default")
	require.False(t, found)
	RecordChannelAffinity(contexts[0], 17)
	t.Cleanup(func() { ClearCurrentChannelAffinityCache(contexts[0]) })
	_, found = GetPreferredChannelByAffinity(contexts[1], "test-model", "default")
	assert.False(t, found, "another authenticated tenant cannot reuse the same session binding")
	channel, found := GetPreferredChannelByAffinity(contexts[2], "test-model", "default")
	assert.True(t, found)
	assert.Equal(t, 17, channel)
	RecordRelayAffinityOutcome(contexts[2], false)
	assert.False(t, ShouldRecordChannelAffinity(contexts[2]), "HTTP 200 with a failed stream must not refresh affinity")
	RecordRelayAffinityOutcome(contexts[2], true)
	assert.True(t, ShouldRecordChannelAffinity(contexts[2]))
}

func TestResponseDeliveryOwnerUsesWinningChannelWithAffinityDisabled(t *testing.T) {
	setting := operation_setting.GetChannelAffinitySetting()
	previous := *setting
	*setting = operation_setting.ChannelAffinitySetting{Enabled: false}
	t.Cleanup(func() { *setting = previous })
	c, _ := gin.CreateTestContext(httptest.NewRecorder())
	c.Request = httptest.NewRequest(http.MethodPost, "/v1/responses", nil)
	c.Set("channel_id", 29)
	c.Set(StateOwnerResponseContextKey, t.Name())
	c.Set(schedulerRequestContextKey, &schedulerRequestState{modelName: "test-model"})
	RequestPolicy(c).SelectedGroup = "default"
	RecordChannelAffinity(c, 17)
	next, _ := gin.CreateTestContext(httptest.NewRecorder())
	next.Request = httptest.NewRequest(http.MethodPost, "/v1/responses", strings.NewReader(`{"input":"continue","previous_response_id":"`+t.Name()+`"}`))
	channel, found := GetPreferredChannelByAffinity(next, "test-model", "default")
	require.True(t, found)
	assert.Equal(t, 29, channel, "private state follows the successful producer")
}

func TestScheduledInitialPlacementIndependentOfRetrySafety(t *testing.T) {
	db, err := gorm.Open(sqlite.Open(filepath.Join(t.TempDir(), "initial-routing.db")), &gorm.Config{})
	require.NoError(t, err)
	previousDB, previousEngine, previousCache := model.DB, channelSchedulerEngine, common.MemoryCacheEnabled
	previousLog, previousMaster := model.LOG_DB, common.IsMasterNode
	previousDBType, previousLogType := common.MainDatabaseType(), common.LogDatabaseType()
	t.Setenv("LOG_SQL_DSN", "")
	setting := operation_setting.GetChannelAffinitySetting()
	previousSetting := *setting
	model.DB = db
	common.MemoryCacheEnabled = false
	*setting = operation_setting.ChannelAffinitySetting{}
	common.SetMainDatabaseType(common.DatabaseTypeSQLite)
	common.IsMasterNode = false
	require.NoError(t, model.InitLogDB())
	common.IsMasterNode = previousMaster
	channelSchedulerEngine = channelscheduler.New(filepath.Join(t.TempDir(), "scheduler.json"))
	t.Setenv("CHANNEL_SCHEDULER_PRICE_PATH", filepath.Join(t.TempDir(), "absent-price.json"))
	t.Cleanup(func() {
		model.DB = previousDB
		channelSchedulerEngine = previousEngine
		common.MemoryCacheEnabled = previousCache
		*setting = previousSetting
		common.SetDatabaseTypes(previousDBType, previousLogType)
		common.IsMasterNode = false
		_ = model.InitLogDB()
		model.LOG_DB = previousLog
		common.IsMasterNode = previousMaster
		common.SetLogDatabaseType(previousLogType)
		sqlDB, _ := db.DB()
		_ = sqlDB.Close()
	})
	require.NoError(t, db.AutoMigrate(&model.Channel{}, &model.Ability{}))
	for _, fixture := range []struct {
		id       int
		rate     float64
		priority int64
	}{{1, .135, 98}, {8, .10, 90}} {
		ch := model.Channel{Id: fixture.id, Type: constant.ChannelTypeOpenAI, Status: common.ChannelStatusEnabled, Name: fmt.Sprintf("channel-%d", fixture.id), Key: "test-only", Models: "test-model", Group: "default", Priority: common.GetPointer(fixture.priority), Weight: common.GetPointer(uint(1))}
		require.NoError(t, db.Create(&ch).Error)
		require.NoError(t, ch.AddAbilities(db))
	}
	require.NoError(t, RefreshChannelScheduler())
	_, err = channelSchedulerEngine.SetConfig(channelscheduler.Config{Mode: "auto", PeakRecoveryIntervalMinutes: 30})
	require.NoError(t, err)
	for id, rate := range map[int]float64{1: .135, 8: .1} {
		_, err = channelSchedulerEngine.SetPolicy(id, channelscheduler.Policy{Mode: "auto", ManualRate: common.GetPointer(rate)}, "")
		require.NoError(t, err)
	}
	for _, tc := range []struct {
		name, body, sessionMode string
		wantReason              string
		wantReplay              bool
	}{
		{"portable", `{"input":"hello"}`, "", "portable_request", true},
		{"hosted tool first allocation", `{"input":"hello","tools":[{"type":"web_search"}]}`, "", "portable_request", true},
		{"background first allocation", `{"input":"hello","background":true}`, "", "background_request", false},
		{"strict new session", `{"input":"hello"}`, "strict", "strict_session", false},
		{"strict opaque context retains input cause", `{"input":[{"type":"reasoning","encrypted_content":"fixture-private"}]}`, "strict", "strict_session", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c, _ := gin.CreateTestContext(httptest.NewRecorder())
			c.Request = httptest.NewRequest(http.MethodPost, "/v1/responses", strings.NewReader(tc.body))
			RequestPolicy(c).SessionMode = tc.sessionMode
			selected, group, selectErr := SelectChannelForRequest(c, "test-model", &RetryParam{Ctx: c, TokenGroup: "default", ModelName: "test-model"})
			require.Nil(t, selectErr)
			require.NotNil(t, selected)
			assert.Equal(t, 8, selected.Id, "native priority cannot override economic first placement")
			assert.Equal(t, "default", group)
			events := RequestPolicy(c).Events()
			require.NotEmpty(t, events)
			trace := events[len(events)-1].Routing
			require.NotNil(t, trace)
			assert.Equal(t, tc.wantReason, trace.ReplayReason)
			inputReplayable, inputReason, ownership := schedulerBodyRoutingPolicy([]byte(tc.body), "/v1/responses")
			assert.Equal(t, inputReplayable, trace.InputReplayable)
			assert.Equal(t, inputReason, trace.InputReplayReason)
			assert.Equal(t, ownership, trace.OwnershipReason)
			assert.Equal(t, tc.sessionMode, trace.SessionMode)
			assert.Equal(t, tc.wantReplay, trace.Replayable)
			assert.Equal(t, "economic", trace.SelectionSource)
			ReleaseScheduledRequest(c)
		})
	}
	c, _ := gin.CreateTestContext(httptest.NewRecorder())
	_, err = channelSchedulerEngine.PatchSettings(channelscheduler.ConfigPatch{HighCachePool: &channelscheduler.HighCachePoolConfig{ChannelIDs: []int{1}, ProbabilityPercent: 100, Selection: "effective_cost"}})
	require.NoError(t, err)
	t.Run("high cache applies only to first allocation", func(t *testing.T) {
		fresh, _ := gin.CreateTestContext(httptest.NewRecorder())
		fresh.Request = httptest.NewRequest(http.MethodPost, "/v1/responses", strings.NewReader(`{"input":"hello"}`))
		selected, _, selectErr := SelectChannelForRequest(fresh, "test-model", &RetryParam{Ctx: fresh, TokenGroup: "default", ModelName: "test-model"})
		require.Nil(t, selectErr)
		require.NotNil(t, selected)
		assert.Equal(t, 1, selected.Id)
		events := RequestPolicy(fresh).Events()
		assert.Equal(t, "high_cache_pool", events[len(events)-1].Routing.SelectionSource)
		ReleaseScheduledRequest(fresh)
		selected, _, selectErr = selectScheduledRequestChannel(fresh, &RetryParam{Ctx: fresh, TokenGroup: "default", ModelName: "test-model", Retry: common.GetPointer(1)})
		require.Nil(t, selectErr)
		require.NotNil(t, selected)
		assert.Equal(t, 8, selected.Id, "fallback still follows the original route")
		ReleaseScheduledRequest(fresh)
	})
	c.Request = httptest.NewRequest(http.MethodPost, "/v1/responses", strings.NewReader(`{"input":"next","previous_response_id":"resp-private"}`))
	selected, _, selectErr := SelectChannelForRequest(c, "test-model", &RetryParam{Ctx: c, TokenGroup: "default", ModelName: "test-model"})
	require.Nil(t, selectErr)
	require.NotNil(t, selected)
	assert.Equal(t, 8, selected.Id)
	assert.False(t, ScheduledRequestReplayable(c))
	storage, storageErr := common.GetBodyStorage(c)
	require.NoError(t, storageErr)
	preserved, storageErr := storage.Bytes()
	require.NoError(t, storageErr)
	assert.Contains(t, string(preserved), "resp-private")
	ReleaseScheduledRequest(c)
	encoded, err := common.Marshal(RequestPolicy(c).Events())
	require.NoError(t, err)
	assert.NotContains(t, string(encoded), "resp-private")
	selected, group, selectErr := SelectChannelForRequest(c, "test-model", &RetryParam{Ctx: c, TokenGroup: "default", ModelName: "test-model"})
	require.Nil(t, selectErr)
	require.NotNil(t, selected)
	assert.Equal(t, 8, selected.Id)
	assert.Equal(t, "default", group)
	ReleaseScheduledRequest(c)
	for range 3 {
		channelSchedulerEngine.Observe(channelscheduler.AttemptSample{ChannelID: 8, Model: "test-model", Group: "default"})
	}
	pinned, _ := gin.CreateTestContext(httptest.NewRecorder())
	pinned.Request = httptest.NewRequest(http.MethodPost, "/v1/responses", strings.NewReader(`{"input":"new session"}`))
	GetChannelConstraints(pinned).AddPin(dto.ChannelPin{ChannelId: 8, Source: dto.PinSourceToken})
	selected, _, selectErr = SelectChannelForRequest(pinned, "test-model", &RetryParam{Ctx: pinned, TokenGroup: "default", ModelName: "test-model"})
	require.NotNil(t, selectErr)
	assert.Equal(t, "scheduler_pinned_channel_unavailable", selectErr.Message)
	assert.Nil(t, selected)
	// A real strict binding drains through the circuit and never changes owner.
	rule := operation_setting.ChannelAffinityRule{Name: t.Name(), ModelRegex: []string{"^test-model$"}, SessionMode: "strict", IncludeRuleName: true, KeySources: []operation_setting.ChannelAffinityKeySource{{Type: "request_header", Key: "X-Session"}}}
	*setting = operation_setting.ChannelAffinitySetting{Enabled: true, DefaultTTLSeconds: 60, Rules: []operation_setting.ChannelAffinityRule{rule}}
	key := buildChannelAffinityCacheKeySuffix(rule, "test-model", "default", "bound")
	require.NoError(t, getChannelAffinityCache().SetWithTTL(key, 8, time.Minute))
	t.Cleanup(func() { _, _ = getChannelAffinityCache().DeleteMany([]string{key}) })
	bound, _ := gin.CreateTestContext(httptest.NewRecorder())
	bound.Request = httptest.NewRequest(http.MethodPost, "/v1/responses", strings.NewReader(`{"input":"next"}`))
	bound.Request.Header.Set("X-Session", "bound")
	selected, _, selectErr = SelectChannelForRequest(bound, "test-model", &RetryParam{Ctx: bound, TokenGroup: "default", ModelName: "test-model"})
	require.Nil(t, selectErr)
	require.NotNil(t, selected)
	assert.Equal(t, 1, selected.Id, "portable strict affinity moves to a healthy provider after its owner opens")
	ReleaseScheduledRequest(bound)
}

func TestSchedulerPreservesOpaqueAndBusinessContext(t *testing.T) {
	for _, body := range []string{
		`{"input":[{"type":"reasoning","encrypted_content":"opaque"},{"role":"user","content":"continue"}]}`,
		`{"input":[{"type":"compaction","encrypted_content":"opaque"}],"tools":[{"type":"function","name":"lookup","parameters":{"type":"object","properties":{"file_id":{"type":"string"}},"required":["file_id"]}}],"metadata":{"conversation":"business"}}`,
	} {
		replay, reason, owner := schedulerBodyRoutingPolicy([]byte(body), "/v1/responses")
		assert.False(t, replay)
		assert.Equal(t, "opaque_context_request", reason)
		assert.Empty(t, owner)
		var request kitdto.OpenAIResponsesRequest
		require.NoError(t, common.Unmarshal([]byte(body), &request))
		out, err := common.Marshal(request)
		require.NoError(t, err)
		assert.Contains(t, string(out), `"encrypted_content":"opaque"`)
		if strings.Contains(body, "business") {
			assert.Contains(t, string(out), `"conversation":"business"`)
			assert.Contains(t, string(out), `"file_id":{"type":"string"}`)
		}
	}
}

func TestCacheHeaderOnlySessionMetadata(t *testing.T) {
	savedSettings := *operation_setting.GetChannelAffinitySetting()
	savedSettings.Rules = append([]operation_setting.ChannelAffinityRule(nil), savedSettings.Rules...)
	installConversationRecoveryTest(t)
	responseOwnerTestStore(t)
	*operation_setting.GetChannelAffinitySetting() = savedSettings
	cfg := operation_setting.GetChannelAffinitySetting()
	cfg.Enabled = true
	for i := range cfg.Rules {
		if cfg.Rules[i].Name == "codex cli trace" {
			cfg.Rules[i].ModelRegex = []string{"^test-model$"}
		}
	}
	c := conversationRecoveryContextTest(t, `{"model":"test-model","input":"portable request without cache key","stream":false}`, 7)
	c.Request.Header.Set("Session_id", "synthetic-session")
	c.Request.Header.Set("Session-Id", "synthetic-session")
	c.Request.Header.Set("Thread_id", "synthetic-thread")
	require.Nil(t, PrepareConversationRecovery(c, "test-model", "default"))
	id, found := GetPreferredChannelByAffinity(c, "test-model", "default")
	_, meta := getChannelAffinityMeta(c)
	_, applied := ApplyChannelAffinityOverrideTemplate(c, nil)
	t.Logf("CACHE_HEADER_ONLY_AUDIT channel=%d found=%t session_metadata=%t header_template=%t", id, found, meta, applied)
	assert.False(t, found)
	assert.True(t, meta)
	assert.True(t, applied)
}

func TestCacheAuditOwnerTemplatePreservation(t *testing.T) {
	for _, knownOwner := range []bool{false, true} {
		t.Run(fmt.Sprintf("known_owner_%t", knownOwner), func(t *testing.T) {
			savedSettings := *operation_setting.GetChannelAffinitySetting()
			savedSettings.Rules = append([]operation_setting.ChannelAffinityRule(nil), savedSettings.Rules...)
			db := setupChannelSelectAutoGroupsTest(t)
			common.MemoryCacheEnabled = false
			installConversationRecoveryTest(t)
			owners := responseOwnerTestStore(t)
			*operation_setting.GetChannelAffinitySetting() = savedSettings
			t.Setenv("CHANNEL_SCHEDULER_PRICE_PATH", t.TempDir()+"/absent.json")
			createChannelSelectAutoGroupsChannel(t, db, 2, "default", "test-model")
			require.NoError(t, RefreshChannelScheduler())
			cfg := operation_setting.GetChannelAffinitySetting()
			cfg.Enabled = true
			for i := range cfg.Rules {
				if cfg.Rules[i].Name == "codex cli trace" {
					cfg.Rules[i].ModelRegex = []string{"^test-model$"}
				}
			}
			body := fmt.Sprintf(`{"model":"test-model","prompt_cache_key":"audit-%t","input":[{"type":"reasoning","encrypted_content":"audit-private"},{"role":"user","content":"continue"}],"stream":true}`, knownOwner)
			c := conversationRecoveryContextTest(t, body, 7)
			c.Request.Header.Set("Session_id", "synthetic-session")
			c.Request.Header.Set("Thread_id", "synthetic-thread")
			c.Request.Header.Set("User-Agent", "codex-cli-test")
			if knownOwner {
				identity, _ := responseStateCurrentChannelIdentity(2)
				marker := responseInputStateMarkers(c)[0]
				owners.remember([]string{responseStateScopedKey(c, "test-model", "default", marker)}, 2, time.Hour, identity)
			}
			require.Nil(t, PrepareConversationRecovery(c, "test-model", "default"))
			_, _ = GetPreferredChannelByAffinity(c, "test-model", "default")
			meta, ok := getChannelAffinityMeta(c)
			require.True(t, ok)
			overrides, applied := ApplyChannelAffinityOverrideTemplate(c, nil)
			info := &relaycommon.RelayInfo{RequestHeaders: map[string]string{"Session_id": "synthetic-session", "Thread_id": "synthetic-thread", "User-Agent": "codex-cli-test"}, ChannelMeta: &relaycommon.ChannelMeta{ParamOverride: overrides}}
			actual, err := relaycommon.ApplyParamOverrideWithRelayInfo([]byte(body), info)
			require.NoError(t, err)
			hasSession := info.RuntimeHeadersOverride["session_id"] == "synthetic-session"
			hasThread := info.RuntimeHeadersOverride["thread_id"] == "synthetic-thread"
			t.Logf("CACHE_HEADER_AUDIT known_owner=%t rule=%s fingerprint_present=%t template_applied=%t session_header=%t thread_header=%t prompt_cache_key_preserved=%t", knownOwner, meta.RuleName, meta.KeyFingerprint != "", applied, hasSession, hasThread, strings.Contains(string(actual), "prompt_cache_key"))
			assert.True(t, applied)
			assert.True(t, hasSession)
			assert.True(t, hasThread)
			assert.Contains(t, string(actual), "prompt_cache_key")
		})
	}
}

func TestAffinityRevisionRejectsLateCompletions(t *testing.T) {
	for _, useRedis := range []bool{false, true} {
		t.Run(fmt.Sprintf("redis=%v", useRedis), func(t *testing.T) {
			old, enabled := common.RDB, common.RedisEnabled
			t.Cleanup(func() { common.RDB, common.RedisEnabled = old, enabled })
			common.RedisEnabled, common.RDB = useRedis, nil
			if useRedis {
				server := miniredis.RunT(t)
				client := redis.NewClient(&redis.Options{Addr: server.Addr()})
				t.Cleanup(func() { _ = client.Close() })
				common.RDB = client
			}
			cache := &affinityStore{
				HybridCache: cachex.NewHybridCache[int](cachex.HybridCacheConfig[int]{
					Namespace: cachex.Namespace("fixture"), Redis: common.RDB, RedisCodec: cachex.IntCodec{},
				}),
				redis: common.RDB, versions: hot.NewHotCache[string, string](hot.LRU, 8).Build(),
			}
			const key = "synthetic-session"
			require.NoError(t, cache.SetWithTTL(key, 1, time.Minute))
			first, err := cache.snapshot(key)
			require.NoError(t, err)
			require.Equal(t, 1, first.channel, "v1 unversioned bindings remain readable")
			second, applied, err := cache.replace(key, first, 2, time.Minute)
			require.NoError(t, err)
			require.True(t, applied)
			third, applied, err := cache.replace(key, second, 1, time.Minute)
			require.NoError(t, err)
			require.True(t, applied)
			for _, stale := range []int{3, 0} {
				_, applied, err := cache.replace(key, first, stale, time.Minute)
				require.NoError(t, err)
				assert.False(t, applied, "a late request cannot rebind or clear the newer A->B->A")
			}
			final, err := cache.snapshot(key)
			require.NoError(t, err)
			assert.Equal(t, third.channel, final.channel)
			assert.Equal(t, third.version, final.version)
			assert.Equal(t, third.remote, final.remote)
			if useRedis {
				empty, err := cache.snapshot("new-session")
				require.NoError(t, err)
				common.RedisEnabled = false
				_, applied, err = cache.replace("new-session", empty, 1, time.Minute)
				require.Error(t, err)
				assert.False(t, applied, "a Redis miss cannot write a local owner after a backend switch")
			}
		})
	}
}

func TestAffinityRevisionWithClusterClient(t *testing.T) {
	firstNode := miniredis.RunT(t)
	secondNode := miniredis.RunT(t)
	client := redis.NewClusterClient(&redis.ClusterOptions{
		Addrs: []string{firstNode.Addr(), secondNode.Addr()},
		ClusterSlots: func(context.Context) ([]redis.ClusterSlot, error) {
			return []redis.ClusterSlot{
				{Start: 0, End: 8191, Nodes: []redis.ClusterNode{{Addr: firstNode.Addr()}}},
				{Start: 8192, End: 16383, Nodes: []redis.ClusterNode{{Addr: secondNode.Addr()}}},
			}, nil
		},
	})
	require.NoError(t, client.Ping(context.Background()).Err())
	t.Cleanup(func() { _ = client.Close() })
	previousClient, previousEnabled := common.RDB, common.RedisEnabled
	common.RDB, common.RedisEnabled = client, true
	t.Cleanup(func() { common.RDB, common.RedisEnabled = previousClient, previousEnabled })

	cache := &affinityStore{
		HybridCache: cachex.NewHybridCache[int](cachex.HybridCacheConfig[int]{
			Namespace: cachex.Namespace("fixture"), Redis: client, RedisCodec: cachex.IntCodec{},
		}),
		redis: client, versions: hot.NewHotCache[string, string](hot.LRU, 8).Build(),
	}
	const key = "synthetic-cluster-session"
	require.NoError(t, cache.SetWithTTL(key, 1, time.Minute))
	first, err := cache.snapshot(key)
	require.NoError(t, err)
	require.Equal(t, 1, first.channel)
	second, applied, err := cache.replace(key, first, 2, time.Minute)
	require.NoError(t, err)
	require.True(t, applied)
	third, applied, err := cache.replace(key, second, 1, time.Minute)
	require.NoError(t, err)
	require.True(t, applied)
	_, applied, err = cache.replace(key, first, 3, time.Minute)
	require.NoError(t, err)
	assert.False(t, applied, "a delayed A completion must not replace the newer A→B→A state")
	final, err := cache.snapshot(key)
	require.NoError(t, err)
	assert.Equal(t, third.channel, final.channel)
	assert.Equal(t, third.version, final.version)
}

func TestQualityUserTurnBoundaries(t *testing.T) {
	for _, tc := range []struct {
		path, body string
		want       bool
	}{
		{"/v1/responses", `{"input":"new user question"}`, true},
		{"/v1/responses", `{"input":"new user question","input":[{"type":"function_call_output"}]}`, false},
		{"/v1/chat/completions", `{"messages":[{"role":"user","ROLE":"tool","content":"answer"}]}`, false},
		{"/v1/responses", `{"input":[{"role":"user","content":[{"type":"input_text","text":"hello"}]}]}`, true},
		{"/v1/responses", `{"input":[{"role":"user","content":"question"},{"type":"function_call_output","output":"x"}]}`, false},
		{"/v1/responses", `{"input":[{"role":"assistant","content":"answer"}]}`, false},
		{"/v1/messages", `{"messages":[{"role":"user","content":[{"type":"tool_result","text":"x"}]}]}`, false},
		{"/v1/chat/completions", `{"messages":[{"role":"tool","content":"result"}]}`, false},
		{"/v1/chat/completions", `{"messages":[{"role":"user","content":"question"}]}`, true},
		{"/v1/alpha/search", `{"input":"query"}`, false},
	} {
		assert.Equal(t, tc.want, qualityUserTurn(tc.path, []byte(tc.body)), tc.body)
	}
}

func TestQualityMigrationRequiresFreshStopAndDeliveredWinner(t *testing.T) {
	db := setupChannelSelectAutoGroupsTest(t)
	prior := channelSchedulerEngine
	t.Cleanup(func() { channelSchedulerEngine = prior })
	t.Setenv("CHANNEL_SCHEDULER_PRICE_PATH", filepath.Join(t.TempDir(), "absent.json"))
	channelSchedulerEngine = channelscheduler.New(filepath.Join(t.TempDir(), "scheduler.json"))
	_, err := channelSchedulerEngine.SetConfig(channelscheduler.Config{Mode: "auto", PeakRecoveryIntervalMinutes: 30})
	require.NoError(t, err)
	const name = "test-model"
	cfg := pools.Empty(pools.Flagship)
	cfg.Binding = &pools.Binding{TokenID: 7, Group: "default", Generation: 1}
	policy := pools.Defaults(cfg.ID)
	policy.Model = name
	now := time.Now()
	expiry := now.Add(time.Minute)
	view := &poolView{Configs: map[string]pools.Config{}, Catalog: map[int]pools.CatalogEntry{}}
	plan := &pools.Snapshot{Pool: cfg.ID, Model: name, Plan: &pools.Result{}, ValidUntil: expiry.Unix(), Status: "ready", Generation: 1, ShortApplied: true, Revenue: common.GetPointer(int64(100)), Rules: policy.Rules}
	for _, id := range []int{1, 2} {
		createChannelSelectAutoGroupsChannel(t, db, id, "default", name)
		view.Catalog[id] = pools.CatalogEntry{ID: id, Enabled: true, Supported: true, Groups: []string{"default"}, Models: []string{name}, Revision: "rev"}
		member := pools.Member{ID: id, Revision: "rev", Role: "primary"}
		policy.Members = append(policy.Members, member)
		short := &pools.ShortWeight{State: &pools.ShortState{Mode: "live", H: 100}, UntilMS: expiry.UnixMilli()}
		plan.Lanes = append(plan.Lanes, pools.Lane{Member: member, Actual: name, ValidUntil: expiry.Unix(), Share: 1, Short: short, Q: common.GetPointer(100.), Cache: common.GetPointer(95.), Cost: common.GetPointer(int64(80))})
	}
	plan.Lanes[0].Short.State = &pools.ShortState{Mode: "stop"}
	plan.Lanes[0].Share = 0
	cfg.Models[name] = pools.ModelConfig{Mode: pools.Mode{Mode: pools.Active, RolloutBP: 10000}, Current: &policy}
	view.Configs[cfg.ID] = cfg
	model.InitChannelCache()
	require.NoError(t, RefreshChannelScheduler())
	r := newPoolRuntime(db)
	r.moveQuality[cfg.ID], r.shortQuality[cfg.ID], r.operational = true, true, true
	r.now = func() time.Time { return now }
	r.until.Store(expiry.Unix())
	r.ledger = &poolJournal{}
	r.ledger.replayed.Store(true)
	r.view.Store(view)
	r.plans.Store(&poolPlanSet{Plans: map[poolKey]*pools.Snapshot{{cfg.ID, name}: plan}})
	key := "quality-test/" + t.Name()
	cache := getChannelAffinityCache()
	require.NoError(t, cache.SetWithTTL(key, 1, time.Minute))
	t.Cleanup(func() { _, _ = cache.DeleteMany([]string{key}) })
	newTurn := func() *gin.Context {
		c, _ := gin.CreateTestContext(httptest.NewRecorder())
		c.Request = httptest.NewRequest(http.MethodPost, "/v1/chat/completions", strings.NewReader(`{"messages":[{"role":"user","content":"new question"}]}`))
		c.Set(poolContextKey, &poolRequest{runtime: r, model: name, text: true, tenant: VerifiedSubTenant{token: 7, generation: 1, group: "default", pool: cfg.ID, namespace: "synthetic", customer: "00000000"}})
		seen, err := cache.snapshot(key)
		require.NoError(t, err)
		setChannelAffinityContext(c, channelAffinityMeta{CacheKey: key, observed: &seen, TTLSeconds: 60, ModelName: name, UsingGroup: "default"})
		RequestPolicy(c).SessionMode = "prefer"
		t.Cleanup(func() { common.CleanupBodyStorage(c) })
		return c
	}
	c := newTurn()
	r.moveQuality[cfg.ID] = false
	assert.Nil(t, acquireQualityMigration(c, 1, name, "default"))
	r.moveQuality[cfg.ID] = true
	plan.Lanes[0].Short.State.Mode = "ramp"
	assert.Nil(t, acquireQualityMigration(c, 1, name, "default"), "a recovery cancels a pending switch")
	plan.Lanes[0].Short.State.Mode = "stop"
	plan.Lanes[0].Short.Held = true
	assert.Nil(t, acquireQualityMigration(c, 1, name, "default"), "unknown scores never cause a hard move")
	plan.Lanes[0].Short.Held = false
	previous := newTurn()
	winner := acquireQualityMigration(c, 1, name, "default")
	require.NotNil(t, winner)
	require.Equal(t, 2, winner.Id)
	ReleaseScheduledRequest(c)
	p := poolRequestFor(c)
	require.NotNil(t, p.move)
	assert.Zero(t, p.move.Rebound)
	c.Set("channel_id", 2)
	RecordRelayAffinityOutcome(c, false)
	RecordChannelAffinity(c, 1)
	id, _, err := cache.Get(key)
	require.NoError(t, err)
	assert.Equal(t, 1, id)
	assert.Zero(t, p.move.Rebound)
	RecordRelayAffinityOutcome(c, true)
	RecordChannelAffinity(c, 1)
	assert.NotZero(t, p.move.Rebound)
	RecordRelayAffinityOutcome(previous, true)
	RecordChannelAffinity(previous, 1)
	id, _, err = cache.Get(key)
	require.NoError(t, err)
	assert.Equal(t, 2, id)
}

func TestAffinityRedisMigrationAndAdmin(t *testing.T) {
	server := miniredis.RunT(t)
	client := redis.NewClient(&redis.Options{Addr: server.Addr()})
	t.Cleanup(func() { _ = client.Close() })
	previous, enabled, previousCache := common.RDB, common.RedisEnabled, getChannelAffinityCache()
	settings := operation_setting.GetChannelAffinitySetting()
	rules := settings.Rules
	t.Cleanup(func() {
		common.RDB, common.RedisEnabled, channelAffinityCache = previous, enabled, previousCache
		settings.Rules = rules
	})
	settings.Rules = []operation_setting.ChannelAffinityRule{
		{Name: "test", IncludeRuleName: true},
		{Name: "test-other", IncludeRuleName: true},
	}
	common.RDB, common.RedisEnabled = client, true
	cache := &affinityStore{
		HybridCache: cachex.NewHybridCache[int](cachex.HybridCacheConfig[int]{
			Namespace: cachex.Namespace(channelAffinityCacheNamespace), Redis: client, RedisCodec: cachex.IntCodec{},
		}),
		redis: client,
	}
	channelAffinityCache = cache
	ctx := t.Context()

	for _, key := range []string{"test:migrating", "test:upgrading"} {
		require.NoError(t, cache.SetWithTTL(key, 1, time.Hour))
		if key == "test:upgrading" {
			require.NoError(t, client.HSet(ctx, affinityStateKey(cache.FullKey(key)), "channel", 1, "revision", "previous").Err())
		}
		old, err := cache.snapshot(key)
		require.NoError(t, err)
		require.Equal(t, 1, old.channel)
		next, applied, err := cache.replace(key, old, 2, time.Minute)
		require.NoError(t, err)
		require.True(t, applied)
		before := server.CommandCount()
		current, err := cache.snapshot(key)
		require.NoError(t, err)
		require.Equal(t, next, current)
		require.Equal(t, 1, server.CommandCount()-before, "a warm binding must not read legacy shards")
		server.FastForward(2 * time.Minute)
		expired, err := cache.snapshot(key)
		require.NoError(t, err)
		require.Zero(t, expired.channel, "a short-lived replacement must not revive the legacy owner")
		require.True(t, server.Exists(cache.FullKey(key)), "legacy owner is still physically present")
	}
	require.NoError(t, cache.SetWithTTL("test:legacy", 3, time.Hour))
	require.NoError(t, cache.SetWithTTL("test:both", 4, time.Hour))
	_, err := cache.snapshot("test:both")
	require.NoError(t, err)
	for _, key := range []string{"test:new", "test-other:other"} {
		_, applied, err := cache.replace(key, affinitySnapshot{remote: true}, 5, time.Hour)
		require.NoError(t, err)
		require.True(t, applied)
	}
	stats := GetChannelAffinityCacheStats()
	require.Equal(t, 4, stats.Total)
	require.Equal(t, map[string]int{"test": 3, "test-other": 1}, stats.ByRuleName)
	deleted, err := ClearChannelAffinityCacheByRuleName("test")
	require.NoError(t, err)
	require.Equal(t, 3, deleted)
	require.Equal(t, 1, GetChannelAffinityCacheStats().Total)
	for _, key := range []string{"test:new", "test:legacy", "test:both"} {
		missing, err := cache.snapshot(key)
		require.NoError(t, err)
		require.Zero(t, missing.channel)
	}
	require.Equal(t, 1, ClearChannelAffinityCacheAll())
	require.Zero(t, GetChannelAffinityCacheStats().Total)
}
