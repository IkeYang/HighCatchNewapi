package pools

import (
	"context"
	"os"
	"testing"

	"github.com/QuantumNous/new-api/common"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestGoldenV6(t *testing.T) {
	raw, err := os.ReadFile("testdata/v6-golden.json")
	require.NoError(t, err)
	var cases []struct {
		Code     string
		Input    Input
		Expected Result
	}
	require.NoError(t, common.Unmarshal(raw, &cases))
	require.Len(t, cases, 20)
	type exported struct {
		Code string `json:"code"`
		Result
	}
	var actual []exported
	for _, tc := range cases {
		t.Run(tc.Code, func(t *testing.T) {
			got, err := Solve(t.Context(), tc.Input)
			require.NoError(t, err)
			actual = append(actual, exported{tc.Code, got})
			expected := tc.Expected
			assert.Equal(t, expected.Status, got.Status)
			assert.InDeltaSlice(t, expected.Shares, got.Shares, 1e-6)
			a, b := expected.Metrics, got.Metrics
			assert.InDeltaSlice(t, []float64{a.Q, a.Cache, a.S, a.Cost, a.Risk}, []float64{b.Q, b.Cache, b.S, b.Cost, b.Risk}, 1e-6)
			for _, v := range [][2]*float64{{a.Full, b.Full}, {expected.CachePlan, got.CachePlan}, {expected.Projected, got.Projected}} {
				if v[0] == nil {
					assert.Nil(t, v[1])
					continue
				}
				require.NotNil(t, v[1])
				assert.InDelta(t, *v[0], *v[1], 1e-6)
			}
		})
	}
	if path := os.Getenv("HC_V7_PLAN_OUTPUT"); path != "" && !t.Failed() {
		b, err := common.Marshal(actual)
		require.NoError(t, err)
		require.NoError(t, os.WriteFile(path, b, 0600))
	}
}

func TestTransparentProfiles(t *testing.T) {
	price := .216
	in := Input{Group: Rapid, Price: &price, Accounts: []Account{
		{ID: "974", Source: "strong", Q: 100, Cache: 90, S: 99, Cost: .08, State: "normal"},
		{ID: "982", Source: "weak", Q: 80, Cache: 80, S: 99, Cost: .08, State: "normal"},
		{ID: "1007", Source: "cheap", Q: 95, Cache: 90, S: 99, Cost: .07, State: "normal"},
		{ID: "1021", Source: "other", Q: 95, Cache: 90, S: 99, Cost: .075, State: "normal"},
		{ID: "offline", Q: 100, Cache: 100, S: 100, Cost: .001, State: "down"},
		{ID: "loss", Q: 100, Cache: 100, S: 100, Cost: .99, State: "normal"},
	}}
	for _, tc := range []struct {
		id        string
		high, low float64
	}{
		{Original, 0, 1}, {Conservative, .70, .30}, {Balanced, .35, .65}, {Aggressive, .10, .90},
	} {
		t.Run(tc.id, func(t *testing.T) {
			in.Profile = tc.id
			out, err := SolveRapidJoint(t.Context(), []RapidDemand{{Input: in, Starts: 10, Currency: "CNY", PriceScale: 1}}, 0, 0)
			require.NoError(t, err)
			require.Len(t, out, 1)
			result := out[0]
			require.Equal(t, tc.id, result.Profile)
			require.Equal(t, []string{"", "below_quality_floor", "", "", "", ""}, result.Basis.Blocked)
			require.InDeltaSlice(t, []float64{tc.high, 0, tc.low, 0, 0, 0}, result.Shares, 1e-8)
			require.InDelta(t, 95+5*tc.high, result.Metrics.Q, 1e-7)
			require.InDelta(t, .07+.01*tc.high, result.Metrics.Cost, 1e-8)
			require.InDelta(t, 90, *result.Projected, 1e-7)
			require.InDeltaSlice(t, result.Shares, result.Basis.SharesFor(tc.id), 1e-8)
			alone, err := Solve(t.Context(), in)
			require.NoError(t, err)
			require.InDeltaSlice(t, result.Shares, alone.Shares, 1e-8)
		})
	}
	in.Profile = "unstable"
	_, err := Solve(t.Context(), in)
	require.ErrorIs(t, err, ErrInvalidProfile)
	in.Profile = Balanced
	in.Fixed = []float64{1, 0, 0, 0, 0, 0}
	fixed, err := Solve(t.Context(), in)
	require.NoError(t, err)
	require.Nil(t, fixed.Basis)
	require.Equal(t, in.Fixed, fixed.Shares)
}

func TestProfileBasesRespectExistingGuardrails(t *testing.T) {
	price := .30
	for _, group := range IDs {
		in := Input{Group: group, Price: &price, Profile: Conservative, Accounts: []Account{
			{ID: "a", Source: "same", Q: 100, Cache: 99, S: 100, Cost: .15, State: "normal"},
			{ID: "b", Source: "same", Q: 99.5, Cache: 97, S: 100, Cost: .15, State: "normal"},
			{ID: "c", Source: "independent", Q: 100, Cache: 96, S: 100, Cost: .19, State: "normal"},
			{ID: "expired", Source: "x", Q: 100, Cache: 99, S: 100, Cost: .03, State: "down"},
			{ID: "new", Source: "new", Q: 100, Cache: 99, S: 100, Cost: .02, State: "new"},
			{ID: "held", Source: "unstable", Q: 100, Cache: 99, S: 100, Cost: .001, State: "bad"},
		}}
		result, err := Solve(t.Context(), in)
		require.NoError(t, err)
		require.InDeltaSlice(t, []float64{.25, .25, .5, 0, 0, 0}, result.Basis.Quality, 1e-8)
		for _, profile := range []string{Original, Conservative, Balanced, Aggressive} {
			in.Profile = profile
			other, err := Solve(t.Context(), in)
			require.NoError(t, err)
			require.InDeltaSlice(t, result.Basis.SharesFor(profile), other.Shares, 1e-7)
			require.Zero(t, other.Shares[3])
			require.LessOrEqual(t, other.Metrics.New*100, Defaults(group).Limits.New+1e-6)
			require.LessOrEqual(t, other.Metrics.Bad*100, Defaults(group).Limits.Bad+1e-6)
		}
	}
	// K's cumulative caps must not be relaxed by an economy-heavy preset.
	for _, p := range []string{Conservative, Balanced, Aggressive} {
		out, err := Solve(t.Context(), Input{Group: Official, Price: &price, Profile: p, Accounts: []Account{
			{ID: "weak", Q: 90, Cache: 98, S: 100, Cost: .02, State: "normal"},
			{ID: "safe", Q: 100, Cache: 94, S: 100, Cost: .17, State: "normal"},
		}})
		require.NoError(t, err)
		require.InDeltaSlice(t, []float64{0, 1}, out.Shares, 1e-8)
	}
}

func TestProfileFallbackIsExplicit(t *testing.T) {
	cases := []Input{
		{Group: Rapid, Profile: Conservative, Accounts: []Account{
			{ID: "cold", Q: 100, Cache: 65, Cost: .1, S: 100, State: "normal"},
			{ID: "hot", Q: 90, Cache: 99, Cost: .11, S: 100, State: "normal"},
		}},
		{Group: Flagship, Profile: Aggressive, Accounts: []Account{
			{ID: "only", Q: 98, Cache: 91, Cost: .1, S: 99.99, State: "once"},
		}},
	}
	for _, in := range cases {
		out, err := Solve(t.Context(), in)
		require.NoError(t, err)
		require.True(t, out.Basis.Fallback)
		require.NotEmpty(t, out.Basis.Blocked[0])
		require.InDeltaSlice(t, out.Basis.Calibrated, out.Shares, 1e-8)
	}
}

func TestProfilesPreserveJointTokenGoal(t *testing.T) {
	in := []RapidDemand{
		{Input: Input{Group: Rapid, Profile: Aggressive, Accounts: []Account{
			{ID: "cheap", Cost: .03, Cache: 40, Q: 98, S: 100, Tokens: 1000, State: "normal"},
			{ID: "good", Cost: .18, Cache: 96, Q: 100, S: 100, Tokens: 320, State: "normal"},
		}}, Starts: 4, Currency: "CNY", PriceScale: 1},
		{Input: Input{Group: Rapid, Profile: Conservative, Accounts: []Account{
			{ID: "alt", Cost: .09, Cache: 88, Q: 99, S: 100, Tokens: 300, State: "normal"},
			{ID: "hot", Cost: .14, Cache: 99, Q: 100, S: 100, Tokens: 1600, State: "normal"},
		}}, Starts: 4, Currency: "CNY", PriceScale: 1},
	}
	result, err := SolveRapidJoint(t.Context(), in, 100, 40)
	require.NoError(t, err)
	require.GreaterOrEqual(t, *result[0].Projected, 81.-1e-6)
	require.Equal(t, *result[0].Projected, *result[1].Projected)
	for _, s := range result {
		require.InDelta(t, 1., s.Shares[0]+s.Shares[1], 1e-8)
	}
}

func TestSolverConstraints(t *testing.T) {
	high, low, price := 99.96, 95., .15
	in := Input{Group: Flagship, Price: &price, Accounts: []Account{
		{ID: "cheap", Cost: .05, Cache: 95, Q: 99.9, S: 99.9, Final: &low, State: "normal"},
		{ID: "complete", Cost: .12, Cache: 86, Q: 99, S: 99.3, Final: &high, State: "normal"},
	}}
	result, err := Solve(t.Context(), in)
	require.NoError(t, err)
	assert.Equal(t, []float64{0, 1}, result.Shares)
	in.Accounts[1].Cost = .16
	_, err = Solve(t.Context(), in)
	require.ErrorIs(t, err, ErrNoPlan)
	in.Price = nil
	in.Accounts[0].Final = &high
	in.Accounts[0].Bad = true
	in.Accounts[0].New = true
	in.Fixed = []float64{.21, .79}
	_, err = Solve(t.Context(), in)
	require.ErrorIs(t, err, ErrNoPlan)
	in.Fixed = []float64{.20, .80}
	result, err = Solve(t.Context(), in)
	require.NoError(t, err)
	assert.Equal(t, .2, result.Metrics.Bad)
	assert.Equal(t, .2, result.Metrics.New)
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	_, err = Solve(ctx, in)
	assert.ErrorIs(t, err, context.Canceled)
}
func TestTokenWeightedRapidAndLargePool(t *testing.T) {
	in := Input{Group: Rapid, Accounts: []Account{
		{ID: "A", Cost: .08, Cache: 70, Q: 97, S: 99.9, Tokens: 2, State: "normal"},
		{ID: "B", Cost: .12, Cache: 84, Q: 99, S: 99.9, Tokens: 1, State: "normal"},
	}}
	r, err := Solve(t.Context(), in)
	require.NoError(t, err)
	assert.InDelta(t, .12, r.Shares[0], 1e-7)
	assert.InDelta(t, 81, r.Metrics.Cache, 1e-7)
	in.Carry = &Carry{Cache: 70, Tokens: 100, NextTokens: 0}
	_, err = Solve(t.Context(), in)
	require.ErrorContains(t, err, "no_adjustable_input")
	in.Carry = nil
	in.Accounts = nil
	for i := range 100 {
		in.Accounts = append(in.Accounts, Account{ID: string(rune(0x410 + i)), Cost: .15 - float64(i)*.001, Cache: 94, Q: 99, S: 99.9, State: "normal"})
	}
	for _, id := range IDs {
		in.Group = id
		r, err = Solve(t.Context(), in)
		require.NoError(t, err)
		require.Len(t, r.Shares, 100)
		assert.InDelta(t, 1, r.Shares[99], 1e-7)
	}
}
