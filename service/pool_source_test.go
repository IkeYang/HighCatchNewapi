package service

import (
	"context"
	"github.com/QuantumNous/new-api/constant"
	"github.com/gin-gonic/gin"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/model"
	scheduler "github.com/QuantumNous/new-api/pkg/channel_scheduler"
	"github.com/QuantumNous/new-api/pkg/channel_scheduler/pools"
	"github.com/QuantumNous/new-api/setting/ratio_setting"
	"github.com/glebarez/sqlite"
	"github.com/stretchr/testify/require"
	"gorm.io/driver/mysql"
	"gorm.io/driver/postgres"
	"gorm.io/gorm"
	"gorm.io/gorm/schema"
)

// Group keys and station tokens must never share an identity. The application
// permission check remains effective even when a token is revoked mid-request.
func testDirectPoolKeys(t *testing.T, run *poolRuntime, db *gorm.DB) {
	t.Helper()
	before := run.directKeys
	run.directKeys = false
	defer func() { run.directKeys = before }()
	require.NotContains(t, KeyUsableGroups("default", common.RoleRootUser), "rapid")
	run.directKeys = true
	admin := model.User{Username: "local-key-admin", Role: common.RoleRootUser, Status: common.UserStatusEnabled, Group: "default", AffCode: "admtst"}
	require.NoError(t, db.Create(&admin).Error)
	groups := KeyUsableGroups("default", admin.Role)
	require.Equal(t, "Rapid group", groups["rapid"])
	require.Equal(t, "Flagship group", groups["flagship"])
	require.Equal(t, "Official K group", groups["official_k"])
	require.NotContains(t, KeyUsableGroups("default", common.RoleCommonUser), "rapid")
	require.NotContains(t, KeyUsableGroups("default", common.RoleGuestUser), "official_k")
	contextFor := func(tok model.Token) *gin.Context {
		c, _ := gin.CreateTestContext(httptest.NewRecorder())
		c.Request = httptest.NewRequest("POST", "/v1/responses", nil)
		c.Set("token_id", tok.Id)
		c.Set("token_key", tok.Key)
		c.Set("id", tok.UserId)
		common.SetContextKey(c, constant.ContextKeyUsingGroup, tok.Group)
		return c
	}
	seen := map[string]bool{}
	for _, pid := range pools.IDs {
		cfg := run.view.Load().Configs[pid]
		tok := model.Token{UserId: admin.Id, Group: cfg.Binding.Group, Key: "fixture-personal-" + pid, Name: pid, Status: common.TokenStatusEnabled, ExpiredTime: -1, UnlimitedQuota: true}
		require.NoError(t, db.Create(&tok).Error)
		require.False(t, IsPoolToken(tok.Id))
		c := contextFor(tok)
		require.NoError(t, VerifyPoolToken(c, &tok, nil))
		p := poolRequestFor(c)
		require.NotNil(t, p)
		require.Equal(t, pid, p.tenant.pool)
		require.NotEmpty(t, p.tenant.namespace)
		require.False(t, seen[p.tenant.namespace])
		seen[p.tenant.namespace] = true
		p.model = "test-mini"
		require.True(t, p.dispatchKeyValid(c, cfg))
		require.ErrorIs(t, VerifyPoolToken(contextFor(tok), &tok, http.Header{"X-Sub-Group-Id": {"42"}}), errPoolIdentity)
		forged := contextFor(tok)
		common.SetContextKey(forged, constant.ContextKeyUsingGroup, "default")
		require.ErrorIs(t, VerifyPoolToken(forged, &tok, nil), errPoolIdentity)
		station := model.Token{Id: cfg.Binding.TokenID, Group: tok.Group}
		require.ErrorIs(t, VerifyPoolToken(contextFor(station), &station, nil), errPoolIdentity)
		require.NoError(t, db.Model(&tok).Update("status", common.TokenStatusDisabled).Error)
		require.False(t, p.dispatchKeyValid(c, cfg))
	}
}

