package oracle

import (
	"fmt"
	"time"

	"github.com/zuksmaq/sqlbridge/internal/pool"
)

// defaultPort is the port a zero Config.Port selects.
const defaultPort = 1521

// Config is the connection identity and pool policy of an Oracle client.
//
// Every pool and deadline field treats zero as "use the default", so a Config
// carrying only Host and Service describes a production-ready pool. A negative
// duration disables that limit.
type Config struct {
	// Host is the server to reach. Required unless a connection string was
	// supplied with WithDSN.
	Host string

	// Port is the server's port. Zero selects 1521.
	Port int

	// Service is the service to address. Required unless a connection string
	// was supplied with WithDSN. SQL Server addresses a database by name
	// instead, which is why the two packages differ here.
	Service string

	// User is the login to authenticate as.
	User string

	// Password is that login's password. It is never logged.
	Password string

	// MaxOpenConns bounds the connections open at once, so that one process
	// cannot exhaust the server's sessions. Zero selects 25. It may not be
	// negative, because database/sql reads a negative limit as unlimited.
	MaxOpenConns int

	// MaxIdleConns bounds the connections kept idle. Zero follows whatever
	// MaxOpenConns resolved to rather than a constant, because an idle limit
	// below the open limit is what causes continuous connection churn. It may
	// not be negative, and it may not exceed MaxOpenConns.
	MaxIdleConns int

	// ConnMaxLifetime retires a connection this long after it was created, so
	// that a failover or a maintenance switch is not pinned by long-lived
	// sessions. Zero selects 30 minutes; a negative duration disables it.
	ConnMaxLifetime time.Duration

	// ConnMaxIdleTime closes a connection left idle this long, so that a quiet
	// service stops holding sessions it is not using. Zero selects 5 minutes;
	// a negative duration disables it.
	ConnMaxIdleTime time.Duration

	// QueryTimeout is the deadline applied to an operation whose context
	// carries none, since this package forces the driver's own timeouts off and
	// context becomes the only authority. Zero selects 30 seconds. A negative
	// duration disables the injection, which is a deliberate opt-out rather
	// than a tuning knob: it leaves such an operation able to wait forever on a
	// silently dead socket.
	QueryTimeout time.Duration
}

// Validate reports whether c can be used as written, so that a
// misconfiguration surfaces at startup rather than on first traffic. Failures
// match ErrInvalidConfig.
//
// Host and Service are required here. New skips this check when WithDSN
// supplied a connection string instead, and validates only the pool policy.
func (c Config) Validate() error {
	if c.Host == "" {
		return fmt.Errorf("%w: Host is required", ErrInvalidConfig)
	}
	if c.Service == "" {
		return fmt.Errorf("%w: Service is required", ErrInvalidConfig)
	}
	return c.validateSettings()
}

// validateSettings checks the pool policy alone, which is all that can be
// checked when a connection string carries the connection identity.
func (c Config) validateSettings() error {
	if err := c.settings().Validate(); err != nil {
		return fmt.Errorf("%w: %w", ErrInvalidConfig, err)
	}
	return nil
}

// settings translates c's pool fields into the policy shared with the mssql
// package.
func (c Config) settings() pool.Settings {
	return pool.Settings{
		MaxOpenConns:    c.MaxOpenConns,
		MaxIdleConns:    c.MaxIdleConns,
		ConnMaxLifetime: c.ConnMaxLifetime,
		ConnMaxIdleTime: c.ConnMaxIdleTime,
		QueryTimeout:    c.QueryTimeout,
	}
}

// port returns the port to dial, resolving zero to 1521.
func (c Config) port() int {
	if c.Port == 0 {
		return defaultPort
	}
	return c.Port
}
