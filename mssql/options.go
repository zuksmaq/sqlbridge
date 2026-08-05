package mssql

import (
	"log/slog"

	"go.opentelemetry.io/otel/metric"
)

// An Option configures a cross-cutting concern of a client at construction.
type Option func(*options)

// options is the resolved set of cross-cutting concerns.
type options struct {
	logger *slog.Logger
	meter  metric.Meter
	dsn    string
	lazy   bool
}

// WithLogger sends the client's own records to logger. Without it a client
// writes nothing anywhere, because a library does not write to a caller's output
// uninvited. Nothing a caller did not already have is logged: no passwords, no
// connection strings, no parameter values.
func WithLogger(logger *slog.Logger) Option {
	return func(o *options) { o.logger = logger }
}

// WithMetrics reports pool statistics on meter as observable instruments, so
// that collection costs no goroutine and no polling. The wait count and wait
// time are the reason to supply it: a pool that is too small does not fail, it
// queues, and rising wait time is the only unambiguous signal before that queue
// becomes timeouts.
func WithMetrics(meter metric.Meter) Option {
	return func(o *options) { o.meter = meter }
}

// WithDSN dials dsn instead of a connection string built from the Config's
// connection identity, for the deployments the struct does not model — a wallet,
// Kerberos or Azure AD. The Config's pool and deadline settings still apply.
//
// The driver's own connection timeout is still forced off on this path, so
// configuration cannot reintroduce a driver-level timeout even by asking for one
// explicitly.
func WithDSN(dsn string) Option {
	return func(o *options) { o.dsn = dsn }
}

// WithLazyConnect skips the startup ping, so that a service can start while its
// database is briefly down and recover on its own. Construction then performs no
// I/O at all, and an unreachable database surfaces on first use instead.
func WithLazyConnect() Option {
	return func(o *options) { o.lazy = true }
}
