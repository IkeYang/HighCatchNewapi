package service

import (
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/constant"
	channelscheduler "github.com/QuantumNous/new-api/pkg/channel_scheduler"
	"github.com/QuantumNous/new-api/setting/operation_setting"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func responseOwnerTestStore(t *testing.T) *responseStateOwnerStore {
	t.Helper()
	store := newResponseStateOwnerStore(filepath.Join(t.TempDir(), "scheduler.json.owners.json"))
	previous := responseStateOwnerCurrent.Swap(store)
	setting := operation_setting.GetChannelAffinitySetting()
	oldSetting := *setting
	*setting = operation_setting.ChannelAffinitySetting{Enabled: false, DefaultTTLSeconds: 3600}
	t.Cleanup(func() { responseStateOwnerCurrent.Store(previous); *setting = oldSetting })
	return store
}

func responseOwnerTestContext(t *testing.T, user, token int, modelName, group, body string) *gin.Context {
	t.Helper()
	c, _ := gin.CreateTestContext(httptest.NewRecorder())
	c.Request = httptest.NewRequest(http.MethodPost, "/v1/responses", strings.NewReader(body))
	common.SetContextKey(c, constant.ContextKeyUserId, user)
	common.SetContextKey(c, constant.ContextKeyTokenId, token)
	c.Set(schedulerRequestContextKey, &schedulerRequestState{modelName: modelName})
	RequestPolicy(c).SelectedGroup = group
	RequestPolicy(c).Attempts = 1
	return c
}

func TestResponseStateOwnerFollowsOpaqueWinnerWithoutSessionKey(t *testing.T) {
	responseOwnerTestStore(t)
	c := responseOwnerTestContext(t, 3, 7, "gpt-6.1-sol", "default", `{"input":"hello"}`)
	c.Set("channel_id", 29)
	c.Set(StateOwnerResponseContextKey, "resp-private")
	ObserveResponseStateOutput(c, []byte(`{"type":"response.output_item.done","item":{"type":"reasoning","id":"rs-private","encrypted_content":"cipher-private"}}`))
	RecordRelayAffinityOutcome(c, true)
	RecordChannelAffinity(c, 17)

	body := `{"input":[{"type":"reasoning","id":"rs-private","encrypted_content":"cipher-private"},{"role":"user","content":"continue"}]}`
	for _, tc := range []struct{ name, input string }{
		{"cipher and item", body},
		{"cipher without item id", `{"input":[{"type":"reasoning","encrypted_content":"cipher-private"}]}`},
		{"opaque item identifier", `{"input":[{"type":"reasoning","id":"rs-private"}]}`},
		{"opaque item reference", `{"input":[{"type":"item_reference","id":"rs-private"}]}`},
		{"previous response", `{"input":"continue","previous_response_id":"resp-private"}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			next := responseOwnerTestContext(t, 3, 7, "gpt-6.1-sol", "default", tc.input)
			channel, found := GetPreferredChannelByAffinity(next, "gpt-6.1-sol", "default")
			require.True(t, found)
			assert.Equal(t, 29, channel, "state follows the winning producer, not the first attempted channel")
			assert.True(t, ShouldSkipRetryAfterChannelAffinityFailure(next))
			storage, err := common.GetBodyStorage(next)
			require.NoError(t, err)
			preserved, err := storage.Bytes()
			require.NoError(t, err)
			assert.Equal(t, tc.input, string(preserved), "routing must not delete or rewrite context")
		})
	}
	for _, tc := range []struct {
		name                string
		user, token         int
		model, group, input string
	}{
		{"other tenant", 4, 7, "gpt-6.1-sol", "default", body},
		{"other token", 3, 8, "gpt-6.1-sol", "default", body},
		{"other model", 3, 7, "gpt-6-astra", "default", body},
		{"other group", 3, 7, "gpt-6.1-sol", "other", body},
		{"business metadata is not ownership", 3, 7, "gpt-6.1-sol", "default", `{"input":"continue","metadata":{"type":"reasoning","encrypted_content":"cipher-private"}}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			next := responseOwnerTestContext(t, tc.user, tc.token, tc.model, tc.group, tc.input)
			_, found := GetPreferredChannelByAffinity(next, tc.model, tc.group)
			assert.False(t, found)
			assert.False(t, ResponseStateOwnershipConflict(next))
		})
	}
}

