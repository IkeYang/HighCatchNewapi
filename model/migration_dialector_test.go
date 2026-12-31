package model

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/QuantumNous/new-api/common"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

func TestSQLiteConnectionPolicy(t *testing.T) {
	previousPath := common.SQLitePath
	t.Cleanup(func() { common.SQLitePath = previousPath })
	t.Setenv("SQLITE_MAX_OPEN_CONNS", "")
	t.Setenv("SQLITE_BUSY_TIMEOUT_MS", "")
	t.Setenv("SQL_MAX_OPEN_CONNS", "1000")
	t.Setenv("SQL_MAX_IDLE_CONNS", "100")
	t.Setenv("SQL_MAX_LIFETIME", "1")
	t.Setenv("SQLITE_POLICY_TEST_DSN", "local")

	t.Run("serialize_read_modify_write_without_replaying_transactions", func(t *testing.T) {
		common.SQLitePath = filepath.Join(t.TempDir(), "queue.db")
		db, kind, err := chooseDB("SQLITE_POLICY_TEST_DSN", false)
		require.NoError(t, err)
		require.Equal(t, common.DatabaseTypeSQLite, kind)
		pool, err := db.DB()
		require.NoError(t, err)
		t.Cleanup(func() { assert.NoError(t, pool.Close()) })
		assert.Equal(t, 1, pool.Stats().MaxOpenConnections)
		require.NoError(t, db.Exec("CREATE TABLE connection_policy_counter (id INTEGER PRIMARY KEY, value INTEGER NOT NULL)").Error)
		require.NoError(t, db.Exec("INSERT INTO connection_policy_counter VALUES (1, 0)").Error)
		start := make(chan struct{})
		results := make(chan error, 16)
		var workers sync.WaitGroup
		for range 16 {
			workers.Go(func() {
				<-start
				ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
				defer cancel()
				results <- db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
					var value int
					if err := tx.Raw("SELECT value FROM connection_policy_counter WHERE id = 1").Scan(&value).Error; err != nil {
						return err
					}
					return tx.Exec("UPDATE connection_policy_counter SET value = ? WHERE id = 1", value+1).Error
				})
			})
		}
		close(start)
		workers.Wait()
		close(results)
		for err := range results {
			require.NoError(t, err)
		}
		var value int
		require.NoError(t, db.Raw("SELECT value FROM connection_policy_counter WHERE id = 1").Scan(&value).Error)
		assert.Equal(t, 16, value)
		// A cancelled request waiting for the single connection must not mutate.
		held, err := pool.Conn(context.Background())
		require.NoError(t, err)
		ctx, cancel := context.WithTimeout(context.Background(), 20*time.Millisecond)
		defer cancel()
		err = db.WithContext(ctx).Exec("UPDATE connection_policy_counter SET value = value + 1 WHERE id = 1").Error
		assert.ErrorIs(t, err, context.DeadlineExceeded)
		require.NoError(t, held.Close())
		require.NoError(t, db.Raw("SELECT value FROM connection_policy_counter WHERE id = 1").Scan(&value).Error)
		assert.Equal(t, 16, value)
	})

	t.Run("fixed_gateway_logout_during_scheduler_write", func(t *testing.T) {
		t.Setenv("HC_V7_REQUIRE_ACTIVE", "true")
		t.Setenv("SQLITE_MAX_OPEN_CONNS", "5")
		t.Setenv("SQLITE_BUSY_TIMEOUT_MS", "35")
		common.SQLitePath = filepath.Join(t.TempDir(), "gateway.db") + "?_pragma=journal_mode(WAL)&_pragma=synchronous(NORMAL)"
		db, err := openSQLiteDatabase()
		require.NoError(t, err)
		pool, err := db.DB()
		require.NoError(t, err)
		previous := DB
		DB = db
		t.Cleanup(func() {
			DB = previous
			assert.NoError(t, pool.Close())
		})
		setupUserSessionTest(t)
		createUserSessionTestUser(t, 105, 1)
		session := newTestUserSession("gateway-browser", 105, time.Now().Unix())
		require.NoError(t, CreateUserSession(session))
		require.NoError(t, db.AutoMigrate(&PoolLease{}))
		require.NoError(t, db.Create(&PoolLease{Scope: "primary"}).Error)
		write := func() error {
			return db.Model(&PoolLease{}).Where("scope = ?", "primary").UpdateColumn("epoch", gorm.Expr("epoch + 1")).Error
		}

		// The scheduler can still renew its lease with a WAL reader open.
		require.NoError(t, db.Transaction(func(tx *gorm.DB) error {
			var row PoolLease
			if err := tx.First(&row).Error; err != nil {
				return err
			}
			return write()
		}, &sql.TxOptions{ReadOnly: true}))

		// Interleave a different writer after checking the session, exactly
		// where a deferred SQLite transaction would lose its WAL snapshot.
		observed := false
		var interleaved error
		require.NoError(t, db.Callback().Query().After("gorm:query").Register("test:overlap_logout", func(tx *gorm.DB) {
			if _, ok := tx.Statement.Dest.(*UserSession); ok && !observed {
				observed = true
				interleaved = write()
			}
		}))
		revoked, err := RevokeUserSessionByRefreshHash(session.SID, session.RefreshHash, "logout")
		require.True(t, observed)
		require.NoError(t, err)
		require.True(t, revoked)
		assert.ErrorContains(t, interleaved, "locked")
		_, err = GetUserSessionCached(session.SID)
		assert.ErrorIs(t, err, ErrUserSessionInactive)
		require.NoError(t, write())
		var lease PoolLease
		require.NoError(t, db.First(&lease).Error)
		assert.EqualValues(t, 2, lease.Epoch)
	})

	t.Run("busy_timeout_on_every_connection_and_reopen", func(t *testing.T) {
		t.Setenv("SQLITE_MAX_OPEN_CONNS", "2")
		t.Setenv("SQLITE_BUSY_TIMEOUT_MS", "40")
		common.SQLitePath = filepath.Join(t.TempDir(), "busy.db") + "?_pragma=foreign_keys(1)"
		db, _, err := chooseDB("SQLITE_POLICY_TEST_DSN", true)
		require.NoError(t, err)
		pool, err := db.DB()
		require.NoError(t, err)
		t.Cleanup(func() { assert.NoError(t, pool.Close()) })
		for range 2 {
			first, err := pool.Conn(context.Background())
			require.NoError(t, err)
			second, err := pool.Conn(context.Background())
			require.NoError(t, err)
			for _, conn := range []*sql.Conn{first, second} {
				var timeout, foreignKeys int
				var mode string
				require.NoError(t, conn.QueryRowContext(context.Background(), "PRAGMA busy_timeout").Scan(&timeout))
				require.NoError(t, conn.QueryRowContext(context.Background(), "PRAGMA foreign_keys").Scan(&foreignKeys))
				require.NoError(t, conn.QueryRowContext(context.Background(), "PRAGMA journal_mode").Scan(&mode))
				assert.Equal(t, 40, timeout)
				assert.Equal(t, 1, foreignKeys)
				assert.Equal(t, "delete", mode)
			}
			require.NoError(t, first.Close())
			require.NoError(t, second.Close())
			pool.SetMaxIdleConns(0)
			pool.SetMaxIdleConns(2)
		}
		require.NoError(t, db.Exec("CREATE TABLE connection_policy_locked (id INTEGER PRIMARY KEY)").Error)
		owner, err := pool.Begin()
		require.NoError(t, err)
		t.Cleanup(func() { _ = owner.Rollback() })
		_, err = owner.Exec("INSERT INTO connection_policy_locked VALUES (1)")
		require.NoError(t, err)
		err = db.Exec("INSERT INTO connection_policy_locked VALUES (2)").Error
		require.Error(t, err, "an external writer must remain a bounded failure, not an automatic transaction replay")
		assert.Contains(t, err.Error(), "locked")
		require.NoError(t, owner.Rollback())
		require.NoError(t, db.Exec("INSERT INTO connection_policy_locked VALUES (2)").Error)
		var count int
		require.NoError(t, db.Raw("SELECT count(*) FROM connection_policy_locked").Scan(&count).Error)
		assert.Equal(t, 1, count)
	})

	t.Run("invalid_sqlite_options_fail_before_open", func(t *testing.T) {
		common.SQLitePath = filepath.Join(t.TempDir(), "must-not-open.db")
		for _, option := range []struct{ name, value string }{
			{"SQLITE_MAX_OPEN_CONNS", "0"}, {"SQLITE_MAX_OPEN_CONNS", "9"},
			{"SQLITE_BUSY_TIMEOUT_MS", "-1"}, {"SQLITE_BUSY_TIMEOUT_MS", "60001"},
		} {
			t.Run(option.name+option.value, func(t *testing.T) {
				t.Setenv(option.name, option.value)
				_, _, err := chooseDB("SQLITE_POLICY_TEST_DSN", false)
				require.ErrorContains(t, err, option.name)
				_, err = os.Stat(common.SQLitePath)
				assert.True(t, errors.Is(err, os.ErrNotExist))
			})
		}
	})

	t.Run("preserve_explicit_dsn_busy_timeout", func(t *testing.T) {
		common.SQLitePath = filepath.Join(t.TempDir(), "explicit.db") + "?_pragma=busy_timeout(1234)"
		db, _, err := chooseDB("SQLITE_POLICY_TEST_DSN", false)
		require.NoError(t, err)
		pool, err := db.DB()
		require.NoError(t, err)
		t.Cleanup(func() { assert.NoError(t, pool.Close()) })
		var timeout int
		require.NoError(t, db.Raw("PRAGMA busy_timeout").Scan(&timeout).Error)
		assert.Equal(t, 1234, timeout)
	})
}

