package service

import (
	"errors"
	"slices"
	"strings"
	"time"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/model"
	"github.com/QuantumNous/new-api/pkg/channel_scheduler/pools"
	"gorm.io/gorm"
)

type FeedIssue struct {
	Row  int    `json:"row"`
	Code string `json:"code"`
}
type FeedResult struct {
	Digest      string      `json:"digest"`
	Accepted    int         `json:"accepted"`
	Duplicate   int         `json:"duplicate"`
	Quarantined int         `json:"quarantined"`
	Rejected    int         `json:"rejected"`
	Errors      []FeedIssue `json:"field_errors"`
}

func poolDocument(v any) (string, error) {
	data, err := common.Marshal(v)
	if err != nil {
		return "", err
	}
	if len(data) > 65000 {
		return "", errors.New("document_size_limit")
	}
	return string(data), nil
}

func storePoolRecord(tx *gorm.DB, row model.PoolRecord, v any) error {
	raw, err := poolDocument(v)
	if err != nil {
		return err
	}
	row.Document = raw
	if row.EventHash == "" {
		row.EventHash = row.KeyHash
	}
	return tx.Create(&row).Error
}

func poolFact(tx *gorm.DB, key string) (pools.Event, bool, error) {
	var row model.PoolFact
	res := tx.Where("fact_id = ?", key).Limit(1).Find(&row)
	if res.Error != nil || res.RowsAffected == 0 {
		return pools.Event{}, false, res.Error
	}
	var e pools.Event
	err := common.UnmarshalJsonStr(row.Document, &e)
	return e, true, err
}

func poolFacts(tx *gorm.DB) ([]pools.Event, error) {
	var rows []model.PoolFact
	if err := tx.Find(&rows).Error; err != nil {
		return nil, err
	}
	out := make([]pools.Event, 0, len(rows))
	for _, row := range rows {
		var e pools.Event
		if err := common.UnmarshalJsonStr(row.Document, &e); err != nil {
			return nil, err
		}
		out = append(out, e)
	}
	return out, nil
}

func feedScopeIssue(v *poolView, kind string, e pools.Event, now time.Time) string {
	if e.Observed.After(now.Add(time.Minute)) {
		return "future_time"
	}
	if e.Channel > 0 {
		c, ok := v.Catalog[e.Channel]
		if !ok || e.Revision != c.Revision {
			return "credential_changed"
		}
		if e.Actual != "" && !slices.ContainsFunc(c.Models, func(name string) bool { return c.Actual(name) == e.Actual }) {
			return "model_changed"
		}
	}
	if e.Pool != "" {
		cfg := v.Configs[e.Pool]
		if cfg.Binding == nil || e.GroupID > 0 && e.GroupID != cfg.Binding.GroupID {
			return "binding_changed"
		}
		if (kind == pools.Revenue || kind == pools.Rollups) && !slices.ContainsFunc(poolEntries(v, e.Pool), func(c pools.CatalogEntry) bool { return slices.Contains(c.Models, e.Model) }) {
			return "model_changed"
		}
	}
	return ""
}

func poolEntries(v *poolView, id string) []pools.CatalogEntry {
	list := make([]pools.CatalogEntry, 0)
	b := v.Configs[id].Binding
	if b != nil {
		for _, c := range v.Catalog {
			if slices.Contains(c.Groups, b.Group) {
				list = append(list, c)
			}
		}
	}
	slices.SortFunc(list, func(a, b pools.CatalogEntry) int { return a.ID - b.ID })
	return list
}

// Avoid double counting a bucket and the attempt lines it covers. Aggregated
// evidence remains aggregated: it is never attached to an arbitrary dispatch.
func verifyBillingLine(tx *gorm.DB, e *pools.Event, all []pools.Event) string {
	if e.Category == "probe" {
		return ""
	}
	if e.Category == "refund" {
		var source *pools.Event
		credited := int64(0)
		for _, row := range all {
			if row.Line == e.Original {
				source = &row
			}
			if row.Original == e.Original && row.Line != e.Line && row.Paid != nil {
				var err error
				credited, err = pools.AddMoney(credited, *row.Paid)
				if err != nil {
					return "excess_refund"
				}
			}
		}
		if source == nil || source.Direction != "debit" || source.Paid == nil || source.Category == "probe" || source.Currency != e.Currency {
			return "unmatched_refund"
		}
		if *e.Paid > *source.Paid-credited {
			return "excess_refund"
		}
		e.Channel, e.Revision, e.Actual, e.Dispatch, e.Pool, e.Model = source.Channel, source.Revision, source.Actual, source.Dispatch, source.Pool, source.Model
		return ""
	}
	if e.Dispatch != "" {
		var rec model.PoolRecord
		res := tx.Where("kind = ? AND event_hash = ?", "dispatch", poolHash("dispatch_id", e.Dispatch)).Limit(1).Find(&rec)
		if res.Error != nil {
			return "settlement_unavailable"
		}
		if res.RowsAffected > 0 {
			var d poolEvent
			if common.UnmarshalJsonStr(rec.Document, &d) != nil || d.Revision != e.Revision || d.ChannelID != e.Channel || d.Actual != e.Actual || e.Pool != "" && d.PoolID != e.Pool {
				return "dispatch_mismatch"
			}
			e.Pool, e.Model = d.PoolID, d.Model
		} else if e.Pool != "" {
			return "dispatch_unknown"
		}
	}
	for _, row := range all {
		if row.Line == "" || row.Line == e.Line || row.Direction != "debit" || row.Category == "probe" || e.Channel != row.Channel || e.Revision != row.Revision || e.Actual != row.Actual {
			continue
		}
		if row.Scope == "attempt" && e.Scope == "attempt" {
			if row.Dispatch == e.Dispatch {
				return "duplicate_dispatch_charge"
			}
			continue
		}
		if e.Scope == "bucket" && row.Scope == "bucket" {
			if e.Bucket.Before(*row.BucketEnd) && row.Bucket.Before(*e.BucketEnd) {
				return "overlapping_bucket"
			}
			continue
		}
		bucket, attempt := e, &row
		if e.Scope == "attempt" {
			bucket, attempt = &row, e
		}
		if !attempt.Observed.Before(*bucket.Bucket) && attempt.Observed.Before(*bucket.BucketEnd) {
			return "overlapping_bucket"
		}
	}
	return ""
}

