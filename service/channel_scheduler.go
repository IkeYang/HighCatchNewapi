package service

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io"
	"net/url"
	"os"
	"strings"
	"sync"
	"time"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/dto"
	"github.com/QuantumNous/new-api/model"
	channelscheduler "github.com/QuantumNous/new-api/pkg/channel_scheduler"
	"github.com/QuantumNous/new-api/setting/ratio_setting"
)

var channelSchedulerOnce sync.Once
var channelSchedulerEngine *channelscheduler.Engine
var channelSchedulerRefreshMu sync.Mutex

type schedulerPriceSnapshot struct {
	Channels []struct {
		ChannelID             int    `json:"channel_id"`
		CredentialFingerprint string `json:"credential_fingerprint"`
		ChannelName           string `json:"channel_name"`
		Host                  string `json:"host"`
		Status                string `json:"status"`
		Source                string `json:"billing_source"`
		FreshUntil            int64  `json:"fresh_until"`
		Billing               struct {
			Rate *float64 `json:"effective_rate_multiplier"`
		} `json:"billing"`
	} `json:"channels"`
}

func InitChannelScheduler() {
	channelSchedulerOnce.Do(func() {
		path := os.Getenv("CHANNEL_SCHEDULER_STATE_PATH")
		if path == "" {
			path = "/var/lib/new-api/channel-scheduler.json"
		}
		channelSchedulerEngine = channelscheduler.New(path)
		InitResponseStateOwners(path)
		InitConversationRecovery(path)
		if err := channelSchedulerEngine.Load(); err != nil {
			channelSchedulerEngine.SetStorageError()
			common.SysError("channel scheduler state could not be loaded; observation mode is active")
		}
		if err := RefreshChannelScheduler(); err != nil {
			common.SysError("channel scheduler could not read channels")
		}
		initChannelHealthObservation(path)
		go func() {
			ticker := time.NewTicker(5 * time.Second)
			defer ticker.Stop()
			for range ticker.C {
				if err := RefreshChannelScheduler(); err != nil {
					common.SysError("channel scheduler could not refresh channels")
				}
				if err := channelSchedulerEngine.Save(); err != nil {
					common.SysError("channel scheduler state could not be persisted")
				}
			}
		}()
	})
}

// RefreshChannelScheduler only reads non-secret channel metadata and the
// existing local billing snapshot. It never probes a billable upstream.
func RefreshChannelScheduler() error {
	if channelSchedulerEngine == nil {
		return errors.New("channel scheduler is not initialized")
	}
	channelSchedulerRefreshMu.Lock()
	defer channelSchedulerRefreshMu.Unlock()
	rows, err := model.GetAllChannels(0, -1, true, true)
	if err != nil {
		return err
	}
	var prices schedulerPriceSnapshot
	pricePath := os.Getenv("CHANNEL_SCHEDULER_PRICE_PATH")
	if pricePath == "" {
		pricePath = os.Getenv("UPSTREAM_BILLING_SNAPSHOT")
	}
	if pricePath == "" {
		pricePath = "/var/lib/new-api/upstream-billing.json"
	}
	if f, openErr := os.Open(pricePath); openErr == nil {
		data, readErr := io.ReadAll(io.LimitReader(f, 4*1024*1024+1))
		_ = f.Close()
		if readErr == nil && len(data) <= 4*1024*1024 {
			_ = common.Unmarshal(data, &prices)
		}
	}
	byID := make(map[int]int, len(prices.Channels))
	for index, item := range prices.Channels {
		byID[item.ChannelID] = index
	}
	channels := make([]channelscheduler.Channel, 0, len(rows))
	for _, row := range rows {
		identity := schedulerCredentialFingerprint(row)
		ch := channelscheduler.Channel{Identity: identity, ID: row.Id, Name: row.Name, Status: row.Status, Models: strings.Split(row.Models, ","), Groups: strings.Split(row.Group, ","), Priority: row.GetPriority(), Weight: row.GetWeight(), RateSource: "unknown"}
		// Apply a source concurrency cap on first discovery only. Never reset a
		// persisted operator override during subsequent refreshes.
		if row.Tag != nil && strings.HasPrefix(*row.Tag, "sub-") && strings.Contains(row.OtherSettings, "v7_initial_concurrency") {
			var opts struct {
				Limit int `json:"v7_initial_concurrency"`
			}
			if common.UnmarshalJsonStr(row.OtherSettings, &opts) == nil {
				ch.InitialConcurrency = opts.Limit
			}
		}
		ch.ProbePaths = schedulerTextProbePaths(row)
		ch.IsMultiKey = row.ChannelInfo.IsMultiKey
		ch.ProbeUpstreamModels = schedulerProbeUpstreamModels(row)
		if index, ok := byID[row.Id]; ok {
			p := prices.Channels[index]
			host := ""
			if row.BaseURL != nil {
				if parsed, parseErr := url.Parse(*row.BaseURL); parseErr == nil {
					host = strings.ToLower(parsed.Host)
				}
			}
			if p.Status == "ok" && p.ChannelName == row.Name && strings.EqualFold(p.Host, host) && host != "" && p.CredentialFingerprint == identity && p.Billing.Rate != nil && *p.Billing.Rate > 0 && *p.Billing.Rate <= 100 {
				ch.Rate = p.Billing.Rate
				ch.RateFreshUntil = p.FreshUntil
				ch.RateSource = p.Source
				if ch.RateSource == "" || ch.RateSource == "upstream_api" {
					ch.RateSource = "api"
				}
			}
		}
		channels = append(channels, ch)
	}
	channelSchedulerEngine.Sync(channels)
	return nil
}

