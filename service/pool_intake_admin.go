package service

import (
	"context"
	"errors"
	"maps"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/constant"
	"github.com/QuantumNous/new-api/model"
	"github.com/QuantumNous/new-api/pkg/channel_scheduler/pools"
	"gorm.io/gorm"
	"gorm.io/gorm/logger"
)

// No credentials, credential markers or raw URLs in an administrator response.
// The digest commits to every affected pool, one exact V7 channel and the
// current observation. One upstream account may have several V7 aliases.
type intakeRow struct {
	ID        int      `json:"monitor_id"`
	Name      string   `json:"name"`
	Channel   int      `json:"channel_id"`
	LocalName string   `json:"channel_name,omitempty"`
	Source    string   `json:"source,omitempty"`
	Models    []string `json:"models"`
	Groups    []string `json:"pools"`
	First     int64    `json:"first_ms"`
	Removed   int64    `json:"removed_ms,omitempty"`
	State     string   `json:"state"`
	Digest    string   `json:"input_digest,omitempty"`
}
type intakeDirectory struct {
	Synced     int64       `json:"synced_ms"`
	Fresh      bool        `json:"fresh"`
	Configured bool        `json:"configured"`
	Writable   bool        `json:"writable"`
	Rows       []intakeRow `json:"rows"`
}
type intakeCommand struct {
	Action  string   `json:"action"`
	ID      int      `json:"monitor_id"`
	Channel int      `json:"channel_id"`
	Digest  string   `json:"input_digest"`
	Groups  []string `json:"pools"`
	Confirm bool     `json:"confirm"`
}
type intakeReceipt struct {
	Action  string   `json:"action"`
	ID      int      `json:"monitor_id"`
	Channel int      `json:"channel_id"`
	Groups  []string `json:"pools"`
	Version int64    `json:"version"`
}

func (r *poolRuntime) rosterRow(v *poolView, a intakeAccount, cid int, links []pools.QualityMapping, scope *intakeSource) intakeRow {
	ch, exists := v.Catalog[cid]
	row := intakeRow{ID: a.ID, Name: a.Name, First: a.First, Models: a.Models, Channel: cid, Removed: a.Removed, State: "monitor", Groups: []string{}, Source: a.Source}
	versions := []int64{v.Settings.Version}
	for _, id := range pools.IDs {
		cfg := v.Configs[id]
		versions = append(versions, cfg.Version)
		if cfg.Binding != nil && slices.Contains(ch.Groups, cfg.Binding.Group) {
			row.Groups = append(row.Groups, id)
			if row.Source == "" {
				for _, modelName := range a.Models {
					if p := cfg.Policy(modelName); p != nil {
						for _, member := range p.Members {
							if member.ID == cid {
								row.Source = member.Source
								break
							}
						}
					}
					if row.Source != "" {
						break
					}
				}
			}
		}
	}
	if exists {
		row.LocalName = intakeName(ch.Name, cid)
	}
	changed := a.Problem == "revision_changed" || a.Channel == cid && cid > 0 && ch.Revision != a.Local ||
		slices.ContainsFunc(links, func(m pools.QualityMapping) bool {
			return m.RemoteRevision != a.Revision || m.Revision != ch.Revision || m.Actual != ch.Actual(m.Model)
		})
	switch {
	case a.Decisions[cid] == "deleted":
		row.State = "deleted"
	case a.Decisions[cid] == "kept":
		row.State = "kept"
	case a.Removed != 0 && !exists:
		row.State = "retired"
	case a.Removed != 0 && changed:
		row.State = "removed_changed"
	case a.Removed != 0:
		row.State = "removed"
	case a.Absent != 0:
		row.State = "checking"
	case a.Problem != "":
		row.State = a.Problem
	case cid > 0 && !exists:
		row.State = "missing_local"
	case changed:
		row.State = "revision_changed"
	case cid > 0 && a.Channel == cid && len(links) == 0 && !ch.Enabled && slices.Equal(ch.Groups, []string{waitingGroup}):
		if slices.Equal(ch.Models, a.Models) {
			row.State = "waiting"
		} else {
			row.State = "models_changed"
		}
	case cid > 0 && len(row.Groups) > 0:
		row.State = "assigned"
	case cid > 0:
		row.State = "review"
	case a.needsCredential(v, scope):
		row.State = "syncing"
	}
	if cid > 0 {
		row.Digest = r.pseudonym("intake-action-v1", a, versions, cid, ch, v.Markers[cid], links, row.State)
	}
	return row
}

