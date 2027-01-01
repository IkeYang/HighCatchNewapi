package service

import (
	"cmp"
	"context"
	"errors"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/model"
	"github.com/QuantumNous/new-api/pkg/channel_scheduler/pools"
	"github.com/QuantumNous/new-api/setting/ratio_setting"
	"gorm.io/gorm"
)

type poolInfo struct {
	OperationsEnabled bool                       `json:"operations_enabled"`
	FixedGateway      bool                       `json:"fixed_gateway,omitempty"`
	GatewayModels     []string                   `json:"gateway_models,omitempty"`
	Published         map[string]*pools.Snapshot `json:"published_plans,omitempty"`
	pools.Config
	Engine       string               `json:"engine_mode"`
	Effective    map[string]string    `json:"effective_modes"`
	Entries      []pools.CatalogEntry `json:"catalog"`
	Trusted      bool                 `json:"trusted_ingress"`
	TokenOK      bool                 `json:"token_valid"`
	Last         int64                `json:"last_request_at"`
	Leader       bool                 `json:"leader"`
	Ready        bool                 `json:"ledger_ready"`
	Stop         bool                 `json:"global_stop"`
	Pending      int64                `json:"journal_pending"`
	Oldest       int64                `json:"oldest_pending_ms"`
	Reservations int                  `json:"reservations"`
}

func (r *poolRuntime) poolInfo(v *poolView, id string, details bool) poolInfo {
	cfg := v.Configs[id]
	// The monitor identifiers and revision history are visible only through
	// the sensitive-write mapping directory, never via general channel reads.
	cfg.QualityMappings = nil
	out := poolInfo{FixedGateway: r.requireActive, OperationsEnabled: r.operational, Config: cfg, Engine: "observe", Effective: map[string]string{}, Entries: []pools.CatalogEntry{}, Trusted: len(r.peers) > 0 && len(r.secret) >= 32, Leader: r.leader(), Ready: r.ledger.ready(), Stop: v.Settings.Stop, Pending: r.ledger.pending.Load(), Oldest: r.ledger.oldest.Load(), Reservations: r.book.Pending()}
	if channelSchedulerEngine != nil {
		out.Engine = channelSchedulerEngine.Config().Mode
	}
	if details {
		out.Entries = poolEntries(v, id)
	}
	if cfg.Binding != nil {
		tok, err := poolBindingToken(r.db, *cfg.Binding, r.now().Unix())
		out.TokenOK = err == nil
		if r.requireActive && err == nil {
			out.TokenOK = tok.ModelLimitsEnabled && v.Tokens[tok.Id] == cfg.ID
			if out.TokenOK && details {
				for name := range tok.GetModelLimitsMap() {
					out.GatewayModels = append(out.GatewayModels, name)
				}
				slices.Sort(out.GatewayModels)
			}
		}
		var last model.PoolRecord
		if r.db.Select("stamp").Where("pool_id = ? AND kind = ?", id, "final").Order("id DESC").Limit(1).Find(&last).RowsAffected == 1 {
			out.Last = last.Stamp
		}
		copy := *cfg.Binding
		copy.TokenID = 0
		out.Binding = &copy
	}
	// The desk must show the published target and effective mode from one
	// atomic plan set, even when a historical report is slow or unavailable.
	set := r.plans.Load()
	if set != nil && len(out.GatewayModels) > 0 {
		out.Published = make(map[string]*pools.Snapshot)
		for _, name := range out.GatewayModels {
			if p := set.Plans[poolKey{id, name}]; p != nil && p.Version == cfg.RoutingVersion {
				out.Published[name] = p
			}
		}
	}
	for name, mc := range cfg.Models {
		mode := pools.Off
		if set != nil && out.TokenOK && out.Engine != "observe" && out.Leader && out.Ready && !out.Stop && mc.Current != nil && mc.Current.Strategy != "native" {
			if plan := set.Plans[poolKey{id, name}]; plan != nil && plan.Version == cfg.RoutingVersion {
				mode = mc.Mode.Mode
				if mc.OnEvidence && (!r.operational || !autoPlanReady(v, cfg, name, plan, r.now())) {
					mode = pools.Off
				}
				if mode == pools.Active && mc.RolloutBP == 0 && len(mc.Allow) == 0 {
					mode = pools.Off
				}
			}
		}
		out.Effective[name] = mode
	}
	return out
}

