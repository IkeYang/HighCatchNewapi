package service

import (
	"context"
	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/model"
	scheduler "github.com/QuantumNous/new-api/pkg/channel_scheduler"
	"github.com/QuantumNous/new-api/pkg/channel_scheduler/pools"
	"github.com/QuantumNous/new-api/setting/ratio_setting"
	"gorm.io/gorm"
	"math"
	"os"
	"slices"
	"time"
)

// Only compact, credential-scoped aggregates enter a plan. The request path
// never waits for a provider, SUB, files, or a full plan calculation.
type inputIdentity struct {
	Channel          int
	Revision, Actual string
}
type accountIdentity struct {
	Channel  int
	Revision string
}
type qualityScore struct {
	// Account-level aggregates are for display only. Route by verified actual model.
	ByModel  map[string]qualityScore `json:"-"`
	Channel  int                     `json:"channel_id"`
	Revision string                  `json:"credential_revision"`
	Actual   string                  `json:"actual_model"`
	Score    *float64                `json:"q_pct"`
	Count    int                     `json:"sample_count"`
	Models   int                     `json:"model_count"`
	Observed int64                   `json:"observed_at"`
	Until    int64                   `json:"valid_until"`
}
type accountMeasurement struct {
	Reference *pools.CacheReference `json:"-"`
	CachePct  *float64              `json:"cache_pct"`
	Models    int                   `json:"model_count"`
}
type measuredInputs struct {
	CacheLinks   map[int]subCacheLink
	ReceivedMS   int64
	GroupRate    *float64
	AsOf         int64
	ByChannel    map[inputIdentity]map[string]sourceSample
	AccountCache map[accountIdentity]accountMeasurement
}
type automaticInputs struct {
	Groups      map[string]measuredInputs
	Scores      map[accountIdentity]qualityScore
	QualityAsOf int64
	Signal      string
}
type operatingInputs struct {
	manual      operationConfig
	available   map[int]map[string]bool
	group       measuredInputs
	scores      map[accountIdentity]qualityScore
	qualityAsOf int64
}

func qualitySnapshot(now time.Time, catalog map[int]pools.CatalogEntry) (map[accountIdentity]qualityScore, int64) {
	path := os.Getenv("HC_V7_QUALITY_PATH")
	if path == "" {
		return nil, 0
	}
	info, err := os.Stat(path)
	if err != nil || !info.Mode().IsRegular() || info.Size() > 2<<20 {
		return nil, 0
	}
	data, err := os.ReadFile(path)
	var file struct {
		Schema int            `json:"schema_version"`
		Source string         `json:"source"`
		Stamp  int64          `json:"generated_at"`
		Rows   []qualityScore `json:"channels"`
	}
	if err != nil || common.Unmarshal(data, &file) != nil || file.Schema != 1 || file.Source != "quality_api" || len(file.Rows) > 2048 || file.Stamp <= 0 || file.Stamp > now.Unix()+30 || file.Stamp < now.Unix()-86400 {
		return nil, 0
	}
	type scoreAggregate struct {
		byModel map[string]qualityScore
		total   float64
		count   int
		models  int
		oldest  int64
		until   int64
	}
	aggregates := make(map[accountIdentity]scoreAggregate, len(file.Rows))
	seen := make(map[inputIdentity]struct{}, len(file.Rows))
	for _, q := range file.Rows {
		key := inputIdentity{q.Channel, q.Revision, q.Actual}
		if _, ok := seen[key]; ok || q.Channel <= 0 || !pools.ValidID(q.Revision) || q.Actual == "" || len(q.Actual) > 128 || q.Count < 1 || q.Count > 100000000 || q.Score == nil || !validPercent(q.Score, false) || q.Observed > file.Stamp+30 || q.Until <= q.Observed || q.Until > q.Observed+86400 {
			return nil, 0
		}
		seen[key] = struct{}{}
		if q.Until <= now.Unix() || q.Observed < now.Add(-6*time.Hour).Unix() || q.Observed > now.Unix() {
			continue
		}
		if catalog != nil {
			channel, ok := catalog[q.Channel]
			if !ok || channel.Revision != q.Revision || !channel.Enabled || !channel.Supported || channel.Multi || !slices.ContainsFunc(channel.Models, func(name string) bool { return channel.Actual(name) == q.Actual }) {
				continue
			}
		}
		account := accountIdentity{Channel: q.Channel, Revision: q.Revision}
		aggregate := aggregates[account]
		if aggregate.models == 0 || q.Until < aggregate.until {
			aggregate.until = q.Until
		}
		if aggregate.models == 0 || q.Observed < aggregate.oldest {
			aggregate.oldest = q.Observed
		}
		if aggregate.byModel == nil {
			aggregate.byModel = map[string]qualityScore{}
		}
		aggregate.byModel[q.Actual] = q
		aggregate.total += *q.Score
		if aggregate.models == 0 || q.Count < aggregate.count {
			aggregate.count = q.Count
		}
		aggregate.models++
		aggregates[account] = aggregate
	}
	values := make(map[accountIdentity]qualityScore, len(aggregates))
	for account, aggregate := range aggregates {
		if aggregate.models == 0 {
			continue
		}
		average := aggregate.total / float64(aggregate.models)
		values[account] = qualityScore{ByModel: aggregate.byModel, Channel: account.Channel, Revision: account.Revision, Score: &average, Count: aggregate.count, Models: aggregate.models, Observed: aggregate.oldest, Until: aggregate.until}
	}
	return values, file.Stamp
}

