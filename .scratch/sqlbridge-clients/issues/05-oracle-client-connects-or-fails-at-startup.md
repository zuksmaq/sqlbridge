# 05 — An Oracle client that connects, or fails at startup saying why

**What to build:** the same construction story as ticket 02, against
Oracle: a consumer supplies a host, service, user and password and gets a
correctly tuned pool, with mistakes and unreachable servers failing at
construction. Deliberately sequenced after the SQL Server client so
there is a settled shape to mirror — ADR-0001 notes the parallel shape
is held up by review rather than the compiler, and this is the cheapest
defence against drift.

This ticket also carries the Oracle timeout question the spec left open,
because it cannot be answered without a real server to try it against.

**Blocked by:** 02 — A SQL Server client that connects, or fails at
startup saying why.

**Status:** ready-for-agent

- [ ] Configuration carries host, port, service, user and password
      alongside the pool and deadline settings, and a zero port selects
      1521
- [ ] The option names, method set, sentinel names and constructor shape
      match the SQL Server package exactly, differing only where the
      engines genuinely differ
- [ ] The driver's socket read/write timeout is forced off on the built
      connection string, per ADR-0003 — this is the option that would
      otherwise fire ahead of the caller's deadline and has been
      reported to leave row locks unreleased
- [ ] A supplied connection string has the same option forced, asserted
      directly since it cannot be observed through the public API
- [ ] A supplied connection string that is not URL-shaped — notably a
      bare TNS connect descriptor — is rejected with an error saying
      why, because passing through a string whose timeout policy cannot
      be enforced would silently reintroduce the failure ADR-0003
      prevents
- [ ] Wallet and SSL options expressed as URL parameters still work
- [ ] The separate connection-establishment timeout is settled: attempt
      to force it off, and if the driver rejects that, leave it at its
      default and note why in the code
- [ ] ADR-0003 is amended to match whatever that turns out to be, since
      it currently claims every timeout parameter is overwritten
- [ ] Construction pings and reports failure as an unavailable error,
      and a failed ping closes the pool
- [ ] Opting out of the startup check performs no I/O
- [ ] The five sentinels exist with the same names as the SQL Server
      package, mapped from Oracle error codes
- [ ] An error raised by `RAISE_APPLICATION_ERROR` is recognised as
      procedure-raised, by its documented code range
- [ ] The driver's own error type remains reachable underneath, so a
      caller can read an exact Oracle error code — note it is a pointer
      type here, unlike SQL Server's value type
- [ ] An integration-tagged test connects to a real Oracle, and a wrong
      password surfaces as an unavailable error
- [ ] Container helpers bring up `gvenzl/oracle-free:23-slim-faststart`
      waiting on its readiness log line, since there is no official
      testcontainers module for Oracle
- [ ] The integration job's timeout is raised from the 15 minutes the
      other repos use, because that image takes about a minute to start
- [ ] The default suite still passes with no container runtime present
- [ ] It is recorded somewhere a reader will find it that this container
      is 23ai and production is likely older, so the cursor and output
      parameter behaviour is proven against 23ai only
