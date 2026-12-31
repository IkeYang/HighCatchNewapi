package service

import (
	"errors"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/constant"
	"github.com/QuantumNous/new-api/model"
	scheduler "github.com/QuantumNous/new-api/pkg/channel_scheduler"
	"github.com/QuantumNous/new-api/pkg/channel_scheduler/pools"
	relaycommon "github.com/QuantumNous/new-api/relay/common"
	"github.com/gin-gonic/gin"
	"github.com/google/uuid"
)

func poolSyntheticKey(c *gin.Context, s string) string {
	if p := poolRequestFor(c); p != nil {
		return stateOwnerAffinityPrefix + ":" + poolHash("synthetic-v7", p.tenant.namespace, s)
	}
	return s
}

func (p *poolRequest) isOwner(c *gin.Context, channel int) bool {
	if p.owner > 0 {
		return p.owner == channel
	}
	state := schedulerRequest(c)
	return c.GetBool(ginKeyChannelAffinityBound) && (state.affinityChannelID == channel || !state.enabled && p.owner == channel)
}

func PoolSelectedChannelAllowed(c *gin.Context, name string, ch *model.Channel) bool {
	p := poolRequestFor(c)
	if p == nil {
		return true
	}
	if ch == nil {
		return false
	}
	if !poolChannelAllowed(c, name, common.GetContextKeyString(c, constant.ContextKeyUsingGroup), ch, p.isOwner(c, ch.Id)) {
		return false
	}
	cfg, ok := p.current()
	if !ok || !model.IsChannelEnabledForGroupModel(p.tenant.group, name, ch.Id) {
		return false
	}
	if p.reservation != nil && (cfg.RoutingVersion != p.reservation.Version || p.reservation.ID != 0 && p.reservation.ID != ch.Id) {
		return false
	}
	return true
}

func cancelPoolReservation(c *gin.Context) {
	if p := poolRequestFor(c); p != nil {
		p.runtime.book.Cancel(p.reservation)
		p.runtime.book.Cancel(p.shadow)
		p.reservation, p.shadow = nil, nil
	}
}

func (p *poolRequest) plan() *pools.Snapshot {
	set := p.runtime.plans.Load()
	if set == nil {
		return nil
	}
	return set.Plans[poolKey{p.tenant.pool, p.model}]
}

func (p *poolRequest) mode(cfg pools.Config) string {
	r := p.runtime
	v := r.view.Load()
	if !r.leader() || v.Settings.Stop || r.ledger == nil || !r.ledger.ready() || !ChannelSchedulerEnabled() {
		return pools.Off
	}
	mc := cfg.Models[p.model]
	if mc.Current == nil || mc.Current.Strategy == "native" {
		return pools.Off
	}
	if mc.OnEvidence && (!r.operational || !autoPlanReady(v, cfg, p.model, p.plan(), r.now())) {
		return pools.Off
	}
	if mc.Mode.Mode == pools.Shadow {
		return pools.Shadow
	}
	if mc.Mode.Mode == pools.Active && pools.InRollout(p.tenant.customer, mc.Mode) {
		return pools.Active
	}
	return pools.Off
}

func (p *poolRequest) initialChoice() scheduler.AdmittedSelector {
	cfg, ok := p.current()
	if !ok || !p.initial || !p.text && !p.strict() || p.count != 0 {
		return nil
	}
	mode := p.mode(cfg)
	plan := p.plan()
	if mode == pools.Off || plan == nil || plan.Version != cfg.RoutingVersion {
		return nil
	}
	r := p.runtime
	settings := r.view.Load().Settings
	// No SQL, file operations, solver or recursive call into the native engine
	// in this callback. It sees only the already admitted healthy candidates.
	return func(ids []int) (int, string) {
		if len(ids) == 0 || !r.leader() || r.view.Load().Configs[cfg.ID].RoutingVersion != cfg.RoutingVersion || r.view.Load().Settings.Version != settings.Version {
			return 0, ""
		}
		res := r.book.Reserve(plan, ids, p.tenant.customer, mode == pools.Shadow, settings, r.now())
		if res == nil {
			return 0, ""
		}
		if res.Recompute {
			r.signal()
		}
		if mode == pools.Shadow {
			p.shadow = res
			return 0, ""
		}
		p.reservation = res
		if res.ID == 0 {
			return 0, ""
		}
		return res.ID, "v7_" + res.Decision
	}
}

