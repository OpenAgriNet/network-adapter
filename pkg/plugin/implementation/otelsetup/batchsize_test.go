package otelsetup

import (
	"context"
	"net"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/beckn-one/beckn-onix/pkg/telemetry"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.opentelemetry.io/otel/attribute"
	otellog "go.opentelemetry.io/otel/log"
	collogs "go.opentelemetry.io/proto/otlp/collector/logs/v1"
	coltrace "go.opentelemetry.io/proto/otlp/collector/trace/v1"
	"google.golang.org/grpc"
)

// fakeCollector counts what arrives; like the real collector it refuses messages over gRPC's 4 MB default.
type fakeCollector struct {
	address string
	spans   atomic.Int64
	records atomic.Int64
}

type traceReceiver struct {
	coltrace.UnimplementedTraceServiceServer
	collector *fakeCollector
}

func (r traceReceiver) Export(_ context.Context, req *coltrace.ExportTraceServiceRequest) (*coltrace.ExportTraceServiceResponse, error) {
	for _, resource := range req.ResourceSpans {
		for _, scope := range resource.ScopeSpans {
			r.collector.spans.Add(int64(len(scope.Spans)))
		}
	}
	return &coltrace.ExportTraceServiceResponse{}, nil
}

type logsReceiver struct {
	collogs.UnimplementedLogsServiceServer
	collector *fakeCollector
}

func (r logsReceiver) Export(_ context.Context, req *collogs.ExportLogsServiceRequest) (*collogs.ExportLogsServiceResponse, error) {
	for _, resource := range req.ResourceLogs {
		for _, scope := range resource.ScopeLogs {
			r.collector.records.Add(int64(len(scope.LogRecords)))
		}
	}
	return &collogs.ExportLogsServiceResponse{}, nil
}

func startFakeCollector(t *testing.T) *fakeCollector {
	t.Setenv("OTEL_EXPORTER_OTLP_INSECURE", "true")
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)
	collector := &fakeCollector{address: listener.Addr().String()}
	server := grpc.NewServer()
	coltrace.RegisterTraceServiceServer(server, traceReceiver{collector: collector})
	collogs.RegisterLogsServiceServer(server, logsReceiver{collector: collector})
	go func() { _ = server.Serve(listener) }()
	t.Cleanup(server.Stop)
	return collector
}

func TestSetup_New_BurstOfLargeSpansAllReachTheCollector(t *testing.T) {
	ctx := context.Background()
	collector := startFakeCollector(t)
	provider, err := Setup{}.New(ctx, &Config{EnableTracing: true, OtlpEndpoint: collector.address})
	require.NoError(t, err)
	t.Cleanup(func() { _ = provider.Shutdown(ctx) })

	tracer := provider.TraceProvider.Tracer("burst")
	body := strings.Repeat("x", telemetry.SpanBodyBytes())
	for range 300 {
		_, span := tracer.Start(ctx, "provider-call")
		span.SetAttributes(attribute.String("http.request.body", body), attribute.String("http.response.body", body))
		span.End()
	}
	_, small := tracer.Start(ctx, "small-call")
	small.End()

	require.NoError(t, provider.TraceProvider.ForceFlush(ctx))
	assert.Equal(t, int64(301), collector.spans.Load())
}

func TestSetup_New_BurstOfLargeAuditRecordsAllReachTheCollector(t *testing.T) {
	ctx := context.Background()
	collector := startFakeCollector(t)
	provider, err := Setup{}.New(ctx, &Config{EnableLogs: true, OtlpEndpoint: collector.address})
	require.NoError(t, err)
	t.Cleanup(func() { _ = provider.Shutdown(ctx) })

	logger := provider.LogProvider.Logger("burst")
	body := strings.Repeat("x", telemetry.AuditBodyBytes())
	for range 600 {
		var record otellog.Record
		record.SetBody(attribute.StringValue(body))
		logger.Emit(ctx, record)
	}
	var small otellog.Record
	small.SetBody(attribute.StringValue("small"))
	logger.Emit(ctx, small)

	require.NoError(t, provider.LogProvider.ForceFlush(ctx))
	assert.Equal(t, int64(601), collector.records.Load())
}

func TestBatchSizeWarnings(t *testing.T) {
	defaults := DefaultConfig()
	tests := []struct {
		name           string
		traceBatchSize int
		auditBatchSize int
		spanBodyBytes  int
		auditBodyBytes int
		wantMentions   []string
	}{
		{name: "defaults fit", traceBatchSize: defaults.TraceBatchSize, auditBatchSize: defaults.AuditBatchSize,
			spanBodyBytes: 16 << 10, auditBodyBytes: 16 << 10},
		{name: "span batch too big", traceBatchSize: 512, auditBatchSize: defaults.AuditBatchSize,
			spanBodyBytes: 16 << 10, auditBodyBytes: 16 << 10, wantMentions: []string{"traceBatchSize"}},
		{name: "audit batch too big", traceBatchSize: defaults.TraceBatchSize, auditBatchSize: 512,
			spanBodyBytes: 16 << 10, auditBodyBytes: 16 << 10, wantMentions: []string{"auditBatchSize"}},
		{name: "uncapped audit body", traceBatchSize: defaults.TraceBatchSize, auditBatchSize: defaults.AuditBatchSize,
			spanBodyBytes: 16 << 10, auditBodyBytes: 0, wantMentions: []string{"auditBodyBytes"}},
		{name: "no span bodies fits any batch", traceBatchSize: 512, auditBatchSize: defaults.AuditBatchSize,
			spanBodyBytes: 0, auditBodyBytes: 16 << 10},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			cfg := &Config{EnableTracing: true, EnableLogs: true,
				TraceBatchSize: tt.traceBatchSize, AuditBatchSize: tt.auditBatchSize}
			warnings := batchSizeWarnings(cfg, tt.spanBodyBytes, tt.auditBodyBytes)
			require.Len(t, warnings, len(tt.wantMentions))
			for i, mention := range tt.wantMentions {
				assert.Contains(t, warnings[i], mention)
			}
		})
	}
}
