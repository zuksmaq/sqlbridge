package oracle

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"fmt"
	"iter"
	"time"

	oracledriver "github.com/sijms/go-ora/v2"
	oraclenet "github.com/sijms/go-ora/v2/network"

	"github.com/zuksmaq/sqlbridge/internal/pool"
)

// executor is what an operation runs on. *sql.DB, *sql.Conn and *sql.Tx all
// satisfy it as they stand, which is what lets the pool, a pinned connection and
// a transaction share one implementation of each operation rather than growing
// three that can drift.
//
// Its QueryContext is also go-ora's Querier, the single method WrapRefCursor
// takes, so an executor is enough to read a cursor as well as to open one.
type executor interface {
	QueryContext(ctx context.Context, query string, args ...any) (*sql.Rows, error)
	ExecContext(ctx context.Context, query string, args ...any) (sql.Result, error)
}

// Query runs query for the rows it returns, yielding the same *sql.Rows once per
// row for the caller to scan.
//
// There is no Close to forget. The iterator releases the rows however iteration
// ends — exhausted, break, return, or a panic in the loop body — and the
// connection goes back to the pool with them. This is the guarantee in ADR-0004
// and the reason this package exists.
//
// A failure arrives as the second value, with the first nil, and iteration then
// stops. A query that fails before yielding anything therefore reports its error
// on the first iteration rather than at the call site, which is a real wart of
// this shape: Query cannot be error-checked where it is called, and a caller who
// never ranges over the iterator never learns the query failed. Reach for
// DB().QueryContext if that trade is wrong for a particular call site.
//
// Nothing runs until the iterator is ranged over, and ranging over it twice runs
// query twice.
//
// ctx bounds the whole operation, including the time the caller spends reading
// rows, since the driver's own timeouts are off and context is the only
// authority. When ctx carries no deadline the resolved QueryTimeout applies
// instead, so a careless call cannot wait forever on a silently dead socket.
func (d *DB) Query(ctx context.Context, query string, args ...any) iter.Seq2[*sql.Rows, error] {
	return runQuery(ctx, d.db, d.queryTimeout, query, args...)
}

// Exec runs command for its effect on data and reports how many rows it
// affected, so that an update which matched nothing can be told from one that
// worked.
//
// The count is the server's answer rather than this package's, and it reaches
// past an anonymous PL/SQL block to what the block's contents changed rather
// than reporting nothing for the block itself.
//
// ctx bounds the operation, and the resolved QueryTimeout applies when ctx
// carries no deadline of its own.
func (d *DB) Exec(ctx context.Context, command string, args ...any) (int64, error) {
	return runExec(ctx, d.db, d.queryTimeout, command, args...)
}

