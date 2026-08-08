# sqlbridge

Two Go clients for traditional database work — read rows, change data,
call a stored procedure — one for Microsoft SQL Server and one for
Oracle.

Each client owns its connection pool so that it can configure the pool
correctly, and exposes that pool so a caller can still run a transaction
or hand it to `messaging/outbox`. Every driver timeout that governs how
long an *operation* may take is forced off, leaving `context` as the
only authority over that, with a default deadline applied when a caller
supplies none. One dial timeout survives on SQL Server and is left
alone deliberately; the section on warts says which and why.
Failures arrive as five sentinel errors to branch on, with the driver's
own error still wrapped underneath. Pool statistics are available as
OpenTelemetry instruments, so the next time something times out in
production there is a number that says why.

Nothing here is an ORM, a query builder, or a way to write code that
runs unchanged against both engines. It is the small amount of care
`database/sql` needs before a service can be trusted to run for months.

## Which package to import

- **SQL Server** — `github.com/zuksmaq/sqlbridge/mssql`. Its `Config`
  addresses a database by name, and its procedure calls can carry a
  return status.
- **Oracle** — `github.com/zuksmaq/sqlbridge/oracle`. Its `Config`
  addresses a service, and a procedure returns rows through a cursor.

Both expose the same shape: `New` to construct, `Query` for rows, `Exec`
for a command, `Call` for a procedure, `DB` to reach the pool, and
`Close` to release it. A client is safe for concurrent use by many
goroutines, and `Close` is part of the contract — a client that is never
closed holds connections until the process exits.

Neither package exports an interface. Declare the narrow interface your
own code consumes and fake that, per
[ADR-0001 on parallel packages](docs/adr/0001-parallel-packages-per-engine.md).

## SQL Server, end to end

```go
ctx := context.Background()

db, err := mssql.New(ctx, mssql.Config{
    Host:     "sqlserver.internal",
    Database: "sales",
    User:     "app",
    Password: os.Getenv("SQLSERVER_PASSWORD"),
})
if err != nil {
    log.Fatalf("opening the pool: %v", err)
}
defer db.Close()

// A query. The iterator closes the rows however the loop ends, so there
// is no Close to forget and a break cannot leak a connection. A failure
// arrives on the first iteration rather than at the call site.
for rows, err := range db.Query(ctx,
    "SELECT id, name FROM dbo.customers WHERE region = @region",
    sql.Named("region", "EMEA")) {
    if err != nil {
        log.Fatalf("reading customers: %v", err)
    }
    var (
        id   int64
        name string
    )
    if err := rows.Scan(&id, &name); err != nil {
        log.Fatalf("scanning a customer: %v", err)
    }
    fmt.Println(id, name)
}

// A command, reporting the rows it affected.
affected, err := db.Exec(ctx,
    "UPDATE dbo.customers SET region = @to WHERE region = @from",
    sql.Named("to", "EMEA"), sql.Named("from", "EU"))
if err != nil {
    log.Fatalf("moving customers: %v", err)
}
fmt.Printf("moved %d customers\n", affected)

// A procedure call. Everything it produces is a parameter, and the
// outputs are valid the moment Call returns: no result struct, and no
// step between the call returning and reading total.
var (
    total  int64
    status int32
)
err = db.Call(ctx, "dbo.summarise_region",
    mssql.In("region", "EMEA"),
    mssql.Out("total", &total),
    mssql.ReturnStatus(&status),
    mssql.Rows(func(rows *sql.Rows) error {
        for rows.Next() {
            var line string
            if err := rows.Scan(&line); err != nil {
                return err
            }
            fmt.Println(line)
        }
        return rows.Err()
    }))
switch {
case errors.Is(err, mssql.ErrProcedureRaised):
    // A rejection the procedure raised on purpose, not an outage.
    log.Printf("the region was rejected: %v", err)
case err != nil:
    log.Fatalf("summarising: %v", err)
default:
    fmt.Println(total, status)
}
```

## Oracle, end to end

The same three operations. The only differences a caller sees are
`Service` instead of `Database`, `:name` instead of `@name`, and a
cursor where SQL Server had a plain result set.

