package model

import (
	"testing"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/constant"
	"github.com/QuantumNous/new-api/dto"
	kitdto "github.com/QuantumNous/new-api/relaykit/dto"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestFilterCandidateIDs(t *testing.T) {
	alphaSetting := `{"task_plugin_key":"alpha"}`
	betaSetting := `{"task_plugin_key":"beta"}`
	alpha := &Channel{Id: 900001, Type: constant.ChannelTypeTaskPlugin, Status: common.ChannelStatusEnabled, Setting: &alphaSetting}
	beta := &Channel{Id: 900002, Type: constant.ChannelTypeTaskPlugin, Status: common.ChannelStatusEnabled, Setting: &betaSetting}
	ordinary := &Channel{Id: 900003, Type: constant.ChannelTypeOpenAI, Status: common.ChannelStatusEnabled}
	kling := &Channel{Id: 900004, Type: constant.ChannelTypeKling, Status: common.ChannelStatusEnabled}
	jimeng := &Channel{Id: 900005, Type: constant.ChannelTypeJimeng, Status: common.ChannelStatusEnabled}
	codex := &Channel{Id: 900006, Type: constant.ChannelTypeCodex, Status: common.ChannelStatusEnabled}
	sub2api := &Channel{Id: 900007, Type: constant.ChannelTypeSub2API, Status: common.ChannelStatusEnabled}
	deepSeek := &Channel{Id: 900008, Type: constant.ChannelTypeDeepSeek, Status: common.ChannelStatusEnabled}
	matchingCustom := &Channel{Id: 900010, Type: constant.ChannelTypeAdvancedCustom, Status: common.ChannelStatusEnabled}
	matchingCustom.SetOtherSettings(kitdto.ChannelOtherSettings{
		AdvancedCustom: &kitdto.AdvancedCustomConfig{
			Routes: []kitdto.AdvancedCustomRoute{{
				IncomingPath: "/v1/chat/completions",
				Models:       []string{"gpt-4"},
			}},
		},
	})
	otherCustom := &Channel{Id: 900011, Type: constant.ChannelTypeAdvancedCustom, Status: common.ChannelStatusEnabled}
	otherCustom.SetOtherSettings(kitdto.ChannelOtherSettings{
		AdvancedCustom: &kitdto.AdvancedCustomConfig{
			Routes: []kitdto.AdvancedCustomRoute{{
				IncomingPath: "/v1/responses",
				Models:       []string{"gpt-4"},
			}},
		},
	})

	pathFilter := dto.ChannelFilter{Kind: dto.FilterRequestPath, RequestPath: "/v1/chat/completions"}
	emptyPathFilter := dto.ChannelFilter{Kind: dto.FilterRequestPath, RequestPath: ""}

	tests := []struct {
		name      string
		ids       []int
		modelName string
		filters   []dto.ChannelFilter
		wantKept  []int
		wantEmpty dto.ChannelFilterKind
	}{
		{
			name:      "identity keeps matching type-59 key",
			ids:       []int{900001, 900002},
			modelName: "shared",
			filters:   identityFilters("alpha", nil),
			wantKept:  []int{900001},
		},
		{
			name:      "identity empty key drops all type-59",
			ids:       []int{900001, 900002},
			modelName: "shared",
			filters:   identityFilters("", nil),
			wantKept:  []int{},
			wantEmpty: dto.FilterTaskPluginIdentity,
		},
		{
			name:      "identity empty key keeps ordinary channel",
			ids:       []int{900003},
			modelName: "ordinary",
			filters:   identityFilters("", nil),
			wantKept:  []int{900003},
		},
		{
			name:      "identity keeps matching legacy type",
			ids:       []int{900004, 900005},
			modelName: "legacy",
			filters:   identityFilters("legacy-alpha", []int{constant.ChannelTypeKling}),
			wantKept:  []int{900004},
		},
		{
			name:      "identity keeps all listed legacy types",
			ids:       []int{900004, 900005},
			modelName: "legacy",
			filters:   identityFilters("legacy-alpha", []int{constant.ChannelTypeKling, constant.ChannelTypeJimeng}),
			wantKept:  []int{900004, 900005},
		},
		{
			name:      "identity keyed with no types drops legacy",
			ids:       []int{900004, 900005},
			modelName: "legacy",
			filters:   identityFilters("legacy-alpha", nil),
			wantKept:  []int{},
			wantEmpty: dto.FilterTaskPluginIdentity,
		},
		{
			name:      "identity drops missing cache entry",
			ids:       []int{900004, 999999},
			modelName: "legacy",
			filters:   identityFilters("legacy-alpha", []int{constant.ChannelTypeKling}),
			wantKept:  []int{900004},
		},
		{
			name:      "empty request path is a passthrough including missing ids",
			ids:       []int{900003, 900010, 999999},
			modelName: "gpt-4",
			filters:   []dto.ChannelFilter{emptyPathFilter},
			wantKept:  []int{900003, 900010, 999999},
		},
		{
			name:      "request path keeps missing cache entry for consistency",
			ids:       []int{900003, 999999},
			modelName: "gpt-4",
			filters:   []dto.ChannelFilter{pathFilter},
			wantKept:  []int{900003, 999999},
		},
		{
			name:      "request path keeps matching type-58 and ordinary",
			ids:       []int{900003, 900010, 900011},
			modelName: "gpt-4",
			filters:   []dto.ChannelFilter{pathFilter},
			wantKept:  []int{900003, 900010},
		},
		{
			name:      "request path empties when only unmatched type-58 remains",
			ids:       []int{900011},
			modelName: "gpt-4",
			filters:   []dto.ChannelFilter{pathFilter},
			wantKept:  []int{},
			wantEmpty: dto.FilterRequestPath,
		},
		{
			name:      "alpha search filters ordinary OpenAI and keeps Codex",
			ids:       []int{900003, 900006},
			modelName: "gpt-6.1-sol",
			filters:   []dto.ChannelFilter{{Kind: dto.FilterRequestPath, RequestPath: "/v1/alpha/search"}},
			wantKept:  []int{900006},
		},
		{
			name:      "alpha search reports no path-capable candidate",
			ids:       []int{900003},
			modelName: "gpt-6.1-sol",
			filters:   []dto.ChannelFilter{{Kind: dto.FilterRequestPath, RequestPath: "/v1/alpha/search"}},
			wantKept:  []int{},
			wantEmpty: dto.FilterRequestPath,
		},
		{
			name:      "DeepSeek tools search keeps only compatible endpoint channels",
			ids:       []int{900003, 900006, 900007, 900008},
			modelName: constant.DeepSeekSearchModel,
			filters:   []dto.ChannelFilter{{Kind: dto.FilterRequestPath, RequestPath: "/v1/tools/search"}},
			wantKept:  []int{900007, 900008},
		},
		{
			name:      "intersection attributes empty set to identity after path keeps candidates",
			ids:       []int{900001, 900010},
			modelName: "gpt-4",
			filters:   []dto.ChannelFilter{pathFilter, identityFilters("missing", nil)[0]},
			wantKept:  []int{},
			wantEmpty: dto.FilterTaskPluginIdentity,
		},
		{
			name:      "intersection attributes empty set to path when path runs first",
			ids:       []int{900011},
			modelName: "gpt-4",
			filters:   []dto.ChannelFilter{identityFilters("", nil)[0], pathFilter},
			wantKept:  []int{},
			wantEmpty: dto.FilterRequestPath,
		},
	}

	channelSyncLock.Lock()
	previous := channelsIDM
	channelsIDM = map[int]*Channel{
		900001: alpha,
		900002: beta,
		900003: ordinary,
		900004: kling,
		900005: jimeng,
		900006: codex,
		900007: sub2api,
		900008: deepSeek,
		900010: matchingCustom,
		900011: otherCustom,
	}
	t.Cleanup(func() {
		channelsIDM = previous
		channelSyncLock.Unlock()
	})

	for _, testCase := range tests {
		t.Run(testCase.name, func(t *testing.T) {
			kept, emptiedBy := filterCandidateIDs(testCase.ids, testCase.modelName, testCase.filters)
			if testCase.wantKept == nil {
				assert.Nil(t, kept)
			} else {
				assert.Equal(t, testCase.wantKept, kept)
			}
			assert.Equal(t, testCase.wantEmpty, emptiedBy)
		})
	}
}

func TestChannelSatisfiesFilters(t *testing.T) {
	alphaSetting := `{"task_plugin_key":"alpha"}`
	alpha := &Channel{Id: 1, Type: constant.ChannelTypeTaskPlugin, Setting: &alphaSetting}
	ordinary := &Channel{Id: 2, Type: constant.ChannelTypeOpenAI}
	custom := &Channel{Id: 3, Type: constant.ChannelTypeAdvancedCustom}
	custom.SetOtherSettings(kitdto.ChannelOtherSettings{
		AdvancedCustom: &kitdto.AdvancedCustomConfig{
			Routes: []kitdto.AdvancedCustomRoute{{
				IncomingPath: "/v1/chat/completions",
				Models:       []string{"gpt-4"},
			}},
		},
	})

	ok, kind := ChannelSatisfiesFilters(nil, "gpt-4", nil)
	assert.False(t, ok)
	assert.Equal(t, dto.ChannelFilterKind(""), kind)

	ok, kind = ChannelSatisfiesFilters(alpha, "shared", identityFilters("alpha", nil))
	require.True(t, ok)
	assert.Equal(t, dto.ChannelFilterKind(""), kind)

	ok, kind = ChannelSatisfiesFilters(alpha, "shared", identityFilters("beta", nil))
	assert.False(t, ok)
	assert.Equal(t, dto.FilterTaskPluginIdentity, kind)

	ok, kind = ChannelSatisfiesFilters(ordinary, "gpt-4", []dto.ChannelFilter{{
		Kind:        dto.FilterRequestPath,
		RequestPath: "/v1/chat/completions",
	}})
	require.True(t, ok)
	assert.Equal(t, dto.ChannelFilterKind(""), kind)

	ok, kind = ChannelSatisfiesFilters(custom, "gpt-4", []dto.ChannelFilter{{
		Kind:        dto.FilterRequestPath,
		RequestPath: "/v1/responses",
	}})
	assert.False(t, ok)
	assert.Equal(t, dto.FilterRequestPath, kind)
}

func TestChannelSatisfiesDedicatedSearchEndpointFilters(t *testing.T) {
	custom := &Channel{Id: 4, Type: constant.ChannelTypeAdvancedCustom}
	custom.SetOtherSettings(kitdto.ChannelOtherSettings{
		AdvancedCustom: &kitdto.AdvancedCustomConfig{
			Routes: []kitdto.AdvancedCustomRoute{
				{IncomingPath: "/v1/alpha/search", Models: []string{"gpt-6.1-sol"}},
				{IncomingPath: "/v1/tools/search", Models: []string{"deepseek-search"}},
				{IncomingPath: "/v1/tools/fetch", Models: []string{"deepseek-fetch"}},
			},
		},
	})

	tests := []struct {
		name      string
		channel   *Channel
		modelName string
		path      string
		want      bool
	}{
		{name: "OpenAI does not receive Codex alpha search", channel: &Channel{Type: constant.ChannelTypeOpenAI}, modelName: "gpt-6.1-sol", path: "/v1/alpha/search"},
		{name: "tested OpenAI search model is eligible", channel: &Channel{Type: constant.ChannelTypeOpenAI, Setting: common.GetPointer(`{"alpha_search_models":["gpt-6.1-sol"]}`)}, modelName: "gpt-6.1-sol", path: "/v1/alpha/search", want: true},
		{name: "untested model on search account is excluded", channel: &Channel{Type: constant.ChannelTypeOpenAI, Setting: common.GetPointer(`{"alpha_search_models":["gpt-6.1-sol"]}`)}, modelName: "gpt-6-astra", path: "/v1/alpha/search"},
		{name: "search opt-in does not change ordinary chat", channel: &Channel{Type: constant.ChannelTypeOpenAI, Setting: common.GetPointer(`{"alpha_search_models":["gpt-6.1-sol"]}`)}, modelName: "gpt-6-astra", path: "/v1/responses", want: true},
		{name: "Codex supports alpha search", channel: &Channel{Type: constant.ChannelTypeCodex}, modelName: "gpt-6.1-sol", path: "/v1/alpha/search", want: true},
		{name: "Sub2API supports alpha search", channel: &Channel{Type: constant.ChannelTypeSub2API}, modelName: "gpt-6.1-sol", path: "/v1/alpha/search", want: true},
		{name: "New API supports alpha search", channel: &Channel{Type: constant.ChannelTypeNewAPI}, modelName: "gpt-6.1-sol", path: "/v1/alpha/search", want: true},
		{name: "DeepSeek does not receive Codex alpha search", channel: &Channel{Type: constant.ChannelTypeDeepSeek}, modelName: "gpt-6.1-sol", path: "/v1/alpha/search"},
		{name: "configured Advanced Custom alpha route is eligible", channel: custom, modelName: "gpt-6.1-sol", path: "/v1/alpha/search", want: true},
		{name: "DeepSeek supports its tools search", channel: &Channel{Type: constant.ChannelTypeDeepSeek}, modelName: constant.DeepSeekSearchModel, path: "/v1/tools/search", want: true},
		{name: "DeepSeek supports its tools fetch", channel: &Channel{Type: constant.ChannelTypeDeepSeek}, modelName: constant.DeepSeekFetchModel, path: "/v1/tools/fetch", want: true},
		{name: "OpenAI does not receive DeepSeek tools search", channel: &Channel{Type: constant.ChannelTypeOpenAI}, modelName: constant.DeepSeekSearchModel, path: "/v1/tools/search"},
		{name: "Codex does not receive DeepSeek tools fetch", channel: &Channel{Type: constant.ChannelTypeCodex}, modelName: constant.DeepSeekFetchModel, path: "/v1/tools/fetch"},
		{name: "configured Advanced Custom tools route is eligible", channel: custom, modelName: constant.DeepSeekSearchModel, path: "/v1/tools/search", want: true},
		{name: "Advanced Custom route for another model is excluded", channel: custom, modelName: "gpt-6.1-sol", path: "/v1/tools/search"},
		{name: "ordinary OpenAI routes retain adaptor behavior", channel: &Channel{Type: constant.ChannelTypeOpenAI}, modelName: "gpt-4", path: "/v1/chat/completions", want: true},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			ok, kind := ChannelSatisfiesFilters(tc.channel, tc.modelName, []dto.ChannelFilter{{
				Kind:        dto.FilterRequestPath,
				RequestPath: tc.path,
			}})
			assert.Equal(t, tc.want, ok)
			if tc.want {
				assert.Empty(t, kind)
			} else {
				assert.Equal(t, dto.FilterRequestPath, kind)
			}
		})
	}
}
