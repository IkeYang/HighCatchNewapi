package service

import (
	"context"
	"errors"
	"regexp"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/model"
	"github.com/QuantumNous/new-api/pkg/channel_scheduler/pools"
	"github.com/google/uuid"
	"gorm.io/gorm"
)

type PoolCommand struct {
	Profile      string      `json:"profile"`
	Operation    string      `json:"operation"`
	Base         *int64      `json:"base_version"`
	Reason       string      `json:"reason"`
	Model        string      `json:"model"`
	Strategy     string      `json:"strategy"`
	Draft        string      `json:"draft_id"`
	Digest       string      `json:"input_digest"`
	Version      int64       `json:"target_version"`
	Mode         string      `json:"mode"`
	BP           int         `json:"rollout_bp"`
	Allow        []string    `json:"customer_allowlist"`
	Admission    string      `json:"admission"`
	All          bool        `json:"confirm_all"`
	Revision     string      `json:"credential_revision"`
	Channel      int         `json:"channel_id"`
	Actual       string      `json:"actual_model"`
	Round        string      `json:"round_id"`
	Set          string      `json:"test_set_version"`
	Kind         string      `json:"kind"`
	Batch        pools.Batch `json:"batch"`
	ImportDigest string      `json:"digest"`
}

type PoolAPIError struct {
	Code    string
	Status  int
	Version int64
}

func (e *PoolAPIError) Error() string               { return e.Code }
func poolConflict(code string, version int64) error { return &PoolAPIError{code, 409, version} }

var unsafePoolReason = regexp.MustCompile(`(?i)(?:\bsk-[a-z0-9_-]{6,}|bearer\s|authorization\s*[:=]|password\s*[:=]|x-sub-|-----begin|[a-z0-9+/=_-]{48,})`)

func validPoolReason(reason string) bool {
	return strings.TrimSpace(reason) != "" && utf8.RuneCountInString(reason) <= 160 && !strings.ContainsAny(reason, "\n\r\x00") && !unsafePoolReason.MatchString(reason)
}

func validatePoolPolicy(v *poolView, cfg pools.Config, policy pools.Policy, allowUnavailable bool) error {
	if err := policy.Validate(cfg.ID); err != nil {
		return err
	}
	if policy.Currency != v.Settings.Currency {
		return errors.New("currency_mismatch")
	}
	if cfg.Binding == nil {
		return errors.New("binding_required")
	}
	for _, m := range policy.Members {
		entry := v.Catalog[m.ID]
		if entry.ID != m.ID || entry.Revision != m.Revision {
			return poolConflict("credential_changed", cfg.Version)
		}
		if !slices.Contains(entry.Groups, cfg.Binding.Group) || !slices.Contains(entry.Models, policy.Model) || !entry.Supported {
			return errors.New("channel_not_authorized")
		}
		if !allowUnavailable && m.Role == "primary" && m.BP > 0 && (!entry.Enabled || cfg.Drained(policy.Model, m.ID)) {
			return errors.New("member_unavailable")
		}
	}
	return nil
}

func (r *poolRuntime) savedVersion(id, name string, version int64) (pools.Policy, error) {
	var row model.PoolRecord
	res := r.db.Where("kind = ? AND pool_id = ? AND model = ? AND version = ?", "version", id, name, version).Limit(1).Find(&row)
	if res.Error != nil {
		return pools.Policy{}, res.Error
	}
	var policy pools.Policy
	if res.RowsAffected == 0 || common.UnmarshalJsonStr(row.Document, &policy) != nil {
		return policy, errors.New("version_unavailable")
	}
	return policy, nil
}

