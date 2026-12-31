package service

import (
	"bytes"
	"context"
	"errors"
	"io"
	"math"
	"slices"
	"strconv"
	"time"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/model"
	"github.com/QuantumNous/new-api/pkg/channel_scheduler/pools"
	"gorm.io/gorm"
)

const opFact = "pool_inputs"
const rateUnit = "sub_rate_5"

// A grade is an explicit operator assessment, never a synthetic test round.
// Overrides are scoped to this pool, channel revision and (optionally) model.
type operationOverride struct {
	Channel  int      `json:"channel_id"`
	Revision string   `json:"credential_revision"`
	Model    string   `json:"model"`
	Actual   string   `json:"actual_model"`
	Cost     *float64 `json:"cost_rate,omitempty"`
	Q        *float64 `json:"q_pct,omitempty"`
	Cache    *float64 `json:"cache_pct,omitempty"`
	Stamp    int64    `json:"saved_at"`
}

type operationConfig struct {
	Generation int64                        `json:"generation"`
	SubRate    *float64                     `json:"sub_rate,omitempty"`
	Values     map[string]operationOverride `json:"values"`
}

type operationChange struct {
	Base    int64               `json:"base_version"`
	Reason  string              `json:"reason"`
	Action  string              `json:"operation"`
	Model   string              `json:"model"`
	Entries []operationOverride `json:"entries"`
	SetRate bool                `json:"set_sub_rate"`
	Rate    *float64            `json:"sub_rate"`
}

func overrideKey(modelName string, channel int) string {
	return strconv.Itoa(channel) + "/" + modelName
}

func (o operationConfig) lookup(modelName string, member pools.Member, actual string) operationOverride {
	row := o.Values[overrideKey(modelName, member.ID)]
	if row.Revision != member.Revision || row.Model != modelName || row.Channel != member.ID || modelName != "*" && row.Actual != actual {
		return operationOverride{}
	}
	return row
}

func (o operationConfig) effective(name string, m pools.Member, actual string) operationOverride {
	direct := o.lookup(name, m, actual)
	all := o.lookup("*", m, "")
	if direct.Cost == nil {
		direct.Cost = all.Cost
	}
	if direct.Cache == nil {
		direct.Cache = all.Cache
	}
	if direct.Q == nil {
		direct.Q = all.Q
		direct.Stamp = all.Stamp
	}
	return direct
}

func loadOperationConfig(tx *gorm.DB, cfg pools.Config) (operationConfig, error) {
	empty := operationConfig{Values: map[string]operationOverride{}}
	if cfg.Binding == nil {
		return empty, nil
	}
	empty.Generation = cfg.Binding.Generation
	var row model.PoolFact
	res := tx.Where("fact_id = ? AND kind = ?", poolHash(opFact, cfg.ID), opFact).Limit(1).Find(&row)
	if res.Error != nil || res.RowsAffected == 0 {
		return empty, res.Error
	}
	var saved operationConfig
	if common.UnmarshalJsonStr(row.Document, &saved) != nil || saved.Values == nil {
		return empty, errors.New("invalid_input_state")
	}
	if saved.Generation != cfg.Binding.Generation {
		return empty, nil
	}
	return saved, nil
}

func validPercent(x *float64, positive bool) bool {
	return x == nil || !math.IsNaN(*x) && *x >= 0 && *x <= 100 && (!positive || *x >= .000001)
}

func parseOperations(raw []byte) (operationChange, error) {
	var cmd operationChange
	dec := common.NewJSONStreamDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if len(raw) > 65536 || dec.Decode(&cmd) != nil || dec.Decode(new(any)) != io.EOF || !slices.Contains([]string{"save", "start", "stop"}, cmd.Action) || cmd.Model == "" || len(cmd.Model) > 128 || !validPercent(cmd.Rate, true) || cmd.SetRate && cmd.Model != "*" || !cmd.SetRate && cmd.Rate != nil || len(cmd.Entries) > 128 {
		return cmd, errors.New("invalid_inputs")
	}
	if cmd.Action == "stop" && (cmd.SetRate || len(cmd.Entries) != 0) || cmd.Action == "save" && !cmd.SetRate && len(cmd.Entries) == 0 {
		return cmd, errors.New("invalid_inputs")
	}
	return cmd, nil
}

