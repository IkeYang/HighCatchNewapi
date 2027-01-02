package service

import (
	"cmp"
	"context"
	"errors"
	"maps"
	"math"
	"os"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/model"
	"github.com/QuantumNous/new-api/pkg/channel_scheduler/pools"
	"gorm.io/gorm"
)

// A remote stream has no scheduling privileges. Only an explicit, time-scoped
// link between both credential revisions can turn it into production evidence.
type remoteQuality struct {
	Channel  int            `json:"channel_id"`
	Account  string         `json:"account_id"`
	Model    string         `json:"actual_model"`
	Revision string         `json:"credential_revision"`
	From     int64          `json:"from_ms"`
	Until    int64          `json:"until_ms"`
	Latest   *remoteStatus  `json:"latest,omitempty"`
	Events   []qualityProbe `json:"events,omitempty"`
}

type remoteStatus struct {
	remoteRevision string
	Channel        int        `json:"channel_id"`
	Model          string     `json:"actual_model"`
	Name           string     `json:"name"`
	Score          *float64   `json:"score"`
	Rate           *float64   `json:"rate"`
	Status         string     `json:"status"`
	Mode           string     `json:"mode"`
	Alert          bool       `json:"alert"`
	Active         bool       `json:"active"`
	InWindow       *bool      `json:"in_monitoring_window"`
	Policy         string     `json:"policy_version"`
	FP             string     `json:"fingerprint"`
	Pelican        string     `json:"pelican"`
	Probe          string     `json:"probe_id"`
	FPProbe        string     `json:"fingerprint_probe_id"`
	FPAt           *time.Time `json:"fingerprint_at"`
	PelicanAt      *time.Time `json:"pelican_at"`
	NextFP         *time.Time `json:"next_fingerprint_at"`
	NextPelican    *time.Time `json:"next_pelican_at"`
	RateUntil      *time.Time `json:"rate_valid_until"`
	Until          *time.Time `json:"valid_until"`
	RateChange     *struct {
		From      float64   `json:"from"`
		To        float64   `json:"to"`
		Direction string    `json:"direction"`
		Observed  time.Time `json:"observed_at"`
	} `json:"rate_change"`
}

func (s remoteStatus) current(now time.Time) remoteStatus {
	if s.Until == nil || !now.Before(*s.Until) || s.Status != "ok" || s.Score == nil || *s.Score < 0 || *s.Score > 1 ||
		s.Policy == pelicanFinal && (*s.Score != 0 && *s.Score != 1 || (*s.Score == 1 && s.Pelican != "pass") || (*s.Score == 0 && s.Pelican != "alert")) {
		s.Score = nil
		if s.Status == "ok" {
			s.Status = "stale"
		}
	}
	if s.RateUntil == nil || !now.Before(*s.RateUntil) || s.Rate == nil || !validPercent(s.Rate, true) {
		s.Rate = nil
	}
	if s.RateChange != nil && s.RateChange.Observed.Before(now.Add(-24*time.Hour)) {
		s.RateChange = nil
	}
	return s
}

func (f *qualityFile) validateRemote() error {
	bad := errors.New("invalid_gateway_snapshot")
	if common.QualityLab || f.Schema != replaySchema || f.MonitorCohort || len(f.Bindings) > 0 || len(f.Events) > 0 || len(f.Remote) > 2048 {
		return bad
	}
	total := 0
	type identity struct {
		channel int
		model   string
	}
	periods := map[identity][]remoteQuality{}
	for i := range f.Remote {
		line := &f.Remote[i]
		if line.Channel <= 0 || !pools.ValidID(line.Revision) || line.Model == "" || len(line.Model) > 128 || line.From <= 0 || line.From > f.Synced ||
			line.Until != 0 && (line.Until <= line.From || line.Until > f.Synced) || (line.Until == 0) != (line.Latest != nil) {
			return bad
		}
		if s := line.Latest; s != nil && (s.Channel != line.Channel || s.Model != line.Model || len(s.Name) > 2048) {
			return bad
		}
		id := identity{line.Channel, line.Model}
		for _, old := range periods[id] {
			if (old.Until == 0 || old.Until > line.From) && (line.Until == 0 || line.Until > old.From) {
				return bad
			}
		}
		periods[id] = append(periods[id], *line)
		total += len(line.Events)
		if total > 200000 {
			return bad
		}
		seen := make(map[string]int, len(line.Events))
		for n, e := range line.Events {
			if i, duplicate := seen[e.ID]; duplicate {
				old := line.Events[i]
				old.Seen = e.Seen
				if poolHash(old) != poolHash(e) {
					return bad
				}
			} else {
				seen[e.ID] = n
			}
			if e.qualityBinding != (qualityBinding{}) || e.Observed < line.From || line.Until != 0 && e.Observed >= line.Until || e.Seen < e.Observed || e.Observed >= f.Synced ||
				(e.Available != 0 && e.Available < e.Observed) || !e.validReplayShape() || e.ID == "" || len(e.ID) > 256 {
				return bad
			}
		}
	}
	return nil
}

