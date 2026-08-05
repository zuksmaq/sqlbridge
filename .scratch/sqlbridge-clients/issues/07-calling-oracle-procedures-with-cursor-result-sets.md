# 07 — Calling Oracle procedures, including cursor result sets

**What to build:** a consumer calls an Oracle procedure or packaged
procedure by name and never writes a PL/SQL block — the package
synthesises it. Output parameters arrive in the caller's variables, and a
procedure that returns a result set through a cursor delivers its rows
the same way SQL Server does, so the only difference a caller sees is
the parameter they declare.

This is the hardest ticket in the set. A cursor is only valid on the
session that produced it, so the call has to hold one connection for its
whole lifetime rather than borrowing from the pool per statement.

**Blocked by:** 06 — Reading rows and running commands against Oracle.

**Status:** ready-for-agent

- [ ] A procedure or packaged procedure is called by name, with the
      caller never writing `BEGIN` or `END`
- [ ] The synthesised call passes parameters by name rather than by
      position
- [ ] Parameters are built by this package's own constructors, matching
      the SQL Server package's names where the concepts match
- [ ] Input, output and in-out parameters all work
- [ ] A string output parameter accepts a declared size, since the
      driver requires one, and the default applied when it is omitted is
      documented
- [ ] A procedure returning a cursor delivers its rows to a
      caller-supplied function, the same shape SQL Server's result sets
      use
- [ ] One connection is held for the whole call when a cursor is
      involved, because the cursor is not valid on any other session
- [ ] That connection returns to the pool when the call completes,
      asserted through the pool statistics, including when the call
      fails
- [ ] Output parameters are valid when the call returns, asserted
      immediately on return
- [ ] A procedure returning both a cursor and output parameters works
- [ ] A row-handling function that returns an error stops the drain and
      that error is returned wrapped
- [ ] A malformed call is reported as an error rather than a panic,
      covering a nil destination, more than one row handler, and a
      duplicated or empty parameter name
- [ ] An error raised by `RAISE_APPLICATION_ERROR` surfaces as the
      procedure-raised sentinel
- [ ] An injected deadline still applies to a procedure call
- [ ] The default suite still passes with no container runtime present
