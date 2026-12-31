package service

import (
	"cmp"
	"context"
	"errors"
	"io"
	"os"
	"slices"
	"strconv"
	"sync/atomic"
	"time"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/pkg/channel_scheduler/pools"
)

const qualityGapMS = int64(450000)
const qualityHoldMS = int64(300000)

type qualityBinding struct {
	Pool       string `json:"pool_id"`
	Channel    int    `json:"channel_id"`
	Account    string `json:"account_id"`
	Model      string `json:"model"`
	Actual     string `json:"actual_model"`
	Revision   string `json:"credential_revision"`
	Generation string `json:"binding_version"`
	From       int64  `json:"from_ms"`
	Until      int64  `json:"until_ms"`
}

func (b qualityBinding) contains(t int64) bool { return t >= b.From && (b.Until == 0 || t < b.Until) }
func (b qualityBinding) matches(l pools.Lane) bool {
	return l.ID == b.Channel && l.Revision == b.Revision && l.Actual == b.Actual
}

type qualityProbe struct {
	qualityBinding
	replayEvidence
	ID          string `json:"probe_id"`
	Observed    int64  `json:"observed_ms"`
	Available   int64  `json:"available_ms"`
	Seen        int64  `json:"seen_ms"`
	UntilMS     int64  `json:"valid_until_ms"`
	Status      string `json:"status"`
	X           *int   `json:"x"`
	Pelican     *bool  `json:"pelican"`
	Fingerprint *bool  `json:"fingerprint"`
	Reason      string `json:"reason"`
	at          int64
}

func (e qualityProbe) valid() bool {
	if e.Status != "ok" || e.X == nil || e.UntilMS <= e.at || e.UntilMS > e.Observed+86400000 {
		return false
	}
	x := *e.X
	return (x == 0 || x == 20 || x == 80 || x == 100) && (e.Pelican == nil || *e.Pelican == (x >= 80)) && (e.Fingerprint == nil || *e.Fingerprint == (x == 20 || x == 100))
}
func (e qualityProbe) expires() int64 { return min(e.UntilMS, e.Observed+qualityGapMS) }

type qualityFile struct {
	RemoteFeed    bool            `json:"remote_feed,omitempty"`
	Remote        []remoteQuality `json:"streams,omitempty"`
	strictTime    bool
	directRates   map[gatewayRateKey]gatewayRate
	matureSamples map[qualityBinding][]int64
	research      bool
	latest        map[qualityBinding]remoteStatus
	path          string
	MonitorCohort bool             `json:"monitor_cohort,omitempty"`
	Schema        int              `json:"schema_version"`
	Source        string           `json:"source"`
	Synced        int64            `json:"synced_ms"`
	Unmapped      int              `json:"unmapped"`
	Duplicates    int              `json:"duplicates"`
	Bindings      []qualityBinding `json:"bindings"`
	Events        []qualityProbe   `json:"events"`
	streams       map[qualityBinding][]qualityProbe
	file          os.FileInfo
	readAt        int64
	recheck       int64
}

type historyReader struct {
	ctx context.Context
	io.Reader
}

func (r historyReader) Read(p []byte) (int, error) {
	if err := r.ctx.Err(); err != nil {
		return 0, err
	}
	return r.Reader.Read(p)
}

func loadQualityHistory(now time.Time) (*qualityFile, string) {
	var cache atomic.Pointer[qualityFile]
	return readQualityHistory(context.Background(), now, &cache)
}

// The collector publishes by rename. Validate one bounded snapshot, including
// the binding intervals, before making any line eligible for the planner.
func readQualityHistory(ctx context.Context, now time.Time, cache *atomic.Pointer[qualityFile]) (*qualityFile, string) {
	return readQualityFile(ctx, now, cache, os.Getenv("QUALITY_HISTORY_PATH"), 2)
}

