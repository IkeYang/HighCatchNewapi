package service

import (
	"bytes"
	"context"
	"errors"
	"io"
	"slices"
	"time"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/model"
	"github.com/QuantumNous/new-api/pkg/channel_scheduler/pools"
	"gorm.io/gorm"
)

// Reads use the same immutable plans as the request selector. The four
// projections use frozen inputs. Opening the desk cannot
// contact a supplier, reserve a lane, or change the admission/exposure book.
type profilePreview struct {
	Name    string                  `json:"name"`
	Mix     pools.AllocationWeights `json:"weights"`
	Shares  []float64               `json:"shares"`
	Metrics *pools.Metrics          `json:"metrics"`
	Spread  *float64                `json:"spread"`
	Peak    float64                 `json:"peak"`
	Sources int                     `json:"sources"`
}
type seenFirst struct {
	Count     int         `json:"count"`
	ByChannel map[int]int `json:"by_channel"`
	Window    int64       `json:"window_seconds"`
	Excluded  int         `json:"excluded"`
	Truncated bool        `json:"truncated"`
}
type allocationView struct {
	ID          string           `json:"pool_id"`
	Name        string           `json:"model"`
	Base        int64            `json:"version"`
	Routing     int64            `json:"routing_version"`
	Selected    string           `json:"selected"`
	Default     string           `json:"default_profile"`
	Override    bool             `json:"overridden"`
	Mode        string           `json:"effective_mode"`
	GroupScope  int              `json:"group_scope"`
	LiveScope   int              `json:"live_scope"`
	GroupDigest string           `json:"group_digest"`
	Digest      string           `json:"model_digest"`
	Sample      *pools.Snapshot  `json:"plan"`
	Profiles    []profilePreview `json:"profiles"`
	Observed    seenFirst        `json:"actual"`
	Updating    bool             `json:"updating"`
}

func (r *poolRuntime) observedFirst(cfg pools.Config, name string, window string, now time.Time) (seenFirst, error) {
	span := int64(3600)
	switch window {
	case "60m", "":
	case "24h":
		span = 86400
	case "15m":
		span = 900
	default:
		return seenFirst{}, errors.New("invalid_window")
	}
	out := seenFirst{ByChannel: map[int]int{}, Window: span}
	const maxRows = 5000
	var records []model.PoolRecord
	err := r.db.Select("document").Where("kind = ? AND pool_id = ? AND model = ? AND stamp >= ? AND stamp <= ? AND version = ?",
		"dispatch", cfg.ID, name, now.Unix()-span, now.Unix(), cfg.RoutingVersion).
		Order("stamp DESC, id DESC").Limit(maxRows + 1).Find(&records).Error
	if err != nil {
		return out, err
	}
	if len(records) > maxRows {
		out.Truncated = true
		records = records[:maxRows]
	}
	for _, rec := range records {
		var e poolEvent
		if common.UnmarshalJsonStr(rec.Document, &e) != nil {
			return out, errors.New("record_unavailable")
		}
		if e.Phase != "dispatch" || e.Model != name || e.Version != cfg.RoutingVersion || e.PoolID != cfg.ID || e.Stamp < (now.UnixMilli()-1000*span) || e.Stamp > now.UnixMilli() {
			continue
		}
		if !e.First || e.Attempt != 1 || e.Mode != pools.Active || e.ChannelID < 1 {
			out.Excluded++
			continue
		}
		out.Count++
		out.ByChannel[e.ChannelID]++
	}
	return out, nil
}
func profileTargets(cfg pools.Config, scope string) []string {
	list := []string{}
	for name, mc := range cfg.Models {
		if mc.Current == nil || mc.Current.Strategy != "auto" {
			continue
		}
		if scope == "*" && mc.Profile == "" || scope == name {
			list = append(list, name)
		}
	}
	slices.Sort(list)
	return list
}

