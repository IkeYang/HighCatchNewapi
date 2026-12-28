package service

import (
	"context"
	"hash/fnv"
	"maps"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/model"
	"github.com/QuantumNous/new-api/pkg/cachex"
	"github.com/QuantumNous/new-api/relaykit/dto"
	"github.com/QuantumNous/new-api/relaykit/types"
	"github.com/QuantumNous/new-api/setting/operation_setting"
	"github.com/gin-gonic/gin"
	"github.com/samber/hot"
	"github.com/tidwall/gjson"
)

const (
	ginKeyChannelAffinityCacheKey   = "channel_affinity_cache_key"
	ginKeyChannelAffinityTTLSeconds = "channel_affinity_ttl_seconds"
	ginKeyChannelAffinityMeta       = "channel_affinity_meta"
	ginKeyChannelAffinityLogInfo    = "channel_affinity_log_info"
	ginKeyChannelAffinitySkipRetry  = "channel_affinity_skip_retry_on_failure"
	ginKeyChannelAffinityBound      = "channel_affinity_bound"
	ginKeyRelayAffinityOutcome      = "relay_affinity_successful"

	channelAffinityCacheNamespace           = "new-api:channel_affinity:v1"
	channelAffinityUsageCacheStatsNamespace = "new-api:channel_affinity_usage_cache_stats:v1"
	stateOwnerAffinityPrefix                = "__responses_state_owner__"
)

// ChannelAffinityMaxRetries is the default bounded recovery budget for a
// request whose session was pinned to a channel that subsequently failed. The
// initial attempt is not included in this value. The live scheduler setting can
// lower this value through the workbench.
const ChannelAffinityMaxRetries = 10

const StateOwnerResponseContextKey = "channel_affinity_response_id"

func requestPreviousResponseID(c *gin.Context) string {
	if c == nil || c.Request == nil || c.Request.URL == nil || (c.Request.URL.Path != "/v1/responses" && c.Request.URL.Path != "/v1/responses/compact") {
		return ""
	}
	storage, err := common.GetBodyStorage(c)
	if err != nil {
		return ""
	}
	if storage.Size() > largeRequestThreshold {
		inspection, err := inspectLargeRequest(c, storage)
		if err != nil {
			return ""
		}
		return inspection.PreviousID
	}
	body, err := storage.Bytes()
	if err != nil {
		return ""
	}
	return strings.TrimSpace(gjson.GetBytes(body, "previous_response_id").String())
}

func rememberStateOwner(c *gin.Context, channelID int) {
	rememberResponseStateOwners(c, channelID)
}

var (
	channelAffinityCacheOnce sync.Once
	channelAffinityCache     *affinityStore

	channelAffinityUsageCacheStatsOnce  sync.Once
	channelAffinityUsageCacheStatsCache *cachex.HybridCache[ChannelAffinityUsageCacheCounters]

	channelAffinityRegexCache sync.Map // map[string]*regexp.Regexp
)

type channelAffinityMeta struct {
	observed       *affinitySnapshot
	lookupFailed   bool
	ExplicitStrict bool
	CacheKey       string
	TTLSeconds     int
	RuleName       string
	SkipRetry      bool
	ParamTemplate  map[string]any
	KeySourceType  string
	KeySourceKey   string
	KeySourcePath  string
	KeyHint        string
	KeyFingerprint string
	UsingGroup     string
	ModelName      string
	RequestPath    string
}

type ChannelAffinityStatsContext struct {
	RuleName       string
	UsingGroup     string
	KeyFingerprint string
	TTLSeconds     int64
}

const (
	cacheTokenRateModeCachedOverPrompt           = "cached_over_prompt"
	cacheTokenRateModeCachedOverPromptPlusCached = "cached_over_prompt_plus_cached"
	cacheTokenRateModeMixed                      = "mixed"
)

type ChannelAffinityCacheStats struct {
	Enabled       bool           `json:"enabled"`
	Total         int            `json:"total"`
	Unknown       int            `json:"unknown"`
	ByRuleName    map[string]int `json:"by_rule_name"`
	CacheCapacity int            `json:"cache_capacity"`
	CacheAlgo     string         `json:"cache_algo"`
}

func getChannelAffinityCache() *affinityStore {
	channelAffinityCacheOnce.Do(func() {
		setting := operation_setting.GetChannelAffinitySetting()
		capacity := setting.MaxEntries
		if capacity <= 0 {
			capacity = 100_000
		}
		defaultTTLSeconds := setting.DefaultTTLSeconds
		if defaultTTLSeconds <= 0 {
			defaultTTLSeconds = 3600
		}

		channelAffinityCache = &affinityStore{
			redis:    common.RDB,
			versions: hot.NewHotCache[string, string](hot.LRU, capacity).WithTTL(time.Duration(defaultTTLSeconds) * time.Second).WithJanitor().Build(),
			HybridCache: cachex.NewHybridCache[int](cachex.HybridCacheConfig[int]{
				Namespace: cachex.Namespace(channelAffinityCacheNamespace),
				Redis:     common.RDB,
				RedisEnabled: func() bool {
					return common.RedisEnabled && common.RDB != nil
				},
				RedisCodec: cachex.IntCodec{},
				Memory: func() *hot.HotCache[string, int] {
					return hot.NewHotCache[string, int](hot.LRU, capacity).
						WithTTL(time.Duration(defaultTTLSeconds) * time.Second).
						WithJanitor().
						Build()
				},
			}),
		}
	})
	return channelAffinityCache
}

