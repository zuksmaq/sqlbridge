package mssql

import (
	"context"
	"errors"
	"fmt"
	"net"
	"strings"
	"testing"

	mssqldriver "github.com/microsoft/go-mssqldb"
)

// sentinels is every label classify can apply, so a case can assert that the
// four it does not want are absent.
var sentinels = []error{
	ErrInvalidConfig,
	ErrUnavailable,
	ErrTransient,
	ErrConstraintViolation,
	ErrProcedureRaised,
}

// engineError is the driver's own error for a given number, as a caller would
// receive it. These numbers cannot be provoked from a container, which is why
// this table is asserted directly.
func engineError(number int32) error {
	return mssqldriver.Error{Number: number, Message: fmt.Sprintf("engine error %d", number)}
}

func TestClassify(t *testing.T) {
	t.Parallel()

	tests := map[string]struct {
		in   error
		want error // the sentinel expected, nil when the failure carries none
	}{
		"a rejected login is unavailable": {
			in:   engineError(18456),
			want: ErrUnavailable,
		},
		"a database that cannot be opened is unavailable": {
			in:   engineError(4060),
			want: ErrUnavailable,
		},
		"a dial failure is unavailable": {
			in:   &net.OpError{Op: "dial", Err: errors.New("connection refused")},
			want: ErrUnavailable,
		},
		"a deadlock victim is transient": {
			in:   engineError(1205),
			want: ErrTransient,
		},
		"a lock request timeout is transient": {
			in:   engineError(1222),
			want: ErrTransient,
		},
		"a throttled server is transient": {
			in:   engineError(49918),
			want: ErrTransient,
		},
		"a null insert is a constraint violation": {
			in:   engineError(515),
			want: ErrConstraintViolation,
		},
		"a constraint conflict is a constraint violation": {
			in:   engineError(547),
			want: ErrConstraintViolation,
		},
		"a duplicate key is a constraint violation": {
			in:   engineError(2601),
			want: ErrConstraintViolation,
		},
		"a unique constraint is a constraint violation": {
			in:   engineError(2627),
			want: ErrConstraintViolation,
		},
		"the lowest raiserror number is procedure-raised": {
			in:   engineError(50000),
			want: ErrProcedureRaised,
		},
		"a custom raiserror is procedure-raised": {
			in:   engineError(51234),
			want: ErrProcedureRaised,
		},
		"an unrecognised engine error carries no sentinel": {
			in:   engineError(102), // incorrect syntax
			want: nil,
		},
	}

	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			got := classify(tc.in)

			// The driver's Error type embeds a slice, so it is not comparable
			// and errors.Is can never match it. That the cause survived is
			// asserted through the message here, and the exact engine number is
			// asserted in TestClassifyKeepsTheEngineNumberReachable.
			if !strings.Contains(got.Error(), tc.in.Error()) {
				t.Errorf("classify() = %q, want the cause %q still in the chain",
					got, tc.in)
			}
			if tc.want != nil && !errors.Is(got, tc.want) {
				t.Errorf("classify() = %v, want it to match %v", got, tc.want)
			}
			for _, sentinel := range sentinels {
				if errors.Is(tc.want, sentinel) {
					continue
				}
				if errors.Is(got, sentinel) {
					t.Errorf("classify() = %v, want it not to match %v", got, sentinel)
				}
			}
		})
	}
}

func TestClassifyKeepsTheEngineNumberReachable(t *testing.T) {
	t.Parallel()

	err := classify(engineError(2627))

	var engineErr mssqldriver.Error
	if !errors.As(err, &engineErr) {
		t.Fatalf("classify() = %v, want errors.As to yield the driver's error", err)
	}
	if engineErr.Number != 2627 {
		t.Errorf("Number = %d, want 2627", engineErr.Number)
	}
}

func TestClassifyLeavesContextErrorsMatchable(t *testing.T) {
	t.Parallel()

	for _, base := range []error{context.Canceled, context.DeadlineExceeded} {
		t.Run(base.Error(), func(t *testing.T) {
			t.Parallel()

			got := classify(fmt.Errorf("reading rows: %w", base))

			if !errors.Is(got, base) {
				t.Errorf("classify() = %v, want it to match %v", got, base)
			}
			for _, sentinel := range sentinels {
				if errors.Is(got, sentinel) {
					t.Errorf("classify() = %v, want no sentinel, matched %v", got, sentinel)
				}
			}
		})
	}
}

func TestClassifyPassesNilThrough(t *testing.T) {
	t.Parallel()

	if err := classify(nil); err != nil {
		t.Errorf("classify(nil) = %v, want nil", err)
	}
}
