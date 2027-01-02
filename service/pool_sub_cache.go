package service

import (
	"bytes"
	"context"
	"errors"
	"io"
	"net"
	"os"
	"sync"
	"sync/atomic"
	"time"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/model"
	"github.com/QuantumNous/new-api/pkg/channel_scheduler/pools"
	"gorm.io/gorm"
)

const (
	subCachePath       = "/run/hcv7cache/cache.sock"
	subCacheFact       = "sub_cache_site_60m"
	legacySubCacheFact = "sub_cache_sync"
	subCacheTTL        = 900
)

// The reader accepts one constant command. No account credentials, IDs, SQL,
// addresses or timing parameters can be supplied by the admin request.
type subCacheRuntime struct {
	mu   sync.Mutex
	busy atomic.Bool
	wake chan struct{}
	read func(context.Context) (subCacheBatch, string)
}

type subCacheRow struct {
	Pool     string `json:"pool"`
	Channel  int    `json:"channel_id"`
	Revision string `json:"revision"`
	subCacheHour
	Group *subCacheHour `json:"group_hour,omitempty"`
}

type subCacheHour struct {
	Models   int    `json:"model_count"`
	Requests int64  `json:"requests"`
	Input    int64  `json:"input"`
	Cached   *int64 `json:"cached"`
	Latest   int64  `json:"latest"`
}

type subCacheLink struct {
	Pool     string `json:"pool"`
	Channel  int    `json:"channel_id"`
	Revision string `json:"revision"`
	State    string `json:"state"`
}

type subCacheBatch struct {
	Links       []subCacheLink `json:"links"`
	Schema      int            `json:"schema"`
	AsOf        int64          `json:"as_of"`
	Scope       int            `json:"scope"`
	Verified    int            `json:"verified"`
	Unavailable int            `json:"unavailable"`
	Changed     int            `json:"changed"`
	Rows        []subCacheRow  `json:"rows"`
}

type subCacheState struct {
	Version    int64         `json:"version"`
	Enabled    bool          `json:"enabled"`
	Interval   int           `json:"interval_minutes"`
	Pending    bool          `json:"pending"`
	Attempt    int64         `json:"last_attempt"`
	Manual     bool          `json:"manual"`
	Failure    string        `json:"failure"`
	ReceivedMS int64         `json:"received_ms"`
	Batch      subCacheBatch `json:"batch"`
}

func (r *poolRuntime) hasSubCache() bool {
	return r != nil && !common.QualityLab && r.requireActive && r.operational && r.subCache.read != nil
}

func requestSubCache(ctx context.Context) (subCacheBatch, string) {
	if path := os.Getenv("QUALITY_PRESSURE_PATH"); path != "" {
		if _, err := os.Stat(path); !os.IsNotExist(err) {
			return subCacheBatch{}, "busy"
		}
	}
	return readSubCacheSocket(ctx, subCachePath)
}

func readSubCacheSocket(ctx context.Context, path string) (subCacheBatch, string) {
	var empty subCacheBatch
	d := net.Dialer{Timeout: time.Second}
	conn, err := d.DialContext(ctx, "unix", path)
	if err != nil {
		return empty, "unavailable"
	}
	defer conn.Close()
	stop := context.AfterFunc(ctx, func() { _ = conn.Close() })
	defer stop()
	if conn.SetDeadline(time.Now().Add(8*time.Second)) != nil {
		return empty, "unavailable"
	}
	if _, err = io.WriteString(conn, "cache-v3\n"); err != nil || conn.(*net.UnixConn).CloseWrite() != nil {
		return empty, "unavailable"
	}
	body, err := io.ReadAll(io.LimitReader(conn, 65537))
	if err != nil || len(body) == 0 || len(body) > 65536 {
		return empty, "unavailable"
	}
	var reply struct {
		subCacheBatch
		Error string `json:"error"`
	}
	dec := common.NewJSONStreamDecoder(bytes.NewReader(body))
	dec.DisallowUnknownFields()
	if dec.Decode(&reply) != nil || dec.Decode(new(any)) != io.EOF {
		return empty, "invalid"
	}
	if reply.Error == "busy" {
		return empty, "busy"
	}
	if reply.Error != "" {
		return empty, "unavailable"
	}
	return reply.subCacheBatch, ""
}

func (h subCacheHour) valid(at int64) bool {
	return h.Models > 0 && int64(h.Models) <= h.Requests && h.Requests <= 1e7 &&
		h.Input >= h.Requests && h.Input <= 1e15 && h.Cached != nil && *h.Cached >= 0 &&
		*h.Cached <= h.Input && h.Latest >= at-3600 && h.Latest <= at
}