func GetChannelAffinityCacheStats() ChannelAffinityCacheStats {
	setting := operation_setting.GetChannelAffinitySetting()
	if setting == nil {
		return ChannelAffinityCacheStats{
			Enabled:    false,
			Total:      0,
			Unknown:    0,
			ByRuleName: map[string]int{},
		}
	}

	cache := getChannelAffinityCache()
	mainCap, _ := cache.Capacity()
	mainAlgo, _ := cache.Algorithm()

	byRuleName := make(map[string]int, len(setting.Rules))
	for _, rule := range setting.Rules {
		if name := strings.TrimSpace(rule.Name); rule.IncludeRuleName && name != "" {
			byRuleName[name] = 0
		}
	}

	total, unknown := 0, 0
	var counts map[string]int
	var err error
	if common.RedisEnabled && cache.redis != nil {
		counts, total, err = cache.redisBindings(false, "")
	} else {
		var keys []string
		keys, err = cache.Keys()
		counts = map[string]int{}
		for _, key := range keys {
			counts[affinityRuleForKey(key)]++
		}
		total = len(keys)
	}
	if err != nil {
		common.SysError(common.LogText("channel affinity cache list keys failed: err=%v", err))
	}
	for name, count := range counts {
		if _, ok := byRuleName[name]; ok {
			byRuleName[name] += count
		} else {
			unknown += count
		}
	}
	return ChannelAffinityCacheStats{
		Enabled:       setting.Enabled,
		Total:         total,
		Unknown:       unknown,
		ByRuleName:    byRuleName,
		CacheCapacity: mainCap,
		CacheAlgo:     mainAlgo,
	}
}

func ClearChannelAffinityCacheAll() int {
	cache := getChannelAffinityCache()
	if common.RedisEnabled && cache.redis != nil {
		_, deleted, err := cache.redisBindings(true, "")
		if err != nil {
			common.SysError(common.LogText("channel affinity cache delete many failed: err=%v", err))
		}
		return deleted
	}
	keys, err := cache.Keys()
	if err != nil {
		common.SysError(common.LogText("channel affinity cache list keys failed: err=%v", err))
		keys = nil
	}
	if len(keys) > 0 {
		if _, err := cache.DeleteMany(keys); err != nil {
			common.SysError(common.LogText("channel affinity cache delete many failed: err=%v", err))
		}
	}
	return len(keys)
}

func ClearChannelAffinityCacheByRuleName(ruleName string) (int, error) {
	ruleName = strings.TrimSpace(ruleName)
	if ruleName == "" {
		return 0, common.NewMessage("rule_name cannot be empty")
	}

	setting := operation_setting.GetChannelAffinitySetting()
	if setting == nil {
		return 0, common.NewMessage("Channel affinity settings are not initialized")
	}

	var matchedRule *operation_setting.ChannelAffinityRule
	for i := range setting.Rules {
		r := &setting.Rules[i]
		if strings.TrimSpace(r.Name) != ruleName {
			continue
		}
		matchedRule = r
		break
	}
	if matchedRule == nil {
		return 0, common.NewMessage("Unknown rule name")
	}
	if !matchedRule.IncludeRuleName {
		return 0, common.NewMessage("This rule does not have include_rule_name enabled, so its cache cannot be cleared by rule")
	}

	cache := getChannelAffinityCache()
	if common.RedisEnabled && cache.redis != nil {
		_, deleted, err := cache.redisBindings(true, ruleName)
		return deleted, err
	}
	deleted, err := cache.DeleteByPrefix(ruleName)
	if err != nil {
		return 0, err
	}
	return deleted, nil
}

func matchAnyRegexCached(patterns []string, s string) bool {
	if len(patterns) == 0 || s == "" {
		return false
	}
	for _, pattern := range patterns {
		if pattern == "" {
			continue
		}
		re, ok := channelAffinityRegexCache.Load(pattern)
		if !ok {
			compiled, err := regexp.Compile(pattern)
			if err != nil {
				continue
			}
			re = compiled
			channelAffinityRegexCache.Store(pattern, re)
		}
		if re.(*regexp.Regexp).MatchString(s) {
			return true
		}
	}
	return false
}

func matchAnyIncludeFold(patterns []string, s string) bool {
	if len(patterns) == 0 || s == "" {
		return false
	}
	sLower := strings.ToLower(s)
	for _, p := range patterns {
		p = strings.TrimSpace(p)
		if p == "" {
			continue
		}
		if strings.Contains(sLower, strings.ToLower(p)) {
			return true
		}
	}
	return false
}

func extractChannelAffinityValue(c *gin.Context, src operation_setting.ChannelAffinityKeySource) string {
	switch src.Type {
	case "context_int":
		if src.Key == "" {
			return ""
		}
		v := c.GetInt(src.Key)
		if v <= 0 {
			return ""
		}
		return strconv.Itoa(v)
	case "context_string":
		if src.Key == "" {
			return ""
		}
		return strings.TrimSpace(c.GetString(src.Key))
	case "request_header":
		if c == nil || c.Request == nil || src.Key == "" {
			return ""
		}
		return strings.TrimSpace(c.Request.Header.Get(src.Key))
	case "gjson":
		if src.Path == "" {
			return ""
		}
		storage, err := common.GetBodyStorage(c)
		if err != nil {
			return ""
		}
		if storage.Size() > largeRequestThreshold && src.Path == "prompt_cache_key" {
			inspection, err := inspectLargeRequest(c, storage)
			if err != nil {
				return ""
			}
			return inspection.CacheKey
		}
		body, err := storage.Bytes()
		if err != nil || len(body) == 0 {
			return ""
		}
		res := gjson.GetBytes(body, src.Path)
		if !res.Exists() {
			return ""
		}
		switch res.Type {
		case gjson.String, gjson.Number, gjson.True, gjson.False:
			return strings.TrimSpace(res.String())
		default:
			return strings.TrimSpace(res.Raw)
		}
	default:
		return ""
	}
}

