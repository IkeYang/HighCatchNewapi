package channelscheduler

import (
	"errors"
	"io"
	"os"
	"path/filepath"
	"slices"

	"github.com/QuantumNous/new-api/common"
)

type storedChannel struct {
	AdmissionEpoch       uint64              `json:"admission_epoch,omitempty"`
	DeliveryBufferUntil  int64               `json:"delivery_buffer_until,omitempty"`
	SoftExitPreviousMode string              `json:"soft_exit_previous_mode,omitempty"`
	PolicyRevision       uint64              `json:"policy_revision"`
	Identity             string              `json:"identity"`
	Channel              Channel             `json:"channel"`
	Policy               Policy              `json:"policy"`
	Metrics              map[string]*Metrics `json:"metrics"`
}

type storedState struct {
	ProbeRevision  uint64          `json:"probe_revision"`
	ConfigRevision uint64          `json:"config_revision"`
	Schema         int             `json:"schema"`
	Config         Config          `json:"config"`
	Version        uint64          `json:"version"`
	NextID         uint64          `json:"next_id"`
	NextProbeID    uint64          `json:"next_probe_id"`
	Updated        int64           `json:"updated"`
	Channels       []storedChannel `json:"channels"`
	History        []Event         `json:"history"`
}

func (e *Engine) Load() error {
	if e.path == "" {
		return nil
	}
	f, err := os.Open(e.path)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	defer f.Close()
	data, err := io.ReadAll(io.LimitReader(f, 16*1024*1024+1))
	if err != nil {
		return err
	}
	if len(data) > 16*1024*1024 {
		return errors.New("scheduler state exceeds size limit")
	}
	var saved storedState
	if err = common.Unmarshal(data, &saved); err != nil {
		return err
	}
	if saved.Config.ProbeModels == nil {
		saved.Config.ProbeModels = []string{DefaultProbeModel}
	}
	if saved.Config.PeakRecoveryIntervalMinutes == 0 {
		saved.Config.PeakRecoveryIntervalMinutes = 30
	}
	if saved.Config.FirstEventTimeoutSeconds == 0 {
		saved.Config.FirstEventTimeoutSeconds = 60
	}
	if saved.Config.AffinityRetryLimit == 0 {
		saved.Config.AffinityRetryLimit = defaultConfig().AffinityRetryLimit
	}
	defaults := defaultConfig()
	if saved.Config.HighCachePool.Selection == "" {
		saved.Config.HighCachePool = defaults.HighCachePool
	}
	if saved.Config.ConsecutiveFailureThreshold == 0 {
		saved.Config.ConsecutiveFailureThreshold = defaults.ConsecutiveFailureThreshold
	}
	if saved.Config.ErrorRateWindow == 0 {
		saved.Config.ErrorRateWindow = defaults.ErrorRateWindow
	}
	if saved.Config.ErrorRateThresholdPercent == 0 {
		saved.Config.ErrorRateThresholdPercent = defaults.ErrorRateThresholdPercent
	}
	if saved.Config.IdleProbeFailureThreshold == 0 {
		saved.Config.IdleProbeFailureThreshold = defaults.IdleProbeFailureThreshold
	}
	if saved.Schema != 1 || ValidateConfig(saved.Config) != nil {
		return errors.New("invalid scheduler state")
	}
	channels := make(map[int]*channelState, len(saved.Channels))
	for _, item := range saved.Channels {
		if item.Channel.ID <= 0 || ValidatePolicy(item.Policy) != nil || len(item.Metrics) > 4096 {
			return errors.New("invalid stored channel policy")
		}
		if item.Metrics == nil {
			item.Metrics = make(map[string]*Metrics)
		}
		if item.SoftExitPreviousMode != "" && item.SoftExitPreviousMode != "auto" && item.SoftExitPreviousMode != "manual" && item.SoftExitPreviousMode != "paused" {
			return errors.New("invalid stored soft exit mode")
		}
		item.Channel.Identity = item.Identity
		metrics := make(map[string]*Metrics, len(item.Metrics))
		for key, m := range item.Metrics {
			if m == nil || len(key) > 513 || len(m.Model) > 256 || len(m.Group) > 256 || m.Requests < 0 || m.Successes < 0 || m.Failures < 0 || m.SoftRecoverySuccesses < 0 || m.SoftConsecutiveFailures < 0 || len(m.FailureWindow) > 1000 || len(m.SoftFailureWindow) > 1000 {
				return errors.New("invalid stored channel metrics")
			}
			if m.SoftState == "" {
				m.SoftState, m.SoftAdmissionPercent = "normal", 100
			}
			if m.SoftAdmissionPercent != 0 && m.SoftAdmissionPercent != 5 && m.SoftAdmissionPercent != 10 && m.SoftAdmissionPercent != 25 && m.SoftAdmissionPercent != 50 && m.SoftAdmissionPercent != 100 {
				return errors.New("invalid stored soft admission percentage")
			}
			if m.SoftFailureWindow == nil {
				m.SoftFailureWindow = slices.Clone(m.FailureWindow)
			}
			if m.SoftState != softAdmissionState(m.SoftAdmissionPercent) || m.SoftAdmissionCursor < 0 || m.SoftAdmissionCursor >= 100 {
				return errors.New("invalid stored soft admission state")
			}
			m.probeInFlight = false
			if m.Group == "" && len(item.Channel.Groups) == 1 {
				m.Group = item.Channel.Groups[0]
			}
			if m.RoutingModel == "" {
				m.RoutingModel = m.Model
			}
			if m.RecoveryProbeInFlight {
				m.Health = "open"
				m.RecoveryStage = 0
				m.RecoverySuccesses = 0
				m.FirstProbeSuccessAt = 0
				m.ManualRecovery = false
				m.RecoveryAnchorAt = e.now().Unix()
				m.RecoveryGeneration++
				m.RecoveryReason = "recovery_probe_abandoned"
			}
			m.RecoveryProbeInFlight = false
			if m.IdleProbeInFlight {
				m.IdleProbeLastAt = e.now().Unix()
				m.IdleProbeReason = "idle_probe_abandoned"
			}
			m.IdleProbeInFlight = false
			if (m.Health == "open" || m.Health == "half_open") && m.RecoveryAnchorAt == 0 {
				m.RecoveryAnchorAt = m.LastSeen
				if m.RecoveryAnchorAt == 0 {
					m.RecoveryAnchorAt = e.now().Unix()
				}
				m.RecoveryStage = 0
				m.RecoverySuccesses = 0
				m.FirstProbeSuccessAt = 0
				m.ManualRecovery = false
			}
			metrics[metricKey(m.Model, m.Group)] = m
		}
		channels[item.Channel.ID] = &channelState{channel: item.Channel, policy: item.Policy, metrics: metrics, policyRevision: item.PolicyRevision, admissionEpoch: item.AdmissionEpoch, deliveryBufferUntil: item.DeliveryBufferUntil, softExitPreviousMode: item.SoftExitPreviousMode}
	}
	if len(saved.History) > HistoryLimit {
		saved.History = saved.History[len(saved.History)-HistoryLimit:]
	}
	e.mu.Lock()
	defer e.mu.Unlock()
	e.channels = channels
	e.config = saved.Config
	e.configRevision = saved.ConfigRevision
	e.probeRevision = saved.ProbeRevision
	e.version = saved.Version
	e.nextID = saved.NextID
	e.nextProbeID = saved.NextProbeID
	e.updated = saved.Updated
	e.history = saved.History
	e.historyStart = 0
	for _, state := range e.channels {
		for _, metric := range state.metrics {
			e.refreshRecoveryScheduleLocked(state, metric)
		}
	}
	return nil
}

