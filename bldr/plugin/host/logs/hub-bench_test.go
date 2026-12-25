package plugin_host_logs

import (
	"strconv"
	"testing"
)

// benchEvent returns a log event of a typical size.
func benchEvent() *StructuredLogEvent {
	return &StructuredLogEvent{
		PluginId: "spacewave-core",
		Message:  "mounted shared object",
		Level:    StructuredLogLevel_STRUCTURED_LOG_LEVEL_INFO,
		Fields:   map[string]string{"so-id": "01jx", "component": "sobject", "attempt": "1"},
	}
}

// BenchmarkHubEmitNoView measures a log line while nobody reads the logs.
func BenchmarkHubEmitNoView(b *testing.B) {
	hub, event := NewHub(), benchEvent()
	b.ReportAllocs()
	for b.Loop() {
		if _, err := hub.Emit(event); err != nil {
			b.Fatal(err)
		}
	}
}

// BenchmarkHubEmitFollow measures a log line while one view follows the logs
// and the retained history is full.
func BenchmarkHubEmitFollow(b *testing.B) {
	for _, limit := range []uint32{100, 1000} {
		b.Run("retained="+strconv.Itoa(int(limit)), func(b *testing.B) {
			// Fill the retained history under a following view.
			hub, event := NewHub(WithRetainedEventLimit(limit)), benchEvent()
			view := hub.OpenView(nil, &StructuredLogRange{Follow: true})
			defer view.Release()
			for range limit {
				if _, err := hub.Emit(event); err != nil {
					b.Fatal(err)
				}
			}

			// Emit without reading the view.
			b.ReportAllocs()
			for b.Loop() {
				if _, err := hub.Emit(event); err != nil {
					b.Fatal(err)
				}
			}
		})
	}
}

// BenchmarkHubEmitFollowRead measures a log line the following view reads at
// once, the most a view can cost.
func BenchmarkHubEmitFollowRead(b *testing.B) {
	// Fill the retained history under a following view.
	hub, event := NewHub(), benchEvent()
	view := hub.OpenView(nil, &StructuredLogRange{Follow: true})
	defer view.Release()
	for range defaultRetainedEventLimit {
		if _, err := hub.Emit(event); err != nil {
			b.Fatal(err)
		}
	}

	// Read the view after every event.
	b.ReportAllocs()
	for b.Loop() {
		if _, err := hub.Emit(event); err != nil {
			b.Fatal(err)
		}
		_ = view.Snapshot()
	}
}
