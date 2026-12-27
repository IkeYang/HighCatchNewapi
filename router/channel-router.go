package router

import (
	"net/http"
	"path"

	"github.com/QuantumNous/new-api/controller"
	"github.com/QuantumNous/new-api/middleware"
	"github.com/QuantumNous/new-api/service/authz"
	"github.com/gin-gonic/gin"
)

type permissionRoute struct {
	method     string
	path       string
	permission authz.Permission
	handler    gin.HandlerFunc
}

// handlePermissionRoute registers a Casbin-guarded route and declares the same
// permission as the access token scope that route requires.
func handlePermissionRoute(group *gin.RouterGroup, method, relativePath string, permission authz.Permission, handlers ...gin.HandlerFunc) {
	middleware.DeclareAccessTokenPermissionRoute(method, joinPaths(group.BasePath(), relativePath), permission)
	group.Handle(method, relativePath, append([]gin.HandlerFunc{middleware.RequirePermission(permission)}, handlers...)...)
}

// joinPaths matches gin's route path joining, which keeps a trailing slash
// from the relative path, so declared keys equal c.FullPath().
func joinPaths(absolutePath, relativePath string) string {
	if relativePath == "" {
		return absolutePath
	}
	finalPath := path.Join(absolutePath, relativePath)
	if relativePath[len(relativePath)-1] == '/' && finalPath[len(finalPath)-1] != '/' {
		return finalPath + "/"
	}
	return finalPath
}

func registerChannelRoutes(apiRouter *gin.RouterGroup) {
	channelRoute := apiRouter.Group("/channel")
	channelRoute.Use(middleware.AdminAuth())
	registerPoolRoutes(apiRouter, channelRoute)

	channelRoute.POST("/:id/key",
		middleware.RootAuth(),
		middleware.CriticalRateLimit(),
		middleware.DisableCache(),
		middleware.SecureVerificationRequired(),
		controller.GetChannelKey,
	)

	for _, route := range channelPermissionRoutes {
		handlePermissionRoute(channelRoute, route.method, route.path, route.permission, route.handler)
	}
}

