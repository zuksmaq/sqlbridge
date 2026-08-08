# SQL Bridge — Context

Two client packages for traditional database work against Microsoft SQL
Server and Oracle: read rows, change data, call a stored procedure. See
`docs/adr/` for the individual decisions and their rationale.

## Language

**Query**:
A statement read for the rows it returns.
_Avoid_: select, read, fetch

**Command**:
A statement run for its effect on data rather than for rows, reported
as a count of affected rows.
_Avoid_: statement, DML, non-query

**Procedure call**:
Invoking a stored procedure by name with directed parameters. The name
is a procedure or a packaged procedure, never a fragment of SQL the
caller assembled.
_Avoid_: exec, sproc, batch

**Parameter direction**:
Whether a procedure parameter carries a value in, receives one out, or
does both.
_Avoid_: mode, kind, type

**Parameter role**:
What one argument of a procedure call is for, of which direction is
only part. Three roles are directed parameters of the procedure; the
row sink and the return status are parameters of the call without being
parameters of the procedure.
_Avoid_: kind, type, variant

**Row sink**:
The caller's function that a procedure's result set is drained through
while the call is still in progress.
_Avoid_: callback, handler, scanner

**Cursor**:
The out parameter through which an Oracle procedure returns a result
set. Oracle has no other way to do it, and SQL Server needs no
equivalent.
_Avoid_: ref cursor, result set

**Return status**:
The integer a SQL Server procedure returns alongside its parameters.
Oracle has no counterpart, since an Oracle function's result is an
ordinary out parameter.
_Avoid_: return code, exit status, result

**Proc-raised error**:
A failure the procedure itself raised on purpose, as opposed to one the
engine, the network or the driver produced.
_Avoid_: user error, business error, application error

**Service**:
What an Oracle client addresses to reach a database. SQL Server
addresses a database by name instead, so the two configurations differ
here deliberately.
_Avoid_: SID, instance, database

**Transaction**:
A unit of work the engine commits or discards as one. A _managed_
transaction is one this library began and will finish; a _wrapped_ one
was begun elsewhere and stays its owner's to finish. Only the managed
kind can be repaired when a session breaks under it.
_Avoid_: unit of work, batch, atomic block

**Transient failure**:
A failure that repeating the operation could plausibly resolve. Whether
repeating it is _safe_ is a separate question, and not this library's
to answer.
_Avoid_: retryable error, temporary error

## Conventions

- Three operations, and no more: a query, a command, a procedure call.
- The two engines have parallel vocabularies, not a shared one. Nothing
  is unified that the engines do not genuinely share.
- Result sets are streamed. The library never collects rows on the
  caller's behalf.
- The three operations run on a transaction as readily as on the pool,
  and a transaction this library began is one it also finishes.
- Every operation takes a `context.Context` as its first argument, and
  that context is the only thing bounding how long the operation runs.
- A connection is never left in the caller's hands to release.
