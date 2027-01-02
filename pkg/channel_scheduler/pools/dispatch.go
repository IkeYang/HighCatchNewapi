package pools

import (
	"cmp"
	"encoding/binary"
	"encoding/hex"
	"math"
	"slices"
	"sync"
	"time"
)

// CacheHour is a token-weighted observation. Neither it nor the group
// comparison is V7 traffic, a supplier invoice or a delivery measurement.
type CacheHour struct {
	Models   int     `json:"model_count,omitempty"`
	Latest   int64   `json:"latest"`
	Requests int64   `json:"requests"`
	Input    int64   `json:"input"`
	Cached   int64   `json:"cached"`
	Percent  float64 `json:"cache_pct"`
}

// Missing Scope identifies a historical group-only or model-specific plan.
// The optional group sample cannot be substituted for the site-wide input.
type CacheReference struct {
	CacheHour
	Scope string     `json:"scope,omitempty"`
	Group *CacheHour `json:"group_hour,omitempty"`
	AsOf  int64      `json:"as_of"`
	Until int64      `json:"valid_until"`
}

const SubCacheSource = "sub_hourly_account_average"
const SubSiteCacheSource = "sub_account_all_groups_60m"

// Lane is evidence for one credential and actual model. Missing financial and
// performance evidence is represented by nil, never by a fabricated zero.
type Lane struct {
	SubCacheStatus string          `json:"sub_cache_status,omitempty"`
	SubCache       *CacheReference `json:"sub_cache,omitempty"`
	Short          *ShortWeight    `json:"short_quality,omitempty"`
	QualitySource  string          `json:"quality_source,omitempty"`
	CacheSource    string          `json:"cache_source,omitempty"`
	CacheUntil     int64           `json:"cache_until,omitempty"`
	Member
	Actual       string   `json:"actual_model"`
	Share        float64  `json:"share"`
	Cost         *int64   `json:"cost_micros"`
	Bound        *int64   `json:"upper_micros"`
	CostStatus   string   `json:"cost_status"`
	Q            *float64 `json:"q_pct"`
	Cache        *float64 `json:"cache_pct"`
	First        *float64 `json:"first_pct"`
	Final        *float64 `json:"final_pct"`
	QualityN     int      `json:"quality_n"`
	MaturityN    int      `json:"maturity_n,omitempty"`
	LastQuality  int64    `json:"last_quality"`
	HoldUntil    int64    `json:"hold_until"`
	Quality      string   `json:"quality_state"`
	Round        string   `json:"round_id,omitempty"`
	TestSet      string   `json:"test_set_version,omitempty"`
	PassSets     int      `json:"pass_sets"`
	New          bool     `json:"new"`
	Bad          bool     `json:"bad"`
	TechnicalN   int      `json:"delivery_n"`
	LowSample    bool     `json:"low_sample"`
	Tokens       float64  `json:"mean_input"`
	Reason       string   `json:"reason"`
	ValidUntil   int64    `json:"valid_until"`
	CostUntil    int64    `json:"cost_until"`
	QualityUntil int64    `json:"quality_until"`
}

// ColdCache marks a lower bound only for admission of a verified account
// with no measured input/cache pair. Cache stays nil in records and the UI.
const ColdCache = "cold_lower_bound"

func (l Lane) HasCacheBound() bool {
	return l.Cache != nil || l.CacheSource == ColdCache
}
func (l Lane) CacheBound() float64 {
	if l.Cache != nil {
		return *l.Cache
	}
	return 0
}

// PlanningContext contains only the original pre-optimization inputs.
// It is recorded with the private plan ledger, not passed through to the
// management and relay APIs. Rapid requires its peers' contemporaneous
// demand and carry, including the effect of non-controllable deliveries.
type PlanningContext struct {
	Admission []string      `json:"admission"`
	Inherited bool          `json:"inherited"`
	Joint     *JointContext `json:"joint,omitempty"`
}

type JointContext struct {
	Index   int           `json:"index"`
	Starts  float64       `json:"starts"`
	Tokens  float64       `json:"tokens"`
	Hits    float64       `json:"hits"`
	Rolling *float64      `json:"rolling,omitempty"`
	Whole   bool          `json:"whole"`
	Peers   []PeerContext `json:"peers"`
}

