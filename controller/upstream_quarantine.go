package controller

import (
	"errors"
	"net/http"
	"strconv"

	"github.com/QuantumNous/new-api/common"
	quarantine "github.com/QuantumNous/new-api/pkg/upstream_quarantine"
	"github.com/QuantumNous/new-api/service"
	"github.com/gin-gonic/gin"
)

func quarantineAPIError(c *gin.Context, err error) {
	status := http.StatusBadRequest
	code := "quarantine_operation_failed"
	switch {
	case errors.Is(err, quarantine.ErrUnavailable):
		status = http.StatusServiceUnavailable
		code = "quarantine_storage_unavailable"
	case errors.Is(err, quarantine.ErrNotFound):
		status = http.StatusNotFound
		code = "quarantine_not_found"
	case errors.Is(err, quarantine.ErrNotReviewable):
		status = http.StatusConflict
		code = "quarantine_result_not_reviewable"
	}
	common.ApiErrorStatus(c, status, common.NewMessage("Operation failed"), gin.H{"code": code})
}
func GetQuarantineUpstreams(c *gin.Context) {
	if err := service.SyncQuarantineProbePolicy(); err != nil {
		quarantineAPIError(c, err)
		return
	}
	store := service.UpstreamQuarantineStore()
	if store == nil {
		quarantineAPIError(c, quarantine.ErrUnavailable)
		return
	}
	items, err := store.List()
	if err != nil {
		quarantineAPIError(c, err)
		return
	}
	if err = service.DecorateQuarantineSources(items); err != nil {
		quarantineAPIError(c, quarantine.ErrUnavailable)
		return
	}
	c.Header("Cache-Control", "no-store")
	policy := service.GetChannelSchedulerProbePolicy()
	modelName := ""
	if len(policy.Models) == 1 {
		modelName = policy.Models[0]
	}
	common.ApiSuccess(c, gin.H{"items": items, "interval_minutes": 30, "model": modelName, "probe_models": policy.Models, "reasoning_effort": "low", "prompt": quarantine.Prompt, "retained_results_per_upstream": quarantine.MaxResults})
}

func GetQuarantineConfig(c *gin.Context) {
	c.Header("Cache-Control", "no-store")
	id, err := strconv.Atoi(c.Param("id"))
	if err != nil || id <= 0 {
		quarantineAPIError(c, quarantine.ErrNotFound)
		return
	}
	config, err := service.GetQuarantineEditConfig(id)
	if err != nil {
		quarantineAPIError(c, err)
		return
	}
	common.ApiSuccess(c, config)
}

