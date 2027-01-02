// Package pools implements the optional V7 selector. The native engine remains
// responsible for authorization, health, admission, capacity and leases.
package pools

import (
	"errors"
	"math"
	"regexp"
	"slices"
	"strings"
	"time"
)

const (
	Rapid               = "R"
	Flagship            = "F"
	Official            = "K"
	Off                 = "off"
	Shadow              = "shadow"
	Active              = "active"
	WeightVersion       = "V6-33fa9efe3625"
	MaxMoney      int64 = 9_000_000_000_000_000 // integer micros, safe in a JSON number
)

var IDs = []string{Rapid, Flagship, Official}
var identifier = regexp.MustCompile(`^[[:alnum:]][[:alnum:]_./:+@-]{0,127}$`)

func ValidID(s string) bool       { return identifier.MatchString(s) }
func ValidPool(s string) bool     { return slices.Contains(IDs, s) }
func between(x, max float64) bool { return x >= 0 && x <= max && !math.IsNaN(x) }

type Member struct {
	ID       int    `json:"channel_id"`
	Revision string `json:"credential_revision"`
	Source   string `json:"source_id"`
	Role     string `json:"role"`
	BP       int    `json:"target_bp"`
}

type Thresholds struct {
	First          float64 `json:"first_pct"`
	Final          float64 `json:"final_pct"`
	Q              float64 `json:"q_pct"`
	Cache          float64 `json:"cache_pct"`
	Ideal          float64 `json:"cache_ideal_pct"`
	Buffer         float64 `json:"buffer_pp"`
	RecoveryBuffer float64 `json:"failure_buffer_pp"`
}

type Limits struct {
	New              float64   `json:"new_pct"`
	Bad              float64   `json:"bad_pct"`
	Caps             []float64 `json:"cumulative_pct"`
	AvoidConsecutive bool      `json:"avoid_consecutive_weak"`
}

type Weights struct {
	Cost    float64 `json:"cost"`
	Quality float64 `json:"quality"`
	Cache   float64 `json:"cache"`
	Risk    float64 `json:"risk_lambda"`
}

type Rules struct {
	Thresholds Thresholds `json:"thresholds"`
	Limits     Limits     `json:"limits"`
	Weights    Weights    `json:"weights"`
	ReserveBP  int        `json:"reserve_bp"`
}

type Policy struct {
	Rules
	Model    string   `json:"model"`
	Strategy string   `json:"strategy"`
	Tariff   string   `json:"tariff_id"`
	Unit     string   `json:"unit_id"`
	Scale    int64    `json:"score_scale_micros"`
	Currency string   `json:"currency"`
	Members  []Member `json:"members"`
	Inherit  bool     `json:"inherit"`
}

func Defaults(pool string) Policy {
	p := Policy{Model: "", Strategy: "auto", Tariff: "standard", Unit: "text-v1", Scale: 1_000_000, Currency: "CNY", Members: []Member{},
		Rules: Rules{Thresholds: Thresholds{First: 99, Final: 99.5, Q: 95, Cache: 80, Ideal: 81, Buffer: 1, RecoveryBuffer: 2.4},
			Weights: Weights{Cost: 1, Quality: 1, Cache: 1}, Limits: Limits{New: 100, Caps: []float64{0, 5, 15, 30}, AvoidConsecutive: true}, ReserveBP: 100}}
	switch pool {
	case Flagship:
		p.Thresholds.Ideal, p.Weights.Risk, p.Limits.New, p.Limits.Bad = 85, .0006, 80, 20
	case Official:
		p.Thresholds.Cache, p.Thresholds.Ideal, p.Thresholds.Q = 85, 90, 99
		p.Weights.Risk, p.Limits.New = .004, 50
	}
	return p
}

func (r Rules) Validate(pool string) error {
	t, l, w := r.Thresholds, r.Limits, r.Weights
	if !ValidPool(pool) || !between(t.First, 100) || !between(t.Final, 100) || !between(t.Q, 100) || !between(t.Cache, 100) || !between(t.Ideal, 100) || t.Ideal < t.Cache || !between(t.Buffer, 20) || !between(t.RecoveryBuffer, 20) {
		return errors.New("invalid_targets")
	}
	if !between(l.New, 100) || !between(l.Bad, 100) || len(l.Caps) != 4 || !slices.IsSorted(l.Caps) || !between(l.Caps[0], 100) || !between(l.Caps[3], 100) || (pool != Flagship && l.Bad != 0) {
		return errors.New("invalid_limits")
	}
	if !between(w.Cost, 5) || !between(w.Quality, 5) || !between(w.Cache, 5) || w.Cost+w.Quality+w.Cache <= 0 || !between(w.Risk, 1) || r.ReserveBP < 0 || r.ReserveBP > 10000 {
		return errors.New("invalid_weights")
	}
	return nil
}