func (r *poolRuntime) prepareChange(ctx context.Context, v *poolView, cfg pools.Config, action string, cmd PoolCommand, raw []byte) (*pools.Policy, *pools.Snapshot, error) {
	mc := cfg.Models[cmd.Model]
	var p *pools.Policy
	switch action {
	case "draft":
		next := pools.Defaults(cfg.ID)
		if common.Unmarshal(raw, &next) != nil {
			return nil, nil, errors.New("invalid_policy")
		}
		if next.Inherit {
			next.Rules = cfg.Defaults
		}
		if err := validatePoolPolicy(v, cfg, next, true); err != nil {
			return nil, nil, err
		}
		return &next, nil, nil
	case "publish":
		if mc.Draft == nil || cmd.Draft == "" || mc.DraftID != cmd.Draft || cmd.Digest == "" {
			return nil, nil, poolConflict("preview_stale", cfg.Version)
		}
		p = mc.Draft
	case "rollback":
		prior, err := r.savedVersion(cfg.ID, cmd.Model, cmd.Version)
		if err != nil {
			return nil, nil, err
		}
		p = &prior
	case "mode":
		if !slices.Contains([]string{pools.Off, pools.Shadow, pools.Active}, cmd.Mode) || cmd.Model == "" || cmd.BP < 0 || cmd.BP > 10000 || len(cmd.Allow) > 200 {
			return nil, nil, errors.New("invalid_mode")
		}
		for _, customer := range cmd.Allow {
			if len(customer) != 64 || !hexCustomer.MatchString(customer) {
				return nil, nil, errors.New("invalid_cohort")
			}
		}
		if cmd.Mode == pools.Off {
			return nil, nil, nil
		}
		if !ChannelSchedulerEnabled() || v.Settings.Stop || !r.leader() || !r.ledger.ready() {
			return nil, nil, poolConflict("engine_not_ready", cfg.Version)
		}
		p = cfg.Policy(cmd.Model)
		if p == nil || p.Strategy == "native" {
			return nil, nil, errors.New("publish_required")
		}
		if cmd.Mode == pools.Active && cmd.BP > mc.RolloutBP {
			now := r.now()
			d, err := r.dataset(r.db, cfg.ID, cmd.Model, now.Add(-15*time.Minute), now, freezeDataset)
			if err != nil {
				return nil, nil, err
			}
			if reason := d.freeze(cfg, cmd.Model, v.Settings); reason != "" {
				return nil, nil, poolConflict(reason, cfg.Version)
			}
		}
	default:
		return nil, nil, nil
	}
	if p == nil {
		return nil, nil, errors.New("invalid_policy")
	}
	active := action == "mode" && cmd.Mode == pools.Active || action != "mode" && mc.Mode.Mode == pools.Active
	if err := validatePoolPolicy(v, cfg, *p, !active); err != nil {
		return nil, nil, err
	}
	plan, err := r.preview(ctx, v, cfg, *p)
	if err != nil {
		return nil, nil, err
	}
	if action == "publish" && (plan.Digest != cmd.Digest || plan.Status == "failed") {
		return nil, nil, poolConflict("preview_stale", cfg.Version)
	}
	if r.requireActive && active && (p.Strategy != "auto" || !r.shortQuality[cfg.ID] || !plan.ShortApplied || slices.Contains(plan.Warnings, "paused_rescue")) {
		return nil, nil, poolConflict("active_plan_infeasible", cfg.Version)
	}
	if active && (plan.Plan == nil || plan.ValidUntil <= r.now().Unix() || p.Strategy == "fixed" && plan.Plan.Shortfall > 0) {
		return nil, nil, poolConflict("active_plan_infeasible", cfg.Version)
	}
	return p, plan, nil
}

var hexCustomer = regexp.MustCompile(`^[0-9a-f]{64}$`)

