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

## Comments

**The deadline arrives as `ORA-01013`, and only this package can turn
it back into a context error.** The criterion above asks for a context
deadline error rather than a driver timeout, and the first run against
a real engine failed all three deadline tests with `ORA-01013: user
requested cancel of current operation`. `go-ora` v2.9.0 does not report
the caller's context anywhere. It stops an operation by breaking the
connection — `network/session.go`, `StartContext` — and what comes back
is the engine's account of that break. `go-mssqldb` answers with
`ctx.Err()` itself, which is why ticket 03 needed nothing here and this
one does.

`classify` therefore takes the operation's context and restores the
context error when its own context is what ended, keeping the engine's
error wrapped underneath so `errors.As` still yields
`*network.OracleError`. The rule is narrow deliberately: only a
cancellation the engine itself reports is read this way, so a real
failure arriving just as the deadline expires keeps its own label, and
an `ORA-01013` arriving while the context is still live — a DBA's
cancel, most likely — is left to speak for itself. That is the one
place the two packages' error handling genuinely differs, so `mssql`'s
`classify` gained a comment saying so, since an asymmetry nobody
recorded is indistinguishable from drift.

An integration subtest asserts the `ORA-01013` underneath the context
error rather than only the context error, so a driver that starts
reporting the context itself fails loudly rather than quietly leaving
this translation as dead code.

**A break is prompt against work, and reaches a sleeping session only
when it wakes.** The deadline tests were first written around
`DBMS_SESSION.SLEEP(30)` under a one-second `QueryTimeout`, and took
the full thirty seconds to report. Oracle notices a break between the
steps of a running statement; a session asleep in `DBMS_SESSION.SLEEP`
does not look until it wakes. Nothing whose cancellation is being timed
sleeps now — the deadline cases count a join too large to finish, and
are cut in about a second — and the elapsed time is asserted, which is
the only thing that would have caught this. The one remaining sleep is
in the subtest where nothing is cancelled at all.

This is the engine's answer to a break rather than anything this
package decides, and nothing short of killing the session would improve
on it, so ADR-0003 records it as a limit a caller inherits along with
the driver's timeouts being off.

**`Exec` counts what a block changed, not the block.** The mirror image
of ticket 03's `NOCOUNT` finding, and it went the other way. `Exec`'s
documentation was written claiming that a command whose changes happen
inside an anonymous PL/SQL block reports 0, by analogy with a server
declining to count. The subtest written to pin that claim disproved it:
`BEGIN INSERT … ; END;` reports 1. The documentation now says what the
engine does and the subtest holds it there. Nothing is claimed about
DDL, which no test here provokes a count from.

**The row-lock criterion is proven for the timed-out half.** A block
that takes the row lock and then runs long is cut by the injected
deadline, the break rolls it back, and a second client — a separate
session, so the lock is not its own to pass through — updates the same
row immediately afterwards. The cancelled path reaches the same code
and differs only in which error `ctx.Err()` reports, which the
`classify` unit tests cover; no second container test was written for
it. The criterion says "cancelled or", so this satisfies it, but which
half carries the proof is worth recording.

**A review finding not taken.** The query-deadline subtest bounds
elapsed time where `mssql`'s counterpart does not, which reads as
parity drift. It stays, and the divergence is the point: this ticket is
where an unbounded wait under a short deadline was actually found, and
that bound is what found it.
