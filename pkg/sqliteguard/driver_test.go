package sqliteguard

import (
	"context"
	"database/sql"
	"path/filepath"
	"testing"

	_ "github.com/glebarez/go-sqlite"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// A rollback-journal reader blocks COMMIT, not the preceding UPDATE. A failed
// sql.Tx.Commit cannot subsequently be rolled back through database/sql.
func TestCommitBusyDoesNotPoisonNextTransaction(t *testing.T) {
	for _, name := range []string{"sqlite", driverName} {
		t.Run(name, func(t *testing.T) {
			dsn := filepath.Join(t.TempDir(), "commit-busy.db") + "?_pragma=busy_timeout(1)"
			writer, err := sql.Open(name, dsn)
			require.NoError(t, err)
			writer.SetMaxOpenConns(1)
			writer.SetMaxIdleConns(1)
			t.Cleanup(func() { assert.NoError(t, writer.Close()) })
			_, err = writer.Exec("CREATE TABLE entries (id INTEGER PRIMARY KEY, value INTEGER)")
			require.NoError(t, err)
			_, err = writer.Exec("INSERT INTO entries VALUES (1,0)")
			require.NoError(t, err)
			reader, err := sql.Open("sqlite", dsn)
			require.NoError(t, err)
			t.Cleanup(func() { assert.NoError(t, reader.Close()) })
			readTx, err := reader.Begin()
			require.NoError(t, err)
			var value int
			require.NoError(t, readTx.QueryRow("SELECT value FROM entries WHERE id=1").Scan(&value))
			writeTx, err := writer.Begin()
			require.NoError(t, err)
			_, err = writeTx.Exec("UPDATE entries SET value=1 WHERE id=1")
			require.NoError(t, err)
			err = writeTx.Commit()
			require.Error(t, err)
			assert.Contains(t, err.Error(), "SQLITE_BUSY")
			assert.ErrorIs(t, writeTx.Rollback(), sql.ErrTxDone)
			require.NoError(t, readTx.Rollback())
			next, err := writer.BeginTx(context.Background(), nil)
			if name == "sqlite" {
				require.Error(t, err)
				assert.Contains(t, err.Error(), "cannot start a transaction within a transaction")
				_, err = writer.Exec("ROLLBACK")
				require.NoError(t, err)
				return
			}
			require.NoError(t, err, "busy commit must release the transaction before pool reuse")
			require.NoError(t, next.QueryRow("SELECT value FROM entries WHERE id=1").Scan(&value))
			assert.Equal(t, 0, value, "the failed transaction must not be committed implicitly")
			_, err = next.Exec("UPDATE entries SET value=2 WHERE id=1")
			require.NoError(t, err)
			require.NoError(t, next.Commit())
			require.NoError(t, writer.QueryRow("SELECT value FROM entries WHERE id=1").Scan(&value))
			assert.Equal(t, 2, value)
			// A separate reader/writer can acquire the database after recovery.
			_, err = reader.Exec("UPDATE entries SET value=3 WHERE id=1")
			require.NoError(t, err)
		})
	}
}

func TestAbortedTransactionDiscardsUncertainConnection(t *testing.T) {
	db, err := Open(filepath.Join(t.TempDir(), "aborted.db"))
	require.NoError(t, err)
	db.SetMaxOpenConns(1)
	db.SetMaxIdleConns(1)
	t.Cleanup(func() { assert.NoError(t, db.Close()) })
	_, err = db.Exec("CREATE TABLE entries (id INTEGER PRIMARY KEY)")
	require.NoError(t, err)
	_, err = db.Exec("INSERT INTO entries VALUES (1)")
	require.NoError(t, err)
	tx, err := db.Begin()
	require.NoError(t, err)
	_, err = tx.Exec("INSERT OR ROLLBACK INTO entries VALUES (1)")
	require.Error(t, err)
	// SQLite already rolled back; both commit and cleanup now fail.
	require.Error(t, tx.Commit())
	next, err := db.Begin()
	require.NoError(t, err)
	_, err = next.Exec("INSERT INTO entries VALUES (2)")
	require.NoError(t, err)
	require.NoError(t, next.Commit())
	var count int
	require.NoError(t, db.QueryRow("SELECT COUNT(*) FROM entries").Scan(&count))
	assert.Equal(t, 2, count)
}
