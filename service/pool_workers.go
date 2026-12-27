package service

import (
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"errors"
	"net/http"
	"os"
	"runtime"
	"slices"
	"strings"
	"time"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/model"
	"github.com/QuantumNous/new-api/pkg/channel_scheduler/pools"
	"github.com/google/uuid"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

// Machines are provisioned out of band, not via a dashboard API. Their
// bearer credentials are high-entropy random values; the file holds only
// the SHA-256 verifier. No machine inherits a dashboard role or token scope.
type poolMachine struct {
	ID       string    `json:"producer"`
	Digest   string    `json:"sha256"`
	Peers    string    `json:"peers"`
	Scopes   []string  `json:"scopes"`
	Channels []int     `json:"channels"`
	Models   []string  `json:"models"`
	Pools    []string  `json:"pools"`
	Expires  time.Time `json:"expires_at"`
}

func (r *poolRuntime) loadMachines() error {
	path := os.Getenv("HC_V7_MACHINE_FILE")
	if path == "" {
		return nil
	}
	info, err := os.Stat(path)
	if err != nil || !info.Mode().IsRegular() || info.Size() > 1<<20 || runtime.GOOS != "windows" && info.Mode().Perm()&0077 != 0 {
		return errors.New("invalid_worker_configuration")
	}
	data, err := os.ReadFile(path)
	var workers []poolMachine
	if err != nil || common.Unmarshal(data, &workers) != nil {
		return errors.New("invalid_worker_configuration")
	}
	r.workers = make(map[string]poolMachine)
	for _, m := range workers {
		_, exists := r.workers[m.ID]
		digest, err := hex.DecodeString(m.Digest)
		if !pools.ValidID(m.ID) || len(m.ID) > 96 || exists || len(poolPeers(m.Peers)) == 0 || len(m.Scopes) == 0 || err != nil || len(digest) != 32 || m.Expires.IsZero() {
			return errors.New("invalid_worker_configuration")
		}
		r.workers[m.ID] = m
	}
	return nil
}
func (r *poolRuntime) machine(req *http.Request, kind string) (poolMachine, bool) {
	name := req.Header.Get("X-Producer")
	m, ok := r.workers[name]
	if !ok || len(req.Header.Values("Authorization")) != 1 || len(req.Header.Values("X-Producer")) != 1 || !m.Expires.After(r.now()) || !poolPeerAllowed(req.RemoteAddr, poolPeers(m.Peers)) {
		return poolMachine{}, false
	}
	bearer, ok := strings.CutPrefix(req.Header.Get("Authorization"), "Bearer ")
	if !ok || len(bearer) < 32 || len(bearer) > 512 || !slices.Contains(m.Scopes, kind) {
		return poolMachine{}, false
	}
	actual := sha256.Sum256([]byte(bearer))
	expected, _ := hex.DecodeString(m.Digest)
	return m, subtle.ConstantTimeCompare(expected, actual[:]) == 1
}
func (m poolMachine) permits(id int, modelName string) bool {
	return slices.Contains(m.Channels, id) && slices.Contains(m.Models, modelName)
}
func (m poolMachine) allows(kind string, e pools.Event, v *poolView) bool {
	if !slices.Contains(m.Scopes, kind) || e.Historical {
		return false
	}
	if e.Pool != "" && !slices.Contains(m.Pools, e.Pool) {
		return false
	}
	if e.Channel > 0 && !m.permits(e.Channel, e.Actual) {
		return false
	}
	if e.Model != "" && !slices.Contains(m.Models, e.Model) {
		return false
	}
	if kind == pools.Revenue || kind == pools.Rollups {
		return e.Pool != "" && e.Model != ""
	}
	if kind == pools.QualityEvents && (e.Job == "" || e.Reservation == "") {
		return false
	}
	return e.Channel > 0 && e.Actual != "" && v.Catalog[e.Channel].ID == e.Channel
}

func (r *poolRuntime) queueRecheck(tx *gorm.DB, e pools.Event, priority int) error {
	key := poolHash("recheck", e.Channel, e.Revision, e.Actual, e.Round, e.TestSet)
	job := model.PoolJob{ID: uuid.NewString(), TaskHash: key, PoolID: e.Pool, ChannelID: e.Channel, Revision: e.Revision, Model: e.Actual, Avoid: e.TestSet, State: "queued", Priority: priority, Stamp: r.now().Unix()}
	return tx.Clauses(clause.OnConflict{DoNothing: true}).Create(&job).Error
}

type PoolJobCommand struct {
	Worker      string   `json:"worker_id"`
	Models      []string `json:"models"`
	Upper       int64    `json:"upper_micros"`
	Reservation string   `json:"reservation_id"`
	Lease       string   `json:"lease"`
	Job         string   `json:"job_id"`
}

type PoolClaim struct {
	*model.PoolJob
	Lease  string `json:"lease,omitempty"`
	Reason string `json:"reason,omitempty"`
}

func (r *poolRuntime) claim(tx *gorm.DB, m poolMachine, cmd PoolJobCommand) (*PoolClaim, error) {
	now, v := r.now(), r.view.Load()
	upper := v.Settings.Upper
	if cmd.Worker != m.ID || len(cmd.Models) == 0 || cmd.Upper <= 0 || cmd.Upper > pools.MaxMoney {
		return nil, errors.New("invalid_claim")
	}
	if cmd.Upper < upper {
		return nil, nil
	}
	if err := r.expireReservations(tx, now); err != nil {
		return nil, err
	}
	var jobs []model.PoolJob
	if err := tx.Where("state = ? AND channel_id IN ? AND model IN ?", "queued", m.Channels, cmd.Models).Order("priority ASC, stamp ASC, id ASC").Find(&jobs).Error; err != nil {
		return nil, err
	}
	for _, job := range jobs {
		entry := v.Catalog[job.ChannelID]
		if !m.permits(job.ChannelID, job.Model) || job.PoolID != "" && !slices.Contains(m.Pools, job.PoolID) || !entry.Enabled || entry.Revision != job.Revision {
			continue
		}
		row, err := r.reserve(tx, "quality", job.ChannelID, job.Revision, upper, now)
		if err != nil {
			return nil, err
		}
		if row.State == "deferred_budget" {
			return &PoolClaim{Reason: row.State}, nil
		}
		lease := uuid.NewString()
		job.State = "claimed"
		job.Worker = m.ID
		job.LeaseHash = poolHash("lease", lease)
		job.Expires = row.Expires
		job.Reservation = row.ID
		if err := tx.Save(&job).Error; err != nil {
			return nil, err
		}
		return &PoolClaim{PoolJob: &job, Lease: lease}, nil
	}
	return nil, nil
}
func (r *poolRuntime) startJob(tx *gorm.DB, m poolMachine, cmd PoolJobCommand) error {
	now := r.now()
	if cmd.Worker != m.ID || cmd.Job == "" || cmd.Lease == "" || cmd.Reservation == "" {
		return errors.New("invalid_job")
	}
	var job model.PoolJob
	res := tx.Where("id = ? AND state = ? AND worker = ? AND reservation = ? AND expires > ?", cmd.Job, "claimed", m.ID, cmd.Reservation, now.Unix()).Limit(1).Find(&job)
	if res.Error != nil {
		return res.Error
	}
	if res.RowsAffected == 0 || !m.permits(job.ChannelID, job.Model) || subtle.ConstantTimeCompare([]byte(job.LeaseHash), []byte(poolHash("lease", cmd.Lease))) != 1 {
		return errors.New("invalid_lease")
	}
	entry := r.view.Load().Catalog[job.ChannelID]
	if !entry.Enabled || entry.Revision != job.Revision || os.Getenv("HC_V7_DISABLE_PROBES") == "true" || !r.view.Load().Settings.Budget {
		return errors.New("credential_changed")
	}
	updated := tx.Model(&model.PoolProbe{}).Where("id = ? AND state = ? AND expires > ?", job.Reservation, "reserved", now.Unix()).Update("state", "started")
	if updated.Error != nil {
		return updated.Error
	}
	if updated.RowsAffected != 1 {
		return errors.New("invalid_lease")
	}
	job.State = "started"
	job.LeaseHash = ""
	return tx.Save(&job).Error
}

func HandlePoolMachine(req *http.Request, kind, job string, raw []byte) (any, error) {
	r := schedulerPools.Load()
	if r == nil {
		return nil, model.ErrPoolStandby
	}
	scope := kind
	if kind == "start" || kind == "claim" {
		scope = "quality-jobs"
	}
	m, ok := r.machine(req, scope)
	if !ok {
		return nil, errors.New("scope_denied")
	}
	if kind == "catalog" {
		var catalog []map[string]any
		for _, id := range m.Channels {
			c := r.view.Load().Catalog[id]
			if c.ID <= 0 || !c.Enabled {
				continue
			}
			for _, name := range c.Models {
				if m.permits(id, c.Actual(name)) {
					catalog = append(catalog, map[string]any{"channel_id": id, "credential_revision": c.Revision, "actual_model": c.Actual(name), "types": m.Scopes})
				}
			}
		}
		return catalog, nil
	}
	var result any
	err := r.transaction(func(tx *gorm.DB) error {
		if scope == "quality-jobs" {
			var cmd PoolJobCommand
			if common.Unmarshal(raw, &cmd) != nil {
				return errors.New("invalid_job")
			}
			if kind == "start" {
				if cmd.Job != "" && cmd.Job != job {
					return errors.New("invalid_job")
				}
				cmd.Job = job
				if err := r.startJob(tx, m, cmd); err != nil {
					return err
				}
				result = map[string]string{"state": "started"}
				return nil
			}
			claim, err := r.claim(tx, m, cmd)
			result = claim
			return err
		}
		var batch pools.Batch
		if common.Unmarshal(raw, &batch) != nil || batch.Producer != m.ID {
			return errors.New("invalid_batch")
		}
		receipt, err := r.ingest(tx, kind, batch, true, &m)
		result = receipt
		return err
	})
	if err == nil && slices.Contains(pools.Feeds, kind) {
		r.signal()
	}
	return result, err
}