func (r *poolRuntime) readEvidence(ctx context.Context, now time.Time, v *poolView) (*qualityFile, string) {
	path := os.Getenv("QUALITY_REPLAY_PATH")
	if path == "" {
		if r.requireActive {
			return nil, "unconfigured"
		}
		return readQualityHistory(ctx, now, &r.replays.snapshot)
	}
	file, status := readQualityFile(ctx, now, &r.replays.replay, path, replaySchema)
	if r.requireActive && file != nil && !file.RemoteFeed {
		// An unscoped historical file cannot establish an owner-approved
		// pair, even if its JSON schema matches a dual-cycle replay.
		return nil, "unavailable"
	}
	if file == nil {
		// Keep the last immutable stream during an interrupted publication.
		// Absolute expiry is still enforced. No fallback to a legacy score.
		if prior := r.replays.replay.Load(); prior != nil && prior.RemoteFeed && path == prior.path && !common.QualityLab {
			file = prior
		} else {
			return nil, status
		}
	}
	if !file.RemoteFeed {
		return file, status
	}
	projected, err := r.mappedEvidence(file, v, now)
	if err != nil {
		return nil, "unavailable"
	}
	return projected, status
}

// The background refresh and a staged membership change must use the same
// independent quotes. Do not use a quote from a newer monitor publication.
func (r *poolRuntime) mappedEvidence(file *qualityFile, v *poolView, now time.Time) (*qualityFile, error) {
	projected, err := file.mapped(v, now.UnixMilli())
	if err != nil {
		return nil, err
	}
	if r.requireActive && file.Synced <= now.UnixMilli() {
		if rates := r.billing.Load(); rates != nil && rates.synced <= file.Synced {
			projected.directRates = rates.byBinding
		}
	}
	return projected, nil
}

