package oracle

import (
	"context"
	"errors"
	"fmt"

	oraclenet "github.com/sijms/go-ora/v2/network"
)

// The failures a caller can branch on. Compare them with errors.Is, never with
// ==. The driver's own error stays wrapped underneath, so errors.As still
// yields the driver's *network.OracleError — a pointer type carrying ErrCode,
// where SQL Server's is a value type — when a caller needs an exact engine
// error code that these five do not capture.
//
// Nothing is retried on a caller's behalf, so a procedure that debits an
// account is never applied twice without their say-so. ErrTransient is the
// label a caller writes their own retry loop against.
var (
	// ErrInvalidConfig means the configuration could not be used as written.
	// It is reported before any I/O is attempted. A connection string this
	// package cannot enforce its timeout policy on arrives here too, for the
	// same reason: it is a mistake in the configuration, caught before the
	// configuration is used.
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

// The range RAISE_APPLICATION_ERROR is documented to accept, so an engine error
// inside it was raised by the procedure on purpose. Oracle reserves the range
// for exactly that, which is why this is a range rather than a floor the way SQL
// Server's is.
const (
	procRaisedMinCode = 20000
	procRaisedMaxCode = 20999
)

// cancelledCode is what the engine answers a break with: ORA-01013, "user
// requested cancel of current operation". It is how every operation stopped by
// its context arrives, because breaking the connection is how the driver stops
// one. See classify for what is done about that, and why.
const cancelledCode = 1013

// The engine error codes this package labels. Curated rather than exhaustive:
// an unrecognised code is left unlabelled, because guessing wrong is worse than
// saying nothing.
//
// Where a code could plausibly carry either label, the line drawn is whether
// repeating the operation is the thing that could resolve it: a listener that
// has no free handler is transient, while a listener that has never heard of
// the service is unavailable however many times it is asked.
var (
	unavailableCodes = map[int]bool{
		1017:  true, // invalid credential or not authorized
		1033:  true, // instance initialization or shutdown in progress
		1034:  true, // oracle not available
		12154: true, // could not resolve the connect identifier
		12505: true, // listener does not currently know of the SID
		12514: true, // listener does not currently know of the service
		12541: true, // no listener
		28000: true, // the account is locked
		28001: true, // the password has expired
	}

	transientCodes = map[int]bool{
		54:    true, // resource busy, acquired with NOWAIT
		60:    true, // deadlock detected while waiting for a resource
		4021:  true, // timeout waiting to lock an object
		30006: true, // resource busy, WAIT timeout expired
		12516: true, // listener found no available handler
		12518: true, // listener could not hand off the connection
		12520: true, // listener found no handler for the server type
		// A session that died mid-flight. database/sql replaces a connection
		// that fails this way on its own, so one reaching a caller is one the
		// replacement did not cover — and repeating it is what could resolve
		// that.
		3113:  true, // end-of-file on the communication channel
		3135:  true, // connection lost contact
		12537: true, // connection closed
	}

	constraintCodes = map[int]bool{
		1:    true, // unique constraint violated
		1400: true, // cannot insert NULL
		1407: true, // cannot update to NULL
		2290: true, // check constraint violated
		2291: true, // parent key not found
		2292: true, // child record found
	}
)

// classify labels err with the sentinel a caller can branch on, keeping err
// wrapped underneath so that errors.As still yields the driver's
// *network.OracleError and its exact engine code.
//
// ctx is the context the operation ran under, and it is here because this driver
// does not report a caller's context itself. Context cancellation and deadline
// errors are wrapped without a sentinel, so that errors.Is against the standard
// context errors keeps working the way it does everywhere else. An engine error
// this package does not recognise is left unlabelled for the same reason: a
// wrong label is worse than none. Anything that is not an engine error at all
// could not have reached a session, and is unavailable.
func classify(ctx context.Context, err error) error {
	if err == nil {
		return nil
	}

	if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
		return fmt.Errorf("sqlbridge: %w", err)
	}

	// The engine broke off its reply and the driver stopped reading without taking
	// the reason off the wire, which is what a cursor's first fetch does with
	// any failure — see discardBrokenSession, which closes the connection this
	// leaves unusable. Two things it is not: a cancellation, unless this
	// operation's own context is what ended, read the same narrow way ORA-01013 is
	// below; and ErrUnavailable, which would claim no session could be established
	// when one plainly was. What actually failed was never read, so nothing here
	// pretends to know it.
	if errors.Is(err, oraclenet.ErrConnReset) {
		if ctx.Err() != nil {
			return fmt.Errorf("sqlbridge: %w: %w", ctx.Err(), err)
		}
		return fmt.Errorf("sqlbridge: the engine broke off its reply and the driver"+
			" did not read why: %w", err)
	}

	var engineErr *oraclenet.OracleError
	if !errors.As(err, &engineErr) {
		return fmt.Errorf("%w: %w", ErrUnavailable, err)
	}

	// The one place the two engines' drivers genuinely differ in what they hand
	// back. go-mssqldb answers a cancelled operation with the caller's own
	// context error; go-ora stops one by breaking the connection and answers with
	// whatever the engine says about the break, which is ORA-01013 — a driver
	// error, where ADR-0003 and every Go caller expect a context error.
	// Restoring it is what makes errors.Is against context.DeadlineExceeded work
	// here the way it does everywhere else.
	//
	// The engine's own account stays wrapped underneath, and the rule is narrow
	// deliberately: only a cancellation the engine itself reports is read this
	// way, so a real failure that merely raced the deadline keeps its own label
	// rather than being turned into a timeout. A cancellation arriving while the
	// context is still live was somebody else's — a DBA's, most likely — and is
	// left to speak for itself.
	if engineErr.ErrCode == cancelledCode && ctx.Err() != nil {
		return fmt.Errorf("sqlbridge: %w: %w", ctx.Err(), err)
	}

	return labelled(err, engineErr.ErrCode)
}

// classifySink labels an error a row sink returned.
//
// A sink that ends with rows.Err(), which is the shape a reader of database/sql
// writes without thinking about it, hands back the engine's own error rather than
// one of its own. That error keeps the sentinel it would have had anywhere else:
// a procedure that raises after opening its cursor is still procedure-raised, and
// labelling it as the caller's failure would lose exactly the distinction between
// a business rejection and an outage that ErrProcedureRaised exists to draw.
//
// Anything else is the sink's own failure. It is wrapped and left unlabelled,
// because it did not come from the engine and this package has no business saying
// it did — a caller's errors.Is against their own error still works.
func classifySink(ctx context.Context, name string, err error) error {
	var engineErr *oraclenet.OracleError
	if errors.As(err, &engineErr) {
		// Rather than labelled, because an engine error reaching a row sink is
		// still subject to the ORA-01013 reading classify does and this is not
		// the place to keep a second copy of it.
		return classify(ctx, err)
	}
	return fmt.Errorf("sqlbridge: the row sink for %s: %w", name, err)
}

// labelled wraps an engine error with the sentinel its code earns.
func labelled(err error, code int) error {
	switch {
	case code >= procRaisedMinCode && code <= procRaisedMaxCode:
		return fmt.Errorf("%w: %w", ErrProcedureRaised, err)
	case unavailableCodes[code]:
		return fmt.Errorf("%w: %w", ErrUnavailable, err)
	case transientCodes[code]:
		return fmt.Errorf("%w: %w", ErrTransient, err)
	case constraintCodes[code]:
		return fmt.Errorf("%w: %w", ErrConstraintViolation, err)
	default:
		return fmt.Errorf("sqlbridge: %w", err)
	}
}
