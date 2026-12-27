package service

import (
	"errors"
	"os"
	"time"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/model"
	"github.com/QuantumNous/new-api/pkg/channel_scheduler/pools"
	"github.com/gin-gonic/gin"
	"github.com/google/uuid"
	"gorm.io/gorm"
)

var ErrProbeDeferred = errors.New("deferred_budget")

type PoolExtra struct {
	Amount   int64     `json:"amount_micros"`
	Currency string    `json:"currency"`
	Expires  time.Time `json:"expires_at"`
	Reason   string    `json:"reason"`
	Actor    int       `json:"actor_id"`
}

func (r *poolRuntime) budget(tx *gorm.DB, now time.Time) (pools.Budget, error) {
	settings := r.view.Load().Settings
	local := now.In(pools.Shanghai)
	start := time.Date(local.Year(), local.Month(), local.Day(), 0, 0, 0, 0, pools.Shanghai)
	b := pools.Budget{Day: pools.Day(now), Currency: settings.Currency, Enabled: settings.Budget, Upper: settings.Upper, Version: settings.Version, Breakdown: map[string]int64{}}
	events, err := poolFacts(tx.Where("kind = ? AND stamp >= ? AND stamp < ?", pools.Settlements, start.Unix(), start.AddDate(0, 0, 1).Unix()))
	if err != nil {
		return b, err
	}
	for _, e := range events {
		if e.Category == "probe" || e.Currency != b.Currency || e.Paid == nil || e.Observed.After(now) {
			continue
		}
		n := *e.Paid
		if e.Direction == "credit" {
			n = -n
		}
		b.Business, err = pools.AddMoney(b.Business, n)
		if err != nil {
			return b, err
		}
	}
	var extras []model.PoolRecord
	if err := tx.Where("kind = ? AND stamp >= ?", "extra", start.Unix()).Find(&extras).Error; err != nil {
		return b, err
	}
	for _, row := range extras {
		var e PoolExtra
		if err = common.UnmarshalJsonStr(row.Document, &e); err != nil {
			return b, err
		}
		if e.Currency == b.Currency && now.Before(e.Expires) {
			b.Extra, err = pools.AddMoney(b.Extra, e.Amount)
			if err != nil {
				return b, err
			}
		}
	}
	var rows []model.PoolProbe
	if err := tx.Where("day = ? AND currency = ?", b.Day, b.Currency).Find(&rows).Error; err != nil {
		return b, err
	}
	for _, p := range rows {
		switch p.State {
		case "deferred_budget":
			b.Deferred++
		case "settled":
			b.Paid, err = pools.AddMoney(b.Paid, p.Paid)
			if p.Paid > p.Upper {
				b.Over = true
			}
			if err == nil {
				b.Breakdown[p.Kind], err = pools.AddMoney(b.Breakdown[p.Kind], p.Paid)
			}
		case "reserved", "started":
			b.Pending, err = pools.AddMoney(b.Pending, p.Upper)
		}
		if err != nil {
			return b, err
		}
	}
	err = b.Recalculate()
	return b, err
}

func (r *poolRuntime) reserve(tx *gorm.DB, kind string, id int, revision string, upper int64, now time.Time) (model.PoolProbe, error) {
	b, err := r.budget(tx, now)
	if err != nil {
		return model.PoolProbe{}, err
	}
	if upper <= 0 || upper > pools.MaxMoney {
		return model.PoolProbe{}, errors.New("invalid_amount")
	}
	row := model.PoolProbe{ID: uuid.NewString(), Day: b.Day, Kind: kind, ChannelID: id, Revision: revision, Currency: b.Currency, State: "reserved", Upper: upper, Stamp: now.Unix(), Expires: now.Add(90 * time.Second).Unix()}
	if !b.Enabled || upper > b.Available || b.Over && kind != "recovery" || os.Getenv("HC_V7_DISABLE_PROBES") == "true" || r.probesPaused(id, kind) {
		row.State = "deferred_budget"
	}
	return row, tx.Create(&row).Error
}

// A conservative pause never affects business delivery or technical
// confirmations needed to bring back a channel.
func (r *poolRuntime) probesPaused(id int, kind string) bool {
	if kind == "recovery" {
		return false
	}
	set := r.plans.Load()
	if set == nil {
		return false
	}
	for k, plan := range set.Plans {
		cfg := r.view.Load().Configs[k.pool]
		if cfg.Models[k.model].Mode.Mode != pools.Active || r.view.Load().Settings.Stop {
			continue
		}
		for _, l := range plan.Lanes {
			if l.ID == id && l.Share > 0 && (plan.Revenue == nil || l.Cost == nil || !pools.Covers(*l.Cost, *plan.Revenue, plan.Rules.ReserveBP)) {
				return true
			}
		}
	}
	return false
}