func (r *poolRuntime) currentPlan(id, name string) *pools.Snapshot {
	if set := r.plans.Load(); set != nil {
		return set.Plans[poolKey{id, name}]
	}
	return nil
}

func (r *poolRuntime) options(v *poolView) (any, error) {
	if r.requireActive {
		return nil, errors.New("fixed_gateway_binding")
	}
	type choice struct {
		ID     int      `json:"token_id"`
		Group  string   `json:"hc_group"`
		Models []string `json:"models"`
		Pool   string   `json:"pool_id"`
	}
	var tokens []model.Token
	if err := r.db.Omit("key", "name", "allow_ips").Where("status = ? AND cross_group_retry = ?", common.TokenStatusEnabled, false).Order("id ASC").Find(&tokens).Error; err != nil {
		return nil, err
	}
	options := []choice{}
	users := map[int]*model.User{}
	for _, t := range tokens {
		if t.Group == "" || t.Group == "auto" || t.AutoGroups != "" {
			continue
		}
		if id, used := v.Tokens[t.Id]; used && id == "" {
			continue
		}
		if users[t.UserId] == nil {
			var user model.User
			if err := r.db.Select("id", "group", "role", "status").Where("id = ?", t.UserId).Limit(1).Find(&user).Error; err != nil {
				return nil, err
			}
			users[t.UserId] = &user
		}
		if !poolTokenEligible(&t, users[t.UserId], t.Group, r.now().Unix()) {
			continue
		}
		c := choice{ID: t.Id, Group: t.Group, Pool: v.Tokens[t.Id]}
		if t.ModelLimitsEnabled {
			c.Models = t.GetModelLimits()
		}
		options = append(options, c)
	}
	var groups []string
	for group := range ratio_setting.GetGroupRatioCopy() {
		if group != "auto" {
			groups = append(groups, group)
		}
	}
	slices.Sort(groups)
	return map[string]any{"groups": groups, "tokens": options, "trusted_ingress": len(r.peers) > 0 && len(r.secret) >= 32}, nil
}

func (r *poolRuntime) history(ctx context.Context, id, action string, query url.Values) (any, error) {
	var kinds []string
	switch action {
	case "plans":
		kinds = []string{"plan"}
	case "versions":
		kinds = []string{"version"}
	case "audit":
		kinds = []string{"audit"}
	case "decisions":
		kinds = []string{"dispatch", "outcome", "final", "intent", "canceled"}
	default:
		return nil, errors.New("invalid_history")
	}
	if phase := query.Get("phase"); phase != "" {
		// A ledger entry is not necessarily a dispatch. Filter before paging
		// to prevent intents and final outcomes from inflating actual calls.
		if action != "decisions" || !slices.Contains(kinds, phase) {
			return nil, errors.New("invalid_filter")
		}
		kinds = []string{phase}
	}
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	q := r.db.WithContext(ctx).Where("pool_id = ? AND kind IN ?", id, kinds)
	for param, clause := range map[string]string{"model": "model = ?", "channel_id": "channel_id = ?", "request_id": "request_id = ?", "plan_id": "plan_id = ?", "reason": "reason = ?", "version": "version = ?", "cursor": "id < ?"} {
		if val := query.Get(param); val != "" {
			if len(val) > 128 {
				return nil, errors.New("invalid_filter")
			}
			if param == "version" || param == "channel_id" || param == "cursor" {
				n, err := strconv.ParseInt(val, 10, 64)
				if err != nil || n < 1 {
					return nil, errors.New("invalid_filter")
				}
				q = q.Where(clause, n)
			} else {
				q = q.Where(clause, val)
			}
		}
	}
	var until time.Time
	for k, clause := range map[string]string{"start": "stamp >= ?", "end": "stamp < ?"} {
		if val := query.Get(k); val != "" {
			t, err := time.Parse(time.RFC3339, val)
			if err != nil {
				return nil, errors.New("invalid_time")
			}
			if k == "end" {
				until = t
			}
			q = q.Where(clause, t.Unix())
		}
	}
	limit, _ := strconv.Atoi(query.Get("limit"))
	if limit == 0 {
		limit = 50
	}
	limit = min(200, max(1, limit))
	var rows []model.PoolRecord
	if err := q.Order("id DESC").Limit(limit + 1).Find(&rows).Error; err != nil {
		return nil, err
	}
	cursor := ""
	if len(rows) > limit {
		rows = rows[:limit]
		cursor = strconv.FormatInt(rows[limit-1].ID, 10)
	}
	items := make([]map[string]any, 0, len(rows))
	for _, row := range rows {
		var item map[string]any
		if common.UnmarshalJsonStr(row.Document, &item) != nil {
			return nil, errors.New("record_unavailable")
		}
		delete(item, "planning_context")
		delete(item, "customer")
		delete(item, "exposure")
		delete(item, "simulated")
		delete(item, "customer_allowlist")
		item["record_id"] = row.ID
		item["record_kind"] = row.Kind
		item["record_version"] = row.Version
		item["recorded_at"] = time.Unix(row.Stamp, 0).UTC()
		item["record_channel_id"] = row.ChannelID
		item["record_model"] = row.Model
		items = append(items, item)
	}
	if query.Get("phase") == "dispatch" && len(rows) > 0 {
		if err := r.attachAttemptResults(ctx, id, rows, items, until); err != nil {
			return nil, err
		}
	}
	return map[string]any{"items": items, "next_cursor": cursor, "complete": r.ledger.ready() && r.ledger.pending.Load() == 0}, nil
}

