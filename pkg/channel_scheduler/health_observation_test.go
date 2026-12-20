package channelscheduler

import (
	"os"
	"path/filepath"
	"strconv"
	"testing"
	"time"

	"github.com/QuantumNous/new-api/common"
	quarantine "github.com/QuantumNous/new-api/pkg/upstream_quarantine"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestHealthObservationRanksFiveUniqueAccountsAndSharesProbeLease(t *testing.T) {
	now := time.Unix(1800000000, 0)
	e := New("")
	e.now = func() time.Time { return now }
	models := []string{DefaultProbeModel, "gpt-6-sol"}
	mode := "auto"
	_, err := e.PatchConfig(&mode, nil, &models)
	require.NoError(t, err)
	var channels []Channel
	for i := range 7 {
		channels = append(channels, Channel{ID: i + 1, Name: strconv.Itoa(i + 1), Identity: strconv.Itoa(i + 1), Status: 1, Models: []string{DefaultProbeModel, "alias", "gpt-6-sol"}, Groups: []string{"z", "default"}, Rate: common.GetPointer(float64(i+1) / 10), RateSource: "api", RateFreshUntil: now.Add(24 * time.Hour).Unix(), Weight: 1, ProbeUpstreamModels: map[string]string{DefaultProbeModel: DefaultProbeModel, "alias": DefaultProbeModel, "gpt-6-sol": "gpt-6-sol"}, ProbePaths: map[string]string{DefaultProbeModel: "/v1/responses", "alias": "/v1/responses", "gpt-6-sol": "/v1/responses"}})
	}
	e.Sync(channels)
	rows, reason := e.HealthObservationCandidates()
	require.Empty(t, reason)
	require.Len(t, rows, 5)
	for i, row := range rows {
		assert.Equal(t, i+1, row.ChannelID)
		assert.Equal(t, i+1, row.Rank)
		assert.Len(t, row.Targets, 2)
		assert.Equal(t, "default", row.Targets[0].Group)
	}
	_, err = e.SetPolicy(1, Policy{Mode: "auto", MaxConcurrency: 1}, "test")
	require.NoError(t, err)
	task, err := e.ClaimHealthObservation(rows[0].Targets[0])
	require.NoError(t, err)
	require.NotNil(t, task)
	assert.True(t, e.ValidateHealthObservation(*task), "own capacity lease must not cancel itself")
	second, err := e.ClaimHealthObservation(rows[1].Targets[0])
	assert.Error(t, err)
	assert.Nil(t, second)
	background, _ := e.ClaimBackgroundProbe()
	assert.Nil(t, background, "Hi probes share the same reservation")
	now = now.Add(9 * time.Minute)
	assert.True(t, e.ValidateHealthObservation(*task), "long HTML generation retains the scheduler lease")
	background, _ = e.ClaimBackgroundProbe()
	assert.Nil(t, background, "long HTML generation must not overlap a Hi probe")
	channels[0].Status = common.ChannelStatusQuarantined
	e.Sync(channels)
	assert.False(t, e.ValidateHealthObservation(*task))
	e.ReleaseHealthObservation(*task)
	rows, _ = e.HealthObservationCandidates()
	require.Len(t, rows, 5)
	assert.Equal(t, 2, rows[0].ChannelID)
	assert.Equal(t, 6, rows[4].ChannelID)
	assert.Empty(t, e.Snapshot().Channels[0].ModelStats, "observation leases must not create user health samples")
	previousTarget := rows[0].Targets[0]
	channels[1].IsMultiKey = true
	e.Sync(channels)
	rows, _ = e.HealthObservationCandidates()
	require.Len(t, rows, 5)
	assert.Equal(t, 3, rows[0].ChannelID, "a rotating multi-key pool cannot represent one observed account")
	assert.Equal(t, 7, rows[4].ChannelID, "the next single-key account fills the fifth slot")
	task, err = e.ClaimHealthObservation(previousTarget)
	assert.Error(t, err)
	assert.Nil(t, task, "a stale selection cannot dispatch after conversion to multi-key")
	empty := []string{}
	_, err = e.PatchConfig(nil, nil, &empty)
	require.NoError(t, err)
	rows, reason = e.HealthObservationCandidates()
	assert.Empty(t, rows)
	assert.Equal(t, "probe_model_not_selected", reason)
}

func observationStoreFixture(t *testing.T) (*ObservationStore, *time.Time, []ObservationCandidate, ProbePolicy) {
	t.Helper()
	now := time.Unix(1800000000, 0)
	s := NewObservationStore(filepath.Join(t.TempDir(), "observation.json"))
	s.now = func() time.Time { return now }
	rows := []ObservationCandidate{{ChannelID: 1, Name: "first", Rank: 1, Models: []string{DefaultProbeModel}, Groups: []string{"default"}, Targets: []ObservationTarget{{ChannelID: 1, Model: DefaultProbeModel, RoutingModel: DefaultProbeModel, Group: "default", RequestPath: "/v1/responses", Identity: "one"}}}}
	policy := ProbePolicy{Models: []string{DefaultProbeModel}, Revision: 1}
	require.NoError(t, s.Sync(rows, policy, ""))
	return s, &now, rows, policy
}

func TestHealthObservationCadenceUpdatesPersistAndFailuresAreAtomic(t *testing.T) {
	s, now, rows, policy := observationStoreFixture(t)
	snapshot, err := s.Snapshot()
	require.NoError(t, err)
	assert.Equal(t, now.Unix()+7200, snapshot.Channels[0].NextProbeAt)
	*now = now.Add(time.Hour)
	require.NoError(t, s.SetInterval(1800))
	snapshot, err = s.Snapshot()
	require.NoError(t, err)
	assert.Equal(t, now.Unix()-1800, snapshot.Channels[0].NextProbeAt, "shortening uses original enrollment, not save time")
	task, err := s.Claim()
	require.NoError(t, err)
	require.NotNil(t, task)
	require.NoError(t, s.SetInterval(3600))
	require.NoError(t, s.Complete(*task, quarantine.Result{Success: true, Reason: "completed", HTML: "<html><svg></svg></html>"}))
	snapshot, err = s.Snapshot()
	require.NoError(t, err)
	assert.Equal(t, now.Unix()+3600, snapshot.Channels[0].NextProbeAt)
	assert.False(t, snapshot.Results[0].CanApprove)
	for _, invalid := range []int{-1, 0, 59, 61, 604801} {
		require.Error(t, s.SetInterval(invalid))
	}
	loaded := NewObservationStore(s.path)
	loaded.now = s.now
	require.NoError(t, loaded.Load())
	require.NoError(t, loaded.Sync(rows, policy, ""))
	after, err := loaded.Snapshot()
	require.NoError(t, err)
	assert.Equal(t, snapshot, after)
	broken := filepath.Join(t.TempDir(), "file")
	require.NoError(t, os.WriteFile(broken, []byte("file"), 0600))
	loaded.path = filepath.Join(broken, "state.json")
	require.Error(t, loaded.SetInterval(60))
	require.Error(t, loaded.Request(1))
	after, err = loaded.Snapshot()
	require.NoError(t, err)
	assert.Equal(t, snapshot, after, "failed disk writes must preserve interval and queue")
	newRows := []ObservationCandidate{{ChannelID: 2, Name: "new", Rank: 1, Models: []string{DefaultProbeModel}, Groups: []string{"default"}, Targets: []ObservationTarget{{ChannelID: 2, Model: DefaultProbeModel, Identity: "two"}}}}
	require.Error(t, loaded.Sync(newRows, policy, ""))
	assert.NotContains(t, loaded.data.Entries, observationKey(2, DefaultProbeModel), "failed enrollment must not survive rollback")
	assert.Contains(t, loaded.data.Entries, observationKey(1, DefaultProbeModel))
}

func TestHealthObservationManualQueueDuplicatesAndCancellation(t *testing.T) {
	s, _, rows, policy := observationStoreFixture(t)
	task, err := s.Claim()
	require.NoError(t, err)
	assert.Nil(t, task)
	require.NoError(t, s.Request(1))
	require.ErrorIs(t, s.Request(1), ErrObservationBusy)
	task, err = s.Claim()
	require.NoError(t, err)
	require.NotNil(t, task)
	assert.True(t, s.Valid(*task))
	second, err := s.Claim()
	require.NoError(t, err)
	assert.Nil(t, second)
	require.ErrorIs(t, s.Request(1), ErrObservationBusy)
	require.NoError(t, s.Retry(*task))
	task, err = s.Claim()
	require.NoError(t, err)
	require.NotNil(t, task)
	policy.Revision++
	require.NoError(t, s.Sync(rows, policy, ""))
	assert.False(t, s.Valid(*task))
	require.NoError(t, s.Complete(*task, quarantine.Result{Success: true, Reason: "completed", HTML: "stale html"}))
	snapshot, err := s.Snapshot()
	require.NoError(t, err)
	require.Len(t, snapshot.Results, 1)
	assert.Equal(t, "canceled", snapshot.Results[0].Reason)
	assert.Empty(t, snapshot.Results[0].HTML)
	assert.False(t, snapshot.Results[0].Success)
	require.NoError(t, s.Request(1))
	require.NoError(t, s.Sync(nil, ProbePolicy{Models: []string{}, Revision: 3}, "probe_model_not_selected"))
	require.ErrorIs(t, s.Request(1), ErrObservationTarget)
	task, err = s.Claim()
	require.NoError(t, err)
	assert.Nil(t, task)
}

func TestHealthObservationLongHTMLResultSurvivesAndLeaseExpires(t *testing.T) {
	s, now, _, _ := observationStoreFixture(t)
	require.NoError(t, s.Request(1))
	task, err := s.Claim()
	require.NoError(t, err)
	require.NotNil(t, task)
	*now = now.Add(9 * time.Minute)
	assert.True(t, s.Valid(*task))
	require.ErrorIs(t, s.Request(1), ErrObservationBusy)
	require.NoError(t, s.Complete(*task, quarantine.Result{Success: true, Reason: "completed", HTML: "<html><svg></svg></html>", LatencyMS: 540000}))
	snapshot, err := s.Snapshot()
	require.NoError(t, err)
	require.Len(t, snapshot.Results, 1)
	assert.True(t, snapshot.Results[0].Success)
	assert.EqualValues(t, 540000, snapshot.Results[0].LatencyMS)
	require.NoError(t, s.Request(1))
	task, err = s.Claim()
	require.NoError(t, err)
	require.NotNil(t, task)
	*now = now.Add(11 * time.Minute)
	assert.False(t, s.Valid(*task), "abandoned long tasks still expire")
}

func TestHealthObservationRestartAbandonsRunningLeaseWithoutImmediateDuplicate(t *testing.T) {
	s, now, rows, policy := observationStoreFixture(t)
	require.NoError(t, s.Request(1))
	task, err := s.Claim()
	require.NoError(t, err)
	require.NotNil(t, task)
	*now = now.Add(time.Minute)
	loaded := NewObservationStore(s.path)
	loaded.now = s.now
	require.NoError(t, loaded.Load())
	require.NoError(t, loaded.Sync(rows, policy, ""))
	snapshot, err := loaded.Snapshot()
	require.NoError(t, err)
	assert.False(t, snapshot.Channels[0].InFlight)
	assert.False(t, snapshot.Channels[0].Queued)
	assert.Equal(t, now.Unix()+7200, snapshot.Channels[0].NextProbeAt)
	task, err = loaded.Claim()
	require.NoError(t, err)
	assert.Nil(t, task)
}

func TestHealthObservationCredentialRotationKeepsCadenceAndRejectsOldResult(t *testing.T) {
	s, now, rows, policy := observationStoreFixture(t)
	anchor := now.Unix()
	require.NoError(t, s.Request(1))
	old, err := s.Claim()
	require.NoError(t, err)
	require.NotNil(t, old)
	*now = now.Add(time.Hour)
	rows[0].Targets[0].Identity = "rotated-token"
	require.NoError(t, s.Sync(rows, policy, ""))
	assert.False(t, s.Valid(*old))
	require.ErrorIs(t, s.Complete(*old, quarantine.Result{Success: true, HTML: "stale"}), ErrObservationTarget)
	snapshot, err := s.Snapshot()
	require.NoError(t, err)
	assert.Equal(t, anchor+7200, snapshot.Channels[0].NextProbeAt)
	assert.Empty(t, snapshot.Results)
	*now = now.Add(time.Hour)
	rows[0].Targets[0].Identity = "rotated-again"
	require.NoError(t, s.Sync(rows, policy, ""))
	task, err := s.Claim()
	require.NoError(t, err)
	require.NotNil(t, task)
	assert.Equal(t, "rotated-again", task.Target.Identity)
	*now = now.Add(quarantine.HTMLProbeLease + time.Second)
	task, err = s.Claim()
	require.NoError(t, err)
	assert.Nil(t, task, "expired lease must wait before another paid generation")
}

func TestHealthObservationMaximumSelectedModelsSurviveRestart(t *testing.T) {
	s := NewObservationStore(filepath.Join(t.TempDir(), "observation.json"))
	models := make([]string, 64)
	for i := range models {
		models[i] = "gpt-6-model-" + strconv.Itoa(i)
	}
	require.NoError(t, ValidateProbeModels(models))
	rows := make([]ObservationCandidate, HealthObservationTopN)
	for i := range rows {
		rows[i] = ObservationCandidate{ChannelID: i + 1, Name: strconv.Itoa(i + 1), Rank: i + 1, Models: models, Groups: []string{"default"}}
		for _, name := range models {
			rows[i].Targets = append(rows[i].Targets, ObservationTarget{ChannelID: i + 1, Model: name, RoutingModel: name, Group: "default", Identity: strconv.Itoa(i + 1)})
		}
	}
	policy := ProbePolicy{Models: models, Revision: 1}
	require.NoError(t, s.Sync(rows, policy, ""))
	loaded := NewObservationStore(s.path)
	require.NoError(t, loaded.Load())
	require.NoError(t, loaded.Sync(rows, policy, ""))
	snapshot, err := loaded.Snapshot()
	require.NoError(t, err)
	require.Len(t, snapshot.Channels, 5)
	for _, row := range snapshot.Channels {
		assert.Len(t, row.Models, 64)
		assert.Positive(t, row.NextProbeAt)
	}
}

func TestHealthObservationSameSecondResultsShowNewestRunAcrossModels(t *testing.T) {
	s, _, rows, policy := observationStoreFixture(t)
	rows[0].Models = append(rows[0].Models, "gpt-6-sol")
	rows[0].Targets = append(rows[0].Targets, ObservationTarget{ChannelID: 1, Model: "gpt-6-sol", RoutingModel: "gpt-6-sol", Group: "default", RequestPath: "/v1/responses", Identity: "one"})
	policy.Models = rows[0].Models
	require.NoError(t, s.Sync(rows, policy, ""))
	// Complete ten ordered runs at the same clock instant, crossing 9 to 10.
	for range 5 {
		require.NoError(t, s.Request(1))
		for range 2 {
			task, err := s.Claim()
			require.NoError(t, err)
			require.NotNil(t, task)
			require.NoError(t, s.Complete(*task, quarantine.Result{Success: true, Reason: "completed"}))
		}
	}
	snapshot, err := s.Snapshot()
	require.NoError(t, err)
	require.Len(t, snapshot.Results, 10)
	assert.Equal(t, "observation-10", snapshot.Results[0].ID)
	assert.Equal(t, "observation-9", snapshot.Results[1].ID)
	require.NotNil(t, snapshot.Channels[0].LastResult)
	assert.Equal(t, "observation-10", snapshot.Channels[0].LastResult.ID)
	assert.Equal(t, "gpt-6-sol", snapshot.Channels[0].LastResult.Model)
}
