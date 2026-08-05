//go:build integration

package mssql_test

import (
	"context"
	"errors"
	"slices"
	"sync"
	"testing"
	"time"

	mssqldriver "github.com/microsoft/go-mssqldb"

	"github.com/zuksmaq/sqlbridge/internal/dbtest"
	"github.com/zuksmaq/sqlbridge/mssql"
)

// manyRowsQuery returns more rows than any test here reads to exhaustion, so that
// breaking out partway leaves a result set genuinely unfinished.
const manyRowsQuery = "SELECT n FROM (VALUES (1), (2), (3), (4), (5), (6), (7), (8), (9), (10)) AS t(n) ORDER BY n"

// TestIntegrationSQLServer shares one container across its subtests, because
// starting the engine costs far more than the assertions do.
func TestIntegrationSQLServer(t *testing.T) {
	host, port := dbtest.SQLServer(t)

	reachable := mssql.Config{
		Host:     host,
		Port:     port,
		Database: "master",
		User:     "sa",
		Password: dbtest.SQLServerPassword,
	}

	t.Run("construction pings, and Close closes the pool", func(t *testing.T) {
		db, err := mssql.New(t.Context(), reachable)
		if err != nil {
			t.Fatalf("New() = %v, want a client", err)
		}

		// The startup ping opened a connection and returned it to the pool.
		if got := db.DB().Stats().OpenConnections; got != 1 {
			t.Errorf("Stats().OpenConnections = %d, want 1 after the startup ping", got)
		}

		if err := db.Close(); err != nil {
			t.Fatalf("Close() = %v, want nil", err)
		}
		if got := db.DB().Stats().OpenConnections; got != 0 {
			t.Errorf("Stats().OpenConnections = %d, want 0 after Close", got)
		}
	})

	t.Run("a rejected login is unavailable", func(t *testing.T) {
		wrongPassword := reachable
		wrongPassword.Password = "Definitely-not-the-password-1"

		_, err := mssql.New(t.Context(), wrongPassword)
		if !errors.Is(err, mssql.ErrUnavailable) {
			t.Fatalf("New() = %v, want it to match ErrUnavailable", err)
		}
	})

	t.Run("a query's rows are read end to end", func(t *testing.T) {
		db := newClient(t, reachable)

		var got []int
		for rows, err := range db.Query(t.Context(),
			"SELECT n FROM (VALUES (1), (2), (3)) AS t(n) ORDER BY n") {
			if err != nil {
				t.Fatalf("Query() = %v, want rows", err)
			}
			var n int
			if err := rows.Scan(&n); err != nil {
				t.Fatalf("Scan() = %v, want nil", err)
			}
			got = append(got, n)
		}

		if want := []int{1, 2, 3}; !slices.Equal(got, want) {
			t.Errorf("Query() read %v, want %v", got, want)
		}
		assertConnectionReturned(t, db)
	})

	t.Run("breaking out partway returns the connection just the same", func(t *testing.T) {
		db := newClient(t, reachable)

		read := 0
		for _, err := range db.Query(t.Context(), manyRowsQuery) {
			if err != nil {
				t.Fatalf("Query() = %v, want rows", err)
			}
			read++
			break
		}

		if read != 1 {
			t.Fatalf("read %d rows, want 1 before breaking out", read)
		}
		assertConnectionReturned(t, db)
	})

	t.Run("a panic in the loop body also returns the connection", func(t *testing.T) {
		db := newClient(t, reachable)

		func() {
			defer func() {
				if recover() == nil {
					t.Error("the panic did not reach the caller, want it propagated")
				}
			}()

			for range db.Query(t.Context(), manyRowsQuery) {
				panic("a bug in the caller's scanning code")
			}
		}()

		assertConnectionReturned(t, db)
	})

	t.Run("a pool of one survives a partially-read query", func(t *testing.T) {
		single := reachable
		single.MaxOpenConns = 1
		db := newClient(t, single)

		// The first query carries a deadline of the caller's own, long enough to
		// outlive both queries. That matters: with no deadline of its own the
		// iterator injects one and cancels it on the way out, and a cancelled
		// context makes database/sql close the rows asynchronously — which would
		// rescue a connection the iterator forgot to release, and hide from this
		// test the very leak it exists to catch. Here releasing it is the
		// iterator's job alone.
		first, cancelFirst := context.WithTimeout(t.Context(), time.Minute)
		defer cancelFirst()

		for _, err := range db.Query(first, manyRowsQuery) {
			if err != nil {
				t.Fatalf("Query() = %v, want rows", err)
			}
			break
		}

		// This is the test that would actually catch a leak. With the first
		// query's connection still out on loan there is nowhere for this one to
		// run, so it waits until its deadline expires instead of returning rows.
		second, cancelSecond := context.WithTimeout(t.Context(), 10*time.Second)
		defer cancelSecond()

		read := 0
		for _, err := range db.Query(second, "SELECT 1") {
			if err != nil {
				t.Fatalf("the second query = %v, want it to run: the first leaked its connection", err)
			}
			read++
		}
		if read != 1 {
			t.Errorf("the second query read %d rows, want 1", read)
		}
	})

	// The other half of the wart documented on Query: a caller who never ranges
	// over the iterator never runs the query, and so never learns it would have
	// failed. A pool of one is what makes that observable — an eager Query would
	// be holding the only connection.
	t.Run("a query runs nothing until it is ranged over", func(t *testing.T) {
		single := reachable
		single.MaxOpenConns = 1
		db := newClient(t, single)

		_ = db.Query(t.Context(), manyRowsQuery)

		ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
		defer cancel()

		read := 0
		for _, err := range db.Query(ctx, "SELECT 1") {
			if err != nil {
				t.Fatalf("Query() = %v, want it to run: the unranged iterator took a connection", err)
			}
			read++
		}
		if read != 1 {
			t.Errorf("read %d rows, want 1", read)
		}
	})

	t.Run("a command reports how many rows it affected", func(t *testing.T) {
		db := newClient(t, reachable)
		table := createTable(t, db, "sqlbridge_affected")

		inserted, err := db.Exec(t.Context(),
			"INSERT INTO "+table+" (id, name) VALUES (1, 'a'), (2, 'b'), (3, 'c')")
		if err != nil {
			t.Fatalf("the insert = %v, want nil", err)
		}
		if inserted != 3 {
			t.Errorf("the insert affected %d rows, want 3", inserted)
		}

		updated, err := db.Exec(t.Context(),
			"UPDATE "+table+" SET name = 'z' WHERE id <= 2")
		if err != nil {
			t.Fatalf("the update = %v, want nil", err)
		}
		if updated != 2 {
			t.Errorf("the update affected %d rows, want 2", updated)
		}

		missed, err := db.Exec(t.Context(),
			"UPDATE "+table+" SET name = 'z' WHERE id = 999")
		if err != nil {
			t.Fatalf("the update matching nothing = %v, want nil", err)
		}
		if missed != 0 {
			t.Errorf("the update matching nothing affected %d rows, want 0", missed)
		}

		assertConnectionReturned(t, db)
	})

	// The count documented on Exec, checked against a real engine rather than
	// believed. The -1 that ADO.NET is documented to answer here does not appear:
	// this driver accumulates only a count the server actually sent, and under
	// NOCOUNT the server sends none.
	t.Run("a command under SET NOCOUNT ON reports no count rather than an error", func(t *testing.T) {
		db := newClient(t, reachable)
		table := createTable(t, db, "sqlbridge_nocount")

		affected, err := db.Exec(t.Context(),
			"SET NOCOUNT ON; INSERT INTO "+table+" (id, name) VALUES (1, 'a')")
		if err != nil {
			t.Fatalf("Exec() = %v, want nil: SET NOCOUNT ON is not an error", err)
		}
		if affected != 0 {
			t.Errorf("Exec() = %d, want 0 under SET NOCOUNT ON", affected)
		}

		// The row was inserted regardless, which is why Exec documents that a 0
		// under NOCOUNT says nothing about the command's effect.
		var count int
		for rows, err := range db.Query(t.Context(), "SELECT COUNT(*) FROM "+table) {
			if err != nil {
				t.Fatalf("Query() = %v, want a row", err)
			}
			if err := rows.Scan(&count); err != nil {
				t.Fatalf("Scan() = %v, want nil", err)
			}
		}
		if count != 1 {
			t.Errorf("the table holds %d rows, want 1: the command ran despite the 0 count", count)
		}
	})

	t.Run("an injected deadline fires as a context deadline error", func(t *testing.T) {
		short := reachable
		short.QueryTimeout = time.Second
		db := newClient(t, short)

		// t.Context carries no deadline of its own, so the one that fires here is
		// the injected one. A driver-level timeout would arrive as a driver error
		// instead, which is exactly what ADR-0003 forbids.
		start := time.Now()
		_, err := db.Exec(t.Context(), "WAITFOR DELAY '00:00:10'")
		elapsed := time.Since(start)

		if !errors.Is(err, context.DeadlineExceeded) {
			t.Fatalf("Exec() = %v, want it to match context.DeadlineExceeded", err)
		}
		if elapsed > 5*time.Second {
			t.Errorf("Exec() took %v, want it bounded by the 1s QueryTimeout", elapsed)
		}
	})

	t.Run("an injected deadline bounds a query the same way", func(t *testing.T) {
		short := reachable
		short.QueryTimeout = time.Second
		db := newClient(t, short)

		var got error
		for _, err := range db.Query(t.Context(), "WAITFOR DELAY '00:00:10'") {
			got = err
		}

		if !errors.Is(got, context.DeadlineExceeded) {
			t.Fatalf("Query() = %v, want it to match context.DeadlineExceeded", got)
		}

		// The one case where a released connection is not a reusable one: a
		// statement cancelled mid-flight leaves the session in an unknown protocol
		// state, so database/sql discards the connection instead of returning it
		// to the idle pool. Nothing is on loan, which is what matters here, but
		// the pool pays for a timeout with a reconnect.
		if got := db.DB().Stats().InUse; got != 0 {
			t.Errorf("Stats().InUse = %d, want 0: the connection was not released", got)
		}
	})

	t.Run("a caller's longer deadline is honoured over the configured default", func(t *testing.T) {
		short := reachable
		short.QueryTimeout = time.Second
		db := newClient(t, short)

		ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
		defer cancel()

		if _, err := db.Exec(ctx, "WAITFOR DELAY '00:00:03'"); err != nil {
			t.Fatalf("Exec() = %v, want the caller's 30s deadline to win over the 1s default", err)
		}
	})

	t.Run("a constraint violation surfaces as the constraint sentinel", func(t *testing.T) {
		db := newClient(t, reachable)
		table := createTable(t, db, "sqlbridge_constraint")

		if _, err := db.Exec(t.Context(),
			"INSERT INTO "+table+" (id, name) VALUES (1, 'a')"); err != nil {
			t.Fatalf("the first insert = %v, want nil", err)
		}

		_, err := db.Exec(t.Context(), "INSERT INTO "+table+" (id, name) VALUES (1, 'b')")
		if !errors.Is(err, mssql.ErrConstraintViolation) {
			t.Fatalf("Exec() = %v, want it to match ErrConstraintViolation", err)
		}

		// The number the curated table is keyed on, confirmed against the engine
		// rather than assumed, and still reachable underneath the sentinel.
		var engineErr mssqldriver.Error
		if !errors.As(err, &engineErr) {
			t.Fatalf("Exec() = %v, want the driver's error wrapped underneath", err)
		}
		if engineErr.Number != 2627 {
			t.Errorf("engine error number = %d, want 2627 for a duplicate primary key", engineErr.Number)
		}

		assertConnectionReturned(t, db)
	})

	t.Run("one client is safe to use from many goroutines", func(t *testing.T) {
		db := newClient(t, reachable)
		table := createTable(t, db, "sqlbridge_concurrent")

		if _, err := db.Exec(t.Context(),
			"INSERT INTO "+table+" (id, name) VALUES (1, 'a')"); err != nil {
			t.Fatalf("seeding %s = %v, want nil", table, err)
		}

		const goroutines, each = 8, 5
		var wg sync.WaitGroup
		for range goroutines {
			wg.Add(1)
			go func() {
				defer wg.Done()

				for range each {
					for rows, err := range db.Query(t.Context(), manyRowsQuery) {
						if err != nil {
							t.Errorf("Query() = %v, want rows", err)
							return
						}
						var n int
						if err := rows.Scan(&n); err != nil {
							t.Errorf("Scan() = %v, want nil", err)
							return
						}
					}

					// A command on the same client at the same time, since the
					// two operations draw connections from the one pool.
					affected, err := db.Exec(t.Context(),
						"UPDATE "+table+" SET name = 'b' WHERE id = 1")
					if err != nil {
						t.Errorf("Exec() = %v, want nil", err)
						return
					}
					if affected != 1 {
						t.Errorf("Exec() affected %d rows, want 1", affected)
						return
					}
				}
			}()
		}
		wg.Wait()

		assertConnectionReturned(t, db)
	})
}

