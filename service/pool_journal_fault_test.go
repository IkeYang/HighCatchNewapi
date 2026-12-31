package service

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/constant"
	"github.com/QuantumNous/new-api/model"
	scheduler "github.com/QuantumNous/new-api/pkg/channel_scheduler"
	"github.com/QuantumNous/new-api/pkg/channel_scheduler/pools"
	"github.com/gin-gonic/gin"
	"github.com/glebarez/sqlite"
	"github.com/stretchr/testify/require"
	"gorm.io/gorm"
)

func fixtureAllocationJournal(t *testing.T) (*poolRuntime, *poolJournal) {
	t.Helper()
	db, err := gorm.Open(sqlite.Open(filepath.Join(t.TempDir(), "allocation.db")), &gorm.Config{})
	require.NoError(t, err)
	sql, err := db.DB()
	require.NoError(t, err)
	sql.SetMaxOpenConns(1)
	t.Cleanup(func() { require.NoError(t, sql.Close()) })
	require.NoError(t, model.MigratePools(db))
	clock := time.Date(2028, 1, 1, 12, 0, 0, 0, pools.Shanghai)
	r := newPoolRuntime(db)
	r.now = func() time.Time { return clock }
	r.view.Store(&poolView{Settings: pools.DefaultSettings()})
	r.until.Store(clock.Add(2 * time.Hour).Unix())
	j := &poolJournal{runtime: r, dir: t.TempDir(), wake: make(chan struct{}, 1)}
	r.ledger = j
	j.replayed.Store(true)
	return r, j
}

func TestPoolAllocationStorageInterruption(t *testing.T) {
	r, j := fixtureAllocationJournal(t)
	now := r.now()
	ev := poolEvent{Phase: "dispatch", RequestID: "offline-test", DispatchID: "initial", Model: "text", ChannelID: 9, Version: 3, PoolID: "R", Attempt: 1, Mode: pools.Active, First: true, Stamp: now.Add(-time.Second).UnixMilli()}
	cfg := pools.Empty("R")
	cfg.RoutingVersion = 3
	count := func() int {
		seen, err := r.observedFirst(cfg, "text", "60m", now)
		require.NoError(t, err)
		return seen.Count
	}
	// A process can exit before renaming a partly written intent. It was
	// never dispatched, and must neither enter the ledger nor keep it busy.
	partial := filepath.Join(j.dir, "interrupted.json.part")
	require.NoError(t, os.WriteFile(partial, []byte("{"), 0600))
	require.True(t, j.append(ev))
	require.True(t, j.flush(t.Context()))
	require.Equal(t, 1, count())
	require.Zero(t, j.pending.Load())
	require.FileExists(t, partial)
	// Simulate failed disk append using a non-directory parent inside t.TempDir.
	prior := j.dir
	j.dir = filepath.Join(prior, "cannot-append")
	require.NoError(t, os.WriteFile(j.dir, []byte("test"), 0600))
	ev.RequestID = "second"
	ev.DispatchID = "second-dispatch"
	// A failed dispatch write must reject both a protected new placement
	// and an owner continuation, even if the intent was already durable.
	plan := &pools.Snapshot{ID: "failed-write", Pool: "R", Model: ev.Model, Version: 3,
		ShortApplied: true, Rules: pools.Defaults("R").Rules, Revenue: common.GetPointer(int64(100000)),
		ValidUntil: now.Add(time.Minute).Unix(), Lanes: []pools.Lane{{
			Member: pools.Member{ID: 9, Revision: "revision", Role: "primary", Source: "local"},
			Share:  1, Cost: common.GetPointer(int64(50000)), Q: common.GetPointer(100.),
			Cache: common.GetPointer(90.), Final: common.GetPointer(100.), First: common.GetPointer(100.),
		}}}
	settings := r.view.Load().Settings
	p := &poolRequest{tenant: VerifiedSubTenant{pool: "R", customer: "owner"}, runtime: r}
	p.reservation = r.book.Reserve(plan, []int{9}, "owner", false, settings, now)
	require.NotNil(t, p.reservation)
	require.Equal(t, 9, p.reservation.ID)
	placement := ev
	placement.Fresh = true
	require.False(t, p.recordDispatch(&placement, plan, settings, now))
	require.Zero(t, r.book.Pending())
	require.False(t, p.recordDispatch(&ev, plan, settings, now))
	require.False(t, j.ready())
	require.Equal(t, 1, count())
	j.dir = prior
	require.NoError(t, os.Remove(filepath.Join(prior, "cannot-append")))
	j.replay(t.Context())
	require.True(t, j.ready())
	require.True(t, j.append(ev))
	// On a new process the queue must be recovered from disk.
	j.pending.Store(0)
	// Interrupt the SQLite write after a successful, synced append.
	require.NoError(t, r.db.Exec("PRAGMA query_only=ON").Error)
	require.False(t, j.flush(t.Context()))
	require.False(t, j.ready())
	require.Equal(t, 1, count())
	require.NoError(t, r.db.Exec("PRAGMA query_only=OFF").Error)
	j.replay(t.Context())
	require.True(t, j.ready())
	require.Equal(t, 2, count())
	// Redelivering an already persisted dispatch may not increment the tally.
	require.True(t, j.append(ev))
	j.replay(t.Context())
	require.Equal(t, 2, count())
	require.Zero(t, j.pending.Load())
}