// Call runs the stored procedure name, passing params by name, and reports only
// an error, because everything a call produces — output parameters, rows — is
// expressed as a parameter instead of as a return value.
//
// name is a procedure or a packaged procedure, optionally schema-qualified, and
// never SQL. This package synthesises the anonymous block that calls it, in named
// parameter notation, so no caller writes BEGIN or END. That the name is written
// into a block rather than issued as an RPC the way SQL Server's is has one
// consequence a caller sees: a name that is not an ordinary Oracle identifier is
// rejected rather than quoted through.
//
// Output parameters are populated when Call returns without error, with no
// intervening step. Oracle sends them with the call's reply rather than after its
// rows, so unlike SQL Server there is no drain standing between a caller and
// their values, and a cursor's rows can be left half-read without costing
// anything.
//
// A malformed call is reported as ErrInvalidConfig before any I/O: a nil
// destination, more than one cursor, a duplicated parameter name, or a name —
// the procedure's or a parameter's — that is not an identifier.
//
// A failure the procedure raised on purpose with RAISE_APPLICATION_ERROR arrives
// as ErrProcedureRaised, distinguishable from the infrastructure failing, so that
// a business rejection is not logged as an outage. That holds however the failure
// reaches here, including a row sink that relays it by returning rows.Err(). An
// error the row sink raised itself is the caller's own and carries no sentinel.
//
// The one failure that arrives unlabelled is one raised while the cursor's rows
// are being fetched, because this driver stops reading at the break and never
// reads the engine's account of it. Nothing is guessed in its place, and the
// connection is closed rather than returned to the pool, since what is unread
// stays on the session and would otherwise reach the next caller's statement.
//
// ctx bounds the whole call, including the time the row sink spends reading, and
// the resolved QueryTimeout applies when ctx carries no deadline of its own. A
// cursor's first fetch is the one exception this package cannot close, and Cursor
// documents it.
func (d *DB) Call(ctx context.Context, name string, params ...Param) error {
	c, err := assemble(name, params)
	if err != nil {
		return err
	}

	ctx, cancel := pool.EnsureDeadline(ctx, d.queryTimeout)
	defer cancel()

	// A command rather than a query, because a block returns no result set: what
	// a procedure returns arrives as an out parameter, a cursor included.
	//
	// Through the pool rather than on a connection of its own, so that a call
	// without a cursor keeps the bad-connection retry database/sql does for a
	// pooled statement and this package has no business duplicating.
	if c.sink == nil {
		return runBlock(ctx, d.db, c)
	}

	// A cursor is a handle into the session that opened it and means nothing on
	// any other, so from the block that opens it to the last row read is one
	// connection's work. The pool hands out a connection per statement otherwise,
	// which for the two statements below would be two different sessions and a
	// cursor the second has never heard of.
	//
	// A transaction is already pinned to one connection, which is why Tx.Call
	// needs none of this and reads its cursor on the transaction itself.
	conn, err := d.db.Conn(ctx)
	if err != nil {
		return classify(ctx, err)
	}
	// What returns that connection, however this call ends — including a panic in
	// the row sink. Registered after cancel so that it runs before it, releasing
	// the connection while its context is still live. Its error is dropped
	// because a pool that will not take a connection back is not something a
	// caller can act on.
	defer conn.Close()

	err = callWithCursor(ctx, conn, c)
	if sessionIsBroken(err) {
		discardBrokenSession(conn)
	}
	return err
}

// runQuery is Query's body, shared with Tx.Query. See Query for the contract.
func runQuery(ctx context.Context, ex executor, timeout time.Duration,
	query string, args ...any) iter.Seq2[*sql.Rows, error] {
	return func(yield func(*sql.Rows, error) bool) {
		ctx, cancel := pool.EnsureDeadline(ctx, timeout)
		defer cancel()

		rows, err := ex.QueryContext(ctx, query, args...)
		if err != nil {
			yield(nil, classify(ctx, err))
			return
		}
		// The whole point: this runs however the loop below ends, including on a
		// panic unwinding through yield, and it is what returns the connection.
		// Registered after cancel so that it runs before it, releasing the rows
		// while their context is still live.
		//
		// Cancelling the injected deadline would eventually close the rows too,
		// since database/sql watches the context, but only on another goroutine
		// and only when a deadline was injected in the first place. This close is
		// the one that makes the release synchronous and unconditional.
		//
		// On a transaction it is doing more than returning a connection: open rows
		// pin the transaction, so a commit before this ran would block rather than
		// leak.
		//
		// Its error is dropped because it is not lost: database/sql folds a close
		// failure into rows.Err(), which is reported below.
		defer rows.Close()

		for rows.Next() {
			if !yield(rows, nil) {
				return
			}
		}

		if err := rows.Err(); err != nil {
			yield(nil, classify(ctx, err))
		}
	}
}

