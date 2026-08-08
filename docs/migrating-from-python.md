# Migrating from the Python implementation

What changes for a service moving off the Python implementation of this
job onto `sqlbridge`. Read it before the swap rather than during it —
most of what follows is a silent behaviour change rather than a compile
error.

## What this document rests on

The Python implementation is not in this repository and is not touched
by this work. What follows is written against two things: the behaviour
`sqlbridge` documents and tests, which is exact, and the DB-API 2.0
(PEP 249) semantics any Python database client rests on, which is where
the "before" side of each comparison comes from.

Anything the Python implementation layered on top of DB-API — its own
retry loop, its own connection caching, its own type coercion — is not
visible from here. Check the differences below against its source
before trusting any of them as a complete list.

## The connection is never yours to close

In DB-API you take a connection, make a DB-API cursor, execute, fetch,
and close both — usually inside a `with` block, and occasionally not.

Here there is no such object and nothing to close per operation. Note
that this document uses *cursor* on its own in the sense `CONTEXT.md`
gives it — the out parameter an Oracle procedure returns a result set
through — which is a different thing entirely, and the only kind you
still declare. `Query`
hands back an iterator that closes the rows and returns the connection
however the loop ends: exhausted, `break`, `return`, or a panic in the
loop body. A procedure's rows arrive through a function you supply,
drained while the call is still in progress.

The thing to unlearn is the habit of reaching for a connection at all.
`DB()` exposes the pool for a transaction, but ordinary work does not
touch it.

## Every statement commits, unless you open a transaction

The one most likely to bite. DB-API opens a transaction implicitly and
requires `commit()`; a connection closed without one rolls back, which
is why forgetting `commit()` in Python shows up as "the update
disappeared".

`database/sql` is the other way round. Each `Exec` and each `Call` runs
on its own and commits as it goes. Nothing waits for you, and there is
no `commit()` to forget — but equally, two `Exec` calls that used to be
one transaction in Python are now two, and a failure between them
leaves the first applied.

Where that matters, be explicit — and closer to the Python you came
from than it first looks, because there is still no `commit()` to
forget. `Tx` commits when your function returns nil and rolls back when
it does not:

```go
return db.Tx(ctx, nil, func(ctx context.Context, tx *mssql.Tx) error {
    if _, err := tx.Exec(ctx, "…"); err != nil {
        return err
    }
    _, err := tx.Exec(ctx, "…")
    return err
})
```

`tx.Query`, `tx.Exec` and `tx.Call` are the pool's three operations with
the same parameters and the same guarantees, so a procedure that
requires a caller's transaction is `tx.Call` and nothing more.

`db.DB().BeginTx` is still there for a transaction another package owns,
and `WrapTx` runs these operations on one. Reach for the raw `*sql.Tx`
only when something else is holding it.

## A deadline replaces every timeout setting

Every driver timeout governing how long an operation may take is forced
off, leaving `context` as the only authority over that. Work that used
to be bounded by a driver or connection-string timeout is now bounded by
the context you pass, or by `QueryTimeout` — 30 seconds by default —
when you pass one carrying no deadline.

So a long nightly procedure that used to need a raised driver timeout
now just needs a context with a longer deadline, and your own deadline
always wins, including one longer than the default. Whatever
connection-level timeout the Python side was configured with has no
equivalent here and should not be translated into one: set a deadline on
the context instead, at the call site that knows how long the work
should take.

One exception is worth knowing before you tune anything: SQL Server's
`dial timeout` survives on a supplied connection string, because it
bounds establishing a connection rather than running an operation. See
the README's warts for the detail.

A timeout arrives as `context.DeadlineExceeded`, matchable with
`errors.Is` the way it is everywhere else in Go — not as a driver
exception you have to recognise by message.

## Errors are five sentinels, not an exception hierarchy

DB-API's `IntegrityError` / `OperationalError` / `DatabaseError` tree
becomes five values compared with `errors.Is`: `ErrInvalidConfig`,
`ErrUnavailable`, `ErrTransient`, `ErrConstraintViolation`, and
`ErrProcedureRaised`.

Two mappings are worth knowing:

- `ErrUnavailable` covers an unreachable server **and** a rejected
  login. Collapsing those is deliberate; a caller who must tell them
  apart reads the wrapped driver error.
