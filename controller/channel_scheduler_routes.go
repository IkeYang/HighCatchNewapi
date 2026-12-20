package controller

import (
	"net/http"
	"strings"
	"unicode/utf8"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/service"
	"github.com/gin-gonic/gin"
)

func GetChannelSchedulerRoutePlan(c *gin.Context) {
	modelName, group := strings.TrimSpace(c.Query("model")), strings.TrimSpace(c.Query("group"))
	if modelName == "" || group == "" || utf8.RuneCountInString(modelName) > 256 || utf8.RuneCountInString(group) > 128 {
		common.ApiErrorStatus(c, http.StatusBadRequest, common.NewMessage("Invalid parameters"), gin.H{"code": "invalid_route_preview"})
		return
	}
	plan, err := service.ChannelSchedulerRoutePlan(modelName, group)
	if err != nil {
		common.ApiErrorStatus(c, http.StatusServiceUnavailable, common.NewMessage("Operation failed"), gin.H{"code": "scheduler_unavailable"})
		return
	}
	common.ApiSuccess(c, plan)
}
