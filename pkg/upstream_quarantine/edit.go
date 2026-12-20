package upstreamquarantine

import (
	"errors"
	"maps"
	"slices"
)

// EditableState is private and can contain a key and authenticated proxy URL.
// Only a sanitized service-layer view may be returned to an administrator.
type EditableState struct {
	ID                int
	Revision          uint64
	Marker            string
	SourceChannelID   int
	SourceFingerprint string
	Config            Input
	AvailableModels   []string
	MonitoringEnabled bool
}

func editableState(e *entry) EditableState {
	in := e.Config
	in.Groups = slices.Clone(in.Groups)
	in.Models = slices.Clone(in.Models)
	in.ModelMapping = maps.Clone(in.ModelMapping)
	in.DeclaredModels = slices.Clone(in.DeclaredModels)
	if in.Weight != nil {
		value := *in.Weight
		in.Weight = &value
	}
	return EditableState{ID: e.ID, Revision: e.SourceRevision, Marker: e.Marker, SourceChannelID: e.SourceChannelID, SourceFingerprint: e.SourceFingerprint, Config: in, AvailableModels: slices.Clone(e.AvailableModels), MonitoringEnabled: e.Status == "pending"}
}

func (s *Store) Editable(id int) (EditableState, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.unavailable {
		return EditableState{}, ErrUnavailable
	}
	e := s.data.Entries[id]
	if e == nil {
		return EditableState{}, ErrNotFound
	}
	if e.Status != "pending" && e.Status != "paused" {
		return EditableState{}, ErrNotReviewable
	}
	return editableState(e), nil
}

// Edit persists a paused intent before invoking the source update. It is
// serialized with token refresh, deletion and admission. A crash or partial
// persistence failure therefore cannot enable a channel or reuse old proof.
func (s *Store) Edit(id int, revision uint64, apply func(EditableState) (Input, string, string, error)) (Upstream, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.unavailable {
		return Upstream{}, ErrUnavailable
	}
	e := s.data.Entries[id]
	if e == nil {
		return Upstream{}, ErrNotFound
	}
	if (e.Status != "pending" && e.Status != "paused") || e.SourceRevision != revision || revision >= 9007199254740991 {
		return Upstream{}, ErrNotReviewable
	}
	before := *e
	snapshot := editableState(e)
	e.Status = "paused"
	e.SourceRevision++
	e.RunID, e.RunExpires, e.RunRevision = 0, 0, 0
	e.RunModel = ""
	e.NextProbeAt = 0
	if err := s.saveLocked(); err != nil {
		*e = before
		return Upstream{}, err
	}
	in, fingerprint, unavailable, err := apply(snapshot)
	if err != nil {
		// Definite transaction rejection leaves this account paused. An
		// uncertain post-commit failure closes the store until reconciled.
		if errors.Is(err, ErrUnavailable) {
			s.unavailable = true
		}
		return Upstream{}, err
	}
	e.Config, e.SourceFingerprint, e.MonitoringUnavailableReason = in, fingerprint, unavailable
	e.AvailableModels = slices.Clone(in.DeclaredModels)
	e.ModelSchedule = make(map[string]ModelSchedule, len(e.AvailableModels))
	e.Status = before.Status
	if unavailable != "" {
		e.Status = "paused"
	}
	if e.Status == "pending" {
		e.NextProbeAt = s.now().Unix()
	}
	for _, name := range e.AvailableModels {
		e.ModelSchedule[name] = ModelSchedule{Model: name, NextProbeAt: e.NextProbeAt}
	}
	if err := s.saveLocked(); err != nil {
		s.unavailable = true
		return Upstream{}, err
	}
	return s.viewLocked(e), nil
}