func (r *poolRuntime) intakeView(ctx context.Context, v *poolView) (intakeDirectory, error) {
	d := intakeDirectory{Rows: []intakeRow{}}
	if common.QualityLab || !r.requireActive || !r.operational || v == nil {
		return d, errors.New("scope_denied")
	}
	ctx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	roster, err := readIntake(r.db.WithContext(ctx))
	if err != nil {
		return d, err
	}
	f := r.replays.replay.Load()
	if f != nil {
		d.Synced = f.Synced
	}
	scope := gatewayIntake()
	d.Configured = scope != nil
	d.Fresh = intakeFresh(f, r.now())
	d.Writable = d.Fresh && r.leader() && r.ledger != nil && r.ledger.ready()
	// Construct the index once even for a roster with many archived entries.
	byMonitor := map[int]map[int][]pools.QualityMapping{}
	for _, pid := range pools.IDs {
		cfg := v.Configs[pid]
		for _, link := range cfg.QualityMappings {
			if cfg.Binding == nil || link.Until != 0 || link.Generation != cfg.Binding.Generation || link.QualityOnlyRevision != "" {
				continue
			}
			if byMonitor[link.Remote] == nil {
				byMonitor[link.Remote] = map[int][]pools.QualityMapping{}
			}
			byMonitor[link.Remote][link.Channel] = append(byMonitor[link.Remote][link.Channel], link)
		}
	}
	for _, id := range slices.Sorted(maps.Keys(roster)) {
		a := roster[id]
		channels := byMonitor[id]
		if channels == nil {
			channels = map[int][]pools.QualityMapping{}
		}
		if a.Channel > 0 {
			if _, ok := channels[a.Channel]; !ok {
				channels[a.Channel] = nil
			}
		}
		for cid := range a.Decisions {
			if _, ok := channels[cid]; !ok {
				channels[cid] = nil
			}
		}
		if len(channels) == 0 {
			channels[0] = nil
		}
		for _, cid := range slices.Sorted(maps.Keys(channels)) {
			d.Rows = append(d.Rows, r.rosterRow(v, a, cid, channels[cid], scope))
		}
	}
	return d, nil
}

func intakeActionable(cmd intakeCommand, row intakeRow, observed map[int]intakeAccount) bool {
	live, present := observed[cmd.ID]
	if !cmd.Confirm || cmd.Channel <= 0 || cmd.ID <= 0 || row.Channel != cmd.Channel || cmd.ID != row.ID || row.Digest == "" || row.Digest != cmd.Digest {
		return false
	}
	if cmd.Action == "assign" {
		return row.State == "waiting" && present && live.Name == row.Name && slices.Equal(live.Models, row.Models) &&
			len(cmd.Groups) > 0 && len(cmd.Groups) <= len(pools.IDs)
	}
	return !present && len(cmd.Groups) == 0 && (row.State == "removed" && (cmd.Action == "keep" || cmd.Action == "delete") ||
		row.State == "removed_changed" && cmd.Action == "keep")
}