func testOperatingInputs(t *testing.T, r *poolRuntime, db *gorm.DB, cid int) {
	t.Helper()
	r.operational = true
	r.ledger = &poolJournal{}
	r.ledger.replayed.Store(true)
	now := time.Now().UTC()
	r.now = func() time.Time { return now }
	require.NoError(t, r.renew())
	ctx := t.Context()
	view := r.view.Load()
	rev := view.Catalog[cid].Revision
	const name = "test-mini"
	const actual = "test-actual"
	key := inputIdentity{cid, rev, actual}
	sample := sourceSample{Model: name, Actual: actual, Tokens: 40000, Cached: 36000, Delivered: 21}
	inputs := &automaticInputs{Groups: map[string]measuredInputs{}, Scores: map[accountIdentity]qualityScore{}}
	for _, pid := range pools.IDs {
		inputs.Groups[pid] = measuredInputs{GroupRate: common.GetPointer(map[string]float64{"R": 1.08, "F": 1.5, "K": 2.18}[pid]), AsOf: now.Unix(), ByChannel: map[inputIdentity]map[string]sourceSample{key: {name: sample}}, AccountCache: map[accountIdentity]accountMeasurement{{Channel: cid, Revision: rev}: {CachePct: common.GetPointer(90.), Models: 2}}}
	}
	r.inputs.Store(inputs)
	require.NoError(t, r.refreshPlans(ctx, true))
	info := func(pid string) operationInfo {
		t.Helper()
		out, err := r.inputStatus(r.view.Load(), r.view.Load().Configs[pid], name)
		require.NoError(t, err)
		return out
	}
	for pid, want := range map[string]int64{"R": 216000, "F": 300000, "K": 436000} {
		p := r.currentPlan(pid, name)
		require.NotNil(t, p)
		require.Equal(t, rateUnit, p.PricingBasis)
		require.Equal(t, &want, p.Revenue)
		require.Nil(t, p.Plan)
		require.Nil(t, p.Lanes[0].Q)
		require.Equal(t, common.GetPointer(90.), p.Lanes[0].Cache)
		require.Equal(t, "sub_hourly_account_average", p.Lanes[0].CacheSource)
		require.Zero(t, info(pid).Active)
	}
	write := func(pid, key string, cmd operationChange) error {
		t.Helper()
		raw, err := common.Marshal(cmd)
		require.NoError(t, err)
		_, err = PoolWrite(ctx, 17, "inputs", pid, 0, key, raw)
		return err
	}
	cmd := operationChange{Action: "start", Base: info("R").Version, Reason: "activate after review", Model: "*", Entries: []operationOverride{{Channel: cid, Revision: rev, Model: "*", Cost: common.GetPointer(.15), Q: common.GetPointer(99.8)}}}
	cmd.Entries[0].Revision = "retired"
	require.ErrorContains(t, write("R", "input-old", cmd), "credential_changed")
	cmd.Entries[0].Revision = rev
	cmd.Entries[0].Q = common.GetPointer(101.)
	require.ErrorContains(t, write("R", "input-percent", cmd), "invalid_inputs")
	cmd.Entries[0].Q = common.GetPointer(99.8)
	require.NoError(t, write("R", "input-start", cmd))
	require.NoError(t, write("R", "input-start", cmd))
	require.ErrorContains(t, write("R", "another-key", cmd), "version_conflict")
	require.True(t, ChannelSchedulerEnabled())
	require.NoError(t, r.refreshPlans(ctx, true))
	p := r.currentPlan("R", name)
	require.NotNil(t, p.Plan)
	require.Equal(t, 1., p.Lanes[0].Share)
	require.Equal(t, int64(150000), *p.Lanes[0].Cost)
	require.Equal(t, "manual", p.Lanes[0].QualitySource)
	require.False(t, p.Lanes[0].New)
	require.Zero(t, p.Lanes[0].QualityN)
	require.Equal(t, 1, info("R").Active)
	require.Zero(t, info("F").Active)
	require.Nil(t, r.currentPlan("F", name).Lanes[0].Q)
	testProfileChanges(t, r, db, cid)
	// An API assessment returning after a manual edit does not override it.
	inputs.Scores[accountIdentity{Channel: cid, Revision: rev}] = qualityScore{ByModel: map[string]qualityScore{actual: {Channel: cid, Actual: actual, Revision: rev, Score: common.GetPointer(98.), Count: 44, Observed: now.Unix(), Until: now.Unix() + 60}}, Channel: cid, Revision: rev, Score: common.GetPointer(98.0), Count: 44, Models: 2, Observed: now.Unix(), Until: now.Unix() + 60}
	require.NoError(t, r.refreshPlans(ctx, true))
	require.Equal(t, 99.8, *r.currentPlan("R", name).Lanes[0].Q)
	require.Equal(t, 98., *r.currentPlan("F", name).Lanes[0].Q)
	require.NoError(t, write("F", "quality-cost-fixture", operationChange{Action: "save", Base: info("F").Version, Model: name, Reason: "fixture rate", Entries: []operationOverride{{Channel: cid, Revision: rev, Model: name, Actual: actual, Cost: common.GetPointer(.15)}}}))
	require.NoError(t, r.refreshPlans(ctx, true))
	testShortChanges(t, r, db, cid)
	allInfo, err := r.inputStatus(r.view.Load(), r.view.Load().Configs["F"], "*")
	require.NoError(t, err)
	require.Len(t, allInfo.Entries, 1)
	require.Equal(t, 2, allInfo.Entries[0].QualityModels)
	require.Equal(t, 2, allInfo.Entries[0].CacheModels)
	// A model-specific high cost makes the plan ineligible. Clearing the row
	// restores the account-wide default, not a fabricated zero.
	cost := .49
	change := operationChange{Action: "save", Base: info("R").Version, Model: name, Reason: "raise cost", Entries: []operationOverride{{Channel: cid, Revision: rev, Model: name, Actual: actual, Cost: &cost, Cache: common.GetPointer(0.)}}}
	require.NoError(t, write("R", "input-raise", change))
	require.NoError(t, r.refreshPlans(ctx, true))
	require.Zero(t, info("R").Active)
	require.Equal(t, "loss", r.currentPlan("R", name).Lanes[0].Reason)
	require.Zero(t, *r.currentPlan("R", name).Lanes[0].Cache)
	change.Base = info("R").Version
	change.Entries[0].Cache = nil
	change.Entries[0].Cost = nil
	require.NoError(t, write("R", "input-clear", change))
	require.NoError(t, r.refreshPlans(ctx, true))
	require.Equal(t, 1, info("R").Active)
	cmd.Base = info("R").Version
	cmd.Action = "save"
	cmd.Entries[0].Q = nil
	require.NoError(t, write("R", "input-api", cmd))
	require.NoError(t, r.refreshPlans(ctx, true))
	require.Equal(t, 1, info("R").Active)
	require.Equal(t, "quality_api", r.currentPlan("R", name).Lanes[0].QualitySource)
	now = now.Add(61 * time.Second)
	require.NoError(t, r.renew())
	require.Zero(t, info("R").Active)
	require.NoError(t, r.refreshPlans(ctx, true))
	require.Nil(t, r.currentPlan("R", name).Lanes[0].Q)
	cmd.Action = "stop"
	cmd.Entries = nil
	cmd.Base = info("R").Version
	require.NoError(t, write("R", "input-stop", cmd))
	require.NoError(t, r.reload())
	require.Equal(t, 0, info("R").Armed)
	require.Equal(t, pools.Off, r.view.Load().Configs["R"].Models[name].Mode.Mode)
	var n int64
	require.NoError(t, db.Model(&model.PoolFact{}).Where("kind IN ?", []string{pools.QualityEvents, pools.Costs, pools.Settlements, pools.Revenue}).Count(&n).Error)
	require.Zero(t, n)
	require.NoError(t, db.Model(&model.PoolProbe{}).Count(&n).Error)
	require.Zero(t, n)
}

