//go:build integration

package oracle_test

import (
	"context"
	"database/sql"
	"errors"
	"slices"
	"strings"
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

	t.Run("a procedure receives input and returns output parameters", func(t *testing.T) {
		db := newClient(t, reachable)
		proc := createProcedure(t, db, "sqlbridge_sum",
			"(a IN NUMBER, b IN NUMBER, total OUT NUMBER, label OUT VARCHAR2) AS "+
				"BEGIN total := a + b; label := 'summed'; END;")

		var (
			total int
			// A string destination is given 4000 characters here, because Size
			// was not supplied. On SQL Server it needs no size at all.
			label string
		)
		if err := db.Call(t.Context(), proc,
			oracle.In("a", 2),
			oracle.In("b", 3),
			oracle.Out("total", &total),
			oracle.Out("label", &label)); err != nil {
			t.Fatalf("Call() = %v, want nil", err)
		}

		// Read here and nowhere else: immediately on return, with no intervening
		// step. That is the guarantee, and these lines are the test of it.
		if total != 5 {
			t.Errorf("total = %d, want 5", total)
		}
		if label != "summed" {
			t.Errorf("label = %q, want %q", label, "summed")
		}
		assertConnectionReturned(t, db)
	})

	// The block this package synthesises passes arguments in named notation, and
	// this is what proves it: the parameters are supplied in the opposite order to
	// the procedure's own, and a positional call would subtract them the wrong way
	// round.
	t.Run("parameters are passed by name rather than by position", func(t *testing.T) {
		db := newClient(t, reachable)
		proc := createProcedure(t, db, "sqlbridge_subtract",
			"(a IN NUMBER, b IN NUMBER, difference OUT NUMBER) AS "+
				"BEGIN difference := a - b; END;")

		var difference int
		if err := db.Call(t.Context(), proc,
			oracle.In("b", 3),
			oracle.In("a", 10),
			oracle.Out("difference", &difference)); err != nil {
			t.Fatalf("Call() = %v, want nil", err)
		}

		if difference != 7 {
			t.Errorf("difference = %d, want 7: the arguments went in by position", difference)
		}
		assertConnectionReturned(t, db)
	})

	t.Run("an in-out parameter is revised in place", func(t *testing.T) {
		db := newClient(t, reachable)
		proc := createProcedure(t, db, "sqlbridge_double",
			"(n IN OUT NUMBER) AS BEGIN n := n * 2; END;")

		n := 21
		if err := db.Call(t.Context(), proc, oracle.InOut("n", &n)); err != nil {
			t.Fatalf("Call() = %v, want nil", err)
		}

		if n != 42 {
			t.Errorf("n = %d, want 42: the value passed in was not revised", n)
		}
		assertConnectionReturned(t, db)
	})

	// A packaged procedure is the shape most Oracle procedures actually take, and
	// it is called by the name a caller would write in SQL. Nothing about the call
	// differs, which is the point of asserting it.
	t.Run("a packaged procedure is called by its qualified name", func(t *testing.T) {
		db := newClient(t, reachable)
		pkg := createPackage(t, db, "sqlbridge_pkg",
			"PROCEDURE greet(who IN VARCHAR2, greeting OUT VARCHAR2);",
			"PROCEDURE greet(who IN VARCHAR2, greeting OUT VARCHAR2) AS "+
				"BEGIN greeting := 'hello ' || who; END;")

		var greeting string
		if err := db.Call(t.Context(), pkg+".greet",
			oracle.In("who", "oracle"),
			oracle.Out("greeting", &greeting)); err != nil {
			t.Fatalf("Call() = %v, want nil", err)
		}

		if want := "hello oracle"; greeting != want {
			t.Errorf("greeting = %q, want %q", greeting, want)
		}
		assertConnectionReturned(t, db)
	})

	// The size a string output parameter is given is the driver's buffer rather
	// than anything Oracle knows about, so a value longer than it never arrives.
	// Both halves are pinned here: what Size buys, and what the default costs.
	t.Run("a string output parameter longer than the default needs a size", func(t *testing.T) {
		db := newClient(t, reachable)
		proc := createProcedure(t, db, "sqlbridge_long_text",
			"(n IN NUMBER, text OUT VARCHAR2) AS BEGIN text := RPAD('x', n, 'x'); END;")

		var sized string
		if err := db.Call(t.Context(), proc,
			oracle.In("n", 5000),
			oracle.Out("text", &sized, oracle.Size(5000))); err != nil {
			t.Fatalf("Call() with Size(5000) = %v, want nil", err)
		}
		if len(sized) != 5000 {
			t.Errorf("the sized parameter received %d characters, want 5000", len(sized))
		}

		// The same call without a size, which is the documented default in
		// action. A procedure that returns more than it was given room for is
		// Oracle's error to report, and reporting it is better than a value
		// silently cut short.
		var unsized string
		err := db.Call(t.Context(), proc,
			oracle.In("n", 5000),
			oracle.Out("text", &unsized))
		if err == nil {
			t.Fatalf("Call() without a size = nil and %d characters,"+
				" want the engine to refuse the 4000-character default", len(unsized))
		}
		if !strings.Contains(err.Error(), "ORA-06502") {
			t.Errorf("Call() without a size = %v, want ORA-06502, the buffer being too small", err)
		}

		// A value the default does hold, so that the boundary is where it is
		// documented to be rather than somewhere lower.
		var within string
		if err := db.Call(t.Context(), proc,
			oracle.In("n", 4000),
			oracle.Out("text", &within)); err != nil {
			t.Fatalf("Call() for 4000 characters = %v, want the default to hold them", err)
		}
		if len(within) != 4000 {
			t.Errorf("the default received %d characters, want 4000", len(within))
		}
		assertConnectionReturned(t, db)
	})

	t.Run("a procedure returns a result set through a cursor", func(t *testing.T) {
		db := newClient(t, reachable)
		proc := createProcedure(t, db, "sqlbridge_cursor",
			"(result OUT SYS_REFCURSOR) AS "+
				"BEGIN OPEN result FOR SELECT level AS n FROM dual CONNECT BY level <= 3; END;")

		var got []int
		if err := db.Call(t.Context(), proc,
			oracle.Cursor("result", func(rows *sql.Rows) error {
				for rows.Next() {
					var n int
					if err := rows.Scan(&n); err != nil {
						return err
					}
					got = append(got, n)
				}
				return rows.Err()
			})); err != nil {
			t.Fatalf("Call() = %v, want nil", err)
		}

		if want := []int{1, 2, 3}; !slices.Equal(got, want) {
			t.Errorf("the row sink read %v, want %v", got, want)
		}
		assertConnectionReturned(t, db)
	})

	// The Oracle counterpart of SQL Server's rows-and-output-parameters case. It
	// proves less here and is worth having anyway: Oracle sends the output
	// parameters with the call's reply, so unlike SQL Server they are already
	// valid before a single row is read.
	t.Run("a cursor and output parameters arrive from one call", func(t *testing.T) {
		db := newClient(t, reachable)
		proc := createProcedure(t, db, "sqlbridge_cursor_and_out",
			"(result OUT SYS_REFCURSOR, total OUT NUMBER) AS "+
				"BEGIN OPEN result FOR SELECT level AS n FROM dual CONNECT BY level <= 3;"+
				" total := 3; END;")

		var (
			total int
			got   []int
		)
		if err := db.Call(t.Context(), proc,
			oracle.Out("total", &total),
			oracle.Cursor("result", func(rows *sql.Rows) error {
				for rows.Next() {
					var n int
					if err := rows.Scan(&n); err != nil {
						return err
					}
					got = append(got, n)
				}
				return rows.Err()
			})); err != nil {
			t.Fatalf("Call() = %v, want nil", err)
		}

		if want := []int{1, 2, 3}; !slices.Equal(got, want) {
			t.Errorf("the row sink read %v, want %v", got, want)
		}
		if total != 3 {
			t.Errorf("total = %d, want 3 immediately on return", total)
		}
		assertConnectionReturned(t, db)
	})

	// A cursor is only valid on the session that opened it, so the call holds one
	// connection from the block that opens it to the last row read. A pool of one
	// is what makes that observable: an implementation that read the rows on a
	// second connection would wait here for a connection that is never coming, and
	// die on its own deadline rather than returning rows.
	t.Run("one connection carries the whole cursor call", func(t *testing.T) {
		single := reachable
		single.MaxOpenConns = 1
		db := newClient(t, single)
		proc := createProcedure(t, db, "sqlbridge_cursor_pinned",
			"(result OUT SYS_REFCURSOR) AS "+
				"BEGIN OPEN result FOR "+manyRowsQuery+"; END;")

		ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
		defer cancel()

		read, inUse := 0, int64(0)
		if err := db.Call(ctx, proc, oracle.Cursor("result", func(rows *sql.Rows) error {
			// Counted while the rows are open, which is the only moment it can be
			// counted: one connection out on loan and no more.
			inUse = int64(db.DB().Stats().InUse)
			for rows.Next() {
				read++
			}
			return rows.Err()
		})); err != nil {
			t.Fatalf("Call() = %v, want rows: the cursor was read on another session", err)
		}

		if read != 10 {
			t.Errorf("the row sink read %d rows, want 10", read)
		}
		if inUse != 1 {
			t.Errorf("Stats().InUse = %d while the cursor was open, want 1", inUse)
		}
		assertConnectionReturned(t, db)
	})

	// The counterpart of SQL Server's early-stopping row sink, and it costs
	// nothing here: the output parameters arrived with the call, so there is no
	// drain to finish and the unread rows are simply discarded.
	t.Run("a row sink that stops early leaves the output parameters valid", func(t *testing.T) {
		db := newClient(t, reachable)
		proc := createProcedure(t, db, "sqlbridge_cursor_partial",
			"(result OUT SYS_REFCURSOR, total OUT NUMBER) AS "+
				"BEGIN OPEN result FOR "+manyRowsQuery+"; total := 10; END;")

		var (
			total int
			read  int
		)
		if err := db.Call(t.Context(), proc,
			oracle.Out("total", &total),
			oracle.Cursor("result", func(rows *sql.Rows) error {
				if rows.Next() {
					read++
				}
				return nil
			})); err != nil {
			t.Fatalf("Call() = %v, want nil", err)
		}

		if read != 1 {
			t.Fatalf("the row sink read %d rows, want 1 before stopping", read)
		}
		if total != 10 {
			t.Errorf("total = %d, want 10", total)
		}
		assertConnectionReturned(t, db)
	})

	t.Run("a row sink's error stops the read and is returned wrapped", func(t *testing.T) {
		db := newClient(t, reachable)
		proc := createProcedure(t, db, "sqlbridge_sink_error",
			"(result OUT SYS_REFCURSOR) AS BEGIN OPEN result FOR "+manyRowsQuery+"; END;")

		refused := errors.New("this row is not one I can use")

		err := db.Call(t.Context(), proc,
			oracle.Cursor("result", func(rows *sql.Rows) error {
				rows.Next()
				return refused
			}))
		if !errors.Is(err, refused) {
			t.Fatalf("Call() = %v, want the row sink's own error wrapped", err)
		}
		// The row sink's failure is not the engine's, so it carries no sentinel.
		if errors.Is(err, oracle.ErrUnavailable) {
			t.Error("Call() labelled the row sink's error as a database failure")
		}
		assertConnectionReturned(t, db)
	})

	t.Run("a deliberately raised error surfaces as the procedure-raised sentinel", func(t *testing.T) {
		db := newClient(t, reachable)
		proc := createProcedure(t, db, "sqlbridge_raise",
			"AS BEGIN RAISE_APPLICATION_ERROR(-20001, 'the customer is not eligible'); END;")

		err := db.Call(t.Context(), proc)
		if !errors.Is(err, oracle.ErrProcedureRaised) {
			t.Fatalf("Call() = %v, want it to match ErrProcedureRaised", err)
		}
		// Not an outage, and distinguishable from one.
		if errors.Is(err, oracle.ErrUnavailable) {
			t.Error("Call() labelled a business rejection as a database failure")
		}

		var engineErr *oraclenet.OracleError
		if !errors.As(err, &engineErr) {
			t.Fatalf("Call() = %v, want the driver's error wrapped underneath", err)
		}
		if engineErr.ErrCode != 20001 {
			t.Errorf("engine error code = %d, want 20001", engineErr.ErrCode)
		}
	})

	// The pinned connection has further to fall than a pooled one, so the promise
	// that a failed call releases it is worth asserting on the cursor path
	// specifically.
	t.Run("a cursor call that fails still returns its connection", func(t *testing.T) {
		db := newClient(t, reachable)
		proc := createProcedure(t, db, "sqlbridge_cursor_raise",
			"(result OUT SYS_REFCURSOR) AS "+
				"BEGIN RAISE_APPLICATION_ERROR(-20003, 'no cursor for you'); END;")

		err := db.Call(t.Context(), proc,
			oracle.Cursor("result", func(*sql.Rows) error { return nil }))
		if !errors.Is(err, oracle.ErrProcedureRaised) {
			t.Fatalf("Call() = %v, want it to match ErrProcedureRaised", err)
		}
		assertConnectionReturned(t, db)
	})

	// The failure this package cannot label, and the pool damage it very nearly
	// caused. A procedure that raises while its cursor is being fetched breaks the
	// reply off mid-flight, and go-ora recovers from that everywhere except a ref
	// cursor's first fetch: it stops reading and leaves the engine's account — the
	// ORA-20002 below — unread on the session. That is how this was found. The
	// connection went back to the pool holding it, and the DROP PROCEDURE this
	// subtest's own cleanup ran failed with somebody else's rejection.
	//
	// So the connection is closed instead of pooled, and what is asserted is the
	// promise that survives: the next caller gets their own answer. A failure on
	// the sentinel line below means the driver started reading the break, which is
	// the prompt to delete the discard rather than a fault in this package.
	t.Run("a cursor that fails mid-read does not poison the next statement", func(t *testing.T) {
		single := reachable
		single.MaxOpenConns = 1
		db := newClient(t, single)
		fn := createFunction(t, db, "sqlbridge_refuse",
			"(n IN NUMBER) RETURN NUMBER AS BEGIN"+
				" IF n > 1 THEN RAISE_APPLICATION_ERROR(-20002, 'not eligible after all'); END IF;"+
				" RETURN n; END;")
		proc := createProcedure(t, db, "sqlbridge_cursor_raises",
			"(result OUT SYS_REFCURSOR) AS BEGIN OPEN result FOR"+
				" SELECT "+fn+"(level) AS n FROM dual CONNECT BY level <= 3; END;")

		err := db.Call(t.Context(), proc, oracle.Cursor("result", func(rows *sql.Rows) error {
			for rows.Next() {
			}
			return rows.Err()
		}))
		if err == nil {
			t.Fatal("Call() = nil, want the raised error to stop the read")
		}
		if errors.Is(err, oracle.ErrProcedureRaised) {
			t.Errorf("Call() = %v, want no sentinel: the driver read no engine error"+
				" to label, so one arriving here means the driver improved", err)
		}
		// Neither is it an outage. A session was established; what happened after
		// that is simply not known here.
		if errors.Is(err, oracle.ErrUnavailable) {
			t.Errorf("Call() = %v, want it not labelled a database failure", err)
		}

		// The connection was closed rather than pooled, which with a pool of one
		// leaves nothing behind at all.
		if got := db.DB().Stats().OpenConnections; got != 0 {
			t.Errorf("Stats().OpenConnections = %d, want 0:"+
				" the broken session went back into the pool", got)
		}

		// The assertion that matters. This runs on a connection of its own and must
		// answer its own question, not repeat the ORA-20002 above.
		var got int
		for rows, err := range db.Query(t.Context(), "SELECT 7 FROM dual") {
			if err != nil {
				t.Fatalf("the next statement = %v, want a row:"+
					" it was handed the failed call's error", err)
			}
			if err := rows.Scan(&got); err != nil {
				t.Fatalf("Scan() = %v, want nil", err)
			}
		}
		if got != 7 {
			t.Errorf("the next statement read %d, want 7", got)
		}
	})

	t.Run("an injected deadline bounds a procedure call", func(t *testing.T) {
		short := reachable
		short.QueryTimeout = time.Second
		db := newClient(t, short)
		proc := createProcedure(t, db, "sqlbridge_slow_proc",
			"AS n NUMBER; BEGIN SELECT COUNT(*) INTO n FROM "+slowJoin+"; END;")

		// t.Context carries no deadline of its own, so the one that fires is the
		// injected one. A driver-level timeout would arrive as a driver error.
		start := time.Now()
		err := db.Call(t.Context(), proc)
		elapsed := time.Since(start)

		if !errors.Is(err, context.DeadlineExceeded) {
			t.Fatalf("Call() = %v, want it to match context.DeadlineExceeded", err)
		}
		if elapsed > 5*time.Second {
			t.Errorf("Call() took %v, want it bounded by the 1s QueryTimeout", elapsed)
		}
		if got := db.DB().Stats().InUse; got != 0 {
			t.Errorf("Stats().InUse = %d, want 0: the connection was not released", got)
		}
	})

	// The cursor path reaches the engine twice and holds a connection of its own
	// across both, so the deadline is asserted on it separately. This is the half
	// it reaches: the block that opens the cursor is an ordinary statement, and a
	// procedure that spends its time before OPEN is cut like any other.
	t.Run("an injected deadline bounds the block that opens a cursor", func(t *testing.T) {
		short := reachable
		short.QueryTimeout = time.Second
		db := newClient(t, short)
		proc := createProcedure(t, db, "sqlbridge_slow_before_cursor",
			"(result OUT SYS_REFCURSOR) AS n NUMBER; BEGIN"+
				" SELECT COUNT(*) INTO n FROM "+slowJoin+";"+
				" OPEN result FOR SELECT 1 AS n FROM dual; END;")

		start := time.Now()
		err := db.Call(t.Context(), proc, oracle.Cursor("result", func(rows *sql.Rows) error {
			for rows.Next() {
			}
			return rows.Err()
		}))
		elapsed := time.Since(start)

		if !errors.Is(err, context.DeadlineExceeded) {
			t.Fatalf("Call() = %v, want it to match context.DeadlineExceeded", err)
		}
		if elapsed > 5*time.Second {
			t.Errorf("Call() took %v, want it bounded by the 1s QueryTimeout", elapsed)
		}
		if got := db.DB().Stats().InUse; got != 0 {
			t.Errorf("Stats().InUse = %d, want 0: the pinned connection was not released", got)
		}
	})

	// And this is the half it does not reach, pinned here rather than only
	// written down. go_ora.WrapRefCursor takes a context and passes it only to the
	// call that wraps the rows; RefCursor.Query, which does the fetching, takes
	// none and arms nothing that watches one. A deadline expiring during that
	// fetch is therefore noticed when the fetch finishes rather than when it
	// expires, and the call overruns by however long the rows took.
	//
	// A failure here — an elapsed time near the deadline rather than near the
	// sleep — means the driver started honouring the context, which is the prompt
	// to delete this subtest and the warning on Cursor that goes with it.
	t.Run("an injected deadline does not reach a cursor's first fetch", func(t *testing.T) {
		short := reachable
		short.QueryTimeout = time.Second
		db := newClient(t, short)
		// A sleep rather than work, because this is the one case where nothing is
		// trying to cancel it: what is being measured is a fetch running to
		// completion long after the deadline that should have stopped it.
		fn := createFunction(t, db, "sqlbridge_slow_row",
			"(n IN NUMBER) RETURN NUMBER AS BEGIN DBMS_SESSION.SLEEP(5); RETURN n; END;")
		proc := createProcedure(t, db, "sqlbridge_slow_fetch",
			"(result OUT SYS_REFCURSOR) AS BEGIN OPEN result FOR"+
				" SELECT "+fn+"(level) AS n FROM dual CONNECT BY level <= 1; END;")

		start := time.Now()
		// Whether this reports the deadline or the row it fetched is a race between
		// the fetch finishing and the context's watcher closing the rows behind it,
		// so neither is asserted. The time it took is the point.
		_ = db.Call(t.Context(), proc, oracle.Cursor("result", func(rows *sql.Rows) error {
			for rows.Next() {
			}
			return rows.Err()
		}))
		elapsed := time.Since(start)

		if elapsed < 4*time.Second {
			t.Errorf("Call() took %v, want it to have run past its 1s deadline for the"+
				" length of the 5s fetch: the driver now honours the context", elapsed)
		}
		if got := db.DB().Stats().InUse; got != 0 {
			t.Errorf("Stats().InUse = %d, want 0: the pinned connection was not released", got)
		}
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

	t.Run("a transaction commits when its function returns nil", func(t *testing.T) {
		db := newClient(t, reachable)
		table := createTable(t, db, "sqlbridge_tx_commit")

		if err := db.Tx(t.Context(), nil, func(ctx context.Context, tx *oracle.Tx) error {
			_, err := tx.Exec(ctx, "INSERT INTO "+table+" (id, name) VALUES (1, 'a')")
			return err
		}); err != nil {
			t.Fatalf("Tx() = %v, want nil", err)
		}

		if got := countRows(t, db, table); got != 1 {
			t.Errorf("%s holds %d rows, want 1: the transaction did not commit", table, got)
		}
		assertConnectionReturned(t, db)
	})

	// The caller's error comes back as they wrote it, so their own sentinel
	// survives a rollback rather than being relabelled as a database failure.
	t.Run("a transaction rolls back and returns its function's error unchanged", func(t *testing.T) {
		db := newClient(t, reachable)
		table := createTable(t, db, "sqlbridge_tx_rollback")

		refused := errors.New("the caller changed their mind")
		err := db.Tx(t.Context(), nil, func(ctx context.Context, tx *oracle.Tx) error {
			if _, err := tx.Exec(ctx, "INSERT INTO "+table+" (id, name) VALUES (1, 'a')"); err != nil {
				return err
			}
			return refused
		})

		if !errors.Is(err, refused) {
			t.Fatalf("Tx() = %v, want the caller's own error", err)
		}
		if got := countRows(t, db, table); got != 0 {
			t.Errorf("%s holds %d rows, want 0: the transaction did not roll back", table, got)
		}
		assertConnectionReturned(t, db)
	})

	t.Run("a panic rolls the transaction back and then continues", func(t *testing.T) {
		db := newClient(t, reachable)
		table := createTable(t, db, "sqlbridge_tx_panic")

		func() {
			defer func() {
				if recover() == nil {
					t.Error("Tx() swallowed the panic, want it to continue past the rollback")
				}
			}()

			_ = db.Tx(t.Context(), nil, func(ctx context.Context, tx *oracle.Tx) error {
				if _, err := tx.Exec(ctx, "INSERT INTO "+table+" (id, name) VALUES (1, 'a')"); err != nil {
					t.Errorf("Exec() = %v, want nil", err)
				}
				panic("the caller's own panic")
			})
		}()

		if got := countRows(t, db, table); got != 0 {
			t.Errorf("%s holds %d rows, want 0: the panic did not roll back", table, got)
		}
		assertConnectionReturned(t, db)
	})

	// A transaction is already one session's work, which is the whole of what
	// DB.Call opens a connection for. The cursor therefore needs nothing extra
	// here, and this is the subtest that proves it rather than assuming it.
	t.Run("a cursor is read inside a transaction", func(t *testing.T) {
		db := newClient(t, reachable)
		proc := createProcedure(t, db, "sqlbridge_tx_cursor",
			"(result OUT SYS_REFCURSOR) AS "+
				"BEGIN OPEN result FOR SELECT level AS n FROM dual CONNECT BY level <= 3; END;")

		var got []int
		if err := db.Tx(t.Context(), nil, func(ctx context.Context, tx *oracle.Tx) error {
			return tx.Call(ctx, proc, oracle.Cursor("result", func(rows *sql.Rows) error {
				for rows.Next() {
					var n int
					if err := rows.Scan(&n); err != nil {
						return err
					}
					got = append(got, n)
				}
				return rows.Err()
			}))
		}); err != nil {
			t.Fatalf("Tx.Call() = %v, want nil", err)
		}

		if want := []int{1, 2, 3}; !slices.Equal(got, want) {
			t.Errorf("the row sink read %v, want %v", got, want)
		}
		assertConnectionReturned(t, db)
	})

	// The restriction that keeps a poisoned connection out of the pool. A wrapped
	// transaction carries no *sql.Conn to condemn, so the cursor is refused rather
	// than run without the repair the next subtest depends on.
	t.Run("a cursor on a wrapped transaction is rejected before any work", func(t *testing.T) {
		db := newClient(t, reachable)
		table := createTable(t, db, "sqlbridge_tx_wrapped")
		proc := createProcedure(t, db, "sqlbridge_tx_wrapped_cursor",
			"(result OUT SYS_REFCURSOR) AS "+
				"BEGIN OPEN result FOR SELECT level AS n FROM dual CONNECT BY level <= 3; END;")

		tx, err := db.DB().BeginTx(t.Context(), nil)
		if err != nil {
			t.Fatalf("BeginTx() = %v, want a transaction", err)
		}
		defer tx.Rollback()

		read := false
		err = db.WrapTx(tx).Call(t.Context(), proc, oracle.Cursor("result", func(*sql.Rows) error {
			read = true
			return nil
		}))
		if !errors.Is(err, oracle.ErrInvalidConfig) {
			t.Fatalf("WrapTx().Call() = %v, want it to match ErrInvalidConfig", err)
		}
		if read {
			t.Error("the row sink ran, want the call refused before any I/O")
		}

		// The transaction is untouched and still the caller's to use.
		if _, err := db.WrapTx(tx).Exec(t.Context(),
			"INSERT INTO "+table+" (id, name) VALUES (1, 'a')"); err != nil {
			t.Errorf("WrapTx().Exec() = %v, want nil: the refusal ended the transaction", err)
		}
	})

	// The transaction counterpart of the poisoned-session case above, and the
	// reason DB.Tx holds a connection at all. The condemnation cannot happen while
	// the transaction holds the session, so it happens after the rollback, and
	// this is what proves it still happens.
	t.Run("a cursor failing inside a transaction does not poison the next statement", func(t *testing.T) {
		single := reachable
		single.MaxOpenConns = 1
		db := newClient(t, single)
		fn := createFunction(t, db, "sqlbridge_tx_refuse",
			"(n IN NUMBER) RETURN NUMBER AS BEGIN"+
				" IF n > 1 THEN RAISE_APPLICATION_ERROR(-20002, 'not eligible after all'); END IF;"+
				" RETURN n; END;")
		proc := createProcedure(t, db, "sqlbridge_tx_cursor_raises",
			"(result OUT SYS_REFCURSOR) AS BEGIN OPEN result FOR"+
				" SELECT "+fn+"(level) AS n FROM dual CONNECT BY level <= 3; END;")

		err := db.Tx(t.Context(), nil, func(ctx context.Context, tx *oracle.Tx) error {
			return tx.Call(ctx, proc, oracle.Cursor("result", func(rows *sql.Rows) error {
				for rows.Next() {
				}
				return rows.Err()
			}))
		})
		if err == nil {
			t.Fatal("Tx.Call() = nil, want the raised error to stop the read")
		}

		// The connection was closed rather than pooled, which with a pool of one
		// leaves nothing behind at all.
		if got := db.DB().Stats().OpenConnections; got != 0 {
			t.Errorf("Stats().OpenConnections = %d, want 0:"+
				" the broken session went back into the pool", got)
		}

		// The assertion that matters. This runs on a connection of its own and must
		// answer its own question, not repeat the ORA-20002 above.
		var got int
		for rows, err := range db.Query(t.Context(), "SELECT 7 FROM dual") {
			if err != nil {
				t.Fatalf("the next statement = %v, want a row:"+
					" it was handed the failed call's error", err)
			}
			if err := rows.Scan(&got); err != nil {
				t.Fatalf("Scan() = %v, want nil", err)
			}
		}
		if got != 7 {
			t.Errorf("the next statement read %d, want 7", got)
		}
	})

	t.Run("a raised error inside a transaction is still procedure-raised", func(t *testing.T) {
		db := newClient(t, reachable)
		proc := createProcedure(t, db, "sqlbridge_tx_raises",
			"AS BEGIN RAISE_APPLICATION_ERROR(-20001, 'not eligible'); END;")

		err := db.Tx(t.Context(), nil, func(ctx context.Context, tx *oracle.Tx) error {
			return tx.Call(ctx, proc)
		})
		if !errors.Is(err, oracle.ErrProcedureRaised) {
			t.Fatalf("Tx.Call() = %v, want it to match ErrProcedureRaised", err)
		}
		assertConnectionReturned(t, db)
	})
}

// countRows reports how many rows table holds, read on the pool rather than in
// any transaction, so that an uncommitted write is not counted.
func countRows(t *testing.T, db *oracle.DB, table string) int {
	t.Helper()

	count := -1
	for rows, err := range db.Query(context.Background(), "SELECT COUNT(*) FROM "+table) {
		if err != nil {
			t.Fatalf("counting %s = %v, want a count", table, err)
		}
		if err := rows.Scan(&count); err != nil {
			t.Fatalf("Scan() = %v, want nil", err)
		}
	}
	return count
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

// createProcedure creates the named procedure from body — everything a CREATE
// PROCEDURE statement carries after its name, parameter list and all — and drops
// it when the test finishes, so that subtests sharing one container do not share
// state.
//
// The statement is assembled here rather than parameterised because a procedure
// definition cannot be a parameter. Every part of it is a test-supplied constant.
func createProcedure(t *testing.T, db *oracle.DB, name, body string) string {
	t.Helper()

	define(t, db, "CREATE PROCEDURE "+name+" "+body)
	dropAtEnd(t, db, "DROP PROCEDURE "+name)
	return name
}

// createFunction is createProcedure for a function, which the tests need only so
// that a cursor can select something that raises partway through its rows.
func createFunction(t *testing.T, db *oracle.DB, name, body string) string {
	t.Helper()

	define(t, db, "CREATE FUNCTION "+name+" "+body)
	dropAtEnd(t, db, "DROP FUNCTION "+name)
	return name
}

// createPackage creates the named package from its declaration and its body —
// each being what the CREATE statement carries after AS — and drops it when the
// test finishes. A packaged procedure is the shape most Oracle procedures take,
// so calling one is worth proving on the real thing.
//
// The two statements share one drop, because dropping the package takes the body
// with it.
func createPackage(t *testing.T, db *oracle.DB, name, declaration, body string) string {
	t.Helper()

	define(t, db, "CREATE PACKAGE "+name+" AS "+declaration+" END "+name+";")
	dropAtEnd(t, db, "DROP PACKAGE "+name)
	define(t, db, "CREATE PACKAGE BODY "+name+" AS "+body+" END "+name+";")
	return name
}

// define runs a DDL statement, which cannot be parameterised: every part of one
// here is a test-supplied constant.
func define(t *testing.T, db *oracle.DB, statement string) {
	t.Helper()

	if _, err := db.Exec(t.Context(), statement); err != nil {
		t.Fatalf("running %.40q = %v, want nil", statement, err)
	}
}

// dropAtEnd undoes a definition when the test finishes, so that subtests sharing
// one container do not share state.
func dropAtEnd(t *testing.T, db *oracle.DB, drop string) {
	t.Helper()

	t.Cleanup(func() {
		// t.Context is already cancelled by the time cleanups run. This cleanup is
		// registered after the client's own, so it runs before the pool closes.
		if _, err := db.Exec(context.Background(), drop); err != nil {
			t.Errorf("running %q = %v, want nil", drop, err)
		}
	})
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
