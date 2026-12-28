package service

import (
	"testing"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/pkg/channel_scheduler/pools"
	"github.com/stretchr/testify/require"
)

func TestShortTrafficEvidence(t *testing.T) {
	b1, b2 := evidenceBinding(), evidenceBinding()
	b2.Channel = 13
	from := b1.From + 10
	original := poolEvent{RequestID: "secret-request", DispatchID: "secret-dispatch", ChannelID: b1.Channel, Actual: b1.Actual, Revision: b1.Revision, Phase: "dispatch", Decision: "owner", Attempt: 1, Stamp: from}
	failed := original
	failed.Phase, failed.Health, failed.Attribution, failed.Outcome, failed.Stamp = "outcome", "failure", "upstream", "interrupted", from+50
	retry := original
	retry.ChannelID, retry.DispatchID, retry.Attempt, retry.Decision, retry.Stamp = 13, "backup", 2, "retry", from+51
	final := retry
	final.Phase, final.Outcome, final.Stamp = "final", "completed", from+60
	check := func(events ...poolEvent) *frozenQuality {
		t.Helper()
		s := newShortTraffic()
		for _, e := range events {
			require.False(t, s.observe(e))
		}
		d := &frozenQuality{lines: []qualityBinding{b1, b2}}
		s.finish(d)
		return d
	}
	d := check(final, retry, failed, original, failed, retry, original)
	require.Equal(t, shortTrafficCounts{Affinity: 1, Retry: 1, Technical: 1, Recovered: 1}, *d.counts)
	require.Equal(t, []shortFault{{At: from + 50, Channel: b1.Channel, RecoveredTo: 13, Completed: from + 60}}, d.faults)
	require.Empty(t, d.moves)
	out, err := d.run(t.Context(), 1, pools.ShortDefaults("F"))
	require.NoError(t, err)
	body, err := common.Marshal(out)
	require.NoError(t, err)
	require.NotContains(t, string(body), "secret-")
	require.Contains(t, string(body), "recovered_to")
	for _, mutate := range []func(*poolEvent){
		func(e *poolEvent) { e.Outcome = "interrupted" },
		func(e *poolEvent) { e.RequestID = "different" },
		func(e *poolEvent) { e.Revision = "rotated" },
		func(e *poolEvent) { e.Stamp = from + 15 },
		func(e *poolEvent) { e.ChannelID = b1.Channel },
	} {
		test := final
		mutate(&test)
		d = check(original, failed, retry, test)
		require.Equal(t, 0, d.counts.Recovered)
		require.Zero(t, d.faults[0].RecoveredTo)
	}
	require.Empty(t, check(failed, retry, final).faults)
	require.Zero(t, check(original, failed, final).counts.Recovered)
	failed.Attribution = "request"
	require.Empty(t, check(original, failed).faults)
	cancelled, shadow, rescue := original, original, original
	cancelled.Phase = "canceled"
	shadow.Mode, shadow.Decision = pools.Shadow, "native"
	rescue.DispatchID, rescue.Decision = "rescue", "relax"
	require.Equal(t, shortTrafficCounts{Canceled: 1, Shadow: 1, Rescue: 1}, *check(cancelled, cancelled, shadow, rescue).counts)
}
