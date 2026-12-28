package service

import (
	"context"
	"errors"
	"sync"
	"time"

	"github.com/go-redis/redis/v8"
)

// Admin operations stream small SCAN batches from each primary. Never collect
// session keys across the full keyspace or issue multi-slot deletes. Process
// legacy owners first so clearing V2 cannot expose a previously hidden owner.
func (s *affinityStore) redisBindings(remove bool, rule string) (map[string]int, int, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	byRule := map[string]int{}
	total := 0
	var mu sync.Mutex
	for _, prefix := range []string{channelAffinityCacheNamespace + ":", affinityStatePrefix} {
		legacy := prefix != affinityStatePrefix
		scan := func(ctx context.Context, node redis.Cmdable) error {
			var cursor uint64
			for {
				if err := ctx.Err(); err != nil {
					return err
				}
				keys, next, err := node.Scan(ctx, cursor, prefix+"*", 256).Result()
				if err != nil {
					return err
				}
				if len(keys) > 0 {
					counts, err := s.redisBindingBatch(ctx, keys, legacy, remove, rule)
					if err != nil {
						return err
					}
					mu.Lock()
					for name, n := range counts {
						byRule[name] += n
						total += n
					}
					mu.Unlock()
				}
				cursor = next
				if cursor == 0 {
					return nil
				}
			}
		}
		var err error
		if cluster, ok := s.redis.(*redis.ClusterClient); ok {
			err = cluster.ForEachMaster(ctx, func(ctx context.Context, node *redis.Client) error { return scan(ctx, node) })
		} else {
			err = scan(ctx, s.redis)
		}
		if err != nil {
			return byRule, total, err
		}
	}
	return byRule, total, nil
}

func (s *affinityStore) redisBindingBatch(ctx context.Context, keys []string, legacy, remove bool, rule string) (map[string]int, error) {
	pipe := s.redis.Pipeline()
	defer pipe.Close()
	states := make([]*redis.SliceCmd, len(keys))
	retired := make([]*redis.IntCmd, len(keys))
	for i, key := range keys {
		if legacy {
			if rule != "" && affinityRuleForKey(key) != rule {
				continue
			}
			key = affinityStateKey(key)
			retired[i] = pipe.Exists(ctx, affinityMigrationKey(key))
		}
		states[i] = pipe.HMGet(ctx, key, "channel", "rule")
	}
	if _, err := pipe.Exec(ctx); err != nil {
		return nil, err
	}
	counts := map[string]int{}
	for i, state := range states {
		if state == nil {
			continue
		}
		fields := state.Val()
		if len(fields) != 2 {
			return nil, errors.New("invalid affinity state")
		}
		key := keys[i]
		name, _ := fields[1].(string)
		if legacy {
			if remove {
				pipe.Unlink(ctx, key)
				pipe.Unlink(ctx, affinityLegacyVersionKey(key))
			}
			// A tagged V2 owner is counted in the second pass. A surviving
			// marker alone means the binding already expired or was cleared.
			if fields[0] != nil || retired[i].Val() != 0 {
				// A pre-upgrade V2 key has no rule metadata. The surviving
				// V1 prefix is the only way to match it to a specific rule.
				if remove && rule != "" && fields[0] != nil && fields[1] == nil {
					pipe.Unlink(ctx, affinityStateKey(key))
					if fields[0] != "0" {
						counts[rule]++
					}
				}
				continue
			}
			name = affinityRuleForKey(key)
		} else {
			if fields[0] == nil || fields[0] == "0" || rule != "" && name != rule {
				continue
			}
			if remove {
				pipe.Unlink(ctx, key)
			}
		}
		counts[name]++
	}
	if remove {
		if _, err := pipe.Exec(ctx); err != nil {
			return nil, err
		}
	}
	return counts, nil
}
