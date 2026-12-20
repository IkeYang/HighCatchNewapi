package model

import (
	"os"
	"testing"

	"github.com/glebarez/sqlite"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"gorm.io/driver/mysql"
	"gorm.io/driver/postgres"
	"gorm.io/gorm"
	"gorm.io/gorm/schema"
)

// Eligibility must use the connection's dialect before global initialization.
func TestChannelEligibilityDatabaseMatrix(t *testing.T) {
	for _, dialect := range []string{"sqlite", "mysql", "postgres"} {
		t.Run(dialect, func(t *testing.T) {
			var driver gorm.Dialector
			switch dialect {
			case "sqlite":
				driver = sqlite.Open(":memory:")
			case "mysql":
				if os.Getenv("TEST_MYSQL_DSN") == "" {
					t.Skip("TEST_MYSQL_DSN not configured")
				}
				driver = mysql.Open(os.Getenv("TEST_MYSQL_DSN"))
			case "postgres":
				if os.Getenv("TEST_POSTGRES_DSN") == "" {
					t.Skip("TEST_POSTGRES_DSN not configured")
				}
				driver = postgres.Open(os.Getenv("TEST_POSTGRES_DSN"))
			}
			db, err := gorm.Open(driver, &gorm.Config{NamingStrategy: schema.NamingStrategy{TablePrefix: "env_eligibility_test_"}})
			require.NoError(t, err)
			sqlDB, err := db.DB()
			require.NoError(t, err)
			sqlDB.SetMaxOpenConns(1)
			previousDB, previousGroupCol := DB, commonGroupCol
			DB, commonGroupCol = db, ""
			t.Cleanup(func() {
				assert.NoError(t, db.Migrator().DropTable(&Ability{}))
				DB, commonGroupCol = previousDB, previousGroupCol
				assert.NoError(t, sqlDB.Close())
			})
			require.NoError(t, db.AutoMigrate(&Ability{}))
			query := "SELECT version()"
			if dialect == "sqlite" {
				query = "SELECT sqlite_version()"
			}
			var version string
			require.NoError(t, db.Raw(query).Scan(&version).Error)
			t.Logf("database=%s version=%s", dialect, version)
			require.NoError(t, db.Create(&Ability{Group: "default", Model: "eligibility-model", ChannelId: 1, Enabled: true}).Error)
			require.NoError(t, db.Create(&Ability{Group: "default", Model: "eligibility-model", ChannelId: 2, Enabled: false}).Error)
			assert.True(t, isChannelEnabledForGroupModelDB("default", "eligibility-model", 1))
			assert.False(t, isChannelEnabledForGroupModelDB("default", "eligibility-model", 2))
			assert.False(t, isChannelEnabledForGroupModelDB("other", "eligibility-model", 1))
			assert.False(t, isChannelEnabledForGroupModelDB("default", "other-model", 1))
			assert.False(t, isChannelEnabledForGroupModelDB("default", "eligibility-model", 99))
		})
	}
}
