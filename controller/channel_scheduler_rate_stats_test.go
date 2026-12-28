package controller

import (
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"testing"

	"github.com/QuantumNous/new-api/model"
	"github.com/gin-gonic/gin"
	"github.com/glebarez/sqlite"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"gorm.io/driver/mysql"
	"gorm.io/driver/postgres"
	"gorm.io/gorm"
	"gorm.io/gorm/schema"
)

func TestSchedulerRateStatsDatabaseMatrix(t *testing.T) {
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
			db, err := gorm.Open(driver, &gorm.Config{NamingStrategy: schema.NamingStrategy{TablePrefix: "account_rate_test_"}})
			require.NoError(t, err)
			sqlDB, err := db.DB()
			require.NoError(t, err)
			sqlDB.SetMaxOpenConns(1)
			t.Cleanup(func() {
				assert.NoError(t, db.Migrator().DropTable(&model.QuotaData{}))
				assert.NoError(t, sqlDB.Close())
			})
			require.NoError(t, db.AutoMigrate(&model.QuotaData{}))
			previousDB, previousLogDB := model.DB, model.LOG_DB
			model.DB = db
			model.LOG_DB = nil
			previousCache := model.CacheQuotaData
			model.CacheQuotaData = map[string]*model.QuotaData{}
			t.Cleanup(func() { model.DB = previousDB; model.LOG_DB = previousLogDB; model.CacheQuotaData = previousCache })
			// No logs table and a nil LOG_DB prevent accidental log scanning.
			data := []model.QuotaData{
				{Id: 1, ChannelID: 1, CreatedAt: 3600, TokenUsed: 1000000, Count: 2},
				{Id: 2, ChannelID: 2, CreatedAt: 3600, TokenUsed: 2500000, Count: 3},
				{Id: 3, ChannelID: 9, CreatedAt: 3600, TokenUsed: 100, Count: 1},
				{Id: 4, ChannelID: 1, CreatedAt: 7200, TokenUsed: 999999, Count: 10},
			}
			require.NoError(t, db.Create(&data).Error)
			model.CacheQuotaData["pending"] = &model.QuotaData{ChannelID: 2, CreatedAt: 3600, TokenUsed: 500000, Count: 1}
			a, b := 0.05, 0.09
			rates := map[int]model.SchedulerAccountRate{1: {Name: "A", Rate: &a}, 2: {Name: "B", Rate: &b}}
			stats, err := model.GetSchedulerRateStats(context.Background(), 3600, 7200, rates)
			require.NoError(t, err)
			require.NotNil(t, stats.AverageRate)
			assert.InDelta(t, 0.08, *stats.AverageRate, 1e-12)
			assert.Equal(t, int64(4000000), stats.RatedTokens)
			assert.Equal(t, int64(4000100), stats.Tokens)
			assert.Equal(t, int64(100), stats.UnknownTokens)
			assert.Equal(t, int64(7), stats.Requests)
			require.Len(t, stats.Accounts, 3)
			assert.Equal(t, int64(3000000), stats.Accounts[1].Tokens)
			assert.Nil(t, stats.Accounts[2].Rate)
			rounded, err := model.GetSchedulerRateStats(context.Background(), 3601, 7199, rates)
			require.NoError(t, err)
			assert.Equal(t, int64(3600), rounded.Start)
			assert.Equal(t, int64(7200), rounded.End)
			assert.Equal(t, stats.Tokens, rounded.Tokens)
			zero := 0.0
			rates[1] = model.SchedulerAccountRate{Name: "Free", Rate: &zero}
			free, err := model.GetSchedulerRateStats(context.Background(), 3600, 7200, rates)
			require.NoError(t, err)
			assert.InDelta(t, 0.0675, *free.AverageRate, 1e-12)
			empty, err := model.GetSchedulerRateStats(context.Background(), 10800, 14400, rates)
			require.NoError(t, err)
			assert.Nil(t, empty.AverageRate)
			assert.Empty(t, empty.Accounts)
			ctx, cancel := context.WithCancel(context.Background())
			cancel()
			_, err = model.GetSchedulerRateStats(ctx, 3600, 7200, rates)
			require.Error(t, err)
			_, err = model.GetSchedulerRateStats(context.Background(), 7200, 3600, rates)
			require.Error(t, err)
		})
	}
}

func TestPoolReportAdmission(t *testing.T) {
	slot := make(chan struct{}, 1)
	call := func(work func(context.Context) (any, error)) *httptest.ResponseRecorder {
		w := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(w)
		c.Request = httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/summary", nil)
		runPoolReport(c, slot, work)
		return w
	}
	first := call(func(ctx context.Context) (any, error) {
		_, ok := ctx.Deadline()
		require.True(t, ok)
		busy := call(func(context.Context) (any, error) {
			t.Fatal("a busy report must never queue or enter the loader")
			return nil, nil
		})
		require.Equal(t, http.StatusTooManyRequests, busy.Code)
		require.Equal(t, "1", busy.Header().Get("Retry-After"))
		return nil, context.Canceled
	})
	require.NotEqual(t, http.StatusOK, first.Code)
	next := call(func(context.Context) (any, error) { return "ready", nil })
	require.Equal(t, http.StatusOK, next.Code)
}