// Identity never leaves the scheduler's private state file. Raw keys are not
// included in workbench responses, persisted history, or diagnostics.
func schedulerCredentialFingerprint(channel *model.Channel) string {
	base := ""
	if channel.BaseURL != nil {
		base = strings.TrimRight(strings.TrimSpace(*channel.BaseURL), "/")
	}
	digest := sha256.Sum256([]byte(base + "\x00" + channel.Key))
	return hex.EncodeToString(digest[:])
}

func ChannelSchedulerEnabled() bool {
	return channelSchedulerEngine != nil && channelSchedulerEngine.Enabled()
}

func ChannelSchedulerMaxAttempts() int { return 3 }

func ChannelSchedulerFirstEventTimeoutSeconds() int {
	if channelSchedulerEngine == nil {
		return 20
	}
	return channelSchedulerEngine.FirstEventTimeoutSeconds()
}

func SelectScheduledChannel(candidates []*model.Channel, modelName string, excluded map[int]bool, affinityID int, groups ...string) (*model.Channel, *channelscheduler.Lease, string) {
	channel, lease, reason, _ := selectScheduledChannelWithDecision(candidates, modelName, excluded, affinityID, groups...)
	return channel, lease, reason
}

func selectScheduledChannelWithDecision(candidates []*model.Channel, modelName string, excluded map[int]bool, affinityID int, groups ...string) (*model.Channel, *channelscheduler.Lease, string, *channelscheduler.SelectionDecision) {
	return selectScheduledChannelForRoute(candidates, modelName, excluded, affinityID, false, groups...)
}

func selectScheduledChannelForRoute(candidates []*model.Channel, modelName string, excluded map[int]bool, affinityID int, highCache bool, groups ...string) (*model.Channel, *channelscheduler.Lease, string, *channelscheduler.SelectionDecision) {
	return selectPoolRoute(nil, candidates, modelName, excluded, affinityID, highCache, groups...)
}

func selectPoolRoute(p *poolRequest, candidates []*model.Channel, modelName string, excluded map[int]bool, affinityID int, highCache bool, groups ...string) (*model.Channel, *channelscheduler.Lease, string, *channelscheduler.SelectionDecision) {
	if channelSchedulerEngine == nil {
		return nil, nil, "scheduler_unavailable", nil
	}
	ids := make([]int, 0, len(candidates))
	metricModel := modelName
	if len(candidates) > 0 && candidates[0] != nil {
		metricModel = schedulerHealthModel(candidates[0], modelName)
	}
	byID := make(map[int]*model.Channel, len(candidates))
	skip := make(map[int]bool, len(excluded))
	for id, value := range excluded {
		skip[id] = value
	}
	for _, ch := range candidates {
		if ch != nil {
			ids = append(ids, ch.Id)
			byID[ch.Id] = ch
		}
	}
	var choose channelscheduler.AdmittedSelector
	if p != nil {
		choose = p.initialChoice()
	}
	for range len(ids) {
		id, lease, reason, decision := channelSchedulerEngine.SelectAdmitted(ids, metricModel, skip, affinityID, highCache, choose, groups...)
		if lease == nil {
			return nil, nil, reason, decision
		}
		fresh, err := model.GetChannelById(id, true)
		original := byID[id]
		// Database revalidation prevents a stale route cache from using a channel
		// that was deleted, paused, or moved to another model/group meanwhile.
		if err == nil && !model.IsChannelQuarantined(id) && fresh.Status == common.ChannelStatusEnabled && fresh.Models == original.Models && fresh.Group == original.Group && fresh.Type == original.Type && channelSchedulerEngine.MatchesIdentity(id, schedulerCredentialFingerprint(fresh), fresh.Name) && schedulerCredentialFingerprint(fresh) == schedulerCredentialFingerprint(original) {
			return original, lease, reason, decision
		}
		group := ""
		if len(groups) > 0 {
			group = groups[0]
		}
		if decision != nil {
			decision.SelectionSource = "revalidation"
			for index := range decision.Candidates {
				if decision.Candidates[index].ChannelID == id {
					decision.Candidates[index].Selected = false
					decision.Candidates[index].Eligible = false
					decision.Candidates[index].Reason = "channel_changed_before_dispatch"
				}
			}
			channelSchedulerEngine.RecordDecision(id, metricModel, group, "channel_changed_before_dispatch", decision)
		}
		lease.Release()
		if p != nil {
			p.runtime.book.Cancel(p.reservation)
			p.runtime.book.Cancel(p.shadow)
			p.reservation, p.shadow = nil, nil
			choose = nil
			if plan := p.plan(); plan != nil && plan.ShortApplied {
				// Reselect from the remaining admitted set with its original quality guard.
				choose = p.initialChoice()
			}
		}
		skip[id] = true
		if err == nil {
			_ = RefreshChannelScheduler()
		}
	}
	return nil, nil, "no_eligible_capacity", nil
}