// A peer's price, measured reliability and source grouping are solver
// inputs. No credential, remote identity or exposure history is needed.
type PeerContext struct {
	Rules     Rules      `json:"rules"`
	Inherited bool       `json:"inherited"`
	Strategy  string     `json:"strategy"`
	Profile   string     `json:"profile"`
	Starts    float64    `json:"starts"`
	Revenue   *int64     `json:"revenue"`
	Scale     int64      `json:"scale"`
	Currency  string     `json:"currency"`
	Lanes     []PeerLane `json:"lanes"`
}
type PeerLane struct {
	ID        int      `json:"id"`
	Source    string   `json:"source"`
	BP        int      `json:"bp,omitempty"`
	Admission string   `json:"admission"`
	Cost      *int64   `json:"cost,omitempty"`
	Cache     *float64 `json:"cache,omitempty"`
	Q         *float64 `json:"q,omitempty"`
	Final     *float64 `json:"final,omitempty"`
	First     *float64 `json:"first,omitempty"`
	Low       bool     `json:"low,omitempty"`
	Tokens    float64  `json:"tokens,omitempty"`
	New       bool     `json:"new,omitempty"`
	Bad       bool     `json:"bad,omitempty"`
	Quality   string   `json:"quality,omitempty"`
}

type Snapshot struct {
	Projection      int              `json:"projection_version,omitempty"`
	Inputs          *PlanningContext `json:"-"`
	ShortPolicy     *ShortPolicy     `json:"short_policy,omitempty"`
	Profile         string           `json:"profile,omitempty"`
	AsOfMS          int64            `json:"as_of_ms,omitempty"`
	Generation      int64            `json:"binding_generation,omitempty"`
	ShortApplied    bool             `json:"short_quality_applied,omitempty"`
	PricingBasis    string           `json:"pricing_basis,omitempty"`
	RevenueSource   string           `json:"revenue_source,omitempty"`
	ID              string           `json:"plan_id"`
	Pool            string           `json:"pool_id"`
	Model           string           `json:"model"`
	Version         int64            `json:"config_version"`
	SettingsVersion int64            `json:"settings_version"`
	Mapping         string           `json:"mapping_version"`
	Tariff          string           `json:"tariff_id"`
	Unit            string           `json:"unit_id"`
	Currency        string           `json:"currency"`
	Scale           int64            `json:"score_scale_micros"`
	Digest          string           `json:"input_digest"`
	Weights         string           `json:"weights_version"`
	AsOf            int64            `json:"data_as_of"`
	ValidUntil      int64            `json:"valid_until"`
	Revenue         *int64           `json:"revenue_micros"`
	RevenueUntil    int64            `json:"revenue_until"`
	Rules           Rules            `json:"rules"`
	Lanes           []Lane           `json:"lanes"`
	Status          string           `json:"status"`
	Scope           string           `json:"scope"`
	Plan            *Result          `json:"plan"`
	Warnings        []string         `json:"warnings"`
}

type Exposure struct {
	Pool    string  `json:"pool"`
	User    string  `json:"subject"`
	At      int64   `json:"at"`
	Seq     uint64  `json:"seq"`
	Shadow  bool    `json:"shadow,omitempty"`
	Q       float64 `json:"q"`
	Unknown bool    `json:"unknown,omitempty"`
	New     bool    `json:"new"`
	Bad     bool    `json:"bad"`
}
type Reservation struct {
	ID                int
	Revision, PlanID  string
	Version           int64
	Decision, Reason  string
	EstimatedLoss     int64
	Eligible          []int
	Normal, Recompute bool
	protected         bool
	basis             *Snapshot
	admitted          []int
	exposure          Exposure
	deltas            []delta
	active            bool
	recording         bool
}

type delta struct {
	bucket *deficit
	value  float64
}
type deficit struct {
	amount, weight float64
	revision       string
}
type domain struct {
	pool, model string
	shadow      bool
}
type population struct {
	pool, user string
	shadow     bool
}
type sourceFailure struct {
	channel int
	at      int64
	kind    string
}
type Book struct {
	mu         sync.Mutex
	recovering bool
	seq        uint64
	history    map[population][]Exposure
	pending    map[*Reservation]bool
	counters   map[domain]map[int]*deficit
	failures   map[string][]sourceFailure
}

func NewBook() *Book {
	return &Book{history: map[population][]Exposure{}, pending: map[*Reservation]bool{}, counters: map[domain]map[int]*deficit{}, failures: map[string][]sourceFailure{}}
}