type MigrationIdentityFields struct {
	ID        int    `gorm:"primaryKey"`
	Name      string `gorm:"size:64;unique"`
	Reference string `gorm:"size:64;uniqueIndex"`
	Provider  string `gorm:"size:32;uniqueIndex:,composite:provider_subject"`
	Subject   string `gorm:"size:64;uniqueIndex:,composite:provider_subject"`
}

type migrationIdentityV1 struct {
	MigrationIdentityFields
	Digest string `gorm:"type:char(32)"`
}

type migrationIdentityV2 struct {
	MigrationIdentityFields
	Digest string `gorm:"type:char(64)"`
	Note   string `gorm:"size:128"`
}

type migrationConstraintV1 struct {
	ID   int    `gorm:"primaryKey"`
	Name string `gorm:"size:64"`
}

type migrationConstraintV2 struct {
	ID   int    `gorm:"primaryKey"`
	Name string `gorm:"size:64;unique"`
}

type migrationDecimalV1 struct {
	ID    int     `gorm:"primaryKey"`
	Price float64 `gorm:"type:decimal(10,6);default:0"`
}

type migrationDecimalV2 struct {
	ID    int     `gorm:"primaryKey"`
	Price float64 `gorm:"type:decimal(12,6);not null;default:0"`
}

type migrationDecimalV3 struct {
	ID    int     `gorm:"primaryKey"`
	Price float64 `gorm:"type:decimal(12,6);not null;default:1.25"`
}