func buildChannelAffinityCacheKeySuffix(rule operation_setting.ChannelAffinityRule, modelName string, usingGroup string, affinityValue string) string {
	parts := make([]string, 0, 4)
	if rule.IncludeRuleName && rule.Name != "" {
		parts = append(parts, rule.Name)
	}
	if rule.IncludeModelName && modelName != "" {
		parts = append(parts, modelName)
	}
	if rule.IncludeUsingGroup && usingGroup != "" {
		parts = append(parts, usingGroup)
	}
	parts = append(parts, affinityValue)
	return strings.Join(parts, ":")
}

func setChannelAffinityContext(c *gin.Context, meta channelAffinityMeta) {
	c.Set(ginKeyChannelAffinityCacheKey, meta.CacheKey)
	c.Set(ginKeyChannelAffinityTTLSeconds, meta.TTLSeconds)
	c.Set(ginKeyChannelAffinityMeta, meta)
}

func getChannelAffinityContext(c *gin.Context) (string, int, bool) {
	keyAny, ok := c.Get(ginKeyChannelAffinityCacheKey)
	if !ok {
		return "", 0, false
	}
	key, ok := keyAny.(string)
	if !ok || key == "" {
		return "", 0, false
	}
	ttlAny, ok := c.Get(ginKeyChannelAffinityTTLSeconds)
	if !ok {
		return key, 0, true
	}
	ttlSeconds, _ := ttlAny.(int)
	return key, ttlSeconds, true
}

func getChannelAffinityMeta(c *gin.Context) (channelAffinityMeta, bool) {
	anyMeta, ok := c.Get(ginKeyChannelAffinityMeta)
	if !ok {
		return channelAffinityMeta{}, false
	}
	meta, ok := anyMeta.(channelAffinityMeta)
	if !ok {
		return channelAffinityMeta{}, false
	}
	return meta, true
}

func GetChannelAffinityStatsContext(c *gin.Context) (ChannelAffinityStatsContext, bool) {
	if c == nil {
		return ChannelAffinityStatsContext{}, false
	}
	meta, ok := getChannelAffinityMeta(c)
	if !ok {
		return ChannelAffinityStatsContext{}, false
	}
	ruleName := strings.TrimSpace(meta.RuleName)
	keyFp := strings.TrimSpace(meta.KeyFingerprint)
	usingGroup := strings.TrimSpace(meta.UsingGroup)
	if ruleName == "" || keyFp == "" {
		return ChannelAffinityStatsContext{}, false
	}
	ttlSeconds := int64(meta.TTLSeconds)
	if ttlSeconds <= 0 {
		return ChannelAffinityStatsContext{}, false
	}
	return ChannelAffinityStatsContext{
		RuleName:       ruleName,
		UsingGroup:     usingGroup,
		KeyFingerprint: keyFp,
		TTLSeconds:     ttlSeconds,
	}, true
}

func affinityFingerprint(s string) string {
	if s == "" {
		return ""
	}
	hex := common.Sha1([]byte(s))
	if len(hex) >= 8 {
		return hex[:8]
	}
	return hex
}

func buildChannelAffinityKeyHint(s string) string {
	s = strings.TrimSpace(s)
	if s == "" {
		return ""
	}
	s = strings.ReplaceAll(s, "\n", " ")
	s = strings.ReplaceAll(s, "\r", " ")
	if len(s) <= 12 {
		return s
	}
	return s[:4] + "..." + s[len(s)-4:]
}

func cloneStringAnyMap(src map[string]any) map[string]any {
	if len(src) == 0 {
		return map[string]any{}
	}
	dst := make(map[string]any, len(src))
	maps.Copy(dst, src)
	return dst
}

func mergeChannelOverride(base map[string]any, tpl map[string]any) map[string]any {
	if len(base) == 0 && len(tpl) == 0 {
		return map[string]any{}
	}
	if len(tpl) == 0 {
		return base
	}
	out := cloneStringAnyMap(base)
	for k, v := range tpl {
		if strings.EqualFold(strings.TrimSpace(k), "operations") {
			baseOps, hasBaseOps := extractParamOperations(out[k])
			tplOps, hasTplOps := extractParamOperations(v)
			if hasTplOps {
				if hasBaseOps {
					out[k] = append(tplOps, baseOps...)
				} else {
					out[k] = tplOps
				}
				continue
			}
		}
		if _, exists := out[k]; exists {
			continue
		}
		out[k] = v
	}
	return out
}

func extractParamOperations(value any) ([]any, bool) {
	switch ops := value.(type) {
	case []any:
		if len(ops) == 0 {
			return []any{}, true
		}
		cloned := make([]any, 0, len(ops))
		cloned = append(cloned, ops...)
		return cloned, true
	case []map[string]any:
		cloned := make([]any, 0, len(ops))
		for _, op := range ops {
			cloned = append(cloned, op)
		}
		return cloned, true
	default:
		return nil, false
	}
}

