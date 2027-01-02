package service

import (
	"cmp"
	"context"
	"errors"
	"os"
	"reflect"
	"slices"
	"strconv"
	"sync"
	"sync/atomic"
	"time"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/model"
	"github.com/QuantumNous/new-api/pkg/channel_scheduler/pools"
	"github.com/google/uuid"
)

type historyWindow struct {
	Cohort      bool      `json:"monitor_cohort,omitempty"`
	Model       string    `json:"model"`
	From        time.Time `json:"from"`
	To          time.Time `json:"to"`
	Synthetic   bool      `json:"synthetic"`
	Archive     bool      `json:"archive,omitempty"`
	Scenario    int       `json:"scenario"`
	Estimate    bool      `json:"estimate"`
	LocateProbe string    `json:"locate_probe,omitempty"`
}
type historyAccount struct {
	ID         string `json:"id"`
	Channel    int    `json:"channel_id"`
	Account    string `json:"account_id"`
	Actual     string `json:"actual_model"`
	Historical bool   `json:"historical"`
}
type monitorLocation struct {
	ID string `json:"id"`
	At int64  `json:"at"`
}

type historyMeta struct {
	Location     *monitorLocation `json:"location,omitempty"`
	DualCadence  bool             `json:"dual_cadence,omitempty"`
	Fingerprints int              `json:"fingerprints,omitempty"`
	ID           string           `json:"data_id"`
	Version      int64            `json:"version"`
	Source       string           `json:"source"`
	Synced       int64            `json:"synced_ms"`
	From         int64            `json:"from_ms"`
	To           int64            `json:"to_ms"`
	First        int64            `json:"first_ms"`
	Last         int64            `json:"last_ms"`
	Duplicates   int              `json:"duplicates"`
	Unmapped     int              `json:"unmapped"`
	Valid        int              `json:"valid"`
	Unknown      int              `json:"unknown"`
	Expired      int              `json:"expired"`
	Gaps         []string         `json:"gaps"`
	Accounts     []historyAccount `json:"accounts"`
}

// A verified normal first placement keeps references to its own immutable
// evidence. The latest plan by calculation time may still have been in flight.
type frozenPlacement struct {
	Stamp int64
	Plan  *pools.Snapshot
	Lane  *pools.Lane
}

type frozenQuality struct {
	requireRecorded bool
	meta            historyMeta
	actor           int
	pool, model     string
	generation      int64
	expires         time.Time
	current         pools.ShortPolicy
	lines           []qualityBinding
	probes          [][]qualityProbe
	times           []int64
	plans           []*pools.Snapshot
	estimate        *pools.Snapshot
	dispatches      []frozenPlacement
	moves           []qualityMove
	counts          *shortTrafficCounts
	faults          []shortFault
	bytes           int
}
type qualityCache struct {
	snapshot atomic.Pointer[qualityFile]
	replay   atomic.Pointer[qualityFile]
	archive  atomic.Pointer[qualityFile]
	mu       sync.Mutex
	items    map[string]*frozenQuality
}

// A bounded, instance-local cache. A restart, reassignment, config change or
// expiry requires an explicit reload. Never rerun a query behind a slider.
func (c *qualityCache) put(d *frozenQuality, now time.Time) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.items == nil {
		c.items = map[string]*frozenQuality{}
	}
	size := 0
	for key, old := range c.items {
		if !now.Before(old.expires) {
			delete(c.items, key)
		} else {
			size += old.bytes
		}
	}
	if d.bytes > 64<<20 {
		return errors.New("quality_window_too_large")
	}
	for len(c.items) >= 24 || size+d.bytes > 128<<20 {
		var oldest *frozenQuality
		for _, item := range c.items {
			if oldest == nil || item.expires.Before(oldest.expires) {
				oldest = item
			}
		}
		size -= oldest.bytes
		delete(c.items, oldest.meta.ID)
	}
	c.items[d.meta.ID] = d
	return nil
}
func (c *qualityCache) get(id string, actor int, cfg pools.Config, now time.Time) (*frozenQuality, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	d := c.items[id]
	if d == nil || d.actor != actor || cfg.ID != d.pool || cfg.Binding == nil || cfg.Binding.Generation != d.generation {
		return nil, errors.New("scope_denied")
	}
	if !now.Before(d.expires) || d.meta.Version != cfg.Version {
		return nil, poolConflict("preview_stale", cfg.Version)
	}
	return d, nil
}
func (d *frozenQuality) gap(k string) {
	if !slices.Contains(d.meta.Gaps, k) {
		d.meta.Gaps = append(d.meta.Gaps, k)
	}
}

