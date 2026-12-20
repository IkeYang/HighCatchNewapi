package upstreamquarantine

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/QuantumNous/new-api/common"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestQuarantineLongHTMLResultRemainsReviewable(t *testing.T) {
	now := time.Unix(1800000000, 0)
	s := New(filepath.Join(t.TempDir(), "pool.json"))
	s.now = func() time.Time { return now }
	item, err := s.Create(Input{Name: "slow", BaseURL: "https://fixture.example", Key: "fixture-key", Groups: []string{"default"}, Multiplier: 1, Protocol: "responses", DeclaredModels: []string{Model}})
	require.NoError(t, err)
	task, err := s.Claim()
	require.NoError(t, err)
	require.NotNil(t, task)
	now = now.Add(9 * time.Minute)
	assert.True(t, s.Valid(*task))
	duplicate, err := s.Claim()
	require.NoError(t, err)
	assert.Nil(t, duplicate)
	require.NoError(t, s.Complete(*task, Result{Success: true, Reason: "completed", HTML: "<html><svg></svg></html>", LatencyMS: 540000}))
	_, results, _, err := s.Results(item.ID, 1, 12)
	require.NoError(t, err)
	require.Len(t, results, 1)
	assert.True(t, results[0].CanApprove)
	assert.EqualValues(t, 540000, results[0].LatencyMS)
	now = now.Add(Interval)
	task, err = s.Claim()
	require.NoError(t, err)
	require.NotNil(t, task)
	now = now.Add(11 * time.Minute)
	assert.False(t, s.Valid(*task), "abandoned long tasks still expire")
}

func TestQuarantineDiscoveryRejectsModelsFromBeforeAccountEdit(t *testing.T) {
	s := New(filepath.Join(t.TempDir(), "pool.json"))
	item, err := s.Create(Input{Name: "standalone", BaseURL: "https://fixture.example", Key: "fixture-key", Groups: []string{"default"}, Multiplier: 1, Protocol: "responses", DeclaredModels: []string{Model}})
	require.NoError(t, err)
	targets, err := s.CatalogTargets()
	require.NoError(t, err)
	require.Len(t, targets, 1)
	oldRevision := targets[0].SourceRevision
	_, err = s.Edit(item.ID, oldRevision, func(current EditableState) (Input, string, string, error) {
		current.Config.Name = "edited standalone"
		current.Config.DeclaredModels = []string{Model}
		return current.Config, "", "", nil
	})
	require.NoError(t, err)
	task, err := s.Claim()
	require.NoError(t, err)
	require.NotNil(t, task)
	require.ErrorIs(t, s.SetAvailableModelsAtRevision(item.ID, oldRevision, []string{"obsolete-model"}), ErrNotReviewable)
	require.ErrorIs(t, s.CheckCatalogRevision(item.ID, oldRevision), ErrNotReviewable)
	view, _, _, err := s.Results(item.ID, 1, 1)
	require.NoError(t, err)
	assert.Equal(t, []string{Model}, view.AvailableModels)
	assert.True(t, s.Valid(*task), "stale discovery must not cancel the edited account's task")
	targets, err = s.CatalogTargets()
	require.NoError(t, err)
	require.NoError(t, s.CheckCatalogRevision(item.ID, targets[0].SourceRevision))
	require.NoError(t, s.SetAvailableModelsAtRevision(item.ID, targets[0].SourceRevision, []string{}))
	assert.False(t, s.Valid(*task), "a current authoritative empty model list still cancels eligibility")
}

func TestQuarantineStaleTaskCannotPauseNewEditedRun(t *testing.T) {
	s := New(filepath.Join(t.TempDir(), "pool.json"))
	item, err := s.Import(42, "before-edit", Input{Name: "source", BaseURL: "https://fixture.example", Groups: []string{"default"}, Protocol: "responses", DeclaredModels: []string{Model}}, true, func(Admission) error { return nil })
	require.NoError(t, err)
	oldTask, err := s.Claim()
	require.NoError(t, err)
	require.NotNil(t, oldTask)
	state, err := s.Editable(item.ID)
	require.NoError(t, err)
	_, err = s.Edit(item.ID, state.Revision, func(current EditableState) (Input, string, string, error) {
		return current.Config, "after-edit", "", nil
	})
	require.NoError(t, err)
	newTask, err := s.Claim()
	require.NoError(t, err)
	require.NotNil(t, newTask)
	paused, err := s.PauseTask(*oldTask)
	require.NoError(t, err)
	assert.False(t, paused)
	assert.True(t, s.Valid(*newTask))
	view, _, _, err := s.Results(item.ID, 1, 1)
	require.NoError(t, err)
	assert.True(t, view.MonitoringEnabled)
	assert.True(t, view.InFlight)
	paused, err = s.PauseTask(*newTask)
	require.NoError(t, err)
	assert.True(t, paused, "a still-current changed source can be paused")
	view, _, _, err = s.Results(item.ID, 1, 1)
	require.NoError(t, err)
	assert.Equal(t, "paused", view.Status)
	assert.False(t, s.Valid(*newTask))
}

