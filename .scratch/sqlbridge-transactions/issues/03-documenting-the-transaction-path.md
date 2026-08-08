# 03 — Documenting the transaction path

**What to build:** the README and the migration notes currently tell
a reader to take `DB()` and call `BeginTx` by hand. That is now the
second-best answer and needs replacing with the first, along with the
one restriction the Oracle package carries.

**Blocked by:** 02 — Running operations on an Oracle transaction.

**Status:** ready-for-agent

Docs only: this batch carries `[skip ci]` in its head commit.

- [ ] The README documents the managed transaction form, with a
      worked example of a procedure that requires a caller
      transaction
- [ ] The README documents the wrapped form and what it is for
- [ ] `docs/migrating-from-python.md` replaces its hand-rolled
      `BeginTx` example, since that section is what a reader arriving
      from DB-API follows
- [ ] The Oracle restriction on a cursor in a wrapped transaction is
      documented where a caller declaring a cursor will see it, not
      only in the ADR
- [ ] `CONTEXT.md` gains a **Transaction** entry if the code needed a
      term the glossary does not already carry
- [ ] The guidance to reach for `DB()` survives for the cases it is
      still right for, rather than being deleted wholesale

## Comments

**Why this is a ticket and not a paragraph.** The point of the
effort is that four separate guarantees were being re-implemented,
differently, at every call site that needed a transaction. Leaving
the documentation pointing at the hand-rolled pattern would keep
producing exactly the divergence this work exists to end.