func (d *frozenQuality) synthetic(scenario int) error {
	if scenario == 8 {
		d.syntheticCadence()
		return nil
	}
	scenarios := [][]int{
		{100, 80, 80, 100, 100}, {100, 80, 100, 80, 80, 80, 100, 100},
		{100, 0, 0, 100, 100, 100, 100}, {100, 20, 100, 100, 100},
		{100, 0, 0, 0, 0, 0, 100, 100, 100, 100, 100}, {100, 0, 0, 100, 80, 100, 100, 0, 100, 100, 100, 100},
		{100, 80, 80, 80, 80, 80, 100, 100, 100}, {100, 20, 20, 20, 20, 100, 100, 100, 100},
	}
	if scenario < 0 || scenario >= len(scenarios) {
		return errors.New("invalid_scenario")
	}
	xs := scenarios[scenario]
	d.meta.Source = "synthetic"
	d.meta.From = time.Date(2026, 1, 1, 2, 0, 0, 0, time.UTC).UnixMilli()
	d.meta.To = d.meta.From + int64(len(xs))*300000
	for i, id := range []string{"A", "B"} {
		b := qualityBinding{Channel: i + 1, Account: id, Pool: d.pool, Model: d.model, Actual: d.model, Revision: "example", From: d.meta.From}
		var probes []qualityProbe
		for j, x := range xs {
			if i == 1 {
				x = 100
			}
			ms := d.meta.From + int64(j)*300000
			probes = append(probes, qualityProbe{qualityBinding: b, ID: strconv.Itoa(j), Observed: ms, at: ms, UntilMS: ms + qualityGapMS, Status: "ok", X: common.GetPointer(x), Pelican: common.GetPointer(x >= 80), Fingerprint: common.GetPointer(x == 20 || x == 100)})
		}
		d.lines = append(d.lines, b)
		d.probes = append(d.probes, probes)
		d.meta.Accounts = append(d.meta.Accounts, historyAccount{id, i + 1, id, d.model, false})
	}
	return nil
}