func TestQuarantineOAuthRefreshFailsClosedAndPreservesPause(t *testing.T) {
	for _, mode := range []string{"paused", "changed identity", "refresh failure", "storage failure"} {
		t.Run(mode, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "pool.json")
			s := New(path)
			item, err := s.Import(10, "original", Input{Name: "oauth", BaseURL: "https://chatgpt.com", Groups: []string{"default"}, Protocol: "responses", DeclaredModels: []string{Model}}, true, func(Admission) error { return nil })
			require.NoError(t, err)
			task, err := s.Claim()
			require.NoError(t, err)
			require.NotNil(t, task)
			switch mode {
			case "paused":
				_, err = s.SetPaused(item.ID, true)
				require.NoError(t, err)
			case "changed identity":
				task.SourceFingerprint = "different"
			case "storage failure":
				require.NoError(t, os.Remove(path))
				require.NoError(t, os.Mkdir(path, 0700))
			}
			calls := 0
			_, err = s.RefreshTaskSource(*task, func() (string, error) {
				calls++
				if mode == "refresh failure" {
					return "", errors.New("provider rejected refresh")
				}
				return "rotated", nil
			})
			require.Error(t, err)
			if mode == "paused" || mode == "changed identity" {
				assert.Zero(t, calls)
			} else {
				assert.Equal(t, 1, calls)
			}
			if mode == "storage failure" {
				assert.False(t, s.Valid(*task))
				_, err = s.Claim()
				assert.ErrorIs(t, err, ErrUnavailable)
				_, err = s.Approve(item.ID, "old-proof", func(Admission) (int, error) { t.Fatal("must never admit"); return 0, nil })
				require.Error(t, err)
			}
		})
	}
}

func TestQuarantineEditPersistsPauseBeforeSourceMutation(t *testing.T) {
	for _, failure := range []string{"intent write", "source persistence"} {
		t.Run(failure, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "pool.json")
			s := New(path)
			item, err := s.Import(10, "original", Input{Name: "editable", BaseURL: "https://fixture.example", Groups: []string{"default"}, Protocol: "responses", DeclaredModels: []string{Model}}, true, func(Admission) error { return nil })
			require.NoError(t, err)
			task, err := s.Claim()
			require.NoError(t, err)
			require.NotNil(t, task)
			state, err := s.Editable(item.ID)
			require.NoError(t, err)
			if failure == "intent write" {
				require.NoError(t, os.Remove(path))
				require.NoError(t, os.Mkdir(path, 0700))
			}
			calls := 0
			_, err = s.Edit(item.ID, state.Revision, func(current EditableState) (Input, string, string, error) {
				calls++
				return current.Config, "new-fingerprint", "", ErrUnavailable
			})
			require.Error(t, err)
			if failure == "intent write" {
				assert.Zero(t, calls)
				assert.True(t, s.Valid(*task))
				return
			}
			assert.Equal(t, 1, calls)
			assert.False(t, s.Valid(*task))
			_, err = s.Claim()
			assert.ErrorIs(t, err, ErrUnavailable)
			restarted := New(path)
			require.NoError(t, restarted.Load())
			state, err = restarted.Editable(item.ID)
			require.NoError(t, err)
			assert.False(t, state.MonitoringEnabled)
			assert.Equal(t, "original", state.SourceFingerprint)
			assert.Equal(t, uint64(1), state.Revision)
		})
	}
}