```go
ctx := context.Background()

db, err := oracle.New(ctx, oracle.Config{
    Host:     "oracle.internal",
    Service:  "SALES",
    User:     "app",
    Password: os.Getenv("ORACLE_PASSWORD"),
})
if err != nil {
    log.Fatalf("opening the pool: %v", err)
}
defer db.Close()

// A query, exactly as on SQL Server.
for rows, err := range db.Query(ctx,
    "SELECT id, name FROM customers WHERE region = :region",
    sql.Named("region", "EMEA")) {
    if err != nil {
        log.Fatalf("reading customers: %v", err)
    }
    var (
        id   int64
        name string
    )
    if err := rows.Scan(&id, &name); err != nil {
        log.Fatalf("scanning a customer: %v", err)
    }
    fmt.Println(id, name)
}

// A command, reporting the rows it affected.
affected, err := db.Exec(ctx,
    "UPDATE customers SET region = :to WHERE region = :from",
    sql.Named("to", "EMEA"), sql.Named("from", "EU"))
if err != nil {
    log.Fatalf("moving customers: %v", err)
}
fmt.Printf("moved %d customers\n", affected)

// A procedure call. This package synthesises the anonymous block, so no
// caller writes BEGIN or END, and a cursor is Oracle's only way for a
// procedure to return rows.
var (
    total   int64
    summary string
)
err = db.Call(ctx, "sales_pkg.summarise_region",
    oracle.In("region", "EMEA"),
    oracle.Out("total", &total),
    oracle.Out("summary", &summary, oracle.Size(8000)),
    oracle.Cursor("lines", func(rows *sql.Rows) error {
        for rows.Next() {
            var line string
            if err := rows.Scan(&line); err != nil {
                return err
            }
            fmt.Println(line)
        }
        return rows.Err()
    }))
switch {
case errors.Is(err, oracle.ErrProcedureRaised):
    // A rejection the procedure raised on purpose, not an outage.
    log.Printf("the region was rejected: %v", err)
case err != nil:
    log.Fatalf("summarising: %v", err)
default:
    fmt.Println(total, summary)
}
```

Both listings are copies of the `Example` functions in
`mssql/example_test.go` and `oracle/example_test.go`, with spaces for
tabs. Those functions are the authority: they are compiled by the
default test suite, so an API change breaks the build rather than
leaving them wrong. A listing here is only Markdown and can drift from
them — read the files, or pkg.go.dev, if the two ever disagree.

## Transactions

Every operation shown above runs on the pool and commits as it goes.
`Tx` runs the same three operations inside one transaction instead. It
commits when your function returns nil, rolls back when it returns an
error, and rolls back before a panic continues:

```go
err := db.Tx(ctx, nil, func(ctx context.Context, tx *mssql.Tx) error {
    if _, err := tx.Exec(ctx,
        "UPDATE dbo.accounts SET balance = balance - @n WHERE id = @id",
        sql.Named("n", 100), sql.Named("id", 1)); err != nil {
        return err
    }
    _, err := tx.Exec(ctx,
        "UPDATE dbo.accounts SET balance = balance + @n WHERE id = @id",
        sql.Named("n", 100), sql.Named("id", 2))
    return err
})
```

`tx.Query`, `tx.Exec` and `tx.Call` are `db.Query`, `db.Exec` and
`db.Call` — same parameters, same sentinels, same guarantees. Which one
you get is decided by what you are holding.

The context bounds the whole transaction rather than each operation in
it. An open transaction holds locks, so an unbounded one is worse than
an unbounded query; if the work inside will take longer than the
default `QueryTimeout`, pass a context that says so. Use the context
your function is handed rather than the one you closed over — that is
the one carrying the deadline.

There is no `Begin` handing back a transaction you have to finish. A
`Commit` that must be remembered on every path is one that will be
missed on the rare path, which is the same reasoning ADR-0004 applies
to result sets.

### A procedure that requires a transaction

Some procedures guard on `@@TRANCOUNT` and refuse to run without a
caller's transaction. On the pool such a procedure raises, and the
raise arrives as `ErrProcedureRaised` like any other deliberate
rejection, because that is what it is:

```go
var batch []Message
err := db.Tx(ctx, nil, func(ctx context.Context, tx *mssql.Tx) error {
    sink := mssql.Rows(func(rows *sql.Rows) error {
        for rows.Next() {
            var m Message
            if err := rows.Scan(&m.ID, &m.Body); err != nil {
                return err
            }
            batch = append(batch, m)
        }
        return rows.Err()
    })
    return tx.Call(ctx, "dbo.take_batch", sink)
})
```

Reaching for `DB()` and `BeginTx` by hand is what this replaces. That
works, and it costs the sentinels, the drain that makes output
parameters and the return status valid on return, the injected
deadline, and the rows closed however the call ends — each of which
then gets re-implemented at the call site, differently. ADR-0006
records the reasoning.

### A transaction someone else owns

`WrapTx` takes a `*sql.Tx` you began, for the case where another
package — `messaging/outbox`, say — owns the transaction and this one
is only a participant. Nothing here commits or rolls it back; it stays
yours:

