package service

import (
	"errors"
	"math"
	"slices"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/model"
	"github.com/QuantumNous/new-api/pkg/channel_scheduler/pools"
)

type operationEntry struct {
	ID            int                   `json:"channel_id"`
	Name          string                `json:"name"`
	Revision      string                `json:"credential_revision"`
	Actual        string                `json:"actual_model"`
	Saved         operationOverride     `json:"saved"`
	Rate          *float64              `json:"cost_rate"`
	RateSource    string                `json:"cost_source"`
	RateExpiry    int64                 `json:"cost_until"`
	Q             *float64              `json:"q_pct"`
	QualitySource string                `json:"quality_source"`
	Cache         *float64              `json:"cache_pct"`
	CacheSource   string                `json:"cache_source"`
	SubCache      *pools.CacheReference `json:"sub_cache,omitempty"`
	Models        int                   `json:"model_count"`
	QualityCount  int                   `json:"scored"`
	QualityModels int                   `json:"quality_models"`
	Cached        int                   `json:"cached"`
	CacheModels   int                   `json:"cache_models"`
	Ready         int                   `json:"eligible"`
	Selected      int                   `json:"selected"`
	State         string                `json:"state"`
	Share         float64               `json:"share"`
}
type operationInfo struct {
	Fixed          bool             `json:"fixed_gateway,omitempty"`
	ID             string           `json:"pool_id"`
	Version        int64            `json:"version"`
	Scope          string           `json:"model"`
	SubRate        *float64         `json:"sub_rate"`
	ManualRate     *float64         `json:"manual_sub_rate"`
	Income         *float64         `json:"net_rate"`
	RevenueSource  string           `json:"revenue_source"`
	AsOf           int64            `json:"as_of"`
	SubUpdated     int64            `json:"sub_at"`
	QualityUpdated int64            `json:"quality_at"`
	Engine         string           `json:"engine_mode"`
	Operational    bool             `json:"online"`
	Armed          int              `json:"armed_models"`
	Active         int              `json:"active_models"`
	Ready          int              `json:"ready_models"`
	Models         []string         `json:"models"`
	Pending        []string         `json:"waiting_models"`
	Unroutable     []string         `json:"unroutable_models"`
	Entries        []operationEntry `json:"entries"`
}

