package service

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"net/url"
	"os"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/constant"
	"github.com/QuantumNous/new-api/model"
	channelscheduler "github.com/QuantumNous/new-api/pkg/channel_scheduler"
	quarantine "github.com/QuantumNous/new-api/pkg/upstream_quarantine"
	"github.com/QuantumNous/new-api/setting/ratio_setting"
	"gorm.io/gorm"
)

var upstreamQuarantineOnce sync.Once
var upstreamQuarantineStore *quarantine.Store

func InitUpstreamQuarantine() {
	upstreamQuarantineOnce.Do(func() {
		path := os.Getenv("UPSTREAM_QUARANTINE_STATE_PATH")
		if path == "" {
			path = "/var/lib/new-api/upstream-quarantine.json"
		}
		upstreamQuarantineStore = quarantine.New(path)
		if err := model.LoadQuarantineChannelGates(); err != nil {
			common.SysError("quarantine channel gate could not be loaded")
		}
		if err := upstreamQuarantineStore.Load(); err != nil {
			common.SysError("upstream quarantine state could not be loaded; probing and admission are disabled")
			return
		}
		entries, _ := upstreamQuarantineStore.List()
		for _, e := range entries {
			if e.SourceChannelID > 0 && e.Status != "approved" {
				model.SetChannelQuarantined(e.SourceChannelID, true)
			}
		}
		if err := upstreamQuarantineStore.Reconcile(disableQuarantineSource, admitQuarantineUpstream); err != nil {
			common.SysError("upstream quarantine admission reconciliation requires attention")
		}
		if _, err := QuarantineProbeModelTargets(); err != nil {
			common.SysError("upstream quarantine protocol reconciliation requires attention")
		}
	})
}

func UpstreamQuarantineStore() *quarantine.Store { return upstreamQuarantineStore }

func SyncQuarantineProbePolicy() error {
	if upstreamQuarantineStore == nil {
		return quarantine.ErrUnavailable
	}
	policy := GetChannelSchedulerProbePolicy()
	unsupported := []string{}
	for _, name := range policy.Models {
		if !ProbeModelSupportsLow(name) {
			unsupported = append(unsupported, name)
		}
	}
	return upstreamQuarantineStore.SetProbePolicy(policy.Models, policy.Revision, unsupported)
}

type QuarantineProbeModelTarget struct {
	ID             int
	Name           string
	Channel        *model.Channel `json:"-"`
	SourceRevision uint64         `json:"-"`
}

func QuarantineProbeModelTargets() ([]QuarantineProbeModelTarget, error) {
	if upstreamQuarantineStore == nil {
		return []QuarantineProbeModelTarget{}, nil
	}
	targets, err := upstreamQuarantineStore.CatalogTargets()
	if err != nil {
		return nil, err
	}
	result := []QuarantineProbeModelTarget{}
	for _, target := range targets {
		var channel *model.Channel
		if target.SourceChannelID > 0 {
			channel, err = model.GetChannelById(target.SourceChannelID, true)
			if err != nil {
				if errors.Is(err, gorm.ErrRecordNotFound) {
					continue
				}
				return nil, err
			}
			marker, _ := channel.GetOtherInfo()["quarantine_pending_marker"].(string)
			if channel.Status != common.ChannelStatusQuarantined || marker != target.Marker || quarantineSourceFingerprint(channel) != target.SourceFingerprint {
				continue
			}
			if channel.Type == constant.ChannelTypeCodex && !channel.ChannelInfo.IsMultiKey {
				if err := upstreamQuarantineStore.EnableSourceProtocol(target.ID, target.Marker, target.SourceFingerprint); err != nil {
					return nil, err
				}
			}
		} else {
			channel = quarantineInputChannel(target.Config)
		}
		result = append(result, QuarantineProbeModelTarget{ID: target.ID, Name: target.Name, Channel: channel, SourceRevision: target.SourceRevision})
	}
	return result, nil
}

func UpdateQuarantineAvailableModels(id int, revision uint64, models []string) error {
	if upstreamQuarantineStore == nil {
		return quarantine.ErrUnavailable
	}
	return upstreamQuarantineStore.SetAvailableModelsAtRevision(id, revision, models)
}

