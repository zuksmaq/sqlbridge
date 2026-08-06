package mssql

import (
	"context"
	"errors"
	"fmt"

	mssqldriver "github.com/microsoft/go-mssqldb"
)

// The failures a caller can branch on. Compare them with errors.Is, never with
// ==. The driver's own error stays wrapped underneath, so errors.As still
// yields the driver's mssql.Error — a value type carrying Number — when a
// caller needs an exact engine error number that these five do not capture.
//
// Nothing is retried on a caller's behalf, so a procedure that debits an
// account is never applied twice without their say-so. ErrTransient is the
// label a caller writes their own retry loop against.
var (
	// ErrInvalidConfig means the configuration could not be used as written.
	// It is reported before any I/O is attempted. A malformed procedure call
	// arrives here too, for the same reason: it is a mistake in the call that
	// is caught before the call is made.
	ErrInvalidConfig = errors.New("invalid configuration")

	// ErrUnavailable means no usable session could be established. It covers
	// an unreachable server and a rejected login alike: collapsing those is a
	// deliberate consequence of keeping this taxonomy small, so a caller who
	// must tell them apart reads the wrapped driver error.
	ErrUnavailable = errors.New("database unavailable")

	// ErrTransient means repeating the operation could plausibly resolve the
	// failure. Whether repeating it is safe is the caller's question and not
	// this package's to answer.
	ErrTransient = errors.New("transient failure")

	// ErrConstraintViolation means a constraint rejected the statement.
	ErrConstraintViolation = errors.New("constraint violation")

	// ErrProcedureRaised means the procedure raised the error on purpose, as
	// opposed to the engine, the network or the driver producing it, so that a
	// business rejection is not logged as an outage.
	ErrProcedureRaised = errors.New("procedure raised an error")
)

// procRaisedMinNumber is the lowest number RAISERROR and THROW can carry, so an
// engine error at or above it was raised by the procedure on purpose.
const procRaisedMinNumber int32 = 50000

// The engine error numbers this package labels. Curated rather than exhaustive:
// an unrecognised number is left unlabelled, because guessing wrong is worse
// than saying nothing.
var (
	unavailableNumbers = map[int32]bool{
		4060:  true, // cannot open the database requested by the login
		18452: true, // login failed, untrusted domain
		18456: true, // login failed for user
		40613: true, // database unavailable
	}

	transientNumbers = map[int32]bool{
		1205:  true, // deadlock victim
		1222:  true, // lock request timed out
		4221:  true, // secondary replica has not caught up
		10928: true, // resource governor limit reached
		10929: true, // resource governor minimum guarantee not met
		40197: true, // service error while processing the request
		40501: true, // service is busy
		49918: true, // not enough resources to process the request
		49919: true, // too many create or update operations
		49920: true, // too many operations in progress
	}

	constraintNumbers = map[int32]bool{
		515:  true, // cannot insert NULL
		547:  true, // constraint conflict, foreign key or check
		2601: true, // duplicate key in a unique index
		2627: true, // unique constraint violation
	}
)

// classify labels err with the sentinel a caller can branch on, keeping err
// wrapped underneath so that errors.As still yields the driver's mssql.Error and
// its exact engine number.
//
// Context cancellation and deadline errors are wrapped without a sentinel, so
// that errors.Is against the standard context errors keeps working the way it
// does everywhere else. An engine error this package does not recognise is left
// unlabelled for the same reason: a wrong label is worse than none. Anything
// that is not an engine error at all could not have reached a session, and is
// unavailable.
//
// The oracle package's counterpart takes the operation's context as well, and
// that asymmetry is deliberate rather than drift: this driver reports a
// cancelled operation with the caller's own context error, where go-ora reports
// the engine's answer to the break it used to stop one and leaves the context
// error to be restored. Nothing needs restoring here.
func classify(err error) error {
	if err == nil {
		return nil
	}

	if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
		return fmt.Errorf("sqlbridge: %w", err)
	}

	var engineErr mssqldriver.Error
	if !errors.As(err, &engineErr) {
		return fmt.Errorf("%w: %w", ErrUnavailable, err)
	}

	return labelled(err, engineErr.Number)
}

// classifySink labels an error a row sink returned.
//
// A sink that ends with rows.Err(), which is the shape a reader of database/sql
// writes without thinking about it, hands back the engine's own error rather than
// one of its own. That error keeps the sentinel it would have had anywhere else:
// a procedure that raises after its rows is still procedure-raised, and labelling
// it as the caller's failure would lose exactly the distinction between a
// business rejection and an outage that ErrProcedureRaised exists to draw.
//
// Anything else is the sink's own failure. It is wrapped and left unlabelled,
// because it did not come from the engine and this package has no business
// saying it did — a caller's errors.Is against their own error still works.
func classifySink(name string, err error) error {
	var engineErr mssqldriver.Error
	if errors.As(err, &engineErr) {
		return labelled(err, engineErr.Number)
	}
	return fmt.Errorf("sqlbridge: the row sink for %s: %w", name, err)
}

// labelled wraps an engine error with the sentinel its number earns.
func labelled(err error, number int32) error {
	switch {
	case number >= procRaisedMinNumber:
		return fmt.Errorf("%w: %w", ErrProcedureRaised, err)
	case unavailableNumbers[number]:
		return fmt.Errorf("%w: %w", ErrUnavailable, err)
	case transientNumbers[number]:
		return fmt.Errorf("%w: %w", ErrTransient, err)
	case constraintNumbers[number]:
		return fmt.Errorf("%w: %w", ErrConstraintViolation, err)
	default:
		return fmt.Errorf("sqlbridge: %w", err)
	}
}