func AcquireScheduledChannel(id int, modelName string, existingAffinity bool, groups ...string) (*channelscheduler.Lease, string) {
	if channelSchedulerEngine == nil {
		return nil, "scheduler_unavailable"
	}
	fresh, err := model.GetChannelById(id, true)
	if err != nil || model.IsChannelQuarantined(id) || fresh.Status != common.ChannelStatusEnabled {
		return nil, "disabled"
	}
	if !channelSchedulerEngine.MatchesIdentity(id, schedulerCredentialFingerprint(fresh), fresh.Name) {
		if RefreshChannelScheduler() != nil {
			return nil, "scheduler_unavailable"
		}
	}
	return channelSchedulerEngine.Acquire(id, schedulerHealthModel(fresh, modelName), existingAffinity, groups...)
}

func AcquireScheduledCandidate(candidate *model.Channel, modelName string, existingAffinity bool, groups ...string) (*channelscheduler.Lease, string) {
	if candidate == nil || channelSchedulerEngine == nil {
		return nil, "scheduler_unavailable"
	}
	fresh, err := model.GetChannelById(candidate.Id, true)
	if err != nil || model.IsChannelQuarantined(candidate.Id) || fresh.Status != common.ChannelStatusEnabled {
		return nil, "disabled"
	}
	if fresh.Models != candidate.Models || fresh.Group != candidate.Group || fresh.Type != candidate.Type || schedulerCredentialFingerprint(fresh) != schedulerCredentialFingerprint(candidate) {
		_ = RefreshChannelScheduler()
		return nil, "channel_identity_changed"
	}
	if !channelSchedulerEngine.MatchesIdentity(candidate.Id, schedulerCredentialFingerprint(fresh), fresh.Name) {
		if RefreshChannelScheduler() != nil {
			return nil, "scheduler_unavailable"
		}
	}
	return channelSchedulerEngine.Acquire(candidate.Id, schedulerHealthModel(fresh, modelName), existingAffinity, groups...)
}

func AcquireScheduledNewSessionAffinity(candidate *model.Channel, modelName string, groups ...string) (*channelscheduler.Lease, string) {
	if candidate == nil || channelSchedulerEngine == nil {
		return nil, "scheduler_unavailable"
	}
	fresh, err := model.GetChannelById(candidate.Id, true)
	if err != nil || model.IsChannelQuarantined(candidate.Id) || fresh.Status != common.ChannelStatusEnabled {
		return nil, "disabled"
	}
	if fresh.Models != candidate.Models || fresh.Group != candidate.Group || fresh.Type != candidate.Type || schedulerCredentialFingerprint(fresh) != schedulerCredentialFingerprint(candidate) {
		_ = RefreshChannelScheduler()
		return nil, "channel_identity_changed"
	}
	if !channelSchedulerEngine.MatchesIdentity(candidate.Id, schedulerCredentialFingerprint(fresh), fresh.Name) {
		if RefreshChannelScheduler() != nil {
			return nil, "scheduler_unavailable"
		}
	}
	return channelSchedulerEngine.AcquireNewSessionAffinity(candidate.Id, schedulerHealthModel(fresh, modelName), groups...)
}

func ObserveScheduledAttempt(sample channelscheduler.AttemptSample) {
	if channelSchedulerEngine != nil {
		if channel, err := model.CacheGetChannel(sample.ChannelID); err == nil && channel != nil {
			sample.Model = schedulerHealthModel(channel, sample.Model)
			sample.RoutingModel = sample.Model
		}
		channelSchedulerEngine.Observe(sample)
	}
}

func TrackScheduledAttempt(id int, modelName string, groups ...string) *channelscheduler.Lease {
	if channelSchedulerEngine == nil {
		return nil
	}
	if channel, err := model.CacheGetChannel(id); err == nil && channel != nil {
		modelName = schedulerHealthModel(channel, modelName)
	}
	return channelSchedulerEngine.Track(id, modelName, groups...)
}