func PoolIntakeWrite(ctx context.Context, actor int, key string, body []byte) (any, error) {
	r := schedulerPools.Load()
	if r == nil || !r.requireActive || !r.operational || common.QualityLab || actor <= 0 {
		return nil, errors.New("scope_denied")
	}
	if len(key) < 8 || !pools.ValidID(key) {
		return nil, errors.New("idempotency_key_required")
	}
	var cmd intakeCommand
	if strictQuality(body, &cmd) != nil || !cmd.Confirm || cmd.ID < 1 || cmd.Channel < 1 || len(cmd.Digest) != 64 ||
		(cmd.Action != "keep" && cmd.Action != "delete" && cmd.Action != "assign") {
		return nil, errors.New("invalid_intake_request")
	}
	slices.Sort(cmd.Groups)
	for i, id := range cmd.Groups {
		if !pools.ValidPool(id) || i > 0 && cmd.Groups[i-1] == id {
			return nil, errors.New("invalid_pool")
		}
	}
	ctx, cancel := context.WithTimeout(ctx, 12*time.Second)
	defer cancel()
	op := model.PoolOperation{OpID: poolHash("op", actor, key), Digest: poolHash("intake", cmd), Stamp: r.now().Unix()}
	r.mutation.Lock()
	defer r.mutation.Unlock()
	db := r.db.WithContext(ctx)
	var prior model.PoolOperation
	q := db.Where("op_id = ?", op.OpID).Limit(1).Find(&prior)
	if q.Error != nil {
		return nil, q.Error
	}
	if q.RowsAffected > 0 {
		if prior.Digest != op.Digest {
			return nil, poolConflict("idempotency_conflict", 0)
		}
		var receipt intakeReceipt
		if common.UnmarshalJsonStr(prior.Result, &receipt) != nil {
			return nil, errors.New("intake_invalid")
		}
		return receipt, nil
	}
	if !r.leader() || r.ledger == nil || !r.ledger.ready() {
		return nil, model.ErrPoolStandby
	}
	saved, err := readIntake(db.Where("fact_id = ?", poolHash(rosterFact, cmd.ID)))
	if err != nil {
		return nil, err
	}
	a, ok := saved[cmd.ID]
	if !ok {
		return nil, errors.New("intake_missing")
	}
	f := r.replays.replay.Load()
	if !intakeFresh(f, r.now()) || f.Synced < a.Updated {
		return nil, poolConflict("monitor_revision", a.Version)
	}
	active, err := activeRoster(f)
	if err != nil {
		return nil, err
	}
	v := r.view.Load()
	links := rosterLinks(v, cmd.ID)
	row := r.rosterRow(v, a, cmd.Channel, links[cmd.Channel], nil)
	if a.Channel != cmd.Channel && len(links[cmd.Channel]) == 0 || !intakeActionable(cmd, row, active) ||
		cmd.Action == "assign" && (a.intakeRef != active[cmd.ID].intakeRef || len(links) != 0) {
		return nil, poolConflict("intake_changed", a.Version)
	}
	receipt := intakeReceipt{Action: cmd.Action, ID: cmd.ID, Channel: cmd.Channel, Groups: row.Groups, Version: a.Version + 1}
	if cmd.Action == "assign" {
		receipt.Groups = cmd.Groups
	}
	if cmd.Action != "assign" {
		if a.Decisions == nil {
			a.Decisions = map[int]string{}
		}
		a.Decisions[cmd.Channel] = "kept"
		if cmd.Action == "delete" {
			a.Decisions[cmd.Channel] = "deleted"
		}
	}
	a.Version++
	if err := r.publishIntake(ctx, actor, cmd, op, receipt, a, v, f); err != nil {
		return nil, err
	}
	if cmd.Action != "keep" {
		if common.MemoryCacheEnabled {
			model.InitChannelCache()
		}
		if channelSchedulerEngine != nil && RefreshChannelScheduler() != nil {
			common.SysError("V7 channel cache refresh deferred")
		}
		r.signal()
	}
	return receipt, nil
}

