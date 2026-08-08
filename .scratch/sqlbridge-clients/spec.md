# SQL Server and Oracle clients for traditional procedure work

Status: ready-for-agent

## Problem Statement

Go services need to do traditional database work against Microsoft SQL
Server and Oracle — read rows, change data, call stored procedures — and
there is no house way to do it. Every service that needs it reaches for
`database/sql` directly and re-derives the same decisions, badly.

The decisions get made badly because `database/sql`'s defaults are
tuned for a short-lived program, not a service that runs for months. It
retains two idle connections, so a service under any real concurrency
opens and closes connections continuously and looks slow while the
database sits idle. It reuses a connection forever, so a socket that a
firewall, a load balancer or an Oracle idle-time profile killed while
nobody was watching gets handed out to the next caller as though it
worked. Neither default announces itself; both surface as latency, and
then as timeouts.

The drivers make it worse rather than better. `go-ora`'s `TIMEOUT`
option defaults to a fifteen-second socket read/write timeout that can
fire ahead of the caller's context deadline, and it has been reported to
abort a query while leaving Oracle row locks unreleased. So a service
that carefully sets a thirty-second deadline can still die at fifteen
seconds, for a reason that appears nowhere in its own code, and leave
damage behind when it does.

A Python implementation of this same job already runs in production and
times out there. Its author does not know why, which is the real
problem: nothing in it reports pool saturation, so there is no way to
tell a pool that is too small from a database that is too slow from a
connection that died quietly. Every failure looks identical.

Layered on top, the procedure-calling surface of both drivers is
unpleasant enough that people avoid it. SQL Server will not populate a
procedure's output parameters until every row of its result set has been
read, so reading an output parameter too early yields a zero value and no
error at all. Oracle cannot return a result set from a procedure except
through a `SYS_REFCURSOR` out parameter that the caller must then
separately wrap, and it refuses string out parameters that do not declare
a size. These are protocol facts that every caller currently rediscovers
by hand.

## Solution

Two small Go packages, one per engine, each exposing the same three
operations: a query read for its rows, a command run for its effect, and
a procedure call.

The packages own their connection pool so they can configure it
correctly, and expose the underlying pool so a caller can still run a
transaction or share it with `messaging/outbox`. The drivers' own
timeouts are switched off and `context` becomes the only authority on how
long anything may take, with a default deadline applied when a caller
supplies none so that nothing can wait forever. A connection is never
left in the caller's hands to release: a query hands back an iterator
that closes itself, and a procedure call drains its result set through a
caller-supplied row sink before it returns, which turns SQL Server's
read-the-rows-first constraint into a guarantee that output parameters
are valid the moment the call returns.

Failures arrive as a small set of sentinel errors a caller can branch on,
with the driver's own error still wrapped underneath. Pool statistics are
available as OpenTelemetry instruments, so the next time something times
out in production there is a number that says why.

The two packages are deliberately parallel — same constructor, same three
operations, same option and error names — but they are not
interchangeable, because the engines genuinely differ and hiding that
would mean lying.

## User Stories

1. As a Go service developer, I want to construct a SQL Server client
   from a host, database, user and password, so that I do not have to
   learn a connection string format to get started.
2. As a Go service developer, I want to construct an Oracle client from
   a host, service, user and password, so that the two engines feel the
   same to set up.
3. As a Go service developer, I want construction to fail immediately
   when a required field is missing, so that a misconfiguration surfaces
   at startup rather than on first traffic.
4. As a Go service developer, I want construction to verify it can
   actually reach the database, so that a wrong password or a typo'd
   host is a startup error rather than a mystery six hours later.
5. As a Go service developer, I want to opt out of that startup check,
   so that a service can start while its database is briefly down and
   recover on its own.
6. As a Go service developer, I want sensible pool limits without
   configuring anything, so that I get a production-ready pool by
   writing nothing.
7. As a Go service developer, I want to override any pool limit, so
   that I can size the pool for my own workload and my server's session
   limit.
8. As a Go service developer, I want to run a query and read its rows,
   so that I can do the most ordinary thing a database client does.
