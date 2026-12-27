package service

import (
	"bytes"
	"context"
	"crypto/hmac"
	"errors"
	"io"
	"maps"
	"slices"
	"strconv"
	"strings"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/model"
	"github.com/QuantumNous/new-api/pkg/channel_scheduler/pools"
	"gorm.io/gorm"
)

type sourcePlan struct {
	result  poolSourcePreview
	current map[int]model.Channel
	allowed map[int][]string
}

// Prior one-time snapshots used the SUB ID as the native ID. New imports rely on
// database-generated IDs with a separate durable one-to-one source record.
func sourceAccounts(db *gorm.DB, source *sourceSnapshot, lock bool) (map[int]model.Channel, error) {
	ids := make([]int, 0, len(source.Accounts))
	bindings := make(map[string]int)
	for _, a := range source.Accounts {
		ids = append(ids, a.ID)
		bindings[poolHash("sub_account", a.ID)] = a.ID
	}
	var rows []model.PoolRecord
	if err := db.Select("key_hash", "channel_id").Where("kind = ? AND key_hash IN ?", "sub_account", slices.Collect(maps.Keys(bindings))).Find(&rows).Error; err != nil {
		return nil, err
	}
	links := map[int]int{}
	for _, row := range rows {
		links[bindings[row.KeyHash]] = row.ChannelID
		ids = append(ids, row.ChannelID)
	}
	stored, err := model.PoolSourceChannels(db, ids, lock)
	if err != nil {
		return nil, err
	}
	byID := map[int]model.Channel{}
	for _, ch := range stored {
		byID[ch.Id] = ch
	}
	result := map[int]model.Channel{}
	for _, a := range source.Accounts {
		if cid := links[a.ID]; cid != 0 {
			ch := byID[cid]
			if ch.Id == 0 {
				ch.Id = cid
			} // Retain the tombstone instead of silently recreating a removed channel.
			result[a.ID] = ch
		} else if ch := byID[a.ID]; ch.Remark != nil && strings.HasPrefix(*ch.Remark, "Sub #"+strconv.Itoa(a.ID)+" | ") {
			result[a.ID] = ch
		}
	}
	return result, nil
}

func sourceSame(ch model.Channel, a sourceAccount) bool {
	if ch.Type != 1 || ch.ChannelInfo.IsMultiKey || ch.Status != common.ChannelStatusEnabled || ch.Name != a.displayName() || ch.Tag == nil || *ch.Tag != "sub-"+a.sourceID() || ch.Remark == nil || !strings.HasPrefix(*ch.Remark, "Sub #"+strconv.Itoa(a.ID)+" | ") {
		return false
	}
	if !strings.Contains(*ch.Remark, " | 并发 "+strconv.Itoa(a.Concurrency)+" | ") {
		return false
	}
	mapping := map[string]string{}
	if raw := ch.GetModelMapping(); raw != "" && common.UnmarshalJsonStr(raw, &mapping) != nil {
		return false
	}
	names := ch.GetModels()
	if len(names) != len(a.Mapping) {
		return false
	}
	for _, name := range names {
		actual := mapping[name]
		if actual == "" {
			actual = name
		}
		if a.Mapping[name] != actual {
			return false
		}
	}
	return true
}

func (r *poolRuntime) compareSource(db *gorm.DB, v *poolView, cfg pools.Config, data *sourceSnapshot, actor int, lock bool) (sourcePlan, error) {
	p := sourcePlan{allowed: make(map[int][]string)}
	tok, err := poolBindingToken(db, *cfg.Binding, r.now().Unix())
	if err != nil {
		return p, err
	}
	p.current, err = sourceAccounts(db, data, lock)
	if err != nil {
		return p, err
	}
	result := poolSourcePreview{ID: cfg.ID, Version: cfg.Version, AsOf: data.AsOf, Rows: []poolSourceRow{}, Absent: []int{}, Models: []string{}}
	local := map[int]bool{}
	for cid, c := range v.Catalog {
		if slices.Contains(c.Groups, cfg.Binding.Group) {
			local[cid] = true
		}
	}
	metadata := make([]sourceAccount, 0, len(data.Accounts))
	for _, a := range data.Accounts {
		ch := p.current[a.ID]
		delete(local, ch.Id)
		copy := a
		copy.Samples = nil
		copy.CacheSamples = nil
		copy.Secret = ""
		metadata = append(metadata, copy)
		entry := v.Catalog[ch.Id]
		row := poolSourceRow{Account: a.ID, Name: a.displayName(), Priority: *a.Priority, Concurrency: a.Concurrency, Models: len(a.Mapping), Channel: ch.Id}
		if a.safe() {
			for name, actual := range a.Mapping {
				if sourceTextModel(name) && sourceTextModel(actual) && poolModelAllowed(tok, name) {
					p.allowed[a.ID] = append(p.allowed[a.ID], name)
				}
			}
			slices.Sort(p.allowed[a.ID])
		}
		row.Authorized = len(p.allowed[a.ID])
		marker := r.pseudonym("credential", ch.Id, a.Fingerprint)
		switch {
		case !a.safe() || row.Authorized == 0:
			row.State = "restricted"
		case ch.Id == 0 && strings.HasPrefix(a.Base, "https://"):
			row.State = "new"
		case ch.Id == 0:
			row.State = "restricted"
		case !sourceSame(ch, a) || !entry.Enabled || !entry.Supported || entry.Revision == "" || v.Markers[ch.Id] != marker || lock && schedulerCredentialFingerprint(&ch) != a.Fingerprint:
			row.State = "changed"
		case slices.Contains(strings.Split(ch.Group, ","), cfg.Binding.Group):
			row.State = "linked"
			// A changed SUB order alone does not invalidate model evidence or
			// authorize edits to an already shared channel. Preserve local overrides.
			if ch.GetPriority() != int64(6-*a.Priority) {
				original := 6 - int(ch.GetPriority())
				if original < 0 || original > 5 || !strings.Contains(*ch.Remark, " | 原优先度 "+strconv.Itoa(original)+" | ") {
					row.State = "changed"
				} else {
					row.PriorityAtImport = &original
				}
			}
		case ch.GetPriority() != int64(6-*a.Priority):
			row.State = "changed"
		case strings.HasPrefix(a.Base, "https://"):
			row.State = "attach"
		default:
			row.State = "restricted"
		}
		result.Rows = append(result.Rows, row)
	}
	for id := range local {
		result.Absent = append(result.Absent, id)
	}
	slices.Sort(result.Absent)
	// Do not sign moving usage snapshots. Import depends on account configuration,
	// exact credential markers, actor, binding generation and fixed-token limits.
	result.Digest = r.pseudonym("source-v1", actor, cfg.Binding, cfg.Version, data.AsOf, metadata, result.Rows, p.allowed)
	p.result = result
	return p, nil
}

