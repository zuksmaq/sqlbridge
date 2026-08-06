# Classify transient failures instead of retrying them

`database/sql` already replaces a connection that fails with
`driver.ErrBadConn`, retrying on a cached connection twice and then on a
fresh one, and `go-ora` documents that as its failover mechanism. Stale
pooled connections therefore recover without any help from us, which
covers the failure people usually have in mind when they ask for retries.

Retrying anything beyond that is unsafe here. This library cannot know
whether a procedure is idempotent, and a call that timed out mid-flight
may still be executing on the server, so repeating it can apply a
business operation twice. We classify failures instead: `ErrTransient`
marks one that repeating could plausibly fix, and the caller — who knows
whether repeating is safe — decides.

Amended during ticket 07, which found the one place a connection has to
be condemned by hand. Leaving `driver.ErrBadConn` entirely to
`database/sql` assumes the driver reports a connection it has broken,
and for one operation `go-ora` v2.9.0 does not: when the engine breaks
off its reply during a cursor's first fetch, `RefCursor.Query` stops
reading without taking the reason off the wire and hands the connection
back as though it were healthy. What it left unread stays on the
session, and the next statement to use that connection is given somebody
else's error — which is how this was found.

`oracle.Call` therefore condemns that one connection itself, with
`conn.Raw` returning `driver.ErrBadConn` so `database/sql` closes it
instead of pooling it. This does not reintroduce retrying, which remains
the caller's decision and the whole point of this ADR: nothing is
repeated, and the failed call still fails. It replaces a report the
driver owed and did not make, for one narrowly detected condition, and a
driver that recovers there makes it dead code.

## Considered Options

Retrying reads only, on the grounds that a query is idempotent by
construction, was rejected because that construction does not hold. A
query is free to invoke a function with side effects, so "it is only a
read" is an assumption about the SQL, not a property of it.

A configurable retry option was rejected for a blunter reason: it puts
the dangerous behaviour one line away from anyone skimming the
documentation for a way to make deadlock errors go away, and code that
retries a debit reads exactly like code that is safe.

## Consequences

Deadlock-victim and throttling errors reach the caller, so a caller that
wants them handled writes the loop. The classification is the useful part
and the part worth getting right; the loop is four lines.

The underlying driver error stays wrapped and reachable, so a caller
needing an exact engine error number can still get at it rather than
being limited to our five sentinels.
