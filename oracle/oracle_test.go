package oracle_test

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

	"github.com/zuksmaq/sqlbridge/oracle"
)

func TestConfigValidate(t *testing.T) {
	t.Parallel()

	tests := map[string]struct {
		in      oracle.Config
		wantErr string // identifier the message must name, empty when valid
	}{
		"a host and a service are enough": {
			in: oracle.Config{Host: "db.example", Service: "FREEPDB1"},
		},
		"a missing host is rejected": {
			in:      oracle.Config{Service: "FREEPDB1"},
			wantErr: "Host",
		},
		"a missing service is rejected": {
			in:      oracle.Config{Host: "db.example"},
			wantErr: "Service",
		},
		"a negative open connection limit is rejected": {
			in:      oracle.Config{Host: "db.example", Service: "FREEPDB1", MaxOpenConns: -1},
			wantErr: "MaxOpenConns",
		},
		"an idle limit above the open limit is rejected": {
			in: oracle.Config{
				Host: "db.example", Service: "FREEPDB1",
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
			if !errors.Is(err, oracle.ErrInvalidConfig) {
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

// suppliedDSN is what a platform engineer reaches WithDSN for, pointed somewhere
// that cannot be reached.
const suppliedDSN = "oracle://scott:tiger@" + unresolvableHost + ":1521/FREEPDB1"

func TestNewWithLazyConnect(t *testing.T) {
	t.Parallel()

	tests := map[string]struct {
		in          oracle.Config
		wantMaxOpen int
	}{
		"bare defaults": {
			in:          oracle.Config{Host: unresolvableHost, Service: "FREEPDB1"},
			wantMaxOpen: 25,
		},
		"only the open limit set": {
			in: oracle.Config{
				Host: unresolvableHost, Service: "FREEPDB1", MaxOpenConns: 5,
			},
			wantMaxOpen: 5,
		},
	}

	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			db, err := oracle.New(t.Context(), tc.in, oracle.WithLazyConnect())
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

	_, err := oracle.New(t.Context(), oracle.Config{Service: "FREEPDB1"})
	if !errors.Is(err, oracle.ErrInvalidConfig) {
		t.Fatalf("New() = %v, want it to match ErrInvalidConfig", err)
	}
}

func TestNewReportsAnUnreachableServerAsUnavailable(t *testing.T) {
	t.Parallel()

	// The only test here that touches the network, and only far enough to fail
	// to resolve a name. No container runtime is involved.
	_, err := oracle.New(t.Context(), oracle.Config{
		Host:         unresolvableHost,
		Service:      "FREEPDB1",
		QueryTimeout: 2 * time.Second,
	})
	if !errors.Is(err, oracle.ErrUnavailable) {
		t.Fatalf("New() = %v, want it to match ErrUnavailable", err)
	}
}

func TestNewAcceptsASuppliedConnectionString(t *testing.T) {
	t.Parallel()

	// No Host and no Service: the connection string carries the identity.
	db, err := oracle.New(t.Context(), oracle.Config{},
		oracle.WithDSN(suppliedDSN),
		oracle.WithLazyConnect())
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

// The rejection a platform engineer is most likely to meet, and the reason it
// exists, are worth stating at the public boundary and not only in the rewrite's
// own test.
func TestNewRejectsAConnectionStringItCannotEnforceTheTimeoutOn(t *testing.T) {
	t.Parallel()

	_, err := oracle.New(t.Context(), oracle.Config{},
		oracle.WithDSN("(DESCRIPTION=(ADDRESS=(PROTOCOL=TCP)(HOST=db.example)(PORT=1521))"+
			"(CONNECT_DATA=(SERVICE_NAME=FREEPDB1)))"),
		oracle.WithLazyConnect())
	if !errors.Is(err, oracle.ErrInvalidConfig) {
		t.Fatalf("New() = %v, want it to match ErrInvalidConfig", err)
	}
	if !strings.Contains(err.Error(), "oracle://") {
		t.Errorf("New() = %q, want it to say which shape is required", err)
	}
}

func TestNewStillChecksThePoolPolicyOnTheSuppliedPath(t *testing.T) {
	t.Parallel()

	_, err := oracle.New(t.Context(), oracle.Config{MaxOpenConns: -1},
		oracle.WithDSN(suppliedDSN),
		oracle.WithLazyConnect())
	if !errors.Is(err, oracle.ErrInvalidConfig) {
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

	db, err := oracle.New(t.Context(),
		oracle.Config{Host: unresolvableHost, Service: "FREEPDB1"},
		oracle.WithLazyConnect(),
		oracle.WithMetrics(provider.Meter("sqlbridge")))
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
	db, err := oracle.New(t.Context(), oracle.Config{
		Host:     unresolvableHost,
		Service:  "FREEPDB1",
		User:     "scott",
		Password: password,
	}, oracle.WithLazyConnect(), oracle.WithLogger(slog.New(slog.NewJSONHandler(&buf, nil))))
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
	if strings.Contains(out, "oracle://") {
		t.Error("the connection string was logged")
	}
}