func (p *poolRequest) evidence(c *gin.Context, ch *model.Channel, info *relaycommon.RelayInfo, cfg pools.Config, now time.Time) poolEvent {
	state := schedulerRequest(c)
	entry := p.runtime.view.Load().Catalog[ch.Id]
	ev := poolEvent{Phase: "intent", RequestID: p.id, DispatchID: uuid.NewString(), Attempt: p.count + 1, PoolID: cfg.ID, Model: p.model, Actual: entry.Actual(p.model), ChannelID: ch.Id, Revision: entry.Revision, Version: cfg.RoutingVersion, Stamp: now.UnixMilli(), Mode: p.mode(cfg), Decision: "native", Reason: p.selection, Source: p.source, Binding: state.bindingState, Outcome: "pending", Cost: "pending", Stream: info.IsStream, identity: schedulerCredentialFingerprint(ch)}
	if info.ChannelMeta != nil && info.UpstreamModelName != "" {
		ev.Actual = info.UpstreamModelName
	}
	if p.count > 0 {
		ev.Decision = "retry"
	} else if p.isOwner(c, ch.Id) {
		ev.Decision = "owner"
	}
	if p.selection == "last_resort_unhealthy" {
		ev.Decision = p.selection
	}
	if state.lease != nil {
		if d := state.lease.Decision(); d != nil {
			ev.Excluded = map[int]string{}
			for _, cand := range d.Candidates {
				if cand.Eligible {
					ev.Eligible = append(ev.Eligible, cand.ChannelID)
				} else {
					ev.Excluded[cand.ChannelID] = cand.Reason
				}
			}
		}
	}
	if res := p.reservation; res != nil {
		ev.PlanID = res.PlanID
		ev.Decision = res.Decision
		ev.Reason = res.Reason
		if plan := p.plan(); plan == nil || plan.PricingBasis != rateUnit {
			ev.EstimatedLoss = res.EstimatedLoss
		}
		ev.First = res.Normal
		ev.Eligible = slices.Clone(res.Eligible)
	}
	if p.shadow != nil {
		ev.Shadow = p.shadow.ID
		ev.PlanID = p.shadow.PlanID
	}
	ev.Fresh = p.count == 0 && !p.isOwner(c, ch.Id) && (p.initial || !state.enabled && p.owner == 0)
	ev.Customer = p.tenant.customer
	return ev
}

// Confirm against a single current publication, both before the intent and
// immediately before recording dispatch. A periodic plan rotation must not
// silently reuse the old decision or cost an otherwise valid first request.
func (p *poolRequest) confirmDispatch(c *gin.Context, ev *poolEvent, cfg pools.Config, plan *pools.Snapshot, now time.Time) bool {
	r := p.runtime
	v := r.view.Load()
	ch := v.Catalog[ev.ChannelID]
	owner := p.isOwner(c, ev.ChannelID)
	if plan == nil || plan.SettingsVersion != v.Settings.Version || plan.Version != cfg.RoutingVersion ||
		ev.Revision != ch.Revision || ev.Actual != ch.Actual(p.model) || ev.Mode != pools.Active ||
		!p.permittedLane(cfg, ev.ChannelID, owner) {
		return false
	}
	state := schedulerRequest(c)
	if state.qualityMigration && p.move != nil && p.move.To == ev.ChannelID &&
		p.move.Generation == p.tenant.generation && state.bindingState == "quality_migration_pending" {
		if target, allowed := qualityMigrationTarget(c, p.move.From); !allowed || target != ev.ChannelID {
			return false
		}
		ev.Decision, ev.Fresh = "quality_migration", false
	} else if p.count == 0 && !owner {
		res := p.reservation
		if res == nil || res.ID != ev.ChannelID || res.Revision != ev.Revision || !ev.Fresh {
			return false
		}
		if res.PlanID != plan.ID {
			next := r.book.Reconfirm(res, plan, p.tenant.customer, v.Settings, now)
			if next == nil {
				return false
			}
			p.reservation = next
			ev.Decision, ev.Reason, ev.Eligible = next.Decision, next.Reason, slices.Clone(next.Eligible)
			ev.First, ev.EstimatedLoss = next.Normal, next.EstimatedLoss
			if next.Recompute {
				r.signal()
			}
		}
	}
	if ev.PlanID != "" && ev.PlanID != plan.ID && ev.SelectedPlan == "" {
		ev.SelectedPlan = ev.PlanID
	}
	ev.PlanID = plan.ID
	return p.plan() == plan
}