func (r *poolRuntime) changePool(tx *gorm.DB, v *poolView, cfg *pools.Config, action string, id int, cmd PoolCommand, p *pools.Policy, raw []byte, actor int, stage *shortImpact) (any, error) {
	mc := cfg.Models[cmd.Model]
	previousProfile := mc.Profile
	now := r.now().Unix()
	if mc.Mode.Mode == "" {
		mc.Mode.Mode = pools.Off
	}
	version := cfg.Version + 1
	if p != nil {
		if cfg.Binding == nil {
			return nil, errors.New("binding_required")
		}
		tok, err := poolBindingToken(tx, *cfg.Binding, now)
		if err != nil {
			return nil, err
		}
		if !poolModelAllowed(tok, p.Model) {
			return nil, errors.New("model_not_authorized")
		}
	}
	switch action {
	case "binding":
		var b pools.Binding
		if common.Unmarshal(raw, &b) != nil {
			return nil, errors.New("invalid_binding")
		}
		if err := r.bind(tx, v, cfg, b); err != nil {
			return nil, err
		}
	case "quality-mappings":
		if err := r.changeMappings(tx, v, cfg, raw, actor); err != nil {
			return nil, err
		}
	case "short-policy":
		if err := r.setShort(tx, v, cfg, cmd, raw, actor, stage); err != nil {
			return nil, err
		}
	case "profile":
		if err := r.setProfile(tx, cfg, cmd, now); err != nil {
			return nil, err
		}
	case "inputs":
		if err := r.writeOperations(tx, v, cfg, raw, now); err != nil {
			return nil, err
		}
	case "defaults":
		next := cfg.Defaults
		if common.Unmarshal(raw, &next) != nil || next.Validate(cfg.ID) != nil {
			return nil, errors.New("invalid_defaults")
		}
		for name, modelConfig := range cfg.Models {
			if modelConfig.Current != nil && modelConfig.Current.Inherit && modelConfig.Mode.Mode == pools.Active {
				return nil, poolConflict("stop_inheriting_models_first", cfg.Version)
			}
			if modelConfig.Draft != nil && modelConfig.Draft.Inherit {
				modelConfig.Draft.Rules = next
				modelConfig.DraftID = uuid.NewString()
				cfg.Models[name] = modelConfig
			}
		}
		cfg.Defaults = next
	case "draft":
		mc.Draft = p
		mc.DraftID = uuid.NewString()
		cfg.Models[p.Model] = mc
	case "publish", "rollback":
		mc.Current = p
		mc.Published = version
		mc.Draft = nil
		mc.DraftID = ""
		if p.Strategy == "native" {
			mc.Mode = pools.Mode{Mode: pools.Off}
		}
		cfg.Models[p.Model] = mc
		if err := storePoolRecord(tx, model.PoolRecord{KeyHash: poolHash("version", cfg.ID, p.Model, version), Kind: "version", Version: version, PoolID: cfg.ID, Model: p.Model, Reason: action, Stamp: now}, p); err != nil {
			return nil, err
		}
	case "mode":
		if cmd.Model == "*" && cmd.Mode == pools.Off && cmd.All {
			for name, c := range cfg.Models {
				c.Mode = pools.Mode{Mode: pools.Off}
				cfg.Models[name] = c
			}
		} else {
			if _, exists := cfg.Models[cmd.Model]; !exists {
				return nil, errors.New("model_not_configured")
			}
			mc.Mode = pools.Mode{Mode: cmd.Mode, RolloutBP: cmd.BP, Allow: cmd.Allow, OnEvidence: r.requireActive && cmd.Mode == pools.Active}
			if cmd.Mode != pools.Active {
				mc.RolloutBP = 0
				mc.Allow = nil
			}
			cfg.Models[cmd.Model] = mc
		}
	case "admission":
		entry := v.Catalog[id]
		if id <= 0 || cfg.Binding == nil || !slices.Contains(entry.Groups, cfg.Binding.Group) || cmd.Revision != entry.Revision || entry.Revision == "" {
			return nil, poolConflict("credential_changed", cfg.Version)
		}
		if cmd.Model == "*" && !cmd.All || cmd.Model != "*" && !slices.Contains(entry.Models, cmd.Model) || cmd.Admission != "accept" && cmd.Admission != "pool_drain" {
			return nil, errors.New("invalid_admission")
		}
		if cfg.Drains[cmd.Model] == nil {
			cfg.Drains[cmd.Model] = map[int]bool{}
		}
		if cmd.Admission == "pool_drain" {
			cfg.Drains[cmd.Model][id] = true
		} else {
			delete(cfg.Drains[cmd.Model], id)
		}
	case "quality-rechecks":
		if r.requireActive || SchedulerProbesDisabled() {
			return nil, errQualityRefreshDisabled
		}
		entry := v.Catalog[cmd.Channel]
		if cfg.Binding == nil || cmd.Channel <= 0 || entry.Revision != cmd.Revision || cmd.Revision == "" || !slices.Contains(entry.Groups, cfg.Binding.Group) || !slices.ContainsFunc(entry.Models, func(name string) bool { return entry.Actual(name) == cmd.Actual }) || !pools.ValidID(cmd.Round) || !pools.ValidID(cmd.Set) || len(cmd.Set) > 96 {
			return nil, errors.New("invalid_quality_target")
		}
		e := pools.Event{Pool: cfg.ID, Channel: cmd.Channel, Revision: cmd.Revision, Actual: cmd.Actual, Round: cmd.Round, TestSet: cmd.Set}
		if err := r.queueRecheck(tx, e, 2); err != nil {
			return nil, err
		}
	case "acknowledge":
		if cmd.Model == "" || !pools.ValidID(cmd.Kind) {
			return nil, errors.New("invalid_alert")
		}
	default:
		return nil, errors.New("unknown_operation")
	}
	configOnly := action == "short-policy" && (cmd.Operation == "draft" || !r.shortQuality[cfg.ID] && cfg.Profile == v.Configs[cfg.ID].Profile && cfg.Models[cmd.Model].Profile == previousProfile)
	if !configOnly && action != "draft" && action != "quality-rechecks" && action != "acknowledge" {
		cfg.RoutingVersion = version
	}
	cfg.Version = version
	rawCfg, err := poolDocument(cfg)
	if err != nil {
		return nil, err
	}
	if err = tx.Save(&model.PoolControl{Scope: cfg.ID, Version: version, Document: rawCfg}).Error; err != nil {
		return nil, err
	}
	return map[string]any{"version": version, "draft_id": mc.DraftID, "published_version": mc.Published, "pool_id": cfg.ID, "model": cmd.Model, "channel_id": id, "action": action}, nil
}

