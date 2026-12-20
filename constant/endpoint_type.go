package constant

import "github.com/QuantumNous/new-api/relaykit/types"

// EndpointType moved to types with the conversion kit; aliases keep host
// code compiling unchanged.
type EndpointType = types.EndpointType

const (
	EndpointTypeOpenAI                = types.EndpointTypeOpenAI
	EndpointTypeOpenAIResponse        = types.EndpointTypeOpenAIResponse
	EndpointTypeOpenAIResponseCompact = types.EndpointTypeOpenAIResponseCompact
	EndpointTypeOpenAIAlphaSearch     = types.EndpointTypeOpenAIAlphaSearch
	EndpointTypeDeepSeekToolsSearch   = types.EndpointTypeDeepSeekToolsSearch
	EndpointTypeDeepSeekToolsFetch    = types.EndpointTypeDeepSeekToolsFetch
	EndpointTypeAnthropic             = types.EndpointTypeAnthropic
	EndpointTypeGemini                = types.EndpointTypeGemini
	EndpointTypeJinaRerank            = types.EndpointTypeJinaRerank
	EndpointTypeImageGeneration       = types.EndpointTypeImageGeneration
	EndpointTypeEmbeddings            = types.EndpointTypeEmbeddings
	EndpointTypeOpenAIVideo           = types.EndpointTypeOpenAIVideo
)

// Model names the distributor assigns to /v1/tools/search and /v1/tools/fetch,
// whose bodies carry no model. Channels serve the endpoints by listing them.
const (
	DeepSeekSearchModel = "deepseek-search"
	DeepSeekFetchModel  = "deepseek-fetch"
)

// RelayEndpointChannelSupport reports whether requestPath is a dedicated
// endpoint with an explicit channel-type allowlist, and whether channelType
// can relay it. Unknown paths use the existing adaptor rules.
func RelayEndpointChannelSupport(channelType int, requestPath string) (known, supported bool) {
	switch requestPath {
	case "/v1/alpha/search":
		switch channelType {
		case ChannelTypeCodex, ChannelTypeAdvancedCustom, ChannelTypeSub2API, ChannelTypeNewAPI:
			return true, true
		default:
			return true, false
		}
	case "/v1/tools/search", "/v1/tools/fetch":
		switch channelType {
		case ChannelTypeDeepSeek, ChannelTypeAdvancedCustom, ChannelTypeSub2API, ChannelTypeNewAPI:
			return true, true
		default:
			return true, false
		}
	default:
		return false, false
	}
}