func appendChannelAffinityTemplateAdminInfo(c *gin.Context, meta channelAffinityMeta) {
	if c == nil {
		return
	}
	if len(meta.ParamTemplate) == 0 {
		return
	}

	templateInfo := map[string]any{
		"applied":             true,
		"rule_name":           meta.RuleName,
		"param_override_keys": len(meta.ParamTemplate),
	}
	if anyInfo, ok := c.Get(ginKeyChannelAffinityLogInfo); ok {
		if info, ok := anyInfo.(map[string]any); ok {
			info["override_template"] = templateInfo
			c.Set(ginKeyChannelAffinityLogInfo, info)
			return
		}
	}
	c.Set(ginKeyChannelAffinityLogInfo, map[string]any{
		"reason":            meta.RuleName,
		"rule_name":         meta.RuleName,
		"using_group":       meta.UsingGroup,
		"model":             meta.ModelName,
		"request_path":      meta.RequestPath,
		"key_source":        meta.KeySourceType,
		"key_key":           meta.KeySourceKey,
		"key_path":          meta.KeySourcePath,
		"key_hint":          meta.KeyHint,
		"key_fp":            meta.KeyFingerprint,
		"override_template": templateInfo,
		"rule_matched":      true,
		"binding_hit":       false,
	})
}

// ApplyChannelAffinityOverrideTemplate merges per-rule channel override templates onto the selected channel override config.
func ApplyChannelAffinityOverrideTemplate(c *gin.Context, paramOverride map[string]any) (map[string]any, bool) {
	if c == nil {
		return paramOverride, false
	}
	meta, ok := getChannelAffinityMeta(c)
	if !ok {
		return paramOverride, false
	}
	if len(meta.ParamTemplate) == 0 {
		return paramOverride, false
	}

	mergedParam := mergeChannelOverride(paramOverride, meta.ParamTemplate)
	appendChannelAffinityTemplateAdminInfo(c, meta)
	return mergedParam, true
}

func GetPreferredChannelByAffinity(c *gin.Context, modelName string, usingGroup string) (int, bool) {
	if IsStandaloneSearch(c) {
		return 0, false
	}
	state := RequestPolicy(c)
	// Session metadata and its header template survive producer-first routing.
	ruleID, ruleFound := preferredChannelByRule(c, modelName, usingGroup)
	if lossy := lossyPrivateRequest(c); lossy != nil && !lossy.active && lossy.preserveChannel > 0 {
		request := conversationRecoveryRequestFor(c)
		if (request == nil || !request.attempt.Recovery) && cacheOwnerAvailable(c, lossy.preserveChannel, modelName, lossy.preserveGroup) {
			delete(c.Keys, responseStateConflictKey)
			delete(c.Keys, responseStateIdentityChangedKey)
			state.SessionMode, state.SessionModeSource = "strict", "cache_preservation"
			if _, ok := getChannelAffinityMeta(c); !ok {
				setChannelAffinityContext(c, channelAffinityMeta{CacheKey: poolSyntheticKey(c, stateOwnerAffinityPrefix+":cache-original:"+strconv.Itoa(lossy.preserveChannel)), TTLSeconds: 3600, RuleName: "cache_original_context", SkipRetry: true, UsingGroup: lossy.preserveGroup, ModelName: modelName, RequestPath: c.Request.URL.Path})
			}
			state.AddEvent(PolicyEvent{ChannelID: lossy.preserveChannel, Group: lossy.preserveGroup, Decision: PolicyDecision{Action: "binding", Reason: "cache_original_context_preserved", Source: "conversation_recovery"}})
			return lossy.preserveChannel, true
		}
	}
	if channelID, ownerGroup, found := preferredResponseStateOwner(c, modelName, usingGroup); found {
		bindResponseStateOwner(c, modelName, ownerGroup, channelID)
		return channelID, true
	}
	if ResponseStateOwnershipConflict(c) {
		return 0, false
	}
	if previousID := requestPreviousResponseID(c); previousID != "" {
		state.AddEvent(PolicyEvent{Decision: PolicyDecision{Action: "binding", Reason: "responses_state_owner_missing", Source: "responses_state"}})
	}
	return ruleID, ruleFound
}

