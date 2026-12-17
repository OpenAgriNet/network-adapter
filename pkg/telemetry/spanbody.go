package telemetry

import "sync/atomic"

// defaultSpanBodyBytes is enough for a typical provider answer; larger ones are cut.
const defaultSpanBodyBytes = 16 << 10

var spanBodyBytes atomic.Int64

func init() { spanBodyBytes.Store(defaultSpanBodyBytes) }

// SetSpanBodyBytes sets how much of a provider call's bodies goes on its span; 0 puts none.
func SetSpanBodyBytes(limit int) { spanBodyBytes.Store(int64(limit)) }

// SpanBodyBytes is how much of a provider call's bodies goes on its span.
func SpanBodyBytes() int { return int(spanBodyBytes.Load()) }
