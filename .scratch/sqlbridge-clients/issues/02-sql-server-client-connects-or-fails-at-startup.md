# 02 — A SQL Server client that connects, or fails at startup saying why

**What to build:** a consumer constructs a SQL Server client from a
host, database, user and password and gets a correctly tuned connection
pool without configuring anything. A mistake in the configuration fails
at construction rather than on first traffic, and an unreachable server
or a rejected login fails the same way. A consumer who needs startup not
to depend on the database can opt out of that check. The pool is
reachable, so a transaction or `messaging/outbox` can share it.

The full error vocabulary lands here too, because construction already
needs to classify a failure. Only the sentinels a container can provoke
at this stage are proven end to end; the rest are proven by the tickets
that can provoke them.

**Blocked by:** 01 — Module scaffold, CI, and the shared pool core.

**Status:** ready-for-agent

- [ ] Configuration carries host, port, database, user and password
      alongside the pool and deadline settings, and a zero port selects
      1433
- [ ] Validation rejects a missing host and a missing database, and
      reports them as an invalid-configuration error
- [ ] Construction takes a context as its first argument, because it
      performs I/O — this departs from `vault`'s constructor on purpose
- [ ] The resolved pool settings are observable through the exposed pool
      statistics, for the bare default case and for the case where only
      the open connection limit was set
- [ ] Construction performs one ping and reports failure as an
      unavailable error, wrapping the underlying cause
- [ ] A failed ping closes the pool before returning, so a failed
      construction leaks nothing
- [ ] Opting out of the startup check performs no I/O at all, which is
      what makes the rest of this ticket testable without a database
- [ ] A supplied connection string is accepted as an alternative to the
      configured fields
- [ ] The driver's own connection timeout is forced off on both the
      built and the supplied path, and this is asserted directly since
      it cannot be observed through the public API
- [ ] The client writes nothing anywhere unless a logger is supplied,
      and never logs a password, a connection string or a parameter
      value
- [ ] Supplying a meter registers the pool instruments from ticket 01
- [ ] Five sentinel errors exist and are documented: invalid
      configuration, unavailable, transient, constraint violation, and
      procedure-raised
- [ ] The unavailable error's doc comment states that it covers a
      rejected login as well as an unreachable server, since collapsing
      those is a deliberate consequence of a small taxonomy
- [ ] Classification maps representative engine error numbers onto each
      sentinel, and is asserted directly
- [ ] Context cancellation and deadline errors are wrapped without a
      sentinel, so `errors.Is` against the standard context errors keeps
      working
- [ ] The driver's own error remains reachable underneath, so a caller
      can still get at an exact engine error number
- [ ] Closing the client closes the pool
- [ ] The default suite covers everything above with no container
      runtime present
- [ ] An integration-tagged test connects to a real SQL Server, and a
      wrong password surfaces as an unavailable error
- [ ] Per-engine container helpers live under an internal test package,
      following `messaging/outbox`'s shape
