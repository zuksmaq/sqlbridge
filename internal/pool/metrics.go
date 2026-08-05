package pool

import (
	"context"
	"database/sql"
	"errors"
	"fmt"

	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/metric"
)

// ObserveStats registers db's pool statistics on m as observable instruments,
// each carrying engine as an attribute.
//
// The instruments are observable, so collection happens on the meter's own
// schedule: nothing here starts a goroutine and nothing polls db. The wait
// count and wait time are the reason this exists — a pool that is too small
// does not fail, it queues, and rising wait time is the only unambiguous signal
// before that queue becomes timeouts.
func ObserveStats(m metric.Meter, db *sql.DB, engine string) error {
	var errs []error

	connections := func(name, description string) metric.Int64ObservableGauge {
		i, err := m.Int64ObservableGauge(name,
			metric.WithDescription(description),
			metric.WithUnit("{connection}"))
		errs = append(errs, err)
		return i
	}
	counter := func(name, unit, description string) metric.Int64ObservableCounter {
		i, err := m.Int64ObservableCounter(name,
			metric.WithDescription(description),
			metric.WithUnit(unit))
		errs = append(errs, err)
		return i
	}

	open := connections("db.pool.connections.open",
		"Connections established, whether in use or idle")
	inUse := connections("db.pool.connections.in_use",
		"Connections currently in use")
	idle := connections("db.pool.connections.idle",
		"Connections currently idle")
	waits := counter("db.pool.waits", "{wait}",
		"Operations that had to wait for a connection")
	lifetimeClosed := counter("db.pool.connections.closed.max_lifetime", "{connection}",
		"Connections closed for exceeding their lifetime")

	waitTime, err := m.Float64ObservableCounter("db.pool.wait_time",
		metric.WithDescription("Total time operations spent waiting for a connection"),
		metric.WithUnit("s"))
	errs = append(errs, err)

	if err := errors.Join(errs...); err != nil {
		return fmt.Errorf("creating pool instruments: %w", err)
	}

	attrs := metric.WithAttributes(attribute.String("db.engine", engine))
	observe := func(_ context.Context, o metric.Observer) error {
		s := db.Stats()
		o.ObserveInt64(open, int64(s.OpenConnections), attrs)
		o.ObserveInt64(inUse, int64(s.InUse), attrs)
		o.ObserveInt64(idle, int64(s.Idle), attrs)
		o.ObserveInt64(waits, s.WaitCount, attrs)
		o.ObserveInt64(lifetimeClosed, s.MaxLifetimeClosed, attrs)
		o.ObserveFloat64(waitTime, s.WaitDuration.Seconds(), attrs)
		return nil
	}

	if _, err := m.RegisterCallback(observe,
		open, inUse, idle, waits, lifetimeClosed, waitTime); err != nil {
		return fmt.Errorf("registering pool statistics callback: %w", err)
	}
	return nil
}