func TestQuarantineOAuthRotationRetainsHistoryWithoutReusingOldApproval(t *testing.T) {
	now := time.Unix(1800000000, 0)
	path := filepath.Join(t.TempDir(), "pool.json")
	s := New(path)
	s.now = func() time.Time { return now }
	item, err := s.Import(10, "old-identity", Input{Name: "oauth", BaseURL: "https://chatgpt.com", Groups: []string{"default"}, Protocol: "responses", DeclaredModels: []string{Model}}, true, func(Admission) error { return nil })
	require.NoError(t, err)
	task, err := s.Claim()
	require.NoError(t, err)
	require.NotNil(t, task)
	require.NoError(t, s.Complete(*task, Result{Success: true, Reason: "completed", HTML: "<html><svg></svg></html>"}))
	now = now.Add(Interval)
	task, err = s.Claim()
	require.NoError(t, err)
	require.NotNil(t, task)
	_, err = s.RefreshTaskSource(*task, func() (string, error) { return "new-identity", nil })
	require.NoError(t, err)
	_, err = s.SetPaused(item.ID, true)
	require.NoError(t, err)
	restarted := New(path)
	restarted.now = s.now
	require.NoError(t, restarted.Load())
	_, history, _, err := restarted.Results(item.ID, 1, 12)
	require.NoError(t, err)
	require.Len(t, history, 1)
	assert.True(t, history[0].Success, "technical outcome remains in audit history")
	assert.NotEmpty(t, history[0].HTML)
	assert.False(t, history[0].CanApprove, "proof from the previous credential revision stays invalid after restart")
	_, err = restarted.SetPaused(item.ID, false)
	require.NoError(t, err)
	task, err = restarted.Claim()
	require.NoError(t, err)
	require.NotNil(t, task)
	require.NoError(t, restarted.Complete(*task, Result{Success: true, Reason: "completed", HTML: "<html><svg></svg></html>"}))
	_, history, _, err = restarted.Results(item.ID, 1, 12)
	require.NoError(t, err)
	require.Len(t, history, 2)
	assert.True(t, history[0].CanApprove)
	assert.False(t, history[1].CanApprove)
}

func TestQuarantineProbeSelectionUsesOnlySupportedChosenModels(t *testing.T) {
	now := time.Unix(1800000000, 0)
	s := New(filepath.Join(t.TempDir(), "pool.json"))
	s.now = func() time.Time { return now }
	item, err := s.Create(Input{Name: "unsynced", BaseURL: "https://upstream.example", Key: "test-only", Groups: []string{"default"}, Multiplier: 0.1, Protocol: "responses"})
	require.NoError(t, err)
	task, err := s.Claim()
	require.NoError(t, err)
	assert.Nil(t, task, "new sources wait for actual model names")
	require.NoError(t, s.SetAvailableModels(item.ID, []string{Model, "gpt-6-sol", "gpt-image-1"}))
	task, err = s.Claim()
	require.NoError(t, err)
	require.NotNil(t, task)
	assert.Equal(t, Model, task.Model)
	require.NoError(t, s.Complete(*task, Result{Success: true, Reason: "completed", HTML: "<html><svg/></html>"}))
	_, proofs, _, err := s.Results(item.ID, 1, 12)
	require.NoError(t, err)
	require.Len(t, proofs, 1)
	assert.True(t, proofs[0].CanApprove)
	require.NoError(t, s.SetProbePolicy([]string{}, 1))
	task, err = s.Claim()
	require.NoError(t, err)
	assert.Nil(t, task)
	require.NoError(t, s.SetProbePolicy([]string{Model}, 2))
	_, proofs, _, err = s.Results(item.ID, 1, 12)
	require.NoError(t, err)
	assert.False(t, proofs[0].CanApprove, "removing and reselecting a model cannot revive its old policy proof")
	now = now.Add(Interval)
	task, err = s.Claim()
	require.NoError(t, err)
	require.NotNil(t, task)
	require.NoError(t, s.SetProbePolicy([]string{"gpt-6-sol", "gpt-image-1"}, 3, []string{"gpt-image-1"}))
	assert.False(t, s.Valid(*task))
	require.NoError(t, s.Complete(*task, Result{Success: true, Reason: "completed", HTML: "<html><svg/></html>"}))
	view, proofs, _, err := s.Results(item.ID, 1, 12)
	require.NoError(t, err)
	assert.Len(t, proofs, 1, "canceled selected-model job leaves no reviewable artifact")
	assert.Equal(t, []string{"gpt-6-sol"}, view.ProbeModels)
	assert.Equal(t, []string{"gpt-image-1"}, view.UnsupportedProbeModels)
	task, err = s.Claim()
	require.NoError(t, err)
	require.NotNil(t, task)
	assert.Equal(t, "gpt-6-sol", task.Model)
}

