package pool_test

import (
	"context"
	"testing"

	"go.opentelemetry.io/otel/attribute"
	sdkmetric "go.opentelemetry.io/otel/sdk/metric"
	"go.opentelemetry.io/otel/sdk/metric/metricdata"

	"github.com/zuksmaq/sqlbridge/internal/pool"
)

func TestObserveStats(t *testing.T) {
	t.Parallel()

	db := newDB(t)
	reader := sdkmetric.NewManualReader()
	provider := sdkmetric.NewMeterProvider(sdkmetric.WithReader(reader))
	t.Cleanup(func() {
		if err := provider.Shutdown(context.Background()); err != nil {
			t.Errorf("shutting down meter provider: %v", err)
		}
	})

	if err := pool.ObserveStats(provider.Meter("sqlbridge"), db, "mssql"); err != nil {
		t.Fatalf("ObserveStats() = %v, want nil", err)
	}

	// A manual reader polls nothing and runs no collection goroutine, so the
	// values below exist only because Collect asked for them.
	var rm metricdata.ResourceMetrics
	if err := reader.Collect(context.Background(), &rm); err != nil {
		t.Fatalf("Collect() = %v, want nil", err)
	}

	collected := collectedAttrs(t, rm)
	engine := attribute.String("db.engine", "mssql")

	for _, name := range []string{
		"db.pool.connections.open",
		"db.pool.connections.in_use",
		"db.pool.connections.idle",
		"db.pool.waits",
		"db.pool.wait_time",
		"db.pool.connections.closed.max_lifetime",
	} {
		attrs, ok := collected[name]
		if !ok {
			t.Errorf("instrument %q was not collected", name)
			continue
		}
		if got, ok := attrs.Value(engine.Key); !ok || got != engine.Value {
			t.Errorf("instrument %q carries %s, want %v",
				name, attrs.Encoded(attribute.DefaultEncoder()), engine)
		}
	}
}

// collectedAttrs maps each collected instrument to the attributes of its single
// data point.
func collectedAttrs(t *testing.T, rm metricdata.ResourceMetrics) map[string]attribute.Set {
	t.Helper()

	out := make(map[string]attribute.Set)
	for _, scope := range rm.ScopeMetrics {
		for _, m := range scope.Metrics {
			switch data := m.Data.(type) {
			case metricdata.Gauge[int64]:
				out[m.Name] = solePoint(t, m.Name, data.DataPoints)
			case metricdata.Sum[int64]:
				out[m.Name] = solePoint(t, m.Name, data.DataPoints)
			case metricdata.Sum[float64]:
				out[m.Name] = solePoint(t, m.Name, data.DataPoints)
			default:
				t.Errorf("instrument %q has data of unexpected type %T", m.Name, m.Data)
			}
		}
	}
	return out
}

func solePoint[N int64 | float64](t *testing.T, name string, pts []metricdata.DataPoint[N]) attribute.Set {
	t.Helper()

	if len(pts) != 1 {
		t.Fatalf("instrument %q has %d data points, want 1", name, len(pts))
	}
	return pts[0].Attributes
}
