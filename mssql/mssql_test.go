package mssql_test

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"strings"
	"testing"
	"time"

	sdkmetric "go.opentelemetry.io/otel/sdk/metric"
	"go.opentelemetry.io/otel/sdk/metric/metricdata"

	"github.com/zuksmaq/sqlbridge/mssql"
)

func TestConfigValidate(t *testing.T) {
	t.Parallel()

	tests := map[string]struct {
		in      mssql.Config
		wantErr string // identifier the message must name, empty when valid
	}{
		"a host and a database are enough": {
			in: mssql.Config{Host: "db.example", Database: "app"},
		},
		"a missing host is rejected": {
			in:      mssql.Config{Database: "app"},
			wantErr: "Host",
		},
		"a missing database is rejected": {
			in:      mssql.Config{Host: "db.example"},
			wantErr: "Database",
		},
		"a negative open connection limit is rejected": {
			in:      mssql.Config{Host: "db.example", Database: "app", MaxOpenConns: -1},
			wantErr: "MaxOpenConns",
		},
		"an idle limit above the open limit is rejected": {
			in: mssql.Config{
				Host: "db.example", Database: "app",
				MaxOpenConns: 5, MaxIdleConns: 10,
			},
			wantErr: "MaxIdleConns",
		},
	}

	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			err := tc.in.Validate()
			if tc.wantErr == "" {
				if err != nil {
					t.Fatalf("Validate() = %v, want nil", err)
				}
				return
			}
			if !errors.Is(err, mssql.ErrInvalidConfig) {
				t.Fatalf("Validate() = %v, want it to match ErrInvalidConfig", err)
			}
			if !strings.Contains(err.Error(), tc.wantErr) {
				t.Errorf("Validate() = %q, want it to name %q", err, tc.wantErr)
			}
		})
	}
}

// unresolvableHost cannot resolve: RFC 6761 reserves .invalid for exactly this.
// Constructing against it succeeds only if no I/O was attempted.
const unresolvableHost = "sqlbridge.invalid"

func TestNewWithLazyConnect(t *testing.T) {
	t.Parallel()

	tests := map[string]struct {
		in          mssql.Config
		wantMaxOpen int
	}{
		"bare defaults": {
			in:          mssql.Config{Host: unresolvableHost, Database: "app"},
			wantMaxOpen: 25,
		},
		"only the open limit set": {
			in: mssql.Config{
				Host: unresolvableHost, Database: "app", MaxOpenConns: 5,
			},
			wantMaxOpen: 5,
		},
	}

	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			db, err := mssql.New(t.Context(), tc.in, mssql.WithLazyConnect())
			if err != nil {
				t.Fatalf("New() = %v, want a client: WithLazyConnect must not reach the database", err)
			}
			t.Cleanup(func() {
				if err := db.Close(); err != nil {
					t.Errorf("Close() = %v, want nil", err)
				}
			})

			if got := db.DB().Stats().MaxOpenConnections; got != tc.wantMaxOpen {
				t.Errorf("Stats().MaxOpenConnections = %d, want %d", got, tc.wantMaxOpen)
			}
		})
	}
}

func TestNewRejectsInvalidConfigWithoutIO(t *testing.T) {
	t.Parallel()

	_, err := mssql.New(t.Context(), mssql.Config{Database: "app"})
	if !errors.Is(err, mssql.ErrInvalidConfig) {
		t.Fatalf("New() = %v, want it to match ErrInvalidConfig", err)
	}
}

func TestNewReportsAnUnreachableServerAsUnavailable(t *testing.T) {
	t.Parallel()

	// The only test here that touches the network, and only far enough to fail
	// to resolve a name. No container runtime is involved.
	_, err := mssql.New(t.Context(), mssql.Config{
		Host:         unresolvableHost,
		Database:     "app",
		QueryTimeout: 2 * time.Second,
	})
	if !errors.Is(err, mssql.ErrUnavailable) {
		t.Fatalf("New() = %v, want it to match ErrUnavailable", err)
	}
}