func readQualityFile(ctx context.Context, now time.Time, cache *atomic.Pointer[qualityFile], path string, schema int) (*qualityFile, string) {
	if path == "" {
		return nil, "unconfigured"
	}
	info, err := os.Lstat(path)
	if err != nil || !info.Mode().IsRegular() || info.Size() > 64<<20 {
		return nil, "unavailable"
	}
	shared := !qualityHistoryPathPrivate(path, info)
	if shared && (schema != replaySchema || path != os.Getenv("QUALITY_REPLAY_PATH") || !labSharedReplay(path, info)) {
		return nil, "unavailable"
	}
	// Always validate permissions before reusing the immutable index. A
	// future observation excluded on the last read must become visible on time.
	ms := now.UnixMilli()
	if old := cache.Load(); old != nil && old.Schema == schema && old.file != nil && (!shared || old.MonitorCohort || old.RemoteFeed) && (!old.MonitorCohort || common.QualityLab) && (!old.RemoteFeed || !common.QualityLab) && ms >= old.readAt && (old.recheck == 0 || ms < old.recheck) &&
		os.SameFile(info, old.file) && info.Size() == old.file.Size() && info.ModTime().Equal(old.file.ModTime()) {
		return old, "dmit_v2"
	}
	fd, err := os.Open(path)
	if err != nil {
		return nil, "unavailable"
	}
	defer fd.Close()
	opened, err := fd.Stat()
	if err != nil || !os.SameFile(info, opened) || opened.Mode() != info.Mode() || opened.Size() != info.Size() {
		return nil, "unavailable"
	}
	f := qualityFile{file: opened, path: path, readAt: ms}
	dec := common.NewJSONStreamDecoder(historyReader{ctx, io.LimitReader(fd, (64<<20)+1)})
	dec.DisallowUnknownFields()
	if dec.Decode(&f) != nil || dec.Decode(new(any)) != io.EOF || f.Schema != schema || f.Source != "dmit_v2" || f.Synced <= 0 || f.Synced > now.UnixMilli()+30000 || len(f.Bindings) > 2048 || len(f.Events) > 200000 {
		return nil, "unavailable"
	}
	if shared && !f.MonitorCohort && !f.RemoteFeed || ctx.Err() != nil || f.index(ms) != nil || ctx.Err() != nil {
		return nil, "unavailable"
	}
	// File reads can overlap a publisher's atomic rename. An older or
	// unrelated document must never replace the latest validated feed.
	for {
		prior := cache.Load()
		if prior != nil && prior.RemoteFeed && prior.path == path && (!f.RemoteFeed || f.Synced < prior.Synced) {
			return nil, "unavailable"
		}
		if cache.CompareAndSwap(prior, &f) {
			return &f, "dmit_v2"
		}
	}
}

