# 01 — Module scaffold, CI, and the shared pool core

**What to build:** a fresh clone runs the default test suite green with
no container runtime present, and CI enforces that from here on. The
connection-pool policy every engine will depend on exists and is proven
by tests: default resolution, validation, deadline injection, and pool
statistics as OpenTelemetry instruments.

This ticket is deliberately infrastructure rather than a vertical slice.
The pool policy is consumed by both engine packages, so building and
proving it once up front is what makes the seven tickets after it easy.
It demos as a passing suite, not as a working client.

**Blocked by:** None — can start immediately.

**Status:** ready-for-agent

- [ ] The module declares `github.com/zuksmaq/sqlbridge` and Go 1.26,
      with no package at the module root
- [ ] Pool settings resolve zero fields to defaults: 25 open
      connections, 30 minute lifetime, 5 minute idle time, 30 second
      query timeout
- [ ] The idle connection limit defaults to whatever the open limit
      resolved to, so setting only the open limit to 5 yields 5 and not
      an invalid pair
- [ ] Zero never means "no limit" for any field, and a negative
      duration disables that limit
- [ ] Validation rejects a negative open or idle connection count, and
      rejects an idle limit above the open limit rather than silently
      reducing it the way `database/sql` would
- [ ] Applying settings writes all four `database/sql` pool setters
- [ ] Deadline injection adds a deadline when the context has none,
      leaves a caller's own deadline untouched including one longer than
      the default, and adds nothing when the duration is not positive
- [ ] Pool statistics register as observable instruments covering
      connections open, in use and idle, the wait count and total wait
      duration, and connections closed for exceeding their lifetime,
      each tagged with an engine attribute
- [ ] Registering those instruments starts no goroutine and polls
      nothing, and is verified by collecting through a manual reader
- [ ] `go test -race -count=1 ./...` passes with no container runtime
      available
- [ ] A workflow runs on push to the default branch and on pull request
- [ ] One job runs the default suite with `DOCKER_HOST` pointed at a
      nonexistent socket, so a reach for a container fails here rather
      than in a consumer's checkout, plus a formatting check and vet
- [ ] A separate job runs the suite with the `integration` build tag
- [ ] The integration job succeeds while no integration-tagged tests
      exist yet, so it does not block the tickets that follow
- [ ] The Go version CI uses comes from `go.mod`
- [ ] Every exported identifier carries a doc comment starting with its
      own name
