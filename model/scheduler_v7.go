package model

import (
	"errors"
	"sync"

	"github.com/QuantumNous/new-api/common"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

// The scheduler uses only the primary database. The legacy state file, log
// database and customer accounting are deliberately outside these migrations.
type PoolControl struct {
	Scope    string `gorm:"primaryKey;size:16"`
	Version  int64  `gorm:"not null"`
	Document string `gorm:"type:text;not null"`
}

type PoolToken struct {
	TokenID int    `gorm:"primaryKey;autoIncrement:false"`
	PoolID  string `gorm:"size:1;not null"`
	Revoked bool   `gorm:"not null"`
}

type PoolCredential struct {
	ChannelID int    `gorm:"primaryKey;autoIncrement:false"`
	Marker    string `gorm:"size:64;not null" json:"-"`
	Revision  string `gorm:"size:40;not null;uniqueIndex"`
}

type PoolLease struct {
	Scope  string `gorm:"primaryKey;size:16"`
	Holder string `gorm:"size:40;not null"`
	Epoch  int64  `gorm:"not null"`
	Until  int64  `gorm:"not null"`
}

type PoolOperation struct {
	OpID   string `gorm:"primaryKey;size:64"`
	Digest string `gorm:"size:64;not null"`
	Result string `gorm:"type:text;not null"`
	Stamp  int64  `gorm:"index;not null"`
}

// PoolRecord is an immutable timeline. KeyHash is derived from the typed
// business key (round, line + revision, dispatch + phase, version, ...).
// EventHash enforces producer-level de-duplication independently of that key.
type PoolRecord struct {
	ID        int64  `json:"id" gorm:"primaryKey"`
	KeyHash   string `json:"-" gorm:"size:64;not null;uniqueIndex"`
	EventHash string `json:"-" gorm:"size:64;not null;uniqueIndex"`
	Kind      string `json:"kind" gorm:"size:32;not null;index:idx_pool_records_scope,priority:1;index:idx_pool_records_time,priority:1"`
	PoolID    string `json:"pool_id" gorm:"size:1;index:idx_pool_records_scope,priority:2"`
	Model     string `json:"model,omitempty" gorm:"size:128;index:idx_pool_records_scope,priority:3"`
	ChannelID int    `json:"channel_id,omitempty" gorm:"index:idx_pool_records_channel,priority:1"`
	Revision  string `json:"credential_revision,omitempty" gorm:"size:40"`
	RequestID string `json:"request_id,omitempty" gorm:"size:64;index"`
	PlanID    string `json:"plan_id,omitempty" gorm:"size:64;index"`
	Version   int64  `json:"version,omitempty"`
	Reason    string `json:"reason,omitempty" gorm:"size:96"`
	Stamp     int64  `json:"stamp" gorm:"index:idx_pool_records_scope,priority:4;index:idx_pool_records_channel,priority:2;index:idx_pool_records_time,priority:2"`
	Document  string `json:"-" gorm:"type:text;not null"`
}

// PoolFact contains the current revision of an immutable event series. A
// replacement and its audit event are written in one transaction.
type PoolFact struct {
	FactID    string `gorm:"primaryKey;size:64"`
	Kind      string `gorm:"size:32;index:idx_pool_facts_time,priority:1"`
	PoolID    string `gorm:"size:1;index:idx_pool_facts_pool,priority:1"`
	ChannelID int    `gorm:"index:idx_pool_facts_channel,priority:1"`
	Revision  int64
	Stamp     int64  `gorm:"index:idx_pool_facts_time,priority:2;index:idx_pool_facts_pool,priority:2;index:idx_pool_facts_channel,priority:2"`
	Document  string `gorm:"type:text;not null"`
}

type PoolProbe struct {
	ID        string `json:"reservation_id" gorm:"primaryKey;size:40"`
	Day       string `json:"day" gorm:"size:10;index"`
	Kind      string `json:"category" gorm:"size:24"`
	ChannelID int    `json:"channel_id"`
	Revision  string `json:"credential_revision" gorm:"size:40"`
	Currency  string `json:"currency" gorm:"size:3"`
	State     string `json:"state" gorm:"size:24;index"`
	Upper     int64  `json:"reserved_micros"`
	Paid      int64  `json:"paid_micros"`
	Stamp     int64  `json:"stamp"`
	Expires   int64  `json:"expires"`
}

type PoolJob struct {
	ID          string `json:"job_id" gorm:"primaryKey;size:40"`
	TaskHash    string `json:"-" gorm:"size:64;uniqueIndex;not null"`
	PoolID      string `json:"pool_id" gorm:"size:1"`
	ChannelID   int    `json:"channel_id" gorm:"index"`
	Revision    string `json:"credential_revision" gorm:"size:40"`
	Model       string `json:"actual_model" gorm:"size:128"`
	Avoid       string `json:"avoid_test_set_version" gorm:"size:96"`
	State       string `json:"state" gorm:"size:24;index"`
	Priority    int    `json:"priority"`
	Stamp       int64  `json:"stamp"`
	Worker      string `json:"-" gorm:"size:96"`
	LeaseHash   string `json:"-" gorm:"size:64"`
	Expires     int64  `json:"lease_expires"`
	Reservation string `json:"reservation_id" gorm:"size:40"`
}

func PoolTables() []any {
	return []any{&PoolControl{}, &PoolToken{}, &PoolCredential{}, &PoolLease{}, &PoolOperation{}, &PoolRecord{}, &PoolFact{}, &PoolProbe{}, &PoolJob{}, &PoolMinute{}}
}

func MigratePools(db *gorm.DB) error {
	if err := db.AutoMigrate(PoolTables()...); err != nil {
		return err
	}
	return db.Clauses(clause.OnConflict{DoNothing: true}).Create(&PoolLease{Scope: "primary"}).Error
}

// The application mutex also serializes SQLite writers within this process.
// The single row serializes all budget, config, job and leader transitions
// across processes. Never enter this function under an engine/allocator lock.
var poolWriteMu sync.Mutex
var ErrPoolStandby = errors.New("scheduler_standby")

func PoolTransaction(db *gorm.DB, fn func(*gorm.DB, *PoolLease) error) error {
	poolWriteMu.Lock()
	defer poolWriteMu.Unlock()
	return db.Transaction(func(tx *gorm.DB) error {
		if common.UsingMainDatabase(common.DatabaseTypeSQLite) {
			if err := tx.Model(&PoolLease{}).Where("scope = ?", "primary").UpdateColumn("epoch", gorm.Expr("epoch")).Error; err != nil {
				return err
			}
		}
		var row PoolLease
		if err := lockForUpdate(tx).Where("scope = ?", "primary").Take(&row).Error; err != nil {
			return err
		}
		return fn(tx, &row)
	})
}

func RenewPoolLease(db *gorm.DB, holder string, now, lifetime int64) (PoolLease, error) {
	var result PoolLease
	err := PoolTransaction(db, func(tx *gorm.DB, row *PoolLease) error {
		if row.Holder != holder && row.Until > now {
			return ErrPoolStandby
		}
		if row.Holder != holder || row.Until <= now {
			row.Epoch++
		}
		row.Holder, row.Until = holder, now+lifetime
		result = *row
		return tx.Save(row).Error
	})
	return result, err
}

// Explicit test/maintenance operation, never called during startup or off.
// Refuse to remove the revocation barrier while any dedicated token is live.
func DropEmptyPoolTables(db *gorm.DB) error {
	tables := PoolTables()
	for _, table := range tables {
		if !db.Migrator().HasTable(table) {
			continue
		}
		var count int64
		query := db.Model(table)
		if _, ok := table.(*PoolLease); ok {
			query = query.Where("holder <> ?", "")
		}
		if err := query.Count(&count).Error; err != nil {
			return err
		}
		if count != 0 {
			return errors.New("scheduler_tables_in_use")
		}
	}
	return db.Migrator().DropTable(tables...)
}