func profileDigest(v *poolView, cfg pools.Config, set *poolPlanSet, scope string, now time.Time) (string, bool) {
	targets := profileTargets(cfg, scope)
	if set == nil || len(targets) == 0 {
		return "", false
	}
	hashes := make([]string, 0, len(targets))
	for _, name := range targets {
		p := set.Plans[poolKey{cfg.ID, name}]
		if p == nil || p.Version != cfg.RoutingVersion || p.SettingsVersion != v.Settings.Version || p.ValidUntil <= now.Unix() || p.Status == "failed" {
			return "", false
		}
		if p.Plan != nil && (p.Plan.Basis == nil || p.Plan.Profile != cfg.SelectedProfile(name)) {
			return "", false
		}
		for _, lane := range p.Lanes {
			if lane.Share > 0 {
				c := v.Catalog[lane.ID]
				if !c.Enabled || c.Revision != lane.Revision || c.Actual(name) != lane.Actual {
					return "", false
				}
			}
		}
		hashes = append(hashes, p.Digest)
	}
	return poolHash("allocation-v1", cfg.ID, cfg.Version, v.Settings.Version, scope, targets, hashes), true
}

func projectProfile(p *pools.Snapshot, name string) profilePreview {
	w, _ := pools.ProfileWeights(name)
	item := profilePreview{Name: name, Mix: w}
	if p == nil || p.Plan == nil || p.Plan.Basis == nil {
		return item
	}
	shares := p.Plan.Basis.SharesFor(name)
	if p.ShortApplied && p.Profile == name && p.Plan.Profile == name {
		shares = slices.Clone(p.Plan.Shares)
	} else if p.ShortApplied {
		h := make([]float64, len(p.Lanes))
		for i, l := range p.Lanes {
			h[i] = 100
			if l.Short != nil && l.Short.State != nil {
				h[i] = l.Short.State.H
			}
		}
		ctx, cancel := context.WithTimeout(context.Background(), 500*time.Millisecond)
		defer cancel()
		var err error
		shares, err = p.ProjectQuality(ctx, shares, h)
		if err != nil {
			return item
		}
	}
	m, ok := p.MetricsFor(shares)
	if !ok {
		return item
	}
	sources := map[string]bool{}
	for i, x := range shares {
		item.Peak = max(item.Peak, x)
		if x > 1e-9 {
			sources[p.Lanes[i].Source] = true
		}
	}
	item.Sources = len(sources)
	item.Shares = shares
	item.Metrics = &m
	if p.Revenue != nil {
		item.Spread = common.GetPointer(float64(*p.Revenue)/float64(p.Scale) - m.Cost)
	}
	return item
}
func (r *poolRuntime) allocation(v *poolView, cfg pools.Config, name, window string) (allocationView, error) {
	out := allocationView{ID: cfg.ID, Name: name, Base: cfg.Version, Routing: cfg.RoutingVersion, Default: cfg.DefaultProfile(), Selected: cfg.SelectedProfile(name), Override: cfg.Models[name].Profile != "", Profiles: []profilePreview{}}
	if !pools.ValidPool(cfg.ID) || cfg.Binding == nil || cfg.Policy(name) == nil || cfg.Policy(name).Strategy != "auto" {
		return out, errors.New("invalid_scope")
	}
	now := r.now()
	set := r.plans.Load()
	info := r.poolInfo(v, cfg.ID, false)
	out.Mode = info.Effective[name]
	for _, k := range profileTargets(cfg, "*") {
		out.GroupScope++
		if info.Effective[k] == pools.Active {
			out.LiveScope++
		}
	}
	out.GroupDigest, _ = profileDigest(v, cfg, set, "*", now)
	out.Digest, _ = profileDigest(v, cfg, set, name, now)
	if set != nil {
		if p := set.Plans[poolKey{cfg.ID, name}]; p != nil && p.SettingsVersion == v.Settings.Version && p.Version == cfg.RoutingVersion && p.ValidUntil > now.Unix() {
			out.Sample = p
		}
	}
	out.Updating = out.Sample == nil
	for _, profile := range []string{pools.Conservative, pools.Balanced, pools.Aggressive, pools.Original} {
		sample := out.Sample
		if r.requireActive && sample != nil && sample.Plan != nil && sample.Plan.Basis != nil {
			preset, _ := pools.ShortPreset(cfg.ID, profile)
			trial := cfg
			mc := cfg.Models[name]
			mc.Short = &preset
			trial.Models = map[string]pools.ModelConfig{name: mc}
			cp, res := *sample, *sample.Plan
			cp.Lanes = slices.Clone(sample.Lanes)
			cp.Plan = &res
			cp.Profile, res.Profile = profile, profile
			cp.Warnings = slices.DeleteFunc(slices.Clone(sample.Warnings), func(w string) bool { return w == "paused_rescue" })
			cp.ShortApplied = false
			res.Shares = res.Basis.SharesFor(profile)
			if len(res.Shares) != len(cp.Lanes) {
				out.Profiles = append(out.Profiles, projectProfile(nil, profile))
				continue
			}
			for i := range cp.Lanes {
				cp.Lanes[i].Short = nil
				cp.Lanes[i].Share = res.Shares[i]
			}
			ctx, cancel := context.WithTimeout(context.Background(), 500*time.Millisecond)
			err := protectPlan(ctx, &cp, trial, set.quality(), now)
			cancel()
			if err != nil || slices.Contains(cp.Warnings, "paused_rescue") {
				sample = nil
			} else {
				sample = &cp
			}
		}
		out.Profiles = append(out.Profiles, projectProfile(sample, profile))
	}
	var err error
	out.Observed, err = r.observedFirst(cfg, name, window, now)
	return out, err
}

