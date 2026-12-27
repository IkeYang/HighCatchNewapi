package service

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/constant"
	"github.com/QuantumNous/new-api/model"
	"github.com/QuantumNous/new-api/pkg/channel_scheduler/pools"
	"github.com/google/uuid"
	"gorm.io/gorm"
	"gorm.io/gorm/logger"
)

type sourceReceipt struct {
	Pool     string `json:"pool_id"`
	Version  int64  `json:"version"`
	Created  int    `json:"created"`
	Attached int    `json:"attached"`
	Models   int    `json:"updated_policies"`
}

func (r *poolRuntime) importSource(ctx context.Context, actor int, cfg pools.Config, cmd sourceRequest, key string) (any, error) {
	op := model.PoolOperation{OpID: poolHash("op", actor, key), Digest: poolHash("source-import", cfg.ID, cmd), Stamp: r.now().Unix()}
	// Never hold the leadership / routing mutex or a DB transaction across a host read.
	if !r.sources.apply.TryLock() {
		return nil, errors.New("source_busy")
	}
	defer r.sources.apply.Unlock()
	var prior model.PoolOperation
	found := r.db.WithContext(ctx).Where("op_id = ?", op.OpID).Limit(1).Find(&prior)
	if found.Error != nil {
		return nil, found.Error
	}
	if found.RowsAffected > 0 {
		if prior.Digest != op.Digest {
			return nil, poolConflict("idempotency_conflict", cfg.Version)
		}
		var saved sourceReceipt
		if common.UnmarshalJsonStr(prior.Result, &saved) != nil {
			return nil, errors.New("source_unavailable")
		}
		return saved, nil
	}
	if !r.leader() {
		return nil, model.ErrPoolStandby
	}
	if *cmd.Base != cfg.Version {
		return nil, poolConflict("version_conflict", cfg.Version)
	}
	if err := r.sourceEditable(cfg); err != nil {
		return nil, err
	}
	r.sources.mu.Lock()
	last := r.sources.last[cfg.ID]
	r.sources.mu.Unlock()
	if last == nil || last.AsOf < r.now().Unix()-300 {
		return nil, poolConflict("preview_stale", cfg.Version)
	}
	preliminary, err := r.compareSource(r.db.WithContext(ctx), r.view.Load(), cfg, last, actor, false)
	if err != nil {
		return nil, err
	}
	if err := verifyImportSelection(preliminary, cmd); err != nil {
		return nil, err
	}
	// A second read re-applies the normal/priority filters and only releases the
	// selected credentials. None of this material is added to the preview cache.
	data, err := r.sourceRows(ctx, cfg, cmd.IDs)
	if err != nil {
		return nil, err
	}
	if last.AsOf < r.now().Unix()-300 {
		return nil, poolConflict("preview_stale", cfg.Version)
	}
	// Compare the just-read metadata with the exact previously reviewed snapshot.
	data.AsOf = last.AsOf
	r.mutation.Lock()
	defer r.mutation.Unlock()
	var result sourceReceipt
	err = r.transaction(func(tx *gorm.DB) error {
		tx = tx.WithContext(ctx)
		target, err := readPoolControls(tx)
		if err != nil {
			return err
		}
		live := r.view.Load()
		target.Catalog, target.Markers = live.Catalog, live.Markers
		current := target.Configs[cfg.ID]
		if current.Version != cfg.Version || checkSourceScope(current) != nil {
			return poolConflict("version_conflict", current.Version)
		}
		if err := r.sourceEditable(current); err != nil {
			return err
		}
		plan, err := r.compareSource(tx, target, current, data, actor, true)
		if err != nil {
			return err
		}
		if err := verifyImportSelection(plan, cmd); err != nil {
			return err
		}
		result, err = r.mergeAccounts(tx, target, current, plan, data, cmd)
		if err != nil {
			return err
		}
		audit := map[string]any{"actor_id": actor, "action": "source-import", "reason": cmd.Reason, "base_version": cfg.Version, "account_ids": cmd.IDs, "after": result}
		if err := storePoolRecord(tx, model.PoolRecord{KeyHash: poolHash("audit", op.OpID), PoolID: cfg.ID, Kind: "audit", Reason: "source-import", Version: result.Version, Stamp: op.Stamp}, audit); err != nil {
			return err
		}
		op.Result, err = poolDocument(result)
		if err != nil {
			return err
		}
		return tx.Create(&op).Error
	})
	if err != nil {
		return nil, err
	}
	if common.MemoryCacheEnabled {
		model.InitChannelCache()
	}
	if channelSchedulerEngine != nil {
		if err := RefreshChannelScheduler(); err != nil {
			return nil, err
		}
	}
	if err := r.reload(); err != nil {
		return nil, err
	}
	r.signal()
	return result, nil
}

func (r *poolRuntime) sourceEditable(cfg pools.Config) error {
	if ChannelSchedulerEnabled() && !r.operational {
		return poolConflict("source_review_only", cfg.Version)
	}
	for _, mc := range cfg.Models {
		if mc.Mode.Mode != pools.Off {
			return poolConflict("source_review_only", cfg.Version)
		}
	}
	return nil
}

