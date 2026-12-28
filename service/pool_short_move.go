package service

import (
	"os"
	"slices"
	"strings"

	"github.com/QuantumNous/new-api/pkg/channel_scheduler/pools"
	"github.com/gin-gonic/gin"
)

type qualityMove struct {
	Session    string `json:"session"`
	From       int    `json:"from"`
	To         int    `json:"to"`
	Eligible   int64  `json:"eligible_ms"`
	Rebound    int64  `json:"rebound_ms,omitempty"`
	Generation int64  `json:"generation"`
}

// A suggestion never grants admission. The native selector must still acquire
// its normal lease and revalidate identity and capacity on this user turn.
func qualityMigrationTarget(c *gin.Context, owner int) (int, bool) {
	p := poolRequestFor(c)
	if p == nil || owner <= 0 || !p.text || p.owner != 0 || p.count != 0 || !p.runtime.moveQuality[p.tenant.pool] {
		return 0, false
	}
	cfg, ok := p.current()
	plan := p.plan()
	r := p.runtime
	v, now := r.view.Load(), r.now()
	if !ok || p.mode(cfg) != pools.Active || !autoPlanReady(v, cfg, p.model, plan, now) || !plan.ShortApplied || plan.Generation != p.tenant.generation {
		return 0, false
	}
	stopped := false
	var best *pools.Lane
	for i := range plan.Lanes {
		l := &plan.Lanes[i]
		e := v.Catalog[l.ID]
		if l.Short == nil || l.Short.Held || l.Short.State == nil || l.Short.UntilMS <= now.UnixMilli() || l.Revision != e.Revision || e.Actual(p.model) != l.Actual {
			continue
		}
		if l.ID == owner {
			stopped = l.Short.State.Mode == "stop"
			continue
		}
		if !e.Enabled || !e.Supported || !cfg.Allowed(p.model, l.ID, false) || l.Share <= 0 || l.Role != "primary" || l.Short.State.H <= 0 || l.Cost == nil || *l.Cost > *plan.Revenue || l.ValidUntil <= now.Unix() || l.Q == nil || l.Bad || l.New || l.LowSample || *l.Q < plan.Rules.Thresholds.Q || cfg.ID == pools.Official && *l.Q < 99 {
			continue
		}
		if best == nil || l.Share > best.Share {
			best = l
		}
	}
	if stopped && best != nil {
		return best.ID, true
	}
	return 0, false
}

// Keep the move with the existing final journal entry. An eligibility signal
// alone, or an HTTP status without terminal success, never implies a rebind.
func recordQualityMove(c *gin.Context, sourceID, targetID int, phase string) {
	p := poolRequestFor(c)
	if p == nil || sourceID <= 0 || targetID <= 0 || sourceID == targetID {
		return
	}
	key, _, ok := getChannelAffinityContext(c)
	if !ok || key == "" {
		return
	}
	now := p.runtime.now().UnixMilli()
	if phase == "eligible" {
		p.move = &qualityMove{Session: p.runtime.pseudonym("quality-move", p.tenant.namespace, key)[:16], From: sourceID, To: targetID, Eligible: now, Generation: p.tenant.generation}
	} else if phase == "rebound" && p.move != nil && p.move.From == sourceID && p.move.To == targetID {
		p.move.Rebound = now
	}
}

func qualitySwitches(key string) map[string]bool {
	enabled := map[string]bool{}
	ids := strings.Split(os.Getenv(key), ",")
	for _, id := range pools.IDs {
		enabled[id] = slices.Contains(ids, id)
	}
	return enabled
}
