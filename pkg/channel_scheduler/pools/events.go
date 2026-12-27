package pools

import (
	"cmp"
	"errors"
	"math"
	"slices"
	"strings"
	"time"
)

const (
	QualityEvents = "quality-events"
	Costs         = "cost-snapshots"
	Revenue       = "revenue-snapshots"
	Rollups       = "sub-rollups"
	Settlements   = "settlements"
)

var Feeds = []string{QualityEvents, Costs, Revenue, Rollups, Settlements}

type Batch struct {
	Producer string  `json:"producer"`
	Events   []Event `json:"events"`
}

// Only typed fields can enter the analysis store. Optional amounts are
// pointers: an explicit free delivery is not an absent revenue estimate.
type Event struct {
	Schema      int        `json:"schema_version"`
	EventID     string     `json:"event_id"`
	Observed    time.Time  `json:"observed_at"`
	Until       *time.Time `json:"valid_until,omitempty"`
	Version     int64      `json:"revision,omitempty"`
	Pool        string     `json:"pool_id,omitempty"`
	GroupID     int64      `json:"sub_group_id,omitempty"`
	Channel     int        `json:"channel_id,omitempty"`
	Revision    string     `json:"credential_revision,omitempty"`
	Actual      string     `json:"actual_model,omitempty"`
	Model       string     `json:"model,omitempty"`
	Currency    string     `json:"currency"`
	Tariff      string     `json:"tariff_id,omitempty"`
	Unit        string     `json:"unit_id,omitempty"`
	Evidence    string     `json:"evidence,omitempty"`
	Cost        *int64     `json:"unit_cost_micros,omitempty"`
	Upper       *int64     `json:"upper_bound_micros,omitempty"`
	Discount    bool       `json:"includes_cache_discount,omitempty"`
	Failures    bool       `json:"includes_failure_fees,omitempty"`
	Samples     int64      `json:"sample_units,omitempty"`
	Price       *int64     `json:"net_revenue_per_unit_micros,omitempty"`
	Round       string     `json:"round_id,omitempty"`
	Job         string     `json:"job_id,omitempty"`
	Reservation string     `json:"reservation_id,omitempty"`
	TestSet     string     `json:"test_set_version,omitempty"`
	Verdict     string     `json:"verdict,omitempty"`
	Valid       bool       `json:"valid,omitempty"`
	Historical  bool       `json:"historical,omitempty"`
	Scope       string     `json:"scope,omitempty"`
	Bucket      *time.Time `json:"bucket_start,omitempty"`
	BucketEnd   *time.Time `json:"bucket_end,omitempty"`
	Complete    bool       `json:"complete,omitempty"`
	Disjoint    bool       `json:"verified_disjoint,omitempty"`
	Accepted    int64      `json:"accepted,omitempty"`
	Delivered   int64      `json:"delivered,omitempty"`
	Input       int64      `json:"input_tokens,omitempty"`
	Cached      int64      `json:"cache_read_tokens,omitempty"`
	Net         *int64     `json:"net_revenue_micros,omitempty"`
	Direct      *int64     `json:"direct_paid_micros,omitempty"`
	Line        string     `json:"billing_line_id,omitempty"`
	Original    string     `json:"original_line_id,omitempty"`
	Dispatch    string     `json:"dispatch_id,omitempty"`
	Category    string     `json:"category,omitempty"`
	Direction   string     `json:"direction,omitempty"`
	Paid        *int64     `json:"paid_micros,omitempty"`
}