- `ErrProcedureRaised` is the one with no DB-API counterpart. An error
  a procedure raised on purpose — `RAISERROR`/`THROW` at 50000 or
  above, or `RAISE_APPLICATION_ERROR` in the 20000–20999 range —
  arrives labelled as such, so a business rejection is not logged as an
  outage. Code that used to match on an error number or a message
  substring to find these should branch on the sentinel instead.

The driver's own error stays wrapped underneath for the cases the five
do not capture, reachable with `errors.As`.

## Nothing is retried on your behalf

If the Python implementation retried anything, that retry is gone. This
package deliberately does not have one: a procedure that debits an
account is never applied twice without your say-so.

What survives is `database/sql`'s own replacement of a connection that
turns out to be dead, which is invisible and covers the stale-socket
case. Everything else is yours to write, against `ErrTransient`, where
you know repeating the operation is safe.

## Parameters are named, and procedure output is a parameter

Positional `?` or `:1` binding, and the paramstyle differences between
drivers, are replaced by named parameters on both engines:
`sql.Named("region", "EMEA")` against `@region` on SQL Server and
`:region` on Oracle.

A procedure call changes shape more than anything else here. There is
no result object to unpack: everything a call produces is expressed as
a parameter, and `Call` returns only an error.

- Input, output and in-out parameters are `In`, `Out` and `InOut`, and
  an `Out` destination is populated the moment `Call` returns without
  error. On SQL Server that is a genuine guarantee rather than a
  convention: the engine sends a procedure's outputs only after its
  rows, so any client holding an open result set reads a zero and no
  error at all. `Call` does the reading for you. ADR-0004 records what
  was measured — closing the result set is enough for the output
  parameters, while the return status needs every row genuinely read —
  and the row sink satisfies both.
- A result set is drained through `Rows` on SQL Server, or `Cursor` on
  Oracle. You never wrap a `SYS_REFCURSOR` yourself.
- A SQL Server return status is `ReturnStatus`, which Oracle has no
  counterpart to.
- An Oracle string output parameter gets 4000 characters unless `Size`
  says otherwise, and a procedure with more to say than it was given
  room for fails the call with ORA-06502 rather than returning a value
  cut short.
- You never write `EXEC`, `BEGIN`, or `END`. A procedure name is a
  procedure name; on Oracle it is checked as an identifier and a name
  that is not one is rejected rather than quoted through.

## The pool is bounded, and it reports itself

The pool is the reason this package exists, and it is the change least
visible in the calling code.

Connections are capped — 25 by default — retired after 30 minutes, and
closed after 5 minutes idle. If the Python implementation opened a
connection per operation, or held one forever, the shape of what your
database sees will change on day one: fewer logins, steadier session
counts, and a hard ceiling per process.

Pass `WithMetrics` and watch `db.pool.wait_time`. It is the number the
Python implementation had no equivalent of, and the reason its
production timeouts could never be told apart from a slow database. See
[watching the pool in the README](../README.md#watching-the-pool).

## Oracle connection strings must be URLs

If configuration carried a TNS connect descriptor or a JDBC string, it
has to become an `oracle://` URL. Descriptors are rejected outright,
because the timeout policy is enforced by rewriting the URL and a
descriptor cannot be rewritten — passing one through would silently run
without the protection. Wallets and SSL are URL query parameters and
survive the move.

## Two smaller things to check for

- **Empty string is NULL on Oracle.** An engine behaviour rather than a
  Go one, but Python code that stored `""` and read it back as `None`
  will now be scanning `NULL` into a Go destination that may not accept
  it. Reach for `sql.NullString` where a column is nullable.
- **Numeric types.** Python hands back `Decimal` for an Oracle `NUMBER`
  without complaint. Go scans into the destination you name, and a
  `NUMBER` with a scale scanned into an `int64` loses the fraction or
  fails outright. Audit the scan targets for any column that is not an
  integer.

## What has not changed

The Python implementation stays where it is. This does not replace it as
part of this work, nothing here modifies it, and both can run against
the same database while you compare them — which, given the theory in
[the README](../README.md#the-theory-this-rests-on) has never been
tested against the actual incident, is worth doing before the last
Python caller is switched off.