func TestNewAcceptsASuppliedConnectionString(t *testing.T) {
	t.Parallel()

	// No Host and no Database: the connection string carries the identity.
	db, err := mssql.New(t.Context(), mssql.Config{},
		mssql.WithDSN("sqlserver://sa:secret@"+unresolvableHost+"?database=app"),
		mssql.WithLazyConnect())
	if err != nil {
		t.Fatalf("New() = %v, want a client", err)
	}
	t.Cleanup(func() {
		if err := db.Close(); err != nil {
			t.Errorf("Close() = %v, want nil", err)
		}
	})

	if got := db.DB().Stats().MaxOpenConnections; got != 25 {
		t.Errorf("Stats().MaxOpenConnections = %d, want the default 25", got)
	}
}

func TestNewStillChecksThePoolPolicyOnTheSuppliedPath(t *testing.T) {
	t.Parallel()

	_, err := mssql.New(t.Context(), mssql.Config{MaxOpenConns: -1},
		mssql.WithDSN("sqlserver://sa:secret@"+unresolvableHost+"?database=app"),
		mssql.WithLazyConnect())
	if !errors.Is(err, mssql.ErrInvalidConfig) {
		t.Fatalf("New() = %v, want it to match ErrInvalidConfig", err)
	}
}

func TestNewWithMetricsRegistersThePoolInstruments(t *testing.T) {
	t.Parallel()

	reader := sdkmetric.NewManualReader()
	provider := sdkmetric.NewMeterProvider(sdkmetric.WithReader(reader))
	t.Cleanup(func() {
		if err := provider.Shutdown(context.Background()); err != nil {
			t.Errorf("shutting down meter provider: %v", err)
		}
	})

	db, err := mssql.New(t.Context(),
		mssql.Config{Host: unresolvableHost, Database: "app"},
		mssql.WithLazyConnect(),
		mssql.WithMetrics(provider.Meter("sqlbridge")))
	if err != nil {
		t.Fatalf("New() = %v, want a client", err)
	}
	t.Cleanup(func() {
		if err := db.Close(); err != nil {
			t.Errorf("Close() = %v, want nil", err)
		}
	})

	var rm metricdata.ResourceMetrics
	if err := reader.Collect(t.Context(), &rm); err != nil {
		t.Fatalf("Collect() = %v, want nil", err)
	}

	collected := make(map[string]bool)
	for _, scope := range rm.ScopeMetrics {
		for _, m := range scope.Metrics {
			collected[m.Name] = true
		}
	}

	for _, name := range []string{
		"db.pool.connections.open",
		"db.pool.connections.in_use",
		"db.pool.connections.idle",
		"db.pool.waits",
		"db.pool.wait_time",
		"db.pool.connections.closed.max_lifetime",
	} {
		if !collected[name] {
			t.Errorf("instrument %q was not registered", name)
		}
	}
}

func TestNewLogsNothingSensitive(t *testing.T) {
	t.Parallel()

	const password = "sup3r-s3cret"

	var buf bytes.Buffer
	db, err := mssql.New(t.Context(), mssql.Config{
		Host:     unresolvableHost,
		Database: "app",
		User:     "sa",
		Password: password,
	}, mssql.WithLazyConnect(), mssql.WithLogger(slog.New(slog.NewJSONHandler(&buf, nil))))
	if err != nil {
		t.Fatalf("New() = %v, want a client", err)
	}
	t.Cleanup(func() {
		if err := db.Close(); err != nil {
			t.Errorf("Close() = %v, want nil", err)
		}
	})

	out := buf.String()
	if out == "" {
		t.Fatal("nothing was logged, want at least one record when a logger is supplied")
	}
	if strings.Contains(out, password) {
		t.Error("the password was logged")
	}
	if strings.Contains(out, "sqlserver://") {
		t.Error("the connection string was logged")
	}
}
