package model

import (
	"os"
	"testing"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/constant"
	"github.com/glebarez/sqlite"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"gorm.io/driver/mysql"
	"gorm.io/driver/postgres"
	"gorm.io/gorm"
	"gorm.io/gorm/schema"
)

func TestFormalChannelPoolMembershipDatabaseMatrix(t *testing.T) {
	for _, dialect := range []string{"sqlite", "mysql", "postgres"} {
		t.Run(dialect, func(t *testing.T) {
			var driver gorm.Dialector
			switch dialect {
			case "sqlite":
				driver = sqlite.Open(":memory:")
			case "mysql":
				dsn := os.Getenv("TEST_MYSQL_DSN")
				if dsn == "" {
					t.Skip("TEST_MYSQL_DSN not configured")
				}
				driver = mysql.Open(dsn)
			case "postgres":
				dsn := os.Getenv("TEST_POSTGRES_DSN")
				if dsn == "" {
					t.Skip("TEST_POSTGRES_DSN not configured")
				}
				driver = postgres.Open(dsn)
			}
			db, err := gorm.Open(driver, &gorm.Config{NamingStrategy: schema.NamingStrategy{TablePrefix: "formal_pool_test_"}})
			require.NoError(t, err)
			sqlDB, err := db.DB()
			require.NoError(t, err)
			sqlDB.SetMaxOpenConns(1)
			previousDB, previousType := DB, common.MainDatabaseType()
			DB = db
			common.SetMainDatabaseType(common.DatabaseType(dialect))
			initCol()
			t.Cleanup(func() {
				require.NoError(t, db.Migrator().DropTable(&Channel{}))
				DB = previousDB
				common.SetMainDatabaseType(previousType)
				initCol()
				require.NoError(t, sqlDB.Close())
			})
			require.NoError(t, db.AutoMigrate(&Channel{}))
			rows := []Channel{
				{Name: "available", Key: "test-1", Type: 1, Status: common.ChannelStatusEnabled, Models: "shared-model", Group: "default", Tag: common.GetPointer("shared")},
				{Name: "manual-hold", Key: "test-2", Type: 1, Status: common.ChannelStatusManuallyDisabled, Models: "shared-model", Group: "default", Tag: common.GetPointer("shared")},
				{Name: "auto-hold", Key: "test-3", Type: 2, Status: common.ChannelStatusAutoDisabled, Models: "shared-model", Group: "default", Tag: common.GetPointer("backup")},
				{Name: "quarantine-only", Key: "test-4", Type: 9, Status: common.ChannelStatusQuarantined, Models: "shared-model", Group: "default", Tag: common.GetPointer("isolated-tag")},
			}
			require.NoError(t, db.Create(&rows).Error)
			count, err := CountAllChannels()
			require.NoError(t, err)
			assert.EqualValues(t, 3, count, "formal counts exclude quarantined accounts but retain ordinary disabled accounts")
			var page []*Channel
			require.NoError(t, db.Model(&Channel{}).Scopes(FormalChannelPool).Order("id DESC").Limit(2).Offset(1).Find(&page).Error)
			require.Len(t, page, 2)
			assert.Equal(t, rows[1].Id, page[0].Id)
			assert.Equal(t, rows[0].Id, page[1].Id, "filter membership before pagination")
			found, err := SearchChannels("", "default", "shared-model", false)
			require.NoError(t, err)
			assert.Len(t, found, 3)
			found, err = SearchChannels("quarantine-only", "default", "", false)
			require.NoError(t, err)
			assert.Empty(t, found)
			tags, err := SearchTags("quarantine-only", "default", "", false)
			require.NoError(t, err)
			assert.Empty(t, tags)
			tags, err = GetPaginatedTags(0, 20)
			require.NoError(t, err)
			assert.Len(t, tags, 2)
			tagCount, err := CountAllTags()
			require.NoError(t, err)
			assert.EqualValues(t, 2, tagCount)
			tagChannels, err := GetChannelsByTag("isolated-tag", false, false)
			require.NoError(t, err)
			assert.Empty(t, tagChannels)
			typeCount, err := CountChannelsByType(9)
			require.NoError(t, err)
			assert.Zero(t, typeCount)
			types, err := CountChannelsGroupByType()
			require.NoError(t, err)
			assert.Equal(t, map[int64]int64{1: 2, 2: 1}, types)
			order, err := GetChannelPriorityOrder()
			require.NoError(t, err)
			assert.Len(t, order.Items, 3)
			_, err = ReorderChannelPriority(ChannelPriorityMove{Revision: order.Revision, ID: rows[3].Id, TargetID: rows[0].Id, Position: "before", Preview: true})
			assert.ErrorIs(t, err, ErrChannelPriorityInvalid)
			all, err := GetAllChannels(0, -1, true, true)
			require.NoError(t, err)
			assert.Len(t, all, 4, "internal scheduler and lifecycle reads still retain the quarantined row")
			require.NoError(t, db.Model(&Channel{}).Where("id = ?", rows[3].Id).Update("status", common.ChannelStatusEnabled).Error)
			count, err = CountAllChannels()
			require.NoError(t, err)
			assert.EqualValues(t, 4, count, "restoring membership reuses the original account")
			found, err = SearchChannels("quarantine-only", "default", "", false)
			require.NoError(t, err)
			require.Len(t, found, 1)
			assert.Equal(t, rows[3].Id, found[0].Id)
		})
	}
}