func testProfileChanges(t *testing.T, r *poolRuntime, db *gorm.DB, cid int) {
	t.Helper()
	ctx := t.Context()
	const name = "test-mini"
	compare := func(group string) allocationView {
		view := r.view.Load()
		data, err := r.allocation(view, view.Configs[group], name, "60m")
		require.NoError(t, err)
		return data
	}
	write := func(pid, op, scope, profile string, prior allocationView) error {
		digest := prior.Digest
		if scope == "*" {
			digest = prior.GroupDigest
		}
		raw, err := common.Marshal(map[string]any{"model": scope, "profile": profile, "reason": "policy test", "base_version": prior.Base, "input_digest": digest})
		require.NoError(t, err)
		_, err = PoolWrite(ctx, 57, "profile", pid, 0, op, raw)
		return err
	}
	before := compare("R")
	require.Equal(t, pools.Original, before.Selected)
	require.Equal(t, 4, len(before.Profiles))
	require.Zero(t, before.Observed.Count)
	require.NotEmpty(t, before.Digest)
	require.NotEmpty(t, before.GroupDigest)
	require.Equal(t, 1, before.LiveScope)
	require.Equal(t, pools.Active, before.Mode)
	require.NotNil(t, before.Sample.Plan)
	require.NoError(t, write("R", "profile-1", "*", pools.Balanced, before))
	require.NoError(t, write("R", "profile-1", "*", pools.Balanced, before))
	require.ErrorContains(t, write("R", "profile-2", name, pools.Aggressive, before), "version_conflict")
	require.NoError(t, r.refreshPlans(ctx, true))
	group := compare("R")
	require.Equal(t, pools.Balanced, group.Selected)
	require.Equal(t, pools.Balanced, group.Sample.Plan.Profile)
	require.Equal(t, pools.Active, group.Mode)
	require.Equal(t, pools.Original, compare("F").Selected)
	require.Equal(t, pools.Off, compare("F").Mode)
	require.ErrorContains(t, write("R", "profile-x", name, "invalid", group), "invalid_profile")
	fake := group
	fake.Digest = "stale"
	require.ErrorContains(t, write("R", "profile-y", name, pools.Aggressive, fake), "preview_stale")
	require.NoError(t, write("R", "profile-custom", name, pools.Conservative, group))
	require.NoError(t, r.refreshPlans(ctx, true))
	custom := compare("R")
	require.True(t, custom.Override)
	require.Equal(t, pools.Conservative, custom.Selected)
	require.Equal(t, pools.Balanced, custom.Default)
	require.Equal(t, 0, custom.GroupScope)
	require.NoError(t, write("R", "profile-inherit", name, pools.InheritProfile, custom))
	require.NoError(t, r.refreshPlans(ctx, true))
	restored := compare("R")
	require.False(t, restored.Override)
	require.Equal(t, pools.Balanced, restored.Selected)
	require.NoError(t, write("R", "profile-revert", "*", pools.Original, restored))
	require.NoError(t, r.refreshPlans(ctx, true))
	original := compare("R")
	require.Equal(t, pools.Original, original.Selected)
	// The actual series includes only controllable V7 first placements for the
	// current routing version. Never present retries, shadows or stale data as actual share.
	for i, kind := range []string{"first", "retry", "shadow", "old", "other", "owner"} {
		event := poolEvent{Phase: "dispatch", PoolID: "R", Model: name, Mode: pools.Active, Version: original.Routing, ChannelID: cid, Stamp: r.now().UnixMilli(), First: true, Attempt: 1}
		switch kind {
		case "retry":
			event.Attempt++
		case "shadow":
			event.Mode = pools.Shadow
		case "old":
			event.Version--
		case "other":
			event.PoolID = "K"
		case "owner":
			event.First = false
		}
		require.NoError(t, storePoolRecord(db, model.PoolRecord{Kind: "dispatch", PoolID: event.PoolID, Model: name, Version: event.Version, ChannelID: cid, Stamp: r.now().Unix(), KeyHash: poolHash("actual-test", i)}, event))
	}
	withTraffic := compare("R")
	require.Equal(t, 1, withTraffic.Observed.Count)
	require.Equal(t, 1, withTraffic.Observed.ByChannel[cid])
	require.Equal(t, 3, withTraffic.Observed.Excluded)
	require.Equal(t, 0, compare("K").Observed.Count)
	f := compare("F")
	require.NoError(t, write("F", "profile-not-live", name, pools.Aggressive, f))
	require.NoError(t, r.refreshPlans(ctx, true))
	require.Equal(t, pools.Off, compare("F").Mode)
	require.Equal(t, pools.Aggressive, compare("F").Selected)
}