func (d *frozenQuality) readRecords(ctx context.Context, r *poolRuntime) error {
	const maxRows = 60000
	start, end := d.meta.From, d.meta.To
	plans := map[string]*pools.Snapshot{}
	db := r.db.WithContext(ctx)
	snapshots, err := db.Model(&model.PoolRecord{}).Select("document, stamp, plan_id, version").Where("pool_id = ? AND model = ? AND kind = ? AND stamp >= ? AND stamp <= ? AND version >= ?", d.pool, d.model, "plan", start/1000-86400, (end-1)/1000, d.generation).Order("stamp ASC, id ASC").Limit(12001).Rows()
	if err != nil {
		return err
	}
	defer snapshots.Close()
	for i := 0; snapshots.Next(); i++ {
		if i >= 12000 {
			return errors.New("quality_window_too_large")
		}
		var row model.PoolRecord
		if err := db.ScanRows(snapshots, &row); err != nil {
			return err
		}
		var record planRecord
		err := common.UnmarshalJsonStr(row.Document, &record)
		plan := record.Snapshot
		plan.Inputs = record.Context
		if err != nil || plan.Pool != d.pool || plan.Model != d.model || plan.AsOf != row.Stamp || plan.AsOfMS != 0 && plan.AsOfMS/1000 != row.Stamp || plan.ID == "" || plan.ID != row.PlanID || plan.Version != row.Version || plan.Mapping == "" || plan.Digest == "" || plan.Generation != 0 && plan.Generation != d.generation {
			d.gap("historical_mapping_missing")
			continue
		}
		if plan.ValidUntil*1000 <= start || planTimeMS(&plan) >= end {
			continue
		}
		if err := d.retainPlan(&plan); err != nil {
			return err
		}
		plans[plan.ID] = &plan
	}
	if err := snapshots.Err(); err != nil {
		return err
	}
	if len(d.plans) == 0 {
		d.gap("missing_plan")
	}
	// Read indexed immutable entries. A plan target, retry, rescue, owner or
	// shadow alone can never be evidence of a normal fresh placement.
	rows, err := db.Model(&model.PoolRecord{}).Select("document, stamp, kind, version, plan_id").Where("pool_id = ? AND model = ? AND kind IN ? AND stamp >= ? AND stamp <= ? AND version >= ?", d.pool, d.model, []string{"dispatch", "outcome", "canceled", "final"}, start/1000, (end-1)/1000, d.generation).Order("stamp ASC, id ASC").Limit(maxRows + 1).Rows()
	if err != nil {
		return err
	}
	defer rows.Close()
	count := 0
	traffic := newShortTraffic()
	requestIDs := map[string]bool{}
	for rows.Next() {
		count++
		if count > maxRows {
			return errors.New("quality_window_too_large")
		}
		var rec model.PoolRecord
		if err := db.ScanRows(rows, &rec); err != nil {
			return err
		}
		var e poolEvent
		if common.UnmarshalJsonStr(rec.Document, &e) != nil || e.PoolID != d.pool || e.Model != d.model || e.Stamp/1000 != rec.Stamp || e.Version != rec.Version || e.Phase != rec.Kind || e.RequestID == "" {
			d.gap("limited_coverage")
			continue
		}
		if e.Stamp < start || e.Stamp >= end {
			continue
		}
		normal := traffic.observe(e)
		if e.Phase == "final" {
			if m := e.Move; m != nil && m.Generation == d.generation && m.Session != "" && m.Eligible >= start && m.Eligible <= e.Stamp && m.From != m.To {
				move := *m
				if e.Outcome != "completed" || e.ChannelID != move.To || move.Rebound < m.Eligible || move.Rebound > e.Stamp {
					move.Rebound = 0
				}
				d.moves = append(d.moves, move)
			}
			continue
		}
		if !normal {
			continue
		}
		plan := plans[e.PlanID]
		if plan == nil || plan.ID != rec.PlanID || plan.Version != e.Version || e.Stamp < planTimeMS(plan) || e.Stamp >= plan.ValidUntil*1000 || e.DispatchID == "" {
			d.gap("missing_dispatch")
			continue
		}
		idx := slices.IndexFunc(plan.Lanes, func(l pools.Lane) bool {
			return l.ID == e.ChannelID && l.Revision == e.Revision && l.Actual == e.Actual && l.Share > 0
		})
		if idx < 0 {
			d.gap("missing_dispatch")
			continue
		}
		if requestIDs[e.RequestID] {
			continue
		}
		requestIDs[e.RequestID] = true
		d.dispatches = append(d.dispatches, frozenPlacement{Stamp: e.Stamp, Plan: plan, Lane: &plan.Lanes[idx]})
		d.bytes += 768
		if d.bytes > 64<<20 {
			return errors.New("quality_window_too_large")
		}
	}
	traffic.finish(d)
	if len(d.moves) == 0 {
		d.gap("missing_session")
	}
	slices.SortStableFunc(d.dispatches, func(a, b frozenPlacement) int { return cmp.Compare(a.Stamp, b.Stamp) })
	return rows.Err()
}

