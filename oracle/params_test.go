package oracle_test

import (
	"database/sql"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/zuksmaq/sqlbridge/oracle"
)

// unreachableClient is a client whose host cannot resolve, so any operation that
// reaches the network fails. A malformed call must be reported before it gets
// that far, which is how these tests tell validation from a failure at the
// database: ErrInvalidConfig means nothing was attempted, ErrUnavailable means
// something was.
func unreachableClient(t *testing.T) *oracle.DB {
	t.Helper()

	return newClient(t, oracle.Config{
		Host:         unresolvableHost,
		Service:      "FREEPDB1",
		QueryTimeout: 2 * time.Second,
	}, oracle.WithLazyConnect())
}

// A mistake in a call is the caller's bug, so it is reported as an error rather
// than left to panic in production.
func TestCallRejectsAMalformedCall(t *testing.T) {
	t.Parallel()

	var total int
	sink := func(*sql.Rows) error { return nil }

	tests := map[string]struct {
		params  []oracle.Param
		wantErr string // text the message must carry, so it names the mistake
	}{
		"a nil out destination": {
			params:  []oracle.Param{oracle.Out("total", nil)},
			wantErr: "total",
		},
		"a typed nil out destination": {
			params:  []oracle.Param{oracle.Out("total", (*int)(nil))},
			wantErr: "total",
		},
		"an out destination that is not a pointer": {
			params:  []oracle.Param{oracle.Out("total", total)},
			wantErr: "total",
		},
		"a nil in-out destination": {
			params:  []oracle.Param{oracle.InOut("total", nil)},
			wantErr: "total",
		},
		"two cursors": {
			params:  []oracle.Param{oracle.Cursor("first", sink), oracle.Cursor("second", sink)},
			wantErr: "cursor",
		},
		"a nil row sink": {
			params:  []oracle.Param{oracle.Cursor("rows", nil)},
			wantErr: "row sink",
		},
		"a duplicated parameter name": {
			params:  []oracle.Param{oracle.In("id", 1), oracle.Out("id", &total)},
			wantErr: "id",
		},
		// An unquoted Oracle identifier is case-insensitive, so these are one
		// parameter given twice rather than two parameters.
		"a parameter name duplicated in another case": {
			params:  []oracle.Param{oracle.In("id", 1), oracle.Out("ID", &total)},
			wantErr: "ID",
		},
		"an empty parameter name": {
			params:  []oracle.Param{oracle.In("", 1)},
			wantErr: "name",
		},
		// The parameter name is written into the block this package synthesises,
		// so one that is not an identifier is SQL the caller assembled.
		"a parameter name that is not an identifier": {
			params:  []oracle.Param{oracle.In("id => 1, other", 2)},
			wantErr: "identifier",
		},
		"a cursor name that is not an identifier": {
			params:  []oracle.Param{oracle.Cursor("rows)); DROP TABLE app", sink)},
			wantErr: "identifier",
		},
	}

	db := unreachableClient(t)

	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			err := db.Call(t.Context(), "app_pkg.anything", tc.params...)
			if !errors.Is(err, oracle.ErrInvalidConfig) {
				t.Fatalf("Call() = %v, want it to match ErrInvalidConfig", err)
			}
			if !strings.Contains(err.Error(), tc.wantErr) {
				t.Errorf("Call() = %q, want it to name %q", err, tc.wantErr)
			}
		})
	}
}

// The procedure name is written into the block this package synthesises, where
// SQL Server hands its name to the driver as an RPC and needs no equivalent. A
// name that is not a procedure name is therefore a fragment of SQL the caller
// assembled, and is rejected before anything is synthesised from it.
func TestCallRejectsAProcedureNameThatIsNotOne(t *testing.T) {
	t.Parallel()

	tests := map[string]struct {
		procedure string
		wantErr   string
	}{
		"an empty name":            {procedure: "", wantErr: "procedure name"},
		"a statement appended":     {procedure: "app.work; DROP TABLE app", wantErr: "identifier"},
		"a call the caller wrote":  {procedure: "app.work(1)", wantErr: "identifier"},
		"a name starting a digit":  {procedure: "1work", wantErr: "identifier"},
		"a qualifier with no part": {procedure: "app.", wantErr: "identifier"},
		"a name that is a space":   {procedure: " ", wantErr: "identifier"},
	}

	db := unreachableClient(t)

	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			err := db.Call(t.Context(), tc.procedure)
			if !errors.Is(err, oracle.ErrInvalidConfig) {
				t.Fatalf("Call() = %v, want it to match ErrInvalidConfig", err)
			}
			if !strings.Contains(err.Error(), tc.wantErr) {
				t.Errorf("Call() = %q, want it to name %q", err, tc.wantErr)
			}
		})
	}
}

// The complement of the tables above: a well-formed call gets as far as the
// network, which is what proves the rejections there were rejections and not
// just a client that fails at everything.
func TestCallReportsAnUnreachableServerAsUnavailable(t *testing.T) {
	t.Parallel()

	var total int

	err := unreachableClient(t).Call(t.Context(), "app_pkg.work",
		oracle.In("id", 1),
		oracle.Out("total", &total),
		oracle.Out("label", new(string), oracle.Size(100)),
		oracle.InOut("revised", &total),
		oracle.Cursor("rows", func(*sql.Rows) error { return nil }))
	if !errors.Is(err, oracle.ErrUnavailable) {
		t.Fatalf("Call() = %v, want it to match ErrUnavailable", err)
	}
}

// A call that never reached the database holds no connection, the same as a
// query or a command that failed. A cursor call takes a connection of its own
// rather than borrowing one per statement, so it is the half worth asserting.
func TestCallHoldsNoConnectionWhenItFails(t *testing.T) {
	t.Parallel()

	db := unreachableClient(t)

	if err := db.Call(t.Context(), "app_pkg.work",
		oracle.Cursor("rows", func(*sql.Rows) error { return nil })); err == nil {
		t.Fatal("Call() = nil, want an error against an unresolvable host")
	}
	if got := db.DB().Stats().InUse; got != 0 {
		t.Errorf("Stats().InUse = %d, want 0: a failed call holds no connection", got)
	}
}
