# 02 — Running operations on an Oracle transaction

**What to build:** the same three operations on an Oracle
transaction, in the parallel shape ADR-0001 requires, including a
procedure that returns its rows through a cursor. The hazard here is
not the cursor — a transaction is already pinned to one connection,
which is exactly what a cursor needs — but the one failure this
package currently recovers from by condemning the connection, which a
transaction gives it no way to reach.

**Blocked by:** 01 — Running operations on a SQL Server transaction.

**Status:** ready-for-human

- [ ] `Query`, `Exec` and `Call` are available on an Oracle
      transaction with the same names and parameters as the SQL
      Server package's, per ADR-0001
- [ ] `DB.Query`, `DB.Exec` and `DB.Call` keep their exact signatures
      and behaviour, asserted by the existing suite passing unchanged
- [ ] The managed form, the wrapped form, the panic rollback and the
      whole-function deadline all behave as ticket 01 specifies
- [ ] A procedure returning a cursor is called inside a transaction
      and its rows are read through the row sink
- [ ] The managed transaction begins on a connection the `Tx` keeps,
      so a session broken during a cursor fetch can still be
      condemned rather than returned to the pool
- [ ] A connection reset during a cursor's first fetch inside a
      transaction closes the connection rather than pooling it,
      asserted by the next statement on a fresh connection getting
      its own error and not the previous caller's
- [ ] A cursor requested on a wrapped transaction is rejected as
      `ErrInvalidConfig` before any I/O, naming the reason
- [ ] A wrapped transaction without a cursor works unrestricted
- [ ] An error raised with `RAISE_APPLICATION_ERROR` surfaces as
      `ErrProcedureRaised` from the transaction path
- [ ] The context error is still restored on a deadline that fires
      inside a transaction, so `errors.Is` against
      `context.DeadlineExceeded` works there too
- [ ] The default suite still passes with no container runtime
      present

## Comments

**The cursor path needs nothing new.** `Call` pins a `*sql.Conn` for
a cursor because a cursor is a handle into the session that opened
it. A `*sql.Tx` is already pinned to one connection, so that
requirement is met by construction. `go_ora.WrapRefCursor` takes a
`Querier`, which is the single method `QueryContext(context.Context,
string, ...interface{}) (*sql.Rows, error)` — a `*sql.Tx` satisfies
it as it stands. Verified against `go-ora` v2.9.0.

**`discardBrokenSession` is what breaks.** It condemns a connection
with `conn.Raw(func(any) error { return driver.ErrBadConn })`, and
`Raw` exists on `*sql.Conn` but not on `*sql.Tx`. The triggering
error is `go-ora`'s `network.ErrConnReset`, which `database/sql` does
not recognise, so nothing condemns the connection on the library's
behalf either. A transaction that hit it would roll back and hand the
connection — with the engine's unread reply still on the session —
straight back to the pool, for the next caller's statement to be
given somebody else's error. That is the failure the function was
written to prevent, reintroduced.

The fix for the managed form is to begin the transaction on a
connection the `Tx` holds: `d.db.Conn(ctx)` then `conn.BeginTx(…)`,
keeping the `*sql.Conn` for exactly this. Full parity with `Call`.

**The condemnation has to happen after the rollback, not during it.**
`Conn.Raw` grabs the driver's connection and hands it to the callback;
`database/sql` has no notion of a transaction still holding that
connection, so condemning mid-transaction would pull the session out
from under the rollback that is about to run. `Tx.Call` therefore only
records that the session broke, and `DB.Tx` acts on it once the
transaction is over — which is what the deferred-call ordering in
`DB.Tx` is arranged to guarantee: rollback, then condemn, then close,
then release the injected deadline.

**Why a cursor on a wrapped transaction is rejected rather than
documented.** A transaction begun by someone else carries no
`*sql.Conn` to reach, so the condemnation above is impossible and the
poisoned connection would be returned to the pool silently. The
precedent is ADR-0003, which rejects TNS connect descriptors through
`WithDSN` for the same reason in the same words — passing one through
would leave it running without the policy the decision exists to
guarantee. Silently poisoning a pool is worse than an error at
assembly time.

**The test that reached for `dual` had no privilege to.** The subtest
proving a refused cursor leaves a wrapped transaction usable first
tried `UPDATE dual SET dummy = dummy WHERE 1 = 0` as a harmless
statement. It is not harmless: the container's test user gets
`ORA-41900: missing UPDATE privilege on "SYS"."DUAL"`. It writes to a
table the test creates instead.

**The motivating case is one-sided, and that is fine.** Oracle is
transactional by default and no Oracle procedure raises "must be
executed within a transaction", so nothing on this engine needs this
the way SQL Server does. ADR-0001 settles it anyway: a change to one
package is incomplete until the other matches or has a recorded
reason not to, and matching here is cheaper than writing the reason.