func (p Policy) Validate(pool string) error {
	if err := p.Rules.Validate(pool); err != nil {
		return err
	}
	if strings.TrimSpace(p.Model) != p.Model || p.Model == "" || p.Model == "*" || len(p.Model) > 128 || strings.ContainsAny(p.Model, "\x00\r\n,") || !ValidID(p.Unit) || !ValidID(p.Tariff) || p.Scale <= 0 || p.Scale > MaxMoney || !ValidCurrency(p.Currency) {
		return errors.New("invalid_scope")
	}
	if p.Strategy != "auto" && p.Strategy != "native" && p.Strategy != "fixed" {
		return errors.New("invalid_strategy")
	}
	seen, total := map[int]bool{}, 0
	for _, m := range p.Members {
		if m.ID < 1 || seen[m.ID] || m.BP < 0 || m.BP > 10000 || !ValidID(m.Revision) || len(m.Revision) > 40 || !ValidID(m.Source) || (m.Role != "primary" && m.Role != "reserve") || (m.Role == "reserve" && m.BP != 0) {
			return errors.New("invalid_member")
		}
		seen[m.ID] = true
		total += m.BP
	}
	if p.Strategy == "fixed" && total != 10000 {
		return errors.New("shares_must_total_100")
	}
	if len(p.Members) == 0 {
		return errors.New("members_required")
	}
	return nil
}

func ValidCurrency(s string) bool {
	if len(s) != 3 {
		return false
	}
	for _, r := range s {
		if r < 'A' || r > 'Z' {
			return false
		}
	}
	return true
}

type Mode struct {
	OnEvidence bool     `json:"on_evidence,omitempty"`
	Mode       string   `json:"mode"`
	RolloutBP  int      `json:"rollout_bp"`
	Allow      []string `json:"customer_allowlist,omitempty"`
}

type Binding struct {
	Station    string `json:"station_id"`
	GroupID    int64  `json:"sub_group_id"`
	Group      string `json:"hc_group"`
	TokenID    int    `json:"token_id"`
	Generation int64  `json:"generation"`
}

type ModelConfig struct {
	Short   *ShortPolicy `json:"short_quality,omitempty"`
	Profile string       `json:"profile,omitempty"`
	Mode
	Current   *Policy `json:"current"`
	Draft     *Policy `json:"draft"`
	DraftID   string  `json:"draft_id"`
	Published int64   `json:"published_version"`
}

type QualityMapping struct {
	// Record the exact stream's outstanding warnings at link time. The
	// reader stores status transitions only and may not repeat an open one.
	InitialAlert   bool   `json:"initial_alert,omitempty"`
	InitialReview  bool   `json:"initial_review,omitempty"`
	Channel        int    `json:"channel_id"`
	Account        string `json:"account_id"`
	Model          string `json:"model"`
	Actual         string `json:"actual_model"`
	Revision       string `json:"credential_revision"`
	Remote         int    `json:"remote_channel_id"`
	RemoteRevision string `json:"remote_revision"`
	// A quality-only link never grants authority over the monitor's key.
	// Keep remote_revision empty so older gateways cannot adopt its price
	// (or use the link as a verified credential) after a rollback.
	QualityOnlyRevision string `json:"quality_only_revision,omitempty"`
	Generation          int64  `json:"generation"`
	Version             int64  `json:"binding_version"`
	From                int64  `json:"from_ms"`
	Until               int64  `json:"until_ms"`
	Source              string `json:"source"`
	Actor               int    `json:"confirmed_by"`
}

func (m QualityMapping) MonitorRevision() string {
	if m.QualityOnlyRevision != "" {
		return m.QualityOnlyRevision
	}
	return m.RemoteRevision
}