func TestResponseStateOwnerDoesNotLearnFailedOrAbandonedAttempt(t *testing.T) {
	responseOwnerTestStore(t)
	c := responseOwnerTestContext(t, 1, 1, "model", "default", `{"input":"hello"}`)
	c.Set("channel_id", 11)
	ObserveResponseStateOutput(c, []byte(`{"output":[{"type":"compaction","encrypted_content":"failed-cipher"}]}`))
	RecordRelayAffinityOutcome(c, false)
	RecordChannelAffinity(c, 11)
	next := responseOwnerTestContext(t, 1, 1, "model", "default", `{"input":[{"type":"compaction","encrypted_content":"failed-cipher"}]}`)
	_, found := GetPreferredChannelByAffinity(next, "model", "default")
	assert.False(t, found)

	// Even if a caller forgets to reset, markers from the earlier attempt
	// cannot be attributed to the successful retry.
	RequestPolicy(c).Attempts = 2
	c.Set("channel_id", 12)
	RecordRelayAffinityOutcome(c, true)
	RecordChannelAffinity(c, 12)
	next = responseOwnerTestContext(t, 1, 1, "model", "default", `{"input":[{"type":"compaction","encrypted_content":"failed-cipher"}]}`)
	_, found = GetPreferredChannelByAffinity(next, "model", "default")
	assert.False(t, found)

	ResetResponseStateOutput(c)
	ObserveResponseStateOutput(c, []byte(`{"response":{"output":[{"type":"compaction","encrypted_content":"winning-cipher"}]}}`))
	RecordChannelAffinity(c, 11)
	next = responseOwnerTestContext(t, 1, 1, "model", "default", `{"input":[{"type":"compaction","encrypted_content":"winning-cipher"}]}`)
	owner, found := GetPreferredChannelByAffinity(next, "model", "default")
	assert.True(t, found)
	assert.Equal(t, 12, owner)
}

func TestResponseStateOwnerLearnsOnlyAcceptedInputAndDetectsConflicts(t *testing.T) {
	responseOwnerTestStore(t)
	for _, tc := range []struct {
		cipher  string
		channel int
	}{{"first", 11}, {"second", 12}} {
		body := `{"input":[{"type":"reasoning","encrypted_content":"` + tc.cipher + `"}]}`
		c := responseOwnerTestContext(t, 1, 2, "model", "default", body)
		c.Set("channel_id", tc.channel)
		RecordRelayAffinityOutcome(c, true)
		RecordChannelAffinity(c, tc.channel)
	}
	body := `{"input":[{"type":"reasoning","encrypted_content":"first"},{"type":"reasoning","encrypted_content":"second"}]}`
	c := responseOwnerTestContext(t, 1, 2, "model", "default", body)
	_, found := GetPreferredChannelByAffinity(c, "model", "default")
	assert.False(t, found)
	assert.True(t, ResponseStateOwnershipConflict(c))
	logs, err := common.Marshal(RequestPolicy(c).Events())
	require.NoError(t, err)
	assert.NotContains(t, string(logs), "first")
	assert.NotContains(t, string(logs), "second")
	assert.Contains(t, string(logs), "response_state_owner_conflict")
}

