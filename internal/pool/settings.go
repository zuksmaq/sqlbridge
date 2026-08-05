// Package pool holds the connection-pool policy the engine packages share, so
// that fixing the policy fixes both engines.
package pool

import (
	"database/sql"
	"fmt"
	"time"
)

const (
	defaultMaxOpenConns    = 25
	defaultConnMaxLifetime = 30 * time.Minute
	defaultConnMaxIdleTime = 5 * time.Minute
	defaultQueryTimeout    = 30 * time.Second
)

// Settings is the connection-pool policy applied to every pool this module
// opens. Every field treats zero as "use the default", so a zero Settings
// describes a correctly configured pool rather than an unbounded one.
type Settings struct {
	// MaxOpenConns bounds the connections open at once, so that one process
	// cannot exhaust the server's sessions. Zero selects 25. It may not be
	// negative: database/sql reads a negative limit as unlimited, and an
	// unbounded pool is the failure this policy exists to prevent.
	MaxOpenConns int

	// MaxIdleConns bounds the connections kept idle. Zero follows whatever
	// MaxOpenConns resolved to rather than a constant, because an idle limit
	// below the open limit is what causes continuous connection churn. It may
	// not be negative, for the same reason as MaxOpenConns.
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
	// carries none. Zero selects 30 seconds. A negative duration disables the
	// injection entirely, which is a deliberate opt-out rather than a tuning
	// knob: it leaves such an operation able to wait forever on a dead socket.
	QueryTimeout time.Duration
}

// Resolve returns a copy of s with every zero field replaced by its default.
// Zero never means "no limit" for any field; a negative duration does.
func (s Settings) Resolve() Settings {
	if s.MaxOpenConns == 0 {
		s.MaxOpenConns = defaultMaxOpenConns
	}
	if s.MaxIdleConns == 0 {
		s.MaxIdleConns = s.MaxOpenConns
	}
	if s.ConnMaxLifetime == 0 {
		s.ConnMaxLifetime = defaultConnMaxLifetime
	}
	if s.ConnMaxIdleTime == 0 {
		s.ConnMaxIdleTime = defaultConnMaxIdleTime
	}
	if s.QueryTimeout == 0 {
		s.QueryTimeout = defaultQueryTimeout
	}
	return s
}

// Validate reports whether s describes a usable pool. A negative connection
// limit is rejected because database/sql reads one as unlimited, and an idle
// limit above the open limit is rejected rather than silently reduced the way
// database/sql would, so that a caller learns their configuration was not what
// they wrote. The two limits are compared after resolution, so setting only one
// of the pair is valid.
func (s Settings) Validate() error {
	if s.MaxOpenConns < 0 {
		return fmt.Errorf("MaxOpenConns must not be negative: %d", s.MaxOpenConns)
	}
	if s.MaxIdleConns < 0 {
		return fmt.Errorf("MaxIdleConns must not be negative: %d", s.MaxIdleConns)
	}
	if r := s.Resolve(); r.MaxIdleConns > r.MaxOpenConns {
		return fmt.Errorf("MaxIdleConns %d exceeds MaxOpenConns %d",
			r.MaxIdleConns, r.MaxOpenConns)
	}
	return nil
}

// Apply writes s, resolved, to db's pool setters. Apply before the pool is
// handed out and before any query could have opened a connection under
// database/sql's own defaults.
func (s Settings) Apply(db *sql.DB) {
	r := s.Resolve()
	db.SetMaxOpenConns(r.MaxOpenConns)
	db.SetMaxIdleConns(r.MaxIdleConns)
	db.SetConnMaxLifetime(r.ConnMaxLifetime)
	db.SetConnMaxIdleTime(r.ConnMaxIdleTime)
}
