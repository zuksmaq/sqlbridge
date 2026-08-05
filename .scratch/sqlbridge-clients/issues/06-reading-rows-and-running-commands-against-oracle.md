# 06 — Reading rows and running commands against Oracle

**What to build:** the guarantees ticket 03 proved for SQL Server, now
proven for Oracle: rows read through a self-closing iterator, commands
reporting their affected-row count, and no way for a caller to leak a
connection whichever way they stop reading.

**Blocked by:** 05 — An Oracle client that connects, or fails at startup
saying why.

**Status:** ready-for-agent

- [ ] A query returns an iterator over rows and an error, with the same
      signature shape as the SQL Server package
- [ ] Rows read to exhaustion return the connection to the pool,
      asserted through the pool statistics
- [ ] Breaking out of the loop partway through returns it too
- [ ] A panic in the loop body returns it too
- [ ] A pool limited to one connection survives a partially-read query
      followed by another query, which must not block
- [ ] A query that fails before yielding anything reports its error on
      the first iteration
- [ ] A command reports how many rows it affected
- [ ] An injected deadline fires as a context deadline error rather
      than a driver timeout, proven with a deliberately slow statement
      and a short configured timeout — this is the case ADR-0003 exists
      for, so it matters more here than on SQL Server
- [ ] A caller's own longer deadline is honoured over the configured
      default
- [ ] A cancelled or timed-out statement leaves no row lock behind,
      since an unreleased lock is the damage ADR-0003 cites
- [ ] A real unique constraint violation surfaces as the constraint
      sentinel
- [ ] One client is safe to use from many goroutines at once, proven
      under the race detector
- [ ] The default suite still passes with no container runtime present