// runExec is Exec's body, shared with Tx.Exec. See Exec for the contract.
func runExec(ctx context.Context, ex executor, timeout time.Duration,
	command string, args ...any) (int64, error) {
	ctx, cancel := pool.EnsureDeadline(ctx, timeout)
	defer cancel()

	result, err := ex.ExecContext(ctx, command, args...)
	if err != nil {
		return 0, classify(ctx, err)
	}

	affected, err := result.RowsAffected()
	if err != nil {
		// Unreachable with this driver, which never fails here, but the count is
		// not ours to invent if that changes. No sentinel: the command already
		// ran, so this is not an engine failure a caller could branch on.
		return 0, fmt.Errorf("sqlbridge: reading the affected row count: %w", err)
	}
	return affected, nil
}

// runBlock runs a call's block for a procedure that returns no cursor, which is
// everything the call needs when there is no result set to read.
func runBlock(ctx context.Context, ex executor, c *call) error {
	if _, err := ex.ExecContext(ctx, c.block, c.args...); err != nil {
		return classify(ctx, err)
	}
	return nil
}

// callWithCursor runs the block and hands the procedure's result set to the row
// sink, which together are everything the pinned executor is held for. Both
// halves run on the one session: the cursor the first opens is a handle into
// that session and the second reads it there.
//
// ex is a connection or a transaction, never the pool, because the pool would
// hand the two statements different sessions.
//
// Every failure the session could be left unusable by comes out of here, which
// is what lets its caller decide about the connection in one place.
func callWithCursor(ctx context.Context, ex executor, c *call) error {
	if _, err := ex.ExecContext(ctx, c.block, c.args...); err != nil {
		return classify(ctx, err)
	}

	rows, err := oracledriver.WrapRefCursor(ctx, ex, &c.cursor)
	if err != nil {
		return classify(ctx, err)
	}
	// A safety net for the early returns below and for a panic in the row sink.
	// Close is idempotent, so the explicit one further down still reports its
	// error rather than losing it to this. It also means the rows are closed
	// before the caller decides what to do with the connection.
	defer rows.Close()

	if err := c.sink(rows); err != nil {
		return classifySink(ctx, c.procedure, err)
	}
	// Whatever the row sink left unread is discarded here rather than drained:
	// the output parameters already arrived with the call, so nothing waits on
	// these rows the way SQL Server's do.
	if err := rows.Close(); err != nil {
		return classify(ctx, err)
	}
	return classify(ctx, rows.Err())
}

// sessionIsBroken reports whether err left the session unusable — the one failure
// this package has to clean up after by hand.
//
// go-ora v2.9.0 recovers from a broken connection everywhere it can happen except
// a cursor's first fetch, where RefCursor.Query reports network.ErrConnReset and
// reads no further. The engine's account of the failure — most often an ORA-20xxx
// a procedure raised while its rows were being fetched — is still sitting on the
// session, and a connection returned to the pool in that state hands it to
// whatever statement runs next, on a caller with nothing to do with it. That is a
// worse failure than the one that caused it, so the connection is not reused.
func sessionIsBroken(err error) bool {
	return err != nil && errors.Is(err, oraclenet.ErrConnReset)
}

// discardBrokenSession closes conn's connection instead of letting it back into
// the pool, for the failure sessionIsBroken describes.
//
// It must not run while a transaction is open on conn, because it takes the
// driver's connection out from under whatever holds it. DB.Tx therefore rolls
// back first and condemns afterwards.
//
// The cost is a reconnect, the same price ADR-0003 already records for a
// timed-out statement, and it is paid only on a failure. A driver that recovers
// here would make this dead code, which the integration suite is written to
// notice.
func discardBrokenSession(conn *sql.Conn) {
	// How database/sql is told a connection is not reusable: Raw releases the
	// driver's connection with whatever the callback returns, and ErrBadConn is
	// the error that closes it rather than pooling it.
	//
	// The error dropped here is the one Raw hands back, which for this callback is
	// the ErrBadConn just returned, or ErrConnDone if the connection is already
	// gone. Neither says anything the caller does not already know from the
	// failure being reported to them, and the connection is out of the pool either
	// way.
	_ = conn.Raw(func(any) error { return driver.ErrBadConn })
}
