package service

import (
	"bytes"
	"context"
	"errors"
	"io"
	"maps"
	"reflect"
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

// JSON null can decode into a Go zero value. Zero is valid for many
// thresholds, so require the full shape when a rule set is supplied.
func completeRules(raw []byte, id string, rules *pools.Rules) bool {
	var doc map[string]any
	if common.Unmarshal(raw, &doc) != nil {
		return false
	}
	value, supplied := doc["rules"]
	if !supplied {
		return rules == nil
	}
	if rules == nil || rules.Validate(id) != nil {
		return false
	}
	wire, err := common.Marshal(rules)
	var normalized map[string]any
	return err == nil && common.Unmarshal(wire, &normalized) == nil && reflect.DeepEqual(value, normalized)
}

// An empty profile in an earlier record changes the curve only. Explicit
// "inherit" restores the model's link to its group independently of the curve.
type shortVersion struct {
	Rules          *pools.Rules      `json:"rules,omitempty"`
	RulesInherited bool              `json:"rules_inherited,omitempty"`
	Profile        string            `json:"profile,omitempty"`
	Unset          bool              `json:"unset,omitempty"`
	Version        int64             `json:"version"`
	Model          string            `json:"model"`
	Policy         pools.ShortPolicy `json:"policy"`
	Inherit        bool              `json:"inherit"`
	Actor          int               `json:"actor_id"`
	Stamp          int64             `json:"stamp_ms"`
	Generation     int64             `json:"generation"`
}

func (r *poolRuntime) shortConfig(cfg pools.Config) (any, error) {
	defaults := map[string]pools.ShortPolicy{}
	for _, id := range pools.IDs {
		defaults[id] = pools.ShortDefaults(id)
	}
	models, applied := []string{}, []string{}
	var binding *model.Token
	if cfg.Binding != nil && r.requireActive {
		var err error
		binding, err = poolBindingToken(r.db, *cfg.Binding, r.now().Unix())
		if err != nil {
			return nil, err
		}
	}
	overrides := map[string]pools.ShortPolicy{}
	for name, mc := range cfg.Models {
		if mc.Current == nil || mc.Current.Strategy != "auto" {
			continue
		}
		if binding != nil && !poolModelAllowed(binding, name) {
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
	profiles := map[string]string{}
	for _, name := range models {
		if p := cfg.Models[name].Profile; p != "" {
			profiles[name] = p
		}
	}
	presets := map[string]pools.ShortPolicy{}
	for _, name := range []string{pools.Original, pools.Conservative, pools.Balanced, pools.Aggressive} {
		if preset, ok := pools.ShortPreset(cfg.ID, name); ok {
			presets[name] = preset
		}
	}
	out := map[string]any{"presets": presets, "profile": cfg.DefaultProfile(), "profile_overrides": profiles, "profile_drafts": cfg.ProfileDrafts, "rule_drafts": cfg.RuleDrafts, "version": cfg.Version, "group": cfg.ShortFor("*"), "models": models, "overrides": overrides, "defaults": defaults, "drafts": cfg.ShortDrafts, "versions": versions, "enabled": r.shortQuality[cfg.ID], "applied": applied}
	if r.requireActive {
		out["rule_defaults"] = pools.Defaults(cfg.ID).Rules
	}
	if common.QualityLab {
		out["lab"] = true
	}
	if path := qualityArchivePath(); path != "" {
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		archive, _ := readQualityFile(ctx, r.now(), &r.replays.archive, path, 2)
		scope := models
		if r.requireActive && archive != nil {
			// Windows archive aliases are inert. They do not become business
			// models, policy targets, or candidates for a live dispatch.
			scope = []string{"lab-1", "lab-2"}
		}
		out["archive"] = archiveRanges(archive, cfg, scope)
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
	Rules     *pools.Rules       `json:"rules,omitempty"`
	Profile   string             `json:"profile,omitempty"`
	Model     string             `json:"model"`
	Base      *int64             `json:"base_version"`
	Operation string             `json:"operation"`
	Policy    *pools.ShortPolicy `json:"policy"`
	Target    int64              `json:"target_version"`
	Digest    string             `json:"input_digest"`
	Reason    string             `json:"reason"`
}
type shortImpact struct {
	// Only the in-process publisher may consume these immutable plans.
	prepared     map[string]*pools.Snapshot
	MissingCache map[string]bool                 `json:"missing_cache"`
	Walk         [2][]float64                    `json:"walk"`
	Steps        []int                           `json:"steps"`
	Weights      map[string][]*pools.ShortWeight `json:"short_weights"`
	Channels     map[string][]int                `json:"channels"`
	Metrics      map[string][2]*pools.Metrics    `json:"metrics"`
	Basis        map[string][]float64            `json:"base_shares"`
	Digest       string                          `json:"input_digest"`
	Targets      []string                        `json:"targets"`
	Preserved    []string                        `json:"preserved"`
	Warnings     []string                        `json:"warnings"`
	Before       map[string][]float64            `json:"before"`
	Changes      map[string][]float64            `json:"shares"`
	Next         shortVersion                    `json:"next"`
}

func (r *poolRuntime) checkShort(tx *gorm.DB, v *poolView, cfg pools.Config, raw []byte, writing bool) (shortImpact, error) {
	out := shortImpact{MissingCache: map[string]bool{}, Weights: map[string][]*pools.ShortWeight{}, Channels: map[string][]int{}, Metrics: map[string][2]*pools.Metrics{}, Basis: map[string][]float64{}, Targets: []string{}, Preserved: []string{}, Warnings: []string{}, Before: map[string][]float64{}, Changes: map[string][]float64{}}
	var cmd shortCommand
	bad := errors.New("invalid_short_policy")
	if strictQuality(raw, &cmd) != nil || !completeRules(raw, cfg.ID, cmd.Rules) || cmd.Base == nil || cmd.Model == "" || !pools.ValidPool(cfg.ID) || cfg.Binding == nil {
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
	if r.requireActive && cmd.Profile == "" && cmd.Operation != "rollback" {
		return out, bad
	}
	if cmd.Profile != "" {
		if common.QualityLab || cmd.Operation == "rollback" {
			return out, bad
		}
		_, ok := pools.ProfileWeights(cmd.Profile)
		if cmd.Operation == "inherit" {
			if cmd.Profile != pools.InheritProfile {
				return out, bad
			}
		} else if !ok {
			return out, bad
		}
		next.Profile = cmd.Profile
	}
	switch cmd.Operation {
	case "save", "draft":
		if !completePolicy(raw, cmd.Policy) {
			return out, bad
		}
		next.Policy = *cmd.Policy
	case "inherit":
		model := cfg.Models[cmd.Model]
		ruleOverride := r.requireActive && model.Current != nil && !model.Current.Inherit
		if cmd.Policy != nil || cmd.Model == "*" || !ruleOverride && model.Short == nil && (next.Profile == "" || model.Profile == "") {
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
		next.Unset, next.Profile = old.Unset && !r.requireActive, old.Profile
		next.Rules, next.RulesInherited = old.Rules, old.RulesInherited
		next.Policy, next.Inherit = old.Policy, old.Inherit
		if next.Inherit {
			next.Policy = cfg.ShortFor("*")
		}
	default:
		return out, bad
	}
	if cmd.Rules != nil {
		if common.QualityLab || cmd.Profile == "" || (cmd.Operation != "save" && cmd.Operation != "draft") || cmd.Rules.Validate(cfg.ID) != nil {
			return out, bad
		}
		next.Rules = cmd.Rules
	}
	if next.Inherit && next.Profile == "inherit" && (next.Rules == nil || next.RulesInherited) {
		rules := cfg.Defaults
		next.Rules = &rules
		next.RulesInherited = true
	}
	out.Next = next
	out.previewWalk(cfg.ShortFor(cmd.Model), next.Policy)
	for name, mc := range cfg.Models {
		if mc.Current == nil || mc.Current.Strategy != "auto" {
			continue
		}
		// Inactive, unlicensed archive models cannot become live through a
		// group edit. Explicit model edits and active scopes still fail closed.
		if r.requireActive && cmd.Model == "*" && mc.Mode.Mode == pools.Off && !poolModelAllowed(token, name) {
			out.Preserved = append(out.Preserved, name)
			continue
		}
		if cmd.Model == name || cmd.Model == "*" && (mc.Short == nil || next.Profile != "" && mc.Profile == "" || next.Rules != nil && mc.Current.Inherit) {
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
	evidence := set.quality()
	inputs := []string{}
	var revised map[poolKey]*pools.Snapshot
	if cmd.Operation != "draft" {
		revised, err = r.previewRules(tx, v, cfg, next, now, evidence)
		if err != nil {
			return out, err
		}
	}
	affected := slices.Clone(out.Targets)
	if r.requireActive && revised != nil && cfg.ID == pools.Rapid && cmd.Model != "*" {
		// A Rapid rules change can move another model through the joint cache
		// floor. Reprice both models without overriding the peer's policy.
		for _, peer := range out.Preserved {
			if revised[poolKey{cfg.ID, peer}] != nil {
				affected = append(affected, peer)
			}
		}
	}
	if writing && r.requireActive && cmd.Operation != "draft" {
		out.prepared = make(map[string]*pools.Snapshot, len(affected))
	}
	for _, name := range affected {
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
		candidate := plan
		if revised != nil {
			candidate = revised[poolKey{cfg.ID, name}]
			if candidate == nil {
				return out, bad
			}
			if mc.Mode.Mode == pools.Active && plan.Plan != nil && (candidate.Plan == nil || candidate.Plan.Basis == nil) {
				return out, poolConflict("active_plan_infeasible", cfg.Version)
			}
			inputs = append(inputs, candidate.Digest)
		}
		if candidate.Plan == nil || candidate.Plan.Basis == nil {
			if out.prepared != nil {
				out.prepared[name] = candidate
			}
			out.Warnings = append(out.Warnings, "plan_unavailable")
			if cmd.Operation != "draft" && mc.Mode.Mode == pools.Active && !mc.OnEvidence {
				return out, poolConflict("active_plan_infeasible", cfg.Version)
			}
			continue
		}
		if cmd.Operation == "draft" {
			continue
		}
		preview := *candidate
		preview.Lanes = slices.Clone(candidate.Lanes)
		result := *candidate.Plan
		preview.Plan = &result
		preview.ShortApplied = false
		preview.Warnings = slices.DeleteFunc(slices.Clone(candidate.Warnings), func(s string) bool { return s == "paused_rescue" })
		profile := cfg.SelectedProfile(name)
		if next.Profile != "" && (cmd.Model == name || cmd.Model == "*" && mc.Profile == "") {
			profile = next.Profile
			if profile == pools.InheritProfile {
				profile = cfg.DefaultProfile()
			}
		}
		result.Profile, preview.Profile = profile, profile
		result.Shares = result.Basis.SharesFor(profile)
		if len(result.Shares) != len(plan.Lanes) {
			return out, poolConflict("preview_stale", cfg.Version)
		}
		out.Basis[name] = slices.Clone(result.Shares)
		for i, l := range plan.Lanes {
			out.Channels[name] = append(out.Channels[name], l.ID)
			preview.Lanes[i].Share = result.Shares[i]
			preview.Lanes[i].Short = nil
		}
		trial := cfg
		trial.Models = map[string]pools.ModelConfig{}
		if cmd.Model == "*" {
			trial.Short = &next.Policy
			if next.Unset {
				trial.Short = nil
			}
			trial.Models[name] = mc
		} else if cmd.Model == name {
			mc.Short = &next.Policy
			if next.Inherit {
				mc.Short = nil
			}
			trial.Models[name] = mc
		} else {
			trial.Models[name] = mc
		}
		ctx, cancel := context.WithTimeout(tx.Statement.Context, 2*time.Second)
		disabled := !r.requireActive && trial.Short == nil && trial.Models[name].Short == nil
		if !disabled {
			err = protectPlan(ctx, &preview, trial, evidence, now)
		}
		cancel()
		if err != nil {
			return out, poolConflict("active_plan_infeasible", cfg.Version)
		}
		if r.requireActive && (clearsExistingPause(plan, &preview) ||
			mc.Mode.Mode == pools.Active && slices.Contains(preview.Warnings, "paused_rescue") && !slices.Contains(plan.Warnings, "paused_rescue")) {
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
		if out.prepared != nil {
			if metrics, ok := preview.MetricsFor(preview.Plan.Shares); ok {
				preview.Plan.Metrics = metrics
			}
			out.prepared[name] = &preview
		}
		inputs = append(inputs, preview.Digest)
		for _, l := range preview.Lanes {
			out.Weights[name] = append(out.Weights[name], l.Short)
		}
		if plan.Plan == nil {
			out.Changes[name] = preview.Plan.Shares
			continue
		}
		before, ok1 := plan.MetricsFor(plan.Plan.Shares)
		after, ok2 := preview.MetricsFor(preview.Plan.Shares)
		if ok1 && ok2 {
			for i, lane := range preview.Lanes {
				if (lane.Cache == nil && lane.Share > 0) || (plan.Lanes[i].Cache == nil && plan.Lanes[i].Share > 0) {
					out.MissingCache[name] = true
				}
			}
			out.Metrics[name] = [2]*pools.Metrics{&before, &after}
		}
		out.Before[name] = plan.Plan.Shares
		out.Changes[name] = preview.Plan.Shares
	}
	out.Digest = poolHash("short-preview-v3", cfg.ID, cfg.Version, cfg.Binding, v.Settings.Version, cmd.Operation, cmd.Target, next, out.Targets, out.Preserved, inputs, out.Warnings)
	if writing && cmd.Digest != out.Digest {
		return out, poolConflict("preview_stale", cfg.Version)
	}
	return out, nil
}

func (r *poolRuntime) setShort(tx *gorm.DB, v *poolView, cfg *pools.Config, cmd PoolCommand, raw []byte, actor int, stage *shortImpact) error {
	impact, err := r.checkShort(tx, v, *cfg, raw, true)
	if err != nil {
		return err
	}
	if stage != nil {
		*stage = impact
	}
	next := impact.Next
	name := next.Model
	if cmd.Operation == "draft" {
		if cfg.ShortDrafts == nil {
			cfg.ShortDrafts = map[string]pools.ShortPolicy{}
		}
		cfg.ShortDrafts[name] = next.Policy
		if cfg.RuleDrafts == nil {
			cfg.RuleDrafts = map[string]pools.Rules{}
		}
		if next.Rules != nil {
			cfg.RuleDrafts[name] = *next.Rules
		} else {
			delete(cfg.RuleDrafts, name)
		}
		if cfg.ProfileDrafts == nil {
			cfg.ProfileDrafts = map[string]string{}
		}
		if next.Profile != "" {
			cfg.ProfileDrafts[name] = next.Profile
		} else {
			delete(cfg.ProfileDrafts, name)
		}
		return nil
	}
	// Retain the original value once so the first edit can also be rolled back.
	var prior model.PoolRecord
	lookup := tx.Select("id").Where("kind = ? AND pool_id = ? AND model = ? AND version >= ?", "short_version", cfg.ID, name, cfg.Binding.Generation).Limit(1).Find(&prior)
	if lookup.Error != nil {
		return lookup.Error
	}
	if lookup.RowsAffected == 0 && cfg.Version >= cfg.Binding.Generation {
		previous := cfg.DefaultProfile()
		if name != "*" && cfg.Models[name].Profile == "" {
			previous = pools.InheritProfile
		} else if name != "*" {
			previous = cfg.SelectedProfile(name)
		}
		if common.QualityLab || next.Profile == "" {
			previous = ""
		}
		initial := shortVersion{Profile: previous, Version: cfg.Version, Model: name, Policy: cfg.ShortFor(name), Inherit: name != "*" && cfg.Models[name].Short == nil, Unset: name == "*" && cfg.Short == nil, Stamp: r.now().UnixMilli(), Generation: cfg.Binding.Generation}
		if next.Profile != "" {
			rules := cfg.Defaults
			if name != "*" {
				p := cfg.Policy(name)
				rules = p.Rules
				initial.RulesInherited = p.Inherit
			}
			initial.Rules = &rules
		}
		if err := storePoolRecord(tx, model.PoolRecord{KeyHash: poolHash("short_initial", cfg.ID, name, cfg.Version), Kind: "short_version", Version: cfg.Version, PoolID: cfg.ID, Model: name, Stamp: initial.Stamp / 1000, Reason: "initial"}, initial); err != nil {
			return err
		}
	}
	delete(cfg.ShortDrafts, name)
	delete(cfg.RuleDrafts, name)
	delete(cfg.ProfileDrafts, name)
	if name == "*" {
		if next.Profile != "" {
			cfg.Profile = next.Profile
		}
		cfg.Short = &next.Policy
		if next.Unset {
			cfg.Short = nil
		}
	} else {
		mc := cfg.Models[name]
		if next.Profile != "" {
			mc.Profile = next.Profile
			if mc.Profile == pools.InheritProfile {
				mc.Profile = ""
			}
		}
		mc.Short = &next.Policy
		if next.Inherit {
			mc.Short = nil
		}
		cfg.Models[name] = mc
	}
	updatePolicyRules(cfg, next)
	if next.Profile != "" && next.Rules == nil {
		rules := cfg.Defaults
		if name != "*" {
			p := cfg.Policy(name)
			rules = p.Rules
			next.RulesInherited = p.Inherit
		}
		next.Rules = &rules
	}
	next.Actor, next.Stamp = actor, r.now().UnixMilli()
	return storePoolRecord(tx, model.PoolRecord{KeyHash: poolHash("short_version", cfg.ID, next.Version), Kind: "short_version", Version: next.Version, PoolID: cfg.ID, Model: name, Stamp: next.Stamp / 1000, Reason: cmd.Operation}, next)
}

// Rules and short policy share the same optimistic configuration version.
// Only custom rule changes require a fresh solve. A normal preset reuses
// the immutable feasible basis and projects exactly once.
func updatePolicyRules(cfg *pools.Config, next shortVersion) {
	if next.Rules == nil {
		return
	}
	if next.Model == "*" {
		cfg.Defaults = *next.Rules
		return
	}
	mc := cfg.Models[next.Model]
	if mc.Current == nil {
		return
	}
	p := *mc.Current
	p.Rules, p.Inherit = *next.Rules, next.RulesInherited
	mc.Current, mc.Published = &p, next.Version
	cfg.Models[next.Model] = mc
}

func (r *poolRuntime) previewRules(tx *gorm.DB, v *poolView, cfg pools.Config, next shortVersion, now time.Time, f *qualityFile) (map[poolKey]*pools.Snapshot, error) {
	if next.Rules == nil {
		return nil, nil
	}
	if next.Rules.Validate(cfg.ID) != nil {
		return nil, errors.New("invalid_defaults")
	}
	cfg.Models = maps.Clone(cfg.Models)
	updatePolicyRules(&cfg, next)
	ctx, cancel := context.WithTimeout(tx.Statement.Context, 2*time.Second)
	defer cancel()
	d, err := r.dataset(tx.WithContext(ctx), cfg.ID, "", now.Add(-24*time.Hour), now, planDataset)
	if err != nil {
		return nil, err
	}
	d.quality = f
	return d.buildPoolPlans(ctx, v, cfg, nil, poolNativeState())
}

// A strategy edit is not a new observation. Wait for an actual recovery
// before accepting an edit that would remove an already confirmed stop.
func clearsExistingPause(prior, trial *pools.Snapshot) bool {
	for _, a := range prior.Lanes {
		if a.Short == nil || a.Short.State == nil || a.Short.State.Mode != "stop" {
			continue
		}
		for _, b := range trial.Lanes {
			if a.ID == b.ID && a.Actual == b.Actual && a.Revision == b.Revision &&
				(b.Short == nil || b.Short.State == nil || b.Short.State.Mode != "stop") {
				return true
			}
		}
	}
	return false
}

func (i *shortImpact) previewWalk(current, trial pools.ShortPolicy) {
	i.Steps = []int{100, 100, 100}
	i.Steps = append(i.Steps, make([]int, max(2, current.StopN, trial.StopN, current.FastN, trial.FastN))...)
	for range max(6, current.OpenN+3, trial.OpenN+3) {
		i.Steps = append(i.Steps, 100)
	}
	for index, policy := range []pools.ShortPolicy{current, trial} {
		var s *pools.ShortState
		for _, x := range i.Steps {
			step, err := policy.Observe(s, x, false)
			if err != nil {
				return
			}
			i.Walk[index] = append(i.Walk[index], step.H)
			s = &step
		}
	}
}
