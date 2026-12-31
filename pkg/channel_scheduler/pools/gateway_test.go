package pools

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestGatewayPresetMatrix(t *testing.T) {
	basis := AllocationBasis{Quality: []float64{.7, .3, 0}, Calibrated: []float64{.4, .4, .2}, Economy: []float64{.2, .5, .3}}
	want := map[string]AllocationWeights{Conservative: {70, 20, 10}, Balanced: {35, 40, 25}, Aggressive: {10, 20, 70}, Original: {0, 100, 0}}
	distinct := map[ShortPolicy]bool{}
	for _, pool := range IDs {
		base := ShortDefaults(pool)
		for _, profile := range []string{Conservative, Balanced, Aggressive, Original} {
			t.Run(pool+"/"+profile, func(t *testing.T) {
				p, ok := ShortPreset(pool, profile)
				require.True(t, ok)
				require.True(t, p.Valid())
				w, ok := ProfileWeights(profile)
				require.True(t, ok)
				require.Equal(t, want[profile], w)
				actual := basis.SharesFor(profile)
				require.Len(t, actual, 3)
				assert.InDelta(t, 1., actual[0]+actual[1]+actual[2], 1e-10)
				assert.InDelta(t, (.7*float64(w.Quality)+.4*float64(w.Calibrated)+.2*float64(w.Economy))/100, actual[0], 1e-12)
				if profile == Original || profile == Balanced {
					require.Equal(t, base, p)
				}
				if profile != Original {
					require.False(t, distinct[p])
					distinct[p] = true
				}
				if profile == Conservative {
					assert.Greater(t, p.Alpha, base.Alpha)
					assert.Less(t, p.Step, base.Step)
					assert.Less(t, p.FastCap, base.FastCap)
				}
				if profile == Aggressive {
					assert.Greater(t, p.Step, base.Step)
					assert.Equal(t, base.OpenN, p.OpenN)
				}
				assert.Equal(t, base.FastN, p.FastN)
				assert.Equal(t, base.StopN, p.StopN)
				assert.Equal(t, base.StopX, p.StopX)
				for i := 1; i <= 100; i++ {
					assert.GreaterOrEqual(t, p.Curve(float64(i)), p.Curve(float64(i-1)))
				}
				var prior *ShortState
				for i := 0; i < p.StopN; i++ {
					s, err := p.Observe(prior, 0, false)
					require.NoError(t, err)
					prior = &s
				}
				require.Equal(t, "stop", prior.Mode)
				require.Zero(t, prior.H)
				for i := 1; i < p.OpenN; i++ {
					s, err := p.Observe(prior, 100, false)
					require.NoError(t, err)
					require.Zero(t, s.H)
					prior = &s
				}
				recovered, err := p.Observe(prior, 100, false)
				require.NoError(t, err)
				require.Greater(t, recovered.H, 0.)
				require.LessOrEqual(t, recovered.H, float64(p.Step))
				for i := 0; i < 12; i++ {
					recovered, err = p.Observe(&recovered, 100, false)
					require.NoError(t, err)
				}
				assert.Equal(t, 100., recovered.H)
			})
		}
	}
	require.Len(t, distinct, 9)
	for _, tc := range []struct {
		pool       string
		stop, step int
	}{{Rapid, 3, 65}, {Flagship, 2, 50}, {Official, 1, 40}} {
		cfg := Empty(tc.pool)
		def, ok := ShortPreset(tc.pool, Balanced)
		require.True(t, ok)
		assert.Equal(t, tc.stop, def.StopN)
		assert.Equal(t, tc.step, def.Step)
		over, ok := ShortPreset(tc.pool, Aggressive)
		require.True(t, ok)
		cfg.Short = &def
		cfg.Profile = Balanced
		cfg.Models["model"] = ModelConfig{Profile: Aggressive, Short: &over}
		assert.Equal(t, over, cfg.ShortFor("model"))
		assert.Equal(t, Aggressive, cfg.SelectedProfile("model"))
		cfg.Models["model"] = ModelConfig{}
		assert.Equal(t, def, cfg.ShortFor("model"))
		assert.Equal(t, Balanced, cfg.SelectedProfile("model"))
	}
	_, ok := ShortPreset("unknown", Balanced)
	require.False(t, ok)
	_, ok = ShortPreset(Rapid, InheritProfile)
	require.False(t, ok)
}

