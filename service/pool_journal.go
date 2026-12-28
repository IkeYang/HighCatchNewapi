package service

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/model"
	"github.com/QuantumNous/new-api/pkg/channel_scheduler/pools"
	"github.com/google/uuid"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

// Only allow-listed, sanitized fields enter the journal. Never serialize a Gin
// context, an upstream request, a credential marker or a raw error.
type poolEvent struct {
	Move          *qualityMove    `json:"quality_move,omitempty"`
	Phase         string          `json:"phase"`
	RequestID     string          `json:"request_id"`
	DispatchID    string          `json:"dispatch_id,omitempty"`
	Attempt       int             `json:"attempt_no"`
	PoolID        string          `json:"pool_id"`
	Version       int64           `json:"config_version"`
	Model         string          `json:"model"`
	Actual        string          `json:"actual_model,omitempty"`
	ChannelID     int             `json:"channel_id,omitempty"`
	Revision      string          `json:"credential_revision,omitempty"`
	PlanID        string          `json:"plan_id,omitempty"`
	Mode          string          `json:"mode"`
	Decision      string          `json:"decision"`
	Reason        string          `json:"reason_code"`
	Source        string          `json:"selection_source,omitempty"`
	Binding       string          `json:"binding_state,omitempty"`
	First         bool            `json:"first_placement"`
	Fresh         bool            `json:"fresh"`
	Outcome       string          `json:"user_outcome"`
	Health        string          `json:"health_outcome,omitempty"`
	Attribution   string          `json:"attribution,omitempty"`
	Input         int64           `json:"input_tokens"`
	Cached        int64           `json:"cache_read_tokens"`
	Latency       int64           `json:"latency_ms"`
	TTFT          int64           `json:"ttft_ms,omitempty"`
	Stamp         int64           `json:"stamp_ms"`
	Stream        bool            `json:"stream"`
	Cost          string          `json:"cost_status"`
	EstimatedLoss int64           `json:"estimated_loss_micros,omitempty"`
	Shadow        int             `json:"shadow_channel_id,omitempty"`
	Eligible      []int           `json:"eligible,omitempty"`
	Excluded      map[int]string  `json:"excluded,omitempty"`
	Customer      string          `json:"customer,omitempty"`
	Exposure      *pools.Exposure `json:"exposure,omitempty"`
	Simulated     *pools.Exposure `json:"simulated,omitempty"`
	identity      string
}

type poolJournal struct {
	runtime  *poolRuntime
	dir      string
	wake     chan struct{}
	stop     chan struct{}
	done     chan struct{}
	mu       sync.Mutex
	failed   atomic.Bool
	pending  atomic.Int64
	oldest   atomic.Int64
	replayed atomic.Bool
}

func openPoolJournal(r *poolRuntime) (*poolJournal, error) {
	dir := os.Getenv("HC_V7_JOURNAL")
	if dir == "" {
		state := os.Getenv("CHANNEL_SCHEDULER_STATE_PATH")
		if state == "" {
			state = "/var/lib/new-api/channel-scheduler.json"
		}
		dir = state + ".v7-spool"
	}
	j := &poolJournal{runtime: r, dir: dir, wake: make(chan struct{}, 1), stop: make(chan struct{}), done: make(chan struct{})}
	if r.leader() {
		j.replay()
	}
	go j.loop()
	return j, nil
}

func (j *poolJournal) ready() bool {
	return j.replayed.Load() && !j.failed.Load() && j.pending.Load() < 4096
}

func (j *poolJournal) replay() {
	j.replayed.Store(false)
	if err := os.MkdirAll(j.dir, 0700); err != nil {
		j.failed.Store(true)
		return
	}
	if !j.flush() {
		return
	}
	// Reconstruct committed exposures in dispatch order, never from current Q.
	// An orphaned intent is kept for reconciliation, never resubmitted.
	start := j.runtime.now().AddDate(0, 0, -j.runtime.view.Load().Settings.Days).Unix()
	cursor := int64(0)
	var history []pools.Exposure
	for {
		var rows []model.PoolRecord
		if err := j.runtime.db.Where("kind = ? AND stamp >= ? AND id > ?", "dispatch", start, cursor).Order("id ASC").Limit(500).Find(&rows).Error; err != nil {
			j.failed.Store(true)
			return
		}
		for _, row := range rows {
			cursor = row.ID
			var event poolEvent
			if common.UnmarshalJsonStr(row.Document, &event) != nil {
				j.failed.Store(true)
				return
			}
			if event.Exposure != nil {
				history = append(history, *event.Exposure)
			}
			if event.Simulated != nil {
				history = append(history, *event.Simulated)
			}
		}
		if len(rows) < 500 {
			break
		}
	}
	j.runtime.book.Restore(history, j.runtime.view.Load().Settings, j.runtime.now())
	j.replayed.Store(true)
}