func preferredChannelByRule(c *gin.Context, modelName, usingGroup string) (int, bool) {
	setting := operation_setting.GetChannelAffinitySetting()
	state := RequestPolicy(c)
	if setting == nil || !setting.Enabled {
		return 0, false
	}
	path := ""
	if c != nil && c.Request != nil && c.Request.URL != nil {
		path = c.Request.URL.Path
	}
	userAgent := ""
	if c != nil && c.Request != nil {
		userAgent = c.Request.UserAgent()
	}

	for _, rule := range setting.Rules {
		if !matchAnyRegexCached(rule.ModelRegex, modelName) {
			continue
		}
		if len(rule.PathRegex) > 0 && !matchAnyRegexCached(rule.PathRegex, path) {
			continue
		}
		if len(rule.UserAgentInclude) > 0 && !matchAnyIncludeFold(rule.UserAgentInclude, userAgent) {
			continue
		}
		var affinityValue string
		var usedSource operation_setting.ChannelAffinityKeySource
		for _, src := range rule.KeySources {
			affinityValue = extractChannelAffinityValue(c, src)
			if affinityValue != "" {
				usedSource = src
				break
			}
		}
		if affinityValue == "" {
			continue
		}
		if rule.ValueRegex != "" && !matchAnyRegexCached([]string{rule.ValueRegex}, affinityValue) {
			continue
		}

		ttlSeconds := rule.TTLSeconds
		if ttlSeconds <= 0 {
			ttlSeconds = setting.DefaultTTLSeconds
		}
		cacheKeySuffix := buildChannelAffinityCacheKeySuffix(rule, modelName, usingGroup, scopedAffinityValue(c, affinityValue))
		cacheKeyFull := channelAffinityCacheNamespace + ":" + cacheKeySuffix
		state.SessionMode, state.SessionModeSource = EffectiveSessionMode(setting, rule)
		// Only legacy default strictness is relaxed for portable requests owned
		// by the scheduler. Explicit administrator strict rules remain strict.
		if ScheduledRoutingEnabled(c) && ScheduledRequestReplayable(c) && rule.SessionMode == "" && rule.SkipRetryOnFailure {
			state.SessionMode, state.SessionModeSource = "prefer", "scheduler"
		}
		state.RuleName = rule.Name
		setChannelAffinityContext(c, channelAffinityMeta{
			CacheKey:       cacheKeyFull,
			TTLSeconds:     ttlSeconds,
			RuleName:       rule.Name,
			SkipRetry:      state.SessionMode == "strict",
			ExplicitStrict: rule.SessionMode != "" && state.SessionMode == "strict",
			ParamTemplate:  cloneStringAnyMap(rule.ParamOverrideTemplate),
			KeySourceType:  strings.TrimSpace(usedSource.Type),
			KeySourceKey:   strings.TrimSpace(usedSource.Key),
			KeySourcePath:  strings.TrimSpace(usedSource.Path),
			KeyHint:        buildChannelAffinityKeyHint(affinityValue),
			KeyFingerprint: affinityFingerprint(scopedAffinityValue(c, affinityValue)),
			UsingGroup:     usingGroup,
			ModelName:      modelName,
			RequestPath:    path,
		})

		state.AddEvent(PolicyEvent{Decision: PolicyDecision{Action: "match", Reason: "session_rule_matched", Source: "session_rule"}})
		if state.SessionMode == "off" {
			return 0, false
		}
		cache := getChannelAffinityCache()
		observed, err := cache.snapshotContext(affinityRequestContext(c), cacheKeySuffix)
		meta, _ := getChannelAffinityMeta(c)
		if err != nil {
			meta.lookupFailed = true
			setChannelAffinityContext(c, meta)
			common.SysError("channel affinity lookup failed")
			return 0, false
		}
		meta.observed = &observed
		setChannelAffinityContext(c, meta)
		channelID := observed.channel
		if channelID > 0 {
			state.AddEvent(PolicyEvent{ChannelID: channelID, Decision: PolicyDecision{Action: "binding", Reason: "session_binding_found", Source: "session_rule"}})
			return channelID, true
		}
		state.AddEvent(PolicyEvent{Decision: PolicyDecision{Action: "binding", Reason: "session_binding_missing", Source: "session_rule"}})
		return 0, false
	}
	return 0, false
}

func ShouldSkipRetryAfterChannelAffinityFailure(c *gin.Context) bool {
	if c == nil {
		return false
	}
	v, ok := c.Get(ginKeyChannelAffinitySkipRetry)
	if ok {
		b, ok := v.(bool)
		if ok {
			return b
		}
	}
	meta, ok := getChannelAffinityMeta(c)
	if !ok {
		return false
	}
	return meta.SkipRetry
}

func affinityRequestContext(c *gin.Context) context.Context {
	if c.Request != nil {
		return c.Request.Context()
	}
	return context.Background()
}

func ClearCurrentChannelAffinityCache(c *gin.Context) bool {
	if c == nil {
		return false
	}
	cacheKey, _, ok := getChannelAffinityContext(c)
	if !ok || cacheKey == "" {
		return false
	}

	cache := getChannelAffinityCache()
	meta, hasRule := getChannelAffinityMeta(c)
	if hasRule && meta.lookupFailed {
		return false
	}
	if meta.observed == nil && common.RedisEnabled && cache.redis != nil {
		observed, err := cache.snapshotContext(affinityRequestContext(c), cacheKey)
		if err != nil {
			return false
		}
		meta.CacheKey = cacheKey
		meta.observed = &observed
	}
	if meta.observed != nil {
		if meta.observed.channel == 0 {
			return false
		}
		deleted, applied, err := cache.replaceContext(affinityRequestContext(c), cacheKey, *meta.observed, 0, time.Hour)
		if err != nil || !applied {
			return false
		}
		meta.observed = &deleted
		setChannelAffinityContext(c, meta)
		c.Set(ginKeyChannelAffinitySkipRetry, false)
		return true
	}
	deleted, err := cache.DeleteMany([]string{cacheKey})
	if err != nil {
		common.SysError(common.LogText("channel affinity cache delete current failed: err=%v", err))
		return false
	}
	c.Set(ginKeyChannelAffinitySkipRetry, false)
	for _, ok := range deleted {
		if ok {
			return true
		}
	}
	return false
}

func ShouldKeepChannelAffinityOnChannelDisabled() bool {
	setting := operation_setting.GetChannelAffinitySetting()
	if setting == nil {
		return false
	}
	return setting.KeepOnChannelDisabled
}

func MarkChannelAffinityUsed(c *gin.Context, selectedGroup string, channelID int) {
	if c == nil || channelID <= 0 {
		return
	}
	// This is called only after selecting an actual cached affinity or state
	// owner, so even provider-state bindings without a rule metadata record get
	// the bounded same-owner retry budget.
	c.Set(ginKeyChannelAffinityBound, true)
	if p := poolRequestFor(c); p != nil && p.owner == 0 && !ScheduledRoutingEnabled(c) {
		p.owner = channelID
	}
	defer ChannelAffinityAttemptLimit(c)
	meta, ok := getChannelAffinityMeta(c)
	if !ok {
		return
	}
	c.Set(ginKeyChannelAffinitySkipRetry, meta.SkipRetry)
	info := map[string]any{
		"rule_matched":   true,
		"binding_hit":    true,
		"reason":         meta.RuleName,
		"rule_name":      meta.RuleName,
		"using_group":    meta.UsingGroup,
		"selected_group": selectedGroup,
		"model":          meta.ModelName,
		"request_path":   meta.RequestPath,
		"channel_id":     channelID,
		"key_source":     meta.KeySourceType,
		"key_key":        meta.KeySourceKey,
		"key_path":       meta.KeySourcePath,
		"key_hint":       meta.KeyHint,
		"key_fp":         meta.KeyFingerprint,
	}
	c.Set(ginKeyChannelAffinityLogInfo, info)
	RequestPolicy(c).AddEvent(PolicyEvent{ChannelID: channelID, Group: selectedGroup, Decision: PolicyDecision{Action: "binding", Reason: "session_binding_used", Source: "session_rule"}})
}