// Build immutable policy changes without holding a database transaction.
// The only additions permitted are a waiting channel and its exact live
// models. Existing draft or fixed allocation decisions always require review.
func alterIntake(v *poolView, cmd intakeCommand, a intakeAccount, f *qualityFile, actor int, now time.Time) (*poolView, map[string][]string, error) {
	next := *v
	next.Catalog, next.Markers, next.equivalent = maps.Clone(v.Catalog), maps.Clone(v.Markers), maps.Clone(v.equivalent)
	next.Configs = maps.Clone(v.Configs)
	changes := map[string][]string{}
	if cmd.Action == "keep" {
		return &next, changes, nil
	}
	ch := v.Catalog[cmd.Channel]
	if ch.ID == 0 || !ch.Supported || ch.Multi {
		return nil, nil, errors.New("credential_changed")
	}
	adding := cmd.Action == "assign"
	if adding {
		if a.Channel != ch.ID || a.Local != ch.Revision || a.Source == "" || ch.Enabled || !slices.Equal(ch.Groups, []string{waitingGroup}) ||
			!slices.Equal(ch.Models, a.Models) || len(ch.Mapping) > 0 {
			return nil, nil, errors.New("credential_changed")
		}
		ch.Groups = nil
		ch.Enabled = true
	} else {
		delete(next.Catalog, ch.ID)
		delete(next.Markers, ch.ID)
		delete(next.equivalent, ch.ID)
	}
	member := func(m pools.Member) bool { return m.ID == cmd.Channel }
	known := map[string]bool{waitingGroup: true}
	for _, id := range pools.IDs {
		cfg := v.Configs[id]
		if cfg.Binding != nil {
			known[cfg.Binding.Group] = true
		}
		selected := slices.Contains(cmd.Groups, id)
		if selected {
			if checkSourceScope(cfg) != nil || cfg.Binding.Generation < 1 || v.Tokens[cfg.Binding.TokenID] != id {
				return nil, nil, errors.New("source_binding_mismatch")
			}
			ch.Groups = append(ch.Groups, cfg.Binding.Group)
		}
		cfg.Models = maps.Clone(cfg.Models)
		cfg.QualityMappings = slices.Clone(cfg.QualityMappings)
		touched := false
		for j, m := range cfg.QualityMappings {
			if m.Until != 0 {
				continue
			}
			if m.Channel == ch.ID {
				if adding || m.Remote != a.ID || m.RemoteRevision != a.Revision || m.Revision != ch.Revision || m.From >= now.UnixMilli() {
					return nil, nil, errors.New("intake_shared_channel")
				}
				cfg.QualityMappings[j].Until = now.UnixMilli()
				touched = true
			}
			if selected && m.Remote == a.ID {
				return nil, nil, errors.New("ambiguous_mapping")
			}
		}
		for _, name := range slices.Sorted(maps.Keys(cfg.Models)) {
			mc := cfg.Models[name]
			affected := selected && slices.Contains(ch.Models, name)
			already := mc.Current != nil && slices.ContainsFunc(mc.Current.Members, member)
			if adding && already || mc.Draft != nil && (already || affected || slices.ContainsFunc(mc.Draft.Members, member)) {
				return nil, nil, poolConflict("policy_review_required", cfg.Version)
			}
			if !affected && !already {
				continue
			}
			if mc.Current == nil || mc.Current.Strategy != "auto" {
				return nil, nil, poolConflict("policy_review_required", cfg.Version)
			}
			policy := *mc.Current
			policy.Members = slices.Clone(policy.Members)
			if adding {
				idx := slices.IndexFunc(f.Remote, func(s remoteQuality) bool {
					return s.Until == 0 && s.Channel == a.ID && s.Model == name && s.Revision == a.Revision
				})
				if idx < 0 || f.Remote[idx].Latest == nil || cfg.Drained(name, ch.ID) || len(cfg.QualityMappings) >= 2048 {
					return nil, nil, poolConflict("monitor_revision", cfg.Version)
				}
				status := f.Remote[idx].Latest
				policy.Members = append(policy.Members, pools.Member{ID: ch.ID, Revision: ch.Revision, Role: "primary", Source: a.Source})
				cfg.QualityMappings = append(cfg.QualityMappings, pools.QualityMapping{
					InitialAlert: status.Alert || status.Mode == "alert", InitialReview: status.Mode == "review",
					Channel: ch.ID, Account: "V7-" + strconv.Itoa(ch.ID), Revision: ch.Revision, Model: name, Actual: name,
					Remote: a.ID, RemoteRevision: a.Revision, Generation: cfg.Binding.Generation, Version: cfg.Version + 1,
					From: now.UnixMilli(), Source: "monitor_enrolment", Actor: actor})
			} else {
				policy.Members = slices.DeleteFunc(policy.Members, member)
			}
			if len(policy.Members) == 0 {
				if mc.Mode.Mode != pools.Off {
					return nil, nil, poolConflict("active_plan_infeasible", cfg.Version)
				}
				mc.Current = nil
			} else {
				if err := policy.Validate(id); err != nil {
					return nil, nil, err
				}
				mc.Current = &policy
			}
			mc.Published = cfg.Version + 1
			cfg.Models[name] = mc
			changes[id] = append(changes[id], name)
			touched = true
		}
		if selected && len(changes[id]) != len(ch.Models) {
			return nil, nil, errors.New("model_not_authorized")
		}
		if !adding {
			cfg.Drains = maps.Clone(cfg.Drains)
			for key, stopped := range cfg.Drains {
				if _, exists := stopped[ch.ID]; exists {
					cfg.Drains[key] = maps.Clone(stopped)
					delete(cfg.Drains[key], ch.ID)
					touched = true
				}
			}
		}
		if touched {
			cfg.Version++
			cfg.RoutingVersion = cfg.Version
			next.Configs[id] = cfg
			if _, ok := changes[id]; !ok {
				changes[id] = nil
			}
		}
	}
	if adding {
		if len(ch.Groups) == 0 || len(strings.Join(ch.Groups, ",")) > 64 {
			return nil, nil, errors.New("invalid_pool")
		}
		next.Catalog[ch.ID] = ch
	} else {
		for _, group := range ch.Groups {
			if !known[group] {
				return nil, nil, errors.New("intake_shared_channel")
			}
		}
	}
	return &next, changes, nil
}

