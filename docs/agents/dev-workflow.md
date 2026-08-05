# Development Workflow

Work happens locally in worktrees and is verified before it ever
reaches GitHub. CI is a receipt that a batch was green, not the gate
that discovers it.

The repo is public, so Actions minutes are unlimited on GitHub Free.
Runs are still kept few, because a local loop beats waiting on a
runner and because a broken push is public. Self-hosted runners are
not an option here: on a public repo a fork's pull request would
execute untrusted code on the host.

## The gate is local

`scripts/verify.sh` is the single definition of green. CI runs that
same script, so a local pass and a CI pass cannot disagree.

The script runs, in order:

1. `gofmt -l` over the tree, failing on any output.
2. `go vet ./...`.
3. `go test -race -count=1 ./...` with `DOCKER_HOST` pointed at a
   nonexistent socket, so a reach for a container fails here rather
   than in a consumer's checkout.
4. `go test -race -count=1 -tags integration ./...`, taken only when
   a container runtime answers. CI always has one, so CI always runs
   this step.

`.githooks/pre-push` runs the script, and the repo points
`core.hooksPath` at `.githooks`. Nothing unverified can be pushed, so
ticket branches need no CI of their own.

Run it directly during normal work:

```bash
./scripts/verify.sh
```

## Workflow triggers

The workflow fires on `pull_request` against `main`, on a push to
`main`, and on `workflow_dispatch`. There is deliberately no trigger on
a ticket-branch push: it costs nothing and proves nothing the pre-push
hook has not already proved. A merged batch therefore runs twice, once
as the pull request and once on `main`, the second being the receipt
that the merged tree is green.

- Draft pull requests are skipped with
  `if: github.event.pull_request.draft == false`. Iterate as a draft,
  then mark it ready once, for a single run.
- `concurrency` with `cancel-in-progress` kills a superseded run when
  a batch is re-pushed.
- Every job sets `timeout-minutes` as a runaway cap.
- Docs-only batches carry `[skip ci]` in the head commit message.

## Ticket branches

One worktree per ticket, branched off the ticket it is blocked by, so
the stack matches the dependency chain recorded in the issue files:

```text
main -> tkt/01-pool-core -> tkt/02-sqlserver-connect -> tkt/03-...
```

```bash
git worktree add ../sqlbridge-t02 -b tkt/02-sqlserver-connect \
  tkt/01-pool-core
```

Each ticket keeps its own commits. Tickets sharing a parent — the SQL
Server and Oracle chains both descend from 02 — are worked in separate
worktrees and reassembled onto the batch branch with
`git rebase --onto`, in ticket order.

## Batching

Batches follow the spec's own seams, one pull request each:

1. **Batch 1** — ticket 01: module scaffold, CI, pool core.
2. **Batch 2** — tickets 02 to 04: the SQL Server client.
3. **Batch 3** — tickets 05 to 07: the Oracle client.
4. **Batch 4** — ticket 08: README and migration notes, `[skip ci]`.

The pull request opens from the tip of the stack and carries every
commit in the batch, each reviewable on its own in the Commits tab,
for one CI run per batch.

## Merging

Merge with rebase, never squash, so per-ticket commits land on `main`
verbatim. Squash merging is disabled in the repository settings so
the choice cannot be made by accident.

## Changing the workflow file

Never debug YAML by pushing. `actionlint` catches syntax and
expression errors statically, and `act` runs a workflow locally under
Docker. Neither is installed yet.
