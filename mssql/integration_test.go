//go:build integration

package mssql_test

import (
	"context"
	"database/sql"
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

	t.Run("a procedure receives input and returns output parameters", func(t *testing.T) {
		db := newClient(t, reachable)
		proc := createProcedure(t, db, "sqlbridge_sum",
			"@a INT, @b INT, @total INT OUTPUT, @label NVARCHAR(50) OUTPUT AS "+
				"SELECT @total = @a + @b, @label = N'summed'")

		var (
			total int
			// A string destination needs no declared size on this engine, unlike
			// Oracle's: an empty one is sent as nvarchar(max) and holds whatever
			// comes back.
			label string
		)
		if err := db.Call(t.Context(), proc,
			mssql.In("a", 2),
			mssql.In("b", 3),
			mssql.Out("total", &total),
			mssql.Out("label", &label)); err != nil {
			t.Fatalf("Call() = %v, want nil", err)
		}

		// Read here and nowhere else: immediately on return, with no intervening
		// step. That is the guarantee, and these lines are the test of it.
		if total != 5 {
			t.Errorf("@total = %d, want 5", total)
		}
		if label != "summed" {
			t.Errorf("@label = %q, want %q", label, "summed")
		}
		assertConnectionReturned(t, db)
	})

	// The case the row-sink design exists for. SQL Server does not send an output
	// parameter until the result set has been read, so a caller who read @count
	// without draining the rows first would see 0 and no error at all.
	t.Run("a procedure returning both rows and output parameters", func(t *testing.T) {
		db := newClient(t, reachable)
		proc := createProcedure(t, db, "sqlbridge_rows_and_out",
			"@count INT OUTPUT AS "+
				"SELECT n FROM (VALUES (1), (2), (3)) AS t(n) ORDER BY n; "+
				"SET @count = 3")

		var (
			count int
			got   []int
		)
		if err := db.Call(t.Context(), proc,
			mssql.Out("count", &count),
			mssql.Rows(func(rows *sql.Rows) error {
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
		if count != 3 {
			t.Errorf("@count = %d, want 3 immediately on return", count)
		}
		assertConnectionReturned(t, db)
	})

	// The premise the two subtests above rest on, pinned against the engine and the
	// driver rather than believed, by making the same call through the raw pool the
	// way a caller who skipped Call would have to.
	//
	// Two separate facts, and Call needs both halves of its work to cover them: an
	// output parameter reads zero for as long as the rows are open, and the return
	// status stays zero unless every row is read, because this driver's Close
	// finishes reading the response — which lands the output parameters — but
	// discards the return status on the way past.
	//
	// A failure here means the premise moved, most likely under a driver upgrade,
	// not that Call is broken. Read it as a prompt to revisit why Call drains.
	t.Run("the raw pool shows what Call is for", func(t *testing.T) {
		db := newClient(t, reachable)
		proc := createProcedure(t, db, "sqlbridge_raw_pool",
			"@count INT OUTPUT AS "+
				"SELECT n FROM (VALUES (1), (2), (3)) AS t(n) ORDER BY n; "+
				"SET @count = 3; RETURN 9")

		var (
			count  int
			status mssqldriver.ReturnStatus
		)
		rows, err := db.DB().QueryContext(t.Context(), proc,
			sql.Named("count", sql.Out{Dest: &count}), &status)
		if err != nil {
			t.Fatalf("QueryContext() = %v, want rows", err)
		}

		// The mistake in full: reading an output parameter while the rows that have
		// to be read first are still sitting there unread. No error, just a zero.
		if count != 0 {
			t.Errorf("@count = %d with the rows still open, want 0:"+
				" the trap Call exists to remove is no longer there", count)
		}

		if err := rows.Close(); err != nil {
			t.Fatalf("Close() = %v, want nil", err)
		}
		if count != 3 {
			t.Errorf("@count = %d once the response was finished, want 3", count)
		}
		// Closing is not reading, and the return status is the answer that needs the
		// reading. This is what the drain in Call earns that a Close cannot.
		if status != 0 {
			t.Errorf("the return status = %d without a single row read, want 0:"+
				" the drain in Call is no longer what earns it", status)
		}
	})

	t.Run("every result set is drained, not only the first", func(t *testing.T) {
		db := newClient(t, reachable)
		proc := createProcedure(t, db, "sqlbridge_two_sets",
			"@total INT OUTPUT AS "+
				"SELECT n FROM (VALUES (1), (2)) AS t(n) ORDER BY n; "+
				"SELECT n FROM (VALUES (3), (4), (5)) AS t(n) ORDER BY n; "+
				"SET @total = 5")

		var (
			total int
			sets  int
			got   []int
		)
		if err := db.Call(t.Context(), proc,
			mssql.Out("total", &total),
			mssql.Rows(func(rows *sql.Rows) error {
				sets++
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

		if sets != 2 {
			t.Errorf("the row sink was called %d times, want 2, once per result set", sets)
		}
		if want := []int{1, 2, 3, 4, 5}; !slices.Equal(got, want) {
			t.Errorf("the row sink read %v, want %v", got, want)
		}
		if total != 5 {
			t.Errorf("@total = %d, want 5 immediately on return", total)
		}
		assertConnectionReturned(t, db)
	})

	// A row sink is free to stop reading: Call reads the rest, because on this
	// engine an unread row is an output parameter that has not been sent yet.
	t.Run("a row sink that stops early still leaves the output parameters valid", func(t *testing.T) {
		db := newClient(t, reachable)
		proc := createProcedure(t, db, "sqlbridge_partial",
			"@count INT OUTPUT AS "+manyRowsQuery+"; SET @count = 10")

		var (
			count int
			read  int
		)
		if err := db.Call(t.Context(), proc,
			mssql.Out("count", &count),
			mssql.Rows(func(rows *sql.Rows) error {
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
		if count != 10 {
			t.Errorf("@count = %d, want 10: Call did not finish the drain", count)
		}
		assertConnectionReturned(t, db)
	})

	t.Run("a procedure with no row sink still drains its rows", func(t *testing.T) {
		db := newClient(t, reachable)
		proc := createProcedure(t, db, "sqlbridge_unread",
			"@count INT OUTPUT AS "+manyRowsQuery+"; SET @count = 10")

		var count int
		if err := db.Call(t.Context(), proc, mssql.Out("count", &count)); err != nil {
			t.Fatalf("Call() = %v, want nil", err)
		}

		if count != 10 {
			t.Errorf("@count = %d, want 10: the rows nobody asked for were not drained", count)
		}
		assertConnectionReturned(t, db)
	})

	t.Run("an in-out parameter is revised in place", func(t *testing.T) {
		db := newClient(t, reachable)
		proc := createProcedure(t, db, "sqlbridge_double",
			"@n INT OUTPUT AS SET @n = @n * 2")

		n := 21
		if err := db.Call(t.Context(), proc, mssql.InOut("n", &n)); err != nil {
			t.Fatalf("Call() = %v, want nil", err)
		}

		if n != 42 {
			t.Errorf("@n = %d, want 42: the value passed in was not revised", n)
		}
		assertConnectionReturned(t, db)
	})

	t.Run("a return status is retrievable", func(t *testing.T) {
		db := newClient(t, reachable)
		proc := createProcedure(t, db, "sqlbridge_status", "AS RETURN 7")

		var status int32
		if err := db.Call(t.Context(), proc, mssql.ReturnStatus(&status)); err != nil {
			t.Fatalf("Call() = %v, want nil", err)
		}

		if status != 7 {
			t.Errorf("the return status = %d, want 7", status)
		}
		assertConnectionReturned(t, db)
	})

	t.Run("a return status arrives alongside rows and output parameters", func(t *testing.T) {
		db := newClient(t, reachable)
		proc := createProcedure(t, db, "sqlbridge_everything",
			"@count INT OUTPUT AS "+
				"SELECT n FROM (VALUES (1), (2)) AS t(n) ORDER BY n; "+
				"SET @count = 2; RETURN 9")

		var (
			count  int
			status int32
			rows   int
		)
		if err := db.Call(t.Context(), proc,
			mssql.Out("count", &count),
			mssql.ReturnStatus(&status),
			mssql.Rows(func(r *sql.Rows) error {
				for r.Next() {
					rows++
				}
				return r.Err()
			})); err != nil {
			t.Fatalf("Call() = %v, want nil", err)
		}

		if rows != 2 {
			t.Errorf("the row sink read %d rows, want 2", rows)
		}
		if count != 2 {
			t.Errorf("@count = %d, want 2 immediately on return", count)
		}
		if status != 9 {
			t.Errorf("the return status = %d, want 9 immediately on return", status)
		}
		assertConnectionReturned(t, db)
	})

	// The case that isolates Call's own drain from the reading a row sink happens to
	// do. Every other subtest here is satisfied by closing the rows, because this
	// driver finishes reading the response on close and the output parameters land
	// with it — a row sink that reads everything hides the difference entirely.
	//
	// The return status is the answer that closing does not produce, so asking for
	// one over a result set that nobody reads is the one call that fails outright
	// without the drain in Call.
	t.Run("a return status over rows nobody reads still arrives", func(t *testing.T) {
		db := newClient(t, reachable)
		proc := createProcedure(t, db, "sqlbridge_status_unread",
			"@count INT OUTPUT AS "+manyRowsQuery+"; SET @count = 10; RETURN 9")

		var (
			count  int
			status int32
		)
		if err := db.Call(t.Context(), proc,
			mssql.Out("count", &count),
			mssql.ReturnStatus(&status)); err != nil {
			t.Fatalf("Call() = %v, want nil", err)
		}

		if count != 10 {
			t.Errorf("@count = %d, want 10", count)
		}
		if status != 9 {
			t.Errorf("the return status = %d, want 9: the rows were not drained", status)
		}
		assertConnectionReturned(t, db)
	})

	// The same, with a row sink that reads one row and stops, since a caller who
	// takes only what they need must not lose the return status by doing so.
	t.Run("a return status survives a row sink that stops early", func(t *testing.T) {
		db := newClient(t, reachable)
		proc := createProcedure(t, db, "sqlbridge_status_partial",
			"AS "+manyRowsQuery+"; RETURN 9")

		var status int32
		read := 0
		if err := db.Call(t.Context(), proc,
			mssql.ReturnStatus(&status),
			mssql.Rows(func(rows *sql.Rows) error {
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
		if status != 9 {
			t.Errorf("the return status = %d, want 9: the rest of the rows were not drained", status)
		}
		assertConnectionReturned(t, db)
	})

	t.Run("a row sink's error stops the drain and is returned wrapped", func(t *testing.T) {
		db := newClient(t, reachable)
		proc := createProcedure(t, db, "sqlbridge_sink_error",
			"@count INT OUTPUT AS "+manyRowsQuery+"; SET @count = 10")

		refused := errors.New("this row is not one I can use")

		var count int
		err := db.Call(t.Context(), proc,
			mssql.Out("count", &count),
			mssql.Rows(func(rows *sql.Rows) error {
				rows.Next()
				return refused
			}))
		if !errors.Is(err, refused) {
			t.Fatalf("Call() = %v, want the row sink's own error wrapped", err)
		}
		// The row sink's failure is not the engine's, so it carries no sentinel.
		if errors.Is(err, mssql.ErrUnavailable) {
			t.Error("Call() labelled the row sink's error as a database failure")
		}
		// @count is documented as not guaranteed after a row sink failed, so it is
		// not asserted here. The connection still has to come back.
		assertConnectionReturned(t, db)
	})

	t.Run("a deliberately raised error surfaces as the procedure-raised sentinel", func(t *testing.T) {
		db := newClient(t, reachable)
		proc := createProcedure(t, db, "sqlbridge_raise",
			"AS THROW 50001, 'the customer is not eligible', 1")

		err := db.Call(t.Context(), proc)
		if !errors.Is(err, mssql.ErrProcedureRaised) {
			t.Fatalf("Call() = %v, want it to match ErrProcedureRaised", err)
		}
		// Not an outage, and distinguishable from one.
		if errors.Is(err, mssql.ErrUnavailable) {
			t.Error("Call() labelled a business rejection as a database failure")
		}

		var engineErr mssqldriver.Error
		if !errors.As(err, &engineErr) {
			t.Fatalf("Call() = %v, want the driver's error wrapped underneath", err)
		}
		if engineErr.Number != 50001 {
			t.Errorf("engine error number = %d, want 50001", engineErr.Number)
		}
	})

	// A procedure that raises after its rows, which reaches the drain rather than
	// the call that starts it. The sentinel has to be the same either way.
	t.Run("an error raised after the rows is still procedure-raised", func(t *testing.T) {
		db := newClient(t, reachable)
		proc := createProcedure(t, db, "sqlbridge_raise_late",
			"AS "+manyRowsQuery+"; THROW 50002, 'not eligible after all', 1")

		err := db.Call(t.Context(), proc, mssql.Rows(func(rows *sql.Rows) error {
			for rows.Next() {
			}
			return nil
		}))
		if !errors.Is(err, mssql.ErrProcedureRaised) {
			t.Fatalf("Call() = %v, want it to match ErrProcedureRaised", err)
		}
	})

	// Ending a row sink with rows.Err() is what a reader of database/sql writes
	// without thinking about it, and it is how a procedure that raises after its
	// rows reports itself. The sentinel has to survive the trip out through the
	// sink, or the shape everybody writes is the shape that loses the distinction
	// between a business rejection and an outage.
	t.Run("a row sink relaying a raised error keeps the sentinel", func(t *testing.T) {
		db := newClient(t, reachable)
		proc := createProcedure(t, db, "sqlbridge_raise_through_sink",
			"AS "+manyRowsQuery+"; THROW 50003, 'not eligible after all', 1")

		err := db.Call(t.Context(), proc, mssql.Rows(func(rows *sql.Rows) error {
			for rows.Next() {
			}
			return rows.Err()
		}))
		if !errors.Is(err, mssql.ErrProcedureRaised) {
			t.Fatalf("Call() = %v, want it to match ErrProcedureRaised", err)
		}
		if errors.Is(err, mssql.ErrUnavailable) {
			t.Error("Call() labelled a business rejection as a database failure")
		}

		var engineErr mssqldriver.Error
		if !errors.As(err, &engineErr) {
			t.Fatalf("Call() = %v, want the driver's error wrapped underneath", err)
		}
		if engineErr.Number != 50003 {
			t.Errorf("engine error number = %d, want 50003", engineErr.Number)
		}
	})

	t.Run("an injected deadline bounds a procedure call", func(t *testing.T) {
		short := reachable
		short.QueryTimeout = time.Second
		db := newClient(t, short)
		proc := createProcedure(t, db, "sqlbridge_slow", "AS WAITFOR DELAY '00:00:10'")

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

	// The case the transaction path exists for. A procedure that guards on
	// @@TRANCOUNT cannot be reached through the pool at all, and the pair below is
	// the whole argument: refused on one path, answered on the other, with nothing
	// about the call itself changed between them.
	t.Run("a procedure requiring a transaction is refused on the pool and runs in one", func(t *testing.T) {
		db := newClient(t, reachable)
		proc := createProcedure(t, db, "sqlbridge_tx_required",
			"AS BEGIN "+
				"IF @@TRANCOUNT = 0 BEGIN "+
				"RAISERROR('The stored procedure must be executed within a transaction.', 16, 1); "+
				"RETURN; END "+
				"SELECT n FROM (VALUES (1), (2), (3)) AS t(n) ORDER BY n; END")

		readAll := func(got *[]int) mssql.Param {
			return mssql.Rows(func(r *sql.Rows) error {
				for r.Next() {
					var n int
					if err := r.Scan(&n); err != nil {
						return err
					}
					*got = append(*got, n)
				}
				return r.Err()
			})
		}

		var onThePool []int
		err := db.Call(t.Context(), proc, readAll(&onThePool))
		if !errors.Is(err, mssql.ErrProcedureRaised) {
			t.Fatalf("DB.Call() = %v, want it to match ErrProcedureRaised", err)
		}
		if len(onThePool) != 0 {
			t.Errorf("DB.Call() read %v, want nothing from a refused call", onThePool)
		}

		var inATransaction []int
		if err := db.Tx(t.Context(), nil, func(ctx context.Context, tx *mssql.Tx) error {
			return tx.Call(ctx, proc, readAll(&inATransaction))
		}); err != nil {
			t.Fatalf("Tx.Call() = %v, want nil", err)
		}
		if want := []int{1, 2, 3}; !slices.Equal(inATransaction, want) {
			t.Errorf("Tx.Call() read %v, want %v", inATransaction, want)
		}
		assertConnectionReturned(t, db)
	})

	t.Run("a transaction commits when its function returns nil", func(t *testing.T) {
		db := newClient(t, reachable)
		table := createTable(t, db, "sqlbridge_tx_commit")

		if err := db.Tx(t.Context(), nil, func(ctx context.Context, tx *mssql.Tx) error {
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
		err := db.Tx(t.Context(), nil, func(ctx context.Context, tx *mssql.Tx) error {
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

			_ = db.Tx(t.Context(), nil, func(ctx context.Context, tx *mssql.Tx) error {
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

	// The drain guarantee has to hold on this path too, and the return status is
	// the answer that only a real drain produces: asking for one over rows nobody
	// reads is the call that fails outright without it.
	t.Run("output parameters and the return status are valid on return inside a transaction", func(t *testing.T) {
		db := newClient(t, reachable)
		proc := createProcedure(t, db, "sqlbridge_tx_outputs",
			"@count INT OUTPUT AS "+
				"SELECT n FROM (VALUES (1), (2)) AS t(n) ORDER BY n; "+
				"SET @count = 2; RETURN 9")

		var (
			count  int
			status int32
		)
		if err := db.Tx(t.Context(), nil, func(ctx context.Context, tx *mssql.Tx) error {
			return tx.Call(ctx, proc, mssql.Out("count", &count), mssql.ReturnStatus(&status))
		}); err != nil {
			t.Fatalf("Tx.Call() = %v, want nil", err)
		}

		if count != 2 {
			t.Errorf("@count = %d, want 2 immediately on return", count)
		}
		if status != 9 {
			t.Errorf("the return status = %d, want 9 immediately on return", status)
		}
		assertConnectionReturned(t, db)
	})

	// Open rows pin a transaction, so this is where a missed Close costs more than
	// a connection: the commit that follows would block rather than leak. Breaking
	// out of the loop is the path that would leave them open if the iterator did
	// not close them.
	t.Run("rows left unread inside a transaction do not block the commit", func(t *testing.T) {
		db := newClient(t, reachable)
		table := createTable(t, db, "sqlbridge_tx_unread_rows")

		if err := db.Tx(t.Context(), nil, func(ctx context.Context, tx *mssql.Tx) error {
			for rows, err := range tx.Query(ctx, manyRowsQuery) {
				if err != nil {
					return err
				}
				var n int
				if err := rows.Scan(&n); err != nil {
					return err
				}
				break
			}
			_, err := tx.Exec(ctx, "INSERT INTO "+table+" (id, name) VALUES (1, 'a')")
			return err
		}); err != nil {
			t.Fatalf("Tx() = %v, want nil: the rows were still open at the commit", err)
		}

		if got := countRows(t, db, table); got != 1 {
			t.Errorf("%s holds %d rows, want 1", table, got)
		}
		assertConnectionReturned(t, db)
	})

	t.Run("a procedure raise inside a transaction is still procedure-raised", func(t *testing.T) {
		db := newClient(t, reachable)
		proc := createProcedure(t, db, "sqlbridge_tx_raises",
			"AS THROW 51000, 'not eligible', 1")

		err := db.Tx(t.Context(), nil, func(ctx context.Context, tx *mssql.Tx) error {
			return tx.Call(ctx, proc)
		})
		if !errors.Is(err, mssql.ErrProcedureRaised) {
			t.Fatalf("Tx.Call() = %v, want it to match ErrProcedureRaised", err)
		}
		assertConnectionReturned(t, db)
	})

	// A wrapped transaction is the messaging/outbox case: someone else began it and
	// they commit it, so nothing this package does may end it early.
	t.Run("a wrapped transaction stays the caller's to commit", func(t *testing.T) {
		db := newClient(t, reachable)
		table := createTable(t, db, "sqlbridge_tx_wrapped")

		tx, err := db.DB().BeginTx(t.Context(), nil)
		if err != nil {
			t.Fatalf("BeginTx() = %v, want a transaction", err)
		}
		defer tx.Rollback()

		wrapped := db.WrapTx(tx)
		if _, err := wrapped.Exec(t.Context(),
			"INSERT INTO "+table+" (id, name) VALUES (1, 'a')"); err != nil {
			t.Fatalf("WrapTx().Exec() = %v, want nil", err)
		}

		// Still open and still the caller's: a second operation through the same
		// wrapper succeeds, which it could not if this package had ended the
		// transaction. Counting on the pool is what this cannot do — the
		// uncommitted row is locked, and the count would block until the
		// deadline rather than report 0.
		if _, err := wrapped.Exec(t.Context(),
			"INSERT INTO "+table+" (id, name) VALUES (2, 'b')"); err != nil {
			t.Fatalf("WrapTx().Exec() = %v, want nil: the transaction was ended early", err)
		}

		if err := tx.Commit(); err != nil {
			t.Fatalf("Commit() = %v, want nil", err)
		}
		if got := countRows(t, db, table); got != 2 {
			t.Errorf("%s holds %d rows, want 2 after the caller commits", table, got)
		}
		assertConnectionReturned(t, db)
	})

	// The deadline covers the whole transaction rather than each operation, which
	// is what an open transaction holding locks needs. Sleeping past it between two
	// operations is the shape that a per-operation deadline would let through.
	t.Run("a deadline bounds the whole transaction and not each operation", func(t *testing.T) {
		db := newClient(t, reachable)

		ctx, cancel := context.WithTimeout(t.Context(), 500*time.Millisecond)
		defer cancel()

		err := db.Tx(ctx, nil, func(ctx context.Context, tx *mssql.Tx) error {
			if _, err := tx.Exec(ctx, "SELECT 1"); err != nil {
				return err
			}
			// Work of the caller's own, which a per-operation deadline would not
			// see, taking the transaction past the deadline it was begun under.
			time.Sleep(700 * time.Millisecond)
			_, err := tx.Exec(ctx, "SELECT 1")
			return err
		})

		if !errors.Is(err, context.DeadlineExceeded) {
			t.Fatalf("Tx() = %v, want it to match context.DeadlineExceeded", err)
		}
	})
}

// countRows reports how many rows table holds, read on the pool rather than in
// any transaction, so that an uncommitted write is not counted.
func countRows(t *testing.T, db *mssql.DB, table string) int {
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

// createProcedure creates the named procedure from body — everything a CREATE
// PROCEDURE statement carries after its name — and drops it when the test
// finishes, so that subtests sharing one container do not share state.
//
// The statement is assembled here rather than parameterised because a procedure
// definition cannot be a parameter. Every part of it is a test-supplied constant.
func createProcedure(t *testing.T, db *mssql.DB, name, body string) string {
	t.Helper()

	if _, err := db.Exec(t.Context(), "CREATE PROCEDURE "+name+" "+body); err != nil {
		t.Fatalf("creating %s = %v, want nil", name, err)
	}
	t.Cleanup(func() {
		// t.Context is already cancelled by the time cleanups run. This cleanup is
		// registered after the client's own, so it runs before the pool closes.
		if _, err := db.Exec(context.Background(), "DROP PROCEDURE "+name); err != nil {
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
