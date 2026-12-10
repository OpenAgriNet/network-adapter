package telemetry

import "testing"

func TestSpanBodyBytesDefaultsTo16KB(t *testing.T) {
	if got := SpanBodyBytes(); got != 16384 {
		t.Errorf("SpanBodyBytes() = %d, want 16384 before anything sets it", got)
	}
}