func (r *poolRuntime) summary(ctx context.Context, id, name, window string) (any, error) {
	v, now := r.view.Load(), r.now()
	cfg := v.Configs[id]
	start := now.Add(-time.Hour)
	switch window {
	case "60m", "":
		window = "60m"
	case "24h":
		start = now.Add(-24 * time.Hour)
	case "3d":
		start = now.Add(-72 * time.Hour)
	case "today":
		t := now.In(pools.Shanghai)
		start = time.Date(t.Year(), t.Month(), t.Day(), 0, 0, 0, 0, pools.Shanghai)
	case "7d":
		start = now.Add(-7 * 24 * time.Hour)
	default:
		return nil, errors.New("invalid_window")
	}
	plan := r.currentPlan(id, name)
	cacheable := r.requireActive && plan != nil && r.leader() && r.ledger.ready() && r.ledger.pending.Load() == 0
	var key summaryKey
	if cacheable {
		key = summaryKey{pool: id, model: name, window: window, plan: plan, version: cfg.Version, settings: v.Settings.Version, epoch: r.epoch.Load(), catalog: poolHash(v.Catalog)}
		if cached := r.reports.get(key, now); cached != nil {
			return cached, nil
		}
	}
	from := start
	if now.Add(-time.Hour).Before(from) {
		from = now.Add(-time.Hour)
	}
	d, err := r.dataset(r.db.WithContext(ctx), id, "", from, now, reportDataset)
	if err != nil {
		return nil, err
	}
	if r.requireActive {
		d.measure, d.measureFrom = v.Catalog, start
	}
	stats, err := d.stats(cfg, name, start, now, plan)
	if err != nil {
		return nil, err
	}
	roll, err := d.stats(cfg, "", now.Add(-time.Hour), now, nil)
	if err != nil {
		return nil, err
	}
	stats.Rolling, stats.RollingScope, stats.Window = roll.Cache, roll.Scope, window
	stats.Alert = d.freeze(cfg, name, v.Settings)
	prior, err := r.dataset(r.db.WithContext(ctx), id, name, start.Add(-now.Sub(start)), start, reportDataset)
	if err != nil {
		return nil, err
	}
	previous, err := prior.stats(cfg, name, prior.now.Add(-now.Sub(start)), start, nil)
	if err != nil {
		return nil, err
	}
	out := map[string]any{"stats": stats, "previous": previous, "plan": plan, "pool_id": id, "model": name, "version": cfg.Version, "complete": r.ledger.ready() && r.ledger.pending.Load() == 0}
	if r.requireActive && plan != nil && plan.Version == cfg.RoutingVersion && plan.PricingBasis == rateUnit {
		var opening model.PoolRecord
		result := r.db.WithContext(ctx).Select("document").Where("pool_id = ? AND model = ? AND kind = ? AND stamp >= ? AND stamp <= ? AND version >= ?", id, name, "plan", start.Unix(), plan.AsOf, plan.Generation).Order("stamp ASC, id ASC").Limit(1).Find(&opening)
		if result.Error != nil {
			return nil, result.Error
		}
		var first pools.Snapshot
		if result.RowsAffected == 1 && common.UnmarshalJsonStr(opening.Document, &first) == nil {
			out["opening_rates"], out["opening_at"] = openingRates(plan, &first), first.AsOf
		}
	}
	if cacheable && out["complete"] == true && ctx.Err() == nil {
		r.reports.put(key, now, out)
	}
	return out, nil
}