func TestResponseStateOwnerPersistsHashedScopedStateWithExpiry(t *testing.T) {
	store := responseOwnerTestStore(t)
	now := time.Unix(1_800_000_000, 0)
	store.now = func() time.Time { return now }
	c := responseOwnerTestContext(t, 123, 456, "private-model", "private-group", `{"input":"prompt-must-not-be-persisted"}`)
	c.Set("channel_id", 23)
	c.Set(StateOwnerResponseContextKey, "response-must-not-be-persisted")
	ObserveResponseStateOutput(c, []byte(`{"output":[{"type":"compaction","id":"item-must-not-be-persisted","encrypted_content":"cipher-must-not-be-persisted"}]}`))
	RecordRelayAffinityOutcome(c, true)
	RecordChannelAffinity(c, 23)
	require.NoError(t, store.save())
	data, err := os.ReadFile(store.path)
	require.NoError(t, err)
	for _, secret := range []string{"must-not-be-persisted", "private-model", "private-group"} {
		assert.NotContains(t, string(data), secret)
	}
	stat, err := os.Stat(store.path)
	require.NoError(t, err)
	if runtime.GOOS != "windows" {
		assert.Equal(t, os.FileMode(0o600), stat.Mode().Perm())
	}
	loaded := newResponseStateOwnerStore(store.path)
	loaded.now = store.now
	require.NoError(t, loaded.load())
	responseStateOwnerCurrent.Store(loaded)
	body := `{"input":[{"type":"compaction","encrypted_content":"cipher-must-not-be-persisted"}]}`
	next := responseOwnerTestContext(t, 123, 456, "private-model", "private-group", body)
	owner, found := GetPreferredChannelByAffinity(next, "private-model", "private-group")
	require.True(t, found)
	assert.Equal(t, 23, owner)
	now = now.Add(2 * time.Hour)
	next = responseOwnerTestContext(t, 123, 456, "private-model", "private-group", body)
	_, found = GetPreferredChannelByAffinity(next, "private-model", "private-group")
	assert.True(t, found, "durable ownership survives the ordinary one-hour soft affinity timeout")
	now = now.Add(22*time.Hour + time.Second)
	next = responseOwnerTestContext(t, 123, 456, "private-model", "private-group", body)
	_, found = GetPreferredChannelByAffinity(next, "private-model", "private-group")
	assert.False(t, found)
	assert.False(t, ResponseStateOwnershipConflict(next), "expired evidence is an unknown owner, not a conflict")
}

func TestResponseStateOwnerCapacityAndCollisionFailClosed(t *testing.T) {
	store := responseOwnerTestStore(t)
	store.capacity = 2
	store.remember([]string{"a", "b", "c"}, 17, time.Hour)
	assert.Len(t, store.entries, 2)
	store.remember([]string{"a"}, 18, time.Hour)
	_, _, conflict := store.lookup([]string{"a"})
	assert.True(t, conflict, "contradicting producer evidence must not silently overwrite the first owner")
}

func TestResponseStateOwnerRejectsChangedProducerCredentials(t *testing.T) {
	store := responseOwnerTestStore(t)
	oldIdentity := strings.Repeat("a", 64)
	currentIdentity := oldIdentity
	store.channelIdentity = func(channelID int) (string, bool) { return currentIdentity, channelID == 17 }
	c := responseOwnerTestContext(t, 1, 2, "model", "default", `{"input":"hello"}`)
	c.Set("channel_id", 17)
	c.Set(schedulerRequestContextKey, &schedulerRequestState{modelName: "model", lease: &channelscheduler.Lease{Identity: oldIdentity}})
	ObserveResponseStateOutput(c, []byte(`{"output":[{"type":"compaction","encrypted_content":"opaque"}]}`))
	RecordRelayAffinityOutcome(c, true)
	RecordChannelAffinity(c, 17)
	body := `{"input":[{"type":"compaction","encrypted_content":"opaque"}]}`
	next := responseOwnerTestContext(t, 1, 2, "model", "default", body)
	owner, found := GetPreferredChannelByAffinity(next, "model", "default")
	require.True(t, found)
	assert.Equal(t, 17, owner)
	currentIdentity = strings.Repeat("b", 64)
	next = responseOwnerTestContext(t, 1, 2, "model", "default", body)
	_, found = GetPreferredChannelByAffinity(next, "model", "default")
	assert.False(t, found)
	assert.True(t, ResponseStateOwnershipConflict(next))
}
