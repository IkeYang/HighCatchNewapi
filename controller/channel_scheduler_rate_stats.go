package controller

import (
	"context"
	"net/http"
	"strconv"
	"time"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/model"
	"github.com/QuantumNous/new-api/service"
	"github.com/gin-gonic/gin"
)

var schedulerRateStatsQueries = make(chan struct{}, 1)

func GetChannelSchedulerRateStats(c *gin.Context) {
	start, startErr := strconv.ParseInt(c.Query("start"), 10, 64)
	end, endErr := strconv.ParseInt(c.Query("end"), 10, 64)
	if startErr != nil || endErr != nil || start < 0 || end <= start || end > 253402300799 {
		common.ApiErrorStatus(c, http.StatusBadRequest, common.NewMessage("Invalid parameters"), gin.H{"code": "invalid_statistics_range"})
		return
	}
	select {
	case schedulerRateStatsQueries <- struct{}{}:
		defer func() { <-schedulerRateStatsQueries }()
	default:
		common.ApiErrorStatus(c, http.StatusServiceUnavailable, common.NewMessage("Failed to load rate statistics"), gin.H{"code": "rate_statistics_busy"})
		return
	}
	ctx, cancel := context.WithTimeout(c.Request.Context(), 3*time.Second)
	defer cancel()
	snapshot, err := service.ChannelSchedulerSnapshot()
	if err != nil {
		common.ApiErrorStatus(c, http.StatusServiceUnavailable, common.NewMessage("Failed to load rate statistics"), gin.H{"code": "scheduler_unavailable"})
		return
	}
	rates := make(map[int]model.SchedulerAccountRate, len(snapshot.Channels))
	for _, channel := range snapshot.Channels {
		rate := channel.Rate
		if channel.Policy.ManualRate != nil {
			rate = channel.Policy.ManualRate
		}
		rates[channel.ID] = model.SchedulerAccountRate{Name: channel.Name, Rate: rate}
	}
	stats, err := model.GetSchedulerRateStats(ctx, start, end, rates)
	if err != nil {
		common.ApiErrorStatus(c, http.StatusServiceUnavailable, common.NewMessage("Failed to load rate statistics"), gin.H{"code": "rate_statistics_unavailable"})
		return
	}
	common.ApiSuccess(c, stats)
}
