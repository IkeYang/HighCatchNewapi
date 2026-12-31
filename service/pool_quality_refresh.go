package service

import (
	"bytes"
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"time"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/model"
	"github.com/QuantumNous/new-api/pkg/channel_scheduler/pools"
	"github.com/google/uuid"
	"gorm.io/gorm"
)

const (
	qualityControlFact           = "quality_control"
	qualityMinMinutes            = 5
	qualityMaxMinutes            = 360
	qualityManualCooldownSeconds = 60
)

var errQualityRefreshDisabled = errors.New("quality_refresh_disabled")

type qualityControl struct {
	Version         int64  `json:"version"`
	Enabled         bool   `json:"enabled"`
	IntervalMinutes int    `json:"interval_minutes"`
	UpdatedAt       int64  `json:"updated_at"`
	Actor           int    `json:"actor_id,omitempty"`
	Reason          string `json:"reason,omitempty"`
	RequestID       string `json:"request_id,omitempty"`
	RequestedAt     int64  `json:"requested_at,omitempty"`
}

type qualityStatus struct {
	LastAttempt int64  `json:"last_attempt_at"`
	LastSuccess int64  `json:"last_success_at"`
	LastRequest string `json:"last_request_id"`
	State       string `json:"state"`
	Scores      int    `json:"scores"`
	Error       string `json:"error,omitempty"`
}

type ratesStatus struct {
	LastAttempt int64  `json:"last_attempt_at"`
	LastSuccess int64  `json:"last_success_at"`
	State       string `json:"state"`
	Checked     int    `json:"checked"`
	Available   int    `json:"available"`
	Manual      int    `json:"manual_needed"`
	Error       string `json:"error,omitempty"`
}

func readRatesStatus() ratesStatus {
	path := filepath.Join(filepath.Dir(qualityPath()), "rates-refresh-state.json")
	info, err := os.Lstat(path)
	if err != nil || !info.Mode().IsRegular() || info.Size() > 4096 {
		return ratesStatus{State: "waiting"}
	}
	raw, err := os.ReadFile(path)
	var out ratesStatus
	if err != nil || common.Unmarshal(raw, &out) != nil || out.LastAttempt < 0 || out.LastSuccess < 0 || out.Checked < 0 || out.Available < 0 || out.Manual < 0 || !slices.Contains([]string{"", "waiting", "running", "success", "failed", "skipped"}, out.State) {
		return ratesStatus{State: "failed", Error: "service_unavailable"}
	}
	if out.Error != "" && !slices.Contains([]string{"service_unavailable", "configuration_invalid", "oversize"}, out.Error) {
		out.Error = "service_unavailable"
	}
	return out
}

func qualityPath() string {
	if path := os.Getenv("HC_V7_QUALITY_PATH"); path != "" {
		return path
	}
	if path := os.Getenv("UPSTREAM_BILLING_SNAPSHOT"); path != "" {
		return filepath.Join(filepath.Dir(path), "quality-scores.json")
	}
	return filepath.Join(os.TempDir(), "new-api-v7", "quality-scores.json")
}

func defaultQualityControl() qualityControl {
	return qualityControl{Enabled: true, IntervalMinutes: qualityMinMinutes}
}

func readQualityControl(tx *gorm.DB) (qualityControl, error) {
	control := defaultQualityControl()
	var fact model.PoolFact
	res := tx.Where("fact_id = ? AND kind = ?", poolHash(qualityControlFact), qualityControlFact).Limit(1).Find(&fact)
	if res.Error != nil {
		return qualityControl{}, res.Error
	}
	if res.RowsAffected == 0 {
		return control, nil
	}
	if len(fact.Document) > 4096 || common.UnmarshalJsonStr(fact.Document, &control) != nil || control.Version != fact.Revision || !validQualityInterval(control.IntervalMinutes) || control.UpdatedAt <= 0 || control.Actor < 0 || !validPoolReason(control.Reason) && control.Reason != "" || control.RequestID != "" && !pools.ValidID(control.RequestID) {
		return qualityControl{}, errors.New("invalid_quality_control")
	}
	return control, nil
}

func validQualityInterval(minutes int) bool {
	return minutes >= qualityMinMinutes && minutes <= qualityMaxMinutes
}

