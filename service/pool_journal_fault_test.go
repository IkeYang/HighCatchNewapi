package service

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/model"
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
	require.True(t, j.append(ev))
	require.True(t, j.flush())
	require.Equal(t, 1, count())
	// Simulate failed disk append using a non-directory parent inside t.TempDir.
	prior := j.dir
	j.dir = filepath.Join(prior, "cannot-append")
	require.NoError(t, os.WriteFile(j.dir, []byte("test"), 0600))
	ev.RequestID = "second"
	ev.DispatchID = "second-dispatch"
	require.False(t, j.append(ev))
	require.False(t, j.ready())
	require.Equal(t, 1, count())
	j.dir = prior
	require.NoError(t, os.Remove(filepath.Join(prior, "cannot-append")))
	j.replay()
	require.True(t, j.ready())
	require.True(t, j.append(ev))
	// Interrupt the SQLite write after a successful, synced append.
	require.NoError(t, r.db.Exec("PRAGMA query_only=ON").Error)
	require.False(t, j.flush())
	require.False(t, j.ready())
	require.Equal(t, 1, count())
	require.NoError(t, r.db.Exec("PRAGMA query_only=OFF").Error)
	j.replay()
	require.True(t, j.ready())
	require.Equal(t, 2, count())
	// Redelivering an already persisted dispatch may not increment the tally.
	require.True(t, j.append(ev))
	j.replay()
	require.Equal(t, 2, count())
	require.Zero(t, j.pending.Load())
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
			require.True(t, j.flush())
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