func accountCacheAverage(samples []sourceCacheSample, mapping map[string]string, channel pools.CatalogEntry) (accountMeasurement, bool) {
	var tokens, cached int64
	models := make(map[string]struct{}, len(samples))
	for _, sample := range samples {
		if sample.Model == "" || sample.Actual == "" || sample.Tokens <= 0 || sample.Tokens > 1e15 || sample.Cached < 0 || sample.Cached > sample.Tokens || mapping[sample.Model] != sample.Actual || channel.Actual(sample.Model) != sample.Actual || !slices.Contains(channel.Models, sample.Model) {
			continue
		}
		if _, duplicate := models[sample.Model]; duplicate {
			continue
		}
		models[sample.Model] = struct{}{}
		tokens += sample.Tokens
		cached += sample.Cached
	}
	if len(models) == 0 || tokens <= 0 {
		return accountMeasurement{}, false
	}
	return accountMeasurement{CachePct: pct(cached, tokens), Models: len(models)}, true
}

func (r *poolRuntime) gatherUsage(ctx context.Context, v *poolView, cfg pools.Config) (measuredInputs, bool) {
	if checkSourceScope(cfg) != nil || r.sources.read == nil {
		return measuredInputs{}, false
	}
	data, err := r.sourceRows(ctx, cfg, nil)
	if err != nil {
		return measuredInputs{}, false
	}
	local, err := sourceAccounts(r.db.WithContext(ctx), data, false)
	if err != nil {
		return measuredInputs{}, false
	}
	out := measuredInputs{AsOf: data.AsOf, ByChannel: map[inputIdentity]map[string]sourceSample{}, AccountCache: map[accountIdentity]accountMeasurement{}}
	if validPercent(data.GroupRate, true) {
		out.GroupRate = data.GroupRate
	}
	for _, s := range data.Accounts {
		cid := local[s.ID].Id
		ch := v.Catalog[cid]
		if !s.safe() || cid <= 0 || ch.Revision == "" || !ch.Enabled || !ch.Supported || ch.Multi || !slices.Contains(ch.Groups, cfg.Binding.Group) || v.Markers[cid] != r.pseudonym("credential", cid, s.Fingerprint) {
			continue
		}
		for _, row := range s.Samples {
			if row.Delivered < 1 || row.Delivered > 160 || row.Tokens <= 0 || row.Tokens > 1e15 || row.Cached < 0 || row.Cached > row.Tokens || s.Mapping[row.Model] != row.Actual || ch.Actual(row.Model) != row.Actual || !slices.Contains(ch.Models, row.Model) {
				continue
			}
			id := inputIdentity{cid, ch.Revision, row.Actual}
			if out.ByChannel[id] == nil {
				out.ByChannel[id] = map[string]sourceSample{}
			}
			out.ByChannel[id][row.Model] = row
		}
		if cache, ok := accountCacheAverage(s.CacheSamples, s.Mapping, ch); ok {
			out.AccountCache[accountIdentity{Channel: cid, Revision: ch.Revision}] = cache
		}
	}
	return out, true
}