9. As a Go service developer, I want the connection released when I stop
   reading rows early, so that a `break` or an early `return` in my loop
   cannot leak a connection.
10. As a Go service developer, I want the connection released when my
    loop panics, so that a bug in my scanning code does not also drain
    the pool.
11. As a Go service developer, I want no `Close` call to remember after
    a query, so that the commonest cause of pool exhaustion in Go is not
    available to me.
12. As a Go service developer, I want to run a command and learn how
    many rows it affected, so that I can tell an update that matched
    nothing from one that worked.
13. As a Go service developer, I want to call a stored procedure by
    name, so that I do not hand-write `EXEC` or a PL/SQL block.
14. As a Go service developer, I want to pass input parameters by name,
    so that adding a parameter to a procedure does not silently shift
    the meaning of my existing arguments.
15. As a Go service developer, I want to receive output parameters into
    my own variables, so that I do not parse them out of a result set.
16. As a Go service developer, I want output parameters to be populated
    the moment the call returns, so that I cannot read one too early and
    get a zero value with no error.
17. As a Go service developer, I want in-out parameters, so that I can
    call procedures that revise a value I pass in.
18. As a Go service developer, I want to read a procedure's result set
    through a function I supply, so that rows are typed and nothing is
    held in memory.
19. As a Go service developer, I want a SQL Server procedure's return
    status, so that I can call procedures that report their outcome that
    way.
20. As a Go service developer, I want an Oracle procedure's cursor
    result set to arrive the same way a SQL Server one does, so that the
    only difference I see is the parameter I declare.
21. As a Go service developer, I want to declare a size on an Oracle
    string output parameter, so that the driver has the buffer it
    requires.
22. As a Go service developer, I want a malformed call — a nil
    destination, two row sinks, a duplicated parameter name — reported as
    an error, so that a mistake in my call is not a panic in production.
23. As a Go service developer, I want every operation to take a
    `context.Context` first, so that my request's cancellation reaches
    the database.
24. As a Go service developer, I want my own deadline always honoured,
    including one longer than the default, so that a legitimately slow
    nightly procedure can be given the time it needs.
25. As a Go service developer, I want a deadline applied when I supply
    none, so that a careless call cannot wait forever on a dead socket.
26. As a Go service developer, I want a context deadline to arrive as a
    context error, so that `errors.Is` against
    `context.DeadlineExceeded` works the way it does everywhere else.
27. As a Go service developer, I want to tell a constraint violation
    apart from a transient failure apart from an unreachable server, so
    that I can map a failure onto an HTTP status without reading error
    text.
28. As a Go service developer, I want an error my procedure raised
    deliberately to be distinguishable from one the infrastructure
    produced, so that a business rejection is not logged as an outage.
29. As a Go service developer, I want the driver's own error still
    reachable underneath, so that I can get at an exact engine error
    number when the sentinels are not specific enough.
30. As a Go service developer, I want nothing retried on my behalf, so
    that a procedure that debits an account is never applied twice
    without my say-so.
31. As a Go service developer, I want transient failures labelled as
    such, so that I can write my own retry loop where I know it is safe.
32. As a Go service developer, I want to reach the underlying pool, so
    that I can start a transaction.
33. As a Go service developer, I want to hand that pool to
    `messaging/outbox`, so that I can enqueue an outbox row in the same
    transaction as the work that caused it.
34. As a Go service developer, I want one client to be safe to share
    across goroutines, so that I do not build my own pool on top of the
    one I was given.
35. As a Go service developer, I want a client I can close, so that a
    test or a short-lived command releases its connections promptly.
36. As a Go service developer, I want the client silent unless I supply
    a logger, so that a library does not write to my output uninvited.
37. As a platform engineer, I want to supply a connection string
    directly, so that a wallet, Kerberos or Azure AD deployment is not
    blocked on the config struct growing a field.
38. As a platform engineer, I want the timeout policy enforced even on a
    connection string I supplied, so that the guarantee cannot be
    undone by configuration.
