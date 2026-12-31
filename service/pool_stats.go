package service

import (
	"cmp"
	"errors"
	"math"
	"slices"
	"time"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/model"
	"github.com/QuantumNous/new-api/pkg/channel_scheduler/pools"
	"gorm.io/gorm"
)

type poolKey struct{ pool, model string }
type poolData struct {
	licensed    map[string]bool
	quality     *qualityFile
	ops         *operatingInputs
	facts       map[string][]pools.Event
	traffic     []poolEvent
	report      *poolReport
	measure     map[int]pools.CatalogEntry
	measureFrom time.Time
	planned     *planTraffic
	now         time.Time
}
type poolVolume struct {
	Accepted  int64 `json:"accepted"`
	Delivered int64 `json:"delivered"`
	Trusted   int64 `json:"trusted"`
	Input     int64 `json:"input_tokens"`
	Cached    int64 `json:"cache_read_tokens"`
}
type laneVolume struct {
	Latency *int64 `json:"latency_p95_ms"`
	poolVolume
	First         int64    `json:"first"`
	Actual        int64    `json:"attempts"`
	Expense       int64    `json:"paid_micros"`
	Shadow        int64    `json:"shadow"`
	FirstShare    *float64 `json:"first_share"`
	DeliveryShare *float64 `json:"delivery_share"`
	TokenShare    *float64 `json:"token_share"`
	CostShare     *float64 `json:"cost_share"`
	Deviation     *float64 `json:"deviation_pp"`
	Last          int64    `json:"last_dispatch"`
}
type poolStats struct {
	Measurements map[int]*laneMeasurements `json:"measurements,omitempty"`
	poolVolume
	Scope          string              `json:"scope"`
	Window         string              `json:"window"`
	Since          int64               `json:"since"`
	Until          int64               `json:"until"`
	HC             poolVolume          `json:"hc"`
	First          int64               `json:"first"`
	Controllable   *float64            `json:"controllable_pct"`
	Attempts       int64               `json:"attempts"`
	SCount         int64               `json:"first_judged"`
	SOk            int64               `json:"first_ok"`
	Success        *float64            `json:"first_pct"`
	Final          *float64            `json:"final_pct"`
	Cache          *float64            `json:"cache_pct"`
	Coverage       *float64            `json:"usage_coverage_pct"`
	Delivery       *float64            `json:"hc_final_pct"`
	AvgAttempts    *float64            `json:"attempts_per_delivery"`
	TTFT           *int64              `json:"ttft_p95_ms"`
	Latency        *int64              `json:"latency_p95_ms"`
	Interruptions  int64               `json:"sse_interrupted"`
	Fixed          int64               `json:"bound"`
	Unrouted       int64               `json:"no_dispatch"`
	Other          map[string]int64    `json:"outcomes"`
	Reasons        map[string]int64    `json:"decisions"`
	Last           string              `json:"decision"`
	LastRoute      int                 `json:"selected_channel_id"`
	LastAt         int64               `json:"last_request_at"`
	FirstByChannel map[int]*laneVolume `json:"channels"`
	Cost           *int64              `json:"cost_micros"`
	CostKnown      int64               `json:"confirmed_cost_micros"`
	Direct         *int64              `json:"direct_paid_micros"`
	Revenue        *int64              `json:"net_revenue_micros"`
	Margin         *int64              `json:"margin_micros"`
	MarginPct      *float64            `json:"margin_pct"`
	MissingCost    int64               `json:"unsettled"`
	Loss           int64               `json:"estimated_loss_micros"`
	Unknown        *float64            `json:"unknown_cost_pct"`
	Customers      int                 `json:"customers"`
	Worst          *float64            `json:"worst_exposure_pct"`
	Over           int                 `json:"exposed_users_over_limit"`
	MaxDeviation   float64             `json:"max_deviation_pp"`
	Alert          string              `json:"freeze_reason"`
	Rolling        *float64            `json:"rolling_60m_pct"`
	RollingScope   string              `json:"rolling_scope"`
}

type datasetMode uint8

const (
	planDataset datasetMode = iota
	freezeDataset
	reportDataset
)

