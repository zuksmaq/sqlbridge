# 01 — Running operations on a SQL Server transaction

**What to build:** a consumer runs this package's three operations
inside a transaction they control, and every guarantee the pool path
gives them still holds — the same error sentinels, the same drain
before output parameters are read, the same injected deadline, the
same rows closed however the call ends. A procedure that refuses to
run outside a transaction is the case this exists for, and it should
be callable with `Call` rather than by hand through `DB()`.

**Blocked by:** nothing. Builds on the existing `mssql` package.

**Status:** ready-for-agent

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
