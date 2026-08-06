# 08 — README and migration notes

**What to build:** someone arriving at this repo can pick the right
package, get a client running, size a pool for their own server, and
understand what changes if they are moving off the Python
implementation. The warts are written down rather than discovered,
because every one of them is a deliberate trade-off recorded in an ADR
and a reader who does not know that will try to "fix" it.

**Blocked by:** 04 — Calling SQL Server stored procedures, and 07 —
Calling Oracle procedures, including cursor result sets.

**Status:** ready-for-agent

- [ ] A README states what the two packages are for and which to
      import, and points at `CONTEXT.md` and `docs/adr/` for the
      reasoning
- [ ] A short runnable example per engine covering all three operations
- [ ] Pool sizing guidance that shows the arithmetic: pool size times
      instance count against the server's session limit, and that the
      default of 25 is comfortable at four instances and at its limit
      around twelve against a common Oracle session limit of 300
- [ ] Guidance that rising wait duration is the signal to look at, and
      what the pool instruments are called
- [ ] The documented warts, each with the reason: a query's error
      arriving on the first iteration, a command answering -1 under
      `SET NOCOUNT ON`, zero meaning "default" while negative means
      "off", and TNS connect descriptors being rejected
- [ ] A note that neither package retries, what is already retried by
      `database/sql` underneath, and that a caller wanting retries
      should branch on the transient sentinel
- [ ] A note that the packages are parallel but not interchangeable, and
      why, pointing at ADR-0001
- [ ] Migration notes for a service moving off the Python
      implementation, covering the behaviour differences a caller will
      notice
- [ ] Each package has a package-level doc comment, and every exported
      identifier has a doc comment starting with its own name
- [ ] A note that the Python implementation's production timeout was
      never diagnosed, that this package is built on a theory about it,
      and that comparing the two against these metrics would confirm or
      refute that theory

## Comments

**The `-1` in the criteria is stale, and the README says `0`.** The
criterion asks for "a command answering -1 under `SET NOCOUNT ON`",
which was written before ticket 03 amended it. The -1 is an ADO.NET
convention; `go-mssqldb` accumulates a count only from a token that
carries one and `NOCOUNT` sends none, so `Exec` answers 0. The README
documents 0, says why, and keeps the -1 in view for the reader it was
written for — someone arriving from a .NET service whose check for -1
will never fire here. Writing -1 as asked would have been a wart that
does not exist covering for one that does.

**The migration notes rest on DB-API, not on the Python source.** The
Python implementation is not in this repository and the spec puts it out
of scope, so there was nothing to read. The notes are written against
two things instead: this package's documented behaviour, which is exact,
and PEP 249 semantics, which is where the "before" side of each
comparison comes from. `docs/migrating-from-python.md` opens by saying
so and by telling the reader to check the list against the Python source
before trusting it as complete — the alternative was inventing an API
and presenting the invention as a migration path.

The item most likely to bite is the one with no criterion asking for it:
DB-API opens a transaction implicitly and needs `commit()`, while
`database/sql` commits each statement as it goes. Two `Exec` calls that
were one transaction in Python are now two.

**The examples are compiled, not pasted.** Each package has an `Example`
function in `example_test.go` covering all three operations, built by the
default suite, so an API change breaks the build rather than leaving a
README lying. The README carries the same code with spaces for tabs,
because markdownlint's MD010 rejects hard tabs inside a fence.

**Two warts documented beyond the list, both from ticket 07.** A
cursor's first fetch is not bounded by the context, and a failure raised
during it arrives unlabelled — an `ORA-20xxx` that would be
`ErrProcedureRaised` anywhere else is not one there. The second matters
to anyone branching on sentinels, which is the audience the warts
section is for, and neither existed when this ticket was written.

**Review caught four claims that outran the ADRs, and one is left for
another ticket.** Writing documentation against a design turns out to be
a good way to find where the design's own prose has drifted:

- ADR-0003 was amended twice after the sentence "both drivers' timeouts
  are forced off" was written. SQL Server's `dial timeout` survives a
  supplied connection string on purpose, and `msdsn` wraps the dial's
  context in it. The README now says which timeout is forced, which
  survives, and why — as a wart of its own.
- The migration notes claimed a statement "used to die at 15 seconds
  because of `go-ora`'s `TIMEOUT` default". Wrong twice over: ticket 05
  found v2.9.0 already parses that option to zero, and a Python service
  never ran `go-ora` at all. Cut rather than corrected.
- ADR-0004 measured a distinction the drafted docs collapsed. Closing
  the result set is enough for SQL Server's output parameters; only the
  return status needs every row genuinely read. Both documents now say
  it the measured way.
- The README claimed `database/sql`'s bad-connection retry applies
  throughout. It does not apply to an `oracle.Call` carrying a cursor,
  which pins a connection and so has no second one to fall back to —
  which `oracle/operations.go` already knew and said.

Left alone deliberately: `mssql.Call`'s own doc comment says SQL Server
"sends an output parameter only after every row of every result set has
been read", which is the too-strong reading ADR-0004 corrects. It is
ticket 04's line, it does not mislead anyone about what `Call`
guarantees, and rewording it belongs in a ticket that owns that file
rather than in a documentation one.

**The doc comment criterion was already met.** Every exported identifier
across `mssql`, `oracle` and `internal/pool` already had a doc comment
led by its own name, and all three packages already had a package
comment; tickets 02 to 07 did that work as they went. It was verified
mechanically rather than by eye — first line of each doc block against
the identifier, allowing an `A`/`An`/`The` lead-in — and nothing needed
changing, so this ticket added no doc comments at all.
