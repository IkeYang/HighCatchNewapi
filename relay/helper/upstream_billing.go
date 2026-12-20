package helper

import (
	"os"
	"sync"
	"time"

	"github.com/QuantumNous/new-api/common"
	relaycommon "github.com/QuantumNous/new-api/relay/common"
	hosttypes "github.com/QuantumNous/new-api/types"
)

const upstreamBillingSnapshotPath = "/var/lib/new-api/upstream-billing.json"

type upstreamBillingChannel struct {
	ChannelID  int    `json:"channel_id"`
	Status     string `json:"status"`
	FreshUntil int64  `json:"fresh_until"`
	Billing    struct {
		EffectiveRateMultiplier *float64 `json:"effective_rate_multiplier"`
	} `json:"billing"`
}

type upstreamBillingSnapshot struct {
	GeneratedAt int64                    `json:"generated_at"`
	Channels    []upstreamBillingChannel `json:"channels"`
}

var upstreamBillingCache struct {
	sync.Mutex
	loadedAt  time.Time
	modTime   time.Time
	path      string
	byChannel map[int]float64
}

// ApplyUpstreamBillingMultiplier applies a fresh, successful channel snapshot
// to this request's group ratio. Missing or stale snapshots leave billing as-is.
func ApplyUpstreamBillingMultiplier(info *relaycommon.RelayInfo, ratio hosttypes.GroupRatioInfo) hosttypes.GroupRatioInfo {
	if info == nil || info.GetChannelID() <= 0 {
		return ratio
	}
	multiplier, ok := upstreamBillingMultiplier(info.GetChannelID())
	if ok {
		ratio.GroupRatio *= multiplier
	}
	return ratio
}

func upstreamBillingMultiplier(channelID int) (float64, bool) {
	upstreamBillingCache.Lock()
	defer upstreamBillingCache.Unlock()
	path := os.Getenv("UPSTREAM_BILLING_SNAPSHOT")
	if path == "" {
		path = upstreamBillingSnapshotPath
	}
	stat, err := os.Stat(path)
	if err != nil {
		return 0, false
	}
	if upstreamBillingCache.path == path && time.Since(upstreamBillingCache.loadedAt) < 30*time.Second && stat.ModTime().Equal(upstreamBillingCache.modTime) {
		value, ok := upstreamBillingCache.byChannel[channelID]
		return value, ok
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return 0, false
	}
	var snapshot upstreamBillingSnapshot
	if common.Unmarshal(data, &snapshot) != nil {
		return 0, false
	}
	values := make(map[int]float64)
	now := time.Now().Unix()
	for _, item := range snapshot.Channels {
		value := item.Billing.EffectiveRateMultiplier
		if item.Status != "ok" || value == nil || *value <= 0 || *value > 100 || item.FreshUntil < now {
			continue
		}
		values[item.ChannelID] = *value
	}
	upstreamBillingCache.byChannel = values
	upstreamBillingCache.loadedAt = time.Now()
	upstreamBillingCache.modTime = stat.ModTime()
	upstreamBillingCache.path = path
	value, ok := values[channelID]
	return value, ok
}
