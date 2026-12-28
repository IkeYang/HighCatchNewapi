package service

import (
	"context"
	"os"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/pkg/cachex"
	"github.com/go-redis/redis/v8"
	"github.com/stretchr/testify/require"
)

// Only the disposable loopback cluster harness enables this test.
// Use a unique key per invocation and expire all written state.
func TestAffinityIsolatedRedisCluster(t *testing.T) {
	if os.Getenv("HC_QA_LOCAL_CLUSTER") != "39101" {
		t.Skip("requires isolated six-node Redis Cluster on loopback")
	}
	client := common.NewRedisCluster(&redis.Options{Addr: "127.0.0.1:39101"})
	defer client.Close()
	old, enabled := common.RDB, common.RedisEnabled
	defer func() { common.RDB, common.RedisEnabled = old, enabled }()
	common.RDB, common.RedisEnabled = client, true
	build := func(client redis.UniversalClient) *affinityStore {
		return &affinityStore{HybridCache: cachex.NewHybridCache[int](cachex.HybridCacheConfig[int]{
			Namespace: cachex.Namespace("test-hc-v31"), Redis: client, RedisCodec: cachex.IntCodec{},
		}), redis: client}
	}
	cache := build(client)
	key := common.GetUUID()
	ctx := context.Background()
	require.NoError(t, client.Set(ctx, cache.FullKey(key), 1, time.Minute).Err())
	a, err := cache.snapshot(key)
	require.NoError(t, err)
	require.Equal(t, 1, a.channel)
	var wg sync.WaitGroup
	var n, failed atomic.Int32
	for range 16 {
		wg.Go(func() {
			_, ok, err := cache.replace(key, a, 2, time.Minute)
			if err != nil {
				failed.Add(1)
			}
			if ok {
				n.Add(1)
			}
		})
	}
	wg.Wait()
	require.Zero(t, failed.Load())
	require.EqualValues(t, 1, n.Load())
	b, err := cache.snapshot(key)
	require.NoError(t, err)
	require.Equal(t, 2, b.channel)
	next, ok, err := cache.replace(key, b, 1, time.Minute)
	require.NoError(t, err)
	require.True(t, ok)
	_, ok, err = cache.replace(key, a, 3, time.Minute)
	require.NoError(t, err)
	require.False(t, ok)
	restricted := common.NewRedisCluster(&redis.Options{Addr: "127.0.0.1:39101", Username: "qa_denied", Password: "isolated"})
	defer restricted.Close()
	common.RDB = restricted
	_, ok, err = build(restricted).replace(key, next, 3, time.Minute)
	require.ErrorContains(t, err, "NOPERM")
	require.False(t, ok)
	common.RDB = client
	observed, err := build(client).snapshot(key)
	require.NoError(t, err)
	require.Equal(t, next.version, observed.version)
	require.Equal(t, 1, observed.channel)
	require.NoError(t, client.Close())
	_, ok, err = cache.replace(key, next, 3, time.Minute)
	require.Error(t, err)
	require.False(t, ok)
}