func (r *poolRuntime) dataset(tx *gorm.DB, id, name string, start, now time.Time, mode datasetMode) (*poolData, error) {
	d := &poolData{facts: map[string][]pools.Event{}, now: now}
	if mode == planDataset && r.operational && id != "" {
		op, err := r.loadInputs(tx, r.view.Load().Configs[id])
		if err != nil {
			return nil, err
		}
		d.ops = op
		if r.requireActive {
			// Keep previously imported, inactive policies in storage. They
			// must not consume joint demand or produce new live plan records
			// outside this gateway's exact model allow-list.
			d.licensed = map[string]bool{}
			if b := r.view.Load().Configs[id].Binding; b != nil {
				tok, err := poolBindingToken(tx, *b, now.Unix())
				if err == nil && tok.ModelLimitsEnabled {
					d.licensed = tok.GetModelLimitsMap()
				}
			}
		}
	}
	from := start.Unix()
	// A dashboard report needs rollups and settlement lines, never the
	// month of cross-pool probes used to choose an eligible lane.
	query := tx.Model(&model.PoolFact{})
	if mode == planDataset {
		qFrom := now.AddDate(0, 0, -max(31, r.view.Load().Settings.QualityDays)).Unix()
		query = query.Where("(kind = ? AND stamp >= ?) OR kind IN ? OR (kind IN ? AND stamp >= ?)",
			pools.QualityEvents, qFrom, []string{pools.Costs, pools.Revenue}, []string{pools.Rollups, pools.Settlements}, now.Add(-time.Hour).Unix())
	} else {
		query = query.Where("kind IN ? AND stamp >= ? AND stamp <= ?", []string{pools.Rollups, pools.Settlements}, from, now.Unix())
	}
	if id != "" {
		query = query.Where("(pool_id = ? OR pool_id = ? OR kind IN ?)", id, "", []string{pools.QualityEvents, pools.Costs})
	}
	// Limit only interactive detail, never silently truncate a comparison.
	// Use a conservative estimate for decoded fields in addition to JSON.
	reportBytes := 0
	const reportBudget = 64 << 20
	var rows []model.PoolFact
	if err := query.FindInBatches(&rows, 500, func(tx *gorm.DB, _ int) error {
		for _, row := range rows {
			reportBytes += len(row.Document) + 1024
			if mode == reportDataset && reportBytes > reportBudget {
				return errors.New("report_window_too_large")
			}
			var e pools.Event
			if err := common.UnmarshalJsonStr(row.Document, &e); err != nil {
				return err
			}
			if !e.Observed.After(now) {
				d.facts[row.Kind] = append(d.facts[row.Kind], e)
			}
		}
		return tx.Statement.Context.Err()
	}).Error; err != nil {
		return nil, err
	}
	if mode == planDataset {
		traffic, err := r.planningTraffic.read(tx, id, now, r.epoch.Load())
		if err != nil {
			return nil, err
		}
		d.planned = traffic
		return d, nil
	}
	if r.requireActive && id != "" {
		var last model.PoolRecord
		if err := tx.Select("id").Order("id DESC").Limit(1).Find(&last).Error; err != nil {
			return nil, err
		}
		d.report = &poolReport{db: tx, high: last.ID, pool: id, model: name, from: start.UnixMilli(), to: now.UnixMilli()}
		return d, nil
	}
	kinds := []string{"final", "outcome", "dispatch"}
	q := tx.Model(&model.PoolRecord{}).Select("id", "document").Where("kind IN ? AND stamp >= ? AND stamp <= ?", kinds, from, now.Unix())
	if id != "" {
		q = q.Where("pool_id = ?", id)
	}
	if name != "" {
		q = q.Where("model = ?", name)
	}
	var batch []model.PoolRecord
	err := q.FindInBatches(&batch, 500, func(tx *gorm.DB, _ int) error {
		for _, row := range batch {
			reportBytes += len(row.Document) + 768
			if mode == reportDataset && reportBytes > reportBudget {
				return errors.New("report_window_too_large")
			}
			var e poolEvent
			if err := common.UnmarshalJsonStr(row.Document, &e); err != nil {
				return err
			}
			if e.Stamp >= start.UnixMilli() && e.Stamp < now.UnixMilli() {
				d.traffic = append(d.traffic, e)
			}
		}
		return nil
	}).Error
	if err != nil {
		return nil, err
	}
	slices.SortStableFunc(d.traffic, func(a, b poolEvent) int { return cmp.Compare(a.Stamp, b.Stamp) })
	return d, nil
}

