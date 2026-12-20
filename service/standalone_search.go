package service

import (
	"net/http"
	"sync"
	"time"

	"github.com/QuantumNous/new-api/model"
	"github.com/QuantumNous/new-api/relaykit/types"
	"github.com/gin-gonic/gin"
)

type searchEndpointKey struct {
	channelID int
	identity  string
	model     string
	group     string
}

// A short, bounded endpoint circuit allows fresh requests to verify recovery
// without adding paid background probes or changing ordinary chat health.
var searchEndpointHealth = struct {
	sync.Mutex
	until map[searchEndpointKey]time.Time
}{until: make(map[searchEndpointKey]time.Time)}

func IsStandaloneSearch(c *gin.Context) bool {
	return c != nil && c.Request != nil && c.Request.URL != nil && c.Request.URL.Path == "/v1/alpha/search"
}

func standaloneSearchCoolingDown(channel *model.Channel, modelName, group string) bool {
	key := searchEndpointKey{channel.Id, schedulerCredentialFingerprint(channel), modelName, group}
	searchEndpointHealth.Lock()
	defer searchEndpointHealth.Unlock()
	until := searchEndpointHealth.until[key]
	if !time.Now().Before(until) {
		delete(searchEndpointHealth.until, key)
		return false
	}
	return true
}

func observeStandaloneSearch(c *gin.Context, channelID int, modelName, group string, apiErr *types.NewAPIError) {
	channel, err := model.CacheGetChannel(channelID)
	if err != nil || channel == nil {
		return
	}
	state := schedulerRequest(c)
	if state.lease != nil && state.lease.Identity != schedulerCredentialFingerprint(channel) {
		return
	}
	duration := time.Duration(0)
	if apiErr != nil && !types.IsSkipRetryError(apiErr) {
		switch apiErr.StatusCode {
		case http.StatusUnauthorized, http.StatusForbidden, http.StatusNotFound, http.StatusMethodNotAllowed:
			duration = 5 * time.Minute
		case http.StatusTooManyRequests, http.StatusRequestTimeout:
			duration = 30 * time.Second
		default:
			if apiErr.StatusCode >= 500 {
				duration = 30 * time.Second
			}
		}
	}
	key := searchEndpointKey{channelID, schedulerCredentialFingerprint(channel), modelName, group}
	now := time.Now()
	searchEndpointHealth.Lock()
	for existing, until := range searchEndpointHealth.until {
		if !now.Before(until) {
			delete(searchEndpointHealth.until, existing)
		}
	}
	if apiErr == nil {
		delete(searchEndpointHealth.until, key)
	} else if duration > 0 && len(searchEndpointHealth.until) < 4096 {
		searchEndpointHealth.until[key] = now.Add(duration)
	}
	searchEndpointHealth.Unlock()
	reason := "search_endpoint_healthy"
	if apiErr != nil {
		reason = "search_request_rejected"
		if duration > 0 {
			reason = "search_endpoint_cooldown"
		}
	}
	RequestPolicy(c).AddEvent(PolicyEvent{ChannelID: channelID, Model: modelName, Group: group, Decision: PolicyDecision{Action: "search_health", Reason: reason, Source: "scheduler"}})
}