func TestQuarantineKeepsNewestReviewProofForEachSelectedModel(t *testing.T) {
	now := time.Unix(1800000000, 0)
	path := filepath.Join(t.TempDir(), "pool.json")
	s := New(path)
	s.now = func() time.Time { return now }
	require.NoError(t, s.SetProbePolicy([]string{Model, "gpt-6-sol"}, 4))
	item, err := s.Create(Input{DeclaredModels: []string{Model, "gpt-6-sol"}, Name: "multi", BaseURL: "https://upstream.example", Key: "test-only", Groups: []string{"default"}, Multiplier: 0.1, Protocol: "responses"})
	require.NoError(t, err)
	for _, name := range []string{Model, "gpt-6-sol"} {
		task, claimErr := s.Claim()
		require.NoError(t, claimErr)
		require.NotNil(t, task)
		assert.Equal(t, name, task.Model)
		require.NoError(t, s.Complete(*task, Result{Success: true, Reason: "completed", HTML: "<html><svg/></html>"}))
	}
	view, proofs, _, err := s.Results(item.ID, 1, 12)
	require.NoError(t, err)
	require.Len(t, proofs, 2)
	assert.True(t, view.CanApprove)
	for _, proof := range proofs {
		assert.True(t, proof.CanApprove)
		assert.Equal(t, "low", proof.ReasoningEffort)
		assert.Equal(t, uint64(4), proof.ProbeRevision)
	}
	task, err := s.Claim()
	require.NoError(t, err)
	assert.Nil(t, task, "each model waits its own complete interval")
	restarted := New(path)
	restarted.now = func() time.Time { return now }
	require.NoError(t, restarted.Load())
	require.NoError(t, restarted.SetProbePolicy([]string{Model, "gpt-6-sol"}, 4))
	task, err = restarted.Claim()
	require.NoError(t, err)
	assert.Nil(t, task, "restart does not duplicate either model task")
	_, err = restarted.Approve(item.ID, proofs[1].ID, func(a Admission) (int, error) { assert.Equal(t, Model, a.Model); return 91, nil })
	require.NoError(t, err)
}

func TestQuarantineProbePolicyPersistenceFailureStopsFurtherWork(t *testing.T) {
	s := New("")
	_, err := s.Create(Input{DeclaredModels: []string{Model}, Name: "trial", BaseURL: "https://upstream.example", Key: "test-only", Groups: []string{"default"}, Multiplier: 0.1, Protocol: "responses"})
	require.NoError(t, err)
	task, err := s.Claim()
	require.NoError(t, err)
	require.NotNil(t, task)
	s.path = t.TempDir()
	require.Error(t, s.SetProbePolicy([]string{}, 1))
	assert.False(t, s.Valid(*task))
	_, err = s.List()
	require.ErrorIs(t, err, ErrUnavailable)
}

func TestQuarantineOnlyProbesWhileMonitoringAndNeverAdmitsAutomatically(t *testing.T) {
	now := time.Unix(1800000000, 0)
	s := New(filepath.Join(t.TempDir(), "pool.json"))
	s.now = func() time.Time { return now }
	in := Input{DeclaredModels: []string{Model}, Name: "trial", BaseURL: "https://upstream.example", Key: "secret-for-test", Groups: []string{"default"}, Multiplier: 0.135, Protocol: "responses"}
	item, err := s.Create(in, false)
	require.NoError(t, err)
	assert.Equal(t, "paused", item.Status)
	task, err := s.Claim()
	require.NoError(t, err)
	assert.Nil(t, task)
	_, err = s.SetPaused(item.ID, false)
	require.NoError(t, err)
	task, err = s.Claim()
	require.NoError(t, err)
	require.NotNil(t, task)
	_, err = s.SetPaused(item.ID, true)
	require.NoError(t, err)
	assert.False(t, s.Valid(*task))
	require.NoError(t, s.Complete(*task, Result{Success: true, Reason: "completed", HTML: "<html><svg></svg></html>"}))
	view, results, _, err := s.Results(item.ID, 1, 12)
	require.NoError(t, err)
	assert.Empty(t, results)
	assert.False(t, view.CanApprove)
	_, err = s.SetPaused(item.ID, false)
	require.NoError(t, err)
	task, err = s.Claim()
	require.NoError(t, err)
	require.NotNil(t, task)
	require.NoError(t, s.Complete(*task, Result{Success: true, Reason: "completed", HTML: "<html><svg></svg></html>"}))
	view, results, _, err = s.Results(item.ID, 1, 12)
	require.NoError(t, err)
	assert.Equal(t, "pending", view.Status)
	assert.True(t, view.CanApprove)
	require.Len(t, results, 1)
	serialized, err := common.Marshal(view)
	require.NoError(t, err)
	assert.NotContains(t, string(serialized), in.Key)
	assert.NotContains(t, string(serialized), "<html>")
	task, err = s.Claim()
	require.NoError(t, err)
	assert.Nil(t, task)
	now = now.Add(30 * time.Minute)
	task, err = s.Claim()
	require.NoError(t, err)
	require.NotNil(t, task)
	_, err = s.Approve(item.ID, results[0].ID, func(Admission) (int, error) { t.Fatal("active probe must block admission"); return 1, nil })
	require.ErrorIs(t, err, ErrNotReviewable)
	require.NoError(t, s.Complete(*task, Result{Reason: "upstream_failure"}))
	_, err = s.Approve(item.ID, results[0].ID, func(Admission) (int, error) { t.Fatal("new failure must invalidate previous success"); return 1, nil })
	require.ErrorIs(t, err, ErrNotReviewable)
}