39. As a platform engineer, I want a connection string whose timeout
    policy cannot be enforced to be rejected outright, so that I am
    never silently running without the protection.
40. As a DBA, I want the pool bounded by default, so that one
    misbehaving service cannot exhaust the instance's sessions.
41. As a DBA, I want connections retired on a schedule, so that a
    failover or a maintenance switch actually takes effect instead of
    being pinned by long-lived sessions.
42. As a DBA, I want idle connections closed after a few minutes, so
    that a quiet service stops holding sessions it is not using.
43. As an on-call engineer, I want to see how many operations waited for
    a connection and for how long, so that I can tell a pool that is too
    small from a database that is too slow.
44. As an on-call engineer, I want to see connections in use, idle and
    open, so that I can watch a pool saturate before it starts timing
    out.
45. As an on-call engineer, I want to see how many connections were
    retired for age, so that I can confirm the lifetime policy is doing
    something.
46. As an on-call engineer, I want those numbers as OpenTelemetry
    instruments, so that they land on the same dashboards as everything
    else.
47. As an on-call engineer, I want metrics collection to cost no
    background goroutine, so that observability is not itself a source
    of leaks.
48. As a package maintainer, I want both packages to expose the same
    shape, so that a reader who knows one knows the other.
49. As a package maintainer, I want the pool policy written once, so
    that fixing it fixes both engines.
50. As a package maintainer, I want the fast test suite to need no
    Docker, so that `go test ./...` stays usable everywhere.
51. As a package maintainer, I want a slower suite against real engines,
    so that the protocol assumptions this design rests on are checked
    rather than believed.
52. As a package maintainer, I want no exported interface, so that
    consumers declare the narrow interface they consume and fake that.
53. As a developer migrating from the Python implementation, I want the
    behaviour differences written down, so that I know what will change
    before I swap.

## Implementation Decisions

### Module and packages

A single Go module, `github.com/zuksmaq/sqlbridge`, Go 1.26. Packages
`mssql`, `oracle`, and `internal/pool`. No package at the module root.
No `go.work` and no per-engine module, per ADR-0001 and the layout
agreed with it: both drivers are pure Go, so the unused one costs a
`go.sum` entry rather than binary size, and a shared `internal/` package
avoids the multi-module release dance.

The two packages are parallel by convention, not by compiler
enforcement. A change to one is incomplete until the other matches or
records a reason not to.

### Dependencies

`github.com/microsoft/go-mssqldb` and its `msdsn` subpackage for SQL
Server. `github.com/sijms/go-ora/v2` for Oracle. `go.opentelemetry.io/`
`otel/metric` and `otel/attribute` for instruments, pinned to the
version `messaging` already uses. `database/sql`, `log/slog`, `iter` and
`context` from the standard library. `testcontainers-go` as a test-only
dependency, pinned to the version the other repos use.

No `sqlmock`, no mock framework, no ORM, no `sqlx`.

### Construction

`New(ctx, cfg, opts...) (*DB, error)` in both packages, with a `Config`
struct carrying a `Validate()` method and functional options for
cross-cutting concerns. Named `New`, not `NewClient`, to avoid
stuttering.

Note the `ctx` first parameter. This departs from `vault`'s
`New(cfg, opts...)` because this constructor performs I/O — it pings —
and the house Go standards require a context on anything that does. It
also means the caller bounds their own startup rather than inheriting a
timeout from us.

`Config` carries the connection identity — host, port, and database for
SQL Server or service for Oracle, plus user and password — and the pool
and deadline settings. Port zero selects the engine's default, 1433 or
1521.

Options are `WithLogger(*slog.Logger)`, `WithMetrics(metric.Meter)`,
`WithDSN(string)` and `WithLazyConnect()`.

### Zero values, and why zero cannot mean "off"

Every pool and deadline field treats zero as "use the default". This is
load-bearing: the whole point is that `Config{Host: …, Database: …}`
yields a correctly configured pool, so zero must not mean "no limit".

