package service

import (
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/model"
	"github.com/QuantumNous/new-api/pkg/channel_scheduler/pools"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"gorm.io/gorm"
)

func TestGatewayLostSourceRetainsIncidentAndExplainsMissingPrice(t *testing.T) {
	start := time.Date(2026, 12, 31, 17, 20, 0, 0, time.UTC)
	raw, v := gatewaySample(start.UnixMilli())
	now := start.Add(2 * time.Hour)
	raw.Remote[0].Latest.Mode = "review"
	raw.Remote[0].Events[2].Review = common.GetPointer(true)
	f, err := raw.mapped(v, now.UnixMilli())
	require.NoError(t, err)
	plan := evidencePlan()
	plan.Status, plan.Plan = "rescue", nil
	for i := range plan.Lanes {
		plan.Lanes[i].Share = 0
	}
	cfg := v.Configs["F"]
	require.NoError(t, protectPlan(t.Context(), plan, cfg, f, now))
	assert.False(t, plan.ShortApplied)
	held := plan.Lanes[0].Short
	require.NotNil(t, held)
	require.NotNil(t, held.State)
	assert.True(t, held.Held)
	assert.Equal(t, "stop", held.State.Mode)
	assert.Zero(t, held.State.H)
	assert.Zero(t, plan.Lanes[0].Share)
	d := poolData{quality: f, now: now}
	lane := pools.Lane{Member: cfg.Policy("alias").Members[0], Actual: "actual", CostStatus: "unknown"}
	d.applyGatewayEvidence(&lane, cfg, "alias", true, v.Settings)
	assert.Nil(t, lane.Q)
	assert.Nil(t, lane.Cost)
	assert.Equal(t, "expired", lane.CostStatus)
}

