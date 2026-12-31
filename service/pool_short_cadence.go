package service

import (
	"strconv"
	"time"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/pkg/channel_scheduler/pools"
)

// Schema 3 uses actual publication and expiry times. The live adapter also
// enforces receipt and both credential revisions before admitting a stream.
const replaySchema = 3
const pelicanFinal = "pelican-final-v2"

type replayEvidence struct {
	Scope    string `json:"scope,omitempty"`
	Policy   string `json:"policy_version,omitempty"`
	ForProbe string `json:"for_probe_id,omitempty"`
	FPTime   int64  `json:"fp_ms,omitempty"`
	Alert    *bool  `json:"alert,omitempty"`
	Review   *bool  `json:"review,omitempty"`
	Watch    *bool  `json:"watch,omitempty"`
	InWindow *bool  `json:"in_monitoring_window,omitempty"`
}

func (e qualityProbe) validReplayShape() bool {
	if e.FPTime != 0 && (e.FPTime < e.From || e.FPTime > max(e.Observed, e.Available)) {
		return false
	}
	switch e.Scope {
	case "both":
		return e.ForProbe == "" && len(e.Policy) <= 128
	case "fp":
		return e.ForProbe == "" && e.X == nil && e.Pelican == nil
	case "state":
		return len(e.ForProbe) <= 256 && e.X == nil && e.Pelican == nil && e.Fingerprint == nil
	}
	return false
}

// A dual row may refer to an independent, differently numbered fingerprint.
// The reader omits that component. Never count the Pelican time as another
// fingerprint or erase the actual fingerprint when its detail is absent.
func (e qualityProbe) hasFingerprint() bool {
	return e.Scope == "fp" || e.Scope == "both" && (e.Fingerprint != nil || e.FPTime > 0)
}

func (e qualityProbe) fingerprintTime() int64 {
	if e.FPTime > 0 {
		return e.FPTime
	}
	return e.Observed
}

func (e qualityProbe) scored() bool {
	if e.Scope != "both" || e.Status != "ok" || e.X == nil || e.UntilMS <= 0 {
		return false
	}
	x := *e.X
	switch e.Policy {
	case pelicanFinal:
		// Never reconstruct a missing score, or compare a fingerprint
		// (which may have failed) with the independent final verdict.
		return (x == 0 || x == 100) && e.Pelican != nil && *e.Pelican == (x == 100)
	case "", "pelican80-fp20-v1":
		return x == 0 || x == 20 || x == 80 || x == 100
	}
	return false
}

func (e qualityProbe) expiredAtArrival() bool {
	return e.Status == "stale" || e.UntilMS > 0 && e.UntilMS <= e.at && (e.Reason == "invalid_expiry" || e.scored())
}

// In Beijing the new monitoring day starts at 09:00 (01:00 UTC), and
// automatic requests stop at 02:00 the following day (18:00 UTC).
const replayHour = int64(time.Hour / time.Millisecond)

func monitoringOpen(ms int64) bool {
	h := ms / replayHour % 24
	return h >= 1 && h < 18
}

func monitoringBoundary(ms int64) int64 {
	day := ms / (24 * replayHour) * (24 * replayHour)
	if ms < day+replayHour {
		return day + replayHour
	}
	if monitoringOpen(ms) {
		return day + 18*replayHour
	}
	return day + 25*replayHour
}

func (d *frozenQuality) cadenceTimeline(line []qualityProbe, add func(int64)) bool {
	start, end := d.meta.From, d.meta.To
	d.bytes += len(line) * 768
	var expiry int64
	var prior, covered bool
	for _, e := range line {
		if e.at >= end {
			break
		}
		add(e.at)
		if e.Scope == "state" {
			continue
		}
		// Only the next dual probe can supersede this expiry. A fingerprint,
		// alert change or plan boundary does not extend or mask it.
		if e.Scope == "both" {
			if expiry > 0 && expiry < e.at {
				add(expiry)
			}
			expiry = 0
			if e.scored() && e.at < e.UntilMS {
				expiry = e.UntilMS
			}
			if e.at < start {
				prior, covered = true, expiry > start
			}
		}
		if e.at < start {
			continue
		}
		if d.meta.First == 0 || e.at < d.meta.First {
			d.meta.First = e.at
		}
		d.meta.Last = max(d.meta.Last, e.at)
		if e.hasFingerprint() {
			d.meta.Fingerprints++
		}
		if e.Scope == "both" {
			switch {
			case e.expiredAtArrival():
				d.meta.Expired++
			case !e.scored():
				d.meta.Unknown++
			default:
				d.meta.Valid++
			}
		}
		if d.meta.Source != "synthetic" && (e.Available == 0 || e.Seen > e.at) {
			d.gap("assumed_visibility")
		}
	}
	if expiry > 0 {
		add(expiry)
	}
	if !prior && d.meta.Source != "synthetic" {
		d.gap("cold_start")
	}
	return covered
}

