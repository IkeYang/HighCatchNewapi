package router

import (
	"net/http"
	"net/http/httptest"
	"testing"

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
		{http.MethodGet, "quality/refresh", authz.ChannelRead},
		{http.MethodPut, "quality/refresh", authz.ChannelSensitiveWrite},
		{http.MethodPost, "quality/refresh/run", authz.ChannelSensitiveWrite},
	} {
		t.Run(tc.action, func(t *testing.T) {
			path := root + ":pool/" + tc.action
			if tc.action == "quality/refresh" || tc.action == "quality/refresh/run" {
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
			if tc.action == "quality/refresh" || tc.action == "quality/refresh/run" {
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