// The user pseudonym is an HMAC of station + pool + customer. A contiguous
// threshold is monotone across stages and independent of model, key and time.
func InRollout(customer string, mode Mode) bool {
	if mode.RolloutBP < 0 || mode.RolloutBP > 10000 {
		return false
	}
	if len(mode.Allow) > 0 {
		return slices.Contains(mode.Allow, customer)
	}
	if len(customer) < 8 {
		return false
	}
	buf, err := hex.DecodeString(customer[:8])
	if err != nil {
		return false
	}
	return int(binary.BigEndian.Uint32(buf)%10000) < mode.RolloutBP
}

func exposureOf(p *Snapshot, id int, pool, user string, shadow bool, now time.Time) Exposure {
	var l Lane
	if p != nil {
		l, _ = p.lane(id)
	}
	return exposureForLane(l, pool, user, shadow, now)
}
func exposureForLane(l Lane, pool, user string, shadow bool, now time.Time) Exposure {
	e := Exposure{Pool: pool, User: user, Shadow: shadow, At: now.UnixMilli(), Unknown: true, New: true}
	if l.ID > 0 {
		e.Bad = l.Bad
		if l.Q != nil && (l.QualityUntil == 0 || l.QualityUntil > now.Unix()) {
			e.Unknown = false
			e.Q = *l.Q
			e.New = l.New
		}
	}
	return e
}

func (b *Book) remember(e Exposure, s Settings) {
	for _, key := range []population{{e.Pool, "", e.Shadow}, {e.Pool, e.User, e.Shadow}} {
		h := b.history[key]
		// Journal appends and recovery pages may complete out of sequence.
		if len(h) == 0 || h[len(h)-1].Seq < e.Seq {
			h = append(h, e)
		} else {
			i, found := slices.BinarySearchFunc(h, e.Seq, func(a Exposure, seq uint64) int { return cmp.Compare(a.Seq, seq) })
			if found || i == 0 && len(h) >= s.Window {
				continue
			}
			h = slices.Insert(h, i, e)
		}
		b.history[key] = h[max(0, len(h)-s.Window):]
	}
}

// SetRecovering pauses only new placements that would allocate a sequence
// number. Native first placements also pass through Commit without a reservation.
func (b *Book) SetRecovering(active bool) {
	b.mu.Lock()
	b.recovering = active
	b.mu.Unlock()
}

// Restore accepts bounded pages in database ID order. A slower dispatch may
// persist after a higher sequence number, even across two different pages.
// Keep only the latest window for each population, deduplicated by sequence.
func (b *Book) Restore(events []Exposure, s Settings, now time.Time) {
	start := now.AddDate(0, 0, -s.Days).UnixMilli()
	b.mu.Lock()
	defer b.mu.Unlock()
	for _, e := range events {
		if e.At < start || e.Seq == 0 {
			continue
		}
		if e.Seq > b.seq {
			b.seq = e.Seq
		}
		b.remember(e, s)
	}
}

type meter struct {
	n, newN, badN int
	weak          [4]int
	lastWeak      bool
}

func (m *meter) count(e Exposure) {
	if e.New {
		m.newN++
	}
	if e.Bad {
		m.badN++
	}
	for i, q := range cuts {
		if e.Unknown || e.Q < q {
			m.weak[i]++
		}
	}
}
func (b *Book) meter(key population, s Settings, now time.Time, ignore *Reservation) meter {
	h := b.history[key]
	start := now.AddDate(0, 0, -s.Days).UnixMilli()
	for len(h) > 0 && h[0].At < start {
		h = h[1:]
	}
	if len(h) == 0 {
		delete(b.history, key)
	} else {
		b.history[key] = h
	}
	// Retire the entry that this dispatch will evict before checking the cap.
	h = h[max(0, len(h)+1-s.Window):]
	m := meter{n: len(h)}
	for _, e := range h {
		m.count(e)
		m.lastWeak = e.Unknown || e.Q < 99
	}
	for res := range b.pending {
		e := res.exposure
		if res == ignore || key.pool != e.Pool || key.shadow != e.Shadow || key.user != "" && key.user != e.User {
			continue
		}
		// Pending strong placements may be canceled and cannot buy capacity.
		m.count(e)
		if e.Unknown || e.Q < 99 {
			m.lastWeak = true
		}
	}
	return m
}
func (m meter) permits(e Exposure, limits Limits, personal bool) bool {
	allowed := func(count int, cap float64) bool { return float64(count+1)*100 <= float64(m.n+1)*cap+eps }
	if e.Unknown {
		return false
	}
	if !personal && (e.New && !allowed(m.newN, limits.New) || e.Bad && !allowed(m.badN, limits.Bad)) {
		return false
	}
	if e.Pool != Official {
		return true
	}
	for i, q := range cuts {
		if e.Q < q && !allowed(m.weak[i], limits.Caps[i]) {
			return false
		}
	}
	return !personal || !limits.AvoidConsecutive || e.Q >= 99 || !m.lastWeak
}

