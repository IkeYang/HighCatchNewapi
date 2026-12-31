package service

import (
	"errors"
	"iter"
	"sync"
	"time"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/model"
	"github.com/QuantumNous/new-api/pkg/channel_scheduler/pools"
	"gorm.io/gorm"
)

// A fixed watermark makes the model, rolling-hour and freeze windows agree
// even when a request finishes or an older journal entry arrives mid-report.
// Only the admin-side query holds a database cursor. Release it on all exits.
type poolReport struct {
	db          *gorm.DB
	high        int64
	pool, model string
	from, to    int64
}

func (d *poolData) events(name string, from, until time.Time) iter.Seq2[poolEvent, error] {
	return func(yield func(poolEvent, error) bool) {
		r := d.report
		if r == nil {
			for _, e := range d.traffic {
				if !yield(e, nil) {
					return
				}
			}
			return
		}
		if r.model != "" {
			if name != "" && name != r.model {
				return
			}
			name = r.model
		}
		start, end := max(from.UnixMilli(), r.from), min(until.UnixMilli(), r.to)
		if end <= start || r.high == 0 {
			return
		}
		// One indexed time range per phase. Consume placements before
		// completions, so retry attribution does not depend on row order.
		const maxReportEvents = 600000
		seen := 0
		for _, phase := range []string{"dispatch", "outcome", "final"} {
			q := r.db.Model(&model.PoolRecord{}).Select("document").Where("pool_id = ? AND kind = ? AND stamp >= ? AND stamp <= ? AND id <= ?", r.pool, phase, start/1000, (end-1)/1000, r.high)
			if name != "" {
				q = q.Where("model = ?", name)
			}
			rows, err := q.Order("stamp ASC, id ASC").Limit(maxReportEvents - seen + 1).Rows()
			if err != nil {
				yield(poolEvent{}, err)
				return
			}
			for rows.Next() {
				seen++
				if seen > maxReportEvents {
					_ = rows.Close()
					yield(poolEvent{}, errors.New("report_window_too_large"))
					return
				}
				var doc string
				var e poolEvent
				if err = rows.Scan(&doc); err == nil {
					err = common.UnmarshalJsonStr(doc, &e)
				}
				if err != nil {
					_ = rows.Close()
					yield(poolEvent{}, err)
					return
				}
				if e.Stamp >= start && e.Stamp < end && !yield(e, nil) {
					_ = rows.Close()
					return
				}
			}
			err = rows.Err()
			if closeErr := rows.Close(); err == nil {
				err = closeErr
			}
			if err != nil {
				yield(poolEvent{}, err)
				return
			}
		}
	}
}

// Measurements belong to the current credential and actual upstream model.
// Manual targets, scores, predicted shares and old credentials are excluded.
// First-placement shares keep the entire group's window as the denominator.
type laneMeasurements struct {
	Attempts                  int64    `json:"attempts"`
	Delivered                 int64    `json:"delivered"`
	CacheSamples              int64    `json:"cache_samples"`
	First                     int64    `json:"first"`
	FirstShare                *float64 `json:"first_share"`
	Success                   *float64 `json:"success_pct"`
	Cache                     *float64 `json:"cache_pct"`
	Latency                   *int64   `json:"latency_p95_ms"`
	judged, ok, input, cached int64
	latencies                 []int64
}

func (m *laneMeasurements) observe(e poolEvent) {
	switch e.Phase {
	case "dispatch":
		m.Attempts++
		if e.First {
			m.First++
		}
	case "outcome":
		if !judged(e.Outcome) || e.Attribution == "undetermined" || e.Attribution == "client_or_network" {
			return
		}
		m.judged++
		if e.Outcome == "completed" {
			m.ok++
		}
		if e.Latency >= 0 {
			m.latencies = append(m.latencies, e.Latency)
		}
	case "final":
		if e.Outcome != "completed" {
			return
		}
		m.Delivered++
		if e.Input > 0 && e.Cached >= 0 && e.Cached <= e.Input {
			m.CacheSamples++
			m.input += e.Input
			m.cached += e.Cached
		}
	}
}

// A small recent-summary cache serves simultaneous dashboards. No request
// bodies, credentials or per-request history are retained. A new published
// plan, configuration, credential set or ledger state invalidates the entry.
type summaryKey struct {
	pool, model, window      string
	plan                     *pools.Snapshot
	version, settings, epoch int64
	catalog                  string
}
type cachedSummary struct {
	at   time.Time
	data map[string]any
}
type summaryCache struct {
	mu    sync.Mutex
	items map[summaryKey]cachedSummary
}

func (c *summaryCache) get(key summaryKey, now time.Time) map[string]any {
	c.mu.Lock()
	defer c.mu.Unlock()
	row, ok := c.items[key]
	if !ok || now.Before(row.at) || now.Sub(row.at) >= 5*time.Second ||
		key.plan == nil || key.plan.ValidUntil <= now.Unix() || row.at.In(pools.Shanghai).Day() != now.In(pools.Shanghai).Day() {
		return nil
	}
	return row.data
}

func (c *summaryCache) put(key summaryKey, now time.Time, data map[string]any) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.items == nil || len(c.items) >= 24 {
		c.items = make(map[summaryKey]cachedSummary)
	}
	c.items[key] = cachedSummary{at: now, data: data}
}