func (r *poolRuntime) automaticLoop(ctx context.Context) {
	tick := time.NewTicker(15 * time.Second)
	defer tick.Stop()
	var next time.Time
	var prices string
	var controlVersion int64 = -1
	for {
		now := r.now()
		if r.leader() {
			v := r.view.Load()
			last := r.inputs.Load()
			fresh := &automaticInputs{Groups: map[string]measuredInputs{}}
			if last != nil {
				for id, g := range last.Groups {
					if g.AsOf+900 > now.Unix() {
						fresh.Groups[id] = g
					}
				}
			}
			control, controlErr := readQualityControl(r.db)
			manual := false
			if controlErr == nil && control.RequestID != "" && now.Unix()-control.RequestedAt >= 0 && now.Unix()-control.RequestedAt < 90 {
				status, statusErr := readQualityStatus()
				manual = statusErr == nil && status.LastRequest == control.RequestID
			}
			if controlErr == nil && (manual || control.Enabled && (!now.Before(next) || control.Version != controlVersion)) {
				for _, id := range pools.IDs {
					if ctx.Err() != nil {
						return
					}
					if feed, ok := r.gatherUsage(ctx, v, v.Configs[id]); ok {
						fresh.Groups[id] = feed
					}
				}
				next = now.Add(time.Duration(control.IntervalMinutes) * time.Minute)
			}
			if controlErr == nil {
				controlVersion = control.Version
			}
			fresh.Scores, fresh.QualityAsOf = qualitySnapshot(r.now(), v.Catalog)
			// No secret markers, mutable scheduler metrics, request IDs or float
			// counters are used for change detection.
			type rate struct {
				ID     int
				Stamp  int64
				Source string
				Amount *float64
			}
			var current []rate
			for _, ch := range poolNativeState().Channels {
				current = append(current, rate{ch.ID, ch.RateFreshUntil, ch.RateSource, ch.Rate})
			}
			slices.SortFunc(current, func(a, b rate) int { return a.ID - b.ID })
			digest := poolHash(current, ratio_setting.GetGroupRatioCopy())
			stamps := []int64{fresh.QualityAsOf, int64(len(fresh.Scores))}
			for _, id := range pools.IDs {
				stamps = append(stamps, fresh.Groups[id].AsOf)
			}
			fresh.Signal = poolHash(stamps)
			r.inputs.Store(fresh)
			if last == nil || fresh.Signal != last.Signal || digest != prices {
				prices = digest
				r.signal()
			}
		}
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
		}
	}
}

func (r *poolRuntime) loadInputs(tx *gorm.DB, cfg pools.Config) (*operatingInputs, error) {
	if !r.operational || checkSourceScope(cfg) != nil {
		return nil, nil
	}
	op, err := loadOperationConfig(tx, cfg)
	if err != nil {
		return nil, err
	}
	info := &operatingInputs{manual: op, available: map[int]map[string]bool{}}
	if inputs := r.inputs.Load(); inputs != nil {
		info.group = inputs.Groups[cfg.ID]
		info.scores = inputs.Scores
		info.qualityAsOf = inputs.QualityAsOf
	}
	var abilities []model.Ability
	if err := tx.Select("group", "model", "channel_id").Where("enabled = ?", true).Where(&model.Ability{Group: cfg.Binding.Group}).Find(&abilities).Error; err != nil {
		return nil, err
	}
	for _, a := range abilities {
		if info.available[a.ChannelId] == nil {
			info.available[a.ChannelId] = map[string]bool{}
		}
		info.available[a.ChannelId][a.Model] = true
	}
	return info, nil
}

func (o *operatingInputs) income(group string, now int64) (*float64, string, int64) {
	if o.manual.SubRate != nil {
		return o.manual.SubRate, "manual", 0
	}
	if o.group.GroupRate != nil && o.group.AsOf+900 > now {
		return o.group.GroupRate, "sub", o.group.AsOf + 900
	}
	if rate, ok := ratio_setting.GetGroupRatioCopy()[group]; ok && rate > 0 && rate <= 100 {
		return &rate, "configured", 0
	}
	return nil, "unavailable", 0
}

// SUB bills in credit units. The confirmed conversion is FIVE SUB units
// per comparable rate unit. It only affects planning, never the customer bill.
func (o *operatingInputs) price(s *pools.Snapshot, cfg pools.Config, now int64) {
	if o == nil || s.Revenue != nil || cfg.Binding == nil {
		return
	}
	rate, source, until := o.income(cfg.Binding.Group, now)
	if rate == nil {
		return
	}
	s.PricingBasis, s.RevenueSource = rateUnit, source
	s.Scale = 1_000_000
	s.Revenue = common.GetPointer(int64(math.Floor(*rate*200000 + 1e-8)))
	if until > 0 {
		s.RevenueUntil = until
		s.ValidUntil = min(s.ValidUntil, until)
	}
}