func (r *poolRuntime) inputStatus(v *poolView, cfg pools.Config, name string) (operationInfo, error) {
	if name == "" {
		name = "*"
	}
	out := operationInfo{Fixed: r.requireActive, ID: cfg.ID, Version: cfg.Version, Scope: name, Pending: []string{}, Unroutable: []string{}, Entries: []operationEntry{}, Models: []string{}}
	if !r.operational {
		return out, errors.New("inputs_disabled")
	}
	if checkSourceScope(cfg) != nil || name != "*" && cfg.Policy(name) == nil {
		return out, errors.New("invalid_scope")
	}
	now := r.now()
	op, err := r.loadInputs(r.db, cfg)
	if err != nil {
		return out, err
	}
	info := r.poolInfo(v, cfg.ID, false)
	out.Engine = info.Engine
	out.Operational = info.TokenOK && info.Leader && info.Ready && !info.Stop && (info.Trusted || r.requireActive && r.directKeys && r.operational && len(r.secret) >= 32)
	out.SubRate, out.RevenueSource, _ = op.income(cfg.Binding.Group, now.Unix())
	out.ManualRate = op.manual.SubRate
	if out.SubRate != nil {
		out.Income = common.GetPointer(math.Floor(*out.SubRate*200000+1e-8) / 1e6)
	}
	out.SubUpdated, out.QualityUpdated = op.group.AsOf, op.qualityAsOf
	if f := r.plans.Load().quality(); f != nil && f.strictTime {
		out.QualityUpdated = f.Synced / 1000
	}
	entries := map[int]*operationEntry{}
	for _, c := range poolEntries(v, cfg.ID) {
		if !c.Enabled || !c.Supported || c.Multi || c.Revision == "" {
			continue
		}
		e := &operationEntry{ID: c.ID, Name: c.Name, Revision: c.Revision, RateSource: "unavailable", State: "waiting"}
		if name != "*" {
			e.Actual = c.Actual(name)
		} else {
			if score, ok := op.scores[accountIdentity{Channel: c.ID, Revision: c.Revision}]; ok && score.Score != nil {
				e.QualityModels = score.Models
			}
			if cache, ok := op.group.AccountCache[accountIdentity{Channel: c.ID, Revision: c.Revision}]; ok && cache.CachePct != nil && cache.Reference == nil {
				e.CacheModels = cache.Models
			}
		}
		e.Saved = op.manual.lookup(name, pools.Member{ID: c.ID, Revision: c.Revision}, e.Actual)
		entries[c.ID] = e
	}
	for _, ch := range poolNativeState().Channels {
		if e := entries[ch.ID]; e != nil {
			e.Rate, e.RateSource, e.RateExpiry = knownRate(ch, now.Unix())
		}
	}
	var licensed *model.Token
	if r.requireActive {
		licensed, err = poolBindingToken(r.db, *cfg.Binding, now.Unix())
		if err != nil {
			return out, err
		}
		if name != "*" && !poolModelAllowed(licensed, name) {
			return out, errors.New("model_not_authorized")
		}
	}
	for key, mc := range cfg.Models {
		if licensed != nil && !poolModelAllowed(licensed, key) {
			continue
		}
		if mc.Current != nil && mc.Current.Strategy == "auto" {
			out.Models = append(out.Models, key)
		}
	}
	slices.Sort(out.Models)
	for _, key := range out.Models {
		if name != "*" && key != name {
			continue
		}
		mc := cfg.Models[key]
		p := r.currentPlan(cfg.ID, key)
		if mc.OnEvidence {
			out.Armed++
		}
		if info.Effective[key] == pools.Active {
			out.Active++
		}
		ready := autoPlanReady(v, cfg, key, p, now)
		if r.requireActive && info.Effective[key] != pools.Active {
			ready = ready && p.ShortApplied && r.usesShort(cfg, key)
		}
		if ready {
			out.Ready++
		} else if !slices.ContainsFunc(mc.Current.Members, func(m pools.Member) bool { return entries[m.ID] != nil && op.available[m.ID][key] }) {
			out.Unroutable = append(out.Unroutable, key)
		} else {
			out.Pending = append(out.Pending, key)
		}
		valid := p != nil && p.Version == cfg.RoutingVersion && p.SettingsVersion == v.Settings.Version && p.ValidUntil > now.Unix()
		if valid {
			out.AsOf = max(out.AsOf, p.AsOf)
		}
		for _, m := range mc.Current.Members {
			e := entries[m.ID]
			if e == nil || !op.available[m.ID][key] {
				continue
			}
			e.Models++
			if !valid {
				continue
			}
			for _, lane := range p.Lanes {
				if lane.ID != m.ID || lane.Revision != e.Revision {
					continue
				}
				if lane.Q != nil && lane.QualityUntil > now.Unix() {
					e.QualityCount++
					if name == "*" && r.requireActive {
						foldMeasurement(&e.Q, &e.QualitySource, e.QualityCount, lane.Q, lane.QualitySource)
					} else if name == "*" && (e.Q == nil || lane.QualitySource == "manual") {
						e.Q, e.QualitySource = lane.Q, lane.QualitySource
					}
				}
				if lane.Cache != nil && (lane.CacheUntil == 0 || lane.CacheUntil > now.Unix()) {
					e.Cached++
					if name == "*" && r.requireActive {
						foldMeasurement(&e.Cache, &e.CacheSource, e.Cached, lane.Cache, lane.CacheSource)
					} else if name == "*" && (e.Cache == nil || lane.CacheSource == "manual") {
						e.Cache, e.CacheSource = lane.Cache, lane.CacheSource
					}
				}
				good := lane.Reason == "eligible" || lane.Reason == "zero_target" || lane.Share > 0
				if good && lane.Cost != nil && lane.Q != nil && lane.HasCacheBound() && lane.ValidUntil > now.Unix() {
					e.Ready++
				}
				if ready && lane.Share > 0 {
					e.Selected++
				}
				if lane.SubCache != nil && lane.SubCache.Until > now.Unix() {
					e.SubCache = lane.SubCache
				}
				if name != "*" {
					e.State = lane.Reason
					e.Share = lane.Share
					if lane.QualityUntil > now.Unix() {
						e.Q, e.QualitySource = lane.Q, lane.QualitySource
					}
					if lane.CacheUntil == 0 || lane.CacheUntil > now.Unix() {
						e.Cache, e.CacheSource = lane.Cache, lane.CacheSource
					}
					if p.PricingBasis == rateUnit && lane.Cost != nil && lane.CostUntil > now.Unix() {
						e.Rate = common.GetPointer(float64(*lane.Cost) / 1e6)
						e.RateSource, e.RateExpiry = lane.CostStatus, lane.CostUntil
					}
				}
			}
		}
	}
	for _, row := range entries {
		if row.Models == 0 {
			continue
		}
		if name == "*" && r.requireActive {
			if row.Cached != row.Models {
				row.Cache, row.CacheSource = nil, ""
			}
			if row.QualityCount != row.Models {
				row.Q, row.QualitySource = nil, ""
			}
		}
		if row.Saved.Cost != nil {
			row.Rate, row.RateSource, row.RateExpiry = row.Saved.Cost, "manual_rate", 0
		}
		if row.Saved.Q != nil {
			row.Q, row.QualitySource = row.Saved.Q, "manual"
		}
		if row.Saved.Cache != nil {
			row.Cache, row.CacheSource = row.Saved.Cache, "manual"
		}
		if name == "*" {
			switch {
			case row.Selected > 0:
				row.State = "ready"
			case row.Rate == nil:
				row.State = "missing_cost"
			case row.QualityCount == 0:
				row.State = "missing_quality"
			case row.Cached == 0:
				row.State = "missing_cache"
			case row.Ready > 0:
				row.State = "eligible"
			}
		}
		out.Entries = append(out.Entries, *row)
	}
	slices.SortFunc(out.Entries, func(a, b operationEntry) int { return a.ID - b.ID })
	return out, nil
}

// An all-model cell may display a common measurement only if both the value
// and its source agree for every participating model.
func foldMeasurement(value **float64, source *string, count int, next *float64, label string) {
	if count == 1 {
		*value, *source = next, label
		return
	}
	if *value == nil || next == nil || **value != *next || *source != label {
		*value, *source = nil, ""
	}
}
