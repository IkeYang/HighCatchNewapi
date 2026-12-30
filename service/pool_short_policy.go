package service

import (
	"bytes"
	"context"
	"errors"
	"io"
	"os"
	"slices"
	"strconv"
	"time"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/model"
	"github.com/QuantumNous/new-api/pkg/channel_scheduler/pools"
	"gorm.io/gorm"
)

func strictQuality(raw []byte, out any) error {
	d := common.NewJSONStreamDecoder(bytes.NewReader(raw))
	d.DisallowUnknownFields()
	if len(raw) > 8192 || d.Decode(out) != nil || d.Decode(new(any)) != io.EOF {
		return errors.New("invalid_quality_request")
	}
	return nil
}

// Check presence as well as range. Missing switches and omitted zero thresholds
// must not silently disable protection or change the meaning of a saved draft.
func completePolicy(raw []byte, p *pools.ShortPolicy) bool {
	if p == nil || !p.Valid() {
		return false
	}
	var fields struct {
		Policy map[string]any `json:"policy"`
	}
	if common.Unmarshal(raw, &fields) != nil || len(fields.Policy) != 16 {
		return false
	}
	for _, key := range []string{"alpha", "up", "y0", "y50", "y80", "y90", "top", "fastOn", "fastX", "fastN", "fastCap", "stopOn", "stopX", "stopN", "openN", "step"} {
		if fields.Policy[key] == nil {
			return false
		}
	}
	return true
}

type shortVersion struct {
	Unset      bool              `json:"unset,omitempty"`
	Version    int64             `json:"version"`
	Model      string            `json:"model"`
	Policy     pools.ShortPolicy `json:"policy"`
	Inherit    bool              `json:"inherit"`
	Actor      int               `json:"actor_id"`
	Stamp      int64             `json:"stamp_ms"`
	Generation int64             `json:"generation"`
}

func (r *poolRuntime) shortConfig(cfg pools.Config) (any, error) {
	defaults := map[string]pools.ShortPolicy{}
	for _, id := range pools.IDs {
		defaults[id] = pools.ShortDefaults(id)
	}
	models, applied := []string{}, []string{}
	overrides := map[string]pools.ShortPolicy{}
	for name, mc := range cfg.Models {
		if mc.Current == nil || mc.Current.Strategy != "auto" {
			continue
		}
		models = append(models, name)
		if mc.Short != nil {
			overrides[name] = *mc.Short
		}
		if p := r.currentPlan(cfg.ID, name); p != nil && p.Version == cfg.RoutingVersion && p.ValidUntil > r.now().Unix() && p.ShortApplied && r.usesShort(cfg, name) {
			applied = append(applied, name)
		}
	}
	slices.Sort(models)
	slices.Sort(applied)
	versions := []shortVersion{}
	if cfg.Binding != nil {
		var rows []model.PoolRecord
		if err := r.db.Select("document").Where("pool_id = ? AND kind = ? AND version >= ?", cfg.ID, "short_version", cfg.Binding.Generation).Order("version DESC").Limit(100).Find(&rows).Error; err != nil {
			return nil, err
		}
		for _, row := range rows {
			var item shortVersion
			if common.UnmarshalJsonStr(row.Document, &item) != nil {
				return nil, errors.New("record_unavailable")
			}
			if item.Generation == cfg.Binding.Generation {
				versions = append(versions, item)
			}
		}
	}
	out := map[string]any{"version": cfg.Version, "group": cfg.ShortFor("*"), "models": models, "overrides": overrides, "defaults": defaults, "drafts": cfg.ShortDrafts, "versions": versions, "enabled": r.shortQuality[cfg.ID], "applied": applied}
	if common.QualityLab {
		out["lab"] = true
		if path := os.Getenv("QUALITY_ARCHIVE_PATH"); path != "" {
			ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
			defer cancel()
			archive, _ := readQualityFile(ctx, r.now(), &r.replays.archive, path, 2)
			out["archive"] = archiveRanges(archive, cfg, models)
		}
	}
	return out, nil
}