// Build only identities authorized when the evidence became visible locally.
// Retrospective lab simulations may use upstream availability, live plans may
// never consume a backfill before first local receipt or a previous credential.
func (f *qualityFile) mapped(v *poolView, ms int64) (*qualityFile, error) {
	out := &qualityFile{Schema: replaySchema, Source: f.Source, Synced: f.Synced, Duplicates: f.Duplicates, strictTime: true, matureSamples: map[qualityBinding][]int64{}, latest: map[qualityBinding]remoteStatus{}}
	initial := map[qualityBinding]qualityProbe{}
	for _, stream := range f.Remote {
		linked := false
		for _, pid := range pools.IDs {
			cfg := v.Configs[pid]
			if cfg.Binding == nil {
				continue
			}
			for _, link := range cfg.QualityMappings {
				if link.Remote != stream.Channel || link.MonitorRevision() != stream.Revision || link.Actual != stream.Model || cfg.Binding.Generation != link.Generation {
					continue
				}
				start, stop := max(link.From, stream.From), link.Until
				if stream.Until > 0 && (stop == 0 || stream.Until < stop) {
					stop = stream.Until
				}
				if stop != 0 && start >= stop {
					continue
				}
				b := qualityBinding{Pool: pid, Channel: link.Channel, Account: link.Account, Model: link.Model, Actual: link.Actual, Revision: link.Revision, Generation: strconv.FormatInt(link.Generation, 10), From: start, Until: stop}
				if len(out.Bindings) >= 2048 {
					return nil, errors.New("too_many_bindings")
				}
				out.Bindings = append(out.Bindings, b)
				// This is an observed V7 link state, never a synthetic test. It
				// cannot cross a later replacement of either credential.
				if start == link.From && (link.InitialAlert || link.InitialReview) && start <= ms {
					initial[b] = qualityProbe{qualityBinding: b, ID: "link-" + strconv.FormatInt(link.Version, 10),
						Observed: start, Seen: start, Available: start, at: start, Status: "unknown",
						replayEvidence: replayEvidence{Scope: "state", Alert: common.GetPointer(link.InitialAlert), Review: common.GetPointer(link.InitialReview)}}
				}
				entry := v.Catalog[b.Channel]
				if stream.Latest != nil && b.contains(ms) && b.Revision == entry.Revision && b.Actual == entry.Actual(b.Model) && cfg.Allowed(b.Model, b.Channel, true) {
					current := stream.Latest.current(time.UnixMilli(ms))
					current.remoteRevision = stream.Revision
					if link.QualityOnlyRevision != "" {
						// Strip all pricing from this copy. The same stream can
						// independently serve its own key in a different pool.
						current.Rate, current.RateUntil, current.RateChange = nil, nil, nil
					}
					out.latest[b] = current
					linked = true
				}
				// The initial, owner-confirmed pair has an older, independently
				// timestamped observation record. Count only on-time receipts for
				// maturity. Never seed a score, streak, or past plan from them.
				seen := map[string]bool{}
				for _, e := range stream.Events {
					if link.QualityOnlyRevision == "" && link.Source == "owner_confirmed" && e.Observed < b.From && e.scored() &&
						!seen[e.ID] && max(e.Seen, e.Available) < min(e.UntilMS, b.From, ms) {
						seen[e.ID] = true
						out.matureSamples[b] = append(out.matureSamples[b], e.Observed)
					}
					if !b.contains(e.Observed) {
						continue
					}
					if e.FPTime != 0 && !b.contains(e.FPTime) {
						// v2 grades only the final Pelican. A fingerprint taken
						// before this binding cannot be attributed to its owner.
						if e.Scope != "both" || e.Policy != pelicanFinal {
							continue
						}
						e.Fingerprint, e.FPTime = nil, 0
					}
					e.qualityBinding = b
					if len(out.Events) >= 200000 {
						return nil, errors.New("too_many_events")
					}
					out.Events = append(out.Events, e)
				}
			}
		}
		if !linked && stream.Until == 0 {
			out.Unmapped++
		}
	}
	if err := out.index(ms); err != nil {
		return nil, err
	}
	for b, state := range initial {
		out.streams[b] = slices.Insert(out.streams[b], 0, state)
	}
	return out, nil
}

type mappingEdit struct {
	Channel        int    `json:"channel_id"`
	Revision       string `json:"credential_revision"`
	Model          string `json:"model"`
	Actual         string `json:"actual_model"`
	Remote         int    `json:"remote_channel_id"`
	RemoteRevision string `json:"remote_revision"`
	Unbind         bool   `json:"unbind"`
	Confirm        bool   `json:"confirm"`
	QualityOnly    bool   `json:"quality_only,omitempty"`
}