func (r *poolRuntime) planIntake(ctx context.Context, next *poolView, cmd intakeCommand, changes map[string][]string, f *qualityFile, now time.Time) (*poolPlanSet, error) {
	current := r.plans.Load()
	if len(changes) == 0 {
		return current, nil
	}
	if current == nil {
		return nil, model.ErrPoolStandby
	}
	evidence, err := f.mapped(next, now.UnixMilli())
	if err != nil {
		return nil, err
	}
	result := &poolPlanSet{subCacheAt: current.subCacheAt, Plans: maps.Clone(current.Plans), Updated: now, evidence: evidence}
	native := poolNativeState()
	for _, id := range slices.Sorted(maps.Keys(changes)) {
		cfg := next.Configs[id]
		d, err := r.dataset(r.db.WithContext(ctx), id, "", now.Add(-24*time.Hour), now, planDataset)
		if err != nil {
			return nil, err
		}
		if cmd.Action == "assign" {
			if d.ops == nil {
				return nil, errors.New("inputs_disabled")
			}
			d.ops.available[cmd.Channel] = map[string]bool{}
			for _, name := range changes[id] {
				if !d.licensed[name] {
					return nil, errors.New("model_not_authorized")
				}
				d.ops.available[cmd.Channel][name] = true
			}
		}
		d.quality = evidence
		plans, err := d.buildPoolPlans(ctx, next, cfg, nil, native)
		if err != nil {
			return nil, err
		}
		for k := range result.Plans {
			if k.pool == id {
				delete(result.Plans, k)
			}
		}
		for k, p := range plans {
			if r.usesShort(cfg, k.model) {
				if err := protectPlan(ctx, p, cfg, evidence, now); err != nil {
					return nil, err
				}
			}
			result.Plans[k] = p
		}
		for name, mc := range cfg.Models {
			if mc.Mode.Mode == pools.Active && !autoPlanReady(next, cfg, name, plans[poolKey{id, name}], r.now()) {
				return nil, poolConflict("active_plan_infeasible", cfg.Version-1)
			}
		}
	}
	return result, nil
}

