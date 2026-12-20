package service

import (
	"errors"
	"os"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/dto"
	"github.com/QuantumNous/new-api/model"
	scheduler "github.com/QuantumNous/new-api/pkg/channel_scheduler"
	quarantine "github.com/QuantumNous/new-api/pkg/upstream_quarantine"
	"github.com/QuantumNous/new-api/setting/ratio_setting"
)

var channelObservationStore *scheduler.ObservationStore

func initChannelHealthObservation(schedulerPath string) {
	path := os.Getenv("CHANNEL_HEALTH_OBSERVATION_STATE_PATH")
	if path == "" {
		path = schedulerPath + ".health-observation.json"
	}
	channelObservationStore = scheduler.NewObservationStore(path)
	if channelObservationStore.Load() != nil {
		common.SysError("channel health observation state could not be loaded; observation probes are disabled")
	}
}

func SyncChannelHealthObservation() error {
	if channelObservationStore == nil || channelSchedulerEngine == nil {
		return scheduler.ErrObservationUnavailable
	}
	if err := RefreshChannelScheduler(); err != nil {
		return err
	}
	candidates, reason := channelSchedulerEngine.HealthObservationCandidates()
	return channelObservationStore.Sync(candidates, GetChannelSchedulerProbePolicy(), reason)
}
func ChannelHealthObservationSnapshot() (scheduler.ObservationSnapshot, error) {
	if err := SyncChannelHealthObservation(); err != nil {
		return scheduler.ObservationSnapshot{}, err
	}
	return channelObservationStore.Snapshot()
}
func SetChannelHealthObservationInterval(seconds int) error {
	if channelObservationStore == nil {
		return scheduler.ErrObservationUnavailable
	}
	return channelObservationStore.SetInterval(seconds)
}
func RequestChannelHealthObservation(id int) error {
	if err := SyncChannelHealthObservation(); err != nil {
		return err
	}
	return channelObservationStore.Request(id)
}

type ChannelHealthObservationTask struct {
	Observation scheduler.ObservationTask
	Lease       scheduler.RecoveryProbeTask
}

func ClaimChannelHealthObservation() (*ChannelHealthObservationTask, error) {
	if err := SyncChannelHealthObservation(); err != nil {
		return nil, err
	}
	task, err := channelObservationStore.Claim()
	if err != nil || task == nil {
		return nil, err
	}
	lease, err := channelSchedulerEngine.ClaimHealthObservation(task.Target)
	if err != nil {
		if retryErr := channelObservationStore.Retry(*task); retryErr != nil {
			return nil, retryErr
		}
		return nil, nil
	}
	return &ChannelHealthObservationTask{Observation: *task, Lease: *lease}, nil
}
func LoadChannelHealthObservationTarget(task ChannelHealthObservationTask) (*model.Channel, error) {
	if err := SyncChannelHealthObservation(); err != nil {
		return nil, err
	}
	if !channelObservationStore.Valid(task.Observation) || !channelSchedulerEngine.ValidateHealthObservation(task.Lease) || model.IsChannelQuarantined(task.Lease.ChannelID) {
		return nil, scheduler.ErrObservationTarget
	}
	channel, err := model.GetChannelById(task.Lease.ChannelID, true)
	if err != nil || channel == nil || channel.ChannelInfo.IsMultiKey || channel.Status != common.ChannelStatusEnabled || schedulerCredentialFingerprint(channel) != task.Lease.Identity || schedulerProbeUpstreamModels(channel)[task.Lease.RoutingModel] != task.Lease.ProbeModel {
		return nil, scheduler.ErrObservationTarget
	}
	if allowed, _ := model.ChannelSatisfiesFilters(channel, task.Lease.RoutingModel, []dto.ChannelFilter{{Kind: dto.FilterRequestPath, RequestPath: task.Lease.RequestPath}}); !allowed {
		return nil, scheduler.ErrObservationTarget
	}
	for _, ability := range model.GetAllEnableAbilities() {
		if ability.ChannelId == channel.Id && ability.Group == task.Lease.Group && (ability.Model == task.Lease.RoutingModel || ability.Model == ratio_setting.RoutingMatchModelName(task.Lease.RoutingModel)) {
			return channel, nil
		}
	}
	return nil, scheduler.ErrObservationTarget
}
func CompleteChannelHealthObservation(task ChannelHealthObservationTask, result quarantine.Result) error {
	defer channelSchedulerEngine.ReleaseHealthObservation(task.Lease)
	if _, err := LoadChannelHealthObservationTarget(task); err != nil {
		result = quarantine.Result{Reason: "canceled"}
	}
	return channelObservationStore.Complete(task.Observation, result)
}
func QuarantineObservedChannel(id int) (quarantine.Upstream, error) {
	snapshot, err := ChannelHealthObservationSnapshot()
	if err != nil {
		return quarantine.Upstream{}, err
	}
	known := false
	for _, row := range snapshot.Channels {
		if row.ChannelID == id {
			known = true
			break
		}
	}
	if !known {
		for _, row := range snapshot.Results {
			if row.ChannelID == id {
				known = true
				break
			}
		}
	}
	if !known {
		return quarantine.Upstream{}, errors.New("health_observation_target_unavailable")
	}
	// The existing durable import transaction sets the routing gate first and
	// disables all source abilities. Approval still requires quarantine review.
	item, err := ImportQuarantineChannel(id, true)
	if err != nil {
		return quarantine.Upstream{}, err
	}
	_ = SyncChannelHealthObservation()
	return item, nil
}