var errPoolChanged = errors.New("relay_selection_changed")

// BeforePoolDispatch is the last application boundary before http.Client.Do.
// A transport error still counts. Preparation, precharge and body reads do not.
func BeforePoolDispatch(c *gin.Context, req *http.Request, info *relaycommon.RelayInfo) error {
	if err := beforeBudgetedProbe(c); err != nil {
		return err
	}
	p := poolRequestFor(c)
	if p == nil {
		return nil
	}
	if req == nil || info == nil || info.ChannelMeta == nil || p.attempt != nil || c.Request.Context().Err() != nil || req.Context().Err() != nil {
		return errPoolChanged
	}
	cfg, ok := p.current()
	if !ok {
		return errPoolChanged
	}
	ch, err := model.GetChannelById(info.ChannelId, true)
	if err != nil || ch == nil || model.IsChannelQuarantined(ch.Id) || ch.Status != common.ChannelStatusEnabled || !PoolSelectedChannelAllowed(c, p.model, ch) {
		return errPoolChanged
	}
	identity := schedulerCredentialFingerprint(ch)
	r := p.runtime
	view := r.view.Load()
	if view.Markers[ch.Id] != r.pseudonym("credential", ch.Id, identity) || ch.Type != info.ChannelType || !slices.Contains(strings.Split(ch.Group, ","), p.tenant.group) {
		return errPoolChanged
	}
	state := schedulerRequest(c)
	if state.lease != nil && state.lease.Identity != "" && state.lease.Identity != identity {
		return errPoolChanged
	}
	if p.owner == ch.Id && p.ownerIdentity != "" && identity != p.ownerIdentity {
		return errPoolChanged
	}
	if state.lease != nil && channelSchedulerEngine != nil && !channelSchedulerEngine.ValidateDispatch(state.lease, p.isOwner(c, ch.Id)) {
		return errPoolChanged
	}
	if p.reservation != nil && (p.mode(cfg) != pools.Active || p.reservation.Revision != "" && view.Catalog[ch.Id].Revision != p.reservation.Revision) {
		return errPoolChanged
	}
	if !p.dispatchKeyValid(c, cfg) {
		return errPoolChanged
	}
	ev := p.evidence(c, ch, info, cfg, r.now())
	if p.strict() && !p.confirmDispatch(c, &ev, cfg, p.plan(), r.now()) {
		return errPoolChanged
	}
	if !r.ledger.append(ev) && (p.reservation != nil || p.strict()) {
		return errPoolChanged
	}
	current, ok := p.current()
	if !ok || current.RoutingVersion != cfg.RoutingVersion || c.Request.Context().Err() != nil || req.Context().Err() != nil || p.reservation != nil && p.mode(current) != pools.Active {
		ev.Phase = "canceled"
		r.ledger.append(ev)
		return errPoolChanged
	}
	now := r.now()
	if p.strict() {
		// The intent may have overlapped a new plan or loss of leadership.
		// Recheck even an owner or migration before entering the transport.
		plan := p.plan()
		if plan == nil || plan.SettingsVersion != view.Settings.Version ||
			!p.confirmDispatch(c, &ev, current, plan, now) || !p.recordDispatch(&ev, plan, view.Settings, now) {
			ev.Phase, ev.Exposure = "canceled", nil
			r.ledger.append(ev)
			r.signal()
			return errPoolChanged
		}
	} else if ev.Fresh {
		exposure, ok := r.book.Commit(p.reservation, p.plan(), ch.Id, p.tenant.pool, p.tenant.customer, false, view.Settings, now)
		if !ok {
			ev.Phase = "canceled"
			r.ledger.append(ev)
			r.signal()
			return errPoolChanged
		}
		ev.Exposure = &exposure
		if p.shadow != nil && p.shadow.ID > 0 {
			if simulated, ok := r.book.Commit(p.shadow, p.plan(), p.shadow.ID, p.tenant.pool, p.tenant.customer, true, view.Settings, now); ok {
				ev.Simulated = &simulated
			}
		}
	}
	cancelPoolReservation(c)
	if !p.strict() {
		ev.Phase = "dispatch"
		ev.Stamp = now.UnixMilli()
		r.ledger.append(ev)
	}
	if c.Request.URL.Path == "/v1/responses" {
		p.trackTurn()
	}
	p.count++
	p.attempt = &ev
	p.last = &ev
	return nil
}