func ChannelSchedulerSnapshot() (channelscheduler.Snapshot, error) {
	if err := RefreshChannelScheduler(); err != nil {
		return channelscheduler.Snapshot{}, err
	}
	return channelSchedulerEngine.Snapshot(), nil
}

func ChannelSchedulerFormalPoolSnapshot() (channelscheduler.Snapshot, error) {
	if err := RefreshChannelScheduler(); err != nil {
		return channelscheduler.Snapshot{}, err
	}
	return channelSchedulerEngine.FormalPoolSnapshot(), nil
}

func ChannelSchedulerHistory(page, size, id int, eventType string) channelscheduler.History {
	if channelSchedulerEngine == nil {
		return channelscheduler.History{Items: []channelscheduler.Event{}, Page: page, PageSize: size}
	}
	return channelSchedulerEngine.History(page, size, id, eventType)
}

func SetChannelSchedulerConfig(config channelscheduler.Config) (uint64, error) {
	if channelSchedulerEngine == nil {
		return 0, errors.New("channel scheduler is not initialized")
	}
	return channelSchedulerEngine.SetConfig(config)
}

func SetChannelSchedulerPolicy(id int, policy channelscheduler.Policy, reason string) (uint64, error) {
	quarantineConfigPolicyMu.Lock()
	defer quarantineConfigPolicyMu.Unlock()
	return setChannelSchedulerPolicyLocked(id, policy, reason)
}

func setChannelSchedulerPolicyLocked(id int, policy channelscheduler.Policy, reason string) (uint64, error) {
	if err := RefreshChannelScheduler(); err != nil {
		return 0, err
	}
	return channelSchedulerEngine.SetPolicy(id, policy, reason)
}

func ClaimChannelSchedulerRecoveryProbe() (*channelscheduler.RecoveryProbeTask, error) {
	if err := RefreshChannelScheduler(); err != nil {
		return nil, err
	}
	task, _ := channelSchedulerEngine.ClaimBackgroundProbe()
	return task, nil
}

// Recheck the live channel, supported ability and current economic eligibility
// immediately before a paid probe; the claimed task carries no credentials.
func LoadChannelSchedulerProbeTarget(task channelscheduler.RecoveryProbeTask) (*model.Channel, error) {
	if err := RefreshChannelScheduler(); err != nil {
		return nil, err
	}
	if model.IsChannelQuarantined(task.ChannelID) {
		return nil, errors.New("quarantined channel cannot be probed by scheduler")
	}
	channel, err := model.GetChannelById(task.ChannelID, true)
	if err != nil || channel == nil || channel.Status != common.ChannelStatusEnabled || schedulerCredentialFingerprint(channel) != task.Identity || !channelSchedulerEngine.ValidateRecoveryProbe(task) {
		return nil, errors.New("recovery probe is no longer eligible")
	}
	if task.ProbeModel == "" || schedulerProbeUpstreamModels(channel)[task.RoutingModel] != task.ProbeModel {
		return nil, errors.New("probe model mapping changed")
	}
	if ok, _ := model.ChannelSatisfiesFilters(channel, task.Model, []dto.ChannelFilter{{Kind: dto.FilterRequestPath, RequestPath: task.RequestPath}}); !ok {
		return nil, errors.New("recovery probe protocol is unavailable")
	}
	for _, ability := range model.GetAllEnableAbilities() {
		if ability.ChannelId == task.ChannelID && ability.Group == task.Group && (ability.Model == task.Model || ability.Model == ratio_setting.RoutingMatchModelName(task.Model)) {
			return channel, nil
		}
	}
	return nil, errors.New("recovery probe model or group is unavailable")
}

func CompleteChannelSchedulerRecoveryProbe(task channelscheduler.RecoveryProbeTask, result channelscheduler.RecoveryProbeResult) bool {
	if channelSchedulerEngine == nil {
		return false
	}
	if err := RefreshChannelScheduler(); err != nil {
		result.Success, result.Canceled, result.Reason = false, true, "probe_revalidation_failed"
	}
	return channelSchedulerEngine.CompleteRecoveryProbe(task, result)
}

// Fixed gateways receive independent observations through the shared feed.
// A UI action must never enqueue a second, billable measurement.
func SchedulerProbesDisabled() bool {
	return FixedGateway() || os.Getenv("HC_V7_DISABLE_PROBES") == "true"
}

func RequestManualChannelSchedulerProbe(id int, modelName, group string) error {
	if SchedulerProbesDisabled() {
		return errors.New("probes_disabled")
	}
	if channelSchedulerEngine == nil {
		return errors.New("channel scheduler is not initialized")
	}
	if err := RefreshChannelScheduler(); err != nil {
		return err
	}
	return channelSchedulerEngine.RequestManualRecoveryProbe(id, modelName, group)
}