func (r *poolRuntime) createSourceChannel(tx *gorm.DB, a sourceAccount, group string, names []string, now time.Time) (int, string, error) {
	if a.Secret == "" || !strings.HasPrefix(a.Base, "https://") {
		return 0, "", errors.New("credential_unavailable")
	}
	redirects := map[string]string{}
	for _, name := range names {
		if a.Mapping[name] != name {
			redirects[name] = a.Mapping[name]
		}
	}
	mapping, err := poolDocument(redirects)
	if err != nil {
		return 0, "", err
	}
	remark := fmt.Sprintf("Sub #%d | 原优先度 %d | 并发 %d | %s", a.ID, *a.Priority, a.Concurrency, a.sourceID())
	if utf8.RuneCountInString(remark) > 255 {
		return 0, "", errors.New("invalid_label")
	}
	ch := model.Channel{Type: constant.ChannelTypeOpenAI, Status: common.ChannelStatusEnabled, Name: a.displayName(), Key: a.Secret, BaseURL: &a.Base,
		Group: group, Models: strings.Join(names, ","), ModelMapping: &mapping, CreatedTime: now.Unix(), Tag: common.GetPointer("sub-" + a.sourceID()), Remark: &remark,
		Weight: common.GetPointer(uint(10)), Priority: common.GetPointer(int64(6 - *a.Priority)), AutoBan: common.GetPointer(0), Setting: common.GetPointer("{}"),
		OtherSettings: fmt.Sprintf(`{"v7_initial_concurrency":%d}`, a.Concurrency)}
	// Do not send a SQL statement with a key to the error or slow-query logger.
	if err := tx.Session(&gorm.Session{Logger: logger.Discard}).Create(&ch).Error; err != nil {
		return 0, "", errors.New("source_create_failed")
	}
	if err := ch.AddAbilities(tx); err != nil {
		return 0, "", err
	}
	credential := model.PoolCredential{ChannelID: ch.Id, Marker: r.pseudonym("credential", ch.Id, a.Fingerprint), Revision: uuid.NewString()}
	if err := tx.Create(&credential).Error; err != nil {
		return 0, "", err
	}
	record := model.PoolRecord{Kind: "sub_account", KeyHash: poolHash("sub_account", a.ID), ChannelID: ch.Id, Revision: credential.Revision, Stamp: now.Unix()}
	if err := storePoolRecord(tx, record, map[string]int{"account_id": a.ID}); err != nil {
		return 0, "", err
	}
	return ch.Id, credential.Revision, nil
}

// Only append to off/automatic versions. Never overwrite a draft, closed
// admission, manual weights, endpoint, credential or fixed token permissions.
func (r *poolRuntime) mergeAccounts(tx *gorm.DB, v *poolView, cfg pools.Config, plan sourcePlan, data *sourceSnapshot, cmd sourceRequest) (sourceReceipt, error) {
	result := sourceReceipt{Pool: cfg.ID, Version: cfg.Version + 1}
	now := r.now()
	updates := map[string][]pools.Member{}
	for _, a := range data.Accounts {
		if !slices.Contains(cmd.IDs, a.ID) {
			continue
		}
		ch := plan.current[a.ID]
		cid, rev := ch.Id, v.Catalog[ch.Id].Revision
		names := plan.allowed[a.ID]
		if cid == 0 {
			var err error
			cid, rev, err = r.createSourceChannel(tx, a, cfg.Binding.Group, slices.Sorted(maps.Keys(a.Mapping)), now)
			if err != nil {
				return result, err
			}
			result.Created++
		} else {
			if len(ch.Group)+1+len(cfg.Binding.Group) > 64 {
				return result, errors.New("group_limit")
			}
			if err := model.AddPoolSourceGroup(tx, ch, cfg.Binding.Group); err != nil {
				return result, err
			}
			result.Attached++
		}
		for _, name := range names {
			updates[name] = append(updates[name], pools.Member{ID: cid, Revision: rev, Role: "primary", Source: a.sourceID()})
		}
	}
	if len(updates) == 0 {
		return result, errors.New("no_authorized_models")
	}
	for _, name := range slices.Sorted(maps.Keys(updates)) {
		mc := cfg.Models[name]
		policy := pools.Defaults(cfg.ID)
		policy.Model, policy.Inherit, policy.Rules, policy.Currency = name, true, cfg.Defaults, v.Settings.Currency
		if mc.Current != nil {
			policy = *mc.Current
			policy.Members = slices.Clone(policy.Members)
		}
		if mc.Draft != nil || policy.Strategy != "auto" {
			return result, poolConflict("policy_review_required", cfg.Version)
		}
		policy.Members = append(policy.Members, updates[name]...)
		if err := policy.Validate(cfg.ID); err != nil {
			return result, err
		}
		mc.Current = &policy
		mc.Mode = pools.Mode{Mode: pools.Off}
		mc.Published = result.Version
		cfg.Models[name] = mc
		record := model.PoolRecord{KeyHash: poolHash("version", cfg.ID, name, result.Version), Kind: "version", PoolID: cfg.ID, Version: result.Version, Model: name, Reason: "source-import", Stamp: now.Unix()}
		if err := storePoolRecord(tx, record, policy); err != nil {
			return result, err
		}
		result.Models++
	}
	cfg.Version, cfg.RoutingVersion = result.Version, result.Version
	document, err := poolDocument(cfg)
	if err != nil {
		return result, err
	}
	return result, tx.Save(&model.PoolControl{Scope: cfg.ID, Version: cfg.Version, Document: document}).Error
}