// The strict gateway can never send upstream on an intent alone. This also
// covers owner turns, migrations and retries that have no new exposure.
func (p *poolRequest) recordDispatch(ev *poolEvent, plan *pools.Snapshot, settings pools.Settings, now time.Time) bool {
	ev.Phase, ev.Stamp = "dispatch", now.UnixMilli()
	if !ev.Fresh {
		return p.runtime.ledger.append(*ev)
	}
	return p.runtime.book.CommitRecorded(p.reservation, plan, ev.ChannelID, p.tenant.pool, p.tenant.customer, settings, now,
		func(e pools.Exposure) bool {
			ev.Exposure = &e
			return p.runtime.ledger.append(*ev)
		})
}

func finishPoolAttempt(c *gin.Context, sample scheduler.AttemptSample) {
	p := poolRequestFor(c)
	if p == nil || p.attempt == nil {
		return
	}
	ev := *p.attempt
	p.attempt = nil
	ev.Phase = "outcome"
	ev.Stamp = p.runtime.now().UnixMilli()
	ev.Input, ev.Cached, ev.TTFT, ev.Latency = sample.InputTokens, sample.CacheReadTokens, sample.TTFTMS, sample.LatencyMS
	if sample.Outcome != nil {
		ev.Outcome = sample.Outcome.UserOutcome
		ev.Attribution = sample.Outcome.Attribution
		ev.Health = sample.Outcome.HealthOutcome
	}
	ev.Exposure, ev.Simulated = nil, nil
	p.last = &ev
	p.runtime.ledger.append(ev)
	if plan := p.plan(); plan != nil {
		p.runtime.book.Observe(plan, ev.ChannelID, ev.Health, ev.Attribution, ev.Outcome, p.runtime.now())
	}
}

func FinishPoolRequest(c *gin.Context) {
	p := poolRequestFor(c)
	if p == nil {
		return
	}
	p.finishTurn()
	cancelPoolReservation(c)
	now := p.runtime.now()
	ev := poolEvent{RequestID: p.id, PoolID: p.tenant.pool, Customer: p.tenant.customer, Model: p.model, Version: p.configVersion, Mode: pools.Off, Decision: "no_route", Outcome: "no_route", Cost: "unknown"}
	if p.last != nil {
		ev = *p.last
	} else if c.Writer.Status() < 500 {
		ev.Outcome = "rejected"
		ev.Decision = "hold"
	}
	if ev.Outcome == "pending" {
		ev.Outcome = "unknown"
	}
	if c.Request.Context().Err() != nil && ev.Outcome != "completed" {
		ev.Outcome = "canceled"
	}
	ev.Phase = "final"
	ev.Move = p.move
	ev.Stamp = now.UnixMilli()
	ev.Latency = now.Sub(p.began).Milliseconds()
	ev.Exposure, ev.Simulated = nil, nil
	p.runtime.ledger.append(ev)
}
