package service

import (
	"crypto/sha256"
	"encoding/binary"
	"errors"
	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/constant"
	"github.com/QuantumNous/new-api/model"
	channelscheduler "github.com/QuantumNous/new-api/pkg/channel_scheduler"
	quarantine "github.com/QuantumNous/new-api/pkg/upstream_quarantine"
	"github.com/QuantumNous/new-api/setting/ratio_setting"
	"gorm.io/gorm"
	gormlogger "gorm.io/gorm/logger"
	"maps"
	"net"
	"net/url"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode"
)

// Serialize edits of a quarantined source with the existing scheduler policy
// endpoint. The private helper avoids recursively acquiring this lock.
var quarantineConfigPolicyMu sync.Mutex

func quarantineEditablePolicy(id int) (channelscheduler.ChannelView, error) {
	snapshot, err := ChannelSchedulerSnapshot()
	if err != nil {
		return channelscheduler.ChannelView{}, quarantine.ErrUnavailable
	}
	for _, current := range snapshot.Channels {
		if current.ID == id {
			return current, nil
		}
	}
	return channelscheduler.ChannelView{}, quarantine.ErrNotFound
}

// This is an opaque JS-safe optimistic concurrency token, not a credential
// fingerprint. It also changes for policy or effective-price updates outside
// quarantine so an old all-fields form cannot overwrite newer settings.
func quarantineEditRevision(revision uint64, current channelscheduler.ChannelView) uint64 {
	encoded, _ := common.Marshal([]any{revision, current.Policy, current.Rate, current.Priority, current.Weight})
	digest := sha256.Sum256(encoded)
	return binary.BigEndian.Uint64(digest[:8]) & ((1 << 53) - 1)
}

type QuarantineProxyConfig struct {
	Enabled     bool   `json:"enabled"`
	Protocol    string `json:"protocol"`
	Host        string `json:"host"`
	Port        int    `json:"port"`
	Username    string `json:"username"`
	HasPassword bool   `json:"has_password"`
}
type QuarantineEditConfig struct {
	ID                int                   `json:"id"`
	Revision          uint64                `json:"revision"`
	ChannelType       int                   `json:"channel_type"`
	Name              string                `json:"name"`
	BaseURL           string                `json:"base_url"`
	Groups            []string              `json:"groups"`
	Multiplier        float64               `json:"multiplier"`
	Protocol          string                `json:"protocol"`
	Models            []string              `json:"models"`
	ModelMapping      map[string]string     `json:"model_mapping"`
	MaxConcurrency    int                   `json:"max_concurrency"`
	Priority          int64                 `json:"priority"`
	Weight            int                   `json:"weight"`
	HasKey            bool                  `json:"has_key"`
	CredentialKind    string                `json:"credential_kind"`
	Proxy             QuarantineProxyConfig `json:"proxy"`
	MonitoringEnabled bool                  `json:"monitoring_enabled"`
}
type QuarantineProxyPatch struct {
	Enabled  *bool   `json:"enabled"`
	Protocol *string `json:"protocol"`
	Host     *string `json:"host"`
	Port     *int    `json:"port"`
	Username *string `json:"username"`
	Password *string `json:"password"`
}
type QuarantineEditInput struct {
	Revision       *uint64               `json:"revision"`
	Name           *string               `json:"name"`
	BaseURL        *string               `json:"base_url"`
	Groups         *[]string             `json:"groups"`
	Multiplier     *float64              `json:"multiplier"`
	Protocol       *string               `json:"protocol"`
	Models         *[]string             `json:"models"`
	ModelMapping   *map[string]string    `json:"model_mapping"`
	MaxConcurrency *int                  `json:"max_concurrency"`
	Priority       *int64                `json:"priority"`
	Weight         *int                  `json:"weight"`
	Key            *string               `json:"key"`
	Proxy          *QuarantineProxyPatch `json:"proxy"`
}

