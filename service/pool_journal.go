package service

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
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
	SelectedPlan  string          `json:"selected_plan_id,omitempty"`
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
	runtime      *poolRuntime
	dir          string
	wake         chan struct{}
	cancel       context.CancelFunc
	done         chan struct{}
	mu           sync.Mutex // only guards epoch transitions, never held over I/O
	target       int64
	cursor       int64 // only the journal worker advances this in-process checkpoint
	window, days int
	failed       atomic.Bool
	pending      atomic.Int64
	oldest       atomic.Int64
	replayed     atomic.Bool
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
	ctx, cancel := context.WithCancel(context.Background())
	j := &poolJournal{runtime: r, dir: dir, wake: make(chan struct{}, 1), cancel: cancel, done: make(chan struct{})}
	if r.epoch.Load() != 0 || r.leader() {
		j.beginRecovery(r.epoch.Load())
		j.notify()
	}
	go j.loop(ctx)
	return j, nil
}

func (j *poolJournal) ready() bool {
	return j.replayed.Load() && !j.failed.Load() && j.pending.Load() < 4096
}

func (j *poolJournal) notify() {
	select {
	case j.wake <- struct{}{}:
	default:
	}
}

func (j *poolJournal) beginRecovery(epoch int64) {
	j.mu.Lock()
	defer j.mu.Unlock()
	j.target = epoch
	j.replayed.Store(false)
	j.runtime.book.SetRecovering(true)
}

func (j *poolJournal) replay(ctx context.Context) {
	r := j.runtime
	epoch := r.epoch.Load()
	if err := os.MkdirAll(j.dir, 0700); err != nil {
		j.failed.Store(true)
		return
	}
	if !j.flush(ctx) {
		return
	}
	// Only durable dispatches count. Orphan intents remain for reconciliation.
	// A wider policy needs earlier rows, otherwise a retry or reacquisition
	// continues from the last complete page already present in this book.
	settings := r.view.Load().Settings
	if settings.Window > j.window || settings.Days > j.days {
		j.cursor = 0
	}
	j.window, j.days = settings.Window, settings.Days
	start := r.now().AddDate(0, 0, -settings.Days).Unix()
	const batch = 500
	var rows []model.PoolRecord
	history := make([]pools.Exposure, 0, batch*2)
	for r.leader() && epoch == r.epoch.Load() && ctx.Err() == nil {
		page, cancel := context.WithTimeout(ctx, 5*time.Second)
		err := r.db.WithContext(page).Select("id", "document").
			Where("kind = ? AND stamp >= ? AND id > ?", "dispatch", start, j.cursor).
			Order("id ASC").Limit(batch).Find(&rows).Error
		cancel()
		if err != nil {
			j.failed.Store(true)
			return
		}
		history = history[:0]
		for _, row := range rows {
			var event struct {
				Exposure  *pools.Exposure `json:"exposure"`
				Simulated *pools.Exposure `json:"simulated"`
			}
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
		if len(rows) > 0 {
			r.book.Restore(history, settings, r.now())
			j.cursor = rows[len(rows)-1].ID
		}
		if len(rows) < batch {
			j.mu.Lock()
			if j.target == epoch && r.leader() && ctx.Err() == nil {
				r.book.SetRecovering(false)
				j.replayed.Store(true)
				r.signal()
			}
			j.mu.Unlock()
			return
		}
		// Yield the database connection to foreground requests between pages.
		select {
		case <-ctx.Done():
			return
		case <-time.After(10 * time.Millisecond):
		}
	}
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
		// Account for the event before making it visible to the worker.
		j.pending.Add(1)
		j.oldest.CompareAndSwap(0, e.Stamp)
		err = os.Rename(path+".part", path)
		if err != nil && j.pending.Add(-1) == 0 {
			j.oldest.Store(0)
		}
	}
	if err != nil {
		_ = os.Remove(path + ".part")
		j.failed.Store(true)
		return false
	}
	j.notify()
	return true
}

// One worker owns flush and recovery. A spool write failure only needs a
// flush retry: commitments in this lease are already in the in-process book.
func (j *poolJournal) loop(ctx context.Context) {
	defer close(j.done)
	tick := time.NewTicker(2 * time.Second)
	defer tick.Stop()
	for {
		select {
		case <-ctx.Done():
			if j.pending.Load() > 0 {
				final, cancel := context.WithTimeout(context.Background(), 2*time.Second)
				j.flush(final)
				cancel()
			}
			return
		case <-tick.C:
			if j.replayed.Load() && !j.failed.Load() && j.pending.Load() == 0 {
				continue
			}
		case <-j.wake:
			if j.failed.Load() {
				continue // use the ticker for retries, never spin on incoming traffic
			}
		}
		if !j.runtime.leader() {
			continue
		}
		if !j.replayed.Load() {
			j.replay(ctx)
		} else {
			j.flush(ctx)
		}
	}
}

func (j *poolJournal) close() { j.cancel(); <-j.done }

func (j *poolJournal) flush(ctx context.Context) bool {
	if !j.runtime.leader() {
		return false
	}
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	files, err := os.ReadDir(j.dir)
	if err != nil {
		j.failed.Store(true)
		return false
	}
	files = slices.DeleteFunc(files, func(f os.DirEntry) bool {
		return f.IsDir() || !strings.HasSuffix(f.Name(), ".json")
	})
	// A restart may leave durable work on disk. The sole worker may
	// increase the pending count here, but must not erase concurrent appends
	// that became visible after ReadDir or count unfinished .part files.
	n := int64(len(files))
	for previous := j.pending.Load(); previous < n; previous = j.pending.Load() {
		if j.pending.CompareAndSwap(previous, n) {
			break
		}
	}
	for _, f := range files {
		if ctx.Err() != nil || !j.runtime.leader() {
			return false
		}
		path := filepath.Join(j.dir, f.Name())
		raw, err := os.ReadFile(path)
		var e poolEvent
		if err != nil || common.Unmarshal(raw, &e) != nil || e.RequestID == "" || e.Phase == "" {
			j.failed.Store(true)
			return false
		}
		if err := j.runtime.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error { return persistPoolEvent(tx, e, string(raw)) }); err != nil {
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