func (r *poolRuntime) changeMappings(tx *gorm.DB, v *poolView, cfg *pools.Config, raw []byte, actor int) error {
	var cmd struct {
		Base   *int64        `json:"base_version"`
		Reason string        `json:"reason"`
		Edits  []mappingEdit `json:"edits"`
	}
	if common.QualityLab || cfg.Binding == nil || strictQuality(raw, &cmd) != nil || len(cmd.Edits) == 0 || len(cmd.Edits) > 32 {
		return errors.New("invalid_mapping")
	}
	now := r.now()
	f := r.replays.replay.Load()
	type slot struct {
		ch    int
		model string
	}
	// Close the previous intervals first, so a single confirmed swap is
	// independent of edit order. A rejected batch leaves every link intact.
	work := *cfg
	work.QualityMappings = slices.Clone(cfg.QualityMappings)
	changed := map[slot]bool{}
	for _, e := range cmd.Edits {
		if e.QualityOnly && (e.Unbind || !e.Confirm) {
			return errors.New("confirmation_required")
		}
		k := slot{e.Channel, e.Model}
		if changed[k] || e.Channel <= 0 || e.Model == "" {
			return errors.New("ambiguous_mapping")
		}
		changed[k] = true
		found := false
		for i := range work.QualityMappings {
			old := &work.QualityMappings[i]
			if old.Channel == e.Channel && old.Model == e.Model && old.Until == 0 {
				if !e.Unbind && old.Revision == e.Revision && old.Remote == e.Remote && old.MonitorRevision() == e.RemoteRevision &&
					(old.QualityOnlyRevision != "") == e.QualityOnly &&
					old.Actual == e.Actual && old.Generation == cfg.Binding.Generation {
					return errors.New("mapping_unchanged")
				}
				if old.From >= now.UnixMilli() {
					return poolConflict("version_conflict", cfg.Version)
				}
				old.Until = now.UnixMilli()
				found = true
			}
		}
		if e.Unbind && !found {
			return errors.New("mapping_missing")
		}
	}
	checked := *v
	checked.Configs = maps.Clone(v.Configs)
	checked.Configs[cfg.ID] = work
	for _, e := range cmd.Edits {
		if e.Unbind {
			continue
		}
		ch := v.Catalog[e.Channel]
		policy := cfg.Policy(e.Model)
		if policy == nil || !ch.Enabled || !ch.Supported || ch.Multi || !slices.Contains(ch.Groups, cfg.Binding.Group) || !slices.Contains(ch.Models, e.Model) || ch.Actual(e.Model) != e.Actual || ch.Revision != e.Revision ||
			!slices.ContainsFunc(policy.Members, func(m pools.Member) bool { return m.ID == e.Channel && m.Revision == e.Revision }) {
			return poolConflict("credential_changed", cfg.Version)
		}
		if f == nil || !f.RemoteFeed || f.Synced < now.Add(-3*time.Minute).UnixMilli() {
			return poolConflict("monitor_revision", cfg.Version)
		}
		idx := slices.IndexFunc(f.Remote, func(line remoteQuality) bool {
			return line.Channel == e.Remote && line.Model == e.Actual && line.Revision == e.RemoteRevision && line.Until == 0
		})
		if idx == -1 || f.Remote[idx].Latest == nil {
			return poolConflict("monitor_revision", cfg.Version)
		}
		source := "operator"
		if !r.matchesStoredLink(tx, v, e.Channel, cfg.Binding.Group, e.Model, e.Actual) {
			return poolConflict("credential_changed", cfg.Version)
		}
		if !e.Confirm {
			anchor, group, verified := qualityLinkAnchor(&checked, e)
			if !verified || !r.matchesStoredLink(tx, v, anchor.Channel, group, anchor.Model, anchor.Actual) {
				return errors.New("confirmation_required")
			}
			source = "verified_pair"
		}
		for _, m := range work.QualityMappings {
			if m.Until == 0 && m.Model == e.Model && m.Remote == e.Remote && m.MonitorRevision() == e.RemoteRevision && m.Actual == e.Actual {
				return errors.New("ambiguous_mapping")
			}
		}
		if len(work.QualityMappings) >= 2048 {
			return errors.New("too_many_bindings")
		}
		observed := f.Remote[idx].Latest
		link := pools.QualityMapping{
			InitialAlert: observed.Alert || observed.Mode == "alert", InitialReview: observed.Mode == "review",
			Channel: e.Channel, Account: "V7-" + strconv.Itoa(e.Channel), Revision: e.Revision, Model: e.Model, Actual: e.Actual, Remote: e.Remote,
			RemoteRevision: e.RemoteRevision, Generation: cfg.Binding.Generation, Version: cfg.Version + 1, From: now.UnixMilli(), Source: source, Actor: actor}
		if e.QualityOnly {
			link.QualityOnlyRevision, link.RemoteRevision = e.RemoteRevision, ""
		}
		work.QualityMappings = append(work.QualityMappings, link)
	}
	cfg.QualityMappings = work.QualityMappings
	return nil
}

// The operator's original confirmation must still describe the same
// upstream, credential, protocol and actual model. A local alias can be
// recognized across pools, but derived links cannot bootstrap new trust.
func qualityLinkAnchor(v *poolView, e mappingEdit) (pools.QualityMapping, string, bool) {
	dest := v.Catalog[e.Channel]
	var anchor pools.QualityMapping
	var group string
	if !dest.Enabled || !dest.Supported || dest.Multi || e.Revision == "" || dest.Revision != e.Revision ||
		!slices.Contains(dest.Models, e.Model) || dest.Actual(e.Model) != e.Actual {
		return anchor, "", false
	}
	for _, id := range pools.IDs {
		cfg := v.Configs[id]
		for _, m := range cfg.QualityMappings {
			src := v.Catalog[m.Channel]
			if cfg.Binding == nil || m.Generation != cfg.Binding.Generation || m.Until != 0 || m.QualityOnlyRevision != "" ||
				(m.Source != "owner_confirmed" && m.Source != "operator") ||
				!src.Enabled || !src.Supported || src.Multi || src.Revision != m.Revision || m.Actual != e.Actual ||
				src.Actual(m.Model) != m.Actual || !cfg.Allowed(m.Model, m.Channel, true) ||
				!slices.Contains(src.Groups, cfg.Binding.Group) || !slices.Contains(src.Models, m.Model) {
				continue
			}
			if m.Channel != e.Channel && (v.equivalent[m.Channel] == "" || v.equivalent[m.Channel] != v.equivalent[e.Channel]) {
				continue
			}
			if m.Remote != e.Remote || m.RemoteRevision != e.RemoteRevision {
				return pools.QualityMapping{}, "", false
			}
			anchor, group = m, cfg.Binding.Group
		}
	}
	return anchor, group, anchor.Channel > 0
}

