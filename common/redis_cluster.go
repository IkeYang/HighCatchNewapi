package common

import (
	"context"
	"errors"
	"net"
	"strconv"
	"sync"
	"time"

	"github.com/go-redis/redis/v8"
)

// Redis 7+ adds a fourth metadata element to each CLUSTER SLOTS node.
// go-redis/v8's typed decoder only accepts 2 or 3 fields. Keep its native
// routing and MOVED handling, decoding just the topology reply as RESP2.
func NewRedisCluster(opt *redis.Options) *redis.ClusterClient {
	var mu sync.Mutex
	seeds := []string{opt.Addr}
	load := func(ctx context.Context) ([]redis.ClusterSlot, error) {
		mu.Lock()
		candidates := seeds
		mu.Unlock()
		ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
		defer cancel()
		var last error
		for _, addr := range candidates {
			if ctx.Err() != nil {
				return nil, ctx.Err()
			}
			cfg := *opt
			cfg.Addr = addr
			cfg.MaxRetries = -1
			cfg.DialTimeout = time.Second
			conn := redis.NewClient(&cfg)
			value, err := conn.Do(ctx, "CLUSTER", "SLOTS").Result()
			_ = conn.Close()
			if err != nil {
				last = err
				continue
			}
			slots, err := decodeRedisSlots(value, addr)
			if err != nil {
				return nil, err
			}
			next := []string{addr}
			known := map[string]bool{addr: true}
			for _, slot := range slots {
				for _, node := range slot.Nodes {
					if !known[node.Addr] {
						next = append(next, node.Addr)
						known[node.Addr] = true
					}
				}
			}
			mu.Lock()
			seeds = next
			mu.Unlock()
			return slots, nil
		}
		return nil, last
	}
	return redis.NewClusterClient(&redis.ClusterOptions{
		ClusterSlots: load, Addrs: []string{opt.Addr},
		Username: opt.Username, Password: opt.Password,
		PoolSize: opt.PoolSize, MinIdleConns: opt.MinIdleConns,
		MaxRetries: opt.MaxRetries, MinRetryBackoff: opt.MinRetryBackoff, MaxRetryBackoff: opt.MaxRetryBackoff,
		DialTimeout: opt.DialTimeout, ReadTimeout: opt.ReadTimeout, WriteTimeout: opt.WriteTimeout,
		PoolTimeout: opt.PoolTimeout, IdleTimeout: opt.IdleTimeout, IdleCheckFrequency: opt.IdleCheckFrequency,
		TLSConfig: opt.TLSConfig,
	})
}

func decodeRedisSlots(value any, seed string) ([]redis.ClusterSlot, error) {
	invalid := errors.New("invalid Redis cluster topology")
	rows, ok := value.([]any)
	if !ok || len(rows) == 0 || len(rows) > 16384 {
		return nil, invalid
	}
	slots := make([]redis.ClusterSlot, 0, len(rows))
	for _, row := range rows {
		a, ok := row.([]any)
		if !ok || len(a) < 3 {
			return nil, invalid
		}
		lo, okLo := a[0].(int64)
		hi, okHi := a[1].(int64)
		if !okLo || !okHi || lo < 0 || hi < lo || hi >= 16384 {
			return nil, invalid
		}
		s := redis.ClusterSlot{Start: int(lo), End: int(hi)}
		for _, item := range a[2:] {
			node, ok := item.([]any)
			if !ok || len(node) < 2 {
				return nil, invalid
			}
			host, ok := node[0].(string)
			if node[0] == nil || ok && host == "" {
				host, _, _ = net.SplitHostPort(seed)
			}
			port, ok := node[1].(int64)
			if !ok || host == "" || host == "?" || port < 1 || port > 65535 {
				return nil, invalid
			}
			n := redis.ClusterNode{Addr: net.JoinHostPort(host, strconv.Itoa(int(port)))}
			if len(node) > 2 {
				n.ID, ok = node[2].(string)
				if !ok {
					return nil, invalid
				}
			}
			s.Nodes = append(s.Nodes, n)
		}
		slots = append(slots, s)
	}
	return slots, nil
}
