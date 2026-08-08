package mssql

import (
	"context"
	"database/sql"
	"iter"
	"time"

	"github.com/zuksmaq/sqlbridge/internal/pool"
)

// Tx runs this package's operations inside one transaction. Its three methods
// are DB's three methods, with the same parameters and the same guarantees, so
// which one a caller gets is decided by what they are holding rather than by a
// different spelling.
//
// Obtain one from DB.Tx, which owns the transaction's lifecycle, or from
// DB.WrapTx for a transaction someone else began.
//
// A Tx is not safe for concurrent use. A transaction is one connection and
// database/sql serialises against it, so concurrent use is a caller's mistake
// rather than a race, but it is not a shape this package encourages.
type Tx struct {
	tx *sql.Tx

	// queryTimeout is inherited from the DB this transaction came from, so that a
	// transaction and the pool it was begun on agree about how long an operation
	// with no deadline of its own may take.
	queryTimeout time.Duration
}

// Tx runs fn inside a transaction, committing when fn returns nil and rolling
// back when it does not. A panic in fn rolls back before the panic continues.
//
// This is the only way this package begins a transaction, and it hands back
// nothing the caller has to finish, for the reason ADR-0004 gives about result
// sets: a Commit that has to be remembered on every path is a Commit that will
// be missed on the rare one, and a transaction left open holds locks until the
// connection is reclaimed.
//
// opts is passed to database/sql unchanged and may be nil for the driver's
// default isolation level.
//
// ctx bounds the whole transaction rather than each operation within it,
// including the time fn spends doing work of its own between them. When ctx
// carries no deadline the resolved QueryTimeout applies to all of it. That is a
// stricter default than it looks: an open transaction holds locks, so an
// unbounded one is worse than an unbounded query, and a caller doing long work
// inside a transaction is expected to say how long — the obligation ADR-0003
// already records.
//
// fn receives that bounded context rather than closing over the original, so the
// deadline this package injected is the one fn's operations run under. Passing it
// on is what makes the bound above true of every operation instead of only of the
// transaction: an operation given the bounded context injects nothing further,
// because it already carries a deadline.
//
// fn's error is returned unchanged, so a caller's own sentinel survives. A
// failure to roll back is not reported, because it would mask the error that
// caused the rollback and says nothing a caller could act on. A failure to
// commit is classified like any other engine failure.
func (d *DB) Tx(ctx context.Context, opts *sql.TxOptions, fn func(context.Context, *Tx) error) error {
	ctx, cancel := pool.EnsureDeadline(ctx, d.queryTimeout)
	defer cancel()

	tx, err := d.db.BeginTx(ctx, opts)
	if err != nil {
		return classify(err)
	}
	// Everything that is not a successful commit ends here, including a panic
	// unwinding through fn, which is what makes the rollback unconditional rather
	// than something every return path has to remember. After a commit this is a
	// no-op reporting sql.ErrTxDone, which is why its error is dropped.
	defer func() { _ = tx.Rollback() }()

	if err := fn(ctx, &Tx{tx: tx, queryTimeout: d.queryTimeout}); err != nil {
		return err
	}
	if err := tx.Commit(); err != nil {
		return classify(err)
	}
	return nil
}

// WrapTx runs this package's operations on a transaction the caller began, for
// the case ADR-0002 keeps the pool exposed for: enqueuing an outbox row in the
// same transaction as the work that caused it, where messaging/outbox owns the
// transaction and this package is only a participant.
//
// The transaction stays the caller's to commit or roll back. Nothing here ends
// it, and the deadline over its lifetime is the caller's to set — only the
// operations run through the returned Tx carry this package's own.
//
// It is a method rather than a package function so that the transaction inherits
// this pool's resolved QueryTimeout instead of a default invented for it.
func (d *DB) WrapTx(tx *sql.Tx) *Tx {
	return &Tx{tx: tx, queryTimeout: d.queryTimeout}
}

// Query runs query inside the transaction for the rows it returns. It is DB.Query
// in every respect except what it runs on, and its contract is documented there.
//
// Closing the rows matters more here than on the pool: open rows pin the
// transaction, so a commit while they are open would block rather than merely
// hold a connection. The iterator closes them however iteration ends, so a
// caller who breaks out of the loop can commit immediately afterwards.
func (t *Tx) Query(ctx context.Context, query string, args ...any) iter.Seq2[*sql.Rows, error] {
	return runQuery(ctx, t.tx, t.queryTimeout, query, args...)
}

// Exec runs command inside the transaction for its effect on data. It is DB.Exec
// in every respect except what it runs on, and its contract is documented there.
//
// The effect is not durable until the transaction commits, which is the whole
// point of running it here.
func (t *Tx) Exec(ctx context.Context, command string, args ...any) (int64, error) {
	return runExec(ctx, t.tx, t.queryTimeout, command, args...)
}

// Call runs the stored procedure name inside the transaction. It is DB.Call in
// every respect except what it runs on, and its contract is documented there:
// same parameters, same drain before the output parameters are read, same
// sentinels.
//
// This is the method a procedure that guards on @@TRANCOUNT needs. Such a
// procedure raises when called on the pool, because every operation on a DB runs
// on its own and commits as it goes, and the raise arrives as ErrProcedureRaised
// like any other rejection the procedure made on purpose.
//
// ctx bounds this call. It does not bound the transaction, which was bounded when
// it was begun.
func (t *Tx) Call(ctx context.Context, name string, params ...Param) error {
	return runCall(ctx, t.tx, t.queryTimeout, name, params...)
}