func (e Event) Validate(kind, currency string) error {
	if e.Schema != 1 || !ValidID(e.EventID) || e.Observed.IsZero() || e.Observed.Unix() < 0 || e.Currency != currency || !ValidCurrency(e.Currency) {
		return errors.New("invalid_envelope")
	}
	for _, s := range []string{e.Round, e.Job, e.Reservation, e.TestSet, e.Line, e.Original, e.Dispatch, e.Revision, e.Unit, e.Tariff, e.Evidence} {
		if s != "" && (!ValidID(s) || strings.HasPrefix(strings.ToLower(s), "sk-")) {
			return errors.New("invalid_identifier")
		}
	}
	for _, n := range []*int64{e.Cost, e.Upper, e.Price, e.Net, e.Direct, e.Paid} {
		if n != nil && (*n < 0 || *n > MaxMoney) {
			return errors.New("invalid_amount")
		}
	}
	for _, n := range []int64{e.Version, e.GroupID, e.Samples, e.Accepted, e.Delivered, e.Input, e.Cached} {
		if n < 0 || n > MaxMoney {
			return errors.New("invalid_quantity")
		}
	}
	if e.Pool != "" && !ValidPool(e.Pool) || len(e.Revision) > 40 || len(e.Model) > 128 || len(e.Actual) > 128 || len(e.TestSet) > 96 || strings.ContainsAny(e.Model+e.Actual, "\r\n\x00") {
		return errors.New("invalid_scope")
	}
	if kind != QualityEvents && e.Version < 1 {
		return errors.New("revision_required")
	}
	if kind == Costs || kind == QualityEvents || kind == Settlements && e.Category != "probe" && e.Category != "refund" {
		if e.Channel <= 0 || e.Revision == "" || e.Actual == "" {
			return errors.New("credential_required")
		}
	}
	if kind == Costs || kind == Revenue {
		if e.Until == nil || !e.Until.After(e.Observed) || e.Unit == "" || e.Evidence == "" {
			return errors.New("interval_required")
		}
	}
	switch kind {
	case Costs:
		if e.Cost == nil || !e.Discount || !e.Failures || e.Samples < 1 || e.Evidence != "settled" && (e.Evidence != "verified_bound" || e.Upper == nil || *e.Upper < *e.Cost) {
			return errors.New("invalid_cost_basis")
		}
	case Revenue:
		if e.Price == nil || e.Model == "" || !ValidPool(e.Pool) || e.Tariff == "" || !slices.Contains([]string{"approved_floor", "settled", "approved_tariff"}, e.Evidence) {
			return errors.New("invalid_revenue_basis")
		}
	case Rollups:
		if !ValidPool(e.Pool) || e.GroupID <= 0 || e.Model == "" || e.Bucket == nil || !e.Bucket.Equal(e.Bucket.Truncate(time.Minute)) || e.Bucket.After(e.Observed) || e.Scope != "final_all" && e.Scope != "direct_only" || e.Delivered > e.Accepted || e.Cached > e.Input {
			return errors.New("invalid_rollup")
		}
	case QualityEvents:
		if e.Round == "" || e.TestSet == "" || !slices.Contains([]string{"pass", "degraded", "invalid", "technical_error"}, e.Verdict) {
			return errors.New("invalid_quality_event")
		}
		if !e.Historical && (e.Job == "" || e.Reservation == "") && (e.Paid == nil || *e.Paid > 0) {
			return errors.New("reservation_required")
		}
		if !e.Historical && (e.Job == "") != (e.Reservation == "") {
			return errors.New("invalid_reservation")
		}
	case Settlements:
		if e.Paid == nil || e.Line == "" || !slices.Contains([]string{"business_success", "business_failure", "probe", "refund"}, e.Category) {
			return errors.New("invalid_billing_line")
		}
		if e.Category == "refund" {
			if e.Direction != "credit" || e.Original == "" || e.Original == e.Line {
				return errors.New("refund_reference_required")
			}
		} else if e.Direction != "debit" {
			return errors.New("invalid_direction")
		}
		if e.Category == "probe" && e.Reservation == "" {
			return errors.New("reservation_required")
		}
		if e.Scope != "attempt" && e.Scope != "bucket" {
			return errors.New("invalid_scope")
		}
		if e.Scope == "attempt" && e.Dispatch == "" && e.Category != "probe" && e.Category != "refund" {
			return errors.New("dispatch_required")
		}
		if e.Scope == "bucket" && (e.Bucket == nil || e.BucketEnd == nil || !e.BucketEnd.After(*e.Bucket)) {
			return errors.New("invalid_bucket")
		}
	default:
		return errors.New("unknown_feed")
	}
	return nil
}

// Business keys deliberately exclude producer and event ID: mirrored copies
// of one settlement/round must not become two fees or two pieces of evidence.
func (e Event) BusinessKey(kind string) []any {
	switch kind {
	case Costs:
		return []any{kind, e.Channel, e.Revision, e.Actual, e.Unit, e.Currency}
	case Revenue:
		return []any{kind, e.Pool, e.Model, e.Tariff, e.Unit, e.Currency}
	case QualityEvents:
		return []any{kind, e.Channel, e.Revision, e.Actual, e.Round}
	case Rollups:
		return []any{kind, e.Pool, e.GroupID, e.Model, e.Bucket.Unix()}
	case Settlements:
		return []any{kind, e.Line}
	}
	return nil
}