A negative duration disables that limit, matching `database/sql`'s own
convention for its setters. `MaxOpenConns` and `MaxIdleConns` may not be
negative and `Validate()` rejects them, because `database/sql` reads a
negative there as "unlimited" and an unbounded pool is the failure this
package exists to prevent.

This contradicts an earlier design sketch in which `QueryTimeout: 0`
opted out of the injected deadline. Zero-means-default wins; the opt-out
is negative. Document it on the field.

### Connection pool policy

Applied in `internal/pool` so it is written once. The defaults:

- `MaxOpenConns` 25. Bounded so one process cannot exhaust the server's
  sessions.
- `MaxIdleConns` defaults to whatever `MaxOpenConns` resolved to, not to
  a constant. An idle limit below the open limit is what causes
  continuous connection churn, and defaulting to a constant would mean
  that setting only `MaxOpenConns: 5` produced an invalid pair.
- `ConnMaxLifetime` 30 minutes.
- `ConnMaxIdleTime` 5 minutes.
- `QueryTimeout` 30 seconds.

`Validate()` rejects `MaxIdleConns` greater than `MaxOpenConns` rather
than silently reducing it the way `database/sql` would, so the caller
learns their configuration was not what they wrote.

Settings are applied before the pool is handed out and before any query
could have opened a connection under the old limits.

### Deadlines, and the drivers' own timeouts

Per ADR-0003, `context` is the only authority. Both drivers' own
statement timeouts are forced off, and a default deadline is applied when
the caller's context carries none. A caller's own deadline always wins,
including one longer than the default, because only the caller knows how
long the work should take.

For SQL Server this is `msdsn.Config.ConnTimeout` set to zero, which is
what Microsoft's own field documentation recommends. `DialTimeout` and
`KeepAlive` are left at their defaults; the former is bounded by the
context anyway since `database/sql` passes the caller's context into
`Connect`, and the latter is a keepalive rather than a timeout and helps
detect a dead peer.

For Oracle this is the `TIMEOUT` URL option set to zero, which is the
documented way to disable it.

Oracle's separate `CONNECTION TIMEOUT` option is unresolved and must be
settled during implementation. It defaults to 60 seconds and governs
only establishing a connection, which the caller's context also bounds.
Attempt to force it to zero; if the driver does not accept zero there,
leave it at its default, note it in the code, and amend ADR-0003, which
currently claims all timeout parameters are overwritten.

### Describing the connection, and the escape hatch

Both packages build their own connection string from `Config` so the
timeout policy is theirs to set. `WithDSN` accepts one instead, for the
cases the struct does not model.

Both paths converge on the same parse-then-force step, so a supplied
connection string cannot defeat the policy. For SQL Server that is
`msdsn.Parse`, mutate, then `NewConnectorConfig` — no string round-trip,
so exotic parameters survive. For Oracle it is a URL parse, delete any
case-insensitive match for the timeout option, set it explicitly, and
re-encode.

Because that Oracle rewrite only works on a URL-shaped connection
string, an `oracle://` scheme is required and anything else — notably a
bare TNS connect descriptor — is rejected with an error saying why.
Rejecting is deliberate: passing through a string whose timeout policy
we cannot enforce would silently reintroduce the failure ADR-0003
exists to prevent. Wallets, SSL and most other options are URL query
parameters and are unaffected; TNS descriptors and JDBC strings are the
casualty.

### Startup check

`New` performs one `PingContext` and wraps a failure as unavailable,
unless `WithLazyConnect()` was supplied. The ping is bounded by the
caller's context, falling back to the default query timeout when the
caller's context has no deadline. A failed ping closes the pool before
returning, so a failed construction leaks nothing.

### The three operations

`Query(ctx, sql, args...) iter.Seq2[*sql.Rows, error]` returns a
range-over-func iterator. The iterator closes the rows and cancels any
injected deadline however iteration ends — exhausted, `break`, `return`
or panic. Per ADR-0004 this is the whole point: no `Close` exists for a
caller to forget.

A query that fails before yielding anything reports its error on the
first iteration rather than as a second return value. This is a known
wart of the shape and is documented on the method.

