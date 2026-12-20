package controller

import (
	"net/http"
	"strconv"
	"unicode/utf8"

	"github.com/QuantumNous/new-api/common"
	channelscheduler "github.com/QuantumNous/new-api/pkg/channel_scheduler"
	"github.com/QuantumNous/new-api/service"
	"github.com/gin-gonic/gin"
)

func GetChannelScheduler(c *gin.Context) {
	snapshot, err := service.ChannelSchedulerFormalPoolSnapshot()
	if err != nil {
		common.ApiErrorStatus(c, http.StatusServiceUnavailable, common.NewMessage("Operation failed"), gin.H{"code": "scheduler_unavailable"})
		return
	}
	common.ApiSuccess(c, snapshot)
}

func RequestChannelSchedulerProbe(c *gin.Context) {
	id, err := strconv.Atoi(c.Param("id"))
	if err != nil || id <= 0 {
		common.ApiErrorStatus(c, http.StatusBadRequest, common.NewMessage("Invalid parameters"), gin.H{"code": "invalid_channel_id"})
		return
	}
	var body struct {
		Model string `json:"model"`
		Group string `json:"group"`
	}
	if err = c.ShouldBindJSON(&body); err != nil || body.Model == "" || body.Group == "" {
		common.ApiErrorStatus(c, http.StatusBadRequest, common.NewMessage("Invalid parameters"), gin.H{"code": "invalid_probe_target"})
		return
	}
	if err = service.RequestManualChannelSchedulerProbe(id, body.Model, body.Group); err != nil {
		common.ApiErrorStatus(c, http.StatusConflict, common.NewMessage("Operation failed"), gin.H{"code": "manual_probe_unavailable"})
		return
	}
	common.ApiSuccess(c, gin.H{"requested": true})
}

func UpdateChannelSchedulerConfig(c *gin.Context) {
	var patch channelscheduler.ConfigPatch
	if err := c.ShouldBindJSON(&patch); err != nil || patch.Empty() {
		common.ApiErrorStatus(c, http.StatusBadRequest, common.NewMessage("Invalid parameters"), gin.H{"code": "invalid_scheduler_mode"})
		return
	}
	if patch.Validate() != nil {
		common.ApiErrorStatus(c, http.StatusBadRequest, common.NewMessage("Invalid parameters"), gin.H{"code": "invalid_scheduler_config"})
		return
	}
	version, err := service.PatchChannelSchedulerSettings(patch)
	if err != nil {
		common.ApiErrorStatus(c, http.StatusInternalServerError, common.NewMessage("Failed to save configuration"), gin.H{"code": "scheduler_config_save_failed"})
		return
	}
	if patch.ProbeModels != nil {
		service.SyncQuarantineProbePolicy()
	}
	common.ApiSuccess(c, gin.H{"version": version})
}

func UpdateChannelSchedulerPolicy(c *gin.Context) {
	id, err := strconv.Atoi(c.Param("id"))
	if err != nil || id <= 0 {
		common.ApiErrorStatus(c, http.StatusBadRequest, common.NewMessage("Invalid parameters"), gin.H{"code": "invalid_channel_id"})
		return
	}
	var body struct {
		channelscheduler.Policy
		Reason string `json:"reason"`
	}
	if err = c.ShouldBindJSON(&body); err != nil || utf8.RuneCountInString(body.Reason) > 160 || channelscheduler.ValidatePolicy(body.Policy) != nil {
		common.ApiErrorStatus(c, http.StatusBadRequest, common.NewMessage("Invalid parameters"), gin.H{"code": "invalid_channel_policy"})
		return
	}
	version, err := service.SetChannelSchedulerPolicy(id, body.Policy, body.Reason)
	if err != nil {
		common.ApiErrorStatus(c, http.StatusBadRequest, common.NewMessage("Failed to save configuration"), gin.H{"code": "scheduler_policy_save_failed"})
		return
	}
	common.ApiSuccess(c, gin.H{"version": version})
}

func GetChannelSchedulerHistory(c *gin.Context) {
	page, _ := strconv.Atoi(c.DefaultQuery("page", "1"))
	size, _ := strconv.Atoi(c.DefaultQuery("page_size", "50"))
	id, _ := strconv.Atoi(c.Query("channel_id"))
	page = min(100000, max(1, page))
	size = min(200, max(1, size))
	result := service.ChannelSchedulerHistory(page, size, max(0, id), c.Query("type"))
	common.ApiSuccess(c, result)
}

func SetChannelSchedulerSoftExit(c *gin.Context) {
	id, err := strconv.Atoi(c.Param("id"))
	var body struct {
		Enabled *bool `json:"enabled"`
	}
	c.Request.Body = http.MaxBytesReader(c.Writer, c.Request.Body, 4096)
	if err != nil || id <= 0 || c.ShouldBindJSON(&body) != nil || body.Enabled == nil {
		common.ApiErrorStatus(c, http.StatusBadRequest, common.NewMessage("Invalid parameters"), gin.H{"code": "invalid_soft_exit_request"})
		return
	}
	version, err := service.SetChannelSchedulerSoftExit(id, *body.Enabled)
	if err != nil {
		common.ApiErrorStatus(c, http.StatusConflict, common.NewMessage("Failed to save configuration"), gin.H{"code": "scheduler_soft_exit_failed"})
		return
	}
	recordManageAudit(c, "scheduler.soft_exit", map[string]any{"channel_id": id, "enabled": *body.Enabled})
	common.ApiSuccess(c, gin.H{"version": version})
}

func RestoreChannelSchedulerAdmission(c *gin.Context) {
	id, err := strconv.Atoi(c.Param("id"))
	if err != nil || id <= 0 {
		common.ApiErrorStatus(c, http.StatusBadRequest, common.NewMessage("Invalid parameters"), gin.H{"code": "invalid_channel_id"})
		return
	}
	version, err := service.RestoreChannelSchedulerAdmission(id)
	if err != nil {
		common.ApiErrorStatus(c, http.StatusConflict, common.NewMessage("Failed to save configuration"), gin.H{"code": "scheduler_restore_admission_failed"})
		return
	}
	recordManageAudit(c, "scheduler.restore_admission", map[string]any{"channel_id": id})
	common.ApiSuccess(c, gin.H{"version": version})
}
