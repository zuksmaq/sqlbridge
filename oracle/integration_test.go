//go:build integration

package oracle_test

import (
	"errors"
	"testing"

	"github.com/zuksmaq/sqlbridge/internal/dbtest"
	"github.com/zuksmaq/sqlbridge/oracle"
)

// TestIntegrationOracle shares one container across its subtests, because
// starting the engine costs far more than the assertions do — about a minute
// here, which is why the integration job allows longer than the other repos'.
func TestIntegrationOracle(t *testing.T) {
	host, port := dbtest.Oracle(t)

	reachable := oracle.Config{
		Host:     host,
		Port:     port,
		Service:  dbtest.OracleService,
		User:     dbtest.OracleUser,
		Password: dbtest.OraclePassword,
	}

	t.Run("construction pings, and Close closes the pool", func(t *testing.T) {
		db, err := oracle.New(t.Context(), reachable)
		if err != nil {
			t.Fatalf("New() = %v, want a client", err)
		}

		// The startup ping opened a connection and returned it to the pool.
		if got := db.DB().Stats().OpenConnections; got != 1 {
			t.Errorf("Stats().OpenConnections = %d, want 1 after the startup ping", got)
		}

		if err := db.Close(); err != nil {
			t.Fatalf("Close() = %v, want nil", err)
		}
		if got := db.DB().Stats().OpenConnections; got != 0 {
			t.Errorf("Stats().OpenConnections = %d, want 0 after Close", got)
		}
	})

	t.Run("a rejected login is unavailable", func(t *testing.T) {
		wrongPassword := reachable
		wrongPassword.Password = "Definitely-not-the-password-1"

		_, err := oracle.New(t.Context(), wrongPassword)
		if !errors.Is(err, oracle.ErrUnavailable) {
			t.Fatalf("New() = %v, want it to match ErrUnavailable", err)
		}
	})
}
