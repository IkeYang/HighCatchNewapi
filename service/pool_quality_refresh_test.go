package service

import (
	"context"
	"net/url"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/model"
	"github.com/stretchr/testify/require"
	"gorm.io/gorm"
)

func testPoolQualityRefresh(t *testing.T, r *poolRuntime, db *gorm.DB) {
	t.Helper()
	scores := filepath.Join(t.TempDir(), "scores.json")
	t.Setenv("HC_V7_QUALITY_PATH", scores)

	read := func() map[string]any {
		t.Helper()
		data, err := PoolRead("quality-refresh", "", url.Values{})
		require.NoError(t, err)
		return data.(map[string]any)
	}
	write := func(action, key string, body map[string]any) (any, error) {
		t.Helper()
		raw, err := common.Marshal(body)
		require.NoError(t, err)
		return PoolQualityWrite(context.Background(), 57, action, key, raw)
	}

	initial := read()
	require.Equal(t, 5, initial["interval_minutes"])
	require.Equal(t, true, initial["enabled"])
	require.Equal(t, int64(0), initial["version"])
	require.False(t, initial["queued"].(bool))
	stamp := time.Now().Unix()
	seed, err := common.Marshal(map[string]any{"schema_version": 1, "generated_at": stamp, "source": "quality_api", "channels": []any{map[string]any{"channel_id": 10, "actual_model": "fixture", "q_pct": 92.5}}})
	require.NoError(t, err)
	require.NoError(t, os.WriteFile(scores, seed, 0600))
	initial = read()
	require.Equal(t, stamp, initial["last_success_at"])
	require.Equal(t, 1, initial["scores"])
	r.inputs.Store(&automaticInputs{Groups: map[string]measuredInputs{
		"R": {AsOf: stamp - 1}, "F": {AsOf: stamp},
	}})
	rateState, err := common.Marshal(ratesStatus{LastAttempt: stamp, LastSuccess: stamp, State: "success", Checked: 6, Available: 5, Manual: 1})
	require.NoError(t, err)
	require.NoError(t, os.WriteFile(filepath.Join(filepath.Dir(scores), "rates-refresh-state.json"), rateState, 0600))
	initial = read()
	require.Equal(t, stamp, initial["cache_last_success_at"])
	require.Equal(t, 2, initial["cache_groups_updated"])
	require.Equal(t, stamp, initial["rates_last_success_at"])
	require.Equal(t, 5, initial["rates_available"])

	changed := map[string]any{"base_version": int64(0), "enabled": true, "interval_minutes": 15, "reason": "Quality polling interval"}
	saved, err := write("quality-schedule", "quality-setting-a", changed)
	require.NoError(t, err)
	repeated, err := write("quality-schedule", "quality-setting-a", changed)
	require.NoError(t, err)
	require.InDelta(t, saved.(map[string]any)["version"], repeated.(map[string]any)["version"], 0)
	require.Equal(t, saved.(map[string]any)["enabled"], repeated.(map[string]any)["enabled"])
	require.InDelta(t, saved.(map[string]any)["interval_minutes"], repeated.(map[string]any)["interval_minutes"], 0)
	state := read()
	require.Equal(t, int64(1), state["version"])
	require.Equal(t, 15, state["interval_minutes"])
	require.Equal(t, true, state["enabled"])

	_, err = write("quality-schedule", "quality-setting-a", map[string]any{"base_version": int64(0), "enabled": false, "interval_minutes": 5, "reason": "different"})
	require.ErrorContains(t, err, "idempotency_conflict")
	_, err = write("quality-schedule", "quality-setting-b", changed)
	require.ErrorContains(t, err, "version_conflict")
	for i, minutes := range []int{4, 361} {
		body := map[string]any{"base_version": int64(1), "enabled": true, "interval_minutes": minutes, "reason": "Bad interval"}
		_, err = write("quality-schedule", "quality-bad-"+string(rune('a'+i)), body)
		require.ErrorContains(t, err, "invalid_quality_interval")
	}
	body := map[string]any{"base_version": int64(1), "reason": "Fetch quality data now"}
	requested, err := write("quality-fetch", "quality-fetch-a", body)
	require.NoError(t, err)
	require.Equal(t, true, requested.(map[string]any)["queued"])
	state = read()
	require.Equal(t, int64(2), state["version"])
	require.Equal(t, true, state["queued"])
	marker := qualityRequestPath()
	raw, err := os.ReadFile(marker)
	require.NoError(t, err)
	var control qualityControl
	var fact model.PoolFact
	require.NoError(t, db.Where("fact_id = ? AND kind = ?", poolHash(qualityControlFact), qualityControlFact).Take(&fact).Error)
	require.NoError(t, common.UnmarshalJsonStr(fact.Document, &control))
	require.Equal(t, control.RequestID, string(raw))
	rateRequest, err := os.ReadFile(ratesRequestPath())
	require.NoError(t, err)
	require.Equal(t, control.RequestID, string(rateRequest))
	require.Greater(t, control.RequestedAt, int64(0))
	repeatedFetch, err := write("quality-fetch", "quality-fetch-a", body)
	require.NoError(t, err)
	require.InDelta(t, requested.(map[string]any)["version"], repeatedFetch.(map[string]any)["version"], 0)
	require.Equal(t, requested.(map[string]any)["queued"], repeatedFetch.(map[string]any)["queued"])
	_, err = write("quality-fetch", "quality-fetch-b", map[string]any{"base_version": int64(2), "reason": "Fetch again"})
	require.ErrorContains(t, err, "quality_fetch_pending")
	require.NoError(t, os.Remove(marker))
	statePath := filepath.Join(filepath.Dir(scores), "quality-refresh-state.json")
	stateDocument, err := common.Marshal(qualityStatus{LastAttempt: time.Now().Unix(), LastRequest: control.RequestID, State: "success", Scores: 1})
	require.NoError(t, err)
	require.NoError(t, os.WriteFile(statePath, stateDocument, 0600))
	_, err = write("quality-fetch", "quality-fetch-c", map[string]any{"base_version": int64(2), "reason": "Fetch again quickly"})
	require.ErrorContains(t, err, "quality_fetch_cooldown")
	state = read()
	require.Equal(t, control.RequestedAt+qualityManualCooldownSeconds, state["cooldown_until_at"])
	control.RequestedAt -= qualityManualCooldownSeconds + 1
	fact.Document, err = poolDocument(control)
	require.NoError(t, err)
	require.NoError(t, db.Save(&fact).Error)
	request, err := write("quality-fetch", "quality-fetch-d", map[string]any{"base_version": int64(2), "reason": "Fetch again after cooldown"})
	require.NoError(t, err)
	require.Equal(t, true, request.(map[string]any)["queued"])
	require.FileExists(t, marker)
	stale := qualityStatus{LastAttempt: time.Now().Unix() - 120, State: "running"}
	statusBytes, marshalErr := common.Marshal(stale)
	require.NoError(t, marshalErr)
	require.NoError(t, os.WriteFile(filepath.Join(filepath.Dir(scores), "quality-refresh-state.json"), statusBytes, 0600))
	state = read()
	require.Equal(t, "failed", state["last_status"])
	require.Equal(t, "service_unavailable", state["last_error"])

}