// Exercise dispatch persistence and catch-up in the disposable database
// matrix. Neither the synthetic records nor the allocation book escape.
func testPoolRecoveryMatrix(t *testing.T, run *poolRuntime) {
	t.Helper()
	tx := run.db.Begin()
	require.NoError(t, tx.Error)
	defer tx.Rollback()
	testGatewayDispatchAttemptResults(t, tx)
	r := newPoolRuntime(tx)
	now := run.now()
	r.now = func() time.Time { return now }
	r.view.Store(run.view.Load())
	r.until.Store(now.Add(time.Minute).Unix())
	j := &poolJournal{runtime: r, dir: t.TempDir()}
	for i, id := range []string{"first", "catch-up"} {
		seq := uint64(10 * (i + 1))
		j.beginRecovery(0)
		require.True(t, j.append(poolEvent{
			Phase: "dispatch", RequestID: id, DispatchID: id, PoolID: "K", Model: "test-journal",
			Stamp: now.UnixMilli(), Exposure: &pools.Exposure{Pool: "K", User: "owner", Seq: seq, At: now.UnixMilli()},
			Simulated: &pools.Exposure{Pool: "K", User: "owner", Seq: seq + 1, Shadow: true, At: now.UnixMilli()},
		}))
		j.replay(t.Context())
		require.True(t, j.ready())
		e, ok := r.book.Commit(nil, nil, 1, "K", "owner", false, r.view.Load().Settings, now)
		require.True(t, ok)
		require.Equal(t, seq+2, e.Seq)
	}
}

func TestPoolRecoveryDoesNotHoldStartupOrLease(t *testing.T) {
	r, old := fixtureAllocationJournal(t)
	t.Setenv("HC_V7_JOURNAL", old.dir)
	now := r.now()
	latest := pools.Exposure{Pool: "K", User: "owner", Seq: 38, At: now.UnixMilli()}
	require.True(t, old.append(poolEvent{
		Phase: "dispatch", RequestID: "restart", DispatchID: "restart-1",
		PoolID: "K", Stamp: latest.At, Exposure: &latest,
	}))

	// Hold the first replay before it borrows a connection. Opening the
	// journal and acquiring a new lease must both return during this wait.
	started, release := make(chan struct{}), make(chan struct{})
	require.NoError(t, r.db.Callback().Query().Before("gorm:query").Register("test:block_journal", func(tx *gorm.DB) {
		if tx.Statement.Table != "pool_records" {
			return
		}
		select {
		case <-started:
			return
		default:
			close(started)
			select {
			case <-release:
			case <-tx.Statement.Context.Done():
			}
		}
	}))
	j, err := openPoolJournal(r)
	require.NoError(t, err)
	defer j.close()
	r.ledger = j
	select {
	case <-started:
	case <-time.After(5 * time.Second):
		t.Fatal("recovery did not start")
	}
	require.False(t, j.ready())
	require.NoError(t, r.renew())
	require.NoError(t, r.renew())
	require.False(t, j.ready())
	settings := r.view.Load().Settings
	_, ok := r.book.Commit(nil, nil, 1, "K", "owner", false, settings, now)
	require.False(t, ok, "cannot allocate a new sequence before recovering the previous maximum")

	close(release)
	select {
	case <-r.wake:
	case <-time.After(5 * time.Second):
		t.Fatal("the new lease did not finish recovery or wake the planner")
	}
	require.True(t, j.ready())
	e, ok := r.book.Commit(nil, nil, 1, "K", "owner", false, settings, now)
	require.True(t, ok)
	require.Equal(t, latest.Seq+1, e.Seq)
}