func UpdateQuarantineConfig(c *gin.Context) {
	c.Header("Cache-Control", "no-store")
	id, err := strconv.Atoi(c.Param("id"))
	if err != nil || id <= 0 {
		quarantineAPIError(c, quarantine.ErrNotFound)
		return
	}
	var body service.QuarantineEditInput
	c.Request.Body = http.MaxBytesReader(c.Writer, c.Request.Body, 256<<10)
	if err := c.ShouldBindJSON(&body); err != nil {
		quarantineAPIError(c, errors.New("invalid input"))
		return
	}
	item, err := service.UpdateQuarantineConfig(id, body)
	if err != nil {
		quarantineAPIError(c, err)
		return
	}
	fields := []string{}
	for _, field := range []struct {
		name    string
		changed bool
	}{
		{"name", body.Name != nil}, {"base_url", body.BaseURL != nil}, {"groups", body.Groups != nil}, {"multiplier", body.Multiplier != nil}, {"protocol", body.Protocol != nil}, {"models", body.Models != nil}, {"model_mapping", body.ModelMapping != nil}, {"max_concurrency", body.MaxConcurrency != nil}, {"priority", body.Priority != nil}, {"weight", body.Weight != nil}, {"credentials", body.Key != nil}, {"proxy", body.Proxy != nil},
	} {
		if field.changed {
			fields = append(fields, field.name)
		}
	}
	recordManageAudit(c, "quarantine.update", map[string]any{"id": id, "name": item.Name, "fields": fields})
	_ = SyncOneQuarantineProbeModels(c.Request.Context(), id)
	_ = service.SyncQuarantineProbePolicy()
	if fresh, _, _, readErr := service.UpstreamQuarantineStore().Results(id, 1, 1); readErr == nil {
		item = fresh
	}
	common.ApiSuccess(c, item)
}
func AddQuarantineUpstream(c *gin.Context) {
	var body struct {
		quarantine.Input
		MonitoringEnabled *bool `json:"monitoring_enabled"`
	}
	c.Request.Body = http.MaxBytesReader(c.Writer, c.Request.Body, 64<<10)
	if err := c.ShouldBindJSON(&body); err != nil {
		quarantineAPIError(c, errors.New("invalid input"))
		return
	}
	monitor := body.MonitoringEnabled == nil || *body.MonitoringEnabled
	item, err := service.CreateQuarantineUpstream(body.Input, monitor)
	if err != nil {
		quarantineAPIError(c, err)
		return
	}
	_ = SyncOneQuarantineProbeModels(c.Request.Context(), item.ID)
	_ = service.SyncQuarantineProbePolicy()
	if fresh, _, _, readErr := service.UpstreamQuarantineStore().Results(item.ID, 1, 1); readErr == nil {
		item = fresh
	}
	recordManageAudit(c, "quarantine.create", map[string]any{"id": item.ID, "name": item.Name, "monitoring_enabled": monitor})
	c.Header("Cache-Control", "no-store")
	common.ApiSuccess(c, item)
}
func ImportQuarantineUpstream(c *gin.Context) {
	var body struct {
		ChannelID         int   `json:"channel_id"`
		MonitoringEnabled *bool `json:"monitoring_enabled"`
	}
	c.Request.Body = http.MaxBytesReader(c.Writer, c.Request.Body, 4096)
	if err := c.ShouldBindJSON(&body); err != nil || body.ChannelID <= 0 {
		quarantineAPIError(c, errors.New("invalid input"))
		return
	}
	monitor := body.MonitoringEnabled == nil || *body.MonitoringEnabled
	item, err := service.ImportQuarantineChannel(body.ChannelID, monitor)
	if err != nil {
		quarantineAPIError(c, err)
		return
	}
	_ = SyncOneQuarantineProbeModels(c.Request.Context(), item.ID)
	_ = service.SyncQuarantineProbePolicy()
	if fresh, _, _, readErr := service.UpstreamQuarantineStore().Results(item.ID, 1, 1); readErr == nil {
		item = fresh
	}
	recordManageAudit(c, "quarantine.import", map[string]any{"id": item.ID, "channel_id": body.ChannelID, "monitoring_enabled": monitor})
	common.ApiSuccess(c, item)
}
func GetQuarantineResults(c *gin.Context) {
	if err := service.SyncQuarantineProbePolicy(); err != nil {
		quarantineAPIError(c, err)
		return
	}
	id, _ := strconv.Atoi(c.Param("id"))
	page, _ := strconv.Atoi(c.DefaultQuery("page", "1"))
	size, _ := strconv.Atoi(c.DefaultQuery("size", "12"))
	page = max(1, min(10000, page))
	size = max(1, min(24, size))
	store := service.UpstreamQuarantineStore()
	if store == nil {
		quarantineAPIError(c, quarantine.ErrUnavailable)
		return
	}
	item, results, total, err := store.Results(id, page, size)
	if err != nil {
		quarantineAPIError(c, err)
		return
	}
	items := []quarantine.Upstream{item}
	if err = service.DecorateQuarantineSources(items); err != nil {
		quarantineAPIError(c, quarantine.ErrUnavailable)
		return
	}
	item = items[0]
	c.Header("Cache-Control", "no-store")
	common.ApiSuccess(c, gin.H{"upstream": item, "results": results, "total": total, "page": page, "size": size})
}
func ApproveQuarantineUpstream(c *gin.Context) {
	id, _ := strconv.Atoi(c.Param("id"))
	var body struct {
		ResultID string `json:"result_id"`
	}
	c.Request.Body = http.MaxBytesReader(c.Writer, c.Request.Body, 4096)
	if err := c.ShouldBindJSON(&body); err != nil || len(body.ResultID) > 80 {
		quarantineAPIError(c, errors.New("invalid input"))
		return
	}
	item, err := service.ApproveQuarantineUpstream(id, body.ResultID)
	if err != nil {
		quarantineAPIError(c, err)
		return
	}
	recordManageAudit(c, "quarantine.approve", map[string]any{"id": item.ID, "channel_id": item.ChannelID, "result_id": body.ResultID})
	common.ApiSuccess(c, item)
}
func PauseQuarantineUpstream(c *gin.Context)  { setQuarantineMonitoring(c, true) }
func ResumeQuarantineUpstream(c *gin.Context) { setQuarantineMonitoring(c, false) }
func setQuarantineMonitoring(c *gin.Context, paused bool) {
	id, _ := strconv.Atoi(c.Param("id"))
	store := service.UpstreamQuarantineStore()
	if store == nil {
		quarantineAPIError(c, quarantine.ErrUnavailable)
		return
	}
	item, err := store.SetPaused(id, paused)
	if err != nil {
		quarantineAPIError(c, err)
		return
	}
	recordManageAudit(c, "quarantine.monitoring", map[string]any{"id": id, "monitoring_enabled": !paused})
	common.ApiSuccess(c, item)
}
func DeleteQuarantineUpstream(c *gin.Context) {
	id, _ := strconv.Atoi(c.Param("id"))
	if raw, exists := c.GetQuery("delete_source"); exists && raw != "true" && raw != "false" {
		quarantineAPIError(c, quarantine.ErrNotReviewable)
		return
	}
	if c.Query("delete_source") == "true" {
		sourceID, err := service.DeleteQuarantineSource(id)
		if sourceID > 0 {
			closeActiveChannelWebSockets([]int{sourceID})
		}
		if err != nil {
			quarantineAPIError(c, err)
			return
		}
		recordManageAudit(c, "quarantine.delete_source", map[string]any{"id": id, "channel_id": sourceID})
		common.ApiSuccess(c, gin.H{"id": id, "source_channel_id": sourceID})
		return
	}
	if err := service.DeleteQuarantineRecord(id); err != nil {
		quarantineAPIError(c, err)
		return
	}
	recordManageAudit(c, "quarantine.delete", map[string]any{"id": id})
	common.ApiSuccess(c, gin.H{"id": id})
}