func (h subCacheHour) observation() pools.CacheHour {
	return pools.CacheHour{Models: h.Models, Latest: h.Latest, Requests: h.Requests,
		Input: h.Input, Cached: *h.Cached, Percent: *pct(*h.Cached, h.Input)}
}

func (b subCacheBatch) valid() bool {
	if b.Schema != 3 || b.AsOf <= 0 || b.Scope < 1 || b.Scope > 96 || b.Verified < 0 || b.Verified > b.Scope ||
		b.Unavailable < 0 || b.Unavailable > b.Scope || b.Changed < 0 || b.Changed > b.Scope ||
		len(b.Links) != b.Scope || b.Verified+b.Unavailable+b.Changed != b.Scope || b.Rows == nil || len(b.Rows) > b.Verified {
		return false
	}
	type key struct {
		pool    string
		channel int
	}
	seen := make(map[key]bool)
	revisions := map[int]string{}
	accounts := map[key]subCacheLink{}
	counts := map[string]int{}
	for _, link := range b.Links {
		k := key{link.Pool, link.Channel}
		if !pools.ValidPool(link.Pool) || link.Channel <= 0 || !pools.ValidID(link.Revision) || len(link.Revision) > 40 || accounts[k].Channel != 0 {
			return false
		}
		if old, ok := revisions[link.Channel]; ok && old != link.Revision {
			return false
		}
		revisions[link.Channel] = link.Revision
		accounts[k] = link
		counts[link.State]++
	}
	if counts["verified"] != b.Verified || counts["unavailable"] != b.Unavailable || counts["changed"] != b.Changed {
		return false
	}
	totals := make(map[int]pools.CacheHour)
	for _, row := range b.Rows {
		k := key{row.Pool, row.Channel}
		if seen[k] || accounts[k].State != "verified" || accounts[k].Revision != row.Revision || !row.valid(b.AsOf) {
			return false
		}
		if g := row.Group; g != nil && (!g.valid(b.AsOf) || g.Models > row.Models || g.Requests > row.Requests ||
			g.Latest > row.Latest || *g.Cached > *row.Cached || g.Input-*g.Cached > row.Input-*row.Cached) {
			return false
		}
		observation := row.observation()
		if prior, exists := totals[row.Channel]; exists && prior != observation {
			return false
		}
		totals[row.Channel] = observation
		seen[k] = true
	}
	for k, link := range accounts {
		if _, exists := totals[k.channel]; exists && link.State == "verified" && !seen[k] {
			return false
		}
	}
	return true
}

func readSubCacheState(db *gorm.DB) (subCacheState, error) {
	var fact model.PoolFact
	// Leave the former reader's state intact for an independent rollback.
	// A newer operator change during a rollback still takes precedence.
	res := db.Where("fact_id IN ? AND kind IN ?", []string{poolHash(subCacheFact), poolHash(legacySubCacheFact)}, []string{subCacheFact, legacySubCacheFact}).
		Order("revision DESC, kind ASC").Limit(1).Find(&fact)
	if res.Error != nil || res.RowsAffected == 0 {
		return subCacheState{Enabled: true, Interval: 5}, res.Error
	}
	var s subCacheState
	if len(fact.Document) > 65000 || common.UnmarshalJsonStr(fact.Document, &s) != nil || s.Version != fact.Revision ||
		s.Interval < 1 || s.Interval > 10 || s.Version < 0 || s.Attempt < 0 {
		return subCacheState{}, errors.New("invalid_cache_state")
	}
	if fact.Kind == legacySubCacheFact || s.Batch.Schema == 1 || s.Batch.Schema == 2 {
		// Keep the operator's schedule and pending work. Never reinterpret a
		// legacy group or model observation as an all-groups reference.
		s.Batch, s.ReceivedMS, s.Attempt, s.Failure, s.Manual = subCacheBatch{}, 0, 0, "", false
	}
	if s.ReceivedMS != 0 && (!s.Batch.valid() || s.Batch.AsOf > s.ReceivedMS/1000 || s.Batch.AsOf < s.ReceivedMS/1000-30) ||
		s.ReceivedMS == 0 && (s.Batch.AsOf != 0 || len(s.Batch.Rows) != 0) {
		return subCacheState{}, errors.New("invalid_cache_state")
	}
	return s, nil
}

func (s subCacheState) save(tx *gorm.DB, now int64) error {
	doc, err := poolDocument(s)
	if err != nil {
		return err
	}
	return tx.Save(&model.PoolFact{FactID: poolHash(subCacheFact), Kind: subCacheFact, Revision: s.Version, Stamp: now, Document: doc}).Error
}

func (s subCacheState) next() int64 {
	if !s.Enabled {
		return 0
	}
	if s.Attempt == 0 {
		return 0
	}
	return s.Attempt + int64(s.Interval)*60
}