// writeLocked is only used while holding writeMu and mu. Request observations
// never perform disk I/O; the service coalesces persistence on a timer.
func (e *Engine) writeLocked() error {
	if e.path == "" {
		return nil
	}
	history := make([]Event, 0, len(e.history))
	history = append(history, e.history[e.historyStart:]...)
	history = append(history, e.history[:e.historyStart]...)
	saved := storedState{ProbeRevision: e.probeRevision, Schema: 1, Config: e.config, Version: e.version, NextID: e.nextID, NextProbeID: e.nextProbeID, Updated: e.updated, History: history, ConfigRevision: e.configRevision}
	for _, s := range e.channels {
		saved.Channels = append(saved.Channels, storedChannel{Identity: s.channel.Identity, Channel: s.channel, Policy: s.policy, Metrics: s.metrics, PolicyRevision: s.policyRevision, AdmissionEpoch: s.admissionEpoch, DeliveryBufferUntil: s.deliveryBufferUntil, SoftExitPreviousMode: s.softExitPreviousMode})
	}
	data, err := common.Marshal(saved)
	if err != nil {
		return err
	}
	if len(data) > 16*1024*1024 {
		return errors.New("scheduler state exceeds size limit")
	}
	dir := filepath.Dir(e.path)
	if err = os.MkdirAll(dir, 0700); err != nil {
		return err
	}
	f, err := os.CreateTemp(dir, ".channel-scheduler-*")
	if err != nil {
		return err
	}
	name := f.Name()
	defer os.Remove(name)
	if err = f.Chmod(0600); err == nil {
		_, err = f.Write(data)
	}
	if err == nil {
		err = f.Sync()
	}
	closeErr := f.Close()
	if err == nil {
		err = closeErr
	}
	if err == nil {
		err = os.Rename(name, e.path)
	}
	if err != nil {
		e.storageError = "scheduler state could not be persisted"
	} else {
		e.storageError = ""
	}
	return err
}

