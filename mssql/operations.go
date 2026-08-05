package mssql

import (
	"context"
	"database/sql"
	"fmt"
	"iter"

	"github.com/zuksmaq/sqlbridge/internal/pool"
)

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
	return func(yield func(*sql.Rows, error) bool) {
		ctx, cancel := pool.EnsureDeadline(ctx, d.queryTimeout)
		defer cancel()

		rows, err := d.db.QueryContext(ctx, query, args...)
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
	ctx, cancel := pool.EnsureDeadline(ctx, d.queryTimeout)
	defer cancel()

	result, err := d.db.ExecContext(ctx, command, args...)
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
