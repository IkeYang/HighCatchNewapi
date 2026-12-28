package common

import (
	"testing"

	"github.com/stretchr/testify/require"
)

func TestRedisSlotEndpoints(t *testing.T) {
	nodes := []any{
		[]any{int64(0), int64(8191), []any{"127.0.0.1", int64(7101)}, []any{"::1", int64(7102), "replica"}},
		[]any{int64(8192), int64(16383), []any{nil, int64(7103), "primary", []any{}}},
	}
	slots, err := decodeRedisSlots(nodes, "127.0.0.1:7100")
	require.NoError(t, err)
	require.Len(t, slots, 2)
	require.Equal(t, "127.0.0.1:7101", slots[0].Nodes[0].Addr)
	require.Equal(t, "[::1]:7102", slots[0].Nodes[1].Addr)
	require.Equal(t, "127.0.0.1:7103", slots[1].Nodes[0].Addr)
	require.Equal(t, "primary", slots[1].Nodes[0].ID)
}

func TestRedisSlotIncompleteTopology(t *testing.T) {
	for _, invalid := range []any{
		nil, []any{}, []any{[]any{}},
		[]any{[]any{int64(1), int64(0), []any{"127.0.0.1", int64(7101)}}},
		[]any{[]any{int64(0), int64(16384), []any{"127.0.0.1", int64(7101)}}},
		[]any{[]any{int64(0), int64(16383), []any{"?", int64(7101)}}},
		[]any{[]any{int64(0), int64(16383), []any{"127.0.0.1", "7101"}}},
	} {
		_, err := decodeRedisSlots(invalid, "127.0.0.1:7100")
		require.Error(t, err)
	}
}
