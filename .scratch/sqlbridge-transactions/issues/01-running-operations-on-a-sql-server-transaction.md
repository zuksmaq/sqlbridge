# 01 — Running operations on a SQL Server transaction

**What to build:** a consumer runs this package's three operations
inside a transaction they control, and every guarantee the pool path
gives them still holds — the same error sentinels, the same drain
before output parameters are read, the same injected deadline, the
same rows closed however the call ends. A procedure that refuses to
run outside a transaction is the case this exists for, and it should
be callable with `Call` rather than by hand through `DB()`.

**Blocked by:** nothing. Builds on the existing `mssql` package.

**Status:** ready-for-human

- [ ] The bodies of `Query`, `Exec` and `Call` are shared between the
      pool and a transaction rather than duplicated, so the two paths
      cannot drift
- [ ] `DB.Query`, `DB.Exec` and `DB.Call` keep their exact signatures
      and behaviour, asserted by the existing suite passing unchanged
- [ ] A transaction is entered through a managed form that commits
      when the caller's function returns nil and rolls back when it
      returns an error
- [ ] A panic inside the caller's function rolls the transaction back
      before the panic continues
- [ ] A rollback failure does not mask the error that caused the
      rollback
- [ ] The resolved `QueryTimeout` bounds the whole managed
      transaction when the caller's context carries no deadline, not
      each operation within it
- [ ] A caller's own deadline is respected and never shortened
- [ ] A transaction someone else began can be wrapped, so an outbox
      row and the work that caused it stay in one transaction
- [ ] A wrapped transaction inherits the resolved `QueryTimeout`
      rather than a package default
- [ ] A procedure guarding on `@@TRANCOUNT` is called successfully
      through the transaction path, and still refuses through the
      pool path — the pair is the point
- [ ] Output parameters and the return status are populated on return
      from a call made inside a transaction, over rows nobody
      finished reading
- [ ] An error the procedure raised deliberately surfaces as
      `ErrProcedureRaised` from the transaction path, including when
      a row sink relays it by returning `rows.Err()`
- [ ] Rows opened by a transaction-scoped operation are closed before
      the operation returns, asserted by a commit succeeding
      immediately afterwards
- [ ] A new ADR records the decision, supersedes the Out of Scope
      line in `.scratch/sqlbridge-clients/spec.md`, and states why
      the managed form hands back no transaction to close
- [ ] The default suite still passes with no container runtime
      present

## Comments

**Why not change `Call`.** Three shapes were considered. Adding a
transaction parameter or a variadic option to `Call` changes every
existing call site and puts a concept the pool path does not have into
its signature. A second free function — `CallTx(ctx, tx, name, …)` —
forces `QueryTx` and `ExecTx` alongside it, leaving six functions and
two naming conventions. Making the receiver carry the executor leaves
`Call` untouched and gives `DB` and `Tx` the same three method names,
so which one a caller gets is decided by what they are holding.

Mechanically this is a move, not a rewrite: `*sql.DB` and `*sql.Tx`
both already satisfy an unexported two-method interface of
`QueryContext` and `ExecContext`, and the existing bodies become
functions taking it.

**The caller's function had to receive the context.** The spec first
had it as `fn func(*Tx) error`, which made the whole-transaction
deadline undeliverable: the only context `fn` could reach was the one
it closed over, which is the unbounded one the caller passed in. An
operation given that context would inject its own per-operation
deadline instead, and the transaction-level bound would cover the
transaction handle rather than the work inside it. `fn` now takes the
bounded context as its first argument, and the inner `EnsureDeadline`
becomes the no-op it should be, because a deadline is already present.
That is the difference between the decision being true and merely
being written down.

**Verified against a procedure that really does guard on
`@@TRANCOUNT`.** Not only the container suite: the pair was run
against a real procedure in a UAT environment that refuses outside a
transaction. On the pool it raised, matched `ErrProcedureRaised`, and
returned no result set. Through `Tx.Call` the same call ran and its
row sink read a full batch. The transaction was rolled back rather
than committed, because that procedure deletes what it returns.

**The obvious assertion for a wrapped transaction blocks on itself.**
Checking "0 rows before the caller commits" by counting on the pool
waits until the deadline: the uncommitted row is locked and the count
queues behind it. The subtest proves the transaction is still the
caller's by running a second operation through the same wrapper —
which could not succeed if this package had ended it — and counts only
after the commit.