func (r *poolRuntime) changeGlobal(tx *gorm.DB, settings pools.Settings, action string, cmd PoolCommand, raw []byte, actor int) (any, error) {
	now := r.now()
	version := settings.Version + 1
	switch action {
	case "extra":
		var extra PoolExtra
		if common.Unmarshal(raw, &extra) != nil || extra.Amount <= 0 || extra.Amount > pools.MaxMoney || extra.Currency != settings.Currency || !extra.Expires.After(now) || pools.Day(extra.Expires.Add(-time.Nanosecond)) != pools.Day(now) {
			return nil, errors.New("invalid_extra")
		}
		extra.Actor = actor
		if err := storePoolRecord(tx, model.PoolRecord{KeyHash: poolHash("extra", version), Kind: "extra", Stamp: now.Unix(), Version: version}, extra); err != nil {
			return nil, err
		}
		if _, err := r.budget(tx, now); err != nil {
			return nil, err
		}
	case "settings":
		before := settings
		if common.Unmarshal(raw, &settings) != nil || settings.Validate() != nil {
			return nil, errors.New("invalid_settings")
		}
		if settings.Currency != before.Currency {
			var n int64
			if err := tx.Model(&model.PoolFact{}).Count(&n).Error; err != nil {
				return nil, err
			}
			if n > 0 {
				return nil, errors.New("currency_in_use")
			}
			if err := tx.Model(&model.PoolProbe{}).Count(&n).Error; err != nil {
				return nil, err
			}
			if n > 0 {
				return nil, errors.New("currency_in_use")
			}
		}
	case "commit":
		if cmd.ImportDigest == "" || cmd.ImportDigest != poolHash(cmd.Kind, cmd.Batch) {
			return nil, poolConflict("preview_stale", settings.Version)
		}
		return r.ingest(tx, cmd.Kind, cmd.Batch, true, nil)
	default:
		return nil, errors.New("unknown_operation")
	}
	settings.Version = version
	body, err := poolDocument(settings)
	if err != nil {
		return nil, err
	}
	if err = tx.Save(&model.PoolControl{Scope: "settings", Version: version, Document: body}).Error; err != nil {
		return nil, err
	}
	return settings, nil
}