func TestGatewayShortProjectionOnConcentratedPlan(t *testing.T) {
	for _, group := range IDs {
		t.Run(group, func(t *testing.T) {
			p := testPlan(group, 1, 0)
			p.Scale = 1000000
			p.Plan = &Result{Basis: &AllocationBasis{}, Shares: []float64{1, 0}, CachePlan: ptr(80.), Projected: ptr(90.)}
			p.Lanes[0].Reason = "eligible"
			backup := &p.Lanes[1]
			backup.Reason, backup.LowSample, backup.QualitySource, backup.Quality = "lower_delivery_tier", true, "dmit_dual", "normal"
			// Old records must keep the exact historical projection.
			v, err := p.ProjectQuality(t.Context(), p.Plan.Shares, []float64{8, 100})
			require.NoError(t, err)
			require.Equal(t, []float64{1, 0}, v)
			p.Projection = 2
			for _, h := range []float64{100, 8, 0, 50} {
				v, err := p.ProjectQuality(t.Context(), p.Plan.Shares, []float64{h, 100})
				require.NoError(t, err)
				require.InDeltaSlice(t, []float64{h / 100, 1 - h/100}, v, 1e-8)
				p.ShortApplied = true
				for i := range p.Lanes {
					p.Lanes[i].Share = v[i]
					p.Lanes[i].Short = &ShortWeight{Base: p.Plan.Shares[i], State: &ShortState{H: []float64{h, 100}[i]}, Standby: i == 1 && v[i] > 0}
				}
				b := NewBook()
				totals := []int{0, 0}
				for range 100 {
					s := DefaultSettings()
					r := b.Reserve(p, []int{1, 2}, "test", false, s, instant)
					require.NotNil(t, r)
					require.True(t, r.Normal)
					if r.ID == 2 {
						require.Equal(t, "quality_standby", r.Reason)
					}
					_, ok := b.Commit(r, p, r.ID, group, "test", false, s, instant)
					require.True(t, ok)
					totals[r.ID-1]++
				}
				assert.Equal(t, []int{int(h), 100 - int(h)}, totals)
			}
			// A regular two-lane target remains exactly b*H/sum(b*H).
			backup.Reason, backup.LowSample = "eligible", false
			share, err := p.ProjectQuality(t.Context(), []float64{.30, .70}, []float64{50, 100})
			require.NoError(t, err)
			require.InDeltaSlice(t, []float64{.15 / .85, .70 / .85}, share, 1e-8)
		})
	}
}

func TestGatewayStandbyHonorsEligibilityAndLimits(t *testing.T) {
	p := testPlan(Flagship, 1, 0)
	p.Scale, p.Projection = 1000000, 2
	p.Plan = &Result{Basis: &AllocationBasis{}, Shares: []float64{1, 0}}
	valid := p.Lanes[1]
	valid.Reason, valid.LowSample, valid.QualitySource, valid.Quality = "lower_delivery_tier", true, "dmit_dual", "normal"
	for _, invalid := range []func(*Lane){
		func(l *Lane) { l.Reason = "technical_hold" }, func(l *Lane) { l.Reason = "credential_changed" },
		func(l *Lane) { l.Reason = "pool_drain" }, func(l *Lane) { l.Role = "reserve" },
		func(l *Lane) { l.Cost = ptr(*p.Revenue + 1) }, func(l *Lane) { l.Cost = ptr(*p.Revenue) },
		func(l *Lane) { l.Final = ptr(90.) }, func(l *Lane) { l.First = ptr(70.) },
		func(l *Lane) { l.Q = ptr(70.) }, func(l *Lane) { l.Bad = true }, func(l *Lane) { l.Cache = nil },
		func(l *Lane) { l.QualitySource = "" }, func(l *Lane) { l.New = true },
	} {
		p.Lanes[1] = valid
		invalid(&p.Lanes[1])
		_, err := p.ProjectQuality(t.Context(), p.Plan.Shares, []float64{0, 100})
		require.ErrorIs(t, err, ErrNoPlan)
	}
	p.Lanes[1] = valid
	p.Lanes[1].Cache = ptr(70.)
	v, err := p.ProjectQuality(t.Context(), p.Plan.Shares, []float64{8, 100})
	require.NoError(t, err)
	assert.InDeltaSlice(t, []float64{.5, .5}, v, 1e-8, "protect the 80 percent cache floor")
	_, err = p.ProjectQuality(t.Context(), p.Plan.Shares, []float64{0, 100})
	require.ErrorIs(t, err, ErrNoPlan)
}

