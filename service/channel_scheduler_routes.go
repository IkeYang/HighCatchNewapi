package service

import (
	"errors"

	"github.com/QuantumNous/new-api/common"
	channelscheduler "github.com/QuantumNous/new-api/pkg/channel_scheduler"
	"github.com/QuantumNous/new-api/setting/ratio_setting"
)

func PatchChannelSchedulerConfig(mode *string, interval *int, models ...*[]string) (uint64, error) {
	if channelSchedulerEngine == nil {
		return 0, errors.New("channel scheduler is not initialized")
	}
	return channelSchedulerEngine.PatchConfig(mode, interval, models...)
}

func PatchChannelSchedulerFirstEventTimeout(seconds int) (uint64, error) {
	if channelSchedulerEngine == nil {
		return 0, errors.New("channel scheduler is not initialized")
	}
	return channelSchedulerEngine.PatchFirstEventTimeout(seconds)
}

func PatchChannelSchedulerSettings(patch channelscheduler.ConfigPatch) (uint64, error) {
	if channelSchedulerEngine == nil {
		return 0, errors.New("channel scheduler is not initialized")
	}
	return channelSchedulerEngine.PatchSettings(patch)
}

func ChannelSchedulerRoutePlan(modelName, group string) (channelscheduler.RoutePlan, error) {
	if err := RefreshChannelScheduler(); err != nil {
		return channelscheduler.RoutePlan{}, err
	}
	return channelSchedulerEngine.RoutePlan(modelName, group, ratio_setting.RoutingMatchModelName(modelName), !common.MemoryCacheEnabled), nil
}

func GetChannelSchedulerProbePolicy() channelscheduler.ProbePolicy {
	if channelSchedulerEngine == nil {
		return channelscheduler.ProbePolicy{Models: []string{}, ReasoningEffort: "low"}
	}
	return channelSchedulerEngine.ProbePolicy()
}

func ChannelSchedulerProbePolicyCurrent(revision uint64) bool {
	return channelSchedulerEngine != nil && channelSchedulerEngine.ProbePolicy().Revision == revision
}
