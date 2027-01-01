package router

import (
	"net/http"

	"github.com/QuantumNous/new-api/controller"
	"github.com/QuantumNous/new-api/middleware"
	"github.com/QuantumNous/new-api/pkg/channel_scheduler/pools"
	"github.com/QuantumNous/new-api/service/authz"
	"github.com/gin-gonic/gin"
)

func registerPoolRoutes(api, admin *gin.RouterGroup) {
	const root = "/scheduler/v7"
	const base = root + "/pools/:pool"
	read, operate, sensitive := authz.ChannelRead, authz.ChannelOperate, authz.ChannelSensitiveWrite
	for _, route := range []permissionRoute{
		{http.MethodGet, root + "/accounts", sensitive, controller.PoolAdmin("accounts")},
		{http.MethodPut, root + "/accounts", sensitive, controller.PoolAdmin("accounts")},
		{http.MethodGet, root + "/pools", read, controller.PoolAdmin("pools")},
		{http.MethodGet, base, read, controller.PoolAdmin("pool")},
		{http.MethodGet, base + "/inputs", sensitive, controller.PoolAdmin("inputs")},
		{http.MethodGet, base + "/quality/mappings", sensitive, controller.PoolAdmin("quality-directory")},
		{http.MethodPut, base + "/quality/mappings", sensitive, controller.PoolAdmin("quality-mappings")},
		{http.MethodGet, base + "/quality/config", read, controller.PoolAdmin("short-config")},
		{http.MethodPost, base + "/quality/history", read, controller.PoolAdmin("short-history")},
		{http.MethodPost, base + "/quality/replay", read, controller.PoolAdmin("short-replay")},
		{http.MethodPost, base + "/quality/preview", sensitive, controller.PoolAdmin("short-preview")},
		{http.MethodPut, base + "/quality/policy", sensitive, controller.PoolAdmin("short-policy")},
		{http.MethodGet, base + "/allocation", read, controller.PoolAdmin("allocation")},
		{http.MethodPut, base + "/profile", sensitive, controller.PoolAdmin("profile")},
		{http.MethodPut, base + "/inputs", sensitive, controller.PoolAdmin("inputs")},
		{http.MethodPost, base + "/source/preview", sensitive, controller.PoolAdmin("source-preview")},
		{http.MethodPost, base + "/source/import", sensitive, controller.PoolAdmin("source-import")},
		{http.MethodGet, root + "/bindings/options", sensitive, controller.PoolAdmin("options")},
		{http.MethodPut, base + "/binding", sensitive, controller.PoolAdmin("binding")},
		{http.MethodPut, base + "/defaults", sensitive, controller.PoolAdmin("defaults")},
		{http.MethodPut, base + "/draft", operate, controller.PoolAdmin("draft")},
		{http.MethodPost, base + "/simulate", read, controller.PoolAdmin("simulate")},
		{http.MethodPost, base + "/publish", sensitive, controller.PoolAdmin("publish")},
		{http.MethodPost, base + "/rollback", sensitive, controller.PoolAdmin("rollback")},
		{http.MethodPut, base + "/mode", sensitive, controller.PoolAdmin("mode")},
		{http.MethodPut, base + "/channels/:id/admission", operate, controller.PoolAdmin("admission")},
		{http.MethodPost, base + "/quality-rechecks", operate, controller.PoolAdmin("quality-rechecks")},
		{http.MethodPost, base + "/acknowledge", operate, controller.PoolAdmin("acknowledge")},
		{http.MethodGet, root + "/budget", read, controller.PoolAdmin("budget")},
		{http.MethodPost, root + "/budget/extra", sensitive, controller.PoolAdmin("extra")},
		{http.MethodGet, root + "/integrations/status", read, controller.PoolAdmin("status")},
		{http.MethodPost, root + "/imports/validate", sensitive, controller.PoolAdmin("validate")},
		{http.MethodPost, root + "/imports/commit", sensitive, controller.PoolAdmin("commit")},
		{http.MethodGet, root + "/settings", read, controller.PoolAdmin("settings")},
		{http.MethodPut, root + "/settings", sensitive, controller.PoolAdmin("settings")},
		{http.MethodGet, root + "/quality/monitor/summary", read, controller.QualityMonitor("summary")},
		{http.MethodGet, root + "/quality/monitor/probes/:probe", read, controller.QualityMonitor("probes")},
		{http.MethodGet, root + "/quality/monitor/images/:probe", read, controller.QualityMonitor("images")},
		{http.MethodGet, root + "/quality/monitor/costs", read, controller.QualityMonitor("costs")},
		{http.MethodGet, root + "/sub-cache", sensitive, controller.PoolAdmin("sub-cache")},
		{http.MethodPut, root + "/sub-cache", sensitive, controller.PoolAdmin("sub-cache-schedule")},
		{http.MethodPost, root + "/sub-cache/run", sensitive, controller.PoolAdmin("sub-cache-fetch")},
		{http.MethodGet, root + "/quality/refresh", read, controller.PoolAdmin("quality-refresh")},
		{http.MethodPut, root + "/quality/refresh", sensitive, controller.PoolAdmin("quality-schedule")},
		{http.MethodPost, root + "/quality/refresh/run", sensitive, controller.PoolAdmin("quality-fetch")},
	} {
		handlePermissionRoute(admin, route.method, route.path, route.permission, middleware.DisableCache(), route.handler)
	}
	for _, action := range []string{"summary", "policy", "plans", "decisions", "versions", "audit", "examples"} {
		handlePermissionRoute(admin, http.MethodGet, base+"/"+action, read, middleware.DisableCache(), controller.PoolAdmin(action))
	}
	// Deliberately outside AdminAuth. This surface accepts only an independent
	// producer with explicit peer, expiry, method, model and channel scopes.
	machine := api.Group("/channel"+root+"/ingest", middleware.DisableCache())
	machine.GET("/catalog", middleware.DeclareAccessTokenExternalRoute(http.MethodGet, "/api/channel"+root+"/ingest/catalog"), controller.PoolMachine("catalog"))
	machine.POST("/quality-jobs/claim", middleware.DeclareAccessTokenExternalRoute(http.MethodPost, "/api/channel"+root+"/ingest/quality-jobs/claim"), controller.PoolMachine("claim"))
	machine.POST("/quality-jobs/:id/start", middleware.DeclareAccessTokenExternalRoute(http.MethodPost, "/api/channel"+root+"/ingest/quality-jobs/:id/start"), controller.PoolMachine("start"))
	for _, feed := range pools.Feeds {
		machine.POST("/"+feed, middleware.DeclareAccessTokenExternalRoute(http.MethodPost, "/api/channel"+root+"/ingest/"+feed), controller.PoolMachine(feed))
	}
}
