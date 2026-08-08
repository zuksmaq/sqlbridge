# Transactions as a modelled concept

## Why this exists

`sqlbridge` v0.1.0 runs every operation on the pool. A procedure that
guards on `@@TRANCOUNT` and raises when it finds no caller transaction
therefore cannot be called through this library at all: `Call` reaches
it on a pooled connection with no transaction open, and the procedure
refuses.

The workaround available today is to take `DB()`, run `BeginTx`, and
issue the procedure with `tx.QueryContext` by hand. That works, and
`docs/migrating-from-python.md` documents it. What it costs is every
guarantee this library exists to provide, all four of them at once:

1. **Error classification is lost.** The raise arrives as a bare
   driver error, so `errors.Is(err, mssql.ErrProcedureRaised)` is
   false and the caller re-implements the `Number >= 50000` test.

2. **The drain is lost.** Output parameters and the return status are
   read as zero with no error — the exact trap ADR-0004 exists to
   close.

3. **Deadline injection is lost.** A context carrying no deadline gets
   no fallback, so the one thing ADR-0003 puts between a careless
   caller and an unbounded wait is not there.

4. **The guaranteed `Close` is lost.** On a transaction this matters
   more than on the pool, not less: open rows pin the transaction, so
   a missed `Close` makes `Commit` block rather than merely leaking a
   connection.

Each of those is re-implemented per call site, differently, by
whoever needed it. Standardising it in the library is the point of
this effort.

## What changes

Operations become methods on whatever they run on. `DB.Call` and
`Tx.Call` are the same method with the same parameters, chosen by
what the caller is holding. No existing signature changes.

## Supersedes

`.scratch/sqlbridge-clients/spec.md` lists "Transactions as a modelled
concept" under Out of Scope, on the grounds that `DB()` exposes the
pool and `BeginTx` is the caller's to use. That line is reversed here
and the reasoning is recorded in a new ADR. The pool stays exposed;
ADR-0002 is untouched.

## Shape

Both packages gain, in parallel per ADR-0001:

```go
func (d *DB) Tx(ctx context.Context, opts *sql.TxOptions,
    fn func(context.Context, *Tx) error) error
func (d *DB) WrapTx(tx *sql.Tx) *Tx

type Tx struct{ /* unexported */ }

func (t *Tx) Query(ctx context.Context, query string,
    args ...any) iter.Seq2[*sql.Rows, error]
func (t *Tx) Exec(ctx context.Context, command string,
    args ...any) (int64, error)
func (t *Tx) Call(ctx context.Context, name string,
    params ...Param) error
```

`Tx` is the managed form: it commits when `fn` returns nil, rolls back
otherwise, and rolls back on a panic before letting it continue. There
is deliberately no exported `Begin` handing back a transaction the
caller must finish, because that is the leak ADR-0004 exists to
prevent, one level up.

`WrapTx` is for a transaction someone else owns — the
`messaging/outbox` case ADR-0002 was written around. It is a method on
`DB` rather than a package function so that the wrapped transaction
inherits the resolved `QueryTimeout` rather than inventing a default.

## Decisions taken before implementation

1. **The whole `fn` gets a deadline, not each operation inside it.**
   An open transaction holds locks, so an unbounded transaction is
   worse than an unbounded query, and the default matters more here
   rather than less. `EnsureDeadline` therefore wraps the whole of
   `fn` with the resolved `QueryTimeout`, and each operation inside
   inherits that context rather than injecting a second one. A caller
   doing long work inside a transaction sets their own deadline,
   which is the obligation ADR-0003 already records.

2. **No new sentinel for a failed commit or rollback.** The five per
   package are fixed by the original spec. A commit failure is
   classified like any other engine error.

3. **`Tx` is not safe for concurrent use.** `DB` is, and stays so. A
   transaction is one connection, and `database/sql` serialises
   against it, so concurrent use would be a caller mistake rather
   than a race — but it is not a shape this library encourages.

## Out of scope

- Savepoints, nested transactions, and transaction-scoped prepared
  statements.
- Retrying a transaction that failed on a deadlock. `ErrTransient`
  still labels it and the caller still decides, per ADR-0005.
- Any change to `DB()`, which keeps exposing the pool exactly as it
  does today.
