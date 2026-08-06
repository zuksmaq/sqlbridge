//go:build integration

package oracle_test

import (
	"context"
	"errors"
	"slices"
	"sync"
	"testing"
	"time"

	oraclenet "github.com/sijms/go-ora/v2/network"

	"github.com/zuksmaq/sqlbridge/internal/dbtest"
	"github.com/zuksmaq/sqlbridge/oracle"
)

// manyRowsQuery returns more rows than any test here reads to exhaustion, so that
// breaking out partway leaves a result set genuinely unfinished.
const manyRowsQuery = "SELECT level AS n FROM dual CONNECT BY level <= 10"

// slowQuery counts a join large enough that it cannot finish, so that what stops
// it is always the deadline.
//
// It is work rather than a sleep on purpose, and the difference is worth knowing
// before writing another test here. The driver stops an operation by breaking
// the connection, and a session busy running SQL notices that break within a
// moment — but a session sleeping in DBMS_SESSION.SLEEP does not notice it until
// it wakes, so the same test written around a thirty-second sleep takes thirty
// seconds to report its deadline. That is the engine's answer to a break rather
// than anything this package decides, and it is why nothing whose cancellation
// is being timed here sleeps.
const slowQuery = "SELECT COUNT(*) FROM " + slowJoin

// slowJoin is the join those million rows are counted over, named separately
// because the command below and the row-lock case further down need the same
// work in a different wrapper.
const slowJoin = "(SELECT level FROM dual CONNECT BY level <= 1000000) a," +
	" (SELECT level FROM dual CONNECT BY level <= 1000000) b"

// slowCommand is that same work as a command, since a command is one run for its
// effect rather than its rows and Oracle has no other way to spend time without
// returning any.
const slowCommand = "DECLARE n NUMBER; BEGIN SELECT COUNT(*) INTO n FROM " +
	slowJoin + "; END;"