func (r *poolRuntime) integrations() (any, error) {
	type feed struct {
		Name      string      `json:"name"`
		Last      int64       `json:"last"`
		Available bool        `json:"available"`
		Receipt   *FeedResult `json:"receipt"`
	}
	var feeds []feed
	for _, kind := range pools.Feeds {
		entry := feed{Name: kind}
		for _, m := range r.workers {
			if slices.Contains(m.Scopes, kind) && m.Expires.After(r.now()) {
				entry.Available = true
			}
		}
		var row model.PoolRecord
		res := r.db.Where("kind = ? AND reason = ?", "receipt", kind).Order("id DESC").Limit(1).Find(&row)
		if res.Error != nil {
			return nil, res.Error
		}
		if res.RowsAffected == 1 {
			entry.Last = row.Stamp
			_ = common.UnmarshalJsonStr(row.Document, &entry.Receipt)
		}
		feeds = append(feeds, entry)
	}
	var jobs []model.PoolJob
	if err := r.db.Where("state IN ?", []string{"queued", "claimed", "started"}).Order("priority ASC, stamp ASC").Limit(50).Find(&jobs).Error; err != nil {
		return nil, err
	}
	return map[string]any{"feeds": feeds, "jobs": jobs, "leader": r.leader(), "pending": r.ledger.pending.Load(), "ready": r.ledger.ready(), "probes_disabled": SchedulerProbesDisabled()}, nil
}

func PoolRead(action, id string, query url.Values) (any, error) {
	return PoolReadContext(context.Background(), action, id, query)
}

func PoolReadContext(ctx context.Context, action, id string, query url.Values) (any, error) {
	r := schedulerPools.Load()
	if r == nil {
		return nil, model.ErrPoolStandby
	}
	v := r.view.Load()
	name := query.Get("model")
	if id != "" && !pools.ValidPool(id) || len(name) > 128 || strings.ContainsAny(name, "\r\n\x00") {
		return nil, errors.New("invalid_scope")
	}
	cfg := v.Configs[id]
	switch action {
	case "accounts":
		return r.intakeView(ctx, v)
	case "pools":
		out := make([]poolInfo, 0, 3)
		for _, key := range pools.IDs {
			out = append(out, r.poolInfo(v, key, false))
		}
		return out, nil
	case "pool":
		return r.poolInfo(v, id, true), nil
	case "options":
		return r.options(v)
	case "quality-directory":
		return r.qualityDirectory(v, cfg), nil
	case "short-config":
		return r.shortConfig(cfg)
	case "allocation":
		return r.allocation(v, cfg, name, query.Get("window"))
	case "inputs":
		return r.inputStatus(v, cfg, name)
	case "policy":
		initial := pools.Defaults(id)
		initial.Model = name
		initial.Rules = cfg.Defaults
		initial.Inherit = true
		return map[string]any{"model": name, "version": cfg.Version, "config": cfg.Models[name], "defaults": initial, "bounds": map[string]any{"max_weight": 5, "max_bp": 10000, "max_pct": 100}}, nil
	case "examples":
		return pools.Examples(id), nil
	case "summary":
		return r.summary(ctx, id, name, query.Get("window"))
	case "audit", "decisions", "plans", "versions":
		return r.history(ctx, id, action, query)
	case "settings":
		return v.Settings, nil
	case "budget":
		return r.budget(r.db, r.now())
	case "status":
		return r.integrations()
	case "sub-cache":
		return r.subCacheStatus(ctx)
	case "quality-refresh":
		if r.requireActive {
			return nil, errQualityRefreshDisabled
		}
		return qualityScheduleView(r.db, r.now())
	}
	return nil, errors.New("unknown_operation")
}