func (b *Book) counts(pool, user string, shadow bool, s Settings, now time.Time, ignore *Reservation) (meter, meter) {
	return b.meter(population{pool, "", shadow}, s, now, ignore), b.meter(population{pool, user, shadow}, s, now, ignore)
}

func (b *Book) Cancel(r *Reservation) {
	if r == nil {
		return
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	if !r.active || r.recording {
		return
	}
	b.cancelLocked(r)
}

func (b *Book) cancelLocked(r *Reservation) {
	for _, d := range r.deltas {
		d.bucket.amount -= d.value
	}
	r.active = false
	delete(b.pending, r)
}
func (b *Book) Pending() int { b.mu.Lock(); defer b.mu.Unlock(); return len(b.pending) }

func (b *Book) Commit(r *Reservation, p *Snapshot, id int, pool, user string, shadow bool, s Settings, now time.Time) (Exposure, bool) {
	b.mu.Lock()
	defer b.mu.Unlock()
	e, ok := b.prepareLocked(r, p, id, pool, user, shadow, s, now)
	if !ok {
		return Exposure{}, false
	}
	if r != nil && r.ID != 0 {
		r.active = false
		delete(b.pending, r)
	}
	b.remember(e, s)
	return e, true
}

// CommitRecorded keeps the reservation pending until the gateway has recorded
// the dispatch. No I/O under the allocator lock. A failed append must neither
// create exposure nor spend the channel's share of the next first placement.
func (b *Book) CommitRecorded(r *Reservation, p *Snapshot, id int, pool, user string, s Settings, now time.Time, record func(Exposure) bool) (recorded bool) {
	if r == nil || r.ID == 0 || record == nil {
		return false
	}
	b.mu.Lock()
	e, ok := b.prepareLocked(r, p, id, pool, user, false, s, now)
	if !ok {
		b.mu.Unlock()
		return false
	}
	r.recording = true
	b.mu.Unlock()
	defer func() {
		b.mu.Lock()
		defer b.mu.Unlock()
		r.recording = false
		if !recorded {
			b.cancelLocked(r)
			return
		}
		r.active = false
		delete(b.pending, r)
		b.remember(e, s)
	}()
	return record(e)
}

func (b *Book) prepareLocked(r *Reservation, p *Snapshot, id int, pool, user string, shadow bool, s Settings, now time.Time) (Exposure, bool) {
	if b.recovering {
		return Exposure{}, false
	}
	e := exposureOf(p, id, pool, user, shadow, now)
	if r != nil && r.ID != 0 {
		if !r.active || r.recording || !b.pending[r] || p == nil || id != r.ID || r.Version != p.Version || r.exposure.User != user || r.exposure.Shadow != shadow || p.Pool != pool {
			return Exposure{}, false
		}
		lane, found := p.lane(id)
		if !found || lane.Revision != r.Revision || (p.ShortApplied || r.protected) && p.ID != r.PlanID || r.protected && p.ValidUntil <= now.Unix() {
			return Exposure{}, false
		}
		if r.Normal {
			all, personal := b.counts(pool, user, shadow, s, now, r)
			if p.ValidUntil <= now.Unix() || lane.Share <= eps || lane.Role != "primary" || newOption(p, lane, now).finance > 1 || !all.permits(e, p.Rules.Limits, false) || !personal.permits(e, p.Rules.Limits, true) {
				return Exposure{}, false
			}
		}
	}
	b.seq++
	e.Seq = b.seq
	return e, true
}

func (p *Snapshot) lane(id int) (Lane, bool) {
	for _, l := range p.Lanes {
		if l.ID == id {
			return l, true
		}
	}
	return Lane{}, false
}

// Source correlation is a soft tie-breaker, never a new health circuit.
func (b *Book) Observe(p *Snapshot, id int, health, attribution, kind string, now time.Time) {
	lane, ok := p.lane(id)
	if !ok || lane.Source == "" || lane.Source == "unknown" {
		return
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	if health == "success" || kind == "completed" {
		delete(b.failures, lane.Source)
		return
	}
	if attribution != "upstream" || health != "failure" || kind != "interrupted" && kind != "timeout" {
		return
	}
	recent := b.failures[lane.Source]
	recent = slices.DeleteFunc(recent, func(f sourceFailure) bool { return f.channel == id || f.at < now.Unix()-60 })
	b.failures[lane.Source] = append(recent, sourceFailure{id, now.Unix(), kind})
}
func (b *Book) suspect(source string, now time.Time) bool {
	var first, second int
	for _, f := range b.failures[source] {
		if f.at < now.Unix()-60 {
			continue
		}
		if f.kind == "timeout" {
			first++
		} else {
			second++
		}
	}
	return first > 1 || second > 1
}

func (b *Book) buckets(k domain, normal []option, total float64) map[int]*deficit {
	prev := b.counters[k]
	changed := len(prev) != len(normal)
	if !changed {
		for _, o := range normal {
			d := prev[o.l.ID]
			if d == nil || d.revision != o.l.Revision || math.Abs(d.weight-o.l.Share/total) > 1e-10 {
				changed = true
				break
			}
		}
	}
	if !changed {
		return prev
	}
	out := make(map[int]*deficit, len(normal))
	var retained []*deficit
	var sum float64
	for _, o := range normal {
		d := &deficit{weight: o.l.Share / total, revision: o.l.Revision}
		if old := prev[o.l.ID]; old != nil && old.revision == o.l.Revision {
			d.amount = min(1., max(-1., old.amount))
			sum += d.amount
			retained = append(retained, d)
		}
		out[o.l.ID] = d
	}
	for _, d := range retained {
		d.amount = min(1., max(-1., d.amount-sum/float64(len(retained))))
	}
	b.counters[k] = out
	return out
}

func (b *Book) Reserve(p *Snapshot, ids []int, user string, shadow bool, s Settings, now time.Time) *Reservation {
	if p == nil || len(ids) == 0 {
		return nil
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.reserveLocked(p, ids, user, shadow, s, now)
}

// Reconfirm replaces a pending first placement during a routine refresh.
// Run the allocator on the new mix with the original native admission set.
// An already prepared request cannot be sent to a different credential.
// Undo and reselect under one lock, without journal, database or network I/O.
func (b *Book) Reconfirm(r *Reservation, p *Snapshot, user string, s Settings, now time.Time) *Reservation {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.recovering || r == nil || !r.Normal || !r.active || r.recording || !b.pending[r] ||
		r.exposure.Shadow || r.exposure.User != user || r.basis == nil || len(r.admitted) == 0 || p == nil {
		return nil
	}
	old := r.basis
	if p.ID == "" || r.PlanID == p.ID || old.ID != r.PlanID || old.Pool != p.Pool || old.Model != p.Model ||
		r.Version != p.Version || old.SettingsVersion != p.SettingsVersion || p.SettingsVersion != s.Version ||
		old.Generation != p.Generation || old.Mapping != p.Mapping || old.ShortApplied != p.ShortApplied ||
		old.ValidUntil <= now.Unix() || p.ValidUntil <= now.Unix() {
		return nil
	}
	b.cancelLocked(r)
	next := b.reserveLocked(p, r.admitted, user, false, s, now)
	if next == nil {
		return nil
	}
	if !next.Normal || next.ID != r.ID || next.Revision != r.Revision {
		if next.active {
			b.cancelLocked(next)
		}
		return nil
	}
	return next
}

func (b *Book) reserveLocked(p *Snapshot, ids []int, user string, shadow bool, s Settings, now time.Time) *Reservation {
	all, personal := b.counts(p.Pool, user, shadow, s, now, nil)
	res := &Reservation{Version: p.Version, PlanID: p.ID, protected: p.ShortApplied && p.ValidUntil > now.Unix()}
	admitted := make(map[int]bool, len(ids))
	for _, id := range ids {
		admitted[id] = true
	}
	options := make([]option, 0, len(ids))
	tier := 4
	for _, lane := range p.Lanes {
		if p.ShortApplied {
			switch lane.Reason {
			case "pool_drain", "not_authorized", "technical_hold", "paused", "drain", "zero_weight", "credential_changed":
				continue
			}
		}
		if !admitted[lane.ID] {
			if lane.Share > eps {
				res.Recompute = true
			}
			continue
		}
		o := newOption(p, lane, now)
		if p.Projection == StandbyProjection && p.ShortApplied {
			if lane.Short != nil && lane.Short.State != nil && lane.Short.State.H <= 0 {
				continue
			}
			// A constrained handoff is part of the published mix. Do not
			// discard it by ranking the two delivery tiers a second time.
			if lane.Share > 0 && lane.Short != nil && lane.Short.Standby && p.QualityStandby(lane) {
				o.tier = 0
			}
		}
		o.suspect = b.suspect(lane.Source, now)
		o.exposure = exposureForLane(lane, p.Pool, user, shadow, now)
		o.safe = all.permits(o.exposure, p.Rules.Limits, false) && personal.permits(o.exposure, p.Rules.Limits, true)
		tier = min(tier, o.tier)
		options = append(options, o)
	}
	if len(options) == 0 {
		return nil
	}
	best := bestEconomics(options, tier)
	var normal []option
	var total float64
	if p.ValidUntil > now.Unix() && tier <= 1 && best <= 1 {
		independent := slices.ContainsFunc(options, func(o option) bool { return o.tier == tier && o.finance <= 1 && !o.suspect && o.l.Source != "unknown" })
		for _, o := range options {
			l := o.l
			if o.tier != tier || o.finance > 1 || o.suspect && independent || l.Role != "primary" || l.Share <= eps || o.exposure.Unknown || l.ValidUntil > 0 && l.ValidUntil <= now.Unix() {
				continue
			}
			normal = append(normal, o)
			total += l.Share
		}
	}
	key := domain{p.Pool, p.Model, shadow}
	if p.ShortApplied {
		// Outstanding debt earned under higher shares cannot defeat a new fast cap.
		for _, o := range normal {
			if prior := b.counters[key][o.l.ID]; prior != nil && prior.weight > o.l.Share/total+eps {
				delete(b.counters, key)
				break
			}
		}
	}
	counters := b.buckets(key, normal, total)
	chosen := -1
	if len(normal) > 0 && renormalizedAllowed(normal, total, p) {
		maxDebt := math.Inf(-1)
		for i, o := range normal {
			d := counters[o.l.ID]
			if !o.safe {
				continue
			}
			debt := d.amount + d.weight
			res.Eligible = append(res.Eligible, o.l.ID)
			if debt > maxDebt+eps || math.Abs(debt-maxDebt) <= eps && o.l.ID < normal[chosen].l.ID {
				chosen = i
				maxDebt = debt
			}
		}
	}
	var winner option
	if chosen >= 0 {
		winner = normal[chosen]
		res.Normal = true
		res.Decision, res.Reason = "normal", "share_deficit"
		if p.Projection == StandbyProjection && winner.l.Short != nil && winner.l.Short.Standby {
			res.Reason = "quality_standby"
		}
		if winner.finance == 1 {
			res.Decision = "thin"
		}
		for i, o := range normal {
			d := counters[o.l.ID]
			inc := d.weight
			if !o.safe {
				inc = min(inc, max(0., 1-d.amount))
			}
			if i == chosen {
				inc--
			}
			d.amount += inc
			res.deltas = append(res.deltas, delta{d, inc})
		}
	} else {
		res.Recompute = true
		qualityRescue := false
		if p.ShortApplied && p.ValidUntil > now.Unix() {
			live := make([]option, 0, len(options))
			for _, o := range options {
				if o.l.Short == nil || o.l.Short.State == nil || o.l.Short.State.H > 0 {
					live = append(live, o)
				}
			}
			// Preserve technical and non-loss priorities even when a lane is paused.
			if len(live) > 0 && bestEconomics(live, tier) <= best {
				options = live
			} else if len(live) < len(options) {
				qualityRescue = true
			}
		}
		winner, res.Decision, res.Reason = chooseRescue(p, options, tier, best)
		if p.ShortApplied && winner.l.ID == 0 && p.ValidUntil > now.Unix() {
			// A delegation to native would silently restore paused candidates
			// when all prices are unknown. Keep the same admitted subset.
			for _, o := range options {
				if o.tier == tier && o.finance == best && (winner.l.ID == 0 || economicsOrder(p, o, winner, best) < 0) {
					winner = o
				}
			}
			res.Reason = "unverified_margin"
		}
		if qualityRescue && winner.l.ID != 0 && winner.l.Short != nil && winner.l.Short.State != nil && winner.l.Short.State.H == 0 {
			res.Reason = "quality_rescue"
		}
		if winner.l.ID == 0 {
			return res
		}
		if res.Decision == "loss" {
			res.EstimatedLoss = *winner.l.Cost - *p.Revenue
		}
	}
	res.ID, res.Revision, res.exposure = winner.l.ID, winner.l.Revision, winner.exposure
	if res.Normal && !shadow {
		res.basis, res.admitted = p, slices.Clone(ids)
	}
	res.active = true
	b.pending[res] = true
	return res
}