// The archive opens at its original capture time, independently per model.
func archiveRanges(f *qualityFile, cfg pools.Config, models []string) map[string][2]int64 {
	ranges := map[string][2]int64{}
	if f == nil || cfg.Binding == nil {
		return ranges
	}
	for b, line := range f.streams {
		if b.Pool != cfg.ID || b.Generation != strconv.FormatInt(cfg.Binding.Generation, 10) ||
			!slices.Contains(models, b.Model) || len(line) == 0 {
			continue
		}
		window := ranges[b.Model]
		if window[0] == 0 || line[0].at < window[0] {
			window[0] = line[0].at
		}
		window[1] = max(window[1], line[len(line)-1].at+1)
		ranges[b.Model] = window
	}
	return ranges
}

type shortCommand struct {
	Model     string             `json:"model"`
	Base      *int64             `json:"base_version"`
	Operation string             `json:"operation"`
	Policy    *pools.ShortPolicy `json:"policy"`
	Target    int64              `json:"target_version"`
	Digest    string             `json:"input_digest"`
	Reason    string             `json:"reason"`
}
type shortImpact struct {
	Digest    string               `json:"input_digest"`
	Targets   []string             `json:"targets"`
	Preserved []string             `json:"preserved"`
	Warnings  []string             `json:"warnings"`
	Before    map[string][]float64 `json:"before"`
	Changes   map[string][]float64 `json:"shares"`
	Next      shortVersion         `json:"next"`
}

