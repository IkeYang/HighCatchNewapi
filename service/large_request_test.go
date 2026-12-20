package service

import (
	"context"
	"errors"
	"fmt"
	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/model"
	recovery "github.com/QuantumNous/new-api/pkg/conversation_recovery"
	"github.com/QuantumNous/new-api/relaykit/types"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestLargeMigrationStorageBoundaries(t *testing.T) {
	for _, size := range []int{(16 << 20) - 1024, (16 << 20) + 1024, 32 << 20, 64 << 20} {
		t.Run(fmt.Sprint(size), func(t *testing.T) {
			old := common.GetDiskCacheConfig()
			common.SetDiskCacheConfig(common.DiskCacheConfig{Path: t.TempDir()})
			defer common.SetDiskCacheConfig(old)
			text := strings.Repeat("x", size)
			raw, err := common.Marshal(map[string]any{"model": "test", "input": []any{map[string]any{"type": "reasoning", "encrypted_content": "secret"}, map[string]any{"role": "user", "content": text}}, "max_output_tokens": 7, "temperature": 0})
			require.NoError(t, err)
			storage, err := common.CreateBodyStorageFromReader(strings.NewReader(string(raw)), int64(len(raw)), int64(len(raw))+1)
			require.NoError(t, err)
			defer storage.Close()
			inspected, err := recovery.InspectBody(context.Background(), storage)
			require.NoError(t, err)
			assert.True(t, inspected.Opaque)
			output, _, _, reason := recovery.MigrationStorage(context.Background(), storage, int64(len(raw))*2)
			require.Empty(t, reason)
			defer output.Close()
			require.True(t, output.IsDisk())
			reader, err := output.NewReader()
			require.NoError(t, err)
			got, err := io.ReadAll(reader)
			require.NoError(t, err)
			require.NoError(t, reader.Close())
			assert.Contains(t, string(got), text)
			assert.NotContains(t, string(got), "encrypted_content")
		})
	}
}

func TestLargeRequestPreservesOriginalAndSpoolsFallback(t *testing.T) {
	for _, scenario := range []string{"original", "private rejection", "disabled", "budget", "disk failure", "cancelled", "delivered", "side effect", "memory full"} {
		t.Run(scenario, func(t *testing.T) {
			db := setupChannelSelectAutoGroupsTest(t)
			common.MemoryCacheEnabled = false
			installConversationRecoveryTest(t)
			owners := responseOwnerTestStore(t)
			old := common.GetDiskCacheConfig()
			common.SetDiskCacheConfig(common.DiskCacheConfig{Path: t.TempDir()})
			t.Cleanup(func() { common.SetDiskCacheConfig(old) })
			t.Setenv("CHANNEL_SCHEDULER_PRICE_PATH", t.TempDir()+"/absent.json")
			for _, id := range []int{1, 2, 3} {
				createChannelSelectAutoGroupsChannel(t, db, id, "default", "test-model")
			}
			require.NoError(t, RefreshChannelScheduler())
			text := strings.Repeat("x", 17<<20)
			raw, err := common.Marshal(map[string]any{"model": "test-model", "stream": true, "input": []any{map[string]any{"role": "developer", "content": "keep developer"}, map[string]any{"type": "reasoning", "encrypted_content": "old-private"}, map[string]any{"type": "reasoning", "encrypted_content": "winner-private"}, map[string]any{"role": "user", "content": text}}, "temperature": 0, "max_output_tokens": 77})
			require.NoError(t, err)
			c := conversationRecoveryContextTest(t, string(raw), 7)
			storage, err := common.GetBodyStorage(c)
			require.NoError(t, err)
			require.True(t, storage.IsDisk())
			markers := responseInputStateMarkers(c)
			require.Len(t, markers, 2)
			for i, id := range []int{1, 2} {
				identity, _ := responseStateCurrentChannelIdentity(id)
				owners.remember([]string{responseStateScopedKey(c, "test-model", "default", markers[i])}, id, time.Hour, identity)
			}
			if scenario == "disabled" {
				require.NoError(t, db.Model(&model.Channel{}).Where("id = ?", 2).Update("status", 2).Error)
				require.NoError(t, RefreshChannelScheduler())
			}
			if scenario == "memory full" {
				before := lossyPrivateReserved.Swap(lossyPrivateStateTotalBytes)
				t.Cleanup(func() { lossyPrivateReserved.Store(before) })
			}
			require.Nil(t, PrepareConversationRecovery(c, "test-model", "default"))
			state := lossyPrivateRequest(c)
			require.NotNil(t, state)
			require.True(t, state.lazy)
			require.Nil(t, state.spool)
			if scenario == "disk failure" {
				blocked := filepath.Join(t.TempDir(), "block")
				require.NoError(t, os.WriteFile(blocked, []byte("not a directory"), 0600))
				common.SetDiskCacheConfig(common.DiskCacheConfig{Path: blocked})
			}
			retry := &RetryParam{Ctx: c, TokenGroup: "default", ModelName: "test-model", RequestPath: "/v1/responses"}
			chosen, _, selectionErr := selectScheduledRequestChannel(c, retry)
			require.Nil(t, selectionErr)
			require.NotNil(t, chosen)
			defer ReleaseScheduledRequest(c)
			if scenario == "disabled" {
				require.NotEqual(t, 2, chosen.Id)
				require.True(t, state.active)
			} else {
				require.Equal(t, 2, chosen.Id)
				require.False(t, state.active)
				require.Nil(t, state.spool)
				actual, err := storage.Bytes()
				require.NoError(t, err)
				assert.Equal(t, raw, actual)
				c.Set("channel_id", 2)
				BeginScheduledAttempt(c, 2, "test-model")
				if scenario == "original" || scenario == "memory full" {
					return
				}
				if scenario == "cancelled" {
					ctx, cancel := context.WithCancel(c.Request.Context())
					cancel()
					c.Request = c.Request.WithContext(ctx)
				}
				if scenario == "delivered" {
					_, err = c.Writer.Write([]byte("delivered"))
					require.NoError(t, err)
				}
				if scenario == "side effect" {
					DisallowScheduledStateRetry(c)
				}
				code := "invalid_encrypted_content"
				if scenario == "budget" {
					code = "server_error"
					schedulerRequest(c).cacheAttempts = map[int]int{2: 5}
					schedulerRequest(c).cacheLimit = 4
					RequestPolicy(c).Attempts = 5
				}
				decision := DecideRelayRetry(c, types.NewOpenAIError(errors.New("synthetic failure"), types.ErrorCode(code), 502), 10)
				if scenario == "disk failure" || scenario == "cancelled" || scenario == "delivered" || scenario == "side effect" {
					assert.Equal(t, "stop", decision.Action)
					assert.False(t, state.active)
					return
				}
				require.Equal(t, "retry", decision.Action)
				require.True(t, state.active)
			}
			require.NotNil(t, state.spool)
			require.True(t, state.spool.IsDisk())
			assert.Greater(t, state.spool.Size(), int64(16<<20))
			actual, err := state.spool.Bytes()
			require.NoError(t, err)
			assert.NotContains(t, string(actual), "encrypted_content")
			assert.Contains(t, string(actual), text)
		})
	}
}

func TestLargeAdmissionDoesNotBlockSmallAndCancelsWaiter(t *testing.T) {
	old := common.GetDiskCacheConfig()
	common.SetDiskCacheConfig(common.DiskCacheConfig{Path: t.TempDir()})
	t.Cleanup(func() { common.SetDiskCacheConfig(old) })
	raw, err := common.Marshal(map[string]any{"input": strings.Repeat("x", 17<<20)})
	require.NoError(t, err)
	first := conversationRecoveryContextTest(t, string(raw), 7)
	release, err := AcquireLargeRequest(first)
	require.NoError(t, err)
	defer release()
	small := conversationRecoveryContextTest(t, "{}", 7)
	done, err := AcquireLargeRequest(small)
	require.NoError(t, err)
	done()
	second := conversationRecoveryContextTest(t, string(raw), 7)
	ctx, cancel := context.WithCancel(second.Request.Context())
	cancel()
	second.Request = second.Request.WithContext(ctx)
	_, err = AcquireLargeRequest(second)
	require.ErrorIs(t, err, context.Canceled)
}

func TestLargeMigrationRejectsMalformedAndKeepsAttachments(t *testing.T) {
	for _, body := range []string{"{}{}", "{\"input\":[{\"role\":\"user\",\"role\":\"assistant\",\"content\":\"x\"}]}", "{\"input\":null}"} {
		storage, err := common.CreateBodyStorage([]byte(body))
		require.NoError(t, err)
		_, _, _, reason := recovery.MigrationStorage(context.Background(), storage, 1<<20)
		assert.NotEmpty(t, reason)
		require.NoError(t, storage.Close())
	}
	body := map[string]any{"model": "test", "previous_response_id": "private", "instructions": "keep", "tools": []any{map[string]any{"type": "function", "name": "f", "parameters": map[string]any{"type": "object", "properties": map[string]any{"signature": map[string]any{"type": "string"}}}}}, "input": []any{map[string]any{"type": "reasoning", "encrypted_content": "secret"}, map[string]any{"role": "user", "content": []any{map[string]any{"type": "input_image", "image_url": "data:image/png;base64,YQ=="}, map[string]any{"type": "input_file", "file_data": "data:text/plain;base64,YQ=="}}}, map[string]any{"type": "function_call_output", "call_id": "orphan", "output": "retain tool result"}}}
	raw, err := common.Marshal(body)
	require.NoError(t, err)
	storage, err := common.CreateBodyStorage(raw)
	require.NoError(t, err)
	defer storage.Close()
	out, _, _, reason := recovery.MigrationStorage(context.Background(), storage, 1<<20)
	require.Empty(t, reason)
	defer out.Close()
	got, err := out.Bytes()
	require.NoError(t, err)
	for _, value := range []string{"YQ==", "signature", "retain tool result", "keep"} {
		assert.Contains(t, string(got), value)
	}
	assert.NotContains(t, string(got), "encrypted_content")
	assert.NotContains(t, string(got), "previous_response_id")
}