func (e *Engine) Save() error {
	e.writeMu.Lock()
	defer e.writeMu.Unlock()
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.loadFailed {
		return errors.New("corrupt scheduler state requires explicit configuration")
	}
	err := e.writeLocked()
	if err != nil {
		e.storageError = "scheduler state could not be persisted"
	}
	return err
}

func (e *Engine) SetConfig(config Config) (uint64, error) {
	e.writeMu.Lock()
	defer e.writeMu.Unlock()
	e.mu.Lock()
	defer e.mu.Unlock()
	if config.HighCachePool.Selection == "" {
		config.HighCachePool = e.config.HighCachePool
	}
	if config.PeakRecoveryIntervalMinutes == 0 {
		config.PeakRecoveryIntervalMinutes = e.config.PeakRecoveryIntervalMinutes
	}
	if config.FirstEventTimeoutSeconds == 0 {
		config.FirstEventTimeoutSeconds = e.config.FirstEventTimeoutSeconds
	}
	if config.AffinityRetryLimit == 0 {
		config.AffinityRetryLimit = e.config.AffinityRetryLimit
	}
	if config.ProbeModels == nil {
		config.ProbeModels = slices.Clone(e.config.ProbeModels)
	}
	if config.ConsecutiveFailureThreshold == 0 {
		config.ConsecutiveFailureThreshold = e.config.ConsecutiveFailureThreshold
	}
	if config.ErrorRateWindow == 0 {
		config.ErrorRateWindow = e.config.ErrorRateWindow
	}
	if config.ErrorRateThresholdPercent == 0 {
		config.ErrorRateThresholdPercent = e.config.ErrorRateThresholdPercent
	}
	if config.IdleProbeFailureThreshold == 0 {
		config.IdleProbeFailureThreshold = e.config.IdleProbeFailureThreshold
	}
	return e.setConfigLocked(config)
}

func (e *Engine) PatchConfig(mode *string, interval *int, models ...*[]string) (uint64, error) {
	patch := ConfigPatch{Mode: mode, PeakRecoveryIntervalMinutes: interval}
	if len(models) > 0 {
		patch.ProbeModels = models[0]
	}
	return e.PatchSettings(patch)
}

