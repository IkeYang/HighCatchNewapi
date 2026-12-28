package pools

import (
	"os"
	"testing"

	"github.com/QuantumNous/new-api/common"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// Frozen v3 reference rows, independently produced by the supplied offline JS:
// x, S, C, h, fast, bad, good, mode, entered, A%, B%.
func TestShortReferenceVectors(t *testing.T) {
	raw, err := os.ReadFile("testdata/short_vectors.json")
	require.NoError(t, err)
	var cases []struct {
		Pool string
		Rows [][]any
	}
	require.NoError(t, common.Unmarshal(raw, &cases))
	require.Len(t, cases, 24)
	for i, tc := range cases {
		policy := ShortDefaults(tc.Pool)
		var old *ShortState
		for j, row := range tc.Rows {
			require.Len(t, row, 11)
			state, err := policy.Observe(old, int(row[0].(float64)), false)
			require.NoError(t, err)
			old = &state
			for k, v := range []float64{state.S, state.C, state.H, float64(state.Fast), float64(state.Bad), float64(state.Good)} {
				assert.InDelta(t, row[k+1], v, 1e-8, "case %d step %d field %d", i, j, k)
			}
			assert.Equal(t, row[7], state.Mode)
			assert.Equal(t, row[8], state.Entered)
			target := QualityTarget([]float64{.3, .7}, []float64{state.H, 100})
			require.Len(t, target, 2)
			assert.InDelta(t, row[9], target[0]*100, 1e-8)
			assert.InDelta(t, row[10], target[1]*100, 1e-8)
		}
	}
}

func TestShortIndependentZeroThresholds(t *testing.T) {
	for n := 1; n <= 5; n++ {
		p := ShortDefaults(Flagship)
		p.StopN, p.StopX, p.FastN, p.FastX = n, 0, n, 0
		var old *ShortState
		for i := range n + 1 {
			step, err := p.Observe(old, 0, false)
			require.NoError(t, err)
			require.Equal(t, i >= n-1, step.Mode == "stop")
			require.Equal(t, i == n-1, step.Entered)
			old = &step
		}
		p.FastOn, p.StopOn = false, false
		low, err := p.Observe(nil, 0, false)
		require.NoError(t, err)
		require.Equal(t, 2., low.H)
	}
	for _, invalid := range []float64{0, .049, .333, 1.01} {
		p := ShortDefaults(Rapid)
		p.Alpha = invalid
		assert.False(t, p.Valid())
	}
	require.Nil(t, QualityTarget(nil, nil))
	require.Nil(t, QualityTarget([]float64{1}, []float64{0}))
	require.Equal(t, []float64{1}, QualityTarget([]float64{1}, []float64{1}))
	require.InDeltaSlice(t, []float64{.3, .7}, QualityTarget([]float64{30, 70}, []float64{8, 8}), 1e-8)
}

func TestShortProjectionAndDispatch(t *testing.T) {
	for _, id := range IDs {
		p := testPlan(id, .01, .99)
		p.Scale = 1000000
		p.Plan = &Result{Basis: &AllocationBasis{}, Shares: []float64{.01, .99}, CachePlan: ptr(80.), Projected: ptr(89.)}
		switch id {
		case Flagship:
			p.Lanes[0].Bad = true
		case Official:
			p.Lanes[0].Q = ptr(96.)
		case Rapid:
			p.Lanes[0].Cache = ptr(50.)
		}
		shares, err := p.ProjectQuality(t.Context(), p.Plan.Shares, []float64{100, 1})
		require.NoError(t, err)
		assert.InDelta(t, map[string]float64{Rapid: .01, Flagship: .2, Official: .05}[id], shares[0], 1e-8)
		_, err = p.ProjectQuality(t.Context(), p.Plan.Shares, []float64{0, 0})
		require.ErrorIs(t, err, ErrNoPlan)
	}
	p := testPlan(Flagship, 1, 0)
	p.Scale = 1000000
	p.Plan = &Result{Basis: &AllocationBasis{}, Shares: []float64{1, 0}}
	p.Lanes[1].Reason = "zero_target"
	shares, err := p.ProjectQuality(t.Context(), p.Plan.Shares, []float64{0, 100})
	require.NoError(t, err)
	assert.Equal(t, []float64{0, 1}, shares)
	p.Lanes[1].Reason = "pool_drain"
	_, err = p.ProjectQuality(t.Context(), p.Plan.Shares, []float64{0, 100})
	require.ErrorIs(t, err, ErrNoPlan)
	p.ShortApplied = true
	for i := range p.Lanes {
		p.Lanes[i].Short = &ShortWeight{Base: p.Lanes[i].Share, State: &ShortState{Mode: "stop"}}
		p.Lanes[i].Share = 0
	}
	b := NewBook()
	r := b.Reserve(p, []int{1}, "customer", false, DefaultSettings(), instant)
	require.NotNil(t, r)
	assert.Equal(t, "quality_rescue", r.Reason)
	assert.False(t, r.Normal)
	assert.Equal(t, 1, r.ID)
	p.ID = "new"
	_, ok := b.Commit(r, p, 1, Flagship, "customer", false, DefaultSettings(), instant)
	assert.False(t, ok)
	b.Cancel(r)
	assert.Zero(t, b.Pending())
}

func TestShortFallbackAndDebt(t *testing.T) {
	s, b := DefaultSettings(), NewBook()
	p := testPlan(Flagship, .30, .70)
	p.ShortApplied = true
	// The first session goes to B. A has a positive debt that would otherwise
	// be carried into the new plan.
	r := b.Reserve(p, []int{1, 2}, "a", false, s, instant)
	require.Equal(t, 2, r.ID)
	_, ok := b.Commit(r, p, 2, Flagship, "a", false, s, instant)
	require.True(t, ok)
	p.Lanes[0].Share, p.Lanes[1].Share = .01, .99
	for range 40 {
		r = b.Reserve(p, []int{1, 2}, "a", false, s, instant)
		require.Equal(t, 2, r.ID)
		_, ok = b.Commit(r, p, 2, Flagship, "a", false, s, instant)
		require.True(t, ok)
	}
	p = testPlan(Flagship, 0, 0, 0)
	p.ShortApplied = true
	p.Lanes[0].Short = &ShortWeight{State: &ShortState{Mode: "stop"}}
	p.Lanes[1].Reason = "zero_weight"
	p.Revenue = nil
	r = b.Reserve(p, []int{1, 2, 3}, "a", false, s, instant)
	require.Equal(t, 3, r.ID)
	require.False(t, r.Normal)
	b.Cancel(r)
	// A stale plan must continue to use V7's admitted rescue candidates,
	// with no ETA or full score inferred from an expired observation.
	p.ValidUntil = instant.Unix()
	r = b.Reserve(p, []int{3}, "a", false, s, instant)
	require.False(t, r.Normal)
	_, ok = b.Commit(r, p, 3, Flagship, "a", false, s, instant)
	require.True(t, ok)
}
