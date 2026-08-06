package oracle

import (
	"database/sql"
	"fmt"
	"reflect"
	"strings"
	"unicode"

	oracledriver "github.com/sijms/go-ora/v2"
)

// A Param is one parameter of a procedure call, built by In, Out, InOut or
// Cursor. Everything a call produces is expressed as one of these, which is why
// Call returns only an error and there is no result struct to unpack.
//
// The constructors exist so that the driver's own parameter types never appear in
// a caller's code: no go_ora.Out, no sql.Named, no RefCursor, and nothing
// imported from the driver.
type Param struct {
	role role

	// name is the procedure's name for this parameter. Parameters are passed by
	// name so that adding one to a procedure cannot silently shift the meaning of
	// the arguments already there.
	name string

	// value is what In sends.
	value any

	// dest is where Out and InOut receive into, and what InOut sends from.
	dest any

	// size is how much room a received string or byte slice is given, in
	// characters. Already resolved: Out and InOut apply the default, so what is
	// here is what the driver is told.
	size int

	// sink is the row sink Cursor drains its result set through.
	sink func(*sql.Rows) error
}

// role is what a Param is for. Direction alone does not cover it: a cursor is an
// out parameter whose value is a result set rather than something to receive into
// a variable, and it is the one role this package reads for the caller.
type role int

const (
	roleIn role = iota
	roleOut
	roleInOut
	roleCursor
)

// defaultSize is the room a received string or byte slice is given when Size was
// not supplied, in characters. The driver sends a buffer of the size it is told
// and Oracle fills no more than that, so a value with no size at all comes back
// empty — which is why there is a default here rather than a zero passed through.
//
// 4000 is Oracle's own limit for a VARCHAR2 column, so it holds anything that
// came from one. A PL/SQL VARCHAR2 variable can reach 32767, and a procedure
// returning more than 4000 characters needs Size to say so.
const defaultSize = 4000

// An OutOption adjusts an output parameter. Size is the only one.
type OutOption func(*Param)

// Size gives a received string or byte slice room for chars characters, for the
// procedures whose output is longer than the 4000 characters allowed by default.
//
// It is the driver that needs telling, not Oracle: a buffer of this size is sent
// with the call, and a procedure with more to say than it holds fails the call
// with ORA-06502 rather than quietly returning a value cut short. A size below
// the default is honoured as asked rather than raised.
func Size(chars int) OutOption {
	return func(p *Param) { p.size = chars }
}

// In passes value to the procedure's name parameter.
func In(name string, value any) Param {
	return Param{role: roleIn, name: name, value: value}
}

// Out receives the procedure's name parameter into dest, which must be a non-nil
// pointer to the value being received rather than to another pointer.
//
// dest is populated when Call returns without error, with no intervening step.
//
// A string or a byte slice is received into a buffer of the size given by Size,
// or of 4000 characters when it is omitted.
func Out(name string, dest any, opts ...OutOption) Param {
	return receiving(roleOut, name, dest, opts)
}

// InOut passes the value dest points at to the procedure's name parameter and
// receives the procedure's revision of it back into the same dest, for the
// procedures that revise a value they are given.
//
// dest is populated when Call returns without error, with no intervening step.
// Size applies here for the same reason it applies to Out, and the value passed
// in is never truncated to it.
func InOut(name string, dest any, opts ...OutOption) Param {
	return receiving(roleInOut, name, dest, opts)
}

// receiving builds the parameter Out and InOut differ only by the role of, so
// that the default size is applied in one place rather than two.
func receiving(role role, name string, dest any, opts []OutOption) Param {
	p := Param{role: role, name: name, dest: dest, size: defaultSize}
	for _, opt := range opts {
		opt(&p)
	}
	return p
}

// Cursor drains the result set the procedure returns through its name parameter,
// which must be a SYS_REFCURSOR, into sink. A cursor is Oracle's only way for a
// procedure to return rows, and declaring one is the only difference a caller
// sees between this and the row sink on SQL Server.
//
// sink is called once, with rows positioned before the first row, while the call
// is still in progress. Nothing is held in memory and rows stay typed: sink scans
// them itself, exactly as it would scan a query's. It is free to stop reading
// early, and whatever it leaves is discarded — unlike SQL Server, Oracle has
// already sent every output parameter by the time the rows are read.
//
// If sink returns an error, reading stops and that error is returned wrapped.
// Returning rows.Err() is the ordinary way to end a sink and does not lose the
// engine's sentinel: a procedure that raised after opening its cursor still
// arrives as ErrProcedureRaised.
//
// A call may carry at most one cursor, and one that carries any pins a single
// connection for its whole life, because a cursor is only valid on the session
// that produced it.
//
// # The deadline does not reach the first fetch
//
// The one place in this package where a context is not the authority ADR-0003
// says it is. Opening the cursor is bounded by ctx like any other statement, and
// so is every fetch after the first, but the first fetch is the driver's
// RefCursor.Query, which takes no context and arms nothing that watches one. A
// deadline expiring during it is noticed when the fetch returns rather than when
// it expires, so a call whose first batch of rows is slow to produce overruns by
// however long that took.
//
// It is a limit inherited from go-ora v2.9.0 rather than a choice made here, and
// the integration suite pins it so that a driver which fixes it is noticed. A
// caller who cannot afford the overrun is better served by a procedure that
// returns its rows through a table function they can query directly.
func Cursor(name string, sink func(rows *sql.Rows) error) Param {
	return Param{role: roleCursor, name: name, sink: sink}
}