func CheckQuarantineCatalogRevision(id int, revision uint64) error {
	if upstreamQuarantineStore == nil {
		return quarantine.ErrUnavailable
	}
	return upstreamQuarantineStore.CheckCatalogRevision(id, revision)
}

func CreateQuarantineUpstream(in quarantine.Input, monitor bool) (quarantine.Upstream, error) {
	if upstreamQuarantineStore == nil {
		return quarantine.Upstream{}, quarantine.ErrUnavailable
	}
	groups := ratio_setting.GetGroupRatioCopy()
	declared, err := quarantineEditedModels(in.Models, in.ModelMapping)
	if err != nil {
		return quarantine.Upstream{}, err
	}
	if len(in.Models) > 0 {
		in.DeclaredModels = declared
	}
	for _, group := range in.Groups {
		if _, ok := groups[group]; !ok {
			return quarantine.Upstream{}, errors.New("quarantine_invalid_groups")
		}
	}
	return upstreamQuarantineStore.Create(in, monitor)
}

// Fingerprint all routing/credential configuration, excluding counters and the
// status/approval marker that the quarantine workflow itself must change.
func quarantineSourceFingerprint(ch *model.Channel) string {
	config := struct {
		Type                                         int
		Key                                          string
		URL, Models, Group, Mapping, Other, Settings string
		Setting, Param, Header, Organization         *string
		Multi                                        bool
		Mode                                         constant.MultiKeyMode
	}{ch.Type, ch.Key, ch.GetBaseURL(), ch.Models, ch.Group, ch.GetModelMapping(), ch.Other, ch.OtherSettings, ch.Setting, ch.ParamOverride, ch.HeaderOverride, ch.OpenAIOrganization, ch.ChannelInfo.IsMultiKey, ch.ChannelInfo.MultiKeyMode}
	data, _ := common.Marshal(config)
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}

func ImportQuarantineChannel(id int, monitor bool) (quarantine.Upstream, error) {
	if upstreamQuarantineStore == nil {
		return quarantine.Upstream{}, quarantine.ErrUnavailable
	}
	channel, err := model.GetChannelById(id, true)
	if err != nil {
		return quarantine.Upstream{}, quarantine.ErrNotFound
	}
	unavailable := ""
	if channel.Type != constant.ChannelTypeOpenAI && channel.Type != constant.ChannelTypeNewAPI && channel.Type != constant.ChannelTypeCodex {
		unavailable = "probe_protocol_unsupported"
	}
	if channel.ChannelInfo.IsMultiKey {
		unavailable = "multikey_requires_split"
	}
	declared := channel.GetModels()
	var mapping map[string]string
	if raw := channel.GetModelMapping(); raw != "" {
		if err := common.UnmarshalJsonStr(raw, &mapping); err != nil {
			declared = []string{}
		}
	}
	for i, name := range declared {
		if actual, ok := mapping[name]; ok {
			declared[i] = actual
		}
	}
	slices.Sort(declared)
	declared = slices.Compact(declared)
	rate := 0.0
	if snap, err := ChannelSchedulerSnapshot(); err == nil {
		for _, ch := range snap.Channels {
			if ch.ID == id && ch.Rate != nil {
				rate = *ch.Rate
				break
			}
		}
	}
	publicURL := channel.GetBaseURL()
	if u, err := url.Parse(publicURL); err == nil {
		u.User = nil
		u.RawQuery = ""
		u.Fragment = ""
		publicURL = u.String()
	}
	in := quarantine.Input{Name: channel.Name, BaseURL: publicURL, Groups: strings.Split(channel.Group, ","), Multiplier: rate, Protocol: "responses", DeclaredModels: declared}
	return upstreamQuarantineStore.Import(id, quarantineSourceFingerprint(channel), in, monitor, disableQuarantineSource, unavailable)
}

