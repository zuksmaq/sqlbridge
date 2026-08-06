package oracle

import (
	"context"
	"errors"
	"fmt"
	"net"
	"strings"
	"testing"
	"time"

	oraclenet "github.com/sijms/go-ora/v2/network"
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

// engineError is the driver's own error for a given code, as a caller would
// receive it. Most of these codes cannot be provoked from a container, which is
// why this table is asserted directly.
func engineError(code int) error {
	return &oraclenet.OracleError{ErrCode: code, ErrMsg: fmt.Sprintf("ORA-%05d: engine error", code)}
}

func TestClassify(t *testing.T) {
	t.Parallel()

	tests := map[string]struct {
		in   error
		want error // the sentinel expected, nil when the failure carries none
	}{
		"a rejected login is unavailable": {
			in:   engineError(1017),
			want: ErrUnavailable,
		},
		"an instance that is not up is unavailable": {
			in:   engineError(1034),
			want: ErrUnavailable,
		},
		"a listener that does not know the service is unavailable": {
			in:   engineError(12514),
			want: ErrUnavailable,
		},
		"a locked account is unavailable": {
			in:   engineError(28000),
			want: ErrUnavailable,
		},
		"a dial failure is unavailable": {
			in:   &net.OpError{Op: "dial", Err: errors.New("connection refused")},
			want: ErrUnavailable,
		},
		"a deadlock is transient": {
			in:   engineError(60),
			want: ErrTransient,
		},
		"a busy resource is transient": {
			in:   engineError(54),
			want: ErrTransient,
		},
		"a listener with no free handler is transient": {
			in:   engineError(12516),
			want: ErrTransient,
		},
		"a lost connection is transient": {
			in:   engineError(3113),
			want: ErrTransient,
		},
		"a unique constraint is a constraint violation": {
			in:   engineError(1),
			want: ErrConstraintViolation,
		},
		"a null insert is a constraint violation": {
			in:   engineError(1400),
			want: ErrConstraintViolation,
		},
		"a missing parent key is a constraint violation": {
			in:   engineError(2291),
			want: ErrConstraintViolation,
		},
		"a check constraint is a constraint violation": {
			in:   engineError(2290),
			want: ErrConstraintViolation,
		},
		"the lowest RAISE_APPLICATION_ERROR code is procedure-raised": {
			in:   engineError(20000),
			want: ErrProcedureRaised,
		},
		"a custom RAISE_APPLICATION_ERROR is procedure-raised": {
			in:   engineError(20001),
			want: ErrProcedureRaised,
		},
		"the highest RAISE_APPLICATION_ERROR code is procedure-raised": {
			in:   engineError(20999),
			want: ErrProcedureRaised,
		},
		"the code above that range is not procedure-raised": {
			in:   engineError(21000),
			want: nil,
		},
		"an unrecognised engine error carries no sentinel": {
			in:   engineError(904), // invalid identifier
			want: nil,
		},
		// The context this case is classified under is live, so nothing here
		// cancelled anything and the cancellation the engine reports is somebody
		// else's — a DBA's, most likely. It is left to speak for itself.
		"a cancel nobody here asked for carries no sentinel": {
			in:   engineError(cancelledCode),
			want: nil,
		},
	}

	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			got := classify(t.Context(), tc.in)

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

// The driver's error is a pointer type here, where SQL Server's is a value, so a
// caller reaching for an exact engine code declares a different variable in the
// two packages. That difference is the engines', not this package's, and this
// test is what keeps it from being quietly lost.
func TestClassifyKeepsTheEngineCodeReachable(t *testing.T) {
	t.Parallel()

	err := classify(t.Context(), engineError(1))

	var engineErr *oraclenet.OracleError
	if !errors.As(err, &engineErr) {
		t.Fatalf("classify() = %v, want errors.As to yield the driver's error", err)
	}
	if engineErr.ErrCode != 1 {
		t.Errorf("ErrCode = %d, want 1", engineErr.ErrCode)
	}
}

func TestClassifyLeavesContextErrorsMatchable(t *testing.T) {
	t.Parallel()

	for _, base := range []error{context.Canceled, context.DeadlineExceeded} {
		t.Run(base.Error(), func(t *testing.T) {
			t.Parallel()

			got := classify(t.Context(), fmt.Errorf("reading rows: %w", base))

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

// The invariant this package's deadline guarantee rests on, and the one place
// where the two engines' drivers genuinely differ in what they hand back.
// go-mssqldb reports the caller's context error itself; go-ora aborts the
// statement by breaking the connection and reports the engine's answer to that
// break, so the context error has to be restored here or errors.Is against
// context.DeadlineExceeded — which works everywhere else in Go — would not work
// here.
func TestClassifyReportsACancelledStatementAsTheContextError(t *testing.T) {
	t.Parallel()

	tests := map[string]struct {
		ctx  func(*testing.T) context.Context
		in   error
		want error // the context error expected, nil when the failure carries none
	}{
		"a statement the injected deadline cut": {
			ctx:  expiredContext,
			in:   engineError(cancelledCode),
			want: context.DeadlineExceeded,
		},
		"a statement the caller cancelled": {
			ctx:  cancelledContext,
			in:   engineError(cancelledCode),
			want: context.Canceled,
		},
		// The rule is narrow on purpose. A deadline that expires just as a real
		// engine failure arrives must not turn that failure into a timeout, so
		// only the cancellation the engine itself reports is read this way.
		"a real failure that raced the deadline keeps its own label": {
			ctx:  expiredContext,
			in:   engineError(1),
			want: nil,
		},
	}

	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			got := classify(tc.ctx(t), tc.in)

			if tc.want == nil {
				if errors.Is(got, context.DeadlineExceeded) || errors.Is(got, context.Canceled) {
					t.Fatalf("classify() = %v, want no context error", got)
				}
				if !errors.Is(got, ErrConstraintViolation) {
					t.Errorf("classify() = %v, want it to keep matching ErrConstraintViolation", got)
				}
				return
			}

			if !errors.Is(got, tc.want) {
				t.Fatalf("classify() = %v, want it to match %v", got, tc.want)
			}
			for _, sentinel := range sentinels {
				if errors.Is(got, sentinel) {
					t.Errorf("classify() = %v, want no sentinel, matched %v", got, sentinel)
				}
			}

			// Still reachable underneath, so a caller who wants to know the
			// engine's own account of the cancellation can have it.
			var engineErr *oraclenet.OracleError
			if !errors.As(got, &engineErr) {
				t.Fatalf("classify() = %v, want the driver's error wrapped underneath", got)
			}
			if engineErr.ErrCode != cancelledCode {
				t.Errorf("ErrCode = %d, want %d", engineErr.ErrCode, cancelledCode)
			}
		})
	}
}

// expiredContext returns a context whose deadline has already passed.
func expiredContext(t *testing.T) context.Context {
	t.Helper()

	ctx, cancel := context.WithDeadline(t.Context(), time.Now().Add(-time.Second))
	t.Cleanup(cancel)
	return ctx
}

// cancelledContext returns a context the caller has already cancelled.
func cancelledContext(t *testing.T) context.Context {
	t.Helper()

	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	return ctx
}

func TestClassifyPassesNilThrough(t *testing.T) {
	t.Parallel()

	if err := classify(t.Context(), nil); err != nil {
		t.Errorf("classify(nil) = %v, want nil", err)
	}
}