// No probe IDs, raw upstream text or credentials are returned in the timeline.
type replaySignals struct {
	FPObserved    bool  `json:"fp_observed,omitempty"`
	StateObserved bool  `json:"state_observed,omitempty"`
	PelicanMS     int64 `json:"pelican_ms,omitempty"`
	FingerprintMS int64 `json:"fingerprint_ms,omitempty"`
	Alert         *bool `json:"alert,omitempty"`
	Review        *bool `json:"review,omitempty"`
	Watch         *bool `json:"watch,omitempty"`
	InWindow      *bool `json:"in_monitoring_window,omitempty"`
}

type replayCursor struct {
	qualityCursor
	fp, status, window   *qualityProbe
	alert, review, watch *bool
	pending              *pools.ShortState
	broken               bool
}

func (c *replayCursor) signals(lane *shortLane, at int64) {
	lane.Alert, lane.Review, lane.Watch = c.alert, c.review, c.watch
	lane.InWindow = common.GetPointer(monitoringOpen(at))
	if c.window != nil && at < monitoringBoundary(c.window.at) {
		lane.InWindow = c.window.InWindow
	}
	lane.StateObserved = c.status != nil && c.status.at == at
	if c.fp != nil {
		lane.Fingerprint, lane.FingerprintMS = c.fp.Fingerprint, c.fp.fingerprintTime()
		lane.FPObserved = c.fp.at == at
	}
	if c.last != nil {
		lane.Pelican, lane.PelicanMS = c.last.Pelican, c.last.Observed
		lane.Observed = c.last.at == at
	}
}

// Expiry removes a score. It is never an all-clear for a confirmed pause.
// A held value is protection only, never a current intelligence grade.
func (c *replayCursor) cadenceWeight(at int64) (*pools.ShortState, bool, int64) {
	if c.state == nil {
		return nil, false, 0
	}
	state := c.state
	if at < c.expiry {
		return state, state.Why == "awaiting_clearance" || state.Why == "clearance_unknown", c.expiry
	}
	if state.Mode == "stop" || state.Mode == "ramp" || state.Mode != "live" && c.clearance() != "" {
		return state, true, 0
	}
	return nil, false, 0
}

func (c *replayCursor) cadencePoint(at int64, observed bool) shortPoint {
	if c.last == nil && c.state == nil {
		return shortPoint{Mode: "unknown", Why: "missing"}
	}
	if c.state == nil || at >= c.expiry {
		why := "expired"
		if c.last == nil {
			why = "missing"
		} else if !c.last.scored() && !c.last.expiredAtArrival() {
			why = "invalid"
		}
		p := shortPoint{Mode: "unknown", Why: why}
		if state, held, _ := c.cadenceWeight(at); held {
			p.HeldH = &state.H
			if state.Mode == "stop" {
				p.H = &state.H
			}
			p.Why = state.Why
		}
		return p
	}
	p := c.point(at, observed)
	if state, held, _ := c.cadenceWeight(at); held {
		p.Mode, p.Why, p.H, p.HeldH = state.Mode, state.Why, &state.H, &state.H
	}
	return p
}

// A known outstanding alert survives a gap. Negative assertions from an
// earlier probe cannot establish clearance for a later recovery.
func (c *replayCursor) updateStatus(e *qualityProbe) {
	c.watch = e.Watch
	if e.Alert != nil || c.alert != nil && !*c.alert {
		c.alert = e.Alert
	}
	if e.Review != nil || c.review != nil && !*c.review {
		c.review = e.Review
	}
}

func (c *replayCursor) clearance() string {
	if c.alert != nil && *c.alert || c.review != nil && *c.review {
		return "awaiting_clearance"
	}
	if c.last != nil && c.last.Policy == pelicanFinal && (c.alert == nil || c.review == nil) {
		return "clearance_unknown"
	}
	return ""
}

func (c *replayCursor) keepWarnings(e *qualityProbe) {
	if e.Watch != nil && *e.Watch {
		c.watch = e.Watch
	}
	if e.Alert != nil && *e.Alert {
		c.alert = e.Alert
	}
	if e.Review != nil && *e.Review {
		c.review = e.Review
	}
}

func (c *replayCursor) batchState(e *qualityProbe) {
	if c.status != nil && e.Observed < c.status.Observed {
		return
	}
	c.status = e
	if c.last != nil && e.ForProbe != c.last.ID {
		// A missing history row must not hide a current warning. A clear
		// for a different probe still cannot release our recovery step.
		c.keepWarnings(e)
		return
	}
	c.updateStatus(e)
	if e.ForProbe == "" || c.last == nil || e.ForProbe != c.last.ID {
		return
	}
	if c.pending == nil || e.at >= c.expiry {
		if c.state != nil && c.state.Mode == "stop" && c.state.Why == "awaiting_clearance" && c.clearance() == "" {
			waiting := *c.state
			waiting.Why = "waiting_full_scores"
			c.state = &waiting
		}
		return
	}
	// A delayed server decision can release the already calculated step
	// exactly once. Never call Observe for a status refresh.
	if why := c.clearance(); why != "" {
		held := *c.state
		held.Why = why
		c.state = &held
		return
	}
	c.state, c.pending = c.pending, nil
}