func pct(a, b int64) *float64 {
	if b <= 0 {
		return nil
	}
	return common.GetPointer(100 * float64(a) / float64(b))
}
func p95(samples []int64) *int64 {
	if len(samples) == 0 {
		return nil
	}
	slices.Sort(samples)
	return common.GetPointer(samples[(len(samples)*95+99)/100-1])
}

func judged(outcome string) bool {
	switch outcome {
	case "completed", "interrupted", "timeout", "no_route", "failed":
		return true
	}
	return false
}
func (v *poolVolume) add(e poolEvent) {
	if !judged(e.Outcome) {
		return
	}
	v.Accepted++
	if e.Outcome != "completed" {
		return
	}
	v.Delivered++
	if e.Input > 0 && e.Cached >= 0 && e.Cached <= e.Input {
		v.Trusted++
		v.Input += e.Input
		v.Cached += e.Cached
	}
}
func (s *poolStats) channel(id int) *laneVolume {
	if s.FirstByChannel[id] == nil {
		s.FirstByChannel[id] = &laneVolume{}
	}
	return s.FirstByChannel[id]
}

type minuteKey struct {
	name  string
	start int64
}

func (d *poolData) stats(cfg pools.Config, name string, from, until time.Time, plan *pools.Snapshot) (poolStats, error) {
	out := poolStats{Scope: "hc_only", Since: from.Unix(), Until: until.Unix(), FirstByChannel: map[int]*laneVolume{}, Other: map[string]int64{}, Reasons: map[string]int64{}, Last: "waiting"}
	outer := map[minuteKey]pools.Event{}
	var net, direct int64
	paid := map[string]bool{}
	completeRevenue, completeDirect, complete := true, true, true
	var err error
	for _, e := range d.facts[pools.Rollups] {
		if cfg.Binding == nil || e.GroupID != cfg.Binding.GroupID || e.Pool != cfg.ID || name != "" && name != e.Model || e.Bucket == nil || e.Bucket.Before(from) || !e.Bucket.Before(until) {
			continue
		}
		key := minuteKey{e.Model, e.Bucket.Unix()}
		if e.Scope == "direct_only" && !e.Disjoint {
			complete = false
			out.Scope = "partial"
			continue
		}
		if !e.Complete {
			complete = false
		}
		if old, ok := outer[key]; ok && (old.Scope == "final_all" && e.Scope != "final_all" || old.Scope == e.Scope && old.Version >= e.Version) {
			continue
		}
		outer[key] = e
	}
	for _, e := range outer {
		out.Scope = "partial"
		counts := []*int64{&out.Accepted, &out.Delivered, &out.Input, &out.Cached}
		for i, val := range []int64{e.Accepted, e.Delivered, e.Input, e.Cached} {
			*counts[i], err = pools.AddMoney(*counts[i], val)
			if err != nil {
				return out, err
			}
		}
		if e.Input > 0 && e.Complete {
			out.Trusted += e.Delivered
		}
		if e.Net == nil || e.Scope != "final_all" {
			completeRevenue = false
		} else {
			net, err = pools.AddMoney(net, *e.Net)
			if err != nil {
				return out, err
			}
		}
		if e.Direct == nil {
			completeDirect = false
		} else {
			direct, err = pools.AddMoney(direct, *e.Direct)
			if err != nil {
				return out, err
			}
		}
	}
	for _, e := range d.facts[pools.Settlements] {
		if e.Pool != cfg.ID || name != "" && name != e.Model || e.Observed.Before(from) || !e.Observed.Before(until) || e.Category == "probe" || e.Paid == nil {
			continue
		}
		amount := *e.Paid
		if e.Direction == "credit" {
			amount = -amount
		}
		out.CostKnown, err = pools.AddMoney(out.CostKnown, amount)
		if err != nil {
			return out, err
		}
		lane := out.channel(e.Channel)
		lane.Expense, err = pools.AddMoney(lane.Expense, amount)
		if err != nil {
			return out, err
		}
		if e.Direction == "debit" && e.Dispatch != "" {
			paid[e.Dispatch] = true
		}
	}
	// The planner only asks for Rapid's rolling hour. Preserve the exact
	// whole-group vs local coverage rules without retaining per-request data.
	if d.planned != nil {
		for key, volume := range d.planned.volumes {
			out.HC.merge(volume)
			if row, ok := outer[key]; !ok || row.Scope != "final_all" {
				out.poolVolume.merge(volume)
				if !ok {
					complete = false
				}
			}
		}
	}
	var times, ttft []int64
	byLane := map[int][]int64{}
	type exposureCount struct {
		total int64
		weak  [4]int64
	}
	users := map[string]exposureCount{}
	firstByRequest := map[string]int{}
	var lastMS int64
	if d.measure != nil && name != "" && from.Equal(d.measureFrom) && until.Equal(d.now) {
		out.Measurements = make(map[int]*laneMeasurements)
	}
	for e, readErr := range d.events(name, from, until) {
		if readErr != nil {
			return out, readErr
		}
		if e.PoolID != cfg.ID || name != "" && e.Model != name || e.Stamp < from.UnixMilli() || e.Stamp >= until.UnixMilli() {
			continue
		}
		if out.Measurements != nil {
			entry, ok := d.measure[e.ChannelID]
			if ok && e.Revision != "" && e.Revision == entry.Revision && e.Actual == entry.Actual(name) {
				m := out.Measurements[e.ChannelID]
				if m == nil {
					m = &laneMeasurements{}
					out.Measurements[e.ChannelID] = m
				}
				m.observe(e)
			}
		}
		lane := out.channel(e.ChannelID)
		switch e.Phase {
		case "dispatch":
			if e.Attempt == 1 {
				firstByRequest[e.RequestID] = e.ChannelID
			}
			out.Attempts++
			lane.Actual++
			lane.Last = e.Stamp / 1000
			if e.First {
				out.First++
				lane.First++
			}
			if e.Shadow > 0 {
				out.channel(e.Shadow).Shadow++
			}
			if !paid[e.DispatchID] {
				out.MissingCost++
			}
			if e.Exposure != nil {
				counter := users[e.Customer]
				counter.total++
				for i, q := range [...]float64{95, 97, 98, 99} {
					if e.Exposure.Unknown || e.Exposure.Q < q {
						counter.weak[i]++
					}
				}
				users[e.Customer] = counter
			}
			out.Reasons[e.Decision]++
			out.Loss, err = pools.AddMoney(out.Loss, e.EstimatedLoss)
			if err != nil {
				return out, err
			}
		case "outcome":
			if e.Attempt == 1 && judged(e.Outcome) && e.Attribution != "undetermined" && e.Attribution != "client_or_network" {
				out.SCount++
				if e.Outcome == "completed" {
					out.SOk++
				}
			}
			if e.Stream && e.Outcome == "interrupted" {
				out.Interruptions++
			}
		case "final":
			if e.Stamp >= lastMS {
				lastMS = e.Stamp
				out.Last, out.LastRoute, out.LastAt = e.Decision, e.ChannelID, e.Stamp/1000
			}
			out.Other[e.Outcome]++
			if e.Attempt == 0 {
				out.Unrouted++
				out.Reasons[e.Decision]++
			}
			if e.Decision == "owner" || e.Binding == "binding_used" {
				out.Fixed++
			}
			if e.Latency >= 0 {
				times = append(times, e.Latency)
				byLane[e.ChannelID] = append(byLane[e.ChannelID], e.Latency)
			}
			if e.TTFT > 0 {
				ttft = append(ttft, e.TTFT)
			}
			out.HC.add(e)
			lane.add(e)
			id := firstByRequest[e.RequestID]
			delete(firstByRequest, e.RequestID)
			if id != 0 && id != e.ChannelID && judged(e.Outcome) {
				lane.Accepted--
				out.channel(id).Accepted++
			}
			key := minuteKey{e.Model, e.Stamp / 60000 * 60}
			if row, ok := outer[key]; !ok || row.Scope != "final_all" {
				out.poolVolume.add(e)
				if !ok {
					complete = false
				}
			}
		}
	}
	if len(outer) > 0 {
		models := map[string]bool{}
		if name != "" {
			models[name] = true
		} else {
			for model, c := range cfg.Models {
				if c.Current != nil {
					models[model] = true
				}
			}
		}
		if len(models) == 0 {
			complete = false
		}
		for m := range models {
			for at := from.Truncate(time.Minute); at.Before(until.Truncate(time.Minute)); at = at.Add(time.Minute) {
				if _, ok := outer[minuteKey{m, at.Unix()}]; !ok {
					complete = false
					break
				}
			}
		}
		if complete {
			out.Scope = "whole_group"
		}
		if completeRevenue && complete {
			out.Revenue = &net
		}
		if completeDirect && complete {
			out.Direct = &direct
		}
	}
	out.Customers = len(users)
	for _, counter := range users {
		percent := pct(counter.weak[3], counter.total)
		if out.Worst == nil || *percent > *out.Worst {
			out.Worst = percent
		}
		limits := cfg.Defaults.Limits
		if plan != nil {
			limits = plan.Rules.Limits
		}
		if cfg.ID == pools.Official {
			for i, n := range counter.weak {
				if float64(n)*100 > limits.Caps[i]*float64(counter.total)+1e-8 {
					out.Over++
					break
				}
			}
		}
	}
	out.Success = pct(out.SOk, out.SCount)
	out.Final = pct(out.Delivered, out.Accepted)
	out.Delivery = pct(out.HC.Delivered, out.HC.Accepted)
	out.Cache = pct(out.Cached, out.Input)
	out.Coverage = pct(out.Trusted, out.Delivered)
	out.Controllable = pct(out.First, out.HC.Accepted)
	out.Unknown = pct(out.MissingCost, out.Attempts)
	out.Latency = p95(times)
	for id, list := range byLane {
		out.channel(id).Latency = p95(list)
	}
	out.TTFT = p95(ttft)
	if out.HC.Delivered > 0 {
		out.AvgAttempts = common.GetPointer(float64(out.Attempts) / float64(out.HC.Delivered))
	}
	if out.MissingCost == 0 && (out.Attempts > 0 || out.CostKnown != 0) {
		out.Cost = common.GetPointer(out.CostKnown)
	}
	if out.Revenue != nil && out.Direct != nil && (out.Cost != nil || out.Attempts == 0) {
		margin, err := pools.AddMoney(net, -direct)
		if err != nil {
			return out, err
		}
		margin, err = pools.AddMoney(margin, -out.CostKnown)
		if err != nil {
			return out, err
		}
		out.Margin = &margin
		out.MarginPct = pct(margin, net)
	}
	for _, m := range out.Measurements {
		m.FirstShare = pct(m.First, out.First)
		m.Success = pct(m.ok, m.judged)
		m.Cache = pct(m.cached, m.input)
		m.Latency = p95(m.latencies)
		m.latencies = nil
	}
	for id, l := range out.FirstByChannel {
		l.FirstShare = pct(l.First, out.First)
		l.DeliveryShare = pct(l.Delivered, out.HC.Delivered)
		l.TokenShare = pct(l.Input, out.HC.Input)
		if out.Cost != nil {
			l.CostShare = pct(l.Expense, out.CostKnown)
		}
		if plan != nil && l.FirstShare != nil {
			for _, lane := range plan.Lanes {
				if id == lane.ID {
					diff := *l.FirstShare - lane.Share*100
					l.Deviation = &diff
					out.MaxDeviation = max(out.MaxDeviation, math.Abs(diff))
				}
			}
		}
	}
	if out.Input > pools.MaxMoney || out.Cached > out.Input {
		return out, errors.New("invalid_usage")
	}
	return out, nil
}

func (d *poolData) freeze(cfg pools.Config, name string, s pools.Settings) string {
	end := d.now.Truncate(5 * time.Minute)
	split := end.Add(-5 * time.Minute)
	a, err := d.stats(cfg, name, split.Add(-5*time.Minute), split, nil)
	if err != nil {
		return "data_unavailable"
	}
	b, err := d.stats(cfg, name, split, end, nil)
	if err != nil {
		return "data_unavailable"
	}
	if a.HC.Accepted < 200 || b.HC.Accepted < 200 {
		return ""
	}
	if a.Delivery != nil && b.Delivery != nil && *a.Delivery-*b.Delivery > s.DropPP+1e-9 {
		return "delivery_regression"
	}
	if a.TTFT != nil && b.TTFT != nil && float64(*b.TTFT) > float64(*a.TTFT)*(1+s.RisePct/100) {
		return "latency_regression"
	}
	return ""
}
