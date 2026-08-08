package oracle

import (
	"context"
	"database/sql"
	"fmt"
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
// DB.WrapTx for a transaction someone else began. The two are not equivalent on
// this engine: only a transaction this package began can read a cursor, for the
// reason Call documents.
//
// A Tx is not safe for concurrent use. A transaction is one connection and
// database/sql serialises against it, so concurrent use is a caller's mistake
// rather than a race, but it is not a shape this package encourages.
type Tx struct {
	tx *sql.Tx

	// conn is the connection the transaction was begun on, kept for one purpose:
	// a session broken while fetching a cursor has to be condemned rather than
	// pooled, and only a *sql.Conn can be. It is nil for a wrapped transaction,
	// which is what makes a cursor impossible there.
	conn *sql.Conn

	// broken records that a cursor fetch left the session unusable, so that DB.Tx
	// can condemn the connection once the transaction is over. It cannot be
	// condemned while the transaction still holds it.
	broken bool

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
// The transaction is begun on a connection this package holds for its lifetime,
// rather than on the pool. A transaction is pinned to one connection either way;
// holding the *sql.Conn is what keeps the ability to condemn a session that a
// cursor fetch broke, which is the one repair this package cannot do without.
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
// deadline this package injected is the one fn's operations run under.
//
// fn's error is returned unchanged, so a caller's own sentinel survives. A
// failure to roll back is not reported, because it would mask the error that
// caused the rollback and says nothing a caller could act on. A failure to
// commit is classified like any other engine failure.
func (d *DB) Tx(ctx context.Context, opts *sql.TxOptions, fn func(context.Context, *Tx) error) error {
	ctx, cancel := pool.EnsureDeadline(ctx, d.queryTimeout)
	defer cancel()

	conn, err := d.db.Conn(ctx)
	if err != nil {
		return classify(ctx, err)
	}

	t := &Tx{conn: conn, queryTimeout: d.queryTimeout}
	// Registered before the rollback below so that it runs after it: condemning a
	// connection takes the driver's session out from under whatever holds it, and
	// the transaction still holds it until the rollback has run. Registered after
	// cancel so that both run before it, while the context is still live.
	defer func() {
		if t.broken {
			discardBrokenSession(conn)
		}
		// Its error is dropped because a pool that will not take a connection back
		// is not something a caller can act on.
		_ = conn.Close()
	}()

	tx, err := conn.BeginTx(ctx, opts)
	if err != nil {
		return classify(ctx, err)
	}
	t.tx = tx
	// Everything that is not a successful commit ends here, including a panic
	// unwinding through fn, which is what makes the rollback unconditional rather
	// than something every return path has to remember. After a commit this is a
	// no-op reporting sql.ErrTxDone, which is why its error is dropped.
	defer func() { _ = tx.Rollback() }()

	if err := fn(ctx, t); err != nil {
		return err
	}
	if err := tx.Commit(); err != nil {
		return classify(ctx, err)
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
// A call carrying a cursor is rejected on a wrapped transaction. Call explains
// why, and DB.Tx is the way to read a cursor inside a transaction.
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
// same parameters, same sentinels, same guarantee that output parameters are
// valid on return.
//
// A cursor needs no pinned connection here. A transaction is already one
// session's work, which is the whole of what DB.Call opens a connection for, so
// the block that opens the cursor and the fetch that reads it run on the
// transaction itself.
//
// A cursor on a transaction this package did not begin is rejected as
// ErrInvalidConfig before any I/O. The reason is the one failure that has to be
// repaired by hand: a session broken during a cursor's first fetch keeps the
// engine's unread reply, and a connection returned to the pool in that state
// hands it to the next caller's statement. Only a *sql.Conn can be condemned,
// DB.Tx keeps one for exactly this, and a wrapped transaction has none — so the
// choice is an error a caller can see or a pool poisoned silently. ADR-0003
// rejects a connection string whose policy cannot be enforced for the same
// reason, and this follows it.
//
// ctx bounds this call. It does not bound the transaction, which was bounded when
// it was begun.
func (t *Tx) Call(ctx context.Context, name string, params ...Param) error {
	c, err := assemble(name, params)
	if err != nil {
		return err
	}
	if c.sink != nil && t.conn == nil {
		return fmt.Errorf("%w: %s returns a cursor, which cannot be read on a "+
			"transaction this package did not begin: a session broken while fetching "+
			"one could not then be kept out of the pool. Use DB.Tx",
			ErrInvalidConfig, name)
	}

	ctx, cancel := pool.EnsureDeadline(ctx, t.queryTimeout)
	defer cancel()

	if c.sink == nil {
		return runBlock(ctx, t.tx, c)
	}

	err = callWithCursor(ctx, t.tx, c)
	if sessionIsBroken(err) {
		// Not condemned here: the transaction still holds the connection, and
		// taking it away now would pull the session out from under the rollback.
		// DB.Tx condemns it once the transaction is over.
		t.broken = true
	}
	return err
}