// Recheck both ends in the write transaction. Neither an old dropdown nor
// a delayed catalogue refresh may join a replacement credential to history.
func (r *poolRuntime) matchesStoredLink(tx *gorm.DB, v *poolView, id int, group, name, actual string) bool {
	return r.verifiedStoredChannel(tx, v, id, group, name, actual) != nil
}

func (r *poolRuntime) verifiedStoredChannel(tx *gorm.DB, v *poolView, id int, group, name, actual string) *model.Channel {
	var ch model.Channel
	if tx.Select("id", "key", "base_url", "type", "status", "channel_info", "group", "models", "model_mapping").Where("id = ?", id).Take(&ch).Error != nil ||
		ch.Status != common.ChannelStatusEnabled || ch.ChannelInfo.IsMultiKey || ch.Key == "" || !slices.Contains(ch.GetGroups(), group) ||
		!slices.Contains(ch.GetModels(), name) || r.pseudonym("credential", id, schedulerCredentialFingerprint(&ch)) != v.Markers[id] {
		return nil
	}
	if proof := v.equivalent[id]; proof != "" && (ch.BaseURL == nil || !strings.HasPrefix(*ch.BaseURL, "https://") ||
		r.pseudonym("equal-source-v1", ch.Type, schedulerCredentialFingerprint(&ch)) != proof) {
		return nil
	}
	mapping := map[string]string{}
	if raw := ch.GetModelMapping(); raw != "" && common.UnmarshalJsonStr(raw, &mapping) != nil {
		return nil
	}
	value := mapping[name]
	if value == "" {
		value = name
	}
	if value != actual {
		return nil
	}
	return &ch
}

// MonitorOnly describes a credential revision, never just a provider name.
// The roster gives no information about the owners in another pool.
type directoryStream struct {
	remoteQuality
	MonitorOnly bool `json:"monitor_only"`
}

// The API always exposes the actual monitored revision and an explicit
// scope. The storage distinction is only for safe backwards compatibility.
type directoryLink struct {
	pools.QualityMapping
	QualityOnly bool `json:"quality_only,omitempty"`
}

func (r *poolRuntime) qualityDirectory(v *poolView, cfg pools.Config) any {
	now := r.now()
	var synced int64
	streams := []directoryStream{}
	type identity struct {
		channel          int
		revision, actual string
	}
	linked := map[identity]bool{}
	for _, group := range v.Configs {
		if group.Binding == nil {
			continue
		}
		for _, m := range group.QualityMappings {
			ch := v.Catalog[m.Channel]
			if m.Generation == group.Binding.Generation && m.From <= now.UnixMilli() && (m.Until == 0 || m.Until > now.UnixMilli()) &&
				group.Policy(m.Model) != nil && group.Allowed(m.Model, m.Channel, true) && ch.ID == m.Channel &&
				ch.Revision == m.Revision && ch.Actual(m.Model) == m.Actual {
				linked[identity{m.Remote, m.MonitorRevision(), m.Actual}] = true
			}
		}
	}
	if f := r.replays.replay.Load(); f != nil && f.RemoteFeed {
		synced = f.Synced
		for _, s := range f.Remote {
			if s.Latest == nil {
				continue
			}
			current := s.Latest.current(now)
			s.Events = nil
			s.Latest = &current
			streams = append(streams, directoryStream{s, !linked[identity{s.Channel, s.Revision, s.Model}]})
		}
	}
	suggestions := []mappingEdit{}
	for model, mc := range cfg.Models {
		if mc.Current == nil {
			continue
		}
		for _, m := range mc.Current.Members {
			ch := v.Catalog[m.ID]
			for _, s := range streams {
				e := mappingEdit{Channel: m.ID, Revision: ch.Revision, Model: model, Actual: ch.Actual(model), Remote: s.Channel, RemoteRevision: s.Revision}
				if _, _, ok := qualityLinkAnchor(v, e); e.Actual == s.Model && ok {
					suggestions = append(suggestions, e)
				}
			}
		}
	}
	slices.SortFunc(suggestions, func(a, b mappingEdit) int {
		return cmp.Or(cmp.Compare(a.Model, b.Model), cmp.Compare(a.Channel, b.Channel))
	})
	var links []directoryLink
	for _, m := range cfg.QualityMappings {
		qualityOnly := m.QualityOnlyRevision != ""
		m.RemoteRevision, m.QualityOnlyRevision = m.MonitorRevision(), ""
		links = append(links, directoryLink{QualityMapping: m, QualityOnly: qualityOnly})
	}
	return map[string]any{"version": cfg.Version, "synced_ms": synced, "fresh": synced >= now.Add(-3*time.Minute).UnixMilli(), "streams": streams, "links": links, "suggestions": suggestions}
}

