package service

import (
	"context"
	"errors"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/pkg/cachex"
	"github.com/QuantumNous/new-api/setting/operation_setting"
	"github.com/go-redis/redis/v8"
	"github.com/samber/hot"
)

// Redis stores owner and revision together. The revision rejects late
// completions even if the owner has returned to its previous value.
type affinitySnapshot struct {
	remote  bool
	channel int
	version string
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

const affinityStatePrefix = "new-api:channel_affinity_state:v2:"

func affinityStateKey(key string) string {
	return affinityStatePrefix + "{" + poolHash(key) + "}"
}

func affinityMigrationKey(stateKey string) string {
	return "new-api:channel_affinity_migrated:v2:" + strings.TrimPrefix(stateKey, affinityStatePrefix)
}

// Only configured rule names may be stored as V2 metadata. Never store a
// substring taken from a session, tenant or token identifier.
func affinityRuleForKey(key string) string {
	suffix, ok := strings.CutPrefix(key, channelAffinityCacheNamespace+":")
	settings := operation_setting.GetChannelAffinitySetting()
	if !ok || settings == nil {
		return ""
	}
	var match string
	for _, rule := range settings.Rules {
		if !rule.IncludeRuleName || len(rule.Name) <= len(match) {
			continue
		}
		rest, ok := strings.CutPrefix(suffix, rule.Name+":")
		if !ok {
			continue
		}
		if rule.IncludeModelName {
			_, rest, ok = strings.Cut(rest, ":")
			if !ok {
				continue
			}
		}
		if rule.IncludeUsingGroup && !strings.Contains(rest, ":") {
			continue
		}
		match = rule.Name
	}
	return strings.TrimSpace(match)
}

func (s *affinityStore) snapshot(key string) (affinitySnapshot, error) {
	return s.snapshotContext(context.Background(), key)
}

func (s *affinityStore) snapshotContext(parent context.Context, key string) (affinitySnapshot, error) {
	key = s.FullKey(key)
	if common.RedisEnabled && s.redis != common.RDB {
		return affinitySnapshot{}, errors.New("affinity backend changed")
	}
	if s.redis == nil || !common.RedisEnabled {
		s.mu.Lock()
		defer s.mu.Unlock()
		return s.localSnapshot(key)
	}

	ctx, cancel := context.WithTimeout(parent, 2*time.Second)
	defer cancel()
	stateKey := affinityStateKey(key)
	fields, err := s.redis.HGetAll(ctx, stateKey).Result()
	if err != nil {
		return affinitySnapshot{}, err
	}
	if _, tagged := fields["rule"]; !tagged {
		// Cold keys and V2 records created before migration markers existed
		// only. A warm lookup never depends on the availability of V1 shards.
		fields, err = s.migrateLegacyAffinity(ctx, key, stateKey, len(fields) != 0)
		if err != nil {
			return affinitySnapshot{}, err
		}
	}
	if len(fields) == 0 {
		return affinitySnapshot{remote: true}, nil
	}
	id, err := strconv.Atoi(fields["channel"])
	version, ok := fields["revision"]
	if err != nil || id < 0 || !ok {
		return affinitySnapshot{}, errors.New("invalid affinity state")
	}
	return affinitySnapshot{remote: true, channel: id, version: version}, nil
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

// The marker and state use the same hash tag. A shorter new binding may
// expire at its requested TTL without making an older V1 owner eligible again.
// The marker outlives both legacy keys and is never needed for V2-only data.
var initializeAffinityState = redis.NewScript(`
local exists = redis.call("EXISTS", KEYS[1]) ~= 0
if not exists and redis.call("EXISTS", KEYS[2]) ~= 0 then return 0 end
local retired = tonumber(ARGV[4])
if retired ~= -2 then
  redis.call("HSET", KEYS[2], "migrated", "1")
  if retired > 0 then redis.call("PEXPIRE", KEYS[2], retired) end
end
if exists then
  redis.call("HSET", KEYS[1], "rule", ARGV[5])
  return 0
end
local ttl = tonumber(ARGV[3])
if ttl == 0 then return 0 end
redis.call("HSET", KEYS[1], "channel", ARGV[1], "revision", ARGV[2], "rule", ARGV[5])
if ttl > 0 then redis.call("PEXPIRE", KEYS[1], ttl) end
return 1
`)

func affinityMillis(ttl time.Duration) int64 {
	if ttl < 0 {
		return int64(ttl) // preserve Redis PTTL sentinels -1 and -2
	}
	return ttl.Milliseconds()
}

func (s *affinityStore) migrateLegacyAffinity(ctx context.Context, key, stateKey string, existing bool) (map[string]string, error) {
	revisionKey := affinityLegacyVersionKey(key)
	pipe := s.redis.Pipeline()
	defer pipe.Close()
	var owner, revision *redis.StringCmd
	if !existing {
		owner = pipe.Get(ctx, key)
		revision = pipe.Get(ctx, revisionKey)
	}
	ownerExpiry := pipe.PTTL(ctx, key)
	revisionExpiry := pipe.PTTL(ctx, revisionKey)
	if _, err := pipe.Exec(ctx); err != nil && !errors.Is(err, redis.Nil) {
		return nil, err
	}
	ownerTTL, err := ownerExpiry.Result()
	if err != nil {
		return nil, err
	}
	revisionTTL, err := revisionExpiry.Result()
	if err != nil {
		return nil, err
	}
	if ownerTTL == 0 {
		ownerTTL = affinityTTLNotFound
	}
	if revisionTTL == 0 {
		revisionTTL = affinityTTLNotFound
	}
	retired := maxAffinityTTL(ownerTTL, revisionTTL)
	var channel int
	var version string
	var seed time.Duration
	if !existing {
		if retired == affinityTTLNotFound {
			return nil, nil
		}
		if ownerTTL != affinityTTLNotFound {
			channel, err = owner.Int()
			if err != nil || channel < 0 {
				return nil, errors.New("invalid affinity channel")
			}
		}
		if revisionTTL != affinityTTLNotFound {
			version, err = revision.Result()
			if err != nil {
				return nil, err
			}
		}
		seed = minAffinityTTL(ownerTTL, revisionTTL)
	}
	_, err = initializeAffinityState.Run(ctx, s.redis, []string{stateKey, affinityMigrationKey(stateKey)},
		channel, version, affinityMillis(seed), affinityMillis(retired), affinityRuleForKey(key)).Int()
	if err != nil {
		return nil, err
	}
	// Always read the winning state. Another request can bind or clear while
	// a pipeline is waiting for legacy shards.
	return s.redis.HGetAll(ctx, stateKey).Result()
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
redis.call("HSET", KEYS[1], "channel", ARGV[3], "revision", ARGV[4], "rule", ARGV[6])
local ttl = tonumber(ARGV[5])
if ttl > 0 then redis.call("PEXPIRE", KEYS[1], ttl) end
return 1
`)

func (s *affinityStore) replace(key string, old affinitySnapshot, next int, ttl time.Duration) (affinitySnapshot, bool, error) {
	return s.replaceContext(context.Background(), key, old, next, ttl)
}

func (s *affinityStore) replaceContext(parent context.Context, key string, old affinitySnapshot, next int, ttl time.Duration) (affinitySnapshot, bool, error) {
	key = s.FullKey(key)
	remote := s.redis != nil && common.RedisEnabled
	if remote != old.remote || common.RedisEnabled && s.redis != common.RDB || ttl < time.Millisecond || key == "" {
		return affinitySnapshot{}, false, errors.New("affinity backend or expiry invalid")
	}
	value := affinitySnapshot{remote: remote, channel: next, version: common.GetUUID()}
	if remote {
		ctx, cancel := context.WithTimeout(parent, 2*time.Second)
		defer cancel()
		ok, err := setAffinityIfUnchanged.Run(ctx, s.redis, []string{affinityStateKey(key)},
			old.channel, old.version, next, value.version, ttl.Milliseconds(), affinityRuleForKey(key)).Int()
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
