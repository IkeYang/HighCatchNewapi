package main

import (
	"net/http"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestQualityLabRouteAllowlist(t *testing.T) {
	const path = "/api/channel/scheduler/v7"
	for _, row := range []struct {
		method, route string
		ok            bool
	}{
		{http.MethodGet, "/api/status", true},
		{http.MethodPost, "/api/setup", false},
		{http.MethodPost, "/api/user/login", true},
		{http.MethodPost, path + "/pools/:pool/quality/history", true},
		{http.MethodPost, path + "/pools/:pool/quality/replay", true},
		{http.MethodPut, path + "/pools/:pool/quality/policy", true},
		{http.MethodPost, path + "/quality/monitor/probes/:probe", false},
		{http.MethodGet, path + "/quality/monitor/probes/:probe", true},
		{http.MethodPost, path + "/pools/:pool/source/preview", false},
		{http.MethodPost, "/v1/chat/completions", false},
		{http.MethodPut, "/api/option/", false},
		{http.MethodGet, "/api/channel/test", false},
		{http.MethodPost, "/api/user/register", false},
		{http.MethodPost, "", false},
	} {
		require.Equal(t, row.ok, qualityLabAllowed(row.method, row.route, false), row.route)
	}
	require.True(t, qualityLabAllowed(http.MethodPost, "/api/setup", true))
}

func TestQualityLabConfiguration(t *testing.T) {
	d := t.TempDir()
	db := filepath.Join(d, "quality-lab.sqlite")
	for name, val := range map[string]string{
		"SQLITE_PATH": db, "HC_V7_JOURNAL": filepath.Join(d, "journal"), "BIND_ADDRESS": "127.0.0.1",
		"HC_V7_DISABLE_PROBES": "true", "HC_V7_OPERATIONS": "false", "HC_V7_DIRECT_GROUP_KEYS": "false",
	} {
		t.Setenv(name, val)
	}
	for _, name := range []string{"SESSION_SECRET", "CRYPTO_SECRET", "HC_V7_TENANT_SECRET"} {
		t.Setenv(name, t.TempDir()+"-only-testing-the-length-of-a-placeholder")
	}
	forbidden := []string{"SQL_DSN", "LOG_SQL_DSN", "REDIS_CONN_STRING", "QUALITY_READ_TOKEN", "QUALITY_HISTORY_PATH", "HC_V7_SHORT_QUALITY_POOLS", "HC_V7_QUALITY_MIGRATION_POOLS", "CHANNEL_UPDATE_FREQUENCY", "HC_V7_TRUSTED_PEERS", "FRONTEND_BASE_URL"}
	for _, name := range forbidden {
		t.Setenv(name, "")
	}
	require.NoError(t, validateQualityLab(d, true))
	require.Error(t, validateQualityLab(d, false))
	require.NoError(t, os.WriteFile(db, nil, 0600))
	require.NoError(t, validateQualityLab(d, false))
	require.Error(t, validateQualityLab(d, true))
	for _, name := range append(forbidden, "SQLITE_PATH", "BIND_ADDRESS", "HC_V7_DISABLE_PROBES", "HC_V7_OPERATIONS", "HC_V7_DIRECT_GROUP_KEYS", "SESSION_SECRET") {
		t.Run(name, func(t *testing.T) {
			t.Setenv(name, "bad")
			require.Error(t, validateQualityLab(d, false))
		})
	}
	require.NoError(t, os.Chmod(db, 0640))
	require.Error(t, validateQualityLab(d, false))
	require.NoError(t, os.Chmod(db, 0600))
	require.NoError(t, os.WriteFile(filepath.Join(d, ".env"), nil, 0600))
	require.Error(t, validateQualityLab(d, false))
}

func TestQualityLabCSP(t *testing.T) {
	p := qualityLabCSP([]byte("<html><script>abc</script><script>other</script></html>"))
	require.Contains(t, p, "script-src 'self' 'sha256-ungWv48Bz+pBQUDeXa4iI7ADYaOWF3qctBD/YfIAFa0=';")
	require.Contains(t, p, "frame-ancestors 'none'")
	require.NotContains(t, p, "unsafe-eval")
	require.NotContains(t, qualityLabCSP(nil), "sha256-")
}
