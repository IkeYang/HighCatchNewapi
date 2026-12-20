package channelscheduler

import (
	"slices"
	"time"
)

const deliveryBufferDuration = time.Second
const deliveryBufferRetention = 30 * time.Minute
const softRecoveryInterval = 5 * time.Minute

// DeliveryBuffer reports the current protection for a concrete account.
// Reading it never extends the incident window or changes routing admission.
func (e *Engine) DeliveryBuffer(id int) time.Duration {
	e.mu.Lock()
	defer e.mu.Unlock()
	if s := e.channels[id]; s != nil && s.deliveryBufferUntil > e.now().Unix() {
		return deliveryBufferDuration
	}
	return 0
}

func softAdmissionPercent(m *Metrics) int {
	if m == nil || m.SoftState == "" {
		return 100
	}
	return m.SoftAdmissionPercent
}

func softAdmissionState(percent int) string {
	switch percent {
	case 0:
		return "draining"
	case 5, 10, 25, 50:
		return "reduced"
	default:
		return "normal"
	}
}

func (e *Engine) beginSoftCanaryLocked(m *Metrics) {
	now := e.now().Unix()
	m.SoftAdmissionPercent, m.SoftState, m.SoftAdmissionCursor = 5, softAdmissionState(5), 0
	m.SoftRecoverySuccesses, m.SoftConsecutiveFailures = 0, 0
	m.SoftFailureWindow = nil
	m.SoftRecoveryAnchorAt = now
	m.SoftLastFailureAt = 0
	m.SoftNextRecoveryAt = now + int64(softRecoveryInterval/time.Second)
}

// advanceSoftAdmissionLocked consumes one admission opportunity only on a real
// selection. A cheap reduced channel cannot win every request through price.
func (e *Engine) advanceSoftAdmissionLocked(m *Metrics, affinity bool) bool {
	percent := softAdmissionPercent(m)
	if affinity || percent == 100 || e.config.Mode == "observe" {
		return true
	}
	if percent == 0 {
		return false
	}
	m.SoftAdmissionCursor += percent
	if m.SoftAdmissionCursor >= 100 {
		m.SoftAdmissionCursor -= 100
		return true
	}
	return false
}

// observeSoftAdmissionLocked uses only confirmed real outcomes for reductions.
// A later success is required to advance each quiet recovery interval; simply
// opening the dashboard or having no traffic cannot restore admission.
func (e *Engine) observeSoftAdmissionLocked(s *channelState, m *Metrics, success bool) {
	now := e.now().Unix()
	if m.SoftState == "" {
		m.SoftState, m.SoftAdmissionPercent = "normal", 100
	}
	m.SoftFailureWindow = append(m.SoftFailureWindow, !success)
	if len(m.SoftFailureWindow) > e.config.ErrorRateWindow {
		m.SoftFailureWindow = slices.Clone(m.SoftFailureWindow[len(m.SoftFailureWindow)-e.config.ErrorRateWindow:])
	}
	if !success {
		m.SoftLastFailureAt = now
		m.SoftRecoverySuccesses, m.SoftConsecutiveFailures = 0, m.SoftConsecutiveFailures+1
		if m.SoftAdmissionPercent < 100 {
			m.SoftRecoveryAnchorAt = now
			m.SoftNextRecoveryAt = now + int64(softRecoveryInterval/time.Second)
		}
	}
	if success {
		m.SoftConsecutiveFailures = 0
	}
	desired := 100
	softFailures := 0
	for _, failed := range m.SoftFailureWindow {
		if failed {
			softFailures++
		}
	}
	if len(m.SoftFailureWindow) == e.config.ErrorRateWindow {
		switch {
		case softFailures*100 >= len(m.SoftFailureWindow)*45:
			desired = 0
		case softFailures*100 >= len(m.SoftFailureWindow)*35:
			desired = 25
		case softFailures*100 >= len(m.SoftFailureWindow)*25:
			desired = 50
		}
	}
	canary := m.SoftAdmissionPercent == 5 || m.SoftAdmissionPercent == 10
	canaryRateExceeded := len(m.SoftFailureWindow) == e.config.ErrorRateWindow &&
		softFailures*100 > len(m.SoftFailureWindow)*20
	if !success && canary && (m.SoftConsecutiveFailures >= e.config.ConsecutiveFailureThreshold || canaryRateExceeded) {
		// Canary fails after three consecutive real failures or a full window
		// above 20% errors, rather than on one isolated failure.
		e.resetRecoveryLocked(m, "soft_canary_failed")
		e.addEventLocked(Event{Type: "health", ChannelID: s.channel.ID, ChannelName: s.channel.Name, Model: m.Model, Group: m.Group, Reason: "soft_admission_reduced"})
		return
	}
	if canary {
		if success {
			e.observeSoftRecoverySuccessLocked(s, m)
		}
		return
	}
	// Old observations must not immediately undo a verified recovery step.
	if desired < m.SoftAdmissionPercent && (!success || m.SoftRecoveryAnchorAt == 0 || m.SoftLastFailureAt >= m.SoftRecoveryAnchorAt) {
		m.SoftAdmissionPercent, m.SoftState = desired, softAdmissionState(desired)
		m.SoftRecoveryAnchorAt = now
		m.SoftNextRecoveryAt = now + int64(softRecoveryInterval/time.Second)
		m.SoftAdmissionCursor = 0
		m.SoftRecoverySuccesses = 0
		e.addEventLocked(Event{Type: "health", ChannelID: s.channel.ID, ChannelName: s.channel.Name, Model: m.Model, Group: m.Group, Reason: "soft_admission_reduced"})
	}
	if success {
		e.observeSoftRecoverySuccessLocked(s, m)
	}
}

// Existing opted-in probes may supply success evidence without adding synthetic
// requests to the real failure window. Failed probes never restore admission.
func (e *Engine) observeSoftRecoverySuccessLocked(s *channelState, m *Metrics) {
	now := e.now().Unix()
	if softAdmissionPercent(m) == 100 || m.Health == "open" || m.Health == "half_open" ||
		m.SoftNextRecoveryAt == 0 || now < m.SoftNextRecoveryAt || now <= m.SoftRecoveryAnchorAt {
		return
	}
	m.SoftRecoverySuccesses++
	required := 3
	if m.SoftAdmissionPercent >= 25 {
		required = 5
	}
	if m.SoftRecoverySuccesses < required {
		return
	}
	switch m.SoftAdmissionPercent {
	case 0:
		m.SoftAdmissionPercent = 5
	case 5:
		m.SoftAdmissionPercent = 10
	case 10:
		m.SoftAdmissionPercent = 25
	case 25:
		m.SoftAdmissionPercent = 50
	default:
		m.SoftAdmissionPercent = 100
	}
	m.SoftState = softAdmissionState(m.SoftAdmissionPercent)
	m.SoftRecoveryAnchorAt = now
	m.SoftAdmissionCursor = 0
	m.SoftRecoverySuccesses, m.SoftConsecutiveFailures = 0, 0
	m.SoftNextRecoveryAt = now + int64(softRecoveryInterval/time.Second)
	if m.SoftAdmissionPercent == 100 {
		m.SoftNextRecoveryAt = 0
	}
	e.addEventLocked(Event{Type: "health", ChannelID: s.channel.ID, ChannelName: s.channel.Name, Model: m.Model, Group: m.Group, Reason: "soft_admission_recovered"})
}