// createTable creates the named table and drops it when the test finishes, so
// that subtests sharing one container do not share state. The name is a
// test-supplied constant, since a table name cannot be a parameter.
func createTable(t *testing.T, db *mssql.DB, name string) string {
	t.Helper()

	if _, err := db.Exec(t.Context(),
		"CREATE TABLE "+name+" (id INT PRIMARY KEY, name NVARCHAR(50) NOT NULL)"); err != nil {
		t.Fatalf("creating %s = %v, want nil", name, err)
	}
	t.Cleanup(func() {
		// t.Context is already cancelled by the time cleanups run. This cleanup is
		// registered after the client's own, so it runs before the pool closes.
		if _, err := db.Exec(context.Background(), "DROP TABLE "+name); err != nil {
			t.Errorf("dropping %s = %v, want nil", name, err)
		}
	})
	return name
}

// assertConnectionReturned fails unless the pool has nothing out on loan and
// something idle to hand out again. A leak shows up in the first: a leaked
// connection is in use forever. Churn would show up in the second, since a
// connection that was closed rather than returned leaves nothing idle behind.
//
// Pool statistics are external behaviour here rather than an implementation
// detail: DB().Stats() exposes them, and they are what ADR-0004 guarantees.
func assertConnectionReturned(t *testing.T, db *mssql.DB) {
	t.Helper()

	stats := db.DB().Stats()
	if stats.InUse != 0 {
		t.Errorf("Stats().InUse = %d, want 0: a connection was not returned to the pool", stats.InUse)
	}
	if stats.Idle == 0 {
		t.Error("Stats().Idle = 0, want at least 1: the connection was closed rather than returned")
	}
}
