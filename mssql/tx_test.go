package mssql_test

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/zuksmaq/sqlbridge/mssql"
)

// A transaction that cannot be begun never runs the caller's function, so a
// caller cannot mistake an unreachable server for work that was rolled back.
func TestTxReportsAnUnreachableServerAndDoesNotRunTheFunction(t *testing.T) {
	t.Parallel()

	db := newClient(t, mssql.Config{
		Host:         unresolvableHost,
		Database:     "app",
		QueryTimeout: 2 * time.Second,
	}, mssql.WithLazyConnect())

	ran := false
	err := db.Tx(t.Context(), nil, func(context.Context, *mssql.Tx) error {
		ran = true
		return nil
	})

	if !errors.Is(err, mssql.ErrUnavailable) {
		t.Fatalf("Tx() = %v, want it to match ErrUnavailable", err)
	}
	if ran {
		t.Error("Tx() ran the function, want it left unrun when the transaction could not begin")
	}
	if got := db.DB().Stats().InUse; got != 0 {
		t.Errorf("Stats().InUse = %d, want 0: a failed transaction holds no connection", got)
	}
}
