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