type allocationReadFailure struct{}

func (allocationReadFailure) Read([]byte) (int, error) { return 0, io.ErrUnexpectedEOF }
func (allocationReadFailure) Close() error             { return nil }

func TestPoolAllocationEarlyExit(t *testing.T) {
	for _, reason := range []string{"precharge", "body", "canceled", "after_dispatch"} {
		t.Run(reason, func(t *testing.T) {
			r, j := fixtureAllocationJournal(t)
			c, _ := gin.CreateTestContext(httptest.NewRecorder())
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			c.Request = httptest.NewRequest(http.MethodPost, "/v1/chat/completions", nil).WithContext(ctx)
			now := r.now()
			price := int64(216000)
			plan := &pools.Snapshot{ID: "fixture", Pool: pools.Rapid, Model: "text", Version: 42, Rules: pools.Defaults(pools.Rapid).Rules, Revenue: &price, ValidUntil: now.Add(time.Minute).Unix(), Lanes: []pools.Lane{
				{Member: pools.Member{ID: 1, Revision: "a", Source: "single", Role: "primary"}, Cost: common.GetPointer(int64(80000)), Share: 1, Q: common.GetPointer(99.), Cache: common.GetPointer(90.), Final: common.GetPointer(100.), First: common.GetPointer(100.)},
			}}
			p := &poolRequest{id: "request-" + reason, tenant: VerifiedSubTenant{pool: "R", customer: "owner"}, runtime: r, model: "text", began: now, configVersion: 42}
			c.Set(poolContextKey, p)
			p.reservation = r.book.Reserve(plan, []int{1}, "owner", false, r.view.Load().Settings, now)
			require.NotNil(t, p.reservation)
			require.True(t, p.reservation.Normal)
			require.Equal(t, 1, r.book.Pending())
			run := func() error {
				// Same cleanup boundary as the V7 request middleware.
				defer FinishPoolRequest(c)
				switch reason {
				case "body":
					c.Request.Body = allocationReadFailure{}
					_, err := io.ReadAll(c.Request.Body)
					return err
				case "precharge":
					c.AbortWithStatus(http.StatusPaymentRequired)
					return errors.New("precharge aborted")
				case "canceled":
					cancel()
					return BeforePoolDispatch(c, c.Request, nil)
				default:
					_, ok := r.book.Commit(p.reservation, plan, 1, "R", "owner", false, r.view.Load().Settings, now)
					require.True(t, ok)
					e := poolEvent{Phase: "dispatch", PoolID: "R", Model: "text", Attempt: 1, DispatchID: "one", RequestID: p.id, First: true, Mode: pools.Active, Stamp: now.UnixMilli(), Version: 42, ChannelID: 1, Outcome: "pending", Cost: "pending"}
					require.True(t, j.append(e))
					p.last = &e
					cancel()
					return ctx.Err()
				}
			}
			require.Error(t, run())
			require.Zero(t, r.book.Pending())
			cancelPoolReservation(c)
			require.Zero(t, r.book.Pending())
			require.True(t, j.flush(t.Context()))
			var all []model.PoolRecord
			require.NoError(t, r.db.Order("id ASC").Find(&all).Error)
			want := 1
			if reason == "after_dispatch" {
				want = 2
				require.Equal(t, "dispatch", all[0].Kind)
			}
			require.Len(t, all, want)
			require.Equal(t, "final", all[want-1].Kind)
			var final poolEvent
			require.NoError(t, common.UnmarshalJsonStr(all[want-1].Document, &final))
			if reason == "after_dispatch" {
				require.Equal(t, "pending", final.Cost)
				require.Equal(t, "canceled", final.Outcome)
				require.Equal(t, 1, final.Attempt)
			} else {
				require.Empty(t, final.DispatchID)
				require.Zero(t, final.Attempt)
			}
		})
	}
}

