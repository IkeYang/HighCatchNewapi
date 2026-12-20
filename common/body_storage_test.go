package common

import (
	"context"
	"io"
	"net/http"
	"os"
	"runtime"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestBodySpoolCleanupAndQuota(t *testing.T) {
	for _, scenario := range []string{"success", "cancel", "size limit", "quota", "disk failure"} {
		t.Run(scenario, func(t *testing.T) {
			previous := GetDiskCacheConfig()
			SetDiskCacheConfig(DiskCacheConfig{Path: t.TempDir()})
			defer SetDiskCacheConfig(previous)
			before := bodySpoolReserved.Load()
			stats := GetDiskCacheStats()
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			w := NewBodySpoolWriter(ctx, 2<<20)
			_, err := w.Write([]byte(strings.Repeat("x", 300<<10)))
			require.NoError(t, err)
			if runtime.GOOS != "windows" {
				_, err = os.Stat(w.path)
				assert.True(t, os.IsNotExist(err), "spool must be unlinked immediately")
			}
			switch scenario {
			case "success":
				storage, err := w.Finish()
				require.NoError(t, err)
				reader, err := storage.NewReader()
				require.NoError(t, err)
				require.NoError(t, storage.Close())
				got, err := io.ReadAll(reader)
				require.NoError(t, err)
				assert.Len(t, got, 300<<10)
				require.NoError(t, reader.Close())
				require.NoError(t, reader.Close())
				require.NoError(t, storage.Close())
			case "cancel":
				cancel()
				_, err = w.Write([]byte("y"))
				require.ErrorIs(t, err, context.Canceled)
			case "size limit":
				_, err = w.Write([]byte(strings.Repeat("x", 2<<20)))
				require.ErrorIs(t, err, ErrRequestBodyTooLarge)
			case "quota":
				saved := bodySpoolReserved.Swap(bodySpoolTotalBytes)
				_, err = w.Write([]byte("y"))
				require.Error(t, err)
				bodySpoolReserved.Store(saved)
			case "disk failure":
				require.NoError(t, w.file.Close())
				_, err = w.Write([]byte("y"))
				require.Error(t, err)
			}
			require.NoError(t, w.Close())
			require.NoError(t, w.Close())
			assert.Equal(t, before, bodySpoolReserved.Load())
			after := GetDiskCacheStats()
			assert.Equal(t, stats.ActiveDiskFiles, after.ActiveDiskFiles)
			assert.Equal(t, stats.CurrentDiskUsageBytes, after.CurrentDiskUsageBytes)
			files, err := os.ReadDir(GetDiskCacheDir())
			require.NoError(t, err)
			assert.Empty(t, files)
		})
	}
}

func TestNewReplayableBodyReaderKeepsStorageLifecycleWithCaller(t *testing.T) {
	payload := []byte(`{"model":"test-model","input":"hello"}`)
	storage, err := CreateBodyStorage(payload)
	require.NoError(t, err)
	defer storage.Close()

	body := NewReplayableBodyReader(storage)
	assert.EqualValues(t, len(payload), body.Size())
	_, exposesCloser := any(body).(io.Closer)
	assert.False(t, exposesCloser, "the request body must not expose the storage closer")

	req, err := http.NewRequest(http.MethodPost, "https://example.com", body)
	require.NoError(t, err)
	require.NoError(t, req.Body.Close())

	replayBody, err := body.NewReader()
	require.NoError(t, err, "closing the HTTP request body must not close the storage")
	replay, err := io.ReadAll(replayBody)
	require.NoError(t, err)
	require.NoError(t, replayBody.Close())
	assert.Equal(t, payload, replay)

	require.NoError(t, storage.Close())
	_, err = body.NewReader()
	require.ErrorIs(t, err, ErrStorageClosed)
}
