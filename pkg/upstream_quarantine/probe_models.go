package upstreamquarantine

import (
	"errors"
	"slices"
	"strings"
)

type ModelSchedule struct {
	Model       string `json:"model"`
	NextProbeAt int64  `json:"next_probe_at"`
	LastProbeAt int64  `json:"last_probe_at"`
}

// CatalogTarget is private: Config contains credentials and must never be
// serialized into an administrative response, event or log.
type CatalogTarget struct {
	ID                int
	Name              string
	Marker            string
	Config            Input
	SourceChannelID   int
	SourceFingerprint string
	SourceRevision    uint64
}

func (s *Store) ProbeModels() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]string{}, s.probeModels...)
}

// SetProbePolicy mirrors the gateway's authoritative selection. A changed
// revision invalidates an outstanding paid task before it may complete.
func (s *Store) SetProbePolicy(models []string, revision uint64, unsupported ...[]string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.unavailable {
		return ErrUnavailable
	}
	models = append([]string{}, models...)
	if len(models) > 64 {
		return errors.New("too many probe models")
	}
	for _, name := range models {
		if name == "" || strings.TrimSpace(name) != name || len(name) > 256 {
			return errors.New("invalid probe model")
		}
	}
	slices.Sort(models)
	models = slices.Compact(models)
	blocked := []string{}
	if len(unsupported) > 0 {
		for _, name := range unsupported[0] {
			if slices.Contains(models, name) {
				blocked = append(blocked, name)
			}
		}
	}
	slices.Sort(blocked)
	blocked = slices.Compact(blocked)
	if slices.Equal(models, s.probeModels) && revision == s.probeRevision && slices.Equal(blocked, s.unsupportedProbeModels) {
		return nil
	}
	s.probeModels, s.probeRevision = models, revision
	s.unsupportedProbeModels = blocked
	for _, e := range s.data.Entries {
		if e.RunID != 0 {
			e.RunID, e.RunExpires = 0, 0
			e.RunModel = ""
		}
	}
	if err := s.saveLocked(); err != nil {
		s.unavailable = true
		return err
	}
	return nil
}

func (s *Store) eligibleModelsLocked(e *entry) []string {
	result := []string{}
	if e.MonitoringUnavailableReason != "" && e.MonitoringUnavailableReason != "probe_model_unavailable" {
		return result
	}
	for _, name := range s.probeModels {
		if slices.Contains(e.AvailableModels, name) && !slices.Contains(s.unsupportedProbeModels, name) {
			result = append(result, name)
		}
	}
	return result
}

func (s *Store) CatalogTargets() ([]CatalogTarget, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.unavailable {
		return nil, ErrUnavailable
	}
	result := []CatalogTarget{}
	for _, e := range s.data.Entries {
		if e.Status != "pending" && e.Status != "paused" {
			continue
		}
		result = append(result, CatalogTarget{ID: e.ID, Name: e.Config.Name, Marker: e.Marker, Config: e.Config, SourceChannelID: e.SourceChannelID, SourceFingerprint: e.SourceFingerprint, SourceRevision: e.SourceRevision})
	}
	slices.SortFunc(result, func(a, b CatalogTarget) int { return a.ID - b.ID })
	return result, nil
}

// Available models come from a successful metadata sync, never from automatic
// name expansion. Empty results are authoritative and disable claims.
func (s *Store) SetAvailableModels(id int, models []string) error {
	return s.setAvailableModels(id, models, nil)
}

// Discovery may finish after an account edit or credential refresh. The
// captured revision prevents that response from changing newer eligibility.
func (s *Store) SetAvailableModelsAtRevision(id int, revision uint64, models []string) error {
	return s.setAvailableModels(id, models, &revision)
}

func (s *Store) CheckCatalogRevision(id int, revision uint64) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.unavailable {
		return ErrUnavailable
	}
	e := s.data.Entries[id]
	if e == nil {
		return ErrNotFound
	}
	if (e.Status != "pending" && e.Status != "paused") || e.SourceRevision != revision {
		return ErrNotReviewable
	}
	return nil
}

func (s *Store) setAvailableModels(id int, models []string, revision *uint64) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.unavailable {
		return ErrUnavailable
	}
	e := s.data.Entries[id]
	if e == nil {
		return ErrNotFound
	}
	if e.Status != "pending" && e.Status != "paused" {
		return ErrNotReviewable
	}
	if revision != nil && e.SourceRevision != *revision {
		return ErrNotReviewable
	}
	clean := []string{}
	for _, name := range models {
		if name != "" && strings.TrimSpace(name) == name && len(name) <= 256 {
			clean = append(clean, name)
		}
	}
	slices.Sort(clean)
	clean = slices.Compact(clean)
	if len(clean) > 4096 {
		return errors.New("too many upstream models")
	}
	oldModels, oldSchedule, oldRun := e.AvailableModels, e.ModelSchedule, e.RunID
	schedule := make(map[string]ModelSchedule, len(clean))
	for _, name := range clean {
		previous, ok := e.ModelSchedule[name]
		if !ok {
			previous = ModelSchedule{Model: name, NextProbeAt: s.now().Unix()}
		}
		schedule[name] = previous
	}
	e.AvailableModels, e.ModelSchedule = clean, schedule
	if e.RunID != 0 && !slices.Contains(clean, e.RunModel) {
		e.RunID = 0
	}
	if err := s.saveLocked(); err != nil {
		e.AvailableModels, e.ModelSchedule, e.RunID = oldModels, oldSchedule, oldRun
		return err
	}
	return nil
}

func admissionFor(e *entry, model string, revision uint64) Admission {
	if model == "" {
		model = e.ApprovedModel
	}
	if model == "" {
		model = Model
	}
	return Admission{Marker: e.Marker, Config: e.Config, SourceChannelID: e.SourceChannelID, SourceFingerprint: e.SourceFingerprint, Model: model, ProbeRevision: revision}
}
