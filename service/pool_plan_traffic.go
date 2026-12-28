package service

import (
	"sync"
	"time"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/model"
	"gorm.io/gorm"
)

// The persisted PoolMinute has no first-attempt attribution or fresh/bound
// split. Keep these counters locally, never the individual requests. Only
// the serial journal writer appends outcome/final rows within a lease epoch.
type planTrafficCache struct {
	mu     sync.Mutex
	byPool map[string]*closedMinutes
}

type closedMinutes struct {
	epoch, through, cursor int64
	buckets                map[int64]map[planLane]*planCounts
}

type planLane struct {
	inputIdentity
	model string
}

type planCounts struct {
	count, completed, first, firstOK, input, cached, trusted int64
	starts, fixed, hits                                      int64
	volume                                                   poolVolume
	hasFinal                                                 bool
}

func (c *planCounts) record(e poolEvent) {
	if e.Phase == "outcome" {
		if e.Attempt == 1 && judged(e.Outcome) && e.Attribution != "undetermined" && e.Attribution != "client_or_network" {
			c.first++
			if e.Outcome == "completed" {
				c.firstOK++
			}
		}
		return
	}
	c.hasFinal = true
	if e.Fresh {
		c.starts++
	} else if e.Outcome == "completed" {
		c.fixed += e.Input
		c.hits += e.Cached
	}
	c.volume.add(e)
	if judged(e.Outcome) {
		c.count++
		if e.Outcome == "completed" {
			c.completed++
			if e.Input > 0 {
				c.trusted++
				c.input += e.Input
				c.cached += e.Cached
			}
		}
	}
}

func (v *poolVolume) merge(x poolVolume) {
	v.Accepted += x.Accepted
	v.Delivered += x.Delivered
	v.Trusted += x.Trusted
	v.Input += x.Input
	v.Cached += x.Cached
}

type planTraffic struct {
	lanes       map[inputIdentity][2]planCounts
	starts      map[string]int64
	volumes     map[minuteKey]poolVolume
	fixed, hits int64
}

func (t *planTraffic) add(key planLane, c *planCounts, stamp, now int64) {
	both := t.lanes[key.inputIdentity]
	for i, window := range [...]int64{3600000, 86400000} {
		if stamp < now-window {
			continue
		}
		x := &both[i]
		x.count += c.count
		x.completed += c.completed
		x.first += c.first
		x.firstOK += c.firstOK
		x.trusted += c.trusted
		x.input += c.input
		x.cached += c.cached
	}
	t.lanes[key.inputIdentity] = both
	if c.hasFinal && stamp >= now-3600000 {
		t.starts[key.model] += c.starts
		k := minuteKey{key.model, stamp / 60000 * 60}
		v := t.volumes[k]
		v.merge(c.volume)
		t.volumes[k] = v
	}
	if stamp >= now-55*60000 {
		t.fixed += c.fixed
		t.hits += c.hits
	}
}

// Complete minutes are immutable except for late journal inserts. Read the
// open minute and the three partial left edges at millisecond precision.
func (cache *planTrafficCache) read(db *gorm.DB, pool string, now time.Time, epoch int64) (*planTraffic, error) {
	if !cache.mu.TryLock() {
		return nil, &PoolAPIError{Status: 429, Code: "planner_busy"}
	}
	defer cache.mu.Unlock()
	if cache.byPool == nil {
		cache.byPool = make(map[string]*closedMinutes)
	}
	top := now.Truncate(time.Minute).Unix()
	bottom := top - 86400
	m := cache.byPool[pool]
	if m == nil || m.epoch != epoch || m.through > top || m.through < bottom {
		m = &closedMinutes{epoch: epoch, through: bottom, buckets: make(map[int64]map[planLane]*planCounts)}
		cache.byPool[pool] = m
	}
	t := &planTraffic{lanes: make(map[inputIdentity][2]planCounts), starts: make(map[string]int64), volumes: make(map[minuteKey]poolVolume)}
	end := now.UnixMilli()
	// A failed or cancelled scan must never publish partially updated counts.
	scan := func(q *gorm.DB, persist bool) error {
		var batch []model.PoolRecord
		return q.Select("id", "document").FindInBatches(&batch, 500, func(tx *gorm.DB, _ int) error {
			for _, row := range batch {
				var e poolEvent
				if err := common.UnmarshalJsonStr(row.Document, &e); err != nil {
					return err
				}
				if e.PoolID != pool || (e.Phase != "outcome" && e.Phase != "final") {
					continue
				}
				key := planLane{inputIdentity{e.ChannelID, e.Revision, e.Actual}, e.Model}
				if !persist {
					if e.Stamp >= end-86400000 && e.Stamp < end {
						var c planCounts
						c.record(e)
						t.add(key, &c, e.Stamp, end)
					}
					continue
				}

				minute := e.Stamp / 60000 * 60
				if m.buckets[minute] == nil {
					m.buckets[minute] = make(map[planLane]*planCounts)
				}
				c := m.buckets[minute][key]
				if c == nil {
					c = new(planCounts)
					m.buckets[minute][key] = c
				}
				c.record(e)
			}
			return tx.Statement.Context.Err()
		}).Error
	}
	// Freeze the high-water mark across both scans. An older event may be
	// appended while the newly closed minute is being read.
	var last model.PoolRecord
	if err := db.Select("id").Order("id DESC").Limit(1).Find(&last).Error; err != nil {
		return nil, err
	}
	q := db.Model(&model.PoolRecord{}).Where("pool_id = ? AND kind IN ? AND id <= ?", pool, []string{"final", "outcome"}, last.ID).Session(&gorm.Session{})
	// Keep the ID and time predicates separate so late inserts can use the
	// primary key and newly closed minutes can use the kind + stamp index.
	if m.through > bottom && last.ID > m.cursor {
		if err := scan(q.Where("id > ? AND stamp >= ? AND stamp < ?", m.cursor, bottom, m.through), true); err != nil {
			delete(cache.byPool, pool)
			return nil, err
		}
	}
	if top > m.through {
		if err := scan(q.Where("stamp >= ? AND stamp < ?", m.through, top), true); err != nil {
			delete(cache.byPool, pool)
			return nil, err
		}
		m.through = top
	}
	m.cursor = last.ID
	partial := end > top*1000
	for minute, rows := range m.buckets {
		if minute < bottom {
			delete(m.buckets, minute)
			continue
		}
		if partial && (minute == bottom || minute == top-3600 || minute == top-55*60) {
			continue
		}
		for k, c := range rows {
			t.add(k, c, minute*1000, end)
		}
	}
	if partial {
		for _, minute := range [...]int64{bottom, top - 3600, top - 55*60, top} {
			if err := scan(q.Where("stamp >= ? AND stamp < ?", minute, minute+60), false); err != nil {
				return nil, err
			}
		}
	}
	return t, nil
}
