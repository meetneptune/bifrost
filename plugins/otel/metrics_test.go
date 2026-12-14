package otel

import (
	"context"
	"sync/atomic"
	"testing"

	sdkmetric "go.opentelemetry.io/otel/sdk/metric"
	"go.opentelemetry.io/otel/sdk/metric/metricdata"
)

// collectDroppedLogs returns the bifrost.logs.dropped value at one collection, and whether
// the collection had a point for it.
func collectDroppedLogs(t *testing.T, reader *sdkmetric.ManualReader) (int64, bool) {
	t.Helper()
	var rm metricdata.ResourceMetrics
	if err := reader.Collect(context.Background(), &rm); err != nil {
		t.Fatalf("Collect: %v", err)
	}
	for _, scope := range rm.ScopeMetrics {
		for _, m := range scope.Metrics {
			if m.Name != "bifrost.logs.dropped" {
				continue
			}
			sum, ok := m.Data.(metricdata.Sum[int64])
			if !ok {
				t.Fatalf("bifrost.logs.dropped data = %T, want an int64 sum", m.Data)
			}
			if !sum.IsMonotonic || sum.Temporality != metricdata.CumulativeTemporality {
				t.Fatalf("bifrost.logs.dropped monotonic=%v temporality=%v, want a cumulative counter", sum.IsMonotonic, sum.Temporality)
			}
			if len(sum.DataPoints) != 1 {
				t.Fatalf("bifrost.logs.dropped points = %d, want 1", len(sum.DataPoints))
			}
			return sum.DataPoints[0].Value, true
		}
	}
	return 0, false
}

// TestDroppedLogsCounter pins bifrost.logs.dropped: it reports the logging plugin's own
// running total at each collection, through a source set after the exporter exists, and
// stays monotonic when a reloaded logging plugin starts its total again at zero.
func TestDroppedLogsCounter(t *testing.T) {
	reader := sdkmetric.NewManualReader()
	provider := sdkmetric.NewMeterProvider(sdkmetric.WithReader(reader))
	m := &MetricsExporter{provider: provider, meter: provider.Meter("test")}
	m.initMetrics()
	p := &OtelPlugin{}
	if err := m.observeDroppedLogs(p.droppedLogsTotal); err != nil {
		t.Fatalf("observeDroppedLogs: %v", err)
	}

	if _, ok := collectDroppedLogs(t, reader); ok {
		t.Fatal("bifrost.logs.dropped reported a value with no logging plugin")
	}

	var dropped atomic.Int64
	loaded := true
	instance := new(int)
	p.SetDroppedLogsSource(func(context.Context) (int64, any, bool) { return dropped.Load(), instance, loaded })
	if got, ok := collectDroppedLogs(t, reader); !ok || got != 0 {
		t.Fatalf("bifrost.logs.dropped = %d (present %v), want 0", got, ok)
	}
	dropped.Add(3)
	dropped.Add(1)
	if got, _ := collectDroppedLogs(t, reader); got != 4 {
		t.Fatalf("bifrost.logs.dropped = %d, want 4", got)
	}
	if got, _ := collectDroppedLogs(t, reader); got != 4 {
		t.Fatalf("bifrost.logs.dropped = %d on a collection with no new drops, want 4", got)
	}

	loaded = false
	if got, _ := collectDroppedLogs(t, reader); got != 4 {
		t.Fatalf("bifrost.logs.dropped = %d while the logging plugin reloads, want the last total 4", got)
	}
	loaded = true
	instance = new(int)
	dropped.Store(2)
	if got, _ := collectDroppedLogs(t, reader); got != 6 {
		t.Fatalf("bifrost.logs.dropped = %d after a reloaded logging plugin dropped 2, want 6", got)
	}
	dropped.Add(1)
	if got, _ := collectDroppedLogs(t, reader); got != 7 {
		t.Fatalf("bifrost.logs.dropped = %d, want 7", got)
	}

	instance = new(int)
	dropped.Store(5)
	if got, _ := collectDroppedLogs(t, reader); got != 12 {
		t.Fatalf("bifrost.logs.dropped = %d after a reloaded logging plugin first reported more than the old total, want 12", got)
	}

	p.SetDroppedLogsSource(nil)
	if got, _ := collectDroppedLogs(t, reader); got != 12 {
		t.Fatalf("bifrost.logs.dropped = %d with the source removed, want the last total 12", got)
	}
}