type Quality struct {
	Percent  *float64 `json:"q_pct"`
	State    string   `json:"state"`
	Count    int      `json:"count"`
	New      bool     `json:"new"`
	Bad      bool     `json:"bad"`
	Last     int64    `json:"last"`
	Until    int64    `json:"fresh_until"`
	Hold     int64    `json:"hold_until"`
	PassSets int      `json:"pass_sets"`
	Round    string   `json:"round_id"`
	Set      string   `json:"test_set_version"`
}

// EvaluateQuality is ordered by observed time. Invalid rounds do not break a
// run, start a hold, count as evidence or change the technical health state.
func EvaluateQuality(rows []Event, settings Settings, now time.Time) Quality {
	q := Quality{State: "unknown", New: true}
	sorted := slices.Clone(rows)
	slices.SortFunc(sorted, func(a, b Event) int { return cmp.Or(a.Observed.Compare(b.Observed), cmp.Compare(a.Round, b.Round)) })
	start := now.AddDate(0, 0, -settings.QualityDays)
	seen, passed := map[string]bool{}, map[string]bool{}
	good := 0
	var recent []Event
	for _, e := range sorted {
		if !e.Valid || e.Verdict != "degraded" && e.Verdict != "pass" || e.Observed.After(now) || seen[e.Round] {
			continue
		}
		seen[e.Round] = true
		if !e.Observed.Before(start) {
			q.Count++
			if e.Verdict == "pass" {
				good++
			}
			q.Last = e.Observed.Unix()
			q.Round, q.Set = e.Round, e.TestSet
		}
		recent = append(recent, e)
		for len(recent) > 3 || recent[0].Observed.Before(e.Observed.Add(-10*time.Minute)) {
			recent = recent[1:]
		}
		if e.Verdict == "degraded" {
			bad := 0
			for _, v := range recent {
				if v.Verdict == "degraded" {
					bad++
				}
			}
			clear(passed)
			if bad >= 2 || q.Bad {
				q.Bad = true
				q.Hold = e.Observed.Add(30 * time.Minute).Unix()
				q.State = "bad"
			} else {
				q.State = "once"
			}
		} else {
			if q.Bad {
				passed[e.TestSet] = true
				if len(passed) >= 2 && e.Observed.Unix() >= q.Hold {
					q.Bad = false
					q.Hold = 0
					q.State = "normal"
				}
			} else {
				q.State = "normal"
			}
		}
	}
	q.New = q.Count < settings.MinQuality
	q.PassSets = len(passed)
	if q.Count > 0 {
		q.Until = q.Last + int64(settings.FreshHours)*3600
		if now.Unix() < q.Until {
			value := float64(good) * 100 / float64(q.Count)
			q.Percent = &value
		}
	}
	if q.Percent == nil && !q.Bad {
		q.State = "unknown"
	}
	return q
}

func AddMoney(a, b int64) (int64, error) {
	if b > 0 && a > math.MaxInt64-b || b < 0 && a < math.MinInt64-b {
		return 0, errors.New("amount_overflow")
	}
	n := a + b
	if n > MaxMoney || n < -MaxMoney {
		return 0, errors.New("amount_overflow")
	}
	return n, nil
}

type Budget struct {
	Day       string           `json:"day"`
	Currency  string           `json:"currency"`
	Version   int64            `json:"version"`
	Enabled   bool             `json:"enabled"`
	Business  int64            `json:"business_paid_micros"`
	Limit     int64            `json:"limit_micros"`
	Extra     int64            `json:"extra_micros"`
	Paid      int64            `json:"paid_micros"`
	Pending   int64            `json:"pending_micros"`
	Available int64            `json:"available_micros"`
	Upper     int64            `json:"upper_micros"`
	Rounds    int64            `json:"rounds"`
	Over      bool             `json:"overspent"`
	Breakdown map[string]int64 `json:"by_category"`
	Deferred  int64            `json:"deferred"`
}

func (b *Budget) Recalculate() error {
	b.Limit = max(0, b.Business) / 100
	total, err := AddMoney(b.Limit, b.Extra)
	if err != nil {
		return err
	}
	spent, err := AddMoney(b.Paid, b.Pending)
	if err != nil {
		return err
	}
	b.Available = max(0, total-spent)
	if b.Upper <= 0 {
		return errors.New("invalid_upper")
	}
	b.Rounds = b.Available / b.Upper
	b.Over = b.Over || spent > total
	return nil
}