func TestGatewayBillingFailoverUsesBoundKeyOnlyForUnavailableRates(t *testing.T) {
	start := time.Date(2026, 12, 31, 17, 20, 0, 0, time.UTC)
	raw, v := gatewaySample(start.UnixMilli())
	raw.Remote[0].Latest.Active = false // normal overnight pause
	now := start.Add(2 * time.Hour)
	r, _ := fixtureAllocationJournal(t)
	r.requireActive, r.operational = true, true
	r.now = func() time.Time { return now }
	r.until.Store(now.Add(time.Hour).Unix())
	cfg := v.Configs["F"]
	m := cfg.Models["alias"]
	m.Mode = pools.Mode{Mode: pools.Active, RolloutBP: 10000}
	cfg.Models["alias"] = m
	v.Configs["F"] = cfg
	other := pools.Empty(pools.Rapid)
	other.Binding = &pools.Binding{Generation: 1, Group: "rapid"}
	other.QualityMappings = cfg.QualityMappings
	other.Models["alias"] = m
	v.Configs[pools.Rapid] = other
	const url = "https://supplier.example/v1/"
	ch := model.Channel{Id: 12, Type: 1, Key: "test-only", BaseURL: common.GetPointer(url), Status: 1, Models: "alias", Group: "flagship,rapid", ModelMapping: common.GetPointer(`{"alias":"actual"}`)}
	require.NoError(t, r.db.AutoMigrate(&model.Channel{}))
	require.NoError(t, r.db.Create(&ch).Error)
	v.Markers = map[int]string{12: r.pseudonym("credential", 12, schedulerCredentialFingerprint(&ch))}
	r.view.Store(v)
	path := filepath.Join(privateQualityHistoryTestDir(t), "gateway.json")
	t.Setenv("QUALITY_REPLAY_PATH", path)
	publish := func() {
		payload, err := common.Marshal(raw)
		require.NoError(t, err)
		require.NoError(t, os.WriteFile(path+".tmp", payload, 0600))
		require.NoError(t, os.Rename(path+".tmp", path))
		f, _ := r.readEvidence(t.Context(), now, v)
		require.NotNil(t, f)
		r.plans.Store(&poolPlanSet{evidence: f})
	}
	lane := func() pools.Lane {
		f, _ := r.readEvidence(t.Context(), now, v)
		require.NotNil(t, f)
		d := poolData{quality: f, now: now}
		l := pools.Lane{Member: cfg.Policy("alias").Members[0], Actual: "actual", CostStatus: "unknown"}
		d.applyGatewayEvidence(&l, cfg, "alias", true, v.Settings)
		return l
	}
	calls, code := 0, http.StatusOK
	client := &http.Client{Transport: quarantineOAuthRoundTripper(func(req *http.Request) (*http.Response, error) {
		calls++
		require.Equal(t, "GET", req.Method)
		require.Equal(t, "https://supplier.example/v1/sub2api/billing", req.URL.String())
		require.Equal(t, "Bearer test-only", req.Header.Get("Authorization"))
		return &http.Response{StatusCode: code, Body: io.NopCloser(strings.NewReader(`{"object":"sub2api.key_billing","effective_rate_multiplier":0.081,"observed_at":"` + now.Format(time.RFC3339Nano) + `"}`))}, nil
	})}
	publish()
	assert.Nil(t, lane().Cost)
	require.Len(t, r.plans.Load().quality().latest, 2)
	r.refreshGatewayBilling(t.Context(), client)
	require.Equal(t, 1, calls)
	l := lane()
	require.NotNil(t, l.Cost)
	assert.Equal(t, int64(81000), *l.Cost)
	assert.Equal(t, "supplier_api", l.CostStatus)
	assert.Equal(t, "dmit_window", l.QualitySource)
	assert.Nil(t, r.plans.Load().quality().latest[r.plans.Load().quality().Bindings[0]].Score)
	r.refreshGatewayBilling(t.Context(), client)
	assert.Equal(t, 1, calls)
	now = now.Add(10 * time.Minute)
	assert.Nil(t, lane().Cost)
	assert.Nil(t, lane().Q)
	require.NoError(t, r.db.Model(&model.Channel{}).Where("id = ?", 12).Update("key", "replacement").Error)
	r.refreshGatewayBilling(t.Context(), client)
	assert.Equal(t, 1, calls, "unpublished credential changes are never queried")
	require.NoError(t, r.db.Model(&model.Channel{}).Where("id = ?", 12).Update("key", "test-only").Error)
	now = now.Add(2 * time.Minute)
	r.refreshGatewayBilling(t.Context(), client)
	assert.Equal(t, 2, calls)
	require.NotNil(t, lane().Cost)

	// Correction with identical sync time and a replacement on the remote
	// side cannot inherit a cached price, even for the same local channel.
	raw.Remote[0].Revision = "replacement"
	cfg.QualityMappings[0].RemoteRevision = "replacement"
	publish()
	assert.Nil(t, lane().Cost)
	raw.Remote[0].Revision = "remote-a"
	cfg.QualityMappings[0].RemoteRevision = "remote-a"
	raw.Synced = now.UnixMilli()
	raw.Remote[0].Latest.RateUntil = common.GetPointer(now.Add(6 * time.Minute))
	publish()
	l = lane()
	require.NotNil(t, l.Cost)
	assert.Equal(t, int64(79000), *l.Cost)
	assert.Equal(t, "dmit_key_rate", l.CostStatus)
	raw.Synced++
	raw.Remote[0].Latest.Rate = nil
	publish()
	r.refreshGatewayBilling(t.Context(), client)
	assert.Nil(t, lane().Cost, "fresh source without a confirmed price must not inherit the emergency quote")
	assert.Equal(t, 2, calls)

	// A freshly delivered batch can lose just the billing data while
	// keeping the same confirmed credential and overnight quality history.
	now = now.Add(time.Minute)
	raw.Synced = now.UnixMilli()
	s := raw.Remote[0].Latest
	s.RateUntil = nil
	publish()
	assert.Nil(t, lane().Cost, "no price from the preceding outage")
	r.refreshGatewayBilling(t.Context(), client)
	require.Equal(t, 3, calls, "the two groups need one new supplier quote")
	l = lane()
	require.NotNil(t, l.Cost)
	assert.Equal(t, int64(81000), *l.Cost)
	assert.Equal(t, "dmit_window", l.QualitySource)
	assert.Equal(t, "supplier_api", l.CostStatus)
	until := l.CostUntil
	now = now.Add(time.Minute)
	raw.Synced = now.UnixMilli()
	publish()
	l = lane()
	assert.Equal(t, "supplier_api", l.CostStatus)
	assert.Equal(t, until, l.CostUntil, "an empty batch cannot extend the independent quote")
	r.refreshGatewayBilling(t.Context(), client)
	assert.Equal(t, 3, calls, "a missing field is not a polling clock")
	s.Mode, s.Alert = "review", true
	publish()
	assert.Nil(t, lane().Cost)
	assert.Nil(t, lane().Q)
	r.refreshGatewayBilling(t.Context(), client)
	assert.Equal(t, 3, calls)
	s.Mode, s.Alert = "normal", false
	s.Rate, s.RateUntil = common.GetPointer(.084), common.GetPointer(now.Add(6*time.Minute))
	publish()
	l = lane()
	require.NotNil(t, l.Cost)
	assert.Equal(t, int64(84000), *l.Cost)
	assert.Equal(t, "dmit_key_rate", l.CostStatus)
	r.refreshGatewayBilling(t.Context(), client)
	assert.Equal(t, 3, calls, "no extra reads when the source is healthy")
	now = now.Add(time.Minute)
	raw.Synced, s.Rate, s.RateUntil = now.UnixMilli(), nil, nil
	publish()
	assert.Nil(t, lane().Cost, "a new loss must not reuse an overridden quote")
	code = http.StatusServiceUnavailable
	r.refreshGatewayBilling(t.Context(), client)
	assert.Nil(t, lane().Cost)
	assert.Nil(t, lane().Q)
	assert.Equal(t, 4, calls)
	now = now.Add(time.Minute)
	raw.Synced = now.UnixMilli()
	publish()
	code = http.StatusOK
	r.refreshGatewayBilling(t.Context(), client)
	assert.Nil(t, lane().Cost)
	assert.Equal(t, 4, calls, "backoff continues across collector batches")
	now = now.Add(31 * time.Second)
	r.refreshGatewayBilling(t.Context(), client)
	assert.Equal(t, 5, calls)
	assert.Equal(t, "supplier_api", lane().CostStatus)
	now = now.Add(5 * time.Minute)
	code = http.StatusForbidden
	r.refreshGatewayBilling(t.Context(), client)
	assert.Equal(t, 6, calls)
	assert.Nil(t, lane().Cost, "an explicitly refused key invalidates the independent price")
}

