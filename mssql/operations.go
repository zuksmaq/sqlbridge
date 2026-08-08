package mssql

import (
	"context"
	"database/sql"
	"fmt"
	"iter"
	"time"

	"github.com/zuksmaq/sqlbridge/internal/pool"
)

// executor is what an operation runs on. Both *sql.DB and *sql.Tx satisfy it as
// they stand, which is what lets the pool and a transaction share one
// implementation of each operation rather than growing two that can drift.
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
// Under SET NOCOUNT ON the server sends no count at all, and this driver then
// reports 0 rather than the -1 that ADO.NET synthesises for the same case. That
// is the server declining to answer rather than an error, and it is passed
// through unchanged: this package does not know what the command was meant to
// affect. A count of 0 is therefore ambiguous under NOCOUNT — it does not mean
// the command had no effect — which is a reason not to turn NOCOUNT on in a
// command whose count you intend to read.
//
// ctx bounds the operation, and the resolved QueryTimeout applies when ctx
// carries no deadline of its own.
func (d *DB) Exec(ctx context.Context, command string, args ...any) (int64, error) {
	return runExec(ctx, d.db, d.queryTimeout, command, args...)
}

// Call runs the stored procedure name, passing params by name, and reports only
// an error, because everything a call produces — output parameters, the return
// status, rows — is expressed as a parameter instead of as a return value.
//
// name is a procedure name and never SQL. The driver issues it as an RPC, so no
// caller writes EXEC.
//
// Output parameters and the return status are populated when Call returns without
// error, with no intervening step, and that guarantee is the reason this shape
// exists. SQL Server sends an output parameter only after every row of every
// result set has been read, so reading one too early yields a zero value and no
// error at all. Call reads the rows itself — handing each result set to the row
// sink supplied by Rows, and discarding them when there is none — and only then
// returns. What is a trap in the protocol is therefore not one here.
//
// A malformed call is reported as ErrInvalidConfig before any I/O: a nil
// destination, more than one row sink, more than one return status, a duplicated
// or an empty parameter name.
//
// A failure the procedure raised on purpose arrives as ErrProcedureRaised,
// distinguishable from the infrastructure failing, so that a business rejection
// is not logged as an outage. That holds however the failure reaches here,
// including a row sink that relays it by returning rows.Err(). An error the row
// sink raised itself is the caller's own and carries no sentinel.
//
// A procedure that refuses to run outside a transaction cannot be reached this
// way, because every operation on a DB runs on the pool and commits as it goes.
// Tx.Call is the same call inside one.
//
// ctx bounds the whole call, including the time the row sink spends reading, and
// the resolved QueryTimeout applies when ctx carries no deadline of its own.
func (d *DB) Call(ctx context.Context, name string, params ...Param) error {
	return runCall(ctx, d.db, d.queryTimeout, name, params...)
}

// runQuery is Query's body, shared with Tx.Query. See Query for the contract.
func runQuery(ctx context.Context, ex executor, timeout time.Duration,
	query string, args ...any) iter.Seq2[*sql.Rows, error] {
	return func(yield func(*sql.Rows, error) bool) {
		ctx, cancel := pool.EnsureDeadline(ctx, timeout)
		defer cancel()

		rows, err := ex.QueryContext(ctx, query, args...)
		if err != nil {
			yield(nil, classify(err))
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
			yield(nil, classify(err))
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
		return 0, classify(err)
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

// runCall is Call's body, shared with Tx.Call. See Call for the contract.
func runCall(ctx context.Context, ex executor, timeout time.Duration,
	name string, params ...Param) error {
	c, err := assemble(params)
	if err != nil {
		return err
	}

	ctx, cancel := pool.EnsureDeadline(ctx, timeout)
	defer cancel()

	// A query rather than a command, because a procedure may return result sets
	// and because reading them is what makes the output parameters arrive.
	rows, err := ex.QueryContext(ctx, name, c.args...)
	if err != nil {
		return classify(err)
	}
	// A safety net for the early returns below and for a panic in the row sink.
	// Close is idempotent, so the explicit one further down still reports its
	// error rather than losing it to this.
	defer rows.Close()

	for {
		if c.sink != nil {
			if err := c.sink(rows); err != nil {
				return classifySink(name, err)
			}
		}
		// Whatever the row sink left, and every row of every set when there is no
		// row sink at all. This loop is the drain the output parameters depend on.
		for rows.Next() {
		}
		if !rows.NextResultSet() {
			break
		}
	}

	// The output parameters and the return status arrive after the last result set,
	// so both steps above are load-bearing and they earn different answers. The
	// drain is what collects the return status, which the driver reads while
	// looking for rows and discards when merely closing. Closing is what finishes
	// the response, which is when the output parameters land.
	//
	// Close and Err are checked in that order because the drain closes the rows
	// itself once the last result set is exhausted, and a close failure is then
	// reported by Err rather than by Close.
	if err := rows.Close(); err != nil {
		return classify(err)
	}
	if err := rows.Err(); err != nil {
		return classify(err)
	}

	if c.status != nil {
		*c.status = int32(c.driverStatus)
	}
	return nil
}