`Exec(ctx, sql, args...) (int64, error)` returns rows affected.
Document that the count is the server's answer rather than an error
when `SET NOCOUNT ON` suppresses it.

This paragraph previously said SQL Server reports -1 in that case.
Amended during ticket 03: the -1 is an ADO.NET convention, and
`go-mssqldb` reports 0, because it accumulates a row count only from a
DONE token that carries one and `NOCOUNT` sends none. A 0 there is
therefore ambiguous and does not mean the command had no effect, which
is what `Exec` documents.

`Call(ctx, name, params...) error` takes the procedure name and its
parameters and returns only an error. Everything a call produces —
output parameters, return status, rows — is expressed as a parameter, so
there is no result struct.

`DB() *sql.DB` exposes the pool. `Close() error` closes it.

### Procedure calls

`Call` runs the procedure through a query rather than an exec, because a
procedure may return result sets, and drains every result set before
returning. On SQL Server the drain is mandatory rather than optional:
output parameters are not populated until the rows have been read. The
row sink therefore converts a protocol constraint into the guarantee
that output parameters and return status are valid when `Call` returns
without error.

If the row sink returns an error, draining stops and that error is
returned wrapped. Output parameters are then not guaranteed, which is
acceptable because the call failed.

Parameters are values built by package-native constructors, per the
design agreed in the grilling session. Driver types never appear in a
caller's code:

- SQL Server: `In`, `Out`, `InOut`, `Rows`, `ReturnStatus`.
- Oracle: `In`, `Out` with an optional `Size`, `InOut`, `Cursor`.

Parameter assembly validates as it goes and reports a malformed call as
an error, never a panic: a nil destination, more than one row sink, more
than one return status, an empty or duplicated parameter name.

SQL Server passes the procedure name directly to the driver, which
issues it as an RPC. Oracle synthesises an anonymous block calling the
procedure with named parameter notation, so the caller never writes
`BEGIN … END;`. An Oracle call carrying a cursor parameter pins a single
`*sql.Conn` for the whole call, because the cursor is only valid on the
session that produced it, and wraps it into rows on that connection.

Oracle string output parameters need a declared size. `Size` sets it;
document the default applied when it is omitted.

### Errors

Five sentinels per package, per the taxonomy agreed in the grilling
session: invalid configuration, unavailable, transient, constraint
violation, and procedure-raised. Wrapped with `%w`, compared with
`errors.Is`, never with `==`.

Unavailable means no usable session could be established, which covers a
dial failure and a rejected login alike. Say so in its doc comment,
because conflating those is a deliberate consequence of keeping the
taxonomy small.

Procedure-raised is detected by error number: at or above 50000 on SQL
Server, and the 20000–20999 range on Oracle.

Classification is a lookup over curated code sets. The driver's own
error stays wrapped underneath so `errors.As` still yields
`mssql.Error` — a value type, with `Number` — or
`*network.OracleError` — a pointer, with `ErrCode`. Context
cancellation and deadline errors are wrapped without a sentinel, so
`errors.Is` against the standard context errors keeps working.

No retry, per ADR-0005. `database/sql`'s existing `driver.ErrBadConn`
handling is inherited and must not be duplicated.

### Observability

`log/slog`, silent unless a logger is supplied. Nothing logged that a
caller did not already have: no parameter values, no passwords, no
connection strings.

Metrics are opt-in via `WithMetrics`. `DBStats` is reported through
observable instruments, so collection happens on the meter's schedule
and costs no goroutine and no polling: connections open, in use and
idle; the wait count and total wait duration; and connections closed for
exceeding their lifetime. Every instrument carries an engine attribute.

Wait count and wait duration are the reason this exists. A pool that is
too small does not fail, it queues, and rising wait duration is the only
unambiguous signal before the queue becomes timeouts.

### Concurrency and lifecycle

A client is safe for concurrent use, as a documented part of the
contract rather than an accident. It owns a pool, so `Close` is part of
the contract too, and a caller that forgets it holds connections until
the process exits.

