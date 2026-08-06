# Make context the only timeout and disable the drivers' own

Both drivers ship timeout options that compete with `context`, and on
Oracle the competition is actively harmful. `go-ora`'s `TIMEOUT` option
defaults to a fifteen-second socket read/write timeout that can fire
ahead of a context deadline: users report a query dying on socket read
I/O with a sixty-second `TIMEOUT` and a thirty-second context deadline,
and [go-ora issue 678][ora678] reports the same failure leaving Oracle
row locks unreleased. Microsoft points the same way for their driver,
annotating the `ConnTimeout` field with "Use context for timeouts."

We force both drivers' timeout options off and treat `context` as the
only authority on how long an operation may take.

Amended during ticket 05, which is the first code written against
`go-ora` rather than about it. Three corrections, none of which changes
the decision:

- `go-ora` v2.9.0 no longer defaults `TIMEOUT` to fifteen seconds; it
  parses to zero unless a connection string asks for one. The option is
  still forced, because a supplied connection string can still ask and
  because a default that has moved once can move back.
- Oracle's separate `CONNECTION TIMEOUT`, which the spec left open, is
  forced to zero as well. `go-ora` accepts zero there and reads it as
  "no dial timeout", and it dials with `DialContext`, so the dial stays
  bounded by the caller's context. Every timeout option `go-ora` reads
  is therefore overwritten.
- That is not true of SQL Server, and this ADR used to claim it was.
  `msdsn` parses `dial timeout` from a supplied connection string and
  wraps the dial's context in it, and this library leaves that alone on
  purpose. It bounds establishing a connection rather than running an
  operation, so `context` remains the only authority over how long work
  may take — but a caller who sets it has changed something, and saying
  no timeout parameter survives was too strong.

Amended again during ticket 06, the first code to run an operation
against Oracle rather than only connect to one. With the driver's own
timeouts off, breaking the connection is the only way an operation is
stopped, and running one against a real engine shows two things about
that:

- `go-ora` does not report the caller's context when the break reaches a
  running operation. What comes back is the engine's answer to the break
  — `ORA-01013`, a driver error, where every Go caller expects a context
  error. The `oracle` package restores the context error when its own
  context is what ended, keeping the engine's account wrapped
  underneath, so `errors.Is` against `context.DeadlineExceeded` works
  here the way it does everywhere else. `go-mssqldb` reports `ctx.Err()`
  itself and needs none of that, which is the one place the two
  packages' error handling genuinely differs. A context that ends before
  an operation reaches the driver at all — while it waits for a
  connection, say — still arrives as itself, from `database/sql`.
- A caller inherits one more limit with the driver's timeouts gone: a
  break reaches a session running SQL within a moment, and a session
  sleeping in `DBMS_SESSION.SLEEP` only when it wakes. A deadline is
  therefore prompt against work and not against a sleep. Nothing short
  of killing the session would improve on that, and this library does
  not kill sessions.

Amended a third time during ticket 07, which is the first code to read
an Oracle cursor, and which found the one operation this decision does
not reach. `go_ora.WrapRefCursor` takes a context and passes it only to
the call that wraps the rows; the fetch itself is `RefCursor.Query`,
which takes no context and arms nothing that watches one. A deadline
expiring during a cursor's first fetch is therefore noticed when the
fetch returns rather than when it expires, and the call overruns by
however long the rows took to produce. Opening the cursor is bounded
normally, and so is every fetch after the first.

Nothing in this library can close that gap. The session's context
watchdog is armed by the driver's own unexported `StartContext`, and
running the fetch on a goroutine to abandon it at the deadline would
trade a missed deadline for a connection held past it — which is the
leak ADR-0004 exists to prevent. So it is documented on `oracle.Cursor`,
where a caller declaring a cursor will see it, and pinned by an
integration subtest that sleeps inside a fetch under a shorter deadline
and asserts the overrun. A driver that honours the context makes that
subtest fail, which is the prompt to delete this amendment.

[ora678]: https://github.com/sijms/go-ora/issues/678

## Considered Options

Keeping a generous socket timeout as a second layer of defence — long
enough not to interrupt real work, short enough to break a wedged
connection — was tempting and rejected. On Oracle the socket timeout
firing at all is the failure we are trying to avoid, so a backstop built
from it trades a hang for a leaked row lock.

## Consequences

With driver timeouts off, an operation whose context carries no deadline
could wait indefinitely on a silently dead socket, because a Go socket
read has no timeout of its own and the kernel will not help a connection
that is only waiting to receive. The package therefore applies a default
deadline when the caller supplies none. That default is the only thing
between a careless caller and an unbounded wait, so setting it to zero is
a deliberate opt-out rather than a tuning knob.

A connection string supplied through the escape hatch is parsed and has
its timeout parameters overwritten before use: all of them on Oracle,
and all but the dial timeout on SQL Server. Configuration cannot
reintroduce a driver-level timeout over an operation, which is
surprising enough to be worth saying out loud in the option's
documentation.

On Oracle that overwrite is a URL rewrite, because `go-ora` takes a
connection string rather than a parsed configuration. A connection
string that is not an `oracle://` URL — a TNS connect descriptor, a
JDBC string — therefore cannot be rewritten, and is rejected rather
than passed through: passing one through would leave it silently
running without the policy this decision exists to guarantee.

Callers now inherit a real obligation: a long-running procedure needs an
explicitly longer deadline, and a caller who wants no deadline at all has
to say so.