var qualityRequestID = regexp.MustCompile(`^[a-f0-9-]{36}$`)

func readQualityStatus() (qualityStatus, error) {
	path := filepath.Join(filepath.Dir(qualityPath()), "quality-refresh-state.json")
	info, err := os.Lstat(path)
	if errors.Is(err, os.ErrNotExist) {
		out := qualityStatus{State: "waiting"}
		snapshot := qualityPath()
		if snapshotInfo, statErr := os.Lstat(snapshot); statErr == nil && snapshotInfo.Mode().IsRegular() && snapshotInfo.Size() <= 2<<20 {
			var file struct {
				Schema int            `json:"schema_version"`
				Stamp  int64          `json:"generated_at"`
				Source string         `json:"source"`
				Scores []qualityScore `json:"channels"`
			}
			if bytes, readErr := os.ReadFile(snapshot); readErr == nil && common.Unmarshal(bytes, &file) == nil && file.Schema == 1 && file.Source == "quality_api" && file.Stamp > 0 && len(file.Scores) <= 2048 && file.Stamp <= time.Now().Unix()+30 {
				out.LastAttempt = file.Stamp
				out.Scores = len(file.Scores)
				if time.Now().Unix()-file.Stamp <= 6*60*60 {
					out.LastSuccess = file.Stamp
					out.State = "success"
				} else {
					out.State = "failed"
					out.Error = "service_unavailable"
				}
			}
		}
		return out, nil
	}
	if err != nil || !info.Mode().IsRegular() || info.Size() > 4096 {
		return qualityStatus{}, errors.New("quality_status_unavailable")
	}
	raw, err := os.ReadFile(path)
	var out qualityStatus
	if err != nil || common.Unmarshal(raw, &out) != nil || out.LastAttempt < 0 || out.LastSuccess < 0 || out.Scores < 0 || !slices.Contains([]string{"", "waiting", "running", "success", "failed", "skipped"}, out.State) {
		return qualityStatus{}, errors.New("quality_status_unavailable")
	}
	if out.Error != "" && !slices.Contains([]string{"service_unavailable", "invalid_batch", "private_target", "network_error", "configuration_invalid"}, out.Error) {
		out.Error = "service_unavailable"
	}
	return out, nil
}

func qualityScheduleView(tx *gorm.DB, now time.Time) (map[string]any, error) {
	control, err := readQualityControl(tx)
	if err != nil {
		return nil, err
	}
	state, err := readQualityStatus()
	if err != nil {
		return nil, err
	}
	requestPending := control.RequestID != "" && control.RequestID != state.LastRequest && now.Unix()-control.RequestedAt < 90
	cooldownUntil := int64(0)
	if control.RequestID != "" && control.RequestID == state.LastRequest {
		until := control.RequestedAt + qualityManualCooldownSeconds
		if until > now.Unix() {
			cooldownUntil = until
		}
	}
	next := int64(0)
	if control.Enabled {
		base := state.LastAttempt
		if base == 0 {
			base = state.LastSuccess
		}
		if base > 0 {
			next = base + int64(control.IntervalMinutes*60)
		}
	}
	running := state.State == "running" && now.Unix()-state.LastAttempt < 90
	status := state.State
	errorCode := state.Error
	if state.State == "running" && !running {
		status = "failed"
		errorCode = "service_unavailable"
	}
	rates := readRatesStatus()
	cacheAsOf := int64(0)
	cacheGroups := 0
	if runtime := schedulerPools.Load(); runtime != nil {
		if inputs := runtime.inputs.Load(); inputs != nil {
			for _, group := range inputs.Groups {
				cacheAsOf = max(cacheAsOf, group.AsOf)
				if group.AsOf > 0 && group.AsOf+900 > now.Unix() {
					cacheGroups++
				}
			}
		}
	}
	return map[string]any{
		"version": control.Version, "enabled": control.Enabled,
		"interval_minutes": control.IntervalMinutes, "min_interval_minutes": qualityMinMinutes,
		"max_interval_minutes": qualityMaxMinutes, "last_attempt_at": state.LastAttempt,
		"last_success_at": state.LastSuccess, "last_status": status,
		"last_error": errorCode, "scores": state.Scores, "running": running,
		"queued": requestPending || qualityRequestPending(), "next_run_at": next,
		"cooldown_until_at":     cooldownUntil,
		"rates_last_attempt_at": rates.LastAttempt, "rates_last_success_at": rates.LastSuccess,
		"rates_last_status": rates.State, "rates_last_error": rates.Error,
		"rates_checked": rates.Checked, "rates_available": rates.Available, "rates_manual_needed": rates.Manual,
		"cache_last_success_at": cacheAsOf, "cache_groups_updated": cacheGroups,
	}, nil
}

