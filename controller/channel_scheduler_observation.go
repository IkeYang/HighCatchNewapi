package controller

import (
	"context"
	"errors"
	"math"
	"net/http"
	"strconv"
	"time"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/constant"
	scheduler "github.com/QuantumNous/new-api/pkg/channel_scheduler"
	quarantine "github.com/QuantumNous/new-api/pkg/upstream_quarantine"
	"github.com/QuantumNous/new-api/relaykit/dto"
	"github.com/QuantumNous/new-api/service"
	"github.com/gin-gonic/gin"
)

var healthObservationWake = make(chan struct{}, 1)

func healthObservationError(c *gin.Context, err error) {
	status, code := http.StatusConflict, "health_observation_target_unavailable"
	if errors.Is(err, scheduler.ErrObservationUnavailable) {
		status, code = http.StatusServiceUnavailable, "health_observation_storage_unavailable"
	}
	if errors.Is(err, scheduler.ErrObservationBusy) {
		code = "health_observation_already_queued"
	}
	common.ApiErrorStatus(c, status, common.NewMessage("Operation failed"), gin.H{"code": code})
}
func GetChannelHealthObservation(c *gin.Context) {
	data, err := service.ChannelHealthObservationSnapshot()
	if err != nil {
		healthObservationError(c, err)
		return
	}
	c.Header("Cache-Control", "no-store")
	common.ApiSuccess(c, data)
}
func UpdateChannelHealthObservationConfig(c *gin.Context) {
	var body struct {
		IntervalSeconds int `json:"interval_seconds"`
	}
	c.Request.Body = http.MaxBytesReader(c.Writer, c.Request.Body, 4096)
	if c.ShouldBindJSON(&body) != nil || !scheduler.ValidObservationInterval(body.IntervalSeconds) {
		common.ApiErrorStatus(c, http.StatusBadRequest, common.NewMessage("Invalid parameters"), gin.H{"code": "health_observation_invalid_interval"})
		return
	}
	if err := service.SetChannelHealthObservationInterval(body.IntervalSeconds); err != nil {
		healthObservationError(c, err)
		return
	}
	recordManageAudit(c, "scheduler.health_observation.config", map[string]any{"interval_seconds": body.IntervalSeconds})
	select {
	case healthObservationWake <- struct{}{}:
	default:
	}
	common.ApiSuccess(c, gin.H{"interval_seconds": body.IntervalSeconds})
}
func RequestChannelHealthObservation(c *gin.Context) {
	id, err := strconv.Atoi(c.Param("id"))
	if err != nil || id <= 0 {
		common.ApiErrorStatus(c, http.StatusBadRequest, common.NewMessage("Invalid parameters"), gin.H{"code": "invalid_channel_id"})
		return
	}
	if err = service.RequestChannelHealthObservation(id); err != nil {
		healthObservationError(c, err)
		return
	}
	recordManageAudit(c, "scheduler.health_observation.probe", map[string]any{"channel_id": id})
	select {
	case healthObservationWake <- struct{}{}:
	default:
	}
	common.ApiSuccess(c, gin.H{"requested": true})
}
func QuarantineChannelHealthObservation(c *gin.Context) {
	id, err := strconv.Atoi(c.Param("id"))
	if err != nil || id <= 0 {
		common.ApiErrorStatus(c, http.StatusBadRequest, common.NewMessage("Invalid parameters"), gin.H{"code": "invalid_channel_id"})
		return
	}
	item, err := service.QuarantineObservedChannel(id)
	if err != nil {
		quarantineAPIError(c, err)
		return
	}
	_ = service.SyncQuarantineProbePolicy()
	recordManageAudit(c, "scheduler.health_observation.quarantine", map[string]any{"channel_id": id, "quarantine_id": item.ID})
	common.ApiSuccess(c, item)
}

func runChannelHealthObservationWorker(ctx context.Context) {
	ticker := time.NewTicker(5 * time.Second)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			runChannelHealthObservation(ctx)
		case <-healthObservationWake:
			runChannelHealthObservation(ctx)
		}
	}
}

func runChannelHealthObservation(parent context.Context) {
	task, err := service.ClaimChannelHealthObservation()
	if err != nil || task == nil {
		return
	}
	started := time.Now()
	result := quarantine.Result{Reason: "internal_error"}
	defer func() {
		if recover() != nil {
			result = quarantine.Result{Reason: "internal_error"}
		}
		result.LatencyMS = time.Since(started).Milliseconds()
		if service.CompleteChannelHealthObservation(*task, result) != nil {
			common.SysError("channel health observation result could not be persisted")
		}
	}()
	ctx, cancel := context.WithTimeout(parent, quarantine.HTMLProbeTimeout)
	defer cancel()
	channel, err := service.LoadChannelHealthObservationTarget(*task)
	if err != nil {
		result.Reason = "canceled"
		return
	}
	done, stop := make(chan struct{}), make(chan struct{})
	go func() {
		defer close(done)
		ticker := time.NewTicker(time.Second)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-stop:
				return
			case <-ticker.C:
				fresh, err := service.LoadChannelHealthObservationTarget(*task)
				if err != nil || !schedulerProbeTargetUnchanged(channel, fresh) {
					cancel()
					return
				}
			}
		}
	}()
	defer func() { close(stop); <-done }()
	endpoint := string(constant.EndpointTypeOpenAIResponse)
	if task.Lease.RequestPath == "/v1/chat/completions" {
		endpoint = string(constant.EndpointTypeOpenAI)
	}
	stream := channel.Type == constant.ChannelTypeCodex
	tested := testChannel(ctx, channel, 0, task.Lease.RoutingModel, endpoint, stream, channelTestOptions{
		probeCategory: "observation", recoveryProbe: true, quarantineProbe: true, group: task.Lease.Group, probeBodyLimit: 2 << 20,
		configureProbe: func(request dto.Request) error {
			request.SetModelName(task.Lease.ProbeModel)
			if err := configureQuarantineProbeRequest(request); err != nil {
				return err
			}
			if req, ok := request.(*dto.OpenAIResponsesRequest); ok && stream {
				req.Stream = common.GetPointer(true)
			}
			return nil
		},
		beforeDispatch: func() error {
			fresh, err := service.LoadChannelHealthObservationTarget(*task)
			if err != nil {
				return err
			}
			if !schedulerProbeTargetUnchanged(channel, fresh) {
				return scheduler.ErrObservationTarget
			}
			return nil
		},
	})
	if ctx.Err() != nil {
		result.Reason = "timeout"
		if errors.Is(ctx.Err(), context.Canceled) {
			result.Reason = "canceled"
		}
		return
	}
	if errors.Is(tested.localErr, service.ErrProbeDeferred) {
		result.Reason = "deferred_budget"
		return
	}
	if tested.localErr != nil || tested.newAPIError != nil {
		result.Reason = "upstream_failure"
		return
	}
	if _, err = service.LoadChannelHealthObservationTarget(*task); err != nil {
		result.Reason = "canceled"
		return
	}
	result.HTML, result.Reason = extractQuarantineHTML(tested.responseBody)
	result.Success = result.Reason == "completed"
	if tested.usage != nil && tested.relayInfo != nil && !tested.relayInfo.PerformanceInputTokensEstimated && !common.GetContextKeyBool(tested.context, constant.ContextKeyLocalCountTokens) {
		result.InputTokens = int64(min(math.MaxInt32, max(0, tested.usage.PromptTokens, tested.usage.InputTokens)))
		result.OutputTokens = int64(min(math.MaxInt32, max(0, tested.usage.CompletionTokens, tested.usage.OutputTokens)))
	}
}
