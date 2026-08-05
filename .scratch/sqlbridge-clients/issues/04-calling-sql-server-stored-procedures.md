# 04 — Calling SQL Server stored procedures

**What to build:** a consumer calls a stored procedure by name, passes
parameters by name, and receives output parameters into their own
variables — and those variables are valid the moment the call returns,
including when the procedure also returns a result set. That guarantee
is the point of this ticket: SQL Server will not populate output
parameters until every row has been read, and rather than documenting
that trap the package drains the rows itself and hands them to the
caller through a function they supply.

**Blocked by:** 03 — Reading rows and running commands against SQL
Server.

**Status:** ready-for-agent

- [ ] A procedure is called by name, with no `EXEC` written by the
      caller
- [ ] Parameters are built by this package's own constructors, so the
      driver's parameter types never appear in a caller's code
- [ ] Input, output and in-out parameters are all supported, and are
      passed by name so that adding a parameter to a procedure cannot
      silently shift the meaning of existing arguments
- [ ] Output parameters are populated when the call returns, asserted
      immediately on return with no intervening step
- [ ] A procedure returning both a result set and output parameters
      works, with the output parameters still valid on return — this is
      the case the design exists for
- [ ] A procedure's result set is delivered to a caller-supplied
      function while the call is in progress, so nothing is held in
      memory and rows stay typed
- [ ] Every result set is drained, not only the first
- [ ] A SQL Server return status is retrievable
- [ ] A row-handling function that returns an error stops the drain and
      that error is returned wrapped
- [ ] A malformed call is reported as an error rather than a panic,
      covering a nil destination, more than one row handler, more than
      one return status, and a duplicated or empty parameter name
- [ ] An error the procedure raised deliberately surfaces as the
      procedure-raised sentinel, distinguishable from an infrastructure
      failure
- [ ] An injected deadline still applies to a procedure call
- [ ] The default suite still passes with no container runtime present
