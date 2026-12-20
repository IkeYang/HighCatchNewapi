package service

import (
	"slices"
	"strings"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/constant"
	"github.com/QuantumNous/new-api/dto"
	"github.com/QuantumNous/new-api/model"
	kitdto "github.com/QuantumNous/new-api/relaykit/dto"
	"github.com/QuantumNous/new-api/setting/ratio_setting"
	hostreasoning "github.com/QuantumNous/new-api/setting/reasoning"
)

func schedulerHealthModel(channel *model.Channel, requested string) string {
	if slices.Contains(channel.GetModels(), requested) {
		return requested
	}
	if normalized := ratio_setting.RoutingMatchModelName(requested); normalized != "" && slices.Contains(channel.GetModels(), normalized) {
		return normalized
	}
	return requested
}

func ResetChannelSchedulerAfterQuarantineReview(id int, modelName string, groups []string) error {
	if err := RefreshChannelScheduler(); err != nil {
		return err
	}
	return channelSchedulerEngine.ResetReviewedModel(id, modelName, groups)
}

// A short text probe cannot verify image/audio/task-only capabilities. Keep
// those visible as unsupported instead of charging for the wrong operation.
func schedulerTextProbePaths(channel *model.Channel) map[string]string {
	paths := make(map[string]string)
	switch channel.Type {
	case constant.ChannelTypeMidjourney, constant.ChannelTypeMidjourneyPlus, constant.ChannelTypeSunoAPI, constant.ChannelTypeKling, constant.ChannelTypeJimeng, constant.ChannelTypeDoubaoVideo, constant.ChannelTypeVidu, constant.ChannelTypeTaskPlugin, constant.ChannelTypeSora, constant.ChannelTypeMokaAI:
		return paths
	}
	resolved := schedulerProbeUpstreamModels(channel)
	for _, name := range channel.GetModels() {
		upstream := resolved[name]
		if upstream == "" {
			continue
		}
		lower := strings.ToLower(upstream)
		if !ProbeModelSupportsLow(upstream) || common.IsImageGenerationModel(upstream) || slices.ContainsFunc([]string{"embedding", "embed", "rerank", "seedream", "whisper", "tts", "transcri", "sora", "video", "audio", "m3e", "bge-"}, func(fragment string) bool { return strings.Contains(lower, fragment) }) {
			continue
		}
		endpoints := common.GetEndpointTypesByChannelType(channel.Type, upstream)
		if config := channel.GetOtherSettings().AdvancedCustom; constant.IsAdvancedCustomChannel(channel.Type) && config != nil {
			endpoints = config.SupportedEndpointTypesForModel(name)
		}
		if strings.Contains(lower, "codex") && (channel.Type == constant.ChannelTypeOpenAI || channel.Type == constant.ChannelTypeSub2API || channel.Type == constant.ChannelTypeNewAPI) {
			endpoints = []constant.EndpointType{constant.EndpointTypeOpenAIResponse}
		}
		for _, endpoint := range endpoints {
			var path string
			switch endpoint {
			case constant.EndpointTypeOpenAI:
				path = "/v1/chat/completions"
			case constant.EndpointTypeOpenAIResponse:
				path = "/v1/responses"
			case constant.EndpointTypeAnthropic:
				continue // fixed low reasoning is not representable on this probe path
			default:
				continue
			}
			if allowed, _ := model.ChannelSatisfiesFilters(channel, name, []dto.ChannelFilter{{Kind: dto.FilterRequestPath, RequestPath: path}}); allowed {
				paths[name] = path
				break
			}
		}
	}
	return paths
}

// Resolve the actual wire model, including chained aliases and reasoning suffixes.
// Malformed or cyclic mappings have no automatic-probe capability.
func schedulerProbeUpstreamModels(channel *model.Channel) map[string]string {
	out := make(map[string]string)
	var mapping map[string]string
	if raw := channel.GetModelMapping(); raw != "" && common.UnmarshalJsonStr(raw, &mapping) != nil {
		return out
	}
	for _, name := range channel.GetModels() {
		current := name
		seen := map[string]bool{name: true}
		valid := true
		for {
			next, exists := mapping[current]
			base := hostreasoning.BaseModelName(current)
			if (!exists || next == "") && base != current {
				next, exists = mapping[base]
			}
			if !exists || next == "" || next == current {
				break
			}
			if seen[next] {
				valid = false
				break
			}
			seen[next] = true
			current = next
		}
		if valid {
			out[name] = hostreasoning.BaseModelName(current)
		}
	}
	return out
}

// Conservatively admit names whose text protocol supports the requested low effort.
// A synchronized catalog is not a claim that every listed modality supports it.
func ProbeModelSupportsLow(name string) bool {
	lower := strings.ToLower(name)
	if common.IsImageGenerationModel(name) || slices.ContainsFunc([]string{"embedding", "embed", "rerank", "whisper", "tts", "audio", "image", "video", "sora"}, func(part string) bool { return strings.Contains(lower, part) }) {
		return false
	}
	return strings.HasPrefix(lower, "gpt-5") || strings.HasPrefix(lower, "gpt-6") || kitdto.IsOpenAIReasoningOModel(lower) || strings.Contains(lower, "codex")
}