func (r *poolRuntime) ingest(tx *gorm.DB, kind string, batch pools.Batch, commit bool, machine *poolMachine) (FeedResult, error) {
	result := FeedResult{Digest: poolHash(kind, batch), Errors: []FeedIssue{}}
	if !pools.ValidID(batch.Producer) || strings.HasPrefix(strings.ToLower(batch.Producer), "sk-") || !slices.Contains(pools.Feeds, kind) || len(batch.Events) < 1 || len(batch.Events) > 500 {
		return result, errors.New("invalid_batch")
	}
	view, now := r.view.Load(), r.now().UTC()
	var lines []pools.Event
	if kind == pools.Settlements {
		var err error
		lines, err = poolFacts(tx.Where("kind = ?", kind))
		if err != nil {
			return result, err
		}
	}
	seen := map[string]bool{}
	for index, e := range batch.Events {
		if machine != nil && !machine.allows(kind, e, view) {
			return result, errors.New("scope_denied")
		}
		if err := e.Validate(kind, view.Settings.Currency); err != nil {
			result.Rejected++
			result.Errors = append(result.Errors, FeedIssue{index + 1, err.Error()})
			continue
		}
		if kind == pools.QualityEvents {
			e.Version = 1
		}
		key := poolHash(e.BusinessKey(kind)...)
		uid := poolHash("event", batch.Producer, e.EventID)
		revision := poolHash("revision", key, e.Version)
		if seen[uid] || seen[revision] {
			result.Duplicate++
			continue
		}
		var n int64
		if err := tx.Model(&model.PoolRecord{}).Where("key_hash = ? OR event_hash = ?", revision, uid).Count(&n).Error; err != nil {
			return result, err
		}
		if n != 0 {
			result.Duplicate++
			continue
		}
		prior, exists, err := poolFact(tx, key)
		if err != nil {
			return result, err
		}
		if exists && prior.Version >= e.Version {
			result.Duplicate++
			continue
		}
		issue := feedScopeIssue(view, kind, e, now)
		if kind == pools.Settlements && issue == "" {
			if exists && (prior.Channel != e.Channel && e.Category != "refund" || prior.Direction != e.Direction || prior.Scope != e.Scope || prior.Category != e.Category || prior.Reservation != e.Reservation || prior.Dispatch != e.Dispatch && e.Category != "refund") {
				issue = "conflicting_revision"
			}
			if issue == "" {
				issue = verifyBillingLine(tx, &e, lines)
			}
		}
		if issue == "" && (kind == pools.Settlements && e.Category == "probe" || kind == pools.QualityEvents && !e.Historical && e.Reservation != "") {
			issue, err = r.settleProbe(tx, e, commit, machine)
			if err != nil {
				return result, err
			}
		}
		seen[uid], seen[revision] = true, true
		record := model.PoolRecord{KeyHash: revision, EventHash: uid, Kind: kind, PoolID: e.Pool, Model: e.Model, ChannelID: e.Channel, Revision: e.Revision, Version: e.Version, Stamp: e.Observed.Unix()}
		if issue != "" {
			result.Quarantined++
			result.Errors = append(result.Errors, FeedIssue{index + 1, issue})
			if commit {
				record.Kind = "quarantine"
				record.Reason = issue
				record.Stamp = now.Unix()
				record.KeyHash = poolHash("quarantine", uid)
				if err := storePoolRecord(tx, record, e); err != nil {
					return result, err
				}
			}
			continue
		}
		if kind == pools.Settlements {
			lines = slices.DeleteFunc(lines, func(l pools.Event) bool { return l.Line == e.Line })
			lines = append(lines, e)
		}
		result.Accepted++
		if !commit {
			continue
		}
		raw, err := poolDocument(e)
		if err != nil {
			return result, err
		}
		record.Document = raw
		if err = tx.Create(&record).Error; err != nil {
			return result, err
		}
		stamp := e.Observed.Unix()
		if kind == pools.Rollups {
			stamp = e.Bucket.Unix()
		}
		if exists && kind == pools.Settlements {
			stamp = prior.Observed.Unix()
		}
		fact := model.PoolFact{FactID: key, Kind: kind, PoolID: e.Pool, ChannelID: e.Channel, Revision: e.Version, Stamp: stamp, Document: raw}
		if err = tx.Save(&fact).Error; err != nil {
			return result, err
		}
		if kind == pools.QualityEvents && e.Verdict == "degraded" && e.Valid && !e.Historical && now.Sub(e.Observed) <= 10*time.Minute {
			if err = r.queueRecheck(tx, e, 1); err != nil {
				return result, err
			}
		}
	}
	if commit {
		h := poolHash("receipt", kind, batch.Producer, result.Digest, now.UnixNano())
		err := storePoolRecord(tx, model.PoolRecord{KeyHash: h, Kind: "receipt", Reason: kind, Stamp: now.Unix()}, result)
		if err != nil {
			return result, err
		}
	}
	return result, nil
}