func (e qualityProbe) windowDeadline() int64 {
	end := e.UntilMS + 45*60_000
	boundary := monitoringBoundary(e.Observed)
	if monitoringOpen(e.Observed) && boundary <= end || !monitoringOpen(e.Observed) {
		if monitoringOpen(e.Observed) {
			boundary = monitoringBoundary(boundary)
		}
		end = boundary + 45*60_000
	}
	return end
}

// Long-window Q is a statistic of independent, valid-at-receipt observations,
// never a reuse of H or the count of times a summary happened to be fetched.
// Expiry always clears the instantaneous score. A separate, labeled rolling
// statistic can carry a healthy account through the night, or a missed cycle,
// only while independent pricing remains valid. Never infer the rate.
func (d *poolData) applyGatewayEvidence(l *pools.Lane, cfg pools.Config, model string, rateMode bool, settings pools.Settings) {
	f := d.quality
	if f == nil && d.licensed != nil && cfg.Binding != nil && slices.ContainsFunc(cfg.QualityMappings, func(m pools.QualityMapping) bool {
		return m.Until == 0 && m.Generation == cfg.Binding.Generation && m.Channel == l.ID &&
			m.Model == model && m.Actual == l.Actual && m.Revision == l.Revision
	}) {
		// Only a cold start without even the last on-disk snapshot reaches
		// this branch. Never let a manual grade silently clear an unknown
		// hold on a linked credential. Other lanes retain their own inputs.
		l.Q, l.Quality, l.QualitySource, l.QualityUntil = nil, "unknown", "", 0
		return
	}
	if f == nil || f.Schema != replaySchema || cfg.Binding == nil {
		return
	}
	now := d.now.UnixMilli()
	for _, b := range f.Bindings {
		if b.Pool != cfg.ID || b.Model != model || !b.matches(*l) || !b.contains(now) || b.Generation != strconv.FormatInt(cfg.Binding.Generation, 10) {
			continue
		}
		status, live := f.latest[b]
		if rateMode && live && status.Rate != nil && status.RateUntil != nil && status.RateUntil.After(d.now) && l.CostStatus != "manual_rate" && l.CostStatus != "native_manual" {
			l.Cost = common.GetPointer(int64(math.Ceil(*status.Rate*1e6 - 1e-8)))
			l.CostStatus = "dmit_key_rate"
			l.CostUntil = status.RateUntil.Unix()
		}
		if q, ok := f.directRates[status.billingKey(b)].quoteAt(d.now); ok && rateMode && live && status.acceptsSupplierRate() && l.Cost == nil &&
			(status.RateUntil == nil || !status.RateUntil.After(d.now)) {
			l.Cost, l.CostUntil, l.CostStatus = common.GetPointer(q.micros), q.expires, "supplier_api"
		}
		if rateMode && live && l.Cost == nil && status.RateUntil != nil && !status.RateUntil.After(d.now) {
			l.CostStatus = "expired"
		}
		if l.QualitySource == "manual" || l.Bad || l.Quality == "once" {
			return
		}
		if f.strictTime && !live {
			return
		}
		var sum, count int
		var latest *qualityProbe
		start := d.now.Add(-time.Duration(settings.QualityDays) * 24 * time.Hour).UnixMilli()
		for i := range f.streams[b] {
			e := &f.streams[b][i]
			if e.at > now {
				break
			}
			if e.Observed < start || e.Scope != "both" {
				continue
			}
			if latest == nil || e.Observed >= latest.Observed {
				latest = e
			}
			if latest == e && e.scored() && e.at < e.UntilMS {
				count++
				sum += *e.X
			}
		}
		if count == 0 || latest == nil || !latest.scored() || latest.at >= latest.UntilMS || latest.Observed/1000 < l.LastQuality {
			return
		}
		until := latest.Observed/1000 + int64(settings.FreshHours)*3600
		source := "dmit_dual"
		if live && (status.Score == nil || latest.UntilMS <= now) {
			// No backfill of today's current result. Only a completed, healthy
			// historical window with the same identity is eligible. Even this
			// fallback requires a fresh price, a known last verdict and no hold.
			if !f.strictTime || status.Alert || status.Mode != "normal" ||
				status.Status != "stale" || status.Probe != latest.ID || count < 2 ||
				*latest.X != 100 || latest.UntilMS > now || l.Cost == nil || l.CostUntil <= d.now.Unix() {
				return
			}
			source = "dmit_window"
			// A normal 7-hour break plus the first staggered cycle. During
			// monitoring hours tolerate only one missing dual cycle.
			end := latest.windowDeadline()
			until = min(until, end/1000)
		} else {
			until = min(until, latest.UntilMS/1000)
			if live {
				if status.Probe != latest.ID || status.Until == nil || math.Abs(*status.Score*100-float64(*latest.X)) > 1e-6 {
					return
				}
				until = min(until, status.Until.Unix())
			}
		}
		if until <= d.now.Unix() {
			return
		}
		l.Q = common.GetPointer(float64(sum) / float64(count))
		l.MaturityN = count
		for _, stamp := range f.matureSamples[b] {
			if stamp >= start {
				l.MaturityN++
			}
		}
		l.QualityN, l.QualitySource, l.New, l.LastQuality = count, source, l.MaturityN < settings.MinQuality, latest.Observed/1000
		l.Quality, l.QualityUntil = "normal", until
		// Delivery count proves reliability, not that an upstream reports
		// cache counters. Retain the same lower bound when a mature lane
		// still has no measured cache pair. Never fill l.Cache with zero.
		if l.Cache == nil && l.Cost != nil && live && f.strictTime {
			l.CacheSource = pools.ColdCache
		}
		return
	}
}