func (e *Engine) PatchSettings(patch ConfigPatch) (uint64, error) {
	e.writeMu.Lock()
	defer e.writeMu.Unlock()
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.setConfigLocked(patch.apply(e.config))
}

func (e *Engine) FirstEventTimeoutSeconds() int {
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.config.FirstEventTimeoutSeconds
}

func (e *Engine) PatchFirstEventTimeout(seconds int) (uint64, error) {
	return e.PatchSettings(ConfigPatch{FirstEventTimeoutSeconds: &seconds})
}

func (e *Engine) setConfigLocked(config Config) (uint64, error) {
	if err := ValidateConfig(config); err != nil {
		return 0, err
	}
	config.ProbeModels = append([]string{}, config.ProbeModels...)
	config.HighCachePool.ChannelIDs = append([]int{}, config.HighCachePool.ChannelIDs...)
	slices.Sort(config.HighCachePool.ChannelIDs)
	slices.Sort(config.ProbeModels)
	before := e.config
	beforeRevision := e.configRevision
	beforeProbeRevision := e.probeRevision
	version := e.version
	if config.Mode != before.Mode || !slices.Equal(config.ProbeModels, before.ProbeModels) {
		e.configRevision++
	}
	if !slices.Equal(config.ProbeModels, before.ProbeModels) {
		e.probeRevision++
	}
	e.config = config
	e.version++
	e.updated = e.now().Unix()
	if err := e.writeLocked(); err != nil {
		e.config = before
		e.configRevision = beforeRevision
		e.probeRevision = beforeProbeRevision
		e.version = version
		return 0, err
	}
	e.loadFailed = false
	reason := "scheduler_mode_" + config.Mode
	if config.HighCachePool.Selection != before.HighCachePool.Selection || config.HighCachePool.ProbabilityPercent != before.HighCachePool.ProbabilityPercent || !slices.Equal(config.HighCachePool.ChannelIDs, before.HighCachePool.ChannelIDs) {
		reason = "high_cache_pool_updated"
	}
	if config.ConsecutiveFailureThreshold != before.ConsecutiveFailureThreshold || config.ErrorRateWindow != before.ErrorRateWindow || config.ErrorRateThresholdPercent != before.ErrorRateThresholdPercent || config.IdleProbeFailureThreshold != before.IdleProbeFailureThreshold {
		reason = "circuit_breaker_settings_updated"
	}
	if !slices.Equal(config.ProbeModels, before.ProbeModels) {
		reason = "probe_models_updated"
	}
	e.addEventLocked(Event{Type: "config", Reason: reason})
	return e.version, nil
}

func (e *Engine) SetPolicy(id int, policy Policy, reason string) (uint64, error) {
	if err := ValidatePolicy(policy); err != nil {
		return 0, err
	}
	e.writeMu.Lock()
	defer e.writeMu.Unlock()
	e.mu.Lock()
	defer e.mu.Unlock()
	s := e.channels[id]
	if s == nil {
		return 0, errors.New("channel not found")
	}
	before := s.policy
	beforeResume := s.softExitPreviousMode
	beforeRevision := s.policyRevision
	version := e.version
	s.policy = policy
	if before.Mode != policy.Mode {
		s.softExitPreviousMode = ""
	}
	s.policyRevision++
	e.version++
	e.updated = e.now().Unix()
	if err := e.writeLocked(); err != nil {
		s.policy = before
		s.softExitPreviousMode = beforeResume
		s.policyRevision = beforeRevision
		e.version = version
		return 0, err
	}
	if reason == "" {
		reason = "channel_policy_updated"
	}
	e.addEventLocked(Event{Type: "policy", ChannelID: id, ChannelName: s.channel.Name, Reason: reason})
	return e.version, nil
}