func (r *poolRuntime) settleProbe(tx *gorm.DB, e pools.Event, commit bool, machine *poolMachine) (string, error) {
	var p model.PoolProbe
	result := tx.Where("id = ?", e.Reservation).Limit(1).Find(&p)
	if result.Error != nil {
		return "", result.Error
	}
	if result.RowsAffected == 0 || p.Currency != e.Currency || p.State != "started" && p.State != "settled" || e.Channel > 0 && (p.ChannelID != e.Channel || p.Revision != e.Revision) {
		return "invalid_reservation", nil
	}
	if e.Job != "" {
		var job model.PoolJob
		lookup := tx.Where("id = ? AND reservation = ?", e.Job, p.ID).Limit(1).Find(&job)
		if lookup.Error != nil {
			return "", lookup.Error
		}
		if lookup.RowsAffected == 0 || job.Model != e.Actual || job.State != "started" || job.Avoid == e.TestSet || machine != nil && job.Worker != machine.ID {
			return "invalid_quality_job", nil
		}
		if commit {
			if err := tx.Model(&job).Update("state", "complete").Error; err != nil {
				return "", err
			}
		}
	}
	if !commit || e.Paid == nil {
		return "", nil
	}
	// A supplier settlement may correct the worker's estimate. A late worker
	// result cannot overwrite a reconciled supplier charge.
	if p.State == "settled" && e.Category != "probe" {
		return "", nil
	}
	p.State = "settled"
	p.Paid = *e.Paid
	return "", tx.Save(&p).Error
}

const poolProbeKey = "scheduler_v7_probe"

type nativeProbe struct {
	runtime *poolRuntime
	id      string
	started bool
}

// ReserveNativeProbe guards manual, scheduled, idle, recovery, observation
// and quarantine test paths at their common adaptor boundary. Until explicitly
// enabled existing installations keep their native probe policy.
func ReserveNativeProbe(c *gin.Context, id int, kind string) (func(), error) {
	noop := func() {}
	r := schedulerPools.Load()
	if r == nil {
		return noop, nil
	}
	if os.Getenv("HC_V7_DISABLE_PROBES") == "true" || !r.leader() {
		return noop, ErrProbeDeferred
	}
	v := r.view.Load()
	if !v.Settings.Budget {
		return noop, nil
	}
	var row model.PoolProbe
	err := r.transaction(func(tx *gorm.DB) error {
		var err error
		row, err = r.reserve(tx, kind, id, v.Catalog[id].Revision, v.Settings.Upper, r.now())
		return err
	})
	if err != nil || row.State != "reserved" {
		return noop, ErrProbeDeferred
	}
	probe := &nativeProbe{runtime: r, id: row.ID}
	c.Set(poolProbeKey, probe)
	release := func() {
		if probe.started {
			return
		}
		_ = r.transaction(func(tx *gorm.DB) error {
			return tx.Model(&model.PoolProbe{}).Where("id = ? AND state = ?", row.ID, "reserved").Update("state", "released").Error
		})
	}
	return release, nil
}

// BeginPoolProbe is also used for adaptors that own their HTTP client. In
// that case a transport failure conservatively retains an unresolved charge.
func BeginPoolProbe(c *gin.Context) error { return beforeBudgetedProbe(c) }

func beforeBudgetedProbe(c *gin.Context) error {
	if c == nil {
		return nil
	}
	value, ok := c.Get(poolProbeKey)
	if !ok {
		return nil
	}
	p, ok := value.(*nativeProbe)
	if !ok {
		return ErrProbeDeferred
	}
	if p.started {
		return nil
	}
	if !p.runtime.leader() || c.Request.Context().Err() != nil {
		return ErrProbeDeferred
	}
	err := p.runtime.transaction(func(tx *gorm.DB) error {
		res := tx.Model(&model.PoolProbe{}).Where("id = ? AND state = ? AND expires > ?", p.id, "reserved", p.runtime.now().Unix()).Update("state", "started")
		if res.Error != nil || res.RowsAffected != 1 {
			return ErrProbeDeferred
		}
		return nil
	})
	if err != nil {
		return ErrProbeDeferred
	}
	p.started = true
	return nil
}

func (r *poolRuntime) expireReservations(tx *gorm.DB, now time.Time) error {
	if err := tx.Model(&model.PoolProbe{}).Where("state = ? AND expires <= ?", "reserved", now.Unix()).Update("state", "released").Error; err != nil {
		return err
	}
	return tx.Model(&model.PoolJob{}).Where("state = ? AND expires <= ?", "claimed", now.Unix()).Updates(map[string]any{"state": "queued", "lease_hash": "", "worker": "", "reservation": ""}).Error
}