func disableQuarantineSource(a quarantine.Admission) error {
	if a.SourceChannelID <= 0 {
		return errors.New("invalid source channel")
	}
	model.SetChannelQuarantined(a.SourceChannelID, true)
	err := model.DB.Transaction(func(tx *gorm.DB) error {
		var ch model.Channel
		if err := tx.First(&ch, a.SourceChannelID).Error; err != nil {
			return err
		}
		if quarantineSourceFingerprint(&ch) != a.SourceFingerprint {
			return errors.New("source configuration changed")
		}
		info := ch.GetOtherInfo()
		if existing, _ := info["quarantine_pending_marker"].(string); existing != "" && existing != a.Marker {
			return errors.New("source already quarantined")
		}
		info["quarantine_pending_marker"] = a.Marker
		ch.SetOtherInfo(info)
		if err := tx.Model(&model.Channel{}).Where("id = ?", ch.Id).Updates(map[string]any{"status": common.ChannelStatusQuarantined, "other_info": ch.OtherInfo}).Error; err != nil {
			return err
		}
		return tx.Model(&model.Ability{}).Where("channel_id = ?", ch.Id).Update("enabled", false).Error
	})
	if err == nil {
		model.InitChannelCache()
		_ = RefreshChannelScheduler()
	}
	return err
}

func ApproveQuarantineUpstream(id int, resultID string) (quarantine.Upstream, error) {
	if upstreamQuarantineStore == nil {
		return quarantine.Upstream{}, quarantine.ErrUnavailable
	}
	if err := SyncQuarantineProbePolicy(); err != nil {
		return quarantine.Upstream{}, err
	}
	return upstreamQuarantineStore.Approve(id, resultID, admitQuarantineUpstream, validateQuarantineAdmission)
}

func validateQuarantineAdmission(a quarantine.Admission) error {
	policy := GetChannelSchedulerProbePolicy()
	if a.Model != "" && (!slices.Contains(policy.Models, a.Model) || a.ProbeRevision != policy.Revision) {
		return errors.New("review model selection changed")
	}
	groups := ratio_setting.GetGroupRatioCopy()
	for _, group := range a.Config.Groups {
		if _, ok := groups[group]; !ok {
			return errors.New("group is no longer configured")
		}
	}
	if a.SourceChannelID <= 0 {
		return nil
	}
	ch, err := model.GetChannelById(a.SourceChannelID, true)
	if err != nil {
		return err
	}
	info := ch.GetOtherInfo()
	pending, _ := info["quarantine_pending_marker"].(string)
	approved, _ := info["quarantine_admission_marker"].(string)
	if pending == "" && approved == a.Marker {
		return nil
	}
	if ch.Status != common.ChannelStatusQuarantined || pending != a.Marker || quarantineSourceFingerprint(ch) != a.SourceFingerprint {
		return errors.New("quarantine source changed")
	}
	return nil
}