// SetSoftExit stops new sessions without changing existing affinity, channel
// status, procurement policy or health evidence. Resuming restores only mode.
func (e *Engine) SetSoftExit(id int, enabled bool) (uint64, error) {
	e.writeMu.Lock()
	defer e.writeMu.Unlock()
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.setSoftExitLocked(id, enabled)
}

// SetSoftExitForAdmission handles a delayed automatic failure action. Checking
// the attempt generation and applying drain share the same lock as restoration.
func (e *Engine) SetSoftExitForAdmission(id int, identity string, epoch uint64) (uint64, error) {
	e.writeMu.Lock()
	defer e.writeMu.Unlock()
	e.mu.Lock()
	defer e.mu.Unlock()
	s := e.channels[id]
	if s == nil || s.channel.Identity != identity || s.admissionEpoch != epoch {
		return e.version, nil
	}
	return e.setSoftExitLocked(id, true)
}

func (e *Engine) setSoftExitLocked(id int, enabled bool) (uint64, error) {
	s := e.channels[id]
	if s == nil {
		return 0, errors.New("channel not found")
	}
	if s.channel.Status != common.ChannelStatusEnabled {
		return 0, errors.New("soft exit requires an enabled channel")
	}
	if enabled && s.policy.Mode == "paused" {
		return 0, errors.New("resume the paused channel policy before enabling soft exit")
	}
	if enabled && s.policy.Mode == "drain" || !enabled && s.policy.Mode != "drain" {
		return e.version, nil
	}
	before, beforeResume := s.policy.Mode, s.softExitPreviousMode
	beforeRevision, version, updated := s.policyRevision, e.version, e.updated
	if enabled {
		s.softExitPreviousMode, s.policy.Mode = s.policy.Mode, "drain"
	} else {
		mode := s.softExitPreviousMode
		if mode == "" {
			mode = "auto"
		}
		s.policy.Mode, s.softExitPreviousMode = mode, ""
	}
	s.policyRevision++
	e.version++
	e.updated = e.now().Unix()
	if err := e.writeLocked(); err != nil {
		s.policy.Mode, s.softExitPreviousMode = before, beforeResume
		s.policyRevision, e.version, e.updated = beforeRevision, version, updated
		return 0, err
	}
	reason := "manual_soft_exit_enabled"
	if !enabled {
		reason = "manual_soft_exit_disabled"
	}
	e.addEventLocked(Event{Type: "policy", ChannelID: id, ChannelName: s.channel.Name, Reason: reason})
	return e.version, nil
}