func TestGatewayRecordsOnlyCommittedPlacements(t *testing.T) {
	s, b := DefaultSettings(), NewBook()
	p := testPlan(Flagship, .6, .4)
	p.ShortApplied = true
	reserve := func() *Reservation {
		t.Helper()
		r := b.Reserve(p, []int{1, 2}, "user", false, s, instant)
		require.NotNil(t, r)
		require.True(t, r.Normal)
		return r
	}
	persist := func(r *Reservation, write func(Exposure) bool) bool {
		return b.CommitRecorded(r, p, r.ID, p.Pool, "user", s, instant, write)
	}
	orphan := reserve()
	p.ID = "paused-during-precharge"
	require.False(t, persist(orphan, func(Exposure) bool {
		t.Fatal("obsolete selection reached the journal")
		return false
	}))
	b.Cancel(orphan)
	failed := reserve()
	require.Equal(t, orphan.ID, failed.ID)
	require.False(t, persist(failed, func(Exposure) bool { return false }))
	require.Zero(t, b.Pending())
	slow := reserve()
	require.Equal(t, failed.ID, slow.ID, "a failed record must not spend a placement")
	var earlier, later Exposure
	require.True(t, persist(slow, func(e Exposure) bool {
		earlier = e
		// A second placement completes while the first one is still being
		// recorded. Journal I/O cannot hold the allocator lock.
		require.Equal(t, 1, b.Pending())
		fast := reserve()
		require.NotEqual(t, slow.ID, fast.ID)
		return persist(fast, func(next Exposure) bool {
			later = next
			return true
		})
	}))
	require.Zero(t, b.Pending())
	require.Less(t, earlier.Seq, later.Seq)
	b.Restore([]Exposure{later, earlier}, s, instant)
	totals, user := b.counts(Flagship, "user", false, s, instant, nil)
	require.Equal(t, 2, totals.n)
	require.Equal(t, totals, user)
	retry := reserve()
	require.Equal(t, slow.ID, retry.ID)
	b.Cancel(retry)
}

func TestGatewayReconfirmPlacement(t *testing.T) {
	s := DefaultSettings()
	for _, tc := range []struct {
		name   string
		mutate func(*Snapshot)
		allow  bool
	}{
		{"refresh", func(p *Snapshot) { p.Lanes[0].TechnicalN++ }, true},
		{"still_selected", func(p *Snapshot) { p.Lanes[0].Share, p.Lanes[1].Share = .65, .35 }, true},
		{"different_winner", func(p *Snapshot) { p.Lanes[0].Share, p.Lanes[1].Share = .10, .90 }, false},
		{"price", func(p *Snapshot) { p.Lanes[0].Cost = ptr(*p.Revenue + 1) }, false},
		{"paused", func(p *Snapshot) { p.Lanes[0].Reason = "paused" }, false},
		{"zero", func(p *Snapshot) { p.Lanes[0].Share = 0 }, false},
		{"expired", func(p *Snapshot) { p.ValidUntil = instant.Unix() }, false},
		{"revision", func(p *Snapshot) { p.Lanes[0].Revision = "changed" }, false},
		{"changed_profile", func(p *Snapshot) { p.Version++ }, false},
		{"settings", func(p *Snapshot) { p.SettingsVersion++ }, false},
		{"mapping", func(p *Snapshot) { p.Mapping = "changed" }, false},
		{"generation", func(p *Snapshot) { p.Generation++ }, false},
		{"different_model", func(p *Snapshot) { p.Model = "another" }, false},
		{"different_pool", func(p *Snapshot) { p.Pool = Official }, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			b := NewBook()
			old, p := testPlan(Flagship, .6, .4), testPlan(Flagship, .6, .4)
			old.ShortApplied, p.ShortApplied = true, true
			old.SettingsVersion, p.SettingsVersion = s.Version, s.Version
			p.ID = "new"
			tc.mutate(p)
			ids := []int{1, 2}
			r := b.Reserve(old, ids, "user", false, s, instant)
			require.NotNil(t, r)
			require.Equal(t, 1, r.ID)
			ids[0] = 2 // the original native candidate buffer can be reused
			next := b.Reconfirm(r, p, "user", s, instant)
			b.Cancel(r)
			require.Equal(t, tc.allow, next != nil)
			if next != nil {
				require.Equal(t, r.ID, next.ID)
				require.Equal(t, p.ID, next.PlanID)
				require.Equal(t, 1, b.Pending())
				require.True(t, b.CommitRecorded(next, p, 1, p.Pool, "user", s, instant, func(e Exposure) bool { return true }))
				require.Nil(t, b.Reconfirm(r, p, "user", s, instant))
			}
			require.Zero(t, b.Pending())
			m, _ := b.counts(old.Pool, "user", false, s, instant, nil)
			expected := 0
			if tc.allow {
				expected = 1
			}
			require.Equal(t, expected, m.n)
			retry := b.Reserve(old, []int{1, 2}, "user", false, s, instant)
			require.NotNil(t, retry)
			if tc.allow && tc.name == "refresh" {
				require.Equal(t, 2, retry.ID, "do not spend the same share twice")
			}
			b.Cancel(retry)
		})
	}
}
