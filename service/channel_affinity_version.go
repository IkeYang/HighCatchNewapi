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
	remote    bool
	channel   int
	version   string
	legacyTTL time.Duration
}

type affinityStore struct {
	*cachex.HybridCache[int]
	redis    redis.UniversalClient
	mu       sync.Mutex
	versions *hot.HotCache[string, string]
}

const (
	affinityTTLNoExpiry = time.Duration(-1)
	affinityTTLNotFound = time.Duration(-2)
)

func affinityLegacyVersionKey(key string) string {
	return "new-api:channel_affinity_revision:v1:" + poolHash(key)
}

func affinityStateKey(key string) string {
	return "new-api:channel_affinity_state:v2:{" + poolHash(key) + "}"
}

func (s *affinityStore) snapshot(key string) (affinitySnapshot, error) {
	key = s.FullKey(key)
	if common.RedisEnabled && s.redis != common.RDB {
		return affinitySnapshot{}, errors.New("affinity backend changed")
	}
	if s.redis != nil && common.RedisEnabled {
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		stateKey := affinityStateKey(key)
		fields, err := s.redis.HGetAll(ctx, stateKey).Result()
		if err != nil {
			return affinitySnapshot{}, err
		}
		legacyTTL, err := s.legacyAffinityTTL(ctx, key)
		if err != nil {
			return affinitySnapshot{}, err
		}
		if len(fields) != 0 {
			channel, ok := fields["channel"]
			if !ok {
				return affinitySnapshot{}, errors.New("invalid affinity state")
			}
			version, ok := fields["revision"]
			if !ok {
				return affinitySnapshot{}, errors.New("invalid affinity state")
			}
			id, err := strconv.Atoi(channel)
			if err != nil || id < 0 {
				return affinitySnapshot{}, errors.New("invalid affinity channel")
			}
			return affinitySnapshot{remote: true, channel: id, version: version, legacyTTL: legacyTTL}, nil
		}
		return s.migrateLegacyAffinity(ctx, key, stateKey, legacyTTL)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.localSnapshot(key)
}

func (s *affinityStore) legacyAffinityTTL(ctx context.Context, key string) (time.Duration, error) {
	ownerTTL, err := s.redis.PTTL(ctx, key).Result()
	if err != nil {
		return 0, err
	}
	revisionTTL, err := s.redis.PTTL(ctx, affinityLegacyVersionKey(key)).Result()
	if err != nil {
		return 0, err
	}
	return maxAffinityTTL(ownerTTL, revisionTTL), nil
}

func maxAffinityTTL(ownerTTL, revisionTTL time.Duration) time.Duration {
	if ownerTTL == affinityTTLNotFound {
		return revisionTTL
	}
	if revisionTTL == affinityTTLNotFound {
		return ownerTTL
	}
	if ownerTTL == affinityTTLNoExpiry || revisionTTL == affinityTTLNoExpiry {
		return affinityTTLNoExpiry
	}
	return max(ownerTTL, revisionTTL)
}

func minAffinityTTL(ownerTTL, revisionTTL time.Duration) time.Duration {
	if ownerTTL == affinityTTLNotFound {
		return revisionTTL
	}
	if revisionTTL == affinityTTLNotFound {
		return ownerTTL
	}
	if ownerTTL == affinityTTLNoExpiry {
		return revisionTTL
	}
	if revisionTTL == affinityTTLNoExpiry {
		return ownerTTL
	}
	return min(ownerTTL, revisionTTL)
}

var initializeAffinityState = redis.NewScript(`
if redis.call("EXISTS", KEYS[1]) ~= 0 then return 0 end
local ttl = tonumber(ARGV[3])
if ttl == 0 then return 0 end
redis.call("HSET", KEYS[1], "channel", ARGV[1], "revision", ARGV[2])
if ttl > 0 then redis.call("PEXPIRE", KEYS[1], ttl) end
return 1
`)

func (s *affinityStore) migrateLegacyAffinity(ctx context.Context, key, stateKey string, legacyTTL time.Duration) (affinitySnapshot, error) {
	owner, ownerErr := s.redis.Get(ctx, key).Result()
	ownerExists := ownerErr == nil
	if errors.Is(ownerErr, redis.Nil) {
		owner, ownerErr = "0", nil
	}
	if ownerErr != nil {
		return affinitySnapshot{}, ownerErr
	}
	channel, err := strconv.Atoi(owner)
	if err != nil || channel < 0 {
		return affinitySnapshot{}, errors.New("invalid affinity channel")
	}
	revision, revisionErr := s.redis.Get(ctx, affinityLegacyVersionKey(key)).Result()
	revisionExists := revisionErr == nil
	if errors.Is(revisionErr, redis.Nil) {
		revision, revisionErr = "", nil
	}
	if revisionErr != nil {
		return affinitySnapshot{}, revisionErr
	}
	if ownerExists || revisionExists {
		ownerTTL, err := s.redis.PTTL(ctx, key).Result()
		if err != nil {
			return affinitySnapshot{}, err
		}
		revisionTTL, err := s.redis.PTTL(ctx, affinityLegacyVersionKey(key)).Result()
		if err != nil {
			return affinitySnapshot{}, err
		}
		if ownerTTL == affinityTTLNotFound {
			channel, ownerExists = 0, false
		}
		if revisionTTL == affinityTTLNotFound {
			revision, revisionExists = "", false
		}
		if !ownerExists && !revisionExists {
			return affinitySnapshot{remote: true, legacyTTL: legacyTTL}, nil
		}
		seedTTL := minAffinityTTL(ownerTTL, revisionTTL)
		if seedTTL == affinityTTLNotFound {
			return affinitySnapshot{remote: true, channel: channel, version: revision, legacyTTL: legacyTTL}, nil
		}
		seedMilliseconds := seedTTL.Milliseconds()
		if seedTTL == affinityTTLNoExpiry {
			seedMilliseconds = -1
		}
		_, err = initializeAffinityState.Run(ctx, s.redis, []string{stateKey}, channel, revision, seedMilliseconds).Int()
		if err != nil {
			return affinitySnapshot{}, err
		}
		fields, err := s.redis.HGetAll(ctx, stateKey).Result()
		if err != nil {
			return affinitySnapshot{}, err
		}
		if len(fields) != 0 {
			if _, ok := fields["channel"]; !ok {
				return affinitySnapshot{}, errors.New("invalid affinity state")
			}
			if _, ok := fields["revision"]; !ok {
				return affinitySnapshot{}, errors.New("invalid affinity state")
			}
			channel, err = strconv.Atoi(fields["channel"])
			if err != nil || channel < 0 || fields["revision"] == "" && revision != "" {
				return affinitySnapshot{}, errors.New("invalid affinity state")
			}
			revision = fields["revision"]
		}
	}
	return affinitySnapshot{remote: true, channel: channel, version: revision, legacyTTL: legacyTTL}, nil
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
local owner = redis.call("HGET", KEYS[1], "channel") or "0"
local rev = redis.call("HGET", KEYS[1], "revision") or ""
if owner ~= ARGV[1] or rev ~= ARGV[2] then return 0 end
redis.call("HSET", KEYS[1], "channel", ARGV[3], "revision", ARGV[4])
local ttl = tonumber(ARGV[5])
if ttl > 0 then redis.call("PEXPIRE", KEYS[1], ttl) end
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
		if next == 0 && old.legacyTTL == affinityTTLNoExpiry {
			ttl = affinityTTLNoExpiry
		} else if next == 0 && old.legacyTTL > ttl {
			ttl = old.legacyTTL
		}
		ttlMilliseconds := ttl.Milliseconds()
		if ttl == affinityTTLNoExpiry {
			ttlMilliseconds = -1
		}
		ok, err := setAffinityIfUnchanged.Run(ctx, s.redis, []string{affinityStateKey(key)},
			old.channel, old.version, next, value.version, ttlMilliseconds).Int()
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