func quarantineEditableSource(state quarantine.EditableState) (*model.Channel, error) {
	if state.SourceChannelID == 0 {
		return nil, nil
	}
	ch, err := model.GetChannelById(state.SourceChannelID, true)
	if err != nil {
		return nil, quarantine.ErrNotFound
	}
	marker, _ := ch.GetOtherInfo()["quarantine_pending_marker"].(string)
	if ch.Status != common.ChannelStatusQuarantined || marker != state.Marker || quarantineSourceFingerprint(ch) != state.SourceFingerprint {
		return nil, quarantine.ErrNotReviewable
	}
	return ch, nil
}
func quarantineProxyView(raw string) (QuarantineProxyConfig, error) {
	result := QuarantineProxyConfig{Protocol: "http", Port: 8080}
	if raw == "" {
		return result, nil
	}
	u, _, err := common.ParseProxyURLRuntime(raw)
	if err != nil || u == nil {
		return result, errors.New("quarantine_invalid_proxy")
	}
	result.Enabled, result.Protocol, result.Host = true, u.Scheme, u.Hostname()
	if u.Port() == "" {
		result.Port = 1080
		if u.Scheme == "http" {
			result.Port = 80
		}
		if u.Scheme == "https" {
			result.Port = 443
		}
	} else {
		result.Port, err = strconv.Atoi(u.Port())
		if err != nil {
			return result, errors.New("quarantine_invalid_proxy")
		}
	}
	if u.User != nil {
		result.Username = u.User.Username()
		password, _ := u.User.Password()
		result.HasPassword = password != ""
	}
	return result, nil
}
func quarantineEditView(state quarantine.EditableState, ch *model.Channel) (QuarantineEditConfig, string, string, error) {
	in := state.Config
	view := QuarantineEditConfig{ID: state.ID, Revision: state.Revision, ChannelType: constant.ChannelTypeOpenAI, Name: in.Name, BaseURL: in.BaseURL, Groups: slices.Clone(in.Groups), Multiplier: in.Multiplier, Protocol: in.Protocol, Models: slices.Clone(in.Models), ModelMapping: maps.Clone(in.ModelMapping), MaxConcurrency: in.MaxConcurrency, Priority: in.Priority, Weight: 1, CredentialKind: "api_key", MonitoringEnabled: state.MonitoringEnabled}
	if in.Weight != nil {
		view.Weight = *in.Weight
	}
	if view.Models == nil {
		view.Models = slices.Clone(state.AvailableModels)
	}
	key, proxy := in.Key, in.Proxy
	if ch != nil {
		view.ChannelType, view.Name, view.BaseURL = ch.Type, ch.Name, ch.GetBaseURL()
		parsed, parseErr := url.Parse(view.BaseURL)
		if parseErr != nil || parsed.User != nil || parsed.RawQuery != "" || parsed.Fragment != "" {
			return view, "", "", errors.New("quarantine_invalid_url")
		}
		view.Groups, view.Models = strings.Split(ch.Group, ","), ch.GetModels()
		view.Priority, view.Weight = ch.GetPriority(), ch.GetWeight()
		key, proxy = ch.Key, ch.GetSetting().Proxy
		view.ModelMapping = map[string]string{}
		if raw := ch.GetModelMapping(); raw != "" && common.UnmarshalJsonStr(raw, &view.ModelMapping) != nil {
			return view, "", "", errors.New("quarantine_invalid_mapping")
		}
		if ch.Type == constant.ChannelTypeCodex {
			view.CredentialKind = "oauth"
		} else if ch.Type != constant.ChannelTypeOpenAI && ch.Type != constant.ChannelTypeNewAPI {
			view.CredentialKind = "unsupported"
		}
		if ch.ChannelInfo.IsMultiKey {
			view.CredentialKind = "unsupported"
		}
		current, err := quarantineEditablePolicy(ch.Id)
		if err != nil {
			return view, "", "", err
		}
		view.Revision = quarantineEditRevision(state.Revision, current)
		view.MaxConcurrency = current.Policy.MaxConcurrency
		view.Multiplier = 0
		if current.Rate != nil {
			view.Multiplier = *current.Rate
		}
		if current.Policy.Priority != nil {
			view.Priority = *current.Policy.Priority
		}
		if current.Policy.Weight != nil {
			view.Weight = *current.Policy.Weight
		}
	}
	if view.Models == nil {
		view.Models = []string{}
	}
	if view.ModelMapping == nil {
		view.ModelMapping = map[string]string{}
	}
	view.HasKey = key != ""
	var err error
	view.Proxy, err = quarantineProxyView(proxy)
	return view, key, proxy, err
}
func GetQuarantineEditConfig(id int) (QuarantineEditConfig, error) {
	if upstreamQuarantineStore == nil {
		return QuarantineEditConfig{}, quarantine.ErrUnavailable
	}
	state, err := upstreamQuarantineStore.Editable(id)
	if err != nil {
		return QuarantineEditConfig{}, err
	}
	ch, err := quarantineEditableSource(state)
	if err != nil {
		return QuarantineEditConfig{}, err
	}
	view, _, _, err := quarantineEditView(state, ch)
	return view, err
}
func patchQuarantineProxy(old string, patch *QuarantineProxyPatch) (string, error) {
	if patch == nil {
		return old, nil
	}
	view, err := quarantineProxyView(old)
	if err != nil {
		return "", err
	}
	if patch.Enabled != nil {
		view.Enabled = *patch.Enabled
	}
	if !view.Enabled {
		return "", nil
	}
	password := ""
	if old != "" {
		parsed, _, _ := common.ParseProxyURLRuntime(old)
		if parsed != nil && parsed.User != nil {
			password, _ = parsed.User.Password()
		}
	}
	if patch.Protocol != nil {
		view.Protocol = *patch.Protocol
	}
	if patch.Host != nil {
		view.Host = strings.TrimSpace(*patch.Host)
	}
	if patch.Port != nil {
		view.Port = *patch.Port
	}
	if patch.Username != nil {
		view.Username = *patch.Username
	}
	if patch.Password != nil && *patch.Password != "" {
		password = *patch.Password
	}
	if !slices.Contains([]string{"http", "https", "socks5", "socks5h"}, view.Protocol) || view.Host == "" || len(view.Host) > 253 || strings.ContainsAny(view.Host, "/?#@") || strings.ContainsFunc(view.Host, unicode.IsSpace) || view.Port < 1 || view.Port > 65535 || len(view.Username) > 512 || len(password) > 4096 || strings.ContainsFunc(view.Username+password, unicode.IsControl) {
		return "", errors.New("quarantine_invalid_proxy")
	}
	host := strings.Trim(view.Host, "[]")
	if strings.Contains(host, ":") && net.ParseIP(host) == nil {
		return "", errors.New("quarantine_invalid_proxy")
	}
	u := &url.URL{Scheme: view.Protocol, Host: net.JoinHostPort(host, strconv.Itoa(view.Port))}
	if view.Username != "" || password != "" {
		u.User = url.UserPassword(view.Username, password)
	}
	if _, err := common.ParseProxyURLStrict(u.String()); err != nil {
		return "", errors.New("quarantine_invalid_proxy")
	}
	return u.String(), nil
}
func quarantineEditedModels(models []string, mapping map[string]string) ([]string, error) {
	valid := func(value string) bool {
		return value != "" && len(value) <= 255 && strings.TrimSpace(value) == value && !strings.Contains(value, ",") && !strings.ContainsFunc(value, unicode.IsControl)
	}
	if len(models) > 4096 || len(mapping) > 4096 || len(strings.Join(models, ",")) > 128<<10 {
		return nil, errors.New("quarantine_invalid_models")
	}
	for from, to := range mapping {
		if !valid(from) || !valid(to) {
			return nil, errors.New("quarantine_invalid_mapping")
		}
	}
	result := []string{}
	for _, original := range models {
		if !valid(original) {
			return nil, errors.New("quarantine_invalid_models")
		}
		name := original
		seen := map[string]bool{}
		for {
			if seen[name] {
				return nil, errors.New("quarantine_invalid_mapping")
			}
			seen[name] = true
			next, exists := mapping[name]
			if !exists || next == name {
				break
			}
			name = next
		}
		result = append(result, name)
	}
	slices.Sort(result)
	return slices.Compact(result), nil
}
func normalizeQuarantineOAuthKey(raw string) (string, error) {
	var fields map[string]any
	if len(raw) > 64<<10 || common.UnmarshalJsonStr(raw, &fields) != nil || fields == nil {
		return "", errors.New("quarantine_invalid_oauth_credentials")
	}
	if fields["account_id"] == nil {
		fields["account_id"] = fields["chatgpt_account_id"]
	}
	if fields["expired"] == nil {
		fields["expired"] = fields["expires_at"]
	}
	for _, name := range []string{"access_token", "account_id"} {
		value, ok := fields[name].(string)
		if !ok || strings.TrimSpace(value) == "" || strings.ContainsFunc(value, unicode.IsControl) {
			return "", errors.New("quarantine_invalid_oauth_credentials")
		}
	}
	for _, name := range []string{"refresh_token", "id_token", "email", "expired"} {
		if fields[name] == nil {
			delete(fields, name)
			continue
		}
		value, ok := fields[name].(string)
		if !ok || strings.ContainsFunc(value, unicode.IsControl) {
			return "", errors.New("quarantine_invalid_oauth_credentials")
		}
		if name == "expired" && value != "" {
			if _, err := time.Parse(time.RFC3339, value); err != nil {
				return "", errors.New("quarantine_invalid_oauth_credentials")
			}
		}
	}
	fields["type"] = "codex"
	encoded, err := common.Marshal(fields)
	if err != nil {
		return "", errors.New("quarantine_invalid_oauth_credentials")
	}
	return string(encoded), nil
}
func UpdateQuarantineConfig(id int, patch QuarantineEditInput) (quarantine.Upstream, error) {
	if upstreamQuarantineStore == nil {
		return quarantine.Upstream{}, quarantine.ErrUnavailable
	}
	if patch.Revision == nil {
		return quarantine.Upstream{}, quarantine.ErrNotReviewable
	}
	state, err := upstreamQuarantineStore.Editable(id)
	if err != nil {
		return quarantine.Upstream{}, err
	}
	ch, err := quarantineEditableSource(state)
	if err != nil {
		return quarantine.Upstream{}, err
	}
	view, oldKey, oldProxy, err := quarantineEditView(state, ch)
	if err != nil {
		return quarantine.Upstream{}, err
	}
	if *patch.Revision != view.Revision {
		return quarantine.Upstream{}, quarantine.ErrNotReviewable
	}
	before := view
	if patch.Name != nil {
		view.Name = strings.TrimSpace(*patch.Name)
	}
	if patch.BaseURL != nil {
		view.BaseURL = strings.TrimRight(strings.TrimSpace(*patch.BaseURL), "/")
	}
	if patch.Groups != nil {
		view.Groups = slices.Clone(*patch.Groups)
	}
	if patch.Multiplier != nil {
		view.Multiplier = *patch.Multiplier
	}
	if patch.Protocol != nil {
		view.Protocol = *patch.Protocol
	}
	if patch.Models != nil {
		view.Models = slices.Clone(*patch.Models)
	}
	if patch.ModelMapping != nil {
		view.ModelMapping = maps.Clone(*patch.ModelMapping)
	}
	if patch.MaxConcurrency != nil {
		view.MaxConcurrency = *patch.MaxConcurrency
	}
	if patch.Priority != nil {
		view.Priority = *patch.Priority
	}
	if patch.Weight != nil {
		view.Weight = *patch.Weight
	}
	if view.ChannelType == constant.ChannelTypeCodex && view.Protocol != "responses" {
		return quarantine.Upstream{}, errors.New("quarantine_invalid_protocol")
	}
	key := oldKey
	if patch.Key != nil && strings.TrimSpace(*patch.Key) != "" {
		key = strings.TrimSpace(*patch.Key)
		if view.CredentialKind == "unsupported" {
			return quarantine.Upstream{}, errors.New("quarantine_credential_type_unsupported")
		}
		if view.CredentialKind == "oauth" {
			key, err = normalizeQuarantineOAuthKey(key)
			if err != nil {
				return quarantine.Upstream{}, err
			}
		} else if len(key) > 8192 || strings.ContainsFunc(key, unicode.IsControl) {
			return quarantine.Upstream{}, errors.New("quarantine_invalid_input")
		}
	}
	proxy, err := patchQuarantineProxy(oldProxy, patch.Proxy)
	if err != nil {
		return quarantine.Upstream{}, err
	}
	declared, err := quarantineEditedModels(view.Models, view.ModelMapping)
	if err != nil {
		return quarantine.Upstream{}, err
	}
	in := quarantine.Input{Name: view.Name, BaseURL: view.BaseURL, Key: key, Groups: view.Groups, Multiplier: view.Multiplier, Protocol: view.Protocol, Proxy: proxy, Models: view.Models, ModelMapping: view.ModelMapping, MaxConcurrency: view.MaxConcurrency, Priority: view.Priority, Weight: common.GetPointer(view.Weight), DeclaredModels: declared}
	validation := in
	validation.Key = "private-key-validated-separately"
	// Existing imported accounts can have an unknown price. Metadata edits must
	// preserve that state rather than manufacture a positive/manual multiplier.
	unknownRate := ch != nil && before.Multiplier == 0 && view.Multiplier == 0
	if unknownRate {
		validation.Multiplier = 1
	}
	if err := quarantine.ValidateInput(validation); err != nil {
		return quarantine.Upstream{}, err
	}
	groups := ratio_setting.GetGroupRatioCopy()
	for _, name := range view.Groups {
		if _, ok := groups[name]; !ok {
			return quarantine.Upstream{}, errors.New("quarantine_invalid_groups")
		}
	}
	policy := channelscheduler.Policy{Mode: "auto", Priority: &view.Priority, Weight: &view.Weight, MaxConcurrency: view.MaxConcurrency}
	if !unknownRate {
		policy.ManualRate = &view.Multiplier
	}
	if ch != nil {
		current, err := quarantineEditablePolicy(ch.Id)
		if err != nil {
			return quarantine.Upstream{}, err
		}
		if quarantineEditRevision(state.Revision, current) != before.Revision {
			return quarantine.Upstream{}, quarantine.ErrNotReviewable
		}
		policy = current.Policy
		if patch.Multiplier != nil && view.Multiplier != before.Multiplier {
			policy.ManualRate = &view.Multiplier
		}
		if patch.Priority != nil && view.Priority != before.Priority {
			policy.Priority = &view.Priority
		}
		if patch.Weight != nil && view.Weight != before.Weight {
			policy.Weight = &view.Weight
		}
		if patch.MaxConcurrency != nil && view.MaxConcurrency != before.MaxConcurrency {
			policy.MaxConcurrency = view.MaxConcurrency
		}
	}
	if err := channelscheduler.ValidatePolicy(policy); err != nil {
		return quarantine.Upstream{}, errors.New("quarantine_invalid_policy")
	}
	if reflect.DeepEqual(before, view) && key == oldKey && proxy == oldProxy {
		item, _, _, readErr := upstreamQuarantineStore.Results(id, 1, 1)
		return item, readErr
	}
	var candidate *model.Channel
	if ch != nil {
		copy := *ch
		candidate = &copy
		candidate.Name, candidate.BaseURL, candidate.Key = view.Name, common.GetPointer(view.BaseURL), key
		candidate.Group, candidate.Models = strings.Join(view.Groups, ","), strings.Join(view.Models, ",")
		mapping, marshalErr := common.Marshal(view.ModelMapping)
		if marshalErr != nil {
			return quarantine.Upstream{}, errors.New("quarantine_invalid_mapping")
		}
		candidate.ModelMapping = common.GetPointer(string(mapping))
		if patch.Priority != nil && view.Priority != before.Priority {
			candidate.Priority = &view.Priority
		}
		if patch.Weight != nil && view.Weight != before.Weight {
			candidate.Weight = common.GetPointer(uint(view.Weight))
		}
		settings := map[string]any{}
		if ch.Setting != nil && *ch.Setting != "" && common.UnmarshalJsonStr(*ch.Setting, &settings) != nil {
			return quarantine.Upstream{}, errors.New("quarantine_invalid_settings")
		}
		settings["proxy"] = proxy
		encoded, marshalErr := common.Marshal(settings)
		if marshalErr != nil {
			return quarantine.Upstream{}, errors.New("quarantine_invalid_settings")
		}
		candidate.Setting = common.GetPointer(string(encoded))
		if err := candidate.ValidateSettings(); err != nil {
			return quarantine.Upstream{}, errors.New("quarantine_invalid_settings")
		}
	}
	item, err := upstreamQuarantineStore.Edit(id, state.Revision, func(current quarantine.EditableState) (quarantine.Input, string, string, error) {
		if current.SourceFingerprint != state.SourceFingerprint {
			return in, "", "", quarantine.ErrNotReviewable
		}
		if candidate == nil {
			return in, "", "", nil
		}
		quarantineConfigPolicyMu.Lock()
		defer quarantineConfigPolicyMu.Unlock()
		currentPolicy, err := quarantineEditablePolicy(candidate.Id)
		if err != nil {
			return in, "", "", err
		}
		if quarantineEditRevision(current.Revision, currentPolicy) != before.Revision {
			return in, "", "", quarantine.ErrNotReviewable
		}
		// A matching quarantined source is updated in a transaction. Its rebuilt
		// abilities inherit status 4 and remain disabled throughout the edit.
		// GORM's error trace can interpolate bound key/proxy values; suppress SQL
		// traces for this credential-bearing transaction and return fixed errors.
		err = model.DB.Session(&gorm.Session{Logger: model.DB.Logger.LogMode(gormlogger.Silent)}).Transaction(func(tx *gorm.DB) error {
			var fresh model.Channel
			if err := tx.First(&fresh, candidate.Id).Error; err != nil {
				return quarantine.ErrNotFound
			}
			marker, _ := fresh.GetOtherInfo()["quarantine_pending_marker"].(string)
			if fresh.Status != common.ChannelStatusQuarantined || marker != current.Marker || quarantineSourceFingerprint(&fresh) != current.SourceFingerprint {
				return quarantine.ErrNotReviewable
			}
			if fresh.Name == candidate.Name && fresh.GetBaseURL() == candidate.GetBaseURL() && fresh.Key == candidate.Key && fresh.Models == candidate.Models && fresh.GetModelMapping() == candidate.GetModelMapping() && fresh.Group == candidate.Group && fresh.GetPriority() == candidate.GetPriority() && fresh.GetWeight() == candidate.GetWeight() && reflect.DeepEqual(fresh.Setting, candidate.Setting) {
				return nil
			}
			values := map[string]any{"name": candidate.Name, "base_url": candidate.BaseURL, "key": candidate.Key, "models": candidate.Models, "model_mapping": candidate.ModelMapping, "group": candidate.Group, "priority": candidate.Priority, "weight": candidate.Weight, "setting": candidate.Setting}
			result := tx.Model(&model.Channel{}).Where(&model.Channel{Id: fresh.Id, Status: common.ChannelStatusQuarantined, Key: fresh.Key}).Updates(values)
			if result.Error != nil {
				return errors.New("quarantine_edit_failed")
			}
			if result.RowsAffected != 1 {
				return quarantine.ErrNotReviewable
			}
			return candidate.UpdateAbilities(tx)
		})
		if err != nil {
			return in, "", "", err
		}
		if _, err := setChannelSchedulerPolicyLocked(candidate.Id, policy, "quarantine_config_updated"); err != nil {
			return in, "", "", quarantine.ErrUnavailable
		}
		in.Key = ""
		unavailable := ""
		if view.CredentialKind == "unsupported" {
			unavailable = "probe_protocol_unsupported"
		}
		if candidate.ChannelInfo.IsMultiKey {
			unavailable = "multikey_requires_split"
		}
		return in, quarantineSourceFingerprint(candidate), unavailable, nil
	})
	if err != nil {
		return quarantine.Upstream{}, err
	}
	InvalidateProxyClient(oldProxy)
	if candidate != nil {
		model.InitChannelCache()
		_ = RefreshChannelScheduler()
	}
	return item, nil
}