func TestOperatingRatesAndQualityIdentity(t *testing.T) {
	now := time.Unix(1900000000, 0)
	cacheChannel := pools.CatalogEntry{Models: []string{"one", "two", "three"}, Mapping: map[string]string{"one": "actual-one", "two": "actual-two", "three": "actual-three"}}
	cacheAverage, ok := accountCacheAverage([]sourceCacheSample{
		{Model: "one", Actual: "actual-one", Tokens: 100, Cached: 80},
		{Model: "two", Actual: "actual-two", Tokens: 900, Cached: 900},
		{Model: "unknown", Actual: "unknown", Tokens: 1000, Cached: 200},
	}, cacheChannel.Mapping, cacheChannel)
	require.True(t, ok)
	require.Equal(t, 98., *cacheAverage.CachePct)
	require.Equal(t, 2, cacheAverage.Models)
	_, ok = accountCacheAverage(nil, cacheChannel.Mapping, cacheChannel)
	require.False(t, ok)
	for _, src := range []string{"unknown", "name_suffix_fallback", "stale"} {
		val, _, _ := knownRate(scheduler.ChannelView{Channel: scheduler.Channel{Rate: common.GetPointer(.08), RateFreshUntil: now.Unix() + 200, RateSource: src}}, now.Unix())
		require.Nil(t, val)
	}
	f := filepath.Join(t.TempDir(), "quality.json")
	t.Setenv("HC_V7_QUALITY_PATH", f)
	put := func(items []qualityScore) {
		b, err := common.Marshal(map[string]any{"schema_version": 1, "source": "quality_api", "generated_at": now.Unix(), "channels": items})
		require.NoError(t, err)
		require.NoError(t, os.WriteFile(f, b, 0600))
	}
	q := qualityScore{Channel: 11, Actual: "test", Revision: "before", Score: common.GetPointer(99.), Count: 45, Observed: now.Unix(), Until: now.Unix() + 100}
	put([]qualityScore{q})
	rows, _ := qualitySnapshot(now, nil)
	require.Len(t, rows, 1)
	require.Nil(t, rows[accountIdentity{11, "after"}].Score)
	require.Equal(t, 99., *rows[accountIdentity{11, "before"}].Score)
	expired, _ := qualitySnapshot(now.Add(100*time.Second), nil)
	require.Empty(t, expired)
	second := q
	second.Actual = "other"
	second.Score = common.GetPointer(81.)
	second.Count = 17
	put([]qualityScore{q, second})
	rows, _ = qualitySnapshot(now, nil)
	require.Len(t, rows, 1)
	aggregate := rows[accountIdentity{11, "before"}]
	require.Equal(t, 90., *aggregate.Score)
	require.Equal(t, 17, aggregate.Count)
	require.Equal(t, 2, aggregate.Models)
	require.Equal(t, 99., *aggregate.ByModel["test"].Score)
	require.Equal(t, 81., *aggregate.ByModel["other"].Score)
	require.Nil(t, aggregate.ByModel["unmapped"].Score)
	old := second
	old.Actual = "old-model"
	old.Observed = now.Add(-7 * time.Hour).Unix()
	put([]qualityScore{q, second, old})
	rows, _ = qualitySnapshot(now, nil)
	require.Equal(t, 90., *rows[accountIdentity{11, "before"}].Score)
	catalog := map[int]pools.CatalogEntry{11: {ID: 11, Revision: "before", Enabled: true, Supported: true, Models: []string{"one", "two"}, Mapping: map[string]string{"one": "test", "two": "other"}}}
	rows, _ = qualitySnapshot(now, catalog)
	require.Equal(t, 90., *rows[accountIdentity{11, "before"}].Score)
	put([]qualityScore{q, q})
	rows, _ = qualitySnapshot(now, nil)
	require.Empty(t, rows)
	q.Score = common.GetPointer(100.1)
	put([]qualityScore{q})
	rows, _ = qualitySnapshot(now, nil)
	require.Empty(t, rows)
}