func (c *replayCursor) advanceCadence(policy pools.ShortPolicy, line []qualityProbe, at int64) {
	for c.next < len(line) && line[c.next].at <= at {
		e := &line[c.next]
		c.next++
		c.consumeCadence(policy, e)
		// Save the hold in the cursor itself, including on a state-only or
		// fingerprint event. A later all-clear for the same result must not
		// silently restore full weight or count that result a second time.
		if (c.state == nil || c.state.H >= 100) && c.clearance() == "awaiting_clearance" {
			var hold pools.ShortState
			if c.state != nil {
				hold = *c.state
			}
			hold.H, hold.Good, hold.Mode, hold.Why, hold.Entered = 0, 0, "stop", "awaiting_clearance", true
			c.state, c.pending = &hold, nil
		}
	}
}

func (c *replayCursor) consumeCadence(policy pools.ShortPolicy, e *qualityProbe) {
	if e.InWindow != nil {
		c.window = e
		if !*e.InWindow {
			c.broken = true
		}
	}
	if e.Scope == "state" {
		c.batchState(e)
		return
	}
	if e.hasFingerprint() && (c.fp == nil || e.fingerprintTime() >= c.fp.fingerprintTime()) {
		c.fp = e
	}
	if e.Scope == "fp" {
		// A fingerprint can report an outstanding warning, but cannot
		// clear a hold or contribute to a passing streak.
		c.keepWarnings(e)
		return
	}
	// Late completions cannot replace newer gold evidence or count
	// towards the next streak. A different detail ID is not clearance.
	if c.last != nil && e.Observed < c.last.Observed {
		return
	}
	rest := !monitoringOpen(e.at) || e.InWindow != nil && !*e.InWindow
	reset := rest || c.broken || c.last == nil || e.at > c.expiry || e.at >= monitoringBoundary(c.last.at)
	c.last, c.pending = e, nil
	c.updateStatus(e)
	if c.status != nil && c.status.Observed >= e.Observed {
		if c.status.ForProbe == e.ID {
			c.updateStatus(c.status)
		} else {
			c.keepWarnings(c.status)
		}
	}
	if !e.scored() || e.at >= e.UntilMS {
		c.expiry, c.broken = 0, true
		return
	}
	prior := c.state
	if reset && prior != nil && prior.Mode != "stop" && prior.Mode != "ramp" && c.clearance() == "" {
		prior = nil
	}
	next, err := policy.Observe(prior, *e.X, reset)
	if err != nil {
		c.state, c.expiry, c.broken = nil, 0, true
		return
	}
	c.broken, c.expiry = rest, e.UntilMS
	c.state = &next
	if prior != nil && next.H > prior.H {
		if why := c.clearance(); why != "" {
			c.pending = &next
			held := next
			held.H, held.Mode, held.Why = prior.H, prior.Mode, why
			c.state = &held
		}
	}
}

func (d *frozenQuality) syntheticCadence() {
	d.meta.Source, d.meta.DualCadence = "synthetic", true
	d.meta.From = time.Date(2026, 1, 1, 2, 0, 0, 0, time.UTC).UnixMilli()
	const minute = int64(time.Minute / time.Millisecond)
	d.meta.To = d.meta.From + 80*minute
	// Normal traffic for B, independent accelerated retests for A. The
	// fingerprint warning at 10:20 carries no score.
	for i, account := range []string{"A", "B"} {
		b := qualityBinding{Channel: i + 1, Account: account, Pool: d.pool, Model: d.model, Actual: d.model, Revision: "example", From: d.meta.From}
		times := []int64{0, 10, 20, 30, 40, 50, 60, 70}
		if i == 0 {
			times = []int64{0, 10, 20, 30, 35, 40, 45, 55, 65, 75}
		}
		var line []qualityProbe
		for _, m := range times {
			ms := d.meta.From + m*minute
			e := qualityProbe{qualityBinding: b, ID: strconv.FormatInt(m, 10), Observed: ms, Available: ms, Seen: ms, at: ms,
				Status: "ok", Fingerprint: common.GetPointer(i != 0 || m != 20)}
			e.Scope, e.Policy = "fp", pelicanFinal
			if i == 0 && (m == 0 || m >= 30 && m <= 45 || m == 75) || i == 1 && m%30 == 0 {
				passed := i != 0 || m != 30 && m != 35
				e.Scope, e.UntilMS = "both", ms+45*minute
				e.Pelican, e.X = &passed, common.GetPointer(100)
				if !passed {
					e.X = common.GetPointer(0)
				}
				e.Alert = common.GetPointer(i == 0 && m >= 30 && m <= 40)
				e.Review = common.GetPointer(false)
			}
			line = append(line, e)
		}
		d.lines = append(d.lines, b)
		d.probes = append(d.probes, line)
		d.meta.Accounts = append(d.meta.Accounts, historyAccount{account, b.Channel, account, b.Actual, false})
	}
}