func (d *frozenQuality) timeline() error {
	start, end := d.meta.From, d.meta.To
	times := map[int64]bool{}
	covered := false
	add := func(t int64) {
		if t >= start && t < end {
			times[t] = true
		}
	}
	if len(d.lines) > 0 {
		add(start)
		if d.meta.DualCadence {
			for t := monitoringBoundary(start); t < end; t = monitoringBoundary(t) {
				add(t)
			}
		}
	}
	for i, b := range d.lines {
		add(b.From)
		add(b.Until)
		prev := int64(0)
		line := d.probes[i]
		if d.meta.DualCadence {
			if d.cadenceTimeline(line, add) {
				covered = true
			}
			continue
		}
		d.bytes += len(line) * 640
		for j, e := range line {
			if e.at >= end {
				break
			}
			if e.at < start {
				prev = e.at
			}
			add(e.at)
			if !e.valid() && j > 0 && line[j-1].valid() {
				add(e.at + qualityHoldMS)
			}
			if e.valid() {
				expires := e.expires()
				if j+1 == len(line) || line[j+1].at > expires {
					add(expires)
					if j+1 == len(line) || line[j+1].at > expires+qualityHoldMS || !line[j+1].valid() {
						add(expires + qualityHoldMS)
					}
				}
			}
			if e.at < start {
				continue
			}
			if d.meta.First == 0 || e.at < d.meta.First {
				d.meta.First = e.at
			}
			d.meta.Last = max(d.meta.Last, e.at)
			if e.valid() && e.expires() > e.at {
				d.meta.Valid++
			} else if e.valid() {
				d.meta.Expired++
			} else {
				d.meta.Unknown++
			}
			if d.meta.Source != "synthetic" && (e.Available == 0 || e.Seen > e.at) {
				d.gap("assumed_visibility")
			}
		}
		if prev == 0 && d.meta.Source != "synthetic" {
			d.gap("cold_start")
		}
	}
	for j, p := range d.plans {
		add(planTimeMS(p))
		if j+1 == len(d.plans) || planTimeMS(d.plans[j+1]) > p.ValidUntil*1000 {
			add(p.ValidUntil * 1000)
		}
	}
	if !covered && d.meta.Valid == 0 && d.meta.Unknown == 0 && d.meta.Expired == 0 && d.meta.Fingerprints == 0 {
		d.gap("no_history")
	}
	if len(times)*max(1, len(d.lines)) > 100000 {
		return errors.New("quality_window_too_large")
	}
	for t := range times {
		d.times = append(d.times, t)
	}
	slices.Sort(d.times)
	return nil
}