func (r *poolRuntime) checkShort(tx *gorm.DB, v *poolView, cfg pools.Config, raw []byte, writing bool) (shortImpact, error) {
	out := shortImpact{Targets: []string{}, Preserved: []string{}, Warnings: []string{}, Before: map[string][]float64{}, Changes: map[string][]float64{}}
	var cmd shortCommand
	bad := errors.New("invalid_short_policy")
	if strictQuality(raw, &cmd) != nil || cmd.Base == nil || cmd.Model == "" || !pools.ValidPool(cfg.ID) || cfg.Binding == nil {
		return out, bad
	}
	if *cmd.Base != cfg.Version {
		return out, poolConflict("version_conflict", cfg.Version)
	}
	if writing && !validPoolReason(cmd.Reason) {
		return out, bad
	}
	now := r.now()
	token, err := poolBindingToken(tx, *cfg.Binding, now.Unix())
	if err != nil {
		return out, err
	}
	next := shortVersion{Model: cmd.Model, Generation: cfg.Binding.Generation, Version: cfg.Version + 1}
	if cmd.Operation != "rollback" && cmd.Target != 0 {
		return out, bad
	}
	switch cmd.Operation {
	case "save", "draft":
		if !completePolicy(raw, cmd.Policy) {
			return out, bad
		}
		next.Policy = *cmd.Policy
	case "inherit":
		if cmd.Policy != nil || cmd.Model == "*" || cfg.Models[cmd.Model].Short == nil {
			return out, bad
		}
		next.Inherit = true
		next.Policy = cfg.ShortFor("*")
	case "rollback":
		if cmd.Policy != nil || cmd.Target < cfg.Binding.Generation || cmd.Target > cfg.Version {
			return out, bad
		}
		var row model.PoolRecord
		result := tx.Where("kind = ? AND pool_id = ? AND model = ? AND version = ?", "short_version", cfg.ID, cmd.Model, cmd.Target).Limit(1).Find(&row)
		if result.Error != nil {
			return out, result.Error
		}
		var old shortVersion
		if result.RowsAffected != 1 || common.UnmarshalJsonStr(row.Document, &old) != nil || old.Generation != next.Generation || old.Model != cmd.Model || old.Version != cmd.Target || !old.Policy.Valid() {
			return out, errors.New("version_unavailable")
		}
		next.Unset = old.Unset
		next.Policy, next.Inherit = old.Policy, old.Inherit
		if next.Inherit {
			next.Policy = cfg.ShortFor("*")
		}
	default:
		return out, bad
	}
	out.Next = next
	for name, mc := range cfg.Models {
		if mc.Current == nil || mc.Current.Strategy != "auto" {
			continue
		}
		if cmd.Model == name || cmd.Model == "*" && mc.Short == nil {
			out.Targets = append(out.Targets, name)
		} else {
			out.Preserved = append(out.Preserved, name)
		}
	}
	slices.Sort(out.Targets)
	slices.Sort(out.Preserved)
	if len(out.Targets) == 0 && cmd.Model != "*" {
		return out, errors.New("no_automatic_policy")
	}
	if !r.shortQuality[cfg.ID] {
		out.Warnings = append(out.Warnings, "real_traffic_disabled")
	}
	set := r.plans.Load()
	evidence := r.qualityEvidence.Load()
	inputs := []string{}
	for _, name := range out.Targets {
		if !poolModelAllowed(token, name) {
			return out, errors.New("model_not_authorized")
		}
		if err := validatePoolPolicy(v, cfg, *cfg.Policy(name), true); err != nil {
			return out, err
		}
		mc := cfg.Models[name]
		if common.QualityLab {
			// Disabled lab channels have no dispatch plan. Keep authorization,
			// binding, version, audit and digest checks intact.
			if mc.Mode.Mode != pools.Off || r.shortQuality[cfg.ID] || r.moveQuality[cfg.ID] {
				return out, errors.New("scope_denied")
			}
			if !slices.Contains(out.Warnings, "plan_unavailable") {
				out.Warnings = append(out.Warnings, "plan_unavailable")
			}
			inputs = append(inputs, poolHash("isolated", name, mc.Current))
			continue
		}
		var plan *pools.Snapshot
		if set != nil {
			plan = set.Plans[poolKey{cfg.ID, name}]
		}
		if plan == nil || plan.Version != cfg.RoutingVersion || plan.SettingsVersion != v.Settings.Version || plan.ValidUntil <= now.Unix() || plan.Status == "failed" || plan.Generation != cfg.Binding.Generation {
			if cmd.Operation != "draft" {
				return out, poolConflict("preview_stale", cfg.Version)
			}
			continue
		}
		for _, l := range plan.Lanes {
			e := v.Catalog[l.ID]
			if e.Revision != l.Revision || e.Actual(name) != l.Actual || l.Share > 0 && (!e.Enabled || cfg.Drained(name, l.ID)) {
				return out, poolConflict("credential_changed", cfg.Version)
			}
			if l.QualitySource == "manual" && !slices.Contains(out.Warnings, "manual_override") {
				out.Warnings = append(out.Warnings, "manual_override")
			}
		}
		inputs = append(inputs, plan.Digest)
		if plan.Plan == nil || plan.Plan.Basis == nil {
			out.Warnings = append(out.Warnings, "plan_unavailable")
			if cmd.Operation != "draft" && mc.Mode.Mode == pools.Active && !mc.OnEvidence {
				return out, poolConflict("active_plan_infeasible", cfg.Version)
			}
			continue
		}
		if cmd.Operation == "draft" {
			continue
		}
		preview := *plan
		preview.Lanes = slices.Clone(plan.Lanes)
		result := *plan.Plan
		preview.Plan = &result
		preview.ShortApplied = false
		preview.Warnings = slices.DeleteFunc(slices.Clone(plan.Warnings), func(s string) bool { return s == "paused_rescue" })
		result.Shares = make([]float64, len(plan.Lanes))
		for i, l := range plan.Lanes {
			preview.Lanes[i].Share = l.BaseShare()
			preview.Lanes[i].Short = nil
			result.Shares[i] = l.BaseShare()
		}
		trial := cfg
		trial.Models = map[string]pools.ModelConfig{name: {Short: &next.Policy}}
		ctx, cancel := context.WithTimeout(tx.Statement.Context, 2*time.Second)
		disabled := next.Unset || next.Inherit && cfg.Short == nil
		if !disabled {
			err = protectPlan(ctx, &preview, trial, evidence, now)
		}
		cancel()
		if err != nil {
			return out, poolConflict("active_plan_infeasible", cfg.Version)
		}
		for _, l := range preview.Lanes {
			if l.Share > 0 && (!v.Catalog[l.ID].Enabled || cfg.Drained(name, l.ID) || l.ValidUntil <= now.Unix()) {
				return out, poolConflict("preview_stale", cfg.Version)
			}
		}
		if disabled && !slices.Contains(out.Warnings, "real_traffic_disabled") {
			out.Warnings = append(out.Warnings, "real_traffic_disabled")
		}
		if !disabled && !preview.ShortApplied && !slices.Contains(out.Warnings, "no_history") {
			out.Warnings = append(out.Warnings, "no_history")
		}
		if slices.Contains(preview.Warnings, "paused_rescue") {
			out.Warnings = append(out.Warnings, "paused_rescue")
		}
		inputs = append(inputs, preview.Digest)
		out.Before[name] = plan.Plan.Shares
		out.Changes[name] = preview.Plan.Shares
	}
	out.Digest = poolHash("short-preview-v3", cfg.ID, cfg.Version, cfg.Binding, v.Settings.Version, cmd.Operation, cmd.Target, next, out.Targets, out.Preserved, inputs, out.Warnings)
	if writing && cmd.Digest != out.Digest {
		return out, poolConflict("preview_stale", cfg.Version)
	}
	return out, nil
}