func (r *poolRuntime) writeOperations(tx *gorm.DB, v *poolView, cfg *pools.Config, raw []byte, now int64) error {
	if !r.operational || checkSourceScope(*cfg) != nil {
		return errors.New("source_binding_mismatch")
	}
	cmd, err := parseOperations(raw)
	if err != nil {
		return err
	}
	if cmd.Model != "*" && cfg.Policy(cmd.Model) == nil {
		return errors.New("invalid_scope")
	}
	prior, err := loadOperationConfig(tx, *cfg)
	if err != nil {
		return err
	}
	if cmd.SetRate {
		prior.SubRate = cmd.Rate
	}
	seen := map[int]bool{}
	for _, row := range cmd.Entries {
		ch := v.Catalog[row.Channel]
		if row.Channel < 1 || seen[row.Channel] || ch.ID != row.Channel || row.Revision == "" || row.Revision != ch.Revision || !slices.Contains(ch.Groups, cfg.Binding.Group) || !ch.Supported || ch.Multi {
			return poolConflict("credential_changed", cfg.Version)
		}
		if row.Model != cmd.Model || row.Stamp != 0 || !validPercent(row.Cost, true) || !validPercent(row.Q, false) || !validPercent(row.Cache, false) {
			return errors.New("invalid_inputs")
		}
		if row.Model == "*" {
			if row.Actual != "" {
				return errors.New("invalid_scope")
			}
		} else if !slices.Contains(ch.Models, row.Model) || row.Actual != ch.Actual(row.Model) || !cfg.Allowed(row.Model, row.Channel, true) {
			return errors.New("invalid_scope")
		}
		// Check the database identity under the same transaction. A stale catalogue
		// must not let a replacement credential inherit a saved operator assessment.
		var stored model.Channel
		if tx.Select("id", "key", "base_url", "models", "model_mapping", "group").Where("id = ?", row.Channel).Take(&stored).Error != nil || !slices.Contains(stored.GetGroups(), cfg.Binding.Group) ||
			r.pseudonym("credential", row.Channel, schedulerCredentialFingerprint(&stored)) != v.Markers[row.Channel] {
			return poolConflict("credential_changed", cfg.Version)
		}
		mapping := map[string]string{}
		if rawMap := stored.GetModelMapping(); rawMap != "" && common.UnmarshalJsonStr(rawMap, &mapping) != nil {
			return errors.New("invalid_mapping")
		}
		if row.Model != "*" {
			actual := mapping[row.Model]
			if actual == "" {
				actual = row.Model
			}
			if actual != row.Actual || !slices.Contains(stored.GetModels(), row.Model) {
				return poolConflict("credential_changed", cfg.Version)
			}
		}
		seen[row.Channel] = true
		key := overrideKey(row.Model, row.Channel)
		if row.Cost == nil && row.Q == nil && row.Cache == nil {
			delete(prior.Values, key)
			continue
		}
		row.Stamp = now
		prior.Values[key] = row
	}
	for key, row := range prior.Values {
		if v.Catalog[row.Channel].Revision != row.Revision {
			delete(prior.Values, key)
		}
	}
	if cmd.Action == "start" {
		if r.requireActive {
			if cmd.Model == "*" || len(cmd.Entries) > 0 || cmd.SetRate {
				return errors.New("invalid_scope")
			}
			tok, err := poolBindingToken(tx, *cfg.Binding, now)
			if err != nil || !poolModelAllowed(tok, cmd.Model) {
				return errors.New("model_not_authorized")
			}
			p := r.currentPlan(cfg.ID, cmd.Model)
			if !autoPlanReady(v, *cfg, cmd.Model, p, time.Unix(now, 0)) || !r.usesShort(*cfg, cmd.Model) || !p.ShortApplied {
				return poolConflict("engine_not_ready", cfg.Version)
			}
		}
		if v.Settings.Stop || r.ledger == nil || !r.ledger.ready() || channelSchedulerEngine == nil {
			return poolConflict("engine_not_ready", cfg.Version)
		}
		if _, err := poolBindingToken(tx, *cfg.Binding, now); err != nil {
			return err
		}
	}
	updated := 0
	if cmd.Action != "save" {
		for name, mc := range cfg.Models {
			if cmd.Model != "*" && cmd.Model != name {
				continue
			}
			if cmd.Action == "stop" {
				if !mc.OnEvidence {
					continue
				}
				mc.Mode = pools.Mode{Mode: pools.Off}
			} else {
				if mc.Current == nil || mc.Current.Strategy != "auto" || mc.Mode.Mode != pools.Off && !mc.OnEvidence {
					continue
				}
				mc.Mode = pools.Mode{Mode: pools.Active, RolloutBP: 10000, OnEvidence: true}
			}
			updated++
			cfg.Models[name] = mc
		}
		if updated == 0 {
			return errors.New("no_automatic_policy")
		}
	}
	doc, err := poolDocument(prior)
	if err != nil {
		return err
	}
	fact := model.PoolFact{FactID: poolHash(opFact, cfg.ID), Kind: opFact, PoolID: cfg.ID, Revision: cfg.Version + 1, Stamp: now, Document: doc}
	return tx.Save(&fact).Error
}

// The start action explicitly opts this pool in. Off, emergency stop, an
// operator changing the native mode back to observe, stale feeds and stale
// plan generations are all authoritative at actual dispatch time.
func autoPlanReady(v *poolView, cfg pools.Config, name string, p *pools.Snapshot, now time.Time) bool {
	return p != nil && p.Pool == cfg.ID && p.Model == name && p.Plan != nil && p.Version == cfg.RoutingVersion && p.SettingsVersion == v.Settings.Version && p.ValidUntil > now.Unix() &&
		(p.Status == "ready" || p.Status == "target_shortfall") && p.Revenue != nil && slices.ContainsFunc(p.Lanes, func(l pools.Lane) bool {
		entry := v.Catalog[l.ID]
		rescue := p.ShortApplied && !FixedGateway() && slices.Contains(p.Warnings, "paused_rescue") && l.BaseShare() > 0
		return (l.Share > 0 || rescue) && l.Cost != nil && l.Q != nil && l.HasCacheBound() && l.ValidUntil > now.Unix() && l.Revision == entry.Revision && entry.Enabled && !cfg.Drained(name, l.ID)
	})
}

func (r *poolRuntime) checkStart(ctx context.Context, cfg pools.Config, cmd PoolCommand, raw []byte) error {
	change, err := parseOperations(raw)
	if err != nil {
		return err
	}
	if !r.operational || checkSourceScope(cfg) != nil {
		return errors.New("inputs_disabled")
	}
	if change.Action != "start" {
		return nil
	}
	now := r.now()
	d, err := r.dataset(r.db.WithContext(ctx), cfg.ID, "", now.Add(-15*time.Minute), now, freezeDataset)
	if err != nil {
		return err
	}
	name := cmd.Model
	if name == "*" {
		name = ""
	}
	if reason := d.freeze(cfg, name, r.view.Load().Settings); reason != "" {
		return poolConflict(reason, cfg.Version)
	}
	return nil
}