func qualityRequestPath() string {
	return filepath.Join(filepath.Dir(qualityPath()), "quality-refresh.request")
}

func ratesRequestPath() string {
	return filepath.Join(filepath.Dir(qualityPath()), "rates-refresh.request")
}

func qualityRequestPending() bool {
	info, err := os.Lstat(qualityRequestPath())
	return err == nil && info.Mode().IsRegular() && info.Size() <= 96 && time.Since(info.ModTime()) >= 0 && time.Since(info.ModTime()) < 90*time.Second
}

func writeQualityRequest(id string) error {
	return writeRefreshRequest(qualityRequestPath(), id)
}

func writeRatesRequest(id string) error {
	return writeRefreshRequest(ratesRequestPath(), id)
}

func writeRefreshRequest(path, id string) error {
	if !qualityRequestID.MatchString(id) {
		return errors.New("invalid_quality_control")
	}
	if info, err := os.Lstat(path); err == nil && (!info.Mode().IsRegular() || info.Size() > 96) {
		return errors.New("quality_request_unavailable")
	} else if err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	file, err := os.CreateTemp(filepath.Dir(path), ".quality-request-*")
	if err != nil {
		return err
	}
	temporary := file.Name()
	defer os.Remove(temporary)
	if err := file.Chmod(0600); err != nil {
		_ = file.Close()
		return err
	}
	if _, err := file.WriteString(id); err != nil {
		_ = file.Close()
		return err
	}
	if err := file.Sync(); err != nil {
		_ = file.Close()
		return err
	}
	if err := file.Close(); err != nil {
		return err
	}
	return os.Rename(temporary, path)
}