// researchCohort lives only in the replay caller. It never enters the
// production index or joins to requests. Reconstructed history uses source
// availability, whereas mapped decisions use the later local receipt time.
func (f *qualityFile) researchCohort(ms int64) (*qualityFile, error) {
	if f == nil || !f.RemoteFeed {
		return nil, errors.New("monitor_unavailable")
	}
	out := &qualityFile{Schema: replaySchema, Source: f.Source, Synced: f.Synced, Duplicates: f.Duplicates, MonitorCohort: true, research: true}
	for i, s := range f.Remote {
		b := qualityBinding{Pool: "monitor", Channel: 1000000000 + i, Account: "DMIT-" + strconv.Itoa(s.Channel), Model: s.Model, Actual: s.Model, Revision: poolHash("study", s.Channel, s.Revision, s.From)[:24], Generation: "1", From: s.From, Until: s.Until}
		out.Bindings = append(out.Bindings, b)
		for _, e := range s.Events {
			e.qualityBinding = b
			out.Events = append(out.Events, e)
		}
	}
	return out, out.index(ms)
}

// The existing DMIT collector is the sole writer. Watch its atomic rename
// from a background worker, without reading the old SUB or score adapters.
// The minute planning tick is also a retry when the feed is interrupted.
func (r *poolRuntime) watchGatewayFeed(ctx context.Context) {
	path := os.Getenv("QUALITY_REPLAY_PATH")
	if path == "" {
		return
	}
	ticker := time.NewTicker(5 * time.Second)
	defer ticker.Stop()
	var last os.FileInfo
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			if !r.leader() {
				continue
			}
			info, err := os.Lstat(path)
			if err != nil || !info.Mode().IsRegular() || last != nil && os.SameFile(last, info) && info.ModTime().Equal(last.ModTime()) && info.Size() == last.Size() {
				continue
			}
			last = info
			r.signal()
		}
	}
}
