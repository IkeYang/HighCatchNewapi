package model

import (
	"context"
	"errors"
	"math"
	"slices"

	"github.com/QuantumNous/new-api/common"
)

type SchedulerAccountRate struct {
	Name string
	Rate *float64
}

type SchedulerAccountUsage struct {
	ChannelID int      `json:"channel_id"`
	Name      string   `json:"name"`
	Rate      *float64 `json:"rate"`
	Tokens    int64    `json:"tokens"`
	Requests  int64    `json:"requests"`
}

type SchedulerRateStats struct {
	Start             int64                   `json:"start"`
	End               int64                   `json:"end"`
	Requests          int64                   `json:"requests"`
	Tokens            int64                   `json:"tokens"`
	RatedTokens       int64                   `json:"rated_tokens"`
	UnknownTokens     int64                   `json:"unknown_tokens"`
	AverageRate       *float64                `json:"average_rate"`
	Accounts          []SchedulerAccountUsage `json:"accounts"`
	DataExportEnabled bool                    `json:"data_export_enabled"`
}

// Account consumption is already aggregated by hour. Reading that small table
// and the unflushed dashboard cache avoids querying consumption logs entirely.
// A cache flush holds the same lock, so values cannot be counted twice.
func GetSchedulerRateStats(ctx context.Context, start, end int64, rates map[int]SchedulerAccountRate) (SchedulerRateStats, error) {
	result := SchedulerRateStats{Accounts: []SchedulerAccountUsage{}, DataExportEnabled: common.DataExportEnabled}
	if start < 0 || end <= start || end > 253402300799 {
		return result, errors.New("invalid statistics time range")
	}
	result.Start = start / 3600 * 3600
	result.End = (end + 3599) / 3600 * 3600
	var consumed []struct {
		ChannelID int
		Tokens    int64
		Requests  int64
	}
	CacheQuotaDataLock.Lock()
	err := DB.WithContext(ctx).Model(&QuotaData{}).
		Select("channel_id, SUM(token_used) AS tokens, SUM(count) AS requests").
		Where("created_at >= ? AND created_at < ?", result.Start, result.End).
		Group("channel_id").Scan(&consumed).Error
	pending := make(map[int]SchedulerAccountUsage)
	if err == nil {
		for _, usage := range CacheQuotaData {
			if usage.CreatedAt < result.Start || usage.CreatedAt >= result.End {
				continue
			}
			value := pending[usage.ChannelID]
			value.ChannelID = usage.ChannelID
			value.Tokens += int64(usage.TokenUsed)
			value.Requests += int64(usage.Count)
			pending[usage.ChannelID] = value
		}
	}
	CacheQuotaDataLock.Unlock()
	if err != nil {
		return SchedulerRateStats{}, err
	}
	for _, usage := range consumed {
		value := pending[usage.ChannelID]
		value.ChannelID = usage.ChannelID
		value.Tokens += usage.Tokens
		value.Requests += usage.Requests
		pending[usage.ChannelID] = value
	}
	average := 0.0
	for id, usage := range pending {
		if usage.Tokens < 0 || usage.Requests < 0 || usage.Tokens > common.MaxWalletQuota-result.Tokens {
			return SchedulerRateStats{}, errors.New("invalid account consumption")
		}
		account := rates[id]
		usage.Name = account.Name
		if account.Rate != nil && *account.Rate >= 0 && !math.IsNaN(*account.Rate) && !math.IsInf(*account.Rate, 0) {
			rate := *account.Rate
			usage.Rate = &rate
			result.RatedTokens += usage.Tokens
			if usage.Tokens > 0 {
				average += (rate - average) * (float64(usage.Tokens) / float64(result.RatedTokens))
			}
		} else {
			result.UnknownTokens += usage.Tokens
		}
		result.Requests += usage.Requests
		result.Tokens += usage.Tokens
		result.Accounts = append(result.Accounts, usage)
	}
	if result.RatedTokens > 0 {
		result.AverageRate = &average
	}
	slices.SortFunc(result.Accounts, func(a, b SchedulerAccountUsage) int { return a.ChannelID - b.ChannelID })
	if err := ctx.Err(); err != nil {
		return SchedulerRateStats{}, err
	}
	return result, nil
}