type Config struct {
	RuleDrafts      map[string]Rules        `json:"rule_drafts,omitempty"`
	QualityMappings []QualityMapping        `json:"quality_mappings,omitempty"`
	ProfileDrafts   map[string]string       `json:"profile_drafts,omitempty"`
	Short           *ShortPolicy            `json:"short_quality,omitempty"`
	ShortDrafts     map[string]ShortPolicy  `json:"short_quality_drafts,omitempty"`
	Profile         string                  `json:"profile,omitempty"`
	RoutingVersion  int64                   `json:"routing_version"`
	ID              string                  `json:"pool_id"`
	Version         int64                   `json:"version"`
	Binding         *Binding                `json:"binding"`
	Models          map[string]ModelConfig  `json:"models"`
	Drains          map[string]map[int]bool `json:"drains"`
	Defaults        Rules                   `json:"defaults"`
}

func Empty(id string) Config {
	return Config{ID: id, Models: map[string]ModelConfig{}, Drains: map[string]map[int]bool{}, Defaults: Defaults(id).Rules}
}

func (c Config) Drained(model string, id int) bool { return c.Drains["*"][id] || c.Drains[model][id] }
func (c Config) Policy(model string) *Policy {
	p := c.Models[model].Current
	if p == nil || !p.Inherit {
		return p
	}
	out := *p
	out.Rules = c.Defaults
	return &out
}

// A published member list can only narrow the native ability set.
func (c Config) Allowed(model string, id int, owner bool) bool {
	if !owner && c.Drained(model, id) {
		return false
	}
	p := c.Models[model].Current
	return p == nil || slices.ContainsFunc(p.Members, func(m Member) bool { return m.ID == id })
}

type Settings struct {
	Version     int64   `json:"version"`
	Stop        bool    `json:"global_stop"`
	Currency    string  `json:"currency"`
	Budget      bool    `json:"budget_enabled"`
	Upper       int64   `json:"probe_upper_micros"`
	Period      int     `json:"plan_minutes"`
	TTL         int     `json:"ttl_minutes"`
	QualityDays int     `json:"quality_days"`
	FreshHours  int     `json:"fresh_hours"`
	MinQuality  int     `json:"min_quality"`
	MinDelivery int     `json:"min_delivery"`
	Window      int     `json:"exposure_window"`
	Days        int     `json:"exposure_days"`
	DetailDays  int     `json:"detail_days"`
	ArchiveDays int     `json:"archive_days"`
	DropPP      float64 `json:"delivery_drop_pp"`
	RisePct     float64 `json:"ttft_rise_pct"`
}

func DefaultSettings() Settings {
	return Settings{Currency: "CNY", Upper: 300000, Period: 5, TTL: 15, QualityDays: 7, FreshHours: 24, MinQuality: 30, MinDelivery: 20, Window: 100, Days: 30, DetailDays: 30, ArchiveDays: 180, DropPP: .2, RisePct: 20}
}
func (s Settings) Validate() error {
	if !ValidCurrency(s.Currency) || s.Upper <= 0 || s.Upper > MaxMoney || s.Period < 1 || s.Period > 60 || s.TTL < s.Period || s.TTL > 1440 || s.QualityDays < 1 || s.QualityDays > 90 || s.FreshHours < 1 || s.FreshHours > s.QualityDays*24 || s.MinQuality < 1 || s.MinQuality > 10000 || s.MinDelivery < 1 || s.MinDelivery > 10000 || s.Window < 1 || s.Window > 1000 || s.Days < 1 || s.Days > 90 || s.DetailDays < max(s.Days, s.QualityDays) || s.ArchiveDays < s.DetailDays || s.ArchiveDays > 3650 || !between(s.DropPP, 100) || !between(s.RisePct, 1000) {
		return errors.New("invalid_settings")
	}
	return nil
}

type CatalogEntry struct {
	ID        int               `json:"channel_id"`
	Name      string            `json:"name"`
	Revision  string            `json:"credential_revision"`
	Groups    []string          `json:"groups"`
	Models    []string          `json:"models"`
	Mapping   map[string]string `json:"mapping,omitempty"`
	Multi     bool              `json:"multi_key"`
	Enabled   bool              `json:"enabled"`
	Supported bool              `json:"supported"`
}

func (e CatalogEntry) Actual(model string) string {
	if name := e.Mapping[model]; name != "" {
		return name
	}
	return model
}

var Shanghai = time.FixedZone("Asia/Shanghai", 8*60*60)

func Day(t time.Time) string { return t.In(Shanghai).Format("2006-01-02") }