func (f *qualityFile) index(now int64) error {
	bad := errors.New("invalid_quality_history")
	if f.RemoteFeed {
		return f.validateRemote()
	}
	if len(f.Remote) > 0 {
		return bad
	}
	if f.MonitorCohort && (!common.QualityLab && !f.research || f.Schema != replaySchema) {
		return bad
	}
	f.streams = make(map[qualityBinding][]qualityProbe)
	type key struct {
		pool, model string
		id          int
	}
	periods := map[key][]qualityBinding{}
	for _, b := range f.Bindings {
		gen, err := strconv.ParseInt(b.Generation, 10, 64)
		validPool := pools.ValidPool(b.Pool)
		if f.MonitorCohort {
			validPool = b.Pool == "monitor" && b.Model == b.Actual && gen == 1
		}
		if err != nil || gen <= 0 || strconv.FormatInt(gen, 10) != b.Generation || !validPool || b.Channel < 1 || b.Model == "" || b.Actual == "" || len(b.Model) > 128 || len(b.Actual) > 128 || !pools.ValidID(b.Revision) || !pools.ValidID(b.Account) || b.From <= 0 || b.Until != 0 && b.Until <= b.From {
			return bad
		}
		k := key{b.Pool, b.Model, b.Channel}
		for _, old := range periods[k] {
			if old.contains(b.From) || b.contains(old.From) {
				return bad
			}
		}
		periods[k] = append(periods[k], b)
		f.streams[b] = nil
	}
	slices.SortFunc(f.Events, func(a, b qualityProbe) int {
		if f.Schema == replaySchema {
			// A later fingerprint may finish before a drawing. At equal times
			// process the result before its associated batch observation.
			av, bv := max(a.Observed, a.Available), max(b.Observed, b.Available)
			if f.strictTime {
				av, bv = max(av, a.Seen), max(bv, b.Seen)
			}
			return cmp.Or(cmp.Compare(av, bv),
				cmp.Compare(a.Scope, b.Scope), cmp.Compare(a.Observed, b.Observed), cmp.Compare(a.ID, b.ID))
		}
		return cmp.Or(cmp.Compare(a.Observed, b.Observed), cmp.Compare(a.ID, b.ID))
	})
	type identity struct {
		b  qualityBinding
		id string
	}
	seen := map[identity]int{}
	for _, e := range f.Events {
		if f.Schema == replaySchema {
			if !e.validReplayShape() {
				return bad
			}
		} else if e.replayEvidence != (replayEvidence{}) {
			return bad
		}
		b := e.qualityBinding
		line, ok := f.streams[b]
		if !ok || !b.contains(e.Observed) || e.Observed >= f.Synced || e.Seen < e.Observed || e.ID == "" || len(e.ID) > 256 || e.Available != 0 && e.Available < e.Observed {
			return bad
		}
		if visible := max(e.Seen, e.Available); visible > now {
			if f.recheck == 0 || visible < f.recheck {
				f.recheck = visible
			}
			continue
		}
		k := identity{b, e.ID}
		if i, found := seen[k]; found {
			// First local visibility belongs to the original observation.
			e.Seen = line[i].Seen
			if poolHash(line[i]) != poolHash(e) {
				return bad
			}
			f.Duplicates++
			continue
		}
		seen[k] = len(line)
		// For retrospective simulation we know upstream availability, but never
		// assume a historical local read. Preserve observation order on backfill.
		e.at = max(e.Observed, e.Available)
		if f.strictTime {
			e.at = max(e.at, e.Seen)
		}
		if len(line) > 0 {
			e.at = max(e.at, line[len(line)-1].at)
		}
		if b.contains(e.at) {
			f.streams[b] = append(line, e)
		} else {
			delete(seen, k)
		}
	}
	f.Events = nil
	return nil
}

type qualityCursor struct {
	next   int
	last   *qualityProbe
	state  *pools.ShortState
	expiry int64
}

func (c *qualityCursor) advance(policy pools.ShortPolicy, line []qualityProbe, at int64) bool {
	changed := false
	for c.next < len(line) && line[c.next].at <= at {
		e := &line[c.next]
		c.next++
		changed = changed || e.at == at
		prev := c.last
		c.last = e
		if !e.valid() || e.at >= e.expires() {
			c.expiry = min(c.expiry, e.at)
			continue
		}
		reset := prev == nil || !prev.valid() || e.Observed > c.expiry
		if e.Observed >= c.expiry+qualityHoldMS {
			c.state = nil
		}
		next, err := policy.Observe(c.state, *e.X, reset)
		if err != nil {
			c.state = nil
			c.expiry = 0
			continue
		}
		c.state = &next
		c.expiry = e.expires()
	}
	return changed
}
func (c *qualityCursor) weight(at int64) (*pools.ShortState, bool, int64) {
	if c.state == nil {
		return nil, false, 0
	}
	if at < c.expiry {
		return c.state, false, c.expiry
	}
	if at < c.expiry+qualityHoldMS && c.state.Mode != "live" {
		return c.state, true, c.expiry + qualityHoldMS
	}
	return nil, false, 0
}

func (r *poolRuntime) usesShort(cfg pools.Config, name string) bool {
	mc := cfg.Models[name]
	return r.shortQuality[cfg.ID] && mc.Current != nil && mc.Current.Strategy == "auto" && (r.requireActive || mc.Short != nil || cfg.Short != nil)
}

