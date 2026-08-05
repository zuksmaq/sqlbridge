package pool

import (
	"context"
	"time"
)

// EnsureDeadline returns ctx bounded by d from now, so that an operation whose
// caller supplied no deadline cannot wait forever on a silently dead socket.
//
// A caller's own deadline always wins, including one longer than d, because
// only the caller knows how long the work should take. A d that is not positive
// is the caller's deliberate opt-out and injects nothing. In both of those
// cases ctx is returned unchanged.
//
// The returned cancel is always safe to call and releases the injected
// deadline's resources. Callers defer it.
func EnsureDeadline(ctx context.Context, d time.Duration) (context.Context, context.CancelFunc) {
	if d <= 0 {
		return ctx, func() {}
	}
	if _, ok := ctx.Deadline(); ok {
		return ctx, func() {}
	}
	return context.WithTimeout(ctx, d)
}