func TestQuarantineApprovalPersistsIntentAndReconcilesSameMarker(t *testing.T) {
	now := time.Unix(1800000000, 0)
	path := filepath.Join(t.TempDir(), "pool.json")
	s := New(path)
	s.now = func() time.Time { return now }
	item, err := s.Create(Input{DeclaredModels: []string{Model}, Name: "trial", BaseURL: "https://upstream.example", Key: "secret", Groups: []string{"default"}, Multiplier: 0.12, Protocol: "responses"})
	require.NoError(t, err)
	task, err := s.Claim()
	require.NoError(t, err)
	require.NoError(t, s.Complete(*task, Result{Success: true, Reason: "completed", HTML: "<html><svg></svg></html>"}))
	_, results, _, err := s.Results(item.ID, 1, 12)
	require.NoError(t, err)
	marker := ""
	_, err = s.Approve(item.ID, results[0].ID, func(a Admission) (int, error) { marker = a.Marker; return 0, errors.New("database retry") })
	require.Error(t, err)
	restarted := New(path)
	restarted.now = func() time.Time { return now }
	require.NoError(t, restarted.Load())
	require.NoError(t, restarted.Reconcile(func(Admission) error { t.Fatal("not an import"); return nil }, func(a Admission) (int, error) { assert.Equal(t, marker, a.Marker); return 32, nil }))
	approved, err := restarted.Approve(item.ID, results[0].ID, func(Admission) (int, error) {
		t.Fatal("duplicate approval must not insert another channel")
		return 0, nil
	})
	require.NoError(t, err)
	assert.Equal(t, 32, approved.ChannelID)
	assert.Equal(t, "approved", approved.Status)
	active, err := restarted.List()
	require.NoError(t, err)
	assert.Empty(t, active, "approved upstream leaves the active quarantine pool")
	archived, retained, total, err := restarted.Results(item.ID, 1, 12)
	require.NoError(t, err)
	assert.Equal(t, "approved", archived.Status)
	assert.Equal(t, 1, total)
	assert.Equal(t, results[0].HTML, retained[0].HTML, "moving pools preserves the review evidence")
	task, err = restarted.Claim()
	require.NoError(t, err)
	assert.Nil(t, task)
}

