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

## Comments

**The drain earns the return status; closing earns the out
parameters.** This ticket and ADR-0004 both say SQL Server will not
populate out parameters until every row has been read, and asked for
the drain on that basis. Measured against SQL Server 2022 and
`go-mssqldb` v1.10.0, the claim is right about the server and too
strong about the driver, and the difference matters because it decides
which tests are worth anything.

Reading the same procedure through `DB()` shows the three states. With
the result set open and nothing read, `@count` is 0 and the return
status is 0 — the trap, in full, with no error to warn anybody. After
`Close` with still nothing read, `@count` is 3 and the return status is
still 0. After a real drain, both are there. So the driver finishes
reading the response as it closes, which lands the out parameters,
while the return status is collected only on the path that looks for
rows and is discarded on the way past by `Close`.

The consequence for `Call` is that both of its steps are load-bearing
and they earn different answers. That is now what the code says, rather
than the single reason the ticket gave.

**Most of the obvious tests had no teeth, and two of them do.**
Deleting the drain left the whole suite green at first. A row sink that
reads every row does the draining itself, and every subtest that
asserted an out parameter was satisfied by the close. The two cases
that isolate `Call`'s own drain both ask for a return status over rows
nobody finishes: one with no row sink at all, one with a sink that
takes a single row and stops. Both fail with the drain removed,
reporting a return status of 0, and both are in the suite. The premise
itself is pinned by a third subtest that makes the call through the raw
pool and asserts all three states above, so a driver upgrade that
changes any of them fails loudly rather than quietly making `Call`'s
design pointless.

**A string out parameter needs no declared size here.** Worth
recording because ticket 07 has to solve it for Oracle: on SQL Server
an empty string destination works as-is. `go-mssqldb` sends a
zero-length `nvarchar` parameter as `nvarchar(max)`, so there is room
for whatever comes back and nothing to configure. No `Size` on this
engine, and the packages diverge here for a reason rather than by
oversight.

**A malformed call is `ErrInvalidConfig`.** The spec fixes the
taxonomy at five sentinels per package and does not say which one
carries a malformed call. `ErrInvalidConfig` is the fit: it already
means "could not be used as written, reported before any I/O", which is
exactly a nil destination or a duplicated parameter name. A sixth
sentinel would have contradicted the spec, so its doc comment gained a
clause instead.

**The row sink is called once per result set, not once per row.** The
spec did not settle it. Per result set keeps `*sql.Rows` positioned
where a caller of `database/sql` expects it, lets a caller tell result
sets apart by counting calls, and gives them column metadata; per row
would have hidden the boundaries. The drain guarantee does not depend
on the choice, since `Call` reads whatever the sink leaves — which is
what makes stopping early safe.

**A row sink relaying the engine's error lost its sentinel.** Found in
review, and a real defect rather than a nitpick. Ending a sink with
`return rows.Err()` is what a reader of `database/sql` writes without
thinking about it, and it is also how a procedure that raises after its
rows reports itself. Both criteria above were met on their own — a
raised error was procedure-raised, a sink's error was returned wrapped —
but composing them handed the engine's error out through the sink path,
which wrapped it as the caller's own with no sentinel. So the one shape
everybody writes was the shape that lost the difference between a
business rejection and an outage.

`classifySink` now labels an error the sink returned only when it came
from the engine, and leaves anything the sink raised itself unlabelled.
The test asks for a `THROW` after ten rows through a sink that ends with
`rows.Err()`, and fails without the fix, reporting `sqlbridge: the row
sink for …: mssql: not eligible after all`.

**A procedure with no result set still calls the row sink once.** Also
from review. There is no result set to tell the sink about instead, and
suppressing the call would mean asking the driver whether any columns
arrived, for a case that is a caller mistake anyway. `Rows` documents it
rather than the code guarding it, which also corrects the claim above
that calls can be counted to count result sets: they can, for a
procedure that returns at least one.

**Review findings not taken.** The comment on `Call` describing a close
failure as reported by `Err` rather than by `Close` was read as
inaccurate. It is accurate: `database/sql`'s `Rows.close` folds the
driver's close error into `lasterr` before returning
(`sql.go:3470`), and `Rows.Close`'s own documentation says that after
`Next` returns false "it will suffice to check the result of
`Rows.Err`". Left as written.

Naming the row-sink constructor `Rows` was read as preferring `RowSink`,
which does read better against this repo's own glossary. The spec names
the five constructors explicitly — "SQL Server: `In`, `Out`, `InOut`,
`Rows`, `ReturnStatus`" — so the spec wins and it stays `Rows`.

`CONTEXT.md` has gained a **Parameter role** entry, since the code needed
a term for what an argument of a call is for and direction only covers
three of the five. ADR-0004's consequences section has been amended to
match the first finding above.