func PoolQualityWrite(ctx context.Context, actor int, action, key string, raw []byte) (any, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	r := schedulerPools.Load()
	if r == nil {
		return nil, model.ErrPoolStandby
	}
	if !r.operational || r.requireActive {
		return nil, errQualityRefreshDisabled
	}
	if actor <= 0 || !pools.ValidID(key) || len(key) < 8 || len(raw) == 0 || len(raw) > 2048 {
		return nil, errors.New("idempotency_key_required")
	}
	var cmd struct {
		Base     *int64 `json:"base_version"`
		Enabled  *bool  `json:"enabled,omitempty"`
		Interval *int   `json:"interval_minutes,omitempty"`
		Reason   string `json:"reason"`
	}
	dec := common.NewJSONStreamDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if dec.Decode(&cmd) != nil || dec.Decode(new(any)) != io.EOF || cmd.Base == nil || *cmd.Base < 0 || !validPoolReason(cmd.Reason) {
		return nil, errors.New("invalid_quality_control")
	}
	if action == "quality-schedule" {
		if cmd.Enabled == nil || cmd.Interval == nil || !validQualityInterval(*cmd.Interval) {
			return nil, errors.New("invalid_quality_interval")
		}
	} else if action != "quality-fetch" || cmd.Enabled != nil || cmd.Interval != nil {
		return nil, errors.New("invalid_quality_control")
	}
	op := model.PoolOperation{OpID: poolHash("quality-refresh-op", actor, key), Digest: poolHash(action, raw), Stamp: r.now().Unix()}
	r.mutation.Lock()
	defer r.mutation.Unlock()
	var prior model.PoolOperation
	found := r.db.Where("op_id = ?", op.OpID).Limit(1).Find(&prior)
	if found.Error != nil {
		return nil, found.Error
	}
	if found.RowsAffected > 0 {
		if prior.Digest != op.Digest {
			return nil, poolConflict("idempotency_conflict", 0)
		}
		var old any
		if err := common.UnmarshalJsonStr(prior.Result, &old); err != nil {
			return nil, err
		}
		if action == "quality-fetch" && !qualityRequestPending() {
			var fact model.PoolFact
			if err := r.db.Where("fact_id = ? AND kind = ?", poolHash(qualityControlFact), qualityControlFact).Limit(1).Take(&fact).Error; err != nil {
				return nil, err
			}
			var control qualityControl
			if common.UnmarshalJsonStr(fact.Document, &control) != nil {
				return nil, errors.New("invalid_quality_control")
			}
			status, err := readQualityStatus()
			if err != nil {
				return nil, err
			}
			if control.RequestID != "" && status.LastRequest != control.RequestID && r.now().Unix()-control.RequestedAt < 90 {
				if err := writeQualityRequest(control.RequestID); err != nil {
					return nil, err
				}
			}
		}
		if action == "quality-fetch" {
			var fact model.PoolFact
			if err := r.db.Where("fact_id = ? AND kind = ?", poolHash(qualityControlFact), qualityControlFact).Limit(1).Take(&fact).Error; err != nil {
				return nil, err
			}
			var control qualityControl
			if common.UnmarshalJsonStr(fact.Document, &control) != nil || !qualityRequestID.MatchString(control.RequestID) {
				return nil, errors.New("invalid_quality_control")
			}
			if err := writeRatesRequest(control.RequestID); err != nil {
				return nil, err
			}
		}
		return old, nil
	}
	var output map[string]any
	err := r.transaction(func(tx *gorm.DB) error {
		control, err := readQualityControl(tx)
		if err != nil {
			return err
		}
		if control.Version != *cmd.Base {
			return poolConflict("version_conflict", control.Version)
		}
		control.Version++
		control.UpdatedAt = r.now().Unix()
		control.Actor = actor
		control.Reason = cmd.Reason
		if action == "quality-schedule" {
			control.Enabled = *cmd.Enabled
			control.IntervalMinutes = *cmd.Interval
		} else {
			state, readErr := readQualityStatus()
			if readErr != nil {
				return readErr
			}
			if qualityRequestPending() || control.RequestID != "" && state.LastRequest != control.RequestID && r.now().Unix()-control.RequestedAt < 90 {
				return poolConflict("quality_fetch_pending", control.Version-1)
			}
			if control.RequestID != "" && state.LastRequest == control.RequestID && r.now().Unix()-control.RequestedAt < qualityManualCooldownSeconds {
				return poolConflict("quality_fetch_cooldown", control.Version-1)
			}
			control.RequestID = uuid.NewString()
			control.RequestedAt = control.UpdatedAt
		}
		doc, err := poolDocument(control)
		if err != nil {
			return err
		}
		fact := model.PoolFact{FactID: poolHash(qualityControlFact), Kind: qualityControlFact, Revision: control.Version, Stamp: control.UpdatedAt, Document: doc}
		if err := tx.Save(&fact).Error; err != nil {
			return err
		}
		if err := storePoolRecord(tx, model.PoolRecord{KeyHash: poolHash("audit", op.OpID), Kind: "audit", Reason: action, Version: control.Version, Stamp: control.UpdatedAt}, map[string]any{"actor_id": actor, "action": action, "reason": cmd.Reason, "base_version": *cmd.Base, "interval_minutes": control.IntervalMinutes, "enabled": control.Enabled}); err != nil {
			return err
		}
		if action == "quality-fetch" {
			output = map[string]any{"version": control.Version, "queued": true}
		} else {
			view, err := qualityScheduleView(tx, r.now())
			if err != nil {
				return err
			}
			output = view
		}
		op.Result, err = poolDocument(output)
		if err != nil {
			return err
		}
		return tx.Create(&op).Error
	})
	if err != nil {
		return nil, err
	}
	if action == "quality-fetch" {
		var control qualityControl
		var fact model.PoolFact
		if err := r.db.Where("fact_id = ? AND kind = ?", poolHash(qualityControlFact), qualityControlFact).Limit(1).Take(&fact).Error; err != nil {
			return nil, err
		}
		if common.UnmarshalJsonStr(fact.Document, &control) != nil || !qualityRequestID.MatchString(control.RequestID) {
			return nil, errors.New("invalid_quality_control")
		}
		if err := writeQualityRequest(control.RequestID); err != nil {
			return nil, err
		}
		if err := writeRatesRequest(control.RequestID); err != nil {
			return nil, err
		}
	}
	return output, nil
}