func (r *poolRuntime) setShort(tx *gorm.DB, v *poolView, cfg *pools.Config, cmd PoolCommand, raw []byte, actor int) error {
	impact, err := r.checkShort(tx, v, *cfg, raw, true)
	if err != nil {
		return err
	}
	next := impact.Next
	name := next.Model
	if cmd.Operation == "draft" {
		if cfg.ShortDrafts == nil {
			cfg.ShortDrafts = map[string]pools.ShortPolicy{}
		}
		cfg.ShortDrafts[name] = next.Policy
		return nil
	}
	// Retain the original value once so the first edit can also be rolled back.
	var prior model.PoolRecord
	lookup := tx.Select("id").Where("kind = ? AND pool_id = ? AND model = ? AND version >= ?", "short_version", cfg.ID, name, cfg.Binding.Generation).Limit(1).Find(&prior)
	if lookup.Error != nil {
		return lookup.Error
	}
	if lookup.RowsAffected == 0 && cfg.Version >= cfg.Binding.Generation {
		initial := shortVersion{Version: cfg.Version, Model: name, Policy: cfg.ShortFor(name), Inherit: name != "*" && cfg.Models[name].Short == nil, Unset: name == "*" && cfg.Short == nil, Stamp: r.now().UnixMilli(), Generation: cfg.Binding.Generation}
		if err := storePoolRecord(tx, model.PoolRecord{KeyHash: poolHash("short_initial", cfg.ID, name, cfg.Version), Kind: "short_version", Version: cfg.Version, PoolID: cfg.ID, Model: name, Stamp: initial.Stamp / 1000, Reason: "initial"}, initial); err != nil {
			return err
		}
	}
	delete(cfg.ShortDrafts, name)
	if name == "*" {
		cfg.Short = &next.Policy
		if next.Unset {
			cfg.Short = nil
		}
	} else {
		mc := cfg.Models[name]
		mc.Short = &next.Policy
		if next.Inherit {
			mc.Short = nil
		}
		cfg.Models[name] = mc
	}
	next.Actor, next.Stamp = actor, r.now().UnixMilli()
	return storePoolRecord(tx, model.PoolRecord{KeyHash: poolHash("short_version", cfg.ID, next.Version), Kind: "short_version", Version: next.Version, PoolID: cfg.ID, Model: name, Stamp: next.Stamp / 1000, Reason: cmd.Operation}, next)
}
