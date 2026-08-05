package pool_test

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/zuksmaq/sqlbridge/internal/pool"
)

// nopConnector stands in for a database that is never reached. No test here
// opens a connection: database/sql reports the limits it was given either way,
// which keeps the suite free of a container runtime.
type nopConnector struct{}

func (nopConnector) Connect(context.Context) (driver.Conn, error) {
	return nil, errors.New("pool_test: connection not available")
}

func (nopConnector) Driver() driver.Driver { return nil }

// newDB returns a pool that is closed when the test ends.
func newDB(t *testing.T) *sql.DB {
	t.Helper()

	db := sql.OpenDB(nopConnector{})
	t.Cleanup(func() {
		if err := db.Close(); err != nil {
			t.Errorf("closing pool: %v", err)
		}
	})
	return db
}

func TestSettingsResolve(t *testing.T) {
	t.Parallel()

	tests := map[string]struct {
		in   pool.Settings
		want pool.Settings
	}{
		"every zero field takes its default": {
			in: pool.Settings{},
			want: pool.Settings{
				MaxOpenConns:    25,
				MaxIdleConns:    25,
				ConnMaxLifetime: 30 * time.Minute,
				ConnMaxIdleTime: 5 * time.Minute,
				QueryTimeout:    30 * time.Second,
			},
		},
		"idle limit follows the open limit it was given": {
			in: pool.Settings{MaxOpenConns: 5},
			want: pool.Settings{
				MaxOpenConns:    5,
				MaxIdleConns:    5,
				ConnMaxLifetime: 30 * time.Minute,
				ConnMaxIdleTime: 5 * time.Minute,
				QueryTimeout:    30 * time.Second,
			},
		},
		"an idle limit below the open limit is left alone": {
			in: pool.Settings{MaxOpenConns: 10, MaxIdleConns: 2},
			want: pool.Settings{
				MaxOpenConns:    10,
				MaxIdleConns:    2,
				ConnMaxLifetime: 30 * time.Minute,
				ConnMaxIdleTime: 5 * time.Minute,
				QueryTimeout:    30 * time.Second,
			},
		},
		"negative durations survive as disabled limits": {
			in: pool.Settings{
				ConnMaxLifetime: -1,
				ConnMaxIdleTime: -1,
				QueryTimeout:    -1,
			},
			want: pool.Settings{
				MaxOpenConns:    25,
				MaxIdleConns:    25,
				ConnMaxLifetime: -1,
				ConnMaxIdleTime: -1,
				QueryTimeout:    -1,
			},
		},
		"explicit values are kept": {
			in: pool.Settings{
				MaxOpenConns:    4,
				MaxIdleConns:    3,
				ConnMaxLifetime: time.Hour,
				ConnMaxIdleTime: time.Minute,
				QueryTimeout:    2 * time.Second,
			},
			want: pool.Settings{
				MaxOpenConns:    4,
				MaxIdleConns:    3,
				ConnMaxLifetime: time.Hour,
				ConnMaxIdleTime: time.Minute,
				QueryTimeout:    2 * time.Second,
			},
		},
	}

	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			if got := tc.in.Resolve(); got != tc.want {
				t.Errorf("Resolve() = %+v, want %+v", got, tc.want)
			}
		})
	}
}

func TestSettingsValidate(t *testing.T) {
	t.Parallel()

	tests := map[string]struct {
		in      pool.Settings
		wantErr string // substring the message must name, empty when valid
	}{
		"a zero Settings is valid": {
			in: pool.Settings{},
		},
		"only the open limit set is valid, because the idle limit follows it": {
			in: pool.Settings{MaxOpenConns: 5},
		},
		"an idle limit under the default open limit is valid": {
			in: pool.Settings{MaxIdleConns: 10},
		},
		"disabled durations are valid": {
			in: pool.Settings{
				ConnMaxLifetime: -1,
				ConnMaxIdleTime: -1,
				QueryTimeout:    -1,
			},
		},
		"a negative open limit is rejected": {
			in:      pool.Settings{MaxOpenConns: -1},
			wantErr: "MaxOpenConns",
		},
		"a negative idle limit is rejected": {
			in:      pool.Settings{MaxOpenConns: 5, MaxIdleConns: -1},
			wantErr: "MaxIdleConns",
		},
		"an idle limit above the open limit is rejected, not reduced": {
			in:      pool.Settings{MaxOpenConns: 10, MaxIdleConns: 30},
			wantErr: "MaxIdleConns",
		},
		"an idle limit above the default open limit is rejected": {
			in:      pool.Settings{MaxIdleConns: 30},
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
			if err == nil {
				t.Fatalf("Validate() = nil, want an error naming %q", tc.wantErr)
			}
			if !strings.Contains(err.Error(), tc.wantErr) {
				t.Errorf("Validate() = %q, want it to name %q", err, tc.wantErr)
			}
		})
	}
}

func TestApply(t *testing.T) {
	t.Parallel()

	// Stats exposes the open limit and nothing else of the four settings, so
	// that is what is asserted here. The remaining three are single setter
	// calls with no logic of their own.
	tests := map[string]struct {
		in          pool.Settings
		wantMaxOpen int
	}{
		"bare defaults": {
			in:          pool.Settings{},
			wantMaxOpen: 25,
		},
		"only the open limit set": {
			in:          pool.Settings{MaxOpenConns: 5},
			wantMaxOpen: 5,
		},
	}

	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			db := newDB(t)
			tc.in.Apply(db)

			if got := db.Stats().MaxOpenConnections; got != tc.wantMaxOpen {
				t.Errorf("Stats().MaxOpenConnections = %d, want %d", got, tc.wantMaxOpen)
			}
		})
	}
}