```go
tx, err := db.DB().BeginTx(ctx, nil)
if err != nil {
    return err
}
defer tx.Rollback()

if _, err := db.WrapTx(tx).Exec(ctx, "INSERT INTO dbo.orders …"); err != nil {
    return err
}
if err := outbox.Enqueue(ctx, tx, event); err != nil {
    return err
}
return tx.Commit()
```

On Oracle a call carrying a `Cursor` is rejected on a wrapped
transaction, for the reason in
[the warts](#an-oracle-cursor-needs-a-transaction-sqlbridge-began).
`DB.Tx` reads cursors normally.

## Sizing the pool

A `Config` carrying only its connection identity describes a
production-ready pool. Every pool field treats zero as "use the
default":

- `MaxOpenConns` 25
- `MaxIdleConns` whatever `MaxOpenConns` resolved to
- `ConnMaxLifetime` 30 minutes
- `ConnMaxIdleTime` 5 minutes
- `QueryTimeout` 30 seconds

The number that matters is not the pool size on its own. It is the pool
size multiplied by however many instances of your service are running,
against what the server will admit:

```text
MaxOpenConns × instances ≤ the server's session limit

  25 ×  4 = 100    a third of a 300-session Oracle: comfortable
  25 × 12 = 300    the whole limit, with nothing left for anyone else
```

300 is a common `sessions` value on an Oracle instance, so the default
of 25 is fine at four instances and is at its limit somewhere around
twelve. SQL Server admits far more by default, so this sum bites on
Oracle first — but it is the same sum on either engine, and the answer
changes the day the service scales out.

Nothing in either package will warn you when it does. The pool does not
fail when it is too small; it queues. Which is what the next section is
for.

## Watching the pool

Pass `WithMetrics(meter)` and the pool reports itself through
OpenTelemetry observable instruments — collected on the meter's own
schedule, costing no goroutine and no polling. Each carries a
`db.engine` attribute of `mssql` or `oracle`.

- `db.pool.wait_time` — total seconds operations spent waiting for a
  connection
- `db.pool.waits` — how many operations had to wait at all
- `db.pool.connections.open` — connections established, in use or idle
- `db.pool.connections.in_use` — connections currently in use
- `db.pool.connections.idle` — connections currently idle
- `db.pool.connections.closed.max_lifetime` — connections retired for
  age, which is how you confirm the lifetime policy is doing something

**Watch `db.pool.wait_time`.** A pool that is too small does not return
errors, it queues, and a rising wait time is the only unambiguous signal
before that queue turns into timeouts. It is also what tells a pool that
is too small apart from a database that is too slow: the first shows
rising wait time with connections saturated, the second shows work in
flight and nobody waiting.

Nothing is logged unless you pass `WithLogger`, and nothing a caller did
not already have is ever logged: no passwords, no connection strings, no
parameter values.

## The warts

Each of these is a deliberate trade-off with a decision behind it. They
are written down here so that the next reader does not try to fix one.

### A query reports its failure on the first iteration

`Query` returns an `iter.Seq2[*sql.Rows, error]`, not a `(rows, error)`
pair, so there is no error to check at the call site — a query that
fails before yielding anything reports it as the second value on the
first iteration. A caller who never ranges over the iterator never
learns the query failed.

That is the price of the guarantee in
[ADR-0004 on never handing out a live result set](docs/adr/0004-never-hand-out-a-live-result-set.md):
because the iterator owns the rows, it can close them however iteration
ends — exhausted, `break`, `return`, or a panic in the loop body — and
no `Close` exists for a caller to forget. Pool exhaustion by a forgotten
`Close` is the commonest way a Go service kills itself against a
database, and it is worth an awkward error path to make it unavailable.
Reach for `DB().QueryContext` where that trade is wrong for a
particular call site.

### `Exec` answers 0, not -1, under `SET NOCOUNT ON`

`SET NOCOUNT ON` makes SQL Server send no row count at all. ADO.NET
synthesises -1 for that case; `go-mssqldb` does not, because it
accumulates a count only from a token that carries one, so what reaches
`Exec` is 0.

The 0 is passed through rather than turned into an error, because this
package does not know what your command was meant to affect. It does
mean a count of 0 is ambiguous under `NOCOUNT` — it does not mean the
command had no effect — which is a reason not to turn `NOCOUNT` on in a
command whose count you intend to read. If you came from a .NET service
and are checking for -1, that check will never fire here.

### Zero means "default"; negative means "off"

Every pool and deadline field reads zero as "use the default", which is
what makes `Config{Host: …, Database: …}` a correctly configured pool
rather than an unbounded one. A limit is switched off with a *negative*
duration, matching `database/sql`'s own convention for its setters.

`MaxOpenConns` and `MaxIdleConns` may not be negative at all, and
`Validate` rejects them: `database/sql` reads a negative there as
"unlimited", and an unbounded pool is the failure this package exists to
prevent. `MaxIdleConns` above `MaxOpenConns` is likewise rejected rather
than silently reduced the way `database/sql` would, so you learn that
your configuration was not what you wrote.

The one that surprises people is `QueryTimeout: -1`. It does not mean
"no timeout, use the driver's" — the driver's is off. It means an
operation whose caller supplied no deadline can wait forever on a
silently dead socket. It is an opt-out, not a tuning knob.

### Oracle takes a URL, not a TNS connect descriptor

`WithDSN` on the Oracle package requires an `oracle://` URL. A TNS
connect descriptor or a JDBC string is rejected with an error saying so.

That is not an oversight. The way this package keeps the driver's own
timeouts off on a supplied connection string is by parsing it, deleting
every spelling of every timeout option, and setting them itself — and
that rewrite only works on a URL. Passing a string whose timeout policy
cannot be enforced would silently reintroduce exactly the failure
[ADR-0003 on context as the only timeout](docs/adr/0003-context-is-the-only-timeout.md)
exists to prevent, so it is refused instead. Wallets, SSL and most other
options are URL query parameters and are unaffected.

### One SQL Server dial timeout survives, on purpose

Every Oracle timeout option is overwritten. SQL Server is one short of
that: `msdsn` reads a `dial timeout` from a supplied connection string
and wraps the dial's context in it, and this package leaves it alone.

It is left alone because it bounds *establishing* a connection rather
than running an operation, so `context` is still the only authority over
how long work may take — which is the guarantee ADR-0003 actually makes.
But a caller who sets `dial timeout` has changed something real, and the
claim that no timeout parameter survives would be too strong. What is
forced to zero is `ConnTimeout`, the one that governs an operation;
`KeepAlive` is likewise left alone, because a keepalive is not a timeout
and it helps detect a dead peer.

### An Oracle cursor's first fetch outruns the deadline

The single place in either package where `context` is not the authority
ADR-0003 says it is. Opening a cursor is bounded by the context like any
other statement, and so is every fetch after the first — but the first
fetch is `go-ora`'s `RefCursor.Query`, which takes no context and arms
nothing that watches one. A deadline expiring during it is noticed when
that fetch returns rather than when it expires, so a call whose first
batch of rows is slow to produce overruns by however long that took.

It is inherited from `go-ora` v2.9.0 rather than chosen here, and the
integration suite pins it so that a driver which fixes it is noticed. A
caller who cannot afford the overrun is better served by a procedure
that returns its rows through a table function they can query directly.

The same fetch has a second consequence, and it is the one to watch if
you branch on sentinels. When the engine breaks off its reply during
that first fetch, the driver stops reading without taking the reason off
the wire — so a failure raised there arrives **unlabelled**, including
an `ORA-20xxx` that would be `ErrProcedureRaised` anywhere else. Nothing
is guessed in its place. The connection is closed rather than returned
to the pool, because what went unread stays on the session and would
otherwise reach the next caller's statement; the cost is a reconnect,
paid only on a failure.

### An Oracle cursor needs a transaction sqlbridge began

Closing the connection described just above is the repair that keeps a
poisoned session out of the pool, and it is the one thing that does not
survive being handed a transaction from outside. It works through
`conn.Raw`, which `*sql.Conn` has and `*sql.Tx` does not, and the
`ErrConnReset` that triggers it is not an error `database/sql`
recognises and cleans up after by itself.

`DB.Tx` therefore begins its transaction on a connection it holds for
the transaction's lifetime, and reads cursors normally. `WrapTx` has no
connection to reach, so a call carrying a `Cursor` on a wrapped
transaction is rejected as `ErrInvalidConfig` before any I/O rather than
run without the repair. An error you can see beats a pool poisoned
silently — the same trade
[ADR-0003](docs/adr/0003-context-is-the-only-timeout.md) makes when it
rejects a connection string whose timeout policy cannot be enforced.

Everything else works on a wrapped Oracle transaction unrestricted, and
SQL Server carries no equivalent restriction: it has no cursors to read
and needs no session condemned.

## Nothing is retried

Neither package retries anything, per
[ADR-0005 on classifying transient failures](docs/adr/0005-classify-transient-failures-instead-of-retrying.md).
A procedure that debits an account is never applied twice without your
say-so.

What is already retried underneath is `database/sql`'s own handling of
`driver.ErrBadConn`: a statement that fails that way is retried on a
cached connection twice and then once on a fresh one before the failure
reaches you. That covers the stale-socket case, `go-ora` documents it as
its failover mechanism, and it is not duplicated here.

One call does not get it. An `oracle.Call` carrying a `Cursor` has to
pin a single connection for its whole life, because a cursor is only
valid on the session that produced it — and a statement run on a pinned
connection is not a pooled statement, so there is no second connection
for `database/sql` to fall back to. A call without a cursor goes through
the pool and keeps the retry.

The one exception is a connection `oracle.Call` condemns by hand, for
the cursor case described above. That is not a retry — the failed call
still fails — it replaces a report the driver owed and did not make, so
that a session with an unread error on it is not handed to the next
caller.

For everything else, branch on the sentinel:

```go
switch {
case errors.Is(err, mssql.ErrTransient):
    // Safe to repeat? Only you know. Retry loop goes here.
case errors.Is(err, mssql.ErrConstraintViolation):
    // 409 or 422.
case errors.Is(err, mssql.ErrProcedureRaised):
    // A business rejection. Do not page anyone.
case errors.Is(err, mssql.ErrUnavailable):
    // No usable session: unreachable server or rejected login alike.
case errors.Is(err, mssql.ErrInvalidConfig):
    // A mistake in the configuration or in the call itself.
}
```

The driver's own error stays wrapped underneath, so `errors.As` still
yields `mssql.Error` — a value type, carrying `Number` — or
`*network.OracleError` — a pointer, carrying `ErrCode` — when you need
an exact engine number the five sentinels do not capture. Context
cancellation and deadline errors are wrapped without a sentinel, so
`errors.Is` against `context.DeadlineExceeded` works the way it does
everywhere else.

## Two packages that will not converge

`mssql` and `oracle` are deliberately parallel — same constructor, same
options, same error names, same three operations — and deliberately not
interchangeable. There is no shared interface, no dialect selector, and
no plan to add one, per
[ADR-0001 on parallel packages](docs/adr/0001-parallel-packages-per-engine.md).

The engines genuinely differ, and the differences are exactly the ones
that would have to be hidden: SQL Server sends a procedure's outputs
only after its rows, while Oracle sends them with the reply; SQL Server
has a return status and Oracle has none; Oracle
cannot return a result set except through a cursor and needs a declared
size on a string output parameter; one addresses a database and the
other a service. An interface over that pair would have to lie about at
least one of them, and the lie would be discovered in production.

The parallelism is a convention rather than something the compiler
enforces. A change to one package is incomplete until the other matches
or records a reason not to.

## The theory this rests on

A Python implementation of this same job runs in production and times
out there, and the cause was never diagnosed. That is the real reason
this package exists: nothing in the Python implementation reports pool
saturation, so a pool that is too small, a database that is too slow,
and a connection that died quietly all look identical.

This package is built on the theory that the timeout was one of three
things — pool churn, a dead pooled connection handed back out, or a
driver-level timeout firing independently of the application's intent —
which are the three things it now prevents. **That theory is untested
against the actual incident.** If the Python service still exists and
still fails, running the two side by side and comparing them against
`db.pool.wait_time` and the connection gauges above would either confirm
it or reveal something this design does not address. Nobody has done
that yet.

[Migrating from the Python implementation](docs/migrating-from-python.md)
covers the behaviour differences a caller will notice on the way across.

## Reading further

- [CONTEXT.md](CONTEXT.md) — the vocabulary these packages use, and what
  each term deliberately avoids being called
- [ADR-0001: parallel packages per engine](docs/adr/0001-parallel-packages-per-engine.md)
- [ADR-0002: own the connection pool](docs/adr/0002-own-the-connection-pool.md)
- [ADR-0003: context is the only timeout](docs/adr/0003-context-is-the-only-timeout.md)
- [ADR-0004: never hand out a live result set](docs/adr/0004-never-hand-out-a-live-result-set.md)
- [ADR-0005: classify transient failures instead of retrying](docs/adr/0005-classify-transient-failures-instead-of-retrying.md)

`scripts/verify.sh` is the single definition of green and is what CI
runs. It takes `gofmt`, `go vet` and the default suite, which needs no
container runtime; `scripts/verify.sh integration` takes the suite
behind the `integration` build tag, which starts real engines and does
need one. See
[the development workflow](docs/agents/dev-workflow.md) for how the
branches and batches are arranged.

Note for anyone on Apple Silicon: Oracle Database Free has no ARM build,
so the Oracle integration suite cannot run there. Run the default suite
only.
