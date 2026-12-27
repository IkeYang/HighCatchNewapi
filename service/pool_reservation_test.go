package service

import (
	"testing"
	"time"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/model"
	"github.com/QuantumNous/new-api/pkg/channel_scheduler/pools"
	"github.com/stretchr/testify/require"
	"gorm.io/gorm"
)

// Run against each disposable matrix database. No transport, real producer
// or customer request is involved. The same lease protects both job types.
func testBudgetContentionAndLease(t *testing.T, r *poolRuntime, db *gorm.DB, cid int) {
	t.Helper()
	t.Setenv("HC_V7_DISABLE_PROBES", "false")
	clock := time.Date(2036, 11, 29, 23, 59, 50, 0, pools.Shanghai)
	at := clock
	r.now = func() time.Time { return at }
	require.NoError(t, r.renew())
	v := *r.view.Load()
	v.Settings.Budget = true
	v.Settings.Upper = 100
	r.view.Store(&v)
	rev := v.Catalog[cid].Revision
	require.NotEmpty(t, rev)
	require.True(t, v.Catalog[cid].Enabled)
	const realModel = "test-actual"
	add := func(id string) {
		t.Helper()
		fact := PoolExtra{Amount: v.Settings.Upper, Currency: v.Settings.Currency, Expires: clock.Add(10 * time.Second), Reason: "fixture limit", Actor: 1}
		require.NoError(t, r.transaction(func(tx *gorm.DB) error {
			return storePoolRecord(tx, model.PoolRecord{Kind: "extra", KeyHash: poolHash("quota", id), Stamp: clock.Unix()}, fact)
		}))
	}
	queue := func(round string) {
		t.Helper()
		require.NoError(t, r.transaction(func(tx *gorm.DB) error {
			return r.queueRecheck(tx, pools.Event{Pool: "R", Channel: cid, Revision: rev, Actual: realModel, Round: round, TestSet: "old"}, 2)
		}))
	}
	get := func(day time.Time) pools.Budget {
		t.Helper()
		b, err := r.budget(db, day)
		require.NoError(t, err)
		return b
	}
	type attempt struct {
		owner poolMachine
		claim *PoolClaim
		idle  model.PoolProbe
		err   error
	}
	compete := func(left, right string) []attempt {
		start := make(chan struct{})
		result := make(chan attempt, 2)
		for _, worker := range []string{left, right} {
			go func() {
				<-start
				machine := poolMachine{ID: worker, Channels: []int{cid}, Models: []string{realModel}, Pools: []string{"R"}}
				x := attempt{owner: machine}
				x.err = r.transaction(func(tx *gorm.DB) error {
					var err error
					if worker == "idle" {
						x.idle, err = r.reserve(tx, "idle", cid, rev, v.Settings.Upper, at)
					} else {
						x.claim, err = r.claim(tx, machine, PoolJobCommand{Worker: worker, Models: machine.Models, Upper: v.Settings.Upper})
					}
					return err
				})
				result <- x
			}()
		}
		close(start)
		got := []attempt{<-result, <-result}
		winners := []attempt{}
		for _, x := range got {
			require.NoError(t, x.err)
			if x.claim != nil && x.claim.PoolJob != nil || x.idle.State == "reserved" {
				winners = append(winners, x)
			}
		}
		return winners
	}
	// An idempotent queue and two consumers cannot claim the last round twice.
	queue("one")
	queue("one")
	require.Empty(t, compete("a", "b"))
	require.Zero(t, get(at).Pending)
	add("first")
	winners := compete("a", "b")
	require.Len(t, winners, 1)
	w := winners[0]
	require.NotNil(t, w.claim)
	require.Equal(t, int64(100), get(at).Pending)
	start := func() error {
		return r.transaction(func(tx *gorm.DB) error {
			return r.startJob(tx, w.owner, PoolJobCommand{Worker: w.owner.ID, Job: w.claim.ID, Lease: w.claim.Lease, Reservation: w.claim.Reservation})
		})
	}
	require.NoError(t, start())
	require.ErrorContains(t, start(), "invalid_lease")
	queue("two")
	require.Empty(t, compete("idle", "b"))
	add("second")
	require.Len(t, compete("idle", "a"), 1)
	b := get(clock)
	require.Zero(t, b.Available)
	require.Equal(t, int64(200), b.Pending)
	require.False(t, b.Over)
	require.Greater(t, b.Deferred, int64(0))
	// A late settlement is attributed to the original day. An unstarted
	// reservation expires, and the next day's budget never inherits its charge.
	at = clock.Add(2 * time.Minute)
	require.NoError(t, r.renew())
	require.NoError(t, r.transaction(func(tx *gorm.DB) error {
		if err := r.expireReservations(tx, at); err != nil {
			return err
		}
		evt := pools.Event{Channel: cid, Revision: rev, Actual: realModel, Job: w.claim.ID, TestSet: "new", Reservation: w.claim.Reservation, Currency: v.Settings.Currency, Category: "probe", Paid: common.GetPointer(int64(65))}
		reason, err := r.settleProbe(tx, evt, true, &w.owner)
		if err != nil {
			return err
		}
		if reason != "" {
			return ErrProbeDeferred
		}
		// The supplier's repeated charge replaces its estimate instead of adding it.
		evt.Job = ""
		_, err = r.settleProbe(tx, evt, true, nil)
		return err
	}))
	yesterday, today := get(clock), get(at)
	require.Equal(t, int64(65), yesterday.Paid)
	require.Zero(t, yesterday.Pending)
	require.Zero(t, today.Paid)
	require.Zero(t, today.Pending)
	require.Zero(t, today.Extra)
	require.Zero(t, today.Business)
	require.Zero(t, today.Available)
	var count int64
	require.NoError(t, db.Model(&model.PoolJob{}).Where("state = ?", "complete").Count(&count).Error)
	require.Equal(t, int64(1), count)
	// Simulate loss of the primary lease between a worker's cached leader
	// check and its database reservation. The old process must not enter fn.
	contender := newPoolRuntime(db)
	contender.now = func() time.Time { return at }
	require.ErrorIs(t, contender.renew(), model.ErrPoolStandby)
	previous := r.epoch.Load()
	at = at.Add(time.Minute)
	require.NoError(t, contender.renew())
	require.Greater(t, contender.epoch.Load(), previous)
	entered := false
	err := r.transaction(func(*gorm.DB) error { entered = true; return nil })
	require.ErrorIs(t, err, model.ErrPoolStandby)
	require.False(t, entered)
	require.ErrorIs(t, r.renew(), model.ErrPoolStandby)
	require.False(t, r.leader())
	require.True(t, contender.leader())
	for _, m := range r.poolInfo(r.view.Load(), "R", false).Effective {
		require.Equal(t, pools.Off, m)
	}
	t.Log("budget and lease: two workers, idle vs quality, additional budget, midnight settlement, expiry, takeover passed")
}
