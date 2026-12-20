package channelscheduler

import (
	"errors"
	"math"
	"math/rand/v2"
	"slices"
)

type HighCachePoolConfig struct {
	ChannelIDs         []int   `json:"channel_ids"`
	ProbabilityPercent float64 `json:"probability_percent"`
	Selection          string  `json:"selection"`
}

func (config HighCachePoolConfig) Validate() error {
	if math.IsNaN(config.ProbabilityPercent) || math.IsInf(config.ProbabilityPercent, 0) || config.ProbabilityPercent < 0 || config.ProbabilityPercent > 100 {
		return errors.New("high cache probability must be between 0 and 100 percent")
	}
	if config.Selection != "effective_cost" && config.Selection != "random" {
		return errors.New("invalid high cache selection mode")
	}
	if len(config.ChannelIDs) > 1024 {
		return errors.New("at most 1024 high cache accounts are allowed")
	}
	seen := make(map[int]bool, len(config.ChannelIDs))
	for _, id := range config.ChannelIDs {
		if id <= 0 || seen[id] {
			return errors.New("invalid high cache account selection")
		}
		seen[id] = true
	}
	return nil
}

// DrawHighCacheRoute is called only for initial unbound conversations, never
// for an affinity owner, retry, state migration or standalone search request.
func (e *Engine) DrawHighCacheRoute() bool {
	e.mu.Lock()
	defer e.mu.Unlock()
	config := e.config.HighCachePool
	return e.config.Mode != "observe" && len(config.ChannelIDs) > 0 && config.ProbabilityPercent > 0 &&
		(config.ProbabilityPercent == 100 || rand.Float64()*100 < config.ProbabilityPercent)
}

// The metric is the same model/group token history displayed by the scheduler.
// Missing cache evidence means zero cache; missing procurement price sorts last.
func highCacheCost(candidate rankedCandidate) float64 {
	if candidate.rate == nil {
		return math.Inf(1)
	}
	cacheRate := 0.0
	if candidate.metric != nil && candidate.metric.InputTokens > 0 {
		cacheRate = min(1, max(0, float64(candidate.metric.CacheReadTokens)/float64(candidate.metric.InputTokens)))
	}
	return *candidate.rate * (1 - cacheRate)
}

func (e *Engine) highCacheCandidateLocked(available []rankedCandidate) (rankedCandidate, bool) {
	pool := make([]rankedCandidate, 0, len(available))
	bestCost := math.Inf(1)
	for _, candidate := range available {
		if !slices.Contains(e.config.HighCachePool.ChannelIDs, candidate.state.channel.ID) {
			continue
		}
		if e.config.HighCachePool.Selection == "effective_cost" {
			cost := highCacheCost(candidate)
			if cost > bestCost {
				continue
			}
			if cost < bestCost {
				pool = pool[:0]
				bestCost = cost
			}
		}
		pool = append(pool, candidate)
	}
	if len(pool) == 0 {
		return rankedCandidate{}, false
	}
	// Random mode ignores procurement prices, positive weights and priorities.
	// Both modes have already passed the existing soft admission and safety gates.
	return pool[rand.IntN(len(pool))], true
}