func PoolPreview(ctx context.Context, id, action string, body []byte) (any, error) {
	r := schedulerPools.Load()
	if r == nil {
		return nil, model.ErrPoolStandby
	}
	if action == "validate" {
		var cmd PoolCommand
		if common.Unmarshal(body, &cmd) != nil {
			return nil, errors.New("invalid_batch")
		}
		return r.ingest(r.db, cmd.Kind, cmd.Batch, false, nil)
	}
	if !pools.ValidPool(id) {
		return nil, errors.New("invalid_pool")
	}
	var simulation pools.SimulationInput
	if common.Unmarshal(body, &simulation) != nil {
		return nil, errors.New("invalid_scenario")
	}
	if simulation.Input.Accounts != nil {
		if simulation.Input.Group != "" && simulation.Input.Group != id {
			return nil, errors.New("invalid_scope")
		}
		simulation.Input.Group = id
		return pools.Simulate(ctx, simulation)
	}
	var cmd PoolCommand
	if common.Unmarshal(body, &cmd) != nil {
		return nil, errors.New("invalid_policy")
	}
	v := r.view.Load()
	cfg := v.Configs[id]
	mc := cfg.Models[cmd.Model]
	if cmd.Base != nil && cfg.Version != *cmd.Base || cmd.Draft != "" && cmd.Draft != mc.DraftID {
		return nil, poolConflict("version_conflict", cfg.Version)
	}
	p := mc.Draft
	if cmd.Strategy != "" {
		next := pools.Defaults(id)
		if common.Unmarshal(body, &next) != nil {
			return nil, errors.New("invalid_policy")
		}
		p = &next
	}
	if p == nil {
		p = cfg.Policy(cmd.Model)
	}
	if p == nil {
		return nil, errors.New("draft_required")
	}
	if err := validatePoolPolicy(v, cfg, *p, true); err != nil {
		return nil, err
	}
	plan, err := r.preview(ctx, v, cfg, *p)
	if err != nil {
		return nil, err
	}
	sources := map[string]float64{}
	var estimated *int64
	for _, l := range plan.Lanes {
		sources[l.Source] += l.Share
	}
	if plan.Plan != nil && plan.Revenue != nil {
		estimated = common.GetPointer(*plan.Revenue - int64(plan.Plan.Metrics.Cost*float64(plan.Scale)+.5))
	}
	var top string
	for source, share := range sources {
		if top == "" || share > sources[top] || share == sources[top] && cmp.Compare(source, top) < 0 {
			top = source
		}
	}
	return map[string]any{"plan": plan, "current": r.currentPlan(id, p.Model), "margin_micros": estimated, "input_digest": plan.Digest, "draft_id": mc.DraftID, "version": cfg.Version, "source_shares": sources, "concentration": sources[top]}, nil
}

func PoolNative(ctx context.Context, actor int, channel int, action, reason string, change func() error) error {
	r := schedulerPools.Load()
	if r == nil {
		return model.ErrPoolStandby
	}
	if !validPoolReason(reason) {
		return errors.New("version_and_reason_required")
	}
	if ctx.Err() != nil {
		return ctx.Err()
	}
	if err := change(); err != nil {
		return err
	}
	return r.transaction(func(tx *gorm.DB) error {
		v := r.view.Load()
		for id, cfg := range v.Configs {
			if cfg.Binding == nil || !slices.Contains(v.Catalog[channel].Groups, cfg.Binding.Group) {
				continue
			}
			if err := storePoolRecord(tx, model.PoolRecord{KeyHash: poolHash(action, channel, id, actor, r.now().UnixNano()), Kind: "audit", PoolID: id, ChannelID: channel, Version: cfg.Version, Reason: action, Stamp: r.now().Unix()}, map[string]any{"action": action, "reason": reason, "actor_id": actor, "scope": "global"}); err != nil {
				return err
			}
		}
		return nil
	})
}