// RestoreAdmission explicitly clears manual and automatic soft exits for one
// enabled account. It preserves historical observations and reservations; only
// fresh outcomes can populate the new admission window.
func (e *Engine) RestoreAdmission(id int) (uint64, error) {
	e.writeMu.Lock()
	defer e.writeMu.Unlock()
	e.mu.Lock()
	defer e.mu.Unlock()
	s := e.channels[id]
	if s == nil {
		return 0, errors.New("channel not found")
	}
	if s.channel.Status != common.ChannelStatusEnabled {
		return 0, errors.New("admission restoration requires an enabled channel")
	}
	if s.policy.Mode == "paused" || s.policy.Mode == "drain" && s.softExitPreviousMode == "paused" {
		return 0, errors.New("resume the paused channel policy before restoring admission")
	}
	beforeMode, beforeResume := s.policy.Mode, s.softExitPreviousMode
	beforeRevision, beforeEpoch, version, updated := s.policyRevision, s.admissionEpoch, e.version, e.updated
	beforeMetrics := make(map[string]Metrics, len(s.metrics))
	changed := s.policy.Mode == "drain"
	for key, m := range s.metrics {
		before := *m
		before.FailureWindow = slices.Clone(m.FailureWindow)
		before.SoftFailureWindow = slices.Clone(m.SoftFailureWindow)
		beforeMetrics[key] = before
		if softAdmissionPercent(m) < 100 || m.SoftNextRecoveryAt != 0 || m.SoftRecoveryAnchorAt != 0 || m.SoftLastFailureAt != 0 || m.SoftAdmissionCursor != 0 ||
			m.SoftRecoverySuccesses != 0 || m.SoftConsecutiveFailures != 0 || len(m.SoftFailureWindow) > 0 || len(m.FailureWindow) > 0 || m.ConsecutiveFailures != 0 || m.IdleProbeFailures != 0 || m.Health == "open" || m.Health == "half_open" ||
			m.RecoveryStage != 0 || m.RecoverySuccesses != 0 || m.FirstProbeSuccessAt != 0 || m.RecoveryAnchorAt != 0 || m.NextProbeAt != 0 ||
			m.OpenUntil != 0 || m.CooldownSeconds != 0 || m.ManualProbeRequested || m.ManualRecovery || m.RecoveryProbeInFlight || m.IdleProbeInFlight || m.probeInFlight {
			changed = true
		}
	}
	if !changed {
		return e.version, nil
	}
	if s.policy.Mode == "drain" {
		mode := s.softExitPreviousMode
		if mode != "auto" && mode != "manual" {
			mode = "auto"
		}
		s.policy.Mode, s.softExitPreviousMode = mode, ""
	}
	for _, m := range s.metrics {
		m.SoftAdmissionPercent, m.SoftState, m.SoftAdmissionCursor = 100, "normal", 0
		m.SoftNextRecoveryAt, m.SoftRecoveryAnchorAt, m.SoftLastFailureAt = 0, 0, 0
		m.SoftRecoverySuccesses, m.SoftConsecutiveFailures, m.FailureWindow, m.SoftFailureWindow = 0, 0, nil, nil
		m.ConsecutiveFailures, m.IdleProbeFailures = 0, 0
		if m.Health == "open" || m.Health == "half_open" {
			// An administrative override is not a successful upstream probe.
			m.Health = "unknown"
		}
		m.RecoveryStage, m.RecoverySuccesses = 0, 0
		m.FirstProbeSuccessAt, m.RecoveryAnchorAt, m.NextProbeAt, m.OpenUntil, m.CooldownSeconds = 0, 0, 0, 0, 0
		m.ManualProbeRequested, m.RecoveryProbeInFlight, m.IdleProbeInFlight, m.probeInFlight = false, false, false, false
		m.ManualRecovery = false
		m.RecoveryReason = "manual_admission_restored"
		m.RecoveryGeneration++
	}
	s.policyRevision++
	s.admissionEpoch++
	e.version++
	e.updated = e.now().Unix()
	if err := e.writeLocked(); err != nil {
		s.policy.Mode, s.softExitPreviousMode = beforeMode, beforeResume
		s.policyRevision, s.admissionEpoch, e.version, e.updated = beforeRevision, beforeEpoch, version, updated
		for key, before := range beforeMetrics {
			*s.metrics[key] = before
		}
		return 0, err
	}
	s.reason = "manual_admission_restored"
	e.addEventLocked(Event{Type: "policy", ChannelID: id, ChannelName: s.channel.Name, Reason: "manual_admission_restored"})
	return e.version, nil
}

func (e *Engine) SetStorageError() {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.loadFailed = true
	e.storageError = "scheduler state could not be loaded; observation mode is active"
}

// RotateQuarantinedCredential preserves policy during a verified OAuth refresh.
// Callers serialize this with registry refresh and never use it for arbitrary
// key edits, which must still invalidate the account's price and health state.
func (e *Engine) RotateQuarantinedCredential(id int, before, after string) error {
	e.writeMu.Lock()
	defer e.writeMu.Unlock()
	e.mu.Lock()
	defer e.mu.Unlock()
	s := e.channels[id]
	if s == nil {
		return nil
	}
	if s.channel.Status != common.ChannelStatusQuarantined || s.channel.Identity != before || after == "" {
		return errors.New("quarantine credential identity changed")
	}
	s.channel.Identity = after
	if err := e.writeLocked(); err != nil {
		s.channel.Identity = before
		return err
	}
	return nil
}