// Replace the three groups together. The query never runs under publication,
// a tenant control lock, or a database transaction. This snapshot cannot
// provide revenue, quality, request counts, accounting or customer statistics.
func (r *poolRuntime) publishSubCache(s subCacheState) {
	if s.ReceivedMS <= 0 || s.Batch.AsOf+subCacheTTL <= r.now().Unix() || s.ReceivedMS > r.now().UnixMilli() {
		return
	}
	next := &automaticInputs{Groups: map[string]measuredInputs{}}
	// The read-only source lists the original SUB memberships. A V7 move
	// does not change them. Reuse a verified site total only for the same
	// channel and credential revision, never the original group's subtotal.
	site := map[int]subCacheLink{}
	for _, link := range s.Batch.Links {
		if prior, ok := site[link.Channel]; !ok || prior.State == "verified" {
			site[link.Channel] = link
		}
	}
	for _, id := range pools.IDs {
		group := measuredInputs{AsOf: s.Batch.AsOf, ReceivedMS: s.ReceivedMS, AccountCache: map[accountIdentity]accountMeasurement{}, CacheLinks: map[int]subCacheLink{}}
		for _, link := range s.Batch.Links {
			if link.Pool == id {
				group.CacheLinks[link.Channel] = link
			}
		}
		for cid, link := range site {
			if _, ok := group.CacheLinks[cid]; !ok && link.State == "verified" {
				group.CacheLinks[cid] = link
			}
		}
		for _, row := range s.Batch.Rows {
			link := group.CacheLinks[row.Channel]
			if link.State != "verified" || link.Pool != row.Pool || link.Revision != row.Revision {
				continue
			}
			key := accountIdentity{row.Channel, row.Revision}
			ref := &pools.CacheReference{AsOf: s.Batch.AsOf, Until: s.Batch.AsOf + subCacheTTL,
				Scope: "all_groups", CacheHour: row.observation()}
			if row.Pool == id && row.Group != nil {
				sample := row.Group.observation()
				ref.Group = &sample
			}
			group.AccountCache[key] = accountMeasurement{CachePct: &ref.Percent, Models: ref.Models, Reference: ref}
		}
		next.Groups[id] = group
	}
	r.publication.Lock()
	defer r.publication.Unlock()
	r.inputs.Store(next)
	r.signal()
}

func (r *poolRuntime) runSubCache(ctx context.Context) {
	ticker := time.NewTicker(10 * time.Second)
	defer ticker.Stop()
	var retry time.Time
	for {
		if r.leader() && !r.now().Before(retry) {
			if err := r.syncSubCache(ctx); err != nil && ctx.Err() == nil {
				// A failed local commit must not turn into a tight source loop.
				retry = r.now().Add(time.Minute)
				common.SysError("SUB cache snapshot could not be saved or loaded")
			}
		}
		select {
		case <-ctx.Done():
			return
		case <-r.subCache.wake:
		case <-ticker.C:
		}
	}
}

func (r *poolRuntime) syncSubCache(ctx context.Context) error {
	if !r.hasSubCache() || !r.leader() || !r.subCache.mu.TryLock() {
		return nil
	}
	defer r.subCache.mu.Unlock()
	s, err := readSubCacheState(r.db.WithContext(ctx))
	if err != nil {
		return err
	}
	now := r.now()
	if current := r.inputs.Load(); current == nil || current.Groups[pools.Rapid].ReceivedMS != s.ReceivedMS {
		r.publishSubCache(s)
	}
	if !s.Pending && (!s.Enabled || now.Unix() < s.next()) {
		return nil
	}
	r.subCache.busy.Store(true)
	defer r.subCache.busy.Store(false)
	s.Attempt, s.Manual, s.Pending = now.Unix(), s.Pending, false
	batch, failure := r.subCache.read(ctx)
	if ctx.Err() != nil {
		return ctx.Err()
	}
	now = r.now()
	if failure == "" && (!batch.valid() || batch.AsOf <= s.Batch.AsOf || batch.AsOf > now.Unix() || batch.AsOf < now.Unix()-30) {
		failure = "invalid"
	}
	if failure == "" {
		s.Batch, s.ReceivedMS = batch, now.UnixMilli()
	}
	s.Failure = failure
	err = r.transaction(func(tx *gorm.DB) error {
		// Fence a stale leader or a control update made during a handover.
		current, err := readSubCacheState(tx)
		if err != nil {
			return err
		}
		if current.Version != s.Version || current.Attempt >= s.Attempt {
			return model.ErrPoolStandby
		}
		return s.save(tx, now.Unix())
	})
	if err == nil && failure == "" {
		r.publishSubCache(s)
	}
	return err
}