func TestMigrationSchemaStability(t *testing.T) {
	for _, dialect := range []string{"sqlite", "mysql", "postgres"} {
		t.Run(dialect, func(t *testing.T) {
			var dsn string
			switch dialect {
			case "sqlite":
				dsn = "local"
				previousPath := common.SQLitePath
				common.SQLitePath = filepath.Join(t.TempDir(), "migration.db")
				t.Cleanup(func() { common.SQLitePath = previousPath })
			case "mysql":
				dsn = os.Getenv("TEST_MYSQL_DSN")
			case "postgres":
				dsn = os.Getenv("TEST_POSTGRES_DSN")
			}
			if dsn == "" {
				t.Skip("test database DSN is not configured")
			}
			t.Setenv("MIGRATION_TEST_DSN", dsn)
			db, _, err := chooseDB("MIGRATION_TEST_DSN", false)
			require.NoError(t, err)
			sqlDB, err := db.DB()
			require.NoError(t, err)
			t.Cleanup(func() { _ = sqlDB.Close() })
			recorder := &migrationSQLRecorder{}
			db = db.Session(&gorm.Session{Logger: recorder})

			t.Run("single_connection_transaction_atomicity", func(t *testing.T) {
				previousDB, previousLogDB := DB, LOG_DB
				previousMainType, previousLogType := common.MainDatabaseType(), common.LogDatabaseType()
				previousRedis := common.RedisEnabled
				common.RedisEnabled = false
				common.SetDatabaseTypes(common.DatabaseType(dialect), common.DatabaseType(dialect))
				initCol()
				ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
				defer cancel()
				DB, LOG_DB = db.WithContext(ctx), db.WithContext(ctx)
				sqlDB.SetMaxOpenConns(1)
				sqlDB.SetMaxIdleConns(1)
				models := []any{&User{}, &SubscriptionPlan{}, &UserSubscription{}, &SubscriptionOrder{}, &SubscriptionPreConsumeRecord{}, &TopUp{}, &Log{}, &Channel{}, &Ability{}}
				t.Cleanup(func() {
					_ = db.Callback().Update().Remove("test:reject_refund_record")
					_ = db.Callback().Create().Remove("test:reject_ability_write")
					assert.NoError(t, db.Migrator().DropTable(models...))
					DB, LOG_DB = previousDB, previousLogDB
					common.SetDatabaseTypes(previousMainType, previousLogType)
					common.RedisEnabled = previousRedis
					initCol()
				})
				require.NoError(t, DB.AutoMigrate(models...))
				require.NoError(t, DB.AutoMigrate(models...))
				user := User{Username: "single-connection-user", Status: common.UserStatusEnabled, Group: "default"}
				require.NoError(t, DB.Create(&user).Error)
				plan := SubscriptionPlan{Title: "single-connection-plan", DurationUnit: SubscriptionDurationMonth, DurationValue: 1, Enabled: true, TotalAmount: 100}
				require.NoError(t, DB.Create(&plan).Error)
				InvalidateSubscriptionPlanCache(plan.Id)
				order := SubscriptionOrder{UserId: user.Id, PlanId: plan.Id, TradeNo: "single-connection-order", PaymentProvider: PaymentProviderStripe, PaymentMethod: PaymentProviderStripe, Status: common.TopUpStatusPending}
				require.NoError(t, DB.Create(&order).Error)
				// An uncached plan and the database clock must use the transaction's connection.
				require.NoError(t, CompleteSubscriptionOrder(order.TradeNo, "", PaymentProviderStripe, ""))
				require.NoError(t, CompleteSubscriptionOrder(order.TradeNo, "", PaymentProviderStripe, ""))
				var sub UserSubscription
				require.NoError(t, DB.Where("user_id = ?", user.Id).First(&sub).Error)
				var count int64
				require.NoError(t, DB.Model(&UserSubscription{}).Where("user_id = ?", user.Id).Count(&count).Error)
				assert.EqualValues(t, 1, count)
				require.NoError(t, DB.Model(&TopUp{}).Where("trade_no = ?", order.TradeNo).Count(&count).Error)
				assert.EqualValues(t, 1, count)
				require.NoError(t, DB.Model(&sub).Update("amount_used", 50).Error)
				record := SubscriptionPreConsumeRecord{RequestId: "single-connection-refund", UserId: user.Id, UserSubscriptionId: sub.Id, PreConsumed: 30, Status: "consumed"}
				require.NoError(t, DB.Create(&record).Error)
				injected := errors.New("refund record persistence rejected")
				require.NoError(t, db.Callback().Update().Before("gorm:update").Register("test:reject_refund_record", func(tx *gorm.DB) {
					if tx.Statement.Schema != nil && tx.Statement.Schema.Name == "SubscriptionPreConsumeRecord" {
						tx.AddError(injected)
					}
				}))
				require.ErrorIs(t, RefundSubscriptionPreConsume(record.RequestId), injected)
				require.NoError(t, db.Callback().Update().Remove("test:reject_refund_record"))
				require.NoError(t, DB.First(&sub, sub.Id).Error)
				assert.EqualValues(t, 50, sub.AmountUsed, "failed record persistence must roll back the refund")
				require.NoError(t, DB.First(&record, record.Id).Error)
				assert.Equal(t, "consumed", record.Status)
				require.NoError(t, RefundSubscriptionPreConsume(record.RequestId))
				require.NoError(t, RefundSubscriptionPreConsume(record.RequestId))
				require.NoError(t, DB.First(&sub, sub.Id).Error)
				assert.EqualValues(t, 20, sub.AmountUsed, "duplicate refund must not deduct twice")
				require.NoError(t, DB.First(&record, record.Id).Error)
				assert.Equal(t, "refunded", record.Status)
				require.Error(t, PostConsumeUserSubscriptionDelta(sub.Id, 81))
				require.NoError(t, DB.First(&sub, sub.Id).Error)
				assert.EqualValues(t, 20, sub.AmountUsed)
				channel := Channel{Name: "single-connection-channel", Status: common.ChannelStatusEnabled, Models: "test-model", Group: "default"}
				require.NoError(t, DB.Create(&channel).Error)
				tag := "updated"
				require.NoError(t, BatchSetChannelTag([]int{channel.Id}, &tag))
				var ability Ability
				require.NoError(t, DB.Where("channel_id = ?", channel.Id).First(&ability).Error)
				require.NotNil(t, ability.Tag)
				assert.Equal(t, tag, *ability.Tag)
				require.NoError(t, db.Callback().Create().Before("gorm:create").Register("test:reject_ability_write", func(tx *gorm.DB) {
					if tx.Statement.Schema != nil && tx.Statement.Schema.Name == "Ability" {
						tx.AddError(errors.New("ability persistence rejected"))
					}
				}))
				failedTag := "must-rollback"
				require.Error(t, BatchSetChannelTag([]int{channel.Id}, &failedTag))
				require.NoError(t, db.Callback().Create().Remove("test:reject_ability_write"))
				require.NoError(t, DB.First(&channel, channel.Id).Error)
				require.NotNil(t, channel.Tag)
				assert.Equal(t, tag, *channel.Tag)
				InvalidateSubscriptionPlanCache(plan.Id)
			})

			t.Run("log_export_releases_sqlite_connection_between_pages", func(t *testing.T) {
				previousDB, previousLogDB := DB, LOG_DB
				previousMainType, previousLogType := common.MainDatabaseType(), common.LogDatabaseType()
				previousCache := common.MemoryCacheEnabled
				common.MemoryCacheEnabled = false
				common.SetDatabaseTypes(common.DatabaseType(dialect), common.DatabaseType(dialect))
				initCol()
				ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
				defer cancel()
				DB, LOG_DB = db.WithContext(ctx), db.WithContext(ctx)
				sqlDB.SetMaxOpenConns(1)
				if dialect != "sqlite" {
					// Server databases retain their streaming cursor and need another
					// connection for the existing uncached channel lookup.
					sqlDB.SetMaxOpenConns(2)
				}
				t.Cleanup(func() {
					assert.NoError(t, db.Migrator().DropTable(&Log{}, &Channel{}))
					DB, LOG_DB = previousDB, previousLogDB
					common.SetDatabaseTypes(previousMainType, previousLogType)
					common.MemoryCacheEnabled = previousCache
					initCol()
				})
				require.NoError(t, DB.AutoMigrate(&Log{}, &Channel{}))
				channel := Channel{Name: "export-channel"}
				require.NoError(t, DB.Create(&channel).Error)
				logs := make([]Log, 260)
				for i := range logs {
					logs[i] = Log{UserId: 1 + i%2, Type: LogTypeConsume, ChannelId: channel.Id, CreatedAt: int64(100 + i%7), RequestId: fmt.Sprintf("export-%03d", i)}
				}
				require.NoError(t, DB.CreateInBatches(&logs, 64).Error)
				var expected []string
				require.NoError(t, DB.Model(&Log{}).Order("created_at desc, id desc").Pluck("request_id", &expected).Error)
				var actual []string
				require.NoError(t, StreamAllLogs(ctx, LogFilter{}, common.RoleRootUser, func(log *Log) error {
					actual = append(actual, log.RequestId)
					assert.Equal(t, channel.Name, log.ChannelName)
					if len(actual) == 1 && dialect == "sqlite" {
						// A live write must not wait for the HTTP export to finish.
						return DB.Create(&Log{UserId: 1, Type: LogTypeConsume, CreatedAt: 99, RequestId: "new-backdated-log"}).Error
					}
					return nil
				}))
				assert.Equal(t, expected, actual, "new inserts must not enter the bounded export even when backdated")
				if dialect == "sqlite" {
					require.NoError(t, DB.Where("request_id = ?", "new-backdated-log").Delete(&Log{}).Error)
				}
				expected = nil
				require.NoError(t, DB.Model(&Log{}).Where("user_id = ?", 1).Order("id desc").Pluck("request_id", &expected).Error)
				actual = nil
				require.NoError(t, StreamUserLogs(ctx, 1, LogFilter{}, func(log *Log) error {
					actual = append(actual, log.RequestId)
					assert.Equal(t, len(actual), log.Id, "public ID rewriting must not corrupt the page cursor")
					return nil
				}))
				assert.Equal(t, expected, actual)
				stopped := errors.New("downstream stopped accepting export")
				calls := 0
				require.ErrorIs(t, StreamAllLogs(ctx, LogFilter{}, common.RoleRootUser, func(*Log) error {
					calls++
					return stopped
				}), stopped)
				assert.Equal(t, 1, calls)
				cancelCtx, stop := context.WithCancel(ctx)
				calls = 0
				err := StreamUserLogs(cancelCtx, 1, LogFilter{}, func(*Log) error {
					calls++
					stop()
					return nil
				})
				assert.ErrorIs(t, err, context.Canceled)
				if dialect == "sqlite" {
					assert.Equal(t, 1, calls)
				} else {
					assert.GreaterOrEqual(t, calls, 1, "server drivers may deliver already-buffered rows before cancellation")
				}
			})

			t.Run("identity_and_indexes", func(t *testing.T) {
				const table = "migration_identity_test"
				t.Cleanup(func() { _ = db.Migrator().DropTable(table) })
				require.NoError(t, db.Table(table).AutoMigrate(&migrationIdentityV1{}))
				row := migrationIdentityV1{
					MigrationIdentityFields: MigrationIdentityFields{ID: 1, Name: "root", Reference: "token-reference", Provider: "oidc", Subject: "subject"},
					Digest:                  "old-digest",
				}
				require.NoError(t, db.Table(table).Create(&row).Error)
				recorder.reset()
				require.NoError(t, db.Table(table).AutoMigrate(&migrationIdentityV1{}))
				assert.Empty(t, recorder.schemaMutations())

				require.NoError(t, db.Table(table).AutoMigrate(&migrationIdentityV2{}))
				columns, err := db.Table(table).Migrator().ColumnTypes(&migrationIdentityV2{})
				require.NoError(t, err)
				for _, column := range columns {
					if column.Name() == "digest" {
						length, ok := column.Length()
						require.True(t, ok)
						assert.EqualValues(t, 64, length)
					}
				}
				assert.True(t, db.Table(table).Migrator().HasColumn(&migrationIdentityV2{}, "note"))
				recorder.reset()
				require.NoError(t, db.Table(table).AutoMigrate(&migrationIdentityV2{}))
				assert.Empty(t, recorder.schemaMutations())
				var saved migrationIdentityV2
				require.NoError(t, db.Table(table).First(&saved, 1).Error)
				assert.Equal(t, row.MigrationIdentityFields, saved.MigrationIdentityFields)
				expectedDigest := row.Digest
				if dialect == "postgres" {
					expectedDigest += strings.Repeat(" ", 64-len(row.Digest))
				}
				assert.Equal(t, expectedDigest, saved.Digest)
				for _, duplicate := range []migrationIdentityV2{
					{MigrationIdentityFields: MigrationIdentityFields{Name: "root", Reference: "other-1", Provider: "other", Subject: "1"}},
					{MigrationIdentityFields: MigrationIdentityFields{Name: "other-2", Reference: "token-reference", Provider: "other", Subject: "2"}},
					{MigrationIdentityFields: MigrationIdentityFields{Name: "other-3", Reference: "other-3", Provider: "oidc", Subject: "subject"}},
				} {
					assert.Error(t, db.Table(table).Create(&duplicate).Error)
				}
			})

			t.Run("unique_constraint_changes", func(t *testing.T) {
				const table = "migration_constraint_test"
				t.Cleanup(func() { _ = db.Migrator().DropTable(table) })
				require.NoError(t, db.Table(table).AutoMigrate(&migrationConstraintV1{}))
				require.NoError(t, db.Table(table).Create(&migrationConstraintV1{Name: "existing"}).Error)
				require.NoError(t, db.Table(table).AutoMigrate(&migrationConstraintV2{}))
				assert.Error(t, db.Table(table).Create(&migrationConstraintV2{Name: "existing"}).Error)
				recorder.reset()
				require.NoError(t, db.Table(table).AutoMigrate(&migrationConstraintV2{}))
				assert.Empty(t, recorder.schemaMutations())
				require.NoError(t, db.Table(table).AutoMigrate(&migrationConstraintV1{}))
				require.NoError(t, db.Table(table).Create(&migrationConstraintV1{Name: "existing"}).Error)
			})

			if dialect == "postgres" {
				t.Run("renamed_unique_constraints", func(t *testing.T) {
					const table = "migration_renamed_unique"
					t.Cleanup(func() { _ = db.Migrator().DropTable(table) })
					tableDB := db.Table(table).Session(&gorm.Session{})
					require.NoError(t, tableDB.AutoMigrate(&migrationConstraintV1{}))
					original := migrationConstraintV1{Name: "existing"}
					require.NoError(t, tableDB.Create(&original).Error)
					for _, name := range []string{"models_model_name_key", `imported "model" name`} {
						require.NoError(t, db.Exec("ALTER TABLE ? ADD CONSTRAINT ? UNIQUE (name)", clause.Table{Name: table}, clause.Column{Name: name}).Error)
					}
					require.NoError(t, db.Exec("ALTER TABLE ? ADD CONSTRAINT keep_composite UNIQUE (id, name)", clause.Table{Name: table}).Error)
					require.NoError(t, db.Exec("CREATE INDEX keep_name_lookup ON ? (name)", clause.Table{Name: table}).Error)
					// A unique field must keep the old names and still reject duplicates.
					require.NoError(t, tableDB.AutoMigrate(&migrationConstraintV2{}))
					require.Error(t, tableDB.Create(&migrationConstraintV2{Name: "existing"}).Error)
					require.NoError(t, db.Exec("CREATE TABLE migration_unique_reference (name varchar(64) REFERENCES migration_renamed_unique(name))").Error)
					t.Cleanup(func() { _ = db.Migrator().DropTable("migration_unique_reference") })
					require.NoError(t, db.Exec("INSERT INTO migration_unique_reference (name) VALUES (?)", "existing").Error)
					require.Error(t, tableDB.AutoMigrate(&migrationConstraintV1{}), "dependent foreign keys must not be cascaded away")
					for _, name := range []string{"models_model_name_key", `imported "model" name`} {
						assert.True(t, tableDB.Migrator().HasConstraint(&migrationConstraintV1{}, name), "all old constraints must survive rollback")
					}
					var references int64
					require.NoError(t, db.Table("migration_unique_reference").Count(&references).Error)
					assert.EqualValues(t, 1, references)
					require.NoError(t, db.Migrator().DropTable("migration_unique_reference"))
					// Removing column uniqueness must resolve both actual constraint names.
					require.NoError(t, tableDB.AutoMigrate(&migrationConstraintV1{}))
					recorder.reset()
					require.NoError(t, tableDB.AutoMigrate(&migrationConstraintV1{}))
					assert.Empty(t, recorder.schemaMutations())
					require.NoError(t, tableDB.Create(&migrationConstraintV1{Name: "existing"}).Error)
					assert.True(t, tableDB.Migrator().HasConstraint(&migrationConstraintV1{}, "keep_composite"))
					assert.True(t, tableDB.Migrator().HasIndex(&migrationConstraintV1{}, "keep_name_lookup"))
					var rows []migrationConstraintV1
					require.NoError(t, tableDB.Order("id").Find(&rows).Error)
					require.Len(t, rows, 2)
					assert.Equal(t, original, rows[0])
				})
			}

			if dialect == "mysql" {
				t.Run("decimal_default_and_real_changes", func(t *testing.T) {
					const table = "migration_decimal_test"
					t.Cleanup(func() { _ = db.Migrator().DropTable(table) })
					require.NoError(t, db.Table(table).AutoMigrate(&migrationDecimalV1{}))
					require.NoError(t, db.Table(table).Create(&migrationDecimalV1{ID: 1, Price: 12.345678}).Error)
					for _, target := range []any{&migrationDecimalV1{}, &migrationDecimalV2{}, &migrationDecimalV3{}} {
						require.NoError(t, db.Table(table).AutoMigrate(target))
						recorder.reset()
						require.NoError(t, db.Table(table).AutoMigrate(target))
						assert.Empty(t, recorder.schemaMutations())
					}
					columns, err := db.Table(table).Migrator().ColumnTypes(&migrationDecimalV3{})
					require.NoError(t, err)
					for _, column := range columns {
						if column.Name() == "price" {
							precision, scale, ok := column.DecimalSize()
							require.True(t, ok)
							assert.EqualValues(t, 12, precision)
							assert.EqualValues(t, 6, scale)
							nullable, ok := column.Nullable()
							require.True(t, ok)
							assert.False(t, nullable)
						}
					}
					require.NoError(t, db.Table(table).Create(&map[string]any{"id": 2}).Error)
					var prices []float64
					require.NoError(t, db.Table(table).Order("id").Pluck("price", &prices).Error)
					assert.Equal(t, []float64{12.345678, 1.25}, prices)
				})
			}
		})
	}
}