func TestGatewayBillingRejectsUnverifiedOrExpiredQuotes(t *testing.T) {
	now := time.Date(2027, 1, 1, 1, 45, 0, 0, time.UTC)
	r := poolRuntime{now: func() time.Time { return now }}
	for _, tc := range []struct {
		name, body string
		code       int
		ok         bool
	}{
		{"valid", `{"object":"sub2api.key_billing","effective_rate_multiplier":0.0783218,"observed_at":"2027-01-01T01:44:57.121456789Z","valid_until":"2027-01-01T01:48:00Z"}`, 200, true},
		{"group_only", `{"object":"sub2api.key_billing","group_rate_multiplier":0.05,"observed_at":"2027-01-01T01:44:57Z"}`, 200, false},
		{"old", `{"object":"sub2api.key_billing","effective_rate_multiplier":0.1,"observed_at":"2027-01-01T01:40:00Z"}`, 200, false},
		{"expired", `{"object":"sub2api.key_billing","effective_rate_multiplier":0.1,"observed_at":"2027-01-01T01:44:57Z","valid_until":"2027-01-01T01:45:00Z"}`, 200, false},
		{"future", `{"object":"sub2api.key_billing","effective_rate_multiplier":0.1,"observed_at":"2027-01-01T01:47:00Z"}`, 200, false},
		{"no_effective", `{"object":"sub2api.key_billing","effective_rate_multiplier":null,"observed_at":"2027-01-01T01:45:00Z"}`, 200, false},
		{"no_time", `{"object":"sub2api.key_billing","effective_rate_multiplier":1}`, 200, false},
		{"wrong_object", `{"object":"rate","effective_rate_multiplier":0.1,"observed_at":"2027-01-01T01:44:59Z"}`, 200, false},
		{"refused", "{}", 403, false},
		{"redirect", "{}", 302, false},
		{"too_large", strings.Repeat(" ", 65537), 200, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ch := model.Channel{Type: 1, Key: "local-fixture", BaseURL: common.GetPointer("https://supplier.example")}
			calls := 0
			c := directBillingClient()
			c.Transport = quarantineOAuthRoundTripper(func(req *http.Request) (*http.Response, error) {
				calls++
				return &http.Response{StatusCode: tc.code, Header: http.Header{"Location": {"https://example.invalid/other"}}, Body: io.NopCloser(strings.NewReader(tc.body))}, nil
			})
			q := r.keyBilling(t.Context(), c, &ch)
			assert.Equal(t, 1, calls)
			if tc.ok {
				assert.Equal(t, int64(78322), q.micros)
				assert.Equal(t, now.Add(3*time.Minute).Unix(), q.expires)
			} else {
				assert.Zero(t, q.micros)
				assert.Zero(t, q.expires)
			}
		})
	}
}