### No exported interface

Neither package exports an interface, per ADR-0001. Consumers declare
the narrow interface they consume and fake that in their own tests.

## Testing Decisions

### What makes a good test here

Tests assert on external behaviour: construct a client as a consumer
would, run an operation, and check returned values, returned errors, and
observable pool state. No test asserts that a particular internal call
happened, and no test uses log output as a proxy for behaviour. The
suite should survive an internal rewrite.

Pool state is legitimate external behaviour here, not an implementation
detail, because it is exposed through `DB().Stats()` and because the
guarantees this package makes are precisely about it.

No mock framework and no `sqlmock`. Where a database is needed, a real
one in a container is the fake.

### The seams

Three, agreed with the developer, in descending order of how much they
carry.

The public API of `mssql` and `oracle` is the primary seam. More is
reachable here without a database than is obvious, because validation,
default resolution and connection-string construction all happen before
the ping, and `WithLazyConnect()` removes the ping.

`internal/pool` is the second seam, exercised directly. It is a shared
component with its own contract, so testing it at its own boundary is
not reaching inside either engine package, and it means the default and
validation table is written once rather than twice.

In-package tests of unexported helpers are the third and lowest seam,
used only for the two invariants the public API cannot observe: that a
supplied connection string has its timeout policy forced, and the
error-code classification tables. The first is the most important
invariant in the design and has no public observation point; the second
covers codes no container can be made to produce.

Nothing exists in the production code for testing's sake. There is no
injected clock, no injected connector, and no interface added for a
fake.

### Unit layer, no Docker

Default `go test`, which must pass with no container runtime present.

Through the public API:

- construction rejecting a missing host, a missing database or service,
  a negative connection limit, and an idle limit above the open limit
- construction with `WithLazyConnect()` performing no I/O at all
- resolved pool settings visible through `DB().Stats()`, covering the
  bare default case and the case where only `MaxOpenConns` was set
- `WithDSN` rejecting an Oracle connection string that is not
  `oracle://`
- malformed procedure calls reported as errors: nil destination, two
  row sinks, two return statuses, duplicate and empty parameter names

In `internal/pool`:

- the default resolution table, including that `MaxIdleConns` follows
  `MaxOpenConns`, that a negative duration survives resolution, and
  that zero never means "off"
- the validation table
- deadline injection: a context without a deadline gains one, a context
  with a deadline keeps it unchanged even when longer, and a
  non-positive duration injects nothing

In-package:

- a connection string that tries to set a timeout has it forced,
  covering both engines and both the struct-built and supplied paths
- the classification tables, mapping representative engine error
  numbers to each sentinel, and confirming that context errors pass
  through unwrapped by a sentinel while remaining `errors.Is`-matchable

Table-driven with named cases run through `t.Run`, and `t.Parallel()`
where independent.

### Integration layer

Behind a `//go:build integration` tag, matching the existing house
convention exactly.

SQL Server uses `testcontainers-go/modules/mssql`, which `outbox`
already depends on and whose image is already pulled locally. Oracle has
no official testcontainers module, so it uses a generic container running
`gvenzl/oracle-free:23-slim-faststart`, waiting on the readiness log
line. The integration job's timeout needs raising from the 15 minutes the
other repos use, because that image starts in about a minute.

What this layer must prove, per engine, because a hand-written fake
cannot:

- a query's rows read end to end
- a connection returned to the pool after a `break` partway through a
  result set, asserted through `Stats()`
- no leak under `MaxOpenConns: 1`: a partially-read query followed by a
  second query that must not block
- a command reporting its affected-row count
- a procedure with input and output parameters, where the output
  parameters are asserted immediately on return
- a procedure returning both a result set and output parameters, which
  is the case the row-sink design exists for
- a SQL Server return status, and an Oracle cursor result set
- an in-out parameter
- the injected deadline firing, using a deliberately slow statement and
  a short `QueryTimeout`, asserting a context deadline error rather
  than a driver timeout