// ChannelAffinityRetryLimit reports the additional retry budget for a request
// that actually used a cached affinity binding. A rule match without a binding
// must not expand the retry budget for an ordinary placement.
func ChannelAffinityRetryLimit(c *gin.Context) int {
	if c == nil {
		return 0
	}
	if limit, ok := c.Get("channel_affinity_retry_limit"); ok {
		return limit.(int)
	}
	bound, _ := c.Get(ginKeyChannelAffinityBound)
	if pinned, _ := bound.(bool); pinned {
		limit := ChannelAffinityMaxRetries
		if channelSchedulerEngine != nil {
			configured := channelSchedulerEngine.Config().AffinityRetryLimit
			if configured > 0 {
				limit = configured
			}
		}
		// Freeze the setting only after a real owner was selected. An admin edit
		// affects the next request, never the remaining budget of this request.
		c.Set("channel_affinity_retry_limit", limit)
		return limit
	}
	return 0
}

// ChannelAffinityAttemptLimit is the total additional-attempt budget after an
// actual binding. Only portable scheduler requests reserve ordinary fallback
// attempts. Strict and non-scheduler transports receive exactly the owner limit.
func ChannelAffinityAttemptLimit(c *gin.Context) int {
	if c == nil {
		return 0
	}
	if budget, ok := c.Get("channel_affinity_attempt_limit"); ok {
		return budget.(int)
	}
	if limit := ChannelAffinityRetryLimit(c); limit > 0 {
		budget := limit
		if lossyPrivateRequest(c) != nil {
			budget = ScheduledAttemptLimit(c) - 1
		} else if affinityFallbackAllowed(c) {
			budget += ChannelSchedulerMaxAttempts()
		} else if LossyPrivateFallbackAvailable(c) {
			budget++
		}
		c.Set("channel_affinity_attempt_limit", budget)
		return budget
	}
	return 0
}

func AppendChannelAffinityAdminInfo(c *gin.Context, other *model.LogOther) {
	if c == nil || other == nil {
		return
	}
	anyInfo, ok := c.Get(ginKeyChannelAffinityLogInfo)
	if !ok || anyInfo == nil {
		return
	}
	// The hint can be the whole session value for short keys; logs keep only
	// the fingerprint.
	if info, ok := anyInfo.(map[string]any); ok {
		sanitized := cloneStringAnyMap(info)
		delete(sanitized, "key_hint")
		anyInfo = sanitized
	}
	other.SetAdmin("channel_affinity", anyInfo)
}

func RecordChannelAffinity(c *gin.Context, channelID int) {
	if channelID <= 0 || c == nil || !ShouldRecordChannelAffinity(c) {
		return
	}
	if raw, ok := c.Get(schedulerRequestContextKey); ok {
		state := raw.(*schedulerRequestState)
		if (state.qualityMigration || state.storageFailover) && !c.GetBool(ginKeyRelayAffinityOutcome) {
			return
		}
	}
	// Middleware retains the initial channel, while the relay context holds
	// the winning retry. Response state must belong to its actual producer,
	// even when ordinary session affinity is disabled.
	ownerChannelID := channelID
	if c.GetInt("channel_id") > 0 {
		ownerChannelID = c.GetInt("channel_id")
	}
	rememberStateOwner(c, ownerChannelID)
	setting := operation_setting.GetChannelAffinitySetting()
	meta, hasRule := getChannelAffinityMeta(c)
	if RequestPolicy(c).SessionMode == "off" || setting == nil || !setting.Enabled || !hasRule || meta.observed == nil {
		// Only producer markers are authoritative when there is no rule binding.
		rememberLossyPrivateWinner(c, ownerChannelID)
		return
	}
	if setting.SwitchOnSuccess || ScheduledRoutingEnabled(c) || poolRequestFor(c) != nil {
		channelID = ownerChannelID
	}
	cacheKey, ttlSeconds, ok := getChannelAffinityContext(c)
	if !ok {
		return
	}
	if ttlSeconds <= 0 {
		ttlSeconds = setting.DefaultTTLSeconds
	}
	if ttlSeconds <= 0 {
		ttlSeconds = 3600
	}
	cache := getChannelAffinityCache()
	previousID := meta.observed.channel
	updated, applied, err := cache.replaceContext(affinityRequestContext(c), cacheKey, *meta.observed, channelID, time.Duration(ttlSeconds)*time.Second)
	if err != nil {
		common.SysError("channel affinity update failed")
		return
	}
	if !applied {
		RequestPolicy(c).AddEvent(PolicyEvent{ChannelID: channelID, Decision: PolicyDecision{Action: "observe", Reason: "stale_binding_ignored", Source: "session_rule"}})
		return
	}
	rememberLossyPrivateWinner(c, ownerChannelID)
	meta.observed = &updated
	setChannelAffinityContext(c, meta)
	reason := "session_binding_created"
	if previousID > 0 {
		reason = "session_binding_refreshed"
		if previousID != channelID {
			reason = "session_binding_rebound"
			recordQualityMove(c, previousID, channelID, "rebound")
		}
	}
	RequestPolicy(c).AddEvent(PolicyEvent{ChannelID: channelID, Decision: PolicyDecision{Action: "bind", Reason: reason, Source: "session_rule"}})
	if channelSchedulerEngine != nil {
		channelSchedulerEngine.RecordSessionEvent(channelID, meta.ModelName, RequestPolicy(c).SelectedGroup, reason, c.GetString(common.RequestIdKey))
	}
}