// TestIntegrationOracle shares one container across its subtests, because
// starting the engine costs far more than the assertions do — about a minute
// here, which is why the integration job allows longer than the other repos'.
func TestIntegrationOracle(t *testing.T) {
	host, port := dbtest.Oracle(t)

	reachable := oracle.Config{
		Host:     host,
		Port:     port,
		Service:  dbtest.OracleService,
		User:     dbtest.OracleUser,
		Password: dbtest.OraclePassword,
	}

	t.Run("construction pings, and Close closes the pool", func(t *testing.T) {
		db, err := oracle.New(t.Context(), reachable)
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

		_, err := oracle.New(t.Context(), wrongPassword)
		if !errors.Is(err, oracle.ErrUnavailable) {
			t.Fatalf("New() = %v, want it to match ErrUnavailable", err)
		}
	})

	t.Run("a query's rows are read end to end", func(t *testing.T) {
		db := newClient(t, reachable)

		var got []int
		for rows, err := range db.Query(t.Context(),
			"SELECT level AS n FROM dual CONNECT BY level <= 3") {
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
		for _, err := range db.Query(second, "SELECT 1 FROM dual") {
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
		for _, err := range db.Query(ctx, "SELECT 1 FROM dual") {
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

		// Oracle has no multi-row VALUES list, so the three rows arrive as an
		// INSERT ALL, whose count is still the three rows it inserted.
		inserted, err := db.Exec(t.Context(),
			"INSERT ALL INTO "+table+" (id, name) VALUES (1, 'a')"+
				" INTO "+table+" (id, name) VALUES (2, 'b')"+
				" INTO "+table+" (id, name) VALUES (3, 'c')"+
				" SELECT * FROM dual")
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
	// believed, in the one case where the engine could reasonably have answered
	// either way: what the command changed is a row inside a block rather than
	// the block itself, and the count still finds it.
	t.Run("a command reports the rows its block changed", func(t *testing.T) {
		db := newClient(t, reachable)
		table := createTable(t, db, "sqlbridge_block_count")

		affected, err := db.Exec(t.Context(),
			"BEGIN INSERT INTO "+table+" (id, name) VALUES (1, 'a'); END;")
		if err != nil {
			t.Fatalf("Exec() = %v, want nil: a block is not an error", err)
		}
		if affected != 1 {
			t.Errorf("Exec() = %d, want 1: the row the block inserted was not counted", affected)
		}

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
			t.Errorf("the table holds %d rows, want 1", count)
		}
	})

	// The case ADR-0003 exists for, and the reason it matters more here than on
	// SQL Server: this driver's own socket timeout is the one reported to fire
	// ahead of a caller's deadline. With it forced off, what stops a statement is
	// the context and nothing else.
	t.Run("an injected deadline fires as a context deadline error", func(t *testing.T) {
		short := reachable
		short.QueryTimeout = time.Second
		db := newClient(t, short)

		// t.Context carries no deadline of its own, so the one that fires here is
		// the injected one. A driver-level timeout would arrive as a driver error
		// instead, which is exactly what ADR-0003 forbids.
		start := time.Now()
		_, err := db.Exec(t.Context(), slowCommand)
		elapsed := time.Since(start)

		if !errors.Is(err, context.DeadlineExceeded) {
			t.Fatalf("Exec() = %v, want it to match context.DeadlineExceeded", err)
		}
		if elapsed > 5*time.Second {
			t.Errorf("Exec() took %v, want it bounded by the 1s QueryTimeout", elapsed)
		}

		// The premise the assertion above rests on, pinned against the driver
		// rather than believed. This driver does not report the caller's context:
		// it stops an operation by breaking the connection and hands back the
		// engine's answer to that break, so the context error just matched is one
		// this package put back. A failure here means the premise moved, most
		// likely under a driver upgrade, rather than that the deadline stopped
		// working — read it as a prompt to revisit ADR-0003 and what classify does
		// about this.
		var engineErr *oraclenet.OracleError
		if !errors.As(err, &engineErr) {
			t.Fatalf("Exec() = %v, want the engine's own account wrapped underneath", err)
		}
		if engineErr.ErrCode != 1013 {
			t.Errorf("engine error code = %d, want 1013, the engine's answer to a break",
				engineErr.ErrCode)
		}
	})

	t.Run("an injected deadline bounds a query the same way", func(t *testing.T) {
		short := reachable
		short.QueryTimeout = time.Second
		db := newClient(t, short)

		start := time.Now()
		var got error
		for _, err := range db.Query(t.Context(), slowQuery) {
			got = err
		}
		elapsed := time.Since(start)

		if !errors.Is(got, context.DeadlineExceeded) {
			t.Fatalf("Query() = %v, want it to match context.DeadlineExceeded", got)
		}
		if elapsed > 5*time.Second {
			t.Errorf("Query() took %v, want it bounded by the 1s QueryTimeout", elapsed)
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

		// The one test here that can afford a sleep, because it is the one where
		// nothing is cancelled: a statement that runs its course owes nothing to
		// how promptly a break would have reached it.
		if _, err := db.Exec(ctx, "BEGIN DBMS_SESSION.SLEEP(3); END;"); err != nil {
			t.Fatalf("Exec() = %v, want the caller's 30s deadline to win over the 1s default", err)
		}
	})

	// The damage ADR-0003 cites, and the half of it a deadline error alone does
	// not prove: go-ora issue 678 reports a statement aborted this way leaving
	// Oracle row locks unreleased, which would strand the row for every other
	// session until the pooled connection eventually died.
	t.Run("a timed-out statement leaves no row lock behind", func(t *testing.T) {
		db := newClient(t, reachable)
		table := createTable(t, db, "sqlbridge_row_lock")

		if _, err := db.Exec(t.Context(),
			"INSERT INTO "+table+" (id, name) VALUES (1, 'a')"); err != nil {
			t.Fatalf("seeding %s = %v, want nil", table, err)
		}

		short := reachable
		short.QueryTimeout = 2 * time.Second
		locking := newClient(t, short)

		// The row lock is taken by the update and then held for as long as the
		// count that follows it runs, so the deadline fires with the transaction
		// open and the row locked.
		_, err := locking.Exec(t.Context(),
			"DECLARE n NUMBER; BEGIN"+
				" UPDATE "+table+" SET name = 'x' WHERE id = 1;"+
				" SELECT COUNT(*) INTO n FROM "+slowJoin+"; END;")
		if !errors.Is(err, context.DeadlineExceeded) {
			t.Fatalf("Exec() = %v, want it to match context.DeadlineExceeded", err)
		}

		// A separate client is a separate session, so the lock is not its own to
		// pass through. If the timed-out statement left one behind, this update
		// waits on it and dies on its own deadline instead of reporting a row.
		ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
		defer cancel()

		affected, err := db.Exec(ctx, "UPDATE "+table+" SET name = 'y' WHERE id = 1")
		if err != nil {
			t.Fatalf("the second session's update = %v, want nil:"+
				" the timed-out statement left its row lock behind", err)
		}
		if affected != 1 {
			t.Errorf("the second session's update affected %d rows, want 1", affected)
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
		if !errors.Is(err, oracle.ErrConstraintViolation) {
			t.Fatalf("Exec() = %v, want it to match ErrConstraintViolation", err)
		}

		// The code the curated table is keyed on, confirmed against the engine
		// rather than assumed, and still reachable underneath the sentinel. It is
		// a pointer type here, where SQL Server's is a value type.
		var engineErr *oraclenet.OracleError
		if !errors.As(err, &engineErr) {
			t.Fatalf("Exec() = %v, want the driver's error wrapped underneath", err)
		}
		if engineErr.ErrCode != 1 {
			t.Errorf("engine error code = %d, want 1 for a duplicate primary key", engineErr.ErrCode)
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
func createTable(t *testing.T, db *oracle.DB, name string) string {
	t.Helper()

	if _, err := db.Exec(t.Context(),
		"CREATE TABLE "+name+" (id NUMBER(10) PRIMARY KEY, name VARCHAR2(50) NOT NULL)"); err != nil {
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
func assertConnectionReturned(t *testing.T, db *oracle.DB) {
	t.Helper()

	stats := db.DB().Stats()
	if stats.InUse != 0 {
		t.Errorf("Stats().InUse = %d, want 0: a connection was not returned to the pool", stats.InUse)
	}
	if stats.Idle == 0 {
		t.Error("Stats().Idle = 0, want at least 1: the connection was closed rather than returned")
	}
}