func (r *poolRuntime) commitIntakeChannel(tx *gorm.DB, before, next *poolView, cmd intakeCommand, a intakeAccount) error {
	if cmd.Action == "keep" {
		return nil
	}
	db := tx.Session(&gorm.Session{Logger: logger.Discard})
	rows, err := model.PoolSourceChannels(db, []int{cmd.Channel}, true)
	if err != nil {
		return errors.New("storage_unavailable")
	}
	if len(rows) != 1 {
		return poolConflict("intake_changed", a.Version-1)
	}
	ch := rows[0]
	old := before.Catalog[ch.Id]
	var stored model.PoolCredential
	var mapping map[string]string
	raw := ch.GetModelMapping()
	if raw != "" && common.UnmarshalJsonStr(raw, &mapping) != nil {
		return errors.New("credential_changed")
	}
	if old.ID != ch.Id || old.Name != ch.Name || !slices.Equal(old.Groups, strings.Split(ch.Group, ",")) || !slices.Equal(old.Models, ch.GetModels()) ||
		!maps.Equal(mapping, old.Mapping) || ch.ChannelInfo.IsMultiKey || ch.Type != constant.ChannelTypeOpenAI ||
		db.Where("channel_id = ?", ch.Id).Take(&stored).Error != nil || old.Revision != stored.Revision ||
		before.Markers[ch.Id] != stored.Marker || stored.Marker != r.pseudonym("credential", ch.Id, schedulerCredentialFingerprint(&ch)) {
		return poolConflict("credential_changed", a.Version-1)
	}
	if cmd.Action == "delete" {
		if err := db.Where("channel_id = ?", ch.Id).Delete(&model.Ability{}).Error; err != nil {
			return err
		}
		if err := db.Where("channel_id = ?", ch.Id).Delete(&model.PoolCredential{}).Error; err != nil {
			return err
		}
		result := db.Where("id = ?", ch.Id).Delete(&model.Channel{})
		if result.Error != nil || result.RowsAffected != 1 {
			return errors.New("intake_delete_failed")
		}
		return nil
	}
	var abilities int64
	if ch.Status != common.ChannelStatusManuallyDisabled || ch.Group != waitingGroup || ch.BaseURL == nil || (sourceAccount{Base: *ch.BaseURL}).sourceID() != a.Source ||
		ch.HeaderOverride != nil && *ch.HeaderOverride != "" || ch.ParamOverride != nil && *ch.ParamOverride != "" ||
		db.Model(&model.Ability{}).Where("channel_id = ?", ch.Id).Count(&abilities).Error != nil || abilities != 0 || model.IsChannelQuarantined(ch.Id) {
		return poolConflict("intake_changed", a.Version-1)
	}
	for _, pid := range cmd.Groups {
		tok, err := poolBindingToken(db, *next.Configs[pid].Binding, r.now().Unix())
		if err != nil || !tok.ModelLimitsEnabled {
			return errors.New("fixed_token_required")
		}
		for _, name := range ch.GetModels() {
			if !poolModelAllowed(tok, name) {
				return errors.New("model_not_authorized")
			}
		}
	}
	ch.Group, ch.Status = strings.Join(next.Catalog[ch.Id].Groups, ","), common.ChannelStatusEnabled
	result := db.Model(&model.Channel{}).Where("id = ? AND status = ?", ch.Id, common.ChannelStatusManuallyDisabled).Updates(map[string]any{"group": ch.Group, "status": ch.Status})
	if result.Error != nil || result.RowsAffected != 1 {
		return errors.New("intake_enable_failed")
	}
	return ch.AddAbilities(db)
}