func TestQuarantineApprovedHistoryDoesNotConsumeActivePoolCapacity(t *testing.T) {
	path := filepath.Join(t.TempDir(), "pool.json")
	in := Input{DeclaredModels: []string{Model}, Name: "trial", BaseURL: "https://upstream.example", Key: "test-only", Groups: []string{"default"}, Multiplier: 0.12, Protocol: "responses"}
	store := New(path)
	for id := 1; id <= MaxUpstreams; id++ {
		store.data.Entries[id] = &entry{ID: id, Config: in, Marker: fmt.Sprintf("%032x", id), Status: "approved", ChannelID: 1000 + id, ApprovedResultID: fmt.Sprintf("%d-1", id), CreatedAt: int64(id)}
	}
	store.data.NextID = MaxUpstreams
	require.NoError(t, store.saveLocked())
	restarted := New(path)
	require.NoError(t, restarted.Load())
	active, err := restarted.List()
	require.NoError(t, err)
	assert.Empty(t, active, "legacy approved cards are removed without deleting their receipts")
	_, err = restarted.Create(in, false)
	require.NoError(t, err, "new upstream can enter despite 64 old approvals")
	_, err = restarted.Import(901, "source-fingerprint", in, false, func(Admission) error { return nil })
	require.NoError(t, err, "an existing formal channel can move into the same active pool")
	for range MaxUpstreams - 2 {
		_, err = restarted.Create(in, false)
		require.NoError(t, err)
	}
	_, err = restarted.Create(in, false)
	require.ErrorContains(t, err, "quarantine_pool_limit")
	_, err = restarted.Import(902, "other-source", in, false, func(Admission) error { t.Fatal("full active pool must not disable a source channel"); return nil })
	require.ErrorContains(t, err, "quarantine_pool_limit")
	approved, err := restarted.Approve(1, "1-1", func(Admission) (int, error) { t.Fatal("old approval must not create another channel"); return 0, nil })
	require.NoError(t, err)
	assert.Equal(t, 1001, approved.ChannelID)
	reloaded := New(path)
	require.NoError(t, reloaded.Load())
	active, err = reloaded.List()
	require.NoError(t, err)
	require.Len(t, active, MaxUpstreams)
	for _, item := range active {
		assert.NotEqual(t, "approved", item.Status)
	}
}

func TestQuarantineArchiveRetentionPreservesActiveMembersAndRecentRetries(t *testing.T) {
	path := filepath.Join(t.TempDir(), "pool.json")
	in := Input{DeclaredModels: []string{Model}, Name: "trial", BaseURL: "https://upstream.example", Key: "test-only", Groups: []string{"default"}, Multiplier: 0.12, Protocol: "responses"}
	store := New(path)
	for id := 1; id <= MaxApprovedHistory+1; id++ {
		store.data.Entries[id] = &entry{ID: id, Config: in, Marker: fmt.Sprintf("%032x", id), Status: "approved", ChannelID: 1000 + id, ApprovedResultID: fmt.Sprintf("%d-1", id), ApprovedAt: int64(id), CreatedAt: int64(id)}
	}
	// A very old pending review is never a candidate for archive pruning.
	activeID := MaxApprovedHistory + 2
	store.data.Entries[activeID] = &entry{ID: activeID, Config: in, Marker: fmt.Sprintf("%032x", activeID), Status: "paused", CreatedAt: 0}
	store.data.NextID = activeID
	require.NoError(t, store.saveLocked())
	restarted := New(path)
	require.NoError(t, restarted.Load())
	created, err := restarted.Create(in, false)
	require.NoError(t, err)
	assert.Greater(t, created.ID, activeID, "pruned IDs are never reused")
	_, _, _, err = restarted.Results(1, 1, 1)
	require.ErrorIs(t, err, ErrNotFound)
	_, err = restarted.Approve(1, "1-1", func(Admission) (int, error) { t.Fatal("expired receipt must never recreate a channel"); return 0, nil })
	require.ErrorIs(t, err, ErrNotFound)
	recent, err := restarted.Approve(MaxApprovedHistory+1, fmt.Sprintf("%d-1", MaxApprovedHistory+1), func(Admission) (int, error) { t.Fatal("retained receipt must remain idempotent"); return 0, nil })
	require.NoError(t, err)
	assert.Equal(t, 1000+MaxApprovedHistory+1, recent.ChannelID)
	active, err := restarted.List()
	require.NoError(t, err)
	require.Len(t, active, 2)
	assert.Equal(t, []int{created.ID, activeID}, []int{active[0].ID, active[1].ID})
	reloaded := New(path)
	require.NoError(t, reloaded.Load())
	_, _, _, err = reloaded.Results(activeID, 1, 1)
	require.NoError(t, err, "original review membership survives retention and restart")
}