func TestPoolSourceMatrix(t *testing.T) {
	for _, dialect := range []string{"sqlite", "mysql", "postgres"} {
		t.Run(dialect, func(t *testing.T) {
			var driver gorm.Dialector
			switch dialect {
			case "sqlite":
				driver = sqlite.Open(filepath.Join(t.TempDir(), "import.db"))
			case "mysql":
				if os.Getenv("TEST_MYSQL_DSN") == "" {
					t.Skip("TEST_MYSQL_DSN not configured")
				}
				driver = mysql.Open(os.Getenv("TEST_MYSQL_DSN"))
			case "postgres":
				if os.Getenv("TEST_POSTGRES_DSN") == "" {
					t.Skip("TEST_POSTGRES_DSN not configured")
				}
				driver = postgres.Open(os.Getenv("TEST_POSTGRES_DSN"))
			}
			db, err := gorm.Open(driver, &gorm.Config{NamingStrategy: schema.NamingStrategy{TablePrefix: "hc_source_test_"}})
			require.NoError(t, err)
			raw, err := db.DB()
			require.NoError(t, err)
			raw.SetMaxOpenConns(2)
			oldDB, oldNative, oldPools := model.DB, channelSchedulerEngine, schedulerPools.Load()
			oldRatios, dbType := ratio_setting.GroupRatio2JSONString(), common.MainDatabaseType()
			oldCache := common.MemoryCacheEnabled
			common.MemoryCacheEnabled = false
			common.SetMainDatabaseType(common.DatabaseType(dialect))
			model.DB = db
			t.Setenv("HC_V7_TENANT_SECRET", "offline-only-tenant-secret-1234567890")
			t.Setenv("HC_V7_TRUSTED_PEERS", "127.0.0.1")
			t.Setenv("CHANNEL_SCHEDULER_PRICE_PATH", filepath.Join(t.TempDir(), "absent"))
			channelSchedulerEngine = scheduler.New(filepath.Join(t.TempDir(), "native.json"))
			run := newPoolRuntime(db)
			schedulerPools.Store(run)
			tables := []any{&model.User{}, &model.Token{}, &model.Channel{}, &model.Ability{}}
			t.Cleanup(func() {
				model.DB, channelSchedulerEngine = oldDB, oldNative
				schedulerPools.Store(oldPools)
				common.SetMainDatabaseType(dbType)
				common.MemoryCacheEnabled = oldCache
				require.NoError(t, ratio_setting.UpdateGroupRatioByJSONString(oldRatios))
				require.NoError(t, db.Migrator().DropTable(append(tables, model.PoolTables()...)...))
				require.NoError(t, raw.Close())
			})
			sql := "select version()"
			if dialect == "sqlite" {
				sql = "select sqlite_version()"
			}
			var version string
			require.NoError(t, db.Raw(sql).Scan(&version).Error)
			t.Logf("engine=%s version=%s", dialect, version)
			require.NoError(t, ratio_setting.UpdateGroupRatioByJSONString(`{"default":1,"rapid":1.08,"flagship":1.5,"official_k":2.18}`))
			require.NoError(t, db.AutoMigrate(tables...))
			require.NoError(t, model.MigratePools(db))
			t.Run("shared_quality", func(t *testing.T) { testGatewayQualityOnlyMapping(t, db) })
			t.Run("overlapping_plans", func(t *testing.T) { testGatewayReplayOverlappingPlans(t, db) })
			require.NoError(t, run.renew())
			for _, pid := range pools.IDs {
				g := sourceBinding[pid]
				user := model.User{Username: "test-" + pid, Password: "", Role: 1, Status: 1, Group: g.group, AffCode: "test" + pid}
				require.NoError(t, db.Create(&user).Error)
				token := model.Token{Key: "not-a-usable-key-" + pid, Status: 1, UserId: user.Id, Name: pid, Group: g.group, ExpiredTime: -1, UnlimitedQuota: true, ModelLimitsEnabled: true, ModelLimits: "test-mini"}
				require.NoError(t, db.Create(&token).Error)
				cfg := pools.Empty(pid)
				cfg.Binding = &pools.Binding{Station: "sub-main", GroupID: g.gid, Group: g.group, TokenID: token.Id, Generation: 1}
				doc, err := poolDocument(cfg)
				require.NoError(t, err)
				require.NoError(t, db.Create(&model.PoolControl{Scope: pid, Document: doc}).Error)
				require.NoError(t, db.Create(&model.PoolToken{TokenID: token.Id, PoolID: pid}).Error)
			}
			require.NoError(t, run.reload())
			testPoolRecoveryMatrix(t, run)
			testRollingPlanTraffic(t, run)
			expectedSecret := "local-fixture-credential"
			base := "https://vendor.invalid"
			fp := schedulerCredentialFingerprint(&model.Channel{BaseURL: &base, Key: expectedSecret})
			account := sourceAccount{ID: 47, Name: "Fixture", Priority: common.GetPointer(5), Concurrency: 7, Base: base, Fingerprint: fp, CacheSamples: []sourceCacheSample{{Model: "test-mini", Actual: "test-actual", Tokens: 10000, Cached: 9500}}, Mapping: map[string]string{"test-mini": "test-actual", "demo": "demo", "gpt-image-1": "gpt-image-1"},
				Samples: []sourceSample{{Model: "test-mini", Actual: "test-actual", Delivered: 30, Tokens: 10000, Cached: 9500, Reference: 1, List: 2, Billed: 3}}}
			changed, blocked, secondInvalid := false, false, false
			secretReads := 0
			run.sources.read = func(_ context.Context, pid string, ids []int) (*sourceSnapshot, error) {
				a := account
				if blocked {
					a.Priority = common.GetPointer(6)
				}
				if len(ids) > 0 {
					secretReads++
					if changed {
						a.Name = "renamed while confirming"
					}
					a.Secret = expectedSecret
				}
				res := &sourceSnapshot{GroupID: sourceBinding[pid].gid, AsOf: time.Now().Unix(), Accounts: []sourceAccount{a}}
				if secondInvalid {
					other := a
					other.ID = 48
					other.Name = "unavailable credential"
					other.Secret = ""
					res.Accounts = append(res.Accounts, other)
				}
				return res, nil
			}
			preview := func(id string) poolSourcePreview {
				t.Helper()
				result, err := PoolSourceAction(t.Context(), 17, id, "source-preview", "", []byte("{}"))
				require.NoError(t, err)
				raw, err := common.Marshal(result)
				require.NoError(t, err)
				for _, str := range []string{expectedSecret, base, fp, "local-fixture-credential", "not-a-usable-key"} {
					require.NotContains(t, string(raw), str)
				}
				return result.(poolSourcePreview)
			}
			apply := func(pid, key string, actor int, info poolSourcePreview, ids ...int) (any, error) {
				t.Helper()
				body, err := common.Marshal(sourceRequest{Digest: info.Digest, Base: &info.Version, IDs: ids, Reason: "test add"})
				require.NoError(t, err)
				return PoolSourceAction(t.Context(), actor, pid, "source-import", key, body)
			}
			_, err = PoolSourceAction(t.Context(), 17, "R", "source-preview", "", []byte(`{"group_id":92}`))
			require.Error(t, err)
			blocked = true
			_, err = PoolSourceAction(t.Context(), 17, "R", "source-preview", "", []byte("{}"))
			require.ErrorContains(t, err, "source_invalid")
			blocked = false
			first := preview("R")
			require.Equal(t, "new", first.Rows[0].State)
			require.Equal(t, 1, first.Rows[0].Authorized)
			require.Nil(t, first.Replay)
			_, err = apply("R", "invalid-id", 17, first, 99)
			require.Error(t, err)
			_, err = apply("R", "other-actor", 18, first, 47)
			require.Error(t, err)
			require.Zero(t, secretReads)
			changed = true
			_, err = apply("R", "modified-source", 17, first, 47)
			require.ErrorContains(t, err, "source_changed")
			changed = false
			secondInvalid = true
			run.sources.last = nil
			two := preview("R")
			_, err = apply("R", "atomic-import", 17, two, 47, 48)
			require.ErrorContains(t, err, "credential_unavailable")
			for _, table := range []any{&model.Channel{}, &model.Ability{}, &model.PoolCredential{}, &model.PoolRecord{}, &model.PoolOperation{}} {
				var n int64
				require.NoError(t, db.Model(table).Count(&n).Error)
				require.Zero(t, n)
			}
			secondInvalid = false
			run.sources.last = nil
			var importedID int
			for i, pid := range pools.IDs {
				info := preview(pid)
				if i != 0 {
					require.Equal(t, "attach", info.Rows[0].State)
				}
				account.CacheSamples = []sourceCacheSample{{Model: "test-mini", Actual: "test-actual", Tokens: 20000, Cached: 12000}}
				op := "add-source-" + pid
				receipt, err := apply(pid, op, 17, info, 47)
				require.NoError(t, err)
				replay, err := apply(pid, op, 17, info, 47)
				require.NoError(t, err)
				require.Equal(t, receipt, replay)
				_, err = apply(pid, op, 17, info, 48)
				require.ErrorContains(t, err, "idempotency_conflict")
				linked := preview(pid)
				require.Equal(t, "linked", linked.Rows[0].State)
				if i == 0 {
					importedID = linked.Rows[0].Channel
					require.Positive(t, importedID)
				}
				require.Equal(t, importedID, linked.Rows[0].Channel)
				require.NotNil(t, linked.Replay)
				require.Equal(t, "assumed_pass", linked.Replay.Quality)
				require.Equal(t, 100, linked.Replay.Total)
				require.Equal(t, 100, linked.Replay.Items[0].Allocated)
				require.Equal(t, 95., linked.Replay.Cache)
				require.Equal(t, []string{"test-mini"}, linked.Models)
				require.Equal(t, pools.Off, run.view.Load().Configs[pid].Models["test-mini"].Mode.Mode)
				require.Zero(t, run.book.Pending())
			}
			// A source priority change within the cutoff can be replayed, but
			// cannot overwrite a shared channel. A credential change is a hard stop.
			run.sources.last = nil
			account.Priority = common.GetPointer(3)
			info := preview("R")
			require.Equal(t, 3, info.Rows[0].Priority)
			require.Equal(t, common.GetPointer(5), info.Rows[0].PriorityAtImport)
			require.NotNil(t, info.Replay)
			_, err = apply("R", "priority-change", 17, info, 47)
			require.ErrorContains(t, err, "not_importable")
			account.Fingerprint = schedulerCredentialFingerprint(&model.Channel{BaseURL: &base, Key: "rotated-sample"})
			run.sources.last = nil
			info = preview("R")
			require.Equal(t, "changed", info.Rows[0].State)
			require.Nil(t, info.Replay)
			var ch model.Channel
			require.NoError(t, db.First(&ch).Error)
			require.Equal(t, "rapid,flagship,official_k", ch.Group)
			require.Equal(t, expectedSecret, ch.Key)
			require.Equal(t, int64(1), ch.GetPriority())
			require.Equal(t, 7, channelSchedulerEngine.Snapshot().Channels[0].Policy.MaxConcurrency)
			_, err = channelSchedulerEngine.SetPolicy(ch.Id, scheduler.Policy{Mode: "auto", MaxConcurrency: 3}, "manual")
			require.NoError(t, err)
			require.NoError(t, RefreshChannelScheduler())
			require.Equal(t, 3, channelSchedulerEngine.Snapshot().Channels[0].Policy.MaxConcurrency)
			for table, want := range map[any]int64{&model.Channel{}: 1, &model.Ability{}: 9, &model.PoolCredential{}: 1, &model.PoolFact{}: 0, &model.PoolProbe{}: 0, &model.PoolJob{}: 0, &model.PoolOperation{}: 3} {
				var n int64
				require.NoError(t, db.Model(table).Count(&n).Error)
				require.Equal(t, want, n)
			}
			var records []model.PoolRecord
			require.NoError(t, db.Find(&records).Error)
			for _, r := range records {
				require.True(t, slices.Contains([]string{"version", "audit", "sub_account"}, r.Kind))
				require.NotContains(t, r.Document, expectedSecret)
				require.NotContains(t, r.Document, "assumed_pass")
			}
			prior := run.view.Load().Configs["R"].Version
			require.NoError(t, model.MigratePools(db))
			require.NoError(t, run.reload())
			require.Equal(t, prior, run.view.Load().Configs["R"].Version)
			testDirectPoolKeys(t, run, db)
			testOperatingInputs(t, run, db, importedID)
			testPoolQualityRefresh(t, run, db)
			t.Run("sub_cache", func(t *testing.T) { testSubCacheMatrix(t, run) })
			testIntakeMatrix(t, run)
			testBudgetContentionAndLease(t, run, db, importedID)
		})
	}
}
