// Package oracle is an Oracle client for traditional database work: read rows,
// change data, call a stored procedure.
//
// A client owns its connection pool so that it can configure the pool correctly,
// and exposes it so that a caller can still run a transaction or share it. The
// driver's own timeouts are forced off and context is the only authority on how
// long an operation may take, with a default deadline applied when a caller
// supplies none so that nothing waits forever on a silently dead socket.
//
// Failures arrive as a small set of sentinel errors to branch on, with the
// driver's own error still wrapped underneath.
//
// A client is safe for concurrent use by multiple goroutines. It owns a pool, so
// Close is part of the contract: a caller that forgets it holds connections
// until the process exits.
//
// The mssql package is deliberately parallel to this one — same constructor,
// same options, same error names — but the two are not interchangeable, because
// the engines genuinely differ and hiding that would mean lying.
//
// # What the tests prove, and against which Oracle
//
// This package's integration suite runs against gvenzl/oracle-free:23-slim-
// faststart, which is 23ai. Production is likely older. The suite therefore
// proves the driver and this package against 23ai and not against the server
// you deploy to, and the out parameter and cursor behaviour is the part worth
// confirming against a real instance before trusting this in anger. That is a
// deliberate accepted risk rather than an oversight.
package oracle

import (
	"context"
	"database/sql"
	"fmt"
	"log/slog"
	"time"

	oracledriver "github.com/sijms/go-ora/v2"

	"github.com/zuksmaq/sqlbridge/internal/pool"
)

// engine labels this package's metrics, distinguishing them from the mssql
// package's.
const engine = "oracle"

// DB is an Oracle client. Construct one with New and release it with Close. It
// is safe for concurrent use by multiple goroutines.
type DB struct {
	db *sql.DB

	// queryTimeout is the resolved deadline every operation falls back to when
	// its caller supplied none. Held resolved so no operation has to.
	queryTimeout time.Duration
}

// New opens a connection pool for cfg and, unless WithLazyConnect was supplied,
// verifies that it can reach the database.
//
// ctx bounds construction, including that startup ping. When ctx carries no
// deadline the resolved query timeout applies instead, so construction cannot
// hang indefinitely either. Taking a context here departs from vault's
// constructor on purpose: this one performs I/O, and the caller should bound
// their own startup rather than inherit a timeout from this package.
//
// A configuration mistake is reported as ErrInvalidConfig before any I/O is
// attempted. An unreachable server or a rejected login is reported as
// ErrUnavailable with the driver's error wrapped underneath, and the pool is
// closed before returning, so a failed construction leaks nothing.
func New(ctx context.Context, cfg Config, opts ...Option) (*DB, error) {
	var o options
	for _, opt := range opts {
		opt(&o)
	}
	if o.logger == nil {
		o.logger = slog.New(slog.DiscardHandler)
	}

	// A supplied connection string carries the connection identity instead of
	// cfg, so only the pool policy is this package's to check.
	if o.dsn == "" {
		if err := cfg.Validate(); err != nil {
			return nil, err
		}
	} else if err := cfg.validateSettings(); err != nil {
		return nil, err
	}

	dsn, err := driverDSN(cfg, o.dsn)
	if err != nil {
		return nil, err
	}

	// The driver parses the connection string afresh for every connection it
	// opens, so this is not the parse it will use. It is here because it is the
	// only way to report a malformed connection string as a configuration
	// mistake rather than as an unreachable database, and because it yields the
	// server and service to name in errors and logs without going anywhere near
	// the password the same string carries.
	parsed, err := oracledriver.ParseConfig(dsn)
	if err != nil {
		return nil, fmt.Errorf("%w: parsing connection string: %w", ErrInvalidConfig, err)
	}
	// A connection string carrying no server is one the parse above rejected.
	server := parsed.Servers[0]

	settings := cfg.settings().Resolve()
	db := sql.OpenDB(oracledriver.NewConnector(dsn))
	settings.Apply(db)

	if !o.lazy {
		pingCtx, cancel := pool.EnsureDeadline(ctx, settings.QueryTimeout)
		defer cancel()

		if err := db.PingContext(pingCtx); err != nil {
			// The pool is unusable; a failure to close it now adds nothing a
			// caller could act on.
			_ = db.Close()
			return nil, fmt.Errorf("%w: reaching %s: %w", ErrUnavailable, server.Addr, err)
		}
	}

	// Registered only once the pool is known good, so that a failed
	// construction leaves no callback observing a closed pool.
	if o.meter != nil {
		if err := pool.ObserveStats(o.meter, db, engine); err != nil {
			// Nothing has been handed out, so close rather than leak the pool.
			_ = db.Close()
			return nil, fmt.Errorf("registering pool statistics: %w", err)
		}
	}

	o.logger.LogAttrs(ctx, slog.LevelInfo, "sqlbridge: oracle pool opened",
		slog.String("host", server.Addr),
		slog.String("service", parsed.ServiceName),
		slog.Int("max_open_conns", settings.MaxOpenConns),
		slog.Bool("pinged", !o.lazy),
	)

	return &DB{db: db, queryTimeout: settings.QueryTimeout}, nil
}

// DB returns the underlying pool, so that a caller can start a transaction or
// hand it to messaging/outbox and enqueue an outbox row in the same transaction
// as the work that caused it.
//
// Reaching through this to call the pool setters undoes this package's tuning.
// That is accepted: the alternative is a second pool against the same server,
// which is strictly worse for the database.
func (d *DB) DB() *sql.DB { return d.db }

// Close closes the pool and releases its connections. A client that is never
// closed holds connections until the process exits.
func (d *DB) Close() error { return d.db.Close() }