// HTTP 200 is not a sufficient success signal once an SSE response has begun.
// The relay records its final classified outcome before middleware rebinds.
func RecordRelayAffinityOutcome(c *gin.Context, successful bool) {
	c.Set(ginKeyRelayAffinityOutcome, successful)
}

func ShouldRecordChannelAffinity(c *gin.Context) bool {
	if IsStandaloneSearch(c) {
		return false
	}
	if outcome, exists := c.Get(ginKeyRelayAffinityOutcome); exists {
		successful, _ := outcome.(bool)
		return successful
	}
	return c.Writer != nil && c.Writer.Status() < 400
}

type ChannelAffinityUsageCacheStats struct {
	RuleName            string `json:"rule_name"`
	UsingGroup          string `json:"using_group"`
	KeyFingerprint      string `json:"key_fp"`
	CachedTokenRateMode string `json:"cached_token_rate_mode"`

	Hit           int64 `json:"hit"`
	Total         int64 `json:"total"`
	WindowSeconds int64 `json:"window_seconds"`

	PromptTokens         int64 `json:"prompt_tokens"`
	CompletionTokens     int64 `json:"completion_tokens"`
	TotalTokens          int64 `json:"total_tokens"`
	CachedTokens         int64 `json:"cached_tokens"`
	PromptCacheHitTokens int64 `json:"prompt_cache_hit_tokens"`
	LastSeenAt           int64 `json:"last_seen_at"`
}

type ChannelAffinityUsageCacheCounters struct {
	CachedTokenRateMode string `json:"cached_token_rate_mode"`

	Hit           int64 `json:"hit"`
	Total         int64 `json:"total"`
	WindowSeconds int64 `json:"window_seconds"`

	PromptTokens         int64 `json:"prompt_tokens"`
	CompletionTokens     int64 `json:"completion_tokens"`
	TotalTokens          int64 `json:"total_tokens"`
	CachedTokens         int64 `json:"cached_tokens"`
	PromptCacheHitTokens int64 `json:"prompt_cache_hit_tokens"`
	LastSeenAt           int64 `json:"last_seen_at"`
}

var channelAffinityUsageCacheStatsLocks [64]sync.Mutex

// ObserveChannelAffinityUsageCacheByRelayFormat records usage cache stats with a stable rate mode derived from relay format.
func ObserveChannelAffinityUsageCacheByRelayFormat(c *gin.Context, usage *dto.Usage, relayFormat types.RelayFormat) {
	ObserveChannelAffinityUsageCacheFromContext(c, usage, cachedTokenRateModeByRelayFormat(relayFormat))
}

func ObserveChannelAffinityUsageCacheFromContext(c *gin.Context, usage *dto.Usage, cachedTokenRateMode string) {
	observeScheduledUsage(c, usage, cachedTokenRateMode)
	statsCtx, ok := GetChannelAffinityStatsContext(c)
	if !ok {
		return
	}
	observeChannelAffinityUsageCache(statsCtx, usage, cachedTokenRateMode)
}

func GetChannelAffinityUsageCacheStats(ruleName, usingGroup, keyFp string) ChannelAffinityUsageCacheStats {
	ruleName = strings.TrimSpace(ruleName)
	usingGroup = strings.TrimSpace(usingGroup)
	keyFp = strings.TrimSpace(keyFp)

	entryKey := channelAffinityUsageCacheEntryKey(ruleName, usingGroup, keyFp)
	if entryKey == "" {
		return ChannelAffinityUsageCacheStats{
			RuleName:       ruleName,
			UsingGroup:     usingGroup,
			KeyFingerprint: keyFp,
		}
	}

	cache := getChannelAffinityUsageCacheStatsCache()
	v, found, err := cache.Get(entryKey)
	if err != nil || !found {
		return ChannelAffinityUsageCacheStats{
			RuleName:       ruleName,
			UsingGroup:     usingGroup,
			KeyFingerprint: keyFp,
		}
	}
	return ChannelAffinityUsageCacheStats{
		CachedTokenRateMode:  v.CachedTokenRateMode,
		RuleName:             ruleName,
		UsingGroup:           usingGroup,
		KeyFingerprint:       keyFp,
		Hit:                  v.Hit,
		Total:                v.Total,
		WindowSeconds:        v.WindowSeconds,
		PromptTokens:         v.PromptTokens,
		CompletionTokens:     v.CompletionTokens,
		TotalTokens:          v.TotalTokens,
		CachedTokens:         v.CachedTokens,
		PromptCacheHitTokens: v.PromptCacheHitTokens,
		LastSeenAt:           v.LastSeenAt,
	}
}

