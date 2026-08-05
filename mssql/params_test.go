package mssql_test

import (
	"database/sql"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/zuksmaq/sqlbridge/mssql"
)

// unreachableClient is a client whose host cannot resolve, so any operation that
// reaches the network fails. A malformed call must be reported before it gets
// that far, which is how these tests tell validation from a failure at the
// database: ErrInvalidConfig means nothing was attempted, ErrUnavailable means
// something was.
func unreachableClient(t *testing.T) *mssql.DB {
	t.Helper()

	return newClient(t, mssql.Config{
		Host:         unresolvableHost,
		Database:     "app",
		QueryTimeout: 2 * time.Second,
	}, mssql.WithLazyConnect())
}

// A mistake in a call is the caller's bug, so it is reported as an error rather
// than left to panic in production.
func TestCallRejectsAMalformedCall(t *testing.T) {
	t.Parallel()

	var (
		total  int
		status int32
	)
	sink := func(*sql.Rows) error { return nil }

	tests := map[string]struct {
		params  []mssql.Param
		wantErr string // text the message must carry, so it names the mistake
	}{
		"a nil out destination": {
			params:  []mssql.Param{mssql.Out("total", nil)},
			wantErr: "total",
		},
		"a typed nil out destination": {
			params:  []mssql.Param{mssql.Out("total", (*int)(nil))},
			wantErr: "total",
		},
		"an out destination that is not a pointer": {
			params:  []mssql.Param{mssql.Out("total", total)},
			wantErr: "total",
		},
		"a nil in-out destination": {
			params:  []mssql.Param{mssql.InOut("total", nil)},
			wantErr: "total",
		},
		"two row sinks": {
			params:  []mssql.Param{mssql.Rows(sink), mssql.Rows(sink)},
			wantErr: "row sink",
		},
		"a nil row sink": {
			params:  []mssql.Param{mssql.Rows(nil)},
			wantErr: "row sink",
		},
		"two return statuses": {
			params:  []mssql.Param{mssql.ReturnStatus(&status), mssql.ReturnStatus(&status)},
			wantErr: "return status",
		},
		"a nil return status": {
			params:  []mssql.Param{mssql.ReturnStatus(nil)},
			wantErr: "return status",
		},
		"a duplicated parameter name": {
			params:  []mssql.Param{mssql.In("id", 1), mssql.Out("id", &total)},
			wantErr: "id",
		},
		"an empty parameter name": {
			params:  []mssql.Param{mssql.In("", 1)},
			wantErr: "name",
		},
	}

	db := unreachableClient(t)

	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			err := db.Call(t.Context(), "dbo.anything", tc.params...)
			if !errors.Is(err, mssql.ErrInvalidConfig) {
				t.Fatalf("Call() = %v, want it to match ErrInvalidConfig", err)
			}
			if !strings.Contains(err.Error(), tc.wantErr) {
				t.Errorf("Call() = %q, want it to name %q", err, tc.wantErr)
			}
		})
	}
}

// The complement of the table above: a well-formed call gets as far as the
// network, which is what proves the rejections there were rejections and not
// just a client that fails at everything.
func TestCallReportsAnUnreachableServerAsUnavailable(t *testing.T) {
	t.Parallel()

	var (
		total  int
		status int32
	)

	err := unreachableClient(t).Call(t.Context(), "dbo.anything",
		mssql.In("id", 1),
		mssql.Out("total", &total),
		mssql.InOut("revised", &total),
		mssql.Rows(func(*sql.Rows) error { return nil }),
		mssql.ReturnStatus(&status))
	if !errors.Is(err, mssql.ErrUnavailable) {
		t.Fatalf("Call() = %v, want it to match ErrUnavailable", err)
	}
}

// A call that never reached the database holds no connection, the same as a
// query or a command that failed.
func TestCallHoldsNoConnectionWhenItFails(t *testing.T) {
	t.Parallel()

	db := unreachableClient(t)

	if err := db.Call(t.Context(), "dbo.anything", mssql.In("id", 1)); err == nil {
		t.Fatal("Call() = nil, want an error against an unresolvable host")
	}
	if got := db.DB().Stats().InUse; got != 0 {
		t.Errorf("Stats().InUse = %d, want 0: a failed call holds no connection", got)
	}
}
