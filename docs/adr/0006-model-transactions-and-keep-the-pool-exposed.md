# Model transactions, and still keep the pool exposed

The original spec put transactions out of scope, on the grounds that
`DB()` exposes the pool and `BeginTx` is the caller's to use. That was
right about the escape hatch and wrong about what it costs. A procedure
that guards on `@@TRANCOUNT` cannot be called through this library at
all, and the caller who works around it loses four guarantees at once:
the error sentinels, the drain that makes output parameters and the
return status valid on return, the injected deadline, and the rows
closed however the call ends.

Every one of those then gets re-implemented at the call site, by
whoever needed it, differently. That is the divergence this library
exists to prevent, so the operations now run on a transaction as
readily as on the pool.

Operations became methods on what they run on rather than gaining a
parameter. `DB.Call` and `Tx.Call` are the same method with the same
parameters, and `*sql.DB`, `*sql.Conn` and `*sql.Tx` all satisfy the
unexported two-method interface the shared body takes, so neither path
can drift from the other. No existing signature changed.

`DB.Tx` is the only way this package begins a transaction, and it hands
back nothing to finish, for the reason ADR-0004 gives about result
sets: a `Commit` that must be remembered on every path is one that will
be missed on the rare path, and a transaction left open holds locks
rather than merely a connection. `WrapTx` covers the case ADR-0002 kept
the pool exposed for, where `messaging/outbox` owns the transaction and
this package is a participant in it.

## Consequences

The deadline covers the whole of the caller's function rather than each
operation inside it. An open transaction holds locks, so an unbounded
one is worse than an unbounded query, and the default that ADR-0003
calls the only thing between a careless caller and an unbounded wait
matters more here rather than less. The function receives the bounded
context, so an operation given it injects nothing further. A caller
doing long work inside a transaction has to say how long, which is the
obligation ADR-0003 already records for a long-running procedure.

A rollback failure is not reported. It would mask the error that caused
the rollback, and there is nothing a caller could do with it.

On Oracle, a cursor read inside a transaction needs none of the
connection pinning `DB.Call` does, because a transaction is already one
session's work — `go_ora.WrapRefCursor` takes a `Querier`, which is a
single `QueryContext` method that `*sql.Tx` satisfies. What does not
survive the move is the repair: `discardBrokenSession` condemns a
session through `conn.Raw`, `Raw` exists on `*sql.Conn` and not on
`*sql.Tx`, and the `network.ErrConnReset` that triggers it is not an
error `database/sql` recognises and cleans up after by itself.

So `DB.Tx` on Oracle begins its transaction on a connection it holds
for the transaction's lifetime, and condemns that connection after the
rollback rather than during it — taking the session out from under a
transaction that still holds it would be a worse bug than the one being
repaired. A cursor on a *wrapped* transaction has no connection to
reach and is rejected as `ErrInvalidConfig` before any I/O. ADR-0003
rejects a connection string whose timeout policy cannot be enforced for
exactly that reason, and refusing here follows it: an error a caller
can see beats a pool poisoned silently.

Oracle gains all of this without needing it. Oracle is transactional by
default and no Oracle procedure raises "must be executed within a
transaction", so the motivating case is SQL Server's alone. ADR-0001
settles the question anyway — a change to one package is incomplete
until the other matches or has a recorded reason not to — and matching
cost less than the reason would have.

`DB()` is untouched. ADR-0002 stands exactly as written, and a caller
who wants the raw pool still has it.