// Rotate a real publication at the two boundaries around the durable intent.
// No original reservation or precharge may be reused for a different account.
func TestGatewayRefreshDuringDispatch(t *testing.T) {
	old := channelSchedulerEngine
	channelSchedulerEngine = scheduler.New(filepath.Join(t.TempDir(), "native.json"))
	t.Cleanup(func() { channelSchedulerEngine = old })
	_, err := channelSchedulerEngine.PatchConfig(common.GetPointer("auto"), nil)
	require.NoError(t, err)
	for _, stage := range []string{"precharge", "intent", "paused", "revoked", "rebalanced"} {
		t.Run(stage, func(t *testing.T) {
			r, j := fixtureAllocationJournal(t)
			r.operational, r.requireActive = true, true
			now := r.now()
			_, v := gatewaySample(now.UnixMilli())
			cfg := v.Configs["F"]
			policy := cfg.Models["alias"]
			policy.Mode = pools.Mode{Mode: pools.Active, RolloutBP: 10000}
			cfg.Models["alias"] = policy
			cfg.RoutingVersion = 4
			v.Configs["F"] = cfg
			first, next := evidencePlan(), evidencePlan()
			first.ID, next.ID = "selected", "refreshed"
			for _, plan := range []*pools.Snapshot{first, next} {
				plan.ShortApplied, plan.Status, plan.SettingsVersion, plan.Version = true, "ready", v.Settings.Version, cfg.RoutingVersion
				plan.ValidUntil = now.Unix() + 120
				for i := range plan.Lanes {
					lane := &plan.Lanes[i]
					lane.ValidUntil = plan.ValidUntil
					v.Catalog[lane.ID] = pools.CatalogEntry{ID: lane.ID, Revision: lane.Revision, Enabled: true, Supported: true, Models: []string{"alias"}, Mapping: map[string]string{"alias": "actual"}, Groups: []string{"flagship"}}
				}
			}
			publish := func(s *pools.Snapshot) {
				r.plans.Store(&poolPlanSet{Plans: map[poolKey]*pools.Snapshot{{"F", "alias"}: s}})
			}
			r.view.Store(v)
			publish(first)
			p := &poolRequest{runtime: r, initial: true, text: true, model: "alias", localToken: 22, id: "test-reconfirm",
				tenant: VerifiedSubTenant{pool: "F", customer: "affe0031", group: "flagship", generation: 1}}
			c, _ := gin.CreateTestContext(httptest.NewRecorder())
			c.Request = httptest.NewRequest("POST", "/v1/responses", nil)
			c.Set(poolContextKey, p)
			defer cancelPoolReservation(c)
			pick := p.initialChoice()
			require.NotNil(t, pick)
			id, _ := pick([]int{12, 13})
			require.Equal(t, 13, id)
			ev := poolEvent{Phase: "intent", RequestID: p.id, Attempt: 1, DispatchID: "dispatch", Stamp: now.UnixMilli(), PoolID: "F", Model: "alias", Mode: pools.Active,
				Actual: "actual", ChannelID: id, PlanID: first.ID, Revision: "local-3", Decision: "normal", Fresh: true, First: true, Version: cfg.RoutingVersion}
			if stage == "precharge" {
				publish(next)
			}
			require.True(t, p.confirmDispatch(c, &ev, cfg, p.plan(), now))
			require.True(t, j.append(ev))
			switch stage {
			case "paused":
				next.Lanes[1].Short = &pools.ShortWeight{State: &pools.ShortState{Mode: "stop"}}
			case "revoked":
				next.Lanes[1].Revision = "another"
			case "rebalanced":
				next.Lanes[0].Share, next.Lanes[1].Share = .9, .1
			}
			publish(next)
			if stage != "precharge" && stage != "intent" {
				require.False(t, p.confirmDispatch(c, &ev, cfg, next, now))
				cancelPoolReservation(c)
				require.Zero(t, r.book.Pending())
				return
			}
			require.True(t, p.confirmDispatch(c, &ev, cfg, next, now))
			require.True(t, p.recordDispatch(&ev, next, v.Settings, now))
			require.Zero(t, r.book.Pending())
			require.True(t, j.flush(t.Context()))
			var rows []model.PoolRecord
			require.NoError(t, r.db.Where("kind = ?", "dispatch").Find(&rows).Error)
			require.Len(t, rows, 1)
			var saved poolEvent
			require.NoError(t, common.UnmarshalJsonStr(rows[0].Document, &saved))
			require.Equal(t, first.ID, saved.SelectedPlan)
			require.Equal(t, next.ID, saved.PlanID)
			require.NotNil(t, saved.Exposure)
			require.Equal(t, id, saved.ChannelID)
		})
	}
}

