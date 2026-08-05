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