// Apply only once, after the selected V7 profile and Rapid joint optimization.
// A manual grade controls long-window Q, but cannot lift an incident hold
// or skip the recovery of a confirmed pause.
func protectPlan(ctx context.Context, s *pools.Snapshot, cfg pools.Config, f *qualityFile, now time.Time) error {
	if s == nil || s.ShortApplied || cfg.Binding == nil {
		return nil
	}
	policy := cfg.ShortFor(s.Model)
	if !policy.Valid() {
		return errors.New("invalid_short_policy")
	}
	s.ShortPolicy = &policy
	// Retain the effective policy version even if a rescue period has no
	// feasible mix. This does not mark the algorithm as applied.
	if f == nil || f.research || f.MonitorCohort {
		return nil
	}
	project := s.Plan != nil && s.Plan.Basis != nil
	if !project && (!f.strictTime || s.Status != "rescue") {
		return nil
	}
	at := now.UnixMilli()
	h := make([]float64, len(s.Lanes))
	base := make([]float64, len(s.Lanes))
	byChannel := map[int]qualityBinding{}
	for _, b := range f.Bindings {
		if b.Pool == cfg.ID && b.Model == s.Model && b.Generation == strconv.FormatInt(cfg.Binding.Generation, 10) && b.contains(at) {
			byChannel[b.Channel] = b
		}
	}
	weights := make([]pools.ShortWeight, len(s.Lanes))
	anyEvidence := false
	for i, l := range s.Lanes {
		h[i], base[i], weights[i].Base = 100, l.Share, l.Share
		b, ok := byChannel[l.ID]
		if !ok || !b.matches(l) || l.QualitySource == "manual" && !f.strictTime {
			continue
		}
		var c replayCursor
		var state *pools.ShortState
		var held bool
		var end int64
		if f.Schema == replaySchema {
			c.advanceCadence(policy, f.streams[b], at)
			state, held, end = c.cadenceWeight(at)
		} else {
			c.advance(policy, f.streams[b], at)
			state, held, end = c.weight(at)
		}
		if state == nil || l.QualitySource == "manual" && state.Mode == "live" && c.clearance() == "" {
			continue
		}
		if b.Until > 0 {
			if end == 0 {
				end = b.Until
			} else {
				end = min(end, b.Until)
			}
		}
		anyEvidence = true
		weights[i].State, weights[i].Held, weights[i].UntilMS = state, held, end
		h[i] = state.H
	}
	if !anyEvidence {
		return nil
	}
	if !project {
		// Rescue has no basis for a projection. Keep incident holds visible
		// in that historical plan without marking protection as applied.
		for i, w := range weights {
			if w.State != nil && (w.Held || w.State.Mode == "stop") {
				s.Lanes[i].Short = &weights[i]
			}
		}
		s.Digest = poolHash("held-rescue", s.Digest, policy, s.Lanes)
		return nil
	}
	target := pools.QualityTarget(base, h)
	shares, err := s.ProjectQuality(ctx, base, h)
	if err != nil && !errors.Is(err, pools.ErrNoPlan) {
		return err
	}
	if err != nil {
		shares = make([]float64, len(base))
		s.Warnings = append(s.Warnings, "paused_rescue")
	} else if metrics, ok := s.MetricsFor(shares); ok {
		s.Plan.Metrics = metrics
	} else {
		return pools.ErrNoPlan
	}
	s.ShortApplied = true
	s.Plan.Shares = shares
	var standby bool
	for i := range s.Lanes {
		w := &weights[i]
		if target != nil {
			w.Target = target[i]
		}
		if shares[i] > 1e-9 && s.Projection == pools.StandbyProjection {
			// A promoted zero-base channel was not able to limit the
			// original long-term TTL. Its evidence must bound the new plan.
			if end := s.Lanes[i].ValidUntil; end > 0 {
				s.ValidUntil = min(s.ValidUntil, end)
			}
			if base[i] <= 1e-9 && h[i] == 100 && s.QualityStandby(s.Lanes[i]) {
				w.Standby = true
				standby = true
			}
		}
		if w.UntilMS > 0 {
			s.ValidUntil = min(s.ValidUntil, w.UntilMS/1000)
		}
		s.Lanes[i].Short = w
		s.Lanes[i].Share = shares[i]
	}
	if standby {
		s.Warnings = append(s.Warnings, "quality_standby")
	}
	s.Digest = poolHash("short-v3", s.Digest, policy, s.Lanes)
	return nil
}
