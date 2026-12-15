package otelsetup

import "fmt"

// The collector refuses gRPC messages over 4 MB; 1 MB of that is left for the rest of each record.
const batchBodyBudgetBytes = 3 << 20

// batchSizeWarnings names each batch whose full-size bodies could push one export past the collector limit.
func batchSizeWarnings(cfg *Config, spanBodyBytes, auditBodyBytes int) []string {
	var warnings []string
	if cfg.EnableTracing && cfg.TraceBatchSize*2*spanBodyBytes > batchBodyBudgetBytes {
		warnings = append(warnings, fmt.Sprintf(
			"traceBatchSize %d x 2 x spanBodyBytes %d is over %d bytes; the collector may refuse whole batches of spans",
			cfg.TraceBatchSize, spanBodyBytes, batchBodyBudgetBytes))
	}
	if !cfg.EnableLogs {
		return warnings
	}
	if auditBodyBytes == 0 {
		warnings = append(warnings,
			"auditBodyBytes is 0, so audit bodies have no limit; the collector may refuse whole batches of audit records")
	} else if cfg.AuditBatchSize*auditBodyBytes > batchBodyBudgetBytes {
		warnings = append(warnings, fmt.Sprintf(
			"auditBatchSize %d x auditBodyBytes %d is over %d bytes; the collector may refuse whole batches of audit records",
			cfg.AuditBatchSize, auditBodyBytes, batchBodyBudgetBytes))
	}
	return warnings
}