func TestCommittedAdmissionStaysOutOfActivePoolWhenFinalReceiptWriteFails(t *testing.T) {
	path := filepath.Join(t.TempDir(), "pool.json")
	store := New(path)
	item, err := store.Create(Input{DeclaredModels: []string{Model}, Name: "trial", BaseURL: "https://upstream.example", Key: "test-only", Groups: []string{"default"}, Multiplier: 0.12, Protocol: "responses"})
	require.NoError(t, err)
	task, err := store.Claim()
	require.NoError(t, err)
	require.NotNil(t, task)
	require.NoError(t, store.Complete(*task, Result{Success: true, Reason: "completed", HTML: "<html><svg></svg></html>"}))
	_, results, _, err := store.Results(item.ID, 1, 1)
	require.NoError(t, err)
	blockedPath := t.TempDir()
	_, err = store.Approve(item.ID, results[0].ID, func(Admission) (int, error) {
		store.path = blockedPath // SQL succeeded, but the final atomic rename cannot replace a directory.
		return 42, nil
	})
	require.ErrorIs(t, err, ErrUnavailable)
	active, err := store.List()
	require.NoError(t, err)
	assert.Empty(t, active, "a committed production channel must not remain an active quarantine member")
	receipt, _, _, err := store.Results(item.ID, 1, 1)
	require.NoError(t, err)
	assert.Equal(t, 42, receipt.ChannelID)
	assert.Equal(t, "admitting", receipt.Status)
	store.path = path
	_, err = store.Approve(item.ID, results[0].ID, func(Admission) (int, error) { return 42, nil })
	require.NoError(t, err)
	restarted := New(path)
	require.NoError(t, restarted.Load())
	active, err = restarted.List()
	require.NoError(t, err)
	assert.Empty(t, active)
}

func TestSourceDeletionPausesFirstAndRetainsRetryAfterReceiptWriteFailure(t *testing.T) {
	path := filepath.Join(t.TempDir(), "pool.json")
	store := New(path)
	item, err := store.Import(42, "fingerprint", Input{DeclaredModels: []string{Model}, Name: "original", BaseURL: "https://upstream.example", Groups: []string{"default"}, Protocol: "responses"}, true, func(Admission) error { return nil })
	require.NoError(t, err)
	task, err := store.Claim()
	require.NoError(t, err)
	require.NotNil(t, task)
	_, err = store.DeleteSource(item.ID, func(Admission) error { return errors.New("database unavailable") })
	require.Error(t, err)
	assert.False(t, store.Valid(*task))
	view, _, _, err := store.Results(item.ID, 1, 1)
	require.NoError(t, err)
	assert.Equal(t, "paused", view.Status)
	assert.False(t, view.InFlight)
	blockedPath := t.TempDir()
	id, err := store.DeleteSource(item.ID, func(a Admission) error {
		assert.Equal(t, 42, a.SourceChannelID)
		store.path = blockedPath
		return nil
	})
	require.ErrorIs(t, err, ErrUnavailable)
	assert.Equal(t, 42, id, "caller can close old sessions even when recording deletion needs a retry")
	store.path = path
	id, err = store.DeleteSource(item.ID, func(Admission) error { return nil })
	require.NoError(t, err)
	assert.Equal(t, 42, id)
	_, _, _, err = store.Results(item.ID, 1, 1)
	require.ErrorIs(t, err, ErrNotFound)
	restarted := New(path)
	require.NoError(t, restarted.Load())
	active, err := restarted.List()
	require.NoError(t, err)
	assert.Empty(t, active)
}

func TestSourceDeletionCannotRaceAnApprovalIntoDeletingAFormalChannel(t *testing.T) {
	store := New("")
	item, err := store.Import(42, "fingerprint", Input{DeclaredModels: []string{Model}, Name: "original", BaseURL: "https://upstream.example", Groups: []string{"default"}, Protocol: "responses"}, true, func(Admission) error { return nil })
	require.NoError(t, err)
	task, err := store.Claim()
	require.NoError(t, err)
	require.NotNil(t, task)
	require.NoError(t, store.Complete(*task, Result{Success: true, Reason: "completed", HTML: "<html><svg></svg></html>"}))
	_, results, _, err := store.Results(item.ID, 1, 1)
	require.NoError(t, err)
	admitting, release := make(chan struct{}), make(chan struct{})
	approvalDone, deletionDone := make(chan error, 1), make(chan error, 1)
	go func() {
		_, approveErr := store.Approve(item.ID, results[0].ID, func(Admission) (int, error) {
			close(admitting)
			<-release
			return 42, nil
		})
		approvalDone <- approveErr
	}()
	<-admitting
	deleting := make(chan struct{})
	deleteCalled := false
	go func() {
		close(deleting)
		_, deleteErr := store.DeleteSource(item.ID, func(Admission) error { deleteCalled = true; return nil })
		deletionDone <- deleteErr
	}()
	<-deleting
	close(release)
	require.NoError(t, <-approvalDone)
	require.ErrorIs(t, <-deletionDone, ErrNotReviewable)
	assert.False(t, deleteCalled, "source deletion callback must never run after admission")
	receipt, _, _, err := store.Results(item.ID, 1, 1)
	require.NoError(t, err)
	assert.Equal(t, "approved", receipt.Status)
	assert.Equal(t, 42, receipt.ChannelID)
}

