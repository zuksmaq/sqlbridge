package pool_test

import (
	"context"
	"testing"
	"time"

	"github.com/zuksmaq/sqlbridge/internal/pool"
)

func TestEnsureDeadline(t *testing.T) {
	t.Parallel()

	t.Run("a context without a deadline gains one", func(t *testing.T) {
		t.Parallel()

		ctx, cancel := pool.EnsureDeadline(context.Background(), time.Minute)
		defer cancel()

		deadline, ok := ctx.Deadline()
		if !ok {
			t.Fatal("EnsureDeadline() returned a context with no deadline")
		}
		if remaining := time.Until(deadline); remaining <= 55*time.Second || remaining > time.Minute {
			t.Errorf("deadline is %v away, want close to a minute", remaining)
		}
	})

	t.Run("a caller's own deadline is left untouched", func(t *testing.T) {
		t.Parallel()

		parent, cancelParent := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancelParent()
		want, _ := parent.Deadline()

		ctx, cancel := pool.EnsureDeadline(parent, time.Minute)
		defer cancel()

		got, ok := ctx.Deadline()
		if !ok {
			t.Fatal("EnsureDeadline() dropped the caller's deadline")
		}
		if !got.Equal(want) {
			t.Errorf("deadline = %v, want the caller's %v", got, want)
		}
	})

	t.Run("a caller's longer deadline is left untouched", func(t *testing.T) {
		t.Parallel()

		parent, cancelParent := context.WithTimeout(context.Background(), 2*time.Hour)
		defer cancelParent()
		want, _ := parent.Deadline()

		ctx, cancel := pool.EnsureDeadline(parent, 30*time.Second)
		defer cancel()

		got, ok := ctx.Deadline()
		if !ok {
			t.Fatal("EnsureDeadline() dropped the caller's deadline")
		}
		if !got.Equal(want) {
			t.Errorf("deadline = %v, want the caller's %v", got, want)
		}
	})

	t.Run("a duration that is not positive injects nothing", func(t *testing.T) {
		t.Parallel()

		for _, d := range []time.Duration{0, -1, -time.Hour} {
			parent := context.Background()

			ctx, cancel := pool.EnsureDeadline(parent, d)
			cancel()

			if ctx != parent {
				t.Errorf("EnsureDeadline(ctx, %v) returned a new context, want the caller's own", d)
			}
			if _, ok := ctx.Deadline(); ok {
				t.Errorf("EnsureDeadline(ctx, %v) added a deadline", d)
			}
		}
	})
}