var channelPermissionRoutes = []permissionRoute{
	{method: http.MethodGet, path: "/quarantine", permission: authz.ChannelRead, handler: controller.GetQuarantineUpstreams},
	{method: http.MethodPost, path: "/quarantine", permission: authz.ChannelSensitiveWrite, handler: controller.AddQuarantineUpstream},
	{method: http.MethodPost, path: "/quarantine/import", permission: authz.ChannelSensitiveWrite, handler: controller.ImportQuarantineUpstream},
	{method: http.MethodGet, path: "/quarantine/:id/results", permission: authz.ChannelRead, handler: controller.GetQuarantineResults},
	{method: http.MethodGet, path: "/quarantine/:id/config", permission: authz.ChannelSensitiveWrite, handler: controller.GetQuarantineConfig},
	{method: http.MethodPut, path: "/quarantine/:id/config", permission: authz.ChannelSensitiveWrite, handler: controller.UpdateQuarantineConfig},
	{method: http.MethodPost, path: "/quarantine/:id/approve", permission: authz.ChannelSensitiveWrite, handler: controller.ApproveQuarantineUpstream},
	{method: http.MethodPost, path: "/quarantine/:id/pause", permission: authz.ChannelOperate, handler: controller.PauseQuarantineUpstream},
	{method: http.MethodPost, path: "/quarantine/:id/resume", permission: authz.ChannelOperate, handler: controller.ResumeQuarantineUpstream},
	{method: http.MethodDelete, path: "/quarantine/:id", permission: authz.ChannelSensitiveWrite, handler: controller.DeleteQuarantineUpstream},
	{method: http.MethodGet, path: "/scheduler", permission: authz.ChannelRead, handler: controller.GetChannelScheduler},
	{method: http.MethodGet, path: "/scheduler/health-observation", permission: authz.ChannelRead, handler: controller.GetChannelHealthObservation},
	{method: http.MethodPut, path: "/scheduler/health-observation/config", permission: authz.ChannelOperate, handler: controller.UpdateChannelHealthObservationConfig},
	{method: http.MethodPost, path: "/scheduler/health-observation/channels/:id/probe", permission: authz.ChannelOperate, handler: controller.RequestChannelHealthObservation},
	{method: http.MethodPost, path: "/scheduler/health-observation/channels/:id/quarantine", permission: authz.ChannelSensitiveWrite, handler: controller.QuarantineChannelHealthObservation},
	{method: http.MethodPost, path: "/scheduler/channels/:id/probe", permission: authz.ChannelOperate, handler: controller.RequestChannelSchedulerProbe},
	{method: http.MethodGet, path: "/scheduler/probe-models", permission: authz.ChannelRead, handler: controller.GetSchedulerProbeModels},
	{method: http.MethodPost, path: "/scheduler/probe-models/sync", permission: authz.ChannelOperate, handler: controller.SyncSchedulerProbeModels},
	{method: http.MethodGet, path: "/scheduler/routes", permission: authz.ChannelRead, handler: controller.GetChannelSchedulerRoutePlan},
	{method: http.MethodGet, path: "/scheduler/history", permission: authz.ChannelRead, handler: controller.GetChannelSchedulerHistory},
	{method: http.MethodGet, path: "/scheduler/rate-stats", permission: authz.ChannelRead, handler: controller.GetChannelSchedulerRateStats},
	{method: http.MethodPut, path: "/scheduler/config", permission: authz.ChannelOperate, handler: controller.UpdateChannelSchedulerConfig},
	{method: http.MethodPut, path: "/scheduler/channels/:id", permission: authz.ChannelOperate, handler: controller.UpdateChannelSchedulerPolicy},
	{method: http.MethodPut, path: "/scheduler/channels/:id/soft-exit", permission: authz.ChannelOperate, handler: controller.SetChannelSchedulerSoftExit},
	{method: http.MethodPut, path: "/scheduler/channels/:id/restore-admission", permission: authz.ChannelOperate, handler: controller.RestoreChannelSchedulerAdmission},
	{method: http.MethodGet, path: "/priority/order", permission: authz.ChannelRead, handler: controller.GetChannelPriorityOrder},
	{method: http.MethodPost, path: "/priority/reorder", permission: authz.ChannelWrite, handler: controller.ReorderChannelPriority},
	{method: http.MethodGet, path: "/", permission: authz.ChannelRead, handler: controller.GetAllChannels},
	{method: http.MethodGet, path: "/search", permission: authz.ChannelRead, handler: controller.SearchChannels},
	{method: http.MethodGet, path: "/models", permission: authz.ChannelRead, handler: controller.ChannelListModels},
	{method: http.MethodGet, path: "/default_base_urls", permission: authz.ChannelRead, handler: controller.GetChannelDefaultBaseURLs},
	{method: http.MethodGet, path: "/models_enabled", permission: authz.ChannelRead, handler: controller.EnabledListModels},
	{method: http.MethodGet, path: "/ops", permission: authz.ChannelRead, handler: controller.GetChannelOps},
	{method: http.MethodGet, path: "/:id", permission: authz.ChannelRead, handler: controller.GetChannel},
	{method: http.MethodGet, path: "/test", permission: authz.ChannelOperate, handler: controller.TestAllChannels},
	{method: http.MethodGet, path: "/test/:id", permission: authz.ChannelOperate, handler: controller.TestChannel},
	{method: http.MethodGet, path: "/update_balance", permission: authz.ChannelOperate, handler: controller.UpdateAllChannelsBalance},
	{method: http.MethodGet, path: "/update_balance/:id", permission: authz.ChannelOperate, handler: controller.UpdateChannelBalance},
	{method: http.MethodPost, path: "/", permission: authz.ChannelSensitiveWrite, handler: controller.AddChannel},
	{method: http.MethodPut, path: "/", permission: authz.ChannelWrite, handler: controller.UpdateChannel},
	{method: http.MethodPost, path: "/status/batch", permission: authz.ChannelOperate, handler: controller.BatchUpdateChannelStatus},
	{method: http.MethodPost, path: "/:id/status", permission: authz.ChannelOperate, handler: controller.UpdateChannelStatus},
	{method: http.MethodDelete, path: "/disabled", permission: authz.ChannelSensitiveWrite, handler: controller.DeleteDisabledChannel},
	{method: http.MethodPost, path: "/tag/disabled", permission: authz.ChannelOperate, handler: controller.DisableTagChannels},
	{method: http.MethodPost, path: "/tag/enabled", permission: authz.ChannelOperate, handler: controller.EnableTagChannels},
	{method: http.MethodPut, path: "/tag", permission: authz.ChannelWrite, handler: controller.EditTagChannels},
	{method: http.MethodDelete, path: "/:id", permission: authz.ChannelSensitiveWrite, handler: controller.DeleteChannel},
	{method: http.MethodPost, path: "/batch", permission: authz.ChannelSensitiveWrite, handler: controller.DeleteChannelBatch},
	{method: http.MethodPost, path: "/fix", permission: authz.ChannelOperate, handler: controller.FixChannelsAbilities},
	{method: http.MethodGet, path: "/fetch_models/:id", permission: authz.ChannelOperate, handler: controller.FetchUpstreamModels},
	{method: http.MethodGet, path: "/:id/vllm/status", permission: authz.ChannelRead, handler: controller.GetVLLMChannelStatus},
	{method: http.MethodGet, path: "/:id/sglang/status", permission: authz.ChannelRead, handler: controller.GetSGLangChannelStatus},
	{method: http.MethodPost, path: "/fetch_models", permission: authz.ChannelSensitiveWrite, handler: controller.FetchModels},
	{method: http.MethodPost, path: "/:id/codex/refresh", permission: authz.ChannelSensitiveWrite, handler: controller.RefreshCodexChannelCredential},
	{method: http.MethodGet, path: "/:id/codex/usage", permission: authz.ChannelRead, handler: controller.GetCodexChannelUsage},
	{method: http.MethodGet, path: "/:id/codex/usage/reset-credits", permission: authz.ChannelRead, handler: controller.GetCodexChannelRateLimitResetCredits},
	{method: http.MethodPost, path: "/:id/codex/usage/reset", permission: authz.ChannelOperate, handler: controller.ResetCodexChannelUsage},
	{method: http.MethodPost, path: "/ollama/pull", permission: authz.ChannelSensitiveWrite, handler: controller.OllamaPullModel},
	{method: http.MethodPost, path: "/ollama/pull/stream", permission: authz.ChannelSensitiveWrite, handler: controller.OllamaPullModelStream},
	{method: http.MethodDelete, path: "/ollama/delete", permission: authz.ChannelSensitiveWrite, handler: controller.OllamaDeleteModel},
	{method: http.MethodGet, path: "/ollama/version/:id", permission: authz.ChannelSensitiveWrite, handler: controller.OllamaVersion},
	{method: http.MethodPost, path: "/batch/tag", permission: authz.ChannelWrite, handler: controller.BatchSetChannelTag},
	{method: http.MethodGet, path: "/tag/models", permission: authz.ChannelRead, handler: controller.GetTagModels},
	{method: http.MethodPost, path: "/copy/:id", permission: authz.ChannelSensitiveWrite, handler: controller.CopyChannel},
	{method: http.MethodPost, path: "/multi_key/manage", permission: authz.ChannelOperate, handler: controller.ManageMultiKeys},
	{method: http.MethodPost, path: "/upstream_updates/apply", permission: authz.ChannelWrite, handler: controller.ApplyChannelUpstreamModelUpdates},
	{method: http.MethodPost, path: "/upstream_updates/apply_all", permission: authz.ChannelWrite, handler: controller.ApplyAllChannelUpstreamModelUpdates},
	{method: http.MethodPost, path: "/upstream_updates/detect", permission: authz.ChannelOperate, handler: controller.DetectChannelUpstreamModelUpdates},
	{method: http.MethodPost, path: "/upstream_updates/detect_all", permission: authz.ChannelOperate, handler: controller.DetectAllChannelUpstreamModelUpdates},
}