// Atomic spool files bound the request path to local append/rename. The writer
// never waits on SQL while a scheduler, admission or exposure lock is held.
func (j *poolJournal) append(e poolEvent) bool {
	if !j.runtime.leader() || j.pending.Load() >= 10000 {
		j.failed.Store(true)
		return false
	}
	raw, err := common.Marshal(e)
	if err != nil {
		j.failed.Store(true)
		return false
	}
	id, _ := uuid.NewV7()
	path := filepath.Join(j.dir, id.String()+".json")
	file, err := os.OpenFile(path+".part", os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
	if err != nil {
		j.failed.Store(true)
		return false
	}
	_, err = file.Write(raw)
	if err == nil && (e.Phase == "intent" || e.Phase == "dispatch") {
		err = file.Sync()
	}
	err = errors.Join(err, file.Close())
	if err == nil {
		err = os.Rename(path+".part", path)
	}
	if err != nil {
		j.failed.Store(true)
		return false
	}
	j.pending.Add(1)
	j.oldest.CompareAndSwap(0, e.Stamp)
	select {
	case j.wake <- struct{}{}:
	default:
	}
	return true
}

func (j *poolJournal) loop() {
	defer close(j.done)
	tick := time.NewTicker(2 * time.Second)
	defer tick.Stop()
	for {
		select {
		case <-j.stop:
			j.flush()
			return
		case <-tick.C:
			if !j.runtime.leader() {
				continue
			}
			if !j.replayed.Load() || j.failed.Load() {
				j.replay()
				continue
			}
			if j.pending.Load() == 0 {
				continue
			}
		case <-j.wake:
		}
		if j.runtime.leader() {
			j.flush()
		}
	}
}
func (j *poolJournal) close() { close(j.stop); <-j.done }

func (j *poolJournal) flush() bool {
	j.mu.Lock()
	defer j.mu.Unlock()
	if !j.runtime.leader() {
		return false
	}
	files, err := os.ReadDir(j.dir)
	if err != nil {
		j.failed.Store(true)
		return false
	}
	j.pending.Store(int64(len(files)))
	for _, f := range files {
		if f.IsDir() || !strings.HasSuffix(f.Name(), ".json") {
			continue
		}
		path := filepath.Join(j.dir, f.Name())
		raw, err := os.ReadFile(path)
		var e poolEvent
		if err != nil || common.Unmarshal(raw, &e) != nil || e.RequestID == "" || e.Phase == "" {
			j.failed.Store(true)
			return false
		}
		if err := j.runtime.db.Transaction(func(tx *gorm.DB) error { return persistPoolEvent(tx, e, string(raw)) }); err != nil {
			j.failed.Store(true)
			return false
		}
		if err := os.Remove(path); err != nil && !os.IsNotExist(err) {
			j.failed.Store(true)
			return false
		}
		j.pending.Add(-1)
	}
	if j.pending.Load() == 0 {
		j.oldest.Store(0)
	}
	j.failed.Store(false)
	return true
}

func persistPoolEvent(tx *gorm.DB, e poolEvent, raw string) error {
	key := poolHash("attempt", e.Phase, e.RequestID, e.Attempt)
	if e.Phase == "final" {
		key = poolHash("final", e.RequestID)
	}
	rec := model.PoolRecord{KeyHash: key, EventHash: key, Kind: e.Phase, PoolID: e.PoolID, Model: e.Model, ChannelID: e.ChannelID, Revision: e.Revision, RequestID: e.RequestID, PlanID: e.PlanID, Version: e.Version, Reason: e.Decision, Stamp: e.Stamp / 1000, Document: raw}
	if e.Phase == "dispatch" {
		rec.EventHash = poolHash("dispatch_id", e.DispatchID)
	}
	res := tx.Clauses(clause.OnConflict{DoNothing: true}).Create(&rec)
	if res.Error != nil || res.RowsAffected != 1 || e.Phase == "intent" {
		return res.Error
	}
	return model.AddPoolMinute(tx, model.PoolMinuteDelta{
		Scope: poolHash("minute", e.PoolID, e.Model, e.Actual, e.ChannelID, e.Revision, rec.Stamp/60),
		Pool:  e.PoolID, Model: e.Model, Actual: e.Actual, Revision: e.Revision, Channel: e.ChannelID, Minute: rec.Stamp / 60 * 60,
		Dispatch: e.Phase == "dispatch", First: e.Phase == "dispatch" && e.First, Final: e.Phase == "final", Delivered: e.Phase == "final" && e.Outcome == "completed",
		Input: e.Input, Cached: e.Cached,
	})
}