func PoolWrite(ctx context.Context, actor int, action, id string, channel int, key string, body []byte) (any, error) {
	r := schedulerPools.Load()
	if r == nil {
		return nil, model.ErrPoolStandby
	}
	if actor <= 0 || !pools.ValidID(key) || len(key) < 8 {
		return nil, errors.New("idempotency_key_required")
	}
	if id != "" && !pools.ValidPool(id) {
		return nil, errors.New("invalid_pool")
	}
	var cmd PoolCommand
	if common.Unmarshal(body, &cmd) != nil || cmd.Base == nil || *cmd.Base < 0 || !validPoolReason(cmd.Reason) {
		return nil, errors.New("version_and_reason_required")
	}
	op := model.PoolOperation{OpID: poolHash("op", actor, key), Digest: poolHash(action, id, channel, body), Stamp: r.now().Unix()}
	r.mutation.Lock()
	defer r.mutation.Unlock()
	var prior model.PoolOperation
	found := r.db.Where("op_id = ?", op.OpID).Limit(1).Find(&prior)
	if found.Error != nil {
		return nil, found.Error
	}
	if found.RowsAffected > 0 {
		if prior.Digest != op.Digest {
			return nil, poolConflict("idempotency_conflict", 0)
		}
		var old any
		if err := common.UnmarshalJsonStr(prior.Result, &old); err != nil {
			return nil, err
		}
		return old, nil
	}
	if !r.leader() {
		return nil, model.ErrPoolStandby
	}
	v := r.view.Load()
	cfg := v.Configs[id]
	version := cfg.Version
	if id == "" {
		version = v.Settings.Version
	}
	if *cmd.Base != version {
		return nil, poolConflict("version_conflict", version)
	}
	if action == "inputs" {
		if err := r.checkStart(ctx, cfg, cmd, body); err != nil {
			return nil, err
		}
	}
	if action == "profile" {
		if r.requireActive {
			return nil, errors.New("use_combined_policy")
		}
		if err := r.validateProfile(v, cfg, cmd, body); err != nil {
			return nil, err
		}
	}
	p, plan, err := r.prepareChange(ctx, v, cfg, action, cmd, body)
	if err != nil {
		return nil, err
	}
	var output any
	var staged *shortImpact
	var finalView *poolView
	var finalPlans *poolPlanSet
	if r.requireActive && action == "short-policy" && cmd.Operation != "draft" {
		// Serialize only publication, never individual dispatches. A failure
		// on any model, audit or operation insert rolls back the entire edit.
		r.publication.Lock()
		defer r.publication.Unlock()
		r.refresh.Lock()
		defer r.refresh.Unlock()
		staged = &shortImpact{}
	}
	err = r.transaction(func(tx *gorm.DB) error {
		locked, err := readPoolControls(tx)
		if err != nil {
			return err
		}
		live := r.view.Load()
		locked.Catalog, locked.Markers, locked.equivalent = live.Catalog, live.Markers, live.equivalent
		cfg := locked.Configs[id]
		ver := cfg.Version
		if id == "" {
			ver = locked.Settings.Version
		}
		if ver != *cmd.Base {
			return poolConflict("version_conflict", ver)
		}
		if plan != nil && (plan.SettingsVersion != locked.Settings.Version || poolHash(v.Catalog) != poolHash(locked.Catalog)) {
			return poolConflict("preview_stale", ver)
		}
		before := v.Settings
		audit := map[string]any{"actor_id": actor, "action": action, "reason": cmd.Reason, "base_version": ver}
		if id != "" {
			audit["before"] = poolHash(v.Configs[id])
			output, err = r.changePool(tx, locked, &cfg, action, channel, cmd, p, body, actor, staged)
			if err == nil && staged != nil {
				finalPlans, err = r.stagePolicyPlans(tx, locked, cfg, staged)
				locked.Configs[id] = cfg
				finalView = locked
			}
			audit["after"] = poolHash(cfg)
			audit["admission"] = cmd.Admission
			audit["mode"] = cmd.Mode
			audit["rollout_bp"] = cmd.BP
			audit["target_version"] = cmd.Version
			audit["alert"] = cmd.Kind
			audit["original_mode"] = v.Configs[id].Models[cmd.Model].Mode.Mode
			if action == "profile" {
				audit["profile"] = cmd.Profile
				audit["previous_profile"] = v.Configs[id].SelectedProfile(cmd.Model)
				audit["input_digest"] = cmd.Digest
			}
			if action == "short-policy" && err == nil {
				audit["operation"] = cmd.Operation
				audit["input_digest"] = cmd.Digest
				audit["previous_profile"] = v.Configs[id].SelectedProfile(cmd.Model)
				audit["profile"] = cfg.SelectedProfile(cmd.Model)
				audit["previous_short_policy"] = v.Configs[id].ShortFor(cmd.Model)
				audit["short_policy"] = cfg.ShortFor(cmd.Model)
				audit["routing_version"] = cfg.RoutingVersion
				if draft, ok := v.Configs[id].ShortDrafts[cmd.Model]; ok {
					audit["previous_short_draft"] = draft
				}
				if cmd.Operation == "draft" {
					audit["short_draft"] = cfg.ShortDrafts[cmd.Model]
				}
			}
			if action == "inputs" && err == nil {
				change, _ := parseOperations(body)
				audit["operation"] = change.Action
				audit["inputs"] = change.Entries
				audit["edited_rate"] = change.SetRate
				audit["sub_rate"] = change.Rate
			}
		} else {
			audit["before"] = before
			output, err = r.changeGlobal(tx, locked.Settings, action, cmd, body, actor)
			audit["after"] = output
		}
		if err != nil {
			return err
		}
		if action != "commit" {
			ver++
		}
		if err := storePoolRecord(tx, model.PoolRecord{KeyHash: poolHash("audit", op.OpID), PoolID: id, ChannelID: channel, Model: cmd.Model, Kind: "audit", Reason: action, Version: ver, Stamp: op.Stamp}, audit); err != nil {
			return err
		}
		op.Result, err = poolDocument(output)
		if err != nil {
			return err
		}
		return tx.Create(&op).Error
	})
	if err != nil {
		return nil, err
	}
	if staged != nil {
		// Readers check routing versions across both immutable snapshots.
		// No DB lookup or interval with the old policy on a new plan.
		r.publishPlans(finalPlans)
		r.view.Store(finalView)
		r.signal()
		return output, nil
	}
	if err := r.reload(); err != nil {
		r.storageFault.Store(true)
		return nil, err
	}
	r.signal()
	if action == "inputs" && cmd.Operation == "start" && !ChannelSchedulerEnabled() {
		mode := "auto"
		if _, err := PatchChannelSchedulerConfig(&mode, nil); err != nil {
			return nil, errors.New("native_start_failed")
		}
		r.signal()
	}
	return output, nil
}

func PoolError(err error) (int, string, int64) {
	if errors.Is(err, errQualityRefreshDisabled) {
		return 503, "quality_refresh_disabled", 0
	}
	var api *PoolAPIError
	if errors.As(err, &api) {
		return api.Status, api.Code, api.Version
	}
	if errors.Is(err, model.ErrPoolStandby) {
		return 503, "scheduler_standby", 0
	}
	if err.Error() == "scope_denied" {
		return 403, "scope_denied", 0
	}
	if err.Error() == "invalid_lease" {
		return 409, "invalid_lease", 0
	}
	if err.Error() == "quality_fetch_pending" || err.Error() == "quality_fetch_cooldown" {
		return 409, err.Error(), 0
	}
	if err.Error() == "invalid_quality_interval" || err.Error() == "invalid_quality_control" {
		return 400, err.Error(), 0
	}
	if err.Error() == "quality_request_unavailable" {
		return 503, err.Error(), 0
	}
	if !pools.ValidID(err.Error()) || !strings.Contains(err.Error(), "_") {
		return 503, "storage_unavailable", 0
	}
	return 422, err.Error(), 0
}