func (r *poolRuntime) freezeQuality(ctx context.Context, actor int, v *poolView, cfg pools.Config, query historyWindow) (historyMeta, error) {
	now := r.now()
	meta := historyMeta{ID: uuid.NewString(), From: query.From.UnixMilli(), To: query.To.UnixMilli(), Version: cfg.Version, Gaps: []string{}, Accounts: []historyAccount{}}
	if cfg.Binding == nil || query.Model == "" || len(query.Model) > 128 || query.Model == "*" || query.From.IsZero() || query.To.IsZero() || meta.From <= 0 || meta.To <= meta.From || meta.To-meta.From > 7*86400000 ||
		query.Cohort && (query.Synthetic || query.Archive || common.QualityLab) || query.Synthetic && query.Estimate || query.Archive && (qualityArchivePath() == "" || query.Synthetic || query.Estimate) {
		return meta, errors.New("invalid_window")
	}
	if query.LocateProbe != "" {
		probe, err := uuid.Parse(query.LocateProbe)
		if query.Synthetic || query.Estimate || query.Archive || err != nil ||
			probe.Version() != 4 || probe.Variant() != uuid.RFC4122 || probe.String() != query.LocateProbe {
			return meta, errors.New("invalid_window")
		}
	}
	token, err := poolBindingToken(r.db.WithContext(ctx), *cfg.Binding, now.Unix())
	if err != nil {
		return meta, err
	}
	if !r.canReplayModel(token, query.Model, query.Archive) {
		return meta, errors.New("model_not_authorized")
	}
	d := &frozenQuality{meta: meta, pool: cfg.ID, model: query.Model, actor: actor, current: cfg.ShortFor(query.Model), generation: cfg.Binding.Generation, expires: now.Add(20 * time.Minute)}
	if query.Synthetic {
		if err := d.synthetic(query.Scenario); err != nil {
			return meta, err
		}
	} else {
		var f *qualityFile
		var source string
		if query.Archive {
			f, source = readQualityFile(ctx, now, &r.replays.archive, qualityArchivePath(), 2)
		} else if path := os.Getenv("QUALITY_REPLAY_PATH"); path != "" {
			d.meta.DualCadence = true
			if query.Cohort {
				raw, code := readQualityFile(ctx, now, &r.replays.replay, path, replaySchema)
				source = code
				if raw != nil {
					f, err = raw.researchCohort(now.UnixMilli())
					if err != nil {
						return meta, err
					}
				}
			} else {
				f, source = r.readEvidence(ctx, now, v)
			}
		} else {
			f, source = r.readEvidence(ctx, now, v)
		}
		if err := ctx.Err(); err != nil {
			return meta, err
		}
		d.meta.Source = source
		if f != nil {
			d.requireRecorded = f.strictTime && !query.Estimate
			d.meta.Synced, d.meta.Duplicates, d.meta.Unmapped = f.Synced, f.Duplicates, f.Unmapped
			if !query.Archive && f.Synced < now.Add(-qualityFreshness).UnixMilli() {
				d.gap("stale_snapshot")
			}
			pool, generation := cfg.ID, strconv.FormatInt(d.generation, 10)
			if f.MonitorCohort {
				// Use the entire model cohort, never join these identities to dispatches.
				pool, generation = "monitor", "1"
				d.meta.Source = "monitor"
				if query.Estimate {
					d.meta.Source = "lab_estimate"
					d.gap("constraints_unavailable")
				}
			} else if query.Archive {
				d.meta.Source = "archive"
			}
			for _, b := range f.Bindings {
				if b.Pool != pool || b.Model != d.model || b.Generation != generation || b.From >= meta.To || b.Until != 0 && b.Until <= meta.From {
					continue
				}
				d.lines = append(d.lines, b)
				d.probes = append(d.probes, f.streams[b])
				historical := query.Archive || !b.contains(now.UnixMilli())
				if !f.MonitorCohort && !query.Archive {
					entry := v.Catalog[b.Channel]
					historical = historical || entry.Revision != b.Revision || entry.Actual(d.model) != b.Actual || !entry.Enabled || !cfg.Allowed(d.model, b.Channel, true)
				}
				d.meta.Accounts = append(d.meta.Accounts, historyAccount{poolHash(b)[:16], b.Channel, b.Account, b.Actual, historical})
			}
			if query.Estimate && !f.MonitorCohort {
				p := r.currentPlan(cfg.ID, d.model)
				if p == nil || p.ValidUntil <= now.Unix() || p.Version != cfg.RoutingVersion || p.SettingsVersion != v.Settings.Version || p.Generation != d.generation || p.Plan == nil || p.Plan.Basis == nil {
					return meta, poolConflict("preview_stale", cfg.Version)
				}
				d.estimate = p
				d.meta.Source = "estimate"
			}
		}
		if f != nil && (f.MonitorCohort || query.Archive) {
			d.gap("missing_plan")
			d.gap("missing_dispatch")
			d.gap("missing_session")
		} else if len(d.lines) > 0 {
			if err := d.readRecords(ctx, r); err != nil {
				return meta, err
			}
		}
	}
	if query.LocateProbe != "" {
		d.meta.Location = d.locateMonitorProbe(query.LocateProbe)
	}
	if err := d.timeline(); err != nil {
		return meta, err
	}
	if err := ctx.Err(); err != nil {
		return meta, err
	}
	if err := r.replays.put(d, now); err != nil {
		return meta, err
	}
	return d.meta, nil
}

// Locate only a confirmed dual test. The reader has independently validated
// channel/model/credential for the roster and history on each stream. Require
// both records on the same active binding. Never infer a link from a displayed
// alias, a channel number or a partial match, or reduce the set of lanes.
func (d *frozenQuality) locateMonitorProbe(probe string) *monitorLocation {
	if d.meta.Source != "monitor" && d.meta.Source != "dmit_v2" || slices.Contains(d.meta.Gaps, "stale_snapshot") {
		return nil
	}
	found, confirmed := -1, -1
	var at int64
	for i, line := range d.probes {
		for j := range line {
			e := &line[j]
			if e.Scope == "state" && e.ForProbe == probe {
				if confirmed != -1 && confirmed != i {
					return nil
				}
				confirmed = i
			}
			if e.ID != probe {
				continue
			}
			if found != -1 || e.Scope != "both" || d.meta.Accounts[i].Historical || e.at < d.meta.From || e.at >= d.meta.To {
				return nil
			}
			found, at = i, e.at
		}
	}
	if found < 0 || found != confirmed {
		return nil
	}
	return &monitorLocation{ID: d.meta.Accounts[found].ID, At: at}
}

