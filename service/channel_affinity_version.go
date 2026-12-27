package service

import (
	"context"
	"errors"
	"strconv"
	"sync"
	"time"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/pkg/cachex"
	"github.com/go-redis/redis/v8"
	"github.com/samber/hot"
)

// Keep the existing integer value readable by rolling instances. A separate
// expiring revision detects stale completions, including A -> B -> A. Redis
// reads both values in one round trip, memory serializes the pair locally.
type affinitySnapshot struct {
	remote  bool
	channel int
	version string
}

type affinityStore struct {
	*cachex.HybridCache[int]
	redis    *redis.Client
	mu       sync.Mutex
	versions *hot.HotCache[string, string]
}

func affinityVersionKey(key string) string {
	return "new-api:channel_affinity_revision:v1:" + poolHash(key)
}

func (s *affinityStore) snapshot(key string) (affinitySnapshot, error) {
	key = s.FullKey(key)
	if common.RedisEnabled && s.redis != common.RDB {
		return affinitySnapshot{}, errors.New("affinity backend changed")
	}
	if s.redis != nil && common.RedisEnabled {
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		values, err := s.redis.MGet(ctx, key, affinityVersionKey(key)).Result()
		if err != nil {
			return affinitySnapshot{}, err
		}
		result := affinitySnapshot{remote: true}
		if values[0] != nil {
			raw, _ := values[0].(string)
			result.channel, err = strconv.Atoi(raw)
			if err != nil || result.channel <= 0 {
				return affinitySnapshot{}, errors.New("invalid affinity channel")
			}
		}
		result.version, _ = values[1].(string)
		return result, nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.localSnapshot(key)
}

func (s *affinityStore) localSnapshot(key string) (affinitySnapshot, error) {
	id, _, err := s.Get(key)
	if err != nil {
		return affinitySnapshot{}, err
	}
	version, _, err := s.versions.Get(key)
	return affinitySnapshot{channel: id, version: version}, err
}

// A changed owner or revision makes the completion stale. There must be no
// fallback to an unconditional SET on conflict, timeout or script rejection.
var setAffinityIfUnchanged = redis.NewScript(`
local owner = redis.call("GET", KEYS[1]) or "0"
local rev = redis.call("GET", KEYS[2]) or ""
if owner ~= ARGV[1] or rev ~= ARGV[2] then return 0 end
if ARGV[3] == "0" then
  redis.call("DEL", KEYS[1])
else
  redis.call("PSETEX", KEYS[1], ARGV[5], ARGV[3])
end
redis.call("PSETEX", KEYS[2], ARGV[5], ARGV[4])
return 1
`)

func (s *affinityStore) replace(key string, old affinitySnapshot, next int, ttl time.Duration) (affinitySnapshot, bool, error) {
	key = s.FullKey(key)
	remote := s.redis != nil && common.RedisEnabled
	if remote != old.remote || common.RedisEnabled && s.redis != common.RDB || ttl < time.Millisecond || key == "" {
		return affinitySnapshot{}, false, errors.New("affinity backend or expiry invalid")
	}
	value := affinitySnapshot{remote: remote, channel: next, version: common.GetUUID()}
	if remote {
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		ok, err := setAffinityIfUnchanged.Run(ctx, s.redis, []string{key, affinityVersionKey(key)},
			old.channel, old.version, next, value.version, ttl.Milliseconds()).Int()
		return value, ok == 1, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	current, err := s.localSnapshot(key)
	if err != nil || current != old {
		return affinitySnapshot{}, false, err
	}
	if next == 0 {
		_, err = s.DeleteMany([]string{key})
	} else {
		err = s.SetWithTTL(key, next, ttl)
	}
	if err != nil {
		return affinitySnapshot{}, false, err
	}
	s.versions.SetWithTTL(key, value.version, ttl)
	return value, true, nil
}
