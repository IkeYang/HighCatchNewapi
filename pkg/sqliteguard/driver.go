// Package sqliteguard prevents failed SQLite commits from returning an open
// transaction to database/sql's connection pool.
package sqliteguard

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"fmt"

	_ "github.com/glebarez/go-sqlite"
)

const driverName = "newapi-sqlite"

type contextConn interface {
	driver.Conn
	driver.ConnBeginTx
	driver.ConnPrepareContext
	driver.ExecerContext
	driver.QueryerContext
	driver.Pinger
}

type guardedDriver struct{ driver.Driver }
type guardedConn struct {
	contextConn
	invalid bool
}
type guardedTx struct {
	driver.Tx
	conn *guardedConn
}

func init() {
	// Reuse the original registered driver, including its registered functions.
	db, err := sql.Open("sqlite", ":memory:")
	if err != nil {
		panic(err)
	}
	sql.Register(driverName, guardedDriver{db.Driver()})
	_ = db.Close()
}

func Open(dsn string) (*sql.DB, error) { return sql.Open(driverName, dsn) }

func (d guardedDriver) Open(dsn string) (driver.Conn, error) {
	conn, err := d.Driver.Open(dsn)
	if err != nil {
		return nil, err
	}
	contextual, ok := conn.(contextConn)
	if !ok {
		_ = conn.Close()
		return nil, fmt.Errorf("SQLite driver does not support required context interfaces")
	}
	return &guardedConn{contextConn: contextual}, nil
}

func (c *guardedConn) Begin() (driver.Tx, error) {
	return c.BeginTx(context.Background(), driver.TxOptions{})
}
func (c *guardedConn) BeginTx(ctx context.Context, opts driver.TxOptions) (driver.Tx, error) {
	tx, err := c.contextConn.BeginTx(ctx, opts)
	if err != nil {
		return nil, err
	}
	return &guardedTx{Tx: tx, conn: c}, nil
}

func (c *guardedConn) IsValid() bool { return !c.invalid }

func (t *guardedTx) Commit() error {
	err := t.Tx.Commit()
	if err != nil {
		// database/sql marks its Tx done even if COMMIT fails; only the
		// driver's Tx can still roll back the underlying SQLite transaction.
		if rollbackErr := t.Tx.Rollback(); rollbackErr != nil {
			t.conn.invalid = true
		}
	}
	return err
}

func (t *guardedTx) Rollback() error {
	err := t.Tx.Rollback()
	if err != nil {
		t.conn.invalid = true
	}
	return err
}