// The same monitor supplies two different upstream keys. Persist the binding
// through the real dialect before exercising the live projection and reader.
func testGatewayQualityOnlyMapping(t *testing.T, db *gorm.DB) {
	tx := db.Begin()
	require.NoError(t, tx.Error)
	defer tx.Rollback()
	start := time.Date(2027, 1, 2, 4, 0, 0, 0, time.UTC)
	raw, v := gatewaySample(start.UnixMilli())
	now := time.UnixMilli(raw.Synced)
	r := newPoolRuntime(tx)
	r.requireActive, r.operational = true, true
	r.now = func() time.Time { return now }
	r.until.Store(now.Add(2 * time.Hour).Unix())
	r.replays.replay.Store(raw)
	cfg := v.Configs[pools.Flagship]
	mc := cfg.Models["alias"]
	mc.Mode = pools.Mode{Mode: pools.Active, RolloutBP: 10000}
	cfg.Models["alias"] = mc

	owner := pools.Empty(pools.Official)
	owner.Binding = &pools.Binding{Group: "official_k", Generation: 1}
	direct := cfg.QualityMappings[0]
	direct.Channel, direct.Account, direct.Revision = 33, "V7-33", "owner-key"
	owner.QualityMappings = []pools.QualityMapping{direct}
	entry := v.Catalog[12]
	entry.ID, entry.Revision, entry.Groups = 33, direct.Revision, []string{"official_k"}
	v.Catalog[33] = entry
	v.Configs[pools.Official] = owner
	cfg.QualityMappings = nil
	v.Configs[cfg.ID] = cfg
	local := model.Channel{Id: 12, Type: 1, Status: 1, Key: "independent-test-only", BaseURL: common.GetPointer("https://supplier.example"), Models: "alias", Group: "flagship", ModelMapping: common.GetPointer(`{"alias":"actual"}`)}
	require.NoError(t, tx.Create(&local).Error)
	v.Markers = map[int]string{12: r.pseudonym("credential", 12, schedulerCredentialFingerprint(&local))}
	edit := mappingEdit{Channel: 12, Revision: "local-3", Model: "alias", Actual: "actual", Remote: 33, RemoteRevision: "remote-a", QualityOnly: true}
	submit := func(e mappingEdit) error {
		body, err := common.Marshal(map[string]any{"edits": []mappingEdit{e}})
		require.NoError(t, err)
		return r.changeMappings(tx, v, &cfg, body, 7)
	}
	require.ErrorContains(t, submit(edit), "confirmation_required")
	edit.Confirm = true
	wrong := edit
	wrong.RemoteRevision = "outdated"
	require.Error(t, submit(wrong))
	require.Empty(t, cfg.QualityMappings)
	require.NoError(t, submit(edit))
	require.ErrorContains(t, submit(edit), "mapping_unchanged")
	require.Len(t, cfg.QualityMappings, 1)
	stored, err := common.Marshal(cfg)
	require.NoError(t, err)
	require.NoError(t, tx.Create(&model.PoolControl{Scope: cfg.ID, Version: cfg.Version, Document: string(stored)}).Error)
	var row model.PoolControl
	require.NoError(t, tx.Where("scope = ?", cfg.ID).Take(&row).Error)
	cfg = pools.Config{}
	require.NoError(t, common.UnmarshalJsonStr(row.Document, &cfg))
	require.Len(t, cfg.QualityMappings, 1)
	assert.Empty(t, cfg.QualityMappings[0].RemoteRevision, "legacy readers must not import the monitor price")
	v.Configs[cfg.ID] = cfg
	r.view.Store(v)
	dir := r.qualityDirectory(v, cfg).(map[string]any)
	links := dir["links"].([]directoryLink)
	require.Len(t, links, 1)
	assert.True(t, links[0].QualityOnly)
	assert.Equal(t, "remote-a", links[0].RemoteRevision)
	assert.Empty(t, dir["suggestions"], "sharing is not proof of equivalent credentials")
	assert.NotContains(t, rosterLinks(v, 33), 12, "removing the monitor must not offer to delete the independent account")
	f, err := raw.mapped(v, now.UnixMilli())
	require.NoError(t, err)
	lane := func(c pools.Config, id int, rev string) pools.Lane {
		l := pools.Lane{Member: pools.Member{ID: id, Revision: rev}, Actual: "actual"}
		d := poolData{quality: f, now: now}
		d.applyGatewayEvidence(&l, c, "alias", true, v.Settings)
		return l
	}
	localLane := func() pools.Lane { return lane(cfg, 12, "local-3") }
	assert.Nil(t, localLane().Q, "no score before the first post-binding event")
	assert.Nil(t, localLane().Cost)
	next, _ := gatewaySample(start.Add(30 * time.Minute).UnixMilli())
	raw = next
	raw.Remote[0].Latest.Rate = common.GetPointer(.164)
	now = time.UnixMilli(raw.Synced)
	f, err = raw.mapped(v, now.UnixMilli())
	require.NoError(t, err)
	r.plans.Store(&poolPlanSet{evidence: f})
	own := lane(owner, 33, "owner-key")
	require.NotNil(t, own.Cost)
	assert.Equal(t, int64(164000), *own.Cost)
	assert.Equal(t, "dmit_key_rate", own.CostStatus)
	require.NotNil(t, localLane().Q)
	assert.Equal(t, 100., *localLane().Q)
	assert.Equal(t, 1, localLane().QualityN)
	assert.Nil(t, localLane().Cost)
	calls := 0
	multiplier := 0.073
	var until *time.Time
	client := &http.Client{Transport: quarantineOAuthRoundTripper(func(req *http.Request) (*http.Response, error) {
		calls++
		require.Equal(t, "Bearer independent-test-only", req.Header.Get("Authorization"))
		require.Equal(t, "/v1/sub2api/billing", req.URL.Path)
		body, err := common.Marshal(map[string]any{
			"object": "sub2api.key_billing", "effective_rate_multiplier": multiplier,
			"observed_at": now, "valid_until": until,
		})
		require.NoError(t, err)
		return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(string(body)))}, nil
	})}
	r.refreshGatewayBilling(t.Context(), client)
	require.Equal(t, 1, calls)
	f.directRates = r.billing.Load().byBinding
	got := localLane()
	require.NotNil(t, got.Cost)
	assert.Equal(t, "supplier_api", got.CostStatus)
	assert.Equal(t, int64(73000), *got.Cost)
	assert.Equal(t, int64(164000), *lane(owner, 33, "owner-key").Cost)
	// A plan starts just before the independent quote refresh completes.
	// It reads the updated price cache after projecting the monitoring feed.
	first := now
	now = first.Add(5 * time.Minute)
	refresh := now
	multiplier, until = .108, common.GetPointer(now.Add(time.Minute))
	r.refreshGatewayBilling(t.Context(), client)
	require.Equal(t, 2, calls)
	f.directRates = r.billing.Load().byBinding
	now = refresh.Add(-time.Millisecond)
	overlap := localLane()
	require.NotNil(t, overlap.Cost, "the quote valid at the plan cutoff must remain visible")
	assert.Equal(t, int64(73000), *overlap.Cost)
	assert.Equal(t, got.CostUntil, overlap.CostUntil)
	now = first.Add(-time.Millisecond)
	assert.Nil(t, localLane().Cost, "never backdate either quote")
	now = refresh
	updated := localLane()
	require.NotNil(t, updated.Cost)
	assert.Equal(t, int64(108000), *updated.Cost)
	assert.Equal(t, until.Unix(), updated.CostUntil)
	now = *until
	assert.Nil(t, localLane().Cost, "never revive an older quote after its replacement expires")
	raw.Remote[0].Revision = "remote-b"
	f, err = raw.mapped(v, now.UnixMilli())
	require.NoError(t, err)
	assert.Nil(t, localLane().Q)
	assert.Nil(t, localLane().Cost)
}
