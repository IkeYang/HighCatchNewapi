package model

import (
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

type PoolMinute struct {
	Scope        string `gorm:"primaryKey;size:64"`
	PoolID       string `gorm:"size:1;not null;index:idx_pool_minute,priority:1"`
	Model        string `gorm:"size:128;not null;index:idx_pool_minute,priority:2"`
	Actual       string `gorm:"size:128"`
	ChannelID    int    `gorm:"index"`
	Revision     string `gorm:"size:40"`
	Minute       int64  `gorm:"index:idx_pool_minute,priority:3;index"`
	Attempts     int64
	Placements   int64
	Requests     int64
	Deliveries   int64
	TrustedUsage int64
	InputTokens  int64
	CachedTokens int64
}

type PoolMinuteDelta struct {
	Scope, Pool, Model, Actual, Revision string
	Channel                              int
	Minute                               int64
	Dispatch, First, Final, Delivered    bool
	Input, Cached                        int64
}

func AddPoolMinute(tx *gorm.DB, d PoolMinuteDelta) error {
	if !d.Dispatch && !d.Final {
		return nil
	}
	m := PoolMinute{Scope: d.Scope, PoolID: d.Pool, Model: d.Model, Actual: d.Actual, Revision: d.Revision, ChannelID: d.Channel, Minute: d.Minute}
	if d.Dispatch {
		m.Attempts = 1
	}
	if d.First {
		m.Placements = 1
	}
	if d.Final {
		m.Requests = 1
	}
	if d.Delivered {
		m.Deliveries = 1
		if d.Input > 0 && d.Cached >= 0 && d.Cached <= d.Input {
			m.TrustedUsage = 1
			m.InputTokens = d.Input
			m.CachedTokens = d.Cached
		}
	}
	if err := tx.Clauses(clause.OnConflict{DoNothing: true}).Create(&PoolMinute{Scope: d.Scope, PoolID: d.Pool, Model: d.Model, Actual: d.Actual, Revision: d.Revision, ChannelID: d.Channel, Minute: d.Minute}).Error; err != nil {
		return err
	}
	return tx.Model(&PoolMinute{}).Where("scope = ?", d.Scope).Updates(map[string]any{
		"attempts": gorm.Expr("attempts + ?", m.Attempts), "placements": gorm.Expr("placements + ?", m.Placements),
		"requests": gorm.Expr("requests + ?", m.Requests), "deliveries": gorm.Expr("deliveries + ?", m.Deliveries),
		"trusted_usage": gorm.Expr("trusted_usage + ?", m.TrustedUsage), "input_tokens": gorm.Expr("input_tokens + ?", m.InputTokens),
		"cached_tokens": gorm.Expr("cached_tokens + ?", m.CachedTokens),
	}).Error
}
