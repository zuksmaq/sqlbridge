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

## Comments

**A cursor's first fetch left the connection poisoned, and that is the
finding worth reading first.** A procedure that raises while its rows
are being fetched breaks the reply off mid-flight. `go-ora` v2.9.0
recovers from that everywhere it can happen — `Stmt.ExecContext`,
`Stmt.exec` and `defaultStmt.fetch` all answer `network.ErrConnReset`
by calling `connection.read()` to take the engine's account off the
wire — everywhere except `RefCursor.Query`, which is the first fetch of
a cursor and reads no further. The engine's `ORA-20002` stays on the
session, and a connection returned to the pool in that state hands it
to whatever statement runs next.

That is how it was found rather than reasoned about: the subtest's own
`DROP PROCEDURE` cleanup failed with a rejection raised by an unrelated
call. A caller being handed somebody else's error is a worse failure
than the one that caused it, so `Call` now closes that connection
instead of letting it back into the pool, through
`conn.Raw(func(any) error { return driver.ErrBadConn })` — the
documented way to tell `database/sql` a connection is not reusable. The
cost is a reconnect on a failure, the same price ADR-0003 already
records for a timed-out statement.

The sentinel is the part that is lost: with the engine's account never
read, there is nothing to classify, so the failure arrives unlabelled.
`classify` was given a case for `ErrConnReset` to stop it becoming
`ErrUnavailable`, which would have claimed no session could be
established when one plainly was. The integration subtest asserts the
absence of the sentinel as well as the clean next statement, so a
driver that starts reading the break fails loudly rather than leaving
the discard as dead code.

**A cursor's first fetch is not bounded by the context either, and this
one could not be fixed.** `go_ora.WrapRefCursor` takes a context and
passes it only to the call that wraps the rows; `RefCursor.Query`, which
does the fetching, takes none and arms nothing that watches one. The
first version of the deadline subtest opened a cursor over the same
million-row join the other deadline tests use and hung until the suite
timeout — a one-second `QueryTimeout` against a fetch nothing was
watching.

Nothing in this package can close that: the session's context watchdog
is armed by the driver's own `StartContext`, which is unexported and
unreachable from here. Running the fetch on a goroutine and abandoning
it would trade a missed deadline for a connection held past it, which
is the leak this package exists to prevent. So it is documented on
`Cursor` under a heading a caller will see, and pinned by a subtest
that sleeps five seconds inside a fetch under a one-second deadline and
asserts the call took the full five. A driver that honours the context
makes that subtest fail, which is the prompt to delete both it and the
warning.

Opening the cursor is bounded normally, and so is every fetch after the
first, so the criterion above is met for the call and the exception is
narrow. It is worth knowing that it is exactly the wrong narrow: the
first fetch is the one a slow query makes slow.

**Both names are validated, which the criteria did not ask for.** SQL
Server hands its procedure name to the driver as an RPC; Oracle has no
equivalent, so this package writes the name and every parameter name
into the block it synthesises. `CONTEXT.md` already says the name is
"never a fragment of SQL the caller assembled", and with concatenation
in the picture that is enforced rather than merely stated: each must be
an ordinary Oracle identifier, dot-qualified for a package or a schema.
Quoted identifiers are rejected rather than passed through, because
accepting them would mean parsing the quoting a caller wrote.

**The string output default is 4000 characters, and the engine
enforces it.** `Size` sets the buffer the driver sends; without one the
value comes back empty, so a default was needed rather than a zero
passed through. 4000 is Oracle's own `VARCHAR2` column limit, so it
holds anything that came from one, and a PL/SQL variable reaching
beyond it needs `Size` to say so. What happens when it does not was
guessed at as truncation and turned out to be better than that: the
engine refuses the call with `ORA-06502`, buffer too small. All three
cases — sized, unsized-and-refused, and 4000 exactly — are in the
suite, so the documented boundary is where the engine puts it.

**Output parameters needed no drain, so the row sink earns less here
than on SQL Server.** Oracle sends them with the call's reply rather
than after its rows, which is why `Call` runs the block as a command
and why a row sink that stops early costs nothing: there is nothing
waiting behind the unread rows. The shape is kept identical to
`mssql`'s all the same, because a caller moving between the two
packages should not have to learn which engine makes it necessary.

**Parameter names are compared case-insensitively, which review
caught.** An unquoted Oracle identifier is case-insensitive, so
`In("id", 1)` and `Out("ID", &n)` are one parameter given twice. The
first version of `claimName` compared them as written and let both
through, and the driver — which matches names with `strings.ToLower` —
would then have bound whichever it found first to both. A wrong answer
where the duplicate check promises a rejection, so the names are folded
before they are claimed.

**Three criteria are met only where the driver allows, and a human
should bless that.** All three are the same hole, and all three are
documented on the symbols a caller reads rather than only here:

- *"An error raised by `RAISE_APPLICATION_ERROR` surfaces as the
  procedure-raised sentinel"* — met, except when the raise happens
  during a cursor's first fetch, where the driver reads no engine error
  for anything to be labelled from.
- *"That connection returns to the pool when the call completes …
  including when the call fails"* — met, except for that same failure,
  where the connection is deliberately closed instead. The intent
  behind the criterion holds: nothing is left on loan, and `InUse` is
  zero. Returning it is what would have been wrong.
- *"An injected deadline still applies to a procedure call"* — met for
  the call and for the block that opens a cursor; not for the cursor's
  first fetch.

**Two ADRs were amended rather than quietly contradicted.** ADR-0003
gains the cursor-fetch exception to context being the only timeout, and
ADR-0005 gains the one place `driver.ErrBadConn` is raised by hand
rather than left to `database/sql`. Both say what would make the
amendment dead, since a driver release could.
