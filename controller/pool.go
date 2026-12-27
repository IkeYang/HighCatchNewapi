package controller

import (
	"errors"
	"io"
	"mime"
	"net/http"
	"strconv"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/service"
	"github.com/gin-gonic/gin"
)

var poolOrigin = http.NewCrossOriginProtection()

func poolResponse(c *gin.Context, data any, err error) {
	c.Header("Cache-Control", "private, no-store")
	if err == nil {
		common.ApiSuccess(c, data)
		return
	}
	status, code, version := service.PoolError(err)
	payload := gin.H{"code": code}
	if status == 409 {
		payload["current_version"] = version
	}
	msg := "Operation failed"
	if status == 422 || status == 400 {
		msg = "Invalid parameters"
	}
	common.ApiErrorStatus(c, status, common.NewMessage(msg), gin.H{"code": code, "data": payload})
}

func poolBody(c *gin.Context) ([]byte, error) {
	if poolOrigin.Check(c.Request) != nil {
		return nil, errors.New("scope_denied")
	}
	format, _, err := mime.ParseMediaType(c.GetHeader("Content-Type"))
	if err != nil || format != "application/json" {
		return nil, errors.New("json_required")
	}
	body, err := io.ReadAll(http.MaxBytesReader(c.Writer, c.Request.Body, 1024*1024))
	if err != nil || len(body) == 0 {
		return nil, errors.New("invalid_body")
	}
	return body, nil
}

func PoolAdmin(action string) gin.HandlerFunc {
	return func(c *gin.Context) {
		id := c.Param("pool")
		if c.Request.Method == http.MethodGet {
			data, err := service.PoolRead(action, id, c.Request.URL.Query())
			poolResponse(c, data, err)
			return
		}
		body, err := poolBody(c)
		if err != nil {
			poolResponse(c, nil, err)
			return
		}
		if action == "source-preview" || action == "source-import" {
			if action == "source-import" && len(c.Request.Header.Values("Idempotency-Key")) != 1 {
				poolResponse(c, nil, errors.New("idempotency_key_required"))
				return
			}
			data, err := service.PoolSourceAction(c.Request.Context(), c.GetInt("id"), id, action, c.GetHeader("Idempotency-Key"), body)
			poolResponse(c, data, err)
			return
		}
		if action == "quality-schedule" || action == "quality-fetch" {
			if len(c.Request.Header.Values("Idempotency-Key")) != 1 {
				poolResponse(c, nil, errors.New("idempotency_key_required"))
				return
			}
			data, err := service.PoolQualityWrite(c.Request.Context(), c.GetInt("id"), action, c.GetHeader("Idempotency-Key"), body)
			poolResponse(c, data, err)
			return
		}
		if action == "simulate" || action == "validate" {
			data, err := service.PoolPreview(c.Request.Context(), id, action, body)
			poolResponse(c, data, err)
			return
		}
		if action == "quality-schedule" || action == "quality-fetch" {
			if len(c.Request.Header.Values("Idempotency-Key")) != 1 {
				poolResponse(c, nil, errors.New("idempotency_key_required"))
				return
			}
			data, err := service.PoolQualityWrite(c.Request.Context(), c.GetInt("id"), action, c.GetHeader("Idempotency-Key"), body)
			poolResponse(c, data, err)
			return
		}
		channel, _ := strconv.Atoi(c.Param("id"))
		if len(c.Request.Header.Values("Idempotency-Key")) != 1 {
			poolResponse(c, nil, errors.New("idempotency_key_required"))
			return
		}
		data, err := service.PoolWrite(c.Request.Context(), c.GetInt("id"), action, id, channel, c.GetHeader("Idempotency-Key"), body)
		poolResponse(c, data, err)
	}
}

func PoolMachine(action string) gin.HandlerFunc {
	return func(c *gin.Context) {
		var raw []byte
		if c.Request.Method != http.MethodGet {
			var err error
			raw, err = poolBody(c)
			if err != nil {
				poolResponse(c, nil, err)
				return
			}
		}
		result, err := service.HandlePoolMachine(c.Request, action, c.Param("id"), raw)
		poolResponse(c, result, err)
	}
}