// All calls are serialized by the private store's admission lock. The opaque
// marker is persisted before SQL and reconciled transactionally after a crash.
func admitQuarantineUpstream(a quarantine.Admission) (int, error) {
	reviewedModel := a.Model
	if reviewedModel == "" {
		reviewedModel = quarantine.Model
	}
	var channel model.Channel
	err := model.DB.Transaction(func(tx *gorm.DB) error {
		if a.SourceChannelID > 0 {
			if err := tx.First(&channel, a.SourceChannelID).Error; err != nil {
				return err
			}
			info := channel.GetOtherInfo()
			pending, _ := info["quarantine_pending_marker"].(string)
			approved, _ := info["quarantine_admission_marker"].(string)
			if pending == "" && approved == a.Marker {
				return nil
			}
			if quarantineSourceFingerprint(&channel) != a.SourceFingerprint {
				return errors.New("source configuration changed")
			}
			if pending != a.Marker && approved != a.Marker {
				return errors.New("source review marker changed")
			}
			return nil
		}
		var rows []model.Channel
		if err := tx.Select("id", "other_info").Find(&rows).Error; err != nil {
			return err
		}
		for _, row := range rows {
			if marker, _ := row.GetOtherInfo()["quarantine_admission_marker"].(string); marker == a.Marker {
				if channel.Id != 0 {
					return errors.New("duplicate admission marker")
				}
				if err := tx.First(&channel, row.Id).Error; err != nil {
					return err
				}
			}
		}
		if channel.Id != 0 {
			if pending, _ := channel.GetOtherInfo()["quarantine_pending_marker"].(string); pending == "" {
				return nil
			}
			if channel.Key != a.Config.Key || channel.Name != a.Config.Name || channel.GetBaseURL() != a.Config.BaseURL || channel.Models != reviewedModel || channel.Group != strings.Join(a.Config.Groups, ",") {
				return errors.New("admitted channel configuration changed")
			}
			return nil
		}
		channel = *quarantineInputChannel(a.Config)
		channel.Models, channel.TestModel = reviewedModel, common.GetPointer(reviewedModel)
		channel.CreatedTime, channel.AutoBan = common.GetTimestamp(), common.GetPointer(0)
		channel.SetOtherInfo(map[string]any{"quarantine_admission_marker": a.Marker, "quarantine_pending_marker": a.Marker})
		if err := tx.Create(&channel).Error; err != nil {
			return err
		}
		return channel.AddAbilities(tx)
	})
	if err != nil {
		return 0, err
	}
	if pending, _ := channel.GetOtherInfo()["quarantine_pending_marker"].(string); pending == "" {
		model.SetChannelQuarantined(channel.Id, false)
		model.InitChannelCache()
		return channel.Id, nil
	}
	model.SetChannelQuarantined(channel.Id, true)
	if a.SourceChannelID == 0 {
		rate := a.Config.Multiplier
		if _, err = SetChannelSchedulerPolicy(channel.Id, channelscheduler.Policy{Mode: "auto", ManualRate: &rate, MaxConcurrency: a.Config.MaxConcurrency, Priority: &a.Config.Priority, Weight: a.Config.Weight}, "quarantine_manual_review"); err != nil {
			return 0, err
		}
	}
	if a.SourceChannelID > 0 {
		snapshot, snapErr := ChannelSchedulerSnapshot()
		if snapErr != nil {
			return 0, snapErr
		}
		for _, ch := range snapshot.Channels {
			if ch.ID == channel.Id && (ch.Policy.Mode == "paused" || ch.Policy.Mode == "drain") {
				policy := ch.Policy
				policy.Mode = "auto"
				if _, err = SetChannelSchedulerPolicy(channel.Id, policy, "quarantine_manual_review"); err != nil {
					return 0, err
				}
				break
			}
		}
	}
	if err = ResetChannelSchedulerAfterQuarantineReview(channel.Id, reviewedModel, a.Config.Groups); err != nil {
		return 0, err
	}
	err = model.DB.Transaction(func(tx *gorm.DB) error {
		var fresh model.Channel
		if err := tx.First(&fresh, channel.Id).Error; err != nil {
			return err
		}
		if a.SourceChannelID > 0 && quarantineSourceFingerprint(&fresh) != a.SourceFingerprint {
			return errors.New("source configuration changed")
		}
		info := fresh.GetOtherInfo()
		pending, _ := info["quarantine_pending_marker"].(string)
		approved, _ := info["quarantine_admission_marker"].(string)
		if pending != a.Marker && approved != a.Marker {
			return errors.New("source review marker changed")
		}
		delete(info, "quarantine_pending_marker")
		info["quarantine_admission_marker"] = a.Marker
		fresh.SetOtherInfo(info)
		if err := tx.Model(&model.Channel{}).Where("id = ?", fresh.Id).Updates(map[string]any{"status": common.ChannelStatusEnabled, "other_info": fresh.OtherInfo}).Error; err != nil {
			return err
		}
		return tx.Model(&model.Ability{}).Where("channel_id = ?", fresh.Id).Update("enabled", true).Error
	})
	if err != nil {
		return 0, err
	}
	model.SetChannelQuarantined(channel.Id, false)
	model.InitChannelCache()
	_ = RefreshChannelScheduler()
	return channel.Id, nil
}

func QuarantineProbeTarget(task quarantine.Task) (*model.Channel, error) {
	if err := SyncQuarantineProbePolicy(); err != nil {
		return nil, err
	}
	if upstreamQuarantineStore == nil || !upstreamQuarantineStore.Valid(task) {
		return nil, errors.New("quarantine probe canceled")
	}
	if task.SourceChannelID > 0 {
		ch, err := model.GetChannelById(task.SourceChannelID, true)
		if err != nil {
			if errors.Is(err, gorm.ErrRecordNotFound) {
				_, _ = upstreamQuarantineStore.PauseTask(task)
			}
			return nil, err
		}
		marker, _ := ch.GetOtherInfo()["quarantine_pending_marker"].(string)
		if ch.Status != common.ChannelStatusQuarantined || marker != task.Marker || quarantineSourceFingerprint(ch) != task.SourceFingerprint {
			_, _ = upstreamQuarantineStore.PauseTask(task)
			return nil, errors.New("quarantine source changed")
		}
		// The picker contains upstream IDs. A synthetic request must not remap
		// that ID through customer-facing aliases or reasoning suffix settings.
		ch.ModelMapping = nil
		return ch, nil
	}
	channel := quarantineInputChannel(task.Config)
	channel.Models, channel.ModelMapping = task.Model, nil
	return channel, nil
}

