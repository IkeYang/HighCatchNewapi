package service

import (
	"cmp"
	"slices"

	"github.com/QuantumNous/new-api/pkg/channel_scheduler/pools"
)

// Only these aggregate fields and mapped channel numbers leave the server.
// A successful retry does not establish that a session was rebound.
type shortTrafficCounts struct {
	Normal    int `json:"normal"`
	Affinity  int `json:"affinity"`
	Retry     int `json:"retry"`
	Rescue    int `json:"rescue"`
	Canceled  int `json:"canceled"`
	Shadow    int `json:"shadow"`
	Other     int `json:"other"`
	Technical int `json:"technical"`
	Recovered int `json:"recovered"`
}
type shortFault struct {
	At          int64 `json:"at"`
	Channel     int   `json:"channel_id"`
	RecoveredTo int   `json:"recovered_to,omitempty"`
	Completed   int64 `json:"completed_ms,omitempty"`
}
type attemptProof struct {
	request, dispatch, actual, revision string
	attempt, channel                    int
	stamp                               int64
}

func proofOf(e poolEvent) attemptProof {
	return attemptProof{e.RequestID, e.DispatchID, e.Actual, e.Revision, e.Attempt, e.ChannelID, e.Stamp}
}

// The journal can arrive out of order. Match attempts by identity and event
// time after reading the complete window, never by adjacent database rows.
type shortTraffic struct {
	counts   shortTrafficCounts
	sent     map[string]attemptProof
	canceled map[string]bool
	failed   map[string]attemptProof
	finals   map[string]attemptProof
}

func newShortTraffic() *shortTraffic {
	return &shortTraffic{sent: map[string]attemptProof{}, canceled: map[string]bool{}, failed: map[string]attemptProof{}, finals: map[string]attemptProof{}}
}

// Return true only for first-placement candidates. Plan linkage is checked
// separately before including a sample in the normal dispatch denominator.
func (s *shortTraffic) observe(e poolEvent) bool {
	if e.DispatchID == "" || e.RequestID == "" || e.ChannelID <= 0 || e.Attempt <= 0 {
		return false
	}
	switch e.Phase {
	case "outcome":
		if e.Health == "failure" && e.Attribution == "upstream" && (e.Outcome == "interrupted" || e.Outcome == "timeout") {
			s.failed[e.DispatchID] = proofOf(e)
		}
	case "final":
		if e.Outcome == "completed" && e.Attempt > 1 {
			s.finals[e.RequestID] = proofOf(e)
		}
	case "canceled":
		if !s.canceled[e.DispatchID] {
			s.canceled[e.DispatchID] = true
			s.counts.Canceled++
		}
	case "dispatch":
		if _, seen := s.sent[e.DispatchID]; seen {
			return false
		}
		s.sent[e.DispatchID] = proofOf(e)
		switch {
		case e.Attempt > 1 || e.Decision == "retry":
			s.counts.Retry++
		case e.Decision == "owner":
			s.counts.Affinity++
		case e.Mode == pools.Shadow || e.Shadow > 0:
			s.counts.Shadow++
		case e.Fresh && e.First && e.Mode == pools.Active && (e.Decision == "normal" || e.Decision == "thin"):
			return true
		case e.Decision == "relax" || e.Decision == "loss" || e.Decision == "unknown" || e.Decision == "thin" || e.Decision == "last_resort_unhealthy":
			s.counts.Rescue++
		default:
			s.counts.Other++
		}
	}
	return false
}

func (s *shortTraffic) verified(a attemptProof, byChannel map[int][]qualityBinding) bool {
	sent, ok := s.sent[a.dispatch]
	if !ok || sent.stamp > a.stamp {
		return false
	}
	a.stamp = sent.stamp
	if a != sent {
		return false
	}
	for _, b := range byChannel[a.channel] {
		if b.contains(a.stamp) && b.Actual == a.actual && b.Revision == a.revision {
			return true
		}
	}
	return false
}

func (s *shortTraffic) finish(d *frozenQuality) {
	byChannel := map[int][]qualityBinding{}
	for _, b := range d.lines {
		byChannel[b.Channel] = append(byChannel[b.Channel], b)
	}
	recovered := map[string]bool{}
	for _, a := range s.failed {
		if !s.verified(a, byChannel) {
			d.gap("limited_coverage")
			continue
		}
		fault := shortFault{At: a.stamp, Channel: a.channel}
		if final, ok := s.finals[a.request]; ok && final.channel != a.channel && final.attempt > a.attempt && s.sent[final.dispatch].stamp >= a.stamp && s.verified(final, byChannel) {
			fault.RecoveredTo, fault.Completed = final.channel, final.stamp
			recovered[a.request] = true
		}
		d.faults = append(d.faults, fault)
	}
	slices.SortFunc(d.faults, func(a, b shortFault) int {
		return cmp.Or(cmp.Compare(a.At, b.At), cmp.Compare(a.Channel, b.Channel), cmp.Compare(a.RecoveredTo, b.RecoveredTo), cmp.Compare(a.Completed, b.Completed))
	})
	s.counts.Normal = len(d.dispatches)
	s.counts.Technical = len(d.faults)
	s.counts.Recovered = len(recovered)
	counts := s.counts
	d.counts = &counts
	d.bytes += len(d.faults)*64 + len(d.moves)*128
}