func (r *poolRuntime) validateProfile(v *poolView, cfg pools.Config, cmd PoolCommand, raw []byte) error {
	var body struct {
		Model   string `json:"model"`
		Base    *int64 `json:"base_version"`
		Profile string `json:"profile"`
		Digest  string `json:"input_digest"`
		Reason  string `json:"reason"`
	}
	dec := common.NewJSONStreamDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if len(raw) > 2048 || dec.Decode(&body) != nil || dec.Decode(new(any)) != io.EOF || body.Profile == "" || body.Model == "" || body.Base == nil || cfg.Binding == nil || !pools.ValidPool(cfg.ID) {
		return pools.ErrInvalidProfile
	}
	if _, ok := pools.ProfileWeights(cmd.Profile); !ok && (cmd.Profile != pools.InheritProfile || cmd.Model == "*") {
		return pools.ErrInvalidProfile
	}
	if len(profileTargets(cfg, cmd.Model)) == 0 {
		return errors.New("no_automatic_policy")
	}
	digest, ok := profileDigest(v, cfg, r.plans.Load(), cmd.Model, r.now())
	if !ok || cmd.Digest != digest {
		return poolConflict("preview_stale", cfg.Version)
	}
	return nil
}

// Keep mode, drafts, member lists, operator grades, pool drains, budget and
// fixed policies intact. A single model can return to the group default.
func (r *poolRuntime) setProfile(tx *gorm.DB, cfg *pools.Config, cmd PoolCommand, now int64) error {
	view := r.view.Load()
	set := r.plans.Load()
	digest, ok := profileDigest(view, *cfg, set, cmd.Model, r.now())
	if !ok || digest != cmd.Digest {
		return poolConflict("preview_stale", cfg.Version)
	}
	token, err := poolBindingToken(tx, *cfg.Binding, now)
	if err != nil {
		return err
	}
	for _, name := range profileTargets(*cfg, cmd.Model) {
		mc := cfg.Models[name]
		if !poolModelAllowed(token, name) {
			return errors.New("model_not_authorized")
		}
		if mc.Mode.Mode == pools.Active && !mc.OnEvidence && set.Plans[poolKey{cfg.ID, name}].Plan == nil {
			return poolConflict("active_plan_infeasible", cfg.Version)
		}
		for _, m := range mc.Current.Members {
			if view.Catalog[m.ID].Revision != m.Revision {
				return poolConflict("credential_changed", cfg.Version)
			}
		}
	}
	if cmd.Model == "*" {
		cfg.Profile = cmd.Profile
	} else {
		mc := cfg.Models[cmd.Model]
		mc.Profile = cmd.Profile
		if mc.Profile == pools.InheritProfile {
			mc.Profile = ""
		}
		cfg.Models[cmd.Model] = mc
	}
	return nil
}