func setupChannelStatusTest(t *testing.T) {
	t.Helper()
	truncateTables(t)
	require.NoError(t, DB.Exec("DELETE FROM abilities").Error)
	require.NoError(t, DB.Exec("DELETE FROM channels").Error)

	memoryCacheEnabled := common.MemoryCacheEnabled
	common.MemoryCacheEnabled = false
	t.Cleanup(func() {
		common.MemoryCacheEnabled = memoryCacheEnabled
	})
}

func TestQuarantinedChannelCannotBeEnabledByManualBatchOrTagOperations(t *testing.T) {
	setupChannelStatusTest(t)
	channel := Channel{Name: "quarantined", Key: "test-key", Status: common.ChannelStatusQuarantined, Models: "gpt-6-astra", Group: "default", Tag: common.GetPointer("shared")}
	require.NoError(t, channel.Insert())
	SetChannelQuarantined(channel.Id, true)
	t.Cleanup(func() { SetChannelQuarantined(channel.Id, false) })
	assert.False(t, UpdateChannelStatus(channel.Id, "", common.ChannelStatusEnabled, "manual operation"))
	require.NoError(t, EnableChannelByTag("shared"))
	require.NoError(t, DisableChannelByTag("shared"))
	require.NoError(t, EnableChannelByTag("shared"))
	require.NoError(t, UpdateAbilityStatus(channel.Id, true))
	require.NoError(t, UpdateAbilityStatusByTag("shared", true))
	stored, err := GetChannelById(channel.Id, true)
	require.NoError(t, err)
	assert.Equal(t, common.ChannelStatusQuarantined, stored.Status)
	var enabled int64
	require.NoError(t, DB.Model(&Ability{}).Where("channel_id = ? AND enabled = ?", channel.Id, true).Count(&enabled).Error)
	assert.Zero(t, enabled)
	stale := *stored
	stale.Status = common.ChannelStatusEnabled
	assert.Error(t, stale.Save())
	assert.Error(t, stale.Update())
	require.NoError(t, EditChannelByTag("shared", nil, nil, common.GetPointer("unreviewed-model"), nil, nil, nil, nil, nil))
	stored, err = GetChannelById(channel.Id, true)
	require.NoError(t, err)
	assert.Equal(t, "gpt-6-astra", stored.Models)
}

func TestUpdateChannelStatusPersistsMultiKeyState(t *testing.T) {
	setupChannelStatusTest(t)

	channel := Channel{
		Name:   "multi-key-status",
		Key:    "key-a\nkey-b",
		Status: common.ChannelStatusEnabled,
		ChannelInfo: ChannelInfo{
			IsMultiKey:           true,
			MultiKeySize:         2,
			MultiKeyMode:         constant.MultiKeyModePolling,
			MultiKeyPollingIndex: 1,
		},
	}
	require.NoError(t, DB.Create(&channel).Error)

	changed := UpdateChannelStatus(channel.Id, "key-a", common.ChannelStatusAutoDisabled, "provider rejected key")
	require.True(t, changed)

	var stored Channel
	require.NoError(t, DB.First(&stored, channel.Id).Error)
	assert.Equal(t, common.ChannelStatusEnabled, stored.Status)
	assert.Equal(t, common.ChannelStatusAutoDisabled, stored.ChannelInfo.MultiKeyStatusList[0])
	assert.Equal(t, "provider rejected key", stored.ChannelInfo.MultiKeyDisabledReason[0])
	assert.NotZero(t, stored.ChannelInfo.MultiKeyDisabledTime[0])
	assert.Equal(t, 1, stored.ChannelInfo.MultiKeyPollingIndex)
}

func TestSaveStatusStateFromSingleKeySnapshotPreservesUnownedColumns(t *testing.T) {
	setupChannelStatusTest(t)

	channel := Channel{
		Name:        "single-key-status",
		Key:         "original-key",
		Status:      common.ChannelStatusEnabled,
		Models:      "original-model",
		Group:       "default",
		UsedQuota:   100,
		ChannelInfo: ChannelInfo{},
	}
	require.NoError(t, DB.Create(&channel).Error)

	stale, err := GetChannelById(channel.Id, true)
	require.NoError(t, err)

	concurrentChannelInfo := ChannelInfo{
		IsMultiKey:           true,
		MultiKeySize:         2,
		MultiKeyMode:         constant.MultiKeyModePolling,
		MultiKeyPollingIndex: 1,
	}
	require.NoError(t, DB.Model(&Channel{}).Where("id = ?", channel.Id).Updates(map[string]any{
		"key":          "rotated-key",
		"used_quota":   gorm.Expr("used_quota + ?", 250),
		"models":       "concurrent-model",
		"channel_info": concurrentChannelInfo,
	}).Error)

	stale.Status = common.ChannelStatusManuallyDisabled
	stale.SetOtherInfo(map[string]any{
		"status_reason": "manual operation",
		"status_time":   int64(1234),
	})
	require.NoError(t, stale.saveStatusState())

	var stored Channel
	require.NoError(t, DB.First(&stored, channel.Id).Error)
	assert.Equal(t, common.ChannelStatusManuallyDisabled, stored.Status)
	assert.Equal(t, "rotated-key", stored.Key)
	assert.Equal(t, int64(350), stored.UsedQuota)
	assert.Equal(t, "concurrent-model", stored.Models)
	assert.Equal(t, concurrentChannelInfo, stored.ChannelInfo)

	otherInfo := stored.GetOtherInfo()
	assert.Equal(t, "manual operation", otherInfo["status_reason"])
	assert.Equal(t, float64(1234), otherInfo["status_time"])
}
