package oracle_test

import (
	"errors"
	"testing"
	"time"

	"github.com/zuksmaq/sqlbridge/oracle"
)

// newClient constructs a client and closes it when the test finishes. Passing
// oracle.WithLazyConnect() makes construction perform no I/O, which is how
// everything reachable without a database is reached.
func newClient(t *testing.T, cfg oracle.Config, opts ...oracle.Option) *oracle.DB {
	t.Helper()

	db, err := oracle.New(t.Context(), cfg, opts...)
	if err != nil {
		t.Fatalf("New() = %v, want a client", err)
	}
	t.Cleanup(func() {
		if err := db.Close(); err != nil {
			t.Errorf("Close() = %v, want nil", err)
		}
	})
	return db
}

// A query that fails before it can yield a row reports that on the first
// iteration rather than at the call site. ADR-0004 accepts this wart as the
// price of never handing out a result set to close.
func TestQueryReportsAFailureOnTheFirstIteration(t *testing.T) {
	t.Parallel()

	db := newClient(t, oracle.Config{
		Host:         unresolvableHost,
		Service:      "FREEPDB1",
		QueryTimeout: 2 * time.Second,
	}, oracle.WithLazyConnect())

	iterations := 0
	for rows, err := range db.Query(t.Context(), "SELECT 1 FROM dual") {
		iterations++
		if rows != nil {
			t.Error("Query() yielded rows alongside the error, want nil")
		}
		if !errors.Is(err, oracle.ErrUnavailable) {
			t.Errorf("Query() = %v, want it to match ErrUnavailable", err)
		}
	}

	if iterations != 1 {
		t.Errorf("Query() yielded %d times, want exactly 1", iterations)
	}
	if got := db.DB().Stats().InUse; got != 0 {
		t.Errorf("Stats().InUse = %d, want 0: a failed query holds no connection", got)
	}
}

func TestExecReportsAnUnreachableServerAsUnavailable(t *testing.T) {
	t.Parallel()

	db := newClient(t, oracle.Config{
		Host:         unresolvableHost,
		Service:      "FREEPDB1",
		QueryTimeout: 2 * time.Second,
	}, oracle.WithLazyConnect())

	affected, err := db.Exec(t.Context(), "UPDATE app SET n = 1")
	if !errors.Is(err, oracle.ErrUnavailable) {
		t.Fatalf("Exec() = %v, want it to match ErrUnavailable", err)
	}
	if affected != 0 {
		t.Errorf("Exec() = %d rows, want 0 alongside an error", affected)
	}
	if got := db.DB().Stats().InUse; got != 0 {
		t.Errorf("Stats().InUse = %d, want 0: a failed command holds no connection", got)
	}
}