// openingRates compares planned purchase rates, never settlements. A reused
// channel ID alone is insufficient evidence that the cost basis is the same.
func openingRates(current, first *pools.Snapshot) map[int]float64 {
	out := map[int]float64{}
	if current == nil || first == nil || first.ID == current.ID || planTimeMS(first) >= planTimeMS(current) ||
		current.Generation != first.Generation || first.Generation == 0 || current.Pool != first.Pool || current.Model != first.Model ||
		current.PricingBasis != rateUnit || first.PricingBasis != rateUnit || current.Scale <= 0 || first.Scale <= 0 {
		return out
	}
	for _, l := range current.Lanes {
		if l.Cost == nil || l.CostUntil <= current.AsOf || l.Revision == "" || l.Actual == "" {
			continue
		}
		for _, start := range first.Lanes {
			if start.ID == l.ID && start.Actual == l.Actual && start.Revision == l.Revision && start.Cost != nil && start.CostUntil > first.AsOf {
				out[l.ID] = float64(*start.Cost) / float64(first.Scale)
				break
			}
		}
	}
	return out
}

// Each retry is an independent dispatch. Show its later outcome separately,
// never the final request result. This read-only join is bounded by the page
// size and has no effect on the plan, dispatch event or accounting.
func (r *poolRuntime) attachAttemptResults(ctx context.Context, id string, rows []model.PoolRecord, items []map[string]any, until time.Time) error {
	keys := make([]string, 0, len(rows))
	byKey := make(map[string]int, len(rows))
	attempts := make([]poolEvent, len(rows))
	for i, row := range rows {
		ev := &attempts[i]
		if common.UnmarshalJsonStr(row.Document, ev) != nil {
			return errors.New("record_unavailable")
		}
		if ev.Phase != "dispatch" || ev.PoolID != id || ev.DispatchID == "" || ev.RequestID == "" || ev.Attempt < 1 {
			continue
		}
		k := poolHash("attempt", "outcome", ev.RequestID, ev.Attempt)
		byKey[k] = i
		keys = append(keys, k)
	}
	if len(keys) == 0 {
		return nil
	}
	q := r.db.WithContext(ctx).Select("key_hash", "document").Where("key_hash IN ? AND pool_id = ? AND kind = ?", keys, id, "outcome")
	if !until.IsZero() {
		q = q.Where("stamp < ?", until.Unix())
	}
	var results []model.PoolRecord
	if err := q.Find(&results).Error; err != nil {
		return err
	}
	for _, row := range results {
		var o poolEvent
		if common.UnmarshalJsonStr(row.Document, &o) != nil {
			return errors.New("record_unavailable")
		}
		i, ok := byKey[row.KeyHash]
		if !ok {
			continue
		}
		e := &attempts[i]
		if o.Phase != "outcome" || o.PoolID != id || o.RequestID != e.RequestID || o.DispatchID != e.DispatchID ||
			o.Attempt != e.Attempt || o.Model != e.Model || o.Actual != e.Actual || o.ChannelID != e.ChannelID ||
			o.PlanID != e.PlanID || o.Revision != e.Revision || o.Version != e.Version || o.Stamp < e.Stamp ||
			(!until.IsZero() && o.Stamp >= until.UnixMilli()) {
			continue
		}
		result := map[string]any{"stamp_ms": o.Stamp, "user_outcome": o.Outcome}
		if o.Latency > 0 {
			result["latency_ms"] = o.Latency
		}
		if o.TTFT > 0 {
			result["ttft_ms"] = o.TTFT
		}
		if o.Input > 0 && o.Cached >= 0 && o.Cached <= o.Input {
			result["input_tokens"] = o.Input
			result["cache_read_tokens"] = o.Cached
		}
		items[i]["attempt_result"] = result
	}
	return nil
}