func PoolSourceAction(ctx context.Context, actor int, pool, action, key string, body []byte) (any, error) {
	r := schedulerPools.Load()
	if r == nil {
		return nil, model.ErrPoolStandby
	}
	if actor <= 0 || len(r.secret) < 32 || !pools.ValidPool(pool) {
		return nil, errors.New("scope_denied")
	}
	if len(body) > 4096 {
		return nil, errors.New("invalid_body")
	}
	var cmd sourceRequest
	dec := common.NewJSONStreamDecoder(bytes.NewReader(body))
	dec.DisallowUnknownFields()
	if dec.Decode(&cmd) != nil || dec.Decode(new(any)) != io.EOF {
		return nil, errors.New("invalid_body")
	}
	v := r.view.Load()
	cfg := v.Configs[pool]
	if err := checkSourceScope(cfg); err != nil {
		return nil, err
	}
	if action == "source-import" {
		if len(key) < 8 || !pools.ValidID(key) || !validPoolReason(cmd.Reason) || cmd.Base == nil || !hexCustomer.MatchString(cmd.Digest) || len(cmd.IDs) < 1 || len(cmd.IDs) > 32 || cmd.Model != "" {
			return nil, errors.New("invalid_import")
		}
		slices.Sort(cmd.IDs)
		for i, id := range cmd.IDs {
			if id <= 0 || id > 999999999999999 || i > 0 && id == cmd.IDs[i-1] {
				return nil, errors.New("invalid_accounts")
			}
		}
		return r.importSource(ctx, actor, cfg, cmd, key)
	}
	if action != "source-preview" || cmd.Digest != "" || cmd.Reason != "" || len(cmd.IDs) != 0 || cmd.Base != nil || cmd.Model != "" && !sourceModel.MatchString(cmd.Model) {
		return nil, errors.New("invalid_source_request")
	}
	if !r.sources.preview.TryLock() {
		return nil, errors.New("source_busy")
	}
	defer r.sources.preview.Unlock()
	data, err := r.sourceRows(ctx, cfg, nil)
	if err != nil {
		return nil, err
	}
	plan, err := r.compareSource(r.db.WithContext(ctx), v, cfg, data, actor, false)
	if err != nil {
		return nil, err
	}
	ops, err := r.loadInputs(r.db.WithContext(ctx), cfg)
	if err != nil {
		return nil, err
	}
	if ops != nil && data.GroupRate != nil && validPercent(data.GroupRate, true) {
		ops.group.GroupRate, ops.group.AsOf = data.GroupRate, data.AsOf
	}
	plan.result.Replay, plan.result.Models, err = sourceRehearsal(ctx, cmd.Model, cfg, v, data, plan, poolNativeState(), r.now(), ops)
	if err != nil {
		return nil, err
	}
	return plan.result, nil
}

func verifyImportSelection(plan sourcePlan, cmd sourceRequest) error {
	if !hmac.Equal([]byte(cmd.Digest), []byte(plan.result.Digest)) {
		return poolConflict("source_changed", plan.result.Version)
	}
	n := 0
	for _, row := range plan.result.Rows {
		if slices.Contains(cmd.IDs, row.Account) {
			if row.State != "new" && row.State != "attach" {
				return poolConflict("not_importable", plan.result.Version)
			}
			n++
		}
	}
	if n != len(cmd.IDs) {
		return poolConflict("source_changed", plan.result.Version)
	}
	return nil
}
