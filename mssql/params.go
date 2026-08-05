package mssql

import (
	"database/sql"
	"fmt"
	"reflect"

	mssqldriver "github.com/microsoft/go-mssqldb"
)

// A Param is one parameter of a procedure call, built by In, Out, InOut, Rows or
// ReturnStatus. Everything a call produces is expressed as one of these, which is
// why Call returns only an error and there is no result struct to unpack.
//
// The constructors exist so that the driver's own parameter types never appear in
// a caller's code: no sql.Out, no sql.Named, and nothing imported from the driver.
type Param struct {
	role role

	// name is the procedure's name for this parameter, for the directed roles.
	// Parameters are passed by name so that adding one to a procedure cannot
	// silently shift the meaning of the arguments already there.
	name string

	// value is what In sends.
	value any

	// dest is where Out and InOut receive into, and what InOut sends from.
	dest any

	// sink is the row sink Rows drains result sets through.
	sink func(*sql.Rows) error

	// status is where ReturnStatus receives into.
	status *int32
}

// role is what a Param is for. Direction alone does not cover it: a row sink and
// a return status are parameters of a call in this package's API without being
// parameters of the procedure.
type role int

const (
	roleIn role = iota
	roleOut
	roleInOut
	roleRows
	roleReturnStatus
)

// In passes value to the procedure's name parameter.
func In(name string, value any) Param {
	return Param{role: roleIn, name: name, value: value}
}

// Out receives the procedure's name parameter into dest, which must be a non-nil
// pointer to the value being received rather than to another pointer.
//
// dest is populated when Call returns without error, with no intervening step.
func Out(name string, dest any) Param {
	return Param{role: roleOut, name: name, dest: dest}
}

// InOut passes the value dest points at to the procedure's name parameter and
// receives the procedure's revision of it back into the same dest, for the
// procedures that revise a value they are given.
//
// dest is populated when Call returns without error, with no intervening step.
func InOut(name string, dest any) Param {
	return Param{role: roleInOut, name: name, dest: dest}
}

// Rows drains the procedure's result sets through sink, which is called once per
// result set with rows positioned before its first row, while the call is still
// in progress. Nothing is held in memory and rows stay typed: sink scans them
// itself, exactly as it would scan a query's.
//
// Whatever sink leaves unread is read by Call, and so is every result set after
// the first, because on SQL Server an unread row is an output parameter the
// server has not sent yet. A sink is therefore free to stop reading early.
//
// If sink returns an error, draining stops and that error is returned wrapped.
// Output parameters are then not guaranteed, which is acceptable because the call
// failed. Returning rows.Err() is the ordinary way to end a sink and does not
// lose the engine's sentinel: a procedure that raised after its rows still
// arrives as ErrProcedureRaised.
//
// A call may carry at most one row sink, and a call without one still drains
// every result set — it just discards the rows.
//
// A procedure that returns no result set at all still calls sink once, with no
// rows to read, since there is no result set for it to be told about instead.
// Counting calls therefore counts result sets only for a procedure that returns
// at least one.
func Rows(sink func(rows *sql.Rows) error) Param {
	return Param{role: roleRows, sink: sink}
}

// ReturnStatus receives the integer the procedure returned into dest, for the
// procedures that report their outcome that way rather than through an output
// parameter. A call may carry at most one.
//
// dest is populated when Call returns without error, with no intervening step.
func ReturnStatus(dest *int32) Param {
	return Param{role: roleReturnStatus, status: dest}
}

// call is a validated procedure call: the arguments to hand the driver, and where
// its answers go.
type call struct {
	args   []any
	sink   func(*sql.Rows) error
	status *int32

	// driverStatus is what the driver writes the return status into, since it
	// insists on its own type for that. Copied into status once the call
	// succeeds, so that the driver's type stays out of a caller's code.
	driverStatus mssqldriver.ReturnStatus
}

// assemble validates params and turns them into the arguments to pass the driver.
//
// A malformed call is reported as ErrInvalidConfig, before any I/O and never as a
// panic, so that a mistake in a call surfaces as an error a caller can handle
// rather than as a crash in production.
func assemble(params []Param) (*call, error) {
	c := &call{args: make([]any, 0, len(params))}
	named := make(map[string]bool, len(params))

	for _, p := range params {
		switch p.role {
		case roleIn:
			if err := claimName(p.name, named); err != nil {
				return nil, err
			}
			c.args = append(c.args, sql.Named(p.name, p.value))
		case roleOut, roleInOut:
			if err := claimName(p.name, named); err != nil {
				return nil, err
			}
			if err := checkDest(p.name, p.dest); err != nil {
				return nil, err
			}
			// An in-out is an out that also carries a value in, which is the whole
			// of the difference the driver needs told about.
			c.args = append(c.args, sql.Named(p.name,
				sql.Out{Dest: p.dest, In: p.role == roleInOut}))
		case roleRows:
			if p.sink == nil {
				return nil, fmt.Errorf("%w: the row sink is nil", ErrInvalidConfig)
			}
			if c.sink != nil {
				return nil, fmt.Errorf("%w: a call takes one row sink, and this one has two",
					ErrInvalidConfig)
			}
			c.sink = p.sink
		case roleReturnStatus:
			if p.status == nil {
				return nil, fmt.Errorf("%w: the return status destination is nil",
					ErrInvalidConfig)
			}
			if c.status != nil {
				return nil, fmt.Errorf("%w: a call takes one return status, and this one has two",
					ErrInvalidConfig)
			}
			c.status = p.status
			// The driver recognises this among the arguments and takes it out
			// again, so it is not sent to the server as a parameter.
			c.args = append(c.args, &c.driverStatus)
		}
	}

	return c, nil
}

// claimName takes name for a parameter of the call being assembled, reporting a
// name that is empty or already taken.
//
// A name is required rather than optional because parameters are passed by name:
// an unnamed one would be positional, and then adding a parameter to a procedure
// could silently shift the meaning of the arguments already there.
func claimName(name string, taken map[string]bool) error {
	if name == "" {
		return fmt.Errorf("%w: every procedure parameter needs a name", ErrInvalidConfig)
	}
	if taken[name] {
		return fmt.Errorf("%w: parameter %q was given more than once",
			ErrInvalidConfig, name)
	}
	taken[name] = true
	return nil
}

// checkDest reports whether dest can receive an output parameter. The driver
// writes through the pointer, so anything that is not one is a mistake in the
// call rather than a failure at the database.
func checkDest(name string, dest any) error {
	if dest == nil {
		return fmt.Errorf("%w: parameter %q has no destination to receive into",
			ErrInvalidConfig, name)
	}
	// A typed nil pointer is not nil as an any, and writing through it is what
	// would panic, so the check is on the value rather than the interface.
	if v := reflect.ValueOf(dest); v.Kind() != reflect.Pointer || v.IsNil() {
		return fmt.Errorf("%w: parameter %q needs a non-nil pointer to receive into, not %T",
			ErrInvalidConfig, name, dest)
	}
	return nil
}
