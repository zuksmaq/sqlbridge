# Never hand the caller a result set it has to close

The most common way a Go service exhausts its connection pool is a
result set whose `Close` is never reached on some rarely-taken error
path. The connection is never returned, the pool drains one leak at a
time, and every later operation blocks until its deadline expires. The
symptom is a service that times out under load while the database sits
idle, which is nothing like the cause.

Preventing that is why this library exists, so it never hands a live
result set to the caller. A query returns an iterator that closes its
rows however the loop ends — running out, breaking early, returning, or
panicking. A procedure call drains its result set through a row sink the
caller supplies, and the drain finishes before the call returns.

## Consequences

Draining inside the procedure call is not a cost, it is a requirement.
SQL Server sends a procedure's out parameters and its return status only
after its rows, so neither is available while a result set is still
open: a caller holding one reads a zero and no error at all.

Measured against SQL Server 2022 and `go-mssqldb` v1.10.0, the two are
not equally strict. Closing the result set is enough for the out
parameters, because the driver finishes reading the response as it
closes. The return status needs every row genuinely read, because the
driver collects it while looking for rows and discards it when merely
closing.

The row sink turns both constraints into a guarantee, so when a call
returns, its out parameters and return status are already valid. The
alternative — handing back a result set and populating out parameters
only once the caller drains it — makes reading a parameter too early
return a zero value with no error, which is the kind of bug that
survives review.

A query that fails before yielding anything reports its error on the
first iteration rather than as a second return value. That is a real
wart: `Query` cannot be error-checked at the call site the way Go
programmers expect, and a caller who never ranges over the iterator never
learns the query failed.

`DB()` still exposes the underlying pool, so a caller who genuinely wants
a raw result set can have one and owns the consequences.