func knownRate(ch scheduler.ChannelView, now int64) (*float64, string, int64) {
	if ch.Rate == nil || !validPercent(ch.Rate, true) {
		return nil, "unavailable", 0
	}
	if ch.RateSource == "manual" {
		return ch.Rate, "native_manual", 0
	}
	if ch.RateFreshUntil <= now {
		return nil, "expired", 0
	}
	switch ch.RateSource {
	case "api", "upstream_api":
		return ch.Rate, "supplier_api", ch.RateFreshUntil
	case "approved_fallback":
		return ch.Rate, "approved_fallback", ch.RateFreshUntil
	case "verified_export_and_bill_fallback":
		return ch.Rate, "verified_rate", ch.RateFreshUntil
	}
	return nil, "unavailable", 0
}

func (o *operatingInputs) apply(l *pools.Lane, policy pools.Policy, rateMode bool, native scheduler.Snapshot, now time.Time, settings pools.Settings) {
	if o == nil {
		return
	}
	id := accountIdentity{Channel: l.ID, Revision: l.Revision}
	at := now.Unix()
	m := o.manual.effective(policy.Model, l.Member, l.Actual)
	end := now.Truncate(time.Duration(settings.TTL) * time.Minute).Add(2 * time.Duration(settings.TTL) * time.Minute).Unix()
	if rateMode {
		// A settled monetary cost is comparable only with a matching monetary
		// revenue snapshot. Never mix a rate estimate with an invoice in this plan.
		l.Cost, l.Bound, l.CostStatus, l.CostUntil = nil, nil, "unknown", 0
		cost := m.Cost
		source, until := "manual_rate", int64(0)
		if cost == nil {
			for _, ch := range native.Channels {
				if ch.ID == l.ID {
					cost, source, until = knownRate(ch, at)
					break
				}
			}
		}
		if cost != nil {
			l.Cost = common.GetPointer(int64(math.Ceil(*cost*1e6 - 1e-8)))
			l.CostStatus = source
			l.CostUntil = end
			if until > 0 {
				l.CostUntil = until
			}
		}
	}
	if l.Q != nil {
		l.QualitySource = "quality_events"
	}
	if q, ok := o.scores[id].ByModel[l.Actual]; ok && q.Observed <= at && q.Until > at && q.Observed+int64(settings.FreshHours)*3600 > at && q.Observed >= l.LastQuality && !l.Bad && l.Quality != "once" {
		l.Q, l.QualityN, l.QualitySource, l.New, l.LastQuality = q.Score, q.Count, "quality_api", q.Count < settings.MinQuality, q.Observed
		l.QualityUntil = min(q.Until, q.Observed+int64(settings.FreshHours)*3600)
		l.Quality = "normal"
	}
	if m.Q != nil {
		// This is an explicit operator grade, not 30 invented API samples.
		// A live degraded-series hold is still enforced below.
		l.Q, l.QualitySource, l.New, l.QualityUntil = m.Q, "manual", false, end
		l.LastQuality, l.QualityN = m.Stamp, 0
		if l.Quality == "unknown" {
			l.Quality = "normal"
		}
	}
	if l.Cache != nil {
		l.CacheSource = "observed"
	}
	if o.group.ReceivedMS > 0 && o.group.ReceivedMS <= now.UnixMilli() && o.group.AsOf+subCacheTTL > at {
		link, ok := o.group.CacheLinks[l.ID]
		switch {
		case !ok:
			l.SubCacheStatus = "outside_scope"
		case link.Revision != l.Revision || link.State == "changed":
			l.SubCacheStatus = "changed"
		case link.State == "unavailable":
			l.SubCacheStatus = "unavailable"
		default:
			l.SubCacheStatus = "empty"
		}
		ref := o.group.AccountCache[id].Reference
		if ref != nil && ref.AsOf <= at && at < ref.Until && l.SubCacheStatus == "empty" {
			l.SubCacheStatus = "matched"
			l.SubCache = ref
			// The authorized site-wide hour is the automatic planning value.
			// Local observations stay in V7 reporting and are the fallback
			// when this account has no fresh verified reference.
			l.Cache, l.CacheSource, l.CacheUntil = &ref.Percent, pools.SubSiteCacheSource, ref.Until
		}
	}
	if l.Cache == nil && o.group.ReceivedMS == 0 && o.group.AsOf+900 > at {
		if cache, ok := o.group.AccountCache[id]; ok && cache.CachePct != nil {
			l.Cache = cache.CachePct
			l.CacheSource, l.CacheUntil = pools.SubCacheSource, o.group.AsOf+900
		}
	}
	if m.Cache != nil {
		l.Cache, l.CacheSource, l.CacheUntil = m.Cache, "manual", 0
	}
}
