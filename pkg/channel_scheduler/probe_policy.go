package channelscheduler

import "slices"

func probeUpstreamModel(state *channelState, routingModel string) string {
	if state.channel.ProbeUpstreamModels == nil {
		return routingModel
	}
	return state.channel.ProbeUpstreamModels[routingModel]
}

// Prefer the upstream's own spelling when a channel also declares aliases.
// Only one representative is used for idle probes of a channel/model/group.
func probeRoutingModel(state *channelState, upstreamModel string) string {
	chosen := ""
	for _, name := range state.channel.Models {
		if probeUpstreamModel(state, name) != upstreamModel {
			continue
		}
		if name == upstreamModel {
			return name
		}
		if chosen == "" || name < chosen {
			chosen = name
		}
	}
	return chosen
}

func (e *Engine) probeModelSelectedLocked(state *channelState, routingModel string) bool {
	upstream := probeUpstreamModel(state, routingModel)
	return upstream != "" && slices.Contains(e.config.ProbeModels, upstream)
}