- a caller's longer deadline being honoured over the default
- real error classification: a constraint violation, and a
  deliberately raised procedure error
- concurrent use of one client from many goroutines under the race
  detector

Tests never run against a real production, development or test
instance. Suites needing live credentials rot, leak, and fail for
reasons unrelated to the code.

### Prior art

`vault` is the closest model: in-package unit tests plus a
`//go:build integration` container suite, with CI running the default
suite with `DOCKER_HOST` pointed at a nonexistent socket so that a
reach for a container fails in our CI rather than in a consumer's
checkout. Copy that CI shape, including the deliberate `DOCKER_HOST`
sabotage. `messaging/outbox` is the model for per-engine test helpers
under `internal/dbtest`.

## Out of Scope

- Transactions as a modelled concept. `DB()` exposes the pool and
  `BeginTx` is the caller's to use. **Reversed** by
  `.scratch/sqlbridge-transactions/spec.md` and ADR-0006: the escape
  hatch is real, but a caller taking it loses the sentinels, the drain,
  the injected deadline and the guaranteed close, and re-implements all
  four differently at every call site.
- Retries of any kind, per ADR-0005.
- A shared interface, a dialect selector, or any way to write code that
  works against both engines unchanged, per ADR-0001.
- Struct mapping, row-to-struct scanning, and anything resembling an
  ORM. The row sink hands over `*sql.Rows` and the caller scans.
- Materialised result sets, row maps, and any API returning
  `[]map[string]any`.
- Bulk copy, table-valued parameters, Always Encrypted, and LOB
  streaming on SQL Server.
- Oracle Advanced Queuing, DRCP and server-side session pooling,
  continuous query notification, and array binding.
- TNS connect descriptors and JDBC strings through `WithDSN`, rejected
  on purpose because their timeout policy cannot be enforced.
- Azure AD and Kerberos as modelled configuration. Both are reachable
  through `WithDSN` if expressible as URL parameters.
- Schema migrations, query building, and statement caching beyond what
  `database/sql` already does.
- Any other engine. Postgres already has `pgx` in `messaging`.
- Health-check endpoints and readiness probes. The startup ping is not
  one; a caller that wants a liveness check can call `DB().PingContext`.
- Changes to the Python implementation. It is not touched, and this does
  not replace it as part of this spec.

## Further Notes

`ConnMaxLifetime` has no jitter, because `database/sql` offers none.
Connections created in a burst at startup will therefore expire in a
burst roughly thirty minutes later. In practice connections are created
over time and stagger themselves, but if a service ever shows a
half-hourly latency spike, this is the first thing to look at.

The Oracle container is 23ai. Production is likely older. The container
proves the driver and this package against 23ai, not against the server
you deploy to, and the out-parameter and cursor behaviour is the part
worth confirming against a real instance before anyone trusts this in
anger. That is a deliberate accepted risk, not an oversight.

Oracle Database Free has no ARM build, so the Oracle integration suite
cannot run on Apple Silicon. Anyone on that hardware runs the default
suite only.

The pool default of 25 is fine at four instances and at the limit around
twelve, on an Oracle instance with the common `sessions` value of 300.
It becomes wrong the day the service scales out, and nothing in the
package will warn about it. The wait-duration metric is what surfaces
the resulting queueing.

The Python implementation's production timeout was never diagnosed. This
package is built on the theory that it was pool churn, a dead pooled
connection, or a driver-level timeout firing independently of the
application's intent — the three things it now prevents. That theory is
untested against the actual incident. If the Python service still exists
and still fails, comparing its behaviour against this package's metrics
would either confirm the theory or reveal something this design does not
address.

ADR-0003 currently overstates the Oracle case by claiming every timeout
parameter is overwritten. Whether that becomes true depends on the
`CONNECTION TIMEOUT` question recorded above; amend the ADR to match
whatever the implementation settles on.

A previous session scaffolded this module and the work was deliberately
discarded so it could go through this process instead. Nothing survives
from it, and the two decisions it surfaced — the `ctx` parameter on
`New` and zero-means-default — are recorded above rather than lost.