func TestQuarantineRestartWaitsAfterUnfinishedProbeAndImportKeepsSameChannel(t *testing.T) {
	now := time.Unix(1800000000, 0)
	path := filepath.Join(t.TempDir(), "pool.json")
	s := New(path)
	s.now = func() time.Time { return now }
	in := Input{DeclaredModels: []string{Model}, Name: "existing", BaseURL: "https://existing.example", Groups: []string{"default"}, Protocol: "responses"}
	item, err := s.Import(91, "fingerprint", in, true, func(a Admission) error { assert.Equal(t, 91, a.SourceChannelID); return nil })
	require.NoError(t, err)
	assert.Equal(t, 91, item.SourceChannelID)
	task, err := s.Claim()
	require.NoError(t, err)
	require.NotNil(t, task)
	restarted := New(path)
	restarted.now = func() time.Time { return now }
	require.NoError(t, restarted.Load())
	pending, err := restarted.Claim()
	require.NoError(t, err)
	assert.Nil(t, pending)
	now = now.Add(30 * time.Minute)
	task, err = restarted.Claim()
	require.NoError(t, err)
	require.NotNil(t, task)
	assert.Equal(t, 91, task.SourceChannelID)
	require.NoError(t, restarted.Complete(*task, Result{Success: true, Reason: "completed", HTML: "<html><svg></svg></html>"}))
	view, results, _, err := restarted.Results(item.ID, 1, 12)
	require.NoError(t, err)
	assert.True(t, view.CanApprove)
	approved, err := restarted.Approve(item.ID, results[0].ID, func(a Admission) (int, error) {
		assert.Equal(t, 91, a.SourceChannelID)
		assert.Equal(t, "fingerprint", a.SourceFingerprint)
		return 91, nil
	})
	require.NoError(t, err)
	assert.Equal(t, 91, approved.ChannelID)
}

func TestQuarantineRejectsSecretBearingURLAndStaleArtifact(t *testing.T) {
	in := Input{DeclaredModels: []string{Model}, Name: "trial", BaseURL: "https://user:password@example.com", Key: "secret", Groups: []string{"default"}, Multiplier: 0.1, Protocol: "responses"}
	assert.Error(t, ValidateInput(in))
	in.BaseURL = "https://example.com?key=secret"
	assert.Error(t, ValidateInput(in))
	in.BaseURL = "https://example.com"
	s := New("")
	now := time.Unix(1800000000, 0)
	s.now = func() time.Time { return now }
	item, err := s.Create(in)
	require.NoError(t, err)
	task, err := s.Claim()
	require.NoError(t, err)
	require.NoError(t, s.Complete(*task, Result{Success: true, Reason: "completed", HTML: "<html><svg></svg></html>"}))
	_, err = s.SetPaused(item.ID, true)
	require.NoError(t, err)
	now = now.Add(61 * time.Minute)
	view, _, _, err := s.Results(item.ID, 1, 12)
	require.NoError(t, err)
	assert.False(t, view.CanApprove)
}

func TestQuarantineEscapedOutputCannotCreateAnUnreadableStateFile(t *testing.T) {
	path := filepath.Join(t.TempDir(), "pool.json")
	store := New(path)
	item, err := store.Create(Input{DeclaredModels: []string{Model}, Name: "escaped output", BaseURL: "https://example.com", Key: "test-only", Groups: []string{"default"}, Multiplier: 0.1, Protocol: "responses"})
	require.NoError(t, err)
	task, err := store.Claim()
	require.NoError(t, err)
	require.NotNil(t, task)
	require.NoError(t, store.Complete(*task, Result{Success: true, Reason: "completed", HTML: strings.Repeat("\x00", MaxHTMLBytes/4)}))
	restarted := New(path)
	require.NoError(t, restarted.Load())
	item, results, _, err := restarted.Results(item.ID, 1, 1)
	require.NoError(t, err)
	require.Len(t, results, 1)
	assert.Equal(t, "output_too_large", results[0].Reason)
	assert.Empty(t, results[0].HTML)
	assert.False(t, item.CanApprove)
}
