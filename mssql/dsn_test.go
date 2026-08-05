package mssql

import (
	"testing"
	"time"

	"github.com/microsoft/go-mssqldb/msdsn"
)

// The timeout policy is the most important invariant in this design and it has
// no public observation point, which is why this test reaches inside the
// package rather than going through New.
func TestDriverConfigForcesTheConnectionTimeoutOff(t *testing.T) {
	t.Parallel()

	const asksFor45s = "sqlserver://sa:secret@db.example:1433?database=app&connection+timeout=45"

	// The premise: the driver does honour that parameter, so forcing it off is
	// not a no-op assertion.
	unforced, err := msdsn.Parse(asksFor45s)
	if err != nil {
		t.Fatalf("msdsn.Parse() = %v, want nil", err)
	}
	if unforced.ConnTimeout != 45*time.Second {
		t.Fatalf("premise broken: parsed ConnTimeout = %v, want 45s", unforced.ConnTimeout)
	}

	tests := map[string]struct {
		cfg Config
		dsn string
	}{
		"built from the configured fields": {
			cfg: Config{Host: "db.example", Database: "app", User: "sa", Password: "secret"},
		},
		"supplied, and asking for a connection timeout": {
			dsn: asksFor45s,
		},
	}

	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			got, err := driverConfig(tc.cfg, tc.dsn)
			if err != nil {
				t.Fatalf("driverConfig() = %v, want nil", err)
			}
			if got.ConnTimeout != 0 {
				t.Errorf("ConnTimeout = %v, want 0: context is the only authority",
					got.ConnTimeout)
			}
		})
	}
}

func TestDriverConfigFromTheConfiguredFields(t *testing.T) {
	t.Parallel()

	tests := map[string]struct {
		cfg      Config
		wantPort uint64
	}{
		"a zero port selects 1433": {
			cfg:      Config{Host: "db.example", Database: "app"},
			wantPort: 1433,
		},
		"an explicit port is kept": {
			cfg:      Config{Host: "db.example", Database: "app", Port: 14330},
			wantPort: 14330,
		},
	}

	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			got, err := driverConfig(tc.cfg, "")
			if err != nil {
				t.Fatalf("driverConfig() = %v, want nil", err)
			}
			if got.Port != tc.wantPort {
				t.Errorf("Port = %d, want %d", got.Port, tc.wantPort)
			}
			if got.Host != "db.example" {
				t.Errorf("Host = %q, want %q", got.Host, "db.example")
			}
			if got.Database != "app" {
				t.Errorf("Database = %q, want %q", got.Database, "app")
			}
		})
	}
}