// Only summary counts and timestamps are exposed here. Account reference
// values are served with the immutable plan that actually evaluated them.
func (r *poolRuntime) subCacheStatus(ctx context.Context) (any, error) {
	if !r.hasSubCache() {
		return map[string]any{"configured": false}, nil
	}
	s, err := readSubCacheState(r.db.WithContext(ctx))
	if err != nil {
		return nil, err
	}
	now := r.now().Unix()
	until := int64(0)
	if s.Batch.AsOf > 0 {
		until = s.Batch.AsOf + subCacheTTL
	}
	plans := r.plans.Load()
	published := plans != nil && until > now && s.ReceivedMS > 0 && plans.subCacheAt == s.ReceivedMS
	return map[string]any{"configured": true, "published": published, "version": s.Version, "enabled": s.Enabled, "interval_minutes": s.Interval,
		"pending": s.Pending, "running": r.subCache.busy.Load(), "last_attempt": s.Attempt, "manual": s.Manual,
		"failure": s.Failure, "as_of": s.Batch.AsOf, "valid_until": until, "next_at": s.next(),
		"cooldown": max(0, s.Attempt+60-now), "verified": s.Batch.Verified, "scope": s.Batch.Scope,
		"unavailable": s.Batch.Unavailable, "changed": s.Batch.Changed, "samples": len(s.Batch.Rows),
		"fresh": until > now && s.Batch.AsOf <= now}, nil
}

func PoolSubCacheWrite(ctx context.Context, actor int, action, key string, raw []byte) (any, error) {
	r := schedulerPools.Load()
	if !r.hasSubCache() {
		return nil, &PoolAPIError{Status: 503, Code: "sub_cache_unconfigured"}
	}
	if actor <= 0 || len(key) < 8 || !pools.ValidID(key) {
		return nil, errors.New("idempotency_key_required")
	}
	var cmd struct {
		Version  *int64 `json:"base_version"`
		Interval *int   `json:"interval_minutes"`
		Enabled  *bool  `json:"enabled"`
	}
	dec := common.NewJSONStreamDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	manual := action == "sub-cache-fetch"
	if len(raw) > 1024 || dec.Decode(&cmd) != nil || dec.Decode(new(any)) != io.EOF || cmd.Version == nil || *cmd.Version < 0 ||
		manual && (cmd.Interval != nil || cmd.Enabled != nil) ||
		!manual && (action != "sub-cache-schedule" || cmd.Interval == nil || *cmd.Interval < 1 || *cmd.Interval > 10 || cmd.Enabled == nil) {
		return nil, errors.New("invalid_cache_control")
	}
	op := model.PoolOperation{OpID: poolHash(subCacheFact, actor, key), Digest: poolHash(action, cmd), Stamp: r.now().Unix()}
	if !r.subCache.mu.TryLock() {
		return nil, poolConflict("sub_cache_busy", 0)
	}
	defer r.subCache.mu.Unlock()
	var result struct {
		Version int64 `json:"version"`
		Queued  bool  `json:"queued"`
	}
	err := r.transaction(func(tx *gorm.DB) error {
		if err := ctx.Err(); err != nil {
			return err
		}
		var prior model.PoolOperation
		found := tx.Where("op_id = ?", op.OpID).Limit(1).Find(&prior)
		if found.Error != nil {
			return found.Error
		}
		if found.RowsAffected > 0 {
			if prior.Digest != op.Digest {
				return poolConflict("idempotency_conflict", 0)
			}
			return common.UnmarshalJsonStr(prior.Result, &result)
		}
		s, err := readSubCacheState(tx)
		if err != nil {
			return err
		}
		if s.Version != *cmd.Version {
			return poolConflict("version_conflict", s.Version)
		}
		if s.Pending {
			return poolConflict("sub_cache_busy", s.Version)
		}
		if manual {
			if s.Attempt+60 > op.Stamp {
				return poolConflict("sub_cache_cooldown", s.Version)
			}
			s.Pending = true
		} else {
			s.Enabled, s.Interval = *cmd.Enabled, *cmd.Interval
		}
		s.Version++
		if err := s.save(tx, op.Stamp); err != nil {
			return err
		}
		audit := map[string]any{"action": action, "actor_id": actor, "enabled": s.Enabled, "interval_minutes": s.Interval, "base_version": *cmd.Version}
		if err := storePoolRecord(tx, model.PoolRecord{KeyHash: poolHash("audit", op.OpID), Kind: "audit", Reason: action, Version: s.Version, Stamp: op.Stamp}, audit); err != nil {
			return err
		}
		result.Version, result.Queued = s.Version, s.Pending
		op.Result, err = poolDocument(result)
		if err != nil {
			return err
		}
		return tx.Create(&op).Error
	})
	if err != nil {
		return nil, err
	}
	select {
	case r.subCache.wake <- struct{}{}:
	default:
	}
	return result, nil
}