func quarantineInputChannel(in quarantine.Input) *model.Channel {
	weight := 1
	if in.Weight != nil {
		weight = *in.Weight
	}
	settings, _ := common.Marshal(map[string]string{"proxy": in.Proxy})
	mapping, _ := common.Marshal(in.ModelMapping)
	return &model.Channel{Type: constant.ChannelTypeOpenAI, Key: in.Key, Name: in.Name, BaseURL: common.GetPointer(in.BaseURL), Models: strings.Join(in.Models, ","), ModelMapping: common.GetPointer(string(mapping)), Group: strings.Join(in.Groups, ","), Status: common.ChannelStatusQuarantined, Setting: common.GetPointer(string(settings)), Priority: common.GetPointer(in.Priority), Weight: common.GetPointer(uint(weight))}
}

// PrepareQuarantineProbe refreshes expiring OAuth credentials before generation.
// Refresh and generation use the same configured proxy and never fall back to
// another channel. Only the claimed account can update its private fingerprint.
func PrepareQuarantineProbe(ctx context.Context, task *quarantine.Task) (*model.Channel, error) {
	ch, err := QuarantineProbeTarget(*task)
	if err != nil || ch.Type != constant.ChannelTypeCodex {
		return ch, err
	}
	key, err := parseCodexOAuthKey(ch.Key)
	if err != nil || strings.TrimSpace(key.AccessToken) == "" || strings.TrimSpace(key.AccountID) == "" {
		return nil, errors.New("quarantine oauth credential invalid")
	}
	expiry, err := time.Parse(time.RFC3339, key.Expired)
	if err == nil && time.Until(expiry) > 3*time.Minute {
		return ch, nil
	}
	if strings.TrimSpace(key.RefreshToken) == "" {
		return nil, errors.New("quarantine oauth refresh unavailable")
	}
	updated, err := upstreamQuarantineStore.RefreshTaskSource(*task, func() (string, error) {
		// Reload the unmodified record: probe targets remove model aliases.
		original, err := model.GetChannelById(task.SourceChannelID, true)
		if err != nil || original.Status != common.ChannelStatusQuarantined || quarantineSourceFingerprint(original) != task.SourceFingerprint {
			return "", errors.New("quarantine source changed")
		}
		marker, _ := original.GetOtherInfo()["quarantine_pending_marker"].(string)
		if marker != task.Marker {
			return "", errors.New("quarantine source changed")
		}
		refreshCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
		defer cancel()
		res, err := RefreshCodexOAuthTokenWithProxy(refreshCtx, key.RefreshToken, original.GetSetting().Proxy)
		if err != nil {
			return "", errors.New("quarantine oauth refresh failed")
		}
		if accountID, ok := ExtractCodexAccountIDFromJWT(res.AccessToken); ok && accountID != key.AccountID {
			return "", errors.New("quarantine oauth account changed")
		}
		var fields map[string]any
		if err := common.UnmarshalJsonStr(original.Key, &fields); err != nil {
			return "", errors.New("quarantine oauth credential invalid")
		}
		fields["access_token"], fields["refresh_token"] = res.AccessToken, res.RefreshToken
		fields["expired"], fields["last_refresh"] = res.ExpiresAt.Format(time.RFC3339), time.Now().Format(time.RFC3339)
		if _, exists := fields["expires_at"]; exists {
			fields["expires_at"] = fields["expired"]
		}
		encoded, err := common.Marshal(fields)
		if err != nil {
			return "", err
		}
		// Keep registry sync from interpreting this verified token rotation as
		// an administrator replacing the account and clearing its manual rate.
		channelSchedulerRefreshMu.Lock()
		defer channelSchedulerRefreshMu.Unlock()
		previousIdentity := schedulerCredentialFingerprint(original)
		err = model.DB.Transaction(func(tx *gorm.DB) error {
			var current model.Channel
			if err := tx.First(&current, original.Id).Error; err != nil {
				return err
			}
			currentMarker, _ := current.GetOtherInfo()["quarantine_pending_marker"].(string)
			if current.Status != common.ChannelStatusQuarantined || currentMarker != task.Marker || quarantineSourceFingerprint(&current) != task.SourceFingerprint {
				return errors.New("quarantine source changed")
			}
			// Include the previous key to reject concurrent credential updates.
			result := tx.Model(&model.Channel{}).Where(&model.Channel{Id: original.Id, Key: original.Key, Status: common.ChannelStatusQuarantined}).Update("key", string(encoded))
			if result.Error != nil {
				return result.Error
			}
			if result.RowsAffected != 1 {
				return errors.New("quarantine source changed")
			}
			return nil
		})
		if err != nil {
			return "", err
		}
		original.Key = string(encoded)
		if channelSchedulerEngine != nil {
			if err := channelSchedulerEngine.RotateQuarantinedCredential(original.Id, previousIdentity, schedulerCredentialFingerprint(original)); err != nil {
				return "", errors.New("quarantine credential policy persistence failed")
			}
		}
		return quarantineSourceFingerprint(original), nil
	})
	if err != nil {
		return nil, err
	}
	*task = updated
	return QuarantineProbeTarget(*task)
}