const qualityFreshness = 8 * time.Minute

func (r *poolRuntime) canReplayModel(token *model.Token, name string, archive bool) bool {
	if r.requireActive && archive {
		return token != nil && qualityArchivePath() != "" && (name == "lab-1" || name == "lab-2")
	}
	return poolModelAllowed(token, name)
}

func qualityArchivePath() string {
	if common.QualityLab {
		return os.Getenv("QUALITY_ARCHIVE_PATH")
	}
	return os.Getenv("QUALITY_GATEWAY_ARCHIVE_PATH")
}

// Legacy snapshots only had seconds. Never make a new snapshot visible
// earlier than its original millisecond within that second.
func planTimeMS(p *pools.Snapshot) int64 {
	if p.AsOfMS != 0 {
		return p.AsOfMS
	}
	return p.AsOf * 1000
}

// Each published plan retains its own millisecond, ID, version, rules, price
// and expiry. Only immutable solver inputs may be shared between adjacent
// publications. Remove diagnostics and per-probe times that cannot participate
// in projection: those events come from the independently indexed timeline.
func (d *frozenQuality) retainPlan(p *pools.Snapshot) error {
	var prev *pools.Snapshot
	if n := len(d.plans); n > 0 {
		prev = d.plans[n-1]
	}
	p.Warnings = nil
	p.RevenueSource, p.Tariff, p.Unit, p.Scope = "", "", "", ""
	if prev != nil && reflect.DeepEqual(prev.Inputs, p.Inputs) {
		p.Inputs = prev.Inputs
	} else if p.Inputs != nil {
		d.bytes += 256 + len(p.Inputs.Admission)*56
		if j := p.Inputs.Joint; j != nil {
			for _, peer := range j.Peers {
				d.bytes += 512 + len(peer.Lanes)*384
			}
		}
	}
	d.bytes += 1024 + len(p.ID) + len(p.Pool) + len(p.Model) + len(p.Digest) + len(p.Mapping) + len(p.Profile) + len(p.Status) + len(p.PricingBasis) + len(p.Rules.Limits.Caps)*8
	for i := range p.Lanes {
		l := &p.Lanes[i]
		l.LastQuality, l.QualityUntil, l.ValidUntil, l.CacheUntil, l.CostUntil, l.HoldUntil = 0, 0, 0, 0, 0, 0
		l.CostStatus, l.TestSet, l.Round = "", "", ""
		l.TechnicalN, l.PassSets, l.QualityN, l.MaturityN = 0, 0, 0, 0
		l.Bound = nil
		if l.Short != nil {
			l.Short = &pools.ShortWeight{Base: l.Short.Base}
		}
	}
	if prev != nil && reflect.DeepEqual(prev.Lanes, p.Lanes) {
		p.Lanes = prev.Lanes
	} else {
		for _, l := range p.Lanes {
			if l.SubCache != nil {
				d.bytes += 96 + len(l.SubCache.Scope)
				if l.SubCache.Group != nil {
					d.bytes += 48
				}
			}
			d.bytes += 632 + len(l.SubCacheStatus) + len(l.Role) + len(l.Source) + len(l.Actual) + len(l.Revision) + len(l.QualitySource) + len(l.CacheSource) + len(l.Quality) + len(l.Reason)
		}
	}
	if x := p.Plan; x != nil {
		// Shares and protected bases are stored per lane. Only these three
		// result fields are consumed by SharesFor and ProjectQuality.
		p.Plan = &pools.Result{Basis: x.Basis, CachePlan: x.CachePlan, Projected: x.Projected}
		if x.Basis != nil {
			x.Basis.Blocked = nil
		}
		if prev != nil && reflect.DeepEqual(prev.Plan, p.Plan) {
			p.Plan = prev.Plan
		} else {
			d.bytes += 640
			if b := x.Basis; b != nil {
				d.bytes += 16 * (len(b.Quality) + len(b.Calibrated) + len(b.Economy))
			}
		}
	}
	if d.bytes > 64<<20 {
		return errors.New("quality_window_too_large")
	}
	d.plans = append(d.plans, p)
	return nil
}
