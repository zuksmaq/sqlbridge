# 03 — Reading rows and running commands against SQL Server

**What to build:** a consumer reads rows from a query and runs commands
for their effect, and cannot leak a connection while doing either. There
is no close call to forget: the connection goes back to the pool however
the caller stops reading. This is the ticket that proves the guarantee
the whole package exists for, so its tests are behavioural rather than
structural — a leak shows up as pool statistics that disagree, or as a
second query that blocks.

**Blocked by:** 02 — A SQL Server client that connects, or fails at
startup saying why.

**Status:** ready-for-agent

- [ ] A query returns an iterator over rows and an error, rather than a
      result set the caller must close
- [ ] Rows read to exhaustion return the connection to the pool,
      asserted through the pool statistics rather than assumed
- [ ] Breaking out of the loop partway through a result set returns the
      connection just the same
- [ ] A panic in the loop body also returns the connection
- [ ] A pool limited to one connection survives a partially-read query
      followed by another query, which must not block — this is the
      test that would actually catch a leak
- [ ] A query that fails before yielding anything reports its error on
      the first iteration, and this wart is documented on the method
- [ ] A command reports how many rows it affected
- [ ] The command path documents that SQL Server answers -1 when
      `SET NOCOUNT ON` is in effect, and that this is the server's
      answer rather than an error
- [ ] Any deadline injected because the caller supplied none fires as a
      context deadline error, not as a driver timeout, proven with a
      deliberately slow statement and a short configured timeout
- [ ] A caller's own longer deadline is honoured over the configured
      default, proven the same way
- [ ] A real constraint violation surfaces as the constraint sentinel
- [ ] One client is safe to use from many goroutines at once, proven
      under the race detector
- [ ] The default suite still passes with no container runtime present

## Comments

**The `SET NOCOUNT ON` count is 0, not -1.** The criterion above asks
for -1 to be documented. Checked against SQL Server 2022 and
`go-mssqldb` v1.10.0, the answer is 0. The -1 is an ADO.NET convention
that this driver does not implement: `tokenProcessor.iterateResponse`
accumulates a row count only when a DONE token carries the `doneCount`
flag, and under `NOCOUNT` the server sends no count at all, so the
count stays at its zero value.

`Exec` therefore documents 0, and warns that a 0 under `NOCOUNT` does
not mean the command had no effect — which the integration test proves
by counting the row the command inserted while reporting 0. The
substance of the criterion holds: the count is the server declining to
answer rather than an error, and it is passed through unchanged.

**The pool-of-one test needed a caller-supplied deadline to have
teeth.** Written the obvious way it passed even with `rows.Close()`
deleted: with no deadline of its own the query gets an injected one,
and cancelling it on the way out makes `database/sql` close the rows on
another goroutine, which released the connection before the second
query asked for it. The test now gives the first query a deadline of
its own, so nothing is injected, nothing is cancelled, and releasing
the connection is the iterator's job alone. Deleting the close then
fails the test by blocking for the full ten seconds.

**A cancelled statement's connection is discarded, not returned.**
Observed after a deadline fires mid-query: the pool reports nothing in
use and nothing open. The session's protocol state is unknown, so
`database/sql` closes the connection rather than pooling it. Nothing
leaks, but a timeout costs a reconnect, which is worth knowing when
reading the churn this package exists to avoid. The test asserts only
the half that matters — that nothing is left on loan — since the
discard is the standard library's decision and not this package's to
pin.

The spec's `Exec` paragraph has been amended to match the first of
these findings.
