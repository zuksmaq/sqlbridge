# Keep each engine in its own package with no shared interface

SQL Server and Oracle do not share a model of what calling a procedure
means. A SQL Server procedure returns a result set directly; an Oracle
procedure can only return one through a cursor out parameter. Oracle
requires a declared size on string out parameters, which SQL Server
infers. SQL Server procedures carry a return status, for which Oracle
has no counterpart. We ship `mssql` and `oracle` as separate packages
with deliberately identical shape — same constructor, same three
operations, same option and error names — and let each signature state
its own engine's truth.

## Considered Options

An exported interface both packages satisfy would let callers write
engine-agnostic code and swap implementations. We rejected it because
the procedure call is where the engines diverge most, so the interface
would have to reduce it to what both engines share, and every remaining
difference would have to be hidden behind a leaky abstraction or
discarded. The three operations are not the hard part; the parameters
are.

A single package taking a dialect selector was rejected because it
links and registers both drivers into every binary, including binaries
that only ever talk to one engine.

## Consequences

There is no drop-in swap between engines. A caller who wants to abstract
over both declares the narrow interface it needs at the point of use and
fakes that in its tests, which is this project family's existing rule.

The parallel shape is a convention held up by review, not by the
compiler. Nothing mechanically prevents the two packages from drifting
apart, so a change to one is incomplete until the other matches or has a
recorded reason not to.