// A fixed key reaching the boundary must use the next committed version,
// never an expired plan, even if a different pool publishes first.
func TestFixedGatewayPlanExpiry(t *testing.T) {
	old := channelSchedulerEngine
	channelSchedulerEngine = scheduler.New(filepath.Join(t.TempDir(), "native.json"))
	t.Cleanup(func() { channelSchedulerEngine = old })
	_, err := channelSchedulerEngine.PatchConfig(common.GetPointer("auto"), nil)
	require.NoError(t, err)
	for _, stage := range []string{"renewed", "unavailable", "group changed", "timeout", "client left"} {
		t.Run(stage, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				r := newPoolRuntime(nil)
				r.operational, r.requireActive = true, true
				r.ledger = &poolJournal{}
				r.ledger.replayed.Store(true)
				now := r.now()
				r.until.Store(now.Unix() + 24)
				_, v := gatewaySample(now.UnixMilli())
				cfg := v.Configs["F"]
				policy := cfg.Models["alias"]
				policy.Mode = pools.Mode{Mode: pools.Active, RolloutBP: 10000}
				policy.OnEvidence = true
				cfg.Models["alias"] = policy
				v.Configs["F"] = cfg
				expired, fresh := evidencePlan(), evidencePlan()
				expired.ValidUntil, fresh.ValidUntil = now.Unix(), now.Unix()+300
				for _, plan := range []*pools.Snapshot{expired, fresh} {
					plan.Version, plan.SettingsVersion, plan.Status = cfg.RoutingVersion, v.Settings.Version, "ready"
					for i := range plan.Lanes {
						l := &plan.Lanes[i]
						l.ValidUntil = plan.ValidUntil
						v.Catalog[l.ID] = pools.CatalogEntry{ID: l.ID, Revision: l.Revision, Enabled: true}
					}
				}
				expired.Lanes[0].Short = &pools.ShortWeight{UntilMS: now.UnixMilli() + 190}
				expired.Lanes[1].Short = &pools.ShortWeight{UntilMS: now.UnixMilli() + 705}
				publish := func(plan *pools.Snapshot) {
					r.publishPlans(&poolPlanSet{Updated: now.Add(-time.Minute), Plans: map[poolKey]*pools.Snapshot{{"F", "alias"}: plan}})
				}
				r.view.Store(v)
				publish(expired)
				at := r.plans.Load().nextExpiry(now.Add(-time.Minute))
				require.Equal(t, expired.Lanes[1].Short.UntilMS, at.UnixMilli())
				require.True(t, r.plans.Load().nextExpiry(at).IsZero())
				p := &poolRequest{runtime: r, localToken: 22, tenant: VerifiedSubTenant{
					pool: "F", group: "flagship", generation: 1, customer: "affe0031"}}
				c, _ := gin.CreateTestContext(httptest.NewRecorder())
				ctx, cancel := context.WithCancel(t.Context())
				defer cancel()
				c.Request = httptest.NewRequestWithContext(ctx, "POST", "/v1/chat/completions", strings.NewReader(`{"model":"alias","messages":[]}`))
				c.Set(poolContextKey, p)
				c.Set("token_model_limit", map[string]bool{"alias": true})
				common.SetContextKey(c, constant.ContextKeyUsingGroup, "flagship")
				done := make(chan error, 1)
				go func() { done <- PreparePoolRequest(c, "alias") }()
				synctest.Wait()
				publish(expired)
				synctest.Wait()
				require.Empty(t, done)
				switch stage {
				case "renewed":
					publish(fresh)
					require.NoError(t, <-done)
					require.Same(t, fresh, p.plan())
				case "unavailable":
					fresh.Plan = nil
					publish(fresh)
					require.ErrorIs(t, <-done, ErrFixedPlanUnavailable)
				case "group changed":
					next := *v
					next.Configs = map[string]pools.Config{}
					r.view.Store(&next)
					publish(fresh)
					require.ErrorIs(t, <-done, ErrFixedPlanUnavailable)
				case "client left":
					cancel()
					require.ErrorIs(t, <-done, context.Canceled)
				case "timeout":
					require.ErrorIs(t, <-done, ErrFixedPlanUnavailable)
				}
			})
		})
	}
}