func (r *poolRuntime) publishIntake(ctx context.Context, actor int, cmd intakeCommand, op model.PoolOperation, receipt intakeReceipt, a intakeAccount, v *poolView, f *qualityFile) error {
	r.publication.Lock()
	defer r.publication.Unlock()
	now := r.now()
	next, changes, err := alterIntake(v, cmd, a, f, actor, now)
	if err != nil {
		return err
	}
	plans, err := r.planIntake(ctx, next, cmd, changes, f, now)
	if err != nil {
		return err
	}
	r.refresh.Lock()
	defer r.refresh.Unlock()
	check := func() error {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if !r.leader() || !r.ledger.ready() {
			return model.ErrPoolStandby
		}
		if r.replays.replay.Load() != f || !intakeFresh(f, r.now()) {
			return poolConflict("monitor_revision", a.Version-1)
		}
		return nil
	}
	if err := check(); err != nil {
		return err
	}
	live := r.view.Load()
	if live != v && poolHash(live.Configs, live.Catalog, live.Settings) != poolHash(v.Configs, v.Catalog, v.Settings) {
		return poolConflict("intake_changed", a.Version-1)
	}
	err = r.transaction(func(tx *gorm.DB) error {
		tx = tx.WithContext(ctx)
		locked, err := readPoolControls(tx)
		if err != nil {
			return err
		}
		if poolHash(locked.Configs, locked.Settings, locked.Tokens) != poolHash(v.Configs, v.Settings, v.Tokens) {
			return poolConflict("intake_changed", a.Version-1)
		}
		prior, err := readIntake(tx.Where("fact_id = ?", poolHash(rosterFact, a.ID)))
		if err != nil {
			return err
		}
		old := prior[a.ID]
		if old.Version != a.Version-1 || old.ID != cmd.ID || r.rosterRow(v, old, cmd.Channel, rosterLinks(locked, a.ID)[cmd.Channel], nil).Digest != cmd.Digest {
			return poolConflict("intake_changed", old.Version)
		}
		if err := r.commitIntakeChannel(tx, v, next, cmd, a); err != nil {
			return err
		}
		if err := a.save(tx); err != nil {
			return err
		}
		reason := "intake-" + cmd.Action
		for _, pid := range slices.Sorted(maps.Keys(changes)) {
			cfg := next.Configs[pid]
			raw, err := poolDocument(cfg)
			if err != nil {
				return err
			}
			if err := tx.Save(&model.PoolControl{Scope: pid, Version: cfg.Version, Document: raw}).Error; err != nil {
				return err
			}
			for _, name := range changes[pid] {
				if p := cfg.Models[name].Current; p != nil {
					record := model.PoolRecord{Kind: "version", PoolID: pid, Model: name, Version: cfg.Version, KeyHash: poolHash("version", pid, name, cfg.Version), Reason: reason, Stamp: now.Unix()}
					if err := storePoolRecord(tx, record, p); err != nil {
						return err
					}
				}
			}
			for k, p := range plans.Plans {
				if k.pool != pid {
					continue
				}
				record := model.PoolRecord{Kind: "plan", PoolID: pid, Model: k.model, PlanID: p.ID, Version: p.Version, KeyHash: poolHash("plan", p.ID), Reason: p.Status, Stamp: p.AsOf}
				if err := storePoolRecord(tx, record, persistedPlan(p)); err != nil {
					return err
				}
			}
		}
		audit := map[string]any{"action": reason, "actor_id": actor, "monitor_id": cmd.ID, "channel_id": cmd.Channel, "pools": receipt.Groups, "models": a.Models, "changes": changes}
		ids := receipt.Groups
		if len(ids) == 0 {
			ids = []string{""}
		}
		for _, id := range ids {
			record := model.PoolRecord{Kind: "audit", PoolID: id, ChannelID: cmd.Channel, Reason: reason, KeyHash: poolHash("audit", op.OpID, id), Version: next.Configs[id].Version, Stamp: now.Unix()}
			if err := storePoolRecord(tx, record, audit); err != nil {
				return err
			}
		}
		op.Result, err = poolDocument(receipt)
		if err != nil {
			return err
		}
		if err := tx.Create(&op).Error; err != nil {
			return err
		}
		return check()
	})
	if err != nil {
		return err
	}
	if cmd.Action != "keep" {
		if plans != nil && len(changes) > 0 {
			r.publishPlans(plans)
		}
		r.view.Store(next)
	}
	return nil
}