// call is a validated procedure call: the block to run, the arguments to hand the
// driver, and where its answers go.
type call struct {
	block string
	args  []any

	// procedure is what was called, kept for the errors that name it.
	procedure string

	// sink is the row sink Cursor supplied, nil when the call carries no cursor.
	sink func(*sql.Rows) error

	// cursor is what the driver opens the procedure's result set into. It is a
	// field rather than a local because the argument list points at it, and it
	// stays valid only for as long as the connection the call ran on.
	cursor oracledriver.RefCursor
}

// assemble validates a call on procedure and turns it into the block to run and
// the arguments to pass the driver.
//
// A malformed call is reported as ErrInvalidConfig, before any I/O and never as a
// panic, so that a mistake in a call surfaces as an error a caller can handle
// rather than as a crash in production.
//
// Both names are checked against what an Oracle identifier may be, because unlike
// SQL Server's — which the driver issues as an RPC — they are written into the
// block synthesised below. A procedure name is a procedure name and never a
// fragment of SQL a caller assembled, and this is where that is enforced rather
// than merely documented.
func assemble(procedure string, params []Param) (*call, error) {
	if err := checkProcedureName(procedure); err != nil {
		return nil, err
	}

	c := &call{procedure: procedure, args: make([]any, 0, len(params))}
	names := make([]string, 0, len(params))
	taken := make(map[string]bool, len(params))

	for _, p := range params {
		if err := claimName(p.name, taken); err != nil {
			return nil, err
		}

		switch p.role {
		case roleIn:
			c.args = append(c.args, sql.Named(p.name, p.value))
		case roleOut, roleInOut:
			if err := checkDest(p.name, p.dest); err != nil {
				return nil, err
			}
			// An in-out is an out that also carries a value in, which is the whole
			// of the difference the driver needs told about.
			c.args = append(c.args, sql.Named(p.name, oracledriver.Out{
				Dest: p.dest,
				Size: p.size,
				In:   p.role == roleInOut,
			}))
		case roleCursor:
			if p.sink == nil {
				return nil, fmt.Errorf("%w: the row sink for cursor %q is nil",
					ErrInvalidConfig, p.name)
			}
			if c.sink != nil {
				return nil, fmt.Errorf("%w: a call takes one cursor, and this one has two",
					ErrInvalidConfig)
			}
			c.sink = p.sink
			c.args = append(c.args, sql.Named(p.name, oracledriver.Out{Dest: &c.cursor}))
		}

		names = append(names, p.name)
	}

	c.block = block(procedure, names)
	return c, nil
}

// block is the anonymous PL/SQL block that calls procedure, so that no caller
// writes BEGIN or END. Arguments are passed in named notation — the point of
// which is that a parameter added to a procedure cannot silently shift the
// meaning of the arguments already there, the same guarantee SQL Server's named
// parameters give.
//
// A procedure taking nothing is called without parentheses, since PL/SQL has no
// empty argument list.
func block(procedure string, names []string) string {
	if len(names) == 0 {
		return "BEGIN " + procedure + "; END;"
	}

	var b strings.Builder
	b.WriteString("BEGIN ")
	b.WriteString(procedure)
	b.WriteString("(")
	for i, name := range names {
		if i > 0 {
			b.WriteString(", ")
		}
		b.WriteString(name)
		b.WriteString(" => :")
		b.WriteString(name)
	}
	b.WriteString("); END;")
	return b.String()
}

// claimName takes name for a parameter of the call being assembled, reporting a
// name that is empty, not an identifier, or already taken.
//
// A name is required rather than optional because parameters are passed by name:
// an unnamed one would be positional, and then adding a parameter to a procedure
// could silently shift the meaning of the arguments already there.
//
// Two names differing only in case are the same parameter, because an unquoted
// Oracle identifier is. Taking them as two would pass validation and then bind
// both to whichever the driver matched first, which is a wrong answer where the
// duplicate this rejects is at worst a wrong call.
func claimName(name string, taken map[string]bool) error {
	if name == "" {
		return fmt.Errorf("%w: every procedure parameter needs a name", ErrInvalidConfig)
	}
	if !isIdentifier(name) {
		return fmt.Errorf("%w: parameter name %q is not an Oracle identifier",
			ErrInvalidConfig, name)
	}
	folded := strings.ToLower(name)
	if taken[folded] {
		return fmt.Errorf("%w: parameter %q was given more than once", ErrInvalidConfig, name)
	}
	taken[folded] = true
	return nil
}

// checkProcedureName reports whether procedure names a procedure this package can
// call: a packaged one carries its package, and either may carry a schema.
//
// Only ordinary identifiers are accepted. A quoted one — Oracle's way of naming a
// procedure that a keyword or a space would otherwise make unnameable — is
// rejected rather than quoted through, because accepting it would mean parsing
// the quoting a caller wrote, and a procedure named that way is rare enough to be
// worth renaming instead.
func checkProcedureName(procedure string) error {
	for part := range strings.SplitSeq(procedure, ".") {
		if !isIdentifier(part) {
			return fmt.Errorf("%w: %q is not an Oracle identifier, so it is not a procedure name",
				ErrInvalidConfig, procedure)
		}
	}
	return nil
}

// isIdentifier reports whether s is an ordinary Oracle identifier: a letter
// followed by letters, digits, underscores, dollars or hashes. Length is left to
// the engine, which reports its own limit better than a guess here would.
func isIdentifier(s string) bool {
	for i, r := range s {
		switch {
		case unicode.IsLetter(r):
		case i > 0 && (unicode.IsDigit(r) || r == '_' || r == '$' || r == '#'):
		default:
			return false
		}
	}
	return s != ""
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
