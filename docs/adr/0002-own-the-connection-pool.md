# Own the connection pool, and still expose it

This library exists because `database/sql`'s pool defaults are wrong for
a long-lived service: it keeps two idle connections and reuses a
connection forever, so a busy service churns connections and a quiet one
hands out sockets the network killed while nobody was looking. Applying
better defaults means owning construction, so `New` opens and tunes the
pool and `Close` shuts it down.

Hiding the pool completely was the obvious next step and we rejected it.
The `messaging/outbox` package in this same family takes a `*sql.DB` and
a `*sql.Tx` from its caller, so a sealed pool would make it impossible
to enqueue an outbox row in the same transaction as the work that caused
it — or to run a transaction at all. `DB()` therefore returns the
underlying `*sql.DB`.

## Consequences

A caller can reach through `DB()` and undo the tuning by calling the
pool setters directly. That is accepted: the alternative is a second
pool against the same server, which is strictly worse for the database.

There is deliberately no second constructor accepting an existing
`*sql.DB`. A caller who already has a pool should let this package build
it instead, because a pool this package did not configure is a pool
whose behaviour it cannot describe.

Owning the pool means owning a lifecycle, so `Close` is part of the
contract and a caller that forgets it leaks connections until the
process exits.