func observeChannelAffinityUsageCache(statsCtx ChannelAffinityStatsContext, usage *dto.Usage, cachedTokenRateMode string) {
	entryKey := channelAffinityUsageCacheEntryKey(statsCtx.RuleName, statsCtx.UsingGroup, statsCtx.KeyFingerprint)
	if entryKey == "" {
		return
	}

	windowSeconds := statsCtx.TTLSeconds
	if windowSeconds <= 0 {
		return
	}

	cache := getChannelAffinityUsageCacheStatsCache()
	ttl := time.Duration(windowSeconds) * time.Second

	lock := channelAffinityUsageCacheStatsLock(entryKey)
	lock.Lock()
	defer lock.Unlock()

	prev, found, err := cache.Get(entryKey)
	if err != nil {
		return
	}
	next := prev
	if !found {
		next = ChannelAffinityUsageCacheCounters{}
	}
	currentMode := normalizeCachedTokenRateMode(cachedTokenRateMode)
	if currentMode != "" {
		if next.CachedTokenRateMode == "" {
			next.CachedTokenRateMode = currentMode
		} else if next.CachedTokenRateMode != currentMode && next.CachedTokenRateMode != cacheTokenRateModeMixed {
			next.CachedTokenRateMode = cacheTokenRateModeMixed
		}
	}
	next.Total++
	hit, cachedTokens, promptCacheHitTokens := usageCacheSignals(usage)
	if hit {
		next.Hit++
	}
	next.WindowSeconds = windowSeconds
	next.LastSeenAt = time.Now().Unix()
	next.CachedTokens += cachedTokens
	next.PromptCacheHitTokens += promptCacheHitTokens
	next.PromptTokens += int64(usagePromptTokens(usage))
	next.CompletionTokens += int64(usageCompletionTokens(usage))
	next.TotalTokens += int64(usageTotalTokens(usage))
	_ = cache.SetWithTTL(entryKey, next, ttl)
}

func normalizeCachedTokenRateMode(mode string) string {
	switch mode {
	case cacheTokenRateModeCachedOverPrompt:
		return cacheTokenRateModeCachedOverPrompt
	case cacheTokenRateModeCachedOverPromptPlusCached:
		return cacheTokenRateModeCachedOverPromptPlusCached
	case cacheTokenRateModeMixed:
		return cacheTokenRateModeMixed
	default:
		return ""
	}
}

func cachedTokenRateModeByRelayFormat(relayFormat types.RelayFormat) string {
	switch relayFormat {
	case types.RelayFormatOpenAI, types.RelayFormatOpenAIResponses, types.RelayFormatOpenAIResponsesCompaction:
		return cacheTokenRateModeCachedOverPrompt
	case types.RelayFormatClaude:
		return cacheTokenRateModeCachedOverPromptPlusCached
	default:
		return ""
	}
}

func channelAffinityUsageCacheEntryKey(ruleName, usingGroup, keyFp string) string {
	ruleName = strings.TrimSpace(ruleName)
	usingGroup = strings.TrimSpace(usingGroup)
	keyFp = strings.TrimSpace(keyFp)
	if ruleName == "" || keyFp == "" {
		return ""
	}
	return ruleName + "\n" + usingGroup + "\n" + keyFp
}

func usageCacheSignals(usage *dto.Usage) (hit bool, cachedTokens int64, promptCacheHitTokens int64) {
	if usage == nil {
		return false, 0, 0
	}

	cached := int64(0)
	if usage.PromptTokensDetails.CachedTokens > 0 {
		cached = int64(usage.PromptTokensDetails.CachedTokens)
	} else if usage.InputTokensDetails != nil && usage.InputTokensDetails.CachedTokens > 0 {
		cached = int64(usage.InputTokensDetails.CachedTokens)
	}
	pcht := int64(0)
	if usage.PromptCacheHitTokens > 0 {
		pcht = int64(usage.PromptCacheHitTokens)
	}
	return cached > 0 || pcht > 0, cached, pcht
}

func usagePromptTokens(usage *dto.Usage) int {
	if usage == nil {
		return 0
	}
	if usage.PromptTokens > 0 {
		return usage.PromptTokens
	}
	return usage.InputTokens
}

func usageCompletionTokens(usage *dto.Usage) int {
	if usage == nil {
		return 0
	}
	if usage.CompletionTokens > 0 {
		return usage.CompletionTokens
	}
	return usage.OutputTokens
}

func usageTotalTokens(usage *dto.Usage) int {
	if usage == nil {
		return 0
	}
	if usage.TotalTokens > 0 {
		return usage.TotalTokens
	}
	pt := usagePromptTokens(usage)
	ct := usageCompletionTokens(usage)
	if pt > 0 || ct > 0 {
		return pt + ct
	}
	return 0
}

func getChannelAffinityUsageCacheStatsCache() *cachex.HybridCache[ChannelAffinityUsageCacheCounters] {
	channelAffinityUsageCacheStatsOnce.Do(func() {
		setting := operation_setting.GetChannelAffinitySetting()
		capacity := 100_000
		defaultTTLSeconds := 3600
		if setting != nil {
			if setting.MaxEntries > 0 {
				capacity = setting.MaxEntries
			}
			if setting.DefaultTTLSeconds > 0 {
				defaultTTLSeconds = setting.DefaultTTLSeconds
			}
		}

		channelAffinityUsageCacheStatsCache = cachex.NewHybridCache[ChannelAffinityUsageCacheCounters](cachex.HybridCacheConfig[ChannelAffinityUsageCacheCounters]{
			Namespace: cachex.Namespace(channelAffinityUsageCacheStatsNamespace),
			Redis:     common.RDB,
			RedisEnabled: func() bool {
				return common.RedisEnabled && common.RDB != nil
			},
			RedisCodec: cachex.JSONCodec[ChannelAffinityUsageCacheCounters]{},
			Memory: func() *hot.HotCache[string, ChannelAffinityUsageCacheCounters] {
				return hot.NewHotCache[string, ChannelAffinityUsageCacheCounters](hot.LRU, capacity).
					WithTTL(time.Duration(defaultTTLSeconds) * time.Second).
					WithJanitor().
					Build()
			},
		})
	})
	return channelAffinityUsageCacheStatsCache
}

func channelAffinityUsageCacheStatsLock(key string) *sync.Mutex {
	h := fnv.New32a()
	_, _ = h.Write([]byte(key))
	idx := h.Sum32() % uint32(len(channelAffinityUsageCacheStatsLocks))
	return &channelAffinityUsageCacheStatsLocks[idx]
}
