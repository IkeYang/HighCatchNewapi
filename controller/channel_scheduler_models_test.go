package controller

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/QuantumNous/new-api/constant"
	"github.com/QuantumNous/new-api/model"
	"github.com/QuantumNous/new-api/service"
	"github.com/QuantumNous/new-api/setting/system_setting"
	"github.com/stretchr/testify/require"
)

func TestProbeModelDiscoveryBoundsAndCredentialIsolation(t *testing.T) {
	fetch := system_setting.GetFetchSetting()
	previous := *fetch
	fetch.AllowPrivateIp = true
	fetch.AllowedPorts = []string{"1-65535"}
	t.Cleanup(func() { *fetch = previous })
	service.InitHttpClient()
	var redirected atomic.Int32
	other := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { redirected.Add(1) }))
	defer other.Close()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		require.Equal(t, "Bearer test-secret", r.Header.Get("Authorization"))
		switch r.URL.Path {
		case "/v1/models":
			io.WriteString(w, `{"data":[{"id":"gpt-6-astra"},{"id":"gpt-6-astra"},{"id":"vendor/exact-name"},{"id":" bad "}]}`)
		case "/bad/v1/models":
			io.WriteString(w, `{"error":{"message":"test-secret"}}`)
		case "/large/v1/models":
			io.WriteString(w, strings.Repeat("x", (1<<20)+1))
		case "/fail/v1/models":
			w.WriteHeader(401)
			io.WriteString(w, "test-secret")
		case "/redirect/v1/models":
			http.Redirect(w, r, other.URL, http.StatusFound)
		case "/slow/v1/models":
			<-r.Context().Done()
		}
	}))
	defer server.Close()
	for _, suffix := range []string{"", "/v1"} {
		base := server.URL + suffix
		names, err := fetchProbeModelIDs(context.Background(), &model.Channel{Type: constant.ChannelTypeOpenAI, BaseURL: &base, Key: "test-secret"})
		require.NoError(t, err)
		require.Equal(t, []string{"gpt-6-astra", "vendor/exact-name"}, names)
	}
	for _, tc := range []struct{ path, code string }{{"/bad", "probe_model_response_invalid"}, {"/large", "probe_model_response_too_large"}, {"/fail", "probe_model_http_401"}, {"/redirect", "probe_model_http_302"}, {"/slow", "probe_model_fetch_failed"}} {
		t.Run(tc.path, func(t *testing.T) {
			base := server.URL + tc.path
			ctx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
			defer cancel()
			_, err := fetchProbeModelIDs(ctx, &model.Channel{Type: constant.ChannelTypeNewAPI, BaseURL: &base, Key: "test-secret"})
			require.EqualError(t, err, tc.code)
			require.NotContains(t, err.Error(), "test-secret")
		})
	}
	require.Zero(t, redirected.Load(), "discovery must never forward credentials through redirects")
}

func TestProbeModelCatalogRetainsFailedSourceAndInvalidatesChangedKey(t *testing.T) {
	t.Setenv("CHANNEL_SCHEDULER_STATE_PATH", t.TempDir()+"/scheduler.json")
	loadProbeModelCatalog()
	probeModels.Lock()
	previous := probeModels.entries
	previousBytes, previousRevision := probeModels.bytes, probeModels.nextRevision
	probeModels.entries = make(map[string]probeModelCacheEntry)
	probeModels.bytes = 0
	probeModels.Unlock()
	t.Cleanup(func() {
		probeModels.Lock()
		probeModels.entries = previous
		probeModels.bytes = previousBytes
		probeModels.nextRevision = previousRevision
		probeModels.Unlock()
	})
	base := "http://invalid.invalid"
	ch := &model.Channel{Type: constant.ChannelTypeOpenAI, BaseURL: &base, Key: "first-secret"}
	target := newProbeModelTarget("channel", 1, "One", ch)
	probeModels.Lock()
	probeModels.entries[target.Source.ID] = probeModelCacheEntry{Source: probeModelSource{ID: target.Source.ID, Name: "One", Kind: "channel", Models: []string{"gpt-6-astra"}, Status: "ok", LastSyncedAt: time.Now().Unix()}, Fingerprint: target.Fingerprint}
	probeModels.Unlock()
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	require.Error(t, syncProbeModelTarget(ctx, target))
	snapshot := probeModelCatalogSnapshot([]probeModelTarget{target})
	require.Equal(t, []string{"gpt-6-astra"}, snapshot.Models)
	require.Equal(t, "stale", snapshot.Sources[0].Status)
	ch.Key = "replacement-secret"
	replacement := newProbeModelTarget("channel", 1, "One", ch)
	snapshot = probeModelCatalogSnapshot([]probeModelTarget{replacement})
	require.Empty(t, snapshot.Models)
	require.Equal(t, "unsynced", snapshot.Sources[0].Status)
	require.Empty(t, probeModelCatalogSnapshot(nil).Models, "deleted channels must disappear without a network sync")
	probeModels.Lock()
	probeModels.bytes = 8 << 20
	probeModels.Unlock()
	newTarget := newProbeModelTarget("channel", 2, "Two", ch)
	require.EqualError(t, syncProbeModelTarget(ctx, newTarget), "probe_model_catalog_too_large")
	probeModels.Lock()
	_, published := probeModels.entries[newTarget.Source.ID]
	probeModels.Unlock()
	require.False(t, published, "an update over the aggregate budget cannot enlarge the published catalog")
}

func TestProbeModelCatalogRejectsPriorQuarantineRevision(t *testing.T) {
	t.Setenv("CHANNEL_SCHEDULER_STATE_PATH", t.TempDir()+"/scheduler.json")
	loadProbeModelCatalog()
	probeModels.Lock()
	previous := probeModels.entries
	previousBytes, previousRevision := probeModels.bytes, probeModels.nextRevision
	probeModels.entries = make(map[string]probeModelCacheEntry)
	probeModels.bytes = 0
	probeModels.Unlock()
	t.Cleanup(func() {
		probeModels.Lock()
		probeModels.entries = previous
		probeModels.bytes, probeModels.nextRevision = previousBytes, previousRevision
		probeModels.Unlock()
	})
	base := "https://fixture.example"
	target := newProbeModelTarget("quarantine", 8, "Edited account", &model.Channel{Type: constant.ChannelTypeOpenAI, BaseURL: &base, Key: "fixture-secret"})
	target.QuarantineID, target.SourceRevision = 8, 2
	probeModels.Lock()
	probeModels.entries[target.Source.ID] = probeModelCacheEntry{Source: probeModelSource{ID: target.Source.ID, Name: "Previous account", Kind: "quarantine", Models: []string{"obsolete-model"}, Status: "ok", LastSyncedAt: time.Now().Unix()}, Fingerprint: target.Fingerprint, SourceRevision: 1}
	probeModels.Unlock()
	snapshot := probeModelCatalogSnapshot([]probeModelTarget{target})
	require.Empty(t, snapshot.Models, "an edited name/model policy can retain the same credential fingerprint")
	require.Equal(t, "unsynced", snapshot.Sources[0].Status)
	probeModels.Lock()
	entry := probeModels.entries[target.Source.ID]
	entry.SourceRevision = 2
	entry.Source.Models = []string{"gpt-6-astra"}
	probeModels.entries[target.Source.ID] = entry
	probeModels.Unlock()
	snapshot = probeModelCatalogSnapshot([]probeModelTarget{target})
	require.Equal(t, []string{"gpt-6-astra"}, snapshot.Models)
	require.Equal(t, "ok", snapshot.Sources[0].Status)
}
