package router

import (
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"testing"

	"github.com/QuantumNous/new-api/controller"
	"github.com/QuantumNous/new-api/middleware"
	"github.com/QuantumNous/new-api/service"
	"github.com/QuantumNous/new-api/service/authz"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

func TestPoolAllocationAdminScopes(t *testing.T) {
	gin.SetMode(gin.TestMode)
	engine := gin.New()
	registerChannelRoutes(engine.Group("/api"))
	const root = "/api/channel/scheduler/v7/pools/"
	const qualityRoot = "/api/channel/scheduler/v7/"
	for _, tc := range []struct {
		method, action string
		permission     authz.Permission
	}{
		{http.MethodGet, "allocation", authz.ChannelRead},
		{http.MethodGet, "quality/config", authz.ChannelRead},
		{http.MethodPost, "quality/history", authz.ChannelRead},
		{http.MethodPost, "quality/replay", authz.ChannelRead},
		{http.MethodPost, "quality/preview", authz.ChannelSensitiveWrite},
		{http.MethodPut, "quality/policy", authz.ChannelSensitiveWrite},
		{http.MethodPut, "profile", authz.ChannelSensitiveWrite},
		{http.MethodPut, "inputs", authz.ChannelSensitiveWrite},
		{http.MethodPost, "simulate", authz.ChannelRead},
		{http.MethodPost, "publish", authz.ChannelSensitiveWrite},
		{http.MethodPost, "rollback", authz.ChannelSensitiveWrite},
		{http.MethodPut, "mode", authz.ChannelSensitiveWrite},
		{http.MethodGet, "sub-cache", authz.ChannelSensitiveWrite},
		{http.MethodPut, "sub-cache", authz.ChannelSensitiveWrite},
		{http.MethodPost, "sub-cache/run", authz.ChannelSensitiveWrite},
		{http.MethodGet, "quality/refresh", authz.ChannelRead},
		{http.MethodPut, "quality/refresh", authz.ChannelSensitiveWrite},
		{http.MethodPost, "quality/refresh/run", authz.ChannelSensitiveWrite},
	} {
		t.Run(tc.action, func(t *testing.T) {
			path := root + ":pool/" + tc.action
			if tc.action == "quality/refresh" || tc.action == "quality/refresh/run" || tc.action == "sub-cache" || tc.action == "sub-cache/run" {
				path = qualityRoot + tc.action
			}
			rule, found := middleware.AccessTokenRouteRule(tc.method + " " + path)
			require.True(t, found)
			require.Equal(t, "scope", rule.Kind())
			require.Equal(t, service.AccessTokenScopeOf(tc.permission), rule.Scope())
			if tc.action == "profile" {
				require.NotEqual(t, service.AccessTokenScopeOf(authz.ChannelRead), rule.Scope())
				require.NotEqual(t, service.AccessTokenScopeOf(authz.ChannelOperate), rule.Scope())
			}
			paths := []string{root + "R/" + tc.action, root + "F/" + tc.action, root + "K/" + tc.action}
			if tc.action == "quality/refresh" || tc.action == "quality/refresh/run" || tc.action == "sub-cache" || tc.action == "sub-cache/run" {
				paths = []string{qualityRoot + tc.action}
			}
			for _, route := range paths {
				record := httptest.NewRecorder()
				engine.ServeHTTP(record, httptest.NewRequest(tc.method, route, nil))
				require.Equal(t, http.StatusUnauthorized, record.Code)
			}
		})
	}
}

func TestMonitorReadOnlyAdminScope(t *testing.T) {
	gin.SetMode(gin.TestMode)
	engine := gin.New()
	registerChannelRoutes(engine.Group("/api"))
	const root = "/api/channel/scheduler/v7/quality/monitor/"
	for _, path := range []string{"summary", "costs", "probes/:probe", "images/:probe"} {
		rule, found := middleware.AccessTokenRouteRule(http.MethodGet + " " + root + path)
		require.True(t, found)
		require.Equal(t, "scope", rule.Kind())
		require.Equal(t, service.AccessTokenScopeOf(authz.ChannelRead), rule.Scope())
		record := httptest.NewRecorder()
		engine.ServeHTTP(record, httptest.NewRequest(http.MethodGet, root+path, nil))
		require.Equal(t, http.StatusUnauthorized, record.Code)
		_, found = middleware.AccessTokenRouteRule(http.MethodPost + " " + root + path)
		require.False(t, found)
	}
}

func TestMonitorPrivateReader(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("the monitor runs on a Unix host")
	}
	gin.SetMode(gin.TestMode)
	engine := gin.New()
	engine.GET("/summary", controller.QualityMonitor("summary"))
	engine.GET("/costs", controller.QualityMonitor("costs"))
	engine.GET("/probes/:probe", controller.QualityMonitor("probes"))
	read := func(path string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodGet, path, nil)
		req.Header.Set("Cookie", "browser-only")
		req.Header.Set("Origin", "https://example.invalid")
		res := httptest.NewRecorder()
		engine.ServeHTTP(res, req)
		return res
	}
	t.Setenv("QUALITY_MONITOR_SOCKET", "")
	require.Contains(t, read("/summary").Body.String(), "monitor_unconfigured")
	require.Equal(t, http.StatusBadRequest, read("/probes/bad").Code)
	require.Equal(t, http.StatusBadRequest, read("/summary?unexpected=true").Code)

	path := filepath.Join(t.TempDir(), "m.sock")
	listener, err := net.Listen("unix", path)
	require.NoError(t, err)
	defer listener.Close()
	require.NoError(t, os.Chmod(path, 0600))
	t.Setenv("QUALITY_MONITOR_SOCKET", path)
	reader := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet || r.Header.Get("Cookie") != "" || r.Header.Get("Origin") != "" {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		if r.URL.Path == "/costs" {
			http.Redirect(w, r, "/summary", http.StatusFound)
			return
		}
		if r.URL.Path != "/summary" {
			http.Error(w, "private response", http.StatusConflict)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"demo":true,"scores":[{"score":0}]}`))
	})}
	go func() { _ = reader.Serve(listener) }()
	defer reader.Close()
	res := read("/summary")
	require.Equal(t, http.StatusOK, res.Code)
	require.Contains(t, res.Header().Get("Cache-Control"), "no-store")
	require.Contains(t, res.Body.String(), `"score":0`)
	require.Equal(t, http.StatusBadGateway, read("/costs").Code)
	conflict := read("/probes/00000000-0000-4000-8000-000000000001")
	require.Equal(t, http.StatusConflict, conflict.Code)
	require.Contains(t, conflict.Body.String(), "monitor_revision")
	require.NotContains(t, conflict.Body.String(), "private response")
}
