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