// Default deletion removes only the review record. Deleting a still-isolated
// original account requires the explicit guarded DeleteQuarantineSource path.
func DeleteQuarantineRecord(id int) error {
	if upstreamQuarantineStore == nil {
		return quarantine.ErrUnavailable
	}
	item, _, _, err := upstreamQuarantineStore.Results(id, 1, 1)
	if err != nil {
		return err
	}
	missing := false
	if item.SourceChannelID > 0 {
		_, err = model.GetChannelById(item.SourceChannelID, false)
		missing = errors.Is(err, gorm.ErrRecordNotFound)
		if err != nil && !missing {
			return quarantine.ErrUnavailable
		}
	}
	if err = upstreamQuarantineStore.Delete(id, missing); err != nil {
		return err
	}
	if missing {
		model.SetChannelQuarantined(item.SourceChannelID, false)
	}
	return nil
}

func DeleteQuarantineSource(id int) (int, error) {
	if upstreamQuarantineStore == nil {
		return 0, quarantine.ErrUnavailable
	}
	return upstreamQuarantineStore.DeleteSource(id, func(a quarantine.Admission) error {
		var proxy string
		channel, lookupErr := model.GetChannelById(a.SourceChannelID, false)
		if lookupErr != nil && !errors.Is(lookupErr, gorm.ErrRecordNotFound) {
			return quarantine.ErrUnavailable
		}
		if channel != nil {
			proxy = channel.GetSetting().Proxy
		}
		if err := model.DeleteQuarantinedChannel(a.SourceChannelID, a.Marker); err != nil {
			return quarantine.ErrNotReviewable
		}
		model.SetChannelQuarantined(a.SourceChannelID, false)
		model.InitChannelCache()
		if lookupErr != nil {
			ResetProxyClientCache()
		} else {
			InvalidateProxyClient(proxy)
		}
		_ = RefreshChannelScheduler()
		return nil
	})
}

func DecorateQuarantineSources(items []quarantine.Upstream) error {
	ids := []int{}
	for _, e := range items {
		if e.SourceChannelID > 0 {
			ids = append(ids, e.SourceChannelID)
		}
	}
	if len(ids) == 0 {
		return nil
	}
	var sources []model.Channel
	if err := model.DB.Select("id", "status", "other_info").Where("id IN ?", ids).Find(&sources).Error; err != nil {
		return err
	}
	byID := make(map[int]model.Channel, len(sources))
	for _, source := range sources {
		byID[source.Id] = source
	}
	for i := range items {
		items[i].CanDeleteSource = false
		if items[i].SourceChannelID <= 0 {
			continue
		}
		source, exists := byID[items[i].SourceChannelID]
		if !exists {
			items[i].SourceMissing = true
			items[i].CanDelete = true
			items[i].CanApprove = false
			continue
		}
		if source.Status == common.ChannelStatusQuarantined && upstreamQuarantineStore != nil {
			marker, _ := source.GetOtherInfo()["quarantine_pending_marker"].(string)
			items[i].CanDeleteSource = upstreamQuarantineStore.MayDeleteSource(items[i].ID, marker)
		}
	}
	return nil
}
